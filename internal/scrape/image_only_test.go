package scrape

import (
	"context"
	"errors"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// imageOnlyMockScraper is a mockScraper that declares itself artwork-only.
type imageOnlyMockScraper struct {
	mockScraper
	imageOnly bool
}

func (m *imageOnlyMockScraper) ImageOnly() bool { return m.imageOnly }

func (f *testFixture) withImageOnlyScraper(name string, result *models.ScraperResult, err error) *testFixture {
	if result != nil && result.Source == "" {
		result.Source = name
	}
	f.registry.RegisterInstance(&imageOnlyMockScraper{mockScraper: mockScraper{name: name, enabled: true, result: result, err: err}, imageOnly: true})
	f.cfg.Scrapers.Priority = append(f.cfg.Scrapers.Priority, name)
	return f
}

func TestScrape_OnlyImageSourceSucceeds(t *testing.T) {
	tests := []struct {
		name     string
		metadata error // nil: no metadata scraper configured
		wantKind models.ScraperErrorKind
		wantMsg  string
	}{
		{name: "metadata scraper failed", metadata: models.NewScraperNotFoundError("meta", "movie not found"), wantKind: models.ScraperErrorKindNotFound, wantMsg: "meta"},
		{name: "metadata scraper blocked", metadata: models.NewScraperStatusError("meta", 403, "blocked"), wantKind: models.ScraperErrorKindBlocked, wantMsg: "meta"},
		{name: "no metadata scraper", wantKind: models.ScraperErrorKindNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			if tt.metadata != nil {
				f = f.withScraper("meta", nil, tt.metadata)
			}
			s := f.withImageOnlyScraper("art", &models.ScraperResult{ID: "STAR-835", CoverURL: "https://img.test/cover.jpg"}, nil).build()

			result, err := s.Scrape(context.Background(), ScrapeCmd{MovieID: "STAR-835", ForceRefresh: true})

			require.NoError(t, err)
			require.NotNil(t, result)
			assert.Equal(t, StatusFailed, result.Status)
			assert.Equal(t, tt.wantKind, result.FailureKind)
			assert.Contains(t, result.Message, "image-only sources returned artwork only")
			assert.Contains(t, result.Message, tt.wantMsg)
			assert.Nil(t, result.Movie)
		})
	}
}

func TestScrape_ImageSourceComplementsMetadata(t *testing.T) {
	s := newFixture(t).
		withScraper("meta", &models.ScraperResult{ID: "STAR-835", Title: "Real title"}, nil).
		withImageOnlyScraper("art", &models.ScraperResult{ID: "STAR-835", CoverURL: "https://img.test/cover.jpg"}, nil).
		build()

	result, err := s.Scrape(context.Background(), ScrapeCmd{MovieID: "STAR-835", ForceRefresh: true})

	require.NoError(t, err)
	require.NotNil(t, result.Movie)
	assert.NotEqual(t, StatusFailed, result.Status)
	assert.Equal(t, "Real title", result.Movie.Title)
}

func TestOnlyImageResults(t *testing.T) {
	art := &imageOnlyMockScraper{mockScraper: mockScraper{name: "art"}, imageOnly: true}
	declined := &imageOnlyMockScraper{mockScraper: mockScraper{name: "declined"}, imageOnly: false}
	meta := &mockScraper{name: "meta"}
	scrapers := []models.Scraper{art, declined, meta}

	assert.True(t, onlyImageResults([]*models.ScraperResult{{Source: "art"}}, scrapers))
	assert.False(t, onlyImageResults([]*models.ScraperResult{{Source: "art"}, {Source: "meta"}}, scrapers))
	assert.False(t, onlyImageResults([]*models.ScraperResult{{Source: "declined"}}, scrapers), "ImageOnly()==false is a metadata scraper")
	assert.False(t, onlyImageResults([]*models.ScraperResult{{Source: "meta"}}, []models.Scraper{meta}), "no image-only scrapers")
}

func TestBuildImageOnlyError(t *testing.T) {
	assert.Equal(t, "No metadata from any scraper (image-only sources returned artwork only)", buildImageOnlyError(nil))
	msg := buildImageOnlyError([]models.ScraperError{{Scraper: "meta", Cause: errors.New("timeout")}})
	assert.Equal(t, "No metadata from any scraper (image-only sources returned artwork only): meta: timeout", msg)
}
