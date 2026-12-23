package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/actresscache"
	"github.com/javinizer/javinizer-go/internal/actresscache/artifactstore"
	"github.com/javinizer/javinizer-go/internal/actresscache/offline"
	"github.com/javinizer/javinizer-go/internal/actresscache/sources/r18dump"
	"github.com/javinizer/javinizer-go/internal/actressnamesync"
	"github.com/javinizer/javinizer-go/internal/api/auth"
	"github.com/javinizer/javinizer-go/internal/api/batch"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/api/token"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraper"
	"github.com/javinizer/javinizer-go/internal/scraper/e2emock"
	"github.com/javinizer/javinizer-go/internal/scraper/mgstage"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/ssrf"
	"github.com/javinizer/javinizer-go/internal/testutil/ssrffixture"
	"github.com/javinizer/javinizer-go/internal/worker"
)

func TestMain(m *testing.M) { gin.SetMode(gin.TestMode); os.Exit(m.Run()) }

const offlineSyncAPI = "/api/v1/actress-name-sync"

type (
	serverRTFunc        func(*http.Request) (*http.Response, error)
	manualScrapeFixture struct {
		*e2emock.Scraper
		imageURL string
	}
	deniedAppSubtreeFS struct {
		fs.FS
		subCalls []string
	}
	unreadableWebUIIndexFS struct {
		fstest.MapFS
		reads int
	}
	probeRes struct {
		receipt *database.ActressSyncTask
		code    string
		err     error
	}
	offlineSyncRepositoryProbe struct {
		*database.ActressRepository
		beforeDue, beforeApply func(context.Context)
		afterDue               func()
		applied, problem       chan probeRes
	}
	offlineSyncFixture struct {
		root, artifactDir, digest, ownerToken, otherToken string
		sourceKeys                                        []string
	}
	offlineSyncServer struct {
		db        *database.DB
		rt        *core.APIRuntime
		router    http.Handler
		auth      *auth.AuthManager
		probe     *offlineSyncRepositoryProbe
		closeOnce sync.Once
	}
)

func (f serverRTFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func (s *manualScrapeFixture) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	r, err := s.Scraper.Search(ctx, id)
	if r != nil {
		r.CoverURL, r.PosterURL = s.imageURL, s.imageURL
	}
	return r, err
}
func (f *deniedAppSubtreeFS) Sub(dir string) (fs.FS, error) {
	f.subCalls = append(f.subCalls, dir)
	return nil, &fs.PathError{Op: "sub", Path: dir, Err: fs.ErrPermission}
}
func (f *unreadableWebUIIndexFS) ReadFile(name string) ([]byte, error) {
	f.reads++
	return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrPermission}
}
func (p *offlineSyncRepositoryProbe) DueOfflineNameSyncJobs(ctx context.Context, now time.Time, cursor string, limit int) ([]database.ActressSyncJob, error) {
	if p.beforeDue != nil {
		p.beforeDue(ctx)
	}
	jobs, err := p.ActressRepository.DueOfflineNameSyncJobs(ctx, now, cursor, limit)
	if p.afterDue != nil {
		p.afterDue()
	}
	return jobs, err
}
func (p *offlineSyncRepositoryProbe) ApplyOfflineNameSync(ctx context.Context, lease database.ActressSyncLease, snapshot *actresscache.Snapshot, now time.Time) (*database.ActressSyncTask, error) {
	if p.beforeApply != nil {
		p.beforeApply(ctx)
	}
	receipt, err := p.ActressRepository.ApplyOfflineNameSync(ctx, lease, snapshot, now)
	select {
	case p.applied <- probeRes{receipt: receipt, err: err}:
	default:
	}
	return receipt, err
}
func (p *offlineSyncRepositoryProbe) RecordOfflineNameSyncJobProblem(ctx context.Context, id, code string, now time.Time) error {
	err := p.ActressRepository.RecordOfflineNameSyncJobProblem(ctx, id, code, now)
	select {
	case p.problem <- probeRes{code: code, err: err}:
	default:
	}
	return err
}

func defCfg() *config.Config { return config.DefaultConfig(nil, nil) }

func serveReq(router http.Handler, method, path string, body io.Reader, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, body)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func jsonReq(t *testing.T, router http.Handler, method, path string, body any, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader
	switch v := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(v)
	case []byte:
		rd = bytes.NewReader(v)
	default:
		b, err := json.Marshal(v)
		require.NoError(t, err)
		rd = bytes.NewReader(b)
	}
	return serveReq(router, method, path, rd, append([]string{"Content-Type", "application/json"}, headers...)...)
}

func decodeAs[T any](t *testing.T, w *httptest.ResponseRecorder, status int) T {
	t.Helper()
	require.Equal(t, status, w.Code, w.Body.String())
	var out T
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), w.Body.String())
	return out
}

func newBasicServer(t *testing.T, cfg *config.Config, reg *scraperutil.ScraperRegistry, db *database.DB) (*gin.Engine, *core.APIDeps) {
	t.Helper()
	if reg == nil {
		reg = scraperutil.NewScraperRegistry()
	}
	deps := &core.APIDeps{
		CoreDeps:   &commandutil.CoreDeps{ScraperRegistry: reg, DB: db},
		ConfigFile: "/tmp/config.yaml",
		JobStore:   worker.NewJobStore(nil, nil, nil, "", nil, nil),
		Repos:      database.Repositories{ContentRepos: database.ContentRepos{MovieRepo: testkit.NewMockMovieRepo(t), ActressRepo: testkit.NewMockActressRepo(t)}},
	}
	rt := core.NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	testkit.SetTestRuntime(deps, rt)
	router := NewServer(testkit.GetTestRuntime(deps))
	t.Cleanup(func() { testkit.CleanupTestRuntime(t, deps) })
	return router, deps
}

func setupTestDB(t *testing.T) *database.DB {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "test.db") + "?_journal_mode=WAL&_busy_timeout=10000"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return db
}

func setupFullTestServer(t *testing.T, allowedDirs ...string) (*gin.Engine, *core.APIDeps) {
	t.Helper()
	db, cfg := setupTestDB(t), defCfg()
	cfg.Logging, cfg.Matching, cfg.Scrapers = config.LoggingConfig{Level: "error"}, config.MatchingConfig{RegexEnabled: false}, config.ScrapersConfig{Priority: []string{"r18dev", "dmm"}}
	cfg.API = config.APIConfig{Security: config.SecurityConfig{AllowedOrigins: []string{"http://localhost:8080"}, AllowedDirectories: allowedDirs}}
	deps := &core.APIDeps{
		CoreDeps:   &commandutil.CoreDeps{ScraperRegistry: scraperutil.NewScraperRegistry(), DB: db},
		ConfigFile: filepath.Join(t.TempDir(), "config.yaml"),
		Repos:      db.Repositories(),
		JobStore:   worker.NewJobStore(nil, nil, nil, "", nil, nil),
		TokenStore: core.NewTokenStore(),
	}
	rt := testkit.GetTestRuntime(deps)
	rt.SetConfig(cfg)
	rt.Runtime = core.NewRuntimeState()
	router := NewServer(rt)
	t.Cleanup(func() { testkit.CleanupTestRuntime(t, deps) })
	return router, deps
}

func newSSRCtx(rawCookie string, c *http.Cookie) *gin.Context {
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodGet, "/browse", nil)
	if rawCookie != "" {
		ctx.Request.Header.Set("Cookie", rawCookie)
	}
	if c != nil {
		ctx.Request.AddCookie(c)
	}
	return ctx
}

func TestDeepIntegration_GenreEndpoints(t *testing.T) {
	r, _ := setupFullTestServer(t)
	assert.Equal(t, 200, serveReq(r, "GET", "/api/v1/genres", nil).Code)
}

func TestDeepIntegration_JobEndpoints(t *testing.T) {
	r, _ := setupFullTestServer(t)
	assert.Equal(t, 200, serveReq(r, "GET", "/api/v1/jobs", nil).Code)
}

func TestDeepIntegration_EventEndpoints(t *testing.T) {
	r, _ := setupFullTestServer(t)
	assert.Equal(t, 200, serveReq(r, "GET", "/api/v1/events", nil).Code)
}

func TestDeepIntegration_TokenEndpoints(t *testing.T) {
	r, _ := setupFullTestServer(t)
	assert.Equal(t, 200, serveReq(r, "GET", "/api/v1/tokens", nil).Code)
}

func TestNewServer_BasicsCORSHeadersDocsAndRoutes(t *testing.T) {
	router, deps := newBasicServer(t, &config.Config{API: config.APIConfig{Security: config.SecurityConfig{AllowedOrigins: []string{"http://localhost:3000"}}}, Logging: config.LoggingConfig{Level: "info"}}, nil, nil)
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
	assert.Empty(t, serveReq(router, "GET", "/health", nil, "Origin", "http://evil.com").Header().Get("Access-Control-Allow-Origin"))
	assert.Contains(t, []int{400, 413}, jsonReq(t, router, "POST", "/api/v1/scrape", strings.Repeat("x", 1024*1024)).Code)
	for _, route := range []string{"/nonexistent", "/api/v1/invalid", "/api/v2/movies", "/../../../etc/passwd"} {
		assert.Equal(t, 404, serveReq(router, "GET", route, nil).Code, route)
	}
	ws := serveReq(router, "GET", "/some/spa/route", nil, "Accept", "text/html")
	if ws.Code >= 301 && ws.Code <= 308 {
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

	oapi := gin.New()
	registerDocumentationRoutes(oapi)
	for _, m := range []string{"GET", "HEAD"} {
		wo := serveReq(oapi, m, "/docs/openapi.json", nil)
		assert.Equal(t, 200, wo.Code)
		assert.Equal(t, "application/json", wo.Header().Get("Content-Type"))
		assert.Equal(t, "public, max-age=86400", wo.Header().Get("Cache-Control"))
		if m == "GET" {
			assert.NotEmpty(t, wo.Body.Bytes())
		}
	}
	assert.NotPanics(t, func() {
		if rt := testkit.GetTestRuntime(deps).GetRuntime(); rt != nil {
			rt.Shutdown()
			rt.Shutdown()
		}
	})
	nilDeps := &core.APIDeps{}
	testkit.GetTestRuntime(nilDeps)
	t.Cleanup(func() { testkit.CleanupTestRuntime(t, nilDeps) })
	assert.NotPanics(t, func() {
		if rt := testkit.GetTestRuntime(nilDeps).GetRuntime(); rt != nil {
			rt.Shutdown()
		}
	})
}

func TestMutatingRouteGroupsEnforceWriteRateLimitWhileReadsRemainUnthrottled(t *testing.T) {
	cfg, cf := defCfg(), filepath.Join(t.TempDir(), "config.yaml")
	cfg.API.Security.RateLimit.RequestsPerMinute = 2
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
	for i, tc := range []struct{ m, p, b string }{
		{"POST", "/api/v1/actresses", `{}`}, {"PUT", "/api/v1/config/security", `{}`},
		{"POST", "/api/v1/movies/CHECK-001/compare-nfo", `{}`},
		{"POST", "/api/v1/jobs/00000000-0000-0000-0000-000000000000/revert", ""},
		{"DELETE", "/api/v1/history", ""}, {"POST", "/api/v1/desktop/upgrade", ""},
	} {
		req := httptest.NewRequest(tc.m, tc.p, strings.NewReader(tc.b))
		req.RemoteAddr = "198.51.100.7:12345"
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if i < 2 {
			assert.NotEqual(t, 429, w.Code)
		} else {
			assert.Equal(t, 429, w.Code)
		}
	}
	for _, tc := range []struct{ m, p, b string }{
		{"GET", "/api/v1/actresses", ""}, {"GET", "/api/v1/config", ""}, {"GET", "/api/v1/jobs", ""},
		{"GET", "/api/v1/history", ""}, {"GET", "/api/v1/desktop/upgrade/status", ""},
		{"GET", "/api/v1/movies", ""}, {"GET", "/api/v1/batch", ""}, {"GET", "/api/v1/cwd", ""},
		{"POST", "/api/v1/browse", `{}`},
		{"POST", "/api/v1/batch/00000000-0000-0000-0000-000000000000/video-collisions", `{}`},
		{"POST", "/api/v1/batch/00000000-0000-0000-0000-000000000000/results/00000000-0000-0000-0000-000000000000/preview", `{}`},
	} {
		req := httptest.NewRequest(tc.m, tc.p, strings.NewReader(tc.b))
		req.RemoteAddr = "198.51.100.7:12345"
		if tc.b != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		assert.NotEqual(t, 429, w.Code, tc.m+" "+tc.p)
	}
}

func TestAPIRoutes_DegradedAuthAndHotReload(t *testing.T) {
	t.Run("stored movies readable without workflow factory", func(t *testing.T) {
		cfg := defCfg()
		cfg.System.VersionCheckEnabled, cfg.System.TempDir = false, t.TempDir()
		deps := testkit.CreateTestDeps(t, cfg, "")
		rt := testkit.GetTestRuntime(deps)
		movie := &models.Movie{ContentID: "DEGRADED-001", ID: "DEGRADED-001", Title: "Previously stored movie"}
		_, err := deps.Repos.MovieRepo.Upsert(t.Context(), movie)
		require.NoError(t, err)
		broken := *cfg
		broken.Matching.RegexEnabled, broken.Matching.RegexPattern = true, "["
		rt.SetConfig(&broken)
		require.Nil(t, rt.GetPosterGen())
		require.Nil(t, rt.GetWorkflow())
		r := gin.New()
		registerAPIV1Routes(r, rt)
		require.Contains(t, func() string {
			w := serveReq(r, "GET", "/api/v1/movies/DEGRADED-001", nil)
			require.Equal(t, 200, w.Code)
			return w.Body.String()
		}(), movie.Title)
		w := jsonReq(t, r, "POST", "/api/v1/scrape", `{"id":"DEGRADED-001"}`)
		require.Equal(t, 500, w.Code)
		require.JSONEq(t, `{"error":"workflow not available"}`, w.Body.String())
		stored, err := deps.Repos.MovieRepo.FindByContentID(t.Context(), movie.ContentID)
		require.NoError(t, err)
		require.Equal(t, movie.Title, stored.Title)
		require.Nil(t, rt.GetPosterGen())
	})

	t.Run("javlibrary name override routes require auth", func(t *testing.T) {
		cf := filepath.Join(t.TempDir(), "config.yaml")
		deps := testkit.CreateTestDeps(t, defCfg(), cf)
		mgr, err := auth.NewAuthManager(cf, time.Hour)
		require.NoError(t, err)
		require.NoError(t, mgr.Setup("admin", "password123"))
		deps.Auth = mgr
		router, ep := NewServer(testkit.GetTestRuntime(deps)), "/api/v1/scrapers/javlibrary/name-overrides/aa6sc"
		for _, m := range []string{"GET", "PUT"} {
			require.Equal(t, 401, jsonReq(t, router, m, ep, `{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","expected_rule":null}`).Code)
		}
		sid, err := mgr.Login("admin", "password123", false)
		require.NoError(t, err)
		w := serveReq(router, "GET", ep, nil, "Cookie", "javinizer_session="+sid)
		require.Equal(t, 200, w.Code)
		require.JSONEq(t, `{"rule":null}`, w.Body.String())
	})

	t.Run("hot-reloaded AllowRevert and AllowedDirectories", func(t *testing.T) {
		dir, cfg := t.TempDir(), defCfg()
		nfo := filepath.Join(dir, "ABC-001.nfo")
		require.NoError(t, os.WriteFile(nfo, []byte("<movie><title>Test</title></movie>"), 0o600))
		cfg.System.VersionCheckEnabled, cfg.System.TempDir = false, t.TempDir()
		cfg.Output.Operation.AllowRevert, cfg.API.Security.AllowedDirectories = false, nil
		rt := testkit.GetTestRuntime(testkit.CreateTestDeps(t, cfg, ""))
		r := gin.New()
		registerAPIV1Routes(r, rt)
		body := []byte(`{"nfo_path":"` + filepath.ToSlash(nfo) + `"}`)
		assert.Equal(t, 403, serveReq(r, "GET", "/api/v1/jobs/missing-job/revert-check", nil).Code)
		assert.Equal(t, 403, jsonReq(t, r, "POST", "/api/v1/movies/ABC-001/compare-nfo", body).Code)
		reloaded := cfg.Clone()
		reloaded.Output.Operation.AllowRevert, reloaded.API.Security.AllowedDirectories = true, []string{dir}
		rt.SetConfig(reloaded)
		assert.Equal(t, 404, serveReq(r, "GET", "/api/v1/jobs/missing-job/revert-check", nil).Code)
		assert.NotEqual(t, 403, jsonReq(t, r, "POST", "/api/v1/movies/ABC-001/compare-nfo", body).Code)
	})
}

func mockVersionRelease(t *testing.T) {
	t.Helper()
	t.Setenv("JAVINIZER_DATA_DIR", t.TempDir())
	orig := http.DefaultTransport
	var reqs atomic.Int64
	t.Cleanup(func() { http.DefaultTransport = orig; assert.Equal(t, int64(1), reqs.Load()) })
	http.DefaultTransport = serverRTFunc(func(r *http.Request) (*http.Response, error) {
		reqs.Add(1)
		if r.Method != "GET" || r.URL.String() != "https://api.github.com/repos/javinizer/javinizer-go/releases/latest" {
			return nil, fmt.Errorf("unexpected release request: %s %s", r.Method, r.URL)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"tag_name":"v99.0.0","prerelease":false,"published_at":"2026-01-01T00:00:00Z"}`)), Request: r}, nil
	})
}

func TestOriginHelpersAndWebUIAssets(t *testing.T) {
	for _, tc := range []struct {
		origin, host, scheme string
		want                 bool
	}{
		{"http://localhost:8080", "localhost:8080", "http", true}, {"http://localhost:3000", "localhost:8080", "http", false},
		{"http://other-host:8080", "localhost:8080", "http", false}, {"https://localhost:8080", "localhost:8080", "http", false},
		{"", "localhost:8080", "http", true}, {"http://localhost", "localhost", "http", true},
		{"https://localhost", "localhost", "https", true}, {"://invalid", "localhost", "http", false},
	} {
		req := httptest.NewRequest("GET", "/", nil)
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
		{"http://localhost:3000", []string{"http://localhost:3000"}, true}, {"http://evil.com", []string{"http://localhost:3000"}, false},
		{"http://evil.com", []string{"*"}, false}, {"", []string{"http://localhost:3000"}, false},
		{"http://localhost:3000", []string{}, false}, {"http://localhost:3000", []string{"http://other.com", "http://localhost:3000"}, true},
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
		assert.Equal(t, 404, serveReq(rEmpty, "GET", p, nil).Code)
	}

	dist := &deniedAppSubtreeFS{FS: fstest.MapFS{
		"favicon.ico": &fstest.MapFile{Data: []byte("icon bytes")}, "javinizer.png": &fstest.MapFile{Data: []byte("png bytes")},
		"robots.txt": &fstest.MapFile{Data: []byte("User-agent: *\nDisallow: /api/\n")},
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
		{"/favicon.ico", "", "icon bytes", 200}, {"/javinizer.png", "", "png bytes", 200},
		{"/robots.txt", "", "User-agent: *\nDisallow: /api/\n", 200},
		{"/settings", "text/html", string(assets.indexHTML), 200}, {"/_app/client.js", "application/javascript", "", 404},
	} {
		rec := serveReq(r, "GET", tc.path, nil, "Accept", tc.accept)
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

func TestInjectSSRState_Cases(t *testing.T) {
	rt, html := &core.APIRuntime{}, []byte(`<html><head><title>Test</title></head><body></body></html>`)
	res := injectSSRState(html, rt, newSSRCtx("", nil))
	assert.Contains(t, string(res), "window.__JAVINIZER_SSR__")
	assert.Contains(t, string(res), `"authStatus":null`)
	assert.Equal(t, html, injectSSRState(html, nil, newSSRCtx("", nil)))
	assert.Nil(t, resolveSSRAuth(nil, nil))
	noHead := []byte(`<html><body>no head marker</body></html>`)
	assert.Equal(t, noHead, injectSSRState(noHead, rt, newSSRCtx("", nil)))

	validCookie := "javinizer_browse_bootstrap=" + url.QueryEscape(`{"version":1,"applyPlan":{"version":1,"video_operation":"metadata-artwork","nfo_output":"skip","media_policy":"missing"},"initialPath":"/videos","destinationPath":"/videos","forceRefresh":false,"showScraperSelector":false,"selectedScrapers":[],"manualScrapeMode":false,"planExpanded":true}`)
	got := string(injectSSRState([]byte(`<html><head></head></html>`), rt, newSSRCtx(validCookie, nil)))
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
		`%7B%22version%22%3A1%2C%22initialPath%22%3A%22%2Fvideos%22%7D`, `%7B`,
		`%7B%22version%22%3A2%2C%22selectedScrapers%22%3A%5B%5D%7D`, `%7B%22version%22%3A1%2C%22selectedScrapers%22%3A%5B1%5D%7D`,
		url.QueryEscape(`{"version":1,"applyPlan":null,"initialPath":123,"destinationPath":"/videos","forceRefresh":false,"showScraperSelector":false,"selectedScrapers":[],"manualScrapeMode":false,"planExpanded":true}`),
		url.QueryEscape(`{"version":1,"applyPlan":123,"initialPath":"/videos","destinationPath":"/videos","forceRefresh":false,"showScraperSelector":false,"selectedScrapers":[],"manualScrapeMode":false,"planExpanded":true}`),
		url.QueryEscape(`{"version":1,"applyPlan":{"version":1,"video_operation":"bad","nfo_output":"write","media_policy":"missing"},"initialPath":"/videos","destinationPath":"/videos","forceRefresh":false,"showScraperSelector":false,"selectedScrapers":[],"manualScrapeMode":false,"planExpanded":true}`),
		`%zz`,
	} {
		assert.NotContains(t, string(injectSSRState([]byte(`<html><head></head></html>`), rt, newSSRCtx(browseBootstrapCookie+"="+bad, nil))), `"browseBootstrap"`)
	}
	cf := filepath.Join(t.TempDir(), "config.yaml")
	deps := testkit.CreateTestDeps(t, defCfg(), cf)
	mgr, err := auth.NewAuthManager(cf, time.Hour)
	require.NoError(t, err)
	deps.Auth = mgr
	uninit := string(injectSSRState([]byte(`<html><head></head></html>`), core.NewAPIRuntime(deps), newSSRCtx("", nil)))
	assert.Contains(t, uninit, `"initialized":false`)
	assert.Contains(t, uninit, `"authenticated":false`)
}

func TestInjectSSRState_InitializedAuth(t *testing.T) {
	cf := filepath.Join(t.TempDir(), "config.yaml")
	deps := testkit.CreateTestDeps(t, defCfg(), cf)
	mgr, err := auth.NewAuthManager(cf, time.Hour)
	require.NoError(t, err)
	require.NoError(t, mgr.Setup("admin", "password123"))
	deps.Auth = mgr
	rt, page := core.NewAPIRuntime(deps), []byte(`<html><head></head></html>`)
	unauth := string(injectSSRState(page, rt, newSSRCtx("", nil)))
	assert.Contains(t, unauth, `"initialized":true`)
	assert.Contains(t, unauth, `"authenticated":false`)
	assert.Contains(t, string(injectSSRState(page, rt, newSSRCtx("", &http.Cookie{Name: sessionCookieName, Value: "invalid-session"}))), `"authenticated":false`)
	sid, err := mgr.Login("admin", "password123", false)
	require.NoError(t, err)
	authed := string(injectSSRState(page, rt, newSSRCtx("", &http.Cookie{Name: sessionCookieName, Value: sid})))
	assert.Contains(t, authed, `"authenticated":true`)
	assert.Contains(t, authed, `"username":"admin"`)

	expMgr, err := auth.NewAuthManager(filepath.Join(t.TempDir(), "exp.yaml"), time.Millisecond)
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

func TestCORS_OriginValidationAndPreflight(t *testing.T) {
	for _, tc := range []struct {
		name, origin, wantAllow, wantCreds string
		allowed                            []string
	}{
		{"wildcard rejected", "http://evil.com", "", "", []string{"*"}},
		{"empty config allows same-origin", "http://localhost:8080", "http://localhost:8080", "true", []string{}},
		{"empty config blocks foreign", "http://evil.com", "", "", []string{}},
		{"specific allowed", "http://localhost:3000", "http://localhost:3000", "true", []string{"http://localhost:3000"}},
		{"specific blocked", "http://evil.com", "", "", []string{"http://localhost:3000"}},
		{"same-origin allowed with allowlist", "http://localhost:8080", "http://localhost:8080", "true", []string{"http://localhost:3000"}},
		{"empty origin blocked with allowlist", "", "", "", []string{"http://localhost:3000"}},
		{"multiple allowed first matches", "http://localhost:3000", "http://localhost:3000", "true", []string{"http://localhost:3000", "http://localhost:8080"}},
		{"no origin with empty config", "", "", "", []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := newBasicServer(t, &config.Config{API: config.APIConfig{Security: config.SecurityConfig{AllowedOrigins: tc.allowed}}, Logging: config.LoggingConfig{Level: "error"}}, nil, nil)
			req := httptest.NewRequest("GET", "/health", nil)
			req.Host = "localhost:8080"
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			assert.Equal(t, tc.wantAllow, w.Header().Get("Access-Control-Allow-Origin"))
			assert.Equal(t, tc.wantCreds, w.Header().Get("Access-Control-Allow-Credentials"))
		})
	}
	for _, tc := range []struct {
		allowed []string
		origin  string
		wantHdr bool
	}{
		{[]string{"*"}, "http://localhost:3000", false}, {[]string{"http://localhost:3000"}, "http://localhost:3000", true}, {[]string{"http://localhost:3000"}, "http://evil.com", false},
	} {
		r, _ := newBasicServer(t, &config.Config{API: config.APIConfig{Security: config.SecurityConfig{AllowedOrigins: tc.allowed}}, Logging: config.LoggingConfig{Level: "error"}}, nil, nil)
		w := serveReq(r, "OPTIONS", "/api/v1/scrape", nil, "Origin", tc.origin, "Access-Control-Request-Method", "POST")
		assert.Equal(t, 204, w.Code)
		if tc.wantHdr {
			assert.Contains(t, w.Header().Get("Access-Control-Allow-Methods"), "POST")
		}
	}
}

func TestSecurity_InputValidationAndErrorLeakage(t *testing.T) {
	reg := scraperutil.NewScraperRegistry()
	reg.RegisterInstance(testkit.NewMockScraperWithResults("r18dev", true, &models.ScraperResult{ID: "IPX-001", Title: "Test"}, nil))
	r, _ := newBasicServer(t, &config.Config{API: config.APIConfig{Security: config.SecurityConfig{AllowedOrigins: []string{"*"}}}, Logging: config.LoggingConfig{Level: "error"}, Scrapers: config.ScrapersConfig{Priority: []string{"r18dev"}}}, reg, setupTestDB(t))
	badTemplate := defCfg()
	badTemplate.Output.Template.FolderFormat = "{{.Exec `rm -rf /`}}"
	for _, tc := range []struct {
		name, method, path string
		body               any
		want               int
		check              func(*testing.T, *httptest.ResponseRecorder)
	}{
		{"SQL injection", "POST", "/api/v1/scrape", map[string]string{"id": "IPX-001'; DROP TABLE movies--"}, 500, func(t *testing.T, w *httptest.ResponseRecorder) {
			assert.Contains(t, w.Body.String(), "content_id is required")
		}},
		{"XSS", "POST", "/api/v1/scrape", map[string]string{"id": "<script>alert('xss')</script>"}, 500, func(t *testing.T, w *httptest.ResponseRecorder) {
			assert.NotContains(t, w.Body.String(), "<script>")
			assert.Contains(t, w.Body.String(), "content_id is required")
		}},
		{"path traversal", "POST", "/api/v1/batch/scrape", contracts.BatchScrapeRequest{Files: []string{"../../../etc/passwd"}}, 403, func(t *testing.T, w *httptest.ResponseRecorder) {
			assert.Contains(t, strings.ToLower(w.Body.String()), "access")
		}},
		{"long movie ID", "POST", "/api/v1/scrape", map[string]string{"id": strings.Repeat("A", 10000)}, 500, nil},
		{"null byte ID", "POST", "/api/v1/scrape", map[string]string{"id": "IPX-001\x00malicious"}, 500, func(t *testing.T, w *httptest.ResponseRecorder) { assert.NotContains(t, w.Body.String(), "\x00") }},
		{"malicious template config", "PUT", "/api/v1/config", badTemplate, 200, func(t *testing.T, w *httptest.ResponseRecorder) { assert.Contains(t, w.Body.String(), "successfully") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := jsonReq(t, r, tc.method, tc.path, tc.body)
			assert.Equal(t, tc.want, w.Code)
			if tc.check != nil {
				tc.check(t, w)
			}
		})
	}
	regErr := scraperutil.NewScraperRegistry()
	regErr.RegisterInstance(testkit.NewMockScraperWithResults("r18dev", true, nil, fmt.Errorf("not found")))
	rErr, _ := newBasicServer(t, &config.Config{Logging: config.LoggingConfig{Level: "error"}, Scrapers: config.ScrapersConfig{Priority: []string{"r18dev"}}}, regErr, setupTestDB(t))
	w := jsonReq(t, rErr, "POST", "/api/v1/scrape", `{"id":"IPX-001"}`)
	errResp := decodeAs[contracts.ErrorResponse](t, w, 404)
	assert.NotEmpty(t, errResp.Error)
	for _, leak := range []string{"database", "sql", "connection"} {
		assert.NotContains(t, strings.ToLower(errResp.Error), leak)
	}
	for _, leak := range []string{"/internal/", "/Users/", "C:\\", "goroutine", ".go:"} {
		assert.NotContains(t, w.Body.String(), leak)
	}
	assert.Equal(t, 200, serveReq(rErr, "GET", "/health", nil).Code)
}

func TestSecurity_WebSocketOriginValidation(t *testing.T) {
	for _, tt := range []struct {
		name               string
		allowedOrigins     []string
		requestOrigin      string
		shouldAllowUpgrade bool
	}{
		{"wildcard is rejected for security (WebSocket)", []string{"*"}, "http://evil.com", false},
		{"empty config allows same-origin", []string{}, "http://localhost:8080", true},
		{"empty config blocks different origin", []string{}, "http://evil.com", false},
		{"specific origin allowed", []string{"http://localhost:3000"}, "http://localhost:3000", true},
		{"specific origin blocked", []string{"http://localhost:3000"}, "http://evil.com", false},
		{"same-origin allowed even when AllowedOrigins is configured", []string{"http://localhost:3000"}, "http://localhost:8080", true},
		{"empty origin blocked when AllowedOrigins is configured", []string{"http://localhost:3000"}, "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			router, _ := newBasicServer(t, &config.Config{API: config.APIConfig{Security: config.SecurityConfig{AllowedOrigins: tt.allowedOrigins}}, Logging: config.LoggingConfig{Level: "error"}}, nil, nil)
			srv := httptest.NewServer(router)
			defer srv.Close()
			hdrs := http.Header{"Host": []string{"localhost:8080"}}
			if tt.requestOrigin != "" {
				hdrs.Set("Origin", tt.requestOrigin)
			}
			conn, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ws/progress", hdrs)
			if conn != nil {
				defer conn.Close()
			}
			require.NotNil(t, resp)
			defer resp.Body.Close()
			if tt.shouldAllowUpgrade {
				require.NoError(t, err)
				assert.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)
			} else {
				require.Error(t, err)
				assert.Equal(t, http.StatusForbidden, resp.StatusCode)
			}
		})
	}
}

func TestSanitizeLogTrustedProxiesAndEmptyWSOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"/api/v1/temp/image":                                                 "/api/v1/temp/image",
		"/api/v1/temp/image?":                                                "/api/v1/temp/image?",
		"/api/v1/temp/image?url=https://example.com/a.jpg":                   "/api/v1/temp/image?url=https://example.com/a.jpg",
		"/api/v1/temp/image?session=super-secret-sid":                        "/api/v1/temp/image?session=[REDACTED]",
		"/api/v1/temp/image?url=https://example.com/a.jpg&session=s&size=lg": "/api/v1/temp/image?url=https://example.com/a.jpg&session=[REDACTED]&size=lg",
		"/api/v1/temp/image?%73ession=secret1&SESSION=secret2":               "/api/v1/temp/image?%73ession=[REDACTED]&SESSION=[REDACTED]",
		"/api/v1/temp/image?session&foo=1":                                   "/api/v1/temp/image?[REDACTED]&foo=1",
		"/api/v1/temp/image?%zz=1&session=secret":                            "/api/v1/temp/image?%zz=1&session=[REDACTED]",
	} {
		assert.Equal(t, want, sanitizeLogPath(in), in)
	}
	line := formatGinLogLine(gin.LogFormatterParams{TimeStamp: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), StatusCode: 200, Latency: 2*time.Minute + 500*time.Millisecond, ClientIP: "127.0.0.1", Method: "GET", Path: "/api/v1/temp/image?url=a&session=top-secret-token"})
	assert.NotContains(t, line, "top-secret-token")
	assert.Contains(t, line, "session=[REDACTED]")
	assert.Contains(t, line, "2m0s")
	var buf bytes.Buffer
	rl := gin.New()
	rl.Use(gin.LoggerWithConfig(gin.LoggerConfig{Output: &buf, Formatter: formatGinLogLine}))
	rl.GET("/api/v1/temp/image", func(c *gin.Context) { c.Status(200) })
	require.Equal(t, 200, serveReq(rl, "GET", "/api/v1/temp/image?url=x&session=live-secret", nil).Code)
	assert.NotContains(t, buf.String(), "live-secret")
	assert.Contains(t, buf.String(), "session=[REDACTED]")
	for _, tc := range []struct {
		proxies               []string
		remote, xff, expected string
	}{
		{nil, "198.51.100.10:54321", "203.0.113.99", "198.51.100.10"},
		{[]string{"10.0.0.1/32"}, "10.0.0.1:40000", "203.0.113.42", "203.0.113.42"},
		{[]string{"10.0.0.1/32"}, "198.51.100.20:40000", "203.0.113.42", "198.51.100.20"},
		{[]string{"not-an-ip-or-cidr"}, "198.51.100.30:40000", "203.0.113.99", "198.51.100.30"},
	} {
		r := gin.New()
		configureTrustedProxies(r, tc.proxies)
		var gotIP string
		r.GET("/ip", func(c *gin.Context) { gotIP = c.ClientIP(); c.Status(200) })
		req := httptest.NewRequest("GET", "/ip", nil)
		req.RemoteAddr = tc.remote
		req.Header.Set("X-Forwarded-For", tc.xff)
		r.ServeHTTP(httptest.NewRecorder(), req)
		assert.Equal(t, tc.expected, gotIP)
	}
	cfg := defCfg()
	cfg.API.Security.AllowedOrigins = nil
	deps := testkit.CreateTestDeps(t, cfg, filepath.Join(t.TempDir(), "config.yaml"))
	rt := testkit.GetTestRuntime(deps)
	NewServer(rt)
	t.Cleanup(func() { testkit.CleanupTestRuntime(t, deps) })
	upgrader := rt.GetRuntime().WebSocketUpgrader()
	require.NotNil(t, upgrader.CheckOrigin)
	for origin, ok := range map[string]bool{"": true, "http://localhost:8080": true, "http://untrusted.invalid": false} {
		req := httptest.NewRequest("GET", "http://localhost:8080/ws/progress", nil)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		assert.Equal(t, ok, upgrader.CheckOrigin(req), origin)
	}
}

func TestComprehensiveE2E(t *testing.T) {
	router, deps := setupFullTestServer(t, t.TempDir())
	var sessionCookie string
	doReq := func(method, path string, body any) *httptest.ResponseRecorder {
		hdrs := []string{"Origin", "http://localhost:8080"}
		if sessionCookie != "" {
			hdrs = append(hdrs, "Cookie", "javinizer_session="+sessionCookie)
		}
		return jsonReq(t, router, method, path, body, hdrs...)
	}
	cookieOf := func(w *httptest.ResponseRecorder) string {
		for _, c := range w.Result().Cookies() {
			if c.Name == "javinizer_session" {
				return c.Value
			}
		}
		return ""
	}

	t.Run("Auth", func(t *testing.T) {
		mgr, err := auth.NewAuthManager(deps.ConfigFile, time.Hour)
		require.NoError(t, err)
		mgr.SetDisableRateLimit(true)
		require.NoError(t, mgr.Setup("admin", "adminpassword123"))
		mgr.SetApiTokenRepo(deps.Repos.ApiTokenRepo)
		deps.Auth = mgr
		router = NewServer(testkit.GetTestRuntime(deps))
		assert.Equal(t, true, decodeAs[map[string]any](t, doReq("GET", "/api/v1/auth/status", nil), 200)["initialized"])
		sessionCookie = cookieOf(expectStatus(t, doReq("POST", "/api/v1/auth/login", map[string]any{"username": "admin", "password": "adminpassword123", "remember_me": true}), 200))
		require.NotEmpty(t, sessionCookie)
		st := decodeAs[map[string]any](t, doReq("GET", "/api/v1/auth/status", nil), 200)
		assert.Equal(t, true, st["authenticated"])
		assert.Equal(t, "admin", st["username"])
		assert.Equal(t, 200, doReq("POST", "/api/v1/auth/logout", nil).Code)
		sessionCookie = ""
		assert.Equal(t, 401, doReq("POST", "/api/v1/auth/login", map[string]any{"username": "admin", "password": "wrong"}).Code)
		sessionCookie = cookieOf(doReq("POST", "/api/v1/auth/login", map[string]any{"username": "admin", "password": "adminpassword123", "remember_me": true}))
		require.NotEmpty(t, sessionCookie)
	})

	t.Run("Movies", func(t *testing.T) {
		assert.Equal(t, 200, doReq("GET", "/api/v1/movies", nil).Code)
		_, err := deps.Repos.MovieRepo.Upsert(context.Background(), &models.Movie{ContentID: "E2E-001", ID: "E2E-001", Title: "E2E Test Movie", DisplayTitle: "E2E Test Movie", Maker: "E2E Studio", Genres: []models.Genre{{Name: "Action"}}, Actresses: []models.Actress{{LastName: "E2E", FirstName: "Star"}}})
		require.NoError(t, err)
		assert.Equal(t, "E2E-001", decodeAs[map[string]any](t, doReq("GET", "/api/v1/movies/E2E-001", nil), 200)["movie"].(map[string]any)["code"])
		assert.Equal(t, 200, doReq("GET", "/api/v1/movies?limit=1&offset=0", nil).Code)
		assert.Equal(t, 404, doReq("GET", "/api/v1/movies/NOEXIST-999", nil).Code)
		require.NoError(t, deps.Repos.MovieRepo.Delete(context.Background(), "E2E-001"))
		assert.Equal(t, 404, doReq("GET", "/api/v1/movies/E2E-001", nil).Code)
	})

	t.Run("ActressesGenresWords", func(t *testing.T) {
		idStr := fmt.Sprintf("%.0f", decodeAs[map[string]any](t, doReq("POST", "/api/v1/actresses", map[string]any{"first_name": "Hanako", "last_name": "Yamada", "japanese_name": "山田花子", "dmm_id": 12345}), 201)["id"].(float64))
		assert.Equal(t, 200, doReq("GET", "/api/v1/actresses/"+idStr, nil).Code)
		assert.Equal(t, 200, doReq("GET", "/api/v1/actresses/search?q=Yamada", nil).Code)
		assert.Equal(t, "Suzuki", decodeAs[map[string]any](t, doReq("PUT", "/api/v1/actresses/"+idStr, map[string]any{"first_name": "Hanako", "last_name": "Suzuki", "japanese_name": "鈴木花子", "dmm_id": 12345}), 200)["last_name"])
		assert.Equal(t, 200, doReq("DELETE", "/api/v1/actresses/"+idStr, nil).Code)
		assert.Equal(t, 404, doReq("GET", "/api/v1/actresses/"+idStr, nil).Code)
		for _, tc := range []struct{ base, orig, repl, impOrig string }{
			{"/api/v1/genres/replacements", "Blow", "Blowjob", "ActionRepl"},
			{"/api/v1/words/replacements", "censored", "uncensored", "blur"},
		} {
			assert.Equal(t, 200, doReq("GET", tc.base, nil).Code)
			c := decodeAs[map[string]any](t, doReq("POST", tc.base, map[string]any{"original": tc.orig, "replacement": tc.repl}), 201)
			assert.Equal(t, 200, doReq("PUT", tc.base, map[string]any{"original": tc.orig, "replacement": "updated"}).Code)
			assert.Equal(t, 200, doReq("GET", tc.base+"/export", nil).Code)
			for range 2 {
				decodeAs[map[string]any](t, doReq("POST", tc.base+"/import", map[string]any{"replacements": []map[string]any{{"original": tc.impOrig, "replacement": "r"}}}), 200)
			}
			assert.Equal(t, 400, doReq("POST", tc.base+"/import", "{bad").Code)
			assert.Equal(t, 200, doReq("DELETE", fmt.Sprintf("%s?id=%.0f", tc.base, c["id"].(float64)), nil).Code)
			assert.Equal(t, 200, doReq("DELETE", tc.base+"?original="+tc.impOrig, nil).Code)
		}
		assert.Equal(t, 200, doReq("GET", "/api/v1/genres", nil).Code)
		assert.Equal(t, 1.0, decodeAs[map[string]any](t, doReq("POST", "/api/v1/actresses/import", map[string]any{"actresses": []map[string]any{{"dmm_id": 20001, "japanese_name": "インポートA", "first_name": "ImportA", "last_name": "Test"}}}), 200)["imported"])
		assert.NotEmpty(t, decodeAs[[]any](t, doReq("GET", "/api/v1/actresses/export", nil), 200))
		assert.Equal(t, 400, doReq("POST", "/api/v1/actresses/import", "not json").Code)
	})

	t.Run("JobsEventsHistoryConfig", func(t *testing.T) {
		for _, tc := range []struct {
			m, p string
			ok   []int
		}{
			{"GET", "/api/v1/jobs", []int{200}}, {"GET", "/api/v1/jobs/nonexistent-job-id", []int{404}},
			{"GET", "/api/v1/jobs/nonexistent-job-id/operations", []int{200, 404}}, {"GET", "/api/v1/jobs/nonexistent-job-id/revert-check", []int{200, 404, 403}},
		} {
			assert.Contains(t, tc.ok, doReq(tc.m, tc.p, nil).Code, tc.p)
		}
		for i := range 3 {
			require.NoError(t, deps.Repos.EventRepo.Create(context.Background(), &models.Event{EventType: models.EventCategoryScraper, Severity: models.SeverityInfo, Message: fmt.Sprintf("e %d", i), Source: "e2e-test"}))
			require.NoError(t, deps.Repos.HistoryRepo.Create(context.Background(), &models.History{MovieID: fmt.Sprintf("HIST-E2E-%03d", i), Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess}))
		}
		assert.Equal(t, 200, doReq("GET", "/api/v1/events?type=scraper&severity=info&source=e2e-test", nil).Code)
		assert.Equal(t, 200, doReq("GET", "/api/v1/events/stats", nil).Code)
		assert.Equal(t, 200, doReq("DELETE", "/api/v1/events?older_than_days=365", nil).Code)
		hResp := decodeAs[map[string]any](t, doReq("GET", "/api/v1/history", nil), 200)
		assert.GreaterOrEqual(t, hResp["total"], 1.0)
		assert.Equal(t, 200, doReq("GET", "/api/v1/history?operation=scrape&status=success&movie_id=HIST-E2E-000", nil).Code)
		assert.Equal(t, 200, doReq("GET", "/api/v1/history/stats", nil).Code)
		if recs, ok := hResp["records"].([]any); ok && len(recs) > 0 {
			if id, ok := recs[0].(map[string]any)["id"].(float64); ok {
				assert.Equal(t, 200, doReq("DELETE", fmt.Sprintf("/api/v1/history/%d", int(id)), nil).Code)
			}
		}
		assert.Contains(t, decodeAs[map[string]any](t, doReq("GET", "/api/v1/config", nil), 200), "config_file_path")
		_ = doReq("PUT", "/api/v1/config", deps.CoreDeps.GetConfig())
	})

	t.Run("SystemVersionTokensBatchScrapeEdgeDocs", func(t *testing.T) {
		t.Cleanup(ssrf.SetLookupIPForTest(func(string) ([]net.IP, error) { return []net.IP{net.ParseIP("8.8.8.8")}, nil }))
		var modelReqs atomic.Int64
		upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			modelReqs.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":[{"id":"fixture-model"}]}`)
		}))
		defer upstream.Close()
		assert.Equal(t, 400, doReq("POST", "/api/v1/proxy/test", map[string]any{"mode": "direct", "target_url": upstream.URL, "proxy": map[string]any{"enabled": false}}).Code)
		assert.Equal(t, 400, doReq("POST", "/api/v1/batch/scrape", "{bad").Code)
		var noopAuth testkit.NoOpAuth
		assert.Equal(t, time.Hour, noopAuth.SessionTTL())
		_, _ = noopAuth.Login("admin", "wrong", false)
		wm := expectStatus(t, doReq("POST", "/api/v1/translation/models", map[string]any{"provider": "openai", "base_url": upstream.URL + "/v1", "api_key": "test-key"}), 200)
		assert.JSONEq(t, `{"models":["fixture-model"]}`, wm.Body.String())
		assert.Equal(t, int64(1), modelReqs.Load())
		assert.Equal(t, 200, doReq("GET", "/api/v1/scrapers", nil).Code)
		t.Setenv("JAVINIZER_DATA_DIR", "")
		assert.Equal(t, 200, doReq("GET", "/api/v1/version", nil).Code)
		mockVersionRelease(t)
		assert.Equal(t, 200, doReq("GET", "/api/v1/version", nil).Code)
		assert.Equal(t, "v99.0.0", decodeAs[map[string]any](t, doReq("POST", "/api/v1/version/check", nil), 200)["latest"])

		created := decodeAs[map[string]any](t, doReq("POST", "/api/v1/tokens", map[string]any{"name": "e2e-test-token"}), 201)
		tid, rawTok := created["id"].(string), created["token"].(string)
		assert.Contains(t, rawTok, "jv_")
		assert.Equal(t, 1.0, decodeAs[map[string]any](t, doReq("GET", "/api/v1/tokens", nil), 200)["count"])
		assert.Equal(t, 200, serveReq(router, "GET", "/api/v1/version", nil, "Authorization", "Bearer "+rawTok).Code)
		assert.NotEqual(t, rawTok, decodeAs[map[string]any](t, doReq("POST", "/api/v1/tokens/"+tid+"/regenerate", nil), 200)["token"].(string))
		assert.Equal(t, 401, serveReq(router, "GET", "/api/v1/version", nil, "Authorization", "Bearer "+rawTok).Code)
		assert.Equal(t, 200, doReq("DELETE", "/api/v1/tokens/"+tid, nil).Code)
		assert.Equal(t, 404, doReq("DELETE", "/api/v1/tokens/nonexistent-id", nil).Code)
		for _, tc := range []struct {
			m, p string
			body any
			ok   []int
		}{
			{"GET", "/api/v1/batch", nil, []int{200, 500}}, {"GET", "/api/v1/batch/nonexistent-job-id", nil, []int{404}},
			{"POST", "/api/v1/batch/nonexistent-job-id/cancel", nil, []int{404}}, {"DELETE", "/api/v1/batch/nonexistent-job-id", nil, []int{404}},
			{"GET", "/health", nil, []int{200}}, {"POST", "/api/v1/scrape", map[string]any{"id": "IPX-001"}, []int{404, 500}},
			{"POST", "/api/v1/scrape", map[string]any{}, []int{400}}, {"POST", "/api/v1/movies/NOEXIST/rescrape", map[string]any{"selected_scrapers": []string{"r18dev"}}, []int{400, 404, 500}},
			{"GET", "/api/v1/actresses/0", nil, []int{400}}, {"POST", "/api/v1/actresses", map[string]any{"dmm_id": -1}, []int{400}},
			{"POST", "/api/v1/genres/replacements", map[string]any{"replacement": "test"}, []int{400}}, {"DELETE", "/api/v1/genres/replacements", nil, []int{400}},
			{"GET", "/api/v1/nonexistent", nil, []int{404}}, {"POST", "/api/v1/auth/setup", map[string]any{"username": "newadmin", "password": "newpassword123"}, []int{403, 409}},
			{"DELETE", "/api/v1/events", nil, []int{400}}, {"DELETE", "/api/v1/events?older_than_days=0", nil, []int{400}},
		} {
			assert.Contains(t, tc.ok, doReq(tc.m, tc.p, tc.body).Code, tc.m+" "+tc.p)
		}
		assert.Equal(t, 400, doReq("PUT", "/api/v1/config", "{bad json").Code)
		assert.Contains(t, decodeAs[map[string]any](t, doReq("GET", "/docs/openapi.json", nil), 200), "info")
		assert.Equal(t, 200, doReq("GET", "/docs", nil).Code)
	})
}

func expectStatus(t *testing.T, w *httptest.ResponseRecorder, code int) *httptest.ResponseRecorder {
	t.Helper()
	require.Equal(t, code, w.Code, w.Body.String())
	return w
}

func TestBatchScrapeRejectsClaimedHostWithoutProductID(t *testing.T) {
	origTransport := http.DefaultTransport
	tr := origTransport.(*http.Transport).Clone()
	var outbound atomic.Int64
	deny := func(context.Context, string, string) (net.Conn, error) {
		outbound.Add(1)
		return nil, fmt.Errorf("unexpected outbound request")
	}
	tr.DialContext, tr.DialTLSContext = deny, deny
	http.DefaultTransport = tr
	t.Cleanup(func() {
		http.DefaultTransport = origTransport
		tr.CloseIdleConnections()
		require.Zero(t, outbound.Load())
	})

	root := t.TempDir()
	mediaDir, tempDir := filepath.Join(root, "media"), filepath.Join(root, "temp")
	for _, d := range []string{mediaDir, tempDir} {
		require.NoError(t, os.Mkdir(d, 0o700))
	}
	fp := filepath.Join(mediaDir, "ABC-123.mp4")
	require.NoError(t, os.WriteFile(fp, []byte("owned video fixture"), 0o600))
	reg := scraperutil.NewScraperRegistry()
	mgstage.Register(reg)
	cfg := config.DefaultConfig([]string{"mgstage"}, nil)
	cfg.Scrapers.ApplyOverride("mgstage", func(s *models.ScraperSettings) { s.Enabled = true })
	cfg.Database.DSN, cfg.System.TempDir = filepath.Join(root, "catalog.db"), tempDir
	cfg.System.VersionCheckEnabled, cfg.System.ImageCacheEnabled, cfg.System.ImageCacheTTLHours = false, false, 0
	cfg.API.Security.AllowedDirectories = []string{mediaDir}
	require.NoError(t, cfg.Scrapers.Finalize(reg))
	_, err := config.Prepare(cfg)
	require.NoError(t, err)
	reg, err = scraper.NewDefaultScraperRegistryFrom(reg, scraper.ScraperRegistryConfigFromApp(cfg, reg.Names(), reg.GetAllDefaults()), nil, nil, nil)
	require.NoError(t, err)
	cp := filepath.Join(root, "config.yaml")
	require.NoError(t, config.Save(cfg, cp))
	deps, rt, err := core.BootstrapAPIWithOpts(cfg, cp, testkit.NoOpAuth{}, &commandutil.DependenciesOptions{ScraperRegistry: reg, Ctx: t.Context()})
	require.NoError(t, err)
	t.Cleanup(func() {
		testkit.CleanupServerHub(t, rt)
		require.True(t, rt.WaitBackgroundTasks(5*time.Second))
		require.NoError(t, deps.CoreDeps.Close())
	})
	router := NewServer(rt)
	require.True(t, rt.WaitBackgroundTasks(5*time.Second))
	const manualURL = "https://www.mgstage.com/?token=fixture-secret"
	beforeCfg, err := json.Marshal(cfg)
	require.NoError(t, err)
	beforeFiles := snapshotDirTree(t, root)
	w := expectStatus(t, jsonReq(t, router, http.MethodPost, "/api/v1/batch/scrape", contracts.BatchScrapeRequest{Files: []string{fp}, ManualInputs: map[string]string{fp: manualURL}, SelectedScrapers: []string{"mgstage"}}), 400)
	require.Contains(t, w.Body.String(), `URL matched scraper \"mgstage\" but extraction failed`)
	for _, s := range []string{manualURL, "?token=", "fixture-secret", `"job_id"`} {
		require.NotContains(t, w.Body.String(), s)
	}
	require.True(t, rt.WaitBackgroundTasks(5*time.Second))
	require.Empty(t, deps.JobStore.ListJobs())
	afterCfg, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.Equal(t, beforeCfg, afterCfg)
	require.Equal(t, beforeFiles, snapshotDirTree(t, root))
}

func snapshotDirTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := make(map[string]string)
	require.NoError(t, filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		out[rel] = info.Mode().String()
		if !d.IsDir() {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			out[rel] += fmt.Sprintf(":%x", sha256.Sum256(data))
		}
		return nil
	}))
	return out
}

func TestE2E_ManualScrapeInputAndOrphanKey(t *testing.T) {
	dir := t.TempDir()
	var imgBuf bytes.Buffer
	require.NoError(t, jpeg.Encode(&imgBuf, image.NewRGBA(image.Rect(0, 0, 20, 30)), nil))
	var imgReqs atomic.Int64
	artwork := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		imgReqs.Add(1)
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(imgBuf.Bytes())
	}))
	t.Cleanup(artwork.Close)
	t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		if host != "127.0.0.1" {
			return nil, fmt.Errorf("unexpected host: %s", host)
		}
		return []net.IP{net.ParseIP("8.8.8.8")}, nil
	}))
	fp := filepath.Join(dir, "ABC-123.mp4")
	require.NoError(t, os.WriteFile(fp, []byte("fake"), 0o644))
	cfg := &config.Config{
		Logging: config.LoggingConfig{Level: "error"}, System: config.SystemConfig{TempDir: t.TempDir()},
		Scrapers: config.ScrapersConfig{Priority: []string{e2emock.Name}},
		API:      config.APIConfig{Security: config.SecurityConfig{AllowedDirectories: []string{dir}}},
		Output:   config.OutputConfig{Download: config.OutputDownloadConfig{DownloadTimeout: 2}},
	}
	deps := testkit.CreateTestDeps(t, cfg, "")
	deps.CoreDeps.ScraperRegistry.RegisterInstance(&manualScrapeFixture{Scraper: &e2emock.Scraper{}, imageURL: artwork.URL + "/poster.jpg"})
	r := gin.New()
	g := r.Group("")
	batch.RegisterRoutes(g, g, testkit.GetTestRuntime(deps))
	wo := jsonReq(t, r, "POST", "/batch/scrape", map[string]any{"files": []string{fp}, "manual_inputs": map[string]string{filepath.Join(dir, "NONEXISTENT-999.mp4"): "GOOD-999"}})
	assert.Equal(t, 400, wo.Code)
	assert.Contains(t, wo.Body.String(), "is not in files")
	assert.Zero(t, imgReqs.Load())
	sr := decodeAs[struct {
		JobID string `json:"job_id"`
	}](t, jsonReq(t, r, "POST", "/batch/scrape", map[string]any{"files": []string{fp}, "manual_inputs": map[string]string{fp: "GOOD-999"}}), 200)
	var jr struct {
		Status  string                                `json:"status"`
		Results map[string]*contracts.BatchFileResult `json:"results"`
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if wg := serveReq(r, "GET", "/batch/"+sr.JobID+"?include_data=true", nil); wg.Code == 200 {
			require.NoError(t, json.Unmarshal(wg.Body.Bytes(), &jr))
			if res, ok := jr.Results[fp]; ok && res.Status == models.JobStatusCompleted {
				require.Empty(t, res.Error)
				require.NotNil(t, res.Movie)
				assert.NotEmpty(t, res.Movie.CroppedPosterURL)
				assert.Equal(t, int64(1), imgReqs.Load())
				assert.Equal(t, "GOOD-999", res.MovieID)
				assert.Equal(t, "GOOD-999", res.Movie.ID)
				return
			}
		}
	}
	t.Fatalf("scrape result never materialized (status=%s)", jr.Status)
}

func newOfflineSyncFixture(t *testing.T) *offlineSyncFixture {
	t.Helper()
	f := &offlineSyncFixture{root: t.TempDir()}
	f.artifactDir = filepath.Join(f.root, "artifacts")
	require.NoError(t, os.Mkdir(f.artifactDir, 0o700))
	limits := offline.DefaultLimits()
	dump := "COPY public.derived_actress (id, name_kanji, name_romaji) FROM stdin;\nr18-only-900\t新しい名前\tUntrusted source alias\nr18-only-901\t別の新しい名前\tOther source alias\n\\.\n"
	snap, receipt, err := r18dump.Convert(t.Context(), strings.NewReader(dump), actresscache.Provenance{SourceURL: "https://example.invalid/fixture-dump.sql", ParserRevision: "api-integration-fixture-v1", ObservedAt: time.Now().UTC().Add(-time.Minute)}, limits.Source)
	require.NoError(t, err)
	f.digest = snap.Digest()
	for _, sid := range []string{"r18-only-900", "r18-only-901"} {
		k, err := actresscache.SourceKey("r18dev", sid)
		require.NoError(t, err)
		f.sourceKeys = append(f.sourceKeys, k)
	}
	store, err := artifactstore.Open(f.artifactDir, limits.Store)
	require.NoError(t, err)
	defer func() { require.NoError(t, store.Close()) }()
	result, err := store.Publish(t.Context(), bytes.NewReader(snap.Bytes()), receipt)
	if runtime.GOOS == "windows" {
		require.Error(t, err)
		data, err := json.Marshal(artifactstore.Manifest{Version: 1, Scope: "supplied-file-only", ArtifactSHA256: f.digest, ArtifactBytes: int64(len(snap.Bytes())), Source: receipt})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(f.artifactDir, f.digest+".ndjson"), snap.Bytes(), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(f.artifactDir, "current.json"), append(data, '\n'), 0o600))
	} else {
		require.NoError(t, err)
		require.True(t, result.Published && result.FilesSynced && result.DirectorySynced)
	}
	view, err := store.Load(t.Context())
	require.NoError(t, err)
	require.Equal(t, f.digest, view.Snapshot.Digest())
	return f
}

func (f *offlineSyncFixture) open(t *testing.T, configure func(*offlineSyncRepositoryProbe)) *offlineSyncServer {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(f.root, "names.db") + "?_journal_mode=WAL&_busy_timeout=10000", LogLevel: "silent"})
	require.NoError(t, err)
	s := &offlineSyncServer{db: db}
	t.Cleanup(func() { s.close(t) })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	repos, cf := db.Repositories(), filepath.Join(f.root, "config.yaml")
	mgr, err := auth.NewAuthManager(cf, time.Hour, func(string) (string, bool) { return "", false })
	require.NoError(t, err)
	if !mgr.IsInitialized() {
		require.NoError(t, mgr.Setup("offline-sync-owner", "disposable-test-password"))
	}
	mgr.SetApiTokenRepo(repos.ApiTokenRepo)
	s.auth = mgr
	if f.ownerToken == "" {
		for _, p := range []struct {
			id  string
			dst *string
		}{{"offline-sync-owner", &f.ownerToken}, {"offline-sync-other", &f.otherToken}} {
			full, prefix, err := token.GenerateToken()
			require.NoError(t, err)
			require.NoError(t, repos.ApiTokenRepo.Create(t.Context(), &models.ApiToken{ID: p.id, Name: p.id, TokenHash: token.HashToken(full), TokenPrefix: prefix}))
			*p.dst = full
		}
	}
	s.probe = &offlineSyncRepositoryProbe{ActressRepository: database.NewActressRepository(db), applied: make(chan probeRes, 16), problem: make(chan probeRes, 16)}
	if configure != nil {
		configure(s.probe)
	}
	repos.ActressRepo = s.probe
	cfg := defCfg()
	cfg.Logging.Level, cfg.Metadata.ActressDatabase.Enabled = "error", true
	cfg.Metadata.ActressDatabase.OfflineNameSync = config.OfflineNameSyncConfig{Enabled: true, ArtifactDirectory: f.artifactDir, MaxAgeHours: 24, MaxQueuedJobs: 4, MaxQueuedTasks: 16}
	s.rt = core.NewAPIRuntime(&core.APIDeps{
		CoreDeps: &commandutil.CoreDeps{DB: db, ScraperRegistry: scraperutil.NewScraperRegistry()}, ConfigFile: cf, Repos: repos, Auth: mgr,
		JobStore: worker.NewJobStore(repos.JobRepo, repos.BatchFileOpRepo, repos.MovieRepo, t.TempDir(), nil, nil),
	})
	s.rt.SetConfig(cfg)
	s.router = NewServer(s.rt)
	require.NotNil(t, s.rt.OfflineNameSync())
	awaitOfflineSync(t, s.rt.OfflineNameSync().Ready(), "initial read")
	return s
}

func (s *offlineSyncServer) close(t *testing.T) {
	t.Helper()
	s.closeOnce.Do(func() {
		if s.rt != nil {
			testkit.CleanupServerHub(t, s.rt)
		}
		require.NoError(t, s.db.Close())
	})
}

func awaitOfflineSync[T any](t *testing.T, ch <-chan T, desc string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", desc)
		var z T
		return z
	}
}

func (s *offlineSyncServer) request(t *testing.T, method, path, bearer, body string, change ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "http://sync.test"+offlineSyncAPI+path, strings.NewReader(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if method == "POST" {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://sync.test")
		req.Header.Set("X-Requested-With", "javinizer-offline-name-sync")
	}
	for _, fn := range change {
		fn(req)
	}
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	return w
}

func (s *offlineSyncServer) actor(t *testing.T, id int, name string) models.Actress {
	t.Helper()
	a := models.Actress{DMMID: id, FirstName: fmt.Sprintf("Managed%d", id), LastName: "Actor", JapaneseName: name, Aliases: "Keep local metadata", ThumbURL: "https://example.invalid/keep.jpg"}
	require.NoError(t, s.probe.ImportUpsert(t.Context(), &a))
	st, err := s.probe.FindByID(t.Context(), a.ID)
	require.NoError(t, err)
	return *st
}

func (s *offlineSyncServer) review(t *testing.T, bearer string, actorID uint, sourceKey string) actressnamesync.Review {
	t.Helper()
	return decodeAs[actressnamesync.Review](t, s.request(t, "POST", "/reviews", bearer, fmt.Sprintf(`{"choices":[{"actress_id":%d,"source_key":%q}]}`, actorID, sourceKey)), 201)
}

func confirmBody(id string) string { return fmt.Sprintf(`{"review_id":%q,"confirmed":true}`, id) }

func assertOfflineSyncRows(t *testing.T, db *database.DB, jobs, tasks, bindings int64) {
	t.Helper()
	for tbl, want := range map[string]int64{"actress_sync_jobs": jobs, "actress_sync_tasks": tasks, "actress_sync_bindings": bindings} {
		var n int64
		require.NoError(t, db.Table(tbl).Count(&n).Error)
		require.Equal(t, want, n, tbl)
	}
}

func TestOfflineNameSyncAPIAuthenticatedConfirmAndRestart(t *testing.T) {
	f := newOfflineSyncFixture(t)
	s := f.open(t, nil)
	actor, other := s.actor(t, 7, "旧名"), s.actor(t, 8, "別の旧名")
	require.NoError(t, s.db.Create(&models.Movie{ContentID: "sync-api-film", ID: "sync-api-film", Title: "Fixture", RenderGeneration: 9}).Error)
	credit := models.MovieCredit{MovieContentID: "sync-api-film", ActressID: actor.ID, CreditedName: "Original reported name", CreditedJapaneseName: "Original reported Japanese", Source: "dmm", Origin: string(models.CreditOriginScrape), UserOverride: true, OverrideName: "Manual display", Suppressed: true}
	require.NoError(t, s.db.Create(&credit).Error)
	require.NoError(t, s.db.Create(&models.ActressTranslation{ActressID: actor.ID, Language: "en", DisplayName: "Stale translation"}).Error)

	status := decodeAs[actressnamesync.SourceInfo](t, s.request(t, "GET", "/status", f.ownerToken, ""), 200)
	require.True(t, status.Enabled && status.Available && status.RestartRequiredForConfigChanges)
	require.Equal(t, f.digest, status.ArtifactDigest)
	sid, err := s.auth.Login("offline-sync-owner", "disposable-test-password", false)
	require.NoError(t, err)
	decodeAs[actressnamesync.SourceInfo](t, s.request(t, "GET", "/status", "", "", func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "javinizer_session", Value: sid}) }), 200)
	require.Equal(t, 401, s.request(t, "GET", "/status?session="+sid, "", "").Code)
	sources := decodeAs[actressnamesync.SourcePage](t, s.request(t, "GET", "/sources?q=r18-only-900&limit=1", f.ownerToken, ""), 200)
	require.Len(t, sources.Items, 1)
	require.Equal(t, f.sourceKeys[0], sources.Items[0].SourceKey)
	require.Equal(t, "新しい名前", sources.Items[0].JapaneseName)

	review, abandoned := s.review(t, f.ownerToken, actor.ID, sources.Items[0].SourceKey), s.review(t, f.ownerToken, other.ID, f.sourceKeys[1])
	require.Equal(t, "新しい名前", review.Proposals[0].AfterName)
	assertOfflineSyncRows(t, s.db, 0, 0, 0)
	for _, p := range []string{"/status", "/sources", "/jobs"} {
		require.Equal(t, 401, s.request(t, "GET", p, "", "").Code)
	}
	cb := confirmBody(review.ReviewID)
	require.Equal(t, 401, s.request(t, "POST", "/jobs", "", cb).Code)
	require.Equal(t, 403, s.request(t, "POST", "/jobs", f.ownerToken, cb, func(r *http.Request) { r.Header.Set("Origin", "https://attacker.invalid") }).Code)
	require.Equal(t, 403, s.request(t, "POST", "/jobs", f.ownerToken, cb, func(r *http.Request) { r.Header.Del("X-Requested-With") }).Code)
	require.Equal(t, 403, s.request(t, "POST", "/jobs", f.otherToken, cb).Code)
	for _, b := range []string{
		fmt.Sprintf(`{"review_id":%q,"confirmed":false}`, review.ReviewID),
		fmt.Sprintf(`{"review_id":%q,"confirmed":true,"after_name":"Injected"}`, review.ReviewID),
		fmt.Sprintf(`{"review_id":%q,"confirmed":true,"artifact_directory":"/tmp/client-selected"}`, review.ReviewID),
		fmt.Sprintf(`{"review_id":%q,"confirmed":true,"principal":"token:offline-sync-owner"}`, review.ReviewID),
		fmt.Sprintf(`{"review_id":%q,"confirmed":false,"confirmed":true}`, review.ReviewID),
	} {
		require.Equal(t, 400, s.request(t, "POST", "/jobs", f.ownerToken, b).Code)
	}
	job := decodeAs[actressnamesync.JobView](t, s.request(t, "POST", "/jobs", f.ownerToken, cb), 202)
	applied := awaitOfflineSync(t, s.probe.applied, "committed worker result")
	require.NoError(t, applied.err)
	require.Equal(t, "applied", applied.receipt.Status)
	assertOfflineSyncRows(t, s.db, 1, 1, 1)
	after, err := s.probe.FindByID(t.Context(), actor.ID)
	require.NoError(t, err)
	require.Equal(t, "新しい名前", after.JapaneseName)
	require.Equal(t, actor.ThumbURL, after.ThumbURL)
	var afterCredit models.MovieCredit
	require.NoError(t, s.db.First(&afterCredit, credit.ID).Error)
	require.Equal(t, credit, afterCredit)
	var trCnt, alCnt int64
	require.NoError(t, s.db.Model(&models.ActressTranslation{}).Where("actress_id = ?", actor.ID).Count(&trCnt).Error)
	require.NoError(t, s.db.Model(&models.ActressAlias{}).Where("alias_name = ?", "Untrusted source alias").Count(&alCnt).Error)
	require.Zero(t, trCnt+alCnt)

	jp := "/jobs/" + job.ID
	require.Equal(t, "completed", decodeAs[actressnamesync.JobView](t, s.request(t, "GET", jp, f.ownerToken, ""), 200).Status)
	taskResp := s.request(t, "GET", jp+"/tasks?limit=1", f.ownerToken, "")
	tasks := decodeAs[actressnamesync.TaskPage](t, taskResp, 200)
	require.Len(t, tasks.Items, 1)
	require.Equal(t, "applied", tasks.Items[0].Status)
	for _, priv := range []string{"actor_token", "lease_owner", "lease_generation", "request_key", f.artifactDir} {
		require.NotContains(t, taskResp.Body.String(), priv)
	}
	require.Len(t, decodeAs[actressnamesync.JobPage](t, s.request(t, "GET", "/jobs?limit=2", f.ownerToken, ""), 200).Items, 1)
	storedTok, err := s.db.Repositories().ApiTokenRepo.FindByID(t.Context(), "offline-sync-owner")
	require.NoError(t, err)
	require.NotNil(t, storedTok.LastUsedAt)

	s.close(t)
	reopened := f.open(t, nil)
	require.Equal(t, job.ID, decodeAs[actressnamesync.JobView](t, reopened.request(t, "POST", "/jobs", f.ownerToken, cb), 202).ID)
	require.Equal(t, tasks.Items, decodeAs[actressnamesync.TaskPage](t, reopened.request(t, "GET", jp+"/tasks", f.ownerToken, ""), 200).Items)
	require.Equal(t, 410, reopened.request(t, "POST", "/jobs", f.ownerToken, confirmBody(abandoned.ReviewID)).Code)
	require.Equal(t, 410, reopened.request(t, "POST", "/jobs", f.otherToken, cb).Code)
	assertOfflineSyncRows(t, reopened.db, 1, 1, 1)
}

func TestOfflineNameSyncAPICancelShutdownAndMissingSnapshot(t *testing.T) {
	t.Run("cancel fences real worker", func(t *testing.T) {
		f, entered, release := newOfflineSyncFixture(t), make(chan struct{}), make(chan struct{})
		var once, relOnce sync.Once
		s := f.open(t, func(p *offlineSyncRepositoryProbe) {
			p.beforeApply = func(ctx context.Context) {
				once.Do(func() { close(entered) })
				select {
				case <-release:
				case <-ctx.Done():
				}
			}
		})
		t.Cleanup(func() { relOnce.Do(func() { close(release) }) })
		review := s.review(t, f.ownerToken, s.actor(t, 21, "取消前の名前").ID, f.sourceKeys[0])
		job := decodeAs[actressnamesync.JobView](t, s.request(t, "POST", "/jobs", f.ownerToken, confirmBody(review.ReviewID)), 202)
		awaitOfflineSync(t, entered, "lease")
		jp := "/jobs/" + job.ID
		require.Equal(t, "running", decodeAs[actressnamesync.JobView](t, s.request(t, "GET", jp, f.ownerToken, ""), 200).Status)
		require.Equal(t, 400, s.request(t, "POST", jp+"/cancel", f.ownerToken, `{"confirmed":false}`).Code)
		require.True(t, decodeAs[actressnamesync.JobView](t, s.request(t, "POST", jp+"/cancel", f.ownerToken, `{"confirmed":true}`), 200).Cancelled)
		relOnce.Do(func() { close(release) })
		require.ErrorIs(t, awaitOfflineSync(t, s.probe.applied, "fenced apply").err, database.ErrActressSyncLease)
		tasks := decodeAs[actressnamesync.TaskPage](t, s.request(t, "GET", jp+"/tasks", f.ownerToken, ""), 200)
		require.Equal(t, "cancelled", tasks.Items[0].Status)
		require.Equal(t, "job_cancelled", tasks.Items[0].Reason)
	})

	t.Run("shutdown joins and missing snapshot stays cancelable", func(t *testing.T) {
		f, entered, cancelled, release, returned := newOfflineSyncFixture(t), make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
		var once, relOnce sync.Once
		s := f.open(t, func(p *offlineSyncRepositoryProbe) {
			p.beforeDue = func(ctx context.Context) {
				once.Do(func() { close(entered); <-ctx.Done(); close(cancelled); <-release })
			}
			p.afterDue = func() { close(returned) }
		})
		t.Cleanup(func() { relOnce.Do(func() { close(release) }) })
		awaitOfflineSync(t, entered, "initial due")
		review := s.review(t, f.ownerToken, s.actor(t, 31, "失われた証拠の旧名").ID, f.sourceKeys[0])
		job := decodeAs[actressnamesync.JobView](t, s.request(t, "POST", "/jobs", f.ownerToken, confirmBody(review.ReviewID)), 202)
		done := make(chan struct{})
		go func() { s.rt.Shutdown(); close(done) }()
		awaitOfflineSync(t, cancelled, "cancellation")
		relOnce.Do(func() { close(release) })
		awaitOfflineSync(t, done, "shutdown join")
		<-returned
		s.close(t)
		require.NoError(t, os.Remove(filepath.Join(f.artifactDir, f.digest+".ndjson")))
		reopened := f.open(t, nil)
		prob := awaitOfflineSync(t, reopened.probe.problem, "missing snapshot problem")
		require.NoError(t, prob.err)
		require.Equal(t, database.ActressSyncProblemSnapshotMissing, prob.code)
		stResp := reopened.request(t, "GET", "/status", f.ownerToken, "")
		st := decodeAs[actressnamesync.SourceInfo](t, stResp, 200)
		require.True(t, st.Enabled && !st.Available)
		require.Equal(t, "snapshot_unavailable", st.Code)
		require.NotContains(t, stResp.Body.String(), f.artifactDir)
		require.Equal(t, 503, reopened.request(t, "GET", "/sources", f.ownerToken, "").Code)
		jp := "/jobs/" + job.ID
		require.Equal(t, "blocked", decodeAs[actressnamesync.JobView](t, reopened.request(t, "GET", jp, f.ownerToken, ""), 200).Status)
		require.Equal(t, database.ActressSyncProblemSnapshotMissing, decodeAs[actressnamesync.TaskPage](t, reopened.request(t, "GET", jp+"/tasks", f.ownerToken, ""), 200).Items[0].ProblemCode)
		require.True(t, decodeAs[actressnamesync.JobView](t, reopened.request(t, "POST", jp+"/cancel", f.ownerToken, `{"confirmed":true}`), 200).Cancelled)
		assertOfflineSyncRows(t, reopened.db, 1, 1, 1)
	})
}

func TestOfflineNameSyncExplicitReloadKeepsUnconfirmedConsentForSameDigest(t *testing.T) {
	f := newOfflineSyncFixture(t)
	s := f.open(t, nil)
	review := s.review(t, f.ownerToken, s.actor(t, 8123, "旧名").ID, f.sourceKeys[0])
	cfg := s.rt.Snapshot().Config().Clone()
	cfg.Metadata.ActressDatabase.OfflineNameSync = config.OfflineNameSyncConfig{Enabled: false, ArtifactDirectory: filepath.Join(t.TempDir(), "different"), MaxAgeHours: 240, MaxQueuedJobs: 1, MaxQueuedTasks: 1}
	s.rt.ReplaceReloadable(cfg, s.rt.Snapshot().Registry())
	info := decodeAs[actressnamesync.SourceInfo](t, s.request(t, "POST", "/sources/reload", f.ownerToken, `{}`), 200)
	require.Equal(t, f.digest, info.ArtifactDigest)
	require.True(t, info.Enabled && info.Available && info.RestartRequiredForConfigChanges)
	require.Equal(t, int64(24*60*60), info.MaxAgeSeconds)
	assertOfflineSyncRows(t, s.db, 0, 0, 0)
	require.Equal(t, f.digest, decodeAs[actressnamesync.SourcePage](t, s.request(t, "GET", "/sources?artifact_digest="+f.digest, f.ownerToken, ""), 200).ArtifactDigest)
	require.Equal(t, f.digest, decodeAs[actressnamesync.JobView](t, s.request(t, "POST", "/jobs", f.ownerToken, confirmBody(review.ReviewID)), 202).SnapshotDigest)
}
