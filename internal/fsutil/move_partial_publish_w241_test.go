package fsutil

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMoveFileFs_EXDEVCleanupFailure_PublishCompleted(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/in", 0o755))
	require.NoError(t, afero.WriteFile(base, "/in/movie.mkv", []byte("owner-bytes"), 0o644))
	var failed bool
	fs := &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			if filepath.Clean(oldname) == filepath.Clean("/in/movie.mkv") && filepath.Clean(newname) == filepath.Clean("/out/movie.mkv") {
				return &os.LinkError{Op: "rename", Old: oldname, New: newname, Err: syscall.EXDEV}
			}
			return base.Rename(oldname, newname)
		},
		remove: func(name string) error {
			if !failed {
				if info, err := base.Stat(name); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
					failed = true
					return &os.PathError{Op: "remove", Path: name, Err: syscall.EPERM}
				}
			}
			return base.Remove(name)
		},
	}

	_, err := MoveFileFsDestReplaced(fs, "/in/movie.mkv", "/out/movie.mkv")
	require.Error(t, err)
	require.ErrorIs(t, err, ErrPublishCompleted,
		"the destination was published before the source cleanup failed — the typed ambiguity must ride along")

	dst, derr := afero.ReadFile(base, "/out/movie.mkv")
	require.NoError(t, derr, "the published destination stands")
	assert.Equal(t, []byte("owner-bytes"), dst)
	src, serr := afero.ReadFile(base, "/in/movie.mkv")
	require.NoError(t, serr, "the source is preserved byte-intact (both kept on the ambiguous leg)")
	assert.Equal(t, []byte("owner-bytes"), src)
}

// TestMoveFileFs_PrePublishFailure_NoPublishCompleted pins the disjoint
// class: a rename refusal BEFORE any publication carries NO publish-completed
// marker — callers keep treating it as "destination untouched".
func TestMoveFileFs_PrePublishFailure_NoPublishCompleted(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/in", 0o755))
	require.NoError(t, afero.WriteFile(base, "/in/movie.mkv", []byte("owner-bytes"), 0o644))
	fs := &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			if filepath.Clean(oldname) == filepath.Clean("/in/movie.mkv") && filepath.Clean(newname) == filepath.Clean("/out/movie.mkv") {
				return &os.PathError{Op: "rename", Path: oldname, Err: syscall.EIO}
			}
			return base.Rename(oldname, newname)
		},
	}

	_, err := MoveFileFsDestReplaced(fs, "/in/movie.mkv", "/out/movie.mkv")
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrPublishCompleted, "a pre-publication refusal installed nothing")
	exists, _ := afero.Exists(base, "/out/movie.mkv")
	assert.False(t, exists, "the destination stays absent")
}
