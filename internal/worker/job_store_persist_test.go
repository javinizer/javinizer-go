package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/mocks"
	wfmocks "github.com/javinizer/javinizer-go/internal/mocks/workflow"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

type mockJobRepoForPersist struct {
	upsertCalled atomic.Int32
	mu           sync.Mutex
	lastJobID    string
}

func (m *mockJobRepoForPersist) Upsert(_ context.Context, job *models.Job) error {
	m.upsertCalled.Add(1)
	m.mu.Lock()
	m.lastJobID = job.ID
	m.mu.Unlock()
	return nil
}
func (m *mockJobRepoForPersist) getLastJobID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastJobID
}
func (m *mockJobRepoForPersist) Create(context.Context, *models.Job) error { return nil }
func (m *mockJobRepoForPersist) FindByID(context.Context, string) (*models.Job, error) {
	return nil, nil
}
func (m *mockJobRepoForPersist) List(context.Context) ([]models.Job, error) { return nil, nil }
func (m *mockJobRepoForPersist) Delete(context.Context, string) error       { return nil }
func (m *mockJobRepoForPersist) DeleteOrganizedOlderThan(context.Context, time.Time) error {
	return nil
}
func (m *mockJobRepoForPersist) Update(context.Context, *models.Job) error { return nil }

func TestReconstructBatchJob_PersistFnAndByID(t *testing.T) {
	t.Parallel()
	for _, useByID := range []bool{false, true} {
		mockRepo := &mockJobRepoForPersist{}
		jq := NewJobStore(mockRepo, nil, nil, t.TempDir(), nil, nil)
		job := jq.CreateJobBatch([]string{"/path/file1.mp4"}, &JobConfig{
			ID:           "test-persist-job",
			BatchJobDeps: BatchJobDeps{WF: &noopWorkflow{}, BatchCfg: BatchJobConfig{MaxWorkers: 2, WorkerTimeout: 30 * time.Second}},
		})
		require.NotNil(t, job.deps.PersistFn)
		mockRepo.upsertCalled.Store(0)
		filesJSON, _ := json.Marshal([]string{"/path/file1.mp4"})
		resultsJSON, _ := json.Marshal(map[string]*resultstore.MovieResult{
			"/path/file1.mp4": {FileMatchInfo: models.FileMatchInfo{Path: "/path/file1.mp4", MovieID: "ABC-001"}, Revision: 1, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "ABC-001"}},
		})
		rec := jq.reconstructBatchJob(&models.Job{
			ID: job.ID.String(), Status: models.JobStatusCompleted, TotalFiles: 1, Completed: 1, Progress: 100,
			Destination: "/dest", TempDir: t.TempDir(), StartedAt: time.Now(), Files: string(filesJSON), Results: string(resultsJSON),
		})
		require.NotNil(t, rec.deps.PersistFn)
		if useByID {
			jq.PersistJobByID(rec.ID.String())
		} else {
			require.NoError(t, rec.deps.PersistFn())
			assert.Equal(t, job.ID.String(), mockRepo.getLastJobID())
		}
		assert.Equal(t, int32(1), mockRepo.upsertCalled.Load())
	}
}

func TestJobStore_PersistHelpersAndParallelMutation(t *testing.T) {
	store := &JobStore{}
	f1 := store.persistFlightFor(models.MustJobID("p6-flight-map"))
	require.Same(t, f1, store.persistFlightFor(models.MustJobID("p6-flight-map")))
	bj := &BatchJob{ID: models.MustJobID("p6-bind-map")}
	bound := store.persistFlightForJob(bj)
	store.persistFlightsMu.Lock()
	store.persistFlights = nil
	store.persistFlightsMu.Unlock()
	store.bindPersistFlight(bj)
	require.Same(t, bound, store.persistFlights[bj.ID])

	im := NewInMemoryJobStore()
	jDel := seedOneMovie(t, im, "/p6/delete.mp4", "P6-DELETE")
	rel, err := im.persistFlightFor(jDel.ID).acquireExclusive(context.Background())
	require.NoError(t, err)
	require.ErrorIs(t, im.DeleteJob(jDel.ID.String()), ErrJobBusy)
	rel()

	jSync := im.CreateJobBatch(nil)
	assert.True(t, im.SyncEnvelopeGeneration(jSync.ID.String(), 4))
	assert.False(t, im.SyncEnvelopeGeneration(jSync.ID.String(), 3))
	assert.False(t, im.SyncEnvelopeGeneration("missing", 5))

	assert.False(t, samePersistEnvelope(nil, &models.Job{ID: "a"}) || samePersistEnvelope(&models.Job{ID: "a"}, nil) || samePersistEnvelope(&models.Job{ID: "a"}, &models.Job{ID: "b"}))
	now := time.Now()
	a := &models.Job{ID: "a", StartedAt: now, CompletedAt: &now, OrganizedAt: &now, RevertedAt: &now}
	b := *a
	b.StartedAt = now.Round(0)
	assert.True(t, samePersistEnvelope(a, &b))

	jSnap := NewJobStore(nil, nil, nil, "", nil, nil).CreateJobBatch([]string{"file1.mp4"})
	jSnap.lifecycle.SetDeleted(true)
	dbj, err := snapshotForPersist(jSnap)
	assert.NoError(t, err)
	assert.Nil(t, dbj)
	assert.NotEmpty(t, NewBatchJobFactory(nil, nil, nil, nil, BatchJobConfig{}, nil).CreatePersistentStandaloneJob([]string{"/src/GOOD-700.mp4"}, BatchJobOptions{}).GetID())

	var armed atomic.Bool
	entered, release := make(chan struct{}), make(chan struct{})
	sPar := NewJobStore(&hookJobRepo{upsertFn: func(context.Context, *models.Job) error {
		if armed.Load() && armed.CompareAndSwap(true, false) {
			close(entered)
			<-release
		}
		return nil
	}}, nil, nil, "", nil, nil)
	jPar := sPar.CreateJobBatch([]string{"/v/a.mp4", "/v/b.mp4"})
	for _, m := range [][3]string{{"/v/a.mp4", "A-1", "a"}, {"/v/b.mp4", "B-1", "b"}} {
		jPar.results.UpdateFileResult(m[0], &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: m[0], MovieID: m[1]}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: m[1], Title: m[2]}})
	}
	jPar.Controller().SetJobStatus(models.JobStatusCompleted)
	armed.Store(true)
	errs := make(chan error, 2)
	go func() {
		errs <- jPar.posterEditor.UpdateMovieFamily(context.Background(), "A-1", "", &models.Movie{ID: "A-1", Title: "a-edit"}, FamilySaveOptions{})
	}()
	<-entered
	go func() {
		errs <- jPar.posterEditor.UpdateMovieFamily(context.Background(), "B-1", "", &models.Movie{ID: "B-1", Title: "b-edit"}, FamilySaveOptions{})
	}()
	require.Eventually(t, func() bool {
		r, rerr := jPar.results.GetMovieResult("/v/b.mp4")
		return rerr == nil && r != nil && r.Movie != nil && r.Movie.Title == "b-edit"
	}, 2*time.Second, 10*time.Millisecond)
	close(release)
	require.NoError(t, <-errs)
	require.NoError(t, <-errs)
}

func TestDBJobPersistenceUpsertRejectsStaleEnvelopeAndRecovers(t *testing.T) {
	db := newHistoryTestDB(t)
	repo := database.NewJobRepository(db)
	initPlan, accPlan, unowned := `{"phase":"initial"}`, `{"phase":"accepted"}`, `{"phase":"must-not-replace"}`
	job := models.Job{
		ID: "persistence-stale-envelope", Status: models.JobStatusRunning, TotalFiles: 2,
		StartedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), ApplyPlan: &initPlan,
		Files: `["initial.mp4"]`, Results: `{}`, Excluded: `{}`, FileMatchInfo: `{}`,
	}
	require.NoError(t, repo.Create(t.Context(), &job))
	stale, acc := job, job
	acc.ApplyPlan, acc.Files, acc.Results, acc.Excluded, acc.FileMatchInfo = &accPlan, `["accepted.mp4"]`, `{"accepted.mp4":{"status":"completed"}}`, `{"excluded.mp4":true}`, `{"accepted.mp4":{"movie_id":"ACCEPTED-1"}}`
	gen, err := repo.CommitEnvelope(t.Context(), &acc, job.EnvelopeGeneration)
	require.NoError(t, err)
	require.Equal(t, job.EnvelopeGeneration+1, gen)

	snap := func() []models.Job {
		var rows []models.Job
		require.NoError(t, db.WithContext(t.Context()).Order("id ASC").Find(&rows).Error)
		return rows
	}
	before := snap()
	stale.Status, stale.Completed, stale.Results = models.JobStatusFailed, 99, `{"stale":"must not land"}`
	callerBefore := stale
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))

	p := &dbJobPersistence{jobRepo: repo}
	err = p.UpsertJob(&stale)
	require.ErrorIs(t, err, database.ErrStaleEnvelopeGeneration)
	require.Contains(t, logs.String(), "level=warning")
	require.Equal(t, callerBefore, stale)
	require.Equal(t, before, snap())

	fresh, err := repo.FindByID(t.Context(), job.ID)
	require.NoError(t, err)
	fresh.Completed, fresh.Progress, fresh.ApplyPlan, fresh.Files, fresh.Results, fresh.Excluded, fresh.FileMatchInfo = 1, 50, &unowned, `[]`, `{}`, `{}`, `{}`
	want := before[0]
	want.Completed, want.Progress = 1, 50
	want.EnvelopeGeneration++
	want.PruneVersion++
	logs.Reset()
	require.NoError(t, p.UpsertJob(fresh))
	require.Equal(t, want, *fresh)
	require.Equal(t, []models.Job{want}, snap())
	require.Empty(t, logs.String())
}

func TestPersistToDatabase_EnvelopeFencing(t *testing.T) {
	t.Run("monotonic generation and deleted skip", func(t *testing.T) {
		repo := &hookEnvelopeJobRepo{hookJobRepo: hookJobRepo{
			findByIDFn:       func(_ context.Context, id string) (*models.Job, error) { return &models.Job{ID: id}, nil },
			commitEnvelopeFn: func(_ context.Context, j *models.Job, _ uint64) (uint64, error) { j.PruneVersion = 6; return 1, nil },
		}}
		job := newBatchJob([]string{"/p6.mp4"})
		job.envelopeGeneration = 5
		require.NoError(t, persistToDatabase(repo, job))
		assert.Equal(t, uint64(5), job.envelopeGeneration)
		assert.Equal(t, uint64(6), job.pruneVersion)

		jDel := newBatchJob([]string{"/f/a.mp4"})
		jDel.lifecycle.SetDeleted(true)
		require.NoError(t, persistToDatabase(mocks.NewMockJobRepositoryInterface(t), jDel))
	})

	for _, tc := range []struct {
		name    string
		find2   func(string) (*models.Job, error)
		find1   error
		wantErr error
		wantSub string
	}{
		{"initial lookup fail", nil, errors.New("initial lookup failed"), nil, "initial lookup failed"},
		{"stale different envelope", func(id string) (*models.Job, error) {
			return &models.Job{ID: id, EnvelopeGeneration: 1, Results: "newer"}, nil
		}, nil, database.ErrStaleEnvelopeGeneration, ""},
		{"refresh lookup fail", func(string) (*models.Job, error) { return nil, errors.New("lookup failed") }, nil, nil, "lookup failed"},
		{"refresh missing latest", func(string) (*models.Job, error) { return nil, nil }, nil, database.ErrNotFound, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var finds atomic.Int32
			repo := &hookEnvelopeJobRepo{hookJobRepo: hookJobRepo{
				findByIDFn: func(_ context.Context, id string) (*models.Job, error) {
					if finds.Add(1) == 1 {
						if tc.find1 != nil {
							return nil, tc.find1
						}
						return &models.Job{ID: id}, nil
					}
					return tc.find2(id)
				},
				commitEnvelopeFn: func(context.Context, *models.Job, uint64) (uint64, error) {
					return 0, database.ErrStaleEnvelopeGeneration
				},
			}}
			err := persistToDatabase(repo, newBatchJob([]string{"/p6.mp4"}))
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
			} else {
				require.ErrorContains(t, err, tc.wantSub)
			}
		})
	}

	t.Run("stale generation refreshes once", func(t *testing.T) {
		var calls, finds atomic.Int32
		var latest atomic.Pointer[models.Job]
		repo := &hookEnvelopeJobRepo{hookJobRepo: hookJobRepo{
			findByIDFn: func(_ context.Context, id string) (*models.Job, error) {
				if finds.Add(1) == 1 {
					return &models.Job{ID: id}, nil
				}
				c := *latest.Load()
				return &c, nil
			},
			commitEnvelopeFn: func(_ context.Context, j *models.Job, _ uint64) (uint64, error) {
				if calls.Add(1) == 1 {
					c := *j
					c.EnvelopeGeneration = 1
					latest.Store(&c)
					return 0, database.ErrStaleEnvelopeGeneration
				}
				j.EnvelopeGeneration = 2
				latest.Store(j)
				return 2, nil
			},
		}}
		job := newBatchJob([]string{"/p6-refresh.mp4"})
		job.ID = models.MustJobID("p6-refresh-job")
		require.NoError(t, persistToDatabase(repo, job))
		require.Equal(t, int32(2), calls.Load())
		require.Equal(t, uint64(2), job.envelopeGeneration)
	})
}

type g2StubPersistence struct {
	noopJobPersistence
	persistFn func(*BatchJob) error
	err       error
}

func (p *g2StubPersistence) PersistJob(j *BatchJob) error {
	if p.persistFn != nil {
		return p.persistFn(j)
	}
	return p.err
}
func (p *g2StubPersistence) PersistJobByID(string) error  { return p.err }
func (p *g2StubPersistence) DeleteJobFromDB(string) error { return p.err }
func (p *g2StubPersistence) UpsertJob(*models.Job) error  { return p.err }

func TestInitialPersistReporterAndCandidateProjection(t *testing.T) {
	boom := errors.New("upsert failed")
	var reported []error
	store := NewInMemoryJobStore(WithPersistence(&g2StubPersistence{err: boom}), WithInitialPersistErrorReporter(func(err error) { reported = append(reported, err) }))
	job := store.CreateJobBatch([]string{"file1.mp4"})
	_, ok := store.GetJob(job.ID.String())
	assert.True(t, ok)
	require.Len(t, reported, 1)
	assert.ErrorIs(t, reported[0], boom)

	j2 := newBatchJob([]string{"/f/a.mp4", "/f/b.mp4", "/f/c.mp4"})
	for _, r := range []struct {
		p, rid, id string
		st         models.JobStatus
	}{{"/f/a.mp4", "a", "P1", models.JobStatusCompleted}, {"/f/b.mp4", "b", "P2", models.JobStatusRunning}, {"/f/c.mp4", "c", "P3", models.JobStatusFailed}} {
		j2.results.UpdateFileResult(r.p, &resultstore.MovieResult{ResultID: r.rid, Status: r.st, Movie: &models.Movie{ID: r.id}, FileMatchInfo: models.FileMatchInfo{Path: r.p, MovieID: r.id}})
	}
	cand := &resultstore.MovieResult{ResultID: "a", Movie: &models.Movie{ID: "PN"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "PN"}}
	for _, tc := range []struct {
		ov   map[string]*resultstore.MovieResult
		prov map[string]*resultstore.ProvenanceData
		excl map[string]bool
	}{
		{map[string]*resultstore.MovieResult{"/f/a.mp4": cand, "/f/ghost": nil}, map[string]*resultstore.ProvenanceData{"/f/a.mp4": {FieldSources: map[string]string{"title": "dmm"}}}, nil},
		{nil, nil, map[string]bool{"/f/b.mp4": true}},
		{nil, nil, map[string]bool{"/f/a.mp4": true, "/f/b.mp4": true, "/f/c.mp4": true}},
	} {
		row, err := s_candidateEnvelope(j2, tc.ov, tc.prov, tc.excl)
		require.NoError(t, err)
		require.NotNil(t, row)
	}
}

type g2FlightCancelCtx struct {
	done, ready chan struct{}
	once        sync.Once
}

func g2NewFlightCancelCtx() *g2FlightCancelCtx {
	return &g2FlightCancelCtx{done: make(chan struct{}), ready: make(chan struct{})}
}
func (c *g2FlightCancelCtx) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *g2FlightCancelCtx) Done() <-chan struct{} {
	c.once.Do(func() { close(c.ready) })
	return c.done
}
func (c *g2FlightCancelCtx) Err() error {
	select {
	case <-c.done:
		return context.Canceled
	default:
		return nil
	}
}
func (c *g2FlightCancelCtx) Value(any) any { return nil }

func TestJobPersistFlight_AllPaths(t *testing.T) {
	startBlocked := func(fl *jobPersistFlight, ret error) (chan error, chan struct{}) {
		entered, rel, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		var once sync.Once
		go func() {
			done <- fl.do(context.Background(), func() error { once.Do(func() { close(entered) }); <-rel; return ret })
		}()
		<-entered
		return done, rel
	}
	waitWaiters := func(fl *jobPersistFlight, n int) {
		require.Eventually(t, func() bool {
			fl.mu.Lock()
			defer fl.mu.Unlock()
			return len(fl.waiters) == n
		}, time.Second, time.Millisecond)
	}

	t.Run("error fan-out and canceled waiters", func(t *testing.T) {
		fl, pErr := newJobPersistFlight(), errors.New("persist failed")
		o1, r1 := startBlocked(fl, pErr)
		w1 := make(chan error, 1)
		go func() { w1 <- fl.do(context.Background(), func() error { return pErr }) }()
		waitWaiters(fl, 2)
		close(r1)
		require.ErrorIs(t, <-o1, pErr)
		require.ErrorIs(t, <-w1, pErr)

		fl2 := newJobPersistFlight()
		o2, r2 := startBlocked(fl2, nil)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		require.ErrorIs(t, fl2.do(ctx, func() error { return nil }), context.Canceled)
		wCtx := g2NewFlightCancelCtx()
		w2 := make(chan error, 1)
		go func() { w2 <- fl2.do(wCtx, func() error { return nil }) }()
		<-wCtx.ready
		close(wCtx.done)
		require.ErrorIs(t, <-w2, context.Canceled)
		close(r2)
		require.NoError(t, <-o2)
	})

	t.Run("exclusive fence, sealing, validation, and cancel branches", func(t *testing.T) {
		fl := newJobPersistFlight()
		o1, r1 := startBlocked(fl, nil)
		exDone := make(chan error, 1)
		go func() { _, e := fl.acquireExclusive(context.Background()); exDone <- e }()
		require.Eventually(t, func() bool { fl.mu.Lock(); defer fl.mu.Unlock(); return fl.exclusive }, time.Second, time.Millisecond)
		queued := make(chan error, 1)
		go func() { queued <- fl.do(context.Background(), func() error { return nil }) }()
		select {
		case err := <-queued:
			t.Fatalf("unexpected early: %v", err)
		case <-time.After(40 * time.Millisecond):
		}
		close(r1)
		require.NoError(t, <-o1)
		require.NoError(t, <-exDone)
		fl.sealExclusive(ErrJobGone)
		require.ErrorIs(t, <-queued, ErrJobGone)
		_, err := fl.acquireExclusive(context.Background())
		require.ErrorIs(t, err, ErrJobGone)

		flV := newJobPersistFlight()
		require.NoError(t, flV.do(nil, func() error { return nil }))
		require.ErrorContains(t, flV.do(context.Background(), nil), "requires a callback")
		flV.exclusive = true
		require.ErrorIs(t, flV.do(context.Background(), func() error { return nil }), ErrJobBusy)
		flV.exclusive = false
		rel, err := flV.acquireExclusive(nil)
		require.NoError(t, err)
		rel()
		flV.releaseExclusive()
		cCtx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err = flV.acquireExclusive(cCtx)
		require.ErrorIs(t, err, context.Canceled)

		for _, isExclWait := range []bool{false, true} {
			f := newJobPersistFlight()
			if isExclWait {
				f.active, f.idle = true, make(chan struct{})
			} else {
				f.exclusive, f.exclusiveDone = true, make(chan struct{})
			}
			fCtx := g2NewFlightCancelCtx()
			ch := make(chan error, 1)
			go func() {
				if isExclWait {
					_, e := f.acquireExclusive(fCtx)
					ch <- e
				} else {
					ch <- f.do(fCtx, func() error { return nil })
				}
			}()
			<-fCtx.ready
			close(fCtx.done)
			require.ErrorIs(t, <-ch, context.Canceled)
		}
	})

	t.Run("overlapping requests use fresh follow-up", func(t *testing.T) {
		fl := newJobPersistFlight()
		var mu sync.Mutex
		state := "before"
		var snaps []string
		var calls atomic.Int32
		entered, rel := make(chan struct{}), make(chan struct{})
		persist := func() error {
			c := calls.Add(1)
			mu.Lock()
			snaps = append(snaps, state)
			mu.Unlock()
			if c == 1 {
				close(entered)
				<-rel
			}
			return nil
		}
		o, w := make(chan error, 1), make(chan error, 1)
		go func() { o <- fl.do(context.Background(), persist) }()
		<-entered
		mu.Lock()
		state = "after"
		mu.Unlock()
		go func() { w <- fl.do(context.Background(), persist) }()
		waitWaiters(fl, 2)
		close(rel)
		require.NoError(t, <-o)
		require.NoError(t, <-w)
		require.Equal(t, []string{"before", "after"}, snaps)
	})
}

func TestPhaseStalePersistAndMarkerRecovery(t *testing.T) {
	j1 := newBatchJob(nil)
	j1.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	j1.deps.PersistFn = func() error { return database.ErrStaleEnvelopeGeneration }
	require.ErrorIs(t, j1.Controller().StartScrape(context.Background(), nil, ScrapePhaseConfig{}), database.ErrStaleEnvelopeGeneration)
	require.Equal(t, models.JobStatusFailed, j1.lifecycle.GetJobStatus())

	j2 := newBatchJob(nil)
	j2.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	var calls atomic.Int32
	j2.deps.PersistFn = func() error {
		if calls.Add(1) == 1 {
			return nil
		}
		return database.ErrStaleEnvelopeGeneration
	}
	require.NoError(t, j2.Controller().StartScrape(context.Background(), nil, ScrapePhaseConfig{}))
	require.NoError(t, j2.Controller().Wait())
	require.GreaterOrEqual(t, calls.Load(), int32(2))

	in := makeApplyInputs(&stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "P6-APPLY"}}})
	in.Results["/source/P6-APPLY.mp4"] = &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/source/P6-APPLY.mp4", MovieID: "P6-APPLY"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "P6-APPLY"}}
	var aCalls atomic.Int32
	in.persister = persistFunc(func() error { aCalls.Add(1); return database.ErrStaleEnvelopeGeneration })
	NewApplyPhase().Run(context.Background(), in, ApplyPhaseConfig{})
	require.Equal(t, int32(1), aCalls.Load())

	for _, failPersist := range []bool{false, true} {
		row, err := jobpersist.Encode(jobpersist.Snapshot{ID: "f4-job", Status: models.JobStatusCancelled, CurrentPhase: "apply", Files: []string{"/f/a.mp4"}})
		require.NoError(t, err)
		var persisted []*BatchJob
		var doneAt []bool
		p := &g2StubPersistence{persistFn: func(j *BatchJob) error {
			if failPersist {
				return errors.New("db wedged")
			}
			persisted = append(persisted, j)
			select {
			case <-j.lifecycle.Done():
				doneAt = append(doneAt, true)
			default:
				doneAt = append(doneAt, false)
			}
			return nil
		}}
		j := (&JobStore{jobs: map[models.JobID]*BatchJob{}, persistence: p}).reconstructBatchJob(row)
		assert.Equal(t, "", j.lifecycle.CurrentPhase())
		if !failPersist {
			require.Equal(t, []bool{false}, doneAt)
			<-j.lifecycle.Done()
		}
	}

	var orph []*BatchJob
	jq := &JobStore{jobs: map[models.JobID]*BatchJob{}, persistence: &g2StubPersistence{persistFn: func(j *BatchJob) error { orph = append(orph, j); return nil }}}
	oj := &BatchJob{ID: models.MustJobID("orphan-1"), lifecycle: &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}}
	oj.lifecycle.SetCurrentPhase("apply")
	jq.jobs[oj.ID] = oj
	jq.recoverOrphanedJobs()
	assert.Equal(t, models.JobStatusFailed, oj.lifecycle.GetJobStatus())
	assert.Equal(t, "", oj.lifecycle.CurrentPhase())
	require.Len(t, orph, 1)
}
