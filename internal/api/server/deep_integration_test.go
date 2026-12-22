package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/worker"
)

func setupFullTestServer(t *testing.T) (*gin.Engine, *core.APIDeps) {
	t.Helper()

	db := setupTestDB(t)
	cfg := config.DefaultConfig(nil, nil)
	cfg.Logging = config.LoggingConfig{Level: "error"}
	cfg.Matching = config.MatchingConfig{RegexEnabled: false}
	cfg.Scrapers = config.ScrapersConfig{Priority: []string{"r18dev", "dmm"}}
	cfg.API = config.APIConfig{
		Security: config.SecurityConfig{
			AllowedOrigins: []string{"http://localhost:8080"},
		},
	}

	deps := &core.APIDeps{
		CoreDeps: &commandutil.CoreDeps{
			ScraperRegistry: scraperutil.NewScraperRegistry(),
			DB:              db,
		},
		ConfigFile: "/tmp/config.yaml",
		Repos:      db.Repositories(),
		JobStore:   worker.NewJobStore(nil, nil, nil, "", nil, nil),
	}
	rt := testkit.GetTestRuntime(deps)
	rt.SetConfig(cfg)
	rt.Runtime = core.NewRuntimeState()
	deps.TokenStore = core.NewTokenStore()

	router := NewServer(rt)
	t.Cleanup(func() { cleanupServerHub(t, deps) })
	return router, deps
}

func TestDeepIntegration_GenreEndpoints(t *testing.T) {
	router, _ := setupFullTestServer(t)
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, "/api/v1/genres", nil)
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
}

func TestDeepIntegration_JobEndpoints(t *testing.T) {
	router, _ := setupFullTestServer(t)
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, "/api/v1/jobs", nil)
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
}

func TestDeepIntegration_EventEndpoints(t *testing.T) {
	router, _ := setupFullTestServer(t)
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, "/api/v1/events", nil)
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
}

func TestDeepIntegration_TokenEndpoints(t *testing.T) {
	router, _ := setupFullTestServer(t)
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, "/api/v1/tokens", nil)
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
}
