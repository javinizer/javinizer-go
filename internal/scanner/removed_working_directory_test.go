package scanner

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func TestScannerRelativePathsAfterWorkingDirectoryRemoved(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux removed-working-directory contract")
	}
	originalWD, err := os.Getwd()
	require.NoError(t, err)
	originalPWD, hadPWD := os.LookupEnv("PWD")
	parent := t.TempDir()
	emptyChild := filepath.Join(parent, "empty-cwd")
	media := filepath.Join(parent, "media")
	require.NoError(t, os.Mkdir(emptyChild, 0o700))
	require.NoError(t, os.Mkdir(media, 0o700))
	video, control := filepath.Join(media, "video.mp4"), filepath.Join(media, "notes.txt")
	require.NoError(t, os.WriteFile(video, []byte("owned video"), 0o600))
	require.NoError(t, os.WriteFile(control, []byte("sentinel"), 0o600))
	vInfo, err := os.Stat(video)
	require.NoError(t, err)
	want := models.FileMatchInfo{Path: video, Name: "video.mp4", Extension: ".mp4", Size: vInfo.Size(), ModTime: vInfo.ModTime()}
	s := NewScanner(afero.NewOsFs(), &Config{Extensions: []string{".mp4"}})

	assertScans := func(t *testing.T, dir, file string) {
		t.Helper()
		res, err := s.ScanWithLimits(t.Context(), dir, 0)
		require.NoError(t, err)
		require.Equal(t, []models.FileMatchInfo{want}, res.Files)
		require.Equal(t, []string{control}, res.Skipped)
		require.Equal(t, 2, res.TotalScanned)
		res, err = s.ScanSingle(file)
		require.NoError(t, err)
		require.Equal(t, []models.FileMatchInfo{want}, res.Files)
	}
	assertRestored := func() {
		t.Helper()
		wd, err := os.Getwd()
		require.NoError(t, err)
		require.Equal(t, originalWD, wd)
		pwd, ok := os.LookupEnv("PWD")
		require.Equal(t, hadPWD, ok)
		require.Equal(t, originalPWD, pwd)
	}

	t.Run("unavailable cwd rejects relative paths", func(t *testing.T) {
		t.Chdir(emptyChild)
		require.NoError(t, os.Remove(emptyChild))
		_, err := s.ScanWithLimits(t.Context(), "media", 0)
		require.ErrorIs(t, err, os.ErrNotExist)
		_, err = s.ScanSingle(filepath.Join("media", "video.mp4"))
		require.ErrorIs(t, err, os.ErrNotExist)
		assertScans(t, media, video)
	})
	assertRestored()
	t.Run("relative scans recover", func(t *testing.T) {
		t.Chdir(parent)
		assertScans(t, "media", filepath.Join("media", "video.mp4"))
	})
	assertRestored()
	require.NoDirExists(t, emptyChild)
}
