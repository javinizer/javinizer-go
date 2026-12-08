package worker

import (
	"context"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/aggregator"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/stretchr/testify/require"
)

type budgetScraper struct {
	name   string
	result *models.ScraperResult
}

func (s *budgetScraper) Name() string { return s.name }
func (s *budgetScraper) Search(ctx context.Context, _ string) (*models.ScraperResult, error) {
	if s.result != nil {
		return s.result, nil
	}
	<-ctx.Done()
	return nil, ctx.Err()
}
func (s *budgetScraper) GetURL(context.Context, string) (string, error) { return "", nil }
func (s *budgetScraper) IsEnabled() bool                                { return true }
func (s *budgetScraper) Config() *models.ScraperSettings {
	return &models.ScraperSettings{Enabled: true}
}
func (s *budgetScraper) Close() error { return nil }

type engineWorkflow struct {
	workflow.WorkflowInterface
	engine *scrape.Scraper
}

func (w engineWorkflow) Scrape(ctx context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	result, err := w.engine.Scrape(ctx, cmd)
	return result, &workflow.OrchestrationMeta{}, err
}

func budgetInputs(scrapers ...models.Scraper) scrapePhaseInputs {
	registry := scraperutil.NewScraperRegistry()
	names := make([]string, 0, len(scrapers))
	for _, sc := range scrapers {
		registry.RegisterInstance(sc)
		names = append(names, sc.Name())
	}
	agg := aggregator.New(&aggregator.Config{Metadata: &aggregator.MetadataConfig{}, ScrapersPriority: names}, nil, nil, nil)
	engine := scrape.New(registry, agg, nil, nil, &scrape.Config{ScrapersPriority: names, QueryTimeout: 100 * time.Millisecond}, nil)
	inputs := makeInputs(nil)
	inputs.WF = engineWorkflow{engine: engine}
	inputs.Concurrency.WorkerTimeout = 5 * time.Second
	return inputs
}

func TestScrapePhaseKeepsFastScraperResultWhenSlowerScraperTimesOut(t *testing.T) {
	inputs := budgetInputs(
		&budgetScraper{name: "r18dev"},
		&budgetScraper{name: "libredmm", result: &models.ScraperResult{Source: "libredmm", ID: "TEST-001", Title: "Fast title"}},
	)

	NewScrapePhase().Run(t.Context(), inputs, []string{"movie.mp4"}, ScrapePhaseConfig{})

	row := inputs.Updater.(*stubUpdater).getResult("movie.mp4")
	require.NotNil(t, row)
	require.Equal(t, models.JobStatusCompleted, row.Status, "error: %s", row.Error)
	require.Equal(t, "Fast title", row.Movie.Title)
}

func TestScrapePhaseNamesEveryScraperWhenAllExceedQueryBudget(t *testing.T) {
	inputs := budgetInputs(&budgetScraper{name: "r18dev"}, &budgetScraper{name: "libredmm"})

	NewScrapePhase().Run(t.Context(), inputs, []string{"movie.mp4"}, ScrapePhaseConfig{})

	row := inputs.Updater.(*stubUpdater).getResult("movie.mp4")
	require.NotNil(t, row)
	require.Equal(t, models.JobStatusFailed, row.Status)
	require.Equal(t, string(models.ScraperErrorKindUnavailable), row.ErrorCode)
	require.Equal(t, []string{"r18dev", "libredmm"}, row.ErrorScrapers)
	require.Equal(t, "No results from any scraper: r18dev: scrape timed out; libredmm: scrape timed out", row.Error)
}
