package worker

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

var applyAuditTimeout = 5 * time.Second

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
	a := applyAudit{inputs: inputs, cfg: cfg, movie: movie, filePath: filePath, result: result, err: applyErr}
	a.writeHistory()

	ctx, cancel := applyAuditCtx()
	defer cancel()
	a.ctx = ctx
	a.writeEvents()
}

func (a applyAudit) canceled() bool {
	return a.err != nil && errors.Is(a.err, context.Canceled)
}

func (a applyAudit) collisionSkipped() bool {
	return a.err == nil && a.result != nil && a.result.VideoOutcome == "skipped"
}

func (a applyAudit) writeHistory() {
	switch {
	case a.canceled():
		if a.organized() {
			a.history(models.HistoryStatusSuccess, "")
		}
	case a.err != nil:
		if !a.cfg.OrganizeOptions.Skip || a.organized() {
			a.history(models.HistoryStatusFailed, a.err.Error())
		}
	case a.collisionSkipped():
		a.skippedHistory()
	case a.organized():
		a.history(models.HistoryStatusSuccess, "")
	}
}

func (a applyAudit) writeEvents() {
	switch {
	case a.canceled():
	case a.err != nil:
		a.eventFailure()
	case a.collisionSkipped():
		return
	default:
		a.eventSuccess()
	}
	a.eventWarnings()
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

// recordFileHistory gives the history row its own detached budget, separate
// from the one the file's eventlog rows share, so neither sink can starve the other.
func recordFileHistory(h models.History, repo database.HistoryRepositoryInterface) {
	ctx, cancel := applyAuditCtx()
	defer cancel()
	recordHistory(ctx, repo, h)
}

func (a applyAudit) history(status models.HistoryStatus, errMsg string) {
	recordFileHistory(models.History{
		MovieID:      a.movie.ID,
		BatchJobID:   jobIDPtr(a.inputs.JobID),
		Operation:    models.HistoryOpOrganize,
		OriginalPath: a.filePath,
		NewPath:      a.newPath(),
		Status:       status,
		ErrorMessage: errMsg,
		DryRun:       a.cfg.DryRun,
		Metadata:     organizeMetadata(a.inputs.OperationMode, a.result),
	}, a.inputs.HistoryRepo)
}

func (a applyAudit) skippedHistory() {
	recordFileHistory(models.History{
		MovieID:      a.movie.ID,
		BatchJobID:   jobIDPtr(a.inputs.JobID),
		Operation:    models.HistoryOpOrganize,
		OriginalPath: a.filePath,
		Status:       models.HistoryStatusSkipped,
		Metadata:     organizeMetadata(a.inputs.OperationMode, a.result),
	}, a.inputs.HistoryRepo)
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
