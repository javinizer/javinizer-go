package worker

import (
	"cmp"
	"context"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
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

const applyBudgetFloor = time.Duration(0)

var applyFailureWritebackTimeout = 5 * time.Second

type applyPhase struct{}

// NewApplyPhase returns the default ApplyPhase implementation.
func NewApplyPhase() ApplyPhase {
	return &applyPhase{}
}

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
	sendJobEvent(inputs.Broadcaster, inputs.JobID, fileResult.Movie.ID, jobEventPhaseApply, StepFailed, 0, reason, now)
	if cfg.OnFileFailed != nil {
		cfg.OnFileFailed(filePath, reason)
	}
}

func isTerminalLegacyCreditGateFailure(result *resultstore.MovieResult) bool {
	if result == nil || result.Status != models.JobStatusFailed || result.ErrorCode != "blocked" || result.Movie == nil ||
		result.Movie.ID == "" || result.Movie.ContentID == "" || result.FileMatchInfo.Path == "" ||
		result.EndedAt == nil || result.EndedAt.IsZero() {
		return false
	}
	return result.Error == "apply blocked by an open credit collision" || result.Error == "apply blocked because credit collision status is unavailable"
}

func clearPriorCreditGateError(current, baseline *resultstore.MovieResult) {
	if baseline == nil || current.ErrorCode != baseline.ErrorCode {
		return
	}
	switch current.ErrorCode {
	case models.FileErrorCodeCreditConflict, models.FileErrorCodeCreditStatusUnavailable:
		current.ErrorCode = ""
	case "blocked":
		if current.Status == baseline.Status && current.Error == baseline.Error && isTerminalLegacyCreditGateFailure(baseline) {
			current.ErrorCode = ""
		}
	}
}

func (p *applyPhase) Run(ctx context.Context, inputs applyPhaseInputs, cfg ApplyPhaseConfig) {
	wf := inputs.WF
	persister := inputs.persister
	cfg.OrganizeOptions.VideoCollisionSelectedSources = make(map[string]bool, len(inputs.Results))
	for source := range inputs.Results {
		cfg.OrganizeOptions.VideoCollisionSelectedSources[filepath.Clean(source)] = true
	}

	defer func() {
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

	excludedSnapshot := maps.Clone(inputs.Excluded)

	retryPaths := make(map[string]struct{}, len(cfg.RetryFilePaths))
	for _, filePath := range cfg.RetryFilePaths {
		retryPaths[filePath] = struct{}{}
	}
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
					blockedReasons[fileResult.Movie.ContentID] = "apply blocked because credit collision status is unavailable"
				}
			}
		} else {
			for id, count := range counts {
				if count > 0 {
					blockedReasons[id] = "apply blocked by an open credit collision"
				}
			}
		}
		for _, fileResult := range inputs.Results {
			if fileResult.Movie != nil {
				if reason, blocked := blockedReasons[fileResult.Movie.ContentID]; blocked {
					logging.Infof("[Apply] Collision gate: skipping movie %s: %s", fileResult.Movie.ContentID, reason)
				}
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
		if reason, blocked := blockedReasons[fileResult.Movie.ContentID]; blocked {
			markCollisionGateFailure(inputs, cfg, filePath, fileResult, reason, blockedErrorCode)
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
			inputs.Lifecycle.MarkCompleted()
		} else {
			inputs.Lifecycle.MarkFailed()
		}
		return
	}

	sort.Slice(items, func(i, j int) bool { return items[i].filePath < items[j].filePath })
	total := len(items)
	var processed int64
	inputs.Dedup = &sync.Map{}
	cfg.OrganizeOptions.DuplicateTracker = organizer.NewDuplicateTracker(cfg.DryRun)
	prepared := make(map[string]*preparedApplyFile, len(items))
	for _, item := range items {
		prepared[item.filePath] = prepareApplyItem(ctx, item, inputs, cfg)
	}
	primeDuplicateClaims(ctx, wf, cfg.OrganizeOptions.DuplicateTracker, items, prepared, inputs, cfg)
	if len(items) > 1 {
		rank := func(stationary bool) int {
			if stationary {
				return 0
			}
			return 1
		}
		slices.SortStableFunc(items, func(a, b applyItem) int {
			return cmp.Compare(rank(prepared[a.filePath].stationary), rank(prepared[b.filePath].stationary))
		})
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

	if cfg.OnPhaseComplete != nil {
		cfg.OnPhaseComplete(int(orgCount), int(failCount))
	}

	if failCount == 0 && orgCount > 0 && !cfg.OrganizeOptions.Skip {
		inputs.Lifecycle.MarkOrganized()
	} else {
		inputs.Lifecycle.MarkCompleted()
	}
}

func retryWritebackClearedFailure(inputs applyPhaseInputs, outcome applyFileOutcome) bool {
	if inputs.Updater == nil {
		return false
	}
	current, err := inputs.Updater.GetMovieResult(outcome.FilePath)
	return err == nil && current != nil && current.Status == models.JobStatusCompleted &&
		(inputs.ApplyRetryFailurePending == nil || !inputs.ApplyRetryFailurePending(outcome.FilePath, current))
}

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
