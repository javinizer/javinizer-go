package worker

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

type capturingRescrapeWorkflow struct {
	stubRescrapeWorkflow
	lastCmd scrape.ScrapeCmd
}

func (c *capturingRescrapeWorkflow) Scrape(ctx context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	c.lastCmd = cmd
	return c.stubRescrapeWorkflow.Scrape(ctx, cmd)
}

func TestResolveManualInputAndScrapers(t *testing.T) {
	movieID, rawInput, isURL := resolveManualInput("  https://example.com/movie?token=secret  ")
	assert.True(t, isURL)
	assert.Equal(t, "https://example.com/movie?token=secret", rawInput)
	assert.NotContains(t, movieID, "secret")
	assert.Nil(t, resolveScraperSelection([]string{"dmm"}, []string{"javdb"}, true))

	movieID, rawInput, isURL = resolveManualInput("  IPX-123  ")
	assert.False(t, isURL)
	assert.Equal(t, "IPX-123", movieID)
	assert.Equal(t, "IPX-123", rawInput)
	assert.Equal(t, []string{"dmm"}, resolveScraperSelection([]string{"dmm"}, []string{"javdb"}, false))
	assert.Equal(t, []string{"javdb"}, resolveScraperSelection(nil, []string{"javdb"}, false))
	assert.Nil(t, resolveScraperSelection(nil, nil, false))

	emptyID, emptyRaw, emptyURL := resolveManualInput("   ")
	assert.False(t, emptyURL)
	assert.Empty(t, emptyID)
	assert.Empty(t, emptyRaw)
}

func TestClassifyNoResultFailure(t *testing.T) {
	got := classifyNoResultFailure(nil, "fallback")
	assert.Equal(t, "fallback", got.Message)
	assert.Equal(t, models.ScraperErrorKindUnknown, got.Kind)
	assert.Nil(t, got.Scrapers)

	src := []string{"dmm", "r18dev"}
	got = classifyNoResultFailure(&scrape.ScrapeResult{
		Message:         "no match",
		FailureKind:     models.ScraperErrorKindNotFound,
		FailureScrapers: src,
	}, "fallback")
	src[0] = "mutated"
	assert.Equal(t, "no match", got.Message)
	assert.Equal(t, models.ScraperErrorKindNotFound, got.Kind)
	assert.Equal(t, []string{"dmm", "r18dev"}, got.Scrapers)
}

func TestRescrapeManualURLRedactsAndClearsScrapers(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-a", "IPX-123", "")
	wf := &capturingRescrapeWorkflow{stubRescrapeWorkflow: stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: &models.Movie{ID: "IPX-123"}, Status: scrape.StatusCompleted}}}
	inputs := rescrapePhaseInputs{WF: wf, ResultMap: store, JobID: models.NewJobID()}

	_, err := NewRescrapePhase().Rescrape(context.Background(), inputs, RescrapeCmd{
		MovieID:           "IPX-123",
		FilePath:          "/f/a.mp4",
		ManualSearchInput: "  https://example.com/item?token=secret  ",
		SelectedScrapers:  []string{"dmm"},
	})
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/item?token=secret", wf.lastCmd.RawInput)
	assert.NotContains(t, wf.lastCmd.MovieID, "secret")
	assert.Nil(t, wf.lastCmd.SelectedScrapers)
}
