package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"

	"github.com/javinizer/javinizer-go/internal/api/apperrors"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/system"
)

func doMiddlewareGet(router http.Handler, path, remoteAddr string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestInstallEnvironmentInjector(t *testing.T) {
	var typedNil *commandutil.CoreDeps
	newDeps := func(env system.Environment) *commandutil.CoreDeps {
		d := &commandutil.CoreDeps{}
		d.SetInstallEnvironment(env)
		return d
	}
	for _, tc := range []struct {
		name string
		deps *commandutil.CoreDeps
		want system.Environment
	}{
		{"desktop", newDeps(system.EnvironmentDesktop), system.EnvironmentDesktop},
		{"docker", newDeps(system.EnvironmentDocker), system.EnvironmentDocker},
		{"cli", newDeps(system.EnvironmentCLI), system.EnvironmentCLI},
		{"nil deps defaults to cli", nil, system.EnvironmentCLI},
		{"typed nil deps defaults to cli", typedNil, system.EnvironmentCLI},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := gin.New()
			r.Use(InstallEnvironmentInjector(tc.deps))
			r.GET("/test", func(c *gin.Context) {
				got, ok := apperrors.InstallEnvironmentFromContext(c.Request.Context())
				require.True(t, ok)
				assert.Equal(t, tc.want, got)
				c.Status(http.StatusOK)
			})
			assert.Equal(t, http.StatusOK, doMiddlewareGet(r, "/test", "").Code)
		})
	}
}

func TestValidateJobID(t *testing.T) {
	for _, path := range []string{"/jobs/.", "/jobs/..", "/jobs/a%5Cb", "/missing-id"} {
		t.Run(path, func(t *testing.T) {
			called := false
			r := gin.New()
			h := func(c *gin.Context) { called = true; c.Status(http.StatusNoContent) }
			r.GET("/jobs/:id", ValidateJobID(), h)
			r.GET("/missing-id", ValidateJobID(), h)
			rec := doMiddlewareGet(r, path, "")
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Contains(t, rec.Body.String(), `"error":`)
			require.False(t, called)
		})
	}
	r, observed := gin.New(), ""
	r.GET("/jobs/:id", ValidateJobID(), func(c *gin.Context) { observed = c.Param("id"); c.Status(http.StatusNoContent) })
	require.Equal(t, http.StatusNoContent, doMiddlewareGet(r, "/jobs/job-123_abc", "").Code)
	require.Equal(t, "job-123_abc", observed)
}

func TestRateLimitMiddleware(t *testing.T) {
	router := func(limiter *IPRateLimiter) *gin.Engine {
		r := gin.New()
		r.Use(RateLimitMiddleware(limiter))
		r.GET("/test", func(c *gin.Context) { c.JSON(200, gin.H{"status": "ok"}) })
		return r
	}
	for _, tc := range []struct {
		name    string
		limiter *IPRateLimiter
		reqs    []string
		codes   []int
	}{
		{"allows within limit", NewIPRateLimiter(rate.Limit(10), 10), []string{"192.0.2.1:1", "192.0.2.1:1", "192.0.2.1:1"}, []int{200, 200, 200}},
		{"rejects over limit", NewIPRateLimiter(rate.Limit(1), 2), []string{"192.0.2.1:1", "192.0.2.1:1", "192.0.2.1:1"}, []int{200, 200, 429}},
		{"independent IPs", NewIPRateLimiter(rate.Limit(1), 1), []string{"192.0.2.1:1", "192.0.2.2:1"}, []int{200, 200}},
		{"disabled when nil", nil, []string{"192.0.2.1:1", "192.0.2.1:1", "192.0.2.1:1"}, []int{200, 200, 200}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := router(tc.limiter)
			for i, ip := range tc.reqs {
				assert.Equal(t, tc.codes[i], doMiddlewareGet(r, "/test", ip).Code)
			}
		})
	}
	r := gin.New()
	r.GET("/read", func(c *gin.Context) { c.JSON(200, gin.H{"status": "ok"}) })
	for range 5 {
		assert.Equal(t, 200, doMiddlewareGet(r, "/read", "192.0.2.1:1").Code)
	}
}

func TestIPRateLimiter_EvictionAndCap(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	l := NewIPRateLimiter(rate.Every(time.Second), 5)
	l.ttl, l.maxEntries, l.nowFn = 5*time.Minute, 100, func() time.Time { return now }
	l.getLimiter("10.0.0.1")
	now = now.Add(3 * time.Minute)
	l.getLimiter("10.0.0.2")
	assert.Len(t, l.limiters, 2)
	now = now.Add(3 * time.Minute)
	l.getLimiter("10.0.0.3")
	assert.NotContains(t, l.limiters, "10.0.0.1")
	assert.Contains(t, l.limiters, "10.0.0.2")
	assert.Contains(t, l.limiters, "10.0.0.3")

	l = NewIPRateLimiter(rate.Every(time.Second), 5)
	l.ttl, l.maxEntries, l.nowFn = 15*time.Minute, 2, func() time.Time { return now }
	l.getLimiter("10.0.0.1")
	now = now.Add(time.Second)
	l.getLimiter("10.0.0.2")
	now = now.Add(time.Second)
	l.getLimiter("10.0.0.1")
	now = now.Add(time.Second)
	l.getLimiter("10.0.0.3")
	assert.Len(t, l.limiters, 2)
	assert.Contains(t, l.limiters, "10.0.0.1")
	assert.NotContains(t, l.limiters, "10.0.0.2")
	assert.Contains(t, l.limiters, "10.0.0.3")
}
