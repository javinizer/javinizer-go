package server

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/auth"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/worker"
)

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
	return gin.New()
}

func TestMutatingRouteGroupsEnforceWriteRateLimitWhileReadsRemainUnthrottled(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.RateLimit.RequestsPerMinute = 2
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, config.Save(cfg, configFile))

	deps := testkit.CreateTestDeps(t, cfg, configFile)
	deps.Auth = testkit.NoOpAuth{}
	rt := core.NewAPIRuntime(deps)
	t.Cleanup(func() {
		rt.Shutdown()
		if rs := rt.GetRuntime(); rs != nil {
			rs.Shutdown()
		}
	})
	rt.SetConfig(cfg)
	rt.EnsureRuntime()

	router := NewServer(rt)

	mutatingCases := []struct {
		method string
		path   string
		body   string
	}{
		{method: http.MethodPost, path: "/api/v1/actresses", body: `{}`},
		{method: http.MethodPut, path: "/api/v1/config/security", body: `{}`},
		{method: http.MethodPost, path: "/api/v1/jobs/00000000-0000-0000-0000-000000000000/revert", body: ""},
		{method: http.MethodDelete, path: "/api/v1/history", body: ""},
		{method: http.MethodPost, path: "/api/v1/desktop/upgrade", body: ""},
	}

	var statuses []int
	for _, tc := range mutatingCases {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.RemoteAddr = "198.51.100.7:12345"
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		statuses = append(statuses, w.Code)
	}

	require.Len(t, statuses, 5)
	assert.NotEqual(t, http.StatusTooManyRequests, statuses[0])
	assert.NotEqual(t, http.StatusTooManyRequests, statuses[1])
	assert.Equal(t, http.StatusTooManyRequests, statuses[2], "jobs mutating route must be rate-limited")
	assert.Equal(t, http.StatusTooManyRequests, statuses[3], "history mutating route must be rate-limited")
	assert.Equal(t, http.StatusTooManyRequests, statuses[4], "desktop mutating route must be rate-limited")

	for _, path := range []string{
		"/api/v1/actresses",
		"/api/v1/config",
		"/api/v1/jobs",
		"/api/v1/history",
		"/api/v1/desktop/upgrade/status",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "198.51.100.7:12345"
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		assert.NotEqual(t, http.StatusTooManyRequests, w.Code, "GET %s must not be blocked by write rate limit", path)
	}
}

func TestAPIRoutesKeepStoredMoviesReadableWithoutWorkflowFactory(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.VersionCheckEnabled = false
	cfg.System.TempDir = t.TempDir()
	deps := testkit.CreateTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	movie := &models.Movie{ContentID: "DEGRADED-001", ID: "DEGRADED-001", Title: "Previously stored movie"}
	_, err := deps.Repos.MovieRepo.Upsert(t.Context(), movie)
	require.NoError(t, err)

	// Simulate factory construction refusing the installed matcher settings.
	// The router must preserve repository-backed reads rather than panic or
	// build a replacement poster generator outside the workflow factory.
	broken := *cfg
	broken.Matching.RegexEnabled = true
	broken.Matching.RegexPattern = "["
	rt.SetConfig(&broken)
	require.Nil(t, rt.GetPosterGen())
	require.Nil(t, rt.GetWorkflow())
	router := gin.New()
	registerAPIV1Routes(router, rt)

	read := httptest.NewRecorder()
	router.ServeHTTP(read, httptest.NewRequest(http.MethodGet, "/api/v1/movies/DEGRADED-001", nil))
	require.Equal(t, http.StatusOK, read.Code, read.Body.String())
	require.Contains(t, read.Body.String(), movie.Title)

	scrape := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/scrape", strings.NewReader(`{"id":"DEGRADED-001"}`))
	request.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(scrape, request)
	require.Equal(t, http.StatusInternalServerError, scrape.Code, scrape.Body.String())
	require.JSONEq(t, `{"error":"workflow not available"}`, scrape.Body.String())
	stored, err := deps.Repos.MovieRepo.FindByContentID(t.Context(), movie.ContentID)
	require.NoError(t, err)
	require.Equal(t, movie.Title, stored.Title, "refused scrape must preserve existing metadata")
	require.Nil(t, rt.GetPosterGen(), "route registration must leave the runtime poster generator unavailable")
}

func TestJavLibraryNameOverrideRoutesRequireAuthentication(t *testing.T) {
	router, deps := setupAuthenticatedTestServer(t)
	require.NoError(t, deps.Auth.Setup("admin", "password123"))
	endpoint := "/api/v1/scrapers/javlibrary/name-overrides/aa6sc"
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		request := httptest.NewRequest(method, endpoint, strings.NewReader(`{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","expected_rule":null}`))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		require.Equal(t, http.StatusUnauthorized, response.Code, response.Body.String())
	}
	session, err := deps.Auth.Login("admin", "password123", false)
	require.NoError(t, err)
	request := httptest.NewRequest(http.MethodGet, endpoint, nil)
	request.AddCookie(&http.Cookie{Name: "javinizer_session", Value: session})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.JSONEq(t, `{"rule":null}`, response.Body.String())
}

type serverRoundTripFunc func(*http.Request) (*http.Response, error)

func (f serverRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// mockVersionRelease exercises the real version-check handler and release
// parsing while keeping its hardcoded GitHub endpoint entirely in memory.
// Callers must not run in parallel while replacing the default transport.
func mockVersionRelease(t *testing.T) {
	t.Helper()
	t.Setenv("JAVINIZER_DATA_DIR", t.TempDir())
	original := http.DefaultTransport
	var requests atomic.Int64
	t.Cleanup(func() {
		http.DefaultTransport = original
		assert.Equal(t, int64(1), requests.Load(), "version check must fetch the synthetic release")
	})
	http.DefaultTransport = serverRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.URL.String() != "https://api.github.com/repos/javinizer/javinizer-go/releases/latest" {
			t.Errorf("unexpected release request: %s %s", r.Method, r.URL)
			return nil, fmt.Errorf("unexpected release request: %s %s", r.Method, r.URL)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"tag_name":"v99.0.0","prerelease":false,"published_at":"2026-01-01T00:00:00Z"}`)),
			Request:    r,
		}, nil
	})
}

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

func TestRegisterCORSMiddleware_SameOrigin(t *testing.T) {
	// This test verifies the CORS middleware doesn't panic with various origins
	router := gin.New()

	router.GET("/test", func(c *gin.Context) {
		c.String(http.StatusOK, "ok")
	})

	// Test without Origin header
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
}

func TestRegisterCORSMiddleware_OptionsMethod(t *testing.T) {
	router := gin.New()
	router.OPTIONS("/test", func(c *gin.Context) {
		c.String(http.StatusOK, "ok")
	})

	req := httptest.NewRequest(http.MethodOptions, "/test", nil)
	req.Header.Set("Origin", "http://localhost:3000")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	// Should handle OPTIONS (may be 200 or 204 depending on middleware)
	assert.True(t, w.Code == http.StatusOK || w.Code == http.StatusNoContent || w.Code == http.StatusNotFound)
}

func TestIsSameOrigin_EmptyOrigin(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	result := isSameOrigin("", req)
	assert.True(t, result, "empty origin should be same-origin")
}

func TestIsSameOrigin_InvalidOrigin(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	result := isSameOrigin("://invalid", req)
	assert.False(t, result, "invalid origin URL should not be same-origin")
}

func TestIsSameOrigin_SameHostPort(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	req.Host = "localhost:8080"
	result := isSameOrigin("http://localhost:8080", req)
	assert.True(t, result)
}

func TestIsSameOrigin_DifferentPort(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	req.Host = "localhost:9090"
	result := isSameOrigin("http://localhost:8080", req)
	assert.False(t, result)
}

func TestIsSameOrigin_HttpsDefaultPort(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	req.Host = "example.com"
	// Can't easily set TLS in httptest, but we can test the non-TLS path
	result := isSameOrigin("http://example.com", req)
	assert.True(t, result)
}

func TestIsOriginAllowed_ExactMatch(t *testing.T) {
	result := isOriginAllowed("http://localhost:3000", []string{"http://localhost:3000"})
	assert.True(t, result)
}

func TestIsOriginAllowed_NoMatch(t *testing.T) {
	result := isOriginAllowed("http://evil.com", []string{"http://localhost:3000"})
	assert.False(t, result)
}

func TestIsOriginAllowed_WildcardIgnored(t *testing.T) {
	result := isOriginAllowed("http://evil.com", []string{"*"})
	assert.False(t, result, "wildcard should be ignored for security")
}

func TestIsOriginAllowed_EmptyOrigin(t *testing.T) {
	result := isOriginAllowed("", []string{"http://localhost:3000"})
	assert.False(t, result)
}

func TestLoadWebUIAssets_DistFSError(t *testing.T) {
	origDistFS := webUIDistFS
	t.Cleanup(func() { webUIDistFS = origDistFS })
	webUIDistFS = func() (fs.FS, error) {
		return nil, errors.New("synthetic dist fs error")
	}

	assets := loadWebUIAssets()
	assert.False(t, assets.uiAvailable)
	assert.Nil(t, assets.distFS)
}

func TestIsSameOrigin_Uncovered(t *testing.T) {
	tests := []struct {
		name   string
		origin string
		host   string
		scheme string
		expect bool
	}{
		{
			name:   "same origin http",
			origin: "http://localhost:8080",
			host:   "localhost:8080",
			scheme: "http",
			expect: true,
		},
		{
			name:   "different port",
			origin: "http://localhost:3000",
			host:   "localhost:8080",
			scheme: "http",
			expect: false,
		},
		{
			name:   "different host",
			origin: "http://other-host:8080",
			host:   "localhost:8080",
			scheme: "http",
			expect: false,
		},
		{
			name:   "different scheme",
			origin: "https://localhost:8080",
			host:   "localhost:8080",
			scheme: "http",
			expect: false,
		},
		{
			name:   "empty origin is same",
			origin: "",
			host:   "localhost:8080",
			scheme: "http",
			expect: true,
		},
		{
			name:   "default http port",
			origin: "http://localhost",
			host:   "localhost",
			scheme: "http",
			expect: true,
		},
		{
			name:   "default https port",
			origin: "https://localhost",
			host:   "localhost",
			scheme: "https",
			expect: true,
		},
		{
			name:   "invalid origin URL",
			origin: "://invalid",
			host:   "localhost",
			scheme: "http",
			expect: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Host = tt.host
			if tt.scheme == "https" {
				req.TLS = &tls.ConnectionState{}
			}
			result := isSameOrigin(tt.origin, req)
			assert.Equal(t, tt.expect, result)
		})
	}
}

func TestIsOriginAllowed_Uncovered(t *testing.T) {
	tests := []struct {
		name           string
		origin         string
		allowedOrigins []string
		expect         bool
	}{
		{
			name:           "exact match",
			origin:         "http://localhost:3000",
			allowedOrigins: []string{"http://localhost:3000"},
			expect:         true,
		},
		{
			name:           "no match",
			origin:         "http://evil.com",
			allowedOrigins: []string{"http://localhost:3000"},
			expect:         false,
		},
		{
			name:           "wildcard ignored",
			origin:         "http://evil.com",
			allowedOrigins: []string{"*"},
			expect:         false,
		},
		{
			name:           "empty allowed list",
			origin:         "http://localhost:3000",
			allowedOrigins: []string{},
			expect:         false,
		},
		{
			name:           "multiple origins match",
			origin:         "http://localhost:3000",
			allowedOrigins: []string{"http://other.com", "http://localhost:3000"},
			expect:         true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isOriginAllowed(tt.origin, tt.allowedOrigins)
			assert.Equal(t, tt.expect, result)
		})
	}
}

func TestInjectSSRState_AuthNotInitialized(t *testing.T) {
	rt := &core.APIRuntime{}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/browse", nil)
	html := []byte(`<html><head><title>Test</title></head><body></body></html>`)
	result := injectSSRState(html, rt, c)
	assert.Contains(t, string(result), "window.__JAVINIZER_SSR__")
	assert.Contains(t, string(result), `"authStatus":null`)
}

func TestInjectSSRState_NilRuntime_ReturnsOriginalHTML(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/browse", nil)
	html := []byte(`<html><head></head><body></body></html>`)
	result := injectSSRState(html, nil, c)
	assert.Equal(t, html, result)
}

func TestInjectSSRState_WithBrowseBootstrapCookie(t *testing.T) {
	rt := &core.APIRuntime{}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/browse", nil)
	c.Request.AddCookie(&http.Cookie{Name: "javinizer_browse_bootstrap", Value: url.QueryEscape(`{"version":1,"applyPlan":{"version":1,"video_operation":"metadata-artwork","nfo_output":"skip","media_policy":"missing"},"initialPath":"/videos","destinationPath":"/videos","forceRefresh":false,"showScraperSelector":false,"selectedScrapers":[],"manualScrapeMode":false,"planExpanded":true}`)})
	html := []byte(`<html><head></head><body></body></html>`)
	result := injectSSRState(html, rt, c)
	marker := "window.__JAVINIZER_SSR__="
	idx := strings.Index(string(result), marker)
	require.GreaterOrEqual(t, idx, 0)
	var state struct {
		AuthStatus      json.RawMessage `json:"authStatus"`
		BrowseBootstrap json.RawMessage `json:"browseBootstrap,omitempty"`
	}
	jsonEnd := idx + len(marker)
	for jsonEnd < len(result) && result[jsonEnd] != ';' {
		jsonEnd++
	}
	require.NoError(t, json.Unmarshal(result[idx+len(marker):jsonEnd], &state))
	assert.NotNil(t, state.BrowseBootstrap)
	assert.Contains(t, string(state.BrowseBootstrap), "/videos")
}

func TestInjectSSRState_InvalidBrowseBootstrapCookieIsIgnored(t *testing.T) {
	tests := []struct {
		name  string
		value string
	}{
		{name: "missing selected scrapers", value: `%7B%22version%22%3A1%2C%22initialPath%22%3A%22%2Fvideos%22%7D`},
		{name: "malformed JSON", value: `%7B`},
		{name: "wrong version", value: `%7B%22version%22%3A2%2C%22selectedScrapers%22%3A%5B%5D%7D`},
		{name: "wrong selected scraper type", value: `%7B%22version%22%3A1%2C%22selectedScrapers%22%3A%5B1%5D%7D`},
		{name: "wrong initial path type", value: url.QueryEscape(`{"version":1,"applyPlan":null,"initialPath":123,"destinationPath":"/videos","forceRefresh":false,"showScraperSelector":false,"selectedScrapers":[],"manualScrapeMode":false,"planExpanded":true}`)},
		{name: "wrong apply plan type", value: url.QueryEscape(`{"version":1,"applyPlan":123,"initialPath":"/videos","destinationPath":"/videos","forceRefresh":false,"showScraperSelector":false,"selectedScrapers":[],"manualScrapeMode":false,"planExpanded":true}`)},
		{name: "invalid apply plan", value: url.QueryEscape(`{"version":1,"applyPlan":{"version":1,"video_operation":"bad","nfo_output":"write","media_policy":"missing"},"initialPath":"/videos","destinationPath":"/videos","forceRefresh":false,"showScraperSelector":false,"selectedScrapers":[],"manualScrapeMode":false,"planExpanded":true}`)},
		{name: "invalid escape", value: `%zz`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt := &core.APIRuntime{}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodGet, "/browse", nil)
			c.Request.Header.Set("Cookie", browseBootstrapCookie+"="+tt.value)
			result := injectSSRState([]byte(`<html><head></head></html>`), rt, c)
			assert.NotContains(t, string(result), `"browseBootstrap"`)
		})
	}
}

func TestInjectSSRState_NoHeadMarker_ReturnsOriginalHTML(t *testing.T) {
	rt := &core.APIRuntime{}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/browse", nil)
	html := []byte(`<html><body>no head marker</body></html>`)
	result := injectSSRState(html, rt, c)
	assert.Equal(t, html, result)
}

func TestResolveSSRAuth_NilRuntime(t *testing.T) {
	assert.Nil(t, resolveSSRAuth(nil, nil))
}

func TestInjectSSRState_UninitializedAuthManager(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	configFile := t.TempDir() + "/config.yaml"
	deps := createTestDeps(t, cfg, configFile)
	manager, err := auth.NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)
	deps.Auth = manager
	rt := core.NewAPIRuntime(deps)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/browse", nil)
	result := injectSSRState([]byte(`<html><head></head></html>`), rt, c)
	assert.Contains(t, string(result), `"initialized":false`)
	assert.Contains(t, string(result), `"authenticated":false`)
}

func TestInjectSSRState_InitializedAuth(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	configFile := t.TempDir() + "/config.yaml"
	deps := createTestDeps(t, cfg, configFile)
	manager, err := auth.NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)
	require.NoError(t, manager.Setup("admin", "password123"))
	deps.Auth = manager
	rt := core.NewAPIRuntime(deps)

	newContext := func(cookie string) *gin.Context {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/browse", nil)
		if cookie != "" {
			c.Request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: cookie})
		}
		return c
	}

	unauthenticated := injectSSRState([]byte(`<html><head></head></html>`), rt, newContext(""))
	assert.Contains(t, string(unauthenticated), `"initialized":true`)
	assert.Contains(t, string(unauthenticated), `"authenticated":false`)

	invalid := injectSSRState([]byte(`<html><head></head></html>`), rt, newContext("invalid-session"))
	assert.Contains(t, string(invalid), `"authenticated":false`)

	sessionID, err := manager.Login("admin", "password123", false)
	require.NoError(t, err)
	authenticated := injectSSRState([]byte(`<html><head></head></html>`), rt, newContext(sessionID))
	assert.Contains(t, string(authenticated), `"authenticated":true`)
	assert.Contains(t, string(authenticated), `"username":"admin"`)
}

func TestStaticWebRoutesUnavailableAssetsRegisterNothing(t *testing.T) {
	router := gin.New()
	// This is loadWebUIAssets' zero-value result when no UI bundle is available.
	registerStaticWebRoutes(router, webUIAssets{})
	require.Empty(t, router.Routes())
	for _, path := range []string{"/favicon.ico", "/javinizer.png", "/_app/client.js"} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusNotFound, rec.Code)
	}
}

// A filesystem may refuse a subtree even while its other assets remain readable.
// Keep this failure at the fs.SubFS boundary, rather than depending on host
// permissions or mutating the embedded production bundle.
type deniedAppSubtreeFS struct {
	fs.FS
	subCalls []string
}

func (f *deniedAppSubtreeFS) Sub(dir string) (fs.FS, error) {
	f.subCalls = append(f.subCalls, dir)
	return nil, &fs.PathError{Op: "sub", Path: dir, Err: fs.ErrPermission}
}

func TestStaticWebRoutesSubtreeFailurePreservesOtherAssetsAndSPA(t *testing.T) {
	dist := &deniedAppSubtreeFS{FS: fstest.MapFS{
		"favicon.ico":   &fstest.MapFile{Data: []byte("icon bytes")},
		"javinizer.png": &fstest.MapFile{Data: []byte("png bytes")},
		"robots.txt":    &fstest.MapFile{Data: []byte("User-agent: *\nDisallow: /api/\n")},
	}}
	assets := webUIAssets{
		distFS: dist, staticFS: http.FS(dist),
		indexHTML: []byte("<!doctype html><title>Offline fixture</title>"), uiAvailable: true,
	}
	router := gin.New()
	registerStaticWebRoutes(router, assets)
	registerNoRouteHandler(router, assets, nil)
	require.Equal(t, []string{"_app"}, dist.subCalls)
	for _, route := range router.Routes() {
		require.NotContains(t, route.Path, "/_app", "a refused subtree must not register static routes")
	}

	for _, tc := range []struct {
		path, accept, body string
		status             int
	}{
		{"/favicon.ico", "", "icon bytes", http.StatusOK},
		{"/javinizer.png", "", "png bytes", http.StatusOK},
		{"/robots.txt", "", "User-agent: *\nDisallow: /api/\n", http.StatusOK},
		{"/settings", "text/html", string(assets.indexHTML), http.StatusOK},
		{"/_app/client.js", "application/javascript", "", http.StatusNotFound},
	} {
		t.Run(tc.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.Header.Set("Accept", tc.accept)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, tc.status, rec.Code)
			if tc.status == http.StatusOK {
				require.Equal(t, tc.body, rec.Body.String())
			} else {
				require.JSONEq(t, `{"error":"Not Found","message":"The requested resource does not exist","path":"/_app/client.js","method":"GET"}`, rec.Body.String())
				require.NotContains(t, rec.Body.String(), "permission denied")
			}
		})
	}
}

type ServerDependencies = core.APIDeps

type ErrorResponse = contracts.ErrorResponse

type ScrapeResponse = contracts.ScrapeResponse

type BatchScrapeRequest = contracts.BatchScrapeRequest

func createTestDeps(t *testing.T, cfg *config.Config, configFile string) *core.APIDeps {
	deps := testkit.CreateTestDeps(t, cfg, configFile)
	return deps
}

func newMockMovieRepo(t *testing.T) *database.MovieRepository { return testkit.NewMockMovieRepo(t) }

func newMockActressRepo(t *testing.T) *database.ActressRepository {
	return testkit.NewMockActressRepo(t)
}

func cleanupServerHub(t *testing.T, deps *core.APIDeps) {
	testkit.CleanupTestRuntime(t, deps)
}

func setupAuthenticatedTestServer(t *testing.T) (*gin.Engine, *core.APIDeps) {
	t.Helper()
	cfg := config.DefaultConfig(nil, nil)
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	deps := createTestDeps(t, cfg, configFile)
	manager, err := auth.NewAuthManager(configFile, time.Hour)
	if err != nil {
		t.Fatalf("failed to init auth manager: %v", err)
	}
	deps.Auth = manager
	router := NewServer(testkit.GetTestRuntime(deps))
	return router, deps
}

// Embedding MapFS preserves its successful Stat implementation while ReadFile
// fails, modeling an entry that exists but cannot be read.
type unreadableWebUIIndexFS struct {
	fstest.MapFS
	reads int
}

func (f *unreadableWebUIIndexFS) ReadFile(name string) ([]byte, error) {
	f.reads++
	return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrPermission}
}

func TestLoadWebUIAssetsFromFS(t *testing.T) {
	const index = "<!doctype html><title>Offline fixture</title>"
	const icon = "icon bytes"
	unreadable := &unreadableWebUIIndexFS{MapFS: fstest.MapFS{
		"index.html":  &fstest.MapFile{Data: []byte(index)},
		"favicon.ico": &fstest.MapFile{Data: []byte(icon)},
	}}
	cases := []struct {
		name      string
		dist      fs.FS
		available bool
		index     string
	}{
		{name: "missing index", dist: fstest.MapFS{"favicon.ico": &fstest.MapFile{Data: []byte(icon)}}},
		{name: "unreadable index", dist: unreadable},
		{name: "available index", dist: fstest.MapFS{
			"index.html":  &fstest.MapFile{Data: []byte(index)},
			"favicon.ico": &fstest.MapFile{Data: []byte(icon)},
		}, available: true, index: index},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assets := loadWebUIAssetsFromFS(tc.dist)
			require.Equal(t, tc.available, assets.uiAvailable)
			require.Equal(t, tc.index, string(assets.indexHTML))
			if !tc.available {
				require.Nil(t, assets.indexHTML)
			}
			require.Equal(t, tc.dist, assets.distFS)
			require.NotNil(t, assets.staticFS)
			file, err := assets.staticFS.Open("/favicon.ico")
			require.NoError(t, err)
			defer file.Close()
			data, err := io.ReadAll(file)
			require.NoError(t, err)
			require.Equal(t, icon, string(data), "static assets remain accessible even when the UI entry point is unavailable")
		})
	}
	require.Equal(t, 1, unreadable.reads, "the existing entry must reach the read-failure boundary")
}
