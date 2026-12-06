package auth

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
)

func TestSetupAuth_LockoutAndRateLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)

	newTestSetupRT := func(t *testing.T, secret string) *core.APIRuntime {
		t.Helper()
		cfgPath := filepath.Join(t.TempDir(), "config.yaml")
		mgr, err := NewAuthManager(cfgPath, time.Hour, func(key string) (string, bool) {
			if key == "JAVINIZER_SETUP_SECRET" && secret != "" {
				return secret, true
			}
			return "", false
		})
		require.NoError(t, err)
		deps := &core.APIDeps{
			CoreDeps: &commandutil.CoreDeps{},
			Auth:     mgr,
		}
		deps.CoreDeps.SetConfig(config.DefaultConfig(nil, nil))
		rt := core.NewAPIRuntime(deps)
		rt.InitAPIConfig()
		return rt
	}

	t.Run("locks out after maxFailedSetupAttempts wrong bootstrap secrets and recovers after lockout duration", func(t *testing.T) {
		now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
		tracker := newSetupAttemptTracker()
		tracker.nowFn = func() time.Time { return now }

		rt := newTestSetupRT(t, "correct-secret")
		router := gin.New()
		router.POST("/api/v1/auth/setup", setupAuthWithTracker(rt, tracker))

		payload, _ := json.Marshal(map[string]string{"username": "admin", "password": "password123"})

		for i := 0; i < maxFailedSetupAttempts; i++ {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", bytes.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Setup-Secret", "wrong-secret")
			req.RemoteAddr = "203.0.113.10:12345"
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, http.StatusForbidden, w.Code)
		}

		reqLocked := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", bytes.NewReader(payload))
		reqLocked.Header.Set("Content-Type", "application/json")
		reqLocked.Header.Set("X-Setup-Secret", "correct-secret")
		reqLocked.RemoteAddr = "203.0.113.10:12345"
		wLocked := httptest.NewRecorder()
		router.ServeHTTP(wLocked, reqLocked)
		assert.Equal(t, http.StatusTooManyRequests, wLocked.Code)

		now = now.Add(setupLockoutDuration + time.Second)
		reqRecovered := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", bytes.NewReader(payload))
		reqRecovered.Header.Set("Content-Type", "application/json")
		reqRecovered.Header.Set("X-Setup-Secret", "correct-secret")
		reqRecovered.RemoteAddr = "203.0.113.10:12345"
		wRecovered := httptest.NewRecorder()
		router.ServeHTTP(wRecovered, reqRecovered)
		assert.Equal(t, http.StatusOK, wRecovered.Code)
	})

	t.Run("failure window resets after failedSetupWindow and untrusted remote attempts also lock out", func(t *testing.T) {
		now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
		tracker := newSetupAttemptTracker()
		tracker.nowFn = func() time.Time { return now }

		rt := newTestSetupRT(t, "")
		router := gin.New()
		router.POST("/api/v1/auth/setup", setupAuthWithTracker(rt, tracker))

		payload, _ := json.Marshal(map[string]string{"username": "admin", "password": "password123"})

		for i := 0; i < 3; i++ {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", bytes.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			req.RemoteAddr = "203.0.113.20:12345"
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, http.StatusForbidden, w.Code)
		}

		now = now.Add(failedSetupWindow + time.Second)
		for i := 0; i < maxFailedSetupAttempts; i++ {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", bytes.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			req.RemoteAddr = "203.0.113.20:12345"
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, http.StatusForbidden, w.Code)
		}

		reqLocked := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", bytes.NewReader(payload))
		reqLocked.Header.Set("Content-Type", "application/json")
		reqLocked.RemoteAddr = "127.0.0.1:12345"
		wLocked := httptest.NewRecorder()
		router.ServeHTTP(wLocked, reqLocked)
		assert.Equal(t, http.StatusTooManyRequests, wLocked.Code)
	})

	t.Run("RegisterPublicRoutes applies IP rate limiting to POST /auth/setup", func(t *testing.T) {
		rt := newTestSetupRT(t, "bootstrap-secret")
		router := gin.New()
		_ = router.SetTrustedProxies(nil)
		RegisterPublicRoutes(router.Group("/api/v1"), rt)

		var sawTooMany bool
		for i := 0; i < setupRateLimitBurst+2; i++ {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", bytes.NewBufferString(`{}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Setup-Secret", "bootstrap-secret")
			req.RemoteAddr = "127.0.0.1:50000"
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code == http.StatusTooManyRequests {
				sawTooMany = true
				break
			}
		}
		assert.True(t, sawTooMany, "exceeding burst on POST /api/v1/auth/setup should return 429")
	})
}
