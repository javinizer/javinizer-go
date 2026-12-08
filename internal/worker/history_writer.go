package worker

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

func recordHistory(ctx context.Context, repo database.HistoryRepositoryInterface, h models.History) {
	if repo == nil {
		return
	}
	h.ErrorMessage = scrape.RedactEmbeddedURLs(h.ErrorMessage)
	if err := repo.Create(ctx, &h); err != nil {
		logging.Warnf("[history] create failed for %s %s: %v", h.Operation, h.MovieID, err)
	}
}

func jobIDPtr(id models.JobID) *string {
	s := string(id)
	if s == "" {
		return nil
	}
	return &s
}

func organizeMetadata(mode string, result *workflow.ApplyResult) string {
	steps := "{}"
	if result != nil {
		if b, err := json.Marshal(result.Steps); err == nil {
			steps = string(b)
		}
	}
	m := map[string]any{
		"operation_mode": mode,
		"steps":          json.RawMessage(steps),
	}
	if result != nil && result.VideoOutcome != "" {
		m["video_outcome"] = result.VideoOutcome
	}
	if result != nil && result.RecoveryWarning != "" {
		m["recovery_warning"] = result.RecoveryWarning
	}
	if result != nil && result.OrganizeResult != nil && len(result.OrganizeResult.Warnings) > 0 {
		m["warnings"] = result.OrganizeResult.Warnings
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func historyAuditContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Second)
}

// auditScrapeFailure writes a failed scrape history row for a non-cancellation error or panic.
// It is called from trackScrapeResults for outcomes that were NOT handled by persistScrapeOutcome.
func auditScrapeFailure(inputs scrapePhaseInputs, o scrapeFileOutcome) {
	if inputs.HistoryRepo == nil || o.Cancelled {
		return
	}
	auditCtx, cancel := historyAuditContext()
	defer cancel()
	errMsg := o.ErrorMsg
	if o.Panic {
		errMsg = o.PanicMsg
	}
	if errMsg == "" {
		return
	}
	recordHistory(auditCtx, inputs.HistoryRepo, models.History{
		MovieID:      o.MovieID,
		BatchJobID:   jobIDPtr(inputs.JobID),
		Operation:    models.HistoryOpScrape,
		OriginalPath: o.FilePath,
		Status:       models.HistoryStatusFailed,
		ErrorMessage: errMsg,
	})
}

// auditScrapeSuccess writes a success scrape history row for outcomes NOT already handled by persist.
// Called from trackScrapeResults when recordedSuccesses does not contain the file path.
func auditScrapeSuccess(inputs scrapePhaseInputs, o scrapeFileOutcome) {
	if inputs.HistoryRepo == nil || o.Cancelled || !o.Success {
		return
	}
	if o.Result == nil || o.Result.Movie == nil {
		return
	}
	auditCtx, cancel := historyAuditContext()
	defer cancel()
	recordHistory(auditCtx, inputs.HistoryRepo, models.History{
		MovieID:      o.Result.Movie.ID,
		BatchJobID:   jobIDPtr(inputs.JobID),
		Operation:    models.HistoryOpScrape,
		OriginalPath: o.FilePath,
		Status:       models.HistoryStatusSuccess,
	})
}

func auditRescrapeSuccess(inputs rescrapePhaseInputs, movieID, filePath string) {
	if inputs.HistoryRepo == nil {
		return
	}
	auditCtx, cancel := historyAuditContext()
	defer cancel()
	recordHistory(auditCtx, inputs.HistoryRepo, models.History{
		MovieID:      movieID,
		BatchJobID:   jobIDPtr(inputs.JobID),
		Operation:    models.HistoryOpScrape,
		OriginalPath: filePath,
		Status:       models.HistoryStatusSuccess,
		Metadata:     organizeMetadata("rescrape", nil),
	})
}

// auditRescrapeFailure writes a failed scrape history row for a non-cancellation rescrape failure.
func auditRescrapeFailure(inputs rescrapePhaseInputs, movieID, filePath string, err error) {
	if inputs.HistoryRepo == nil {
		return
	}
	if err != nil && errors.Is(err, context.Canceled) {
		return
	}
	auditCtx, cancel := historyAuditContext()
	defer cancel()
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
	}
	recordHistory(auditCtx, inputs.HistoryRepo, models.History{
		MovieID:      movieID,
		BatchJobID:   jobIDPtr(inputs.JobID),
		Operation:    models.HistoryOpScrape,
		OriginalPath: filePath,
		Status:       models.HistoryStatusFailed,
		ErrorMessage: errMsg,
		Metadata:     organizeMetadata("rescrape", nil),
	})
}
