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

type ServerDependencies = core.APIDeps
type ErrorResponse = contracts.ErrorResponse
type BatchScrapeRequest = contracts.BatchScrapeRequest

func createTestDeps(t *testing.T, cfg *config.Config, configFile string) *core.APIDeps {
	return testkit.CreateTestDeps(t, cfg, configFile)
}

func newMockMovieRepo(t *testing.T) *database.MovieRepository { return testkit.NewMockMovieRepo(t) }
func newMockActressRepo(t *testing.T) *database.ActressRepository {
	return testkit.NewMockActressRepo(t)
}
func cleanupServerHub(t *testing.T, deps *core.APIDeps) { testkit.CleanupTestRuntime(t, deps) }

func newBasicServer(t *testing.T, cfg *config.Config, reg *scraperutil.ScraperRegistry, db *database.DB) (*gin.Engine, *core.APIDeps) {
	t.Helper()
	if reg == nil {
		reg = scraperutil.NewScraperRegistry()
	}
	deps := &ServerDependencies{
		CoreDeps:   &commandutil.CoreDeps{ScraperRegistry: reg, DB: db},
		ConfigFile: "/tmp/config.yaml",
		JobStore:   worker.NewJobStore(nil, nil, nil, "", nil, nil),
		Repos:      database.Repositories{ContentRepos: database.ContentRepos{MovieRepo: newMockMovieRepo(t), ActressRepo: newMockActressRepo(t)}},
	}
	rt := core.NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	testkit.SetTestRuntime(deps, rt)
	router := NewServer(testkit.GetTestRuntime(deps))
	t.Cleanup(func() { cleanupServerHub(t, deps) })
	return router, deps
}

func serveReq(router http.Handler, method, path string, body io.Reader, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, body)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func setupAuthenticatedTestServer(t *testing.T) (*gin.Engine, *core.APIDeps) {
	t.Helper()
	cf := filepath.Join(t.TempDir(), "config.yaml")
	deps := createTestDeps(t, config.DefaultConfig(nil, nil), cf)
	manager, err := auth.NewAuthManager(cf, time.Hour)
	require.NoError(t, err)
	deps.Auth = manager
	return NewServer(testkit.GetTestRuntime(deps)), deps
}

func setupFullTestServer(t *testing.T) (*gin.Engine, *core.APIDeps) {
	t.Helper()
	db := setupTestDB(t)
	cfg := config.DefaultConfig(nil, nil)
	cfg.Logging = config.LoggingConfig{Level: "error"}
	cfg.Matching = config.MatchingConfig{RegexEnabled: false}
	cfg.Scrapers = config.ScrapersConfig{Priority: []string{"r18dev", "dmm"}}
	cfg.API = config.APIConfig{Security: config.SecurityConfig{AllowedOrigins: []string{"http://localhost:8080"}}}
	deps := &core.APIDeps{
		CoreDeps:   &commandutil.CoreDeps{ScraperRegistry: scraperutil.NewScraperRegistry(), DB: db},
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
	r, _ := setupFullTestServer(t)
	assert.Equal(t, http.StatusOK, serveReq(r, http.MethodGet, "/api/v1/genres", nil).Code)
}

func TestDeepIntegration_JobEndpoints(t *testing.T) {
	r, _ := setupFullTestServer(t)
	assert.Equal(t, http.StatusOK, serveReq(r, http.MethodGet, "/api/v1/jobs", nil).Code)
}

func TestDeepIntegration_EventEndpoints(t *testing.T) {
	r, _ := setupFullTestServer(t)
	assert.Equal(t, http.StatusOK, serveReq(r, http.MethodGet, "/api/v1/events", nil).Code)
}

func TestDeepIntegration_TokenEndpoints(t *testing.T) {
	r, _ := setupFullTestServer(t)
	assert.Equal(t, http.StatusOK, serveReq(r, http.MethodGet, "/api/v1/tokens", nil).Code)
}

func TestNewServer_BasicsCORSHeadersDocsAndRoutes(t *testing.T) {
	cfg := &config.Config{
		API:      config.APIConfig{Security: config.SecurityConfig{AllowedOrigins: []string{"http://localhost:3000"}}},
		Logging:  config.LoggingConfig{Level: "info"},
		Matching: config.MatchingConfig{RegexEnabled: false},
	}
	router, _ := newBasicServer(t, cfg, nil, nil)

	w := serveReq(router, "OPTIONS", "/api/v1/movies", nil, "Origin", "http://localhost:3000")
	assert.Equal(t, 204, w.Code)
	assert.Equal(t, "http://localhost:3000", w.Header().Get("Access-Control-Allow-Origin"))
	assert.Contains(t, w.Header().Get("Access-Control-Allow-Methods"), "GET")
	assert.Contains(t, w.Header().Get("Access-Control-Allow-Headers"), "Content-Type")
	assert.Equal(t, "true", w.Header().Get("Access-Control-Allow-Credentials"))

	wd := serveReq(router, "GET", "/docs", nil)
	assert.Equal(t, 200, wd.Code)
	assert.Equal(t, "text/html; charset=utf-8", wd.Header().Get("Content-Type"))
	assert.Contains(t, wd.Body.String(), "@scalar/api-reference")
	assert.Contains(t, wd.Body.String(), "/docs/openapi.json")

	assert.Equal(t, "", serveReq(router, "GET", "/health", nil, "Origin", "http://evil.com").Header().Get("Access-Control-Allow-Origin"))
	assert.Contains(t, []int{400, 413}, serveReq(router, "POST", "/api/v1/scrape", strings.NewReader(strings.Repeat("x", 1024*1024)), "Content-Type", "application/json").Code)

	for _, route := range []string{"/nonexistent", "/api/v1/invalid", "/api/v2/movies", "/../../../etc/passwd"} {
		assert.Equal(t, 404, serveReq(router, "GET", route, nil).Code, route)
	}

	ws := serveReq(router, "GET", "/some/spa/route", nil, "Accept", "text/html")
	if ws.Code == 301 || ws.Code == 302 || ws.Code == 307 || ws.Code == 308 {
		loc := ws.Header().Get("Location")
		if loc == "" || loc == "." || loc == "./" {
			loc = "/"
		} else if loc[0] != '/' {
			loc = "/" + loc
		}
		ws = serveReq(router, "GET", loc, nil, "Accept", "text/html")
	}
	assert.Equal(t, 200, ws.Code)
	assert.Contains(t, strings.ToLower(ws.Body.String()), "<!doctype html>")

	assert.NotPanics(t, func() { LogServerInfo(&config.Config{Server: config.ServerConfig{Host: "localhost", Port: 8080}}) })

	oapiRouter := gin.New()
	registerDocumentationRoutes(oapiRouter)
	for _, m := range []string{"GET", "HEAD"} {
		wo := serveReq(oapiRouter, m, "/docs/openapi.json", nil)
		assert.Equal(t, http.StatusOK, wo.Code)
		assert.Equal(t, "application/json", wo.Header().Get("Content-Type"))
		assert.Equal(t, "public, max-age=86400", wo.Header().Get("Cache-Control"))
		if m == "GET" {
			assert.NotEmpty(t, wo.Body.Bytes())
		}
	}

	_, deps := newBasicServer(t, cfg, nil, nil)
	assert.NotPanics(t, func() {
		if rt := testkit.GetTestRuntime(deps).GetRuntime(); rt != nil {
			rt.Shutdown()
			rt.Shutdown()
		}
	})
	nilDeps := &ServerDependencies{}
	testkit.GetTestRuntime(nilDeps)
	t.Cleanup(func() { cleanupServerHub(t, nilDeps) })
	assert.NotPanics(t, func() {
		if rt := testkit.GetTestRuntime(nilDeps).GetRuntime(); rt != nil {
			rt.Shutdown()
		}
	})
}

func TestMutatingRouteGroupsEnforceWriteRateLimitWhileReadsRemainUnthrottled(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.RateLimit.RequestsPerMinute = 2
	cf := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, config.Save(cfg, cf))
	deps := testkit.CreateTestDeps(t, cfg, cf)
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

	mutating := []struct{ method, path, body string }{
		{http.MethodPost, "/api/v1/actresses", `{}`},
		{http.MethodPut, "/api/v1/config/security", `{}`},
		{http.MethodPost, "/api/v1/jobs/00000000-0000-0000-0000-000000000000/revert", ""},
		{http.MethodDelete, "/api/v1/history", ""},
		{http.MethodPost, "/api/v1/desktop/upgrade", ""},
	}
	statuses := make([]int, len(mutating))
	for i, tc := range mutating {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.RemoteAddr = "198.51.100.7:12345"
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		statuses[i] = w.Code
	}
	assert.NotEqual(t, http.StatusTooManyRequests, statuses[0])
	assert.NotEqual(t, http.StatusTooManyRequests, statuses[1])
	for _, i := range []int{2, 3, 4} {
		assert.Equal(t, http.StatusTooManyRequests, statuses[i])
	}
	for _, path := range []string{"/api/v1/actresses", "/api/v1/config", "/api/v1/jobs", "/api/v1/history", "/api/v1/desktop/upgrade/status"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "198.51.100.7:12345"
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		assert.NotEqual(t, http.StatusTooManyRequests, w.Code, path)
	}
}

func TestAPIRoutes_DegradedAuthAndHotReload(t *testing.T) {
	t.Run("stored movies readable without workflow factory", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		cfg.System.VersionCheckEnabled = false
		cfg.System.TempDir = t.TempDir()
		deps := testkit.CreateTestDeps(t, cfg, "")
		rt := testkit.GetTestRuntime(deps)
		movie := &models.Movie{ContentID: "DEGRADED-001", ID: "DEGRADED-001", Title: "Previously stored movie"}
		_, err := deps.Repos.MovieRepo.Upsert(t.Context(), movie)
		require.NoError(t, err)
		broken := *cfg
		broken.Matching.RegexEnabled = true
		broken.Matching.RegexPattern = "["
		rt.SetConfig(&broken)
		require.Nil(t, rt.GetPosterGen())
		require.Nil(t, rt.GetWorkflow())
		r := gin.New()
		registerAPIV1Routes(r, rt)
		read := serveReq(r, http.MethodGet, "/api/v1/movies/DEGRADED-001", nil)
		require.Equal(t, http.StatusOK, read.Code)
		require.Contains(t, read.Body.String(), movie.Title)
		scrape := serveReq(r, http.MethodPost, "/api/v1/scrape", strings.NewReader(`{"id":"DEGRADED-001"}`), "Content-Type", "application/json")
		require.Equal(t, http.StatusInternalServerError, scrape.Code)
		require.JSONEq(t, `{"error":"workflow not available"}`, scrape.Body.String())
		stored, err := deps.Repos.MovieRepo.FindByContentID(t.Context(), movie.ContentID)
		require.NoError(t, err)
		require.Equal(t, movie.Title, stored.Title)
		require.Nil(t, rt.GetPosterGen())
	})

	t.Run("javlibrary name override routes require auth", func(t *testing.T) {
		router, deps := setupAuthenticatedTestServer(t)
		require.NoError(t, deps.Auth.Setup("admin", "password123"))
		ep := "/api/v1/scrapers/javlibrary/name-overrides/aa6sc"
		for _, m := range []string{http.MethodGet, http.MethodPut} {
			w := serveReq(router, m, ep, strings.NewReader(`{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","expected_rule":null}`), "Content-Type", "application/json")
			require.Equal(t, http.StatusUnauthorized, w.Code)
		}
		sid, err := deps.Auth.Login("admin", "password123", false)
		require.NoError(t, err)
		w := serveReq(router, http.MethodGet, ep, nil, "Cookie", "javinizer_session="+sid)
		require.Equal(t, http.StatusOK, w.Code)
		require.JSONEq(t, `{"rule":null}`, w.Body.String())
	})

	t.Run("hot-reloaded AllowRevert and AllowedDirectories", func(t *testing.T) {
		dir := t.TempDir()
		nfo := filepath.Join(dir, "ABC-001.nfo")
		require.NoError(t, os.WriteFile(nfo, []byte("<movie><title>Test</title></movie>"), 0o600))
		cfg := config.DefaultConfig(nil, nil)
		cfg.System.VersionCheckEnabled = false
		cfg.System.TempDir = t.TempDir()
		cfg.Output.Operation.AllowRevert = false
		cfg.API.Security.AllowedDirectories = nil
		rt := testkit.GetTestRuntime(testkit.CreateTestDeps(t, cfg, ""))
		r := gin.New()
		registerAPIV1Routes(r, rt)
		body := []byte(`{"nfo_path":"` + filepath.ToSlash(nfo) + `"}`)
		assert.Equal(t, http.StatusForbidden, serveReq(r, http.MethodGet, "/api/v1/jobs/missing-job/revert-check", nil).Code)
		assert.Equal(t, http.StatusForbidden, serveReq(r, http.MethodPost, "/api/v1/movies/ABC-001/compare-nfo", bytes.NewReader(body), "Content-Type", "application/json").Code)
		reloaded := cfg.Clone()
		reloaded.Output.Operation.AllowRevert = true
		reloaded.API.Security.AllowedDirectories = []string{dir}
		rt.SetConfig(reloaded)
		assert.Equal(t, http.StatusNotFound, serveReq(r, http.MethodGet, "/api/v1/jobs/missing-job/revert-check", nil).Code)
		assert.NotEqual(t, http.StatusForbidden, serveReq(r, http.MethodPost, "/api/v1/movies/ABC-001/compare-nfo", bytes.NewReader(body), "Content-Type", "application/json").Code)
	})
}

type serverRoundTripFunc func(*http.Request) (*http.Response, error)

func (f serverRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func mockVersionRelease(t *testing.T) {
	t.Helper()
	t.Setenv("JAVINIZER_DATA_DIR", t.TempDir())
	orig := http.DefaultTransport
	var reqs atomic.Int64
	t.Cleanup(func() {
		http.DefaultTransport = orig
		assert.Equal(t, int64(1), reqs.Load())
	})
	http.DefaultTransport = serverRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		reqs.Add(1)
		if r.Method != http.MethodGet || r.URL.String() != "https://api.github.com/repos/javinizer/javinizer-go/releases/latest" {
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

func TestOriginHelpersAndWebUIAssets(t *testing.T) {
	for _, tc := range []struct {
		origin, host, scheme string
		want                 bool
	}{
		{"http://localhost:8080", "localhost:8080", "http", true},
		{"http://localhost:3000", "localhost:8080", "http", false},
		{"http://other-host:8080", "localhost:8080", "http", false},
		{"https://localhost:8080", "localhost:8080", "http", false},
		{"", "localhost:8080", "http", true},
		{"http://localhost", "localhost", "http", true},
		{"https://localhost", "localhost", "https", true},
		{"://invalid", "localhost", "http", false},
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = tc.host
		if tc.scheme == "https" {
			req.TLS = &tls.ConnectionState{}
		}
		assert.Equal(t, tc.want, isSameOrigin(tc.origin, req), tc.origin)
	}

	for _, tc := range []struct {
		origin  string
		allowed []string
		want    bool
	}{
		{"http://localhost:3000", []string{"http://localhost:3000"}, true},
		{"http://evil.com", []string{"http://localhost:3000"}, false},
		{"http://evil.com", []string{"*"}, false},
		{"", []string{"http://localhost:3000"}, false},
		{"http://localhost:3000", []string{}, false},
		{"http://localhost:3000", []string{"http://other.com", "http://localhost:3000"}, true},
	} {
		assert.Equal(t, tc.want, isOriginAllowed(tc.origin, tc.allowed))
	}

	origDistFS := webUIDistFS
	t.Cleanup(func() { webUIDistFS = origDistFS })
	webUIDistFS = func() (fs.FS, error) { return nil, errors.New("synthetic dist fs error") }
	failed := loadWebUIAssets()
	assert.False(t, failed.uiAvailable)
	assert.Nil(t, failed.distFS)

	rEmpty := gin.New()
	registerStaticWebRoutes(rEmpty, webUIAssets{})
	require.Empty(t, rEmpty.Routes())
	for _, p := range []string{"/favicon.ico", "/javinizer.png", "/_app/client.js"} {
		assert.Equal(t, 404, serveReq(rEmpty, http.MethodGet, p, nil).Code)
	}

	dist := &deniedAppSubtreeFS{FS: fstest.MapFS{
		"favicon.ico":   &fstest.MapFile{Data: []byte("icon bytes")},
		"javinizer.png": &fstest.MapFile{Data: []byte("png bytes")},
		"robots.txt":    &fstest.MapFile{Data: []byte("User-agent: *\nDisallow: /api/\n")},
	}}
	assets := webUIAssets{distFS: dist, staticFS: http.FS(dist), indexHTML: []byte("<!doctype html><title>Offline fixture</title>"), uiAvailable: true}
	r := gin.New()
	registerStaticWebRoutes(r, assets)
	registerNoRouteHandler(r, assets, nil)
	require.Equal(t, []string{"_app"}, dist.subCalls)
	for _, tc := range []struct {
		path, accept, body string
		status             int
	}{
		{"/favicon.ico", "", "icon bytes", 200},
		{"/javinizer.png", "", "png bytes", 200},
		{"/robots.txt", "", "User-agent: *\nDisallow: /api/\n", 200},
		{"/settings", "text/html", string(assets.indexHTML), 200},
		{"/_app/client.js", "application/javascript", "", 404},
	} {
		rec := serveReq(r, http.MethodGet, tc.path, nil, "Accept", tc.accept)
		require.Equal(t, tc.status, rec.Code)
		if tc.status == 200 {
			require.Equal(t, tc.body, rec.Body.String())
		} else {
			require.JSONEq(t, `{"error":"Not Found","message":"The requested resource does not exist","path":"/_app/client.js","method":"GET"}`, rec.Body.String())
		}
	}

	const idx = "<!doctype html><title>Offline fixture</title>"
	unreadable := &unreadableWebUIIndexFS{MapFS: fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte(idx)}, "favicon.ico": &fstest.MapFile{Data: []byte("icon bytes")}}}
	for _, tc := range []struct {
		dist fs.FS
		ok   bool
		want string
	}{
		{fstest.MapFS{"favicon.ico": &fstest.MapFile{Data: []byte("icon bytes")}}, false, ""},
		{unreadable, false, ""},
		{fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte(idx)}, "favicon.ico": &fstest.MapFile{Data: []byte("icon bytes")}}, true, idx},
	} {
		a := loadWebUIAssetsFromFS(tc.dist)
		require.Equal(t, tc.ok, a.uiAvailable)
		require.Equal(t, tc.want, string(a.indexHTML))
		f, err := a.staticFS.Open("/favicon.ico")
		require.NoError(t, err)
		data, err := io.ReadAll(f)
		_ = f.Close()
		require.NoError(t, err)
		require.Equal(t, "icon bytes", string(data))
	}
	require.Equal(t, 1, unreadable.reads)
}

type deniedAppSubtreeFS struct {
	fs.FS
	subCalls []string
}

func (f *deniedAppSubtreeFS) Sub(dir string) (fs.FS, error) {
	f.subCalls = append(f.subCalls, dir)
	return nil, &fs.PathError{Op: "sub", Path: dir, Err: fs.ErrPermission}
}

type unreadableWebUIIndexFS struct {
	fstest.MapFS
	reads int
}

func (f *unreadableWebUIIndexFS) ReadFile(name string) ([]byte, error) {
	f.reads++
	return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrPermission}
}

func TestInjectSSRState_Cases(t *testing.T) {
	newCtx := func(cookie string) *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/browse", nil)
		if cookie != "" {
			c.Request.Header.Set("Cookie", cookie)
		}
		return c
	}
	rt := &core.APIRuntime{}
	html := []byte(`<html><head><title>Test</title></head><body></body></html>`)
	res := injectSSRState(html, rt, newCtx(""))
	assert.Contains(t, string(res), "window.__JAVINIZER_SSR__")
	assert.Contains(t, string(res), `"authStatus":null`)
	assert.Equal(t, html, injectSSRState(html, nil, newCtx("")))
	assert.Nil(t, resolveSSRAuth(nil, nil))
	noHead := []byte(`<html><body>no head marker</body></html>`)
	assert.Equal(t, noHead, injectSSRState(noHead, rt, newCtx("")))

	validCookie := "javinizer_browse_bootstrap=" + url.QueryEscape(`{"version":1,"applyPlan":{"version":1,"video_operation":"metadata-artwork","nfo_output":"skip","media_policy":"missing"},"initialPath":"/videos","destinationPath":"/videos","forceRefresh":false,"showScraperSelector":false,"selectedScrapers":[],"manualScrapeMode":false,"planExpanded":true}`)
	got := string(injectSSRState([]byte(`<html><head></head></html>`), rt, newCtx(validCookie)))
	marker := "window.__JAVINIZER_SSR__="
	idx := strings.Index(got, marker)
	require.GreaterOrEqual(t, idx, 0)
	end := idx + len(marker)
	for end < len(got) && got[end] != ';' {
		end++
	}
	var state struct {
		BrowseBootstrap json.RawMessage `json:"browseBootstrap,omitempty"`
	}
	require.NoError(t, json.Unmarshal([]byte(got[idx+len(marker):end]), &state))
	assert.Contains(t, string(state.BrowseBootstrap), "/videos")

	for _, bad := range []string{
		`%7B%22version%22%3A1%2C%22initialPath%22%3A%22%2Fvideos%22%7D`,
		`%7B`,
		`%7B%22version%22%3A2%2C%22selectedScrapers%22%3A%5B%5D%7D`,
		`%7B%22version%22%3A1%2C%22selectedScrapers%22%3A%5B1%5D%7D`,
		url.QueryEscape(`{"version":1,"applyPlan":null,"initialPath":123,"destinationPath":"/videos","forceRefresh":false,"showScraperSelector":false,"selectedScrapers":[],"manualScrapeMode":false,"planExpanded":true}`),
		url.QueryEscape(`{"version":1,"applyPlan":123,"initialPath":"/videos","destinationPath":"/videos","forceRefresh":false,"showScraperSelector":false,"selectedScrapers":[],"manualScrapeMode":false,"planExpanded":true}`),
		url.QueryEscape(`{"version":1,"applyPlan":{"version":1,"video_operation":"bad","nfo_output":"write","media_policy":"missing"},"initialPath":"/videos","destinationPath":"/videos","forceRefresh":false,"showScraperSelector":false,"selectedScrapers":[],"manualScrapeMode":false,"planExpanded":true}`),
		`%zz`,
	} {
		assert.NotContains(t, string(injectSSRState([]byte(`<html><head></head></html>`), rt, newCtx(browseBootstrapCookie+"="+bad))), `"browseBootstrap"`)
	}

	cf := t.TempDir() + "/config.yaml"
	deps := createTestDeps(t, config.DefaultConfig(nil, nil), cf)
	mgr, err := auth.NewAuthManager(cf, time.Hour)
	require.NoError(t, err)
	deps.Auth = mgr
	uninit := injectSSRState([]byte(`<html><head></head></html>`), core.NewAPIRuntime(deps), newCtx(""))
	assert.Contains(t, string(uninit), `"initialized":false`)
	assert.Contains(t, string(uninit), `"authenticated":false`)
}

func TestInjectSSRState_InitializedAuth(t *testing.T) {
	cf := t.TempDir() + "/config.yaml"
	deps := createTestDeps(t, config.DefaultConfig(nil, nil), cf)
	manager, err := auth.NewAuthManager(cf, time.Hour)
	require.NoError(t, err)
	require.NoError(t, manager.Setup("admin", "password123"))
	deps.Auth = manager
	rt := core.NewAPIRuntime(deps)
	newCtx := func(cookie string) *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/browse", nil)
		if cookie != "" {
			c.Request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: cookie})
		}
		return c
	}
	unauth := string(injectSSRState([]byte(`<html><head></head></html>`), rt, newCtx("")))
	assert.Contains(t, unauth, `"initialized":true`)
	assert.Contains(t, unauth, `"authenticated":false`)
	assert.Contains(t, string(injectSSRState([]byte(`<html><head></head></html>`), rt, newCtx("invalid-session"))), `"authenticated":false`)
	sid, err := manager.Login("admin", "password123", false)
	require.NoError(t, err)
	authed := string(injectSSRState([]byte(`<html><head></head></html>`), rt, newCtx(sid)))
	assert.Contains(t, authed, `"authenticated":true`)
	assert.Contains(t, authed, `"username":"admin"`)

	expMgr, err := auth.NewAuthManager(t.TempDir()+"/exp.yaml", time.Millisecond)
	require.NoError(t, err)
	require.NoError(t, expMgr.Setup("admin", "password123"))
	expSID, err := expMgr.Login("admin", "password123", false)
	require.NoError(t, err)
	time.Sleep(5 * time.Millisecond)
	_, err = expMgr.Login("admin", "password123", false)
	require.NoError(t, err)
	_, err = expMgr.AuthenticateSession(expSID)
	require.Error(t, err)
}
