package middleware

import (
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"golang.org/x/time/rate"
)

func newRateLimitedRouter(limiter *IPRateLimiter) *gin.Engine {
	r := gin.New()
	r.Use(RateLimitMiddleware(limiter))
	r.GET("/test", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ok"}) })
	return r
}

func TestRateLimitMiddleware(t *testing.T) {
	t.Run("allows within limit", func(t *testing.T) {
		r := newRateLimitedRouter(NewIPRateLimiter(rate.Limit(10), 10))
		for i := 0; i < 10; i++ {
			assert.Equal(t, http.StatusOK, doMiddlewareGet(r, "/test", "192.0.2.1:1234").Code)
		}
	})
	t.Run("rejects over limit", func(t *testing.T) {
		r := newRateLimitedRouter(NewIPRateLimiter(rate.Limit(1), 2))
		assert.Equal(t, http.StatusOK, doMiddlewareGet(r, "/test", "192.0.2.1:1234").Code)
		assert.Equal(t, http.StatusOK, doMiddlewareGet(r, "/test", "192.0.2.1:1234").Code)
		assert.Equal(t, http.StatusTooManyRequests, doMiddlewareGet(r, "/test", "192.0.2.1:1234").Code)
	})
	t.Run("independent IPs", func(t *testing.T) {
		r := newRateLimitedRouter(NewIPRateLimiter(rate.Limit(1), 1))
		assert.Equal(t, http.StatusOK, doMiddlewareGet(r, "/test", "192.0.2.1:1234").Code)
		assert.Equal(t, http.StatusOK, doMiddlewareGet(r, "/test", "192.0.2.2:1234").Code)
	})
	t.Run("disabled when nil", func(t *testing.T) {
		r := newRateLimitedRouter(nil)
		for i := 0; i < 100; i++ {
			assert.Equal(t, http.StatusOK, doMiddlewareGet(r, "/test", "192.0.2.1:1234").Code)
		}
	})
	t.Run("read router unaffected", func(t *testing.T) {
		r := gin.New()
		r.GET("/read", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ok"}) })
		for i := 0; i < 5; i++ {
			assert.Equal(t, http.StatusOK, doMiddlewareGet(r, "/read", "192.0.2.1:1234").Code)
		}
	})
}

func TestIPRateLimiter_EvictionAndCap(t *testing.T) {
	t.Run("ttl eviction", func(t *testing.T) {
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
	})
	t.Run("max entries cap", func(t *testing.T) {
		now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
		l := NewIPRateLimiter(rate.Every(time.Second), 5)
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
	})
}
