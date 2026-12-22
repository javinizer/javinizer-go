//go:build linux

package fuseintegration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
	"golang.org/x/sys/unix"
)

type profile struct {
	renameErr, linkErr                   syscall.Errno
	streamEIO, publishEIO, raceCollision bool
}

type counters struct {
	Creates, ProbeCreates, StageCreates, CleanupCreates uint64
	Rename2, RenameUnsupported, RenameSuccess           uint64
	Links, LinkDenied, LinkSuccess                      uint64
	WriteCalls, WrittenBytes, WriteErrors               uint64
	FinalPublishes, FinalErrors, CollisionPlants        uint64
}

type control struct {
	mu      sync.Mutex
	profile profile
	counts  counters
	backing string
}

func (c *control) snapshot() counters { c.mu.Lock(); defer c.mu.Unlock(); return c.counts }
func (c *control) reset()             { c.mu.Lock(); c.counts = counters{}; c.mu.Unlock() }
func (c *control) update(fn func(*counters)) {
	c.mu.Lock()
	fn(&c.counts)
	c.mu.Unlock()
}

type faultNode struct {
	*fs.LoopbackNode
	control *control
}

type trackedFile struct{ *fs.LoopbackFile }

func (*trackedFile) PassthroughFd() (int, bool) { return -1, false }

func (n *faultNode) Create(ctx context.Context, name string, flags, mode uint32, out *fuse.EntryOut) (*fs.Inode, fs.FileHandle, uint32, syscall.Errno) {
	n.control.update(func(c *counters) {
		c.Creates++
		if strings.HasPrefix(name, ".nrprobe.") {
			c.ProbeCreates++
		}
		if payloadStageName(name) {
			c.StageCreates++
		} else if strings.Contains(name, ".nrstg.") {
			c.CleanupCreates++
		}
	})
	inode, handle, fuseFlags, errno := n.LoopbackNode.Create(ctx, name, flags, mode, out)
	if errno != 0 {
		return inode, handle, fuseFlags, errno
	}
	return inode, &trackedFile{handle.(*fs.LoopbackFile)}, fuseFlags | fuse.FOPEN_DIRECT_IO, errno
}

func (n *faultNode) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	handle, fuseFlags, errno := n.LoopbackNode.Open(ctx, flags)
	if errno != 0 {
		return handle, fuseFlags, errno
	}
	return &trackedFile{handle.(*fs.LoopbackFile)}, fuseFlags | fuse.FOPEN_DIRECT_IO, errno
}

func (n *faultNode) Write(ctx context.Context, handle fs.FileHandle, data []byte, off int64) (uint32, syscall.Errno) {
	var fail bool
	n.control.update(func(c *counters) {
		c.WriteCalls++
		if fail = n.control.profile.streamEIO && payloadStageName(filepath.Base(n.Path(n.Root()))); fail {
			c.WriteErrors++
		}
	})
	if fail {
		return 0, syscall.EIO
	}
	written, errno := handle.(fs.FileWriter).Write(ctx, data, off)
	n.control.update(func(c *counters) { c.WrittenBytes += uint64(written) })
	return written, errno
}

func (*faultNode) CopyFileRange(context.Context, fs.FileHandle, uint64, *fs.Inode, fs.FileHandle, uint64, uint64, uint64) (uint32, syscall.Errno) {
	return 0, syscall.EOPNOTSUPP
}

func (n *faultNode) beginFinal(isFinal bool) (bool, syscall.Errno) {
	if !isFinal {
		return false, 0
	}
	n.control.counts.FinalPublishes++
	if n.control.profile.publishEIO {
		n.control.counts.FinalErrors++
		return false, syscall.EIO
	}
	return n.control.profile.raceCollision, 0
}

func (n *faultNode) Rename(ctx context.Context, name string, newParent fs.InodeEmbedder, newName string, flags uint32) syscall.Errno {
	var plant bool
	var early syscall.Errno
	noreplace := flags&unix.RENAME_NOREPLACE != 0
	n.control.update(func(c *counters) {
		if noreplace {
			c.Rename2++
			if n.control.profile.renameErr != 0 {
				c.RenameUnsupported++
				early = n.control.profile.renameErr
				return
			}
		}
		plant, early = n.beginFinal(newName == "movie.bin" && noreplace)
	})
	if early != 0 {
		return early
	}
	if plant {
		if errno := n.plantForeign(newName); errno != 0 {
			return errno
		}
	}
	errno := n.LoopbackNode.Rename(ctx, name, newParent, newName, flags)
	if errno == 0 && noreplace {
		n.control.update(func(c *counters) { c.RenameSuccess++ })
	}
	return errno
}

func payloadStageName(name string) bool {
	rest, ok := strings.CutPrefix(name, "movie.bin.nrstg.")
	if !ok || rest == "" {
		return false
	}
	for _, r := range rest {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func (n *faultNode) plantForeign(name string) syscall.Errno {
	f, err := os.OpenFile(filepath.Join(n.control.backing, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fs.ToErrno(err)
	}
	_, werr := f.Write(foreignBytes)
	if cerr := f.Close(); werr != nil {
		return fs.ToErrno(werr)
	} else if cerr != nil {
		return fs.ToErrno(cerr)
	}
	n.control.update(func(c *counters) { c.CollisionPlants++ })
	return 0
}

func (n *faultNode) Link(ctx context.Context, target fs.InodeEmbedder, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	var plant bool
	var early syscall.Errno
	n.control.update(func(c *counters) {
		c.Links++
		if n.control.profile.linkErr != 0 {
			c.LinkDenied++
			early = n.control.profile.linkErr
			return
		}
		plant, early = n.beginFinal(name == "movie.bin")
	})
	if early != 0 {
		return nil, early
	}
	if plant {
		if errno := n.plantForeign(name); errno != 0 {
			return nil, errno
		}
	}
	inode, errno := n.LoopbackNode.Link(ctx, target, name, out)
	if errno == 0 {
		n.control.update(func(c *counters) { c.LinkSuccess++ })
	}
	return inode, errno
}

func TestMain(m *testing.M) {
	if err := prerequisites(); err != nil {
		fmt.Fprintln(os.Stderr, "FUSE_PREREQUISITE_FAILED:", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func prerequisites() error {
	if os.Getenv("JAVINIZER_FUSE_INTEGRATION") != "1" || os.Geteuid() == 0 {
		return errors.New("require JAVINIZER_FUSE_INTEGRATION=1 and non-root user")
	}
	var tempFS unix.Statfs_t
	if err := unix.Statfs(os.TempDir(), &tempFS); err != nil {
		return fmt.Errorf("statfs tempdir: %w", err)
	}
	switch tempFS.Type {
	case unix.EXT4_SUPER_MAGIC, unix.TMPFS_MAGIC, unix.OVERLAYFS_SUPER_MAGIC, unix.XFS_SUPER_MAGIC, unix.BTRFS_SUPER_MAGIC:
	default:
		return fmt.Errorf("tempdir fs type 0x%x not approved", tempFS.Type)
	}
	if dev, err := os.Stat("/dev/fuse"); err != nil || dev.Mode()&os.ModeCharDevice == 0 || unix.Access("/dev/fuse", unix.R_OK|unix.W_OK) != nil {
		return fmt.Errorf("/dev/fuse unavailable: %w", err)
	}
	helper, err := exec.LookPath("fusermount3")
	if err != nil {
		return err
	}
	actual, err := filepath.EvalSymlinks(helper)
	if err != nil {
		return err
	}
	expected, err := filepath.EvalSymlinks("/usr/bin/fusermount3")
	if err != nil || actual != expected {
		return fmt.Errorf("packaged /usr/bin/fusermount3 required (got %q): %w", helper, err)
	}
	info, err := os.Stat(expected)
	if err != nil {
		return err
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || st.Uid != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 {
		return errors.New("fusermount3 must be root-owned and non-writable")
	}
	return nil
}

type fixture struct {
	root, backing, mount, source string
	rootInfo, mountInfo          os.FileInfo
	dirInfo                      map[string]os.FileInfo
	mountedID                    string
	server                       *fuse.Server
	control                      *control
	closed                       bool
}

func newFixture(t *testing.T, p profile) *fixture {
	t.Helper()
	root, err := os.MkdirTemp("", "javinizer-fuse-")
	must(t, err)
	f := &fixture{dirInfo: make(map[string]os.FileInfo), root: root, backing: filepath.Join(root, "backing"), mount: filepath.Join(root, "mount"), source: filepath.Join(root, "source")}
	f.rootInfo, err = os.Lstat(root)
	must(t, err)
	t.Cleanup(func() { f.close(t) })
	for _, path := range []string{f.backing, f.mount, f.source} {
		must(t, os.Mkdir(path, 0o700))
		f.dirInfo[path], err = os.Lstat(path)
		must(t, err)
	}
	f.mountInfo = f.dirInfo[f.mount]
	base, err := fs.NewLoopbackRoot(f.backing)
	must(t, err)
	f.control = &control{profile: p, backing: f.backing}
	node := &faultNode{LoopbackNode: base.(*fs.LoopbackNode), control: f.control}
	node.RootData.RootNode = node
	node.RootData.NewNode = func(rd *fs.LoopbackRoot, _ *fs.Inode, _ string, _ *syscall.Stat_t) fs.InodeEmbedder {
		return &faultNode{LoopbackNode: &fs.LoopbackNode{RootData: rd}, control: f.control}
	}
	zero := time.Duration(0)
	f.server, err = fs.Mount(f.mount, node, &fs.Options{
		MountOptions: fuse.MountOptions{Name: "javinizer-test", FsName: "javinizer-synthetic", Options: []string{"nodev", "nosuid", "noexec"}, DisableSplice: true},
		AttrTimeout:  &zero, EntryTimeout: &zero, NegativeTimeout: &zero,
	})
	must(t, err)
	var st unix.Statfs_t
	must(t, unix.Statfs(f.mount, &st))
	mounted, err := os.Stat(f.mount)
	must(t, err)
	if f.mountedID = exactMountID(t, f.mount); f.mountedID == "" || st.Type != unix.FUSE_SUPER_MAGIC || mounted.Sys().(*syscall.Stat_t).Dev == f.rootInfo.Sys().(*syscall.Stat_t).Dev || !hasMount(t, f.mount) {
		t.Fatalf("invalid kernel FUSE mount: id=%q type=%x", f.mountedID, st.Type)
	}
	canary := []byte("javinizer kernel FUSE canary\x00\xff")
	must(t, os.WriteFile(filepath.Join(f.mount, "canary"), canary, 0o600))
	assertBytes(t, filepath.Join(f.backing, "canary"), canary)
	if c := f.control.snapshot(); c.Creates != 1 || c.WriteCalls == 0 || c.WrittenBytes != uint64(len(canary)) {
		t.Fatalf("daemon canary not exercised: %+v", c)
	}
	must(t, os.Remove(filepath.Join(f.mount, "canary")))
	f.control.reset()
	t.Logf("FUSE_MOUNT_VERIFIED type=%x device=%d", st.Type, mounted.Sys().(*syscall.Stat_t).Dev)
	return f
}

func mountInfoPath(path string) string {
	return strings.NewReplacer("\\", "\\134", " ", "\\040", "\t", "\\011", "\n", "\\012").Replace(path)
}

func mountIDFrom(data []byte, path string) string {
	escaped, id := mountInfoPath(path), ""
	for _, line := range strings.Split(string(data), "\n") {
		if fields := strings.Fields(line); len(fields) > 4 && fields[4] == escaped {
			if id != "" {
				return ""
			}
			id = fields[0]
		}
	}
	return id
}

func readMountInfo(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("/proc/self/mountinfo")
	must(t, err)
	return data
}

func exactMountID(t *testing.T, path string) string { return mountIDFrom(readMountInfo(t), path) }

func hasMount(t *testing.T, path string) bool {
	escaped := mountInfoPath(path)
	for _, line := range strings.Split(string(readMountInfo(t)), "\n") {
		if f := strings.Fields(line); len(f) > 4 && (f[4] == escaped || strings.HasPrefix(f[4], escaped+"/")) {
			return true
		}
	}
	return false
}

func (f *fixture) close(t *testing.T) {
	t.Helper()
	if err := f.closeErr(t); err != nil {
		t.Errorf("FUSE_CLEANUP_FAILED: %v", err)
	}
}

func (f *fixture) closeErr(t *testing.T) error {
	if f.closed {
		return nil
	}
	same := func(path string, want os.FileInfo) bool {
		cur, err := os.Lstat(path)
		return err == nil && os.SameFile(cur, want)
	}
	if !same(f.root, f.rootInfo) {
		return errors.New("root identity changed")
	}
	if f.server != nil {
		if actualID := exactMountID(t, f.mount); f.mountedID == "" || actualID != f.mountedID {
			return fmt.Errorf("mount identity changed (%s != %s)", actualID, f.mountedID)
		}
		if err := f.server.Unmount(); err != nil {
			return fmt.Errorf("unmount %s: %w", f.mount, err)
		}
		f.server = nil
	}
	if hasMount(t, f.root) || !same(f.root, f.rootInfo) || (f.mountInfo != nil && !same(f.mount, f.mountInfo)) {
		return fmt.Errorf("mount or identity mismatch under %s", f.root)
	}
	for _, dir := range []string{f.source, f.backing, f.mount} {
		info, err := os.Lstat(dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !info.IsDir() || !os.SameFile(info, f.dirInfo[dir]) {
			return fmt.Errorf("dir identity changed at %s: %v", dir, err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if entry.IsDir() {
				return fmt.Errorf("unexpected dir %s", filepath.Join(dir, entry.Name()))
			}
			if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
				return err
			}
		}
		if err := os.Remove(dir); err != nil {
			return err
		}
	}
	if err := os.Remove(f.root); err != nil {
		return err
	}
	f.closed = true
	t.Log("FUSE_CLEANUP_VERIFIED: unmounted and removed owned fixture")
	return nil
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func assertBytes(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	must(t, err)
	if !bytes.Equal(got, want) {
		t.Fatalf("bytes changed at %s: got %d, want %d", path, len(got), len(want))
	}
}

func assertEntries(t *testing.T, path string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(path)
	must(t, err)
	got := make([]string, len(entries))
	for i, e := range entries {
		got[i] = e.Name()
	}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("unexpected residue in %s: got %q, want %q", path, got, want)
	}
}
