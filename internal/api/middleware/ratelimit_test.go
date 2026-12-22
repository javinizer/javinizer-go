package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"golang.org/x/time/rate"
)

func TestRateLimitMiddleware_AllowsWithinLimit(t *testing.T) {
	limiter := NewIPRateLimiter(rate.Limit(10), 10)
	router := gin.New()
	router.Use(RateLimitMiddleware(limiter))
	router.GET("/test", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	for i := 0; i < 10; i++ {
		req := httptest.NewRequest(http.MethodGet, "/test", nil)
		req.RemoteAddr = "192.0.2.1:1234"
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code, "request %d should be allowed", i+1)
	}
}

func TestRateLimitMiddleware_RejectsOverLimit(t *testing.T) {
	limiter := NewIPRateLimiter(rate.Limit(1), 2)
	router := gin.New()
	router.Use(RateLimitMiddleware(limiter))
	router.GET("/test", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	req.RemoteAddr = "192.0.2.1:1234"

	w1 := httptest.NewRecorder()
	router.ServeHTTP(w1, req)
	assert.Equal(t, http.StatusOK, w1.Code)

	w2 := httptest.NewRecorder()
	router.ServeHTTP(w2, req)
	assert.Equal(t, http.StatusOK, w2.Code)

	w3 := httptest.NewRecorder()
	router.ServeHTTP(w3, req)
	assert.Equal(t, http.StatusTooManyRequests, w3.Code)
}

func TestRateLimitMiddleware_IndependentIPs(t *testing.T) {
	limiter := NewIPRateLimiter(rate.Limit(1), 1)
	router := gin.New()
	router.Use(RateLimitMiddleware(limiter))
	router.GET("/test", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	req1 := httptest.NewRequest(http.MethodGet, "/test", nil)
	req1.RemoteAddr = "192.0.2.1:1234"
	w1 := httptest.NewRecorder()
	router.ServeHTTP(w1, req1)
	assert.Equal(t, http.StatusOK, w1.Code)

	req2 := httptest.NewRequest(http.MethodGet, "/test", nil)
	req2.RemoteAddr = "192.0.2.2:1234"
	w2 := httptest.NewRecorder()
	router.ServeHTTP(w2, req2)
	assert.Equal(t, http.StatusOK, w2.Code)
}

func TestRateLimitMiddleware_DisabledWhenNil(t *testing.T) {
	router := gin.New()
	router.Use(RateLimitMiddleware(nil))
	router.GET("/test", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	for i := 0; i < 100; i++ {
		req := httptest.NewRequest(http.MethodGet, "/test", nil)
		req.RemoteAddr = "192.0.2.1:1234"
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code, "request %d should be allowed when limiter is nil", i+1)
	}
}

func TestRateLimitMiddleware_WriteEndpointsOnly(t *testing.T) {
	limiter := NewIPRateLimiter(rate.Limit(1), 1)

	readRouter := gin.New()
	readRouter.GET("/read", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	writeRouter := gin.New()
	writeRouter.Use(RateLimitMiddleware(limiter))
	writeRouter.POST("/write", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	for i := 0; i < 5; i++ {
		req := httptest.NewRequest(http.MethodGet, "/read", nil)
		req.RemoteAddr = "192.0.2.1:1234"
		w := httptest.NewRecorder()
		readRouter.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code, "read request %d should not be rate limited", i+1)
	}
}

func TestIPRateLimiter_TTLEvictionAndMaxEntriesCap(t *testing.T) {
	t.Run("evicts stale entries after TTL elapses", func(t *testing.T) {
		now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
		limiter := NewIPRateLimiter(rate.Every(time.Second), 5)
		limiter.ttl = 5 * time.Minute
		limiter.maxEntries = 100
		limiter.nowFn = func() time.Time { return now }

		limiter.getLimiter("10.0.0.1")
		now = now.Add(3 * time.Minute)
		limiter.getLimiter("10.0.0.2")
		assert.Len(t, limiter.limiters, 2)

		now = now.Add(3 * time.Minute)
		limiter.getLimiter("10.0.0.3")

		_, existsOld := limiter.limiters["10.0.0.1"]
		_, existsRecent := limiter.limiters["10.0.0.2"]
		_, existsNew := limiter.limiters["10.0.0.3"]
		assert.False(t, existsOld, "stale entry past TTL should be evicted")
		assert.True(t, existsRecent, "recent entry within TTL should remain")
		assert.True(t, existsNew)
	})

	t.Run("caps active entries at maxEntries by evicting oldest", func(t *testing.T) {
		now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
		limiter := NewIPRateLimiter(rate.Every(time.Second), 5)
		limiter.ttl = 15 * time.Minute
		limiter.maxEntries = 2
		limiter.nowFn = func() time.Time { return now }

		limiter.getLimiter("10.0.0.1")
		now = now.Add(time.Second)
		limiter.getLimiter("10.0.0.2")
		now = now.Add(time.Second)
		limiter.getLimiter("10.0.0.1")
		now = now.Add(time.Second)
		limiter.getLimiter("10.0.0.3")

		assert.Len(t, limiter.limiters, 2)
		_, has1 := limiter.limiters["10.0.0.1"]
		_, has2 := limiter.limiters["10.0.0.2"]
		_, has3 := limiter.limiters["10.0.0.3"]
		assert.True(t, has1, "recently refreshed IP should be retained")
		assert.False(t, has2, "oldest IP should be evicted")
		assert.True(t, has3)
	})
}
