package middleware

import (
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/time/rate"
)

const (
	defaultRateLimiterEntryTTL   = 15 * time.Minute
	defaultRateLimiterMaxEntries = 10000
)

type ipLimiterEntry struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

// IPRateLimiter tracks a rate limiter per client IP and enforces a shared
// rate and burst for each, evicting stale or excess entries to bound memory.
type IPRateLimiter struct {
	mu         sync.Mutex
	limiters   map[string]*ipLimiterEntry
	rate       rate.Limit
	burst      int
	ttl        time.Duration
	maxEntries int
	nowFn      func() time.Time
	lastSweep  time.Time
}

// NewIPRateLimiter constructs an IPRateLimiter with the given request rate
// and burst size per client IP.
func NewIPRateLimiter(r rate.Limit, burst int) *IPRateLimiter {
	return &IPRateLimiter{
		limiters:   make(map[string]*ipLimiterEntry),
		rate:       r,
		burst:      burst,
		ttl:        defaultRateLimiterEntryTTL,
		maxEntries: defaultRateLimiterMaxEntries,
		nowFn:      time.Now,
	}
}

func (l *IPRateLimiter) getLimiter(ip string) *rate.Limiter {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.nowFn()
	if entry, exists := l.limiters[ip]; exists {
		entry.lastSeen = now
		return entry.limiter
	}
	l.evictLocked(now)
	limiter := rate.NewLimiter(l.rate, l.burst)
	l.limiters[ip] = &ipLimiterEntry{
		limiter:  limiter,
		lastSeen: now,
	}
	return limiter
}

func (l *IPRateLimiter) evictLocked(now time.Time) {
	if l.ttl > 0 && (len(l.limiters) >= l.maxEntries || l.lastSweep.IsZero() || now.Sub(l.lastSweep) >= l.ttl) {
		for key, entry := range l.limiters {
			if now.Sub(entry.lastSeen) >= l.ttl {
				delete(l.limiters, key)
			}
		}
		l.lastSweep = now
	}
	if l.maxEntries > 0 {
		for len(l.limiters) >= l.maxEntries {
			var oldestKey string
			var oldestTime time.Time
			hasOldest := false
			for key, entry := range l.limiters {
				if !hasOldest || entry.lastSeen.Before(oldestTime) {
					oldestKey = key
					oldestTime = entry.lastSeen
					hasOldest = true
				}
			}
			delete(l.limiters, oldestKey)
		}
	}
}

// RateLimitMiddleware returns a gin middleware that aborts with 429 when the
// caller's IP exceeds its rate limit.
func RateLimitMiddleware(limiter *IPRateLimiter) gin.HandlerFunc {
	return func(c *gin.Context) {
		if limiter == nil {
			c.Next()
			return
		}
		ip := c.ClientIP()
		if !limiter.getLimiter(ip).Allow() {
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{
				"error": "too many requests, please try again later",
			})
			return
		}
		c.Next()
	}
}
