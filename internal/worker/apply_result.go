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

type applyFileOutcome struct {
	FilePath  string
	MovieID   string
	Success   bool
	Failed    bool
	Cancelled bool
	Panic     bool
	PanicMsg  string
	ErrorMsg  string
	Movie     *models.Movie
	DryRun    bool
}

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
				(afc.MovieResult == nil || current.ErrorCode == afc.MovieResult.ErrorCode) {
				baselineCode := ""
				if afc.MovieResult != nil {
					baselineCode = afc.MovieResult.ErrorCode
				}
				if current.ErrorCode == baselineCode {
					current.ErrorCode = errorCode
				}
			}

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
			current.RecoveryWarning = ""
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
			var cancel context.CancelFunc
			writeCtx, cancel = context.WithTimeout(context.WithoutCancel(taskCtx), applyFailureWritebackTimeout)
			defer cancel()
		}
		errUp := wb.publish(func(current *resultstore.MovieResult, prov *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
			current.RecoveryWarning = result.RecoveryWarning
			if result.RecoveryWarning != "" && !result.PublicationFinalized {
				return current, prov, nil
			}
			current.VideoOutcome = result.VideoOutcome
			current.VideoCollision = nil
			if current.ErrorCode == "VIDEO_COLLISION_STALE" || current.ErrorCode == "VIDEO_COLLISION_UNRESOLVED" || current.ErrorCode == "VIDEO_COLLISION_REFRESHED" {
				current.ErrorCode = ""
			}
			current.Movie = mergeApplyWritebackMovie(afc.reviewBaseline, movie, result.Movie, current.Movie, afc.MovieResult, current, inputs.MovieRepo != nil)
			clearPriorCreditGateError(current, afc.MovieResult)
			if current.Status == models.JobStatusFailed {
				current.Status = models.JobStatusCompleted
				current.Error = ""
			}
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
	if result != nil && result.RecoveryWarning != "" {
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

	if cfg.OnFileOrganizeStart != nil {
		cfg.OnFileOrganizeStart(filePath)
	}

	outcome = applyFileOutcome{
		FilePath: filePath,
		MovieID:  movie.ID,
		DryRun:   cfg.DryRun,
	}

	ownerLogicalKey := strings.ToLower(strings.TrimSpace(prepared.cmd.DedupLogicalKey))
	defer downloader.ReleaseDownloadOwnerClaim(inputs.Dedup, ownerLogicalKey, filePath)

	defer cfg.OrganizeOptions.DuplicateTracker.ReleaseAbandonedBy(prepared.cmd.Match.Path)

	rc := applyRecoveryContext(inputs, filePath, fileResult, movie.ID, startTime)
	defer withFileRecovery(rc, &outcome)()

	applyTimeout := inputs.Concurrency.WorkerTimeout
	taskCtx := egCtx
	var taskCancel context.CancelFunc
	if applyTimeout > 0 {
		remaining := applyTimeout - (prepared.hookElapsed + prepared.primingElapsed)
		if remaining < applyBudgetFloor {
			remaining = applyBudgetFloor
		}
		taskCtx, taskCancel = context.WithDeadline(egCtx, startTime.Add(remaining))
		defer taskCancel()
	}

	if prepared.hookOutcome != nil {
		return *prepared.hookOutcome
	}
	if !prepared.execute {
		return outcome
	}
	applyCmd, afc := prepared.cmd, prepared.afc

	reporter := makeProgressReporter(inputs.Broadcaster, inputs.JobID, movie.ID, jobEventPhaseApply)
	taskCtx = progress.WithReporter(taskCtx, reporter)

	var result *workflow.ApplyResult
	var applyErr error
	posterWillFetch := (prepared.baseline.Poster.PosterURL != "" || prepared.baseline.Poster.CoverURL != "") && !inputs.PosterDisabled
	if fileResult.ErrorCode == downloader.PosterRecropRequiredCode && cfg.Download && !cfg.DryRun && cfg.OverwriteExistingMedia && posterWillFetch {
		refusal := &downloader.PosterRecropRequiredError{Reason: downloader.SourceIdentityUnavailable}
		if bounds := prepared.baseline.Poster.PosterCropBounds; bounds != nil {
			refusal.Bounds = *bounds
		}
		applyErr = refusal
	} else {
		result, applyErr = wf.Apply(taskCtx, applyCmd)
	}

	return interpretApplyResult(filePath, prepared.baseline, startTime, applyTimeout, inputs, cfg, taskCtx, afc, result, applyErr)
}
