package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func freshStore(t *testing.T) *JobStore {
	t.Helper()
	return NewJobStore(nil, nil, nil, "", nil, nil)
}

func seedJobLifecycle(t *testing.T, s *JobStore, status models.JobStatus, phase string) *BatchJob {
	t.Helper()
	job := newBatchJob([]string{"/f/a.mp4"})
	job.lifecycle.Status = status
	job.lifecycle.SetCurrentPhase(phase)
	s.mu.Lock()
	s.jobs[job.ID] = job
	s.mu.Unlock()
	return job
}

func newHistoryTestDB(t *testing.T) *database.DB {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return db
}

type failingHistoryRepo struct {
	database.HistoryRepositoryInterface
	err       error
	callCount int
}

func (r *failingHistoryRepo) Create(_ context.Context, _ *models.History) error {
	r.callCount++
	return r.err
}

type g2CountingHistoryRepo struct {
	database.HistoryRepositoryInterface
	mu    sync.Mutex
	count int
}

func (r *g2CountingHistoryRepo) Create(_ context.Context, _ *models.History) error {
	r.mu.Lock()
	r.count++
	r.mu.Unlock()
	return nil
}

func TestJobStore_CRUDStatusAndGetters(t *testing.T) {
	t.Run("create get list delete control and empty", func(t *testing.T) {
		jq := freshStore(t)
		assert.Empty(t, jq.ListJobs())
		_, ok := jq.GetJob("missing")
		assert.False(t, ok)
		_, ok = jq.GetJobForControl("missing")
		assert.False(t, ok)

		j1 := jq.CreateJobBatch([]string{"file1.mp4", "file2.mkv", "file3.avi"})
		assert.NotEmpty(t, j1.ID)
		assert.Equal(t, models.JobStatusPending, j1.lifecycle.Status)
		assert.Equal(t, 3, j1.prog().TotalFiles)
		assert.False(t, j1.StartedAt.IsZero())
		got, ok := jq.GetJob(j1.ID.String())
		require.True(t, ok)
		assert.Equal(t, j1.ID, got.ID)

		ctrl, ok := jq.GetJobForControl(j1.ID.String())
		require.True(t, ok)
		assert.Equal(t, j1.ID.String(), ctrl.GetID())
		ctrl.Cancel()

		j2 := jq.CreateJobBatch([]string{"file4.mp4"})
		j3 := jq.CreateJobBatch([]string{})
		assert.Equal(t, 0, j3.prog().TotalFiles)
		assert.Len(t, jq.ListJobs(), 3)
		require.NoError(t, jq.DeleteJob(j2.ID.String()))
		_, ok = jq.GetJob(j2.ID.String())
		assert.False(t, ok)
		assert.Len(t, jq.ListJobs(), 2)
	})

	t.Run("lifecycle status transitions", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			apply  func(*BatchJob)
			status models.JobStatus
			done   bool
			revAt  bool
		}{
			{"started", func(j *BatchJob) { j.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {}) }, models.JobStatusRunning, false, false},
			{"completed", func(j *BatchJob) {
				j.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
				j.lifecycle.MarkCompleted()
			}, models.JobStatusCompleted, true, false},
			{"failed", func(j *BatchJob) {
				j.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
				j.lifecycle.MarkFailed()
			}, models.JobStatusFailed, true, false},
			{"cancelled", func(j *BatchJob) {
				j.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
				j.lifecycle.MarkCancelled()
			}, models.JobStatusCancelled, true, false},
			{"reverted", func(j *BatchJob) {
				j.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
				j.lifecycle.MarkCompleted()
				j.lifecycle.MarkOrganized()
				j.lifecycle.MarkReverted()
			}, models.JobStatusReverted, true, true},
		} {
			job := freshStore(t).CreateJobBatch([]string{"file1.mp4"})
			before := time.Now()
			tc.apply(job)
			assert.Equal(t, tc.status, job.lifecycle.Status)
			if tc.done {
				select {
				case <-job.lifecycle.done:
				default:
					t.Fatalf("%s: done not closed", tc.name)
				}
			}
			if tc.revAt {
				require.NotNil(t, job.lifecycle.RevertedAt)
				assert.False(t, job.lifecycle.RevertedAt.Before(before))
			}
		}
	})

	t.Run("GetStatus deep copy, getters, setters, PersistError, concurrency", func(t *testing.T) {
		job := freshStore(t).CreateJobBatch([]string{"file1.mp4", "file2.mkv", "file3.avi"})
		assert.Equal(t, operationmode.OperationMode(""), job.GetOperationModeOverride())
		job.controller.SetOperationModeOverride(operationmode.OperationModeOrganize)
		job.controller.SetOperationModeOverride(operationmode.OperationMode(""))
		assert.Equal(t, operationmode.OperationModeOrganize, job.GetOperationModeOverride())
		job.cfg.destination = "/output/dir"
		assert.Equal(t, "/output/dir", job.GetDestination())

		files := job.results.GetFiles()
		files[0] = "modified"
		assert.Equal(t, "file1.mp4", job.results.GetFiles()[0])

		job.results.SetFileMatchInfo("file1.mp4", models.FileMatchInfo{MovieID: "ABC-123", IsMultiPart: true, PartNumber: 1})
		fmi, ok := job.results.GetFileMatchInfo("file1.mp4")
		assert.True(t, ok && fmi.MovieID == "ABC-123" && fmi.IsMultiPart)
		_, ok = job.results.GetFileMatchInfo("missing.mp4")
		assert.False(t, ok)

		job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "IPX-123"}, Status: models.JobStatusCompleted, StartedAt: time.Now()})
		job.results.UpdateFileResult("file2.mkv", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "file2.mkv"}, Status: models.JobStatusFailed, Error: "err", StartedAt: time.Now()})
		assert.Equal(t, 1, job.prog().Completed)
		assert.Equal(t, 1, job.prog().Failed)

		job.controller.SetPersistError("disk full")
		st := job.GetStatus()
		assert.Equal(t, "disk full", st.PersistError)
		assert.Nil(t, st.CompletedAt)
		st.Results["file1.mp4"].FileMatchInfo.MovieID = "MOD-999"
		st.Results["file3.avi"] = &resultstore.MovieResult{}
		assert.Equal(t, "IPX-123", job.snap().Results["file1.mp4"].FileMatchInfo.MovieID)
		assert.Len(t, job.snap().Results, 2)

		job.controller.SetPersistError("")
		assert.Equal(t, "disk full", st.PersistError)
		job.lifecycle.MarkCompleted()
		st2 := job.GetStatus()
		require.NotNil(t, st2.CompletedAt)
		assert.NotSame(t, job.lifecycle.CompletedAt, st2.CompletedAt)

		done := make(chan struct{})
		go func() {
			defer close(done)
			for i := range 200 {
				job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: fmt.Sprintf("IPX-%d", i)}, Status: models.JobStatusRunning})
				job.controller.SetPersistError(fmt.Sprintf("err %d", i))
			}
		}()
		for range 200 {
			for k, v := range job.GetStatus().Results {
				assert.NotEmpty(t, k)
				assert.NotNil(t, v)
			}
			_ = job.GetPersistError()
			_ = job.GetDestination()
			_ = job.GetOperationModeOverride()
		}
		<-done
	})
}

func TestJobStore_PersistErrorAndAtomicSnapshot(t *testing.T) {
	t.Run("PersistJob sets and clears PersistError", func(t *testing.T) {
		for _, tc := range []struct {
			err     error
			wantSub string
		}{
			{fmt.Errorf("disk full"), "upsert failed"},
			{fmt.Errorf("connection refused"), "upsert failed"},
			{nil, ""},
		} {
			repo := &hookJobRepo{upsertFn: func(context.Context, *models.Job) error { return tc.err }}
			jq := NewJobStore(repo, nil, nil, "", nil, nil)
			job := jq.CreateJobBatch([]string{"file1.mp4"})
			job.controller.SetPersistError("previous")
			_ = jq.persistence.PersistJob(job)
			if tc.wantSub != "" {
				assert.Contains(t, job.persistError, tc.wantSub)
			} else {
				assert.Empty(t, job.persistError)
			}
		}
	})

	t.Run("no Status=completed with Progress<100 in persisted snapshots", func(t *testing.T) {
		job := &BatchJob{
			ID:        "atomic-test-job",
			lifecycle: &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})},
			results:   resultstore.NewFromSnapshot(5, []string{"f1.mp4", "f2.mp4", "f3.mp4", "f4.mp4", "f5.mp4"}, map[string]*resultstore.MovieResult{}, nil, map[string]models.FileMatchInfo{}, map[string]bool{}, 3, 0, 60.0),
		}
		job.controller = newJobController(job)
		job.attachLifecycleCallback()
		for i := 1; i <= 5; i++ {
			st := models.JobStatusCompleted
			if i > 3 {
				st = models.JobStatusPending
			}
			key := fmt.Sprintf("f%d.mp4", i)
			job.results.ReplaceResultRaw(key, &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: key}, Status: st, StartedAt: time.Now()})
		}
		var mu sync.Mutex
		var snaps []models.Job
		repo := &hookJobRepo{upsertFn: func(_ context.Context, j *models.Job) error {
			mu.Lock()
			snaps = append(snaps, *j)
			mu.Unlock()
			return nil
		}}
		jq := NewJobStore(repo, nil, nil, "", nil, nil)
		jq.mu.Lock()
		jq.jobs[job.ID] = job
		jq.mu.Unlock()
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); runtime.Gosched(); job.lifecycle.MarkCompleted() }()
		go func() {
			defer wg.Done()
			for range 100 {
				_ = jq.persistence.PersistJob(job)
				runtime.Gosched()
			}
		}()
		wg.Wait()
		mu.Lock()
		defer mu.Unlock()
		for _, s := range snaps {
			if s.Status == models.JobStatusCompleted {
				assert.Equal(t, 100.0, s.Progress)
			}
		}
	})
}

func TestJobStore_AdmissionMatricesAndGoneLookups(t *testing.T) {
	s := freshStore(t)
	_, _, err := s.AcquireEditAccess("nope")
	require.ErrorIs(t, err, ErrJobNotFound)
	_, _, err = s.AcquireRescrapeAccess("nope")
	require.ErrorIs(t, err, ErrJobNotFound)
	_, err = s.AcquireSharedLease("nope")
	require.ErrorIs(t, err, ErrJobNotFound)
	_, ok := s.GetBatchJob("nope")
	assert.False(t, ok)

	s.tombstones.Mark("gone-job")
	_, _, err = s.AcquireEditAccess("gone-job")
	require.ErrorIs(t, err, ErrJobGone)
	_, err = s.AcquireSharedLease("gone-job")
	require.ErrorIs(t, err, ErrJobGone)
	_, ok = s.GetBatchJob("gone-job")
	assert.False(t, ok)
	assert.True(t, s.IsTombstoned("gone-job"))
	assert.True(t, s.JobGone("gone-job"))
	assert.False(t, s.JobGone("fresh"))

	jScrape := seedJobLifecycle(t, s, models.JobStatusRunning, string(JobPhaseScrape))
	_, _, err = s.AcquireEditAccess(jScrape.ID.String())
	require.ErrorIs(t, err, ErrEditNotAdmitted)
	var busy *EditPhaseBusyError
	_, _, err = s.AcquireRescrapeAccess(jScrape.ID.String())
	require.ErrorAs(t, err, &busy)

	jApply := seedJobLifecycle(t, s, models.JobStatusRunning, string(JobPhaseApply))
	_, rel, err := s.AcquireEditAccess(jApply.ID.String())
	require.NoError(t, err)
	rel()
	_, _, err = s.AcquireExclusionAccess(jApply.ID.String())
	require.ErrorIs(t, err, ErrEditNotAdmitted)

	jPend := seedJobLifecycle(t, s, models.JobStatusPending, "")
	ctrl, rel, err := s.AcquireRescrapeAccess(jPend.ID.String())
	require.NoError(t, err)
	require.NotNil(t, ctrl)
	rel()

	jComp := seedJobLifecycle(t, s, models.JobStatusCompleted, "")
	g1, rel, err := s.AcquireEditAccess(jComp.ID.String())
	require.NoError(t, err)
	require.NotNil(t, g1)
	rel()
	g2, rel, err := s.AcquireExclusionAccess(jComp.ID.String())
	require.NoError(t, err)
	require.NotNil(t, g2)
	rel()

	jComp.lifecycle.SetDeleted(true)
	_, _, err = s.AcquireEditAccess(jComp.ID.String())
	require.ErrorIs(t, err, ErrJobGone)

	s2 := NewJobStore(&hookJobRepo{}, nil, nil, "", nil, nil, WithSkipStartupRecovery())
	jP := seedJobLifecycle(t, s2, models.JobStatusCompleted, "")
	s2.tombstones.Mark(jP.ID.String())
	require.ErrorIs(t, s2.PersistJob(jP), ErrJobGone)
	s2.tombstones.Unmark(jP.ID.String())
	jP.lifecycle.SetDeleted(true)
	require.ErrorIs(t, s2.PersistJob(jP), ErrJobGone)
}

func TestJobStore_DepsCleanupAndHistory(t *testing.T) {
	t.Run("EventEmitter and HistoryRepo wiring", func(t *testing.T) {
		em := &recordingEmitter{}
		store := NewInMemoryJobStore(WithEventEmitter(em))
		assert.Same(t, em, store.CreateJobBatch([]string{"/in/a.mp4"}).deps.Emitter)
		recon := store.reconstructBatchJob(&models.Job{ID: "reconstructed", Status: models.JobStatusCompleted})
		assert.Same(t, em, recon.deps.Emitter)
		assert.Same(t, em, recon.controller.buildApplyInputs(nil, BatchJobConfig{}, ApplyPhaseConfig{}, nil).Emitter)
		assert.Same(t, em, NewBatchJobFactory(NewInMemoryJobStore(), nil, nil, nil, BatchJobConfig{}, em).CreateJob([]string{"/in/a.mp4"}, BatchJobOptions{}).(*BatchJob).deps.Emitter)

		repos := newHistoryTestDB(t).Repositories()
		jq := NewJobStore(nil, nil, nil, "", nil, nil, WithHistoryRepo(repos.HistoryRepo))
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		job.deps.HistoryRepo = nil
		jq.SetReconstructionDeps(nil, nil, BatchJobConfig{})
		assert.Equal(t, repos.HistoryRepo, job.deps.HistoryRepo)

		hRepo := &g2CountingHistoryRepo{}
		var org, fail int64
		trackApplyResults(applyPhaseInputs{HistoryRepo: hRepo}, []applyFileOutcome{
			{FilePath: "a.mp4", MovieID: "A-001", Failed: true, ErrorMsg: "err"},
			{FilePath: "b.mp4", MovieID: "B-001", Panic: true, Failed: true, PanicMsg: "boom"},
			{FilePath: "c.mp4", MovieID: "C-001", Success: true},
		}, &org, &fail)
		assert.Equal(t, int64(1), org)
		assert.Equal(t, int64(2), fail)
		assert.Equal(t, 1, hRepo.count)
	})

	t.Run("StartStaleTempCleanup, transient DB error, latestInactiveTime", func(t *testing.T) {
		ts := time.Now().UTC()
		assert.Equal(t, ts, *latestInactiveTime(&models.Job{RevertedAt: &ts}))

		memFS, tmpDir := afero.NewMemMapFs(), t.TempDir()
		orphanDir := filepath.Join(tmpDir, "posters", "orphan-job-id")
		require.NoError(t, memFS.MkdirAll(orphanDir, 0o755))
		var listCalls, findCalls atomic.Int32
		mockRepo := &hookJobRepo{
			listFn: func(context.Context) ([]models.Job, error) {
				listCalls.Add(1)
				return []models.Job{}, nil
			},
			findByIDFn: func(_ context.Context, id string) (*models.Job, error) {
				findCalls.Add(1)
				assert.Equal(t, "orphan-job-id", id)
				return nil, nil
			},
		}
		jq := NewJobStore(mockRepo, nil, nil, tmpDir, nil, memFS)
		stop := jq.StartStaleTempCleanup()
		require.Eventually(t, func() bool { ex, _ := afero.Exists(memFS, orphanDir); return !ex }, 2*time.Second, 10*time.Millisecond)
		close(stop)
		assert.Equal(t, int32(1), listCalls.Load())
		assert.Equal(t, int32(1), findCalls.Load())

		activeDir := filepath.Join(tmpDir, "posters", "active-job")
		require.NoError(t, memFS.MkdirAll(activeDir, 0o755))
		errRepo := &hookJobRepo{findByIDFn: func(context.Context, string) (*models.Job, error) { return nil, fmt.Errorf("connection refused") }}
		jq2 := NewJobStore(errRepo, nil, nil, tmpDir, nil, memFS)
		removed, err := jq2.CleanupStaleTempDirs(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 0, removed)
		mustStatOK(t, memFS, activeDir)
	})
}

func TestJobStore_ReconstructBatchJobAndDeps(t *testing.T) {
	t.Parallel()
	jq := &JobStore{jobs: make(map[models.JobID]*BatchJob)}
	now := time.Now()
	revAt, orgAt := time.Date(2026, 4, 12, 10, 30, 0, 0, time.UTC), time.Date(2026, 4, 12, 9, 0, 0, 0, time.UTC)

	filesJSON, _ := json.Marshal([]string{"/path/file1.mp4", "/path/file2.mp4"})
	exclJSON, _ := json.Marshal(map[string]bool{"/path/file1.mp4": true})
	fmiJSON, _ := json.Marshal(map[string]models.FileMatchInfo{"/path/file1.mp4": {MovieID: "ABC-123", IsMultiPart: true, PartNumber: 1}})
	resJSON, _ := json.Marshal(map[string]*resultstore.MovieResult{
		"/path/file1.mp4": {FileMatchInfo: models.FileMatchInfo{Path: "/path/file1.mp4", MovieID: "ABC-123"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "ABC-123", Title: "New Format", Poster: models.PosterState{CroppedPosterURL: "temp://ABC-123"}}},
	})

	basic := jq.reconstructBatchJob(&models.Job{
		ID: "test-job-123", Status: models.JobStatusCompleted, TotalFiles: 10, Completed: 8, Failed: 2, Progress: 80,
		Destination: "/dest/path", TempDir: "/tmp/test", StartedAt: now,
		Files: string(filesJSON), Results: string(resJSON), Excluded: string(exclJSON), FileMatchInfo: string(fmiJSON),
	})
	require.NotNil(t, basic)
	assert.Equal(t, models.JobID("test-job-123"), basic.ID)
	assert.Equal(t, 2, len(basic.snap().Files))
	assert.True(t, basic.snap().Excluded["/path/file1.mp4"])
	assert.Equal(t, "ABC-123", basic.snap().FileMatchInfo["/path/file1.mp4"].MovieID)
	assert.Equal(t, "New Format", basic.snap().Results["/path/file1.mp4"].Movie.Title)
	assert.Equal(t, "", basic.snap().Results["/path/file1.mp4"].Movie.Poster.CroppedPosterURL)

	tmpDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(tmpDir, "posters", "test-job"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "posters", "test-job", "ABC-123.jpg"), []byte("img"), 0o644))
	withPoster := jq.reconstructBatchJob(&models.Job{ID: "test-job", Status: models.JobStatusCompleted, TempDir: tmpDir, Results: string(resJSON)})
	assert.Equal(t, "temp://ABC-123", withPoster.snap().Results["/path/file1.mp4"].Movie.Poster.CroppedPosterURL)

	for _, st := range []models.JobStatus{
		models.JobStatusPending, models.JobStatusRunning, models.JobStatusCompleted,
		models.JobStatusFailed, models.JobStatusCancelled, models.JobStatusOrganized, models.JobStatusReverted,
	} {
		r := jq.reconstructBatchJob(&models.Job{ID: "st-job", Status: st, OrganizedAt: &orgAt, RevertedAt: &revAt})
		select {
		case <-r.lifecycle.done:
		default:
			t.Fatalf("done channel not closed for %s", st)
		}
		if st == models.JobStatusReverted {
			assert.Equal(t, revAt, *r.lifecycle.RevertedAt)
			assert.Equal(t, orgAt, *r.lifecycle.OrganizedAt)
		}
	}

	assert.NotNil(t, jq.reconstructBatchJob(&models.Job{ID: "", Status: models.JobStatusCompleted, Files: "bad", Results: "bad"}))
	assert.NotNil(t, jq.reconstructBatchJob(&models.Job{ID: "ABC-001", Status: models.JobStatusCompleted, OperationModeOverride: "invalid-mode"}))

	for _, tc := range []struct {
		name  string
		data  any
		prov  bool
		title string
	}{
		{"non-movie data", "not a movie", false, ""},
		{"legacy movie + provenance", map[string]any{"id": "ABC-123", "title": "Test Movie"}, true, "Test Movie"},
	} {
		entry := map[string]any{"file_path": "/path/file1.mp4", "movie_id": "ABC-123", "status": "completed", "data_type": "movie", "data": tc.data, "started_at": "2026-01-01T00:00:00Z"}
		if tc.prov {
			entry["field_sources"] = map[string]string{"title": "r18dev"}
			entry["actress_sources"] = map[string]string{"actress_0": "dmm"}
		}
		raw, _ := json.Marshal(map[string]any{"/path/file1.mp4": entry})
		parsed, err := jobpersist.ParseResultsJSON(raw)
		require.NoError(t, err)
		if tc.title == "" {
			assert.Nil(t, parsed.Results["/path/file1.mp4"].Movie)
		} else {
			assert.Equal(t, tc.title, parsed.Results["/path/file1.mp4"].Movie.Title)
			assert.Equal(t, "r18dev", parsed.Provenance["/path/file1.mp4"].FieldSources["title"])
			assert.Equal(t, "dmm", parsed.Provenance["/path/file1.mp4"].ActressSources["actress_0"])
		}
	}

	mockMovieRepo := &stubMovieRepo{}
	jqFull := NewJobStore(&mockJobRepoForPersist{}, nil, mockMovieRepo, t.TempDir(), nil, nil)
	r1 := jqFull.reconstructBatchJob(&models.Job{ID: "recon-1", Status: models.JobStatusCompleted})
	assert.NotNil(t, r1.deps.MovieRepo)
	jqFull.mu.Lock()
	jqFull.jobs[r1.ID] = r1
	jqFull.mu.Unlock()
	m, pg := &stubMatcher{result: "TEST-001"}, funcPosterGen{}
	jqFull.SetReconstructionDeps(m, pg, BatchJobConfig{MaxWorkers: 4, WorkerTimeout: 45 * time.Second, NFOEnabled: true})
	assert.Equal(t, m, r1.deps.Matcher)
	assert.True(t, r1.deps.BatchCfg.NFOEnabled)
	r2 := jqFull.reconstructBatchJob(&models.Job{ID: "recon-2", Status: models.JobStatusCompleted})
	assert.Equal(t, 4, r2.deps.BatchCfg.MaxWorkers)
	assert.Equal(t, m, r2.deps.Matcher)
}

type g2DeleteDrainPersistence struct {
	noopJobPersistence
	resume            <-chan struct{}
	persists, deletes int
}

func (p *g2DeleteDrainPersistence) PersistJob(*BatchJob) error   { p.persists++; <-p.resume; return nil }
func (p *g2DeleteDrainPersistence) DeleteJobFromDB(string) error { p.deletes++; return nil }

func TestDeleteJobRechecksDeletedLifecycleAfterPersistenceDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		resume := make(chan struct{})
		p := &g2DeleteDrainPersistence{resume: resume}
		store := NewInMemoryJobStore(WithPersistence(p))
		job := seedJobLifecycle(t, store, models.JobStatusCompleted, "")
		flight := store.persistFlightForJob(job)
		defer func() {
			if resume != nil {
				close(resume)
			}
		}()
		persisted := make(chan error, 1)
		go func() { persisted <- store.PersistJob(job) }()
		synctest.Wait()
		require.Equal(t, 1, p.persists)

		deleted := make(chan error, 1)
		go func() { deleted <- store.DeleteJob(job.ID.String()) }()
		synctest.Wait()
		flight.mu.Lock()
		require.True(t, flight.exclusive)
		flight.mu.Unlock()
		select {
		case err := <-deleted:
			t.Fatalf("deletion crossed active persist: %v", err)
		default:
		}

		job.lifecycle.SetDeleted(true)
		close(resume)
		resume = nil
		require.NoError(t, <-persisted)
		require.ErrorIs(t, <-deleted, ErrJobGone)
		require.Zero(t, p.deletes)
		require.False(t, store.IsTombstoned(job.ID.String()))
		require.Same(t, job, store.jobs[job.ID])
		require.ErrorIs(t, store.PersistJob(job), ErrJobGone)
		require.Equal(t, 1, p.persists)
		unfence, err := flight.acquireExclusive(t.Context())
		require.NoError(t, err)
		unfence()
		rel, ok := job.admission.TryAdmitExclusive()
		require.True(t, ok)
		rel()
	})
}
