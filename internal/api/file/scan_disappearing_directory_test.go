//go:build !windows

package file

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
)

type stubMovieRepo struct {
	database.MovieRepositoryInterface
}
type stubGenreReplacementRepo struct {
	database.GenreReplacementRepositoryInterface
	getMap func(context.Context) (map[string]string, error)
}

func (r *stubGenreReplacementRepo) GetReplacementMap(ctx context.Context) (map[string]string, error) {
	return r.getMap(ctx)
}

func TestScanDirectoryReportsDirectoryMovedAfterValidation(t *testing.T) {
	parent := t.TempDir()
	root, moved := filepath.Join(parent, "source"), filepath.Join(parent, "moved")
	require.NoError(t, os.Mkdir(root, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "ABC-123.mp4"), []byte("source bytes"), 0o600))
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories, cfg.Metadata.GenreReplacement.Enabled = []string{parent}, true
	deps := newTestDepsFromConfig(cfg)
	t.Cleanup(func() { testkit.CleanupTestRuntime(t, deps) })
	deps.Repos.MovieRepo = stubMovieRepo{}
	calls := 0
	deps.Repos.GenreReplacementRepo = &stubGenreReplacementRepo{getMap: func(context.Context) (map[string]string, error) {
		calls++
		require.NoError(t, os.Rename(root, moved))
		return map[string]string{}, nil
	}}
	rec := postJSON(t, newTestRouter(http.MethodPost, "/scan", scanDirectory(testkit.GetTestRuntime(deps))), "/scan", contracts.ScanRequest{Path: root})
	require.Equal(t, 1, calls)
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	errMsg := decodeJSON[contracts.ErrorResponse](t, rec).Error
	require.Contains(t, errMsg, "scan failed:")
	require.Contains(t, errMsg, root)
	require.NotContains(t, rec.Body.String(), `"files":`)
	_, err := os.Stat(root)
	require.ErrorIs(t, err, os.ErrNotExist)
	data, err := os.ReadFile(filepath.Join(moved, "ABC-123.mp4"))
	require.NoError(t, err)
	require.Equal(t, "source bytes", string(data))
}
