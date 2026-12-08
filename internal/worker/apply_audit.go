package worker

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

const applyAuditTimeout = 5 * time.Second

type applyAuditLane struct {
	source         string
	success        string
	failure        string
	warning        string
	carriesNewPath bool
}

var (
	organizeAuditLane = applyAuditLane{source: "file_move", success: "Organized", failure: "Organize failed", warning: "Organize warning", carriesNewPath: true}
	updateAuditLane   = applyAuditLane{source: "nfo_gen", success: "Updated", failure: "Update failed", warning: "Update warning"}
)

func applyAuditCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), applyAuditTimeout)
}

func auditApply(inputs applyPhaseInputs, cfg ApplyPhaseConfig, movie *models.Movie, filePath string, result *workflow.ApplyResult, applyErr error) {
	ctx, cancel := applyAuditCtx()
	defer cancel()
	a := applyAudit{ctx: ctx, inputs: inputs, cfg: cfg, movie: movie, filePath: filePath, result: result, err: applyErr}

	switch {
	case applyErr != nil && errors.Is(applyErr, context.Canceled):
		if a.organized() {
			a.history(models.HistoryStatusSuccess, "")
		}
		a.eventWarnings()
	case applyErr != nil:
		a.eventFailure()
		a.eventWarnings()
		if !cfg.OrganizeOptions.Skip || a.organized() {
			a.history(models.HistoryStatusFailed, applyErr.Error())
		}
	case result != nil && result.VideoOutcome == "skipped":
		a.skippedHistory()
	default:
		if a.organized() {
			a.history(models.HistoryStatusSuccess, "")
		}
		a.eventSuccess()
		a.eventWarnings()
	}
}

type applyAudit struct {
	ctx      context.Context
	inputs   applyPhaseInputs
	cfg      ApplyPhaseConfig
	movie    *models.Movie
	filePath string
	result   *workflow.ApplyResult
	err      error
}

func (a applyAudit) organized() bool {
	return a.result != nil && a.result.OrganizeResult != nil
}

func (a applyAudit) newPath() string {
	if !a.organized() {
		return ""
	}
	return a.result.OrganizeResult.NewPath
}

func (a applyAudit) lane() applyAuditLane {
	if a.cfg.OrganizeOptions.Skip {
		return updateAuditLane
	}
	return organizeAuditLane
}

func (a applyAudit) warnings() []string {
	var out []string
	for _, w := range (&ApplyFileResult{Result: a.result, Err: a.err}).Warnings() {
		out = append(out, scrape.RedactEmbeddedURLs(w))
	}
	return out
}

func (a applyAudit) history(status models.HistoryStatus, errMsg string) {
	recordHistory(a.ctx, a.inputs.HistoryRepo, models.History{
		MovieID:      a.movie.ID,
		BatchJobID:   jobIDPtr(a.inputs.JobID),
		Operation:    models.HistoryOpOrganize,
		OriginalPath: a.filePath,
		NewPath:      a.newPath(),
		Status:       status,
		ErrorMessage: errMsg,
		DryRun:       a.cfg.DryRun,
		Metadata:     organizeMetadata(a.inputs.OperationMode, a.result),
	})
}

func (a applyAudit) skippedHistory() {
	recordHistory(a.ctx, a.inputs.HistoryRepo, models.History{
		MovieID:      a.movie.ID,
		BatchJobID:   jobIDPtr(a.inputs.JobID),
		Operation:    models.HistoryOpOrganize,
		OriginalPath: a.filePath,
		Status:       models.HistoryStatusSkipped,
		Metadata:     organizeMetadata(a.inputs.OperationMode, a.result),
	})
}

func (a applyAudit) eventCtx() map[string]any {
	m := map[string]any{
		"job_id":           string(a.inputs.JobID),
		"movie_id":         a.movie.ID,
		"file":             a.filePath,
		"apply_generation": a.inputs.ApplyGeneration,
	}
	if a.lane().carriesNewPath {
		m["new_path"] = a.newPath()
	}
	return m
}

func (a applyAudit) emit(severity models.EventSeverity, message string, eventCtx map[string]any) {
	emitter := a.inputs.Emitter
	if emitter == nil || a.cfg.DryRun {
		return
	}
	lane := a.lane()
	if err := emitter.EmitOrganizeEvent(a.ctx, lane.source, message, severity, eventCtx); err != nil {
		logging.Warnf("[apply audit %s] eventlog emission failed (source=%s, severity=%s, message=%q): %v", a.inputs.JobID, lane.source, severity, message, err)
	}
}

func (a applyAudit) eventSuccess() {
	a.emit(models.SeverityInfo, fmt.Sprintf("%s %s", a.lane().success, a.movie.ID), a.eventCtx())
}

func (a applyAudit) eventFailure() {
	ctx := a.eventCtx()
	ctx["error"] = scrape.RedactEmbeddedURLs(a.err.Error())
	if w := a.warnings(); len(w) > 0 {
		ctx["warnings"] = w
	}
	a.emit(models.SeverityError, fmt.Sprintf("%s for %s", a.lane().failure, a.movie.ID), ctx)
}

func (a applyAudit) eventWarnings() {
	for _, w := range a.warnings() {
		ctx := a.eventCtx()
		ctx["warning"] = w
		if a.err != nil {
			ctx["error"] = scrape.RedactEmbeddedURLs(a.err.Error())
		}
		a.emit(models.SeverityWarn, fmt.Sprintf("%s for %s: %s", a.lane().warning, a.movie.ID, w), ctx)
	}
}

func auditOrganizePanic(inputs applyPhaseInputs, o applyFileOutcome) {
	if inputs.HistoryRepo == nil || o.Cancelled || !o.Panic {
		return
	}
	ctx, cancel := applyAuditCtx()
	defer cancel()
	recordHistory(ctx, inputs.HistoryRepo, models.History{
		MovieID:      o.MovieID,
		BatchJobID:   jobIDPtr(inputs.JobID),
		Operation:    models.HistoryOpOrganize,
		OriginalPath: o.FilePath,
		Status:       models.HistoryStatusFailed,
		ErrorMessage: o.PanicMsg,
		DryRun:       o.DryRun,
	})
}
