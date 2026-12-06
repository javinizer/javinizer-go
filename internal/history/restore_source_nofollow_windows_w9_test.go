//go:build windows

package history

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func TestOpenRestoreSourceWindowsW9_RegularFileReadsThroughReparseOpenedHandle(t *testing.T) {
	dir := t.TempDir()
	backup := filepath.Join(dir, "poster.jpg.dlbak")
	want := []byte("original bytes")
	require.NoError(t, os.WriteFile(backup, want, 0o600))

	f, err := openRestoreSourceNoFollow(afero.NewOsFs(), backup)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	got, err := io.ReadAll(f)
	require.NoError(t, err)
	require.Equal(t, want, got)
}

func TestOpenRestoreSourceWindowsW9_SymlinkSwapRefusedOnHandle(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "decoy.bin")
	require.NoError(t, os.WriteFile(target, []byte("decoy"), 0o600))
	link := filepath.Join(dir, "poster.jpg.dlbak")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink creation requires privilege/developer mode: %v", err)
	}

	f, err := openRestoreSourceNoFollow(afero.NewOsFs(), link)
	require.Nil(t, f)
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrRestoreSourceRefused), "reparse point must surface the restore-refusal class, got %v", err)
}
