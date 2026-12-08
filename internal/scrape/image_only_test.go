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
	imageOnly    bool
	resolveCalls int
}

func (m *imageOnlyMockScraper) ImageOnly() bool { return m.imageOnly }

func (m *imageOnlyMockScraper) ResolveContentIDCtx(_ context.Context, id string) (string, error) {
	m.resolveCalls++
	return id, nil
}

func (f *testFixture) withImageOnlyScraper(name string, result *models.ScraperResult, err error) *testFixture {
	f.addImageOnlyScraper(name, result, err)
	return f
}

func (f *testFixture) addImageOnlyScraper(name string, result *models.ScraperResult, err error) *imageOnlyMockScraper {
	if result != nil && result.Source == "" {
		result.Source = name
	}
	sc := &imageOnlyMockScraper{mockScraper: mockScraper{name: name, enabled: true, result: result, err: err}, imageOnly: true}
	f.registry.RegisterInstance(sc)
	f.cfg.Scrapers.Priority = append(f.cfg.Scrapers.Priority, name)
	return sc
}

func TestScrape_OnlyImageSourceSucceeds(t *testing.T) {
	tests := []struct {
		name     string
		metadata error
		wantKind models.ScraperErrorKind
	}{
		{name: "metadata scraper failed", metadata: models.NewScraperNotFoundError("meta", "movie not found"), wantKind: models.ScraperErrorKindNotFound},
		{name: "metadata scraper blocked", metadata: models.NewScraperStatusError("meta", 403, "blocked"), wantKind: models.ScraperErrorKindBlocked},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newFixture(t).
				withScraper("meta", nil, tt.metadata).
				withImageOnlyScraper("art", &models.ScraperResult{ID: "STAR-835", CoverURL: "https://img.test/cover.jpg"}, nil).
				build()

			result, err := s.Scrape(context.Background(), ScrapeCmd{MovieID: "STAR-835", ForceRefresh: true})

			require.NoError(t, err)
			require.NotNil(t, result)
			assert.Equal(t, StatusFailed, result.Status)
			assert.Equal(t, tt.wantKind, result.FailureKind)
			assert.Equal(t, []string{"meta"}, result.FailureScrapers)
			assert.Contains(t, result.Message, "image-only sources returned artwork only")
			assert.Contains(t, result.Message, "meta")
			assert.Nil(t, result.Movie)
		})
	}
}

func TestScrape_OnlyImageScrapersSelected(t *testing.T) {
	f := newFixture(t)
	art := f.addImageOnlyScraper("xcity", &models.ScraperResult{ID: "STAR-835", CoverURL: "https://img.test/cover.jpg"}, nil)
	missing := f.addImageOnlyScraper("avchannel", nil, models.NewScraperNotFoundError("avchannel", "not found"))
	s := f.withPriority([]string{"xcity", "avchannel"}).build()

	result, err := s.Scrape(context.Background(), ScrapeCmd{MovieID: "STAR-835", ForceRefresh: true})

	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, StatusFailed, result.Status)
	assert.Equal(t, models.ScraperErrorKindNoMetadataSource, result.FailureKind)
	assert.Equal(t, []string{"xcity", "avchannel"}, result.FailureScrapers)
	assert.Equal(t, "No metadata scraper selected (artwork-only scrapers: xcity, avchannel)", result.Message)
	assert.Nil(t, result.Movie)
	for _, sc := range []*imageOnlyMockScraper{art, missing} {
		assert.Zero(t, sc.callCount, "%s searched", sc.name)
		assert.Zero(t, sc.resolveCalls, "%s resolved a content ID", sc.name)
	}
}

func TestScrape_ImageOnlyOutcomeNamesMetadataScrapers(t *testing.T) {
	tests := []struct {
		name         string
		metadataErr  error
		wantMessage  string
		wantScrapers []string
	}{
		{
			name:         "metadata scraper not found",
			metadataErr:  models.NewScraperNotFoundError("meta", "movie not found"),
			wantMessage:  "No metadata from any scraper (image-only sources returned artwork only): meta: movie not found",
			wantScrapers: []string{"meta"},
		},
		{
			name:         "metadata scraper returned nothing",
			wantMessage:  "No metadata from any scraper (image-only sources returned artwork only)",
			wantScrapers: []string{"meta"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newFixture(t).
				withScraper("meta", nil, tt.metadataErr).
				withImageOnlyScraper("avchannel", nil, models.NewScraperNotFoundError("avchannel", "not found")).
				withImageOnlyScraper("xcity", &models.ScraperResult{ID: "STAR-835", CoverURL: "https://img.test/cover.jpg"}, nil).
				withPriority([]string{"meta", "avchannel", "xcity"}).
				build()

			result, err := s.Scrape(context.Background(), ScrapeCmd{MovieID: "STAR-835", ForceRefresh: true})

			require.NoError(t, err)
			require.NotNil(t, result)
			assert.Equal(t, StatusFailed, result.Status)
			assert.Equal(t, models.ScraperErrorKindNotFound, result.FailureKind)
			assert.Equal(t, tt.wantScrapers, result.FailureScrapers)
			assert.Equal(t, tt.wantMessage, result.Message)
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

func TestScrape_NoScraperAvailableIsNotNoMetadataSource(t *testing.T) {
	s := newFixture(t).withPriority([]string{"unregistered"}).build()

	result, err := s.Scrape(context.Background(), ScrapeCmd{MovieID: "STAR-835", ForceRefresh: true})

	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, StatusFailed, result.Status)
	assert.Equal(t, models.ScraperErrorKindUnknown, result.FailureKind)
	assert.Equal(t, "No results from any scraper", result.Message)
}
