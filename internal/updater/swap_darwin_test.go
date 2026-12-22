//go:build darwin

package updater

import (
	"archive/zip"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type zipEntry struct {
	name, data string
	mode       os.FileMode
}

func withExecutableFunc(t *testing.T, fn func() (string, error)) {
	t.Helper()
	prev := executableFunc
	executableFunc = fn
	t.Cleanup(func() { executableFunc = prev })
}

func buildFakeApp(t *testing.T, dir string) string {
	t.Helper()
	exe := filepath.Join(dir, "Javinizer.app", "Contents", "MacOS", "Javinizer")
	require.NoError(t, os.MkdirAll(filepath.Dir(exe), 0o755))
	require.NoError(t, os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755))
	return exe
}

func writeZip(t *testing.T, path string, entries []zipEntry) {
	t.Helper()
	w, err := os.Create(path)
	require.NoError(t, err)
	defer func() { _ = w.Close() }()
	zw := zip.NewWriter(w)
	for _, e := range entries {
		hdr := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		hdr.SetMode(e.mode)
		fw, err := zw.CreateHeader(hdr)
		require.NoError(t, err)
		if e.data != "" {
			_, err = fw.Write([]byte(e.data))
			require.NoError(t, err)
		}
	}
	require.NoError(t, zw.Close())
}

func corruptZipBytes(t *testing.T, path string, header bool) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	if header {
		data[2] = 0x00
	} else {
		for i := 35; i < len(data)-22 && i < 45; i++ {
			data[i] = 0xFF
		}
	}
	require.NoError(t, os.WriteFile(path, data, 0o644))
}

func makeReadOnlyDir(t *testing.T) string {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root bypasses permission checks")
	}
	ro := filepath.Join(t.TempDir(), "ro")
	require.NoError(t, os.MkdirAll(ro, 0o755))
	t.Cleanup(func() { _ = os.Chmod(ro, 0o755) })
	return ro
}

func TestAppBundlePathScriptAndHelpers(t *testing.T) {
	dir := t.TempDir()
	got, err := appBundlePath(buildFakeApp(t, dir))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "Javinizer.app"), got)
	got, err = appBundlePath(filepath.Join(dir, "Foo.app", "Contents", "MacOS", "Resources", "helper"))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "Foo.app"), got)
	_, err = appBundlePath(filepath.Join(dir, "bin", "javinizer"))
	assert.Error(t, err)

	script := darwinSwapScript("/Users/me/My Apps/Javinizer.app", "/tmp/stage dir/Javinizer.app", 4242)
	for _, want := range []string{
		"kill -0 4242", "exit 1", "rm -rf '/Users/me/My Apps/Javinizer.app.old'",
		"if mv '/Users/me/My Apps/Javinizer.app' '/Users/me/My Apps/Javinizer.app.old'; then",
		"  if mv '/tmp/stage dir/Javinizer.app' '/Users/me/My Apps/Javinizer.app'; then",
		"xattr -cr '/Users/me/My Apps/Javinizer.app'", "open -n '/Users/me/My Apps/Javinizer.app'",
		"rmdir '/tmp/stage dir'", "mv '/Users/me/My Apps/Javinizer.app.old' '/Users/me/My Apps/Javinizer.app'",
	} {
		assert.Contains(t, script, want)
	}
	assert.Less(t, strings.Index(script, "rm -rf"), strings.Index(script, "if mv"))
	assert.Equal(t, `'a'\''b'`, shellQuote("a'b"))
	for _, c := range []struct {
		p, d string
		want bool
	}{
		{"/a/b/c", "/a/b", true}, {"/a/b", "/a/b", true}, {"/a/b/c", "/a/b/", true},
		{"/a/c", "/a/b", false}, {"/a", "/a/b", false}, {"/a/b", "", false}, {"rel", "/abs", false},
	} {
		assert.Equal(t, c.want, isWithinDir(c.p, c.d))
	}
	cmd := newSwapHelperCmd(context.Background(), "true")
	require.NotNil(t, cmd)
	assert.True(t, cmd.Path != "" && cmd.SysProcAttr != nil)
}

func TestDarwinSwapper_Operations(t *testing.T) {
	errFn := func() (string, error) { return "", errors.New("exe boom") }
	dir := t.TempDir()
	exe := buildFakeApp(t, dir)
	withExecutableFunc(t, func() (string, error) { return exe, nil })
	sw := NewDarwinSwapper()
	got, err := sw.Target()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "Javinizer.app"), got)
	require.NoError(t, sw.CanSwap())

	zipPath := filepath.Join(dir, "asset.zip")
	writeZip(t, zipPath, []zipEntry{
		{"Javinizer.app/", "", 0o755 | os.ModeDir},
		{"Javinizer.app/Contents/MacOS/", "", 0o755 | os.ModeDir},
		{"Javinizer.app/Contents/Info.plist", "<plist/>", 0o644},
		{"Javinizer.app/Contents/MacOS/Javinizer", "#!/bin/sh\n", 0o755},
	})
	staged, err := sw.Stage(context.Background(), zipPath, "asset.zip")
	require.NoError(t, err)
	assert.Equal(t, macAppBundleName, filepath.Base(staged))
	assert.True(t, strings.HasPrefix(filepath.Dir(staged), dir+string(os.PathSeparator)))
	fi, err := os.Stat(filepath.Join(staged, "Contents", "MacOS", "Javinizer"))
	require.NoError(t, err)
	assert.NotZero(t, fi.Mode()&0o100)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = sw.Stage(ctx, zipPath, "a.zip")
	assert.Error(t, err)
	bad, wrong := filepath.Join(dir, "bad.zip"), filepath.Join(dir, "wrong.zip")
	require.NoError(t, os.WriteFile(bad, []byte("not-a-zip"), 0o644))
	writeZip(t, wrong, []zipEntry{{"OtherApp/", "", 0o755 | os.ModeDir}})
	_, err = sw.Stage(context.Background(), bad, "a.zip")
	assert.Error(t, err)
	_, err = sw.Stage(context.Background(), wrong, "a.zip")
	assert.Error(t, err)

	for _, pid := range []int{0, -1} {
		assert.Error(t, sw.SwapAndRelaunch(context.Background(), "/tmp/s", pid))
	}
	orig := newSwapHelperCmd
	t.Cleanup(func() { newSwapHelperCmd = orig })
	newSwapHelperCmd = func(ctx context.Context, _ string) *exec.Cmd { return exec.CommandContext(ctx, "true") }
	require.NoError(t, sw.SwapAndRelaunch(context.Background(), "/tmp/s", 4242))
	newSwapHelperCmd = func(ctx context.Context, script string) *exec.Cmd {
		return exec.CommandContext(ctx, "/nonexistent/sh", "-c", script)
	}
	assert.Error(t, sw.SwapAndRelaunch(context.Background(), "/tmp/s", 4242))

	ro := makeReadOnlyDir(t)
	roExe := buildFakeApp(t, ro)
	require.NoError(t, os.Chmod(ro, 0o555))
	withExecutableFunc(t, func() (string, error) { return roExe, nil })
	assert.Error(t, sw.CanSwap())
	_, err = sw.Stage(context.Background(), wrong, "a.zip")
	assert.Error(t, err)

	withExecutableFunc(t, errFn)
	_, err = sw.Target()
	assert.Error(t, err)
	assert.Error(t, sw.CanSwap())
	_, err = sw.Stage(context.Background(), wrong, "a.zip")
	assert.Error(t, err)
	assert.Error(t, sw.SwapAndRelaunch(context.Background(), "/tmp/s", 4242))
}

func TestUnzipTo_SecurityAndErrors(t *testing.T) {
	assert.Error(t, unzipTo(filepath.Join(t.TempDir(), "nope.zip"), t.TempDir()))

	dir := t.TempDir()
	dest := filepath.Join(dir, "ok")
	require.NoError(t, os.MkdirAll(dest, 0o755))
	zp := filepath.Join(dir, "valid.zip")
	writeZip(t, zp, []zipEntry{
		{"Javinizer.app/Versions/A/", "", 0o755 | os.ModeDir},
		{"Javinizer.app/Versions/Current", "A", 0o777 | os.ModeSymlink},
		{"Javinizer.app/Versions/Current/info.txt", "ok", 0o644},
		{"link", "target.txt", 0o777 | os.ModeSymlink},
	})
	require.NoError(t, unzipTo(zp, dest))
	got, err := os.Readlink(filepath.Join(dest, "link"))
	require.NoError(t, err)
	assert.Equal(t, "target.txt", got)

	for _, tc := range []struct {
		name      string
		preEscape bool
		entries   []zipEntry
	}{
		{"dotdot", false, []zipEntry{{"../escape.txt", "evil", 0o644}}},
		{"abs_symlink", false, []zipEntry{{"Javinizer.app/escape", "/tmp/outside", 0o777 | os.ModeSymlink}}},
		{"rel_symlink", false, []zipEntry{{"Javinizer.app/escape", "../../outside", 0o777 | os.ModeSymlink}}},
		{"chained_symlink", false, []zipEntry{{"a/b/", "", 0o755 | os.ModeDir}, {"a/b/up", "../..", 0o777 | os.ModeSymlink}, {"a/b/up/escape", "../outside", 0o777 | os.ModeSymlink}}},
		{"reg_through_symlink", true, []zipEntry{{"sub/evil.txt", "pwned", 0o644}}},
		{"dir_through_symlink", true, []zipEntry{{"sub/nested/", "", 0o755 | os.ModeDir}}},
		{"sym_through_symlink", true, []zipEntry{{"sub/link", "local.txt", 0o777 | os.ModeSymlink}}},
		{"overwrite_symlink", false, []zipEntry{{"file.txt", "target.txt", 0o777 | os.ModeSymlink}, {"file.txt", "x", 0o644}}},
	} {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			d := t.TempDir()
			out, outside := filepath.Join(d, "out"), filepath.Join(d, "outside")
			require.NoError(t, os.MkdirAll(out, 0o755))
			if tc.preEscape {
				require.NoError(t, os.MkdirAll(outside, 0o755))
				require.NoError(t, os.Symlink(outside, filepath.Join(out, "sub")))
			}
			z := filepath.Join(d, "z.zip")
			writeZip(t, z, tc.entries)
			assert.Error(t, unzipTo(z, out))
		})
	}

	loopDir := t.TempDir()
	loopA, loopB := filepath.Join(loopDir, "a"), filepath.Join(loopDir, "b")
	require.NoError(t, os.Symlink(loopB, loopA))
	require.NoError(t, os.Symlink(loopA, loopB))
	assert.Error(t, validateExtractParent(filepath.Join(loopA, "f.txt"), loopA, false))
	blocker := filepath.Join(loopDir, "blocker")
	require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o644))
	assert.Error(t, validateExtractParent(filepath.Join(blocker, "c", "f.txt"), loopDir, false))

	for _, tc := range []struct {
		name    string
		entries []zipEntry
		ro      bool
		corrupt string
		setup   func(*testing.T, string)
	}{
		{"dir_mkdir", []zipEntry{{"a/b/", "", 0o755 | os.ModeDir}}, true, "", nil},
		{"reg_mkdir", []zipEntry{{"sub/f.txt", "x", 0o644}}, true, "", nil},
		{"sym_mkdir", []zipEntry{{"sub/link", "t", 0o777 | os.ModeSymlink}}, true, "", nil},
		{"reg_open_file", []zipEntry{{"f.txt", "x", 0o644}}, false, "", func(t *testing.T, out string) { require.NoError(t, os.MkdirAll(filepath.Join(out, "f.txt"), 0o755)) }},
		{"reg_open_entry", []zipEntry{{"f.txt", "hello", 0o644}}, false, "header", nil},
		{"reg_io_copy", []zipEntry{{"big.txt", "hello world payload", 0o644}}, false, "body", nil},
		{"reg_close", []zipEntry{{"f.txt", "hi", 0o644}}, false, "", func(t *testing.T, _ string) {
			orig := closeZipEntry
			closeZipEntry = func(f *os.File) error { _ = f.Close(); return errors.New("close") }
			t.Cleanup(func() { closeZipEntry = orig })
		}},
		{"reg_chmod", []zipEntry{{"f.txt", "hi", 0o644}}, false, "", func(t *testing.T, _ string) {
			orig := chmodZipEntry
			chmodZipEntry = func(string, os.FileMode) error { return errors.New("chmod") }
			t.Cleanup(func() { chmodZipEntry = orig })
		}},
		{"sym_open_entry", []zipEntry{{"link", "target.txt", 0o777 | os.ModeSymlink}}, false, "header", nil},
		{"sym_readall", []zipEntry{{"link", "a-longish-symlink-target-path", 0o777 | os.ModeSymlink}}, false, "body", nil},
		{"sym_symlink", []zipEntry{{"link", "target.txt", 0o777 | os.ModeSymlink}}, false, "", func(t *testing.T, out string) {
			require.NoError(t, os.MkdirAll(filepath.Join(out, "link"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(out, "link", "b"), []byte("x"), 0o644))
		}},
	} {
		t.Run("err_"+tc.name, func(t *testing.T) {
			d := t.TempDir()
			if tc.ro {
				ro := makeReadOnlyDir(t)
				z := filepath.Join(filepath.Dir(ro), "z.zip")
				writeZip(t, z, tc.entries)
				require.NoError(t, os.Chmod(ro, 0o555))
				assert.Error(t, unzipTo(z, filepath.Join(ro, "out")))
				return
			}
			out, z := filepath.Join(d, "out"), filepath.Join(d, "z.zip")
			require.NoError(t, os.MkdirAll(out, 0o755))
			writeZip(t, z, tc.entries)
			if tc.corrupt != "" {
				corruptZipBytes(t, z, tc.corrupt == "header")
			}
			if tc.setup != nil {
				tc.setup(t, out)
			}
			assert.Error(t, unzipTo(z, out))
		})
	}
}
