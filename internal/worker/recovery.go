package worker

import (
	"fmt"
	"time"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/panicutil"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

// recoverableOutcome is a minimal interface for panic-recovery mutation.
// Both applyFileOutcome and scrapeFileOutcome implement this so that
// withFileRecovery can set the shared fields without knowing the concrete type.
type recoverableOutcome interface {
	setPanic(msg string)
}

// recoveryContext carries the data needed to update file results on panic.
// It decouples the recovery logic from the specific phase inputs, so both
// applyFile and scrapeFile can share it.
type recoveryContext struct {
	filePath   string
	fmi        models.FileMatchInfo
	editLockFn func(movieIDs ...string) func() // optional: serializes write-back with review edits (codex r11; variadic per codex r42 total-order rule)
	movie      *models.Movie                   // optional: prior scrape-phase Movie to preserve on apply panic (mirrors fix in interpretApplyResult's err branch)
	provenance *resultstore.ProvenanceData     // frozen phase-entry attribution for apply write-back
	// promoteWitnessFn reports an unresolved .promote- witness for the family
	// (codex P2: panics never funnel through the interpret failure branch —
	// this recovery write-back is the ONLY panic publication, so it must
	// fence or its revision bump flips startup arbitration to committed).
	promoteWitnessFn func(posterID string) bool
	updater          resultstore.Store
	broadcast        func(panicErr string) // optional: send a JobEvent on panic (apply phase uses this)
	startTime        time.Time             // optional: included in MovieResult if non-zero
}

// withFileRecovery wraps a business-logic function with panic recovery.
// If the business function panics, it:
//  1. Formats the panic via panicutil
//  2. Logs the error
//  3. Updates the file result to failed
//  4. Optionally broadcasts a JobEvent (if rc.broadcast is set)
//  5. Sets outcome.Panic/PanicMsg/Failed via the recoverableOutcome interface
//
// The caller should defer the returned function at the top of the worker func:
//
//	outcome := &myOutcome{}
//	rc := recoveryContext{...}
//	defer withFileRecovery(rc, outcome)()
//	// ... business logic ...
func withFileRecovery(rc recoveryContext, outcome recoverableOutcome) func() {
	return func() {
		if r := recover(); r != nil {
			panicErr := panicutil.FormatRecover(r)
			logging.Errorf("Worker panic %s: %v", rc.filePath, panicErr)
			publishRecoveryFailure(rc, panicErr.Error())
			outcome.setPanic(panicErr.Error())
		}
	}
}

func applyRecoveryContext(inputs applyPhaseInputs, filePath string, fileResult *resultstore.MovieResult, movieID string, start time.Time) recoveryContext {
	return recoveryContext{
		filePath: filePath, fmi: fileResult.FileMatchInfo, movie: fileResult.Movie,
		provenance: inputs.Provenance[filePath], updater: inputs.Updater,
		broadcast: broadcastFailure(inputs.Broadcaster, inputs.JobID, movieID, jobEventPhaseApply, "Apply"),
		startTime: start, editLockFn: inputs.EditLockFn, promoteWitnessFn: inputs.PromoteWitnessFn,
	}
}

// publishRecoveryFailure is the write-back + broadcast half of the panic
// recovery body, extracted so a recoverable NON-panic per-file failure the
// phase detects directly — the apply phase's per-file priming budget
// exhaustion (codex P2, PR #241 F1) — publishes the IDENTICAL failure shape
// (same lock/fence/merge write-back, same broadcast) without pretending a
// panic occurred. The caller owns the logging line and the outcome mutation
// (panic paths go through setPanic; the priming timeout sets Failed only).
func publishRecoveryFailure(rc recoveryContext, msg string) {
	now := time.Now()
	// Live-session merge on the failure path too (codex P6-B): an edit
	// committed mid-phase must beat the frozen pre-phase movie for
	// review-editable fields, while phase-side state stays intact.
	// Falls back to whole-struct write when no prior result exists.
	fallback := &resultstore.MovieResult{FileMatchInfo: rc.fmi, Movie: rc.movie, Status: models.JobStatusFailed, Error: msg}
	if !rc.startTime.IsZero() {
		fallback.StartedAt = rc.startTime
		fallback.EndedAt = &now
	}
	wb := fileWriteback{
		path: rc.filePath, movie: rc.movie, fallback: fallback, provenance: rc.provenance,
		inputs: &applyPhaseInputs{Updater: rc.updater, EditLockFn: rc.editLockFn, PromoteWitnessFn: rc.promoteWitnessFn},
	}
	wb.includeID(rc.fmi.MovieID)
	err := wb.publish(func(current *resultstore.MovieResult, prov *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
		current.FileMatchInfo = applyMatchFollowedByLiveIdentity(rc.fmi, current)
		current.Movie = mergeLiveReviewEdits(rc.movie, rc.movie, current.Movie)
		current.RecoveryWarning = ""
		current.Status = models.JobStatusFailed
		current.Error = msg
		if !rc.startTime.IsZero() {
			current.StartedAt = rc.startTime
			current.EndedAt = &now
		}
		return current, mergeWriteBackProvenance(rc.provenance, prov), nil
	}, nil)
	if err != nil {
		logging.Warnf("[Recovery] skipping write-back for %s: %v", rc.filePath, err)
	}

	if rc.broadcast != nil {
		rc.broadcast(msg)
	}
}

// setPanic implements recoverableOutcome for applyFileOutcome.
func (o *applyFileOutcome) setPanic(msg string) {
	o.Panic = true
	o.PanicMsg = msg
	o.Failed = true
}

// setPanic implements recoverableOutcome for scrapeFileOutcome.
func (o *scrapeFileOutcome) setPanic(msg string) {
	o.Panic = true
	o.PanicMsg = msg
	o.Failed = true
}

// broadcastFailure returns a broadcast function that sends a StepFailed
// JobEvent when a worker goroutine panics. The phase and label parameters
// distinguish scrape-phase vs apply-phase events (e.g. phase=JobEventPhaseScrape,
// label="Scrape") so the progress UI can attribute the failure correctly.
func broadcastFailure(broadcaster progressBroadcaster, jobID models.JobID, movieID string, phase JobEventPhase, label string) func(panicErr string) {
	return func(panicErr string) {
		broadcaster.Send(JobEvent{
			JobID:     jobID,
			MovieID:   movieID,
			Phase:     phase,
			Step:      StepFailed,
			Message:   fmt.Sprintf("%s %s", label, panicErr),
			Timestamp: time.Now(),
		})
	}
}
