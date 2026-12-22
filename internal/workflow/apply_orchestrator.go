package workflow

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/progress"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
)

type applyOrchestrator interface {
	Execute(ctx context.Context, cmd ApplyCmd) (*ApplyResult, error)
	planDuplicatePriming(ctx context.Context, cmd ApplyCmd) (organizer.DuplicatePriming, error)
}

type applyOrchImpl struct {
	fs               afero.Fs
	organizer        organizer.OrganizerInterface
	downloader       downloader.DownloaderInterface
	nfoGen           nfo.GeneratorInterface
	applyCfg         ApplyConfig
	templateEngine   template.EngineInterface
	revertLog        RevertLog
	tagRepo          database.MovieTagRepositoryInterface
	logger           logging.Logger
	artifactPrepared func()
}

var _ applyOrchestrator = (*applyOrchImpl)(nil)

func newApplyOrchestrator(
	fs afero.Fs,
	org organizer.OrganizerInterface,
	dl downloader.DownloaderInterface,
	nfoGen nfo.GeneratorInterface,
	applyCfg ApplyConfig,
	templateEngine template.EngineInterface,
	revertLog RevertLog,
	tagRepo database.MovieTagRepositoryInterface,
	logger logging.Logger,
) *applyOrchImpl {
	return &applyOrchImpl{
		fs:             fs,
		organizer:      org,
		downloader:     dl,
		nfoGen:         nfoGen,
		applyCfg:       applyCfg,
		templateEngine: templateEngine,
		revertLog:      revertLog,
		tagRepo:        tagRepo,
		logger:         logger,
	}
}

type applyStep struct {
	name         string
	failMsg      string
	progressMsg  string
	progressPct  float64
	progressStep progress.ProgressStep
	execute      func() error
}

type onStepFailResult struct {
	result *ApplyResult
	err    error
}

func (o *applyOrchImpl) executeSteps(
	ctx context.Context,
	steps []applyStep,
	completed *stepCompletion,
	onStepFail func(stepName string, failMsg string, stepErr error, stepsSoFar stepCompletion) onStepFailResult,
	skipDownstream func() bool,
) (*ApplyResult, error) {
	for _, s := range steps {
		if skipDownstream != nil && skipDownstream() {
			break
		}
		if s.progressMsg != "" {
			progress.FromContext(ctx).Report(s.progressStep, s.progressPct, s.progressMsg)
		}
		if err := s.execute(); err != nil {
			fail := onStepFail(s.name, s.failMsg, err, *completed)
			return fail.result, fail.err
		}
	}

	return nil, nil
}

func (o *applyOrchImpl) Execute(ctx context.Context, cmd ApplyCmd) (*ApplyResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if o.fs == nil {
		return nil, fmt.Errorf("workflow not configured for apply operations (filesystem is nil)")
	}
	if cmd.Movie == nil {
		return nil, fmt.Errorf("movie is nil")
	}
	if cmd.ArtifactCoordinator != nil {
		defer cmd.ArtifactCoordinator.Done(cmd.ArtifactOwnerKey)
	}

	cmd = normalizeInPlaceLinkMode(cmd)
	if cmd.Organize.VideoCollisionPolicy != "" || len(cmd.Organize.VideoCollisionDecisions) > 0 {
		cmd.Organize.ForceUpdate = false
	}
	skipped, collisionErr := o.preflightVideoCollision(ctx, &cmd)
	if collisionErr != nil {
		cmd.Organize.DuplicateTracker.ReleaseAbandonedBy(cmd.Match.Path)
		opID, beginErr := o.beginRevertLog(ctx, cmd)
		result := &ApplyResult{Movie: cmd.Movie, OperationID: opID, FailedStep: string(progress.ProgressStepOrganize), PrePublication: true}
		if beginErr == nil && o.revertLog != nil && opID != "" {
			beginErr = o.completeFailedRevertLog(ctx, opID, result)
		}
		return result, fmt.Errorf("organization validation failed: %w", errors.Join(collisionErr, beginErr))
	}
	if skipped {
		cmd.Organize.DuplicateTracker.ReleaseAbandonedBy(cmd.Match.Path)
		return &ApplyResult{Movie: cmd.Movie, VideoOutcome: "skipped", PrePublication: true}, nil
	}

	var preflightMerge *nfo.MergeWithExistingResult
	if artifactFencer(cmd) == nil && o.nfoGen != nil {
		result := o.nfoGen.MergeWithExistingNFO(cmd.Movie, o.existingNFOMergeOptions(cmd.Match, cmd))
		if result.Err != nil {
			return &ApplyResult{Movie: cmd.Movie, FoundNFOPath: result.FoundNFOPath, FailedStep: "merge", PrePublication: true}, result.Err
		}
		preflightMerge = &result
	}

	opID, beginErr := o.beginRevertLog(ctx, cmd)
	if beginErr != nil {
		return &ApplyResult{
			Movie:       cmd.Movie,
			OperationID: opID,
			FailedStep:  "revert_begin",
		}, beginErr
	}

	artifact, stagedCmd, artifactErr := o.prepareArtifact(ctx, cmd)
	if artifactErr != nil {
		markArtifactDirty(cmd)
		if o.revertLog != nil && opID != "" {
			_ = o.completeFailedRevertLog(ctx, opID, &ApplyResult{Movie: cmd.Movie, OperationID: opID, PrePublication: true})
		}
		return &ApplyResult{Movie: cmd.Movie, OperationID: opID, FailedStep: "artifact_staging", PrePublication: true}, artifactErr
	}
	if artifact != nil {
		defer artifact.cleanup()
		cmd = stagedCmd
	}

	movie := cmd.Movie
	targetDir := cmd.DestPath

	var steps stepCompletion

	state := &applyPipelineState{
		movie:          movie,
		preflightMerge: preflightMerge,
		targetDir:      targetDir,
		finalDir:       targetDir,
		artifact:       artifact,
		operationID:    opID,
		organizeResult: nil,
		merged:         false,
		foundNFOPath:   "",
		downloadPaths:  nil,
		nfoPath:        "",
	}

	onStepFail := func(stepName string, failMsg string, stepErr error, stepsSoFar stepCompletion) onStepFailResult {
		prePub := artifact != nil || (stepName == string(progress.ProgressStepOrganize) && (state.organizeResult == nil || state.organizeResult.PrePublication))
		if artifact != nil {
			markArtifactDirty(artifact.original)
		}
		o.completeRevertLogWithState(ctx, opID, state, prePub)
		return onStepFailResult{
			result: &ApplyResult{
				OrganizeResult: state.organizeResult,
				Movie:          state.movie,
				DownloadPaths:  state.downloadPaths,
				NFOPath:        state.nfoPath,
				FoundNFOPath:   state.foundNFOPath,
				Merged:         state.merged,
				OperationID:    opID,
				Steps:          stepsSoFar,
				FailedStep:     stepName,
				PrePublication: prePub,
			},
			err: fmt.Errorf("%s failed: %w", failMsg, stepErr),
		}
	}

	var stepOrganize applyStep
	if !cmd.Organize.Skip && o.organizer != nil {
		stepOrganize = applyStep{
			name:         string(progress.ProgressStepOrganize),
			failMsg:      "organization",
			progressMsg:  "Planning organization...",
			progressPct:  0.3,
			progressStep: progress.ProgressStepOrganize,
			execute:      func() error { return o.stepOrganize(ctx, cmd, state, &steps) },
		}
	} else {
		stepOrganize = applyStep{
			name:    string(progress.ProgressStepOrganize),
			execute: func() error { return nil },
		}
	}

	stepMerge := applyStep{
		name:    "merge",
		failMsg: "merge",
		execute: func() error { return o.stepMerge(cmd, state, &steps) },
	}

	stepDisplayTitle := applyStep{
		name:    "display_title",
		failMsg: "display title",
		execute: func() error { return o.stepDisplayTitle(ctx, cmd, state, &steps) },
	}

	stepDownload := applyStep{
		name:         "download",
		failMsg:      "download",
		progressMsg:  "Downloading media...",
		progressPct:  0.5,
		progressStep: progress.ProgressStepDownload,
		execute:      func() error { return o.stepDownload(ctx, cmd, opID, state, &steps) },
	}

	stepNFO := applyStep{
		name:         "nfo_generation",
		failMsg:      "NFO generation",
		progressMsg:  "Generating NFO...",
		progressPct:  0.5,
		progressStep: progress.ProgressStepNFO,
		execute:      func() error { return o.stepNFO(ctx, cmd, state, &steps) },
	}

	pipelineSteps := []applyStep{
		stepOrganize,
		stepMerge,
		stepDisplayTitle,
		stepDownload,
		stepNFO,
	}

	dupGate := func() bool {
		return state.organizeResult != nil && state.organizeResult.DuplicateSkipped
	}

	failResult, failErr := o.executeSteps(ctx, pipelineSteps, &steps, onStepFail, dupGate)
	if failResult != nil {
		return failResult, failErr
	}

	if artifact != nil {
		if o.artifactPrepared != nil {
			o.artifactPrepared()
		}
		if err := artifact.publish(ctx, o, state, &steps); err != nil {
			err = artifact.refreshedVideoCollision(ctx, err)
			markArtifactDirty(artifact.original)
			prePublication := !artifact.sourceCleanupArmed && !artifact.residentSidecarMutation && (state.publicationRecovery == nil || !state.publicationRecovery.Unresolved) && (artifact.directoryMove == nil || artifact.directoryMove.currentDir == artifact.directoryMove.oldDir)
			reconcileErr := o.completeRevertLogWithStateErr(ctx, opID, state, prePublication)
			return &ApplyResult{
				OrganizeResult: state.organizeResult,
				Movie:          state.movie,
				DownloadPaths:  state.downloadPaths,
				NFOPath:        state.nfoPath,
				OperationID:    opID,
				Steps:          steps,
				FailedStep:     "artifact_publication",
				PrePublication: prePublication,
			}, fmt.Errorf("artifact publication failed: %w", errors.Join(err, reconcileErr))
		}
	}

	var recoveryWarning string
	var publicationFinalized bool
	if o.revertLog != nil && opID != "" {
		applyResult := &ApplyResult{
			PublicationFinalized: true,
			OrganizeResult:       state.organizeResult,
			Movie:                state.movie,
			DownloadPaths:        state.downloadPaths,
			NFOPath:              state.nfoPath,
			FoundNFOPath:         state.foundNFOPath,
			Merged:               state.merged,
			OperationID:          opID,
			Steps:                steps,
		}
		if completeErr := o.revertLog.Complete(ctx, opID, applyResult); completeErr != nil {
			publicationFinalized = errors.Is(completeErr, ErrBackupCleanupPending)
			if artifact != nil && artifact.residentPrimary && !errors.Is(completeErr, ErrBackupCleanupPending) {
				partial := *applyResult
				partial.PublicationFinalized = false
				partial.FailedStep = "revert_log_finalization"
				return &partial, fmt.Errorf("resident publication reconciliation failed: %w", completeErr)
			}
			recoveryWarning = "Files were updated, but backup cleanup or journal finalization was incomplete at completion. Do not reapply just to clear this warning: " + completeErr.Error()
			resolveLogger(o.logger).Warnf("[workflow] %s: %s", cmd.Movie.ID, recoveryWarning)
		} else {
			publicationFinalized = true
		}
	}

	videoOutcome := ""
	if state.organizeResult != nil && !cmd.Organize.Skip && !cmd.DryRun && !state.organizeResult.DuplicateSkipped {
		videoOutcome = "installed"
	}
	if artifact != nil && (artifact.residentPrimary || artifact.sameFilePrimary) {
		videoOutcome = videoCollisionKindSameFile
	} else if cmd.Organize.videoReviewTarget != "" {
		source := cmd.Match.Path
		if artifact != nil {
			source = artifact.sourcePath
		}
		if decision, ok := cmd.Organize.VideoCollisionDecisions[filepath.Clean(source)]; ok && decision.Policy == "replace" {
			videoOutcome = "replaced"
		}
	}
	progress.FromContext(ctx).Report(progress.ProgressStepApply, 1.0, "Completed")
	return &ApplyResult{
		RecoveryWarning:      recoveryWarning,
		PublicationFinalized: publicationFinalized,
		VideoOutcome:         videoOutcome,
		OrganizeResult:       state.organizeResult,
		Movie:                state.movie,
		DownloadPaths:        state.downloadPaths,
		NFOPath:              state.nfoPath,
		FoundNFOPath:         state.foundNFOPath,
		Merged:               state.merged,
		OperationID:          opID,
		Steps:                steps,
	}, nil
}

func (o *applyOrchImpl) planDuplicatePriming(ctx context.Context, cmd ApplyCmd) (organizer.DuplicatePriming, error) {
	if cmd.Organize.Skip || o.organizer == nil {
		return organizer.DuplicatePriming{}, nil
	}
	plan, err := o.organizer.PlanOrganize(ctx, organizer.OrganizeCmd{
		Match:           cmd.Match,
		Movie:           cmd.Movie,
		DestDir:         cmd.DestPath,
		ForceUpdate:     cmd.Organize.ForceUpdate,
		MoveFiles:       cmd.Organize.MoveFiles,
		LinkMode:        cmd.Organize.LinkMode,
		DryRun:          cmd.DryRun,
		OperationMode:   cmd.OperationMode,
		ForceRenameFile: cmd.Organize.ForceRenameFile,
	})
	if err != nil {
		return organizer.DuplicatePriming{}, err
	}
	if plan.TargetPath != "" && !o.organizer.PlanSourceExists(plan) {
		return organizer.DuplicatePriming{}, nil
	}
	if decision, ok := cmd.Organize.VideoCollisionDecisions[filepath.Clean(plan.SourcePath)]; ok && decision.Policy == "skip" && filepath.Clean(decision.Source) == filepath.Clean(plan.SourcePath) && filepath.Clean(decision.Destination) == filepath.Clean(plan.TargetPath) {
		return organizer.DuplicatePriming{}, nil
	}
	return organizer.DuplicatePriming{
		SourcePath: plan.SourcePath,
		TargetPath: plan.TargetPath,
		WillMove:   plan.WillMove,
	}, nil
}

func (o *applyOrchImpl) stepOrganize(ctx context.Context, cmd ApplyCmd, state *applyPipelineState, steps *stepCompletion) error {
	if o.organizer == nil {
		return fmt.Errorf("organize requires an organizer")
	}
	organizeCmd := organizer.OrganizeCmd{
		Match:            cmd.Match,
		Movie:            state.movie,
		DestDir:          cmd.DestPath,
		ForceUpdate:      cmd.Organize.ForceUpdate,
		MoveFiles:        cmd.Organize.MoveFiles,
		LinkMode:         cmd.Organize.LinkMode,
		DryRun:           cmd.DryRun,
		OperationMode:    cmd.OperationMode,
		ForceRenameFile:  cmd.Organize.ForceRenameFile,
		DuplicateTracker: cmd.Organize.DuplicateTracker,
	}
	if state.artifact != nil && state.artifact.videoStagingDeferred() {
		organizeToDestination := cmd.OperationMode == "" || cmd.OperationMode == operationmode.OperationModeOrganize
		if state.artifact.inPlace || organizeToDestination {
			organizeCmd.Match = state.artifact.original.Match
			organizeCmd.Match.Path = state.artifact.sourcePath
			organizeCmd.DestDir = state.artifact.finalRoot
		}
		plan, planErr := o.organizer.PlanOrganize(ctx, organizeCmd)
		if planErr != nil {
			return planErr
		}
		targetDir, targetPath := plan.TargetDir, plan.TargetPath
		if state.artifact.inPlace {
			if err := state.artifact.setInPlaceFinalRoot(plan.TargetDir); err != nil {
				return err
			}
			targetDir = state.artifact.root
			targetPath = filepath.Join(targetDir, filepath.Base(plan.TargetPath))
		} else if organizeToDestination {
			rel, relErr := filepath.Rel(state.artifact.finalRoot, plan.TargetDir)
			if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("planned artifact path escapes destination: %s", plan.TargetDir)
			}
			targetDir = filepath.Join(state.artifact.root, rel)
			targetPath = filepath.Join(targetDir, filepath.Base(plan.TargetPath))
		}
		state.organizeResult = &organizer.OrganizeResult{
			NewPath:    targetPath,
			FolderPath: targetDir,
			FileName:   filepath.Base(targetPath),
		}
		if state.organizeResult.FolderPath != "" {
			state.targetDir = state.organizeResult.FolderPath
			state.finalDir = state.organizeResult.FolderPath
		}
		steps.Organized = true
		return nil
	}
	if state.artifact != nil && state.artifact.inPlace {
		finalCmd := organizeCmd
		finalCmd.Match = state.artifact.original.Match
		finalCmd.Match.Path = state.artifact.sourcePath
		finalCmd.DestDir = state.artifact.original.DestPath
		plan, err := o.organizer.PlanOrganize(ctx, finalCmd)
		if err != nil {
			return err
		}
		if err := state.artifact.setInPlaceFinalRoot(plan.TargetDir); err != nil {
			return err
		}
		for _, conflict := range plan.Conflicts {
			if conflict.Kind == organizer.ConflictFile && filepath.Clean(conflict.Path) == filepath.Clean(plan.TargetPath) && state.artifact.reviewedPrimaryTarget(plan.TargetPath) {
				continue
			}
			return fmt.Errorf("in-place staged organize destination conflict: %s", conflict.Path)
		}
		organizeCmd.OperationMode = operationmode.OperationModeInPlaceNoRenameFolder
		organizeCmd.StagingFinalDir = state.artifact.finalRoot
	}
	var organizeErr error
	state.organizeResult, organizeErr = o.organizer.Organize(ctx, organizeCmd)
	if organizeErr != nil {
		return organizeErr
	}
	if state.organizeResult != nil && state.organizeResult.FolderPath != "" {
		state.targetDir = state.organizeResult.FolderPath
		state.finalDir = state.organizeResult.FolderPath
	}
	steps.Organized = true
	return nil
}

func (o *applyOrchImpl) stepMerge(cmd ApplyCmd, state *applyPipelineState, steps *stepCompletion) error {
	state.scrapedMediaURLs = snapshotScrapedMedia(cmd.Movie)
	if o.nfoGen == nil {
		steps.Merged = true
		return nil
	}
	var preBounds *models.CropBounds
	var preFull bool
	if state.movie != nil {
		preBounds = state.movie.Poster.PosterCropBounds
		preFull = state.movie.Poster.PosterCropSourceFull
	}
	mergeMatch := cmd.Match
	if state.artifact != nil {
		var matchErr error
		mergeMatch, matchErr = state.artifact.mergeMatch(state, mergeMatch)
		if matchErr != nil {
			return matchErr
		}
	}
	mergeRes := state.preflightMerge
	if mergeRes == nil {
		result := o.mergeExistingNFO(state.movie, mergeMatch, cmd)
		mergeRes = &result
	}
	if mergeRes.Err != nil {
		state.foundNFOPath = mergeRes.FoundNFOPath
		return mergeRes.Err
	}

	state.movie = mergeRes.Movie
	carryPosterCropAcrossMerge(state.movie, preBounds, preFull)
	state.merged = mergeRes.Merged
	state.foundNFOPath = mergeRes.FoundNFOPath
	steps.Merged = true
	return nil
}

func (o *applyOrchImpl) mergeExistingNFO(movie *models.Movie, match models.FileMatchInfo, cmd ApplyCmd) nfo.MergeWithExistingResult {
	return o.nfoGen.MergeWithExistingNFO(movie, o.existingNFOMergeOptions(match, cmd))
}

func (o *applyOrchImpl) existingNFOMergeOptions(match models.FileMatchInfo, cmd ApplyCmd) nfo.MergeWithExistingOptions {
	return nfo.MergeWithExistingOptions{
		Match: match, ForceOverwrite: cmd.Merge.ForceOverwrite, PreserveNFO: cmd.Merge.PreserveNFO,
		ScalarStrategy: cmd.Merge.ScalarStrategy, ArrayStrategy: cmd.Merge.ArrayStrategy,
		UseCreditedName: o.applyCfg.NFONameCfg.UseCreditedName,
	}
}

func carryPosterCropAcrossMerge(merged *models.Movie, preBounds *models.CropBounds, preFull bool) {
	if merged == nil {
		return
	}
	if preBounds != nil && preFull {
		b := *preBounds
		merged.Poster.PosterCropBounds = &b
		merged.Poster.PosterCropSourceFull = true
		return
	}
	merged.Poster.PosterCropBounds = nil
	merged.Poster.PosterCropSourceFull = false
}

func (o *applyOrchImpl) stepDisplayTitle(ctx context.Context, cmd ApplyCmd, state *applyPipelineState, steps *stepCompletion) error {
	if o.applyCfg.DisplayTitle != "" && o.templateEngine != nil {
		titleSrc := cmd.DisplayTitleSrc
		if titleSrc == nil {
			titleSrc = cmd.Movie
		}
		ApplyDisplayTitleFromSource(ctx, state.movie, titleSrc, o.applyCfg.DisplayTitle, o.templateEngine, o.applyCfg.NFONameCfg)
	} else {
		state.movie.DisplayTitle = state.movie.Title
	}
	steps.DisplayTitle = true
	return nil
}

func (o *applyOrchImpl) stepDownload(ctx context.Context, cmd ApplyCmd, opID OperationID, state *applyPipelineState, steps *stepCompletion) error {
	downloadEnabled := cmd.Download && !cmd.DryRun
	if !downloadEnabled || o.downloader == nil {
		return nil
	}
	var multipart *downloader.MultipartInfo
	if cmd.Match.IsMultiPart {
		multipart = &downloader.MultipartInfo{
			IsMultiPart: true,
			PartNumber:  cmd.Match.PartNumber,
			PartSuffix:  cmd.Match.PartSuffix,
		}
	}
	downloadMovie := state.movie
	if cmd.OverwriteExistingMedia {
		downloadMovie = state.movie.Clone()
		if state.scrapedMediaURLs != nil {
			downloadMovie = state.scrapedMediaURLs.overlay(downloadMovie)
		}
	}
	if rl, ok := o.revertLog.(*dbRevertLog); ok && opID != "" && state.finalDir != "" && state.artifact == nil {
		if sErr := rl.seedRoot(ctx, opID, state.finalDir); sErr != nil && cmd.OverwriteExistingMedia {
			return fmt.Errorf("discovery-root seed failed for overwrite run: %w", sErr)
		}
	}
	downloadCmd := downloader.DownloadCmd{
		Movie:                  downloadMovie,
		DestDir:                state.finalDir,
		Multipart:              multipart,
		DownloadExtrafanart:    cmd.DownloadExtrafanart,
		OverwriteExistingMedia: cmd.OverwriteExistingMedia,
		Dedup:                  cmd.Dedup,
		DedupOwnerKey:          cmd.DedupOwnerKey,
		DedupLogicalKey:        cmd.DedupLogicalKey,
	}
	if state.artifact == nil {
		downloadCmd.OperationID = opID
		downloadCmd.Recorder = replacementRecorder(o.revertLog)
	}
	outcome, dlErr := o.downloader.Download(ctx, downloadCmd)
	if dlErr != nil {
		if outcome != nil {
			state.downloadPaths = outcome.CreatedPaths
		}
		steps.Downloaded = false
		if errors.Is(dlErr, downloader.ErrPosterRecropRequired) {
			return fmt.Errorf("apply poster: %w", dlErr)
		}
		resolveLogger(o.logger).Warnf("[workflow] Download failed for %s: %v (continuing to NFO generation)", state.movie.ID, dlErr)
		return nil
	}
	state.downloadPaths = outcome.CreatedPaths
	steps.Downloaded = true
	for _, r := range outcome.Results {
		if r.Type == downloader.MediaTypePoster && r.Downloaded && !r.Skipped && r.Error == nil {
			steps.PosterVerified = true
			break
		}
	}
	return nil
}

func (o *applyOrchImpl) stepNFO(ctx context.Context, cmd ApplyCmd, state *applyPipelineState, steps *stepCompletion) error {
	if !cmd.GenerateNFO || cmd.DryRun || o.nfoGen == nil {
		return nil
	}
	partSuffix := ""
	if cmd.Match.IsMultiPart {
		partSuffix = cmd.Match.PartSuffix
	}

	var movieTags []string
	if o.tagRepo != nil {
		movieID := state.movie.ContentID
		if movieID == "" {
			movieID = state.movie.ID
		}
		tags, tagErr := o.tagRepo.GetTagsForMovie(ctx, movieID)
		if tagErr != nil {
			resolveLogger(o.logger).Warnf("[workflow] Failed to load tags for %s: %v", movieID, tagErr)
		} else {
			movieTags = tags
		}
	}

	nameCfg := o.applyCfg.NFONameCfg
	nameCfg.IsMultiPart = cmd.Match.IsMultiPart
	nameCfg.PartSuffix = partSuffix
	nameCfg.PartNumber = cmd.Match.PartNumber

	videoPath := cmd.Match.Path
	if state.artifact != nil && state.artifact.videoStagingDeferred() {
		videoPath = state.artifact.sourcePath
	} else if state.organizeResult != nil && state.organizeResult.NewPath != "" {
		videoPath = state.organizeResult.NewPath
	}

	resolvedPath, genErr := o.nfoGen.ResolveAndGenerate(ctx, state.movie, state.finalDir, nameCfg, videoPath, movieTags)
	if genErr != nil {
		return genErr
	}
	if resolvedPath != "" {
		state.nfoPath = resolvedPath
		steps.NFOGenerated = true
	}
	return nil
}

type applyPipelineState struct {
	preflightMerge      *nfo.MergeWithExistingResult
	publicationRecovery *models.PublicationRecovery

	movie            *models.Movie
	targetDir        string
	finalDir         string
	organizeResult   *organizer.OrganizeResult
	merged           bool
	foundNFOPath     string
	downloadPaths    []string
	nfoPath          string
	scrapedMediaURLs *scrapedMediaSnapshot
	artifact         *artifactStage
	operationID      OperationID
}

func (o *applyOrchImpl) completeRevertLogWithState(ctx context.Context, opID OperationID, state *applyPipelineState, prePublication bool) {
	if err := o.completeRevertLogWithStateErr(ctx, opID, state, prePublication); err != nil {
		resolveLogger(o.logger).Warnf("[workflow] RevertLog.CompleteFailed error for %s: %v", opID, err)
	}
}

func (o *applyOrchImpl) completeRevertLogWithStateErr(ctx context.Context, opID OperationID, state *applyPipelineState, prePublication bool) error {
	if o.revertLog == nil || opID == "" {
		return nil
	}
	partial := &ApplyResult{
		OrganizeResult: state.organizeResult,
		Movie:          state.movie,
		DownloadPaths:  state.downloadPaths,
		NFOPath:        state.nfoPath,
		FoundNFOPath:   state.foundNFOPath,
		Merged:         state.merged,
		OperationID:    opID,
		Steps:          stepCompletion{},
		PrePublication: prePublication,
	}
	partial.PublicationRecovery = state.publicationRecovery
	return o.completeFailedRevertLog(ctx, opID, partial)
}

const failedApplyReconcileTimeout = 30 * time.Second

func (o *applyOrchImpl) completeFailedRevertLog(ctx context.Context, opID OperationID, partial *ApplyResult) error {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), failedApplyReconcileTimeout)
	defer cancel()
	return o.revertLog.CompleteFailed(cleanupCtx, opID, partial)
}

func replacementRecorder(rl RevertLog) downloader.ReplacementRecorder {
	if _, ok := rl.(*dbRevertLog); !ok {
		return nil
	}
	return rl
}

func (o *applyOrchImpl) beginRevertLog(ctx context.Context, cmd ApplyCmd) (OperationID, error) {
	if o.revertLog == nil || cmd.DryRun {
		return "", nil
	}
	opID, beginErr := o.revertLog.Begin(ctx, cmd)
	if beginErr != nil {
		resolveLogger(o.logger).Errorf("[workflow] RevertLog.Begin failed for %s: %v — aborting before destructive steps", cmd.Movie.ID, beginErr)
		return opID, fmt.Errorf("revert log begin failed: %w", beginErr)
	}
	o.revertLog.CaptureSnapshot(ctx, opID, cmd)
	return opID, nil
}

type noOpApplyOrchestrator struct{}

var _ applyOrchestrator = (*noOpApplyOrchestrator)(nil)

func (noOpApplyOrchestrator) Execute(_ context.Context, _ ApplyCmd) (*ApplyResult, error) {
	return nil, fmt.Errorf("apply not configured")
}

func (noOpApplyOrchestrator) planDuplicatePriming(context.Context, ApplyCmd) (organizer.DuplicatePriming, error) {
	return organizer.DuplicatePriming{}, nil
}
