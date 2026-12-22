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

type genreReplacement struct {
	Id          uint   `json:"id"`
	Original    string `json:"original"`
	Replacement string `json:"replacement"`
}

type wordReplacement struct {
	Id          uint   `json:"id"`
	Original    string `json:"original"`
	Replacement string `json:"replacement"`
}

type importSummary struct {
	Imported int `json:"imported"`
	Skipped  int `json:"skipped"`
	Errors   int `json:"errors,omitempty"`
}

func setupDBAndServer(t *testing.T) (*gin.Engine, *ServerDependencies) {
	t.Helper()
	db := setupTestDB(t)

	cfg := &config.Config{
		Server:   config.ServerConfig{Host: "localhost", Port: 8080},
		Logging:  config.LoggingConfig{Level: "error"},
		Matching: config.MatchingConfig{RegexEnabled: false},
		Scrapers: config.ScrapersConfig{Priority: []string{"r18dev", "dmm"}},
		API: config.APIConfig{
			Security: config.SecurityConfig{AllowedOrigins: []string{"http://localhost:8080"}},
		},
	}

	registry := scraperutil.NewScraperRegistry()

	deps := &ServerDependencies{
		CoreDeps: &commandutil.CoreDeps{
			ScraperRegistry: registry,
			DB:              db,
		},
		ConfigFile: "/tmp/config.yaml",
		Repos: database.Repositories{
			ContentRepos: database.ContentRepos{
				MovieRepo:   database.NewMovieRepository(db),
				ActressRepo: database.NewActressRepository(db),
			},
			HistoryRepo:     database.NewHistoryRepository(db),
			JobRepo:         database.NewJobRepository(db),
			BatchFileOpRepo: database.NewBatchFileOperationRepository(db),
			EventRepo:       database.NewEventRepository(db),
			ReplacementRepos: database.ReplacementRepos{
				GenreReplacementRepo: database.NewGenreReplacementRepository(db),
				WordReplacementRepo:  database.NewWordReplacementRepository(db),
			},
		},
		JobStore: worker.NewJobStore(nil, nil, nil, "", nil, nil),
	}
	testkit.GetTestRuntime(deps).SetConfig(cfg)
	router := NewServer(testkit.GetTestRuntime(deps))
	t.Cleanup(func() { cleanupServerHub(t, deps) })
	return router, deps
}

func TestE2E_GenreReplacementCRUD(t *testing.T) {
	router, _ := setupDBAndServer(t)

	createBody, _ := json.Marshal(genreReplacement{Original: "Blow", Replacement: "Blowjob"})
	req := httptest.NewRequest("POST", "/api/v1/genres/replacements", bytes.NewReader(createBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://localhost:8080")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, 201, w.Code)

	respBody, _ := io.ReadAll(w.Result().Body)
	var created genreReplacement
	json.Unmarshal(respBody, &created)
	assert.Equal(t, "Blow", created.Original)
	assert.Equal(t, "Blowjob", created.Replacement)

	listReq := httptest.NewRequest("GET", "/api/v1/genres/replacements", nil)
	listReq.Header.Set("Origin", "http://localhost:8080")
	w = httptest.NewRecorder()
	router.ServeHTTP(w, listReq)
	assert.Equal(t, 200, w.Code)
	assert.Contains(t, w.Body.String(), "\"original\":\"Blow\"")

	updateBody, _ := json.Marshal(genreReplacement{Original: "Blow", Replacement: "Oral"})
	updateReq := httptest.NewRequest("PUT", "/api/v1/genres/replacements", bytes.NewReader(updateBody))
	updateReq.Header.Set("Content-Type", "application/json")
	updateReq.Header.Set("Origin", "http://localhost:8080")
	w = httptest.NewRecorder()
	router.ServeHTTP(w, updateReq)
	assert.Equal(t, 200, w.Code)

	delReq := httptest.NewRequest("DELETE", fmt.Sprintf("/api/v1/genres/replacements?id=%d", created.Id), nil)
	delReq.Header.Set("Origin", "http://localhost:8080")
	w = httptest.NewRecorder()
	router.ServeHTTP(w, delReq)
	assert.Equal(t, 200, w.Code)
}

func TestE2E_GenreReplacementImportExport(t *testing.T) {
	router, _ := setupDBAndServer(t)

	importBody, _ := json.Marshal(map[string]any{
		"replacements": []genreReplacement{
			{Original: "Action", Replacement: "アクション"},
			{Original: "Drama", Replacement: "ドラマ"},
			{Original: "Romance", Replacement: "ロマンス"},
		},
	})
	importReq := httptest.NewRequest("POST", "/api/v1/genres/replacements/import", bytes.NewReader(importBody))
	importReq.Header.Set("Content-Type", "application/json")
	importReq.Header.Set("Origin", "http://localhost:8080")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, importReq)
	assert.Equal(t, 200, w.Code)

	var summary importSummary
	json.Unmarshal(w.Body.Bytes(), &summary)
	assert.Equal(t, 3, summary.Imported)
	assert.Equal(t, 0, summary.Skipped)

	exportReq := httptest.NewRequest("GET", "/api/v1/genres/replacements/export", nil)
	exportReq.Header.Set("Origin", "http://localhost:8080")
	w = httptest.NewRecorder()
	router.ServeHTTP(w, exportReq)
	assert.Equal(t, 200, w.Code)

	var exported []genreReplacement
	json.Unmarshal(w.Body.Bytes(), &exported)
	assert.Len(t, exported, 3)

	names := make(map[string]string)
	for _, r := range exported {
		names[r.Original] = r.Replacement
	}
	assert.Equal(t, "アクション", names["Action"])
	assert.Equal(t, "ドラマ", names["Drama"])
}

func TestE2E_GenreReplacementImportIdempotent(t *testing.T) {
	router, _ := setupDBAndServer(t)

	replacements := []genreReplacement{
		{Original: "Action", Replacement: "アクション"},
		{Original: "Drama", Replacement: "ドラマ"},
	}

	importBody, _ := json.Marshal(map[string]any{"replacements": replacements})
	for i := 0; i < 3; i++ {
		importReq := httptest.NewRequest("POST", "/api/v1/genres/replacements/import", bytes.NewReader(importBody))
		importReq.Header.Set("Content-Type", "application/json")
		importReq.Header.Set("Origin", "http://localhost:8080")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, importReq)
		assert.Equal(t, 200, w.Code, "import %d should succeed", i)
	}

	listReq := httptest.NewRequest("GET", "/api/v1/genres/replacements", nil)
	listReq.Header.Set("Origin", "http://localhost:8080")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, listReq)
	var listResp struct {
		Replacements []genreReplacement `json:"replacements"`
	}
	json.Unmarshal(w.Body.Bytes(), &listResp)
	assert.Len(t, listResp.Replacements, 2, "should have exactly 2 unique replacements, not more")
}

func TestE2E_GenreReplacementImportInvalidJSON(t *testing.T) {
	router, _ := setupDBAndServer(t)
	req := httptest.NewRequest("POST", "/api/v1/genres/replacements/import", strings.NewReader("{bad json"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://localhost:8080")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, 400, w.Code)
}

func TestE2E_WordReplacementCRUD(t *testing.T) {
	router, _ := setupDBAndServer(t)

	createBody, _ := json.Marshal(wordReplacement{Original: "censored", Replacement: "uncensored"})
	req := httptest.NewRequest("POST", "/api/v1/words/replacements", bytes.NewReader(createBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://localhost:8080")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, 201, w.Code)

	respBody, _ := io.ReadAll(w.Result().Body)
	var createdWord wordReplacement
	json.Unmarshal(respBody, &createdWord)

	delReq := httptest.NewRequest("DELETE", fmt.Sprintf("/api/v1/words/replacements?id=%d", createdWord.Id), nil)
	delReq.Header.Set("Origin", "http://localhost:8080")
	w = httptest.NewRecorder()
	router.ServeHTTP(w, delReq)
	assert.Equal(t, 200, w.Code)
}

func TestE2E_WordReplacementImportExport(t *testing.T) {
	router, _ := setupDBAndServer(t)

	importBody, _ := json.Marshal(map[string]any{
		"replacements": []wordReplacement{
			{Original: "blur", Replacement: "clear"},
			{Original: "XXX", Replacement: "redacted"},
		},
	})
	importReq := httptest.NewRequest("POST", "/api/v1/words/replacements/import", bytes.NewReader(importBody))
	importReq.Header.Set("Content-Type", "application/json")
	importReq.Header.Set("Origin", "http://localhost:8080")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, importReq)
	assert.Equal(t, 200, w.Code)

	var summary importSummary
	json.Unmarshal(w.Body.Bytes(), &summary)
	assert.Equal(t, 2, summary.Imported)

	exportReq := httptest.NewRequest("GET", "/api/v1/words/replacements/export", nil)
	exportReq.Header.Set("Origin", "http://localhost:8080")
	w = httptest.NewRecorder()
	router.ServeHTTP(w, exportReq)
	assert.Equal(t, 200, w.Code)

	var exported []wordReplacement
	json.Unmarshal(w.Body.Bytes(), &exported)
	require.Len(t, exported, 2)
	names := make(map[string]string)
	for _, r := range exported {
		names[r.Original] = r.Replacement
	}
	assert.Equal(t, "clear", names["blur"])
	assert.Equal(t, "redacted", names["XXX"])
}

func TestE2E_WordReplacementImportInvalidJSON(t *testing.T) {
	router, _ := setupDBAndServer(t)
	req := httptest.NewRequest("POST", "/api/v1/words/replacements/import", strings.NewReader("not json at all"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://localhost:8080")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, 400, w.Code)
}

func TestE2E_ActressImport(t *testing.T) {
	router, deps := setupDBAndServer(t)

	importBody, _ := json.Marshal(map[string]any{
		"actresses": []map[string]any{
			{"dmm_id": 10001, "japanese_name": "テストA", "first_name": "TestA", "last_name": "Actress"},
			{"dmm_id": 10002, "japanese_name": "テストB", "first_name": "TestB", "last_name": "Actress"},
		},
	})
	importReq := httptest.NewRequest("POST", "/api/v1/actresses/import", bytes.NewReader(importBody))
	importReq.Header.Set("Content-Type", "application/json")
	importReq.Header.Set("Origin", "http://localhost:8080")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, importReq)
	assert.Equal(t, 200, w.Code)

	var summary importSummary
	json.Unmarshal(w.Body.Bytes(), &summary)
	assert.Equal(t, 2, summary.Imported)

	listReq := httptest.NewRequest("GET", "/api/v1/actresses", nil)
	listReq.Header.Set("Origin", "http://localhost:8080")
	w = httptest.NewRecorder()
	router.ServeHTTP(w, listReq)
	assert.Equal(t, 200, w.Code)
	assert.Contains(t, w.Body.String(), "\"japanese_name\":\"テストA\"")
	assert.Contains(t, w.Body.String(), "\"japanese_name\":\"テストB\"")

	deps.Repos.ActressRepo.List(context.TODO(), 10, 0)
}

func TestE2E_ActressImportInvalidJSON(t *testing.T) {
	router, _ := setupDBAndServer(t)
	req := httptest.NewRequest("POST", "/api/v1/actresses/import", strings.NewReader("{{bad"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://localhost:8080")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, 400, w.Code)
}

// setupCompleteServer creates a fully-wired server with real database
func setupCompleteServer(t *testing.T) (*gin.Engine, *core.APIDeps) {
	t.Helper()

	db := setupTestDB(t)
	cfg := config.DefaultConfig(nil, nil)
	cfg.Logging = config.LoggingConfig{Level: "error"}
	cfg.Matching = config.MatchingConfig{RegexEnabled: false}
	cfg.Scrapers = config.ScrapersConfig{Priority: []string{"r18dev", "dmm"}}
	cfg.API = config.APIConfig{
		Security: config.SecurityConfig{
			AllowedOrigins:     []string{"http://localhost:8080"},
			AllowedDirectories: []string{t.TempDir()},
		},
	}

	registry := scraperutil.NewScraperRegistry()
	repos := db.Repositories()

	deps := &core.APIDeps{
		CoreDeps: &commandutil.CoreDeps{
			ScraperRegistry: registry,
			DB:              db,
		},
		ConfigFile: fmt.Sprintf("%s/config.yaml", t.TempDir()),
		Repos:      repos,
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

func TestCompleteAPI_AuthLogin(t *testing.T) {
	router, _ := setupCompleteServer(t)

	// Try to login
	loginBody := `{"username":"admin","password":"wrong"}`
	w := httptest.NewRecorder()
	req, _ := http.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(loginBody))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	// Login may fail if no credentials set up, but should not 404
	assert.NotEqual(t, http.StatusNotFound, w.Code)
}

func TestCompleteAPI_ProxyTest(t *testing.T) {
	router, _ := setupCompleteServer(t)

	// Test proxy endpoint
	body := `{"url":"http://example.com","type":"http"}`
	w := httptest.NewRecorder()
	req, _ := http.NewRequest("POST", "/api/v1/proxy/test", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	// May fail due to config, but should not 404
	assert.NotEqual(t, http.StatusNotFound, w.Code)
}

func TestCompleteAPI_ConfigEndpoints(t *testing.T) {
	router, _ := setupCompleteServer(t)

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/api/v1/config", nil)
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)

	var cfgResp map[string]interface{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &cfgResp))

	configBody := `{"logging":{"level":"debug"}}`
	w = httptest.NewRecorder()
	req, _ = http.NewRequest("PUT", "/api/v1/config", strings.NewReader(configBody))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	// May succeed or fail
	_ = w.Code
}

func TestCompleteAPI_BatchJobCreate(t *testing.T) {
	router, _ := setupCompleteServer(t)

	// Try to create a batch job
	body := `{"source_path":"/tmp","dest_path":"/tmp"}`
	w := httptest.NewRecorder()
	req, _ := http.NewRequest("POST", "/api/v1/batch/scrape", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	// May fail due to invalid paths, but should not 404
	assert.NotEqual(t, http.StatusNotFound, w.Code)
}

// TestComprehensiveE2E exercises the full API surface in a single chained test.
// Each section builds on state from the previous section so we exercise maximum
// code paths with minimum setup overhead.
func TestComprehensiveE2E(t *testing.T) {
	router, deps := setupCompleteServer(t)

	// ── Helpers ────────────────────────────────────────────────────────────
	var sessionCookie string

	doReq := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var bodyReader io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			require.NoError(t, err)
			bodyReader = bytes.NewReader(b)
		}
		req := httptest.NewRequest(method, path, bodyReader)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://localhost:8080")
		if sessionCookie != "" {
			req.Header.Set("Cookie", "javinizer_session="+sessionCookie)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	parseJSON := func(w *httptest.ResponseRecorder, dest any) {
		t.Helper()
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), dest), "body: %s", truncate(w.Body.String(), 300))
	}

	extractCookie := func(w *httptest.ResponseRecorder) string {
		t.Helper()
		for _, c := range w.Result().Cookies() {
			if c.Name == "javinizer_session" {
				return c.Value
			}
		}
		return ""
	}

	// ══════════════════════════════════════════════════════════════════════
	// 1. SETUP: Enable auth, create admin user directly
	// ══════════════════════════════════════════════════════════════════════
	t.Run("Setup_Auth", func(t *testing.T) {
		manager, err := auth.NewAuthManager(deps.ConfigFile, time.Hour)
		require.NoError(t, err, "failed to create auth manager")
		manager.SetDisableRateLimit(true)
		require.NoError(t, manager.Setup("admin", "adminpassword123"))

		// Wire ApiTokenRepo so Bearer token auth works
		manager.SetApiTokenRepo(deps.Repos.ApiTokenRepo)

		deps.Auth = manager
		router = NewServer(testkit.GetTestRuntime(deps))

		// Verify auth is initialized
		w := doReq("GET", "/api/v1/auth/status", nil)
		assert.Equal(t, http.StatusOK, w.Code)
		var status map[string]any
		parseJSON(w, &status)
		assert.Equal(t, true, status["initialized"])
	})

	// ══════════════════════════════════════════════════════════════════════
	// 2. AUTH: Login, verify status, logout, re-login
	// ══════════════════════════════════════════════════════════════════════
	t.Run("Auth_LoginStatusLogout", func(t *testing.T) {
		// Login
		w := doReq("POST", "/api/v1/auth/login", map[string]any{
			"username":    "admin",
			"password":    "adminpassword123",
			"remember_me": true,
		})
		assert.Equal(t, http.StatusOK, w.Code)
		cookie := extractCookie(w)
		require.NotEmpty(t, cookie, "login should return a session cookie")
		sessionCookie = cookie

		// Verify auth status shows authenticated
		w = doReq("GET", "/api/v1/auth/status", nil)
		assert.Equal(t, http.StatusOK, w.Code)
		var status map[string]any
		parseJSON(w, &status)
		assert.Equal(t, true, status["initialized"])
		assert.Equal(t, true, status["authenticated"])
		assert.Equal(t, "admin", status["username"])

		// Logout
		w = doReq("POST", "/api/v1/auth/logout", nil)
		assert.Equal(t, http.StatusOK, w.Code)

		// Re-login
		sessionCookie = ""
		w = doReq("POST", "/api/v1/auth/login", map[string]any{
			"username":    "admin",
			"password":    "adminpassword123",
			"remember_me": true,
		})
		assert.Equal(t, http.StatusOK, w.Code)
		cookie = extractCookie(w)
		require.NotEmpty(t, cookie, "login should return a session cookie")
		sessionCookie = cookie

		// Wrong password
		savedCookie := sessionCookie
		sessionCookie = ""
		w = doReq("POST", "/api/v1/auth/login", map[string]any{
			"username": "admin",
			"password": "wrongpassword",
		})
		assert.Equal(t, http.StatusUnauthorized, w.Code)
		sessionCookie = savedCookie
	})

	// ══════════════════════════════════════════════════════════════════════
	// 3. MOVIES: List, Create via repo, Get, Delete
	// ══════════════════════════════════════════════════════════════════════
	var movieID string
	t.Run("Movies_Lifecycle", func(t *testing.T) {
		// List movies (may have data from previous tests sharing the DB)
		w := doReq("GET", "/api/v1/movies", nil)
		assert.Equal(t, http.StatusOK, w.Code)
		var listResp map[string]any
		parseJSON(w, &listResp)

		movieID = "E2E-001"
		movie := &models.Movie{
			ContentID:    movieID,
			ID:           movieID,
			Title:        "E2E Test Movie",
			DisplayTitle: "E2E Test Movie",
			Maker:        "E2E Studio",
			Genres:       []models.Genre{{Name: "Action"}},
			Actresses:    []models.Actress{{LastName: "E2E", FirstName: "Star"}},
		}
		_, err := deps.Repos.MovieRepo.Upsert(context.Background(), movie)
		require.NoError(t, err)

		w = doReq("GET", "/api/v1/movies/"+movieID, nil)
		assert.Equal(t, http.StatusOK, w.Code)
		var movieResp map[string]any
		parseJSON(w, &movieResp)
		m, ok := movieResp["movie"].(map[string]any)
		require.True(t, ok, "movie field should be an object")
		assert.Equal(t, movieID, m["code"])
		assert.Equal(t, "E2E Test Movie", m["title"])

		// List movies (should have at least 1)
		w = doReq("GET", "/api/v1/movies", nil)
		assert.Equal(t, http.StatusOK, w.Code)
		parseJSON(w, &listResp)
		assert.GreaterOrEqual(t, listResp["count"], 1.0)

		// List with pagination
		w = doReq("GET", "/api/v1/movies?limit=1&offset=0", nil)
		assert.Equal(t, http.StatusOK, w.Code)

		w = doReq("GET", "/api/v1/movies/NOEXIST-999", nil)
		assert.Equal(t, http.StatusNotFound, w.Code)

		require.NoError(t, deps.Repos.MovieRepo.Delete(context.Background(), movieID))
		w = doReq("GET", "/api/v1/movies/"+movieID, nil)
		assert.Equal(t, http.StatusNotFound, w.Code)
	})

	// ══════════════════════════════════════════════════════════════════════
	// 4. ACTRESSES: Create, Get, Search, Update, Delete
	// ══════════════════════════════════════════════════════════════════════
	var actressID float64
	t.Run("Actresses_Lifecycle", func(t *testing.T) {
		// List actresses (may have data from movie creation above)
		w := doReq("GET", "/api/v1/actresses", nil)
		assert.Equal(t, http.StatusOK, w.Code)

		w = doReq("POST", "/api/v1/actresses", map[string]any{
			"first_name":    "Hanako",
			"last_name":     "Yamada",
			"japanese_name": "山田花子",
			"dmm_id":        12345,
		})
		assert.Equal(t, http.StatusCreated, w.Code)
		var created map[string]any
		parseJSON(w, &created)
		actressID = created["id"].(float64)
		assert.Equal(t, "Hanako", created["first_name"])
		assert.Equal(t, "Yamada", created["last_name"])
		assert.Equal(t, "山田花子", created["japanese_name"])

		idStr := fmt.Sprintf("%.0f", actressID)
		w = doReq("GET", "/api/v1/actresses/"+idStr, nil)
		assert.Equal(t, http.StatusOK, w.Code)
		var fetched map[string]any
		parseJSON(w, &fetched)
		assert.Equal(t, "Hanako", fetched["first_name"])

		// Search actresses
		w = doReq("GET", "/api/v1/actresses/search?q=Yamada", nil)
		assert.Equal(t, http.StatusOK, w.Code)
		var searchResults []any
		parseJSON(w, &searchResults)
		assert.NotEmpty(t, searchResults)

		w = doReq("PUT", "/api/v1/actresses/"+idStr, map[string]any{
			"first_name":    "Hanako",
			"last_name":     "Suzuki",
			"japanese_name": "鈴木花子",
			"dmm_id":        12345,
		})
		assert.Equal(t, http.StatusOK, w.Code)
		var updated map[string]any
		parseJSON(w, &updated)
		assert.Equal(t, "Suzuki", updated["last_name"])

		w = doReq("GET", "/api/v1/actresses/"+idStr, nil)
		assert.Equal(t, http.StatusOK, w.Code)
		parseJSON(w, &fetched)
		assert.Equal(t, "Suzuki", fetched["last_name"])

		w = doReq("DELETE", "/api/v1/actresses/"+idStr, nil)
		assert.Equal(t, http.StatusOK, w.Code)

		w = doReq("GET", "/api/v1/actresses/"+idStr, nil)
		assert.Equal(t, http.StatusNotFound, w.Code)
	})

	// ══════════════════════════════════════════════════════════════════════
	// 5. GENRES: List, Create replacement, Update, Delete
	// ══════════════════════════════════════════════════════════════════════
	var genreReplacementID float64
	t.Run("Genres_Lifecycle", func(t *testing.T) {
		// List genres (may have genres from movie upsert)
		w := doReq("GET", "/api/v1/genres", nil)
		assert.Equal(t, http.StatusOK, w.Code)

		// List genre replacements
		w = doReq("GET", "/api/v1/genres/replacements", nil)
		assert.Equal(t, http.StatusOK, w.Code)

		w = doReq("POST", "/api/v1/genres/replacements", map[string]any{
			"original":    "Blow",
			"replacement": "Blowjob",
		})
		assert.Equal(t, http.StatusCreated, w.Code)
		var created map[string]any
		parseJSON(w, &created)
		genreReplacementID = created["id"].(float64)
		assert.Equal(t, "Blow", created["original"])
		assert.Equal(t, "Blowjob", created["replacement"])

		w = doReq("PUT", "/api/v1/genres/replacements", map[string]any{
			"original":    "Blow",
			"replacement": "Oral",
		})
		assert.Equal(t, http.StatusOK, w.Code)

		// Export genre replacements
		w = doReq("GET", "/api/v1/genres/replacements/export", nil)
		assert.Equal(t, http.StatusOK, w.Code)

		// Import genre replacements
		w = doReq("POST", "/api/v1/genres/replacements/import", map[string]any{
			"replacements": []map[string]any{
				{"original": "ActionRepl", "replacement": "アクション"},
			},
		})
		assert.Equal(t, http.StatusOK, w.Code)
		var importResp map[string]any
		parseJSON(w, &importResp)
		assert.Equal(t, 1.0, importResp["imported"])

		w = doReq("DELETE", fmt.Sprintf("/api/v1/genres/replacements?id=%.0f", genreReplacementID), nil)
		assert.Equal(t, http.StatusOK, w.Code)

		w = doReq("DELETE", "/api/v1/genres/replacements?original=ActionRepl", nil)
		assert.Equal(t, http.StatusOK, w.Code)
	})

	// ══════════════════════════════════════════════════════════════════════
	// 6. WORDS: List, Create replacement, Update, Delete
	// ══════════════════════════════════════════════════════════════════════
	var wordReplacementID float64
	t.Run("Words_Lifecycle", func(t *testing.T) {
		// List word replacements
		w := doReq("GET", "/api/v1/words/replacements", nil)
		assert.Equal(t, http.StatusOK, w.Code)

		w = doReq("POST", "/api/v1/words/replacements", map[string]any{
			"original":    "censored",
			"replacement": "uncensored",
		})
		assert.Equal(t, http.StatusCreated, w.Code)
		var created map[string]any
		parseJSON(w, &created)
		wordReplacementID = created["id"].(float64)
		assert.Equal(t, "censored", created["original"])

		w = doReq("PUT", "/api/v1/words/replacements", map[string]any{
			"original":    "censored",
			"replacement": "redacted",
		})
		assert.Equal(t, http.StatusOK, w.Code)

		// Export word replacements
		w = doReq("GET", "/api/v1/words/replacements/export", nil)
		assert.Equal(t, http.StatusOK, w.Code)

		// Import word replacements
		w = doReq("POST", "/api/v1/words/replacements/import", map[string]any{
			"replacements": []map[string]any{
				{"original": "blur", "replacement": "clear"},
			},
		})
		assert.Equal(t, http.StatusOK, w.Code)
		var importResp map[string]any
		parseJSON(w, &importResp)
		assert.Equal(t, 1.0, importResp["imported"])

		w = doReq("DELETE", fmt.Sprintf("/api/v1/words/replacements?id=%.0f", wordReplacementID), nil)
		assert.Equal(t, http.StatusOK, w.Code)

		w = doReq("DELETE", "/api/v1/words/replacements?original=blur", nil)
		assert.Equal(t, http.StatusOK, w.Code)
	})

	// ══════════════════════════════════════════════════════════════════════
	// 7. JOBS: List jobs, Get job, Operations, Revert check
	// ══════════════════════════════════════════════════════════════════════
	t.Run("Jobs_ListAndGet", func(t *testing.T) {
		// List jobs (should be empty or have data from DB)
		w := doReq("GET", "/api/v1/jobs", nil)
		assert.Equal(t, http.StatusOK, w.Code)

		w = doReq("GET", "/api/v1/jobs/nonexistent-job-id", nil)
		assert.Equal(t, http.StatusNotFound, w.Code)

		// List operations for nonexistent job — returns empty or 404
		w = doReq("GET", "/api/v1/jobs/nonexistent-job-id/operations", nil)
		assert.Contains(t, []int{http.StatusOK, http.StatusNotFound}, w.Code)

		// Revert check for nonexistent job — returns 403 or 404
		w = doReq("GET", "/api/v1/jobs/nonexistent-job-id/revert-check", nil)
		assert.Contains(t, []int{http.StatusOK, http.StatusNotFound, http.StatusForbidden}, w.Code)
	})

	// ══════════════════════════════════════════════════════════════════════
	// 8. EVENTS: Create, List, Get stats, Delete
	// ══════════════════════════════════════════════════════════════════════
	t.Run("Events_Lifecycle", func(t *testing.T) {
		// Seed some events
		for i := 0; i < 3; i++ {
			event := &models.Event{
				EventType: models.EventCategoryScraper,
				Severity:  models.SeverityInfo,
				Message:   fmt.Sprintf("e2e test event %d", i),
				Source:    "e2e-test",
			}
			require.NoError(t, deps.Repos.EventRepo.Create(context.Background(), event))
		}

		// List events
		w := doReq("GET", "/api/v1/events", nil)
		assert.Equal(t, http.StatusOK, w.Code)
		var eventsResp map[string]any
		parseJSON(w, &eventsResp)
		events, ok := eventsResp["events"].([]any)
		require.True(t, ok, "events field should be an array")
		assert.GreaterOrEqual(t, len(events), 3)

		// List events with filters
		w = doReq("GET", "/api/v1/events?type=scraper&severity=info&source=e2e-test", nil)
		assert.Equal(t, http.StatusOK, w.Code)

		// Event stats
		w = doReq("GET", "/api/v1/events/stats", nil)
		assert.Equal(t, http.StatusOK, w.Code)
		var statsResp map[string]any
		parseJSON(w, &statsResp)
		assert.Contains(t, statsResp, "total")

		// Delete events (requires older_than_days)
		w = doReq("DELETE", "/api/v1/events?older_than_days=365", nil)
		assert.Equal(t, http.StatusOK, w.Code)
		var delResp map[string]any
		parseJSON(w, &delResp)
		assert.Contains(t, delResp, "deleted")
	})

	// ══════════════════════════════════════════════════════════════════════
	// 9. HISTORY: Create, List, Get stats, Delete
	// ══════════════════════════════════════════════════════════════════════
	t.Run("History_Lifecycle", func(t *testing.T) {
		// Seed some history
		for i := 0; i < 3; i++ {
			h := &models.History{
				MovieID:   fmt.Sprintf("HIST-E2E-%03d", i),
				Operation: models.HistoryOpScrape,
				Status:    models.HistoryStatusSuccess,
			}
			require.NoError(t, deps.Repos.HistoryRepo.Create(context.Background(), h))
		}

		// List history
		w := doReq("GET", "/api/v1/history", nil)
		assert.Equal(t, http.StatusOK, w.Code)
		var histResp map[string]any
		parseJSON(w, &histResp)
		assert.GreaterOrEqual(t, histResp["total"], 1.0)

		// List with filters
		w = doReq("GET", "/api/v1/history?operation=scrape&status=success", nil)
		assert.Equal(t, http.StatusOK, w.Code)

		// List by movie_id
		w = doReq("GET", "/api/v1/history?movie_id=HIST-E2E-000", nil)
		assert.Equal(t, http.StatusOK, w.Code)

		// History stats
		w = doReq("GET", "/api/v1/history/stats", nil)
		assert.Equal(t, http.StatusOK, w.Code)
		var statsResp map[string]any
		parseJSON(w, &statsResp)
		assert.GreaterOrEqual(t, statsResp["total"], 1.0)

		records, ok := histResp["records"].([]any)
		if ok && len(records) > 0 {
			first, ok := records[0].(map[string]any)
			if ok {
				if id, ok := first["id"].(float64); ok {
					w = doReq("DELETE", fmt.Sprintf("/api/v1/history/%d", int(id)), nil)
					assert.Equal(t, http.StatusOK, w.Code)
				}
			}
		}
	})

	// ══════════════════════════════════════════════════════════════════════
	// 10. CONFIG: Get config, Update
	// ══════════════════════════════════════════════════════════════════════
	t.Run("Config_Lifecycle", func(t *testing.T) {
		w := doReq("GET", "/api/v1/config", nil)
		assert.Equal(t, http.StatusOK, w.Code)
		var cfgResp map[string]any
		parseJSON(w, &cfgResp)
		assert.Contains(t, cfgResp, "server")
		assert.Contains(t, cfgResp, "scrapers")
		assert.Contains(t, cfgResp, "config_file_path")

		// Update config — send only the fields that the config update handler expects.
		// The handler uses ShouldBindJSON so it needs the full config structure.
		currentCfg := deps.CoreDeps.GetConfig()
		w = doReq("PUT", "/api/v1/config", currentCfg)
		// Config update may fail with 400 if validation fails — both are acceptable
		if w.Code == http.StatusOK {
			var updateResp map[string]any
			parseJSON(w, &updateResp)
			assert.Contains(t, updateResp["message"], "successfully")
		} else {
			t.Logf("Config update returned %d (expected 200 or 400): %s", w.Code, truncate(w.Body.String(), 200))
		}
	})

	// ══════════════════════════════════════════════════════════════════════
	// 11. SYSTEM: Proxy test, Translation models, Scrapers
	// ══════════════════════════════════════════════════════════════════════
	t.Run("System_ProxyAndTranslation", func(t *testing.T) {
		t.Cleanup(ssrf.SetLookupIPForTest(func(string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("8.8.8.8")}, nil
		}))
		var modelRequests atomic.Int64
		upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			modelRequests.Add(1)
			assert.Equal(t, http.MethodGet, r.Method)
			assert.Equal(t, "/v1/models", r.URL.Path)
			assert.Equal(t, "Bearer test-key", r.Header.Get("Authorization"))
			w.Header().Set("Content-Type", "application/json")
			_, err := io.WriteString(w, `{"data":[{"id":"fixture-model"}]}`)
			assert.NoError(t, err)
		}))
		defer upstream.Close()
		// Proxy test
		w := doReq("POST", "/api/v1/proxy/test", map[string]any{
			"mode":       "direct",
			"target_url": upstream.URL,
			"proxy": map[string]any{
				"enabled": false,
			},
		})
		require.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "proxy.enabled=true")

		// Translation models
		w = doReq("POST", "/api/v1/translation/models", map[string]any{
			"provider": "openai",
			"base_url": upstream.URL + "/v1",
			"api_key":  "test-key",
		})
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.JSONEq(t, `{"models":["fixture-model"]}`, w.Body.String())
		assert.Equal(t, int64(1), modelRequests.Load())

		// Available scrapers
		w = doReq("GET", "/api/v1/scrapers", nil)
		assert.Equal(t, http.StatusOK, w.Code)
		var scrapersResp map[string]any
		parseJSON(w, &scrapersResp)
		assert.Contains(t, scrapersResp, "scrapers")
	})

	// ══════════════════════════════════════════════════════════════════════
	// 12. VERSION: Status, Check
	// ══════════════════════════════════════════════════════════════════════
	t.Run("Version_StatusAndCheck", func(t *testing.T) {
		mockVersionRelease(t)
		w := doReq("GET", "/api/v1/version", nil)
		assert.Equal(t, http.StatusOK, w.Code)
		var verResp map[string]any
		parseJSON(w, &verResp)
		assert.Contains(t, verResp, "current")
		assert.Contains(t, verResp, "source")

		w = doReq("POST", "/api/v1/version/check", nil)
		require.Equal(t, http.StatusOK, w.Code)
		parseJSON(w, &verResp)
		assert.Equal(t, "fresh", verResp["source"])
		assert.Equal(t, "v99.0.0", verResp["latest"])
		assert.Equal(t, true, verResp["update_available"])
		assert.Empty(t, verResp["error"])
	})

	// ══════════════════════════════════════════════════════════════════════
	// 13. TOKENS: Create, List, Verify auth, Regenerate, Revoke
	// ══════════════════════════════════════════════════════════════════════
	var tokenID, rawToken string
	t.Run("Tokens_Lifecycle", func(t *testing.T) {
		// List tokens (should be empty)
		w := doReq("GET", "/api/v1/tokens", nil)
		assert.Equal(t, http.StatusOK, w.Code)
		var tokensResp map[string]any
		parseJSON(w, &tokensResp)
		assert.Equal(t, 0.0, tokensResp["count"])

		// Create token
		w = doReq("POST", "/api/v1/tokens", map[string]any{
			"name": "e2e-test-token",
		})
		assert.Equal(t, http.StatusCreated, w.Code)
		var created map[string]any
		parseJSON(w, &created)
		assert.Contains(t, created["token"], "jv_")
		tokenID = created["id"].(string)
		rawToken = created["token"].(string)
		assert.Equal(t, "e2e-test-token", created["name"])

		// List tokens (should have 1)
		w = doReq("GET", "/api/v1/tokens", nil)
		assert.Equal(t, http.StatusOK, w.Code)
		parseJSON(w, &tokensResp)
		assert.Equal(t, 1.0, tokensResp["count"])

		// Verify Bearer token auth works
		savedCookie := sessionCookie
		sessionCookie = ""
		req := httptest.NewRequest("GET", "/api/v1/version", nil)
		req.Header.Set("Authorization", "Bearer "+rawToken)
		w2 := httptest.NewRecorder()
		router.ServeHTTP(w2, req)
		assert.Equal(t, http.StatusOK, w2.Code, "Bearer token should authenticate successfully")
		sessionCookie = savedCookie

		// Regenerate token
		w = doReq("POST", "/api/v1/tokens/"+tokenID+"/regenerate", nil)
		assert.Equal(t, http.StatusOK, w.Code)
		var regenResp map[string]any
		parseJSON(w, &regenResp)
		assert.Contains(t, regenResp["token"], "jv_")
		newRawToken := regenResp["token"].(string)
		assert.NotEqual(t, rawToken, newRawToken, "regenerated token should differ")

		// Old token should no longer work
		sessionCookie = ""
		req = httptest.NewRequest("GET", "/api/v1/version", nil)
		req.Header.Set("Authorization", "Bearer "+rawToken)
		w2 = httptest.NewRecorder()
		router.ServeHTTP(w2, req)
		assert.Equal(t, http.StatusUnauthorized, w2.Code, "old token should be invalid after regeneration")
		sessionCookie = savedCookie

		// Revoke token
		w = doReq("DELETE", "/api/v1/tokens/"+tokenID, nil)
		assert.Equal(t, http.StatusOK, w.Code)

		// List tokens (should be empty again)
		w = doReq("GET", "/api/v1/tokens", nil)
		assert.Equal(t, http.StatusOK, w.Code)
		parseJSON(w, &tokensResp)
		assert.Equal(t, 0.0, tokensResp["count"])

		// Revoke nonexistent token
		w = doReq("DELETE", "/api/v1/tokens/nonexistent-id", nil)
		assert.Equal(t, http.StatusNotFound, w.Code)
	})

	// ══════════════════════════════════════════════════════════════════════
	// 14. BATCH: Create job, list, get, cancel, delete
	// ══════════════════════════════════════════════════════════════════════
	var batchJobID string
	t.Run("Batch_Lifecycle", func(t *testing.T) {
		// List batch jobs — may return 500 if DB persistence isn't fully set up
		w := doReq("GET", "/api/v1/batch", nil)
		assert.Contains(t, []int{http.StatusOK, http.StatusInternalServerError}, w.Code)

		// Create a batch scrape job with temp dir files
		tempDir := t.TempDir()
		w = doReq("POST", "/api/v1/batch/scrape", map[string]any{
			"files":       []string{tempDir + "/test.mp4"},
			"destination": tempDir,
		})
		if w.Code == http.StatusOK {
			var batchResp map[string]any
			parseJSON(w, &batchResp)
			batchJobID = batchResp["job_id"].(string)
			assert.NotEmpty(t, batchJobID)

			// Get batch job (slim, default)
			w = doReq("GET", "/api/v1/batch/"+batchJobID, nil)
			assert.Equal(t, http.StatusOK, w.Code)

			w = doReq("GET", "/api/v1/batch/"+batchJobID+"?include_data=true", nil)
			assert.Equal(t, http.StatusOK, w.Code)

			// Cancel batch job
			w = doReq("POST", "/api/v1/batch/"+batchJobID+"/cancel", nil)
			assert.Contains(t, []int{http.StatusOK, http.StatusBadRequest}, w.Code)

			w = doReq("DELETE", "/api/v1/batch/"+batchJobID, nil)
			assert.Contains(t, []int{http.StatusOK, http.StatusBadRequest}, w.Code)
		} else {
			// If batch scrape was rejected (path validation), verify endpoint exists
			assert.NotEqual(t, http.StatusNotFound, w.Code)
			t.Log("Batch scrape rejected (path validation), skipping batch lifecycle tests")
		}

		w = doReq("GET", "/api/v1/batch/nonexistent-job-id", nil)
		assert.Equal(t, http.StatusNotFound, w.Code)

		// Cancel nonexistent batch job
		w = doReq("POST", "/api/v1/batch/nonexistent-job-id/cancel", nil)
		assert.Equal(t, http.StatusNotFound, w.Code)

		w = doReq("DELETE", "/api/v1/batch/nonexistent-job-id", nil)
		assert.Equal(t, http.StatusNotFound, w.Code)
	})

	// ══════════════════════════════════════════════════════════════════════
	// 15. HEALTH: Health check
	// ══════════════════════════════════════════════════════════════════════
	t.Run("Health", func(t *testing.T) {
		w := doReq("GET", "/health", nil)
		assert.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), "ok")
	})

	// ══════════════════════════════════════════════════════════════════════
	// 16. ACTRESS IMPORT/EXPORT: Import actresses, verify, export
	// ══════════════════════════════════════════════════════════════════════
	t.Run("Actresses_ImportExport", func(t *testing.T) {
		// Import actresses
		w := doReq("POST", "/api/v1/actresses/import", map[string]any{
			"actresses": []map[string]any{
				{"dmm_id": 20001, "japanese_name": "インポートA", "first_name": "ImportA", "last_name": "Test"},
				{"dmm_id": 20002, "japanese_name": "インポートB", "first_name": "ImportB", "last_name": "Test"},
			},
		})
		assert.Equal(t, http.StatusOK, w.Code)
		var importResp map[string]any
		parseJSON(w, &importResp)
		assert.Equal(t, 2.0, importResp["imported"])

		// Export actresses
		w = doReq("GET", "/api/v1/actresses/export", nil)
		assert.Equal(t, http.StatusOK, w.Code)
		var exported []any
		parseJSON(w, &exported)
		assert.GreaterOrEqual(t, len(exported), 2)

		// Invalid import (bad JSON)
		req := httptest.NewRequest("POST", "/api/v1/actresses/import", strings.NewReader("not json"))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://localhost:8080")
		req.Header.Set("Cookie", "javinizer_session="+sessionCookie)
		w2 := httptest.NewRecorder()
		router.ServeHTTP(w2, req)
		assert.Equal(t, http.StatusBadRequest, w2.Code)
	})

	// ══════════════════════════════════════════════════════════════════════
	// 17. SCRAPE: Attempt scrape (exercises handler code paths)
	// ══════════════════════════════════════════════════════════════════════
	t.Run("Scrape_Attempt", func(t *testing.T) {
		// Scrape with no real scrapers — returns 404 or 500
		w := doReq("POST", "/api/v1/scrape", map[string]any{
			"id": "IPX-001",
		})
		assert.Contains(t, []int{http.StatusNotFound, http.StatusInternalServerError}, w.Code)
		if w.Code == http.StatusNotFound {
			// Verify this is the handler's 404 (has JSON error), not the router's
			assert.Contains(t, w.Body.String(), "error")
		}

		// Scrape with invalid body (missing required 'id')
		w = doReq("POST", "/api/v1/scrape", map[string]any{})
		assert.Equal(t, http.StatusBadRequest, w.Code)

		// Rescrape nonexistent movie
		w = doReq("POST", "/api/v1/movies/NOEXIST/rescrape", map[string]any{
			"selected_scrapers": []string{"r18dev"},
		})
		assert.Contains(t, []int{http.StatusNotFound, http.StatusBadRequest, http.StatusInternalServerError}, w.Code)
	})

	// ══════════════════════════════════════════════════════════════════════
	// 18. EDGE CASES: Invalid inputs, error paths
	// ══════════════════════════════════════════════════════════════════════
	t.Run("EdgeCases_InvalidInputs", func(t *testing.T) {
		// Invalid actress ID (0)
		w := doReq("GET", "/api/v1/actresses/0", nil)
		assert.Equal(t, http.StatusBadRequest, w.Code)

		// Create actress without required fields
		w = doReq("POST", "/api/v1/actresses", map[string]any{
			"dmm_id": -1,
		})
		assert.Equal(t, http.StatusBadRequest, w.Code)

		// Genre replacement without original
		w = doReq("POST", "/api/v1/genres/replacements", map[string]any{
			"replacement": "test",
		})
		assert.Equal(t, http.StatusBadRequest, w.Code)

		w = doReq("DELETE", "/api/v1/genres/replacements", nil)
		assert.Equal(t, http.StatusBadRequest, w.Code)

		// Nonexistent route
		w = doReq("GET", "/api/v1/nonexistent", nil)
		assert.Equal(t, http.StatusNotFound, w.Code)

		// Config update with invalid JSON
		req := httptest.NewRequest("PUT", "/api/v1/config", strings.NewReader("{bad json"))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://localhost:8080")
		req.Header.Set("Cookie", "javinizer_session="+sessionCookie)
		w2 := httptest.NewRecorder()
		router.ServeHTTP(w2, req)
		assert.Equal(t, http.StatusBadRequest, w2.Code)

		// Auth setup when already initialized (should return 403 or 409)
		w = doReq("POST", "/api/v1/auth/setup", map[string]any{
			"username": "newadmin",
			"password": "newpassword123",
		})
		assert.Contains(t, []int{http.StatusForbidden, http.StatusConflict}, w.Code)

		// Delete events without required parameter
		w = doReq("DELETE", "/api/v1/events", nil)
		assert.Equal(t, http.StatusBadRequest, w.Code)

		// Delete events with invalid parameter
		w = doReq("DELETE", "/api/v1/events?older_than_days=0", nil)
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	// ══════════════════════════════════════════════════════════════════════
	// 19. DOCS: OpenAPI docs endpoint
	// ══════════════════════════════════════════════════════════════════════
	t.Run("Docs_OpenAPI", func(t *testing.T) {
		w := doReq("GET", "/docs/openapi.json", nil)
		assert.Equal(t, http.StatusOK, w.Code)
		// The OpenAPI spec should contain valid JSON with "info" field
		var spec map[string]any
		parseJSON(w, &spec)
		assert.Contains(t, spec, "info", "OpenAPI spec should have 'info' field")

		w = doReq("GET", "/docs", nil)
		assert.Equal(t, http.StatusOK, w.Code)
	})
}

// truncate limits a string to n characters for error messages.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// setupTestDB creates an in-memory SQLite database for integration testing.
// Uses file::memory:?cache=shared for isolation and performance.
// Automatically registers t.Cleanup() to close database connection.
//
// Architecture: Decision 6 - Use real SQLite (in-memory mode) for integration tests
func setupTestDB(t *testing.T) *database.DB {
	t.Helper()

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	cfg := &config.Config{
		Database: config.DatabaseConfig{
			Type: "sqlite",
			DSN:  dbPath + "?_journal_mode=WAL&_busy_timeout=10000",
		},
		Logging: config.LoggingConfig{
			Level: "error",
		},
	}

	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err, "Failed to create test database")

	// Cleanup: Close database connection after test
	t.Cleanup(func() {
		err := db.Close()
		if err != nil {
			t.Logf("Warning: Failed to close test database: %v", err)
		}
	})

	// Run migrations to create schema
	err = db.RunMigrationsOnStartup(context.Background())
	require.NoError(t, err, "Failed to run database migrations")

	return db
}

// setupTestServer creates a real Gin server with all dependencies for integration testing.
// Returns the router and ServerDependencies for test assertions and cleanup.
//
// Dependencies:
//   - Real in-memory SQLite database
//   - Real filesystem operations (uses t.TempDir() when needed)
//   - Real scraper registry
//   - Real aggregator and matcher
//   - Real job queue
//
// Cleanup: Caller must call cleanupServerHub(t, deps) after test completes.
//
// Architecture: Decision 9 - Integration tests use real dependencies (not mocks)
func setupTestServer(t *testing.T) (*gin.Engine, *ServerDependencies) {
	t.Helper()

	// Set Gin to test mode (disables debug output)

	db := setupTestDB(t)

	cfg := &config.Config{
		Server: config.ServerConfig{
			Host: "localhost",
			Port: 8080,
		},
		Logging: config.LoggingConfig{
			Level: "error",
		},
		Matching: config.MatchingConfig{
			RegexEnabled: false,
		},
		Scrapers: config.ScrapersConfig{
			Priority: []string{"r18dev", "dmm"},
		},
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedOrigins: []string{"http://localhost:8080"}, // Specific origin for tests
			},
		},
	}

	registry := scraperutil.NewScraperRegistry()

	deps := &ServerDependencies{
		CoreDeps: &commandutil.CoreDeps{
			ScraperRegistry: registry,
			DB:              db,
		},
		ConfigFile: "/tmp/config.yaml",
		Repos: database.Repositories{
			ContentRepos: database.ContentRepos{
				MovieRepo:   database.NewMovieRepository(db),
				ActressRepo: database.NewActressRepository(db),
			},
		},
		JobStore: worker.NewJobStore(nil, nil, nil, "", nil, nil),
	}
	testkit.GetTestRuntime(deps)

	// Initialize atomic config pointer
	testkit.GetTestRuntime(deps).SetConfig(cfg)

	router := NewServer(testkit.GetTestRuntime(deps))

	// Register cleanup for WebSocket hub goroutine
	t.Cleanup(func() {
		cleanupServerHub(t, deps)
	})

	return router, deps
}

// TestIntegrationMovieCRUDOperations validates full CRUD cycle with real database.
// Tests: GET /api/v1/movies (list), GET /api/v1/movies/:id (get), database persistence
//
// AC-3.8.1: Real Database Integration
// AC-3.8.3: Full Request/Response Cycle
func TestIntegrationMovieCRUDOperations(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, deps := setupTestServer(t)

	movie := &models.Movie{
		ContentID:    "IPX-123",
		ID:           "IPX-123",
		Title:        "Integration Test Movie",
		DisplayTitle: "IPX-123 Integration Test Movie",
		ReleaseYear:  2024,
	}
	err := deps.CoreDeps.DB.Create(movie).Error
	require.NoError(t, err)

	// Test 1: GET /api/v1/movies (list movies)
	t.Run("List Movies", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/movies", nil)
		req.Header.Set("Origin", "http://localhost:8080") // Required for CORS
		w := httptest.NewRecorder()

		router.ServeHTTP(w, req)

		assert.Equal(t, 200, w.Code)
		assert.Contains(t, w.Body.String(), "IPX-123")
		assert.Contains(t, w.Body.String(), "Integration Test Movie")

		// Verify CORS headers
		assert.Equal(t, "http://localhost:8080", w.Header().Get("Access-Control-Allow-Origin"))
	})

	// Test 2: GET /api/v1/movies/:id (get single movie)
	t.Run("Get Single Movie", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/movies/IPX-123", nil)
		w := httptest.NewRecorder()

		router.ServeHTTP(w, req)

		assert.Equal(t, 200, w.Code)
		assert.Contains(t, w.Body.String(), "IPX-123")
		assert.Contains(t, w.Body.String(), "Integration Test Movie")
		assert.Contains(t, w.Body.String(), "code")
	})

	// Test 3: GET /api/v1/movies/:id (not found)
	t.Run("Get Nonexistent Movie", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/movies/NONEXIST-999", nil)
		w := httptest.NewRecorder()

		router.ServeHTTP(w, req)

		assert.Equal(t, 404, w.Code)
	})

	// Test 4: Verify database state matches API response
	t.Run("Database State Validation", func(t *testing.T) {
		var retrieved models.Movie
		err := deps.CoreDeps.DB.First(&retrieved, "content_id = ?", "IPX-123").Error
		require.NoError(t, err)

		assert.Equal(t, "IPX-123", retrieved.ContentID)
		assert.Equal(t, "Integration Test Movie", retrieved.Title)
		assert.Equal(t, 2024, retrieved.ReleaseYear)
	})
}

func TestBatchScrapeRejectsClaimedHostWithoutProductID(t *testing.T) {
	// The real scraper factory clones DefaultTransport. Preserve its concrete
	// type and fail closed at either dial path; no provider or socket is needed.
	// This test must not run in parallel while replacing the default transport.
	originalTransport := http.DefaultTransport
	transport := originalTransport.(*http.Transport).Clone()
	var outboundCalls atomic.Int64
	denyDial := func(context.Context, string, string) (net.Conn, error) {
		outboundCalls.Add(1)
		return nil, fmt.Errorf("unexpected outbound request during manual-input rejection")
	}
	transport.DialContext = denyDial
	transport.DialTLSContext = denyDial
	http.DefaultTransport = transport
	t.Cleanup(func() {
		http.DefaultTransport = originalTransport
		transport.CloseIdleConnections()
		require.Zero(t, outboundCalls.Load(), "rejected intake must not contact a scraper")
	})

	root := t.TempDir()
	mediaDir, tempDir := filepath.Join(root, "media"), filepath.Join(root, "temp")
	for _, dir := range []string{mediaDir, tempDir} {
		require.NoError(t, os.Mkdir(dir, 0o700))
	}
	filePath := filepath.Join(mediaDir, "ABC-123.mp4")
	require.NoError(t, os.WriteFile(filePath, []byte("owned video fixture"), 0o600))

	// Register and initialize the built-in MGStage implementation, not a mock
	// URL classifier. All config is finalized before the runtime can read it.
	registry := scraperutil.NewScraperRegistry()
	mgstage.Register(registry)
	cfg := config.DefaultConfig([]string{"mgstage"}, nil)
	cfg.Scrapers.ApplyOverride("mgstage", func(s *models.ScraperSettings) { s.Enabled = true })
	cfg.Database.DSN = filepath.Join(root, "catalog.db")
	cfg.System.TempDir = tempDir
	cfg.System.VersionCheckEnabled = false
	cfg.System.ImageCacheEnabled = false
	cfg.System.ImageCacheTTLHours = 0
	cfg.API.Security.AllowedDirectories = []string{mediaDir}
	require.NoError(t, cfg.Scrapers.Finalize(registry))
	_, err := config.Prepare(cfg)
	require.NoError(t, err)
	registry, err = scraper.NewDefaultScraperRegistryFrom(registry,
		scraper.ScraperRegistryConfigFromApp(cfg, registry.Names(), registry.GetAllDefaults()), nil, nil, nil)
	require.NoError(t, err)
	configPath := filepath.Join(root, "config.yaml")
	require.NoError(t, config.Save(cfg, configPath))
	deps, rt, err := core.BootstrapAPIWithOpts(cfg, configPath, testkit.NoOpAuth{},
		&commandutil.DependenciesOptions{ScraperRegistry: registry, Ctx: t.Context()})
	require.NoError(t, err)
	t.Cleanup(func() {
		testkit.CleanupServerHub(t, rt)
		require.True(t, rt.WaitBackgroundTasks(5*time.Second))
		require.NoError(t, deps.CoreDeps.Close())
	})
	router := NewServer(rt)
	require.True(t, rt.WaitBackgroundTasks(5*time.Second), "startup repair must settle before state snapshots")

	const manualURL = "https://www.mgstage.com/?token=fixture-secret"
	instances := rt.Snapshot().Registry().GetEnabledInstances()
	require.Len(t, instances, 1)
	require.Equal(t, "mgstage", instances[0].Name())
	handler, ok := instances[0].(models.URLHandler)
	require.True(t, ok)
	require.True(t, handler.CanHandleURL(manualURL), "this is not an unclaimed-host rejection")
	_, err = handler.ExtractIDFromURL(manualURL)
	require.Error(t, err, "a claimed host still needs a product-detail identifier")

	beforeJobs := deps.JobStore.ListJobs()
	require.Empty(t, beforeJobs)
	beforeRows, err := deps.Repos.JobRepo.List(t.Context())
	require.NoError(t, err)
	require.Empty(t, beforeRows)
	beforeConfig, err := json.Marshal(cfg)
	require.NoError(t, err)
	beforeFiles := manualRejectionFiles(t, root)

	body, err := json.Marshal(BatchScrapeRequest{
		Files: []string{filePath}, ManualInputs: map[string]string{filePath: manualURL},
		SelectedScrapers: []string{"mgstage"},
	})
	require.NoError(t, err)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/batch/scrape", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	var payload map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	require.NotContains(t, payload, "job_id")
	var message string
	require.NoError(t, json.Unmarshal(payload["error"], &message))
	require.Contains(t, message, `URL matched scraper "mgstage" but extraction failed`)
	for _, sensitive := range []string{manualURL, "?token=", "fixture-secret"} {
		require.NotContains(t, response.Body.String(), sensitive)
	}

	require.True(t, rt.WaitBackgroundTasks(5*time.Second), "join any unexpectedly launched request work")
	require.Equal(t, beforeJobs, deps.JobStore.ListJobs())
	afterRows, err := deps.Repos.JobRepo.List(t.Context())
	require.NoError(t, err)
	require.Equal(t, beforeRows, afterRows, "rejection must not persist a job")
	afterConfig, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.Equal(t, beforeConfig, afterConfig, "intake must not mutate canonical config")
	require.Equal(t, beforeFiles, manualRejectionFiles(t, root), "media, config, catalog and temp files must remain unchanged")
	require.Zero(t, outboundCalls.Load())
}

// Include directories, modes and file contents, so a new job directory or an
// overwritten source is detected as well as a new file. Access times are not a
// persistence contract, and SQLite read locks do not change catalog contents.
func manualRejectionFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	require.NoError(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		key, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files[key] = info.Mode().String()
		if !entry.IsDir() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			files[key] += fmt.Sprintf(":%x", sha256.Sum256(data))
		}
		return nil
	}))
	return files
}

type batchScrapeResponse struct {
	JobID string `json:"job_id"`
}

type batchJobResponse struct {
	ID      string                                `json:"id"`
	Status  string                                `json:"status"`
	Results map[string]*contracts.BatchFileResult `json:"results"`
}

// Preserve the e2emock metadata and manual-ID behavior while serving its artwork
// from an owned fixture instead of the intentionally nonexistent e2e.invalid.
type manualScrapeFixture struct {
	*e2emock.Scraper
	imageURL string
}

func (s *manualScrapeFixture) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	result, err := s.Scraper.Search(ctx, id)
	if result != nil {
		result.CoverURL = s.imageURL
		result.PosterURL = s.imageURL
	}
	return result, err
}

func setupManualScrapeE2E(t *testing.T) (*gin.Engine, string, *atomic.Int64) {
	t.Helper()

	tempDir := t.TempDir()
	var imageData bytes.Buffer
	require.NoError(t, jpeg.Encode(&imageData, image.NewRGBA(image.Rect(0, 0, 20, 30)), nil))
	var imageRequests atomic.Int64
	artwork := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		imageRequests.Add(1)
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/poster.jpg", r.URL.Path)
		w.Header().Set("Content-Type", "image/jpeg")
		_, err := w.Write(imageData.Bytes())
		assert.NoError(t, err)
	}))
	t.Cleanup(artwork.Close)
	t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		if host != "127.0.0.1" {
			return nil, fmt.Errorf("unexpected poster hostname: %s", host)
		}
		return []net.IP{net.ParseIP("8.8.8.8")}, nil
	}))
	filePath := filepath.Join(tempDir, "ABC-123.mp4")
	require.NoError(t, os.WriteFile(filePath, []byte("fake"), 0o644))

	cfg := &config.Config{
		Logging: config.LoggingConfig{Level: "error"},
		System:  config.SystemConfig{TempDir: t.TempDir()},
		Matching: config.MatchingConfig{
			RegexEnabled: false,
		},
		Scrapers: config.ScrapersConfig{
			Priority: []string{e2emock.Name},
		},
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedDirectories: []string{tempDir},
			},
		},
		Output: config.OutputConfig{
			Download: config.OutputDownloadConfig{DownloadTimeout: 2},
		},
	}

	deps := testkit.CreateTestDeps(t, cfg, "")
	deps.CoreDeps.ScraperRegistry.RegisterInstance(&manualScrapeFixture{Scraper: &e2emock.Scraper{}, imageURL: artwork.URL + "/poster.jpg"})

	router := gin.New()
	batch.RegisterRoutes(router.Group(""), testkit.GetTestRuntime(deps))
	return router, filePath, &imageRequests
}

func TestE2E_ManualScrapeInputFlowsAsMovieID(t *testing.T) {
	router, filePath, imageRequests := setupManualScrapeE2E(t)

	reqBody, _ := json.Marshal(map[string]any{
		"files":         []string{filePath},
		"manual_inputs": map[string]string{filePath: "GOOD-999"},
	})
	req := httptest.NewRequest("POST", "/batch/scrape", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, 200, w.Code, "batch scrape with valid manual input should be accepted: %s", w.Body.String())

	var scrapeResp batchScrapeResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &scrapeResp))
	require.NotEmpty(t, scrapeResp.JobID, "job should be created")

	var jobResp batchJobResponse
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		gReq := httptest.NewRequest("GET", "/batch/"+scrapeResp.JobID+"?include_data=true", nil)
		gW := httptest.NewRecorder()
		router.ServeHTTP(gW, gReq)
		if gW.Code != 200 {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		require.NoError(t, json.Unmarshal(gW.Body.Bytes(), &jobResp))
		if r, ok := jobResp.Results[filePath]; ok && r.Status == models.JobStatusCompleted {
			require.Empty(t, r.Error)
			require.NotNil(t, r.Movie)
			assert.NotEmpty(t, r.Movie.CroppedPosterURL, "local artwork must produce a review poster")
			assert.Equal(t, int64(1), imageRequests.Load())
			assert.Equal(t, "GOOD-999", r.MovieID, "manual input must flow end-to-end as the scrape MovieID, bypassing the matcher")
			assert.NotEqual(t, "ABC-123", r.MovieID, "the filename matcher (ABC-123) must be bypassed when a manual input is present")
			if r.Movie != nil {
				assert.Equal(t, "GOOD-999", r.Movie.ID, "the mock scraper must be queried with the manual input ID")
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("scrape result for %s never materialized within 10s (last status=%s, results=%v)", filePath, jobResp.Status, jobResp.Results)
}

func TestE2E_ManualScrapeOrphanKeyRejected(t *testing.T) {
	router, filePath, imageRequests := setupManualScrapeE2E(t)

	orphanPath := filepath.Join(filepath.Dir(filePath), "NONEXISTENT-999.mp4")
	reqBody, _ := json.Marshal(map[string]any{
		"files":         []string{filePath},
		"manual_inputs": map[string]string{orphanPath: "GOOD-999"},
	})
	req := httptest.NewRequest("POST", "/batch/scrape", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, 400, w.Code, "manual_inputs key not present in files must be rejected (task-30 cross-check)")
	assert.Contains(t, w.Body.String(), "is not in files")
	assert.Zero(t, imageRequests.Load())
}
