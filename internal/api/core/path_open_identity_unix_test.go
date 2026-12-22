//go:build unix || darwin || linux || freebsd || netbsd || openbsd

package core

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/apperrors"
)

func TestFileIdentityRejectsUnsupportedMetadataAndClosedDescriptor(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/file", []byte("data"), 0600))
	info, err := fs.Stat("/file")
	require.NoError(t, err)
	id, err := getFileIdentity(info)
	require.ErrorIs(t, err, apperrors.ErrInodeExtraction)
	require.Equal(t, fileIdentity{}, id)
	file, err := os.CreateTemp(t.TempDir(), "identity")
	require.NoError(t, err)
	require.NoError(t, file.Close())
	id, err = getFileIdentityFromFd(file)
	require.ErrorIs(t, err, os.ErrClosed)
	require.Equal(t, fileIdentity{}, id)
}

func TestExpandHomeDirUnavailableHomePreservesInput(t *testing.T) {
	t.Setenv("HOME", "")
	require.Equal(t, "~", ExpandHomeDir("~"))
	require.Equal(t, "~/movie", ExpandHomeDir("~/movie"))
}

func TestOpenValidatedDirectoryRejectsReplacement(t *testing.T) {
	root := t.TempDir()
	dir, repl := filepath.Join(root, "validated"), filepath.Join(root, "replacement")
	require.NoError(t, os.Mkdir(dir, 0700))
	require.NoError(t, os.Mkdir(repl, 0700))
	info, err := os.Stat(dir)
	require.NoError(t, err)
	_, err = getFileIdentity(info)
	require.NoError(t, err)
	var opened *os.File
	f, path, err := openValidatedDirectory(dir, os.Stat, func(p string) (*os.File, error) {
		require.NoError(t, os.Rename(dir, filepath.Join(root, "original")))
		require.NoError(t, os.Rename(repl, dir))
		var e error
		opened, e = os.Open(p)
		if opened != nil {
			t.Cleanup(func() { _ = opened.Close() })
		}
		return opened, e
	})
	require.Nil(t, f)
	require.Empty(t, path)
	require.ErrorIs(t, err, apperrors.ErrInodeMismatch)
	var pathErr *apperrors.PathError
	require.ErrorAs(t, err, &pathErr)
	require.Equal(t, dir, pathErr.Path)
	_, err = opened.Stat()
	require.ErrorIs(t, err, os.ErrClosed)
}
