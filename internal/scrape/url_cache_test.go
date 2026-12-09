package scrape

import (
	"context"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A user who pastes a source URL wants that page's metadata, typically to
// replace a bad earlier scrape. The DB row keyed by the URL's extracted ID must
// not be served in its place.
func TestScrape_URLInputFetchesURLInsteadOfCachedRow(t *testing.T) {
	const pageURL = "https://example.com/video/extracted"
	f := newFixture(t)
	f.registry.RegisterInstance(&urlHandlerScraper{
		name:      "urlsource",
		enabled:   true,
		canHandle: true,
		result:    &models.ScraperResult{Source: "urlsource", ID: "extracted", Title: "FRESH FROM URL"},
	})
	f.cfg.Scrapers.Priority = []string{"urlsource"}
	f.withCachedMovie("extracted", "STALE CACHED TITLE")
	s := f.build()

	for _, cmd := range []ScrapeCmd{
		{MovieID: pageURL, RawInput: pageURL}, // batch manual input and API
		{MovieID: pageURL},                    // CLI `scrape <url>`
	} {
		result, err := s.Scrape(context.Background(), cmd)
		require.NoError(t, err)
		require.NotNil(t, result.Movie)
		assert.False(t, result.Cached)
		assert.Equal(t, "FRESH FROM URL", result.Movie.Title)
	}
}
