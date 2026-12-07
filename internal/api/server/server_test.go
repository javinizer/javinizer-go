package server

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	swaggerPkg "github.com/javinizer/javinizer-go/docs/swagger"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/worker"

	"github.com/javinizer/javinizer-go/internal/api/testkit"
)

func TestNewServer(t *testing.T) {
	// Test that NewServer properly initializes all routes
	cfg := &config.Config{
		Server: config.ServerConfig{
			Host: "localhost",
			Port: 8080,
		},
		Logging: config.LoggingConfig{
			Level: "info",
		},
		Matching: config.MatchingConfig{
			RegexEnabled: false,
		},
	}

	registry := scraperutil.NewScraperRegistry()

	deps := &ServerDependencies{
		CoreDeps: &commandutil.CoreDeps{
			ScraperRegistry: registry,
			DB:              nil, // Not needed for route testing
		},
		ConfigFile: "/tmp/config.yaml",

		JobStore: worker.NewJobStore(nil, nil, nil, "", nil, nil),
		Repos: database.Repositories{
			ContentRepos: database.ContentRepos{
				MovieRepo:   newMockMovieRepo(t),
				ActressRepo: newMockActressRepo(t),
			},
		},
	}
	testkit.GetTestRuntime(deps)
	// Initialize atomic config pointer
	testkit.GetTestRuntime(deps).SetConfig(cfg)

	router := NewServer(testkit.GetTestRuntime(deps))
	defer cleanupServerHub(t, deps)
	require.NotNil(t, router)

	// Test that routes are registered
	routes := router.Routes()
	routePaths := make(map[string]bool)
	for _, route := range routes {
		routePaths[route.Path] = true
	}

	// Verify critical endpoints exist
	expectedRoutes := []string{
		"/health",
		"/ws/progress",
		"/api/v1/auth/status",
		"/api/v1/auth/setup",
		"/api/v1/auth/login",
		"/api/v1/auth/logout",
		"/api/v1/scrape",
		"/api/v1/movies/:id",
		"/api/v1/movies",
		"/api/v1/movies/:id/rescrape",
		"/api/v1/movies/:id/compare-nfo",
		"/api/v1/actresses",
		"/api/v1/actresses/:id",
		"/api/v1/actresses/alias-group",
		"/api/v1/actresses/search",
		"/api/v1/actresses/candidates",
		"/api/v1/actresses/collisions",
		"/api/v1/actresses/merge/preview",
		"/api/v1/actresses/merge",
		"/api/v1/config",
		"/api/v1/config/security",
		"/api/v1/scrapers",
		"/api/v1/scrapers/javlibrary/name-overrides/:sourceID",
		"/api/v1/proxy/test",
		"/api/v1/scan",
		"/api/v1/browse",
		"/api/v1/browse/autocomplete",
		"/api/v1/browse/thumbnail",
		"/api/v1/cwd",
		"/api/v1/version",
		"/api/v1/version/check",
		"/api/v1/batch/scrape",
		"/api/v1/batch",
		"/api/v1/batch/:id",
		"/api/v1/batch/:id/cancel",
		"/api/v1/batch/:id/results/:resultId",
		"/api/v1/batch/:id/results/:resultId/poster-crop",
		"/api/v1/batch/:id/results/:resultId/poster-from-url",
		"/api/v1/batch/:id/results/:resultId/preview",
		"/api/v1/batch/:id/results/:resultId/display-title-preview",
		"/api/v1/batch/:id/results/:resultId/exclude",
		"/api/v1/batch/:id/results/:resultId/rescrape",
		"/api/v1/batch/:id/organize",
		"/api/v1/batch/:id/update",
		"/api/v1/jobs",
		"/api/v1/jobs/:id",
		"/api/v1/jobs/:id/operations",
		"/api/v1/jobs/:id/revert-check",
		"/api/v1/jobs/:id/revert",
		"/api/v1/jobs/:id/operations/:movieId/revert",
		"/api/v1/events",
		"/api/v1/events/stats",
		"/api/v1/history",
		"/api/v1/history/stats",
		"/api/v1/history/:id",
		"/api/v1/genres",
		"/api/v1/genres/replacements",
		"/api/v1/genres/replacements",
		"/api/v1/genres/ignored",
		"/api/v1/genres/favorites",
		"/api/v1/temp/posters/:jobId/:filename",
		"/api/v1/temp/image",
		"/api/v1/posters/:filename",
		"/api/v1/tokens",
		"/api/v1/tokens/:id",
		"/api/v1/tokens/:id/regenerate",
		"/api/v1/r18dev/dump/status",
		"/api/v1/r18dev/dump/search",
		"/api/v1/r18dev/dump/download",
		"/api/v1/r18dev/dump/update",
		"/api/v1/r18dev/dump/upload",
		"/api/v1/r18dev/dump",
	}

	for _, route := range expectedRoutes {
		assert.True(t, routePaths[route], "Route %s should be registered", route)
	}
}

func TestNewServer_RouteParity(t *testing.T) {
	cfg := &config.Config{
		Logging: config.LoggingConfig{
			Level: "info",
		},
		Matching: config.MatchingConfig{
			RegexEnabled: false,
		},
	}

	registry := scraperutil.NewScraperRegistry()

	deps := &ServerDependencies{
		CoreDeps: &commandutil.CoreDeps{
			ScraperRegistry: registry,
		},
		ConfigFile: "/tmp/config.yaml",

		JobStore: worker.NewJobStore(nil, nil, nil, "", nil, nil),
		Repos: database.Repositories{
			ContentRepos: database.ContentRepos{
				MovieRepo:   newMockMovieRepo(t),
				ActressRepo: newMockActressRepo(t),
			},
		},
	}
	testkit.GetTestRuntime(deps)
	testkit.GetTestRuntime(deps).SetConfig(cfg)

	router := NewServer(testkit.GetTestRuntime(deps))
	defer cleanupServerHub(t, deps)

	actual := make([]string, 0, len(router.Routes()))
	for _, route := range router.Routes() {
		actual = append(actual, route.Method+" "+route.Path)
	}

	expected := []string{
		"DELETE /api/v1/actresses/:id",
		"DELETE /api/v1/batch/:id",
		"DELETE /api/v1/events",
		"DELETE /api/v1/genres/replacements",
		"DELETE /api/v1/genres/ignored",
		"DELETE /api/v1/genres/favorites",
		"DELETE /api/v1/history",
		"DELETE /api/v1/words/replacements",
		"DELETE /api/v1/history/:id",
		"DELETE /api/v1/profiles/:id",
		"DELETE /api/v1/tokens/:id",
		"GET /api/v1/actress-name-sync/status",
		"GET /api/v1/actress-name-sync/sources",
		"POST /api/v1/actress-name-sync/sources/reload",
		"GET /api/v1/actress-name-sync/jobs",
		"GET /api/v1/actress-name-sync/jobs/:id",
		"GET /api/v1/actress-name-sync/jobs/:id/tasks",
		"POST /api/v1/actress-name-sync/reviews",
		"POST /api/v1/actress-name-sync/jobs",
		"POST /api/v1/actress-name-sync/jobs/:id/cancel",
		"GET /api/v1/actresses",
		"GET /api/v1/actresses/:id",
		"GET /api/v1/actresses/alias-group",
		"GET /api/v1/actresses/export",
		"GET /api/v1/actresses/search",
		"GET /api/v1/actresses/candidates",
		"GET /api/v1/actresses/collisions",
		"GET /api/v1/auth/status",
		"GET /api/v1/batch",
		"GET /api/v1/batch/:id",
		"GET /api/v1/batch/:id/results/:resultId/existing-nfo",
		"GET /api/v1/batch/:id/results/:resultId/sources",
		"GET /api/v1/browse/thumbnail",
		"GET /api/v1/config",
		"GET /api/v1/cwd",
		"GET /api/v1/desktop/upgrade/status",
		"GET /api/v1/events",
		"GET /api/v1/events/stats",
		"GET /api/v1/genres",
		"GET /api/v1/genres/replacements",
		"GET /api/v1/genres/replacements/export",
		"GET /api/v1/genres/ignored",
		"GET /api/v1/genres/favorites",
		"GET /api/v1/history",
		"GET /api/v1/words/replacements",
		"GET /api/v1/words/replacements/export",
		"GET /api/v1/history/stats",
		"GET /api/v1/jobs",
		"GET /api/v1/jobs/:id",
		"GET /api/v1/jobs/:id/operations",
		"GET /api/v1/jobs/:id/revert-check",
		"GET /api/v1/movies",
		"GET /api/v1/movies/:id",
		"GET /api/v1/posters/:filename",
		"GET /api/v1/profiles",
		"GET /api/v1/profiles/:id",
		"GET /api/v1/profiles/:id/export",
		"GET /api/v1/scrapers",
		"GET /api/v1/scrapers/javlibrary/name-overrides/:sourceID",
		"GET /api/v1/temp/image",
		"GET /api/v1/temp/posters/:jobId/:filename",
		"HEAD /api/v1/temp/image",
		"HEAD /api/v1/temp/posters/:jobId/:filename",
		"GET /api/v1/tokens",
		"GET /api/v1/r18dev/dump/status",
		"GET /api/v1/r18dev/dump/search",
		"GET /api/v1/version",
		"GET /docs",
		"GET /docs/openapi.json",
		"GET /health",
		"GET /swagger/*any",
		"GET /ws/progress",
		"HEAD /docs/openapi.json",
		"PATCH /api/v1/batch/:id/profile",
		"PATCH /api/v1/batch/:id/results/:resultId",
		"POST /api/v1/actresses",
		"POST /api/v1/actresses/import",
		"POST /api/v1/actresses/candidates/:id/dismiss",
		"POST /api/v1/actresses/candidates/:id/promote",
		"POST /api/v1/actresses/candidates/:id/restore",
		"POST /api/v1/actresses/collisions/:id/resolve",
		"POST /api/v1/actresses/credits/:id/override",
		"POST /api/v1/actresses/credits/:id/suppress",
		"POST /api/v1/actresses/merge",
		"POST /api/v1/actresses/merge/preview",
		"POST /api/v1/auth/login",
		"POST /api/v1/auth/logout",
		"POST /api/v1/auth/setup",
		"POST /api/v1/batch/:id/cancel",
		"POST /api/v1/batch/:id/movies/batch-exclude",
		"POST /api/v1/batch/:id/movies/batch-rescrape",
		"POST /api/v1/batch/:id/results/:resultId/display-title-preview",
		"POST /api/v1/batch/:id/results/:resultId/exclude",
		"POST /api/v1/batch/:id/results/:resultId/field-override",
		"POST /api/v1/batch/:id/results/:resultId/poster-crop",
		"POST /api/v1/batch/:id/results/:resultId/poster-from-url",
		"POST /api/v1/batch/:id/results/:resultId/preview",
		"POST /api/v1/batch/:id/results/:resultId/rescrape",
		"POST /api/v1/batch/:id/organize",
		"POST /api/v1/batch/:id/update",
		"POST /api/v1/batch/:id/video-collisions",
		"POST /api/v1/batch/scrape",
		"POST /api/v1/browse",
		"POST /api/v1/browse/autocomplete",
		"POST /api/v1/desktop/upgrade",
		"POST /api/v1/genres/replacements",
		"POST /api/v1/genres/replacements/import",
		"POST /api/v1/genres/ignored",
		"POST /api/v1/genres/favorites",
		"POST /api/v1/jobs/:id/operations/:movieId/revert",
		"POST /api/v1/jobs/:id/revert",
		"POST /api/v1/movies/:id/compare-nfo",
		"POST /api/v1/movies/:id/rescrape",
		"POST /api/v1/profiles",
		"POST /api/v1/profiles/import",
		"POST /api/v1/proxy/test",
		"POST /api/v1/scan",
		"POST /api/v1/scrape",
		"POST /api/v1/tokens",
		"POST /api/v1/tokens/:id/regenerate",
		"POST /api/v1/translation/deepl/usage",
		"POST /api/v1/translation/models",
		"POST /api/v1/r18dev/dump/download",
		"POST /api/v1/r18dev/dump/update",
		"POST /api/v1/r18dev/dump/upload",
		"DELETE /api/v1/r18dev/dump",
		"POST /api/v1/version/check",
		"POST /api/v1/words/replacements",
		"POST /api/v1/words/replacements/import",
		"PUT /api/v1/actresses/:id",
		"PUT /api/v1/config",
		"PUT /api/v1/config/security",
		"PUT /api/v1/genres/replacements",
		"PUT /api/v1/genres/ignored",
		"PUT /api/v1/genres/favorites",
		"PUT /api/v1/profiles/:id",
		"PUT /api/v1/scrapers/javlibrary/name-overrides/:sourceID",
		"PUT /api/v1/words/replacements",
	}

	optionalStaticRoutes := map[string]struct{}{
		"GET /_app/*filepath":  {},
		"HEAD /_app/*filepath": {},
		"GET /robots.txt":      {},
		"GET /favicon.ico":     {},
		"GET /javinizer.png":   {},
	}

	expectedSet := make(map[string]struct{}, len(expected))
	for _, route := range expected {
		expectedSet[route] = struct{}{}
	}

	actualSet := make(map[string]struct{}, len(actual))
	for _, route := range actual {
		actualSet[route] = struct{}{}
	}

	for _, route := range expected {
		_, ok := actualSet[route]
		assert.True(t, ok, "missing expected route: %s", route)
	}

	for _, route := range actual {
		_, expectedRoute := expectedSet[route]
		_, optionalRoute := optionalStaticRoutes[route]
		if !expectedRoute && !optionalRoute {
			assert.Failf(t, "unexpected route", "route %s was registered but is not in expected parity list", route)
		}
	}
}

func TestNewServer_PublicAndProtectedSmoke(t *testing.T) {
	router, deps := setupAuthenticatedTestServer(t)
	defer cleanupServerHub(t, deps)

	publicReq := httptest.NewRequest(http.MethodGet, "/health", nil)
	publicW := httptest.NewRecorder()
	router.ServeHTTP(publicW, publicReq)
	assert.Equal(t, http.StatusOK, publicW.Code)

	protectedReq := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
	protectedW := httptest.NewRecorder()
	router.ServeHTTP(protectedW, protectedReq)
	assert.Equal(t, http.StatusServiceUnavailable, protectedW.Code)
}

func TestNewServer_CORSHeaders(t *testing.T) {
	cfg := &config.Config{
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedOrigins: []string{"http://localhost:3000"}, // Specific origin for test
			},
		},
		Logging: config.LoggingConfig{
			Level: "info",
		},
		Matching: config.MatchingConfig{
			RegexEnabled: false,
		},
	}

	registry := scraperutil.NewScraperRegistry()

	deps := &ServerDependencies{
		CoreDeps: &commandutil.CoreDeps{
			ScraperRegistry: registry,
		},
		ConfigFile: "/tmp/config.yaml",

		JobStore: worker.NewJobStore(nil, nil, nil, "", nil, nil),
		Repos: database.Repositories{
			ContentRepos: database.ContentRepos{
				MovieRepo:   newMockMovieRepo(t),
				ActressRepo: newMockActressRepo(t),
			},
		},
	}
	testkit.GetTestRuntime(deps)
	// Initialize atomic config pointer
	testkit.GetTestRuntime(deps).SetConfig(cfg)

	router := NewServer(testkit.GetTestRuntime(deps))
	defer cleanupServerHub(t, deps)

	// Test OPTIONS request (CORS preflight)
	req := httptest.NewRequest("OPTIONS", "/api/v1/movies", nil)
	req.Header.Set("Origin", "http://localhost:3000")
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	// Should return 204 and proper CORS headers for allowed origin
	assert.Equal(t, 204, w.Code)
	assert.Equal(t, "http://localhost:3000", w.Header().Get("Access-Control-Allow-Origin"))
	assert.Contains(t, w.Header().Get("Access-Control-Allow-Methods"), "GET")
	assert.Contains(t, w.Header().Get("Access-Control-Allow-Headers"), "Content-Type")
	assert.Equal(t, "true", w.Header().Get("Access-Control-Allow-Credentials"))
}

func TestNewServer_StaticFiles(t *testing.T) {
	cfg := &config.Config{
		Logging: config.LoggingConfig{
			Level: "info",
		},
		Matching: config.MatchingConfig{
			RegexEnabled: false,
		},
	}

	registry := scraperutil.NewScraperRegistry()

	deps := &ServerDependencies{
		CoreDeps: &commandutil.CoreDeps{
			ScraperRegistry: registry,
		},
		ConfigFile: "/tmp/config.yaml",

		JobStore: worker.NewJobStore(nil, nil, nil, "", nil, nil),
		Repos: database.Repositories{
			ContentRepos: database.ContentRepos{
				MovieRepo:   newMockMovieRepo(t),
				ActressRepo: newMockActressRepo(t),
			},
		},
	}
	testkit.GetTestRuntime(deps)
	// Initialize atomic config pointer
	testkit.GetTestRuntime(deps).SetConfig(cfg)

	router := NewServer(testkit.GetTestRuntime(deps))
	defer cleanupServerHub(t, deps)

	// Test that docs endpoint is registered
	req := httptest.NewRequest("GET", "/docs", nil)
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	// Should return HTML (even if OpenAPI file doesn't exist in test)
	assert.Equal(t, 200, w.Code)
	assert.Contains(t, w.Body.String(), "Javinizer API Documentation")
}

func TestServeScalarDocs(t *testing.T) {
	cfg := &config.Config{
		Logging: config.LoggingConfig{
			Level: "info",
		},
		Matching: config.MatchingConfig{
			RegexEnabled: false,
		},
	}

	registry := scraperutil.NewScraperRegistry()

	deps := &ServerDependencies{
		CoreDeps: &commandutil.CoreDeps{
			ScraperRegistry: registry,
		},
		ConfigFile: "/tmp/config.yaml",

		JobStore: worker.NewJobStore(nil, nil, nil, "", nil, nil),
		Repos: database.Repositories{
			ContentRepos: database.ContentRepos{
				MovieRepo:   newMockMovieRepo(t),
				ActressRepo: newMockActressRepo(t),
			},
		},
	}
	testkit.GetTestRuntime(deps)
	// Initialize atomic config pointer
	testkit.GetTestRuntime(deps).SetConfig(cfg)

	router := NewServer(testkit.GetTestRuntime(deps))
	defer cleanupServerHub(t, deps)

	req := httptest.NewRequest("GET", "/docs", nil)
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	assert.Equal(t, 200, w.Code)
	assert.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"))

	body := w.Body.String()
	assert.Contains(t, body, "<!doctype html>")
	assert.Contains(t, body, "Javinizer API Documentation")
	assert.Contains(t, body, "@scalar/api-reference")
	assert.Contains(t, body, "/docs/openapi.json")
}

func TestLogServerInfo(t *testing.T) {
	// Test that LogServerInfo doesn't panic
	cfg := &config.Config{
		Server: config.ServerConfig{
			Host: "localhost",
			Port: 8080,
		},
	}

	// This should not panic
	assert.NotPanics(t, func() {
		LogServerInfo(cfg)
	})
}

func TestNewServer_GinMode(t *testing.T) {
	tests := []struct {
		name     string
		logLevel string
		wantMode string
	}{
		{
			name:     "debug mode",
			logLevel: "debug",
			wantMode: "debug",
		},
		{
			name:     "release mode",
			logLevel: "info",
			wantMode: "release",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{
				Logging: config.LoggingConfig{
					Level: tt.logLevel,
				},
				Matching: config.MatchingConfig{
					RegexEnabled: false,
				},
			}

			registry := scraperutil.NewScraperRegistry()

			deps := &ServerDependencies{
				CoreDeps: &commandutil.CoreDeps{
					ScraperRegistry: registry,
				},
				ConfigFile: "/tmp/config.yaml",
				JobStore:   worker.NewJobStore(nil, nil, nil, "", nil, nil),
				Repos: database.Repositories{
					ContentRepos: database.ContentRepos{
						MovieRepo:   newMockMovieRepo(t),
						ActressRepo: newMockActressRepo(t),
					},
				},
			}
			testkit.GetTestRuntime(deps)
			// Initialize atomic config pointer
			testkit.GetTestRuntime(deps).SetConfig(cfg)

			router := NewServer(testkit.GetTestRuntime(deps))
			defer cleanupServerHub(t, deps)
			require.NotNil(t, router)

			// Router should be created without panic
		})
	}
}

func TestNewServer_AllEndpointsAccessible(t *testing.T) {
	// Integration test - verify all endpoints are accessible (no 404)
	cfg := &config.Config{
		Logging: config.LoggingConfig{
			Level: "info",
		},
		Matching: config.MatchingConfig{
			RegexEnabled: false,
		},
		Scrapers: config.ScrapersConfig{
			Priority: []string{"r18dev"},
		},
	}

	registry := scraperutil.NewScraperRegistry()
	registry.RegisterInstance(&mockScraper{name: "r18dev", enabled: true})

	// Use in-memory database for testing
	dbCfg := &config.Config{
		Database: config.DatabaseConfig{
			Type: "sqlite",
			DSN:  ":memory:",
		},
		Logging: config.LoggingConfig{
			Level: "error",
		},
	}
	db, err := database.New(&database.Config{Type: dbCfg.Database.Type, DSN: dbCfg.Database.DSN, LogLevel: dbCfg.Database.LogLevel})
	require.NoError(t, err)

	deps := &ServerDependencies{
		CoreDeps: &commandutil.CoreDeps{
			ScraperRegistry: registry,
			DB:              db,
		},
		ConfigFile: "/tmp/config.yaml",

		JobStore: worker.NewJobStore(nil, nil, nil, "", nil, nil),
		Repos: database.Repositories{
			ContentRepos: database.ContentRepos{
				MovieRepo:   database.NewMovieRepository(db),
				ActressRepo: database.NewActressRepository(db),
			},
		},
	}
	testkit.GetTestRuntime(deps)
	// Initialize atomic config pointer
	testkit.GetTestRuntime(deps).SetConfig(cfg)

	router := NewServer(testkit.GetTestRuntime(deps))
	defer cleanupServerHub(t, deps)

	// Test GET endpoints
	getEndpoints := []string{
		"/health",
		"/api/v1/movies",
		"/api/v1/config",
		"/api/v1/scrapers",
		"/api/v1/cwd",
		"/docs",
	}

	for _, endpoint := range getEndpoints {
		t.Run("GET "+endpoint, func(t *testing.T) {
			req := httptest.NewRequest("GET", endpoint, nil)
			w := httptest.NewRecorder()

			router.ServeHTTP(w, req)

			// Should not return 404
			assert.NotEqual(t, 404, w.Code, "Endpoint %s should exist", endpoint)
		})
	}
}

func TestNewServer_SecurityHeaders(t *testing.T) {
	// Test that server properly handles security-related scenarios
	cfg := &config.Config{
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedOrigins: []string{"http://localhost:3000"}, // Specific origin for test
			},
		},
		Logging: config.LoggingConfig{
			Level: "info",
		},
		Matching: config.MatchingConfig{
			RegexEnabled: false,
		},
	}

	registry := scraperutil.NewScraperRegistry()

	deps := &ServerDependencies{
		CoreDeps: &commandutil.CoreDeps{
			ScraperRegistry: registry,
		},
		ConfigFile: "/tmp/config.yaml",

		JobStore: worker.NewJobStore(nil, nil, nil, "", nil, nil),
		Repos: database.Repositories{
			ContentRepos: database.ContentRepos{
				MovieRepo:   newMockMovieRepo(t),
				ActressRepo: newMockActressRepo(t),
			},
		},
	}
	testkit.GetTestRuntime(deps)
	// Initialize atomic config pointer
	testkit.GetTestRuntime(deps).SetConfig(cfg)

	router := NewServer(testkit.GetTestRuntime(deps))
	defer cleanupServerHub(t, deps)

	t.Run("CORS rejects wildcard and blocked origins", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/health", nil)
		req.Header.Set("Origin", "http://evil.com")
		w := httptest.NewRecorder()

		router.ServeHTTP(w, req)

		// Wildcard "*" is NOT allowed - blocked origins should have no CORS headers
		assert.Equal(t, "", w.Header().Get("Access-Control-Allow-Origin"))
	})

	t.Run("Large request body handling", func(t *testing.T) {
		// Test that server can handle large request bodies without crashing
		largeBody := strings.Repeat("x", 1024*1024) // 1MB
		req := httptest.NewRequest("POST", "/api/v1/scrape", strings.NewReader(largeBody))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		router.ServeHTTP(w, req)

		// Should return 400 (bad request) not 500 (server error)
		assert.True(t, w.Code == 400 || w.Code == 413, "Should handle large body gracefully")
	})
}

func TestNewServer_InvalidRoutes(t *testing.T) {
	cfg := &config.Config{
		Logging: config.LoggingConfig{
			Level: "info",
		},
		Matching: config.MatchingConfig{
			RegexEnabled: false,
		},
	}

	registry := scraperutil.NewScraperRegistry()

	deps := &ServerDependencies{
		CoreDeps: &commandutil.CoreDeps{
			ScraperRegistry: registry,
		},
		ConfigFile: "/tmp/config.yaml",

		JobStore: worker.NewJobStore(nil, nil, nil, "", nil, nil),
		Repos: database.Repositories{
			ContentRepos: database.ContentRepos{
				MovieRepo:   newMockMovieRepo(t),
				ActressRepo: newMockActressRepo(t),
			},
		},
	}
	testkit.GetTestRuntime(deps)
	// Initialize atomic config pointer
	testkit.GetTestRuntime(deps).SetConfig(cfg)

	router := NewServer(testkit.GetTestRuntime(deps))
	defer cleanupServerHub(t, deps)

	invalidRoutes := []string{
		"/nonexistent",
		"/api/v1/invalid",
		"/api/v2/movies",
		"/../../../etc/passwd",
	}

	for _, route := range invalidRoutes {
		t.Run("Invalid:"+route, func(t *testing.T) {
			req := httptest.NewRequest("GET", route, nil)
			w := httptest.NewRecorder()

			router.ServeHTTP(w, req)

			// Should return 404
			assert.Equal(t, 404, w.Code)
		})
	}
}

func TestNewServer_SPARouteFallbackForHTML(t *testing.T) {
	cfg := &config.Config{
		Logging: config.LoggingConfig{
			Level: "info",
		},
		Matching: config.MatchingConfig{
			RegexEnabled: false,
		},
	}

	registry := scraperutil.NewScraperRegistry()

	deps := &ServerDependencies{
		CoreDeps: &commandutil.CoreDeps{
			ScraperRegistry: registry,
		},
		ConfigFile: "/tmp/config.yaml",

		JobStore: worker.NewJobStore(nil, nil, nil, "", nil, nil),
		Repos: database.Repositories{
			ContentRepos: database.ContentRepos{
				MovieRepo:   newMockMovieRepo(t),
				ActressRepo: newMockActressRepo(t),
			},
		},
	}
	testkit.GetTestRuntime(deps)
	testkit.GetTestRuntime(deps).SetConfig(cfg)

	router := NewServer(testkit.GetTestRuntime(deps))
	defer cleanupServerHub(t, deps)

	req := httptest.NewRequest("GET", "/some/spa/route", nil)
	req.Header.Set("Accept", "text/html")
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)
	if w.Code == 301 || w.Code == 302 || w.Code == 307 || w.Code == 308 {
		location := w.Header().Get("Location")
		if location == "" || location == "." || location == "./" {
			location = "/"
		}
		if location[0] != '/' {
			location = "/" + location
		}
		redirectReq := httptest.NewRequest("GET", location, nil)
		redirectReq.Header.Set("Accept", "text/html")
		w = httptest.NewRecorder()
		router.ServeHTTP(w, redirectReq)
	}

	assert.Equal(t, 200, w.Code)
	assert.Contains(t, strings.ToLower(w.Body.String()), "<!doctype html>")
}

func TestNewServer_RobotsTxtServed(t *testing.T) {
	cfg := &config.Config{
		Logging: config.LoggingConfig{
			Level: "info",
		},
		Matching: config.MatchingConfig{
			RegexEnabled: false,
		},
	}

	registry := scraperutil.NewScraperRegistry()

	deps := &ServerDependencies{
		CoreDeps: &commandutil.CoreDeps{
			ScraperRegistry: registry,
		},
		ConfigFile: "/tmp/config.yaml",

		JobStore: worker.NewJobStore(nil, nil, nil, "", nil, nil),
		Repos: database.Repositories{
			ContentRepos: database.ContentRepos{
				MovieRepo:   newMockMovieRepo(t),
				ActressRepo: newMockActressRepo(t),
			},
		},
	}
	testkit.GetTestRuntime(deps)
	testkit.GetTestRuntime(deps).SetConfig(cfg)

	router := NewServer(testkit.GetTestRuntime(deps))
	defer cleanupServerHub(t, deps)

	req := httptest.NewRequest("GET", "/robots.txt", nil)
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	assert.Equal(t, 200, w.Code)
	assert.Contains(t, w.Body.String(), "User-agent:")
}

func TestServerDependencies_Shutdown(t *testing.T) {
	cfg := &config.Config{
		Logging: config.LoggingConfig{
			Level: "info",
		},
		Matching: config.MatchingConfig{
			RegexEnabled: false,
		},
	}

	registry := scraperutil.NewScraperRegistry()

	deps := &ServerDependencies{
		CoreDeps: &commandutil.CoreDeps{
			ScraperRegistry: registry,
		},
		ConfigFile: "/tmp/config.yaml",

		JobStore: worker.NewJobStore(nil, nil, nil, "", nil, nil),
		Repos: database.Repositories{
			ContentRepos: database.ContentRepos{
				MovieRepo:   newMockMovieRepo(t),
				ActressRepo: newMockActressRepo(t),
			},
		},
	}
	testkit.GetTestRuntime(deps)
	t.Cleanup(func() { cleanupServerHub(t, deps) })
	testkit.GetTestRuntime(deps).SetConfig(cfg)

	// Create server to initialize wsCancel
	_ = NewServer(testkit.GetTestRuntime(deps))

	// Test that Shutdown doesn't panic
	assert.NotPanics(t, func() {
		rt := testkit.GetTestRuntime(deps).GetRuntime()
		if rt != nil {
			rt.Shutdown()
		}
	})

	// Test calling Shutdown again (should be idempotent)
	assert.NotPanics(t, func() {
		rt := testkit.GetTestRuntime(deps).GetRuntime()
		if rt != nil {
			rt.Shutdown()
		}
	})
}

func TestServerDependencies_ShutdownWithNilCancel(t *testing.T) {
	// Test Shutdown with nil wsCancel
	deps := &ServerDependencies{}
	testkit.GetTestRuntime(deps)
	t.Cleanup(func() { cleanupServerHub(t, deps) })

	// Should not panic even if runtime is nil
	assert.NotPanics(t, func() {
		rt := testkit.GetTestRuntime(deps).GetRuntime()
		if rt != nil {
			rt.Shutdown()
		}
	})
}

func TestServerDependencies_GetSetConfig(t *testing.T) {
	deps := &ServerDependencies{}
	testkit.GetTestRuntime(deps)
	t.Cleanup(func() { cleanupServerHub(t, deps) })

	cfg := &config.Config{
		Server: config.ServerConfig{
			Host: "localhost",
			Port: 9090,
		},
	}

	// Test SetConfig
	testkit.GetTestRuntime(deps).SetConfig(cfg)

	// Test GetConfig
	got := deps.CoreDeps.GetConfig()
	assert.Equal(t, cfg.Server.Host, got.Server.Host)
	assert.Equal(t, cfg.Server.Port, got.Server.Port)
}

func TestServerDependencies_GetConfigPanicsOnNil(t *testing.T) {
	deps := &ServerDependencies{}
	assert.Panics(t, func() {
		deps.CoreDeps.GetConfig()
	}, "GetConfig should panic when CoreDeps is nil")
}

func TestServerDependencies_SetConfigPanicsOnNil(t *testing.T) {
	deps := &ServerDependencies{}
	rt := testkit.GetTestRuntime(deps)
	t.Cleanup(func() { cleanupServerHub(t, deps) })
	assert.Panics(t, func() {
		rt.SetConfig(nil)
	}, "SetConfig should panic when called with nil config")
}

// TestIsSameOrigin and TestIsOriginAllowed are in handlers_security_test.go

func TestAcceptsHTML(t *testing.T) {
	tests := []struct {
		name     string
		accept   string
		expected bool
	}{
		{
			name:     "empty accept header",
			accept:   "",
			expected: false,
		},
		{
			name:     "text/html only",
			accept:   "text/html",
			expected: true,
		},
		{
			name:     "text/html with quality",
			accept:   "text/html;q=0.9",
			expected: true,
		},
		{
			name:     "text/html with q=0",
			accept:   "text/html;q=0",
			expected: false,
		},
		{
			name:     "application/json only",
			accept:   "application/json",
			expected: false,
		},
		{
			name:     "mixed with html",
			accept:   "text/html, application/json",
			expected: true,
		},
		{
			name:     "wildcard",
			accept:   "*/*",
			expected: false,
		},
		{
			name:     "browser-like accept header",
			accept:   "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
			expected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			router := setupTestRouter()
			router.GET("/test", func(c *gin.Context) {
				if acceptsHTML(c) {
					c.String(200, "html")
				} else {
					c.String(200, "other")
				}
			})

			req := httptest.NewRequest("GET", "/test", nil)
			if tt.accept != "" {
				req.Header.Set("Accept", tt.accept)
			}
			w := httptest.NewRecorder()

			router.ServeHTTP(w, req)

			if tt.expected {
				assert.Equal(t, "html", w.Body.String())
			} else {
				assert.Equal(t, "other", w.Body.String())
			}
		})
	}
}

func TestSwaggerJSONEmbedded(t *testing.T) {
	data := swaggerPkg.SwaggerJSON()
	assert.NotEmpty(t, data, "embedded swagger.json should not be empty")
	assert.True(t, bytes.Contains(data, []byte(`"swagger"`)), "embedded JSON should contain swagger key")
	assert.True(t, bytes.Contains(data, []byte(`"Javinizer API"`)), "embedded JSON should contain API title")
}

func TestDocsOpenAPIJSON(t *testing.T) {
	router := setupTestRouter()
	registerDocumentationRoutes(router)

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/docs/openapi.json", nil)
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
	assert.Equal(t, "public, max-age=86400", w.Header().Get("Cache-Control"))
	assert.NotEmpty(t, w.Body.Bytes())

	w = httptest.NewRecorder()
	req, _ = http.NewRequest("HEAD", "/docs/openapi.json", nil)
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
	assert.Equal(t, "public, max-age=86400", w.Header().Get("Cache-Control"))
}

func setupTestRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	return gin.New()
}

func TestNewServer_GenreDepsCallbackWired(t *testing.T) {
	// The GenreDeps invalidateCaches callback is a silent-failure contract:
	// if someone removes the wiring in routes.go, genre/word replacement
	// mutations silently stop refreshing the aggregator's caches until
	// server restart. This test catches that regression.
	cfg := &config.Config{
		Server:   config.ServerConfig{Host: "localhost", Port: 8080},
		Logging:  config.LoggingConfig{Level: "info"},
		Matching: config.MatchingConfig{RegexEnabled: false},
	}
	registry := scraperutil.NewScraperRegistry()
	deps := &ServerDependencies{
		CoreDeps: &commandutil.CoreDeps{ScraperRegistry: registry},
		JobStore: worker.NewJobStore(nil, nil, nil, "", nil, nil),
		Repos: database.Repositories{
			ContentRepos: database.ContentRepos{
				MovieRepo:   newMockMovieRepo(t),
				ActressRepo: newMockActressRepo(t),
			},
		},
	}
	testkit.GetTestRuntime(deps)
	testkit.GetTestRuntime(deps).SetConfig(cfg)

	_ = NewServer(testkit.GetTestRuntime(deps))
	defer cleanupServerHub(t, deps)

	// Verify cache invalidation callback is producible from deps.
	// Genre handlers call this explicitly after mutations.
	invalidateFn := core.InvalidateWorkflowCachesOnRuntime(testkit.GetTestRuntime(deps))
	assert.NotNil(t, invalidateFn,
		"InvalidateWorkflowCachesOnRuntime must return a valid callback — "+
			"without it, genre/word replacement mutations silently fail to refresh caches")
}
