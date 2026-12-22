package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/aggregator"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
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

		var hMu sync.Mutex
		hCount := 0
		hRepo := &stubHistoryRepo{createFn: func(context.Context, *models.History) error {
			hMu.Lock()
			hCount++
			hMu.Unlock()
			return nil
		}}
		var org, fail int64
		trackApplyResults(applyPhaseInputs{HistoryRepo: hRepo}, []applyFileOutcome{
			{FilePath: "a.mp4", MovieID: "A-001", Failed: true, ErrorMsg: "err"},
			{FilePath: "b.mp4", MovieID: "B-001", Panic: true, Failed: true, PanicMsg: "boom"},
			{FilePath: "c.mp4", MovieID: "C-001", Success: true},
		}, &org, &fail)
		assert.Equal(t, int64(1), org)
		assert.Equal(t, int64(2), fail)
		assert.Equal(t, 1, hCount)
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
	jqFull := NewJobStore(&hookJobRepo{}, nil, mockMovieRepo, t.TempDir(), nil, nil)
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

func TestReconstructBatchJob_PersistFnAndByID(t *testing.T) {
	t.Parallel()
	for _, useByID := range []bool{false, true} {
		var upsertCalled atomic.Int32
		var mu sync.Mutex
		var lastJobID string
		mockRepo := &hookJobRepo{upsertFn: func(_ context.Context, job *models.Job) error {
			upsertCalled.Add(1)
			mu.Lock()
			lastJobID = job.ID
			mu.Unlock()
			return nil
		}}
		jq := NewJobStore(mockRepo, nil, nil, t.TempDir(), nil, nil)
		job := jq.CreateJobBatch([]string{"/path/file1.mp4"}, &JobConfig{
			ID:           "test-persist-job",
			BatchJobDeps: BatchJobDeps{WF: &noopWorkflow{}, BatchCfg: BatchJobConfig{MaxWorkers: 2, WorkerTimeout: 30 * time.Second}},
		})
		require.NotNil(t, job.deps.PersistFn)
		upsertCalled.Store(0)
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
			mu.Lock()
			gotID := lastJobID
			mu.Unlock()
			assert.Equal(t, job.ID.String(), gotID)
		}
		assert.Equal(t, int32(1), upsertCalled.Load())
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
		require.NoError(t, persistToDatabase(&hookJobRepo{}, jDel))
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
	j1.Controller().SetWorkflow(noopWorkflow{})
	j1.deps.PersistFn = func() error { return database.ErrStaleEnvelopeGeneration }
	require.ErrorIs(t, j1.Controller().StartScrape(context.Background(), nil, ScrapePhaseConfig{}), database.ErrStaleEnvelopeGeneration)
	require.Equal(t, models.JobStatusFailed, j1.lifecycle.GetJobStatus())

	j2 := newBatchJob(nil)
	j2.Controller().SetWorkflow(noopWorkflow{})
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

func (job *BatchJob) SetResultDirect(filePath string, result *resultstore.MovieResult) {
	job.results.ReplaceResultRaw(filePath, result)
}

func TestBatchJobLifecycleAndConfig(t *testing.T) {
	for _, tc := range []struct {
		st      models.JobStatus
		deleted bool
		want    bool
	}{
		{models.JobStatusPending, false, true}, {models.JobStatusCompleted, false, true},
		{models.JobStatusPending, true, false}, {models.JobStatusRunning, false, false},
		{models.JobStatusOrganized, false, false}, {models.JobStatusFailed, false, false},
		{models.JobStatusCancelled, false, false}, {models.JobStatusReverted, false, false},
	} {
		job := NewJobStore(nil, nil, nil, "", nil, nil).CreateJobBatch([]string{"f1.mp4"})
		job.lifecycle.Status, job.lifecycle.deleted = tc.st, tc.deleted
		assert.Equal(t, tc.want, job.lifecycle.IsJobActive())
	}

	wf := &stubWorkflow{scrapeResult: makeScrapeResult("TEST-001")}
	jM := newBatchJob([]string{"f1.mp4"}, &JobConfig{BatchJobDeps: BatchJobDeps{WF: wf, BatchCfg: BatchJobConfig{MaxWorkers: 1}}})
	m, err := matcher.NewMatcher(&matcher.Config{})
	require.NoError(t, err)
	jM.deps.Matcher = m
	assert.NotNil(t, jM.controller.buildScrapeInputs(wf, jM.deps.BatchCfg, nil).Matcher)
	assert.Error(t, jM.controller.SetOperationModeOverride("invalid"))
	for _, md := range []operationmode.OperationMode{operationmode.OperationModeOrganize, operationmode.OperationModeInPlace, ""} {
		assert.NoError(t, jM.controller.SetOperationModeOverride(md))
	}
	assert.Equal(t, operationmode.OperationModeOrganize, jM.GetOperationModeOverride())

	jNoWF := NewJobStore(nil, nil, nil, "", nil, nil).CreateJobBatch([]string{"f1.mp4"})
	jNoWF.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
	jNoWF.lifecycle.MarkCompleted()
	require.ErrorContains(t, jNoWF.Controller().StartApply(context.Background(), ApplyPhaseConfig{}), "workflow not configured")

	bPtr := func(v bool) *bool { return &v }
	for _, tc := range []struct {
		initUpd  bool
		cfg      ApplyPhaseConfig
		wantUpd  bool
		wantDest string
		wantTmp  string
	}{
		{true, ApplyPhaseConfig{Destination: "/out"}, true, "/out", ""},
		{false, ApplyPhaseConfig{Destination: "/out"}, false, "/out", ""},
		{false, ApplyPhaseConfig{Destination: "/out", Update: bPtr(true)}, true, "/out", ""},
		{true, ApplyPhaseConfig{Destination: "/out", Update: bPtr(false)}, false, "/out", ""},
		{false, ApplyPhaseConfig{OperationModeOverride: operationmode.OperationModeMetadataArtwork, TempDir: "/tmp/t"}, false, "", "/tmp/t"},
		{false, ApplyPhaseConfig{Destination: "/some/dest"}, false, "/some/dest", ""},
	} {
		wfA := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "T-1"}}}
		job := newBatchJob([]string{"f1.mp4"}, &JobConfig{BatchJobDeps: BatchJobDeps{WF: wfA, BatchCfg: BatchJobConfig{MaxWorkers: 1, WorkerTimeout: 5 * time.Second}}})
		job.cfg.update = tc.initUpd
		job.SetResultDirect("f1.mp4", g1MR("f1.mp4", "T-1"))
		job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
		job.lifecycle.MarkCompleted()
		require.NoError(t, job.Controller().StartApply(context.Background(), tc.cfg))
		assert.Equal(t, tc.wantUpd, job.cfg.update)
		if tc.wantDest != "" {
			assert.Equal(t, tc.wantDest, job.GetDestination())
		}
		if tc.wantTmp != "" {
			assert.Equal(t, tc.wantTmp, job.GetTempDir())
		}
		_ = job.Controller().Wait()
	}

	jFail, jCan, jOk := newBatchJob(nil), newBatchJob(nil), newBatchJob(nil)
	jFail.lifecycle.MarkFailed()
	jCan.lifecycle.MarkCancelled()
	jOk.lifecycle.MarkCompleted()
	require.ErrorContains(t, jFail.Controller().Wait(), "failed")
	require.ErrorContains(t, jCan.Controller().Wait(), "cancelled")
	require.NoError(t, jOk.Controller().Wait())

	jEx, jDone, stBare := newBatchJob([]string{"/a.mp4"}), newBatchJob([]string{"f1.mp4"}), resultstore.New(1, []string{"/o.mp4"})
	excludeFile(jEx, "/a.mp4")
	jDone.results.UpdateFileResult("f1.mp4", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "f1.mp4"}, Status: models.JobStatusCompleted})
	jDone.lifecycle.MarkCompleted()
	excludeFile(jDone, "f1.mp4")
	NewPosterEditor(stBare, nil).ExcludeFile("/o.mp4")
	assert.True(t, jEx.lifecycle.GetJobStatus() == models.JobStatusCancelled && jDone.lifecycle.GetJobStatus() == models.JobStatusCompleted && stBare.IsAllExcluded())

	require.ErrorContains(t, newStandaloneJobFromBatchJob(newBatchJob([]string{"/a.mp4"})).Run(context.Background()), "cannot run")
	_ = newStandaloneJobFromBatchJob(newBatchJob([]string{"f1.mp4"}, &JobConfig{BatchJobDeps: BatchJobDeps{WF: &stubWorkflow{}, BatchCfg: BatchJobConfig{MaxWorkers: 1, WorkerTimeout: 5 * time.Second, NFOEnabled: true}}})).Run(context.Background())
	sj := newStandaloneJobFromBatchJob(newBatchJob([]string{"f1.mp4"}, &JobConfig{BatchJobDeps: BatchJobDeps{WF: wf, BatchCfg: BatchJobConfig{MaxWorkers: 1, WorkerTimeout: 5 * time.Second, NFOEnabled: true}}}))
	sj.SetRunOptions(ScrapePhaseConfig{SelectedScrapers: []string{"r18dev"}}, ApplyPhaseConfig{Destination: "/out"})
	require.NoError(t, sj.Run(context.Background()))
	assert.Same(t, jM.TemplateEngine(), jM.TemplateEngine())

	tmpDir := t.TempDir()
	store := NewJobStore(nil, nil, nil, tmpDir, nil, nil)
	iface := store.CreateJob([]string{"f1.mp4", "f2.mp4"})
	assert.True(t, iface.GetID() != "" && iface.GetStatus().TotalFiles == 2 && len(iface.GetResults()) == 0 && len(iface.FindFilePathsForMovieID("x")) == 0)
	_, _, found := iface.GetFileResultByResultID("x")
	assert.False(t, found)
	iface.Cancel()
	assert.Equal(t, models.JobStatusCancelled, iface.GetJobStatus())

	raw := store.CreateJobBatch([]string{"/t/T-1.mp4"})
	var bji BatchJobInterface = raw
	assert.Equal(t, tmpDir, bji.GetTempDir())
	raw.Results().SetFileMatchInfo("/t/T-1.mp4", models.FileMatchInfo{Path: "/t/T-1.mp4", MovieID: "T-1"})
	raw.Results().UpdateFileResult("/t/T-1.mp4", &resultstore.MovieResult{ResultID: "r1", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "T-1", ContentID: "t1"}, FileMatchInfo: models.FileMatchInfo{Path: "/t/T-1.mp4", MovieID: "T-1"}})
	raw.Results().SetProvenance("/t/T-1.mp4", &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "r18dev"}})
	fm, err := bji.FindMovieResultForMovieID("T-1")
	require.NoError(t, err)
	assert.True(t, fm.Movie.ID == "T-1" && len(bji.GetMovieResultsForMovieID("T-1")) == 1 && len(bji.GetFileMatchInfosForMovieID("T-1")) == 1 && bji.GetProvenance("/t/T-1.mp4").FieldSources["title"] == "r18dev" && bji.Done() != nil)
	bji.MarkReverted()
	assert.Equal(t, models.JobStatusReverted, bji.GetJobStatus())

	jRecon := store.CreateJobBatch(nil)
	jRecon.results.LoadResultsRaw(map[string]*resultstore.MovieResult{"/p/f1.mp4": {FileMatchInfo: models.FileMatchInfo{Path: "/p/f1.mp4", MovieID: "ABC-001"}, Revision: 1, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "ABC-001"}}}, nil)
	jRecon.results.RebuildIndexes()
	res, err := jRecon.Controller().Rescrape(context.Background(), RescrapeCmd{MovieID: "ABC-001"})
	require.NoError(t, err)
	assert.True(t, res.Status == models.RescrapeStatusFailed && strings.Contains(res.Error, "workflow not configured"))
	mr, prov := scrapeResultToMovieResult(models.FileMatchInfo{Path: "t.mp4", MovieID: "T"}, nil, nil, false)
	assert.Nil(t, mr)
	assert.Nil(t, prov)
}

func TestBatchJobPosterWitnessesAndConcurrency(t *testing.T) {
	ctx := context.Background()
	jq := NewJobStore(nil, nil, nil, t.TempDir(), nil, nil)
	job := jq.CreateJobBatch([]string{"/t/1.mp4", "/t/2.mp4"})
	job.SetResultDirect("/t/1.mp4", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/t/1.mp4", MovieID: "A-1"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "A-1", Poster: models.PosterState{PosterURL: "orig.jpg", CroppedPosterURL: "oc.jpg", ShouldCropPoster: true}}})
	job.SetResultDirect("/t/2.mp4", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/t/2.mp4", MovieID: "A-1"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "A-1", Poster: models.PosterState{PosterURL: "orig.jpg", ShouldCropPoster: true}}})
	require.NoError(t, job.posterEditor.UpdatePosterFromURL(ctx, "A-1", "p1.jpg", "c1.jpg"))
	require.NoError(t, job.posterEditor.UpdatePosterFromURL(ctx, "A-1", "p2.jpg", "c2.jpg"))
	r1 := job.snap().Results["/t/1.mp4"]
	assert.True(t, r1.Movie.Poster.OriginalPosterURL == "orig.jpg" && r1.Movie.Poster.PosterURL == "p2.jpg" && !r1.Movie.Poster.ShouldCropPoster && *r1.Movie.Poster.OriginalShouldCropPoster && job.snap().Results["/t/2.mp4"].Movie.Poster.PosterURL == "p2.jpg")

	jNil := jq.CreateJobBatch([]string{"/t/n.mp4"})
	jNil.SetResultDirect("/t/n.mp4", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/t/n.mp4", MovieID: "N-1"}, Status: models.JobStatusCompleted})
	require.ErrorIs(t, jNil.posterEditor.UpdatePosterFromURL(ctx, "N-1", "p.jpg", "c.jpg"), ErrMovieFamilyEmpty)
	require.ErrorIs(t, jNil.posterEditor.UpdatePosterCrop("N-1", "c.jpg", nil, false), ErrMovieFamilyEmpty)

	st := resultstore.New(1, []string{"/t/p.mp4"})
	st.UpdateFileResult("/t/p.mp4", &resultstore.MovieResult{ResultID: "rp", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "PCA-1", ContentID: "pca1"}, FileMatchInfo: models.FileMatchInfo{Path: "/t/p.mp4", MovieID: "PCA-1"}})
	cached := []models.Actress{{ID: 7, FirstName: "Cached", LastName: "Actor"}}
	repo := &stubMovieRepo{
		findByContentIDFn: func(_ context.Context, id string) (*models.Movie, error) {
			assert.Equal(t, "pca1", id)
			return &models.Movie{ID: "PCA-1", ContentID: "pca1", Actresses: cached}, nil
		},
		upsertFn: func(_ context.Context, m *models.Movie) (*models.Movie, error) {
			assert.Equal(t, &models.Movie{ID: "PCA-1", ContentID: "pca1", Title: "After", Actresses: cached}, m)
			return nil, nil
		},
	}
	require.NoError(t, NewPosterEditor(st, repo).UpdateMovieFamily(ctx, "PCA-1", "rp", &models.Movie{ID: "PCA-1", Title: "After"}, FamilySaveOptions{PreserveCachedActresses: true}))
	gotP, _ := st.GetMovieResult("/t/p.mp4")
	assert.Equal(t, cached, gotP.Movie.Actresses)

	base := mkMemFS(t, map[string]string{"/tmp/posters/JT/.promote-AAA-1.json": `{"poster_id":"AAA-1"}`, "/tmp/posters/JT/.promote-ZZZ-9.json": `{"poster_id":"ZZZ-9"}`})
	fsT := &hookFS{Fs: base, open: func(b afero.Fs, n string) (afero.File, error) {
		if filepath.Base(n) == ".promote-AAA-1.json" {
			return nil, &os.PathError{Op: "open", Path: n, Err: os.ErrNotExist}
		}
		return b.Open(n)
	}}
	h1, err := poster.HasPendingPromoteWitness(fsT, "/tmp/posters/JT", "ZZZ-9")
	require.NoError(t, err)
	h2, err := poster.HasPendingPromoteWitness(fsT, "/tmp/posters/JT", "OTHER")
	require.NoError(t, err)
	assert.True(t, h1 && !h2)

	stMk := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(stMk, "/f/a.mp4", "r1", "OLD-MK", "")
	peMk := newEditorForStore(stMk)
	peMk.attachEnv(&posterEditEnv{fs: &hookFS{Fs: afero.NewMemMapFs(), mkdirAll: func(b afero.Fs, p string, perm os.FileMode) error {
		if strings.Contains(p, "posters") {
			return errors.New("mkdir denied")
		}
		return b.MkdirAll(p, perm)
	}}, tempDir: "/tmp", jobID: "JMK"})
	require.ErrorContains(t, (&LockedMovieOps{pe: peMk, movieID: "OLD-MK"}).UpdateMovieFamily(ctx, &models.Movie{ID: "NEW-MK"}), "mkdir denied")

	dir := filepath.Join("/tmp", "posters", "JEVF")
	b2 := mkMemFS(t, map[string]string{filepath.Join(dir, "OLD-EV-1-full.jpg"): "full", filepath.Join(dir, "OLD-EV-1.jpg"): "crop"})
	stEv := resultstore.New(1, []string{"/f/a.mp4"})
	stEv.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{ResultID: "re", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "OLD-EV-1", Poster: models.PosterState{PosterURL: "old", CroppedPosterURL: "/api/v1/temp/posters/JEVF/OLD-EV-1.jpg"}}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "OLD-EV-1"}})
	peEv := newEditorForStore(stEv)
	peEv.attachEnv(&posterEditEnv{fs: newWriteOpenFailSuffixFS(b2, ".evict-NEW-EV-1.json.tmp", "blocked"), tempDir: "/tmp", jobID: "JEVF"})
	require.ErrorContains(t, (&LockedMovieOps{pe: peEv, movieID: "OLD-EV-1"}).UpdateMovieFamily(ctx, &models.Movie{ID: "NEW-EV-1", Poster: models.PosterState{PosterURL: "new"}}), "stale poster eviction witness")
	mustStatOK(t, b2, filepath.Join(dir, "OLD-EV-1.jpg"))
	mustNotExist(t, b2, filepath.Join(dir, "NEW-EV-1.jpg"))
	rollbackRelocatedPosterPair(nil, nil, "")

	evPayload, _ := json.Marshal(poster.EvictWitness{OldID: "MixedCase-1", NewSourceURL: "https://new/p.jpg"})
	b3 := mkMemFS(t, map[string]string{
		"/tmp/posters/JB/.evict-mixedcase-1.json": string(evPayload), "/tmp/posters/JB/MIXEDCASE-1.jpg.dlbak": "ev",
		"/tmp/posters/JB/.evict-bad%ZZ.json": "{bad", "/tmp/posters/JB/BAD%ZZ.jpg.dlbak": "bad",
		"/tmp/posters/JB/.promote-case-2.json": `{"poster_id":"Case-2"}`, "/tmp/posters/JB/CASE-2.jpg.dlbak": "pr",
	})
	assert.Zero(t, (&TempDirCleaner{fs: b3}).reconcileParkedPosterBackups(ctx, "JB", "/tmp/posters/JB"))
	mustNotExist(t, b3, "/tmp/posters/JB/MIXEDCASE-1.jpg")
	mustStatOK(t, b3, "/tmp/posters/JB/MIXEDCASE-1.jpg.dlbak")

	jDoneRace := NewJobStore(nil, nil, nil, "", nil, nil, WithSkipStartupRecovery()).CreateJobBatch([]string{"/f/a.mp4"})
	jDoneRace.lifecycle.MarkCompleted()
	started, rel, stop := make(chan struct{}), make(chan struct{}), make(chan struct{})
	jDoneRace.applyPhase = generationFenceApplyPhase(func(_ context.Context, in applyPhaseInputs, _ ApplyPhaseConfig) {
		close(started)
		<-rel
		in.Lifecycle.MarkOrganized()
	})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_ = jDoneRace.lifecycle.Done()
				}
			}
		}()
	}
	require.NoError(t, jDoneRace.controller.StartApply(ctx, ApplyPhaseConfig{Workflow: &funcWorkflow{}}))
	<-started
	close(rel)
	require.NoError(t, jDoneRace.controller.Wait())
	close(stop)
	wg.Wait()

	for _, pErr := range []error{nil, errors.New("cancel persist failed")} {
		jPM := NewJobStore(nil, nil, nil, "", nil, nil, WithSkipStartupRecovery()).CreateJobBatch([]string{"/v/A.mp4"}, &JobConfig{ProfileID: "prof-a"})
		jPM.lifecycle.MarkCompleted()
		pS, pR := make(chan struct{}), make(chan struct{})
		var calls int
		var mu sync.Mutex
		jPM.mu.Lock()
		jPM.deps.PersistFn = func() error {
			mu.Lock()
			calls++
			c := calls
			mu.Unlock()
			if c == 1 {
				close(pS)
				<-pR
				return errors.New("set profile failed")
			}
			return pErr
		}
		jPM.mu.Unlock()
		swCh, apCh := make(chan error, 1), make(chan error, 1)
		go func() { swCh <- jPM.controller.SetProfileID("prof-b") }()
		<-pS
		exp := "prof-b"
		go func() {
			apCh <- jPM.controller.StartApply(ctx, ApplyPhaseConfig{ExpectedProfileID: &exp, Workflow: &funcWorkflow{}})
		}()
		require.Eventually(t, func() bool {
			jPM.admission.mu.Lock()
			defer jPM.admission.mu.Unlock()
			return jPM.admission.pendingPhase > 0
		}, 2*time.Second, 5*time.Millisecond)
		jPM.lifecycle.mu.Lock()
		jPM.lifecycle.cancelled, jPM.lifecycle.Status, jPM.lifecycle.CompletedAt = true, models.JobStatusCancelled, nowTimePtr()
		jPM.lifecycle.closeDoneIfOpen()
		jPM.lifecycle.mu.Unlock()
		close(pR)
		require.Error(t, <-swCh)
		require.ErrorIs(t, <-apCh, ErrApplyProfileMismatch)
		require.ErrorContains(t, jPM.controller.Wait(), "cancelled")
		assert.Equal(t, models.JobStatusCancelled, jPM.lifecycle.StatusSnapshot().Status)
	}

	cCtx, cCan := context.WithCancel(ctx)
	stF := resultstore.New(2, []string{"/f/a.mp4", "/f/b.mp4"})
	lcF := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}
	mRepo, hRepo := &stubMovieRepo{}, &stubHistoryRepo{}
	NewScrapePhase().Run(cCtx, scrapePhaseInputs{
		JobID: "jf1", Updater: stF, Lifecycle: lcF, Broadcaster: &stubBroadcaster{}, MovieRepo: mRepo, HistoryRepo: hRepo,
		Concurrency: concurrencyConfig{MaxWorkers: 1},
		WF: &funcWorkflow{scrapeFn: func(_ context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
			if cmd.MovieID == "FRC-1" {
				cCan()
				return &scrape.ScrapeResult{Movie: &models.Movie{ID: "FRC-1", ContentID: "frc1"}, Status: scrape.StatusCompleted}, &workflow.OrchestrationMeta{}, nil
			}
			return nil, nil, context.Canceled
		}},
		FileMatchInfo: map[string]models.FileMatchInfo{"/f/a.mp4": {Path: "/f/a.mp4", MovieID: "FRC-1"}, "/f/b.mp4": {Path: "/f/b.mp4", MovieID: "FRC-2"}},
	}, []string{"/f/a.mp4", "/f/b.mp4"}, ScrapePhaseConfig{Force: true})
	rA, _ := stF.GetMovieResult("/f/a.mp4")
	assert.True(t, lcF.GetJobStatus() == models.JobStatusCancelled && rA.Status == models.JobStatusCancelled && rA.Movie == nil)
	assert.Zero(t, hRepo.createCalls)

	stF2 := resultstore.New(2, []string{"/f/c.mp4", "/f/d.mp4"})
	stF2.UpdateFileResult("/f/c.mp4", &resultstore.MovieResult{Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: "/f/c.mp4", MovieID: "FRC-3"}})
	stF2.UpdateFileResult("/f/d.mp4", &resultstore.MovieResult{Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: "/f/d.mp4", MovieID: "FRC-4"}})
	mRepo2, hRepo2 := &stubMovieRepo{
		upsertWithTranslationsFn: func(context.Context, *models.Movie, []models.GenreTranslationData, []models.ActressTranslationData) (*models.Movie, error) {
			return nil, context.Canceled
		},
	}, &stubHistoryRepo{}
	inF2 := scrapePhaseInputs{JobID: "jf2", Updater: stF2, Broadcaster: &stubBroadcaster{}, MovieRepo: mRepo2, HistoryRepo: hRepo2}
	assert.True(t, persistScrapeOutcome(cCtx, scrapeFileOutcome{FilePath: "/f/c.mp4", MovieID: "FRC-3", Success: true, WithheldMovie: true, Result: &scrape.ScrapeResult{Movie: &models.Movie{ID: "FRC-3", ContentID: "frc3"}, Status: scrape.StatusCompleted}}, inF2, nil))
	assert.True(t, persistScrapeOutcome(ctx, scrapeFileOutcome{FilePath: "/f/d.mp4", MovieID: "FRC-4", Success: true, WithheldMovie: true, Result: &scrape.ScrapeResult{Movie: &models.Movie{ID: "FRC-4", ContentID: "frc4"}, Status: scrape.StatusCompleted}}, inF2, nil))
	rC, _ := stF2.GetMovieResult("/f/c.mp4")
	rD, _ := stF2.GetMovieResult("/f/d.mp4")
	assert.True(t, rC.Status == models.JobStatusCancelled && rD.Status == models.JobStatusCancelled)
	assert.Zero(t, hRepo2.createCalls)
}

func TestJobEventBroadcasterLifecycleAndOverflow(t *testing.T) {
	b := newJobEventBroadcaster()
	s1, s2 := b.Subscribe(), b.Subscribe()
	unknown := make(chan JobEvent, 1)
	defer close(unknown)
	require.False(t, b.unsubscribe(unknown))
	ev := JobEvent{JobID: "j1", Message: "hello"}
	b.Send(ev)
	assert.True(t, <-s1.Events() == ev && <-s2.Events() == ev)
	removed := s1.(*channelSubscriber).ch
	s1.Close()
	require.False(t, b.unsubscribe(removed))
	_, ok := <-s1.Events()
	assert.False(t, ok)
	b.Send(JobEvent{JobID: "j1", Message: "after"})
	assert.Equal(t, "after", (<-s2.Events()).Message)
	b.Close()
	_, ok = <-s2.Events()
	assert.False(t, ok)
	_, ok = <-b.Subscribe().Events()
	assert.False(t, ok)

	ch := make(chan JobEvent)
	close(ch)
	nilSub := &channelSubscriber{ch: ch}
	assert.NotPanics(t, func() { nilSub.Close() })
	assert.True(t, nilSub.closed)

	bc := newJobEventBroadcaster()
	subs := make([]JobEventSubscriber, 10)
	for i := range subs {
		subs[i] = bc.Subscribe()
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range 100 {
			bc.Send(JobEvent{JobID: "j1", Progress: float64(i)})
		}
	}()
	go func() {
		defer wg.Done()
		for _, s := range subs {
			s.Close()
		}
	}()
	wg.Wait()
	bc.Close()

	for _, drained := range []int{0, 1, 32, 63, 64} {
		synctest.Test(t, func(t *testing.T) {
			bo := newJobEventBroadcaster()
			sub := bo.Subscribe()
			defer sub.Close()
			defer bo.Close()
			c := sub.(*channelSubscriber).ch
			events := make([]JobEvent, cap(c))
			for i := range events {
				events[i] = JobEvent{MovieID: fmt.Sprintf("m-%d", i), Message: fmt.Sprintf("e-%d", i), Progress: float64(i), Timestamp: time.Unix(int64(i), 0)}
				bo.Send(events[i])
			}
			latest := JobEvent{MovieID: "latest", Message: "after", Progress: 100, Timestamp: time.Unix(100, 0)}
			bo.mu.Lock()
			consumed := make(chan []JobEvent)
			go func() {
				got := make([]JobEvent, 0, drained)
				for range drained {
					got = append(got, <-sub.Events())
				}
				consumed <- got
			}()
			require.Equal(t, events[:drained], <-consumed)
			replaceOldestJobEvent(c, latest)
			bo.mu.Unlock()
			bo.Close()
			var rem []JobEvent
			for e := range sub.Events() {
				rem = append(rem, e)
			}
			require.Equal(t, append(append([]JobEvent{}, events[min(drained+1, len(events)):]...), latest), rem)
		})
	}

	for _, stalledFirst := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			bo := newJobEventBroadcaster()
			defer bo.Close()
			fast, stalled := bo.Subscribe(), bo.Subscribe()
			if stalledFirst {
				fast, stalled = stalled, fast
			}
			defer fast.Close()
			defer stalled.Close()
			events := make([]JobEvent, 193)
			for i := range events {
				events[i] = JobEvent{Message: fmt.Sprintf("e-%d", i)}
				bo.Send(events[i])
				got, ok := <-fast.Events()
				require.True(t, ok && got == events[i])
			}
			bo.Close()
			var got []JobEvent
			for e := range stalled.Events() {
				got = append(got, e)
			}
			require.Equal(t, events[len(events)-64:], got)
		})
	}
}

type callbackOnlyUpdater struct {
	resultstore.Store
	inner resultstore.Store
	calls int
}

func (u *callbackOnlyUpdater) GetMovieResult(string) (*resultstore.MovieResult, error) {
	return nil, nil
}
func (u *callbackOnlyUpdater) AtomicUpdateFileResultWithProvenance(fp string, fn func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	u.calls++
	return u.inner.AtomicUpdateFileResultWithProvenance(fp, fn)
}
func (u *callbackOnlyUpdater) AtomicUpdateFileResultWithProvenanceAfter(fp string, tx func(func() error) error, fn func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	u.calls++
	return u.inner.AtomicUpdateFileResultWithProvenanceAfter(fp, tx, fn)
}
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

	wfm := &funcWorkflow{
		scrapeFn: func(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
			return &scrape.ScrapeResult{}, nil, nil
		},
	}
	nilJ.Controller().SetWorkflow(wfm)
	_, _ = nilJ.Controller().Rescrape(context.Background(), RescrapeCmd{})
	nilJ.controller.setDepsFromConfig(&JobConfig{BatchJobDeps: BatchJobDeps{
		Matcher: &stubMatcher{}, PosterGen: funcPosterGen{},
		BatchFileOpRepo: struct {
			database.BatchFileOperationRepositoryInterface
		}{},
		MovieRepo:   &stubMovieRepo{},
		ActressRepo: &stubActressRepo{},
		HistoryRepo: &stubHistoryRepo{},
		Emitter:     &stubEventEmitter{},
		PersistFn:   func() error { return nil }, Logger: logging.GlobalLogger(),
	}})
	require.NotNil(t, nilJ.deps.Emitter)
}

func TestPhaseLaunchGuardsAndPersistence(t *testing.T) {
	job := newBatchJob(nil)
	job.Controller().SetWorkflow(noopWorkflow{})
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
		j.Controller().SetWorkflow(noopWorkflow{})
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
	gJob.Controller().SetWorkflow(noopWorkflow{})
	gJob.lifecycle.Status = models.JobStatusCompleted
	var gen uint64
	require.NoError(t, gJob.Controller().StartApply(context.Background(), ApplyPhaseConfig{ApplyGenerationRef: &gen}))
	assert.Equal(t, uint64(1), atomic.LoadUint64(&gen))
	require.NoError(t, gJob.Controller().Wait())

	qJob := newBatchJob([]string{"/f/a.mp4"})
	qJob.Controller().SetWorkflow(noopWorkflow{})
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
		dup.Controller().SetWorkflow(noopWorkflow{})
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
	gone.Controller().SetWorkflow(noopWorkflow{})
	gone.admission.MarkGone()
	require.ErrorIs(t, gone.Controller().StartScrape(context.Background(), []string{"/f/a.mp4"}, ScrapePhaseConfig{}), ErrJobGone)
	require.ErrorIs(t, gone.Controller().StartApply(context.Background(), ApplyPhaseConfig{}), ErrJobGone)
	goneNoWF := newBatchJob([]string{"/f/a.mp4"})
	goneNoWF.lifecycle.Status = models.JobStatusCompleted
	goneNoWF.admission.MarkGone()
	require.Error(t, goneNoWF.Controller().StartApply(context.Background(), ApplyPhaseConfig{}))

	mJob := newBatchJob([]string{"/f/a.mp4"})
	mJob.lifecycle.Status = models.JobStatusCompleted
	mJob.Controller().SetWorkflow(noopWorkflow{})
	mCalls := 0
	mJob.deps.PersistFn = func() error { mCalls++; return errors.New("disk wedged") }
	require.ErrorContains(t, mJob.Controller().StartApply(context.Background(), ApplyPhaseConfig{}), "persist phase-entry marker")
	assert.GreaterOrEqual(t, mCalls, 2)

	lc := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}
	recoverRunPanic(applyPhaseInputs{JobID: models.NewJobID(), Lifecycle: lc}, errors.New("engine wedge"))
	assert.Equal(t, models.JobStatusFailed, lc.GetJobStatus())

	eCalls := 0
	(&ScrapePhase{}).Run(context.Background(), scrapePhaseInputs{
		JobID: models.NewJobID(), WF: noopWorkflow{}, Broadcaster: &stubBroadcaster{},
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
	actresses := &stubActressRepo{
		findByIDFn: func(_ context.Context, id uint) (*models.Actress, error) {
			assert.Equal(t, uint(7), id)
			return nil, database.ErrNotFound
		},
	}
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
