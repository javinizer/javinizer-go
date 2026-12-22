package scrape

import (
	"fmt"
	"sync"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
)

const circuitBreakerThreshold = 2

const circuitBreakerCooldown = 60 * time.Second

type scraperCircuitBreaker struct {
	mu        sync.Mutex
	failures  map[string]int
	tripped   map[string]bool
	trippedAt map[string]time.Time
	threshold int
	cooldown  time.Duration
}

func newScraperCircuitBreaker(threshold int) *scraperCircuitBreaker {
	if threshold < 1 {
		threshold = circuitBreakerThreshold
	}
	return &scraperCircuitBreaker{
		failures:  make(map[string]int),
		tripped:   make(map[string]bool),
		trippedAt: make(map[string]time.Time),
		threshold: threshold,
		cooldown:  circuitBreakerCooldown,
	}
}

func (b *scraperCircuitBreaker) skipFailure(name string) *models.ScraperError {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.tripped[name] {
		return nil
	}
	if time.Since(b.trippedAt[name]) < b.cooldown {
		return &models.ScraperError{
			Scraper:   name,
			Kind:      models.ScraperErrorKindUnavailable,
			Message:   fmt.Sprintf("scraper skipped: circuit breaker tripped after %d consecutive failure(s)", b.failures[name]),
			Retryable: true,
			Temporary: true,
		}
	}
	b.trippedAt[name] = time.Now()
	return nil
}

func (b *scraperCircuitBreaker) isTripped(name string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.tripped[name]
}

func (b *scraperCircuitBreaker) recordOutcome(name string, failure *models.ScraperError) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if failure == nil {
		delete(b.failures, name)
		delete(b.tripped, name)
		delete(b.trippedAt, name)
		return
	}
	if failure.Kind != models.ScraperErrorKindUnavailable {
		delete(b.failures, name)
		delete(b.tripped, name)
		delete(b.trippedAt, name)
		return
	}
	b.failures[name]++
	if b.failures[name] >= b.threshold {
		b.tripped[name] = true
		b.trippedAt[name] = time.Now()
	}
}
