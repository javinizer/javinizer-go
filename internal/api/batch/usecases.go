package batch

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

// ListJobsInput holds the parameters for listing batch jobs.
type ListJobsInput struct {
	Limit  int
	Offset int
}

// ListJobsOutput holds the result of listing batch jobs.
type ListJobsOutput struct {
	Jobs  []contracts.BatchJobResponse
	Total int
}

// ListJobsUseCase retrieves a paginated list of batch jobs with operation counts.
func ListJobsUseCase(ctx context.Context, deps *core.APIDeps, input ListJobsInput) (*ListJobsOutput, error) {
	jobs, err := deps.GetJobRepo().List(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list jobs: %w", err)
	}

	total := len(jobs)

	if input.Offset < 0 {
		input.Offset = 0
	}
	if input.Limit < 0 {
		input.Limit = 0
	}
	if input.Offset > total {
		input.Offset = total
	}
	end := input.Offset
	if input.Limit > total-input.Offset {
		end = total
	} else {
		end += input.Limit
	}
	pagedJobs := jobs[input.Offset:end]

	jobIDs := make([]string, 0, len(pagedJobs))
	for _, job := range pagedJobs {
		jobIDs = append(jobIDs, job.ID)
	}

	var opCounts map[string]int64
	var revertedCounts map[string]int64
	var noopCounts map[string]int64

	if len(jobIDs) > 0 {
		opCounts, err = deps.GetBatchFileOpRepo().CountByBatchJobIDs(ctx, jobIDs)
		if err != nil {
			logging.Errorf("Failed to count operations: %v", err)
			return nil, fmt.Errorf("failed to retrieve operation counts")
		}
		revertedCounts, err = deps.GetBatchFileOpRepo().CountRevertedByBatchJobIDs(ctx, jobIDs)
		if err != nil {
			logging.Errorf("Failed to count reverted operations: %v", err)
			return nil, fmt.Errorf("failed to retrieve revert counts")
		}
		noopCounts, err = deps.GetBatchFileOpRepo().CountNoOpByBatchJobIDs(ctx, jobIDs)
		if err != nil {
			logging.Errorf("Failed to count noop operations: %v", err)
			return nil, fmt.Errorf("failed to retrieve noop counts")
		}
	} else {
		opCounts = make(map[string]int64)
		revertedCounts = make(map[string]int64)
		noopCounts = make(map[string]int64)
	}

	profileNames := make(map[string]string)
	profileLookupFailed := false
	needsProfileNames := false
	for _, job := range pagedJobs {
		if job.ProfileID != "" {
			needsProfileNames = true
			break
		}
	}
	if needsProfileNames && deps.Repos.ProfileRepo != nil {
		profiles, listErr := deps.Repos.ProfileRepo.List(ctx)
		if listErr != nil {
			logging.Warnf("Failed to list profiles for job list enrichment: %v", listErr)
			profileLookupFailed = true
		} else {
			for _, p := range profiles {
				profileNames[p.ID] = p.Name
			}
		}
	}

	response := contracts.BatchJobListResponse{
		Jobs:  make([]contracts.BatchJobResponse, 0, len(pagedJobs)),
		Total: total,
	}

	for _, job := range pagedJobs {
		results := parseAndConvertJobResults(&job, deps.GetFs())
		persisted, decodeErrs := jobpersist.Decode(&job)
		for _, decodeErr := range decodeErrs {
			logging.Warnf("Failed to decode job %s apply plan: %v", job.ID, decodeErr)
		}

		retryDelta := jobpersist.ProjectApplyRetryFailures(persisted.Results, persisted.Excluded, persisted.ApplyRetryFailures)
		profileName := ""
		profileMissing := false
		if job.ProfileID != "" {
			if name, ok := profileNames[job.ProfileID]; ok {
				profileName = name
			} else if !profileLookupFailed {
				profileMissing = true
			}
		}
		response.Jobs = append(response.Jobs, contracts.BatchJobResponse{
			ID:                    job.ID,
			Status:                job.Status,
			TotalFiles:            job.TotalFiles,
			Completed:             job.Completed - retryDelta,
			Failed:                job.Failed + retryDelta,
			OperationCount:        opCounts[job.ID],
			RevertedCount:         revertedCounts[job.ID],
			NoopCount:             noopCounts[job.ID],
			Excluded:              nil,
			Progress:              job.Progress,
			Destination:           job.Destination,
			Files:                 nil,
			Results:               results,
			StartedAt:             contracts.FormatTime(job.StartedAt),
			CompletedAt:           contracts.FormatTimePtr(job.CompletedAt),
			OperationModeOverride: job.OperationModeOverride,
			Update:                job.Update,
			ApplyGeneration:       persisted.ApplyGeneration,
			ApplyPlan:             applyplan.Clone(persisted.ApplyPlan),
			ProfileID:             job.ProfileID,
			ProfileName:           profileName,
			ProfileMissing:        profileMissing,
		})
	}

	return &ListJobsOutput{
		Jobs:  response.Jobs,
		Total: response.Total,
	}, nil
}

// StartScrapeInput holds the parameters for starting a batch scrape job.
type StartScrapeInput struct {
	ShowOfflineEvidence bool
	Files               []string
	Destination         string
	OperationMode       string
	Preset              string
	ScalarStrategy      string
	ArrayStrategy       string
	Update              *bool
	ApplyPlan           *applyplan.Plan
	MirrorPresence      planMirrors
	SelectedScrapers    []string
	Strict              bool
	Force               bool
	ManualInputs        map[string]string
	ProfileID           string
	validatedSnapshot   *core.RuntimeSnapshot
}

func launchJobScrape(pc worker.PhaseController, ctx context.Context, files []string, cfg worker.ScrapePhaseConfig) error {
	err := pc.StartScrape(ctx, files, cfg)
	if err != nil {
		logging.Errorf("BatchJob.StartScrape failed: %v", err)
	}
	return err
}

// StartScrapeOutput holds the result of starting a batch scrape job.
type StartScrapeOutput struct {
	JobID string
}

func offlineEvidenceScrapeAdmissionErr(rt *core.APIRuntime, requested bool, contexts ...context.Context) error {
	if !requested {
		return nil
	}
	if err := rt.ServerCtx().Err(); err != nil {
		return err
	}
	for _, ctx := range contexts {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return nil
}

// StartScrapeUseCase discovers sibling files, resolves seam strings, creates a workflow, and starts a batch scrape job.
func StartScrapeUseCase(
	ctx context.Context,
	rt *core.APIRuntime,
	input StartScrapeInput,
) (*StartScrapeOutput, error) {
	return startScrapeUseCase(ctx, rt, input, rt.BeginOfflineScrapeEvidenceForFiles)
}

func startScrapeUseCase(
	ctx context.Context,
	rt *core.APIRuntime,
	input StartScrapeInput,
	beginEvidence func(context.Context, bool, int) (context.Context, func(), error),
) (*StartScrapeOutput, error) {
	admitted, err := rt.AdmitOfflineEvidenceOperation(input.ShowOfflineEvidence)
	if err != nil {
		return nil, err
	}
	transferred := false
	defer func() {
		if !transferred {
			admitted()
		}
	}()
	ctx, unlink := rt.LinkOfflineEvidenceOperationContext(ctx, input.ShowOfflineEvidence)
	defer unlink()
	if err := offlineEvidenceScrapeAdmissionErr(rt, input.ShowOfflineEvidence, ctx); err != nil {
		return nil, err
	}
	snap := input.validatedSnapshot
	if snap == nil {
		snap, err = rt.SnapshotForProfile(ctx, input.ProfileID)
		if err != nil {
			return nil, err
		}
	}

	allFiles, fileMatchInfoMap := discoverSiblingPartsWithMetadata(ctx, input.Files, snap, snap.APIConfig().SecurityConfig(), snap.APIConfig().ScannerConfig())

	if len(allFiles) > len(input.Files) {
		logging.Infof("Auto-discovered %d sibling files for batch job (original: %d, total: %d)",
			len(allFiles)-len(input.Files), len(input.Files), len(allFiles))
	}

	resolvedManualInput := resolveManualInputOverride(input.Files, input.ManualInputs, fileMatchInfoMap, allFiles)
	propagatedManualInputs := resolvedManualInput.overrides
	allFiles = resolvedManualInput.allFiles

	plan, projection, err := normalizeScrapePlan(input)
	if err != nil {
		return nil, fmt.Errorf("invalid apply plan: %w", err)
	}
	destination := input.Destination
	operationMode := input.OperationMode
	update := input.Update
	if plan != nil {
		destination = projection.Destination
		operationMode = string(projection.OperationMode)
		updateValue := projection.Update
		update = &updateValue
		if projection.OperationMode == operationmode.OperationModeOrganize && !isDirAllowed(snap.RT().Deps().GetFs(), projection.Destination, snap.APIConfig().SecurityConfig()) {
			return nil, fmt.Errorf("access denied to requested directory")
		}
	}
	seamInput := workflow.SeamStringsInput{OperationMode: operationMode}
	if plan == nil {
		seamInput.Preset = input.Preset
		seamInput.ScalarStrategy = input.ScalarStrategy
		seamInput.ArrayStrategy = input.ArrayStrategy
	}
	resolved, err := workflow.ResolveSeamStrings(seamInput)
	if err != nil {
		return nil, fmt.Errorf("invalid seam parameters: %w", err)
	}

	jobID := uuid.New().String()

	wf, err := snap.BatchWorkflow(jobID)
	if err != nil {
		return nil, fmt.Errorf("failed to create workflow: %w", err)
	}

	matchInfo := fileMatchInfoMap

	factory := snap.BatchJobFactory()

	if err := offlineEvidenceScrapeAdmissionErr(rt, input.ShowOfflineEvidence, ctx); err != nil {
		return nil, err
	}
	batchCtx, releaseEvidence, err := beginEvidence(rt.ServerCtx(), input.ShowOfflineEvidence, len(allFiles))
	if err != nil {
		return nil, err
	}
	defer func() {
		if !transferred {
			releaseEvidence()
		}
	}()
	if err := offlineEvidenceScrapeAdmissionErr(rt, input.ShowOfflineEvidence, ctx, batchCtx); err != nil {
		return nil, err
	}

	job := factory.CreateJob(allFiles, worker.BatchJobOptions{
		ID:                    jobID,
		ProfileID:             snap.ProfileID(),
		Destination:           destination,
		OperationModeOverride: resolved.OperationMode,
		Update:                update,
		ApplyPlan:             plan,
		WF:                    wf,
	})

	if err := offlineEvidenceScrapeAdmissionErr(rt, input.ShowOfflineEvidence, ctx, batchCtx); err != nil {
		job.Cancel()
		if persistErr := rt.Deps().GetJobStore().PersistJobByID(job.GetID()); persistErr != nil {
			return nil, fmt.Errorf("cancel admitted job: %w", persistErr)
		}
		return nil, err
	}

	scrapeOpts := worker.ScrapePhaseConfig{
		SelectedScrapers: snap.ResolveSelectedScrapers(input.SelectedScrapers),
		Strict:           input.Strict,
		Force:            input.Force,
	}
	scrapeOpts.FileMatchInfo = matchInfo
	scrapeOpts.RawInputOverride = propagatedManualInputs
	scrapeSink := newOrganizeBroadcastSink(rt)
	scrapeOpts.OnFileScraped = makeScrapeFileScrapedBroadcaster(job, scrapeSink)
	scrapeOpts.OnFileScrapeFailed = makeScrapeFileFailedBroadcaster(job, scrapeSink)
	scrapeOpts.OnScrapeStepProgress = makeScrapeStepProgressBroadcaster(job, scrapeSink)
	done := admitted
	if !input.ShowOfflineEvidence {
		done = rt.TrackBackgroundTask()
	}
	go func() {
		defer done()
		defer releaseEvidence()
		if err := launchJobScrape(job, batchCtx, allFiles, scrapeOpts); err == nil {
			if err := job.Wait(); err != nil {
				logging.Warnf("scrape job %s Wait() returned: %v", job.GetID(), err)
			}
		}
	}()

	transferred = true
	return &StartScrapeOutput{JobID: job.GetID()}, nil
}
