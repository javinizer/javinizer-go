//go:build windows

package fsutil_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

func TestReplacementBusyExplicitReleaseSurvivesNativeReader(t *testing.T) {
	fs := afero.NewOsFs()
	dest := filepath.Join(t.TempDir(), "poster.jpg")
	release, token, err := fsutil.AcquireReplacementBusyEx(fs, dest)
	require.NoError(t, err)
	t.Cleanup(release)
	marker := fsutil.ReplacementBusyPath(dest)
	reader, err := os.Open(marker)
	require.NoError(t, err)
	t.Cleanup(func() { _ = reader.Close() })
	_, _, err = fsutil.AcquireReplacementBusyEx(fs, dest)
	require.ErrorIs(t, err, fsutil.ErrReplacementBusy)
	require.ErrorIs(t, os.Rename(marker, marker+".unexpected-move"), windows.ERROR_SHARING_VIOLATION)
	release()
	require.NoError(t, reader.Close())
	succRel, succTok, err := fsutil.AcquireReplacementBusyEx(fs, dest)
	require.NoError(t, err)
	t.Cleanup(succRel)
	require.NotEqual(t, token, succTok)
	release()
	cur, err := os.ReadFile(marker)
	require.NoError(t, err)
	require.Equal(t, succTok, string(cur))
	succRel()
	require.NoFileExists(t, marker)
}
