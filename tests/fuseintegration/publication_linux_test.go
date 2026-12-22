//go:build linux

package fuseintegration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/spf13/afero"
	"golang.org/x/sys/unix"
)

var (
	payload      = bytes.Repeat([]byte("synthetic local fixture\x00\xff\n"), 4096)
	foreignBytes = []byte("foreign writer's existing bytes\x00\xff")
)

type result struct {
	digest   string
	identity *fsutil.BoundInstallIdentity
}

type opFn func(afero.Fs, string, string, fsutil.VerifiedSourceProof) (result, error)

type operation struct {
	name                   string
	move, digest, identity bool
	run                    opFn
}

func wrapErr(fn func(afero.Fs, string, string, fsutil.VerifiedSourceProof) error) opFn {
	return func(f afero.Fs, s, d string, p fsutil.VerifiedSourceProof) (result, error) {
		return result{}, fn(f, s, d, p)
	}
}

func wrapID(fn func(afero.Fs, string, string, fsutil.VerifiedSourceProof) (*fsutil.BoundInstallIdentity, error)) opFn {
	return func(f afero.Fs, s, d string, p fsutil.VerifiedSourceProof) (result, error) {
		id, err := fn(f, s, d, p)
		return result{identity: id}, err
	}
}

func operations() []operation {
	return []operation{
		{name: "copy", run: wrapErr(fsutil.CopyFileNoReplaceVerified)},
		{name: "copy-mode", identity: true, run: wrapID(func(f afero.Fs, s, d string, p fsutil.VerifiedSourceProof) (*fsutil.BoundInstallIdentity, error) {
			return fsutil.CopyFileNoReplaceVerifiedMode(f, s, d, p, 0o640)
		})},
		{name: "copy-install", identity: true, run: wrapID(fsutil.CopyFileNoReplaceVerifiedInstall)},
		{name: "copy-digest", digest: true, run: func(f afero.Fs, s, d string, p fsutil.VerifiedSourceProof) (result, error) {
			dg, _, err := fsutil.CopyFileNoReplaceVerifiedDigestMode(f, s, d, p, 0o600)
			return result{digest: dg}, err
		}},
		{name: "copy-digest-mode", digest: true, identity: true, run: func(f afero.Fs, s, d string, p fsutil.VerifiedSourceProof) (result, error) {
			dg, id, err := fsutil.CopyFileNoReplaceVerifiedDigestMode(f, s, d, p, 0o640)
			return result{digest: dg, identity: id}, err
		}},
		{name: "cross-device-move", move: true, run: wrapErr(fsutil.MoveFileNoReplaceVerified)},
		{name: "cross-device-move-mode", move: true, identity: true, run: wrapID(func(f afero.Fs, s, d string, p fsutil.VerifiedSourceProof) (*fsutil.BoundInstallIdentity, error) {
			return fsutil.MoveFileNoReplaceVerifiedMode(f, s, d, p, 0o640)
		})},
	}
}

func source(t *testing.T, f *fixture) (string, string, fsutil.VerifiedSourceProof) {
	t.Helper()
	src, dst := filepath.Join(f.source, "source.bin"), filepath.Join(f.mount, "movie.bin")
	must(t, os.WriteFile(src, payload, 0o640))
	admitted, err := os.Stat(src)
	must(t, err)
	proof := func(_ string, cur os.FileInfo) error {
		if !os.SameFile(admitted, cur) {
			return fmt.Errorf("source admission identity changed")
		}
		return nil
	}
	if err := unix.Renameat2(unix.AT_FDCWD, src, unix.AT_FDCWD, dst, unix.RENAME_NOREPLACE); !errors.Is(err, syscall.EXDEV) {
		t.Fatalf("expected natural cross-mount EXDEV, got %v", err)
	}
	assertBytes(t, src, payload)
	assertEntries(t, f.backing)
	return src, dst, proof
}

func TestMountIdentityParser(t *testing.T) {
	for _, tc := range [][4]string{
		{"one exact mount", "42 1 0:5 / /tmp/owned rw - fuse.test synthetic rw\n", "/tmp/owned", "42"},
		{"missing mount", "42 1 0:5 / /tmp/other rw - fuse.test synthetic rw\n", "/tmp/owned", ""},
		{"child does not own parent", "42 1 0:5 / /tmp/owned/child rw - fuse.test synthetic rw\n", "/tmp/owned", ""},
		{"stacked mount refuses", "42 1 0:5 / /tmp/owned rw - fuse.test first rw\n43 42 0:6 / /tmp/owned rw - fuse.test second rw\n", "/tmp/owned", ""},
		{"escaped path", "42 1 0:5 / /tmp/owned\\040space rw - fuse.test synthetic rw\n", "/tmp/owned space", "42"},
		{"malformed line", "42 1 0:5\n", "/tmp/owned", ""},
	} {
		if got := mountIDFrom([]byte(tc[1]), tc[2]); got != tc[3] {
			t.Errorf("%s: got %q, want %q", tc[0], got, tc[3])
		}
	}
}

func TestFUSEKernelProtocol(t *testing.T) {
	renameNR := func(a, b string) error {
		return unix.Renameat2(unix.AT_FDCWD, a, unix.AT_FDCWD, b, unix.RENAME_NOREPLACE)
	}
	t.Run("capable-rename-and-link", func(t *testing.T) {
		f := newFixture(t, profile{})
		a, b, c := filepath.Join(f.mount, "a"), filepath.Join(f.mount, "b"), filepath.Join(f.mount, "c")
		must(t, os.WriteFile(a, payload, 0o600))
		must(t, renameNR(a, b))
		assertBytes(t, b, payload)
		before := f.control.snapshot()
		must(t, os.WriteFile(a, foreignBytes, 0o600))
		if err := renameNR(a, b); !errors.Is(err, syscall.EEXIST) || f.control.snapshot().Rename2 != before.Rename2 {
			t.Fatalf("unexpected collision: err=%v before=%+v after=%+v", err, before, f.control.snapshot())
		}
		assertBytes(t, a, foreignBytes)
		assertBytes(t, b, payload)
		must(t, os.Link(b, c))
		bi, err := os.Stat(b)
		must(t, err)
		ci, err := os.Stat(c)
		must(t, err)
		counts := f.control.snapshot()
		if !os.SameFile(bi, ci) || counts.Rename2 != 1 || counts.RenameSuccess != 1 || counts.Links != 1 || counts.LinkSuccess != 1 {
			t.Fatalf("protocol not exercised: %+v", counts)
		}
		t.Logf("FUSE_PROTOCOL_CAPABLE: %+v", counts)
	})
	for _, tc := range []struct {
		name           string
		daemon, kernel syscall.Errno
	}{{"rename-enosys-maps-einval", syscall.ENOSYS, syscall.EINVAL}, {"rename-eopnotsupp", syscall.EOPNOTSUPP, syscall.EOPNOTSUPP}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, profile{renameErr: tc.daemon, linkErr: syscall.EPERM})
			a, b := filepath.Join(f.mount, "a"), filepath.Join(f.mount, "b")
			must(t, os.WriteFile(a, payload, 0o600))
			if err := renameNR(a, b); !errors.Is(err, tc.kernel) {
				t.Fatalf("daemon %v -> kernel %v; want %v", tc.daemon, err, tc.kernel)
			}
			if err := os.Link(a, b); !errors.Is(err, syscall.EPERM) {
				t.Fatalf("LINK EPERM mismatch: %v", err)
			}
			if tc.daemon == syscall.ENOSYS && !errors.Is(renameNR(a, b), syscall.EINVAL) {
				t.Fatal("cached RENAME2 ENOSYS must remain EINVAL")
			}
			counts := f.control.snapshot()
			if counts.RenameUnsupported != 1 || counts.LinkDenied != 1 {
				t.Fatalf("missing protocol failures: %+v", counts)
			}
			assertBytes(t, a, payload)
			assertEntries(t, f.backing, "a")
			t.Logf("FUSE_PROTOCOL_UNSUPPORTED daemon_rename=%d kernel_rename=%d daemon_link=%d kernel_link=%d counters=%+v", tc.daemon, tc.kernel, syscall.EPERM, syscall.EPERM, counts)
		})
	}
	t.Run("link-enosys-kernel-policy", func(t *testing.T) {
		f := newFixture(t, profile{linkErr: syscall.ENOSYS})
		a, b := filepath.Join(f.mount, "a"), filepath.Join(f.mount, "b")
		must(t, os.WriteFile(a, payload, 0o600))
		first, second := os.Link(a, b), os.Link(a, b)
		counts := f.control.snapshot()
		var kernelErr syscall.Errno
		switch {
		case errors.Is(first, syscall.EPERM) && errors.Is(second, syscall.EPERM) && counts.Links == 1 && counts.LinkDenied == 1:
			kernelErr = syscall.EPERM
		case errors.Is(first, syscall.ENOSYS) && errors.Is(second, syscall.ENOSYS) && counts.Links == 2 && counts.LinkDenied == 2:
			kernelErr = syscall.ENOSYS
		default:
			t.Fatalf("unexpected LINK ENOSYS policy: first=%v second=%v counts=%+v", first, second, counts)
		}
		assertBytes(t, a, payload)
		assertEntries(t, f.backing, "a")
		t.Logf("FUSE_LINK_ENOSYS_POLICY_VERIFIED daemon_link=%d kernel_link=%d counters=%+v", syscall.ENOSYS, kernelErr, counts)
	})
}

func TestFUSEUnsupportedPreflight(t *testing.T) {
	for _, renameErr := range []syscall.Errno{syscall.ENOSYS, syscall.EOPNOTSUPP} {
		for _, op := range operations() {
			t.Run(fmt.Sprintf("errno-%d/%s", renameErr, op.name), func(t *testing.T) {
				f := newFixture(t, profile{renameErr: renameErr, linkErr: syscall.EPERM})
				src, dst, proof := source(t, f)
				got, err := op.run(afero.NewOsFs(), src, dst, proof)
				if !errors.Is(err, fsutil.ErrPublishNoReplaceUnsupported) || errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.EXDEV) || fsutil.PublishCompleted(err) || got.digest != "" || got.identity != nil {
					t.Fatalf("unexpected unsupported refusal: %+v, %v", got, err)
				}
				assertBytes(t, src, payload)
				assertEntries(t, f.source, "source.bin")
				assertEntries(t, f.backing)
				c := f.control.snapshot()
				if c.ProbeCreates != 1 || c.RenameUnsupported != 1 || c.LinkDenied == 0 || c.Creates != 1 || c.StageCreates != 0 || c.CleanupCreates != 0 || c.WrittenBytes != 0 || c.FinalPublishes != 0 {
					t.Fatalf("invalid preflight counters: %+v", c)
				}
				t.Logf("FUSE_PREFLIGHT_ZERO_PAYLOAD: %+v", c)
			})
		}
	}
}

func TestFUSEPublicationSuccess(t *testing.T) {
	for _, mode := range []struct {
		name string
		p    profile
	}{{"rename-capable", profile{}}, {"hardlink-fallback-capable", profile{renameErr: syscall.EOPNOTSUPP}}} {
		for _, op := range operations() {
			t.Run(mode.name+"/"+op.name, func(t *testing.T) {
				f := newFixture(t, mode.p)
				src, dst, proof := source(t, f)
				got, err := op.run(afero.NewOsFs(), src, dst, proof)
				must(t, err)
				assertBytes(t, dst, payload)
				assertBytes(t, filepath.Join(f.backing, "movie.bin"), payload)
				assertEntries(t, f.backing, "movie.bin")
				if op.move {
					assertEntries(t, f.source)
				} else {
					assertBytes(t, src, payload)
					assertEntries(t, f.source, "source.bin")
				}
				if op.digest {
					if sum := sha256.Sum256(payload); got.digest != hex.EncodeToString(sum[:]) {
						t.Fatalf("incorrect digest: %s", got.digest)
					}
				}
				if op.identity {
					info, err := os.Stat(dst)
					must(t, err)
					if got.identity == nil || !os.SameFile(got.identity.FileInfo(), info) {
						t.Fatal("missing or mismatched installed identity")
					}
				}
				c := f.control.snapshot()
				if c.ProbeCreates != 1 || c.StageCreates != 1 || c.WrittenBytes != uint64(len(payload)) ||
					(mode.p.renameErr == 0 && (c.RenameSuccess < 2 || c.FinalPublishes != 1)) ||
					(mode.p.renameErr != 0 && (c.LinkSuccess < 2 || c.RenameUnsupported < 2 || c.FinalPublishes != 1)) {
					t.Fatalf("unexpected positive-path counters: %+v", c)
				}
				t.Logf("FUSE_PUBLICATION_BYTES_VERIFIED: %+v", c)
			})
		}
	}
}

func TestFUSEPublicationFailuresPreserveBytes(t *testing.T) {
	for _, sc := range []struct {
		name             string
		p                profile
		expected         error
		existing, cancel bool
	}{
		{name: "existing-collision", expected: fsutil.ErrPublishCollision, existing: true},
		{name: "collision-after-positive-probe", p: profile{raceCollision: true}, expected: fsutil.ErrPublishCollision},
		{name: "stream-eio", p: profile{streamEIO: true}, expected: syscall.EIO},
		{name: "final-publish-eio", p: profile{publishEIO: true}, expected: syscall.EIO},
		{name: "fallback-collision-after-positive-probe", p: profile{renameErr: syscall.EOPNOTSUPP, raceCollision: true}, expected: fsutil.ErrPublishCollision},
		{name: "fallback-final-publish-eio", p: profile{renameErr: syscall.EOPNOTSUPP, publishEIO: true}, expected: syscall.EIO},
		{name: "admission-canceled", expected: context.Canceled, cancel: true},
	} {
		for _, op := range operations() {
			t.Run(sc.name+"/"+op.name, func(t *testing.T) {
				f := newFixture(t, sc.p)
				src, dst, proof := source(t, f)
				if sc.existing {
					must(t, os.WriteFile(dst, foreignBytes, 0o600))
					f.control.reset()
				}
				if sc.cancel {
					proof = func(string, os.FileInfo) error { return context.Canceled }
				}
				got, err := op.run(afero.NewOsFs(), src, dst, proof)
				if !errors.Is(err, sc.expected) || fsutil.PublishCompleted(err) || got.digest != "" || got.identity != nil {
					t.Fatalf("expected %v with empty result, got %+v, %v", sc.expected, got, err)
				}
				assertBytes(t, src, payload)
				assertEntries(t, f.source, "source.bin")
				hasForeign := sc.existing || sc.p.raceCollision
				if hasForeign {
					assertBytes(t, dst, foreignBytes)
					assertBytes(t, filepath.Join(f.backing, "movie.bin"), foreignBytes)
					assertEntries(t, f.backing, "movie.bin")
				} else {
					assertEntries(t, f.backing)
				}
				c := f.control.snapshot()
				if sc.existing || sc.cancel {
					if c.StageCreates != 0 || c.WrittenBytes != 0 {
						t.Fatalf("early refusal streamed bytes: %+v", c)
					}
				} else if c.ProbeCreates != 1 || c.StageCreates != 1 ||
					(sc.p.streamEIO && c.WriteErrors == 0) ||
					(sc.p.publishEIO && c.FinalErrors != 1) ||
					(sc.p.raceCollision && c.CollisionPlants != 1) {
					t.Fatalf("unexpected fault counters: %+v", c)
				}
				t.Logf("FUSE_FAILURE_PRESERVED source=%d foreign=%t counters=%+v", len(payload), hasForeign, c)
			})
		}
	}
}

func TestFUSECleanupUnmounts(t *testing.T) {
	f := newFixture(t, profile{})
	f.close(t)
	if !f.closed || hasMount(t, f.root) {
		t.Fatal("cleanup did not unmount and finish")
	}
	if _, err := os.Lstat(f.root); !os.IsNotExist(err) {
		t.Fatalf("fixture not removed: %v", err)
	}
}
