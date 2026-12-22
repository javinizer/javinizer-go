package scrape

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

func TestScraperCircuitBreaker(t *testing.T) {
	assert.Equal(t, circuitBreakerThreshold, newScraperCircuitBreaker(0).threshold)
	assert.Equal(t, circuitBreakerThreshold, newScraperCircuitBreaker(-1).threshold)
	assert.False(t, isTransportError(nil))
	assert.False(t, isTransportError(errors.New("logic")))

	b := newScraperCircuitBreaker(2)
	unavail := &models.ScraperError{Kind: models.ScraperErrorKindUnavailable, Scraper: "a"}
	assert.Nil(t, b.skipFailure("a"))
	b.recordOutcome("a", unavail)
	b.recordOutcome("a", nil)
	b.recordOutcome("a", unavail)
	assert.Nil(t, b.skipFailure("a"))
	b.recordOutcome("a", &models.ScraperError{Kind: models.ScraperErrorKindNotFound, Scraper: "a"})
	b.recordOutcome("a", unavail)
	b.recordOutcome("a", unavail)
	require.NotNil(t, b.skipFailure("a"))
	assert.Nil(t, b.skipFailure("b"))

	b.cooldown = 10 * time.Millisecond
	time.Sleep(20 * time.Millisecond)
	assert.Nil(t, b.skipFailure("a"))
	b.recordOutcome("a", unavail)
	require.NotNil(t, b.skipFailure("a"))

	time.Sleep(20 * time.Millisecond)
	assert.Nil(t, b.skipFailure("a"))
	b.recordOutcome("a", &models.ScraperError{Kind: models.ScraperErrorKindNotFound, Scraper: "a"})
	assert.Nil(t, b.skipFailure("a"))

	t.Run("concurrent", func(t *testing.T) {
		cb := newScraperCircuitBreaker(3)
		done := make(chan struct{})
		for range 10 {
			go func() {
				defer func() { done <- struct{}{} }()
				for range 50 {
					cb.recordOutcome("x", &models.ScraperError{Kind: models.ScraperErrorKindUnavailable, Scraper: "x"})
					cb.recordOutcome("x", nil)
					_ = cb.skipFailure("x")
				}
			}()
		}
		for range 10 {
			<-done
		}
	})
}

func TestCircuitBreakerIntegration(t *testing.T) {
	blocking := &cidCtxResolverScraper{
		mockScraper: &mockScraper{name: "dmm", enabled: true},
		resolveFn:   func(context.Context, string) (string, error) { panic("must not call") },
	}
	s := &Scraper{registry: newRegistry(blocking), breaker: newScraperCircuitBreaker(1)}
	s.breaker.recordOutcome("dmm", &models.ScraperError{Kind: models.ScraperErrorKindUnavailable, Scraper: "dmm"})
	assert.Equal(t, "MOVIE-001", s.resolveContentID(t.Context(), "MOVIE-001", []string{"dmm"}))

	s.breaker.trippedAt["dmm"] = time.Now().Add(-2 * s.breaker.cooldown)
	assert.Equal(t, "MOVIE-001", s.resolveContentID(t.Context(), "MOVIE-001", []string{"dmm"}))

	dead, cancel := context.WithCancel(t.Context())
	cancel()
	call := &mockScraper{name: "dmm", enabled: true, result: &models.ScraperResult{Source: "dmm", ID: "MOVIE-001"}}
	assert.Equal(t, "scrape canceled", s.queryWithBreaker(dead, "MOVIE-001", "", call).failure.Message)
	assert.NotNil(t, s.queryWithBreaker(t.Context(), "MOVIE-001", "", call).result)
	assert.False(t, s.breaker.isTripped("dmm"))

	failing := &cidCtxResolverScraper{
		mockScraper: &mockScraper{name: "dmm", enabled: true},
		resolveFn: func(context.Context, string) (string, error) {
			return "", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("refused")}
		},
	}
	s2 := &Scraper{registry: newRegistry(failing), breaker: newScraperCircuitBreaker(1)}
	assert.Equal(t, "MOVIE-001", s2.resolveContentID(t.Context(), "MOVIE-001", []string{"dmm"}))
	assert.NotNil(t, s2.breaker.skipFailure("dmm"))

	ms := &mockScraper{name: "dmm", enabled: true, err: netTimeoutError{}}
	dmm := &cidCtxResolverScraper{mockScraper: ms, resolveFn: func(context.Context, string) (string, error) { return "abc00123", nil }}
	engine := newBudgetEngine(t, nil, dmm)
	for range 5 {
		res, err := engine.Scrape(callerContext(t), ScrapeCmd{MovieID: "ABC-123", ForceRefresh: true})
		require.NoError(t, err)
		require.Equal(t, StatusFailed, res.Status)
	}
	require.EqualValues(t, circuitBreakerThreshold, ms.callCount.Load())
	res, err := engine.Scrape(callerContext(t), ScrapeCmd{MovieID: "ABC-123", ForceRefresh: true})
	require.NoError(t, err)
	assert.Contains(t, res.Message, "circuit breaker tripped")
}
