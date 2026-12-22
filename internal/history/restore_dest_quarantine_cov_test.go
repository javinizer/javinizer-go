package history

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func TestRestoredDestQuarantine_DevInodeMismatchRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX dev/inode identity")
	}
	dir := t.TempDir()
	dest := filepath.Join(dir, "poster.jpg")
	require.NoError(t, os.WriteFile(dest, []byte("abcdefghij"), 0o644))
	pubInfo, err := os.Lstat(dest)
	require.NoError(t, err)

	other := filepath.Join(dir, "other.jpg")
	require.NoError(t, os.WriteFile(other, []byte("KLMNOPQRST"), 0o644))
	require.NoError(t, os.Chtimes(other, pubInfo.ModTime(), pubInfo.ModTime()))
	require.NoError(t, os.Rename(other, dest))

	err = removeRestoredDestQuarantined(afero.NewOsFs(), dest, "w35", restoredDestIdentityFrom(pubInfo))
	require.Error(t, err)
	require.Contains(t, err.Error(), "dev/inode mismatch")
}
