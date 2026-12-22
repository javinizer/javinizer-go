package worker

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
)

func TestAuditMatrix_Scrape(t *testing.T) {
	type testCase struct {
		name       string
		outcome    scrapeFileOutcome
		recorded   map[string]bool
		wantRows   int
		wantStatus models.HistoryStatus
		wantOp     models.HistoryOperation
	}

	cases := []testCase{
		{
			name:     "success not persisted (pre-cancel): one success row",
			outcome:  scrapeFileOutcome{FilePath: "/in/a.mp4", MovieID: "A-001", Success: true, Result: &scrape.ScrapeResult{Movie: &models.Movie{ID: "A-001"}, Status: scrape.StatusCompleted}},
			recorded: nil,
			wantRows: 1, wantStatus: models.HistoryStatusSuccess, wantOp: models.HistoryOpScrape,
		},
		{
			name:     "success already persisted: no row from track",
			outcome:  scrapeFileOutcome{FilePath: "/in/b.mp4", MovieID: "B-001", Success: true, Result: &scrape.ScrapeResult{Movie: &models.Movie{ID: "B-001"}, Status: scrape.StatusCompleted}},
			recorded: map[string]bool{"/in/b.mp4": true},
			wantRows: 0,
		},
		{
			name:     "scraper failure: one failed row",
			outcome:  scrapeFileOutcome{FilePath: "/in/c.mp4", MovieID: "C-001", Failed: true, ErrorMsg: "no results"},
			recorded: nil,
			wantRows: 1, wantStatus: models.HistoryStatusFailed, wantOp: models.HistoryOpScrape,
		},
		{
			name:     "scraper panic: one failed row",
			outcome:  scrapeFileOutcome{FilePath: "/in/d.mp4", MovieID: "D-001", Panic: true, PanicMsg: "boom"},
			recorded: nil,
			wantRows: 1, wantStatus: models.HistoryStatusFailed, wantOp: models.HistoryOpScrape,
		},
		{
			name:     "cancellation: no row",
			outcome:  scrapeFileOutcome{FilePath: "/in/e.mp4", MovieID: "E-001", Failed: true, Cancelled: true, ErrorMsg: "canceled"},
			recorded: nil,
			wantRows: 0,
		},
		{
			name:     "success + cancellation: no row (cancelled)",
			outcome:  scrapeFileOutcome{FilePath: "/in/f.mp4", MovieID: "F-001", Success: true, Cancelled: true},
			recorded: nil,
			wantRows: 0,
		},
		{
			name:     "success no result movie: no row",
			outcome:  scrapeFileOutcome{FilePath: "/in/g.mp4", MovieID: "G-001", Success: true, Result: &scrape.ScrapeResult{Movie: nil}},
			recorded: nil,
			wantRows: 0,
		},
		{
			name:     "panic takes precedence over failed",
			outcome:  scrapeFileOutcome{FilePath: "/in/h.mp4", MovieID: "H-001", Panic: true, Failed: true, PanicMsg: "panic", ErrorMsg: "error"},
			recorded: nil,
			wantRows: 1, wantStatus: models.HistoryStatusFailed, wantOp: models.HistoryOpScrape,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newHistoryTestDB(t)
			repos := db.Repositories()
			inputs := scrapePhaseInputs{JobID: "matrix-job", HistoryRepo: repos.HistoryRepo}
			trackScrapeResults(inputs, []scrapeFileOutcome{tc.outcome}, tc.recorded)
			records, err := repos.HistoryRepo.FindByBatchJobID(context.Background(), "matrix-job")
			require.NoError(t, err)
			assert.Len(t, records, tc.wantRows)
			if tc.wantRows == 1 {
				assert.Equal(t, tc.wantStatus, records[0].Status)
				assert.Equal(t, tc.wantOp, records[0].Operation)
				assert.Equal(t, tc.outcome.FilePath, records[0].OriginalPath)
				if tc.outcome.Panic {
					assert.Equal(t, tc.outcome.PanicMsg, records[0].ErrorMessage)
				} else if tc.outcome.Failed {
					assert.Equal(t, tc.outcome.ErrorMsg, records[0].ErrorMessage)
				}
			}
		})
	}
}

func TestAuditMatrix_Rescrape(t *testing.T) {
	type testCase struct {
		name       string
		err        error
		wantRows   int
		wantStatus models.HistoryStatus
	}

	cases := []testCase{
		{
			name:     "success: one success row",
			err:      nil,
			wantRows: 1, wantStatus: models.HistoryStatusSuccess,
		},
		{
			name:     "scraper failure: one failed row",
			err:      errors.New("scraper error"),
			wantRows: 1, wantStatus: models.HistoryStatusFailed,
		},
		{
			name:     "cancellation: no row",
			err:      context.Canceled,
			wantRows: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newHistoryTestDB(t)
			repos := db.Repositories()
			inputs := rescrapePhaseInputs{JobID: "matrix-rescrape-job", HistoryRepo: repos.HistoryRepo}

			if tc.err == nil {
				auditRescrapeSuccess(inputs, "R-001", "/in/r.mp4")
			} else {
				auditRescrapeFailure(inputs, "R-001", "/in/r.mp4", tc.err)
			}

			records, err := repos.HistoryRepo.FindByBatchJobID(context.Background(), "matrix-rescrape-job")
			require.NoError(t, err)
			assert.Len(t, records, tc.wantRows)
			if tc.wantRows == 1 {
				assert.Equal(t, tc.wantStatus, records[0].Status)
				assert.Equal(t, models.HistoryOpScrape, records[0].Operation)
			}
		})
	}
}

func TestAuditMatrix_CreateError_LogAndContinue(t *testing.T) {
	repo := &failingHistoryRepo{err: errors.New("db down")}
	assert.NotPanics(t, func() {
		recordHistory(context.Background(), repo, models.History{
			MovieID:   "ERR-001",
			Operation: models.HistoryOpScrape,
			Status:    models.HistoryStatusSuccess,
		})
	})
	assert.Equal(t, 1, repo.callCount)
}

func TestAuditCoverage_ScrapeFailureEmptyErrMsg(t *testing.T) {
	db := newHistoryTestDB(t)
	repos := db.Repositories()
	inputs := scrapePhaseInputs{JobID: "cov-empty-job", HistoryRepo: repos.HistoryRepo}
	o := scrapeFileOutcome{FilePath: "/in/empty.mp4", MovieID: "EMPTY-001", Failed: true, ErrorMsg: ""}
	auditScrapeFailure(inputs, o)
	records, err := repos.HistoryRepo.FindByBatchJobID(context.Background(), "cov-empty-job")
	assert.NoError(t, err)
	assert.Empty(t, records, "empty errMsg with Failed but no Panic should not write a row")
}

type defensiveHistoryRecorder struct {
	database.HistoryRepositoryInterface
	rows []models.History
}

func (r *defensiveHistoryRecorder) Create(_ context.Context, h *models.History) error {
	r.rows = append(r.rows, *h)
	return nil
}

func TestAuditRescrapeFailureAllowsAbsentOptionalRepository(t *testing.T) {
	require.NotPanics(t, func() {
		auditRescrapeFailure(rescrapePhaseInputs{}, "TEST-001", "file.mp4", fmt.Errorf("scrape failed"))
	})
	// Contrast the optional-repository no-op with an available audit sink.
	repo := &defensiveHistoryRecorder{}
	auditRescrapeFailure(rescrapePhaseInputs{HistoryRepo: repo}, "TEST-001", "file.mp4", fmt.Errorf("scrape failed"))
	require.Len(t, repo.rows, 1)
	require.Equal(t, models.HistoryOpScrape, repo.rows[0].Operation)
	require.Equal(t, models.HistoryStatusFailed, repo.rows[0].Status)
}

func TestHistoryConcurrency_MultiFileScrapeRace(t *testing.T) {
	db := newHistoryTestDB(t)
	repos := db.Repositories()
	repo := repos.HistoryRepo

	const fileCount = 10
	outcomes := make([]scrapeFileOutcome, fileCount)
	for i := 0; i < fileCount; i++ {
		outcomes[i] = scrapeFileOutcome{
			FilePath: fmt.Sprintf("/input/file-%d.mp4", i),
			MovieID:  fmt.Sprintf("MOV-%03d", i),
			Failed:   true,
			ErrorMsg: "test error",
		}
	}
	trackScrapeResults(scrapePhaseInputs{JobID: "race-job", HistoryRepo: repo}, outcomes, nil)

	records, err := repo.FindByBatchJobID(context.Background(), "race-job")
	require.NoError(t, err)
	assert.Equal(t, fileCount, len(records), "all failed outcomes should produce rows")
}

var _ = time.Second
