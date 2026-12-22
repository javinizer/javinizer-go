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

var (
	_ resultstore.Store      = (*callbackOnlyUpdater)(nil)
	_ resultstore.Store      = (*resultstore.ResultTracker)(nil)
	_ PhaseLifecycle         = (*JobLifecycle)(nil)
	_ poster.PosterGenerator = funcPosterGen{}
)

type g2RunnerContractJob struct {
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

func (j *g2RunnerContractJob) GetStatus() *BatchJobStatus {
	j.calls = append(j.calls, "status")
	return j.status
}
func (j *g2RunnerContractJob) StartScrape(ctx context.Context, files []string, cfg ScrapePhaseConfig) error {
	j.calls = append(j.calls, "scrape")
	j.scrapeContext, j.files, j.scrapeConfig = ctx, append([]string(nil), files...), cfg
	return j.scrapeStartErr
}
func (j *g2RunnerContractJob) StartApply(ctx context.Context, cfg ApplyPhaseConfig) error {
	j.calls = append(j.calls, "apply")
	j.applyContext, j.applyConfig = ctx, cfg
	return j.applyStartErr
}
func (j *g2RunnerContractJob) Wait() error {
	j.calls = append(j.calls, "wait")
	err := j.waitErrors[j.waits]
	j.waits++
	if j.waits == 1 && err == nil {
		j.status.Results = map[string]*resultstore.MovieResult{j.status.Files[0]: {Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "RUN-001"}}}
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
		{"empty", true, nil, nil, nil, "", []string{"status"}},
		{"scrape start", false, cause, nil, nil, "scrape phase failed to start: phase boundary refused", []string{"status", "scrape"}},
		{"scrape wait", false, nil, nil, []error{cause}, "scrape phase failed: phase boundary refused", []string{"status", "scrape", "wait"}},
		{"apply start", false, nil, cause, []error{nil}, "apply phase failed to start: phase boundary refused", []string{"status", "scrape", "wait", "status", "apply"}},
		{"apply wait", false, nil, nil, []error{nil, cause}, "apply phase failed: phase boundary refused", []string{"status", "scrape", "wait", "status", "apply", "wait"}},
		{"both settle", false, nil, nil, []error{nil, nil}, "", []string{"status", "scrape", "wait", "status", "apply", "wait"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &BatchJobStatus{}
			st.ID, st.Destination = "runner-contract", "output"
			if !tc.empty {
				st.Files = []string{"RUN-001.mp4"}
			}
			job := &g2RunnerContractJob{status: st, scrapeStartErr: tc.scrapeStartErr, applyStartErr: tc.applyStartErr, waitErrors: tc.waitErrors}
			err := NewJobRunner(job, BatchJobConfig{MaxWorkers: 1, ScraperPriority: []string{"fixture"}, NFOEnabled: true}).Run(t.Context())
			if tc.wantError == "" {
				require.NoError(t, err)
			} else {
				require.EqualError(t, err, tc.wantError)
				require.ErrorIs(t, err, cause)
			}
			require.Equal(t, tc.wantCalls, job.calls)
		})
	}
}

func TestStandaloneJob_ApplyRuntimeSwapAndWaitJoinsReturn(t *testing.T) {
	var scrapeCalls, applyCalls, origApply int
	var lastApply workflow.ApplyCmd
	scrapeWF := &funcWorkflow{
		scrapeFn: func(_ context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
			scrapeCalls++
			return &scrape.ScrapeResult{Status: scrape.StatusCompleted, Movie: &models.Movie{ID: cmd.MovieID, ContentID: "cid-" + cmd.MovieID, Title: "T"}}, &workflow.OrchestrationMeta{}, nil
		},
		applyFn: func(context.Context, workflow.ApplyCmd) (*workflow.ApplyResult, error) { origApply++; return nil, nil },
	}
	applyWF := &funcWorkflow{applyFn: func(_ context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
		applyCalls++
		lastApply = cmd
		return &workflow.ApplyResult{Movie: cmd.Movie}, nil
	}}
	job := NewBatchJobFactory(nil, scrapeWF, nil, nil, BatchJobConfig{MaxWorkers: 1, ScraperPriority: []string{"r18dev"}, NFOEnabled: true}, nil).
		CreateStandaloneJob([]string{"/src/ABC-123.mp4"}, BatchJobOptions{Destination: "/dest"})
	job.SetRunOptions(ScrapePhaseConfig{}, ApplyPhaseConfig{Destination: "/dest", GenerateNFO: true})
	job.SetApplyPhaseRuntime(applyWF, BatchJobConfig{MaxWorkers: 2, ScraperPriority: []string{"dmm"}})
	require.NoError(t, job.Run(context.Background()))
	assert.Equal(t, [3]int{1, 0, 1}, [3]int{scrapeCalls, origApply, applyCalls})
	assert.False(t, lastApply.GenerateNFO)

	wJob := NewJobStore(nil, nil, nil, "", nil, nil).CreateJobBatch([]string{})
	wJob.Controller().SetWorkflow(&stubApplyWorkflow{})
	wJob.Controller().SetJobStatus(models.JobStatusCompleted)
	marked, release, exited := make(chan struct{}), make(chan struct{}), make(chan struct{})
	wJob.applyPhase = generationFenceApplyPhase(func(_ context.Context, in applyPhaseInputs, _ ApplyPhaseConfig) {
		defer close(exited)
		in.Lifecycle.MarkCompleted()
		close(marked)
		<-release
	})
	require.NoError(t, wJob.Controller().StartApply(context.Background(), ApplyPhaseConfig{}))
	<-marked
	waitDone := make(chan error, 1)
	go func() { waitDone <- wJob.Controller().Wait() }()
	select {
	case err := <-waitDone:
		t.Fatalf("Wait returned early: %v", err)
	case <-time.After(60 * time.Millisecond):
	}
	close(release)
	require.NoError(t, <-waitDone)
	<-exited
}

func TestIntegration_BatchJobPhases(t *testing.T) {
	for _, tc := range []struct {
		name             string
		initWF, override bool
	}{{"direct", true, false}, {"override", true, true}, {"nil init", false, true}} {
		var origC, overC atomic.Int32
		origWF := &funcWorkflow{applyFn: func(context.Context, workflow.ApplyCmd) (*workflow.ApplyResult, error) {
			origC.Add(1)
			return &workflow.ApplyResult{Movie: &models.Movie{ID: "INT-002"}}, nil
		}}
		overWF := &funcWorkflow{applyFn: func(context.Context, workflow.ApplyCmd) (*workflow.ApplyResult, error) {
			overC.Add(1)
			return &workflow.ApplyResult{Movie: &models.Movie{ID: "OVER-002"}}, nil
		}}
		var cfg *JobConfig
		if tc.initWF {
			cfg = &JobConfig{BatchJobDeps: BatchJobDeps{WF: origWF, BatchCfg: BatchJobConfig{MaxWorkers: 1, NFOEnabled: true}}}
		}
		job := newBatchJob([]string{"/source/INT-002.mp4"}, cfg)
		job.results.UpdateFileResult("/source/INT-002.mp4", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/source/INT-002.mp4", MovieID: "INT-002"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "INT-002"}})
		if tc.override {
			job.controller.SetWorkflow(overWF)
			job.deps.BatchCfg = BatchJobConfig{MaxWorkers: 1}
		}
		job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
		job.lifecycle.MarkCompleted()
		require.NoError(t, job.Controller().StartApply(context.Background(), ApplyPhaseConfig{OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, MergeOptions: workflow.MergeOptions{ForceOverwrite: true}, Destination: "/output"}))
		require.NoError(t, job.Controller().Wait())
		assert.Equal(t, models.JobStatusOrganized, job.lifecycle.GetJobStatus(), tc.name)
		if tc.override {
			assert.Equal(t, [2]int32{0, 1}, [2]int32{origC.Load(), overC.Load()})
		} else {
			assert.Equal(t, int32(1), origC.Load())
		}
	}

	nilJ := newBatchJob([]string{"/source/test.mp4"})
	require.ErrorContains(t, nilJ.Controller().StartScrape(context.Background(), []string{"/source/test.mp4"}, ScrapePhaseConfig{}), "workflow not configured")
	_, err := nilJ.rescrapePhase.Rescrape(context.Background(), rescrapePhaseInputs{JobID: nilJ.ID, WF: nilJ.deps.WF, ResultMap: nilJ.results, Lifecycle: nilJ.lifecycle}, RescrapeCmd{MovieID: "TEST", FilePath: "/source/test.mp4"})
	require.ErrorContains(t, err, "workflow not configured")

	wfm := wfmocks.NewMockWorkflowInterface(t)
	wfm.EXPECT().Scrape(mock.Anything, mock.Anything).Return(&scrape.ScrapeResult{}, nil, nil).Maybe()
	nilJ.Controller().SetWorkflow(wfm)
	_, _ = nilJ.Controller().Rescrape(context.Background(), RescrapeCmd{})
	nilJ.controller.setDepsFromConfig(&JobConfig{BatchJobDeps: BatchJobDeps{
		Matcher: &stubMatcher{}, PosterGen: funcPosterGen{},
		BatchFileOpRepo: mocks.NewMockBatchFileOperationRepositoryInterface(t),
		MovieRepo:       mocks.NewMockMovieRepositoryInterface(t),
		ActressRepo:     mocks.NewMockActressRepositoryInterface(t),
		HistoryRepo:     mocks.NewMockHistoryRepositoryInterface(t),
		Emitter:         mocks.NewMockEventEmitter(t),
		PersistFn:       func() error { return nil }, Logger: logging.GlobalLogger(),
	}})
	require.NotNil(t, nilJ.deps.Emitter)
}

func TestPhaseLaunchGuardsAndPersistence(t *testing.T) {
	job := newBatchJob(nil)
	job.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	var persists atomic.Int32
	openDuringClear := false
	job.deps.PersistFn = func() error {
		persists.Add(1)
		job.lifecycle.mu.RLock()
		phase, pd := job.lifecycle.CurrentPhase(), job.lifecycle.phaseDone
		job.lifecycle.mu.RUnlock()
		if pd != nil && phase == "" {
			select {
			case <-pd:
			default:
				openDuringClear = true
			}
		}
		return nil
	}
	require.NoError(t, job.Controller().StartScrape(context.Background(), nil, ScrapePhaseConfig{}))
	require.NoError(t, job.Controller().Wait())
	assert.True(t, openDuringClear && persists.Load() >= 2 && job.lifecycle.CurrentPhase() == "")

	for _, isApply := range []bool{false, true} {
		j := newBatchJob(nil)
		j.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
		var calls atomic.Int32
		j.deps.PersistFn = func() error {
			if calls.Add(1) == 1 {
				return nil
			}
			return errors.New("persist refused")
		}
		if isApply {
			j.lifecycle.Status = models.JobStatusCompleted
			require.NoError(t, j.Controller().StartApply(context.Background(), ApplyPhaseConfig{}))
		} else {
			require.NoError(t, j.Controller().StartScrape(context.Background(), nil, ScrapePhaseConfig{}))
		}
		require.NoError(t, j.Controller().Wait())
		assert.Equal(t, "", j.lifecycle.CurrentPhase())
	}

	gJob := newBatchJob(nil)
	gJob.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	gJob.lifecycle.Status = models.JobStatusCompleted
	var gen uint64
	require.NoError(t, gJob.Controller().StartApply(context.Background(), ApplyPhaseConfig{ApplyGenerationRef: &gen}))
	assert.Equal(t, uint64(1), atomic.LoadUint64(&gen))
	require.NoError(t, gJob.Controller().Wait())

	qJob := newBatchJob([]string{"/f/a.mp4"})
	qJob.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	qJob.lifecycle.Status = models.JobStatusCompleted
	qJob.deps.PersistFn = func() error { return nil }
	rel, _ := qJob.admission.AdmitShared()
	done := make(chan error, 1)
	go func() { done <- qJob.Controller().StartApply(context.Background(), ApplyPhaseConfig{}) }()
	require.Eventually(t, func() bool {
		qJob.admission.mu.Lock()
		defer qJob.admission.mu.Unlock()
		return qJob.admission.pendingPhase == 1
	}, 2*time.Second, 5*time.Millisecond)
	qJob.lifecycle.Cancel()
	require.NoError(t, <-done)
	rel()
	time.Sleep(60 * time.Millisecond)
	require.ErrorContains(t, qJob.Controller().Wait(), "cancelled")

	for _, isApply := range []bool{true, false} {
		dup := newBatchJob([]string{"/f/a.mp4"})
		dup.lifecycle.Status = models.JobStatusRunning
		dup.lifecycle.SetCurrentPhase(string(JobPhaseApply))
		dup.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
		r1, _ := dup.admission.AdmitShared()
		var err error
		if isApply {
			err = dup.Controller().StartApply(context.Background(), ApplyPhaseConfig{})
		} else {
			err = dup.Controller().StartScrape(context.Background(), []string{"/f/a.mp4"}, ScrapePhaseConfig{})
		}
		require.ErrorContains(t, err, "expected status")
		r2, err2 := dup.admission.AdmitShared()
		require.NoError(t, err2)
		r2()
		r1()
	}

	gone := newBatchJob([]string{"/f/a.mp4"})
	gone.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	gone.admission.MarkGone()
	require.ErrorIs(t, gone.Controller().StartScrape(context.Background(), []string{"/f/a.mp4"}, ScrapePhaseConfig{}), ErrJobGone)
	require.ErrorIs(t, gone.Controller().StartApply(context.Background(), ApplyPhaseConfig{}), ErrJobGone)
	goneNoWF := newBatchJob([]string{"/f/a.mp4"})
	goneNoWF.lifecycle.Status = models.JobStatusCompleted
	goneNoWF.admission.MarkGone()
	require.Error(t, goneNoWF.Controller().StartApply(context.Background(), ApplyPhaseConfig{}))

	mJob := newBatchJob([]string{"/f/a.mp4"})
	mJob.lifecycle.Status = models.JobStatusCompleted
	mJob.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	mCalls := 0
	mJob.deps.PersistFn = func() error { mCalls++; return errors.New("disk wedged") }
	require.ErrorContains(t, mJob.Controller().StartApply(context.Background(), ApplyPhaseConfig{}), "persist phase-entry marker")
	assert.GreaterOrEqual(t, mCalls, 2)

	lc := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}
	recoverRunPanic(applyPhaseInputs{JobID: models.NewJobID(), Lifecycle: lc}, errors.New("engine wedge"))
	assert.Equal(t, models.JobStatusFailed, lc.GetJobStatus())

	eCalls := 0
	(&ScrapePhase{}).Run(context.Background(), scrapePhaseInputs{
		JobID: models.NewJobID(), WF: wfmocks.NewMockWorkflowInterface(t), Broadcaster: &stubBroadcaster{},
		Lifecycle: &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{}), phaseDone: make(chan struct{}), CancelFunc: func() {}},
		persister: persistFunc(func() error { eCalls++; return errors.New("ro") }),
	}, nil, ScrapePhaseConfig{})
	assert.GreaterOrEqual(t, eCalls, 1)
}

func TestMergeLiveReviewEditsAndExclusionArms(t *testing.T) {
	bT, lT := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	base := &models.Movie{ID: "M-1", Title: "b", Maker: "bm", ReleaseDate: &bT}
	assert.Equal(t, "M-1", mergeLiveReviewEdits(base, nil, nil).ID)
	assert.Equal(t, "user", mergeLiveReviewEdits(base, nil, &models.Movie{ID: "M-1", Title: "user", Maker: "bm"}).Title)
	assert.Equal(t, "phase", mergeLiveReviewEdits(base, &models.Movie{ID: "M-1", Title: "phase"}, nil).Title)
	assert.Equal(t, "phase", mergeLiveReviewEdits(nil, &models.Movie{ID: "M-1", Title: "phase"}, &models.Movie{ID: "M-1", Title: "user"}).Title)

	live := &models.Movie{
		ID: "M-2ALT", Title: "t", DisplayTitle: "d", OriginalTitle: "o", Director: "dir", Maker: "mk",
		Label: "lb", Series: "sr", Runtime: 1, ReleaseYear: 2024, RatingScore: 9.5, RatingVotes: 7,
		Description: "ds", TrailerURL: "tr", ContentID: "cid", ReleaseDate: &lT,
		Actresses: []models.Actress{{ID: 1}}, Genres: []models.Genre{{ID: 9}}, Screenshots: []string{"s"},
		Poster: models.PosterState{PosterURL: "https://i.example/p.jpg"},
	}
	got := mergeLiveReviewEdits(&models.Movie{ID: "M-2", ReleaseDate: &bT}, &models.Movie{ID: "M-2", ReleaseDate: &bT}, live)
	assert.Equal(t, "M-2ALT", got.ID)
	assert.Equal(t, lT, *got.ReleaseDate)
	assert.Len(t, got.Actresses, 1)

	fm := models.FileMatchInfo{MovieID: "A-1"}
	assert.Equal(t, "A-1", applyMatchFollowedByLiveIdentity(fm, nil).MovieID)
	assert.Equal(t, "A-1", applyMatchFollowedByLiveIdentity(fm, &resultstore.MovieResult{}).MovieID)
	assert.Equal(t, "A-1", applyMatchFollowedByLiveIdentity(fm, &resultstore.MovieResult{FileMatchInfo: fm}).MovieID)
	assert.Equal(t, "B-7", applyMatchFollowedByLiveIdentity(fm, &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{MovieID: "B-7"}}).MovieID)

	assert.False(t, allExcludedTerminal(nil, map[string]bool{"/f/a.mp4": true}, nil))
	assert.False(t, allExcludedTerminal(&JobLifecycle{Status: models.JobStatusCompleted, done: make(chan struct{})}, map[string]bool{"/f/a.mp4": true}, nil))
	assert.False(t, allExcludedTerminal(&JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}, map[string]bool{"/f/a.mp4": true}, nil))
	st := resultstore.New(2, []string{"/f/a.mp4", "/f/z.mp4"})
	seedFamilyResult(st, "/f/a.mp4", "res-a", "FC-1", "")
	seedFamilyResult(st, "/f/z.mp4", "res-z", "FC-2", "")
	assert.False(t, allExcludedTerminal(&JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}, map[string]bool{"/f/a.mp4": true}, st))

	st1 := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(st1, "/f/a.mp4", "res-a", "FC-F1", "")
	lc := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}
	captured := make(chan models.JobStatus, 1)
	pe := NewPosterEditor(st1, nil)
	pe.attachEnv(&posterEditEnv{
		committer: NewEditCommitter(&okTransactor{}, newKeyedMutexRegistry(), "JOB-FC", newKeyedMutexRegistry()),
		envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
			captured <- lc.GetJobStatus()
			return nil, nil
		},
		lifecycle: lc,
	})
	require.NoError(t, (&LockedMovieOps{pe: pe, movieID: "FC-F1"}).ExcludeFamily(context.Background()))
	assert.Equal(t, models.JobStatusCancelled, lc.GetJobStatus())
	assert.Equal(t, models.JobStatusRunning, <-captured)
}

func TestJobStore_AttachLocksAdmissionsAndDeleteDrain(t *testing.T) {
	s := freshStore(t)
	s.attachEditDeps(nil)
	s.attachEditDeps(&BatchJob{})
	actresses := mocks.NewMockActressRepositoryInterface(t)
	actresses.EXPECT().FindByID(mock.Anything, uint(7)).Return(nil, database.ErrNotFound)
	s.editTx = &execTransactor{unit: database.EditUnit{Actresses: actresses}}
	job := seedJobLifecycle(t, s, models.JobStatusCompleted, "")
	s.attachEditDeps(job)
	env := job.posterEditor.currentEnv()
	assert.Same(t, s.actressLocks, env.committer.famLocks)
	rel := s.movieLocks.Acquire("actress:7")
	defer rel()
	done := make(chan error, 1)
	go func() {
		done <- env.committer.Commit(context.Background(), &EditCommitPlan{Renames: []ActressRenamePlan{{ID: 7, FirstName: "x", LastName: "y"}}})
	}()
	require.NoError(t, <-done)

	job.admission.MarkGone()
	_, _, err := s.AcquireEditAccess(job.ID.String())
	require.ErrorIs(t, err, ErrJobGone)
	_, err = s.AcquireSharedLease(job.ID.String())
	require.ErrorIs(t, err, ErrJobGone)
	_, _, err = s.AcquireExclusionAccess(job.ID.String())
	require.ErrorIs(t, err, ErrJobGone)

	s2 := NewJobStore(&hookJobRepo{upsertFn: func(context.Context, *models.Job) error { return errors.New("disk wedged") }}, nil, nil, "", nil, nil)
	seedJobLifecycle(t, s2, models.JobStatusRunning, "")
	s2.recoverOrphanedJobs()

	for _, tc := range []struct {
		name    string
		status  models.JobStatus
		setup   func(*JobStore, *BatchJob) func()
		wantErr error
		wantSub string
		tomb    bool
	}{
		{"running flip", models.JobStatusCompleted, func(_ *JobStore, j *BatchJob) func() { j.lifecycle.Status = models.JobStatusRunning; return nil }, nil, "cannot delete running job", false},
		{"deleted flip", models.JobStatusCompleted, func(_ *JobStore, j *BatchJob) func() { j.lifecycle.SetDeleted(true); return nil }, ErrJobGone, "", false},
		{"gone barrier", models.JobStatusCompleted, func(_ *JobStore, j *BatchJob) func() { j.admission.MarkGone(); return nil }, ErrJobGone, "", false},
		{"pending closed done", models.JobStatusPending, func(_ *JobStore, j *BatchJob) func() { close(j.lifecycle.done); return nil }, nil, "", true},
		{"running lease", models.JobStatusRunning, func(s *JobStore, j *BatchJob) func() { r, _ := s.AcquireSharedLease(j.ID.String()); return r }, nil, "cannot delete running job", false},
		{"deleted lease", models.JobStatusCompleted, func(s *JobStore, j *BatchJob) func() {
			r, _ := s.AcquireSharedLease(j.ID.String())
			j.lifecycle.SetDeleted(true)
			return r
		}, ErrJobGone, "", false},
		{"gone lease", models.JobStatusCompleted, func(s *JobStore, j *BatchJob) func() {
			r, _ := s.AcquireSharedLease(j.ID.String())
			j.admission.MarkGone()
			return r
		}, ErrJobGone, "", false},
		{"mid-drain running", models.JobStatusCompleted, func(s *JobStore, j *BatchJob) func() {
			r, _ := s.AcquireSharedLease(j.ID.String())
			go func() {
				time.Sleep(35 * time.Millisecond)
				j.lifecycle.mu.Lock()
				j.lifecycle.Status = models.JobStatusRunning
				j.lifecycle.mu.Unlock()
			}()
			return r
		}, nil, "cannot delete running job", false},
		{"mid-drain deleted", models.JobStatusCompleted, func(s *JobStore, j *BatchJob) func() {
			r, _ := s.AcquireSharedLease(j.ID.String())
			go func() { time.Sleep(35 * time.Millisecond); j.lifecycle.SetDeleted(true) }()
			return r
		}, ErrJobGone, "", false},
		{"mid-drain gone", models.JobStatusCompleted, func(s *JobStore, j *BatchJob) func() {
			r, _ := s.AcquireSharedLease(j.ID.String())
			go func() { time.Sleep(35 * time.Millisecond); j.admission.MarkGone() }()
			return r
		}, ErrJobGone, "", false},
		{"post-lease running", models.JobStatusCompleted, func(s *JobStore, j *BatchJob) func() {
			r, _ := s.AcquireSharedLease(j.ID.String())
			go func() {
				time.Sleep(25 * time.Millisecond)
				j.lifecycle.mu.Lock()
				j.lifecycle.Status = models.JobStatusRunning
				j.lifecycle.mu.Unlock()
				r()
			}()
			return nil
		}, nil, "cannot delete running job", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := freshStore(t)
			j := seedJobLifecycle(t, st, tc.status, "")
			if c := tc.setup(st, j); c != nil {
				defer c()
			}
			derr := st.DeleteJob(j.ID.String())
			if tc.wantErr != nil {
				require.ErrorIs(t, derr, tc.wantErr)
			} else if tc.wantSub != "" {
				require.ErrorContains(t, derr, tc.wantSub)
			} else {
				require.NoError(t, derr)
			}
			assert.Equal(t, tc.tomb, st.IsTombstoned(j.ID.String()))
		})
	}

	origD, origP := deleteJobDrainTimeout, deleteJobPendingDoneTimeout
	deleteJobDrainTimeout, deleteJobPendingDoneTimeout = 100*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { deleteJobDrainTimeout, deleteJobPendingDoneTimeout = origD, origP })
	sT := freshStore(t)
	j1 := seedJobLifecycle(t, sT, models.JobStatusCompleted, "")
	rT, _ := sT.AcquireSharedLease(j1.ID.String())
	defer rT()
	require.ErrorContains(t, sT.DeleteJob(j1.ID.String()), "timed out")
	j2 := seedJobLifecycle(t, sT, models.JobStatusPending, "")
	j2.lifecycle.cancelled = true
	require.NoError(t, sT.DeleteJob(j2.ID.String()))

	jEnv := newBatchJob([]string{"/f/a.mp4", "/f/b.mp4"})
	jEnv.results.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{ResultID: "res-a", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "PRJ-4"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "PRJ-4"}})
	jEnv.results.SetFileMatchInfo("/f/a.mp4", models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "PRJ-4"})
	jEnv.results.UpdateFileResult("/f/b.mp4", &resultstore.MovieResult{ResultID: "res-b", Status: models.JobStatusRunning, Movie: &models.Movie{ID: "PRJ-5"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "PRJ-5"}})
	jEnv.results.SetProvenance("/f/a.mp4", &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "legacy"}})
	row, err := s_candidateEnvelope(jEnv,
		map[string]*resultstore.MovieResult{"/f/a.mp4": {ResultID: "res-a", Movie: &models.Movie{ID: "PRJ-6"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "PRJ-6"}}},
		map[string]*resultstore.ProvenanceData{"/f/b.mp4": {FieldSources: map[string]string{"title": "dmm"}}},
		map[string]bool{"/f/b.mp4": true})
	require.NoError(t, err)
	require.NotNil(t, row)
}

type g2BudgetScraper struct{ name string }

func (s *g2BudgetScraper) Name() string { return s.name }
func (s *g2BudgetScraper) Search(ctx context.Context, _ string) (*models.ScraperResult, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (s *g2BudgetScraper) GetURL(context.Context, string) (string, error) { return "", nil }
func (s *g2BudgetScraper) IsEnabled() bool                                { return true }
func (s *g2BudgetScraper) Config() *models.ScraperSettings {
	return &models.ScraperSettings{Enabled: true}
}
func (s *g2BudgetScraper) Close() error { return nil }

func TestScrapePhaseNamesEveryScraperWhenAllExceedQueryBudget(t *testing.T) {
	reg := scraperutil.NewScraperRegistry()
	names := []string{"r18dev", "libredmm"}
	for _, n := range names {
		reg.RegisterInstance(&g2BudgetScraper{name: n})
	}
	agg := aggregator.New(&aggregator.Config{Metadata: &aggregator.MetadataConfig{}, ScrapersPriority: names}, nil, nil, nil)
	engine := scrape.New(reg, agg, nil, nil, &scrape.Config{ScrapersPriority: names, QueryTimeout: 100 * time.Millisecond}, nil)
	inputs := makeInputs(nil)
	inputs.WF = &funcWorkflow{scrapeFn: func(ctx context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
		res, err := engine.Scrape(ctx, cmd)
		return res, &workflow.OrchestrationMeta{}, err
	}}
	inputs.Concurrency.WorkerTimeout = 5 * time.Second
	NewScrapePhase().Run(t.Context(), inputs, []string{"movie.mp4"}, ScrapePhaseConfig{})
	row := inputs.Updater.(*stubUpdater).getResult("movie.mp4")
	require.Equal(t, models.JobStatusFailed, row.Status)
	require.Equal(t, names, row.ErrorScrapers)
	require.Equal(t, "No results from any scraper: r18dev: scrape timed out; libredmm: scrape timed out", row.Error)
}

func TestBatchJob_ProfileID(t *testing.T) {
	jobRepo := database.NewJobRepository(newHistoryTestDB(t))
	store := NewJobStore(jobRepo, nil, nil, "", nil, nil)
	factory := NewBatchJobFactory(store, nil, nil, nil, BatchJobConfig{}, nil)

	job := factory.CreateJob([]string{"/video/IPX-001.mp4"}, BatchJobOptions{ID: "job-prof-1", ProfileID: "prof-a"})
	assert.Equal(t, "prof-a", job.GetProfileID())
	bj, _ := store.GetBatchJob("job-prof-1")
	ctrl, _ := store.GetJobForControl("job-prof-1")
	assert.Equal(t, "prof-a", bj.GetProfileID())
	assert.Equal(t, "prof-a", ctrl.GetProfileID())
	require.NoError(t, job.SetProfileID("prof-b"))
	reloaded, _ := NewJobStore(jobRepo, nil, nil, "", nil, nil).GetBatchJob("job-prof-1")
	assert.Equal(t, "prof-b", reloaded.GetProfileID())
	reloaded.SetJobStatus(models.JobStatusCompleted)
	require.NoError(t, reloaded.SetProfileID("prof-c"))
	row, _ := jobRepo.FindByID(context.Background(), "job-prof-1")
	assert.Equal(t, "prof-c", row.ProfileID)

	sa := factory.CreateStandaloneJob([]string{"/video/A.mp4"}, BatchJobOptions{ProfileID: "prof-sa"})
	require.NoError(t, sa.SetProfileID("prof-sa-2"))
	assert.Equal(t, "prof-sa-2", sa.GetProfileID())
	psa := factory.CreatePersistentStandaloneJob([]string{"/video/B.mp4"}, BatchJobOptions{ID: "job-ps", ProfileID: "prof-ps"})
	assert.Equal(t, "prof-ps", psa.GetProfileID())
	rawEnv := store.CreateJobBatch([]string{"/video/C.mp4"}, &JobConfig{ID: "job-env", ProfileID: "prof-env"})
	env, err := store.candidateEnvelope(rawEnv, nil, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, "prof-env", env.ProfileID)

	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_ = job.SetProfileID([]string{"prof-even", "prof-odd"}[n%2])
			_ = job.GetProfileID()
			_ = job.GetStatus().ProfileID
		}(i)
	}
	wg.Wait()

	im := NewInMemoryJobStore()
	jg := im.CreateJob([]string{"/video/2.mp4"}, &JobConfig{ID: "job-guard", ProfileID: "prof-init"})
	for _, st := range []models.JobStatus{models.JobStatusRunning, models.JobStatusOrganized, models.JobStatusReverted} {
		jg.SetJobStatus(st)
		require.ErrorIs(t, jg.SetProfileID("prof-new"), ErrProfileUpdateNotAllowed)
	}
	jg.SetJobStatus(models.JobStatusCompleted)
	require.NoError(t, jg.SetProfileID("prof-upd"))

	raw := im.CreateJobBatch([]string{"/video/3.mp4"}, &JobConfig{ID: "job-perr", ProfileID: "prof-keep"})
	raw.deps.PersistFn = func() error { return errors.New("disk full") }
	require.Error(t, raw.controller.SetProfileID("prof-fail"))
	raw.lifecycle.markDeleted()
	require.ErrorIs(t, raw.controller.SetProfileID("prof-del"), ErrJobGone)
	gone := im.CreateJobBatch([]string{"/video/4.mp4"}, &JobConfig{ID: "job-gone", ProfileID: "prof-g"})
	gone.admission.MarkGone()
	require.ErrorIs(t, gone.controller.SetProfileID("prof-g2"), ErrJobGone)

	fJob := im.CreateJobBatch([]string{"/video/F.mp4"}, &JobConfig{ID: "job-fence", ProfileID: "prof-b"})
	origWF, staleWF, winWF := &funcWorkflow{}, &funcWorkflow{}, &funcWorkflow{}
	staleCfg, winCfg := BatchJobConfig{MaxWorkers: 7}, BatchJobConfig{MaxWorkers: 4}
	fJob.controller.SetWorkflow(origWF)
	fJob.controller.SetBatchCfg(BatchJobConfig{MaxWorkers: 2})
	fJob.controller.SetJobStatus(models.JobStatusCompleted)
	var appliedWF workflow.WorkflowInterface
	var appliedW int
	fJob.applyPhase = generationFenceApplyPhase(func(_ context.Context, in applyPhaseInputs, _ ApplyPhaseConfig) {
		appliedWF, appliedW = in.WF, in.Concurrency.MaxWorkers
		in.Lifecycle.MarkOrganized()
	})
	staleExp, winExp := "prof-a", "prof-b"
	require.ErrorIs(t, fJob.controller.StartApply(context.Background(), ApplyPhaseConfig{ExpectedProfileID: &staleExp, Workflow: staleWF, BatchCfg: &staleCfg}), ErrApplyProfileMismatch)
	require.NoError(t, fJob.controller.StartApply(context.Background(), ApplyPhaseConfig{ExpectedProfileID: &winExp, Workflow: winWF, BatchCfg: &winCfg}))
	require.NoError(t, fJob.controller.Wait())
	assert.Same(t, winWF, appliedWF)
	assert.Equal(t, 4, appliedW)

	rb := im.CreateJobBatch([]string{"/video/RB.mp4"}, &JobConfig{ID: "job-rb", ProfileID: "prof-a"})
	rb.controller.SetWorkflow(&funcWorkflow{})
	rb.controller.SetJobStatus(models.JobStatusCompleted)
	pStart, pRel := make(chan struct{}), make(chan struct{})
	rb.deps.PersistFn = func() error { close(pStart); <-pRel; return errors.New("persist fail") }
	ran := false
	rb.applyPhase = generationFenceApplyPhase(func(_ context.Context, in applyPhaseInputs, _ ApplyPhaseConfig) {
		ran = true
		in.Lifecycle.MarkOrganized()
	})
	swapCh, applyCh := make(chan error, 1), make(chan error, 1)
	go func() { swapCh <- rb.controller.SetProfileID("prof-b") }()
	<-pStart
	exp := "prof-b"
	go func() {
		applyCh <- rb.controller.StartApply(context.Background(), ApplyPhaseConfig{ExpectedProfileID: &exp, Workflow: &funcWorkflow{}})
	}()
	require.Eventually(t, func() bool {
		rb.admission.mu.Lock()
		defer rb.admission.mu.Unlock()
		return rb.admission.pendingPhase > 0
	}, 2*time.Second, 5*time.Millisecond)
	close(pRel)
	require.Error(t, <-swapCh)
	require.ErrorIs(t, <-applyCh, ErrApplyProfileMismatch)
	assert.False(t, ran)
}
