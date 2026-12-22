//go:build windows

package downloader

import (
	"io"
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func TestOpenRestoreSourceWindows_RegularFileReadsThroughReparseOpenedHandle(t *testing.T) {
	backup, want := filepath.Join(t.TempDir(), "poster.jpg.dlbak"), "original bytes"
	mustWriteOS(t, backup, want)
	f, err := openRestoreSourceNoFollow(afero.NewOsFs(), backup)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	got, err := io.ReadAll(f)
	require.True(t, err == nil && string(got) == want)
}

func TestOpenRestoreSourceWindows_SymlinkSwapRefusedOnHandle(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "decoy.bin"), filepath.Join(dir, "poster.jpg.dlbak")
	mustWriteOS(t, target, "decoy")
	mustSymlink(t, target, link)
	f, err := openRestoreSourceNoFollow(afero.NewOsFs(), link)
	require.True(t, f == nil && err != nil)
	require.ErrorIs(t, err, ErrRestoreSourceRefused)
}
