//go:build linux

package file

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
)

func newBrowseRaceRouter(t *testing.T, root string, hook func(*os.File, []os.DirEntry, error, int)) (*gin.Engine, **os.File, *int) {
	t.Helper()
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{root}
	deps := newTestDepsFromConfig(cfg)
	t.Cleanup(func() { testkit.CleanupTestRuntime(t, deps) })
	var opened *os.File
	reads := 0
	r := newTestRouter(http.MethodPost, "/browse", browseDirectoryWithReadDir(testkit.GetTestRuntime(deps), func(f *os.File, n int) ([]os.DirEntry, error) {
		reads++
		opened = f
		require.Equal(t, -1, n)
		hook(f, nil, nil, reads)
		entries, err := f.ReadDir(n)
		hook(f, entries, err, -reads)
		return entries, err
	}))
	return r, &opened, &reads
}

func assertClosed(t *testing.T, f *os.File) {
	t.Helper()
	_, err := f.Stat()
	require.ErrorIs(t, err, os.ErrClosed)
}

func TestBrowseDirectoryRemovedAfterValidation(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "source")
	require.NoError(t, os.Mkdir(root, 0o700))
	var readErr error
	router, opened, reads := newBrowseRaceRouter(t, parent, func(f *os.File, _ []os.DirEntry, err error, phase int) {
		if phase == 1 {
			require.Equal(t, root, f.Name())
			require.NoError(t, os.Remove(root))
		} else if phase == -1 {
			readErr = err
		}
	})
	w := doBrowse(t, router, root, "")
	require.ErrorIs(t, readErr, os.ErrNotExist)
	require.Equal(t, http.StatusInternalServerError, w.Code)
	require.Equal(t, readErr.Error(), decodeJSON[contracts.ErrorResponse](t, w).Error)
	require.NotContains(t, w.Body.String(), `"items"`)
	assertClosed(t, *opened)
	require.Equal(t, 1, *reads)

	require.NoError(t, os.Mkdir(root, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "recovered.txt"), []byte("safe"), 0o600))
	w = doBrowse(t, router, root, "")
	require.Equal(t, http.StatusOK, w.Code)
	rec := decodeJSON[contracts.BrowseResponse](t, w)
	require.Len(t, rec.Items, 1)
	require.Equal(t, "recovered.txt", rec.Items[0].Name)
	require.Equal(t, root, rec.CurrentPath)
	require.Equal(t, parent, rec.ParentPath)
	assertClosed(t, *opened)
}

func TestBrowseEntryRemovedAfterDirectoryRead(t *testing.T) {
	root := t.TempDir()
	removed, retained := filepath.Join(root, "removed.txt"), filepath.Join(root, "retained.txt")
	require.NoError(t, os.WriteFile(removed, []byte("removed"), 0o600))
	require.NoError(t, os.WriteFile(retained, []byte("retained bytes"), 0o600))
	router, opened, _ := newBrowseRaceRouter(t, root, func(_ *os.File, entries []os.DirEntry, err error, phase int) {
		if phase < 0 {
			require.NoError(t, err)
		}
		if phase == -1 {
			require.Len(t, entries, 2)
			require.NoError(t, os.Remove(removed))
		}
	})
	w := doBrowse(t, router, root, "")
	require.Equal(t, http.StatusOK, w.Code)
	resp := decodeJSON[contracts.BrowseResponse](t, w)
	require.Len(t, resp.Items, 1)
	require.Equal(t, "retained.txt", resp.Items[0].Name)
	require.Equal(t, retained, resp.Items[0].Path)
	require.False(t, resp.Items[0].IsDir)
	require.EqualValues(t, len("retained bytes"), resp.Items[0].Size)
	assertClosed(t, *opened)
	data, err := os.ReadFile(retained)
	require.NoError(t, err)
	require.Equal(t, "retained bytes", string(data))

	require.NoError(t, os.WriteFile(removed, []byte("replacement"), 0o600))
	w = doBrowse(t, router, root, "")
	require.Equal(t, http.StatusOK, w.Code)
	require.Len(t, decodeJSON[contracts.BrowseResponse](t, w).Items, 2)
	assertClosed(t, *opened)
}
