package scrape

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type batch6URLHandlerScraper struct {
	name      string
	scrapeErr error
}

func (b *batch6URLHandlerScraper) Name() string    { return b.name }
func (b *batch6URLHandlerScraper) IsEnabled() bool { return true }
func (b *batch6URLHandlerScraper) Close() error    { return nil }
func (b *batch6URLHandlerScraper) Config() *models.ScraperSettings {
	return &models.ScraperSettings{Enabled: true}
}
func (b *batch6URLHandlerScraper) GetURL(context.Context, string) (string, error) { return "", nil }
func (b *batch6URLHandlerScraper) Search(context.Context, string) (*models.ScraperResult, error) {
	return nil, errors.New("search should not be called")
}
func (b *batch6URLHandlerScraper) CanHandleURL(string) bool                { return true }
func (b *batch6URLHandlerScraper) ExtractIDFromURL(string) (string, error) { return "IPX-123", nil }
func (b *batch6URLHandlerScraper) ScrapeURL(context.Context, string) (*models.ScraperResult, error) {
	return nil, b.scrapeErr
}

func TestBatch6_QuerySingle_ScrapeURLRoutesNonNotFoundThroughClassifyScraperError(t *testing.T) {
	transportErr := &url.Error{Op: "Get", URL: "https://example.com/v/abc", Err: errors.New("connection refused")}
	statusZero := models.NewScraperStatusError("OtherName", 0, "request failed: connection refused")
	statusZero.Cause = transportErr

	s := &batch6URLHandlerScraper{name: "javdb", scrapeErr: statusZero}
	outcome := querySingle(context.Background(), "IPX-123", "https://example.com/v/abc", s)
	require.NotNil(t, outcome.failure)
	assert.Equal(t, "javdb", outcome.failure.Scraper)
	assert.Equal(t, models.ScraperErrorKindUnavailable, outcome.failure.Kind)
	assert.True(t, outcome.failure.Retryable)
	assert.True(t, outcome.failure.Temporary)
	assert.Equal(t, "OtherName", statusZero.Scraper)
}

func TestBatch6_QuerySingle_MappedQueryDoesNotRetryNonNotFoundErrors(t *testing.T) {
	cases := []struct {
		name string
		err  error
		kind models.ScraperErrorKind
	}{
		{"rate limited 429", models.NewScraperStatusError("test", http.StatusTooManyRequests, "429"), models.ScraperErrorKindRateLimited},
		{"blocked 403", models.NewScraperStatusError("test", http.StatusForbidden, "403"), models.ScraperErrorKindBlocked},
		{"unavailable 503", models.NewScraperStatusError("test", http.StatusServiceUnavailable, "503"), models.ScraperErrorKindUnavailable},
		{"transport error", &url.Error{Op: "Get", URL: "https://example.com", Err: errors.New("dial error")}, models.ScraperErrorKindUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ms := &mockQueryResolverScraper{
				mockScraper:   &mockScraper{name: "test", err: tc.err},
				resolvedQuery: "MAPPED-001",
				matched:       true,
			}
			outcome := querySingle(context.Background(), "MOV-001", "", ms)
			require.NotNil(t, outcome.failure)
			assert.Equal(t, 1, ms.callCount)
			assert.Equal(t, tc.kind, outcome.failure.Kind)
		})
	}
}
