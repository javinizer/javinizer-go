package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

func TestCORS_OriginValidationAndPreflight(t *testing.T) {
	for _, tc := range []struct {
		name              string
		allowed           []string
		origin, wantAllow string
		wantCreds         string
	}{
		{"wildcard rejected", []string{"*"}, "http://evil.com", "", ""},
		{"empty config allows same-origin", []string{}, "http://localhost:8080", "http://localhost:8080", "true"},
		{"empty config blocks foreign", []string{}, "http://evil.com", "", ""},
		{"specific allowed", []string{"http://localhost:3000"}, "http://localhost:3000", "http://localhost:3000", "true"},
		{"specific blocked", []string{"http://localhost:3000"}, "http://evil.com", "", ""},
		{"same-origin allowed with allowlist", []string{"http://localhost:3000"}, "http://localhost:8080", "http://localhost:8080", "true"},
		{"empty origin blocked with allowlist", []string{"http://localhost:3000"}, "", "", ""},
		{"multiple allowed first matches", []string{"http://localhost:3000", "http://localhost:8080"}, "http://localhost:3000", "http://localhost:3000", "true"},
		{"no origin with empty config", []string{}, "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{API: config.APIConfig{Security: config.SecurityConfig{AllowedOrigins: tc.allowed}}, Logging: config.LoggingConfig{Level: "error"}}
			r, _ := newBasicServer(t, cfg, nil, nil)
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
		name    string
		allowed []string
		origin  string
		wantHdr bool
	}{
		{"preflight wildcard rejected", []string{"*"}, "http://localhost:3000", false},
		{"preflight valid specific", []string{"http://localhost:3000"}, "http://localhost:3000", true},
		{"preflight blocked", []string{"http://localhost:3000"}, "http://evil.com", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{API: config.APIConfig{Security: config.SecurityConfig{AllowedOrigins: tc.allowed}}, Logging: config.LoggingConfig{Level: "error"}}
			r, _ := newBasicServer(t, cfg, nil, nil)
			w := serveReq(r, "OPTIONS", "/api/v1/scrape", nil, "Origin", tc.origin, "Access-Control-Request-Method", "POST")
			assert.Equal(t, 204, w.Code)
			if tc.wantHdr {
				assert.Contains(t, w.Header().Get("Access-Control-Allow-Methods"), "POST")
			}
		})
	}
}

func TestSecurity_InputValidationAndErrorLeakage(t *testing.T) {
	openMemDB := func(t *testing.T) *database.DB {
		db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:"})
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
		return db
	}

	reg := scraperutil.NewScraperRegistry()
	reg.RegisterInstance(testkit.NewMockScraperWithResults("r18dev", true, &models.ScraperResult{ID: "IPX-001", Title: "Test"}, nil))
	cfg := &config.Config{API: config.APIConfig{Security: config.SecurityConfig{AllowedOrigins: []string{"*"}}}, Logging: config.LoggingConfig{Level: "error"}, Scrapers: config.ScrapersConfig{Priority: []string{"r18dev"}}}
	r, _ := newBasicServer(t, cfg, reg, openMemDB(t))

	badTemplate := config.DefaultConfig(nil, nil)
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
		{"path traversal", "POST", "/api/v1/batch/scrape", BatchScrapeRequest{Files: []string{"../../../etc/passwd"}}, 403, func(t *testing.T, w *httptest.ResponseRecorder) {
			assert.Contains(t, strings.ToLower(w.Body.String()), "access")
		}},
		{"long movie ID", "POST", "/api/v1/scrape", map[string]string{"id": strings.Repeat("A", 10000)}, 500, nil},
		{"null byte ID", "POST", "/api/v1/scrape", map[string]string{"id": "IPX-001\x00malicious"}, 500, func(t *testing.T, w *httptest.ResponseRecorder) {
			assert.NotContains(t, w.Body.String(), "\x00")
		}},
		{"malicious template config", "PUT", "/api/v1/config", badTemplate, 200, func(t *testing.T, w *httptest.ResponseRecorder) {
			assert.Contains(t, w.Body.String(), "successfully")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, err := json.Marshal(tc.body)
			require.NoError(t, err)
			w := serveReq(r, tc.method, tc.path, bytes.NewBuffer(b), "Content-Type", "application/json")
			assert.Equal(t, tc.want, w.Code)
			if tc.check != nil {
				tc.check(t, w)
			}
		})
	}

	regErr := scraperutil.NewScraperRegistry()
	regErr.RegisterInstance(testkit.NewMockScraperWithResults("r18dev", true, nil, fmt.Errorf("not found")))
	rErr, _ := newBasicServer(t, &config.Config{Logging: config.LoggingConfig{Level: "error"}, Scrapers: config.ScrapersConfig{Priority: []string{"r18dev"}}}, regErr, openMemDB(t))
	w := serveReq(rErr, "POST", "/api/v1/scrape", strings.NewReader(`{"id":"IPX-001"}`), "Content-Type", "application/json")
	assert.Equal(t, 404, w.Code)
	var errResp ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &errResp))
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
	tests := []struct {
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
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{API: config.APIConfig{Security: config.SecurityConfig{AllowedOrigins: tt.allowedOrigins}}, Logging: config.LoggingConfig{Level: "error"}}
			router, _ := newBasicServer(t, cfg, nil, nil)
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
		proxies          []string
		remote, xff      string
		expectedClientIP string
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
		assert.Equal(t, tc.expectedClientIP, gotIP)
	}

	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedOrigins = nil
	deps := createTestDeps(t, cfg, filepath.Join(t.TempDir(), "config.yaml"))
	rt := testkit.GetTestRuntime(deps)
	NewServer(rt)
	t.Cleanup(func() { cleanupServerHub(t, deps) })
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
