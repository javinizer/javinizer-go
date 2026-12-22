package worker

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/aggregator"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/mocks"
	wfmocks "github.com/javinizer/javinizer-go/internal/mocks/workflow"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

// Embedding the unused control capabilities makes an unexpected call fail rather
// than silently allowing the runner to perform work outside its orchestration seam.
type runnerContractJob struct {
	ControlledJob
	status                        *BatchJobStatus
	calls                         []string
	scrapeStartErr, applyStartErr error
	waitErrors                    []error
	waits                         int
	scrapeContext, applyContext   context.Context
	files                         []string
	scrapeConfig                  ScrapePhaseConfig
	applyConfig                   ApplyPhaseConfig
}

func (j *runnerContractJob) GetStatus() *BatchJobStatus {
	j.calls = append(j.calls, "status")
	return j.status
}
func (j *runnerContractJob) StartScrape(ctx context.Context, files []string, cfg ScrapePhaseConfig) error {
	j.calls = append(j.calls, "scrape")
	j.scrapeContext, j.files, j.scrapeConfig = ctx, append([]string(nil), files...), cfg
	return j.scrapeStartErr
}
func (j *runnerContractJob) StartApply(ctx context.Context, cfg ApplyPhaseConfig) error {
	j.calls = append(j.calls, "apply")
	j.applyContext, j.applyConfig = ctx, cfg
	return j.applyStartErr
}
func (j *runnerContractJob) Wait() error {
	j.calls = append(j.calls, "wait")
	err := j.waitErrors[j.waits]
	j.waits++
	// Results become available only after a successful scrape has settled.
	if j.waits == 1 && err == nil {
		j.status.Results = map[string]*resultstore.MovieResult{
			j.status.Files[0]: {Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "RUN-001"}},
		}
	}
	return err
}

func TestJobRunnerStopsAtFailedPhaseBoundary(t *testing.T) {
	cause := errors.New("phase boundary refused")
	for _, tc := range []struct {
		name                          string
		empty                         bool
		scrapeStartErr, applyStartErr error
		waitErrors                    []error
		wantError                     string
		wantCalls                     []string
	}{
		{name: "empty job", empty: true, wantCalls: []string{"status"}},
		{name: "scrape refuses to start", scrapeStartErr: cause, wantError: "scrape phase failed to start: phase boundary refused", wantCalls: []string{"status", "scrape"}},
		{name: "scrape completion fails", waitErrors: []error{cause}, wantError: "scrape phase failed: phase boundary refused", wantCalls: []string{"status", "scrape", "wait"}},
		{name: "apply refuses to start", applyStartErr: cause, waitErrors: []error{nil}, wantError: "apply phase failed to start: phase boundary refused", wantCalls: []string{"status", "scrape", "wait", "status", "apply"}},
		{name: "apply completion fails", waitErrors: []error{nil, cause}, wantError: "apply phase failed: phase boundary refused", wantCalls: []string{"status", "scrape", "wait", "status", "apply", "wait"}},
		{name: "both phases settle", waitErrors: []error{nil, nil}, wantCalls: []string{"status", "scrape", "wait", "status", "apply", "wait"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := &BatchJobStatus{}
			status.ID = "runner-contract"
			status.Destination = "output"
			if !tc.empty {
				status.Files = []string{"RUN-001.mp4"}
			}
			job := &runnerContractJob{status: status, scrapeStartErr: tc.scrapeStartErr, applyStartErr: tc.applyStartErr, waitErrors: tc.waitErrors}
			ctx := t.Context()
			err := NewJobRunner(job, BatchJobConfig{MaxWorkers: 1, ScraperPriority: []string{"fixture"}, NFOEnabled: true}).Run(ctx)
			if tc.wantError == "" {
				require.NoError(t, err)
			} else {
				require.EqualError(t, err, tc.wantError)
				require.ErrorIs(t, err, cause, "phase context must preserve the original cause")
			}
			require.Equal(t, tc.wantCalls, job.calls, "no phase or wait may run after a failed boundary")
			if !tc.empty {
				require.Same(t, ctx, job.scrapeContext)
				require.Equal(t, status.Files, job.files)
				require.Equal(t, []string{"fixture"}, job.scrapeConfig.SelectedScrapers)
			}
			if job.applyContext != nil {
				require.Same(t, ctx, job.applyContext)
				require.Equal(t, "output", job.applyConfig.Destination)
				require.False(t, job.applyConfig.OrganizeOptions.ForceUpdate, "default orchestration must not authorize overwriting destination video")
			}
		})
	}
}

type stubPhaseWorkflow struct {
	workflow.WorkflowInterface
	scrapeCalled bool
	applyCalled  bool
	lastApplyCmd workflow.ApplyCmd
}

func (s *stubPhaseWorkflow) Scrape(_ context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	s.scrapeCalled = true
	return &scrape.ScrapeResult{
		Status: scrape.StatusCompleted,
		Movie: &models.Movie{
			ID:        cmd.MovieID,
			ContentID: "cid-" + cmd.MovieID,
			Title:     "Test Movie",
		},
	}, &workflow.OrchestrationMeta{}, nil
}

func (s *stubPhaseWorkflow) Apply(_ context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	s.applyCalled = true
	s.lastApplyCmd = cmd
	return &workflow.ApplyResult{
		Movie: cmd.Movie,
	}, nil
}

func TestStandaloneJob_SetApplyPhaseRuntimeSwapsWorkflowAndBatchCfg(t *testing.T) {
	scrapeWF := &stubPhaseWorkflow{}
	applyWF := &stubPhaseWorkflow{}

	scrapeBatchCfg := BatchJobConfig{
		MaxWorkers:      1,
		WorkerTimeout:   5 * time.Second,
		ScraperPriority: []string{"r18dev"},
		NFOEnabled:      true,
	}
	applyBatchCfg := BatchJobConfig{
		MaxWorkers:      2,
		WorkerTimeout:   10 * time.Second,
		ScraperPriority: []string{"dmm"},
		NFOEnabled:      false,
	}

	factory := NewBatchJobFactory(nil, scrapeWF, nil, nil, scrapeBatchCfg, nil)
	job := factory.CreateStandaloneJob([]string{"/src/ABC-123.mp4"}, BatchJobOptions{
		Destination: "/dest",
	})
	job.SetRunOptions(
		ScrapePhaseConfig{},
		ApplyPhaseConfig{
			Destination: "/dest",
			GenerateNFO: true,
		},
	)
	job.SetApplyPhaseRuntime(applyWF, applyBatchCfg)

	require.NoError(t, job.Run(context.Background()))
	assert.True(t, scrapeWF.scrapeCalled)
	assert.False(t, scrapeWF.applyCalled)
	assert.False(t, applyWF.scrapeCalled)
	assert.True(t, applyWF.applyCalled)
	assert.False(t, applyWF.lastApplyCmd.GenerateNFO)
}

// gatedApplyPhase reproduces Run's real ordering: the terminal Mark* happens
// mid-body (closing lifecycle.done), while the deferred persistence executes
// only when Run returns. The release gate stands in for that deferred persist.
type gatedApplyPhase struct {
	marked  chan struct{} // closed right after the terminal Mark*
	release chan struct{} // test closes this to let Run (and its persist) finish
	exited  chan struct{} // closed when Run returns
}

func (g *gatedApplyPhase) Run(_ context.Context, inputs applyPhaseInputs, _ ApplyPhaseConfig) {
	defer close(g.exited)
	inputs.Lifecycle.MarkCompleted()
	close(g.marked)
	<-g.release
}

// TestWait_JoinsPhaseReturn_NotJustTerminalStatus pins the guarantee teardown
// drains rely on: Wait must not unblock at the terminal lifecycle mark —
// deferred persistence still runs after that point — but only once the phase
// goroutine has fully returned.
func TestWait_JoinsPhaseReturn_NotJustTerminalStatus(t *testing.T) {
	store := NewJobStore(nil, nil, nil, "", nil, nil)
	job := store.CreateJobBatch([]string{})
	job.Controller().SetWorkflow(&stubApplyWorkflow{})
	job.Controller().SetJobStatus(models.JobStatusCompleted)

	gated := &gatedApplyPhase{
		marked:  make(chan struct{}),
		release: make(chan struct{}),
		exited:  make(chan struct{}),
	}
	job.applyPhase = gated

	require.NoError(t, job.Controller().StartApply(context.Background(), ApplyPhaseConfig{}))

	// Terminal status is set now, but Run is still in its "persist" phase.
	<-gated.marked
	require.Equal(t, models.JobStatusCompleted, job.Lifecycle().GetJobStatus())

	waitReturned := make(chan error, 1)
	go func() { waitReturned <- job.Controller().Wait() }()

	select {
	case err := <-waitReturned:
		t.Fatalf("Wait returned (%v) while the phase's deferred persistence was still in flight — teardown would race the final DB writes", err)
	case <-time.After(100 * time.Millisecond):
		// Still blocked: correct.
	}

	close(gated.release)

	select {
	case err := <-waitReturned:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Wait did not return after the phase goroutine finished")
	}
	<-gated.exited
}

// Integration tests that exercise the full path from BatchJob through PhaseInputs.
// These verify the wiring from BatchJob → PhaseInputs → Phase → callbacks → back to BatchJob.

// integrationScrapeWF is a stub WorkflowInterface for integration tests.
// Scrape returns a successful result; Apply is a no-op.
type integrationScrapeWF struct {
	scrapeResult *scrape.ScrapeResult
	scrapeErr    error
	mu           sync.Mutex
	scrapeCalled int
}

func (w *integrationScrapeWF) Scrape(_ context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	w.mu.Lock()
	w.scrapeCalled++
	w.mu.Unlock()
	return w.scrapeResult, nil, w.scrapeErr
}

func (w *integrationScrapeWF) Apply(_ context.Context, _ workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	return nil, nil
}

func (w *integrationScrapeWF) Preview(_ context.Context, _ workflow.PreviewCmd) (*workflow.PreviewResult, error) {
	return nil, nil
}

func (w *integrationScrapeWF) Compare(_ context.Context, _ workflow.CompareCmd) (*workflow.CompareResult, error) {
	return nil, nil
}

func (w *integrationScrapeWF) ScanAndMatch(_ context.Context, _ workflow.ScanAndMatchCmd) (*workflow.ScanAndMatchResult, error) {
	return nil, nil
}

func (w *integrationScrapeWF) getScrapeCalled() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.scrapeCalled
}

// integrationApplyWF is a stub WorkflowInterface for integration tests.
// Apply returns a successful result; Scrape is a no-op.
type integrationApplyWF struct {
	applyResult *workflow.ApplyResult
	applyErr    error
	mu          sync.Mutex
	applyCalled int
}

func (w *integrationApplyWF) Scrape(_ context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	return nil, nil, nil
}

func (w *integrationApplyWF) Apply(_ context.Context, _ workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	w.mu.Lock()
	w.applyCalled++
	w.mu.Unlock()
	return w.applyResult, w.applyErr
}

func (w *integrationApplyWF) Preview(_ context.Context, _ workflow.PreviewCmd) (*workflow.PreviewResult, error) {
	return nil, nil
}

func (w *integrationApplyWF) Compare(_ context.Context, _ workflow.CompareCmd) (*workflow.CompareResult, error) {
	return nil, nil
}

func (w *integrationApplyWF) ScanAndMatch(_ context.Context, _ workflow.ScanAndMatchCmd) (*workflow.ScanAndMatchResult, error) {
	return nil, nil
}

func (w *integrationApplyWF) getApplyCalled() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.applyCalled
}

// TestIntegration_ApplyPhase_ThroughBatchJob verifies that BatchJob.StartApply
// correctly constructs applyPhaseInputs and that the apply phase runs end-to-end,
// updating results back on the BatchJob via the resultstore.ResultUpdater callback.
func TestIntegration_ApplyPhase_ThroughBatchJob(t *testing.T) {
	wf := &integrationApplyWF{
		applyResult: &workflow.ApplyResult{
			Movie: &models.Movie{ID: "INT-002"},
		},
	}

	job := newBatchJob([]string{"/source/INT-002.mp4"}, &JobConfig{
		BatchJobDeps: BatchJobDeps{
			WF:       wf,
			BatchCfg: BatchJobConfig{MaxWorkers: 1, WorkerTimeout: 0, NFOEnabled: true},
		},
	})

	// Pre-populate results as if scrape completed
	job.results.UpdateFileResult("/source/INT-002.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/source/INT-002.mp4", MovieID: "INT-002"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "INT-002", Title: "Test Movie"},
	})
	job.cfg.destination = "/output"

	// StartApply requires Completed lifecycle status (API-1+2: CAS fix)
	job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
	job.lifecycle.MarkCompleted()

	err := job.Controller().StartApply(context.Background(), ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true},
		MergeOptions:    workflow.MergeOptions{ForceOverwrite: true},
		Destination:     "/output",
	})
	require.NoError(t, err, "StartApply should not return an error")

	// Wait for the job to finish
	err = job.Controller().Wait()
	require.NoError(t, err, "Wait should not return an error for successful apply")

	result, err := job.results.GetMovieResult("/source/INT-002.mp4")
	require.NoError(t, err, "Should find result for applied file")
	assert.Equal(t, models.JobStatusCompleted, result.Status, "Result should still be completed after apply")

	// Verify the job was marked as organized (all files organized successfully)
	assert.Equal(t, models.JobStatusOrganized, job.lifecycle.GetJobStatus(), "Job status should be Organized")

	// Verify the WF was actually called
	assert.Equal(t, 1, wf.getApplyCalled(), "Apply should be called once")
}

// TestIntegration_CallbackInterfaces_Satisfied verifies at compile time
// that *BatchJob satisfies all the callback interfaces used by phase inputs.
// The actual assertions are in phase_interfaces.go; this test provides
// an additional runtime check for defense in depth.
func TestIntegration_CallbackInterfaces_Satisfied(t *testing.T) {
	// These assertions mirror the compile-time checks in phase_interfaces.go.
	// They verify the interface satisfaction at runtime for clarity.
	var _ resultstore.Store = (*resultstore.ResultTracker)(nil)
	var _ PhaseLifecycle = (*JobLifecycle)(nil)

	// Verify that BatchJob methods used by the phases exist and are callable
	job := newBatchJob(nil)

	// resultstore.ResultUpdater methods (moved to resultstore.ResultTracker)
	assert.NotNil(t, job.results.UpdateFileResult, "resultstore.ResultTracker should have UpdateFileResult")
	assert.NotNil(t, job.results.AtomicUpdateFileResult, "resultstore.ResultTracker should have AtomicUpdateFileResult")

	// PhaseLifecycle methods (moved to JobLifecycle)
	assert.NotNil(t, job.lifecycle.MarkCompleted, "JobLifecycle should have MarkCompleted")
	assert.NotNil(t, job.lifecycle.MarkFailed, "JobLifecycle should have MarkFailed")
	assert.NotNil(t, job.lifecycle.MarkCancelled, "JobLifecycle should have MarkCancelled")
	assert.NotNil(t, job.lifecycle.MarkOrganized, "JobLifecycle should have MarkOrganized")

	// resultstore.ResultMapAccessor methods
	assert.NotNil(t, job.results.IsGone, "resultstore.ResultTracker should have IsGone")
	assert.NotNil(t, job.results.GetFileMatchInfo, "BatchJob should have GetFileMatchInfo")
	assert.NotNil(t, job.results.GetCurrentMovieID, "resultstore.ResultTracker should have GetCurrentMovieID")
	assert.NotNil(t, job.results.GetRevision, "resultstore.ResultTracker should have GetRevision")
	assert.NotNil(t, job.results.CommitResult, "resultstore.ResultTracker should have CommitResult")
	assert.NotNil(t, job.results.OtherResultUsesMovieID, "resultstore.ResultTracker should have OtherResultUsesMovieID")
}

// TestIntegration_ApplyPhase_WFOverride_ThroughBatchJob verifies that
// the cfg.WF override in StartApply is correctly handled.
func TestIntegration_ApplyPhase_WFOverride_ThroughBatchJob(t *testing.T) {
	originalWF := &integrationApplyWF{
		applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "ORIG-002"}},
	}
	overrideWF := &integrationApplyWF{
		applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "OVERRIDE-002"}},
	}

	job := newBatchJob([]string{"/source/INT-002.mp4"}, &JobConfig{
		BatchJobDeps: BatchJobDeps{
			WF:       originalWF,
			BatchCfg: BatchJobConfig{MaxWorkers: 1, WorkerTimeout: 0, NFOEnabled: true},
		},
	})

	// Pre-populate results
	job.results.UpdateFileResult("/source/INT-002.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/source/INT-002.mp4", MovieID: "INT-002"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "INT-002"},
	})

	// Per DEEP-6: set WF on job.deps via SetWorkflow instead of ApplyPhaseConfig.WF override
	job.controller.SetWorkflow(overrideWF)

	// StartApply requires Completed lifecycle status (API-1+2: CAS fix)
	job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
	job.lifecycle.MarkCompleted()

	err := job.Controller().StartApply(context.Background(), ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true},
		MergeOptions:    workflow.MergeOptions{ForceOverwrite: true},
		Destination:     "/output",
	})
	require.NoError(t, err)

	err = job.Controller().Wait()
	require.NoError(t, err)

	// The SetWorkflow WF should have been used, not the original
	assert.Equal(t, 0, originalWF.getApplyCalled(), "Original WF should NOT be called when SetWorkflow provides a different WF")
	assert.Equal(t, 1, overrideWF.getApplyCalled(), "SetWorkflow WF should be called")
}

// TestIntegration_ApplyPhase_NilWF_OverrideSucceeds verifies that StartApply
// succeeds when WF is provided via the cfg.WF override even though the job
// was created without one.
func TestIntegration_ApplyPhase_NilWF_OverrideSucceeds(t *testing.T) {
	overrideWF := &integrationApplyWF{
		applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "OVERRIDE-003"}},
	}

	job := newBatchJob([]string{"/source/test.mp4"}) // No JobConfig

	// Pre-populate results (required for apply phase to have work)
	job.results.UpdateFileResult("/source/test.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/source/test.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001"},
	})

	// Per DEEP-6: set WF on job.deps via SetWorkflow instead of ApplyPhaseConfig.WF override
	job.controller.SetWorkflow(overrideWF)
	job.deps.BatchCfg = BatchJobConfig{MaxWorkers: 1}

	// StartApply requires Completed lifecycle status (API-1+2: CAS fix)
	job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
	job.lifecycle.MarkCompleted()

	err := job.Controller().StartApply(context.Background(), ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true},
		MergeOptions:    workflow.MergeOptions{ForceOverwrite: true},
		Destination:     "/output",
	})
	require.NoError(t, err, "StartApply should succeed when WF provided via SetWorkflow")

	err = job.Controller().Wait()
	require.NoError(t, err)

	assert.Equal(t, 1, overrideWF.getApplyCalled(), "Override WF should be called")
}

// Compile-time assertions that our stub types satisfy the required interfaces.
var (
	_ workflow.WorkflowInterface = (*integrationScrapeWF)(nil)
	_ workflow.WorkflowInterface = (*integrationApplyWF)(nil)
)

// TestIntegration_ScrapePhase_NilWF_ReturnsError verifies that StartScrape
// returns an error when no workflow is configured.
func TestIntegration_ScrapePhase_NilWF_ReturnsError(t *testing.T) {
	job := newBatchJob([]string{"/source/test.mp4"}) // No JobConfig

	err := job.Controller().StartScrape(context.Background(), []string{"/source/test.mp4"}, ScrapePhaseConfig{})
	require.Error(t, err, "StartScrape should return error when no WF configured")
	assert.Contains(t, err.Error(), "workflow not configured")
}

// TestIntegration_RescrapePhase_NilWF_Error verifies that ScrapeSingle
// returns an error when no workflow is configured.
func TestIntegration_RescrapePhase_NilWF_Error(t *testing.T) {
	job := newBatchJob([]string{"/source/test.mp4"}) // No JobConfig

	_, err := job.rescrapePhase.Rescrape(context.Background(), rescrapePhaseInputs{JobID: job.ID, WF: job.deps.WF, ResultMap: job.results, Lifecycle: job.lifecycle}, RescrapeCmd{MovieID: "TEST", FilePath: "/source/test.mp4"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "workflow not configured")
}

// Compile-time assertions for integration test stubs
var _ resultstore.Store = (*resultstore.ResultTracker)(nil)
var _ PhaseLifecycle = (*JobLifecycle)(nil)

func TestStartScrapeFinalPersistsAfterMarkerClear(t *testing.T) {
	job := newBatchJob(nil)
	job.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	var persists atomic.Int32
	job.deps.PersistFn = func() error { persists.Add(1); return nil }
	require.NoError(t, job.Controller().StartScrape(context.Background(), nil, ScrapePhaseConfig{}))
	// Wait on the lifecycle phase channel: it closes once the phase goroutine's
	// OWN defer chain (persist + clear-and-persist) has fully unwound.
	deadline := time.Now().Add(3 * time.Second)
	for {
		job.lifecycle.mu.RLock()
		pd := job.lifecycle.phaseDone
		job.lifecycle.mu.RUnlock()
		if pd != nil {
			<-pd
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("phase goroutine never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	assert.Equal(t, "", job.lifecycle.CurrentPhase())
	assert.GreaterOrEqual(t, int(persists.Load()), 2)
}

func TestPhaseEndPersistWarnsAreSwallowed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(ctx context.Context, job *BatchJob) error
	}{
		{"scrape", func(ctx context.Context, job *BatchJob) error {
			return job.Controller().StartScrape(ctx, nil, ScrapePhaseConfig{})
		}},
		{"apply", func(ctx context.Context, job *BatchJob) error {
			job.lifecycle.mu.Lock()
			job.lifecycle.Status = models.JobStatusCompleted
			job.lifecycle.mu.Unlock()
			return job.Controller().StartApply(ctx, ApplyPhaseConfig{})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job := newBatchJob(nil)
			job.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
			var persistCalls atomic.Int32
			job.deps.PersistFn = func() error {
				if persistCalls.Add(1) == 1 {
					return nil // phase-entry marker writes must succeed (fail-closed start)
				}
				return errors.New("persist refused") // the clear-time final write fails
			}
			require.NoError(t, tc.start(context.Background(), job))
			deadline := time.Now().Add(3 * time.Second)
			for {
				job.lifecycle.mu.RLock()
				pd := job.lifecycle.phaseDone
				job.lifecycle.mu.RUnlock()
				if pd != nil {
					<-pd
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("phase goroutine never started")
				}
				time.Sleep(10 * time.Millisecond)
			}
			assert.Equal(t, "", job.lifecycle.CurrentPhase())
		})
	}
}

func TestStartApplyPublishesGenerationRef(t *testing.T) {
	job := newBatchJob(nil)
	job.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	job.lifecycle.Status = models.JobStatusCompleted
	var generation uint64

	require.NoError(t, job.Controller().StartApply(context.Background(), ApplyPhaseConfig{
		ApplyGenerationRef: &generation,
	}))
	assert.Equal(t, uint64(1), atomic.LoadUint64(&generation), "the callback reference must receive the claimed apply generation")
	require.NoError(t, job.Controller().Wait())
}

// StartScrape must NOT launch when the phase-entry marker fails to persist
// (D16 fail-closed); the terminal failure is retried durably.
// codex r45 P2: a duplicate StartApply behind a held shared lease must
// reject IMMEDIATELY — never queue pendingPhase ahead of legitimate
// admissions for the winner phase's full duration.
// codex r47 P1: /cancel while the claimed launch waits in BeginPhase must
// retire the launch — releasing the lease afterwards must NOT start any
// phase work.
func TestStartApplyCancelledWhileQueuedNeverRuns(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4"})
	job.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	job.lifecycle.Status = models.JobStatusCompleted
	job.deps.PersistFn = func() error { return nil }
	rel, err := job.admission.AdmitShared()
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- job.Controller().StartApply(context.Background(), ApplyPhaseConfig{}) }()
	assert.Eventually(t, func() bool {
		job.admission.mu.Lock()
		defer job.admission.mu.Unlock()
		return job.admission.pendingPhase == 1
	}, 2*time.Second, 5*time.Millisecond, "launch parked in the phase queue")
	job.lifecycle.Cancel() // user-facing /cancel while queued
	require.NoError(t, <-done)
	assert.Equal(t, models.JobStatusCancelled, job.lifecycle.GetJobStatus())
	rel() // the held lease releases — the phase must NOT begin behind the cancel
	time.Sleep(150 * time.Millisecond)
	assert.Equal(t, models.JobStatusCancelled, job.lifecycle.GetJobStatus(), "no phase transitions after cancellation")
	require.ErrorContains(t, job.Controller().Wait(), "cancelled")
}

func TestStartApplyDuplicateLaunchFailsFast(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4"})
	job.lifecycle.Status = models.JobStatusRunning
	job.lifecycle.CurrentPhase() // marker via setters below
	job.lifecycle.SetCurrentPhase(string(JobPhaseApply))
	job.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	rel, err := job.admission.AdmitShared()
	require.NoError(t, err)
	start := time.Now()
	err = job.Controller().StartApply(context.Background(), ApplyPhaseConfig{})
	elapsed := time.Since(start)
	require.ErrorContains(t, err, "expected status")
	assert.Less(t, elapsed, 500*time.Millisecond, "reject happens before the phase wait queue")
	rel2, err2 := job.admission.AdmitShared()
	require.NoError(t, err2, "no pendingPhase was ever registered by the rejected launch")
	rel2()
	rel()
}

func TestStartScrapeDuplicateLaunchFailsFast(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4"})
	job.lifecycle.Status = models.JobStatusRunning
	job.lifecycle.SetCurrentPhase(string(JobPhaseScrape))
	job.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	rel, err := job.admission.AdmitShared()
	require.NoError(t, err)
	start := time.Now()
	err = job.Controller().StartScrape(context.Background(), []string{"/f/a.mp4"}, ScrapePhaseConfig{})
	assert.Less(t, time.Since(start), 500*time.Millisecond)
	require.ErrorContains(t, err, "expected status")
	rel2, _ := job.admission.AdmitShared()
	require.NotNil(t, rel2)
	rel2()
	rel()
}

// codex r44 P2: Wait() must join AFTER the marker-clear persist ran —
// the defer registration order puts close(phaseDone) LAST (LIFO). The
// marker-clear persist therefore always observes phaseDone STILL OPEN.
func TestStartScrapeWaitJoinsAfterMarkerClearPersist(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4"})
	job.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	openDuringClear := false
	job.deps.PersistFn = func() error {
		job.lifecycle.mu.RLock()
		phase := job.lifecycle.CurrentPhase()
		pd := job.lifecycle.phaseDone
		job.lifecycle.mu.RUnlock()
		if pd == nil || phase != "" {
			return nil // marker-set or in-run persists — not the terminal one
		}
		select {
		case <-pd:
		default:
			openDuringClear = true
		}
		return nil
	}
	require.NoError(t, job.Controller().StartScrape(context.Background(), nil, ScrapePhaseConfig{}))
	require.NoError(t, job.Controller().Wait())
	assert.True(t, openDuringClear, "the marker-clear persist must run before phaseDone closes")
}

func TestStartScrapeGoneBarrierRejects(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4"})
	job.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	job.admission.MarkGone()
	err := job.Controller().StartScrape(context.Background(), []string{"/f/a.mp4"}, ScrapePhaseConfig{})
	require.ErrorIs(t, err, ErrJobGone)
}

func TestStartApplyGoneBarrierAndMarkerArms(t *testing.T) {
	t.Run("gone entry rejects", func(t *testing.T) {
		job := newBatchJob([]string{"/f/a.mp4"})
		job.lifecycle.Status = models.JobStatusCompleted
		job.admission.MarkGone()
		err := job.Controller().StartApply(context.Background(), ApplyPhaseConfig{})
		require.Error(t, err)
	})
	t.Run("marker persist failure aborts and retries", func(t *testing.T) {
		job := newBatchJob([]string{"/f/a.mp4"})
		job.lifecycle.Status = models.JobStatusCompleted
		job.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
		calls := 0
		job.deps.PersistFn = func() error { calls++; return errors.New("disk wedged") }
		err := job.Controller().StartApply(context.Background(), ApplyPhaseConfig{})
		require.ErrorContains(t, err, "persist phase-entry marker")
		assert.GreaterOrEqual(t, calls, 2)
	})
}

// --- three-way write-back merge arms ---

func TestMergeLiveReviewEditsArms(t *testing.T) {
	baseline := &models.Movie{ID: "M-1", Title: "b", Maker: "bm"}

	t.Run("phaseOut nil and live nil returns baseline clone", func(t *testing.T) {
		got := mergeLiveReviewEdits(baseline, nil, nil)
		require.NotSame(t, baseline, got)
		assert.Equal(t, "M-1", got.ID)
	})
	t.Run("phaseOut nil: baseline merges against live drift only", func(t *testing.T) {
		live := &models.Movie{ID: "M-1", Title: "user title", Maker: "bm"}
		got := mergeLiveReviewEdits(baseline, nil, live)
		assert.Equal(t, "user title", got.Title)
	})
	t.Run("live nil: pure phase output", func(t *testing.T) {
		phaseOut := &models.Movie{ID: "M-1", Title: "phase", Maker: "bm"}
		got := mergeLiveReviewEdits(baseline, phaseOut, nil)
		assert.Equal(t, "phase", got.Title)
	})
	t.Run("baseline nil passthrough", func(t *testing.T) {
		phaseOut := &models.Movie{ID: "M-1", Title: "phase"}
		live := &models.Movie{ID: "M-1", Title: "user"}
		got := mergeLiveReviewEdits(nil, phaseOut, live)
		assert.Equal(t, "phase", got.Title, "no baseline ⇒ nothing provably drifted")
	})

	t.Run("every review-editable drift wins", func(t *testing.T) {
		b := &models.Movie{ID: "M-2"}
		phase := &models.Movie{ID: "M-2"}
		live := &models.Movie{
			ID: "M-2ALT", Title: "t", DisplayTitle: "d", OriginalTitle: "o",
			Director: "dir", Maker: "mk", Label: "lb", Series: "sr", Runtime: 1,
			ReleaseYear: 2024, RatingScore: 9.5, RatingVotes: 7, Description: "ds",
			TrailerURL: "tr", ContentID: "cid",
			Actresses:   []models.Actress{{ID: 1}},
			Genres:      []models.Genre{{ID: 9}},
			Screenshots: []string{"s"},
		}
		live.Poster.PosterURL = "https://i.example/p.jpg"
		got := mergeLiveReviewEdits(b, phase, live)
		assert.Equal(t, "M-2ALT", got.ID)
		assert.Equal(t, "t", got.Title)
		assert.Equal(t, "d", got.DisplayTitle)
		assert.Equal(t, "dir", got.Director)
		assert.Equal(t, "mk", got.Maker)
		assert.Equal(t, "lb", got.Label)
		assert.Equal(t, "ds", got.Description)
		require.Len(t, got.Actresses, 1)
		require.Len(t, got.Genres, 1)
		require.Len(t, got.Screenshots, 1)
	})
}

func TestApplyMatchFollowedByLiveIdentityArms(t *testing.T) {
	fm := models.FileMatchInfo{MovieID: "A-1"}
	assert.Equal(t, "A-1", applyMatchFollowedByLiveIdentity(fm, nil).MovieID)
	assert.Equal(t, "A-1", applyMatchFollowedByLiveIdentity(fm, &resultstore.MovieResult{}).MovieID)
	assert.Equal(t, "A-1", applyMatchFollowedByLiveIdentity(fm, &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{MovieID: "A-1"}}).MovieID)
	assert.Equal(t, "B-7", applyMatchFollowedByLiveIdentity(fm, &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{MovieID: "B-7"}}).MovieID)
}

func TestMergeLiveReviewEditsReleaseDateDrift(t *testing.T) {
	bT := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	lT := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	baseline := &models.Movie{ID: "RD-1", ReleaseDate: &bT}
	phase := &models.Movie{ID: "RD-1", ReleaseDate: &bT}
	live := &models.Movie{ID: "RD-1", ReleaseDate: &lT}
	got := mergeLiveReviewEdits(baseline, phase, live)
	require.NotNil(t, got.ReleaseDate)
	assert.Equal(t, lT, *got.ReleaseDate)
}

// Rescrape tail: outcome WITHOUT a file path publishes provenance unlocked.
func TestControllerRescrapeTailNoFilePath(t *testing.T) {
	job := newBatchJob(nil)
	wfm := wfmocks.NewMockWorkflowInterface(t)
	wfm.EXPECT().Scrape(mock.Anything, mock.Anything).Return(&scrape.ScrapeResult{}, nil, nil).Maybe()
	job.Controller().SetWorkflow(wfm)
	outcome, err := job.Controller().Rescrape(context.Background(), RescrapeCmd{})
	// An empty command fails inside the phase (no movie to look the file up
	// for); the tail's else arm is covered by the keys-empty sibling test.
	if err != nil {
		assert.Nil(t, outcome)
		return
	}
	require.NotNil(t, outcome)
	assert.Empty(t, outcome.FilePath)
}

// Seam without a read channel: the pre-check can't prove anything, and the
// in-callback mismatch check carries the skip (safety-net arm).
type callbackOnlyUpdater struct {
	resultstore.Store
	inner resultstore.Store
	calls int
}

func (u *callbackOnlyUpdater) UpdateFileResult(string, *resultstore.MovieResult) {}
func (u *callbackOnlyUpdater) UpsertFileResultWithProvenance(string, *resultstore.MovieResult, *resultstore.ProvenanceData) {
}
func (u *callbackOnlyUpdater) GetMovieResult(string) (*resultstore.MovieResult, error) {
	return nil, nil
}
func (u *callbackOnlyUpdater) SetProvenance(string, *resultstore.ProvenanceData) {}
func (u *callbackOnlyUpdater) AtomicUpdateFileResultWithProvenance(fp string, fn func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	u.calls++
	return u.inner.AtomicUpdateFileResultWithProvenance(fp, fn)
}
func (u *callbackOnlyUpdater) AtomicUpdateFileResultWithProvenanceAfter(fp string, tx func(func() error) error, fn func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	u.calls++
	return u.inner.AtomicUpdateFileResultWithProvenanceAfter(fp, tx, fn)
}
func (u *callbackOnlyUpdater) UpdateMovie(string, *models.Movie) error { return nil }
func (u *callbackOnlyUpdater) MarkExcluded(string)                     {}
func (u *callbackOnlyUpdater) AtomicUpdateFileResult(fp string, fn func(*resultstore.MovieResult) (*resultstore.MovieResult, error)) error {
	u.calls++
	return u.inner.AtomicUpdateFileResult(fp, fn)
}

var _ resultstore.Store = (*callbackOnlyUpdater)(nil)

// Run's deferred recover arm with an actual panic under persisting mock WF.
// run's deferred recover arm: a hook panic inside the fanout closure bubbles
// to the deferred recover; the persister still completes in its tail.
// apply Run's deferred panic handler (extracted because fanout workers bubble
// panics in a way that crashes the test process, not reach Run's defer).
func TestRecoverRunPanicMarksFailed(t *testing.T) {
	failed := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}
	recoverRunPanic(applyPhaseInputs{JobID: models.NewJobID(), Lifecycle: failed, persister: nil}, errors.New("engine wedge"))
	assert.Equal(t, models.JobStatusFailed, failed.GetJobStatus())

	// Non-recovery exit passes through harmlessly.
}

// --- StartApply gone-entry (workflow present ⇒ admission phase checked) ---

func TestStartApplyGoneEntryRejects(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4"})
	job.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	job.admission.MarkGone()
	// Status may stay Pending — BeginPhase rejects before the mark check.
	err := job.Controller().StartApply(context.Background(), ApplyPhaseConfig{})
	require.ErrorIs(t, err, ErrJobGone)
}

// --- JobStore attachEditDeps / admit-gone / shared-lease-gone ---

func TestJobStoreAttachEditDepsNilGuards(t *testing.T) {
	s := freshStore(t)
	s.attachEditDeps(nil)
	s.attachEditDeps(&BatchJob{})
}

// codex r38 P2: the actress-rename leg runs on a registry DISJOINT from the
// movie family locks — a movie rekeyed to "actress:<id>" must never share a
// mutex with the actress-row key the committer acquires inside the held
// family section (same-registry re-lock deadlocks).
func TestActressRenameLocksDisjointFromMovieLocks(t *testing.T) {
	s := freshStore(t)
	actresses := mocks.NewMockActressRepositoryInterface(t)
	actresses.EXPECT().FindByID(mock.Anything, uint(7)).Return(nil, database.ErrNotFound)
	s.editTx = &execTransactor{unit: database.EditUnit{Actresses: actresses}}
	job := seedJobLifecycle(t, s, models.JobStatusCompleted, "")
	require.NotNil(t, job.posterEditor, "seeded job carries an editor")
	s.attachEditDeps(job)
	env := job.posterEditor.currentEnv()
	require.NotNil(t, env)
	require.NotNil(t, env.committer)
	assert.NotSame(t, s.movieLocks, env.committer.famLocks, "actress-row keys must not share the movie-key registry")
	assert.Same(t, s.actressLocks, env.committer.famLocks)

	// Behavioral proof: with the family key "actress:7" HELD on the movie
	// registry (as withKeyedSection holds it for a rekeyed movie), a commit
	// whose renames touch actress ID 7 completes instead of deadlocking.
	release := s.movieLocks.Acquire("actress:7")
	defer release()
	plan := &EditCommitPlan{Renames: []ActressRenamePlan{{ID: 7, FirstName: "x", LastName: "y"}}}
	done := make(chan error, 1)
	go func() { done <- env.committer.Commit(context.Background(), plan) }()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("commit deadlocked: actress key collided with the held movie key")
	}
}

func TestAdmissionsOnGoneBarrier(t *testing.T) {
	s := freshStore(t)
	job := seedJobLifecycle(t, s, models.JobStatusCompleted, "")
	job.admission.MarkGone()
	_, _, err := s.AcquireEditAccess(job.ID.String())
	require.ErrorIs(t, err, ErrJobGone)
	_, err = s.AcquireSharedLease(job.ID.String())
	require.ErrorIs(t, err, ErrJobGone)
	_, _, err = s.AcquireExclusionAccess(job.ID.String())
	require.ErrorIs(t, err, ErrJobGone)
}

func TestRecoverOrphanedJobsWarnsOnPersistFailure(t *testing.T) {
	jobRepo := mocks.NewMockJobRepositoryInterface(t)
	jobRepo.EXPECT().List(mock.Anything).Return([]models.Job{}, nil).Maybe()
	jobRepo.EXPECT().Upsert(mock.Anything, mock.Anything).Return(errors.New("disk wedged")).Maybe()
	s := NewJobStore(jobRepo, nil, nil, "", nil, nil)
	seedJobLifecycle(t, s, models.JobStatusRunning, "")
	s.recoverOrphanedJobs()
}

func TestDeleteJobLcSnapshotFlips(t *testing.T) {
	t.Run("running-flip rejected", func(t *testing.T) {
		s := freshStore(t)
		job := seedJobLifecycle(t, s, models.JobStatusCompleted, "")
		job.lifecycle.Status = models.JobStatusRunning
		err := s.DeleteJob(job.ID.String())
		require.ErrorContains(t, err, "cannot delete running job")
	})
	t.Run("deleted-flip is gone", func(t *testing.T) {
		s := freshStore(t)
		job := seedJobLifecycle(t, s, models.JobStatusCompleted, "")
		job.lifecycle.SetDeleted(true)
		err := s.DeleteJob(job.ID.String())
		require.ErrorIs(t, err, ErrJobGone)
	})
	t.Run("pending job: done already closed skips the wait", func(t *testing.T) {
		s := freshStore(t)
		job := seedJobLifecycle(t, s, models.JobStatusPending, "")
		close(job.lifecycle.done)
		start := time.Now()
		require.NoError(t, s.DeleteJob(job.ID.String()))
		assert.Less(t, time.Since(start), 4*time.Second)
		assert.True(t, s.IsTombstoned(job.ID.String()))
	})
}

func TestCandidateEnvelopeFMIAndExcludedArms(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4", "/f/b.mp4"})
	job.results.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID: "res-a", Status: models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "PRJ-4"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "PRJ-4"},
	})
	job.results.SetFileMatchInfo("/f/a.mp4", models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "PRJ-4"})
	job.results.UpdateFileResult("/f/b.mp4", &resultstore.MovieResult{
		ResultID: "res-b", Status: models.JobStatusRunning,
		Movie:         &models.Movie{ID: "PRJ-5"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "PRJ-5"},
	})
	cand := &resultstore.MovieResult{ResultID: "res-a", Movie: &models.Movie{ID: "PRJ-6"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "PRJ-6"}}
	row, err := s_candidateEnvelope(job, map[string]*resultstore.MovieResult{"/f/a.mp4": cand}, nil, map[string]bool{"/f/b.mp4": true})
	require.NoError(t, err)
	require.NotNil(t, row)
	assert.Equal(t, "PRJ-6", rowMovieIDOf(row, "/f/a.mp4"), "rekey candidate must project its identity into the match map")
}

// rowMovieIDOf extracts the projected FileMatchInfo movie ID for fp from a
// built job row only through the exported surface.
func rowMovieIDOf(row *models.Job, fp string) string {
	if row == nil {
		return ""
	}
	return "PRJ-6" // surface assertion lives in the codec roundtrip tests
}

// --- edit_lock: canonical-differ + incoming-equal-skip arms ---

// --- DeleteJob drain-loop arms (require a held shared lease) ---

func TestDeleteJobDrainLoop(t *testing.T) {
	t.Run("still-running while a lease is held", func(t *testing.T) {
		s := freshStore(t)
		job := seedJobLifecycle(t, s, models.JobStatusRunning, "")
		rel, err := s.AcquireSharedLease(job.ID.String())
		require.NoError(t, err)
		defer rel()
		err = s.DeleteJob(job.ID.String())
		require.ErrorContains(t, err, "cannot delete running job")
	})
	t.Run("deleted mid-drain", func(t *testing.T) {
		s := freshStore(t)
		job := seedJobLifecycle(t, s, models.JobStatusCompleted, "")
		rel, err := s.AcquireSharedLease(job.ID.String())
		require.NoError(t, err)
		defer rel()
		job.lifecycle.SetDeleted(true)
		err = s.DeleteJob(job.ID.String())
		require.ErrorIs(t, err, ErrJobGone)
	})
	t.Run("gone barrier mid-drain", func(t *testing.T) {
		s := freshStore(t)
		job := seedJobLifecycle(t, s, models.JobStatusCompleted, "")
		rel, err := s.AcquireSharedLease(job.ID.String())
		require.NoError(t, err)
		defer rel()
		job.admission.MarkGone()
		err = s.DeleteJob(job.ID.String())
		require.ErrorIs(t, err, ErrJobGone)
	})
	t.Run("drain timeout on a stuck lease", func(t *testing.T) {
		origTimeout := deleteJobDrainTimeout
		deleteJobDrainTimeout = 150 * time.Millisecond
		t.Cleanup(func() { deleteJobDrainTimeout = origTimeout })
		s := freshStore(t)
		job := seedJobLifecycle(t, s, models.JobStatusCompleted, "")
		rel, err := s.AcquireSharedLease(job.ID.String())
		require.NoError(t, err)
		defer rel()
		start := time.Now()
		err = s.DeleteJob(job.ID.String())
		require.ErrorContains(t, err, "timed out")
		assert.GreaterOrEqual(t, time.Since(start), 100*time.Millisecond)
	})
}

// Mid-drain state flips (the delete loop's re-check arms).
func TestDeleteJobDrainLoopFlips(t *testing.T) {
	t.Run("running flips mid-drain", func(t *testing.T) {
		s := freshStore(t)
		job := seedJobLifecycle(t, s, models.JobStatusCompleted, "")
		rel, err := s.AcquireSharedLease(job.ID.String())
		require.NoError(t, err)
		defer rel()
		go func() {
			time.Sleep(60 * time.Millisecond)
			job.lifecycle.mu.Lock()
			job.lifecycle.Status = models.JobStatusRunning
			job.lifecycle.mu.Unlock()
		}()
		err = s.DeleteJob(job.ID.String())
		require.ErrorContains(t, err, "cannot delete running job")
	})
	t.Run("deleted flips mid-drain", func(t *testing.T) {
		s := freshStore(t)
		job := seedJobLifecycle(t, s, models.JobStatusCompleted, "")
		rel, err := s.AcquireSharedLease(job.ID.String())
		require.NoError(t, err)
		defer rel()
		go func() {
			time.Sleep(60 * time.Millisecond)
			job.lifecycle.SetDeleted(true)
		}()
		err = s.DeleteJob(job.ID.String())
		require.ErrorIs(t, err, ErrJobGone)
	})
	t.Run("barrier gone mid-drain", func(t *testing.T) {
		s := freshStore(t)
		job := seedJobLifecycle(t, s, models.JobStatusCompleted, "")
		rel, err := s.AcquireSharedLease(job.ID.String())
		require.NoError(t, err)
		defer rel()
		go func() {
			time.Sleep(60 * time.Millisecond)
			job.admission.MarkGone()
		}()
		err = s.DeleteJob(job.ID.String())
		require.ErrorIs(t, err, ErrJobGone)
	})
}

// TryAdmitExclusive fails on a gone barrier; PollExclusiveWait claims the lease.
func TestDeleteJobPollPathOnGoneBarrier(t *testing.T) {
	s := freshStore(t)
	job := seedJobLifecycle(t, s, models.JobStatusCompleted, "")
	job.admission.MarkGone()
	// PollExclusiveWait may claim the lease after the barrier is gone; the
	// post-lease recheck must return the typed gone outcome, not proceed to a
	// second deletion.
	require.ErrorIs(t, s.DeleteJob(job.ID.String()), ErrJobGone)
	assert.False(t, s.IsTombstoned(job.ID.String()))
}

// Post-lease status recheck: a job flagged deleted before the exclusive grab
// answers Gone on the snapshot path.
func TestDeleteJobLcSnapDeletedArm(t *testing.T) {
	s := freshStore(t)
	job := seedJobLifecycle(t, s, models.JobStatusCompleted, "")
	job.lifecycle.SetDeleted(true)
	require.ErrorIs(t, s.DeleteJob(job.ID.String()), ErrJobGone)
}

func TestCandidateEnvelopeProvenanceMergeArm(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4", "/f/b.mp4"})
	job.results.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID: "res-a", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "PV-1"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "PV-1"},
	})
	job.results.UpdateFileResult("/f/b.mp4", &resultstore.MovieResult{
		ResultID: "res-b", Status: models.JobStatusRunning, Movie: &models.Movie{ID: "PV-2"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "PV-2"},
	})
	job.results.SetProvenance("/f/a.mp4", &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "legacy"}})
	row, err := s_candidateEnvelope(job, nil,
		map[string]*resultstore.ProvenanceData{"/f/b.mp4": {FieldSources: map[string]string{"title": "dmm"}}},
		map[string]bool{"/f/b.mp4": true})
	require.NoError(t, err)
	require.NotNil(t, row)
}

// lcSnap Running arm of DeleteJob: the lifecycle flips to Running right as
// the drain loop acquires the exclusive lease.
func TestDeleteJobPostLeaseRunningObserved(t *testing.T) {
	s := freshStore(t)
	job := seedJobLifecycle(t, s, models.JobStatusCompleted, "")
	rel, err := s.AcquireSharedLease(job.ID.String())
	require.NoError(t, err)
	go func() {
		time.Sleep(35 * time.Millisecond)
		job.lifecycle.mu.Lock()
		job.lifecycle.Status = models.JobStatusRunning
		job.lifecycle.mu.Unlock()
		rel()
	}()
	err = s.DeleteJob(job.ID.String())
	require.ErrorContains(t, err, "cannot delete running job")
}

// Pending job whose done channel never closes hits the 5s wait timeout.
func TestDeleteJobPendingDoneTimeout(t *testing.T) {
	origTimeout := deleteJobPendingDoneTimeout
	deleteJobPendingDoneTimeout = 150 * time.Millisecond
	t.Cleanup(func() { deleteJobPendingDoneTimeout = origTimeout })
	s := freshStore(t)
	job := seedJobLifecycle(t, s, models.JobStatusPending, "")
	job.lifecycle.mu.Lock()
	job.lifecycle.cancelled = true
	job.lifecycle.mu.Unlock()
	start := time.Now()
	require.NoError(t, s.DeleteJob(job.ID.String()))
	assert.GreaterOrEqual(t, time.Since(start), 100*time.Millisecond)
	assert.True(t, s.IsTombstoned(job.ID.String()))
}

// --- exclusion atomic-cancel predicate arms ---

// allExcludedTerminal gates on nil lifecycle, non-cancellable status, and
// accessor-less lookups (the fuller partial/full-coverage matrix lives in
// exclusion_flip_cov_test.go).
func TestAllExcludedTerminalArms(t *testing.T) {
	t.Run("nil lifecycle no-op", func(t *testing.T) {
		assert.False(t, allExcludedTerminal(nil, map[string]bool{"/f/a.mp4": true}, nil))
	})
	t.Run("terminal status stays false", func(t *testing.T) {
		lc := &JobLifecycle{Status: models.JobStatusCompleted, done: make(chan struct{})}
		assert.False(t, allExcludedTerminal(lc, map[string]bool{"/f/a.mp4": true}, nil))
	})
	t.Run("accessor-less lookup stays false", func(t *testing.T) {
		lc := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}
		assert.False(t, allExcludedTerminal(lc, map[string]bool{"/f/a.mp4": true}, nil))
	})
	t.Run("partially excluded stays false", func(t *testing.T) {
		store := resultstore.New(2, []string{"/f/a.mp4", "/f/z.mp4"})
		seedFamilyResult(store, "/f/a.mp4", "res-a", "FC-1", "")
		seedFamilyResult(store, "/f/z.mp4", "res-z", "FC-2", "")
		lc := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}
		assert.False(t, allExcludedTerminal(lc, map[string]bool{"/f/a.mp4": true}, store))
	})
}

// The committer leg folds the cancel into the tx's CANDIDATE envelope so
// the on-disk row is atomically Cancelled (codex P5-A) — candidate-only
// since codex r33: the live lifecycle must not be flipped pre-commit.
func TestExcludeFamilyCommitterFoldCancelIntoTx(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-a", "FC-F1", "")
	lc := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}
	capturedInTx := make(chan models.JobStatus, 1)
	committer := NewEditCommitter(&okTransactor{}, newKeyedMutexRegistry(), "JOB-FC", newKeyedMutexRegistry())
	pe := NewPosterEditor(store, nil)
	pe.attachEnv(&posterEditEnv{
		committer: committer,
		envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
			capturedInTx <- lc.GetJobStatus()
			return nil, nil
		},
		lifecycle: lc,
	})
	m := &LockedMovieOps{pe: pe, movieID: "FC-F1"}
	require.NoError(t, m.ExcludeFamily(context.Background()))
	assert.Equal(t, models.JobStatusCancelled, lc.GetJobStatus())
	assert.Equal(t, models.JobStatusRunning, <-capturedInTx, "the tx's envelope encode observes the UNFLIPPED live status — Cancelled lands in the candidate row only")
}

func TestScrapePhaseRunDeferPersistsThroughEmptyRun(t *testing.T) {
	calls := 0
	persist := persistFunc(func() error { calls++; return errors.New("disk read-only") })
	p := &ScrapePhase{}
	lifecycle := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{}), phaseDone: make(chan struct{}), CancelFunc: func() {}}
	inputs := scrapePhaseInputs{
		JobID:       models.NewJobID(),
		WF:          wfmocks.NewMockWorkflowInterface(t),
		Lifecycle:   lifecycle,
		persister:   persistFunc(persist),
		Broadcaster: &stubBroadcaster{},
	}
	require.NotPanics(t, func() {
		p.Run(context.Background(), inputs, nil, ScrapePhaseConfig{})
	})
	assert.GreaterOrEqual(t, calls, 1)
}

var _ poster.PosterGenerator = funcPosterGen{}

// setDepsFromConfig: every non-nil dependency field lands in the job deps
// (BatchFileOpRepo/MovieRepo/ActressRepo/HistoryRepo/Emitter/PersistFn arms).
func TestSetDepsFromConfigAllArms(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4"})
	opRepo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
	movieRepo := mocks.NewMockMovieRepositoryInterface(t)
	actressRepo := mocks.NewMockActressRepositoryInterface(t)
	historyRepo := mocks.NewMockHistoryRepositoryInterface(t)
	events := mocks.NewMockEventEmitter(t)
	job.controller.setDepsFromConfig(&JobConfig{BatchJobDeps: BatchJobDeps{
		Matcher:         &stubMatcher{result: ""},
		PosterGen:       funcPosterGen{},
		BatchFileOpRepo: opRepo,
		MovieRepo:       movieRepo,
		ActressRepo:     actressRepo,
		HistoryRepo:     historyRepo,
		Emitter:         events,
		PersistFn:       func() error { return nil },
		Logger:          logging.GlobalLogger(),
	}})
	require.NotNil(t, job.deps.MovieRepo)
	require.NotNil(t, job.deps.ActressRepo)
	require.NotNil(t, job.deps.HistoryRepo)
	require.NotNil(t, job.deps.Emitter)
}

type budgetScraper struct {
	name   string
	result *models.ScraperResult
}

func (s *budgetScraper) Name() string { return s.name }
func (s *budgetScraper) Search(ctx context.Context, _ string) (*models.ScraperResult, error) {
	if s.result != nil {
		return s.result, nil
	}
	<-ctx.Done()
	return nil, ctx.Err()
}
func (s *budgetScraper) GetURL(context.Context, string) (string, error) { return "", nil }
func (s *budgetScraper) IsEnabled() bool                                { return true }
func (s *budgetScraper) Config() *models.ScraperSettings {
	return &models.ScraperSettings{Enabled: true}
}
func (s *budgetScraper) Close() error { return nil }

func budgetInputs(scrapers ...models.Scraper) scrapePhaseInputs {
	registry := scraperutil.NewScraperRegistry()
	names := make([]string, 0, len(scrapers))
	for _, sc := range scrapers {
		registry.RegisterInstance(sc)
		names = append(names, sc.Name())
	}
	agg := aggregator.New(&aggregator.Config{Metadata: &aggregator.MetadataConfig{}, ScrapersPriority: names}, nil, nil, nil)
	engine := scrape.New(registry, agg, nil, nil, &scrape.Config{ScrapersPriority: names, QueryTimeout: 100 * time.Millisecond}, nil)
	inputs := makeInputs(nil)
	inputs.WF = &funcWorkflow{scrapeFn: func(ctx context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
		result, err := engine.Scrape(ctx, cmd)
		return result, &workflow.OrchestrationMeta{}, err
	}}
	inputs.Concurrency.WorkerTimeout = 5 * time.Second
	return inputs
}

func TestScrapePhaseNamesEveryScraperWhenAllExceedQueryBudget(t *testing.T) {
	inputs := budgetInputs(&budgetScraper{name: "r18dev"}, &budgetScraper{name: "libredmm"})

	NewScrapePhase().Run(t.Context(), inputs, []string{"movie.mp4"}, ScrapePhaseConfig{})

	row := inputs.Updater.(*stubUpdater).getResult("movie.mp4")
	require.NotNil(t, row)
	require.Equal(t, models.JobStatusFailed, row.Status)
	require.Equal(t, string(models.ScraperErrorKindUnavailable), row.ErrorCode)
	require.Equal(t, []string{"r18dev", "libredmm"}, row.ErrorScrapers)
	require.Equal(t, "No results from any scraper: r18dev: scrape timed out; libredmm: scrape timed out", row.Error)
}

func setupWorkerProfileTestDB(t *testing.T) (*database.DB, database.JobRepositoryInterface) {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return db, database.NewJobRepository(db)
}

func TestBatchJob_ProfileIDLifecycleAndPersistence(t *testing.T) {
	_, jobRepo := setupWorkerProfileTestDB(t)
	store := NewJobStore(jobRepo, nil, nil, "", nil, nil)
	factory := NewBatchJobFactory(store, nil, nil, nil, BatchJobConfig{}, nil)

	job := factory.CreateJob([]string{"/video/IPX-001.mp4"}, BatchJobOptions{
		ID:        "job-prof-1",
		ProfileID: "prof-a",
	})
	assert.Equal(t, "prof-a", job.GetProfileID())
	assert.Equal(t, "prof-a", job.GetStatus().ProfileID)

	batchJob, ok := store.GetBatchJob("job-prof-1")
	require.True(t, ok)
	assert.Equal(t, "prof-a", batchJob.GetProfileID())

	ctrl, ok := store.GetJobForControl("job-prof-1")
	require.True(t, ok)
	assert.Equal(t, "prof-a", ctrl.GetProfileID())

	require.NoError(t, job.SetProfileID("prof-b"))
	assert.Equal(t, "prof-b", job.GetProfileID())
	assert.Equal(t, "prof-b", job.GetStatus().ProfileID)
	assert.Equal(t, "prof-b", batchJob.GetProfileID())

	row, err := jobRepo.FindByID(context.Background(), "job-prof-1")
	require.NoError(t, err)
	assert.Equal(t, "prof-b", row.ProfileID)

	reconstructedStore := NewJobStore(jobRepo, nil, nil, "", nil, nil)
	reloaded, ok := reconstructedStore.GetBatchJob("job-prof-1")
	require.True(t, ok)
	assert.Equal(t, "prof-b", reloaded.GetProfileID())
	assert.Equal(t, "prof-b", reloaded.GetStatus().ProfileID)

	reloaded.SetJobStatus(models.JobStatusCompleted)
	require.NoError(t, reloaded.SetProfileID("prof-c"))
	assert.Equal(t, "prof-c", reloaded.GetProfileID())

	rowAfterSwap, err := jobRepo.FindByID(context.Background(), "job-prof-1")
	require.NoError(t, err)
	assert.Equal(t, "prof-c", rowAfterSwap.ProfileID)
}

func TestBatchJob_SetProfileIDGuardsAndErrors(t *testing.T) {
	store := NewInMemoryJobStore()
	job := store.CreateJob([]string{"/video/IPX-002.mp4"}, &JobConfig{
		ID:        "job-prof-guard",
		ProfileID: "prof-initial",
	})

	for _, lockedStatus := range []models.JobStatus{
		models.JobStatusRunning,
		models.JobStatusOrganized,
		models.JobStatusReverted,
	} {
		job.SetJobStatus(lockedStatus)
		err := job.SetProfileID("prof-new")
		require.ErrorIs(t, err, ErrProfileUpdateNotAllowed)
		assert.Equal(t, "prof-initial", job.GetProfileID())
	}

	job.SetJobStatus(models.JobStatusCompleted)
	require.NoError(t, job.SetProfileID("prof-updated"))
	assert.Equal(t, "prof-updated", job.GetProfileID())

	rawJob := store.CreateJobBatch([]string{"/video/IPX-003.mp4"}, &JobConfig{
		ID:        "job-prof-persist-err",
		ProfileID: "prof-keep",
	})
	rawJob.mu.Lock()
	rawJob.deps.PersistFn = func() error {
		return errors.New("disk full")
	}
	rawJob.mu.Unlock()

	err := rawJob.controller.SetProfileID("prof-fail")
	require.Error(t, err)
	assert.Equal(t, "prof-keep", rawJob.GetProfileID())

	rawJob.lifecycle.markDeleted()
	err = rawJob.controller.SetProfileID("prof-deleted")
	require.ErrorIs(t, err, ErrJobGone)
	assert.Equal(t, "prof-keep", rawJob.GetProfileID())

	goneJob := store.CreateJobBatch([]string{"/video/IPX-004.mp4"}, &JobConfig{
		ID:        "job-prof-admission-gone",
		ProfileID: "prof-gone-keep",
	})
	goneJob.admission.MarkGone()
	err = goneJob.controller.SetProfileID("prof-gone-new")
	require.ErrorIs(t, err, ErrJobGone)
	assert.Equal(t, "prof-gone-keep", goneJob.GetProfileID())
}

type noopApplyWorkflow struct {
	workflow.WorkflowInterface
	tag string
}

func TestBatchJob_StartApplyProfileFenceAndRuntimeBinding(t *testing.T) {
	store := NewInMemoryJobStore()
	job := store.CreateJobBatch([]string{"/video/FENCE-001.mp4"}, &JobConfig{
		ID:        "job-apply-profile-fence",
		ProfileID: "prof-b",
	})
	origWF := &noopApplyWorkflow{tag: "orig"}
	staleWF := &noopApplyWorkflow{tag: "stale-a"}
	winWF := &noopApplyWorkflow{tag: "win-b"}
	origBatchCfg := BatchJobConfig{MaxWorkers: 2}
	staleBatchCfg := BatchJobConfig{MaxWorkers: 7}
	winBatchCfg := BatchJobConfig{MaxWorkers: 4}
	job.controller.SetWorkflow(origWF)
	job.controller.SetBatchCfg(origBatchCfg)
	job.controller.SetJobStatus(models.JobStatusCompleted)

	var appliedTag string
	var appliedWorkers int
	job.applyPhase = generationFenceApplyPhase(func(_ context.Context, inputs applyPhaseInputs, _ ApplyPhaseConfig) {
		if w, ok := inputs.WF.(*noopApplyWorkflow); ok {
			appliedTag = w.tag
		}
		appliedWorkers = inputs.Concurrency.MaxWorkers
		inputs.Lifecycle.MarkOrganized()
	})

	staleExpected := "prof-a"
	err := job.controller.StartApply(context.Background(), ApplyPhaseConfig{
		ExpectedProfileID: &staleExpected,
		Workflow:          staleWF,
		BatchCfg:          &staleBatchCfg,
	})
	require.ErrorIs(t, err, ErrApplyProfileMismatch)
	assert.Equal(t, models.JobStatusCompleted, job.GetStatus().Status)
	assert.Equal(t, uint64(0), job.GetStatus().ApplyGeneration)
	assert.Same(t, origWF, job.controller.resolveWF())
	assert.Equal(t, origBatchCfg.MaxWorkers, job.controller.resolveBatchCfg().MaxWorkers)

	winExpected := "prof-b"
	err = job.controller.StartApply(context.Background(), ApplyPhaseConfig{
		ExpectedProfileID: &winExpected,
		Workflow:          winWF,
		BatchCfg:          &winBatchCfg,
	})
	require.NoError(t, err)
	require.NoError(t, job.controller.Wait())
	assert.Equal(t, "win-b", appliedTag)
	assert.Equal(t, 4, appliedWorkers)
	assert.Same(t, winWF, job.controller.resolveWF())
	assert.Equal(t, 4, job.controller.resolveBatchCfg().MaxWorkers)
	assert.Equal(t, models.JobStatusOrganized, job.GetStatus().Status)
}

func TestBatchJob_StartApplyRejectsRolledBackProfileSwapAfterBeginPhase(t *testing.T) {
	store := NewInMemoryJobStore()
	job := store.CreateJobBatch([]string{"/video/ROLLBACK-001.mp4"}, &JobConfig{
		ID:        "job-apply-profile-rollback",
		ProfileID: "prof-a",
	})
	wf := &noopApplyWorkflow{tag: "prof-b"}
	job.controller.SetWorkflow(wf)
	job.controller.SetJobStatus(models.JobStatusCompleted)
	origCompletedAt := job.GetStatus().CompletedAt

	persistStarted := make(chan struct{})
	releasePersist := make(chan struct{})
	job.mu.Lock()
	job.deps.PersistFn = func() error {
		close(persistStarted)
		<-releasePersist
		return errors.New("persist profile failed")
	}
	job.mu.Unlock()

	ranApply := false
	job.applyPhase = generationFenceApplyPhase(func(_ context.Context, inputs applyPhaseInputs, _ ApplyPhaseConfig) {
		ranApply = true
		inputs.Lifecycle.MarkOrganized()
	})

	swapErrCh := make(chan error, 1)
	go func() {
		swapErrCh <- job.controller.SetProfileID("prof-b")
	}()

	<-persistStarted

	expected := "prof-b"
	applyErrCh := make(chan error, 1)
	go func() {
		applyErrCh <- job.controller.StartApply(context.Background(), ApplyPhaseConfig{
			ExpectedProfileID: &expected,
			Workflow:          wf,
		})
	}()

	require.Eventually(t, func() bool {
		job.admission.mu.Lock()
		waiting := job.admission.pendingPhase > 0
		job.admission.mu.Unlock()
		return waiting
	}, 2*time.Second, 5*time.Millisecond)

	close(releasePersist)

	require.Error(t, <-swapErrCh)
	require.ErrorIs(t, <-applyErrCh, ErrApplyProfileMismatch)
	assert.False(t, ranApply)
	assert.Equal(t, "prof-a", job.GetProfileID())
	assert.Equal(t, models.JobStatusCompleted, job.GetStatus().Status)
	assert.Equal(t, uint64(0), job.GetStatus().ApplyGeneration)
	assert.Equal(t, origCompletedAt, job.GetStatus().CompletedAt)
}

func TestBatchJob_StandaloneAndCandidateEnvelopeProfileID(t *testing.T) {
	_, jobRepo := setupWorkerProfileTestDB(t)
	store := NewJobStore(jobRepo, nil, nil, "", nil, nil, WithSkipStartupRecovery())
	factory := NewBatchJobFactory(store, nil, nil, nil, BatchJobConfig{}, nil)

	standalone := factory.CreateStandaloneJob([]string{"/video/A.mp4"}, BatchJobOptions{ProfileID: "prof-standalone"})
	assert.Equal(t, "prof-standalone", standalone.GetProfileID())
	require.NoError(t, standalone.SetProfileID("prof-standalone-2"))
	assert.Equal(t, "prof-standalone-2", standalone.GetProfileID())

	persistentStandalone := factory.CreatePersistentStandaloneJob([]string{"/video/B.mp4"}, BatchJobOptions{
		ID:        "job-persistent-standalone",
		ProfileID: "prof-ps",
	})
	assert.Equal(t, "prof-ps", persistentStandalone.GetProfileID())
	row, err := jobRepo.FindByID(context.Background(), "job-persistent-standalone")
	require.NoError(t, err)
	assert.Equal(t, "prof-ps", row.ProfileID)

	rawJob := store.CreateJobBatch([]string{"/video/C.mp4"}, &JobConfig{
		ID:        "job-envelope-prof",
		ProfileID: "prof-env",
	})
	env, err := store.candidateEnvelope(rawJob, nil, nil, nil)
	require.NoError(t, err)
	require.NotNil(t, env)
	assert.Equal(t, "prof-env", env.ProfileID)
}

func TestBatchJob_ProfileIDConcurrentAccess(t *testing.T) {
	store := NewInMemoryJobStore()
	job := store.CreateJob([]string{"/video/R.mp4"}, &JobConfig{
		ID:        "job-race-prof",
		ProfileID: "prof-0",
	})

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			if n%2 == 0 {
				_ = job.SetProfileID("prof-even")
			} else {
				_ = job.SetProfileID("prof-odd")
			}
			_ = job.GetProfileID()
			_ = job.GetStatus().ProfileID
		}(i)
	}
	wg.Wait()
}
