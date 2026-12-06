package scanner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type failingReadDirFs struct {
	afero.Fs
	failDir string
}

type failingReadDirFile struct {
	afero.File
}

func (f *failingReadDirFs) Open(name string) (afero.File, error) {
	if name == f.failDir {
		return nil, errors.New("permission denied")
	}
	return f.Fs.Open(name)
}

func TestScanWithFilter_TraversesNonMatchingSubdirsAndUsesInjectedFs(t *testing.T) {
	fs := afero.NewMemMapFs()
	root, err := filepath.Abs("/library")
	require.NoError(t, err)
	subDir := filepath.Join(root, "2026", "StudioA")
	require.NoError(t, fs.MkdirAll(subDir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(subDir, "IPX-123.mp4"), []byte("video"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(subDir, "SSIS-999.mp4"), []byte("video"), 0o644))

	s := NewScanner(fs, &Config{Extensions: []string{".mp4"}})
	res, err := s.ScanWithFilter(context.Background(), root, 0, "IPX-123")
	require.NoError(t, err)
	require.Len(t, res.Files, 1)
	assert.Equal(t, filepath.Join(subDir, "IPX-123.mp4"), res.Files[0].Path)
	assert.Equal(t, 1, res.SkippedCount)
}

func TestScanWithFilter_RecordsReadDirErrorsAndContinues(t *testing.T) {
	base := afero.NewMemMapFs()
	root, err := filepath.Abs("/root")
	require.NoError(t, err)
	badDir := filepath.Join(root, "bad")
	goodDir := filepath.Join(root, "good")
	require.NoError(t, base.MkdirAll(badDir, 0o755))
	require.NoError(t, base.MkdirAll(goodDir, 0o755))
	require.NoError(t, afero.WriteFile(base, filepath.Join(goodDir, "IPX-123.mp4"), []byte("video"), 0o644))

	fs := &failingReadDirFs{Fs: base, failDir: badDir}
	s := NewScanner(fs, &Config{Extensions: []string{".mp4"}})
	res, err := s.ScanWithFilter(context.Background(), root, 0, "")
	require.NoError(t, err)
	require.Len(t, res.Errors, 1)
	require.Len(t, res.Files, 1)
	assert.Equal(t, "IPX-123.mp4", res.Files[0].Name)
}

func TestScanWithFilter_CancelledContextMidWalk(t *testing.T) {
	fs := afero.NewMemMapFs()
	root, err := filepath.Abs("/root")
	require.NoError(t, err)
	require.NoError(t, fs.MkdirAll(root, 0o755))
	for i := 0; i < 150; i++ {
		require.NoError(t, afero.WriteFile(fs, filepath.Join(root, "f"+string(rune('a'+i%26))+string(rune('0'+i/26))+".mp4"), []byte("v"), 0o644))
	}

	ctx, cancel := context.WithCancel(context.Background())
	lstatCount := 0
	wrap := &cancelOnLstatFs{Fs: fs, onLstat: func() {
		lstatCount++
		if lstatCount >= 101 {
			cancel()
		}
	}}

	s := NewScanner(wrap, &Config{Extensions: []string{".mp4"}})
	res, err := s.ScanWithFilter(ctx, root, 0, "")
	require.NoError(t, err)
	assert.True(t, res.TimedOut)
}

type cancelOnLstatFs struct {
	afero.Fs
	onLstat func()
}

func (c *cancelOnLstatFs) Stat(name string) (os.FileInfo, error) {
	c.onLstat()
	return c.Fs.Stat(name)
}
