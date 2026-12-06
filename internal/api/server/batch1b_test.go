package server

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMutatingRouteGroupsEnforceWriteRateLimitWhileReadsRemainUnthrottled(t *testing.T) {
	gin.SetMode(gin.TestMode)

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
