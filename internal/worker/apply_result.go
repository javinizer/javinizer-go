package worker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/progress"
	"github.com/javinizer/javinizer-go/internal/videocollision"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

// applyFileOutcome captures the result of applying a single file.
// Collected by the errgroup goroutine, then aggregated by trackApplyResults.
type applyFileOutcome struct {
	FilePath  string
	MovieID   string
	Success   bool
	Failed    bool // true if apply failed (not panic, not skip, not cancel)
	Cancelled bool // true if apply was interrupted by context cancellation
	Panic     bool // true if goroutine panicked
	PanicMsg  string
	ErrorMsg  string
	Movie     *models.Movie // updated movie after apply (nil if failed)
	DryRun    bool          // true if apply was a dry-run
}

// interpretApplyResult processes the workflow.Apply result/error into an
// applyFileOutcome. It updates the job result tracker, broadcasts events,
// and runs the PostApply hook if configured.
func interpretApplyResult(
	filePath string,
	movie *models.Movie,
	startTime time.Time,
	applyTimeout time.Duration,
	inputs applyPhaseInputs,
	cfg ApplyPhaseConfig,
	taskCtx context.Context,
	afc *ApplyFileContext,
	result *workflow.ApplyResult,
	applyErr error,
) applyFileOutcome {
	outcome := applyFileOutcome{
		FilePath: filePath,
		MovieID:  movie.ID,
	}

	afr := &ApplyFileResult{
		Result: result,
		Err:    applyErr,
	}

	if cfg.PostApplyFunc != nil {
		cfg.PostApplyFunc(taskCtx, afc, afr)
	}

	wb := fileWriteback{path: filePath, movie: movie, inputs: &inputs, provenance: inputs.Provenance[filePath]}
	if afc != nil {
		wb.includeID(afc.Match.MovieID)
		if afc.MovieResult != nil {
			wb.includeID(afc.MovieResult.FileMatchInfo.MovieID)
		}
	}

	if applyErr != nil {
		errMsg := applyErr.Error()
		errorCode := ""
		var videoConflict *videocollision.ConflictError
		if errors.As(applyErr, &videoConflict) {
			errorCode = videoConflict.Code
		}
		if errors.Is(applyErr, downloader.ErrPosterRecropRequired) {
			errorCode = downloader.PosterRecropRequiredCode
		}
		if errors.Is(applyErr, context.DeadlineExceeded) {
			errMsg = fmt.Sprintf("apply timed out after %v", applyTimeout)
		}
		// A mid-apply cancellation is not an organize failure: the file was
		// scraped successfully, just not organized. Mirror scrape_phase.go and
		// preserve the Cancelled status (old OrganizeTask returned the error to
		// the pool without mutating the per-file FileResult, so cancelled-but-
		// scraped files stayed Completed). Main's process_organize.go likewise
		// did not relabel them Failed.
		fileStatus := models.JobStatusFailed
		isCancelled := errors.Is(applyErr, context.Canceled)
		if isCancelled {
			fileStatus = models.JobStatusCancelled
			errMsg = "organization canceled"
		}
		now := time.Now()
		publicationStale := errors.Is(applyErr, database.ErrApplyPublicationStale)
		updateFailure := func(current *resultstore.MovieResult, prov *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
			fm := applyMatchFollowedByLiveIdentity(afc.Match, current)
			if !publicationStale {
				current.FileMatchInfo = fm
				current.Movie = mergeApplyWritebackMovie(afc.reviewBaseline, movie, movie, current.Movie, afc.MovieResult, current, inputs.MovieRepo != nil)
			}
			if errorCode != "" && samePosterCropIntent(movie, current.Movie) &&
				// codex r7 P2: never resurrect a marker whose slot an interim edit
				// (removal/override) deliberately cleared — in an unmeasured-crop
				// state the bounds are nil on both sides, so intent alone cannot
				// distinguish stale from fresh. Only stamp when the row still
				// carries the mark the apply saw.
				(afc.MovieResult == nil || current.ErrorCode == afc.MovieResult.ErrorCode) {
				// codex r7 P2: never resurrect a marker whose slot an interim
				// edit (removal/override) deliberately cleared — in an
				// unmeasured-crop state the bounds are nil on both sides, so
				// intent alone cannot distinguish stale from fresh. Only
				// stamp when the row still carries the mark the apply saw.
				baselineCode := ""
				if afc.MovieResult != nil {
					baselineCode = afc.MovieResult.ErrorCode
				}
				if current.ErrorCode == baselineCode {
					current.ErrorCode = errorCode
				}
			}

			// codex r9 P2b: a PARTIAL failure whose poster leg verified must not keep
			// refusing later overwrite retries as still-unverified. Only clear when
			// this apply actually installed a fingerprint-matched poster this run
			// (Steps.PosterVerified), the row actually carries crop bounds to
			// discharge (r10 P1: a legacy preview-only crop leaves nil bounds, and
			// a fresh install against nil bounds ran NO fingerprint verification
			// — marker must persist), and the new failure is a different failure
			// class (not a fresh recrop refusal from this same download).
			hasCropToDischarge := current.Movie != nil && current.Movie.Poster.PosterCropBounds != nil
			if result != nil && result.Steps.PosterVerified && hasCropToDischarge &&
				errorCode != downloader.PosterRecropRequiredCode &&
				current.ErrorCode == downloader.PosterRecropRequiredCode {
				current.ErrorCode = ""
			}
			clearPriorCreditGateError(current, afc.MovieResult)
			current.VideoOutcome = ""
			current.VideoCollision = nil
			if videoConflict != nil {
				conflict := *videoConflict
				current.VideoCollision = &conflict
			}
			current.RecoveryWarning = "" // A genuine later apply failure supersedes the prior operation warning.
			current.Status = fileStatus
			current.Error = errMsg
			current.StartedAt = startTime
			current.EndedAt = &now
			return current, mergeWriteBackProvenance(inputs.Provenance[filePath], prov), nil
		}
		wb.fallback = &resultstore.MovieResult{
			FileMatchInfo: afc.Match, Movie: movie, Status: fileStatus, Error: errMsg,
			ErrorCode: errorCode, StartedAt: startTime, EndedAt: &now,
		}
		errUp := wb.publish(updateFailure, func(update resultMutation) error {
			if publicationStale {
				return inputs.Updater.AtomicUpdateFileResultWithProvenance(filePath, update)
			}
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(taskCtx), applyFailureWritebackTimeout)
			defer cancel()
			return updateApplyFailureWithPublicationFence(cleanupCtx, inputs, movie, afc, filePath, update)
		})
		if errUp != nil {
			logging.Warnf("[Apply] skipping failure write-back for %s: %v", filePath, errUp)
		}

		if isCancelled {
			auditApply(inputs, cfg, movie, filePath, result, applyErr)
			// and do NOT invoke OnFileFailed, otherwise the review page records
			// the file as failed and offers a Retry path despite the persisted
			// result being Cancelled.
			inputs.Broadcaster.Send(JobEvent{
				JobID:     inputs.JobID,
				MovieID:   movie.ID,
				Phase:     jobEventPhaseApply,
				Step:      StepApply,
				Message:   errMsg,
				Timestamp: time.Now(),
			})
			outcome.Cancelled = true
			outcome.ErrorMsg = errMsg
			return outcome
		}
		inputs.Broadcaster.Send(JobEvent{
			JobID:     inputs.JobID,
			MovieID:   movie.ID,
			Phase:     jobEventPhaseApply,
			Step:      StepFailed,
			Message:   fmt.Sprintf("Apply failed: %v", applyErr),
			Timestamp: time.Now(),
		})
		// Broadcast per-file failure over WebSocket so the frontend's fileStatuses
		// map records the failure and OrganizeStatusCard can offer a Retry path.
		// Mirrors main's process_organize.go per-file 'failed' WS message.
		if cfg.OnFileFailed != nil {
			cfg.OnFileFailed(filePath, errMsg)
		}
		outcome.Failed = true
		outcome.ErrorMsg = errMsg
		auditApply(inputs, cfg, movie, filePath, result, applyErr)
		return outcome
	}

	if result != nil && result.VideoOutcome == "skipped" {
		writeErr := wb.publish(func(current *resultstore.MovieResult, prov *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
			current.VideoOutcome = "skipped"
			current.VideoCollision = nil
			current.Status = models.JobStatusCompleted
			current.Error, current.ErrorCode = "", ""
			return current, prov, nil
		}, nil)
		if writeErr != nil {
			outcome.Failed = true
			outcome.ErrorMsg = fmt.Sprintf("persist skipped Apply receipt: %v", writeErr)
			if inputs.RecordApplyRetryFailure != nil && afc != nil {
				inputs.RecordApplyRetryFailure(filePath, afc.MovieResult, outcome.ErrorMsg)
			}
			if cfg.OnFileFailed != nil {
				cfg.OnFileFailed(filePath, outcome.ErrorMsg)
			}
			return outcome
		}
		if cfg.OnFileSkipped != nil {
			cfg.OnFileSkipped(filePath)
		}
		auditApply(inputs, cfg, movie, filePath, result, applyErr)
		outcome.Success = true
		return outcome
	}
	if result != nil && result.Movie != nil {
		wb.includeID(result.Movie.ID)
		writeCtx := taskCtx
		if result.RecoveryWarning != "" {
			// Warning reporting survives request cancellation. If finalization is
			// unproven, the callback below writes ONLY the warning, never a receipt.
			var cancel context.CancelFunc
			writeCtx, cancel = context.WithTimeout(context.WithoutCancel(taskCtx), applyFailureWritebackTimeout)
			defer cancel()
		}
		errUp := wb.publish(func(current *resultstore.MovieResult, prov *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
			current.RecoveryWarning = result.RecoveryWarning
			if result.RecoveryWarning != "" && !result.PublicationFinalized {
				// The filesystem changed, but its final journal receipt is unproven.
				// Preserve status, movie, provenance and all ownership evidence.
				return current, prov, nil
			}
			current.VideoOutcome = result.VideoOutcome
			current.VideoCollision = nil
			if current.ErrorCode == "VIDEO_COLLISION_STALE" || current.ErrorCode == "VIDEO_COLLISION_UNRESOLVED" || current.ErrorCode == "VIDEO_COLLISION_REFRESHED" {
				current.ErrorCode = ""
			}
			current.Movie = mergeApplyWritebackMovie(afc.reviewBaseline, movie, result.Movie, current.Movie, afc.MovieResult, current, inputs.MovieRepo != nil)
			clearPriorCreditGateError(current, afc.MovieResult)
			// A successful explicit retry must clear the prior apply failure so
			// later retries and reloads do not keep treating this row as failed.
			if current.Status == models.JobStatusFailed {
				current.Status = models.JobStatusCompleted
				current.Error = ""
			}
			// codex r9 P2: clear the marker only when this retry fetched AND
			// installed a poster after the download step's verification — Steps.
			// Downloaded alone also fires on cover/trailer-only or dedup-skipped
			// runs, which would unsafely clear a recrop refusal that nothing
			// discharged. Skip-download, dry-run, no-poster-URL, and
			// overwrite-refused retries all leave PosterVerified=false, so the
			// stale-geometry gate still fires for a later poster-capable retry.
			// codex r10 P1: legacy preview-only crops leave nil bounds. A fresh
			// install against nil bounds ran NO fingerprint verification, so a
			// marker gated only on PosterVerified would let a stale recrop
			// block evaporate without ever discharging. Require non-nil bounds.
			hasCropToDischarge := current.Movie != nil && current.Movie.Poster.PosterCropBounds != nil
			if current.ErrorCode == downloader.PosterRecropRequiredCode && hasCropToDischarge && result != nil && result.Steps.PosterVerified {
				current.ErrorCode = ""
			}
			return current, mergeWriteBackProvenance(inputs.Provenance[filePath], prov), nil
		}, func(update resultMutation) error {
			return withApplyPublicationFence(writeCtx, inputs, movie, afc, func() error {
				return inputs.Updater.AtomicUpdateFileResultWithProvenance(filePath, update)
			})
		})
		if errUp != nil {
			logging.Warnf("Failed to update movie result for %s after apply: %v", filePath, errUp)
		}
		outcome.Movie = result.Movie
	}

	completionMessage := fmt.Sprintf("Applied %s successfully", movie.ID)
	if result != nil && result.RecoveryWarning != "" {
		completionMessage = fmt.Sprintf("Applied %s; %s", movie.ID, result.RecoveryWarning)
	}
	inputs.Broadcaster.Send(JobEvent{
		JobID:     inputs.JobID,
		MovieID:   movie.ID,
		Phase:     jobEventPhaseApply,
		Step:      StepComplete,
		Progress:  1.0,
		Message:   completionMessage,
		Timestamp: time.Now(),
	})
	// Broadcast per-file success over WebSocket so the frontend's fileStatuses
	// map populates per file and OrganizeStatusCard renders live per-file rows.
	// Mirrors main's process_organize.go per-file 'organized' WS message.
	if result != nil && result.RecoveryWarning != "" {
		// Do not read this warning back from storage: a failed/refused write
		// must not turn an acknowledged recovery warning into a clean success.
		if cfg.OnFileRecoveryWarning != nil {
			cfg.OnFileRecoveryWarning(filePath, result.RecoveryWarning)
		}
	} else if cfg.OnFileOrganized != nil {
		cfg.OnFileOrganized(filePath)
	}
	outcome.Success = true
	auditApply(inputs, cfg, movie, filePath, result, applyErr)
	return outcome
}

// applyFile handles the per-file apply logic: consume the prepared ApplyCmd,
// execute workflow.Apply, interpret result. Error handling, panic recovery,
// and result tracking are performed here. The command itself was built once
// per item, in sorted order, before fan-out (#240 finding A).
func applyFile(
	egCtx context.Context,
	wf workflow.WorkflowInterface,
	filePath string,
	fileResult *resultstore.MovieResult,
	movie *models.Movie,
	prepared *preparedApplyFile,
	inputs applyPhaseInputs,
	cfg ApplyPhaseConfig,
) (outcome applyFileOutcome) {
	startTime := time.Now()

	// Fire the per-file organize-start hook BEFORE any work begins on this file,
	// so the frontend's "Current Activity" card shows which file is being
	// organized (verbose organize progress). Nil-guarded; safe to call
	// concurrently from worker goroutines (the WS broadcaster is goroutine-safe).
	if cfg.OnFileOrganizeStart != nil {
		cfg.OnFileOrganizeStart(filePath)
	}

	// outcome is a NAMED return so the deferred withFileRecovery(rc, &outcome)
	// mutates the value the caller actually receives. With an unnamed return,
	// a recovered panic would leave the caller with the zero-value outcome
	// (Failed/Panic both false), so a panicking file would be counted as
	// neither organized nor failed by trackApplyResults — and the job would
	// wrongly MarkOrganized. Naming the return closes that hole: setPanic now
	// writes Failed/Panic onto the returned value.
	outcome = applyFileOutcome{
		FilePath: filePath,
		MovieID:  movie.ID,
		DryRun:   cfg.DryRun,
	}

	// The deterministic owner claim is primed before fan-out, but poster work
	// is not guaranteed to run for every item. Release it at the item boundary
	// as a final safety net; the downloader's reservation path remains the
	// fast-path release for normal poster completion.
	ownerLogicalKey := strings.ToLower(strings.TrimSpace(prepared.cmd.DedupLogicalKey))
	defer downloader.ReleaseDownloadOwnerClaim(inputs.Dedup, ownerLogicalKey, filePath)

	// codex P2 (PR #241) recover-path close-out: a primed duplicate owner
	// whose worker exits WITHOUT reaching the organizer's own settle/release
	// (panic in an earlier pipeline step, cancellation at Organize's entry,
	// or the recovered-panic replay below) must not hold its canonical key
	// open — waiting claimants promote instead of deadlocking behind a dead
	// owner. Settled claims are final and untouched, so every normally-
	// completed Organize is a no-op here. Runs during unwind (after the
	// recovery defer below) and on ordinary return alike.
	defer cfg.OrganizeOptions.DuplicateTracker.ReleaseAbandonedBy(prepared.cmd.Match.Path)

	rc := applyRecoveryContext(inputs, filePath, fileResult, movie.ID, startTime)
	defer withFileRecovery(rc, &outcome)()

	applyTimeout := inputs.Concurrency.WorkerTimeout
	taskCtx := egCtx
	var taskCancel context.CancelFunc
	if applyTimeout > 0 {
		// codex P2 (PR #241 F5): the budget clock starts at THIS worker
		// task's start — sibling preparation and priming, and fan-out queue
		// time are all invisible — debited only by the file's OWN
		// preparation spend (F4: hook + apply stay inside ONE WorkerTimeout;
		// a hook that burned it buys no second full grant for apply).
		// codex P2 (PR #241 F1): the file's OWN priming spend joins the
		// debit — priming ran under the same per-file budget, so apply sees
		// hook + priming + apply bounded by ONE WorkerTimeout, with sibling
		// priming still invisible. Because an uncooperative hook (or a
		// ctx-ignoring planner) can overshoot its deadline, the raw
		// remainder can go negative — a deadline BEFORE task start, i.e.
		// time travel — so it clamps at applyBudgetFloor: never negative,
		// and the zero duration cancels the derived context synchronously
		// (see the constant's contract).
		remaining := applyTimeout - (prepared.hookElapsed + prepared.primingElapsed)
		if remaining < applyBudgetFloor {
			remaining = applyBudgetFloor
		}
		taskCtx, taskCancel = context.WithDeadline(egCtx, startTime.Add(remaining))
		defer taskCancel()
	}

	// Step 1: Consume the prepared ApplyCmd (built pre-fan-out with the
	// phase-entry baseline frozen before any hook mutation, codex r51 P2c).
	// codex r2 P2: a hook panic during priming was already recovered,
	// recorded, and broadcast there — replay the pre-recorded failure
	// outcome instead of re-executing (once-per-file hook contract).
	if prepared.hookOutcome != nil {
		return *prepared.hookOutcome
	}
	if !prepared.execute {
		return outcome
	}
	applyCmd, afc := prepared.cmd, prepared.afc

	// Step 2: Execute the workflow.Apply.
	reporter := makeProgressReporter(inputs.Broadcaster, inputs.JobID, movie.ID, jobEventPhaseApply)
	// Inject the reporter into taskCtx (which carries the worker timeout /
	// errgroup cancellation) so downstream emitters resolve it via
	// progress.FromContext. Use taskCtx, not the parent egCtx.
	taskCtx = progress.WithReporter(taskCtx, reporter)

	var result *workflow.ApplyResult
	var applyErr error
	// Gate on actual poster work (codex P2): the marker only matters when this
	// apply will fetch a poster. Mirrors downloadPoster's own early return —
	// a removed/absent source URL or disabled poster download can't verify a
	// crop, so organize/NFO-only retries must pass through.
	posterWillFetch := (prepared.baseline.Poster.PosterURL != "" || prepared.baseline.Poster.CoverURL != "") && !inputs.PosterDisabled
	// codex r9 P1: the marker gate exists to refuse unverified geometry at download;
	// organizing a stuck row should still go through, so offload blocking to the
	// Workflow's poster step — it refuses to re-run a failed download the same
	// way a fresh row would.
	if fileResult.ErrorCode == downloader.PosterRecropRequiredCode && cfg.Download && !cfg.DryRun && cfg.OverwriteExistingMedia && posterWillFetch {
		refusal := &downloader.PosterRecropRequiredError{Reason: downloader.SourceIdentityUnavailable}
		if bounds := prepared.baseline.Poster.PosterCropBounds; bounds != nil {
			refusal.Bounds = *bounds
		}
		applyErr = refusal
	} else {
		result, applyErr = wf.Apply(taskCtx, applyCmd)
	}

	// Step 3: Interpret the result against the FROZEN baseline (workflow
	// permutations may have rewritten fields on the live pointer mid-apply).
	return interpretApplyResult(filePath, prepared.baseline, startTime, applyTimeout, inputs, cfg, taskCtx, afc, result, applyErr)
}
