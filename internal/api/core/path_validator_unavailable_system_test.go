//go:build !windows

package core

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/apperrors"
)

func TestPathValidatorUnavailableSystemDirectoriesPreserveAccessPolicy(t *testing.T) {
	root := t.TempDir()
	allowed := filepath.Join(root, "media")
	denied := filepath.Join(allowed, "private")
	outside := filepath.Join(root, "outside")
	for _, dir := range []string{allowed, denied, outside} {
		require.NoError(t, os.MkdirAll(dir, 0700))
	}
	orig := evalSymlinksFunc
	t.Cleanup(func() { evalSymlinksFunc = orig })
	failures := make(map[string]int)
	evalSymlinksFunc = func(path string) (string, error) {
		for _, sys := range getDeniedDirectories() {
			if path == sys {
				failures[path]++
				return "", &os.PathError{Op: "lstat", Path: path, Err: os.ErrPermission}
			}
		}
		return orig(path)
	}
	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{allowed}, []string{denied}, false, nil)
	canonical, err := v.ValidateDir(allowed)
	require.NoError(t, err)
	expected, err := orig(allowed)
	require.NoError(t, err)
	require.Equal(t, expected, canonical)
	require.True(t, v.IsDirAllowed(allowed))
	_, err = v.ValidateDir(denied)
	require.ErrorIs(t, err, apperrors.ErrPathInDenylist)
	require.False(t, v.IsDirAllowed(denied))
	_, err = v.ValidateDir(outside)
	require.ErrorIs(t, err, apperrors.ErrPathOutsideAllowed)
	require.False(t, v.IsDirAllowed(outside))
	for _, sys := range getDeniedDirectories() {
		require.GreaterOrEqual(t, failures[sys], 2)
	}
}
