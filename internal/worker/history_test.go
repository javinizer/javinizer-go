package worker

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
)

type g1HistoryRecorder struct {
	database.HistoryRepositoryInterface
	rows []models.History
}

func (r *g1HistoryRecorder) Create(_ context.Context, h *models.History) error {
	r.rows = append(r.rows, *h)
	return nil
}

func TestHistoryAuditMatrix(t *testing.T) {
	for _, tc := range []struct {
		outcome  scrapeFileOutcome
		recorded map[string]bool
		wantRows int
		wantSt   models.HistoryStatus
	}{
		{scrapeFileOutcome{FilePath: "/in/a.mp4", MovieID: "A-1", Success: true, Result: &scrape.ScrapeResult{Movie: &models.Movie{ID: "A-1"}, Status: scrape.StatusCompleted}}, nil, 1, models.HistoryStatusSuccess},
		{scrapeFileOutcome{FilePath: "/in/b.mp4", MovieID: "B-1", Success: true, Result: &scrape.ScrapeResult{Movie: &models.Movie{ID: "B-1"}, Status: scrape.StatusCompleted}}, map[string]bool{"/in/b.mp4": true}, 0, ""},
		{scrapeFileOutcome{FilePath: "/in/c.mp4", MovieID: "C-1", Failed: true, ErrorMsg: "no results"}, nil, 1, models.HistoryStatusFailed},
		{scrapeFileOutcome{FilePath: "/in/d.mp4", MovieID: "D-1", Panic: true, PanicMsg: "boom"}, nil, 1, models.HistoryStatusFailed},
		{scrapeFileOutcome{FilePath: "/in/e.mp4", MovieID: "E-1", Failed: true, Cancelled: true, ErrorMsg: "c"}, nil, 0, ""},
		{scrapeFileOutcome{FilePath: "/in/f.mp4", MovieID: "F-1", Success: true, Cancelled: true}, nil, 0, ""},
		{scrapeFileOutcome{FilePath: "/in/g.mp4", MovieID: "G-1", Success: true, Result: &scrape.ScrapeResult{}}, nil, 0, ""},
		{scrapeFileOutcome{FilePath: "/in/h.mp4", MovieID: "H-1", Panic: true, Failed: true, PanicMsg: "panic", ErrorMsg: "err"}, nil, 1, models.HistoryStatusFailed},
		{scrapeFileOutcome{FilePath: "/in/i.mp4", MovieID: "I-1", Failed: true}, nil, 0, ""},
	} {
		repos := newHistoryTestDB(t).Repositories()
		trackScrapeResults(scrapePhaseInputs{JobID: "mj", HistoryRepo: repos.HistoryRepo}, []scrapeFileOutcome{tc.outcome}, tc.recorded)
		recs, err := repos.HistoryRepo.FindByBatchJobID(context.Background(), "mj")
		require.NoError(t, err)
		assert.Len(t, recs, tc.wantRows)
		if tc.wantRows == 1 {
			assert.True(t, recs[0].Status == tc.wantSt && recs[0].Operation == models.HistoryOpScrape && recs[0].OriginalPath == tc.outcome.FilePath)
		}
	}

	for _, tc := range []struct {
		err      error
		wantRows int
		wantSt   models.HistoryStatus
	}{{nil, 1, models.HistoryStatusSuccess}, {errors.New("fail"), 1, models.HistoryStatusFailed}, {context.Canceled, 0, ""}} {
		repos := newHistoryTestDB(t).Repositories()
		in := rescrapePhaseInputs{JobID: "rj", HistoryRepo: repos.HistoryRepo}
		if tc.err == nil {
			auditRescrapeSuccess(in, "R-1", "/in/r.mp4")
		} else {
			auditRescrapeFailure(in, "R-1", "/in/r.mp4", tc.err)
		}
		recs, err := repos.HistoryRepo.FindByBatchJobID(context.Background(), "rj")
		require.NoError(t, err)
		assert.Len(t, recs, tc.wantRows)
		if tc.wantRows == 1 {
			assert.Equal(t, tc.wantSt, recs[0].Status)
		}
	}

	failRepo := &failingHistoryRepo{err: errors.New("db down")}
	assert.NotPanics(t, func() {
		recordHistory(context.Background(), nil, models.History{MovieID: "N-1"})
		recordHistory(context.Background(), failRepo, models.History{MovieID: "E-1", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess})
	})
	assert.Equal(t, 1, failRepo.callCount)
	assert.NotPanics(t, func() { auditRescrapeFailure(rescrapePhaseInputs{}, "T-1", "f.mp4", errors.New("fail")) })
	rec := &g1HistoryRecorder{}
	auditRescrapeFailure(rescrapePhaseInputs{HistoryRepo: rec}, "T-1", "f.mp4", errors.New("fail"))
	require.True(t, len(rec.rows) == 1 && rec.rows[0].Status == models.HistoryStatusFailed)

	repos := newHistoryTestDB(t).Repositories()
	outcomes := make([]scrapeFileOutcome, 10)
	for i := range outcomes {
		outcomes[i] = scrapeFileOutcome{FilePath: fmt.Sprintf("/in/f-%d.mp4", i), MovieID: fmt.Sprintf("M-%03d", i), Failed: true, ErrorMsg: "err"}
	}
	trackScrapeResults(scrapePhaseInputs{JobID: "race", HistoryRepo: repos.HistoryRepo}, outcomes, nil)
	recs, err := repos.HistoryRepo.FindByBatchJobID(context.Background(), "race")
	require.NoError(t, err)
	assert.Len(t, recs, 10)
}
