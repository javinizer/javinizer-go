package batch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrapeevidence"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func TestOfflineEvidenceBatchClosedAdmissionBeforeDependencies(t *testing.T) {
	rt := core.NewAPIRuntime(nil)
	rt.Shutdown()
	for _, route := range []struct {
		path, body string
		handler    gin.HandlerFunc
	}{
		{"/batch/scrape", `{"files":["/never/read.mp4"],"show_offline_evidence":true}`, batchScrape(rt)},
		{"/batch/job/results/result/rescrape", `{"selected_scrapers":["r18dev"],"show_offline_evidence":true}`, rescrapeBatchMovie(rt)},
		{"/batch/job/rescrape", `{"movie_ids":["TEST-001"],"selected_scrapers":["r18dev"],"show_offline_evidence":true}`, batchRescrapeMovies(rt)},
	} {
		t.Run(route.path, func(t *testing.T) {
			router := newTestRouter(http.MethodPost, route.path, route.handler)
			response := performJSONRequest(router, http.MethodPost, route.path, bytes.NewBufferString(route.body))
			require.Equal(t, http.StatusServiceUnavailable, response.Code)
		})
	}
	_, err := StartScrapeUseCase(t.Context(), rt, StartScrapeInput{ShowOfflineEvidence: true})
	require.ErrorIs(t, err, core.ErrOfflineEvidenceShuttingDown)
}

type evidenceBatchSource struct {
	noPosterStubScraper
	calls atomic.Int32
}

func (s *evidenceBatchSource) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	s.calls.Add(1)
	return s.noPosterStubScraper.Search(ctx, id)
}

func TestOfflineEvidenceBatchAdmissionOwnsCreateJobUntilShutdownJoin(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "EVIDENCE-001.mp4")
	require.NoError(t, os.WriteFile(file, []byte("fixture"), 0600))
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{dir}
	cfg.Scrapers.Priority = []string{"stub-no-poster"}
	deps := createTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	source := &evidenceBatchSource{}
	deps.CoreDeps.GetRegistry().RegisterInstance(source)
	entered, resume := make(chan struct{}), make(chan struct{})
	var blocked atomic.Bool
	var once sync.Once
	release := func() { once.Do(func() { close(resume) }) }
	defer release()
	require.NoError(t, deps.Repos.DB.Callback().Create().Before("gorm:create").Register("evidence_create_barrier", func(tx *gorm.DB) {
		if tx.Statement.Table == "jobs" && blocked.CompareAndSwap(false, true) {
			close(entered)
			<-resume
		}
	}))
	router := newTestRouter(http.MethodPost, "/batch/scrape", batchScrape(rt))
	body, err := json.Marshal(map[string]any{"files": []string{file}, "selected_scrapers": []string{"stub-no-poster"}, "show_offline_evidence": true})
	require.NoError(t, err)
	request := httptest.NewRequest(http.MethodPost, "/batch/scrape", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	served := make(chan struct{})
	go func() { router.ServeHTTP(response, request); close(served) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("job persistence barrier not entered")
	}
	shutdown := make(chan struct{})
	go func() { rt.Shutdown(); close(shutdown) }()
	select {
	case <-rt.ServerCtx().Done():
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not cancel")
	}
	select {
	case <-shutdown:
		t.Fatal("shutdown escaped admitted DB work")
	default:
	}
	release()
	select {
	case <-served:
	case <-time.After(5 * time.Second):
		t.Fatal("handler failed to join")
	}
	select {
	case <-shutdown:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown failed to join")
	}
	require.Equal(t, http.StatusServiceUnavailable, response.Code)
	require.Zero(t, source.calls.Load())
	var jobs []models.Job
	require.NoError(t, deps.Repos.DB.Find(&jobs).Error)
	require.Len(t, jobs, 1)
	require.Equal(t, models.JobStatusCancelled, jobs[0].Status)
}

func TestOfflineEvidenceAPIConvertersOwnHistoricalReport(t *testing.T) {
	report := &scrapeevidence.Report{Outcome: scrapeevidence.Available, SnapshotDigest: "historical", AdmittedAt: time.Now().UTC(), Observations: []scrapeevidence.Observation{{Source: "r18dev", SourceID: "007", Aliases: []string{"Whole alias"}}}}
	prov := &resultstore.ProvenanceData{OfflineEvidence: report}
	result := &resultstore.MovieResult{ResultID: "stable", Revision: 4, Movie: &models.Movie{ID: "TEST-001"}}
	full := movieResultToResponse(result, prov)
	slim := movieResultToSlimResponse(result, prov)
	full.OfflineEvidence.Observations[0].Aliases[0] = "changed"
	require.Equal(t, "Whole alias", slim.OfflineEvidence.Observations[0].Aliases[0])
	require.Equal(t, "Whole alias", report.Observations[0].Aliases[0])
	require.Equal(t, uint64(4), full.Revision)
	require.Nil(t, movieResultToResponse(result, nil).OfflineEvidence)
	require.Nil(t, movieResultToSlimResponse(result, nil).OfflineEvidence)
}

func TestOfflineEvidenceCancelledBatchRequestsDoNotMutate(t *testing.T) {
	for _, route := range []string{"scrape", "single rescrape", "bulk rescrape"} {
		t.Run(route, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "EVIDENCE-001.mp4")
			require.NoError(t, os.WriteFile(file, []byte("fixture"), 0600))
			cfg := config.DefaultConfig(nil, nil)
			cfg.System.TempDir = t.TempDir()
			cfg.API.Security.AllowedDirectories = []string{dir}
			cfg.Scrapers.Priority = []string{"stub-no-poster"}
			deps := createTestDeps(t, cfg, "")
			rt := testkit.GetTestRuntime(deps)
			source := &evidenceBatchSource{}
			deps.CoreDeps.GetRegistry().RegisterInstance(source)
			router := gin.New()
			path := "/batch/scrape"
			body := map[string]any{"files": []string{file}, "selected_scrapers": []string{source.Name()}, "show_offline_evidence": true}
			router.POST(path, batchScrape(rt))
			var jobID string
			var before *models.Job
			var beforeResult *resultstore.MovieResult
			if route != "scrape" {
				job := createJobWithWF(deps, cfg, []string{file})
				jobID = job.GetID()
				setJobResult(job, file, &resultstore.MovieResult{ResultID: "stable", Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: file, MovieID: "EVIDENCE-001"}, Movie: &models.Movie{ID: "EVIDENCE-001", Title: "committed"}})
				require.NoError(t, deps.JobStore.PersistJobByID(jobID))
				beforeResult, _, _ = job.Results().GetFileResultByResultID("stable")
				var err error
				before, err = deps.Repos.JobRepo.FindByID(t.Context(), jobID)
				require.NoError(t, err)
				if route == "single rescrape" {
					router.POST("/batch/:id/results/:resultId/rescrape", rescrapeBatchMovie(rt))
					path = "/batch/" + jobID + "/results/stable/rescrape"
				} else {
					router.POST("/batch/:id/rescrape", batchRescrapeMovies(rt))
					path = "/batch/" + jobID + "/rescrape"
					body["movie_ids"] = []string{"EVIDENCE-001"}
				}
			}
			payload, err := json.Marshal(body)
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(payload)).WithContext(ctx)
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			require.Equal(t, http.StatusServiceUnavailable, response.Code)
			require.Zero(t, source.calls.Load())
			require.True(t, rt.WaitBackgroundTasks(time.Second), "both evidence admission leases must be released")
			if route == "scrape" {
				var count int64
				require.NoError(t, deps.Repos.DB.Model(&models.Job{}).Count(&count).Error)
				require.Zero(t, count)
			} else {
				job, ok := deps.JobStore.GetBatchJob(jobID)
				require.True(t, ok)
				afterResult, _, found := job.GetFileResultByResultID("stable")
				require.True(t, found)
				require.Equal(t, beforeResult, afterResult, "no result, revision, or metadata changes")
				after, err := deps.Repos.JobRepo.FindByID(t.Context(), jobID)
				require.NoError(t, err)
				require.Equal(t, before, after, "cancelled request must not persist an envelope")
				// Delete needs an exclusive lease; success proves the handler released
				// its shared rescrape admission rather than pinning the job forever.
				require.NoError(t, deps.JobStore.DeleteJob(jobID))
			}
		})
	}
}

func TestOfflineEvidenceBulkRescrapeEnvelopeSaveFailureIsNotHTTPSuccess(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = t.TempDir()
	cfg.Scrapers.Priority = []string{"stub-no-poster"}
	deps := createTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	source := &evidenceBatchSource{}
	deps.CoreDeps.GetRegistry().RegisterInstance(source)
	file := filepath.Join(t.TempDir(), "EVIDENCE-001.mp4")
	job := createJobWithWF(deps, cfg, []string{file})
	setJobResult(job, file, &resultstore.MovieResult{ResultID: "stable", Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: file, MovieID: "EVIDENCE-001"}, Movie: &models.Movie{ID: "EVIDENCE-001", Title: "committed"}})
	require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))
	before, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
	require.NoError(t, err)
	var failedSaves atomic.Int32
	const callback = "evidence_bulk_envelope_save_failure"
	require.NoError(t, deps.Repos.DB.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		if _, savingJob := tx.Statement.Dest.(*models.Job); tx.Statement.Table == "jobs" && savingJob {
			failedSaves.Add(1)
			_ = tx.AddError(errors.New("fixture envelope save unavailable"))
		}
	}))
	defer func() { _ = deps.Repos.DB.Callback().Update().Remove(callback) }()
	router := newTestRouter(http.MethodPost, "/batch/:id/rescrape", batchRescrapeMovies(rt))
	response := performJSONRequest(router, http.MethodPost, "/batch/"+job.GetID()+"/rescrape", bytes.NewBufferString(`{"movie_ids":["EVIDENCE-001"],"selected_scrapers":["stub-no-poster"],"show_offline_evidence":true}`))
	require.Equal(t, http.StatusInternalServerError, response.Code)
	require.Contains(t, response.Body.String(), "bulk rescrape envelope persist failed")
	require.Contains(t, response.Body.String(), "fixture envelope save unavailable")
	require.NotContains(t, response.Body.String(), `"succeeded"`)
	require.Equal(t, int32(1), source.calls.Load(), "failure must be after actual scrape work")
	require.Positive(t, failedSaves.Load())
	after, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
	require.NoError(t, err)
	require.Equal(t, before, after, "failed save must roll back the durable envelope and generation")
	require.True(t, rt.WaitBackgroundTasks(time.Second))
	require.NoError(t, deps.Repos.DB.Callback().Update().Remove(callback))
	require.NoError(t, deps.JobStore.DeleteJob(job.GetID()), "failed handler must release its rescrape lease")
}

func TestOfflineEvidenceShutdownJoinsFailedCancellationSave(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "EVIDENCE-001.mp4")
	require.NoError(t, os.WriteFile(file, []byte("fixture"), 0600))
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = t.TempDir()
	cfg.API.Security.AllowedDirectories = []string{dir}
	cfg.Scrapers.Priority = []string{"stub-no-poster"}
	deps := createTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	source := &evidenceBatchSource{}
	deps.CoreDeps.GetRegistry().RegisterInstance(source)
	entered, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(resume) }) }
	defer release()
	var blocked atomic.Bool
	const createCallback = "evidence_shutdown_create_barrier"
	require.NoError(t, deps.Repos.DB.Callback().Create().Before("gorm:create").Register(createCallback, func(tx *gorm.DB) {
		if tx.Statement.Table == "jobs" && blocked.CompareAndSwap(false, true) {
			close(entered)
			<-resume
		}
	}))
	defer func() { _ = deps.Repos.DB.Callback().Create().Remove(createCallback) }()
	var failedSaves atomic.Int32
	const saveCallback = "evidence_shutdown_cancel_save_failure"
	require.NoError(t, deps.Repos.DB.Callback().Update().Before("gorm:update").Register(saveCallback, func(tx *gorm.DB) {
		if _, savingJob := tx.Statement.Dest.(*models.Job); tx.Statement.Table == "jobs" && savingJob {
			failedSaves.Add(1)
			_ = tx.AddError(errors.New("fixture cancellation save unavailable"))
		}
	}))
	defer func() { _ = deps.Repos.DB.Callback().Update().Remove(saveCallback) }()
	router := newTestRouter(http.MethodPost, "/batch/scrape", batchScrape(rt))
	payload, err := json.Marshal(map[string]any{"files": []string{file}, "selected_scrapers": []string{source.Name()}, "show_offline_evidence": true})
	require.NoError(t, err)
	requestCtx, cancelRequest := context.WithCancel(t.Context())
	request := httptest.NewRequest(http.MethodPost, "/batch/scrape", bytes.NewReader(payload)).WithContext(requestCtx)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	served, shutdown := make(chan struct{}), make(chan struct{})
	var shutdownOnce sync.Once
	startShutdown := func() { shutdownOnce.Do(func() { go func() { rt.Shutdown(); close(shutdown) }() }) }
	// Registered after the callback removals so cleanup always joins every
	// admitted operation before GORM callbacks or the temporary DB go away.
	defer func() {
		cancelRequest()
		release()
		startShutdown()
		for _, done := range []<-chan struct{}{served, shutdown} {
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("admitted operation did not join during cleanup")
			}
		}
	}()
	go func() { router.ServeHTTP(response, request); close(served) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("job creation did not enter barrier")
	}
	startShutdown()
	select {
	case <-rt.ServerCtx().Done():
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not cancel")
	}
	select {
	case <-shutdown:
		t.Fatal("shutdown escaped admitted creation")
	default:
	}
	release()
	select {
	case <-served:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not join")
	}
	select {
	case <-shutdown:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not join failed persistence")
	}
	require.Equal(t, http.StatusBadRequest, response.Code)
	require.Contains(t, response.Body.String(), "cancel admitted job")
	require.Contains(t, response.Body.String(), "fixture cancellation save unavailable")
	require.NotContains(t, response.Body.String(), `"job_id"`)
	require.Zero(t, source.calls.Load())
	require.Positive(t, failedSaves.Load())
	var jobs []models.Job
	require.NoError(t, deps.Repos.DB.Find(&jobs).Error)
	require.Len(t, jobs, 1)
	require.Equal(t, models.JobStatusPending, jobs[0].Status, "failed cancellation save cannot claim a durable transition")
	job, ok := deps.JobStore.GetBatchJob(jobs[0].ID)
	require.True(t, ok)
	require.Equal(t, models.JobStatusCancelled, job.GetStatus().Status)
	require.True(t, rt.WaitBackgroundTasks(time.Second))
}

func TestOfflineEvidenceCancellationDuringDiscoveryDoesNotCreateJob(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "EVIDENCE-001.mp4")
	require.NoError(t, os.WriteFile(file, []byte("owned source"), 0600))
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = t.TempDir()
	cfg.API.Security.AllowedDirectories = []string{dir}
	cfg.Scrapers.Priority = []string{"stub-no-poster"}
	deps := createTestDeps(t, cfg, "")
	source := &evidenceBatchSource{}
	deps.CoreDeps.GetRegistry().RegisterInstance(source)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Observe a real cache-loading query while discovery builds its workflow.
	// A client can disconnect while this database call is in flight; preserve
	// the query result and exercise the subsequent admission check.
	var calls atomic.Int32
	const callback = "cancel_discovery_cache_load"
	require.NoError(t, deps.Repos.DB.Callback().Query().After("gorm:query").Register(callback, func(tx *gorm.DB) {
		if calls.CompareAndSwap(0, 1) {
			cancel()
		}
	}))
	t.Cleanup(func() { _ = deps.Repos.DB.Callback().Query().Remove(callback) })
	ownedDeps := *deps
	rt := core.NewAPIRuntime(&ownedDeps)
	rt.SetConfig(cfg)
	t.Cleanup(rt.Shutdown)

	output, err := StartScrapeUseCase(ctx, rt, StartScrapeInput{Files: []string{file}, ShowOfflineEvidence: true})
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, output)
	require.Equal(t, int32(1), calls.Load(), "cancellation must occur during discovery")
	require.Zero(t, source.calls.Load(), "no scraper may run after cancellation")
	require.Empty(t, deps.JobStore.ListJobs())
	var count int64
	require.NoError(t, deps.Repos.DB.Model(&models.Job{}).Count(&count).Error)
	require.Zero(t, count, "no durable job may be created")
	require.True(t, rt.WaitBackgroundTasks(time.Second), "request admission must be released")
	contents, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Equal(t, "owned source", string(contents))
}

// The decorator pauses a successful, real admission without changing its result
// or releasing its lease. Shutdown may legitimately begin at this scheduling
// boundary: the first evidence admission does not keep admission open forever.
type shutdownBoundaryStore struct {
	worker.JobStoreInterface
	entered  chan struct{}
	resume   chan struct{}
	releases atomic.Int32
}

func (s *shutdownBoundaryStore) AcquireRescrapeAccess(id string) (worker.ControlledJob, func(), error) {
	job, release, err := s.JobStoreInterface.AcquireRescrapeAccess(id)
	if err != nil {
		return job, release, err
	}
	close(s.entered)
	<-s.resume
	return job, func() {
		s.releases.Add(1)
		release()
	}, nil
}

func TestOfflineEvidenceShutdownBetweenRescrapeAdmissions(t *testing.T) {
	for _, bulk := range []bool{false, true} {
		name := "single"
		if bulk {
			name = "bulk"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "EVIDENCE-001.mp4")
			require.NoError(t, os.WriteFile(file, []byte("owned source"), 0600))
			cfg := config.DefaultConfig(nil, nil)
			cfg.System.TempDir = t.TempDir()
			cfg.API.Security.AllowedDirectories = []string{dir}
			cfg.Scrapers.Priority = []string{"stub-no-poster"}
			deps := createTestDeps(t, cfg, "")
			source := &evidenceBatchSource{}
			deps.CoreDeps.GetRegistry().RegisterInstance(source)
			job := createJobWithWF(deps, cfg, []string{file})
			setJobStatus(job, models.JobStatusCompleted)
			setJobResult(job, file, &resultstore.MovieResult{ResultID: "stable", Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: file, MovieID: "EVIDENCE-001"}, Movie: &models.Movie{ID: "EVIDENCE-001", Title: "committed"}})
			require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))
			beforeResult, _, found := job.Results().GetFileResultByResultID("stable")
			require.True(t, found)
			before, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
			require.NoError(t, err)

			store := &shutdownBoundaryStore{JobStoreInterface: deps.JobStore, entered: make(chan struct{}), resume: make(chan struct{})}
			// Do not mutate an existing runtime's dependency graph. This request
			// owns a separate runtime, built with the decorated store from birth.
			ownedDeps := *deps
			ownedDeps.JobStore = store
			rt := core.NewAPIRuntime(&ownedDeps)
			rt.SetConfig(cfg)
			served, shutdown := make(chan struct{}), make(chan struct{})
			var resumeOnce, shutdownOnce sync.Once
			resume := func() { resumeOnce.Do(func() { close(store.resume) }) }
			startShutdown := func() { shutdownOnce.Do(func() { go func() { rt.Shutdown(); close(shutdown) }() }) }
			wait := func(ch <-chan struct{}, what string) bool {
				t.Helper()
				select {
				case <-ch:
					return true
				case <-time.After(5 * time.Second):
					t.Errorf("timed out waiting for %s", what)
					return false
				}
			}

			var writes atomic.Int32
			observeWrite := func(tx *gorm.DB) {
				if tx.Statement.Table == "jobs" {
					writes.Add(1)
				}
			}
			const callback = "shutdown_boundary_observe_job_write"
			require.NoError(t, deps.Repos.DB.Callback().Create().Before("gorm:create").Register(callback, observeWrite))
			t.Cleanup(func() { _ = deps.Repos.DB.Callback().Create().Remove(callback) })
			require.NoError(t, deps.Repos.DB.Callback().Update().Before("gorm:update").Register(callback, observeWrite))
			t.Cleanup(func() { _ = deps.Repos.DB.Callback().Update().Remove(callback) })

			router := gin.New()
			path := "/batch/" + job.GetID() + "/results/stable/rescrape"
			body := map[string]any{"selected_scrapers": []string{source.Name()}, "show_offline_evidence": true}
			if bulk {
				path = "/batch/" + job.GetID() + "/rescrape"
				body["movie_ids"] = []string{"EVIDENCE-001"}
				router.POST("/batch/:id/rescrape", batchRescrapeMovies(rt))
			} else {
				router.POST("/batch/:id/results/:resultId/rescrape", rescrapeBatchMovie(rt))
			}
			payload, err := json.Marshal(body)
			require.NoError(t, err)
			request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(payload))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			// Registered before starting any owned goroutine, and before callbacks
			// are removed: even a failed assertion releases the barrier and joins.
			t.Cleanup(func() {
				resume()
				startShutdown()
				wait(served, "handler cleanup")
				wait(shutdown, "runtime cleanup")
			})
			go func() { defer close(served); router.ServeHTTP(response, request) }()
			if !wait(store.entered, "real rescrape admission") {
				return
			}
			startShutdown()
			if !wait(rt.ServerCtx().Done(), "shutdown cancellation") {
				return
			}
			select {
			case <-shutdown:
				t.Fatal("shutdown returned while the handler still owns evidence admission")
			default:
			}
			resume()
			if !wait(served, "handler response") || !wait(shutdown, "shutdown join") {
				return
			}
			require.Equal(t, http.StatusServiceUnavailable, response.Code, response.Body.String())
			var failure map[string]any
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &failure))
			require.Equal(t, map[string]any{"error": core.ErrOfflineEvidenceShuttingDown.Error()}, failure, "only the nested admission refusal is returned, without success payload")
			require.Zero(t, source.calls.Load(), "shutdown must precede any scrape")
			require.Zero(t, writes.Load(), "neither job creation nor envelope persistence is admitted")
			require.Equal(t, int32(1), store.releases.Load(), "handler releases the real shared lease exactly once")
			require.True(t, rt.WaitBackgroundTasks(time.Second), "all evidence admissions are released")
			afterResult, _, found := job.Results().GetFileResultByResultID("stable")
			require.True(t, found)
			require.Equal(t, beforeResult, afterResult)
			after, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
			require.NoError(t, err)
			require.Equal(t, before, after)
			require.Len(t, deps.JobStore.ListJobs(), 1, "no replacement job was created")
			contents, err := os.ReadFile(file)
			require.NoError(t, err)
			require.Equal(t, "owned source", string(contents))
			require.NoError(t, deps.JobStore.DeleteJob(job.GetID()), "exclusive deletion proves shared admission was released")
		})
	}
}

func TestOfflineEvidenceStartAdmissionBoundaries(t *testing.T) {
	for _, shutdownBeforeAdmission := range []bool{true, false} {
		name := "request_canceled_after_evidence_admission"
		if shutdownBeforeAdmission {
			name = "shutdown_before_nested_admission"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "EVIDENCE-001.mp4")
			require.NoError(t, os.WriteFile(file, []byte("owned source"), 0600))
			cfg := config.DefaultConfig(nil, nil)
			cfg.System.TempDir = t.TempDir()
			cfg.API.Security.AllowedDirectories = []string{dir}
			cfg.Scrapers.Priority = []string{"stub-no-poster"}
			deps := createTestDeps(t, cfg, "")
			source := &evidenceBatchSource{}
			deps.CoreDeps.GetRegistry().RegisterInstance(source)
			ownedDeps := *deps
			rt := core.NewAPIRuntime(&ownedDeps)
			rt.SetConfig(cfg)
			t.Cleanup(rt.Shutdown)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			input := StartScrapeInput{Files: []string{file}, ShowOfflineEvidence: true}
			var calls, releases atomic.Int32
			shutdownDone := make(chan struct{})
			begin := func(parent context.Context, requested bool, count int) (context.Context, func(), error) {
				calls.Add(1)
				require.True(t, requested)
				require.Equal(t, 1, count)
				if shutdownBeforeAdmission {
					// Shutdown cancels the real root and closes admission, but must wait
					// for the outer request admission to release before it can finish.
					go func() { rt.Shutdown(); close(shutdownDone) }()
					select {
					case <-rt.ServerCtx().Done():
					case <-time.After(5 * time.Second):
						t.Fatal("shutdown did not cancel server")
					}
					select {
					case <-shutdownDone:
						t.Fatal("shutdown did not wait for admitted request")
					default:
					}
				}
				batchCtx, release, err := rt.BeginOfflineScrapeEvidenceForFiles(parent, requested, count)
				if err != nil {
					return batchCtx, release, err
				}
				// This is a real cancellation after successful evidence admission. The
				// operation's values and ownership are preserved, not fabricated.
				cancel()
				return batchCtx, func() { releases.Add(1); release() }, nil
			}
			output, err := startScrapeUseCase(ctx, rt, input, begin)
			if shutdownBeforeAdmission {
				require.ErrorIs(t, err, core.ErrOfflineEvidenceShuttingDown)
			} else {
				require.ErrorIs(t, err, context.Canceled)
			}
			require.Nil(t, output, "interrupted admission cannot acknowledge success")
			require.Equal(t, int32(1), calls.Load())
			if shutdownBeforeAdmission {
				select {
				case <-shutdownDone:
				case <-time.After(5 * time.Second):
					t.Fatal("outer admission leaked")
				}
				require.Zero(t, releases.Load(), "refused nested admission has no lease")
			} else {
				require.Equal(t, int32(1), releases.Load(), "nested evidence lease released exactly once")
			}
			require.True(t, rt.WaitBackgroundTasks(time.Second), "all runtime admissions released")
			require.Zero(t, source.calls.Load())
			require.Empty(t, deps.JobStore.ListJobs())
			var count int64
			require.NoError(t, deps.Repos.DB.Model(&models.Job{}).Count(&count).Error)
			require.Zero(t, count, "no durable job created")
			contents, err := os.ReadFile(file)
			require.NoError(t, err)
			require.Equal(t, "owned source", string(contents))
			if !shutdownBeforeAdmission {
				// The canceled request must not poison the live runtime or prevent a
				// later request from acquiring and releasing its own evidence lease.
				output, err = StartScrapeUseCase(t.Context(), rt, input)
				require.NoError(t, err)
				require.NotEmpty(t, output.JobID)
				require.True(t, rt.WaitBackgroundTasks(5*time.Second))
				require.Positive(t, source.calls.Load())
				require.Len(t, deps.JobStore.ListJobs(), 1)
			}
		})
	}
}
