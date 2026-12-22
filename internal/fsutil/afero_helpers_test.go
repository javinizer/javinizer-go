package fsutil

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAferoRemoveAll_Nonexistent(t *testing.T) {
	require.NoError(t, AferoRemoveAll(afero.NewMemMapFs(), "/missing"))
}

func runAferoRemoveAllFaultCase(t *testing.T, op string, vanish bool) {
	t.Helper()
	base := afero.NewMemMapFs()
	root := filepath.Join(string(filepath.Separator), "cleanup")
	child, media := filepath.Join(root, "child"), filepath.Join(root, "child", "fixture.txt")
	unrelated := filepath.Join(string(filepath.Separator), "unrelated.txt")
	require.NoError(t, base.MkdirAll(child, 0o755))
	require.NoError(t, afero.WriteFile(base, media, []byte("owned fixture"), 0o644))
	require.NoError(t, afero.WriteFile(base, unrelated, []byte("untouched"), 0o644))
	faults, removed := 0, []string{}
	hit := func(target, name string) error {
		if name != target {
			return nil
		}
		faults++
		if vanish {
			require.NoError(t, base.Remove(name))
			return &os.PathError{Op: op, Path: name, Err: os.ErrNotExist}
		}
		return &os.PathError{Op: op, Path: name, Err: os.ErrPermission}
	}
	fs := &hookFS{Fs: base, remove: func(n string) error { removed = append(removed, n); return base.Remove(n) }}
	switch op {
	case "initial stat", "child stat":
		target := media
		if op == "initial stat" {
			target = root
		}
		fs.stat = func(n string) (os.FileInfo, error) {
			if err := hit(target, n); err != nil {
				return nil, err
			}
			return base.Stat(n)
		}
	case "directory open":
		fs.open = func(n string) (afero.File, error) {
			if err := hit(child, n); err != nil {
				return nil, err
			}
			return base.Open(n)
		}
	case "file remove", "directory remove":
		target := media
		if op == "directory remove" {
			target = child
		}
		fs.remove = func(n string) error {
			removed = append(removed, n)
			if err := hit(target, n); err != nil {
				return err
			}
			return base.Remove(n)
		}
	}
	err := AferoRemoveAll(fs, root)
	require.Equal(t, 1, faults)
	require.Equal(t, []byte("untouched"), mustReadBytes(t, base, unrelated))
	require.NotContains(t, removed, unrelated)
	if vanish {
		require.NoError(t, err)
		_, err = base.Stat(media)
		require.ErrorIs(t, err, os.ErrNotExist)
		_, err = base.Stat(root)
		if op == "file remove" {
			require.NoError(t, err)
			require.NotContains(t, removed, root)
		} else {
			require.ErrorIs(t, err, os.ErrNotExist)
		}
		return
	}
	require.ErrorIs(t, err, os.ErrPermission)
	require.NotContains(t, removed, root)
	_, err = base.Stat(child)
	require.NoError(t, err)
	if op == "directory remove" {
		_, err = base.Stat(media)
		require.ErrorIs(t, err, os.ErrNotExist)
	} else {
		require.Equal(t, []byte("owned fixture"), mustReadBytes(t, base, media))
	}
}

func TestAferoRemoveAll_PermissionFailuresContainCleanup(t *testing.T) {
	for _, op := range []string{"initial stat", "child stat", "directory open", "file remove", "directory remove"} {
		t.Run(op, func(t *testing.T) { runAferoRemoveAllFaultCase(t, op, false) })
	}
}

func TestAferoRemoveAll_ToleratesDisappearance(t *testing.T) {
	for _, op := range []string{"child stat", "file remove", "directory remove"} {
		t.Run(op, func(t *testing.T) { runAferoRemoveAllFaultCase(t, op, true) })
	}
}

func TestTryRemoveEmptyDirLeavesParentsAndNonemptyDirs(t *testing.T) {
	fs, parent := afero.NewOsFs(), t.TempDir()
	child, file := filepath.Join(parent, "child"), filepath.Join(parent, "child", "file")
	require.NoError(t, fs.Mkdir(child, 0o700))
	require.NoError(t, afero.WriteFile(fs, file, []byte("retained"), 0o600))
	require.False(t, TryRemoveEmptyDir(fs, parent) || TryRemoveEmptyDir(fs, child) || TryRemoveEmptyDir(fs, file))
	require.Equal(t, []byte("retained"), mustReadBytes(t, fs, file))
	require.NoError(t, fs.Remove(file))
	require.True(t, TryRemoveEmptyDir(fs, child))
	_, err := fs.Stat(child)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.False(t, TryRemoveEmptyDir(fs, child))
	info, err := fs.Stat(parent)
	require.True(t, err == nil && info.IsDir())
}

func TestHiddenPathHelpers(t *testing.T) {
	assert.Equal(t, filepath.Join("/media", ".jvz.poster.jpg.dlbak.0123456789abcdef.1"), filepath.Clean(HiddenSiblingPath("/media/poster.jpg", ".dlbak.0123456789abcdef.1")))
	assert.Equal(t, ".jvz.poster.jpg.dlbak.0123456789abcdef.1", HiddenSiblingPath("poster.jpg", ".dlbak.0123456789abcdef.1"))
	assert.Equal(t, filepath.Join("/media", ".jvz..hidden.jpg.dlbak.0123456789abcdef.1"), filepath.Clean(HiddenSiblingPath("/media/.hidden.jpg", ".dlbak.0123456789abcdef.1")))
	assert.Equal(t, "poster.jpg", StripHiddenBackupPrefix(".jvz.poster.jpg"))
	assert.Equal(t, ".hidden.jpg", StripHiddenBackupPrefix(".jvz..hidden.jpg"))
	assert.Equal(t, "poster.jpg", StripHiddenBackupPrefix("poster.jpg"))
	assert.Equal(t, ".hidden.jpg", StripHiddenBackupPrefix(".hidden.jpg"))
	assert.Equal(t, filepath.Join("/media", ".poster.jpg.abcd.tmp"), filepath.Clean(HiddenTempPath("/media/poster.jpg", ".abcd.tmp")))
	assert.Equal(t, filepath.Join("/media", ".already.jpg.abcd.tmp"), filepath.Clean(HiddenTempPath("/media/.already.jpg", ".abcd.tmp")))
	assert.Equal(t, ".poster.jpg.abcd.tmp", HiddenTempPath("poster.jpg", ".abcd.tmp"))
	mem := afero.NewMemMapFs()
	SetHiddenAttribute(mem, "/media/.jvz.poster.jpg.dlbak.0123456789abcdef.1")
	ClearHiddenAttribute(mem, "/media/poster.jpg")
	ClearHiddenForDestination(mem, "/media/poster.jpg")
	ClearHiddenForDestination(mem, "/media/.hidden.jpg")
}

func TestNormalizePath_WindowsDriveLetter(t *testing.T) {
	for _, tt := range []struct{ name, input, expected string }{
		{"C: with forward slash", "C:/Users/test", "/Users/test"},
		{"D: with forward slash", "D:/data/files", "/data/files"},
		{"short drive path", "E:/a", "/a"},
	} {
		t.Run(tt.name, func(t *testing.T) { assert.Equal(t, tt.expected, NormalizePath(tt.input)) })
	}
}

func TestProbeProcessLiveness_Mapping(t *testing.T) {
	old := replacementProbePIDAliveAware
	defer func() { replacementProbePIDAliveAware = old }()
	for _, tc := range []struct {
		probe replacementPIDLiveness
		want  ProcessLiveness
	}{
		{replacementPIDAlive, ProcessAlive},
		{replacementPIDDead, ProcessDead},
		{replacementPIDUnprobeable, ProcessUnknown},
	} {
		replacementProbePIDAliveAware = func(int) replacementPIDLiveness { return tc.probe }
		assert.Equal(t, tc.want, ProbeProcessLiveness(123))
	}
	replacementProbePIDAliveAware = old
	assert.Equal(t, ProcessAlive, ProbeProcessLiveness(os.Getpid()))
	assert.NotPanics(t, func() { ProbeProcessStartTime(os.Getpid()) })
}
