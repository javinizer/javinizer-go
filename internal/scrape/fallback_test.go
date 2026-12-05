package scrape

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
)

type fallbackTestScraper struct {
	mockScraper
	fallbackOnly bool
	calls        atomic.Int32
}

func (f *fallbackTestScraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	f.calls.Add(1)
	return f.result, f.err
}

func (f *fallbackTestScraper) Config() *models.ScraperSettings {
	return &models.ScraperSettings{Enabled: true, FallbackOnly: f.fallbackOnly}
}

func hit(name string) *fallbackTestScraper {
	return &fallbackTestScraper{mockScraper: mockScraper{name: name, enabled: true, result: &models.ScraperResult{Source: name, ID: "TEST-001"}}}
}

func miss(name string) *fallbackTestScraper {
	return &fallbackTestScraper{mockScraper: mockScraper{name: name, enabled: true, err: models.NewScraperNotFoundError(name, "not found")}}
}

// imageOnlyTestScraper returns artwork only, like xcity.
type imageOnlyTestScraper struct{ *fallbackTestScraper }

func (imageOnlyTestScraper) ImageOnly() bool { return true }

func asFallback(f *fallbackTestScraper) *fallbackTestScraper {
	f.fallbackOnly = true
	return f
}

func TestQueryWithFallback(t *testing.T) {
	tests := []struct {
		name           string
		scrapers       []*fallbackTestScraper
		wantSources    []string
		wantFailures   int
		wantFallbackOn bool // whether the fallback scraper was queried
	}{
		{name: "primary hit skips the fallback", scrapers: []*fallbackTestScraper{hit("a"), asFallback(hit("fb"))}, wantSources: []string{"a"}},
		{name: "primary miss queries the fallback", scrapers: []*fallbackTestScraper{miss("a"), asFallback(hit("fb"))}, wantSources: []string{"fb"}, wantFailures: 1, wantFallbackOn: true},
		{name: "both miss reports both failures", scrapers: []*fallbackTestScraper{miss("a"), asFallback(miss("fb"))}, wantFailures: 2, wantFallbackOn: true},
		{name: "only fallback scrapers are queried directly", scrapers: []*fallbackTestScraper{asFallback(hit("fb"))}, wantSources: []string{"fb"}, wantFallbackOn: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scrapers := make([]models.Scraper, len(tt.scrapers))
			for i, sc := range tt.scrapers {
				scrapers[i] = sc
			}

			results, failures := (&Scraper{}).queryWithFallback(context.Background(), "TEST-001", "test-001", "", scrapers, time.Now())

			var sources []string
			for _, r := range results {
				sources = append(sources, r.Source)
			}
			assert.Equal(t, tt.wantSources, sources)
			assert.Len(t, failures, tt.wantFailures)
			fb := tt.scrapers[len(tt.scrapers)-1]
			assert.Equal(t, tt.wantFallbackOn, fb.calls.Load() > 0)
		})
	}
}

func TestQueryWithFallback_CancelledSkipsFallback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fb := asFallback(hit("fb"))

	results, _ := (&Scraper{}).queryWithFallback(ctx, "TEST-001", "test-001", "", []models.Scraper{miss("a"), fb}, time.Now())

	assert.Empty(t, results)
	assert.Zero(t, fb.calls.Load())
}

func TestQueryWithFallback_NilConfigIsPrimary(t *testing.T) {
	// mockScraper reports a nil Config when it has no result.
	primary := &mockScraper{name: "nil-config", enabled: true, err: errors.New("boom")}
	fb := asFallback(hit("fb"))

	results, failures := (&Scraper{}).queryWithFallback(context.Background(), "TEST-001", "test-001", "", []models.Scraper{primary, fb}, time.Now())

	assert.Len(t, results, 1)
	assert.Len(t, failures, 1)
	assert.Equal(t, 1, primary.callCount)
}

func TestQueryWithFallback_ImageOnlyResultsAreNotMetadata(t *testing.T) {
	art := imageOnlyTestScraper{hit("xcity")}
	fb := asFallback(hit("fb"))

	results, failures := (&Scraper{}).queryWithFallback(context.Background(), "TEST-001", "test-001", "", []models.Scraper{art, miss("a"), fb}, time.Now())

	var sources []string
	for _, r := range results {
		sources = append(sources, r.Source)
	}
	assert.Equal(t, []string{"xcity", "fb"}, sources, "artwork is kept and the fallback supplies the metadata")
	assert.Len(t, failures, 1)
	assert.EqualValues(t, 1, fb.calls.Load())
}

type fallbackResolver struct {
	cidResolverScraper
	fallbackOnly bool
	disabled     bool
	calls        atomic.Int32
}

func (f *fallbackResolver) IsEnabled() bool { return !f.disabled }

func (f *fallbackResolver) Config() *models.ScraperSettings {
	return &models.ScraperSettings{Enabled: true, FallbackOnly: f.fallbackOnly}
}

func (f *fallbackResolver) ResolveContentID(id string) (string, error) {
	f.calls.Add(1)
	return f.cidResolverScraper.ResolveContentID(id)
}

func TestResolveContentID_SkipsFallbackResolvers(t *testing.T) {
	fb := &fallbackResolver{cidResolverScraper: cidResolverScraper{name: "fb", resolvedID: "from-fallback"}, fallbackOnly: true}
	primary := &fallbackResolver{cidResolverScraper: cidResolverScraper{name: "primary", resolvedID: "from-primary"}}
	registry := scraperutil.NewScraperRegistry()
	registry.RegisterInstance(fb)
	registry.RegisterInstance(primary)
	s := &Scraper{registry: registry}

	assert.Equal(t, "from-primary", s.resolveContentID(context.Background(), "ABC-123", []string{"fb", "primary"}))
	assert.Zero(t, fb.calls.Load(), "a fallback scraper does not resolve IDs up front")

	assert.Equal(t, "ABC-123", s.resolveContentID(context.Background(), "ABC-123", []string{"fb", "missing"}), "an unregistered name keeps its place and resolves nothing")
	assert.Equal(t, "from-fallback", s.resolveContentID(context.Background(), "ABC-123", []string{"fb"}), "with only fallback scrapers the first one resolves")
}

func TestResolveContentID_SkipsDisabledResolvers(t *testing.T) {
	off := &fallbackResolver{cidResolverScraper: cidResolverScraper{name: "off", resolvedID: "from-disabled"}, disabled: true}
	fb := &fallbackResolver{cidResolverScraper: cidResolverScraper{name: "fb", resolvedID: "from-fallback"}, fallbackOnly: true}
	primary := &fallbackResolver{cidResolverScraper: cidResolverScraper{name: "primary", resolvedID: "from-primary"}}
	registry := scraperutil.NewScraperRegistry()
	registry.RegisterInstance(off)
	registry.RegisterInstance(fb)
	registry.RegisterInstance(primary)
	s := &Scraper{registry: registry}

	assert.Equal(t, "from-primary", s.resolveContentID(context.Background(), "ABC-123", []string{"off", "fb", "primary"}))
	assert.Equal(t, "from-fallback", s.resolveContentID(context.Background(), "ABC-123", []string{"off", "fb"}), "the enabled fallback resolves before a disabled scraper")
	assert.Zero(t, off.calls.Load())
	assert.Equal(t, "from-disabled", s.resolveContentID(context.Background(), "ABC-123", []string{"off"}), "a lone disabled scraper keeps the old behavior")
}
