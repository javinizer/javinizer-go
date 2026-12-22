//go:build !windows

package file

import (
	"context"
	"encoding/json"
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
	const filename = "ABC-123.mp4"
	require.NoError(t, os.WriteFile(filepath.Join(root, filename), []byte("source bytes"), 0o600))
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{parent}
	cfg.Metadata.GenreReplacement.Enabled = true
	deps := newTestDepsFromConfig(cfg)
	rt := testkit.GetTestRuntime(deps)
	t.Cleanup(func() { testkit.CleanupTestRuntime(t, deps) })
	deps.Repos.MovieRepo = stubMovieRepo{}
	calls := 0
	deps.Repos.GenreReplacementRepo = &stubGenreReplacementRepo{
		getMap: func(context.Context) (map[string]string, error) {
			calls++
			require.NoError(t, os.Rename(root, moved))
			return map[string]string{}, nil
		},
	}

	router := newTestRouter(http.MethodPost, "/scan", scanDirectory(rt))
	rec := postJSON(t, router, "/scan", contracts.ScanRequest{Path: root, Recursive: false})
	require.Equal(t, 1, calls)
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	var response contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	require.Contains(t, response.Error, "scan failed:")
	require.Contains(t, response.Error, root)
	require.NotContains(t, rec.Body.String(), `"files":`)
	_, err := os.Stat(root)
	require.ErrorIs(t, err, os.ErrNotExist)
	data, err := os.ReadFile(filepath.Join(moved, filename))
	require.NoError(t, err)
	require.Equal(t, "source bytes", string(data))
}
