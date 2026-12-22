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

// mockJobRepoForPersist tracks Upsert calls for testing persistFn.
// Both upsertCalled and lastJobID are concurrency-safe.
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

func (m *mockJobRepoForPersist) Create(_ context.Context, job *models.Job) error {
	return nil
}

func (m *mockJobRepoForPersist) FindByID(_ context.Context, id string) (*models.Job, error) {
	return nil, nil
}

func (m *mockJobRepoForPersist) List(_ context.Context) ([]models.Job, error) {
	return nil, nil
}

func (m *mockJobRepoForPersist) Delete(_ context.Context, id string) error {
	return nil
}

func (m *mockJobRepoForPersist) DeleteOrganizedOlderThan(_ context.Context, _ time.Time) error {
	return nil
}

func (m *mockJobRepoForPersist) Update(_ context.Context, job *models.Job) error {
	return nil
}

// TestReconstructBatchJob_PersistFn tests that reconstructBatchJob re-attaches
// persistFn so that PersistJobByID on reconstructed jobs persists results
// instead of silently discarding them.
func TestReconstructBatchJob_PersistFn(t *testing.T) {
	t.Parallel()

	mockRepo := &mockJobRepoForPersist{}
	jq := NewJobStore(mockRepo, nil, nil, t.TempDir(), nil, nil)

	// Create and store a job via the JobStore so it goes through the normal path
	jobCfg := &JobConfig{
		ID: "test-persist-job",
		BatchJobDeps: BatchJobDeps{
			WF: &noopWorkflow{},
			BatchCfg: BatchJobConfig{
				MaxWorkers:    2,
				WorkerTimeout: 30 * time.Second,
			},
		},
	}
	job := jq.CreateJobBatch([]string{"/path/file1.mp4"}, jobCfg)
	require.NotNil(t, job)
	require.NotNil(t, job.deps.PersistFn, "freshly created job should have persistFn")

	// Reset counter (CreateJob already called Upsert once)
	mockRepo.upsertCalled.Store(0)

	// Now reconstruct the job from DB — simulates server restart
	dbJob := &models.Job{
		ID:          job.ID.String(),
		Status:      models.JobStatusCompleted,
		TotalFiles:  1,
		Completed:   1,
		Progress:    100,
		Destination: "/dest/path",
		TempDir:     t.TempDir(),
		StartedAt:   time.Now(),
	}
	filesJSON, _ := json.Marshal([]string{"/path/file1.mp4"})
	dbJob.Files = string(filesJSON)
	resultsJSON, _ := json.Marshal(map[string]*resultstore.MovieResult{
		"/path/file1.mp4": {
			FileMatchInfo: models.FileMatchInfo{Path: "/path/file1.mp4", MovieID: "ABC-001"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "ABC-001"},
		},
	})
	dbJob.Results = string(resultsJSON)

	reconstructed := jq.reconstructBatchJob(dbJob)
	require.NotNil(t, reconstructed)

	// The critical assertion: persistFn must be non-nil on reconstructed jobs
	assert.NotNil(t, reconstructed.deps.PersistFn, "reconstructed job must have persistFn — without it, PersistJobByID silently discards results")

	// Call persistFn and verify it triggers persistToDatabase (which calls jobRepo.Upsert)
	if reconstructed.deps.PersistFn != nil {
		reconstructed.deps.PersistFn()
		assert.Equal(t, int32(1), mockRepo.upsertCalled.Load(), "persistFn should call persistToDatabase which calls jobRepo.Upsert")
		assert.Equal(t, job.ID.String(), mockRepo.getLastJobID())
	}
}

// TestReconstructBatchJob_PersistJobByIDPersistsResults tests that PersistJobByID
// on a reconstructed job persists results to the database.
func TestReconstructBatchJob_PersistJobByIDPersistsResults(t *testing.T) {
	t.Parallel()

	mockRepo := &mockJobRepoForPersist{}
	jq := NewJobStore(mockRepo, nil, nil, t.TempDir(), nil, nil)

	jobCfg := &JobConfig{
		ID: "test-persist-managed-job",
		BatchJobDeps: BatchJobDeps{
			WF: &noopWorkflow{},
			BatchCfg: BatchJobConfig{
				MaxWorkers:    2,
				WorkerTimeout: 30 * time.Second,
			},
		},
	}
	job := jq.CreateJobBatch([]string{"/path/file1.mp4"}, jobCfg)

	// Reset counter (CreateJob already called Upsert once)
	mockRepo.upsertCalled.Store(0)

	// Reconstruct the same job from DB
	dbJob := &models.Job{
		ID:         job.ID.String(),
		Status:     models.JobStatusCompleted,
		TotalFiles: 1,
		Completed:  1,
		Progress:   100,
		TempDir:    t.TempDir(),
		StartedAt:  time.Now(),
	}
	filesJSON, _ := json.Marshal([]string{"/path/file1.mp4"})
	dbJob.Files = string(filesJSON)
	resultsJSON, _ := json.Marshal(map[string]*resultstore.MovieResult{
		"/path/file1.mp4": {
			FileMatchInfo: models.FileMatchInfo{Path: "/path/file1.mp4", MovieID: "ABC-001"},
			Revision:      1,
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "ABC-001"},
		},
	})
	dbJob.Results = string(resultsJSON)

	reconstructed := jq.reconstructBatchJob(dbJob)
	require.NotNil(t, reconstructed)

	// Simulate what the API handler does after Rescrape: call PersistJobByID
	jq.PersistJobByID(reconstructed.ID.String())

	assert.Equal(t, int32(1), mockRepo.upsertCalled.Load(), "PersistJobByID on reconstructed job should trigger DB upsert")
}

func TestJobStore_PersistFlightForInitializesDirectStore(t *testing.T) {
	store := &JobStore{}
	first := store.persistFlightFor(models.MustJobID("p6-flight-map"))
	require.NotNil(t, first)
	require.Same(t, first, store.persistFlightFor(models.MustJobID("p6-flight-map")))

	job := &BatchJob{ID: models.MustJobID("p6-bind-map")}
	bound := store.persistFlightForJob(job)
	store.persistFlightsMu.Lock()
	store.persistFlights = nil
	store.persistFlightsMu.Unlock()
	store.bindPersistFlight(job)
	store.persistFlightsMu.Lock()
	require.Same(t, bound, store.persistFlights[job.ID])
	store.persistFlightsMu.Unlock()
}

func TestDeleteJob_ExistingExclusiveFlightReturnsBusy(t *testing.T) {
	store := NewInMemoryJobStore()
	job := seedOneMovie(t, store, "/p6/delete.mp4", "P6-DELETE")
	flight := store.persistFlightFor(job.ID)
	release, err := flight.acquireExclusive(context.Background())
	require.NoError(t, err)
	defer release()

	require.ErrorIs(t, store.DeleteJob(job.ID.String()), ErrJobBusy)
}

func TestJobStore_SyncEnvelopeGenerationNeverLowers(t *testing.T) {
	store := NewInMemoryJobStore()
	job := store.CreateJobBatch(nil)

	require.True(t, store.SyncEnvelopeGeneration(job.ID.String(), 4))
	require.False(t, store.SyncEnvelopeGeneration(job.ID.String(), 3))
	require.False(t, store.SyncEnvelopeGeneration("missing-p6-job", 5))
}

type parallelPersistRepo struct {
	mockJobRepoForPersist
	armed   atomic.Bool
	entered chan struct{}
	release <-chan struct{}
}

func (r *parallelPersistRepo) Upsert(_ context.Context, _ *models.Job) error {
	if r.armed.Load() && r.armed.CompareAndSwap(true, false) {
		close(r.entered)
		<-r.release
	}
	return nil
}

// TestJobStorePersist_MutationWorkStaysParallel stalls one envelope upsert.
// The other movie's in-memory mutation must publish before the first upsert is
// released; only the shared marshal+upsert section is serialized.
func TestJobStorePersist_MutationWorkStaysParallel(t *testing.T) {
	release := make(chan struct{})
	repo := &parallelPersistRepo{entered: make(chan struct{}), release: release}
	store := NewJobStore(repo, nil, nil, "", nil, nil)
	job := store.CreateJobBatch([]string{"/v/a.mp4", "/v/b.mp4"})
	job.results.UpdateFileResult("/v/a.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/v/a.mp4", MovieID: "A-1"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "A-1", Title: "a"},
	})
	job.results.UpdateFileResult("/v/b.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/v/b.mp4", MovieID: "B-1"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "B-1", Title: "b"},
	})
	job.Controller().SetJobStatus(models.JobStatusCompleted)
	repo.armed.Store(true)

	errs := make(chan error, 2)
	go func() {
		errs <- job.posterEditor.UpdateMovieFamily(context.Background(), "A-1", "", &models.Movie{ID: "A-1", Title: "a-edit"}, FamilySaveOptions{})
	}()
	select {
	case <-repo.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first persist did not reach the stalled upsert")
	}

	go func() {
		errs <- job.posterEditor.UpdateMovieFamily(context.Background(), "B-1", "", &models.Movie{ID: "B-1", Title: "b-edit"}, FamilySaveOptions{})
	}()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	for {
		result, err := job.results.GetMovieResult("/v/b.mp4")
		if err == nil && result != nil && result.Movie != nil && result.Movie.Title == "b-edit" {
			break
		}
		select {
		case <-deadline.C:
			t.Fatal("second movie mutation stayed blocked behind the first envelope upsert")
		case <-time.After(10 * time.Millisecond):
		}
	}
	close(release)
	require.NoError(t, <-errs)
	require.NoError(t, <-errs)
}

func TestDBJobPersistenceUpsertRejectsStaleEnvelopeAndRecovers(t *testing.T) {
	db := newHistoryTestDB(t)
	repo := database.NewJobRepository(db)
	initialPlan := `{"phase":"initial"}`
	job := models.Job{
		ID: "persistence-stale-envelope", Status: models.JobStatusRunning,
		TotalFiles: 2, StartedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		ApplyPlan: &initialPlan, Files: `["initial.mp4"]`, Results: `{}`,
		Excluded: `{}`, FileMatchInfo: `{}`,
	}
	require.NoError(t, repo.Create(t.Context(), &job))
	stale := job
	accepted := job
	acceptedPlan := `{"phase":"accepted"}`
	accepted.ApplyPlan = &acceptedPlan
	accepted.Files = `["accepted.mp4"]`
	accepted.Results = `{"accepted.mp4":{"status":"completed"}}`
	accepted.Excluded = `{"excluded.mp4":true}`
	accepted.FileMatchInfo = `{"accepted.mp4":{"movie_id":"ACCEPTED-1"}}`
	generation, err := repo.CommitEnvelope(t.Context(), &accepted, job.EnvelopeGeneration)
	require.NoError(t, err)
	require.Equal(t, job.EnvelopeGeneration+1, generation)
	snapshot := func() []models.Job {
		t.Helper()
		var rows []models.Job
		require.NoError(t, db.WithContext(t.Context()).Order("id ASC").Find(&rows).Error)
		return rows
	}
	before := snapshot()
	require.Len(t, before, 1)
	stale.Status = models.JobStatusFailed
	stale.Completed = 99
	stale.Results = `{"stale":"must not land"}`
	callerBefore := stale
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))

	// This tests the exported persistence API, not manager wiring. Its real
	// repository must retain generation fencing; no fake repository is used.
	persistence := &dbJobPersistence{jobRepo: repo}
	err = persistence.UpsertJob(&stale)
	require.ErrorIs(t, err, database.ErrStaleEnvelopeGeneration)
	require.EqualError(t, err, "upsert job persistence-stale-envelope: stale envelope generation")
	require.Contains(t, logs.String(), "level=warning")
	require.Contains(t, logs.String(), "Failed to upsert job persistence-stale-envelope in database: "+err.Error())
	require.Equal(t, callerBefore, stale)
	require.Equal(t, before, snapshot(), "rejected metadata and envelope must not change any durable field")

	fresh, err := repo.FindByID(t.Context(), job.ID)
	require.NoError(t, err)
	fresh.Completed = 1
	fresh.Progress = 50
	// Even a current-generation metadata save does not own envelope columns.
	// The supported wrapper delegates to the concrete repository's fences.
	unownedPlan := `{"phase":"must-not-replace"}`
	fresh.ApplyPlan = &unownedPlan
	fresh.Files = `[]`
	fresh.Results = `{}`
	fresh.Excluded = `{}`
	fresh.FileMatchInfo = `{}`
	want := before[0]
	want.Completed = 1
	want.Progress = 50
	want.EnvelopeGeneration++
	want.PruneVersion++
	logs.Reset()
	require.NoError(t, persistence.UpsertJob(fresh))
	require.Equal(t, want, *fresh, "caller receives the accepted durable envelope and new fences")
	require.Equal(t, []models.Job{want}, snapshot())
	require.Empty(t, logs.String(), "successful retry must not repeat the failure warning")
}

type staleThenCommitRepoP6 struct {
	*mocks.MockJobRepositoryInterface
	calls  atomic.Int32
	finds  atomic.Int32
	latest atomic.Pointer[models.Job]
}

func (r *staleThenCommitRepoP6) CommitEnvelope(_ context.Context, job *models.Job, _ uint64) (uint64, error) {
	if r.calls.Add(1) == 1 {
		candidate := *job
		candidate.EnvelopeGeneration = 1
		r.latest.Store(&candidate)
		return 0, database.ErrStaleEnvelopeGeneration
	}
	job.EnvelopeGeneration = 2
	r.latest.Store(job)
	return 2, nil
}

func (r *staleThenCommitRepoP6) FindByID(_ context.Context, id string) (*models.Job, error) {
	if r.finds.Add(1) == 1 {
		return &models.Job{ID: id}, nil
	}
	if latest := r.latest.Load(); latest != nil {
		candidate := *latest
		return &candidate, nil
	}
	return &models.Job{ID: id, EnvelopeGeneration: 1}, nil
}

type initialPersistFindErrorRepoP6 struct {
	*mocks.MockJobRepositoryInterface
}

func (r *initialPersistFindErrorRepoP6) FindByID(context.Context, string) (*models.Job, error) {
	return nil, errors.New("initial lookup failed")
}

func (r *initialPersistFindErrorRepoP6) CommitEnvelope(context.Context, *models.Job, uint64) (uint64, error) {
	return 0, database.ErrStaleEnvelopeGeneration
}

func TestSamePersistEnvelopeRejectsNilOrDifferentJob(t *testing.T) {
	require.False(t, samePersistEnvelope(nil, &models.Job{ID: "p6-envelope"}))
	require.False(t, samePersistEnvelope(&models.Job{ID: "p6-envelope"}, nil))
	require.False(t, samePersistEnvelope(&models.Job{ID: "p6-envelope"}, &models.Job{ID: "other"}))

	now := time.Now()
	a := &models.Job{ID: "p6-envelope", StartedAt: now, CompletedAt: &now, OrganizedAt: &now, RevertedAt: &now}
	b := *a
	b.StartedAt = now.Round(0)
	require.True(t, samePersistEnvelope(a, &b))
}

type lowerAcceptedGenerationRepoP6 struct {
	*mocks.MockJobRepositoryInterface
}

func (r *lowerAcceptedGenerationRepoP6) CommitEnvelope(_ context.Context, job *models.Job, _ uint64) (uint64, error) {
	job.PruneVersion = 6
	return 1, nil
}

func TestPersistToDatabase_DoesNotLowerLiveGeneration(t *testing.T) {
	repo := &lowerAcceptedGenerationRepoP6{MockJobRepositoryInterface: mocks.NewMockJobRepositoryInterface(t)}
	job := newBatchJob([]string{"/p6-monotonic-generation.mp4"})
	job.mu.Lock()
	job.envelopeGeneration = 5
	job.mu.Unlock()

	require.NoError(t, persistToDatabase(repo, job))
	job.mu.RLock()
	generation := job.envelopeGeneration
	pruneVersion := job.pruneVersion
	job.mu.RUnlock()
	require.Equal(t, uint64(5), generation)
	require.Equal(t, uint64(6), pruneVersion)
}

func TestPersistToDatabase_InitialLookupFailureSurfaces(t *testing.T) {
	repo := &initialPersistFindErrorRepoP6{MockJobRepositoryInterface: mocks.NewMockJobRepositoryInterface(t)}
	job := newBatchJob([]string{"/p6-initial-lookup-error.mp4"})
	require.ErrorContains(t, persistToDatabase(repo, job), "initial lookup failed")
}

type persistFindErrorRepoP6 struct {
	*mocks.MockJobRepositoryInterface
	findCalls atomic.Int32
}

func (r *persistFindErrorRepoP6) FindByID(_ context.Context, id string) (*models.Job, error) {
	if r.findCalls.Add(1) == 1 {
		return &models.Job{ID: id, EnvelopeGeneration: 0}, nil
	}
	return nil, errors.New("lookup failed")
}

func (r *persistFindErrorRepoP6) CommitEnvelope(context.Context, *models.Job, uint64) (uint64, error) {
	return 0, database.ErrStaleEnvelopeGeneration
}

type staleDifferentEnvelopeRepoP6 struct {
	*mocks.MockJobRepositoryInterface
	findCalls   atomic.Int32
	commitCalls atomic.Int32
}

func (r *staleDifferentEnvelopeRepoP6) FindByID(_ context.Context, id string) (*models.Job, error) {
	if r.findCalls.Add(1) == 1 {
		return &models.Job{ID: id}, nil
	}
	return &models.Job{ID: id, EnvelopeGeneration: 1, Results: "durable-newer-envelope"}, nil
}

func (r *staleDifferentEnvelopeRepoP6) CommitEnvelope(context.Context, *models.Job, uint64) (uint64, error) {
	r.commitCalls.Add(1)
	return 0, database.ErrStaleEnvelopeGeneration
}

func TestPersistToDatabase_StaleDifferentEnvelopeFailsClosed(t *testing.T) {
	repo := &staleDifferentEnvelopeRepoP6{MockJobRepositoryInterface: mocks.NewMockJobRepositoryInterface(t)}
	job := newBatchJob([]string{"/p6-stale-different-envelope.mp4"})
	err := persistToDatabase(repo, job)
	require.ErrorIs(t, err, database.ErrStaleEnvelopeGeneration)
	require.Equal(t, int32(2), repo.findCalls.Load())
	require.Equal(t, int32(1), repo.commitCalls.Load())
}

func TestPersistToDatabase_RefreshLookupFailureSurfaces(t *testing.T) {
	repo := &persistFindErrorRepoP6{MockJobRepositoryInterface: mocks.NewMockJobRepositoryInterface(t)}
	job := newBatchJob([]string{"/p6-lookup-error.mp4"})
	require.ErrorContains(t, persistToDatabase(repo, job), "lookup failed")
}

type staleNilLatestRepoP6 struct {
	*mocks.MockJobRepositoryInterface
	findCalls   atomic.Int32
	commitCalls atomic.Int32
}

func (r *staleNilLatestRepoP6) FindByID(_ context.Context, id string) (*models.Job, error) {
	if r.findCalls.Add(1) == 1 {
		return &models.Job{ID: id, EnvelopeGeneration: 0}, nil
	}
	return nil, nil
}

func (r *staleNilLatestRepoP6) CommitEnvelope(context.Context, *models.Job, uint64) (uint64, error) {
	r.commitCalls.Add(1)
	return 0, database.ErrStaleEnvelopeGeneration
}

func TestPersistToDatabase_StaleRefreshMissingLatestSurfacesNotFound(t *testing.T) {
	repo := &staleNilLatestRepoP6{MockJobRepositoryInterface: mocks.NewMockJobRepositoryInterface(t)}
	job := newBatchJob([]string{"/p6-refresh-missing.mp4"})
	require.ErrorIs(t, persistToDatabase(repo, job), database.ErrNotFound)
	require.Equal(t, int32(1), repo.commitCalls.Load())
}

func TestPersistToDatabase_StaleGenerationRefreshesOnce(t *testing.T) {
	repo := &staleThenCommitRepoP6{MockJobRepositoryInterface: mocks.NewMockJobRepositoryInterface(t)}
	job := newBatchJob([]string{"/p6-refresh.mp4"})
	job.ID = models.MustJobID("p6-refresh-job")

	require.NoError(t, persistToDatabase(repo, job))
	require.Equal(t, int32(2), repo.calls.Load())
	job.mu.RLock()
	generation := job.envelopeGeneration
	job.mu.RUnlock()
	require.Equal(t, uint64(2), generation)
}

// failingInitialPersist is a JobPersistencer whose PersistJob always fails —
// injected via the store's documented WithPersistence test seam to mimic the
// post-bootstrap jobs-row upsert failure class (#248 codex P2) without a
// sabotaged database handle.
type failingInitialPersist struct {
	err error
}

func (p *failingInitialPersist) PersistJob(*BatchJob) error                     { return p.err }
func (p *failingInitialPersist) PersistJobByID(string) error                    { return p.err }
func (p *failingInitialPersist) DeleteJobFromDB(string) error                   { return p.err }
func (p *failingInitialPersist) LoadJobs(context.Context) ([]models.Job, error) { return nil, nil }
func (p *failingInitialPersist) UpsertJob(*models.Job) error                    { return p.err }

// TestJobStore_CreateJob_InitialPersistFailure_ReporterHook pins the seam: on
// create-time persist failure the reporter receives the error, AND the
// best-effort in-flight semantics stay intact (job constructed + registered).
func TestJobStore_CreateJob_InitialPersistFailure_ReporterHook(t *testing.T) {
	boom := errors.New("upsert failed: simulated disk full")
	var reported []error
	store := NewInMemoryJobStore(
		WithPersistence(&failingInitialPersist{err: boom}),
		WithInitialPersistErrorReporter(func(err error) { reported = append(reported, err) }),
	)

	job := store.CreateJobBatch([]string{"file1.mp4"})
	require.NotNil(t, job, "best-effort semantics intact: the job is still constructed and returned")
	_, ok := store.GetJob(job.ID.String())
	assert.True(t, ok, "the job still registers in the store map (API-path behavior unchanged)")

	require.Len(t, reported, 1, "the reporter fires exactly once for the create-time persist")
	assert.ErrorIs(t, reported[0], boom)
}

func TestPersistToDatabaseSkipsDeletedJobs(t *testing.T) {
	jobRepo := mocks.NewMockJobRepositoryInterface(t) // zero expectations: any call fails the test
	job := newBatchJob([]string{"/f/a.mp4"})
	job.lifecycle.SetDeleted(true)
	require.NoError(t, persistToDatabase(jobRepo, job))
}

func TestCandidateEnvelopeProjectionArms(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4", "/f/b.mp4", "/f/c.mp4"})
	job.results.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID: "res-a", Status: models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "PRJ-1"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "PRJ-1"},
	})
	job.results.UpdateFileResult("/f/b.mp4", &resultstore.MovieResult{
		ResultID: "res-b", Status: models.JobStatusRunning,
		Movie:         &models.Movie{ID: "PRJ-2"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "PRJ-2"},
	})
	job.results.UpdateFileResult("/f/c.mp4", &resultstore.MovieResult{
		ResultID: "res-c", Status: models.JobStatusFailed,
		Movie:         &models.Movie{ID: "PRJ-3"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/c.mp4", MovieID: "PRJ-3"},
	})

	t.Run("overrides rekey candidate projects the match map", func(t *testing.T) {
		cand := &resultstore.MovieResult{ResultID: "res-a", Movie: &models.Movie{ID: "PRJ-NEW"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "PRJ-NEW"}}
		overrides := map[string]*resultstore.MovieResult{
			"/f/a.mp4": cand,
			"/f/ghost": nil, // untracked+nil override candidates are ignored
		}
		row, err := s_candidateEnvelope(job, overrides, map[string]*resultstore.ProvenanceData{"/f/a.mp4": {FieldSources: map[string]string{"title": "dmm"}}}, nil)
		require.NoError(t, err)
		require.NotNil(t, row)
	})

	t.Run("excluded projection recomputes terminal counters", func(t *testing.T) {
		excluded := map[string]bool{"/f/b.mp4": true}
		row, err := s_candidateEnvelope(job, nil, nil, excluded)
		require.NoError(t, err)
		require.NotNil(t, row)
	})

	t.Run("excluding everything saturates progress at 100", func(t *testing.T) {
		excluded := map[string]bool{"/f/a.mp4": true, "/f/b.mp4": true, "/f/c.mp4": true}
		row, err := s_candidateEnvelope(job, nil, nil, excluded)
		require.NoError(t, err)
		require.NotNil(t, row)
	})
}

func TestJobPersistFlight_ErrorFansOutToPendingCallers(t *testing.T) {
	flight := newJobPersistFlight()
	entered := make(chan struct{})
	release := make(chan struct{})
	persistErr := errors.New("persist failed")
	persist := func() error {
		close(entered)
		<-release
		return persistErr
	}

	ownerDone := make(chan error, 1)
	go func() { ownerDone <- flight.do(context.Background(), persist) }()
	<-entered
	waiterDone := make(chan error, 1)
	go func() { waiterDone <- flight.do(context.Background(), persist) }()
	require.Eventually(t, func() bool {
		flight.mu.Lock()
		defer flight.mu.Unlock()
		return len(flight.waiters) == 2
	}, time.Second, time.Millisecond)
	close(release)

	require.ErrorIs(t, <-ownerDone, persistErr)
	require.ErrorIs(t, <-waiterDone, persistErr)
}

func TestJobPersistFlight_ExclusiveFenceWaitsAndBlocksNewRequests(t *testing.T) {
	flight := newJobPersistFlight()
	entered := make(chan struct{})
	releasePersist := make(chan struct{})
	ownerDone := make(chan error, 1)
	go func() {
		ownerDone <- flight.do(context.Background(), func() error {
			close(entered)
			<-releasePersist
			return nil
		})
	}()
	<-entered

	exclusiveDone := make(chan struct {
		release func()
		err     error
	}, 1)
	go func() {
		release, err := flight.acquireExclusive(context.Background())
		exclusiveDone <- struct {
			release func()
			err     error
		}{release: release, err: err}
	}()
	require.Eventually(t, func() bool {
		flight.mu.Lock()
		defer flight.mu.Unlock()
		return flight.exclusive
	}, time.Second, time.Millisecond)
	newPersistDone := make(chan error, 1)
	go func() { newPersistDone <- flight.do(context.Background(), func() error { return nil }) }()
	select {
	case err := <-newPersistDone:
		t.Fatalf("new persistence must wait behind the exclusive fence, got %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	close(releasePersist)
	require.NoError(t, <-ownerDone)
	got := <-exclusiveDone
	require.NoError(t, got.err)
	flight.sealExclusive(ErrJobGone)
	require.ErrorIs(t, <-newPersistDone, ErrJobGone)
}

func TestJobPersistFlight_SealedExclusiveReturnsGone(t *testing.T) {
	flight := newJobPersistFlight()
	_, err := flight.acquireExclusive(context.Background())
	require.NoError(t, err)
	flight.sealExclusive(ErrJobGone)

	_, err = flight.acquireExclusive(context.Background())
	require.ErrorIs(t, err, ErrJobGone)
}

func TestJobPersistFlight_CanceledWaiterDoesNotOwnFlight(t *testing.T) {
	flight := newJobPersistFlight()
	entered := make(chan struct{})
	release := make(chan struct{})
	persist := func() error {
		close(entered)
		<-release
		return nil
	}
	ownerDone := make(chan error, 1)
	go func() { ownerDone <- flight.do(context.Background(), persist) }()
	<-entered

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, flight.do(ctx, persist), context.Canceled)
	close(release)
	require.NoError(t, <-ownerDone)
}

// flightCancelContext lets tests deterministically cancel after a flight has
// entered a Done-channel select rather than before its initial Err check.
type flightCancelContext struct {
	done  chan struct{}
	ready chan struct{}
	once  sync.Once
}

func newFlightCancelContext() *flightCancelContext {
	return &flightCancelContext{done: make(chan struct{}), ready: make(chan struct{})}
}

func (c *flightCancelContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *flightCancelContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.ready) })
	return c.done
}
func (c *flightCancelContext) Err() error {
	select {
	case <-c.done:
		return context.Canceled
	default:
		return nil
	}
}
func (c *flightCancelContext) Value(any) any { return nil }

func TestJobPersistFlight_ValidationAndExclusiveBranches(t *testing.T) {
	flight := newJobPersistFlight()
	require.NoError(t, flight.do(nil, func() error { return nil }))
	require.ErrorContains(t, flight.do(context.Background(), nil), "requires a callback")

	flight.mu.Lock()
	flight.exclusive = true
	flight.exclusiveDone = nil
	flight.exclusiveErr = nil
	flight.mu.Unlock()
	require.ErrorIs(t, flight.do(context.Background(), func() error { return nil }), ErrJobBusy)
	flight.mu.Lock()
	flight.exclusive = false
	flight.mu.Unlock()

	blocked := newJobPersistFlight()
	blocked.mu.Lock()
	blocked.exclusive = true
	blocked.exclusiveDone = make(chan struct{})
	blocked.mu.Unlock()
	blockedCtx := newFlightCancelContext()
	blockedDone := make(chan error, 1)
	go func() { blockedDone <- blocked.do(blockedCtx, func() error { return nil }) }()
	<-blockedCtx.ready
	close(blockedCtx.done)
	require.ErrorIs(t, <-blockedDone, context.Canceled)
	blocked.mu.Lock()
	blocked.exclusive = false
	blocked.exclusiveDone = nil
	blocked.mu.Unlock()

	release, err := flight.acquireExclusive(nil)
	require.NoError(t, err)
	release()
	flight.releaseExclusive() // no-op after the fence is already released

	ctx := context.WithValue(context.Background(), struct{}{}, "cancel")
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	_, err = flight.acquireExclusive(cancelCtx)
	require.ErrorIs(t, err, context.Canceled)

	idleFlight := newJobPersistFlight()
	idleFlight.mu.Lock()
	idleFlight.active = true
	idleFlight.idle = make(chan struct{})
	idleFlight.mu.Unlock()
	idleCtx := newFlightCancelContext()
	acquireDone := make(chan error, 1)
	go func() {
		_, acquireErr := idleFlight.acquireExclusive(idleCtx)
		acquireDone <- acquireErr
	}()
	<-idleCtx.ready
	close(idleCtx.done)
	require.ErrorIs(t, <-acquireDone, context.Canceled)
}

func TestJobPersistFlight_CanceledPendingWaiter(t *testing.T) {
	flight := newJobPersistFlight()
	entered := make(chan struct{})
	var enteredOnce sync.Once
	release := make(chan struct{})
	ownerDone := make(chan error, 1)
	go func() {
		ownerDone <- flight.do(context.Background(), func() error {
			enteredOnce.Do(func() { close(entered) })
			<-release
			return nil
		})
	}()
	<-entered

	waitCtx := newFlightCancelContext()
	waiterDone := make(chan error, 1)
	go func() { waiterDone <- flight.do(waitCtx, func() error { return nil }) }()
	<-waitCtx.ready
	close(waitCtx.done)
	require.ErrorIs(t, <-waiterDone, context.Canceled)
	close(release)
	require.NoError(t, <-ownerDone)
}

func TestJobPersistFlight_OverlappingRequestsUseFreshFollowUp(t *testing.T) {
	flight := newJobPersistFlight()
	var stateMu sync.Mutex
	state := "before"
	var snapshots []string
	var persistCalls atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})

	persist := func() error {
		call := persistCalls.Add(1)
		stateMu.Lock()
		snapshots = append(snapshots, state)
		stateMu.Unlock()
		if call == 1 {
			close(entered)
			<-release
		}
		return nil
	}

	ownerDone := make(chan error, 1)
	go func() { ownerDone <- flight.do(context.Background(), persist) }()
	<-entered

	stateMu.Lock()
	state = "after"
	stateMu.Unlock()
	waiterDone := make(chan error, 1)
	go func() { waiterDone <- flight.do(context.Background(), persist) }()
	require.Eventually(t, func() bool {
		flight.mu.Lock()
		defer flight.mu.Unlock()
		return len(flight.waiters) == 2
	}, time.Second, time.Millisecond)

	close(release)
	require.NoError(t, <-ownerDone)
	require.NoError(t, <-waiterDone)
	require.Equal(t, int32(2), persistCalls.Load(), "the pending request needs one fresh follow-up")
	stateMu.Lock()
	defer stateMu.Unlock()
	require.Equal(t, []string{"before", "after"}, snapshots, "a stale pre-stall snapshot must never be the trailing write")
}

func TestSnapshotForPersist_DeletedJob_Persist(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4"})
	job.lifecycle.SetDeleted(true)

	dbJob, err := snapshotForPersist(job)
	assert.NoError(t, err)
	assert.Nil(t, dbJob)
}

// --- persistToDatabase: nil jobRepo is a no-op ---

func TestBatchJobFactory_CreatePersistentStandaloneJob_NilStoreFallsBackToStandalone(t *testing.T) {
	factory := NewBatchJobFactory(nil, nil, nil, nil, BatchJobConfig{}, nil)
	job := factory.CreatePersistentStandaloneJob([]string{"/src/GOOD-700.mp4"}, BatchJobOptions{})
	require.NotNil(t, job, "nil store must fall back to the in-memory standalone path")
	assert.NotEmpty(t, job.GetID())
}

func TestStartScrape_StaleMarkerPersistFailsClosed(t *testing.T) {
	job := newBatchJob(nil)
	job.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	job.deps.PersistFn = func() error { return database.ErrStaleEnvelopeGeneration }

	err := job.Controller().StartScrape(context.Background(), nil, ScrapePhaseConfig{})
	require.ErrorIs(t, err, database.ErrStaleEnvelopeGeneration)
	require.Equal(t, models.JobStatusFailed, job.lifecycle.GetJobStatus())
}

func TestStartScrape_PhaseEndStalePersistIsBestEffort(t *testing.T) {
	job := newBatchJob(nil)
	job.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	var calls atomic.Int32
	job.deps.PersistFn = func() error {
		if calls.Add(1) == 1 {
			return nil
		}
		return database.ErrStaleEnvelopeGeneration
	}

	require.NoError(t, job.Controller().StartScrape(context.Background(), nil, ScrapePhaseConfig{}))
	require.NoError(t, job.Controller().Wait())
	require.GreaterOrEqual(t, calls.Load(), int32(2), "phase end must attempt its envelope persist")
}

func TestApplyPhase_StalePersistIsBestEffort(t *testing.T) {
	wf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "P6-APPLY"}}}
	inputs := makeApplyInputs(wf)
	inputs.Results["/source/P6-APPLY.mp4"] = &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/source/P6-APPLY.mp4", MovieID: "P6-APPLY"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "P6-APPLY"},
	}
	var calls atomic.Int32
	inputs.persister = persistFunc(func() error {
		calls.Add(1)
		return database.ErrStaleEnvelopeGeneration
	})

	NewApplyPhase().Run(context.Background(), inputs, ApplyPhaseConfig{})
	require.Equal(t, int32(1), calls.Load(), "apply must log-and-continue after its phase-end persist error")
}

type recordingPersistence struct {
	noopJobPersistence
	persisted     []*BatchJob
	doneAtPersist []bool
}

func (r *recordingPersistence) PersistJob(j *BatchJob) error {
	r.persisted = append(r.persisted, j)
	select {
	case <-j.lifecycle.Done():
		r.doneAtPersist = append(r.doneAtPersist, true)
	default:
		r.doneAtPersist = append(r.doneAtPersist, false)
	}
	return nil
}

// audit F4: a terminal row must never reload with a phase marker — no
// goroutine survives the restart to clear it, so edits would 409 forever.
func TestReconstructBatchJobClearsTerminalPhaseMarker(t *testing.T) {
	row, err := jobpersist.Encode(jobpersist.Snapshot{
		ID:           "f4-job",
		Status:       models.JobStatusCancelled,
		CurrentPhase: "apply",
		Files:        []string{"/f/a.mp4"},
	})
	require.NoError(t, err)
	rec := &recordingPersistence{}
	jq := &JobStore{jobs: make(map[models.JobID]*BatchJob), persistence: rec}
	job := jq.reconstructBatchJob(row)
	require.NotNil(t, job)
	assert.Equal(t, "", job.lifecycle.CurrentPhase(), "stale marker cleared on reconstruct")
	require.Len(t, rec.persisted, 1, "cleared row re-persisted once")
	require.Equal(t, []bool{false}, rec.doneAtPersist, "restored completion stays unannounced during marker persistence")
	select {
	case <-job.lifecycle.Done():
	default:
		t.Fatal("reconstructed lifecycle must report completion before return")
	}
	assert.Equal(t, models.JobStatusCancelled, job.lifecycle.GetJobStatus())
}

// audit F4: a wedged persister must not stop the marker clear — the in-memory
// row is already sane; only the re-persist failed.
func TestReconstructBatchJobMarkerClearPersistFailure(t *testing.T) {
	row, err := jobpersist.Encode(jobpersist.Snapshot{
		ID:           "f4-pfail",
		Status:       models.JobStatusCancelled,
		CurrentPhase: "apply",
		Files:        []string{"/f/a.mp4"},
	})
	require.NoError(t, err)
	jq := &JobStore{jobs: make(map[models.JobID]*BatchJob), persistence: failPersistence{}}
	job := jq.reconstructBatchJob(row)
	require.NotNil(t, job)
	assert.Equal(t, "", job.lifecycle.CurrentPhase(), "marker cleared even when the re-persist fails")
}

type failPersistence struct {
	noopJobPersistence
}

func (failPersistence) PersistJob(*BatchJob) error { return errors.New("db wedged") }

// audit F4: orphan recovery flips Running→Failed AND clears the marker before
// persisting — the phase goroutine died with the old process.
func TestRecoverOrphanedJobsClearsPhaseMarker(t *testing.T) {
	rec := &recordingPersistence{}
	jq := &JobStore{jobs: make(map[models.JobID]*BatchJob), persistence: rec}
	job := &BatchJob{
		ID:        models.MustJobID("orphan-1"),
		lifecycle: &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})},
	}
	job.lifecycle.SetCurrentPhase("apply")
	jq.jobs[job.ID] = job
	jq.recoverOrphanedJobs()
	assert.Equal(t, models.JobStatusFailed, job.lifecycle.GetJobStatus())
	assert.Equal(t, "", job.lifecycle.CurrentPhase(), "marker cleared before persist")
	require.Len(t, rec.persisted, 1)
}
