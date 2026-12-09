package scrape

import (
	"context"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/require"
)

// resolvingScraper resolves content IDs without the network (as DMM does from
// its content-ID cache) while its Search fails like a dead host.
type resolvingScraper struct{ mockScraper }

func (r *resolvingScraper) ResolveContentIDCtx(_ context.Context, _ string) (string, error) {
	return "abc00123", nil
}

func scrapeOnce(t *testing.T, engine *Scraper) *ScrapeResult {
	t.Helper()
	result, err := engine.Scrape(callerContext(t), ScrapeCmd{MovieID: "ABC-123", ForceRefresh: true})
	require.NoError(t, err)
	return result
}

func TestScrapeRecoversTrippedScraperWithoutResolverAfterCooldown(t *testing.T) {
	r18dev := &mockScraper{name: "r18dev", enabled: true, err: netTimeoutError{}}
	engine := newBudgetEngine(t, nil, r18dev)
	engine.breaker.cooldown = 10 * time.Millisecond

	for range circuitBreakerThreshold {
		require.Equal(t, StatusFailed, scrapeOnce(t, engine).Status)
	}
	require.Contains(t, scrapeOnce(t, engine).Message, "circuit breaker tripped")

	r18dev.err = nil
	r18dev.result = &models.ScraperResult{Source: "r18dev", ID: "ABC-123", Title: "Recovered"}
	time.Sleep(20 * time.Millisecond)

	result := scrapeOnce(t, engine)
	require.Equal(t, StatusCompleted, result.Status, "message: %s", result.Message)
	require.Equal(t, "Recovered", result.Movie.Title)
	require.Equal(t, circuitBreakerThreshold+1, r18dev.callCount)
}

func TestScrapeTripsDeadScraperWhoseContentIDResolvesOffline(t *testing.T) {
	dmm := &resolvingScraper{mockScraper{name: "dmm", enabled: true, err: netTimeoutError{}}}
	engine := newBudgetEngine(t, nil, dmm)

	for range 5 {
		require.Equal(t, StatusFailed, scrapeOnce(t, engine).Status)
	}
	require.Equal(t, circuitBreakerThreshold, dmm.callCount, "a dead host must be skipped once the breaker trips")
	require.Contains(t, scrapeOnce(t, engine).Message, "circuit breaker tripped")
}
