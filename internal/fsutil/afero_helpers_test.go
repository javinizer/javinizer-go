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

func TestAferoRemoveAll_PermissionFailuresContainCleanup(t *testing.T) {
	for _, op := range []string{"initial stat", "child stat", "directory open", "file remove", "directory remove"} {
		t.Run(op, func(t *testing.T) {
			base := afero.NewMemMapFs()
			root := filepath.Join(string(filepath.Separator), "cleanup")
			child := filepath.Join(root, "child")
			media := filepath.Join(child, "fixture.txt")
			unrelated := filepath.Join(string(filepath.Separator), "unrelated.txt")
			require.NoError(t, base.MkdirAll(child, 0o755))
			require.NoError(t, afero.WriteFile(base, media, []byte("owned fixture"), 0o644))
			require.NoError(t, afero.WriteFile(base, unrelated, []byte("untouched"), 0o644))
			faults := 0
			var removed []string
			deny := func(target string) func(string) error {
				return func(name string) error {
					if name == target {
						faults++
						return &os.PathError{Op: op, Path: name, Err: os.ErrPermission}
					}
					return nil
				}
			}
			fs := &hookFS{Fs: base}
			switch op {
			case "initial stat":
				d := deny(root)
				fs.stat = func(n string) (os.FileInfo, error) {
					if err := d(n); err != nil {
						return nil, err
					}
					return base.Stat(n)
				}
			case "child stat":
				d := deny(media)
				fs.stat = func(n string) (os.FileInfo, error) {
					if err := d(n); err != nil {
						return nil, err
					}
					return base.Stat(n)
				}
			case "directory open":
				d := deny(child)
				fs.open = func(n string) (afero.File, error) {
					if err := d(n); err != nil {
						return nil, err
					}
					return base.Open(n)
				}
			case "file remove":
				d := deny(media)
				fs.remove = func(n string) error {
					removed = append(removed, n)
					if err := d(n); err != nil {
						return err
					}
					return base.Remove(n)
				}
			case "directory remove":
				d := deny(child)
				fs.remove = func(n string) error {
					removed = append(removed, n)
					if err := d(n); err != nil {
						return err
					}
					return base.Remove(n)
				}
			}
			if fs.remove == nil {
				fs.remove = func(n string) error { removed = append(removed, n); return base.Remove(n) }
			}
			require.ErrorIs(t, AferoRemoveAll(fs, root), os.ErrPermission)
			require.Equal(t, 1, faults)
			require.NotContains(t, removed, root)
			_, err := base.Stat(child)
			require.NoError(t, err)
			if op == "directory remove" {
				_, err = base.Stat(media)
				require.ErrorIs(t, err, os.ErrNotExist)
			} else {
				require.Equal(t, []byte("owned fixture"), mustReadBytes(t, base, media))
			}
			require.Equal(t, []byte("untouched"), mustReadBytes(t, base, unrelated))
			require.NotContains(t, removed, unrelated)
		})
	}
}

func TestAferoRemoveAll_ToleratesDisappearance(t *testing.T) {
	for _, op := range []string{"child stat", "file remove", "directory remove"} {
		t.Run(op, func(t *testing.T) {
			base := afero.NewMemMapFs()
			root := filepath.Join(string(filepath.Separator), "cleanup")
			child := filepath.Join(root, "child")
			media := filepath.Join(child, "fixture.txt")
			unrelated := filepath.Join(string(filepath.Separator), "unrelated.txt")
			require.NoError(t, base.MkdirAll(child, 0o755))
			require.NoError(t, afero.WriteFile(base, media, []byte("owned fixture"), 0o644))
			require.NoError(t, afero.WriteFile(base, unrelated, []byte("untouched"), 0o644))
			faults := 0
			var removed []string
			disappear := func(target, name string) error {
				if name != target {
					return nil
				}
				faults++
				require.NoError(t, base.Remove(name))
				return &os.PathError{Op: op, Path: name, Err: os.ErrNotExist}
			}
			fs := &hookFS{Fs: base, remove: func(n string) error { removed = append(removed, n); return base.Remove(n) }}
			switch op {
			case "child stat":
				fs.stat = func(n string) (os.FileInfo, error) {
					if err := disappear(media, n); err != nil {
						return nil, err
					}
					return base.Stat(n)
				}
			case "file remove":
				fs.remove = func(n string) error {
					removed = append(removed, n)
					if err := disappear(media, n); err != nil {
						return err
					}
					return base.Remove(n)
				}
			case "directory remove":
				fs.remove = func(n string) error {
					removed = append(removed, n)
					if err := disappear(child, n); err != nil {
						return err
					}
					return base.Remove(n)
				}
			}
			require.NoError(t, AferoRemoveAll(fs, root))
			require.Equal(t, 1, faults)
			_, err := base.Stat(media)
			require.ErrorIs(t, err, os.ErrNotExist)
			_, err = base.Stat(root)
			if op == "file remove" {
				require.NoError(t, err)
				require.NotContains(t, removed, root)
			} else {
				require.ErrorIs(t, err, os.ErrNotExist)
			}
			require.Equal(t, []byte("untouched"), mustReadBytes(t, base, unrelated))
			require.NotContains(t, removed, unrelated)
		})
	}
}

func TestTryRemoveEmptyDirLeavesParentsAndNonemptyDirs(t *testing.T) {
	fs := afero.NewOsFs()
	parent := t.TempDir()
	child, file := filepath.Join(parent, "child"), filepath.Join(parent, "child", "file")
	require.NoError(t, fs.Mkdir(child, 0o700))
	require.NoError(t, afero.WriteFile(fs, file, []byte("retained"), 0o600))
	require.False(t, TryRemoveEmptyDir(fs, parent))
	require.False(t, TryRemoveEmptyDir(fs, child))
	require.False(t, TryRemoveEmptyDir(fs, file))
	require.Equal(t, []byte("retained"), mustReadBytes(t, fs, file))
	require.NoError(t, fs.Remove(file))
	require.True(t, TryRemoveEmptyDir(fs, child))
	_, err := fs.Stat(child)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.False(t, TryRemoveEmptyDir(fs, child))
	info, err := fs.Stat(parent)
	require.NoError(t, err)
	require.True(t, info.IsDir())
}

func TestHiddenPathHelpers(t *testing.T) {
	assert.Equal(t, filepath.Join("/media", ".jvz.poster.jpg.dlbak.0123456789abcdef.1"),
		filepath.Clean(HiddenSiblingPath("/media/poster.jpg", ".dlbak.0123456789abcdef.1")))
	assert.Equal(t, ".jvz.poster.jpg.dlbak.0123456789abcdef.1",
		HiddenSiblingPath("poster.jpg", ".dlbak.0123456789abcdef.1"))
	assert.Equal(t, filepath.Join("/media", ".jvz..hidden.jpg.dlbak.0123456789abcdef.1"),
		filepath.Clean(HiddenSiblingPath("/media/.hidden.jpg", ".dlbak.0123456789abcdef.1")))
	assert.Equal(t, "poster.jpg", StripHiddenBackupPrefix(".jvz.poster.jpg"))
	assert.Equal(t, ".hidden.jpg", StripHiddenBackupPrefix(".jvz..hidden.jpg"))
	assert.Equal(t, "poster.jpg", StripHiddenBackupPrefix("poster.jpg"))
	assert.Equal(t, ".hidden.jpg", StripHiddenBackupPrefix(".hidden.jpg"))
	assert.Equal(t, filepath.Join("/media", ".poster.jpg.abcd.tmp"),
		filepath.Clean(HiddenTempPath("/media/poster.jpg", ".abcd.tmp")))
	assert.Equal(t, filepath.Join("/media", ".already.jpg.abcd.tmp"),
		filepath.Clean(HiddenTempPath("/media/.already.jpg", ".abcd.tmp")))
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
}

func TestProbeProcess_WrappersAgainstSelf(t *testing.T) {
	assert.Equal(t, ProcessAlive, ProbeProcessLiveness(os.Getpid()))
	assert.NotPanics(t, func() { ProbeProcessStartTime(os.Getpid()) })
}
