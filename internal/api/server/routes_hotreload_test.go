package server

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
)

func TestAPIRoutesReflectHotReloadedAllowRevertAndAllowedDirs(t *testing.T) {
	dir := t.TempDir()
	nfoPath := filepath.Join(dir, "ABC-001.nfo")
	require.NoError(t, os.WriteFile(nfoPath, []byte("<movie><title>Test</title></movie>"), 0o600))

	cfg := config.DefaultConfig(nil, nil)
	cfg.System.VersionCheckEnabled = false
	cfg.System.TempDir = t.TempDir()
	cfg.Output.Operation.AllowRevert = false
	cfg.API.Security.AllowedDirectories = nil

	deps := testkit.CreateTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	router := gin.New()
	registerAPIV1Routes(router, rt)

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/jobs/missing-job/revert-check", nil))
	assert.Equal(t, http.StatusForbidden, w.Code)

	body := []byte(`{"nfo_path":` + `"` + filepath.ToSlash(nfoPath) + `"` + `}`)
	w = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/movies/ABC-001/compare-nfo", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)

	reloaded := cfg.Clone()
	reloaded.Output.Operation.AllowRevert = true
	reloaded.API.Security.AllowedDirectories = []string{dir}
	rt.SetConfig(reloaded)

	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/jobs/missing-job/revert-check", nil))
	assert.Equal(t, http.StatusNotFound, w.Code, "hot-reloaded AllowRevert=true must take effect without re-registering routes")

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/movies/ABC-001/compare-nfo", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	assert.NotEqual(t, http.StatusForbidden, w.Code, "hot-reloaded AllowedDirectories must take effect without re-registering routes")
}
