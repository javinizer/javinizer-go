package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/auth"
	"github.com/javinizer/javinizer-go/internal/api/batch"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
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

type replacementItem struct {
	ID          uint   `json:"id"`
	Original    string `json:"original"`
	Replacement string `json:"replacement"`
}

type importSummary struct {
	Imported int `json:"imported"`
	Skipped  int `json:"skipped"`
}

func setupTestDB(t *testing.T) *database.DB {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	db, err := database.New(&database.Config{Type: "sqlite", DSN: dbPath + "?_journal_mode=WAL&_busy_timeout=10000"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return db
}

func setupCompleteServer(t *testing.T) (*gin.Engine, *core.APIDeps) {
	t.Helper()
	db := setupTestDB(t)
	cfg := config.DefaultConfig(nil, nil)
	cfg.Logging = config.LoggingConfig{Level: "error"}
	cfg.Scrapers = config.ScrapersConfig{Priority: []string{"r18dev", "dmm"}}
	cfg.API = config.APIConfig{Security: config.SecurityConfig{AllowedOrigins: []string{"http://localhost:8080"}, AllowedDirectories: []string{t.TempDir()}}}
	deps := &core.APIDeps{
		CoreDeps:   &commandutil.CoreDeps{ScraperRegistry: scraperutil.NewScraperRegistry(), DB: db},
		ConfigFile: filepath.Join(t.TempDir(), "config.yaml"),
		Repos:      db.Repositories(),
		JobStore:   worker.NewJobStore(nil, nil, nil, "", nil, nil),
	}
	rt := core.NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	rt.Runtime = core.NewRuntimeState()
	testkit.SetTestRuntime(deps, rt)
	deps.TokenStore = core.NewTokenStore()
	router := NewServer(testkit.GetTestRuntime(deps))
	t.Cleanup(func() { cleanupServerHub(t, deps) })
	return router, deps
}

func TestE2E_ReplacementsAndActressImport(t *testing.T) {
	router, deps := setupFullTestServer(t)
	for _, tc := range []struct {
		base, orig, repl, upd string
	}{
		{"/api/v1/genres/replacements", "Blow", "Blowjob", "Oral"},
		{"/api/v1/words/replacements", "censored", "uncensored", "redacted"},
	} {
		t.Run(tc.base, func(t *testing.T) {
			cb, _ := json.Marshal(replacementItem{Original: tc.orig, Replacement: tc.repl})
			w := serveReq(router, "POST", tc.base, bytes.NewReader(cb), "Content-Type", "application/json", "Origin", "http://localhost:8080")
			require.Equal(t, 201, w.Code)
			var created replacementItem
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
			assert.Equal(t, tc.orig, created.Original)
			assert.Equal(t, 200, serveReq(router, "GET", tc.base, nil, "Origin", "http://localhost:8080").Code)
			ub, _ := json.Marshal(replacementItem{Original: tc.orig, Replacement: tc.upd})
			assert.Equal(t, 200, serveReq(router, "PUT", tc.base, bytes.NewReader(ub), "Content-Type", "application/json", "Origin", "http://localhost:8080").Code)
			assert.Equal(t, 200, serveReq(router, "DELETE", fmt.Sprintf("%s?id=%d", tc.base, created.ID), nil, "Origin", "http://localhost:8080").Code)

			imp, _ := json.Marshal(map[string]any{"replacements": []replacementItem{{Original: "Action", Replacement: "アクション"}, {Original: "Drama", Replacement: "ドラマ"}}})
			for range 3 {
				wi := serveReq(router, "POST", tc.base+"/import", bytes.NewReader(imp), "Content-Type", "application/json", "Origin", "http://localhost:8080")
				assert.Equal(t, 200, wi.Code)
			}
			var exported []replacementItem
			we := serveReq(router, "GET", tc.base+"/export", nil, "Origin", "http://localhost:8080")
			require.Equal(t, 200, we.Code)
			require.NoError(t, json.Unmarshal(we.Body.Bytes(), &exported))
			require.Len(t, exported, 2)
			assert.Equal(t, 400, serveReq(router, "POST", tc.base+"/import", strings.NewReader("{bad"), "Content-Type", "application/json").Code)
		})
	}

	imp, _ := json.Marshal(map[string]any{"actresses": []map[string]any{
		{"dmm_id": 10001, "japanese_name": "テストA", "first_name": "TestA", "last_name": "Actress"},
		{"dmm_id": 10002, "japanese_name": "テストB", "first_name": "TestB", "last_name": "Actress"},
	}})
	w := serveReq(router, "POST", "/api/v1/actresses/import", bytes.NewReader(imp), "Content-Type", "application/json", "Origin", "http://localhost:8080")
	require.Equal(t, 200, w.Code)
	var sum importSummary
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &sum))
	assert.Equal(t, 2, sum.Imported)
	wl := serveReq(router, "GET", "/api/v1/actresses", nil, "Origin", "http://localhost:8080")
	assert.Contains(t, wl.Body.String(), "テストA")
	assert.Contains(t, wl.Body.String(), "テストB")
	assert.Equal(t, 400, serveReq(router, "POST", "/api/v1/actresses/import", strings.NewReader("{{bad"), "Content-Type", "application/json").Code)
	_, _ = deps.Repos.ActressRepo.List(context.TODO(), 10, 0)
}

func TestCompleteAPI_SmokeEndpoints(t *testing.T) {
	r, _ := setupCompleteServer(t)
	assert.NotEqual(t, 404, serveReq(r, "POST", "/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"wrong"}`), "Content-Type", "application/json").Code)
	assert.NotEqual(t, 404, serveReq(r, "POST", "/api/v1/proxy/test", strings.NewReader(`{"url":"http://example.com","type":"http"}`), "Content-Type", "application/json").Code)
	assert.Equal(t, 200, serveReq(r, "GET", "/api/v1/config", nil).Code)
	_ = serveReq(r, "PUT", "/api/v1/config", strings.NewReader(`{"logging":{"level":"debug"}}`), "Content-Type", "application/json")
	assert.NotEqual(t, 404, serveReq(r, "POST", "/api/v1/batch/scrape", strings.NewReader(`{"source_path":"/tmp","dest_path":"/tmp"}`), "Content-Type", "application/json").Code)
}

func TestComprehensiveE2E(t *testing.T) {
	router, deps := setupCompleteServer(t)
	var sessionCookie string
	doReq := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var r io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			require.NoError(t, err)
			r = bytes.NewReader(b)
		}
		hdrs := []string{"Content-Type", "application/json", "Origin", "http://localhost:8080"}
		if sessionCookie != "" {
			hdrs = append(hdrs, "Cookie", "javinizer_session="+sessionCookie)
		}
		return serveReq(router, method, path, r, hdrs...)
	}
	parse := func(w *httptest.ResponseRecorder, dst any) {
		t.Helper()
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), dst), w.Body.String())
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

		var st map[string]any
		parse(doReq("GET", "/api/v1/auth/status", nil), &st)
		assert.Equal(t, true, st["initialized"])
		w := doReq("POST", "/api/v1/auth/login", map[string]any{"username": "admin", "password": "adminpassword123", "remember_me": true})
		require.Equal(t, 200, w.Code)
		sessionCookie = cookieOf(w)
		require.NotEmpty(t, sessionCookie)
		parse(doReq("GET", "/api/v1/auth/status", nil), &st)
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
		var resp map[string]any
		parse(doReq("GET", "/api/v1/movies/E2E-001", nil), &resp)
		assert.Equal(t, "E2E-001", resp["movie"].(map[string]any)["code"])
		assert.Equal(t, 200, doReq("GET", "/api/v1/movies?limit=1&offset=0", nil).Code)
		assert.Equal(t, 404, doReq("GET", "/api/v1/movies/NOEXIST-999", nil).Code)
		require.NoError(t, deps.Repos.MovieRepo.Delete(context.Background(), "E2E-001"))
		assert.Equal(t, 404, doReq("GET", "/api/v1/movies/E2E-001", nil).Code)
	})

	t.Run("ActressesGenresWords", func(t *testing.T) {
		var created map[string]any
		parse(doReq("POST", "/api/v1/actresses", map[string]any{"first_name": "Hanako", "last_name": "Yamada", "japanese_name": "山田花子", "dmm_id": 12345}), &created)
		idStr := fmt.Sprintf("%.0f", created["id"].(float64))
		assert.Equal(t, 200, doReq("GET", "/api/v1/actresses/"+idStr, nil).Code)
		assert.Equal(t, 200, doReq("GET", "/api/v1/actresses/search?q=Yamada", nil).Code)
		var updated map[string]any
		parse(doReq("PUT", "/api/v1/actresses/"+idStr, map[string]any{"first_name": "Hanako", "last_name": "Suzuki", "japanese_name": "鈴木花子", "dmm_id": 12345}), &updated)
		assert.Equal(t, "Suzuki", updated["last_name"])
		assert.Equal(t, 200, doReq("DELETE", "/api/v1/actresses/"+idStr, nil).Code)
		assert.Equal(t, 404, doReq("GET", "/api/v1/actresses/"+idStr, nil).Code)

		for _, tc := range []struct{ base, orig, repl, impOrig string }{
			{"/api/v1/genres/replacements", "Blow", "Blowjob", "ActionRepl"},
			{"/api/v1/words/replacements", "censored", "uncensored", "blur"},
		} {
			assert.Equal(t, 200, doReq("GET", tc.base, nil).Code)
			var c map[string]any
			parse(doReq("POST", tc.base, map[string]any{"original": tc.orig, "replacement": tc.repl}), &c)
			assert.Equal(t, 200, doReq("PUT", tc.base, map[string]any{"original": tc.orig, "replacement": "updated"}).Code)
			assert.Equal(t, 200, doReq("GET", tc.base+"/export", nil).Code)
			var impResp map[string]any
			parse(doReq("POST", tc.base+"/import", map[string]any{"replacements": []map[string]any{{"original": tc.impOrig, "replacement": "r"}}}), &impResp)
			assert.Equal(t, 1.0, impResp["imported"])
			assert.Equal(t, 200, doReq("DELETE", fmt.Sprintf("%s?id=%.0f", tc.base, c["id"].(float64)), nil).Code)
			assert.Equal(t, 200, doReq("DELETE", tc.base+"?original="+tc.impOrig, nil).Code)
		}
		assert.Equal(t, 200, doReq("GET", "/api/v1/genres", nil).Code)

		var impA map[string]any
		parse(doReq("POST", "/api/v1/actresses/import", map[string]any{"actresses": []map[string]any{{"dmm_id": 20001, "japanese_name": "インポートA", "first_name": "ImportA", "last_name": "Test"}}}), &impA)
		assert.Equal(t, 1.0, impA["imported"])
		var expA []any
		parse(doReq("GET", "/api/v1/actresses/export", nil), &expA)
		assert.NotEmpty(t, expA)
		assert.Equal(t, 400, serveReq(router, "POST", "/api/v1/actresses/import", strings.NewReader("not json"), "Content-Type", "application/json", "Origin", "http://localhost:8080", "Cookie", "javinizer_session="+sessionCookie).Code)
	})

	t.Run("JobsEventsHistoryConfig", func(t *testing.T) {
		assert.Equal(t, 200, doReq("GET", "/api/v1/jobs", nil).Code)
		assert.Equal(t, 404, doReq("GET", "/api/v1/jobs/nonexistent-job-id", nil).Code)
		assert.Contains(t, []int{200, 404}, doReq("GET", "/api/v1/jobs/nonexistent-job-id/operations", nil).Code)
		assert.Contains(t, []int{200, 404, 403}, doReq("GET", "/api/v1/jobs/nonexistent-job-id/revert-check", nil).Code)

		for i := range 3 {
			require.NoError(t, deps.Repos.EventRepo.Create(context.Background(), &models.Event{EventType: models.EventCategoryScraper, Severity: models.SeverityInfo, Message: fmt.Sprintf("e %d", i), Source: "e2e-test"}))
			require.NoError(t, deps.Repos.HistoryRepo.Create(context.Background(), &models.History{MovieID: fmt.Sprintf("HIST-E2E-%03d", i), Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess}))
		}
		assert.Equal(t, 200, doReq("GET", "/api/v1/events?type=scraper&severity=info&source=e2e-test", nil).Code)
		assert.Equal(t, 200, doReq("GET", "/api/v1/events/stats", nil).Code)
		assert.Equal(t, 200, doReq("DELETE", "/api/v1/events?older_than_days=365", nil).Code)

		var hResp map[string]any
		parse(doReq("GET", "/api/v1/history", nil), &hResp)
		assert.GreaterOrEqual(t, hResp["total"], 1.0)
		assert.Equal(t, 200, doReq("GET", "/api/v1/history?operation=scrape&status=success&movie_id=HIST-E2E-000", nil).Code)
		assert.Equal(t, 200, doReq("GET", "/api/v1/history/stats", nil).Code)
		if recs, ok := hResp["records"].([]any); ok && len(recs) > 0 {
			if id, ok := recs[0].(map[string]any)["id"].(float64); ok {
				assert.Equal(t, 200, doReq("DELETE", fmt.Sprintf("/api/v1/history/%d", int(id)), nil).Code)
			}
		}

		var cfgResp map[string]any
		parse(doReq("GET", "/api/v1/config", nil), &cfgResp)
		assert.Contains(t, cfgResp, "config_file_path")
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
		wm := doReq("POST", "/api/v1/translation/models", map[string]any{"provider": "openai", "base_url": upstream.URL + "/v1", "api_key": "test-key"})
		require.Equal(t, 200, wm.Code)
		assert.JSONEq(t, `{"models":["fixture-model"]}`, wm.Body.String())
		assert.Equal(t, int64(1), modelReqs.Load())
		assert.Equal(t, 200, doReq("GET", "/api/v1/scrapers", nil).Code)

		t.Setenv("JAVINIZER_DATA_DIR", "")
		assert.Equal(t, 200, doReq("GET", "/api/v1/version", nil).Code)
		mockVersionRelease(t)
		assert.Equal(t, 200, doReq("GET", "/api/v1/version", nil).Code)
		var ver map[string]any
		parse(doReq("POST", "/api/v1/version/check", nil), &ver)
		assert.Equal(t, "v99.0.0", ver["latest"])

		var created map[string]any
		parse(doReq("POST", "/api/v1/tokens", map[string]any{"name": "e2e-test-token"}), &created)
		tid, rawTok := created["id"].(string), created["token"].(string)
		assert.Contains(t, rawTok, "jv_")
		var tokList map[string]any
		parse(doReq("GET", "/api/v1/tokens", nil), &tokList)
		assert.Equal(t, 1.0, tokList["count"])
		assert.Equal(t, 200, serveReq(router, "GET", "/api/v1/version", nil, "Authorization", "Bearer "+rawTok).Code)
		var regen map[string]any
		parse(doReq("POST", "/api/v1/tokens/"+tid+"/regenerate", nil), &regen)
		assert.NotEqual(t, rawTok, regen["token"].(string))
		assert.Equal(t, 401, serveReq(router, "GET", "/api/v1/version", nil, "Authorization", "Bearer "+rawTok).Code)
		assert.Equal(t, 200, doReq("DELETE", "/api/v1/tokens/"+tid, nil).Code)
		assert.Equal(t, 404, doReq("DELETE", "/api/v1/tokens/nonexistent-id", nil).Code)

		assert.Contains(t, []int{200, 500}, doReq("GET", "/api/v1/batch", nil).Code)
		assert.Equal(t, 404, doReq("GET", "/api/v1/batch/nonexistent-job-id", nil).Code)
		assert.Equal(t, 404, doReq("POST", "/api/v1/batch/nonexistent-job-id/cancel", nil).Code)
		assert.Equal(t, 404, doReq("DELETE", "/api/v1/batch/nonexistent-job-id", nil).Code)
		assert.Equal(t, 200, doReq("GET", "/health", nil).Code)
		assert.Contains(t, []int{404, 500}, doReq("POST", "/api/v1/scrape", map[string]any{"id": "IPX-001"}).Code)
		assert.Equal(t, 400, doReq("POST", "/api/v1/scrape", map[string]any{}).Code)
		assert.Contains(t, []int{400, 404, 500}, doReq("POST", "/api/v1/movies/NOEXIST/rescrape", map[string]any{"selected_scrapers": []string{"r18dev"}}).Code)
		assert.Equal(t, 400, doReq("GET", "/api/v1/actresses/0", nil).Code)
		assert.Equal(t, 400, doReq("POST", "/api/v1/actresses", map[string]any{"dmm_id": -1}).Code)
		assert.Equal(t, 400, doReq("POST", "/api/v1/genres/replacements", map[string]any{"replacement": "test"}).Code)
		assert.Equal(t, 400, doReq("DELETE", "/api/v1/genres/replacements", nil).Code)
		assert.Equal(t, 404, doReq("GET", "/api/v1/nonexistent", nil).Code)
		assert.Contains(t, []int{403, 409}, doReq("POST", "/api/v1/auth/setup", map[string]any{"username": "newadmin", "password": "newpassword123"}).Code)
		assert.Equal(t, 400, doReq("DELETE", "/api/v1/events", nil).Code)
		assert.Equal(t, 400, doReq("DELETE", "/api/v1/events?older_than_days=0", nil).Code)
		assert.Equal(t, 400, serveReq(router, "PUT", "/api/v1/config", strings.NewReader("{bad json"), "Content-Type", "application/json", "Origin", "http://localhost:8080", "Cookie", "javinizer_session="+sessionCookie).Code)
		var spec map[string]any
		parse(doReq("GET", "/docs/openapi.json", nil), &spec)
		assert.Contains(t, spec, "info")
		assert.Equal(t, 200, doReq("GET", "/docs", nil).Code)
	})
}

func TestIntegrationMovieCRUDOperations(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, deps := setupFullTestServer(t)
	require.NoError(t, deps.CoreDeps.DB.Create(&models.Movie{ContentID: "IPX-123", ID: "IPX-123", Title: "Integration Test Movie", DisplayTitle: "IPX-123 Integration Test Movie", ReleaseYear: 2024}).Error)
	wl := serveReq(router, "GET", "/api/v1/movies", nil, "Origin", "http://localhost:8080")
	assert.Equal(t, 200, wl.Code)
	assert.Contains(t, wl.Body.String(), "IPX-123")
	assert.Equal(t, "http://localhost:8080", wl.Header().Get("Access-Control-Allow-Origin"))
	assert.Equal(t, 200, serveReq(router, "GET", "/api/v1/movies/IPX-123", nil).Code)
	assert.Equal(t, 404, serveReq(router, "GET", "/api/v1/movies/NONEXIST-999", nil).Code)
	var retrieved models.Movie
	require.NoError(t, deps.CoreDeps.DB.First(&retrieved, "content_id = ?", "IPX-123").Error)
	assert.Equal(t, 2024, retrieved.ReleaseYear)
}

func TestBatchScrapeRejectsClaimedHostWithoutProductID(t *testing.T) {
	origTransport := http.DefaultTransport
	tr := origTransport.(*http.Transport).Clone()
	var outboundCalls atomic.Int64
	deny := func(context.Context, string, string) (net.Conn, error) {
		outboundCalls.Add(1)
		return nil, fmt.Errorf("unexpected outbound request")
	}
	tr.DialContext, tr.DialTLSContext = deny, deny
	http.DefaultTransport = tr
	t.Cleanup(func() {
		http.DefaultTransport = origTransport
		tr.CloseIdleConnections()
		require.Zero(t, outboundCalls.Load())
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
	cfg.Database.DSN = filepath.Join(root, "catalog.db")
	cfg.System.TempDir = tempDir
	cfg.System.VersionCheckEnabled = false
	cfg.System.ImageCacheEnabled = false
	cfg.System.ImageCacheTTLHours = 0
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
	body, err := json.Marshal(BatchScrapeRequest{Files: []string{fp}, ManualInputs: map[string]string{fp: manualURL}, SelectedScrapers: []string{"mgstage"}})
	require.NoError(t, err)
	w := serveReq(router, http.MethodPost, "/api/v1/batch/scrape", bytes.NewReader(body), "Content-Type", "application/json")
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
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

type manualScrapeFixture struct {
	*e2emock.Scraper
	imageURL string
}

func (s *manualScrapeFixture) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	r, err := s.Scraper.Search(ctx, id)
	if r != nil {
		r.CoverURL, r.PosterURL = s.imageURL, s.imageURL
	}
	return r, err
}

func TestE2E_ManualScrapeInputAndOrphanKey(t *testing.T) {
	dir := t.TempDir()
	var imgBuf bytes.Buffer
	require.NoError(t, jpeg.Encode(&imgBuf, image.NewRGBA(image.Rect(0, 0, 20, 30)), nil))
	var imgReqs atomic.Int64
	artwork := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		Logging:  config.LoggingConfig{Level: "error"},
		System:   config.SystemConfig{TempDir: t.TempDir()},
		Scrapers: config.ScrapersConfig{Priority: []string{e2emock.Name}},
		API:      config.APIConfig{Security: config.SecurityConfig{AllowedDirectories: []string{dir}}},
		Output:   config.OutputConfig{Download: config.OutputDownloadConfig{DownloadTimeout: 2}},
	}
	deps := testkit.CreateTestDeps(t, cfg, "")
	deps.CoreDeps.ScraperRegistry.RegisterInstance(&manualScrapeFixture{Scraper: &e2emock.Scraper{}, imageURL: artwork.URL + "/poster.jpg"})
	r := gin.New()
	batch.RegisterRoutes(r.Group(""), testkit.GetTestRuntime(deps))

	orphanBody, _ := json.Marshal(map[string]any{"files": []string{fp}, "manual_inputs": map[string]string{filepath.Join(dir, "NONEXISTENT-999.mp4"): "GOOD-999"}})
	wo := serveReq(r, "POST", "/batch/scrape", bytes.NewReader(orphanBody), "Content-Type", "application/json")
	assert.Equal(t, 400, wo.Code)
	assert.Contains(t, wo.Body.String(), "is not in files")
	assert.Zero(t, imgReqs.Load())

	okBody, _ := json.Marshal(map[string]any{"files": []string{fp}, "manual_inputs": map[string]string{fp: "GOOD-999"}})
	ws := serveReq(r, "POST", "/batch/scrape", bytes.NewReader(okBody), "Content-Type", "application/json")
	require.Equal(t, 200, ws.Code, ws.Body.String())
	var sr struct {
		JobID string `json:"job_id"`
	}
	require.NoError(t, json.Unmarshal(ws.Body.Bytes(), &sr))
	var jr struct {
		Status  string                                `json:"status"`
		Results map[string]*contracts.BatchFileResult `json:"results"`
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		wg := serveReq(r, "GET", "/batch/"+sr.JobID+"?include_data=true", nil)
		if wg.Code == 200 {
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
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("scrape result never materialized (status=%s)", jr.Status)
}
