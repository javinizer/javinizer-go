package batch

import (
	"bytes"
	"encoding/json"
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

func TestBatchScrape_BlocksSymlinkFileEscapeAndDirectories(t *testing.T) {
	initTestWebSocket(t)
	gin.SetMode(gin.TestMode)

	allowedDir := t.TempDir()
	outsideDir := t.TempDir()
	deniedDir := filepath.Join(allowedDir, "denied")
	require.NoError(t, os.MkdirAll(deniedDir, 0o755))

	outsideFile := filepath.Join(outsideDir, "SECRET-001.mp4")
	require.NoError(t, os.WriteFile(outsideFile, []byte("secret"), 0o644))

	deniedFile := filepath.Join(deniedDir, "DENIED-001.mp4")
	require.NoError(t, os.WriteFile(deniedFile, []byte("denied"), 0o644))

	escapeLink := filepath.Join(allowedDir, "IPX-001.mp4")
	require.NoError(t, os.Symlink(outsideFile, escapeLink))

	deniedLink := filepath.Join(allowedDir, "IPX-002.mp4")
	require.NoError(t, os.Symlink(deniedFile, deniedLink))

	cfg := &config.Config{
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedDirectories: []string{allowedDir},
				DeniedDirectories:  []string{deniedDir},
			},
		},
	}
	deps := createTestDeps(t, cfg, "")

	router := gin.New()
	router.POST("/batch/scrape", batchScrape(testkit.GetTestRuntime(deps)))

	for _, tc := range []struct {
		name string
		path string
	}{
		{"symlink escaping allowed directory", escapeLink},
		{"symlink pointing into denied directory", deniedLink},
		{"directory path instead of file", allowedDir},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload, err := json.Marshal(map[string]any{"files": []string{tc.path}})
			require.NoError(t, err)

			req := httptest.NewRequest(http.MethodPost, "/batch/scrape", bytes.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			assert.Equal(t, http.StatusForbidden, w.Code)
		})
	}
}
