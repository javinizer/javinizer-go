package middleware

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"golang.org/x/time/rate"
)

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
