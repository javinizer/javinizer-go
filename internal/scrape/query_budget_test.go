package scrape

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/aggregator"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/translation"
	"github.com/stretchr/testify/require"
)

type hangingScraper struct{ mockScraper }

func (h *hangingScraper) Search(ctx context.Context, _ string) (*models.ScraperResult, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (h *hangingScraper) Config() *models.ScraperSettings {
	return &models.ScraperSettings{Enabled: true}
}

type ctxRecordingTranslator struct{ ctxErr error }

func (r *ctxRecordingTranslator) Translate(ctx context.Context, _ *models.Movie) (string, string, bool, *translation.TranslationOutput) {
	r.ctxErr = ctx.Err()
	return "", "", true, nil
}

func newBudgetEngine(t *testing.T, translator Translator, scrapers ...models.Scraper) *Scraper {
	t.Helper()
	registry := scraperutil.NewScraperRegistry()
	names := make([]string, 0, len(scrapers))
	for _, sc := range scrapers {
		registry.RegisterInstance(sc)
		names = append(names, sc.Name())
	}
	agg := aggregator.New(&aggregator.Config{Metadata: &aggregator.MetadataConfig{}, ScrapersPriority: names}, nil, nil, nil)
	cfg := &Config{ScrapersPriority: names, QueryTimeout: 100 * time.Millisecond, TranslationEnabled: translator != nil}
	return New(registry, agg, nil, nil, cfg, translator)
}

func callerContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestScrapeKeepsFastResultWhenSlowerScraperExceedsQueryBudget(t *testing.T) {
	fast := &mockScraper{name: "libredmm", enabled: true, result: &models.ScraperResult{Source: "libredmm", ID: "ABC-123", Title: "Fast title"}}
	slow := &hangingScraper{mockScraper{name: "r18dev", enabled: true}}
	translator := &ctxRecordingTranslator{}
	engine := newBudgetEngine(t, translator, slow, fast)

	result, err := engine.Scrape(callerContext(t), ScrapeCmd{MovieID: "ABC-123", ForceRefresh: true})

	require.NoError(t, err)
	require.Equal(t, StatusCompleted, result.Status, "message: %s", result.Message)
	require.Equal(t, "Fast title", result.Movie.Title)
	require.Len(t, result.ScraperResults, 1)
	require.Equal(t, "libredmm", result.ScraperResults[0].Source)
	require.NoError(t, translator.ctxErr, "post-processing must run on the caller's context, not the expired query budget")
}

func TestScrapeFailsAsTimedOutWhenEveryScraperExceedsQueryBudget(t *testing.T) {
	engine := newBudgetEngine(t, nil,
		&hangingScraper{mockScraper{name: "r18dev", enabled: true}},
		&hangingScraper{mockScraper{name: "libredmm", enabled: true}},
	)

	result, err := engine.Scrape(callerContext(t), ScrapeCmd{MovieID: "ABC-123", ForceRefresh: true})

	require.NoError(t, err)
	require.Equal(t, StatusFailed, result.Status)
	require.Equal(t, models.ScraperErrorKindUnavailable, result.FailureKind)
	require.Equal(t, []string{"r18dev", "libredmm"}, result.FailureScrapers)
	require.Equal(t, "No results from any scraper: r18dev: scrape timed out; libredmm: scrape timed out", result.Message)
}

type hangingFallbackScraper struct{ hangingScraper }

func (h *hangingFallbackScraper) Config() *models.ScraperSettings {
	return &models.ScraperSettings{Enabled: true, FallbackOnly: true}
}

func (h *hangingFallbackScraper) ResolveContentIDCtx(ctx context.Context, _ string) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

func TestScrapeNamesFallbackScrapersWhenContentIDResolutionExhaustsQueryBudget(t *testing.T) {
	for _, names := range [][]string{{"javstash"}, {"javstash", "javbus"}} {
		t.Run(strings.Join(names, "+"), func(t *testing.T) {
			scrapers := make([]models.Scraper, 0, len(names))
			for _, name := range names {
				scrapers = append(scrapers, &hangingFallbackScraper{hangingScraper{mockScraper{name: name, enabled: true}}})
			}
			engine := newBudgetEngine(t, nil, scrapers...)

			result, err := engine.Scrape(callerContext(t), ScrapeCmd{MovieID: "ABC-123", ForceRefresh: true})

			require.NoError(t, err)
			require.Equal(t, StatusFailed, result.Status)
			require.Equal(t, models.ScraperErrorKindUnavailable, result.FailureKind)
			require.Equal(t, names, result.FailureScrapers)
		})
	}
}
