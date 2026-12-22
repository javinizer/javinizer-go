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

var applyAuditTimeout = 5 * time.Second

func historyAuditContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), applyAuditTimeout)
}

func recordScrapeAudit(repo database.HistoryRepositoryInterface, jobID models.JobID, movieID, filePath string, status models.HistoryStatus, errMsg, metadata string) {
	recordHistoryWithCtx(repo, historyAuditContext, models.History{
		MovieID:      movieID,
		BatchJobID:   jobIDPtr(jobID),
		Operation:    models.HistoryOpScrape,
		OriginalPath: filePath,
		Status:       status,
		ErrorMessage: errMsg,
		Metadata:     metadata,
	})
}

func auditScrapeFailure(inputs scrapePhaseInputs, o scrapeFileOutcome) {
	if inputs.HistoryRepo == nil || o.Cancelled {
		return
	}
	errMsg := o.ErrorMsg
	if o.Panic {
		errMsg = o.PanicMsg
	}
	if errMsg == "" {
		return
	}
	recordScrapeAudit(inputs.HistoryRepo, inputs.JobID, o.MovieID, o.FilePath, models.HistoryStatusFailed, errMsg, "")
}

func auditScrapeSuccess(inputs scrapePhaseInputs, o scrapeFileOutcome) {
	if o.Cancelled || !o.Success || o.Result == nil || o.Result.Movie == nil {
		return
	}
	recordScrapeAudit(inputs.HistoryRepo, inputs.JobID, o.Result.Movie.ID, o.FilePath, models.HistoryStatusSuccess, "", "")
}

func auditRescrapeSuccess(inputs rescrapePhaseInputs, movieID, filePath string) {
	recordScrapeAudit(inputs.HistoryRepo, inputs.JobID, movieID, filePath, models.HistoryStatusSuccess, "", organizeMetadata("rescrape", nil))
}

func auditRescrapeFailure(inputs rescrapePhaseInputs, movieID, filePath string, err error) {
	if err != nil && errors.Is(err, context.Canceled) {
		return
	}
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
	}
	recordScrapeAudit(inputs.HistoryRepo, inputs.JobID, movieID, filePath, models.HistoryStatusFailed, errMsg, organizeMetadata("rescrape", nil))
}
