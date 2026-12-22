package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/mocks"
	wfmocks "github.com/javinizer/javinizer-go/internal/mocks/workflow"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/videocollision"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

// stubApplyWorkflow implements workflow.WorkflowInterface for ApplyPhase tests.
// Only Apply is functional; other methods return nil/zero.
type stubApplyWorkflow struct {
	applyResult *workflow.ApplyResult
	applyErr    error
	applyCalled int
	lastCmd     workflow.ApplyCmd
	mu          sync.Mutex
}

func (s *stubApplyWorkflow) Scrape(_ context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	return nil, nil, nil
}

func (s *stubApplyWorkflow) Apply(_ context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	s.mu.Lock()
	s.applyCalled++
	s.lastCmd = cmd
	s.mu.Unlock()
	return s.applyResult, s.applyErr
}

func (s *stubApplyWorkflow) Preview(_ context.Context, _ workflow.PreviewCmd) (*workflow.PreviewResult, error) {
	return nil, nil
}

func (s *stubApplyWorkflow) Compare(_ context.Context, _ workflow.CompareCmd) (*workflow.CompareResult, error) {
	return nil, nil
}

func (s *stubApplyWorkflow) ScanAndMatch(_ context.Context, _ workflow.ScanAndMatchCmd) (*workflow.ScanAndMatchResult, error) {
	return nil, nil
}

func (s *stubApplyWorkflow) getLastCmd() workflow.ApplyCmd {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastCmd
}

func (s *stubApplyWorkflow) getApplyCalled() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.applyCalled
}

// makeApplyInputs creates standard applyPhaseInputs for testing.
func makeApplyInputs(wf workflow.WorkflowInterface) applyPhaseInputs {
	return applyPhaseInputs{
		JobID:       "test-apply-001",
		Concurrency: concurrencyConfig{MaxWorkers: 1, WorkerTimeout: 0},
		NFOEnabled:  true,
		WF:          wf,
		Results:     make(map[string]*resultstore.MovieResult),
		Excluded:    make(map[string]bool),
		Destination: "/output",
		Broadcaster: &stubBroadcaster{},
		Updater:     newStubUpdater(),
		Lifecycle:   &stubLifecycle{},
		persister:   nil,
	}
}

func TestApplyPhase_Run_OnFileProgressAdvancesPerFile(t *testing.T) {
	// OnFileProgress is the API-layer hook that broadcasts an incremental
	// WebSocket ProgressMessage (0-100) after each file's apply completes.
	// Without it, the only WS progress the frontend receives during organize is
	// the terminal 100% from OnPhaseComplete, so the bar jumps 0→100 — exactly
	// the user-reported bug. Asserts the hook fires once per processed file,
	// every call carries the correct total, and the processed counts are a
	// gap-free permutation of 1..N (each invocation receives a unique atomic
	// increment in completion order — set membership, not delivery order, is the
	// correct invariant under MaxWorkers > 1). Files are processed concurrently
	// (MaxWorkers > 1), so the hook is invoked from multiple goroutines;
	// collection is mutex-guarded to catch data races under -race.
	wf := &stubApplyWorkflow{
		applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "IPX-777"}},
	}
	inputs := makeApplyInputs(wf)
	inputs.Concurrency = concurrencyConfig{MaxWorkers: 4, WorkerTimeout: 0}
	for i := 0; i < 5; i++ {
		path := fmt.Sprintf("/source/IPX-777-%d.mp4", i)
		inputs.Results[path] = &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: "IPX-777"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "IPX-777"},
		}
	}

	var mu sync.Mutex
	var calls []struct {
		processed int
		total     int
	}
	NewApplyPhase().Run(context.Background(), inputs, ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true},
		MergeOptions:    workflow.MergeOptions{ForceOverwrite: true},
		Destination:     "/output",
		OnFileProgress: func(processed, total int) {
			mu.Lock()
			calls = append(calls, struct {
				processed int
				total     int
			}{processed, total})
			mu.Unlock()
		},
	})

	require.Len(t, calls, 5, "OnFileProgress must fire once per file (5 files)")
	for _, c := range calls {
		assert.Equal(t, 5, c.total, "every call must carry the total file count")
		assert.GreaterOrEqual(t, c.processed, 1, "processed must be >= 1")
		assert.LessOrEqual(t, c.processed, 5, "processed must not exceed total")
	}
	// The processed values are a permutation of 1..5 (one per file, assigned
	// atomically in completion order) — verify the set is exactly {1,2,3,4,5}.
	// Set membership (not ordered sequence) is the correct check: under
	// MaxWorkers:4 completion order is nondeterministic, but each atomic
	// increment yields a unique gap-free value, so the set must be {1..5}.
	seen := make(map[int]bool, 5)
	for _, c := range calls {
		seen[c.processed] = true
	}
	assert.Equal(t, map[int]bool{1: true, 2: true, 3: true, 4: true, 5: true}, seen,
		"processed counts must be exactly 1..5 with no duplicates or gaps")
}

func TestApplyPhase_Run_OnFileProgressFiresOnFailedApply(t *testing.T) {
	// MAJOR-T3 guard: a file counts as processed whether its apply SUCCEEDED or
	// FAILED — the bar tracks throughput, not success rate. OnFileProgress is
	// invoked after applyFile returns regardless of outcome, so it must fire once
	// per eligible file even when every apply errors. A regression that moved the
	// call inside the success branch would stop advancing the bar on any failed
	// file and pass the rest of the suite — this test fails in that case.
	wf := &stubApplyWorkflow{applyErr: fmt.Errorf("disk full")}
	inputs := makeApplyInputs(wf)
	for i := 0; i < 3; i++ {
		path := fmt.Sprintf("/source/IPX-777-%d.mp4", i)
		inputs.Results[path] = &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: "IPX-777"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "IPX-777"},
		}
	}
	var (
		mu      sync.Mutex
		calls   []int
		maxSeen int
	)
	NewApplyPhase().Run(context.Background(), inputs, ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true},
		MergeOptions:    workflow.MergeOptions{ForceOverwrite: true},
		Destination:     "/output",
		OnFileProgress: func(processed, total int) {
			mu.Lock()
			calls = append(calls, processed)
			if processed > maxSeen {
				maxSeen = processed
			}
			mu.Unlock()
		},
	})
	require.Len(t, calls, 3, "OnFileProgress must fire once per file even when all applies fail")
	assert.Equal(t, 3, maxSeen, "final processed must reach the total despite all failures")
	seen := make(map[int]bool, 3)
	for _, p := range calls {
		seen[p] = true
	}
	assert.Equal(t, map[int]bool{1: true, 2: true, 3: true}, seen,
		"processed counts must be a gap-free permutation of 1..3 (throughput, not success)")
}

func TestApplyPhase_Run_OnFileProgressCancelledAtFanoutEndSkipsPhaseComplete(t *testing.T) {
	// Cancellation guard: when ctx is cancelled, Run's post-fanout ctx.Err()
	// branch calls MarkCancelled and returns BEFORE invoking OnPhaseComplete (no
	// terminal 100% broadcast on cancel). This tests the “ctx already cancelled
	// when fanout completes” path, NOT mid-flight cancellation: stubApplyWorkflow
	// ignores ctx and boundedFanOut does not short-circuit in-flight work, so all
	// items run to completion and OnFileProgress fires for each before the
	// cancellation check. (Mid-flight abort is a boundedFanOut property, not an
	// apply-phase one, and is out of scope here.) Asserts: all 3 files are
	// processed (fileCalls==3), processed never exceeds total, OnPhaseComplete is
	// skipped, and MarkCancelled is set. The frontend's poll loop detects the
	// 'cancelled' job status and finalizes failure, so no terminal WS progress is
	// wanted on cancel.
	wf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "IPX-777"}}}
	inputs := makeApplyInputs(wf)
	for i := 0; i < 3; i++ {
		path := fmt.Sprintf("/source/IPX-777-%d.mp4", i)
		inputs.Results[path] = &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: "IPX-777"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "IPX-777"},
		}
	}
	var (
		mu               sync.Mutex
		fileCalls        int
		phaseCompleteCnt int
		maxProcessed     int
	)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // pre-cancelled: fanout still runs all items (boundedFanOut ignores ctx for dispatch)
	NewApplyPhase().Run(ctx, inputs, ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true},
		MergeOptions:    workflow.MergeOptions{ForceOverwrite: true},
		Destination:     "/output",
		OnFileProgress: func(processed, total int) {
			mu.Lock()
			fileCalls++
			if processed > maxProcessed {
				maxProcessed = processed
			}
			mu.Unlock()
		},
		OnPhaseComplete: func(organized, failed int) {
			mu.Lock()
			phaseCompleteCnt++
			mu.Unlock()
		},
	})
	lc := inputs.Lifecycle.(*stubLifecycle)
	assert.True(t, lc.cancelled, "cancelled ctx must MarkCancelled")
	assert.False(t, lc.organized, "must not mark organized on cancel")
	assert.False(t, lc.completed, "must not mark completed on cancel")
	assert.Equal(t, 3, fileCalls, "all items complete before the cancellation check, so OnFileProgress fires for each")
	assert.Equal(t, 0, phaseCompleteCnt, "OnPhaseComplete must NOT fire on cancellation (no terminal 100%)")
	assert.LessOrEqual(t, maxProcessed, 3, "processed must never exceed total even on cancel")
}

func TestApplyPhase_Run_SkipsExcluded(t *testing.T) {
	wf := &stubApplyWorkflow{
		applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "IPX-777"}},
	}
	inputs := makeApplyInputs(wf)
	inputs.Results["/source/IPX-777.mp4"] = &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/source/IPX-777.mp4", MovieID: "IPX-777"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "IPX-777"},
	}
	inputs.Excluded["/source/IPX-777.mp4"] = true

	NewApplyPhase().Run(context.Background(), inputs, ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true},
		MergeOptions:    workflow.MergeOptions{ForceOverwrite: true},
		Destination:     "/output",
	})

	assert.Equal(t, 0, wf.getApplyCalled(), "Workflow.Apply should NOT be called for excluded files")
}

func TestApplyPhase_Run_SkipsNilMovie(t *testing.T) {
	wf := &stubApplyWorkflow{
		applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "IPX-777"}},
	}
	inputs := makeApplyInputs(wf)
	inputs.Results["/source/IPX-777.mp4"] = &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/source/IPX-777.mp4", MovieID: "IPX-777"},
		Status:        models.JobStatusCompleted,
		Movie:         nil, // nil movie — should be skipped
	}

	NewApplyPhase().Run(context.Background(), inputs, ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true},
		MergeOptions:    workflow.MergeOptions{ForceOverwrite: true},
		Destination:     "/output",
	})

	assert.Equal(t, 0, wf.getApplyCalled(), "Workflow.Apply should NOT be called for nil movie")
}

func TestApplyPhase_Run_SkipsFailedResult(t *testing.T) {
	wf := &stubApplyWorkflow{
		applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "IPX-777"}},
	}
	inputs := makeApplyInputs(wf)
	inputs.Results["/source/IPX-777.mp4"] = &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/source/IPX-777.mp4", MovieID: "IPX-777"},
		Status:        models.JobStatusFailed, // failed — should be skipped
		Movie:         &models.Movie{ID: "IPX-777"},
	}

	NewApplyPhase().Run(context.Background(), inputs, ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true},
		MergeOptions:    workflow.MergeOptions{ForceOverwrite: true},
		Destination:     "/output",
	})

	assert.Equal(t, 0, wf.getApplyCalled(), "Workflow.Apply should NOT be called for failed results")
}

// Per DEEP-6: TestApplyPhase_Run_IgnoresConfigWF removed — WF override field
// deleted from ApplyPhaseConfig. WF is now resolved at the factory/job level via
// SetWorkflow, not passed through phase config overrides.

// TestApplyPhase_Run_CancellationMarksCancelled is a regression test for the
// apply-cancellation status. A mid-apply cancellation is not an organize
// failure: the file was scraped successfully, just not organized. The per-file
// FileResult must be JobStatusCancelled (mirroring scrape_phase.go), NOT
// JobStatusFailed. Old OrganizeTask returned the error to the pool without
// relabelling the row, so cancelled-but-scraped files stayed Completed.
func TestApplyPhase_Run_OnFileOrganizeStartFiresPerFile(t *testing.T) {
	// Part B guard: OnFileOrganizeStart fires at the TOP of applyFile, before
	// any work, so the frontend "Current Activity" card can show which file is
	// being organized (verbose organize progress: "Organizing <file>"). Asserts
	// the hook fires once per eligible file and carries the source file path.
	// The nil-guard is pinned separately in TestApplyPhase_Run_OnFileOrganizeStartNilIsNoOp.
	wf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "IPX-777"}}}
	inputs := makeApplyInputs(wf)
	for i := 0; i < 3; i++ {
		path := fmt.Sprintf("/source/IPX-777-%d.mp4", i)
		inputs.Results[path] = &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: "IPX-777"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "IPX-777"},
		}
	}

	var mu sync.Mutex
	var starts []string
	NewApplyPhase().Run(context.Background(), inputs, ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true},
		MergeOptions:    workflow.MergeOptions{ForceOverwrite: true},
		Destination:     "/output",
		OnFileOrganizeStart: func(filePath string) {
			mu.Lock()
			starts = append(starts, filePath)
			mu.Unlock()
		},
	})

	require.Len(t, starts, 3, "OnFileOrganizeStart must fire once per eligible file")
	seen := make(map[string]bool, 3)
	for _, p := range starts {
		assert.True(t, strings.HasPrefix(p, "/source/IPX-777-"), "start must carry the source file path, got %q", p)
		assert.True(t, strings.HasSuffix(p, ".mp4"), "start must carry the file extension")
		seen[p] = true
	}
	assert.Len(t, seen, 3, "each file must produce a distinct start event")
}

func TestCountRemainingApplyFailures_TracksLiveWritebackAndOutcomes(t *testing.T) {
	store := resultstore.New(2, []string{"/prior-failure", "/skipped-failure"})
	store.UpdateFileResult("/prior-failure", &resultstore.MovieResult{
		Status: models.JobStatusCompleted,
		Movie:  &models.Movie{ID: "prior"},
	})
	store.UpdateFileResult("/skipped-failure", &resultstore.MovieResult{
		Status: models.JobStatusFailed,
		Movie:  &models.Movie{ID: "skipped"},
	})
	inputs := applyPhaseInputs{
		Results: map[string]*resultstore.MovieResult{
			"/prior-failure":    {Status: models.JobStatusFailed, Movie: &models.Movie{ID: "prior"}},
			"/skipped-failure":  {Status: models.JobStatusFailed, Movie: &models.Movie{ID: "skipped"}},
			"/scrape-failure":   {Status: models.JobStatusFailed}, // no Movie: ineligible for apply
			"/excluded-failure": {Status: models.JobStatusFailed, Movie: &models.Movie{ID: "excluded"}},
		},
		Excluded: map[string]bool{"/excluded-failure": true},
		Updater:  store,
	}
	outcomes := []applyFileOutcome{
		{FilePath: "/prior-failure", Success: true},
		{FilePath: "/skipped-failure", Success: true},
		{FilePath: "/apply-failure", Failed: true},
		{FilePath: "/apply-panic", Panic: true},
	}

	// Only the live Completed row is cleared. A workflow success whose write-back
	// was skipped must remain retryable, while nil-movie scrape failures stay out.
	assert.Equal(t, int64(3), countRemainingApplyFailures(inputs, outcomes))
}

// --- ApplyPhase miss lines: dry run, worker timeout, PreApplyFunc,
// PostApplyFunc, context.DeadlineExceeded, AtomicUpdateFileResult with result,
// panic recovery, destination fallback logic ---

// Verify that errors.Is works correctly with DeadlineExceeded
var _ error = context.DeadlineExceeded

// TestBuildApplyCmd_InPlaceModeOverride_FallsBackToSourceDir covers the
// in-place destPath fallback branch in buildApplyCmd:
//
//	if destPath == "" {
//	    if mode := cfg.OperationModeOverride; mode != "" && mode.RequiresOrganize() {
//	        destPath = sourceDir
//	    } else if cfg.OrganizeOptions.Skip {
//	        destPath = sourceDir
//	    }
//	}
//
// The worker package's tests never exercised the
// `mode != "" && mode.RequiresOrganize()` branch — they always set
// cfg.Destination (or inputs.Destination), so the empty-destPath fallback was
// never reached with an in-place override mode. This test passes an in-place
// mode that RequiresOrganize() (in-place-norenamefolder) with empty Destination
// on both cfg and inputs, and asserts DestPath falls back to the source file's
// directory so downstream download/NFO steps resolve a real directory.
func TestBuildApplyCmd_InPlaceModeOverride_FallsBackToSourceDir(t *testing.T) {
	wf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "IPX-777"}}}
	inputs := makeApplyInputs(wf)
	inputs.Destination = "" // no global destination either → fallback branch reached

	const filePath = "/source/folder/IPX-777.mp4"
	sourceDir := filepath.Dir(filePath)
	movie := &models.Movie{ID: "IPX-777", Title: "Test Movie"}
	fileResult := &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: filePath, MovieID: "IPX-777"},
		Status:        models.JobStatusCompleted,
		Movie:         movie,
	}

	cfg := ApplyPhaseConfig{
		OrganizeOptions:       workflow.OrganizeOptions{MoveFiles: true},
		Destination:           "", // empty → fallback engaged
		OperationModeOverride: operationmode.OperationModeInPlaceNoRenameFolder,
	}

	applyCmd, afc, shouldExecute := buildApplyCmd(filePath, movie, fileResult, inputs, cfg, context.Background())
	require.True(t, shouldExecute, "no PreApply hook → should execute")
	assert.Equal(t, sourceDir, applyCmd.DestPath,
		"in-place override mode requiring organize must fall back to the source file's dir when Destination is empty")
	assert.Equal(t, sourceDir, afc.Destination)
	assert.Equal(t, operationmode.OperationModeInPlaceNoRenameFolder, applyCmd.OperationMode,
		"override mode must propagate onto ApplyCmd.OperationMode")
}

// TestBuildApplyCmd_InPlaceModeOverride_SkipBranchStillHonored pins the sibling
// `else if cfg.OrganizeOptions.Skip` branch is NOT taken when an in-place
// override mode is present (the override branch wins), confirming the new
// branch is distinct from the legacy Skip-based fallback.
func TestBuildApplyCmd_InPlaceModeOverride_SkipBranchStillHonored(t *testing.T) {
	wf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "IPX-777"}}}
	inputs := makeApplyInputs(wf)
	inputs.Destination = ""

	const filePath = "/source/folder/IPX-777.mp4"
	sourceDir := filepath.Dir(filePath)
	movie := &models.Movie{ID: "IPX-777"}
	fileResult := &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: filePath, MovieID: "IPX-777"},
		Status:        models.JobStatusCompleted,
		Movie:         movie,
	}

	// No override + Skip=true → legacy Skip fallback branch.
	cfg := ApplyPhaseConfig{
		OrganizeOptions:       workflow.OrganizeOptions{Skip: true},
		Destination:           "",
		OperationModeOverride: "",
	}

	applyCmd, _, shouldExecute := buildApplyCmd(filePath, movie, fileResult, inputs, cfg, context.Background())
	require.True(t, shouldExecute)
	assert.Equal(t, sourceDir, applyCmd.DestPath,
		"legacy Skip fallback must still resolve DestPath to the source dir when no override is set")
}

// primingStubWorkflow extends stubApplyWorkflow with the optional
// workflow.DuplicatePrimingPlanner seam, recording priming attempts in call
// order and any Apply dispatched before every priming completed. planBlock
// models a ctx-AWARE slow planner (unblocks only when its ctx is done) and
// planDelay a ctx-IGNORANT one (burns wall clock past any deadline); both
// record the priming ctx's deadline and their own elapsed spend so tests can
// pin the per-file priming budget boundary and its charging (codex P2, PR
// #241 F1).
type primingStubWorkflow struct {
	stubApplyWorkflow
	planErrOn map[string]bool
	planPanic map[string]bool
	planBlock map[string]bool
	planDelay map[string]time.Duration

	mu             sync.Mutex
	primeCalls     []string
	primeDeadline  map[string]time.Time
	primeStart     map[string]time.Time
	primeElapsed   map[string]time.Duration
	applyCmds      []workflow.ApplyCmd
	earlyApply     []string
	applyDeadlines map[string]time.Time
	applyStarts    map[string]time.Time
	applyEntryErrs map[string]error
	total          int
}

func (s *primingStubWorkflow) PlanDuplicatePriming(ctx context.Context, cmd workflow.ApplyCmd) (organizer.DuplicatePriming, error) {
	start := time.Now()
	deadline, _ := ctx.Deadline()
	s.mu.Lock()
	src := cmd.Match.Path
	s.primeCalls = append(s.primeCalls, src)
	if s.primeStart == nil {
		s.primeStart = make(map[string]time.Time)
		s.primeDeadline = make(map[string]time.Time)
		s.primeElapsed = make(map[string]time.Duration)
	}
	s.primeStart[src] = start
	s.primeDeadline[src] = deadline
	block := s.planBlock[src]
	delay := s.planDelay[src]
	s.mu.Unlock()

	if block {
		// A ctx-aware slow planner: unblocks exactly when ITS priming ctx is
		// done (the per-file budget firing, or the batch ctx canceling).
		<-ctx.Done()
		s.mu.Lock()
		s.primeElapsed[src] = time.Since(start)
		s.mu.Unlock()
		return organizer.DuplicatePriming{}, ctx.Err()
	}
	if delay > 0 {
		// A ctx-IGNORANT slow planner: burns wall clock past its deadline.
		time.Sleep(delay)
	}

	s.mu.Lock()
	s.primeElapsed[src] = time.Since(start)
	panics := s.planPanic[src]
	errs := s.planErrOn[src]
	s.mu.Unlock()
	if panics {
		panic("priming plan boom for " + src)
	}
	if errs {
		return organizer.DuplicatePriming{}, fmt.Errorf("plan boom for %s", src)
	}
	return organizer.DuplicatePriming{
		SourcePath: src,
		TargetPath: filepath.Join(cmd.DestPath, strings.ToLower(cmd.Match.MovieID)+".mkv"),
		WillMove:   true,
	}, nil
}

// primingObservation returns the priming-ctx state one plan call observed:
// its own start, the ctx deadline it was handed, and its measured spend.
func (s *primingStubWorkflow) primingObservation(path string) (start time.Time, deadline time.Time, elapsed time.Duration, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	start, ok = s.primeStart[path]
	return start, s.primeDeadline[path], s.primeElapsed[path], ok
}

func (s *primingStubWorkflow) Apply(ctx context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	s.mu.Lock()
	if len(s.primeCalls) < s.total {
		s.earlyApply = append(s.earlyApply, cmd.Match.Path)
	}
	s.applyCmds = append(s.applyCmds, cmd)
	if s.applyStarts == nil {
		s.applyStarts = make(map[string]time.Time)
	}
	s.applyStarts[cmd.Match.Path] = time.Now()
	if s.applyEntryErrs == nil {
		s.applyEntryErrs = make(map[string]error)
	}
	s.applyEntryErrs[cmd.Match.Path] = ctx.Err()
	if deadline, ok := ctx.Deadline(); ok {
		if s.applyDeadlines == nil {
			s.applyDeadlines = make(map[string]time.Time)
		}
		s.applyDeadlines[cmd.Match.Path] = deadline
	}
	s.mu.Unlock()
	return s.stubApplyWorkflow.Apply(ctx, cmd)
}

func (s *primingStubWorkflow) applyDeadlineFor(path string) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	deadline, ok := s.applyDeadlines[path]
	return deadline, ok
}

// applyObservationsFor returns the task-context state the Apply entry
// observed for one file: dispatch start, ctx error at entry (nil while the
// budget is live), and the ctx deadline.
func (s *primingStubWorkflow) applyObservationsFor(path string) (start time.Time, entryErr error, deadline time.Time, hasDeadline bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	deadline, hasDeadline = s.applyDeadlines[path]
	return s.applyStarts[path], s.applyEntryErrs[path], deadline, hasDeadline
}

func (s *primingStubWorkflow) snapshot() (primeCalls []string, applyCmds []workflow.ApplyCmd, early []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.primeCalls...), append([]workflow.ApplyCmd(nil), s.applyCmds...), append([]string(nil), s.earlyApply...)
}

// TestApplyPhase_Run_PrimingSkipsUnexecutableAndUnplannableItems pins the two
// priming skip legs: a PreApply-declined item registers no claim (and never
// applies), while a planning failure only forfeits priming — the item still
// applies and fails through its own identical plan error.
func TestApplyPhase_Run_PrimingSkipsUnexecutableAndUnplannableItems(t *testing.T) {
	wf := &primingStubWorkflow{total: 2, planErrOn: map[string]bool{"/source/bad.mp4": true}}
	wf.applyResult = &workflow.ApplyResult{Movie: &models.Movie{ID: "M-100"}}
	inputs := makeApplyInputs(wf)
	inputs.Concurrency = concurrencyConfig{MaxWorkers: 2, WorkerTimeout: 0}
	for _, p := range []string{"/source/skip.mp4", "/source/bad.mp4", "/source/good.mp4"} {
		inputs.Results[p] = &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: p, MovieID: "M-100"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "M-100"},
		}
	}

	NewApplyPhase().Run(context.Background(), inputs, ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true},
		Destination:     "/output",
		PreApplyFunc: func(_ context.Context, afc *ApplyFileContext) error {
			if afc.FilePath == "/source/skip.mp4" {
				return fmt.Errorf("skip this file")
			}
			return nil
		},
	})

	primeCalls, applyCmds, _ := wf.snapshot()
	assert.Equal(t, []string{"/source/bad.mp4", "/source/good.mp4"}, primeCalls,
		"sorted priming attempts skip hook-declined items and continue past plan failures")
	appliedPaths := make([]string, 0, len(applyCmds))
	for _, cmd := range applyCmds {
		appliedPaths = append(appliedPaths, cmd.Match.Path)
	}
	assert.ElementsMatch(t, []string{"/source/bad.mp4", "/source/good.mp4"}, appliedPaths,
		"a plan failure forfeits priming but never drops the item from apply")
}

// TestApplyPhase_Run_PrimingHookRespectsPerFileTimeout pins codex r2 P2: the
// priming-time PreApply invocation runs under the SAME per-file execution
// boundary as the worker path — a hook blocking on ctx deadline burns only
// its own WorkerTimeout budget; the rest of the batch prepares and applies
// normally instead of stalling behind the raw batch context.
func TestApplyPhase_Run_PrimingHookRespectsPerFileTimeout(t *testing.T) {
	const blocked, good = "/source/a-blocked.mp4", "/source/b-good.mp4"
	const perFile = 150 * time.Millisecond

	wf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "M-100"}}}
	inputs := makeApplyInputs(wf)
	inputs.Concurrency = concurrencyConfig{MaxWorkers: 2, WorkerTimeout: perFile}
	for _, p := range []string{blocked, good} {
		inputs.Results[p] = &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: p, MovieID: "M-100"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "M-100"},
		}
	}

	start := time.Now()
	var hookDeadline time.Time
	var hookHasDeadline bool
	var organized, failed int
	NewApplyPhase().Run(context.Background(), inputs, ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true},
		Destination:     "/output",
		PreApplyFunc: func(ctx context.Context, afc *ApplyFileContext) error {
			if afc.FilePath != blocked {
				return nil
			}
			hookDeadline, hookHasDeadline = ctx.Deadline()
			<-ctx.Done() // blocks ONLY until the per-file budget expires
			return ctx.Err()
		},
		OnPhaseComplete: func(o, f int) { organized, failed = o, f },
	})
	elapsed := time.Since(start)

	require.True(t, hookHasDeadline, "the priming hook receives a per-file WorkerTimeout context, not the raw batch context")
	assert.WithinDuration(t, start.Add(perFile), hookDeadline, 100*time.Millisecond,
		"the hook context deadline is the per-file budget, measured from file preparation")
	assert.Less(t, elapsed, 5*time.Second,
		"the whole batch is bounded by the blocked hook's per-file budget — the batch context never leaks in")
	require.Equal(t, 1, wf.getApplyCalled(), "other files apply unaffected")
	assert.Equal(t, good, wf.getLastCmd().Match.Path)
	assert.Equal(t, 1, organized)
	assert.Equal(t, 0, failed, "a hook declining execution (here: past its budget) skips the file, mirroring the hook-error contract")
	assert.True(t, inputs.Lifecycle.(*stubLifecycle).organized)
}

// TestApplyPhase_Run_PrimingHookPanicRecordsPerFileFailure pins codex r2 P2:
// a panicking priming-time PreApply hook is recovered under withFileRecovery
// semantics — the failure is written back and broadcast, the batch
// continues, and the file counts as exactly one failed outcome instead of
// aborting every remaining file.
func TestApplyPhase_Run_PrimingHookPanicRecordsPerFileFailure(t *testing.T) {
	const panics, good = "/source/a-panics.mp4", "/source/b-good.mp4"

	wf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "M-100"}}}
	inputs := makeApplyInputs(wf)
	inputs.Concurrency = concurrencyConfig{MaxWorkers: 2, WorkerTimeout: 0}
	for _, p := range []string{panics, good} {
		inputs.Results[p] = &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: p, MovieID: "M-100"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "M-100"},
		}
	}

	hookCalls := 0
	var organized, failed int
	NewApplyPhase().Run(context.Background(), inputs, ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true},
		Destination:     "/output",
		PreApplyFunc: func(_ context.Context, afc *ApplyFileContext) error {
			hookCalls++
			if afc.FilePath == panics {
				panic("priming hook boom")
			}
			return nil
		},
		OnPhaseComplete: func(o, f int) { organized, failed = o, f },
	})

	assert.Equal(t, 2, hookCalls, "every hook still runs exactly once per file — the panic skips only its own file")
	require.Equal(t, 1, wf.getApplyCalled(), "the batch continues and the healthy file applies")
	assert.Equal(t, good, wf.getLastCmd().Match.Path)
	assert.Equal(t, 1, organized, "the healthy file's success is unaffected by the panicked sibling")
	assert.Equal(t, 1, failed, "the panicking hook records exactly one per-file failure")

	row := inputs.Updater.(*stubUpdater).getResult(panics)
	require.NotNil(t, row, "recovery writes the failure back, mirroring the worker panic path")
	assert.Equal(t, models.JobStatusFailed, row.Status)
	assert.Contains(t, row.Error, "priming hook boom")
	assert.False(t, inputs.Lifecycle.(*stubLifecycle).organized, "a recorded failure keeps the job out of Organized")
	assert.True(t, inputs.Lifecycle.(*stubLifecycle).completed)
}

// floorRecordingWorkflow routes Apply through a REAL organizer on an afero
// filesystem (same wiring as the #241 dup-waiter tests) while recording the
// task context's entry state, so the F5 floor test can pin the observable
// contract: an essentially-expired context at Apply entry and zero
// filesystem mutation behind it. Single-file fixtures only: no mutex.
type floorRecordingWorkflow struct {
	organizerBackedWorkflow
	calls       int
	startedAt   time.Time
	deadline    time.Time
	hasDeadline bool
	entryErr    error
}

func (w *floorRecordingWorkflow) Apply(ctx context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	w.calls++
	w.startedAt = time.Now()
	w.entryErr = ctx.Err()
	w.deadline, w.hasDeadline = ctx.Deadline()
	return w.organizerBackedWorkflow.Apply(ctx, cmd)
}

// TestApplyPhase_Run_HookBurningFullBudgetYieldsFloorApplyContext pins the
// F5 floor (codex P2, PR #241): a file whose own PreApply hook already
// consumed — here OVERSHOT by pointedly ignoring its context — the whole
// WorkerTimeout gets an apply budget clamped at applyBudgetFloor. The floor
// keeps the derived duration non-negative (never a deadline before the
// task's own start), so WithDeadline cancels synchronously at construction:
// the workflow observes context.DeadlineExceeded from its first instruction,
// the real organizer returns before ANY filesystem mutation, and — honoring
// F4 — no second full timeout materializes for apply.
func TestApplyPhase_Run_HookBurningFullBudgetYieldsFloorApplyContext(t *testing.T) {
	const perFile = 200 * time.Millisecond
	const src = "/in/A.mkv"

	fsys := afero.NewMemMapFs()
	require.NoError(t, fsys.MkdirAll("/in", 0o755))
	require.NoError(t, afero.WriteFile(fsys, src, []byte("a-bytes"), 0o644))
	org := organizer.NewOrganizer(fsys, &organizer.Config{
		FolderFormat:  "<ID>",
		FileFormat:    "<ID>",
		RenameFile:    true,
		OperationMode: operationmode.OperationModeOrganize,
	}, nil, nil)
	wf := &floorRecordingWorkflow{organizerBackedWorkflow: organizerBackedWorkflow{fs: fsys, org: org}}

	inputs := makeApplyInputs(wf)
	inputs.Concurrency = concurrencyConfig{MaxWorkers: 1, WorkerTimeout: perFile}
	inputs.Results[src] = &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: src, Name: "A.mkv", Extension: ".mkv", MovieID: "ABC-123"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "ABC-123", Title: "Floor Case"},
	}

	var organized, failed int
	NewApplyPhase().Run(context.Background(), inputs, ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true},
		Destination:     "/dest",
		PreApplyFunc: func(_ context.Context, _ *ApplyFileContext) error {
			// Deliberately NOT ctx-aware: the hook overshoots its own budget
			// (perFile) by ~2.75x (>> Windows ~15.6ms tick either side) —
			// the concrete shape of "hook consumed most of the timeout" (F4).
			time.Sleep(550 * time.Millisecond)
			return nil
		},
		OnPhaseComplete: func(o, f int) { organized, failed = o, f },
	})

	require.Equal(t, 1, wf.calls, "apply still runs once — the budget clamps, it never vetoes")
	// Expired at start BY CONSTRUCTION: the zero-remaining WithDeadline
	// cancels synchronously, so the ctx error predates any workflow work.
	assert.ErrorIs(t, wf.entryErr, context.DeadlineExceeded,
		"a hook burning the full budget leaves an essentially-expired apply context")
	require.True(t, wf.hasDeadline)
	// The floor IS the task start: deadline ≈ startedAt + applyBudgetFloor —
	// never earlier (no time travel), never a fresh full grant.
	assert.WithinDuration(t, wf.startedAt.Add(applyBudgetFloor), wf.deadline, 100*time.Millisecond,
		"the floored deadline is exactly the task start — non-negative duration, no second grant")

	// The apply failed THROUGH the deadline, and no filesystem mutation
	// happened behind it: the organizer's entry ctx recheck returned before
	// planning or moving anything.
	row := inputs.Updater.(*stubUpdater).getResult(src)
	require.NotNil(t, row, "the deadline failure is written back")
	assert.Equal(t, models.JobStatusFailed, row.Status)
	assert.Contains(t, row.Error, "timed out")
	content, err := afero.ReadFile(fsys, src)
	require.NoError(t, err, "the source file is untouched")
	assert.Equal(t, []byte("a-bytes"), content)
	exists, existsErr := afero.Exists(fsys, "/dest/ABC-123/ABC-123.mkv")
	require.NoError(t, existsErr)
	assert.False(t, exists, "no organized output was produced behind the floored context")

	assert.Equal(t, 0, organized)
	assert.Equal(t, 1, failed)
	lc := inputs.Lifecycle.(*stubLifecycle)
	assert.False(t, lc.organized)
	assert.True(t, lc.completed)
}

// TestApplyPhase_Run_PrimingTimeoutRecordsRecoverableFailure pins codex P2
// (PR #241, F1): the priming call runs under the file's OWN remaining budget
// on a per-file context — never the raw batch context — so a ctx-aware slow
// planner unblocks when ITS priming deadline fires, leaving the batch alive.
// The file skips priming, records exactly ONE recoverable failure (mirroring
// the panic-recovery outcome shape minus the panic flag: written back as
// Failed with the timeout message, broadcast as StepFailed, replayed by its
// worker instead of re-executing), and the batch primes/applies the rest.
func TestApplyPhase_Run_PrimingTimeoutRecordsRecoverableFailure(t *testing.T) {
	const slow, good = "/source/a-slow-prime.mp4", "/source/b-good.mp4"
	const perFile = 300 * time.Millisecond

	wf := &primingStubWorkflow{total: 2, planBlock: map[string]bool{slow: true}}
	wf.applyResult = &workflow.ApplyResult{Movie: &models.Movie{ID: "M-100"}}
	inputs := makeApplyInputs(wf)
	inputs.Concurrency = concurrencyConfig{MaxWorkers: 2, WorkerTimeout: perFile}
	for _, p := range []string{slow, good} {
		inputs.Results[p] = &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: p, MovieID: "M-100"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "M-100"},
		}
	}

	var organized, failed int
	start := time.Now()
	NewApplyPhase().Run(context.Background(), inputs, ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true},
		Destination:     "/output",
		OnPhaseComplete: func(o, f int) { organized, failed = o, f },
	})
	elapsed := time.Since(start)

	primeCalls, applyCmds, _ := wf.snapshot()
	assert.Equal(t, []string{slow, good}, primeCalls,
		"every item's priming is still attempted exactly once, in sorted order")
	require.Len(t, applyCmds, 1)
	assert.Equal(t, good, applyCmds[0].Match.Path,
		"the timed-out file is never executed; the healthy file applies normally")
	assert.Less(t, elapsed, 5*time.Second,
		"the priming ctx canceled at its own deadline — the batch never stalled behind the raw batch context")

	// The priming deadline is the file's OWN remaining budget (its hook was
	// instant, so ≈ the full WorkerTimeout) measured from ITS priming start —
	// an interval pin, not a strict clock Less (Windows-safe).
	primeStart, primeDeadline, _, ok := wf.primingObservation(slow)
	require.True(t, ok, "the slow file's priming ran")
	assert.WithinDuration(t, primeStart.Add(perFile), primeDeadline, 250*time.Millisecond,
		"priming ran under a per-file ctx bounded by the file's own WorkerTimeout share")

	assert.Equal(t, 1, organized, "the healthy file's success is unaffected by the priming-timeout sibling")
	assert.Equal(t, 1, failed, "the priming timeout records exactly one per-file failure")

	row := inputs.Updater.(*stubUpdater).getResult(slow)
	require.NotNil(t, row, "the recoverable failure is written back, mirroring the planning-panic path")
	assert.Equal(t, models.JobStatusFailed, row.Status)
	assert.Contains(t, row.Error, "duplicate preflight planning timed out",
		"the failure is a recoverable priming timeout, not a panic")
	assert.NotContains(t, row.Error, "panic")

	broadcaster := inputs.Broadcaster.(*stubBroadcaster)
	foundFailureBroadcast := false
	for _, evt := range broadcaster.events {
		if evt.Step == StepFailed && evt.MovieID == "M-100" && strings.Contains(evt.Message, "planning timed out") {
			foundFailureBroadcast = true
		}
	}
	assert.True(t, foundFailureBroadcast,
		"the timeout is broadcast exactly like a recovered planning panic")

	lc := inputs.Lifecycle.(*stubLifecycle)
	assert.False(t, lc.failed, "the phase main body survives: no job-sinking failure")
	assert.False(t, lc.organized, "a recorded failure keeps the job out of Organized")
	assert.True(t, lc.completed)
}

type downloadAndOrganizeWorkflow struct {
	org *organizer.Organizer
	dl  *downloader.Downloader
}

func (w *downloadAndOrganizeWorkflow) Scrape(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	return nil, nil, nil
}

func (w *downloadAndOrganizeWorkflow) Preview(context.Context, workflow.PreviewCmd) (*workflow.PreviewResult, error) {
	return nil, nil
}

func (w *downloadAndOrganizeWorkflow) Compare(context.Context, workflow.CompareCmd) (*workflow.CompareResult, error) {
	return nil, nil
}

func (w *downloadAndOrganizeWorkflow) ScanAndMatch(context.Context, workflow.ScanAndMatchCmd) (*workflow.ScanAndMatchResult, error) {
	return nil, nil
}

func (w *downloadAndOrganizeWorkflow) PlanDuplicatePriming(ctx context.Context, cmd workflow.ApplyCmd) (organizer.DuplicatePriming, error) {
	plan, err := w.org.PlanOrganize(ctx, organizer.OrganizeCmd{
		Match:            cmd.Match,
		Movie:            cmd.Movie,
		DestDir:          cmd.DestPath,
		ForceUpdate:      cmd.Organize.ForceUpdate,
		MoveFiles:        cmd.Organize.MoveFiles,
		OperationMode:    cmd.OperationMode,
		DuplicateTracker: cmd.Organize.DuplicateTracker,
	})
	if err != nil {
		return organizer.DuplicatePriming{}, err
	}
	return organizer.DuplicatePriming{
		SourcePath: plan.SourcePath,
		TargetPath: plan.TargetPath,
		WillMove:   plan.WillMove,
	}, nil
}

func (w *downloadAndOrganizeWorkflow) Apply(ctx context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	res, err := w.org.Organize(ctx, organizer.OrganizeCmd{
		Match:            cmd.Match,
		Movie:            cmd.Movie,
		DestDir:          cmd.DestPath,
		ForceUpdate:      cmd.Organize.ForceUpdate,
		MoveFiles:        cmd.Organize.MoveFiles,
		OperationMode:    cmd.OperationMode,
		DuplicateTracker: cmd.Organize.DuplicateTracker,
	})
	if err != nil {
		return nil, err
	}
	_, dlErr := w.dl.Download(ctx, downloader.DownloadCmd{
		Movie:                  cmd.Movie,
		DestDir:                res.FolderPath,
		OverwriteExistingMedia: cmd.OverwriteExistingMedia,
		Dedup:                  cmd.Dedup,
		DedupOwnerKey:          cmd.DedupOwnerKey,
		DedupLogicalKey:        cmd.DedupLogicalKey,
	})
	if dlErr != nil {
		return nil, dlErr
	}
	return &workflow.ApplyResult{Movie: cmd.Movie, OrganizeResult: res}, nil
}

func TestApplyPhase_StationaryResidentAndEarlierMover_NoDownloadOwnerDeadlock(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0xFF, 0xD9})
	}))
	defer srv.Close()

	for _, maxWorkers := range []int{1, 2} {
		name := "single-worker"
		if maxWorkers > 1 {
			name = "multi-worker"
		}
		t.Run(name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			dest := "/zzz/dest"
			moverPath := "/aaa/ABC-123.mkv"
			residentPath := filepath.Join(dest, "ABC-123", "ABC-123.mkv")
			require.NoError(t, fs.MkdirAll(filepath.Dir(moverPath), 0o755))
			require.NoError(t, fs.MkdirAll(filepath.Dir(residentPath), 0o755))
			require.NoError(t, afero.WriteFile(fs, moverPath, []byte("mover"), 0o644))
			require.NoError(t, afero.WriteFile(fs, residentPath, []byte("resident"), 0o644))

			org := organizer.NewOrganizer(fs, &organizer.Config{
				FolderFormat:  "<ID>",
				FileFormat:    "<ID>",
				RenameFile:    true,
				OperationMode: operationmode.OperationModeOrganize,
			}, nil, nil)
			dlCfg := &downloader.Config{
				DownloadPoster: true,
				PosterFormat:   "<ID>-poster.jpg",
			}
			dl := downloader.NewDownloader(srv.Client(), fs, dlCfg, nil)
			wf := &downloadAndOrganizeWorkflow{org: org, dl: dl}

			inputs := makeApplyInputs(wf)
			inputs.Concurrency = concurrencyConfig{MaxWorkers: maxWorkers, WorkerTimeout: 2 * time.Second}
			inputs.Destination = dest
			for _, p := range []string{moverPath, residentPath} {
				m := &models.Movie{
					ID:    "ABC-123",
					Title: "Test",
				}
				m.Poster.PosterURL = srv.URL + "/poster.jpg"
				inputs.Results[p] = &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{Path: p, Name: filepath.Base(p), Extension: ".mkv", MovieID: "ABC-123"},
					Status:        models.JobStatusCompleted,
					Movie:         m,
				}
			}
			var failed sync.Map
			cfg := ApplyPhaseConfig{
				OrganizeOptions:        workflow.OrganizeOptions{MoveFiles: true},
				Download:               true,
				OverwriteExistingMedia: true,
				Destination:            dest,
				OnFileFailed:           func(filePath, errMsg string) { failed.Store(filePath, errMsg) },
			}

			done := make(chan struct{})
			go func() {
				defer close(done)
				NewApplyPhase().Run(context.Background(), inputs, cfg)
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatalf("apply phase deadlocked with MaxWorkers=%d", maxWorkers)
			}

			_, residentFailed := failed.Load(residentPath)
			assert.False(t, residentFailed, "stationary resident must succeed without deadlocking on mover's download claim")
		})
	}
}

type failingOwnerDownloadWorkflow struct {
	failPath string
	dl       *downloader.Downloader
}

func (w *failingOwnerDownloadWorkflow) Scrape(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	return nil, nil, nil
}

func (w *failingOwnerDownloadWorkflow) Preview(context.Context, workflow.PreviewCmd) (*workflow.PreviewResult, error) {
	return nil, nil
}

func (w *failingOwnerDownloadWorkflow) Compare(context.Context, workflow.CompareCmd) (*workflow.CompareResult, error) {
	return nil, nil
}

func (w *failingOwnerDownloadWorkflow) ScanAndMatch(context.Context, workflow.ScanAndMatchCmd) (*workflow.ScanAndMatchResult, error) {
	return nil, nil
}

func (w *failingOwnerDownloadWorkflow) Apply(ctx context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	if cmd.Match.Path == w.failPath {
		return nil, errors.New("organize failed before download")
	}
	_, dlErr := w.dl.Download(ctx, downloader.DownloadCmd{
		Movie:                  cmd.Movie,
		DestDir:                cmd.DestPath,
		OverwriteExistingMedia: cmd.OverwriteExistingMedia,
		Dedup:                  cmd.Dedup,
		DedupOwnerKey:          cmd.DedupOwnerKey,
		DedupLogicalKey:        cmd.DedupLogicalKey,
	})
	if dlErr != nil {
		return nil, dlErr
	}
	return &workflow.ApplyResult{Movie: cmd.Movie}, nil
}

func TestApplyPhase_PreApplyRekeyOwnerFailureReleasesPostHookClaim(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0xFF, 0xD9})
	}))
	defer srv.Close()

	fs := afero.NewMemMapFs()
	dest := "/dest"
	require.NoError(t, fs.MkdirAll(dest, 0o755))

	dl := downloader.NewDownloader(srv.Client(), fs, &downloader.Config{
		DownloadPoster: true,
		PosterFormat:   "<ID>-poster.jpg",
	}, nil)

	ownerPath := "/src/a-part1.mkv"
	siblingPath := "/src/b-part2.mkv"
	wf := &failingOwnerDownloadWorkflow{failPath: ownerPath, dl: dl}

	inputs := makeApplyInputs(wf)
	inputs.Concurrency = concurrencyConfig{MaxWorkers: 2, WorkerTimeout: 2 * time.Second}
	inputs.Destination = dest
	for _, p := range []string{ownerPath, siblingPath} {
		m := &models.Movie{ID: "OLD-100", Title: "Test"}
		m.Poster.PosterURL = srv.URL + "/poster.jpg"
		inputs.Results[p] = &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: p, Name: filepath.Base(p), Extension: ".mkv", MovieID: "OLD-100"},
			Status:        models.JobStatusCompleted,
			Movie:         m,
		}
	}

	var failed sync.Map
	cfg := ApplyPhaseConfig{
		Download:               true,
		OverwriteExistingMedia: true,
		Destination:            dest,
		PreApplyFunc: func(_ context.Context, afc *ApplyFileContext) error {
			rekeyed := afc.Movie.Clone()
			rekeyed.ID = "NEW-200"
			afc.Movie = rekeyed
			afc.Match.MovieID = "NEW-200"
			return nil
		},
		OnFileFailed: func(filePath, errMsg string) { failed.Store(filePath, errMsg) },
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		NewApplyPhase().Run(context.Background(), inputs, cfg)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("apply phase deadlocked waiting for rekeyed owner download claim")
	}

	_, ownerFailed := failed.Load(ownerPath)
	_, siblingFailed := failed.Load(siblingPath)
	assert.True(t, ownerFailed)
	assert.False(t, siblingFailed)
	exists, err := afero.Exists(fs, filepath.Join(dest, "NEW-200-poster.jpg"))
	require.NoError(t, err)
	assert.True(t, exists)
}

// organizerBackedWorkflow drives the apply phase with a REAL organizer (#241
// P2): apply commands route into organizer.Organize so the batch's shared
// duplicate tracker exercises its terminal-gated observation for real.
// vanishBeforeApply deletes a source right before its worker runs (the
// codex P2 vanish-between-prime-and-execute window); panicBeforeApply
// panics before the organizer is even reached (the owner-never-finishes
// window the apply phase's recovery boundary must close out).
type organizerBackedWorkflow struct {
	org               *organizer.Organizer
	fs                afero.Fs
	vanishBeforeApply map[string]bool
	panicBeforeApply  map[string]bool
	// Rendezvous seams (windows-ci flake fix, #248): the resident-gate tests
	// must RELATE the sibling workers' apply legs without sleep margins.
	// applyReturnSignal[path] closes when path's apply leg RETURNS — i.e.
	// after vanish/validation and the tracker's settle-or-release all
	// completed inside its Organize call — while waitForApplyReturn[path]
	// blocks path's leg at ENTRY until the channel closes. Scheduling order
	// alone cannot do this: on a coarse-timer loaded runner a concurrent
	// mover can run its whole plan-before-observe while the resident's leg
	// still waits to START, planning against a destination the resident's
	// vanish has not cleared yet — the stale plan-time occupation conflict
	// then survives the ghost release and fails the promoted mover in normal
	// mode (the exact CI failure shape: destination left EMPTY after both
	// legs). The rendezvous also preserves the single-worker deadlock pin:
	// if residents-first fan-out ordering ever regressed, the blocked leg
	// deadlocks and the deadline runner fires.
	applyReturnSignal  map[string]chan struct{}
	waitForApplyReturn map[string]chan struct{}
}

func (w *organizerBackedWorkflow) Scrape(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	return nil, nil, nil
}

func (w *organizerBackedWorkflow) organizeCmd(cmd workflow.ApplyCmd) organizer.OrganizeCmd {
	return organizer.OrganizeCmd{
		Match:            cmd.Match,
		Movie:            cmd.Movie,
		DestDir:          cmd.DestPath,
		ForceUpdate:      cmd.Organize.ForceUpdate,
		MoveFiles:        cmd.Organize.MoveFiles,
		LinkMode:         cmd.Organize.LinkMode,
		DryRun:           cmd.DryRun,
		OperationMode:    cmd.OperationMode,
		ForceRenameFile:  cmd.Organize.ForceRenameFile,
		DuplicateTracker: cmd.Organize.DuplicateTracker,
	}
}

func (w *organizerBackedWorkflow) Apply(ctx context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	if ch := w.waitForApplyReturn[cmd.Match.Path]; ch != nil {
		<-ch
	}
	if ch := w.applyReturnSignal[cmd.Match.Path]; ch != nil {
		defer close(ch)
	}
	if w.panicBeforeApply[cmd.Match.Path] {
		panic("owner apply boom")
	}
	if w.vanishBeforeApply[cmd.Match.Path] {
		_ = w.fs.Remove(cmd.Match.Path)
	}
	res, err := w.org.Organize(ctx, w.organizeCmd(cmd))
	if err != nil {
		return nil, err
	}
	return &workflow.ApplyResult{Movie: cmd.Movie, OrganizeResult: res}, nil
}

func (w *organizerBackedWorkflow) Preview(context.Context, workflow.PreviewCmd) (*workflow.PreviewResult, error) {
	return nil, nil
}

func (w *organizerBackedWorkflow) Compare(context.Context, workflow.CompareCmd) (*workflow.CompareResult, error) {
	return nil, nil
}

func (w *organizerBackedWorkflow) ScanAndMatch(context.Context, workflow.ScanAndMatchCmd) (*workflow.ScanAndMatchResult, error) {
	return nil, nil
}

// PlanDuplicatePriming mirrors applyOrchImpl.planDuplicatePriming: the
// read-only plan plus the source-existence gate, so a claimant — mover or
// stationary resident alike (codex P2, PR #241 F1) — whose source is gone
// at priming time registers nothing.
func (w *organizerBackedWorkflow) PlanDuplicatePriming(ctx context.Context, cmd workflow.ApplyCmd) (organizer.DuplicatePriming, error) {
	if cmd.Organize.Skip {
		return organizer.DuplicatePriming{}, nil
	}
	plan, err := w.org.PlanOrganize(ctx, w.organizeCmd(cmd))
	if err != nil {
		return organizer.DuplicatePriming{}, err
	}
	if plan.TargetPath != "" && !w.org.PlanSourceExists(plan) {
		return organizer.DuplicatePriming{}, nil
	}
	return organizer.DuplicatePriming{
		SourcePath: plan.SourcePath,
		TargetPath: plan.TargetPath,
		WillMove:   plan.WillMove,
	}, nil
}

func w241DupPhaseFixture(t *testing.T, wf *organizerBackedWorkflow, maxWorkers int, force bool) (applyPhaseInputs, ApplyPhaseConfig, afero.Fs, string, *sync.Map) {
	t.Helper()
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/in", 0o755))
	require.NoError(t, afero.WriteFile(fs, "/in/A.mkv", []byte("a-bytes"), 0o644))
	require.NoError(t, afero.WriteFile(fs, "/in/B.mkv", []byte("b-bytes"), 0o644))
	wf.fs = fs
	wf.org = organizer.NewOrganizer(fs, &organizer.Config{
		FolderFormat:  "<ID>",
		FileFormat:    "<ID>",
		RenameFile:    true,
		OperationMode: operationmode.OperationModeOrganize,
	}, nil, nil)

	dest := filepath.Join(t.TempDir(), "dest")
	inputs := makeApplyInputs(wf)
	inputs.Concurrency = concurrencyConfig{MaxWorkers: maxWorkers, WorkerTimeout: 0}
	inputs.Destination = dest
	for _, p := range []string{"/in/A.mkv", "/in/B.mkv"} {
		inputs.Results[p] = &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: p, Name: filepath.Base(p), Extension: ".mkv", MovieID: "ABC-123"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "ABC-123", Title: "Shared Destination"},
		}
	}
	failed := &sync.Map{}
	cfg := ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true, ForceUpdate: force},
		Destination:     dest,
		OnFileFailed:    func(filePath, errMsg string) { failed.Store(filePath, errMsg) },
	}
	return inputs, cfg, fs, dest, failed
}

// runW241PhaseWithDeadline runs the apply phase on a helper goroutine so a
// claim-handling regression surfaces as a bounded deadline failure instead
// of a stuck test process (#241 P2 no-deadlock pin).
func runW241PhaseWithDeadline(t *testing.T, inputs applyPhaseInputs, cfg ApplyPhaseConfig) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		NewApplyPhase().Run(context.Background(), inputs, cfg)
	}()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("apply phase deadlocked waiting on duplicate claims (#241 P2)")
	}
}

// TestApplyPhase_OwnerVanishesMidBatch_LaterClaimantMoves is the #241 P2
// headline regression end to end: the sorted-first (primed) owner's source
// vanishes between priming and execute; the other claimant — possibly
// already blocked on the still-owned key — must be promoted and actually
// move the file, in both authorization modes.
func TestApplyPhase_OwnerVanishesMidBatch_LaterClaimantMoves(t *testing.T) {
	for _, force := range []bool{false, true} {
		mode := "normal mode"
		if force {
			mode = "force mode"
		}
		t.Run(mode, func(t *testing.T) {
			wf := &organizerBackedWorkflow{vanishBeforeApply: map[string]bool{"/in/A.mkv": true}}
			inputs, cfg, fs, dest, failed := w241DupPhaseFixture(t, wf, 2, force)

			runW241PhaseWithDeadline(t, inputs, cfg)

			content, err := afero.ReadFile(fs, filepath.Join(dest, "ABC-123", "ABC-123.mkv"))
			require.NoError(t, err, "the valid later claimant's bytes land on the shared destination")
			assert.Equal(t, []byte("b-bytes"), content)
			_, statErr := fs.Stat("/in/B.mkv")
			assert.Error(t, statErr, "the promoted claimant really moved out of its source")
			ownerSrc, readErr := afero.ReadFile(fs, "/in/A.mkv")
			require.Error(t, readErr, "the vanished owner's source stays gone")
			assert.Nil(t, ownerSrc)
			failMsg, failedA := failed.Load("/in/A.mkv")
			assert.True(t, failedA, "the vanished owner records its apply failure")
			_, failedB := failed.Load("/in/B.mkv")
			assert.False(t, failedB, "the later claimant succeeds in %s: %v", mode, failMsg)
		})
	}
}

// TestApplyPhase_OwnerPanicReleasesClaims is the #241 P2 owner-never-finishes
// pin: the primed owner's worker panics BEFORE the organizer runs, so only
// the apply phase's recovery-boundary claim close-out can free the key — the
// blocked claimant must still be promoted and move the file.
func TestApplyPhase_OwnerPanicReleasesClaims(t *testing.T) {
	wf := &organizerBackedWorkflow{panicBeforeApply: map[string]bool{"/in/A.mkv": true}}
	inputs, cfg, fs, dest, _ := w241DupPhaseFixture(t, wf, 2, false)

	runW241PhaseWithDeadline(t, inputs, cfg)

	content, err := afero.ReadFile(fs, filepath.Join(dest, "ABC-123", "ABC-123.mkv"))
	require.NoError(t, err, "the claimed destination is never left empty behind a panicked owner")
	assert.Equal(t, []byte("b-bytes"), content)
	ownerSrc, readErr := afero.ReadFile(fs, "/in/A.mkv")
	require.NoError(t, readErr)
	assert.Equal(t, []byte("a-bytes"), ownerSrc, "the panicked owner never touched its source")
}

// TestApplyPhase_MaxWorkers1SequentialDuplicateSemantics pins the #241 P2
// compatibility clause: with one worker the sorted owner completes before
// the loser ever starts, so the terminal gate never blocks and today's
// outcomes stand byte for byte.
func TestApplyPhase_MaxWorkers1SequentialDuplicateSemantics(t *testing.T) {
	t.Run("normal mode: winner moves, loser duplicate-conflicts", func(t *testing.T) {
		wf := &organizerBackedWorkflow{}
		inputs, cfg, fs, dest, failed := w241DupPhaseFixture(t, wf, 1, false)

		runW241PhaseWithDeadline(t, inputs, cfg)

		content, err := afero.ReadFile(fs, filepath.Join(dest, "ABC-123", "ABC-123.mkv"))
		require.NoError(t, err)
		assert.Equal(t, []byte("a-bytes"), content, "the sorted winner moves as today")
		loserSrc, readErr := afero.ReadFile(fs, "/in/B.mkv")
		require.NoError(t, readErr)
		assert.Equal(t, []byte("b-bytes"), loserSrc, "the losing duplicate's source is untouched")
		failMsg, failedB := failed.Load("/in/B.mkv")
		require.True(t, failedB, "the loser still duplicate-conflicts")
		assert.Contains(t, failMsg.(string), "ABC-123")
		_, failedA := failed.Load("/in/A.mkv")
		assert.False(t, failedA)
	})

	t.Run("force mode: winner moves, loser warns and skips", func(t *testing.T) {
		wf := &organizerBackedWorkflow{}
		inputs, cfg, fs, dest, failed := w241DupPhaseFixture(t, wf, 1, true)

		runW241PhaseWithDeadline(t, inputs, cfg)

		content, err := afero.ReadFile(fs, filepath.Join(dest, "ABC-123", "ABC-123.mkv"))
		require.NoError(t, err)
		assert.Equal(t, []byte("a-bytes"), content)
		loserSrc, readErr := afero.ReadFile(fs, "/in/B.mkv")
		require.NoError(t, readErr)
		assert.Equal(t, []byte("b-bytes"), loserSrc)
		_, failedA := failed.Load("/in/A.mkv")
		_, failedB := failed.Load("/in/B.mkv")
		assert.False(t, failedA || failedB, "an authorized duplicate still warns instead of failing")
	})
}

// w241ResidentPhaseFixture builds the codex P2 (PR #241 F1) resident-gate
// collision: a batch that CONTAINS the already-organized resident (its file
// sits at its computed destination) PLUS a mover whose plan computes the
// same destination. The destination root deliberately sorts AFTER the
// mover's /in path, so without the apply phase's residents-first scheduling
// a single-worker run would deadlock on the pending parked claim.
func w241ResidentPhaseFixture(t *testing.T, wf *organizerBackedWorkflow, maxWorkers int, force bool) (applyPhaseInputs, ApplyPhaseConfig, afero.Fs, string, string, *sync.Map) {
	t.Helper()
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/in", 0o755))
	require.NoError(t, afero.WriteFile(fs, "/in/B.mkv", []byte("b-bytes"), 0o644))
	wf.fs = fs
	wf.org = organizer.NewOrganizer(fs, &organizer.Config{
		FolderFormat:  "<ID>",
		FileFormat:    "<ID>",
		RenameFile:    true,
		OperationMode: operationmode.OperationModeOrganize,
	}, nil, nil)

	dest := filepath.Join(t.TempDir(), "dest")
	residentPath := filepath.Join(dest, "ABC-123", "ABC-123.mkv")
	require.NoError(t, fs.MkdirAll(filepath.Dir(residentPath), 0o755))
	require.NoError(t, afero.WriteFile(fs, residentPath, []byte("resident-bytes"), 0o644))

	inputs := makeApplyInputs(wf)
	inputs.Concurrency = concurrencyConfig{MaxWorkers: maxWorkers, WorkerTimeout: 0}
	inputs.Destination = dest
	for _, p := range []string{"/in/B.mkv", residentPath} {
		inputs.Results[p] = &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: p, Name: filepath.Base(p), Extension: ".mkv", MovieID: "ABC-123"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "ABC-123", Title: "Shared Destination"},
		}
	}
	failed := &sync.Map{}
	cfg := ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true, ForceUpdate: force},
		Destination:     dest,
		OnFileFailed:    func(filePath, errMsg string) { failed.Store(filePath, errMsg) },
	}
	return inputs, cfg, fs, dest, residentPath, failed
}

// TestApplyPhase_ResidentGate_ValidResidentKeepsItsBytes pins the F1
// resident-valid half end to end: the mover's apply leg rendezvous-waits on
// the resident's leg RETURNING (its parked claim settled terminal-success
// inside Organize — multi-worker the blocked mover resumes against an
// already-settled claim; single-worker residents-first scheduling has the
// resident validate before the mover starts), so the mover's duplicate
// outcome resolves only AFTER the resident's own terminal success — the
// resident's bytes stay put and the mover duplicates (normal mode: conflict
// failure; force mode: warning + skip) identically at every worker count.
// No sleep margin: the verdict the rendezvous meets is terminal-equivalent
// to the mid-validation blocked-observe verdict by claim construction, and
// sleeping could never order the mover's plan against the resident's fs
// state anyway (windows-ci flake fix, #248).
func TestApplyPhase_ResidentGate_ValidResidentKeepsItsBytes(t *testing.T) {
	for _, maxWorkers := range []int{1, 2} {
		for _, force := range []bool{false, true} {
			t.Run(workerForceName(maxWorkers, force), func(t *testing.T) {
				wf := &organizerBackedWorkflow{}
				inputs, cfg, fs, _, residentPath, failed := w241ResidentPhaseFixture(t, wf, maxWorkers, force)
				residentReturned := make(chan struct{})
				wf.applyReturnSignal = map[string]chan struct{}{residentPath: residentReturned}
				wf.waitForApplyReturn = map[string]chan struct{}{"/in/B.mkv": residentReturned}

				runW241PhaseWithDeadline(t, inputs, cfg)

				content, err := afero.ReadFile(fs, residentPath)
				require.NoError(t, err)
				assert.Equal(t, []byte("resident-bytes"), content,
					"the validated resident's bytes stay put — the mover never replaces them")
				moverSrc, readErr := afero.ReadFile(fs, "/in/B.mkv")
				require.NoError(t, readErr)
				assert.Equal(t, []byte("b-bytes"), moverSrc, "the duplicated mover's source is untouched")
				_, failedResident := failed.Load(residentPath)
				assert.False(t, failedResident, "the present resident validates and never fails")
				failMsg, failedMover := failed.Load("/in/B.mkv")
				if force {
					assert.False(t, failedMover, "force mode demotes the mover's duplicate to a warning + skip")
				} else {
					require.True(t, failedMover, "normal mode duplicate-conflicts the mover once the resident settles")
					assert.Contains(t, failMsg.(string), "ABC-123")
				}
			})
		}
	}
}

// TestApplyPhase_GhostResidentGate_MoverLandsBytes pins the F1 headline
// regression end to end: the resident's source vanishes between the pre-park
// verification and its own validation; the mover — which under a born-settled
// parked claim would have verdicted skip and FINISHED, leaving the
// destination empty — now gates on the resident's terminal failure, promotes
// onto the released key, and lands its bytes. Identical at every worker
// count and in both authorization modes (the resident path sorts AFTER the
// mover, additionally pinning the residents-first single-worker scheduling).
//
// Choreography is rendezvous-based (windows-ci flake fix, #248): the mover's
// leg waits on the resident's leg RETURNING — vanish, ghost-gate release, and
// standby promotion all complete inside it — so the mover plans against the
// destination's POST-release truth. Without the rendezvous nothing ordered
// the resident's vanish against the mover's plan: a concurrent mover could
// plan while the destination was still occupied and carry a stale plan-time
// occupation conflict (normal mode only — ForceUpdate suppresses it,
// single-worker schedules the resident first) past its own promotion into a
// fatal "organization validation failed" — the destination left EMPTY behind
// a promoted mover is exactly the failure this test asserts against, so the
// plan/execute legs must be deterministic, not sleep-margined. The promotion
// machinery itself stays fully exercised: priming parks the pending ghost
// claim with the mover as ordered standby, the ghost release promotes it,
// and only a released parked claim lets the mover's bytes land (a
// born-settled claim still verdicts duplicate and fails the destination
// read below; a never-released one trips the deadline runner).
func TestApplyPhase_GhostResidentGate_MoverLandsBytes(t *testing.T) {
	for _, maxWorkers := range []int{1, 2} {
		for _, force := range []bool{false, true} {
			t.Run(workerForceName(maxWorkers, force), func(t *testing.T) {
				wf := &organizerBackedWorkflow{}
				inputs, cfg, fs, _, residentPath, failed := w241ResidentPhaseFixture(t, wf, maxWorkers, force)
				wf.vanishBeforeApply = map[string]bool{residentPath: true}
				residentReturned := make(chan struct{})
				wf.applyReturnSignal = map[string]chan struct{}{residentPath: residentReturned}
				wf.waitForApplyReturn = map[string]chan struct{}{"/in/B.mkv": residentReturned}

				runW241PhaseWithDeadline(t, inputs, cfg)

				content, err := afero.ReadFile(fs, residentPath)
				require.NoError(t, err, "the mover's bytes land on the released ghost destination")
				assert.Equal(t, []byte("b-bytes"), content)
				_, statErr := fs.Stat("/in/B.mkv")
				assert.Error(t, statErr, "the promoted mover really moved out of its source")
				_, failedResident := failed.Load(residentPath)
				assert.True(t, failedResident, "the vanished resident records its apply failure")
				_, failedMover := failed.Load("/in/B.mkv")
				assert.False(t, failedMover, "the mover executes instead of dying on the ghost's claim")
			})
		}
	}
}

// workerForceName labels the worker-count × authorization sub-buckets.
func workerForceName(maxWorkers int, force bool) string {
	name := "sequential"
	if maxWorkers > 1 {
		name = "concurrent"
	}
	if force {
		return name + "/force"
	}
	return name + "/normal"
}

// TestApplyPhase_ResidentGate_AbandonedGateFreesMovers pins the F1
// no-deadlock clause: a resident whose worker panics BEFORE the organizer
// settles anything is freed by the apply phase's recovery boundary — with the
// pending-parked lifecycle the claim is no longer pre-settled, so
// ReleaseAbandonedBy closes it out exactly like a dead mover owner and the
// gated mover resolves (never hangs on the dead resident's claim). The
// resident's bytes are still IN PLACE here — only its worker died — so the
// promoted mover takes the ordinary destination-occupation conflict instead
// of overwriting them.
func TestApplyPhase_ResidentGate_AbandonedGateFreesMovers(t *testing.T) {
	wf := &organizerBackedWorkflow{}
	inputs, cfg, fs, _, residentPath, _ := w241ResidentPhaseFixture(t, wf, 2, false)
	wf.panicBeforeApply = map[string]bool{residentPath: true}

	runW241PhaseWithDeadline(t, inputs, cfg)

	content, err := afero.ReadFile(fs, residentPath)
	require.NoError(t, err)
	assert.Equal(t, []byte("resident-bytes"), content,
		"the panicked resident's in-place bytes are never overwritten by the promoted mover")
	moverSrc, readErr := afero.ReadFile(fs, "/in/B.mkv")
	require.NoError(t, readErr)
	assert.Equal(t, []byte("b-bytes"), moverSrc)
	// The deadline runner above completing IS the pin: with a born-settled
	// (F1 pre-fix) ghost the mover verdicted instantly against a claim nothing
	// executed behind; with a never-freed pending gate it would hang here.
}

func minimalApplyInputs(t *testing.T, store resultstore.Store, withLock bool) applyPhaseInputs {
	t.Helper()
	inputs := applyPhaseInputs{
		JobID:       models.NewJobID(),
		WF:          wfmocks.NewMockWorkflowInterface(t),
		Results:     map[string]*resultstore.MovieResult{},
		Updater:     store,
		Broadcaster: &stubBroadcaster{},
		Lifecycle:   &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})},
	}
	if withLock {
		inputs.Family = newMovieFamily(store, lockerFunc(func([]string) func() { return func() {} }), nil, "", "")
	}
	return inputs
}

// The apply-phase defer: any panic inside Run persists the envelope and
// marks the job failed; a failing persister at most logs.
func TestApplyPhaseRunDeferPersistsThroughBoom(t *testing.T) {
	persistCalls := int32(0)
	failingPersister := &testPersisterErr{calls: &persistCalls}
	inputs := applyPhaseInputs{
		JobID:     models.NewJobID(),
		WF:        wfmocks.NewMockWorkflowInterface(t),
		Results:   map[string]*resultstore.MovieResult{},
		Updater:   resultstore.New(0, nil),
		Lifecycle: &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})},
		persister: failingPersister,
	}
	p := &applyPhase{}
	require.NotPanics(t, func() {
		p.Run(context.Background(), inputs, ApplyPhaseConfig{})
	})
	assert.Equal(t, int32(1), persistCalls, "defer persist runs exactly once")
}

type testPersisterErr struct{ calls *int32 }

func (p *testPersisterErr) Persist() error {
	*p.calls++
	return errors.New("disk read-only")
}

func TestApplyPhaseRecoveryWarningCompletesOnce(t *testing.T) {
	const path = "/source/TEST-002.mp4"
	const warning = "Files updated; backup cleanup pending."
	movie := &models.Movie{ID: "TEST-002"}
	wf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: movie, PublicationFinalized: true, RecoveryWarning: warning}}
	inputs := makeApplyInputs(wf)
	row := &resultstore.MovieResult{Movie: movie, Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: movie.ID}}
	inputs.Results[path] = row
	inputs.Updater.(*stubUpdater).UpdateFileResult(path, row)
	organized, failed, warned := 0, 0, 0
	NewApplyPhase().Run(t.Context(), inputs, ApplyPhaseConfig{Destination: "/output", OnFileOrganized: func(string) { organized++ }, OnFileRecoveryWarning: func(_ string, got string) { require.Equal(t, warning, got); warned++ }, OnFileFailed: func(string, string) { failed++ }})
	require.Equal(t, 1, wf.getApplyCalled())
	require.Zero(t, organized)
	require.Equal(t, 1, warned)
	require.Zero(t, failed)
	require.Equal(t, warning, inputs.Updater.(*stubUpdater).getResult(path).RecoveryWarning)
	require.True(t, inputs.Lifecycle.(*stubLifecycle).organized)
}

func TestFencedSkipRetryFailureSurvivesRestartWithoutRevisingDomain(t *testing.T) {
	f := newSkippedFenceFixture(t)
	completed := f.store.CloneResults()[skippedFencePath]
	completed.Status = models.JobStatusCompleted
	completed.Error = ""
	completed.ErrorCode = ""
	completed.VideoCollision = nil
	f.store.UpdateFileResult(skippedFencePath, completed)
	admitted, err := f.store.GetMovieResult(skippedFencePath)
	require.NoError(t, err)
	f.afc.MovieResult = admitted
	job := newBatchJob([]string{skippedFencePath})
	job.results = f.store
	f.inputs.RecordApplyRetryFailure = job.recordApplyRetryFailure
	fs, dir := witnessFixture(t)
	witness := poster.PromoteWitness{PosterID: f.movie.ID, URL: f.movie.Poster.PosterURL, ResultID: admitted.ResultID, PrevRevision: admitted.Revision, OldSHA: map[string]string{"crop": poster.SHA256Hex([]byte("old-bytes"))}}
	payload, err := json.Marshal(witness)
	require.NoError(t, err)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-"+f.movie.ID+".json"), payload, 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, f.movie.ID+".jpg"), []byte("uncommitted-refresh"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, f.movie.ID+".jpg.bak"), []byte("old-bytes"), 0o644))
	editor := newEditorForStore(f.store)
	editor.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-W1"})
	fam := editor.family()
	f.inputs.Family = fam
	before := f.store.CloneResults()
	provenance := f.store.GetProvenance(skippedFencePath)
	outcome := f.run(t)
	f.assertFenced(t, outcome, before, provenance)
	require.Equal(t, models.JobStatusFailed, job.GetStatus().Results[skippedFencePath].Status)
	require.Equal(t, before, job.results.CloneResults())
	durableRepo := &retryLedgerRepo{mockJobRepoForPersist: &mockJobRepoForPersist{}}
	require.NoError(t, persistToDatabase(durableRepo, job))
	row := durableRepo.saved
	require.NotNil(t, row)
	decoded, errs := jobpersist.Decode(row)
	require.Empty(t, errs)
	require.Equal(t, before, decoded.Results, "persist must retain raw witness revision and domain")
	require.Contains(t, decoded.ApplyRetryFailures, skippedFencePath)
	store := &JobStore{fs: afero.NewMemMapFs()}
	restored := store.reconstructBatchJob(row)
	status := restored.GetStatus()
	require.Equal(t, models.JobStatusFailed, status.Results[skippedFencePath].Status)
	require.Equal(t, "APPLY_RECEIPT_PERSIST_FAILED", status.Results[skippedFencePath].ErrorCode)
	inputs := restored.controller.buildApplyInputs(nil, BatchJobConfig{}, ApplyPhaseConfig{}, nil)
	require.Equal(t, models.JobStatusFailed, inputs.Results[skippedFencePath].Status)
	require.EqualValues(t, 1, countRemainingApplyFailures(inputs, nil), "subset retries retain unselected receipt failures")
	require.False(t, retryWritebackClearedFailure(inputs, applyFileOutcome{FilePath: skippedFencePath, Success: true}))
	// Recovery must inspect raw domain, not the projected failure, and restore the backup.
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(row, nil)
	cleaner := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cleaner.ReconcileRekeyWitnesses(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, n)
	content, err := afero.ReadFile(fs, filepath.Join(dir, f.movie.ID+".jpg"))
	require.NoError(t, err)
	require.Equal(t, "old-bytes", string(content))
	require.False(t, editor.family().isPromoteWitnessUnresolved(f.movie.ID))
	require.Equal(t, models.JobStatusFailed, restored.GetStatus().Results[skippedFencePath].Status)
	// After witness reconciliation, only an actual committed receipt supersedes the ledger.
	f.inputs = inputs
	retry := f.run(t)
	require.True(t, retry.Success)
	require.False(t, retry.Failed)
	require.Equal(t, "skipped", restored.GetStatus().Results[skippedFencePath].VideoOutcome)
	require.True(t, retryWritebackClearedFailure(inputs, applyFileOutcome{FilePath: skippedFencePath, Success: true}))
	require.EqualValues(t, 0, countRemainingApplyFailures(inputs, []applyFileOutcome{{FilePath: skippedFencePath, Success: true}}))
}

type retryLedgerRepo struct {
	*mockJobRepoForPersist
	saved   *models.Job
	failure error
}

func (r *retryLedgerRepo) CommitEnvelope(_ context.Context, row *models.Job, generation uint64) (uint64, error) {
	if r.failure != nil {
		return generation, r.failure
	}
	copy := *row
	r.saved = &copy
	return generation + 1, nil
}

func TestApplyRetryFailurePersistenceErrorsAndConcurrentSnapshots(t *testing.T) {
	job := newBatchJob([]string{"a"})
	job.recordApplyRetryFailure("a", nil, "ignored")
	job.recordApplyRetryFailure("a", &resultstore.MovieResult{}, "ignored")
	require.Empty(t, job.applyRetryFailures)
	job.results.UpdateFileResult("a", &resultstore.MovieResult{ResultID: "retry-r1", Movie: &models.Movie{ID: "ABC-123"}, Status: models.JobStatusCompleted})
	admitted, err := job.results.GetMovieResult("a")
	require.NoError(t, err)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 30 {
				job.recordApplyRetryFailure("a", admitted, "fenced")
				_ = job.GetStatus()
				_ = job.applyRetryFailurePending("a", admitted)
				_, _ = snapshotForPersist(job)
			}
		}()
	}
	wg.Wait()
	repo := &retryLedgerRepo{mockJobRepoForPersist: &mockJobRepoForPersist{}}
	require.NoError(t, persistToDatabase(repo, job))
	require.NotNil(t, repo.saved)
	loaded, errs := jobpersist.Decode(repo.saved)
	require.Empty(t, errs)
	require.Contains(t, loaded.ApplyRetryFailures, "a")
	require.Equal(t, models.JobStatusCompleted, loaded.Results["a"].Status)
	repo.failure = errors.New("disk full")
	require.ErrorContains(t, persistToDatabase(repo, job), "disk full")
	require.Contains(t, job.GetStatus().PersistError, "disk full")
	require.Equal(t, models.JobStatusFailed, job.GetStatus().Results["a"].Status)
}

func TestWorkerRemainingCoverageEdges(t *testing.T) {
	require.False(t, retryWritebackClearedFailure(applyPhaseInputs{}, applyFileOutcome{FilePath: "/x.mp4"}))

	err := formatPosterWitnessConflict("IPX-100", poster.WitnessConflictKind(99))
	var conflictErr *EditAdmissionConflictError
	require.ErrorAs(t, err, &conflictErr)
	require.Contains(t, conflictErr.Error(), "witness unresolved")

	movieRepo := mocks.NewMockMovieRepositoryInterface(t)
	movieRepo.EXPECT().UpsertWithTranslations(mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil, context.Canceled)
	handled := persistScrapeOutcome(
		context.Background(),
		scrapeFileOutcome{
			FilePath: "/x.mp4",
			MovieID:  "IPX-100",
			Result:   &scrape.ScrapeResult{Movie: &models.Movie{ID: "IPX-100"}},
		},
		scrapePhaseInputs{MovieRepo: movieRepo},
		nil,
	)
	require.False(t, handled)
}

const (
	auditFile  = "/source/IPX-777.mp4"
	auditMovie = "IPX-777"
	auditDest  = "/output/IPX-777/IPX-777.mp4"
)

type recordedAuditEvent struct {
	ctx      context.Context
	source   string
	message  string
	severity models.EventSeverity
	eventCtx map[string]any
}

type recordingEmitter struct {
	mu     sync.Mutex
	events []recordedAuditEvent
	err    error
}

func (e *recordingEmitter) EmitOrganizeEvent(ctx context.Context, source, message string, severity models.EventSeverity, eventCtx map[string]any) error {
	if ctx.Err() != nil {
		return fmt.Errorf("event emitter: caller context cancelled: %w", ctx.Err())
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.events = append(e.events, recordedAuditEvent{ctx: ctx, source: source, message: message, severity: severity, eventCtx: eventCtx})
	return e.err
}

func (e *recordingEmitter) EmitScraperEvent(context.Context, string, string, models.EventSeverity, map[string]any) error {
	return nil
}

func (e *recordingEmitter) EmitSystemEvent(context.Context, string, string, models.EventSeverity, map[string]any) error {
	return nil
}

func (e *recordingEmitter) Stats() (int64, int64) { return 0, 0 }

func (e *recordingEmitter) recorded() []recordedAuditEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]recordedAuditEvent(nil), e.events...)
}

func (e *recordingEmitter) messages() []string {
	var out []string
	for _, ev := range e.recorded() {
		out = append(out, ev.message)
	}
	return out
}

type ctxRecordingHistoryRepo struct {
	database.HistoryRepositoryInterface
	mu   sync.Mutex
	ctxs []context.Context
}

func (r *ctxRecordingHistoryRepo) Create(ctx context.Context, h *models.History) error {
	r.mu.Lock()
	r.ctxs = append(r.ctxs, ctx)
	r.mu.Unlock()
	return r.HistoryRepositoryInterface.Create(ctx, h)
}

type auditRun struct {
	emitter *recordingEmitter
	history *ctxRecordingHistoryRepo
	rows    []models.History
	inputs  applyPhaseInputs
}

func runAudit(t *testing.T, wf workflow.WorkflowInterface, cfg ApplyPhaseConfig, tweak func(*applyPhaseInputs)) *auditRun {
	t.Helper()
	db := newHistoryTestDB(t)
	run := &auditRun{
		emitter: &recordingEmitter{},
		history: &ctxRecordingHistoryRepo{HistoryRepositoryInterface: db.Repositories().HistoryRepo},
	}
	inputs := makeApplyInputs(wf)
	inputs.JobID = "audit-job"
	inputs.OperationMode = "organize"
	inputs.ApplyGeneration = 7
	inputs.Emitter = run.emitter
	inputs.HistoryRepo = run.history
	inputs.Results[auditFile] = &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: auditFile, MovieID: auditMovie},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: auditMovie},
	}
	if tweak != nil {
		tweak(&inputs)
	}
	inputs.Updater.(*stubUpdater).UpdateFileResult(auditFile, inputs.Results[auditFile])
	run.inputs = inputs
	NewApplyPhase().Run(context.Background(), inputs, cfg)

	rows, err := db.Repositories().HistoryRepo.FindByBatchJobID(context.Background(), "audit-job")
	require.NoError(t, err)
	run.rows = rows
	return run
}

func organizeCfg() ApplyPhaseConfig {
	return ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true},
		MergeOptions:    workflow.MergeOptions{ForceOverwrite: true},
		Destination:     "/output",
	}
}

func organizedResult(warnings ...string) *workflow.ApplyResult {
	return &workflow.ApplyResult{
		Movie:          &models.Movie{ID: auditMovie},
		OrganizeResult: &organizer.OrganizeResult{NewPath: auditDest, Warnings: warnings},
	}
}

func TestApplyAudit_CanceledWritesNoFailureRowButKeepsWarnings(t *testing.T) {
	canceled := fmt.Errorf("interrupted: %w", context.Canceled)

	t.Run("no warnings: no eventlog rows", func(t *testing.T) {
		run := runAudit(t, &stubApplyWorkflow{applyResult: &workflow.ApplyResult{}, applyErr: canceled}, organizeCfg(), nil)
		assert.Empty(t, run.emitter.recorded())
		assert.Empty(t, run.rows, "a canceled apply with no organize result writes no history row either")
	})

	t.Run("warnings recorded before cancellation still land", func(t *testing.T) {
		run := runAudit(t, &stubApplyWorkflow{applyResult: organizedResult("clobbered resident"), applyErr: canceled}, organizeCfg(), nil)
		assert.Equal(t, []string{"Organize warning for IPX-777: clobbered resident"}, run.emitter.messages())
		assert.NotContains(t, run.emitter.messages(), "Organize failed for IPX-777")
		ev := run.emitter.recorded()[0]
		assert.Equal(t, models.SeverityWarn, ev.severity, "canceled applies never produce error rows")
		assert.Equal(t, canceled.Error(), ev.eventCtx["error"], "the warning row still records the cancellation cause")
	})
}

func TestApplyAudit_RecoveryWarningFoldsIntoWarningRows(t *testing.T) {
	res := organizedResult("dup skipped")
	res.RecoveryWarning = "backup cleanup pending at https://alice:s3cret@example.com/x?token=abc"
	run := runAudit(t, &stubApplyWorkflow{applyResult: res}, organizeCfg(), nil)

	messages := run.emitter.messages()
	require.Len(t, messages, 3)
	assert.Equal(t, "Organized IPX-777", messages[0])
	assert.Equal(t, "Organize warning for IPX-777: dup skipped", messages[1])
	assert.Contains(t, messages[2], "Organize warning for IPX-777: backup cleanup pending")
	assert.NotContains(t, messages[2], "s3cret", "recovery text is error text and is redacted too")
	for _, m := range messages {
		assert.NotContains(t, m, "with recovery warning", "no separate recovery-warning row")
	}
}

type stallingEmitter struct{ recordingEmitter }

func (e *stallingEmitter) EmitOrganizeEvent(ctx context.Context, _, _ string, _ models.EventSeverity, _ map[string]any) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestApplyAudit_StalledEventlogDoesNotCostTheFailureHistoryRow(t *testing.T) {
	prev := applyAuditTimeout
	applyAuditTimeout = 50 * time.Millisecond
	t.Cleanup(func() { applyAuditTimeout = prev })

	run := runAudit(t, &stubApplyWorkflow{applyResult: organizedResult("w1"), applyErr: errors.New("disk full")}, organizeCfg(), func(in *applyPhaseInputs) {
		in.Emitter = &stallingEmitter{}
	})

	require.Len(t, run.rows, 1)
	assert.Equal(t, models.HistoryStatusFailed, run.rows[0].Status)
	assert.Equal(t, "disk full", run.rows[0].ErrorMessage)
}

func TestApplyAudit_StartApplyStampsTheJobsRealApplyGeneration(t *testing.T) {
	emitter := &recordingEmitter{}
	job := newBatchJob([]string{auditFile}, &JobConfig{
		BatchJobDeps: BatchJobDeps{
			WF:       &stubApplyWorkflow{applyResult: organizedResult()},
			BatchCfg: BatchJobConfig{MaxWorkers: 1, WorkerTimeout: 5 * time.Second},
			Emitter:  emitter,
		},
	})
	job.SetResultDirect(auditFile, &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: auditFile, MovieID: auditMovie},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: auditMovie},
	})
	job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
	job.lifecycle.MarkCompleted()
	job.lifecycle.applyGeneration = 10

	require.NoError(t, job.Controller().StartApply(context.Background(), ApplyPhaseConfig{Destination: "/output", OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}}))
	require.NoError(t, job.Controller().Wait())

	events := emitter.recorded()
	require.Len(t, events, 1)
	assert.Equal(t, uint64(11), events[0].eventCtx["apply_generation"], "the audit row carries the generation this StartApply claimed")
	assert.Equal(t, uint64(11), job.lifecycle.StatusSnapshot().ApplyGeneration)
}

type blockingCollisionLookup struct {
	database.CreditCollisionRepositoryInterface
	entered       chan struct{}
	release       chan struct{}
	returnSuccess bool
}

func (r *blockingCollisionLookup) CountOpenByMovieBatch(ctx context.Context, movieIDs []string) (map[string]int64, error) {
	close(r.entered)
	<-r.release
	if r.returnSuccess {
		return map[string]int64{}, nil
	}
	return r.CreditCollisionRepositoryInterface.CountOpenByMovieBatch(ctx, movieIDs)
}

func TestApplyCancellationAfterSuccessfulCollisionLookupRemainsCancelled(t *testing.T) {
	lookup := &blockingCollisionLookup{entered: make(chan struct{}), release: make(chan struct{}), returnSuccess: true}
	wf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "unused"}}}
	inputs := makeApplyInputs(wf)
	inputs.CollisionRepo = lookup
	inputs.Results["success-race.mp4"] = &resultstore.MovieResult{Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "RACE-001", ContentID: "race-001"}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		NewApplyPhase().Run(ctx, inputs, ApplyPhaseConfig{Destination: t.TempDir()})
		close(done)
	}()
	<-lookup.entered
	cancel()
	close(lookup.release)
	<-done

	lifecycle := inputs.Lifecycle.(*stubLifecycle)
	assert.True(t, lifecycle.cancelled)
	assert.False(t, lifecycle.failed)
	assert.Zero(t, wf.getApplyCalled())
}

func TestApplyCancellationDuringCollisionLookupRemainsCancelled(t *testing.T) {
	db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "cancellation.db"), LogLevel: "error"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	movie := models.Movie{ContentID: "cancel-001", ID: "CANCEL-001"}
	require.NoError(t, db.Create(&movie).Error)
	actress := models.Actress{FirstName: "Collision", Verified: true, Origin: "user"}
	require.NoError(t, db.Create(&actress).Error)
	credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: actress.ID, CreditedName: "Collision"}
	require.NoError(t, db.Create(&credit).Error)
	require.NoError(t, db.Create(&models.CreditCollision{CreditID: credit.ID, MovieContentID: movie.ContentID, Field: models.CreditFieldCreditedName, Status: models.CollisionStatusOpen}).Error)
	lookup := &blockingCollisionLookup{CreditCollisionRepositoryInterface: db.Repositories().CreditCollisionRepo, entered: make(chan struct{}), release: make(chan struct{})}
	wf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "unused"}}}
	inputs := makeApplyInputs(wf)
	inputs.CollisionRepo = lookup
	const path = "/incoming/cancelled.mp4"
	row := &resultstore.MovieResult{Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "CANCEL-001", ContentID: "cancel-001"}}
	inputs.Results[path] = row
	inputs.Updater.UpdateFileResult(path, row)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	failedCallbacks := 0
	phaseCallbacks := 0
	go func() {
		NewApplyPhase().Run(ctx, inputs, ApplyPhaseConfig{
			Destination:     t.TempDir(),
			OnFileFailed:    func(string, string) { failedCallbacks++ },
			OnPhaseComplete: func(int, int) { phaseCallbacks++ },
		})
		close(done)
	}()
	<-lookup.entered
	cancel()
	close(lookup.release)
	<-done

	lifecycle := inputs.Lifecycle.(*stubLifecycle)
	assert.True(t, lifecycle.cancelled)
	assert.False(t, lifecycle.failed)
	assert.Zero(t, wf.getApplyCalled())
	assert.Zero(t, failedCallbacks)
	assert.Zero(t, phaseCallbacks)
	final := inputs.Updater.(*stubUpdater).getResult(path)
	require.NotNil(t, final)
	assert.Equal(t, models.JobStatusCompleted, final.Status)
	assert.Empty(t, final.Error)
	broadcaster := inputs.Broadcaster.(*stubBroadcaster)
	for _, event := range broadcaster.events {
		assert.NotEqual(t, StepFailed, event.Step)
	}
}

func TestApplyCreditGateFailureDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name   string
		counts map[string]int64
		err    error
		code   string
		reason string
	}{
		{"conflict", map[string]int64{"movie": 1}, nil, models.FileErrorCodeCreditConflict, "apply blocked by an open credit collision"},
		{"lookup failure", nil, errors.New("database unavailable"), models.FileErrorCodeCreditStatusUnavailable, "apply blocked because credit collision status is unavailable"},
	} {
		for _, preexisting := range []bool{false, true} {
			name := tc.name + "/fallback"
			if preexisting {
				name = tc.name + "/atomic update"
			}
			t.Run(name, func(t *testing.T) {
				repo := mocks.NewMockCreditCollisionRepositoryInterface(t)
				repo.EXPECT().CountOpenByMovieBatch(mock.Anything, []string{"movie"}).Return(tc.counts, tc.err).Once()
				wf := &stubApplyWorkflow{}
				inputs := makeApplyInputs(wf)
				inputs.CollisionRepo = repo
				original := &resultstore.MovieResult{
					Status: models.JobStatusCompleted,
					Movie:  &models.Movie{ID: "movie", ContentID: "movie"},
				}
				inputs.Results["synthetic.mp4"] = original
				if preexisting {
					inputs.Updater.UpdateFileResult("synthetic.mp4", original.Clone())
				}
				var organized, failed int
				var failedPath, failedReason string
				NewApplyPhase().Run(t.Context(), inputs, ApplyPhaseConfig{
					Destination:     t.TempDir(),
					OnPhaseComplete: func(org, fail int) { organized, failed = org, fail },
					OnFileFailed:    func(path, reason string) { failedPath, failedReason = path, reason },
				})
				stored := inputs.Updater.(*stubUpdater).getResult("synthetic.mp4")
				require.NotNil(t, stored)
				assert.Equal(t, tc.code, stored.ErrorCode)
				assert.NotEqual(t, string(models.ScraperErrorKindBlocked), stored.ErrorCode)
				assert.Equal(t, tc.reason, stored.Error)
				assert.Equal(t, models.JobStatusFailed, stored.Status)
				assert.NotNil(t, stored.EndedAt)
				assert.Zero(t, wf.getApplyCalled())
				assert.Zero(t, organized)
				assert.Equal(t, 1, failed)
				assert.Equal(t, "synthetic.mp4", failedPath)
				assert.Equal(t, tc.reason, failedReason)
				events := inputs.Broadcaster.(*stubBroadcaster).events
				require.Len(t, events, 1)
				assert.Equal(t, StepFailed, events[0].Step)
				assert.Equal(t, tc.reason, events[0].Message)
			})
		}
	}
}

func TestClearPriorCreditGateErrorPreservesOtherDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name     string
		current  string
		baseline *resultstore.MovieResult
		want     string
	}{
		{"no snapshot", models.FileErrorCodeCreditConflict, nil, models.FileErrorCodeCreditConflict},
		{"newer diagnostic", models.FileErrorCodeCreditStatusUnavailable, &resultstore.MovieResult{ErrorCode: models.FileErrorCodeCreditConflict}, models.FileErrorCodeCreditStatusUnavailable},
		{"scraper blocked", string(models.ScraperErrorKindBlocked), &resultstore.MovieResult{ErrorCode: string(models.ScraperErrorKindBlocked)}, string(models.ScraperErrorKindBlocked)},
		{"poster recrop", downloader.PosterRecropRequiredCode, &resultstore.MovieResult{ErrorCode: downloader.PosterRecropRequiredCode}, downloader.PosterRecropRequiredCode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := &resultstore.MovieResult{ErrorCode: tc.current}
			clearPriorCreditGateError(current, tc.baseline)
			assert.Equal(t, tc.want, current.ErrorCode)
		})
	}
}

func TestInterpretVideoConflictPreservesReviewEvidence(t *testing.T) {
	for _, wrapped := range []bool{false, true} {
		t.Run(fmt.Sprintf("wrapped=%t", wrapped), func(t *testing.T) {
			const path = "/source/IPX-777.mp4"
			movie := &models.Movie{ID: "IPX-777", Title: "Reviewed title"}
			store := resultstore.New(1, []string{path})
			store.UpdateFileResult(path, &resultstore.MovieResult{
				FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: movie.ID},
				Movie:         movie, Status: models.JobStatusCompleted, VideoOutcome: "skipped",
			})
			store.SetProvenance(path, &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "user"}})
			before, err := store.GetMovieResult(path)
			require.NoError(t, err)
			provenance := store.GetProvenance(path)
			conflict := &videocollision.ConflictError{Code: "VIDEO_COLLISION_STALE", Collision: videocollision.Collision{
				Source: path, Destination: "/library/IPX-777.mp4", SourceSize: 17, DestinationSize: 29, Kind: "file", ReviewToken: "refreshed-receipt",
			}}
			var applyErr error = conflict
			if wrapped {
				applyErr = fmt.Errorf("publish video: %w", conflict)
			}
			inputs := makeApplyInputs(nil)
			inputs.Updater = store
			afc := &ApplyFileContext{FilePath: path, Movie: movie, MovieResult: before, Match: before.FileMatchInfo, reviewBaseline: movie.Clone()}
			var failed, succeeded int
			cfg := ApplyPhaseConfig{
				OnFileFailed: func(gotPath, message string) {
					failed++
					require.Equal(t, path, gotPath)
					require.Equal(t, applyErr.Error(), message)
				},
				OnFileSkipped:   func(string) { succeeded++ },
				OnFileOrganized: func(string) { succeeded++ },
			}
			start := time.Now().Add(-time.Second)
			outcome := interpretApplyResult(path, movie, start, time.Minute, inputs, cfg, t.Context(), afc, nil, applyErr)
			require.True(t, outcome.Failed)
			require.False(t, outcome.Success)
			require.Equal(t, applyErr.Error(), outcome.ErrorMsg)
			require.Equal(t, 1, failed)
			require.Zero(t, succeeded)
			current, err := store.GetMovieResult(path)
			require.NoError(t, err)
			require.NotNil(t, current.EndedAt)
			expected := before.Clone()
			expected.VideoOutcome = ""
			expected.VideoCollision = conflict
			expected.Status = models.JobStatusFailed
			expected.Error, expected.ErrorCode = applyErr.Error(), conflict.Code
			expected.StartedAt, expected.EndedAt = start, current.EndedAt
			expected.Revision++
			require.Equal(t, expected, current)
			require.NotSame(t, conflict, current.VideoCollision)
			require.Equal(t, provenance, store.GetProvenance(path))
			events := inputs.Broadcaster.(*stubBroadcaster).events
			require.Len(t, events, 1)
			require.Equal(t, StepFailed, events[0].Step)
		})
	}
}

func TestInterpretSuccessfulVideoClearsRetriedCollisionErrors(t *testing.T) {
	for _, code := range []string{"VIDEO_COLLISION_STALE", "VIDEO_COLLISION_UNRESOLVED", "VIDEO_COLLISION_REFRESHED"} {
		t.Run(code, func(t *testing.T) {
			const path = "/source/IPX-777.mp4"
			movie := &models.Movie{ID: "IPX-777", Title: "Reviewed title"}
			store := resultstore.New(1, []string{path})
			store.UpdateFileResult(path, &resultstore.MovieResult{
				FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: movie.ID},
				Movie:         movie, Status: models.JobStatusFailed, Error: "prior collision", ErrorCode: code,
				VideoCollision: &videocollision.ConflictError{Code: code},
			})
			store.SetProvenance(path, &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "user"}})
			before, err := store.GetMovieResult(path)
			require.NoError(t, err)
			provenance := store.GetProvenance(path)
			inputs := makeApplyInputs(nil)
			inputs.Updater = store
			afc := &ApplyFileContext{FilePath: path, Movie: movie, MovieResult: before, Match: before.FileMatchInfo, reviewBaseline: movie.Clone()}
			var organized int
			cfg := ApplyPhaseConfig{OnFileOrganized: func(gotPath string) {
				organized++
				require.Equal(t, path, gotPath)
			}}
			result := &workflow.ApplyResult{Movie: movie.Clone(), VideoOutcome: "replaced"}
			outcome := interpretApplyResult(path, movie, time.Now(), time.Minute, inputs, cfg, t.Context(), afc, result, nil)
			require.True(t, outcome.Success)
			require.False(t, outcome.Failed)
			require.Empty(t, outcome.ErrorMsg)
			require.Equal(t, 1, organized)
			current, err := store.GetMovieResult(path)
			require.NoError(t, err)
			expected := before.Clone()
			expected.VideoOutcome = "replaced"
			expected.VideoCollision = nil
			expected.Status = models.JobStatusCompleted
			expected.Error, expected.ErrorCode = "", ""
			expected.Revision++
			require.Equal(t, expected, current)
			require.Equal(t, provenance, store.GetProvenance(path))
			events := inputs.Broadcaster.(*stubBroadcaster).events
			require.Len(t, events, 1)
			require.Equal(t, StepComplete, events[0].Step)
		})
	}
}
