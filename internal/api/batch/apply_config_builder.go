package batch

import (
	"fmt"
	"path/filepath"
	"sync/atomic"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/videocollision"
	"github.com/javinizer/javinizer-go/internal/websocket"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

func applyOutputPolicy(opts *worker.ApplyPhaseConfig, output applyplan.Projection) {
	opts.GenerateNFO = !output.SkipNFO
	opts.ForceNFO = output.ForceNFO
	opts.Download = !output.SkipDownload
	opts.OverwriteExistingMedia = output.OverwriteExistingMedia
}

func resolveOutputMode(output applyplan.Projection, defaultMode, linkMode string) (*workflow.ResolvedSeamStrings, error) {
	mode := string(output.OperationMode)
	if mode == "" {
		mode = defaultMode
	}
	return workflow.ResolveSeamStrings(workflow.SeamStringsInput{OperationMode: mode, LinkMode: linkMode})
}

// resolveOrganizeApplyConfig takes a parsed OrganizeRequest and returns
// the fully-validated ApplyPhaseConfig. Handlers become thin:
// parse request → call builder → launch. Builder is testable without gin.
func resolveOrganizeApplyConfig(
	snap *core.RuntimeSnapshot,
	job worker.BatchJobInterface,
	req contracts.OrganizeRequest,
) (worker.ApplyPhaseConfig, error) {
	deps := snap.RT().Deps()
	apiCfg := snap.APIConfig()
	batchCfg := apiCfg.BatchConfig()
	secCfg := apiCfg.SecurityConfig()
	output := applyplan.Projection{
		OperationMode: operationmode.OperationMode(req.OperationMode), Destination: req.Destination,
		SkipNFO: req.SkipNFO, SkipDownload: req.SkipDownload,
	}
	videoPolicy := req.VideoCollisionPolicy
	decisions := req.VideoCollisionDecisions
	if req.Overrides != nil {
		if req.Overrides.VideoCollisionPolicy != nil {
			if req.VideoCollisionPolicy != "" && req.VideoCollisionPolicy != *req.Overrides.VideoCollisionPolicy {
				return worker.ApplyPhaseConfig{}, fmt.Errorf("contradictory video_collision_policy")
			}
			videoPolicy = *req.Overrides.VideoCollisionPolicy
		}
		if len(req.Overrides.VideoCollisionDecisions) > 0 {
			if len(decisions) > 0 {
				return worker.ApplyPhaseConfig{}, fmt.Errorf("video collision decisions must be supplied once")
			}
			decisions = req.Overrides.VideoCollisionDecisions
		}
	}
	jobStatus := job.GetStatus()
	planAware := jobStatus != nil && jobStatus.ApplyPlan != nil
	if planAware {
		plan := jobStatus.ApplyPlan
		if plan.VideoOperation == applyplan.VideoOperationLeaveInPlace {
			return worker.ApplyPhaseConfig{}, ErrApplyEndpointConflict
		}
		overrides, err := reviewOverridesForOrganize(req)
		if err != nil {
			return worker.ApplyPhaseConfig{}, err
		}
		effective, err := effectiveFromOverrides(plan, overrides)
		if err != nil {
			return worker.ApplyPhaseConfig{}, err
		}
		output = *effective
		if videoPolicy == "" {
			videoPolicy = output.VideoCollisionPolicy
		}
	}
	videoPolicy, policyErr := videocollision.Normalize(videoPolicy)
	if policyErr != nil {
		return worker.ApplyPhaseConfig{}, policyErr
	}
	for source, decision := range decisions {
		if _, err := videocollision.Normalize(decision.Policy); err != nil {
			return worker.ApplyPhaseConfig{}, err
		}
		if source != filepath.Clean(decision.Source) || decision.Destination == "" {
			return worker.ApplyPhaseConfig{}, fmt.Errorf("invalid video collision decision path")
		}
	}
	resolved, seamErr := resolveOutputMode(output, batchCfg.OperationMode, req.LinkMode)
	if seamErr != nil {
		return worker.ApplyPhaseConfig{}, seamErr
	}
	effectiveMode := resolved.OperationMode
	destination := output.Destination
	if effectiveMode == operationmode.OperationModePreview {
		return worker.ApplyPhaseConfig{}, ErrPreviewModeNotAllowed
	}
	if effectiveMode == operationmode.OperationModeOrganize {
		if destination == "" {
			return worker.ApplyPhaseConfig{}, fmt.Errorf("destination is required for organize mode")
		}
		if !isDirAllowed(deps.GetFs(), destination, secCfg) {
			return worker.ApplyPhaseConfig{}, ErrDirectoryAccessDenied
		}
	}
	logging.Infof("Organize job %s: copy_only=%v operation_mode=%q link_mode=%q destination=%q", job.GetID(), req.CopyOnly, resolved.OperationMode, req.LinkMode, destination)
	applyOpts := worker.ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{
			VideoCollisionPolicy:    videoPolicy,
			VideoCollisionDecisions: decisions,
			VideoCollisionScope:     job.GetID(),
			MoveFiles:               !req.CopyOnly,
			LinkMode:                resolved.LinkMode,
			ForceUpdate:             false,
			ForceRenameFile:         output.ForceRenameFile,
			Skip:                    !effectiveMode.RequiresOrganize(),
		},
		MergeOptions: workflow.MergeOptions{ForceOverwrite: true},
		Destination:  destination,
	}
	applyOpts.OrganizeOptions.VideoCollisionSelectedSources = map[string]bool{}
	if jobStatus != nil {
		for source := range jobStatus.Results {
			applyOpts.OrganizeOptions.VideoCollisionSelectedSources[filepath.Clean(source)] = true
		}
	}
	applyOutputPolicy(&applyOpts, output)
	applyOpts.RetryFilePaths = append([]string(nil), req.RetryFilePaths...)
	applyOpts.ExpectedApplyGeneration = req.ExpectedApplyGeneration
	if jobStatus != nil {
		generation := jobStatus.ApplyGeneration
		applyOpts.OrganizeOptions.VideoCollisionGeneration = generation
		if applyOpts.ExpectedApplyGeneration == nil {
			applyOpts.ExpectedApplyGeneration = &generation
		}
	}
	applyOpts.OperationModeOverride = resolved.OperationMode
	sink := newOrganizeBroadcastSink(snap.RT())
	applyGenerationRef := wireApplyProgressCallbacks(&applyOpts, job, false, sink)
	skippedCount := new(atomic.Int64)
	complete := applyOpts.OnPhaseComplete
	applyOpts.OnPhaseComplete = func(organized, failed int) {
		skipped := int(skippedCount.Load())
		if skipped == 0 {
			complete(organized, failed)
			return
		}
		sink(stampJobCountsForApply(&websocket.ProgressMessage{JobID: job.GetID(), Status: websocket.ProgressStatusOrganizeCompleted, Progress: 100, Message: fmt.Sprintf("Applied %d files, %d skipped, %d failed", organized-skipped, skipped, failed), MessageCode: "BATCH_COMPLETED_WITH_SKIPS", MessageArgs: map[string]any{"count": organized - skipped, "skipped": skipped, "failed": failed}}, job, applyGenerationRef))
	}
	applyOpts.OnFileSkipped = func(filePath string) {
		skippedCount.Add(1)
		sink(stampJobCountsForApply(&websocket.ProgressMessage{JobID: job.GetID(), FilePath: filePath, Status: websocket.ProgressStatus("skipped"), Progress: 100}, job, applyGenerationRef))
	}

	return applyOpts, nil
}

// resolveUpdateApplyConfig takes a parsed UpdateRequest and returns
// the fully-validated ApplyPhaseConfig. Handlers become thin:
// parse request → call builder → launch. Builder is testable without gin.
func resolveUpdateApplyConfig(
	snap *core.RuntimeSnapshot,
	job worker.BatchJobInterface,
	req contracts.UpdateRequest,
) (worker.ApplyPhaseConfig, error) {
	var applyOpts worker.ApplyPhaseConfig
	status := job.GetStatus()
	if status != nil && status.ApplyPlan != nil {
		if status.ApplyPlan.VideoOperation != applyplan.VideoOperationLeaveInPlace {
			return worker.ApplyPhaseConfig{}, ErrApplyEndpointConflict
		}
		overrides, err := reviewOverridesForUpdate(req)
		if err != nil {
			return worker.ApplyPhaseConfig{}, err
		}
		effective, err := effectiveFromOverrides(status.ApplyPlan, overrides)
		if err != nil {
			return worker.ApplyPhaseConfig{}, err
		}
		mergeOpts := legacyMergeOptions(effective.Plan)
		mergeOpts.ForceOverwrite = effective.MergeOverride == applyplan.MergeOverrideForceOverwrite
		mergeOpts.PreserveNFO = effective.MergeOverride == applyplan.MergeOverridePreserveNFO
		applyOpts = worker.ApplyPhaseConfig{
			OrganizeOptions: workflow.OrganizeOptions{Skip: true},
			MergeOptions:    mergeOpts,
		}
		applyOutputPolicy(&applyOpts, *effective)
	} else {
		preset := req.Preset
		scalarStrategy := req.ScalarStrategy
		arrayStrategy := req.ArrayStrategy
		forceOverwrite := req.ForceOverwrite
		preserveNFO := req.PreserveNFO
		skipNFO := req.SkipNFO
		skipDownload := req.SkipDownload
		overwriteExistingMedia := req.OverwriteExistingMedia
		overrides, mergeErr := reviewOverridesForUpdate(req)
		if mergeErr != nil {
			return worker.ApplyPhaseConfig{}, mergeErr
		}
		if overrides.Preset != nil {
			preset = *overrides.Preset
		}
		if overrides.ScalarStrategy != nil {
			scalarStrategy = *overrides.ScalarStrategy
		}
		if overrides.ArrayStrategy != nil {
			arrayStrategy = *overrides.ArrayStrategy
		}
		if overrides.ForceOverwrite != nil {
			forceOverwrite = *overrides.ForceOverwrite
		}
		if overrides.PreserveNFO != nil {
			preserveNFO = *overrides.PreserveNFO
		}
		if overrides.SkipNFO != nil {
			skipNFO = *overrides.SkipNFO
		}
		if overrides.SkipDownload != nil {
			skipDownload = *overrides.SkipDownload
		}
		if overrides.OverwriteExistingMedia != nil {
			overwriteExistingMedia = *overrides.OverwriteExistingMedia
		}
		if forceOverwrite && preserveNFO {
			return worker.ApplyPhaseConfig{}, fmt.Errorf("force_overwrite and preserve_nfo cannot both be true")
		}
		if skipDownload && overwriteExistingMedia {
			return worker.ApplyPhaseConfig{}, fmt.Errorf("skip_download and overwrite_existing_media cannot both be true")
		}
		resolvedUpdate, seamErr := workflow.ResolveSeamStrings(workflow.SeamStringsInput{
			Preset: preset, ScalarStrategy: scalarStrategy, ArrayStrategy: arrayStrategy,
		})
		if seamErr != nil {
			return worker.ApplyPhaseConfig{}, seamErr
		}
		applyOpts = worker.ApplyPhaseConfig{
			OrganizeOptions: workflow.OrganizeOptions{Skip: true},
			MergeOptions: workflow.MergeOptions{
				ForceOverwrite: forceOverwrite,
				PreserveNFO:    preserveNFO,
				ScalarStrategy: resolvedUpdate.ScalarStrategy,
				ArrayStrategy:  resolvedUpdate.ArrayStrategy,
			},
		}
		applyOpts.GenerateNFO = !skipNFO
		applyOpts.Download = !skipDownload
		applyOpts.OverwriteExistingMedia = overwriteExistingMedia
	}
	applyOpts.RetryFilePaths = append([]string(nil), req.RetryFilePaths...)
	applyOpts.ExpectedApplyGeneration = req.ExpectedApplyGeneration
	wireApplyProgressCallbacks(&applyOpts, job, true /* isUpdate */, newOrganizeBroadcastSink(snap.RT()))

	return applyOpts, nil
}
