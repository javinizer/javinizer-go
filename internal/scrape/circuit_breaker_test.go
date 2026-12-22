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
	assert.Equal(t, []any{circuitBreakerThreshold, circuitBreakerThreshold, false, false}, []any{newScraperCircuitBreaker(0).threshold, newScraperCircuitBreaker(-1).threshold, isTransportError(nil), isTransportError(errors.New("logic"))})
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
	require.True(t, b.skipFailure("a") != nil && b.skipFailure("b") == nil)
	b.cooldown = 10 * time.Millisecond
	time.Sleep(20 * time.Millisecond)
	assert.Nil(t, b.skipFailure("a"))
	b.recordOutcome("a", unavail)
	require.NotNil(t, b.skipFailure("a"))
	time.Sleep(20 * time.Millisecond)
	assert.Nil(t, b.skipFailure("a"))
	b.recordOutcome("a", &models.ScraperError{Kind: models.ScraperErrorKindNotFound, Scraper: "a"})
	assert.Nil(t, b.skipFailure("a"))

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
}

func TestCircuitBreakerIntegration(t *testing.T) {
	blocking := &cidCtxResolverScraper{&mockScraper{name: "dmm", enabled: true}, func(context.Context, string) (string, error) { panic("must not call") }}
	s := &Scraper{registry: newRegistry(blocking), breaker: newScraperCircuitBreaker(1)}
	s.breaker.recordOutcome("dmm", &models.ScraperError{Kind: models.ScraperErrorKindUnavailable, Scraper: "dmm"})
	assert.Equal(t, "MOVIE-001", s.resolveContentID(t.Context(), "MOVIE-001", []string{"dmm"}))
	s.breaker.trippedAt["dmm"] = time.Now().Add(-2 * s.breaker.cooldown)
	assert.Equal(t, "MOVIE-001", s.resolveContentID(t.Context(), "MOVIE-001", []string{"dmm"}))

	dead, cancel := context.WithCancel(t.Context())
	cancel()
	call := &mockScraper{name: "dmm", enabled: true, result: &models.ScraperResult{Source: "dmm", ID: "MOVIE-001"}}
	assert.True(t, s.queryWithBreaker(dead, "MOVIE-001", "", call).failure.Message == "scrape canceled" && s.queryWithBreaker(t.Context(), "MOVIE-001", "", call).result != nil && !s.breaker.isTripped("dmm"))

	failing := &cidCtxResolverScraper{&mockScraper{name: "dmm", enabled: true}, func(context.Context, string) (string, error) {
		return "", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("refused")}
	}}
	s2 := &Scraper{registry: newRegistry(failing), breaker: newScraperCircuitBreaker(1)}
	assert.True(t, s2.resolveContentID(t.Context(), "MOVIE-001", []string{"dmm"}) == "MOVIE-001" && s2.breaker.skipFailure("dmm") != nil)

	ms := &mockScraper{name: "dmm", enabled: true, err: netTimeoutError{}}
	engine := newBudgetEngine(t, nil, &cidCtxResolverScraper{ms, func(context.Context, string) (string, error) { return "abc00123", nil }})
	for range 5 {
		res, err := engine.Scrape(callerContext(t), ScrapeCmd{MovieID: "ABC-123", ForceRefresh: true})
		require.True(t, err == nil && res.Status == StatusFailed)
	}
	require.EqualValues(t, circuitBreakerThreshold, ms.callCount.Load())
	res, err := engine.Scrape(callerContext(t), ScrapeCmd{MovieID: "ABC-123", ForceRefresh: true})
	require.True(t, err == nil)
	assert.Contains(t, res.Message, "circuit breaker tripped")
}
