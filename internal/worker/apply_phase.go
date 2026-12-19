package worker

import (
	"context"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/panicutil"
	"github.com/javinizer/javinizer-go/internal/worker/fanout"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

// ApplyPhase runs the apply (organize) step over a batch job's scraped files.
type ApplyPhase interface {
	Run(ctx context.Context, inputs applyPhaseInputs, cfg ApplyPhaseConfig)
}

// applyBudgetFloor is the minimum per-file apply budget granted at worker
// task start when the item's own PreApply hook already consumed (or, by
// ignoring its context, overshot) the whole WorkerTimeout (codex P2, PR
// #241 F5). Zero is the one duration that is never negative — the derived
// deadline lands exactly AT the task start instead of in its past (no time
// travel) — and context.WithDeadline against a non-future deadline cancels
// SYNCHRONOUSLY, so the workflow receives an essentially-expired-but-
// consistent context: DeadlineExceeded from the moment the task context
// exists, letting the organizer's entry recheck return before any
// filesystem work. The file's own hook having burned the grant satisfies
// F4 (no second full timeout) without a clock comparison at the worker.
const applyBudgetFloor = time.Duration(0)

// applyFailureWritebackTimeout bounds database work for terminal bookkeeping
// after the apply context expires. Existing family/result-store mutexes are
// context-unaware. This never extends the workflow's artifact-publication budget.
var applyFailureWritebackTimeout = 5 * time.Second

type applyPhase struct{}

// NewApplyPhase returns the default ApplyPhase implementation.
func NewApplyPhase() ApplyPhase {
	return &applyPhase{}
}

// recoverRunPanic marks the job failed only when a panic recovered in Run's
// defer counciled the main body (never nil on normal exit).
func recoverRunPanic(inputs applyPhaseInputs, r any) {
	if r == nil {
		return
	}
	panicErr := panicutil.FormatRecover(r)
	logging.Errorf("BatchJob.StartApply %s %v", inputs.JobID.String(), panicErr)
	inputs.Lifecycle.MarkFailed()
}

func refreshApplyMovieIdentity(ctx context.Context, repo database.MovieRepositoryInterface, results map[string]*resultstore.MovieResult) map[string]bool {
	known := make(map[string]bool)
	if repo == nil {
		return known
	}
	persistedByContentID := make(map[string]*models.Movie)
	for _, fileResult := range results {
		if fileResult == nil || fileResult.Movie == nil {
			continue
		}
		contentID := strings.TrimSpace(fileResult.Movie.ContentID)
		if contentID == "" {
			continue
		}
		known[contentID] = known[contentID] || fileResult.PersistedMovie
		if _, ok := persistedByContentID[contentID]; ok {
			continue
		}
		persisted, err := repo.FindByContentID(ctx, contentID)
		if err != nil {
			logging.Warnf("[Apply] failed to refresh persisted movie %s: %v", contentID, err)
			continue
		}
		if persisted != nil {
			persistedByContentID[contentID] = persisted
			known[contentID] = true
		}
	}
	for _, fileResult := range results {
		if fileResult == nil || fileResult.Movie == nil {
			continue
		}
		persisted := persistedByContentID[strings.TrimSpace(fileResult.Movie.ContentID)]
		if persisted == nil {
			continue
		}
		refreshed := persisted.Clone()
		preserveApplyJobLocalState(fileResult.Movie, refreshed)
		fileResult.Movie = refreshed
		known[strings.TrimSpace(refreshed.ContentID)] = true
	}
	return known
}

func preserveApplyJobLocalState(cur, refreshed *models.Movie) {
	if cur.Poster.PosterURL == refreshed.Poster.PosterURL {
		hasManualCrop := cur.Poster.PosterCropBounds != nil ||
			(!cur.Poster.ShouldCropPoster && cur.Poster.CroppedPosterURL != "" &&
				(cur.Poster.OriginalCroppedPosterURL != "" || cur.Poster.OriginalShouldCropPoster != nil || cur.Poster.CroppedPosterURL != refreshed.Poster.CroppedPosterURL))
		if hasManualCrop {
			clonedPoster := cur.Poster.Clone()
			refreshed.Poster.PosterCropBounds = clonedPoster.PosterCropBounds
			refreshed.Poster.PosterCropSourceFull = clonedPoster.PosterCropSourceFull
			refreshed.Poster.CroppedPosterURL = clonedPoster.CroppedPosterURL
			refreshed.Poster.ShouldCropPoster = clonedPoster.ShouldCropPoster
			refreshed.Poster.OriginalPosterURL = clonedPoster.OriginalPosterURL
			refreshed.Poster.OriginalCroppedPosterURL = clonedPoster.OriginalCroppedPosterURL
			refreshed.Poster.OriginalShouldCropPoster = clonedPoster.OriginalShouldCropPoster
			refreshed.Poster.OriginalCoverURL = clonedPoster.OriginalCoverURL
		}
	}
	if rc, present := cur.RenderingCredits(); present &&
		cur.ID == refreshed.ID &&
		cur.ContentID == refreshed.ContentID &&
		cur.RenderGeneration == refreshed.RenderGeneration &&
		reflect.DeepEqual(cur.Credits, refreshed.Credits) {
		refreshed.SetRenderCredits(rc)
	}
}

// markCollisionGateFailure publishes a collision gate block through the ordinary per-file failure lane.
func markCollisionGateFailure(inputs applyPhaseInputs, cfg ApplyPhaseConfig, filePath string, fileResult *resultstore.MovieResult, reason, errorCode string) {
	now := time.Now()
	err := inputs.Updater.AtomicUpdateFileResult(filePath, func(current *resultstore.MovieResult) (*resultstore.MovieResult, error) {
		current.RecoveryWarning = ""
		current.Status = models.JobStatusFailed
		current.Error = reason
		current.ErrorCode = errorCode
		current.EndedAt = &now
		return current, nil
	})
	if err != nil {
		inputs.Updater.UpdateFileResult(filePath, &resultstore.MovieResult{
			FileMatchInfo: fileResult.FileMatchInfo,
			Movie:         fileResult.Movie,
			Status:        models.JobStatusFailed,
			Error:         reason,
			ErrorCode:     errorCode,
			StartedAt:     fileResult.StartedAt,
			EndedAt:       &now,
		})
	}
	inputs.Broadcaster.Send(JobEvent{
		JobID: inputs.JobID, MovieID: fileResult.Movie.ID, Phase: jobEventPhaseApply,
		Step: StepFailed, Message: reason, Timestamp: now,
	})
	if cfg.OnFileFailed != nil {
		cfg.OnFileFailed(filePath, reason)
	}
}

// clearPriorCreditGateError discharges an old gate diagnostic after a retry
// reaches Apply, before replacing its status/message. Preserve a newer live
// diagnostic written after this snapshot.
func clearPriorCreditGateError(current, baseline *resultstore.MovieResult) {
	if baseline == nil || current.ErrorCode != baseline.ErrorCode {
		return
	}
	switch current.ErrorCode {
	case models.FileErrorCodeCreditConflict, models.FileErrorCodeCreditStatusUnavailable:
		current.ErrorCode = ""
	case "blocked":
		// v1.6.2 used the generic code. Match the unchanged gate diagnostic
		// before a new outcome overwrites its only identifying message.
		if current.Status == baseline.Status && current.Error == baseline.Error && isTerminalLegacyCreditGateFailure(baseline) {
			current.ErrorCode = ""
		}
	}
}

// Run executes the apply phase: setup errgroup → iterate files → dispatch
// applyFile → collect outcomes → track results → report status.
func (p *applyPhase) Run(ctx context.Context, inputs applyPhaseInputs, cfg ApplyPhaseConfig) {
	wf := inputs.WF
	persister := inputs.persister
	cfg.OrganizeOptions.VideoCollisionSelectedSources = make(map[string]bool, len(inputs.Results))
	for source := range inputs.Results {
		cfg.OrganizeOptions.VideoCollisionSelectedSources[filepath.Clean(source)] = true
	}

	defer func() {
		// Extraction keeps the recovery arm testable: fanout workers forward
		// panics, so ONLY main-body panics reach this defer — and a named fn is
		// the honest seam for exercising MarkFailed on phase panic (codex P2-E).
		recoverRunPanic(inputs, recover())
		if persister != nil {
			if err := persister.Persist(); err != nil {
				logging.Warnf("[Apply] envelope persist failed: %v", err)
			}
		}
	}()

	reviewBaselines := make(map[string]*models.Movie, len(inputs.Results))
	for filePath, fileResult := range inputs.Results {
		if fileResult != nil {
			reviewBaselines[filePath] = fileResult.Movie.Clone()
		}
	}
	inputs.ReviewBaselines = reviewBaselines
	inputs.PersistedMovies = refreshApplyMovieIdentity(ctx, inputs.MovieRepo, inputs.Results)

	excludedSnapshot := make(map[string]bool, len(inputs.Results))
	for filePath := range inputs.Results {
		excludedSnapshot[filePath] = inputs.Excluded[filePath]
	}

	// Build the filtered list of files to apply. inputs.Results is a frozen
	// snapshot of result state at apply start time. This is intentional:
	// apply operates on scrape-time state, and mutations (e.g., rescrape,
	// exclusion) during apply go through the live tracker via inputs.Updater
	// but do not affect which files this apply iteration processes. This
	// prevents concurrent-modification bugs during iteration.
	retryPaths := make(map[string]struct{}, len(cfg.RetryFilePaths))
	for _, filePath := range cfg.RetryFilePaths {
		retryPaths[filePath] = struct{}{}
	}
	blockedCollisions := map[string]bool{}
	blockedReasons := map[string]string{}
	blockedErrorCode := models.FileErrorCodeCreditConflict
	if inputs.CollisionRepo != nil {
		movieIDs := make([]string, 0, len(inputs.Results))
		seen := make(map[string]bool, len(inputs.Results))
		for _, fileResult := range inputs.Results {
			if fileResult.Movie == nil || fileResult.Movie.ContentID == "" || seen[fileResult.Movie.ContentID] {
				continue
			}
			seen[fileResult.Movie.ContentID] = true
			movieIDs = append(movieIDs, fileResult.Movie.ContentID)
		}
		counts, err := inputs.CollisionRepo.CountOpenByMovieBatch(ctx, movieIDs)
		if ctx.Err() != nil {
			inputs.Lifecycle.MarkCancelled()
			return
		}
		if err != nil {
			logging.Errorf("[Apply] collision gate lookup failed; failing closed for this run: %v", err)
			blockedErrorCode = models.FileErrorCodeCreditStatusUnavailable
			for filePath, fileResult := range inputs.Results {
				if fileResult.Movie != nil && fileResult.Movie.ContentID != "" {
					logging.Infof("[Apply] Collision gate unavailable: skipping %s (movie %s)", filePath, fileResult.Movie.ContentID)
					blockedCollisions[fileResult.Movie.ContentID] = true
					blockedReasons[fileResult.Movie.ContentID] = "apply blocked because credit collision status is unavailable"
				}
				_ = filePath
			}
		} else {
			for id, count := range counts {
				if count > 0 {
					blockedCollisions[id] = true
					blockedReasons[id] = "apply blocked by an open credit collision"
				}
			}
		}
		for _, fileResult := range inputs.Results {
			if fileResult.Movie != nil && blockedCollisions[fileResult.Movie.ContentID] {
				logging.Infof("[Apply] Collision gate: skipping movie %s: %s", fileResult.Movie.ContentID, blockedReasons[fileResult.Movie.ContentID])
			}
		}
	}

	items := make([]applyItem, 0, len(inputs.Results))
	collisionGateFailures := make(map[string]struct{})
	for filePath, fileResult := range inputs.Results {
		_, retryFailed := retryPaths[filePath]
		if fileResult.Movie == nil {
			continue
		}
		if len(retryPaths) > 0 {
			if !retryFailed || (fileResult.Status != models.JobStatusFailed && fileResult.Status != models.JobStatusCompleted) {
				continue
			}
		} else if fileResult.Status != models.JobStatusCompleted {
			continue
		}
		if excludedSnapshot[filePath] {
			logging.Infof("Skipping excluded file: %s", filePath)
			continue
		}
		if blockedCollisions[fileResult.Movie.ContentID] {
			markCollisionGateFailure(inputs, cfg, filePath, fileResult, blockedReasons[fileResult.Movie.ContentID], blockedErrorCode)
			collisionGateFailures[filePath] = struct{}{}
			continue
		}
		items = append(items, applyItem{
			filePath:   filePath,
			fileResult: fileResult,
			movie:      fileResult.Movie,
		})
	}
	if len(collisionGateFailures) > 0 && len(items) == 0 {
		if cfg.OnPhaseComplete != nil {
			cfg.OnPhaseComplete(0, len(collisionGateFailures))
		}
		if blockedErrorCode == models.FileErrorCodeCreditConflict {
			// Confirmed collisions are per-file failures, as in a mixed
			// batch. Keep the completed scrape retryable after resolution.
			inputs.Lifecycle.MarkCompleted()
		} else {
			// An unavailable lookup proves no collision state. Preserve
			// the existing run-level failure and fail closed.
			inputs.Lifecycle.MarkFailed()
		}
		return
	}

	// Apply workers are intentionally concurrent, so slice order alone cannot
	// choose a shared-destination owner. Sort once and prime the downloader
	// claims before any goroutine starts; the first file path owns each folded
	// movie key, while failed owners still release the claim for retry.
	sort.Slice(items, func(i, j int) bool { return items[i].filePath < items[j].filePath })
	total := len(items)
	var processed int64
	inputs.Dedup = &sync.Map{}
	// One intra-batch duplicate preflight registry per apply run (#224 phase
	// E): every file's plan registers its proven-equal canonical destination
	// key so same-batch target collisions surface as plan conflicts — or, when
	// overwrite is authorized, as persisted per-file warnings. Dry runs
	// construct the non-probing variant so key derivation never writes probe
	// artifacts (#240 finding B).
	cfg.OrganizeOptions.DuplicateTracker = organizer.NewDuplicateTracker(cfg.DryRun)
	// Prepare every item's ApplyCmd ONCE, in sorted order, before fan-out
	// (#240 finding A): priming and execution share identical commands, and
	// PreApply hooks keep their once-per-file contract. Each build runs under
	// its own per-file execution boundary (codex r2 P2) — a hook blocking on
	// the raw batch context could otherwise stall the entire priming pass,
	// and a panicking hook could abort it.
	prepared := make(map[string]*preparedApplyFile, len(items))
	for _, item := range items {
		prepared[item.filePath] = prepareApplyItem(ctx, item, inputs, cfg)
	}
	primeDuplicateClaims(ctx, wf, cfg.OrganizeOptions.DuplicateTracker, items, prepared, inputs, cfg)
	// codex P2 (PR #241 F1): primed stationary residents own PENDING parked
	// claims terminal-gated on their own workers, so an observing mover
	// blocks until its resident validates. Parallel workers absorb that
	// wait; a MaxWorkers=1 run with a mover sorted AHEAD of its resident
	// would deadlock on the still-pending key, so stationary items lead the
	// fan-out (stable within each class — mover-vs-mover sorted ownership
	// from priming is untouched, and multi-worker outcomes are unchanged:
	// residents simply finish validating sooner). Items without a primed
	// parked claim keep their sorted place.
	if len(items) > 1 {
		ordered := make([]applyItem, 0, len(items))
		for _, item := range items {
			if prepared[item.filePath].stationary {
				ordered = append(ordered, item)
			}
		}
		for _, item := range items {
			if !prepared[item.filePath].stationary {
				ordered = append(ordered, item)
			}
		}
		items = ordered
	}
	owners := make(map[string]string, len(items))
	for _, item := range items {
		prep := prepared[item.filePath]
		if !prep.execute || prep.hookOutcome != nil {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(prep.cmd.DedupLogicalKey))
		if key != "" {
			if _, exists := owners[key]; !exists {
				owners[key] = item.filePath
			}
		}
	}
	downloader.PrimeDownloadOwners(inputs.Dedup, owners)
	artifactOwners := make(map[string][]string)
	for _, item := range items {
		artifactOwners[artifactMovieKey(item)] = append(artifactOwners[artifactMovieKey(item)], item.filePath)
	}
	artifactCoordinators := make(map[string]*workflow.SharedArtifactCoordinator, len(artifactOwners))
	for movieKey, owners := range artifactOwners {
		artifactCoordinators[movieKey] = workflow.NewSharedArtifactCoordinator(owners)
	}
	for _, item := range items {
		prepared[item.filePath].cmd.ArtifactCoordinator = artifactCoordinators[artifactMovieKey(item)]
		prepared[item.filePath].cmd.ArtifactOwnerKey = item.filePath
	}
	outcomes := fanout.BoundedFanOut(ctx, inputs.Concurrency.MaxWorkers, items,
		func(egCtx context.Context, item applyItem) applyFileOutcome {
			coordinator := prepared[item.filePath].cmd.ArtifactCoordinator
			defer coordinator.Done(item.filePath)
			outcome := applyFile(egCtx, wf, item.filePath, item.fileResult, item.movie, prepared[item.filePath], inputs, cfg)
			// Report per-file progress so the frontend bar advances 0→100 across
			// files instead of jumping straight to 100 on OnPhaseComplete. A file
			// counts as processed whether it succeeded or failed — the bar tracks
			// throughput, not success rate (per-file success/failure is surfaced
			// separately via OnPhaseComplete + the controller's polling fallback).
			// This closure runs once per item, so total (= len(items)) is always > 0
			// here; the total<=0 case is handled at the broadcast boundary by
			// organizeProgressPercent and is unreachable from this call site.
			if cfg.OnFileProgress != nil {
				done := int(atomic.AddInt64(&processed, 1))
				cfg.OnFileProgress(done, total)
			}
			return outcome
		},
	)

	if err := ctx.Err(); err != nil {
		var org, fail int64
		trackApplyResults(inputs, outcomes, &org, &fail)
		inputs.Lifecycle.MarkCancelled()
		return
	}

	var organized int64
	var failed int64
	trackApplyResults(inputs, outcomes, &organized, &failed)

	orgCount := atomic.LoadInt64(&organized)
	// A normal apply intentionally skips failures produced by the scrape phase;
	// those rows have no eligible apply outcome and must not prevent successful
	// files from reaching Organized. A subset retry, however, must retain any
	// failed rows that were not selected, so it stays Completed until all
	// remaining failures are retried.
	failCount := atomic.LoadInt64(&failed)
	if len(cfg.RetryFilePaths) > 0 {
		failCount = countRemainingApplyFailures(inputs, outcomes)
		for filePath := range collisionGateFailures {
			if result := inputs.Results[filePath]; result == nil || result.Status != models.JobStatusFailed {
				failCount++
			}
		}
	} else {
		failCount += int64(len(collisionGateFailures))
	}

	// Broadcast the final organization_completed / update_completed WebSocket
	// message BEFORE MarkOrganized / MarkCompleted so frontend clients
	// watching for that status (organize-controller.handleWebSocketMessage)
	// can finalize the apply flow in real time. Mirrors main's
	// process_organize.go which called broadcastProgress inline at end of
	// organize. API layer wires the hook via ApplyPhaseConfig.OnPhaseComplete.
	if cfg.OnPhaseComplete != nil {
		cfg.OnPhaseComplete(int(orgCount), int(failCount))
	}

	if failCount == 0 && orgCount > 0 && !cfg.OrganizeOptions.Skip {
		inputs.Lifecycle.MarkOrganized()
	} else {
		inputs.Lifecycle.MarkCompleted()
	}
}

// retryWritebackClearedFailure confirms a successful retry actually cleared
// the live result's failed status. The frozen apply input cannot prove that:
// identity and promote-witness fences, or a write error, may skip write-back
// while interpretApplyResult still reports the workflow success.
func retryWritebackClearedFailure(inputs applyPhaseInputs, outcome applyFileOutcome) bool {
	reader, ok := inputs.Updater.(interface {
		GetMovieResult(string) (*resultstore.MovieResult, error)
	})
	if !ok {
		return false
	}
	current, err := reader.GetMovieResult(outcome.FilePath)
	return err == nil && current != nil && current.Status == models.JobStatusCompleted &&
		(inputs.ApplyRetryFailurePending == nil || !inputs.ApplyRetryFailurePending(outcome.FilePath, current))
}

// countRemainingApplyFailures returns the failures that remain after this apply
// attempt. The apply input is a frozen snapshot, so a subset retry must remove
// only paths that succeeded in this attempt while retaining eligible failures
// that were not selected. Scrape failures without a movie cannot produce an
// apply outcome and must not keep a successful retry from reaching Organized.
func countRemainingApplyFailures(inputs applyPhaseInputs, outcomes []applyFileOutcome) int64 {
	failedPaths := make(map[string]struct{})
	for filePath, result := range inputs.Results {
		if result != nil && result.Movie != nil && !inputs.Excluded[filePath] && result.Status == models.JobStatusFailed {
			failedPaths[filePath] = struct{}{}
		}
	}
	for _, outcome := range outcomes {
		if outcome.Success && retryWritebackClearedFailure(inputs, outcome) {
			delete(failedPaths, outcome.FilePath)
		}
		if outcome.Failed || outcome.Panic {
			failedPaths[outcome.FilePath] = struct{}{}
		}
	}
	return int64(len(failedPaths))
}

// trackApplyResults processes collected applyFileOutcomes: increments counters
// for organized/failed. The actual Updater/Broadcaster calls are already done
// inside applyFile; this function only handles the aggregate counters.
func trackApplyResults(inputs applyPhaseInputs, outcomes []applyFileOutcome, organized *int64, failed *int64) {
	for _, o := range outcomes {
		if o.Success {
			atomic.AddInt64(organized, 1)
		}
		if o.Failed || o.Panic {
			atomic.AddInt64(failed, 1)
		}
		if o.Panic && !o.Cancelled && !inputs.OrganizeSkipped {
			auditOrganizePanic(inputs, o)
		}
	}
}
