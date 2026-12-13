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
// It handles pagination, batch-fetching of operation/revert counts, and response assembly.
func ListJobsUseCase(ctx context.Context, deps *core.APIDeps, input ListJobsInput) (*ListJobsOutput, error) {
	jobs, err := deps.GetJobRepo().List(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list jobs: %w", err)
	}

	total := len(jobs)

	// Apply pagination — normalize Offset/Limit to non-negative values before
	// indexing to avoid panics on bad input, then clamp the upper bound to total.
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

	// Batch-fetch operation counts for paged jobs — avoids N+1 queries.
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
		// Parse persisted results inline so the /jobs list view can render
		// thumbnail previews from r.movie.poster_url / cropped_poster_url
		// without an extra GET /batch/{id} round trip per job. This restores
		// the behavior of main's listBatchJobs, which unmarshaled job.Results
		// into BatchFileResult (including movie+poster data) on every list call.
		// The previous refactor deferred this to GET /batch/{id}?include_data=true,
		// which broke /jobs page thumbnails (frontend getFirstPoster reads
		// job.results inline). parseAndConvertJobResults also handles the legacy
		// "data" JSON field via jobpersist.ParseResultsJSON.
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
			Excluded:              nil, // Deferred — use GET /batch/{id} for excluded details
			Progress:              job.Progress,
			Destination:           job.Destination,
			Files:                 nil, // Deferred — file paths fall back to Object.keys(results) on the client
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

// launchJobScrape starts the scrape phase and logs a launch failure. The
// error arm is unreachable from StartScrapeUseCase's launch context (fresh
// Pending job, factory-built workflow), so it lives behind a helper that
// tests can call with a job in the wrong state.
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

// offlineEvidenceScrapeAdmissionErr checks the authoritative server lifetime,
// not just its descendants: root cancellation closes Done before propagating to
// child contexts, and the request link uses an asynchronous AfterFunc callback.
// Default-off callers retain the legacy lifecycle and cancellation behavior.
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

// StartScrapeUseCase discovers sibling files, resolves seam strings, creates a workflow,
// and starts a batch scrape job. Returns the job ID on success.
func StartScrapeUseCase(
	ctx context.Context,
	rt *core.APIRuntime,
	input StartScrapeInput,
) (*StartScrapeOutput, error) {
	return startScrapeUseCase(ctx, rt, input, rt.BeginOfflineScrapeEvidenceForFiles)
}

// startScrapeUseCase keeps generation admission request-local so lifecycle races
// can be synchronized around the real admission operation.
func startScrapeUseCase(
	ctx context.Context,
	rt *core.APIRuntime,
	input StartScrapeInput,
	beginEvidence func(context.Context, bool, int) (context.Context, func(), error),
) (*StartScrapeOutput, error) {
	// Admission precedes all dependency/DB work even for direct callers.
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

	// Auto-discover sibling multi-part files
	allFiles, fileMatchInfoMap := discoverSiblingPartsWithMetadata(ctx, input.Files, snap, snap.APIConfig().SecurityConfig(), snap.APIConfig().ScannerConfig())

	if len(allFiles) > len(input.Files) {
		logging.Infof("Auto-discovered %d sibling files for batch job (original: %d, total: %d)",
			len(allFiles)-len(input.Files), len(input.Files), len(allFiles))
	}

	// Resolve manual inputs: propagate each submitter's input to discovered
	// siblings sharing the matcher MovieID. Files with explicit manual inputs
	// override the matcher-derived grouping key so they split into separate
	// movies in the UI queue.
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

	// Pre-generate job ID so we can create the workflow before the job,
	// ensuring RevertLog records are associated with the correct job for revert support.
	jobID := uuid.New().String()

	wf, err := snap.BatchWorkflow(jobID)
	if err != nil {
		return nil, fmt.Errorf("failed to create workflow: %w", err)
	}

	matchInfo := fileMatchInfoMap

	// BatchWorkflow above already returns an error when the workflow factory is
	// unavailable, and buildPosterGenerator always returns a non-nil generator on
	// a built factory — so BatchJobFactory cannot be nil here. Guarding it would
	// be dead code (unreachable: BatchWorkflow errors first on a broken factory).
	factory := snap.BatchJobFactory()

	// Async work must outlive the initiating HTTP request. Pin exactly one
	// generation on the server context after multipart discovery, before fanout.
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

	// A shutdown racing admitted persistence must join this path, cancel the
	// committed row, and never launch a source worker or return HTTP success.
	// This root-lifetime check is the acceptance point; work accepted before
	// cancellation remains owned by the admitted task until its worker joins.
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
	// Propagate the discovered file match metadata into the scrape phase so it
	// is available during scraping (mirrors BatchJobOptions.FileMatchInfo above);
	// otherwise metadata collected earlier in the usecase never reaches the
	// scrape config.
	scrapeOpts.FileMatchInfo = matchInfo
	scrapeOpts.RawInputOverride = propagatedManualInputs
	// Wire per-file scrape progress hooks so the frontend's messagesByFile
	// populates during scrape and ProgressModal shows live per-file status.
	// Restores main's realtime.ProgressAdapter behavior (deleted in this
	// refactor) via the ScrapePhaseConfig hook seam.
	scrapeSink := newOrganizeBroadcastSink(rt)
	scrapeOpts.OnFileScraped = makeScrapeFileScrapedBroadcaster(job, scrapeSink)
	scrapeOpts.OnFileScrapeFailed = makeScrapeFileFailedBroadcaster(job, scrapeSink)
	scrapeOpts.OnScrapeStepProgress = makeScrapeStepProgressBroadcaster(job, scrapeSink)
	// Track before launching so teardown can join the scrape end-to-end:
	// StartScrape itself returns after launching the inner phase goroutine,
	// so the tracked goroutine must additionally Wait() — which joins the
	// phase's full return, including its deferred persistence (phaseDone).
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
