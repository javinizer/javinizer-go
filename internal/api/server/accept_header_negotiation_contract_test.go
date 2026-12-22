package server_test

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/server"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
)

func TestPublicServerAcceptNegotiationPreservesFallbackContract(t *testing.T) {
	prev := gin.Mode()
	t.Cleanup(func() { gin.SetMode(prev) })
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = filepath.Join(t.TempDir(), "work")
	router := server.NewServer(testkit.GetTestRuntime(testkit.CreateTestDeps(t, cfg, "")))
	const path = "/accept-contract/unmatched-page"
	for _, tc := range []struct {
		name, method, accept string
		html                 bool
	}{
		{"html", "GET", "text/html", true},
		{"empty", "GET", "", false},
		{"whitespace", "GET", " \t ", false},
		{"commas", "GET", ", ,", false},
		{"semicolons", "GET", ";;;, ;", false},
		{"JSON", "GET", "application/json", false},
		{"wildcard", "GET", "*/*", false},
		{"mixed case", "GET", " TEXT/HTML ; Q=0.5 ", true},
		{"leading empty", "GET", ", ;,application/json, text/html;q=0.1,", true},
		{"q=0", "GET", "text/html;q=0", false},
		{"q=0.0", "GET", "text/html;q=0.0", false},
		{"q=0.00", "GET", "text/html;q=0.00", false},
		{"q=0.000", "GET", "text/html;q=0.000", false},
		{"later positive", "GET", "text/html;q=0, text/html;q=0.5", true},
		{"charset param", "GET", "text/html;charset=utf-8;q=0.5", true},
		{"HEAD html", "HEAD", "text/html", true},
		{"POST html", "POST", "text/html", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, path, nil)
			req.Header.Set("Accept", tc.accept)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if tc.html && tc.method == "HEAD" {
				require.Equal(t, 204, w.Code)
				require.Empty(t, w.Body.String())
			} else if tc.html {
				require.Equal(t, 200, w.Code)
				require.Contains(t, w.Header().Get("Content-Type"), "text/html")
				require.Contains(t, strings.ToLower(w.Body.String()), "<html")
				require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
				require.Contains(t, w.Header().Values("Vary"), "Cookie")
			} else {
				require.Equal(t, 404, w.Code)
				var body map[string]any
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
				require.Equal(t, map[string]any{"error": "Not Found", "message": "The requested resource does not exist", "path": path, "method": tc.method}, body)
			}
		})
	}
}
