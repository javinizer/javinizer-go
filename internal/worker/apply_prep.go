package worker

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

type applyItem struct {
	filePath   string
	fileResult *resultstore.MovieResult
	movie      *models.Movie
}

func artifactMovieKey(item applyItem) string {
	if item.movie != nil && item.movie.ContentID != "" {
		return item.movie.ContentID
	}
	if item.fileResult != nil && item.fileResult.FileMatchInfo.MovieID != "" {
		return item.fileResult.FileMatchInfo.MovieID
	}
	return item.filePath
}

type preparedApplyFile struct {
	cmd            workflow.ApplyCmd
	afc            *ApplyFileContext
	baseline       *models.Movie
	execute        bool
	hookElapsed    time.Duration
	primingElapsed time.Duration
	hookOutcome    *applyFileOutcome
	stationary     bool
}

func primeDuplicateClaims(ctx context.Context, wf workflow.WorkflowInterface, tracker *organizer.DuplicateTracker, items []applyItem, prepared map[string]*preparedApplyFile, inputs applyPhaseInputs, cfg ApplyPhaseConfig) {
	planner, ok := wf.(workflow.DuplicatePrimingPlanner)
	if !ok {
		return
	}
	primings := make([]organizer.DuplicatePriming, 0, len(items))
	for _, item := range items {
		p := prepared[item.filePath]
		if !p.execute {
			continue
		}
		primeCtx := ctx
		var primeBudget time.Duration
		var primeCancel context.CancelFunc
		if timeout := inputs.Concurrency.WorkerTimeout; timeout > 0 {
			primeBudget = timeout - p.hookElapsed
			if primeBudget < applyBudgetFloor {
				primeBudget = applyBudgetFloor
			}
			primeCtx, primeCancel = context.WithTimeout(ctx, primeBudget)
		}
		primingStart := time.Now()
		priming, recorded, err := planPrimingRecovered(ctx, primeCtx, planner, item, p.cmd, inputs, cfg, primeBudget)
		p.primingElapsed = time.Since(primingStart)
		if primeCancel != nil {
			primeCancel()
		}
		if recorded != nil {
			p.execute = false
			p.hookOutcome = recorded
			continue
		}
		if err != nil {
			logging.Warnf("[Apply] duplicate preflight planning skipped %s: %v", item.filePath, err)
			continue
		}
		p.stationary = !priming.WillMove && priming.TargetPath != ""
		primings = append(primings, priming)
	}
	tracker.PrimeBatch(primings)
}

func planPrimingRecovered(batchCtx, primeCtx context.Context, planner workflow.DuplicatePrimingPlanner, item applyItem, cmd workflow.ApplyCmd, inputs applyPhaseInputs, cfg ApplyPhaseConfig, primeBudget time.Duration) (priming organizer.DuplicatePriming, recorded *applyFileOutcome, err error) {
	outcome := applyFileOutcome{FilePath: item.filePath, MovieID: item.movie.ID, DryRun: cfg.DryRun}
	rc := applyRecoveryContext(inputs, item.filePath, item.fileResult, item.movie.ID, time.Now())
	defer func() {
		if outcome.Panic || outcome.Failed {
			recorded = &outcome
		}
	}()
	defer withFileRecovery(rc, &outcome)()
	priming, err = planner.PlanDuplicatePriming(primeCtx, cmd)
	if err != nil && primeBudget > 0 && errors.Is(primeCtx.Err(), context.DeadlineExceeded) && batchCtx.Err() == nil {
		recordPrimingTimeout(rc, &outcome, primeBudget)
	}
	return priming, nil, err
}

func recordPrimingTimeout(rc recoveryContext, outcome *applyFileOutcome, primeBudget time.Duration) {
	msg := fmt.Sprintf("duplicate preflight planning timed out after %v", primeBudget)
	logging.Warnf("[Apply] %s (%s skips priming; the batch continues)", msg, rc.filePath)
	publishRecoveryFailure(rc, msg)
	outcome.Failed = true
	outcome.ErrorMsg = msg
}

func prepareApplyItem(ctx context.Context, item applyItem, inputs applyPhaseInputs, cfg ApplyPhaseConfig) (prepared *preparedApplyFile) {
	prepared = &preparedApplyFile{baseline: item.movie.Clone()}
	if timeout := inputs.Concurrency.WorkerTimeout; timeout > 0 {
		hookCtx, hookCancel := context.WithTimeout(ctx, timeout)
		defer hookCancel()
		ctx = hookCtx
	}

	outcome := applyFileOutcome{FilePath: item.filePath, MovieID: item.movie.ID, DryRun: cfg.DryRun}
	rc := applyRecoveryContext(inputs, item.filePath, item.fileResult, item.movie.ID, time.Now())
	defer func() {
		if outcome.Panic {
			prepared.execute = false
			prepared.hookOutcome = &outcome
		}
	}()
	defer withFileRecovery(rc, &outcome)()

	prepareStart := time.Now()
	prepared.cmd, prepared.afc, prepared.execute = buildApplyCmd(item.filePath, item.movie, item.fileResult, inputs, cfg, ctx)
	prepared.hookElapsed = time.Since(prepareStart)
	return prepared
}

func buildApplyCmd(
	filePath string,
	movie *models.Movie,
	fileResult *resultstore.MovieResult,
	inputs applyPhaseInputs,
	cfg ApplyPhaseConfig,
	ctx context.Context,
) (workflow.ApplyCmd, *ApplyFileContext, bool) {
	sourceDir := filepath.Dir(filePath)
	match := fileResult.FileMatchInfo
	match.MovieID = movie.ID

	destPath := cfg.Destination
	if destPath == "" {
		destPath = inputs.Destination
	}
	if destPath == "" {
		if mode := cfg.OperationModeOverride; mode != "" && mode.RequiresOrganize() {
			destPath = sourceDir
		} else if cfg.OrganizeOptions.Skip {
			destPath = sourceDir
		}
	}

	publicationFence := inputs.PublicationFence
	if publicationFence == nil && inputs.MovieRepo != nil {
		publicationFence, _ = inputs.MovieRepo.(database.ApplyPublicationFencer)
	}

	applyCmd := workflow.ApplyCmd{
		Movie:                  movie,
		PublicationFence:       publicationFence,
		PersistedMovie:         inputs.PersistedMovies[strings.TrimSpace(movie.ContentID)],
		Match:                  match,
		DestPath:               destPath,
		DryRun:                 cfg.DryRun,
		Organize:               cfg.OrganizeOptions,
		Merge:                  cfg.MergeOptions,
		Download:               cfg.Download,
		DisplayTitleSrc:        movie,
		DownloadExtrafanart:    cfg.DownloadExtrafanart,
		OverwriteExistingMedia: cfg.OverwriteExistingMedia,
		Dedup:                  inputs.Dedup,
		DedupOwnerKey:          filePath,
		DedupLogicalKey:        strings.ToLower(strings.TrimSpace(movie.ID)),
		OperationMode:          cfg.OperationModeOverride,
	}

	applyCmd.Organize.VideoCollisionScope = string(inputs.JobID)
	applyCmd.GenerateNFO = cfg.GenerateNFO && (inputs.NFOEnabled || cfg.ForceNFO)

	afc := &ApplyFileContext{
		FilePath:              filePath,
		Movie:                 movie,
		MovieResult:           fileResult,
		reviewBaseline:        inputs.ReviewBaselines[filePath],
		PublicationGeneration: movie.RenderGeneration,
		PersistedMovie:        applyCmd.PersistedMovie,
		Match:                 match,
		Destination:           destPath,
	}

	if cfg.PreApplyFunc != nil {
		if err := cfg.PreApplyFunc(ctx, afc); err != nil {
			logging.Warnf("PreApply hook skipped %s: %v", filePath, err)
			return applyCmd, afc, false
		}
		applyCmd.Movie = afc.Movie
		applyCmd.Match = afc.Match
		applyCmd.DestPath = afc.Destination
		applyCmd.DedupLogicalKey = strings.ToLower(strings.TrimSpace(afc.Movie.ID))
	}

	return applyCmd, afc, true
}
