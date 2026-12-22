package batch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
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
			w := doJSON(t, newTestRouter(http.MethodPost, route.path, route.handler), http.MethodPost, route.path, route.body)
			require.Equal(t, http.StatusServiceUnavailable, w.Code)
		})
	}
	_, err := StartScrapeUseCase(t.Context(), rt, StartScrapeInput{ShowOfflineEvidence: true})
	require.ErrorIs(t, err, core.ErrOfflineEvidenceShuttingDown)
}

func registerCreateJobBarrier(t *testing.T, db *gorm.DB, name string) (entered, resume chan struct{}, release func()) {
	t.Helper()
	entered, resume = make(chan struct{}), make(chan struct{})
	var blocked atomic.Bool
	var once sync.Once
	release = func() { once.Do(func() { close(resume) }) }
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table == "jobs" && blocked.CompareAndSwap(false, true) {
			close(entered)
			<-resume
		}
	}))
	t.Cleanup(func() { _ = db.Callback().Create().Remove(name) })
	return entered, resume, release
}

func TestOfflineEvidenceBatchAdmissionOwnsCreateJobUntilShutdownJoin(t *testing.T) {
	_, file, _, deps, source := writeEvidenceFixture(t, "fixture")
	rt := testkit.GetTestRuntime(deps)
	entered, _, release := registerCreateJobBarrier(t, deps.Repos.DB.DB, "evidence_create_barrier")
	defer release()
	r := newTestRouter(http.MethodPost, "/batch/scrape", batchScrape(rt))
	body, err := json.Marshal(map[string]any{"files": []string{file}, "selected_scrapers": []string{"stub-no-poster"}, "show_offline_evidence": true})
	require.NoError(t, err)
	w := httptest.NewRecorder()
	served, shutdown := make(chan struct{}), make(chan struct{})
	go func() {
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/batch/scrape", bytes.NewReader(body)))
		close(served)
	}()
	waitSignal(t, entered, "job persistence barrier")
	go func() { rt.Shutdown(); close(shutdown) }()
	waitSignal(t, rt.ServerCtx().Done(), "shutdown cancel")
	select {
	case <-shutdown:
		t.Fatal("shutdown escaped admitted DB work")
	default:
	}
	release()
	waitSignal(t, served, "handler join")
	waitSignal(t, shutdown, "shutdown join")
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	require.Zero(t, source.calls.Load())
	var jobs []models.Job
	require.NoError(t, deps.Repos.DB.Find(&jobs).Error)
	require.Len(t, jobs, 1)
	require.Equal(t, models.JobStatusCancelled, jobs[0].Status)
}

func TestOfflineEvidenceAPIConvertersOwnHistoricalReport(t *testing.T) {
	report := &scrapeevidence.Report{Outcome: scrapeevidence.Available, SnapshotDigest: "historical", AdmittedAt: time.Now().UTC(), Observations: []scrapeevidence.Observation{{Source: "r18dev", SourceID: "007", Aliases: []string{"Whole alias"}}}}
	prov := &resultstore.ProvenanceData{OfflineEvidence: report}
	res := &resultstore.MovieResult{ResultID: "stable", Revision: 4, Movie: &models.Movie{ID: "TEST-001"}}
	full, slim := movieResultToResponse(res, prov), movieResultToSlimResponse(res, prov)
	full.OfflineEvidence.Observations[0].Aliases[0] = "changed"
	require.Equal(t, "Whole alias", slim.OfflineEvidence.Observations[0].Aliases[0])
	require.Equal(t, "Whole alias", report.Observations[0].Aliases[0])
	require.Equal(t, uint64(4), full.Revision)
	require.Nil(t, movieResultToResponse(res, nil).OfflineEvidence)
	require.Nil(t, movieResultToSlimResponse(res, nil).OfflineEvidence)
}

func TestOfflineEvidenceCancelledBatchRequestsDoNotMutate(t *testing.T) {
	for _, route := range []string{"scrape", "single rescrape", "bulk rescrape"} {
		t.Run(route, func(t *testing.T) {
			_, file, cfg, deps, source := writeEvidenceFixture(t, "fixture")
			rt := testkit.GetTestRuntime(deps)
			r := gin.New()
			path := "/batch/scrape"
			body := map[string]any{"files": []string{file}, "selected_scrapers": []string{source.Name()}, "show_offline_evidence": true}
			r.POST(path, batchScrape(rt))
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
					r.POST("/batch/:id/results/:resultId/rescrape", rescrapeBatchMovie(rt))
					path = "/batch/" + jobID + "/results/stable/rescrape"
				} else {
					r.POST("/batch/:id/rescrape", batchRescrapeMovies(rt))
					path = "/batch/" + jobID + "/rescrape"
					body["movie_ids"] = []string{"EVIDENCE-001"}
				}
			}
			payload, err := json.Marshal(body)
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(payload)).WithContext(ctx)
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			require.Equal(t, http.StatusServiceUnavailable, w.Code)
			require.Zero(t, source.calls.Load())
			require.True(t, rt.WaitBackgroundTasks(time.Second))
			if route == "scrape" {
				var count int64
				require.NoError(t, deps.Repos.DB.Model(&models.Job{}).Count(&count).Error)
				require.Zero(t, count)
				return
			}
			job, ok := deps.JobStore.GetBatchJob(jobID)
			require.True(t, ok)
			afterResult, _, ok := job.GetFileResultByResultID("stable")
			require.True(t, ok)
			require.Equal(t, beforeResult, afterResult)
			after, err := deps.Repos.JobRepo.FindByID(t.Context(), jobID)
			require.NoError(t, err)
			require.Equal(t, before, after)
			require.NoError(t, deps.JobStore.DeleteJob(jobID))
		})
	}
}

func TestOfflineEvidenceBulkRescrapeEnvelopeSaveFailureIsNotHTTPSuccess(t *testing.T) {
	_, file, cfg, deps, source := writeEvidenceFixture(t, "fixture")
	rt := testkit.GetTestRuntime(deps)
	job := createJobWithWF(deps, cfg, []string{file})
	setJobResult(job, file, &resultstore.MovieResult{ResultID: "stable", Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: file, MovieID: "EVIDENCE-001"}, Movie: &models.Movie{ID: "EVIDENCE-001", Title: "committed"}})
	require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))
	before, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
	require.NoError(t, err)
	var failedSaves atomic.Int32
	const cb = "evidence_bulk_envelope_save_failure"
	require.NoError(t, deps.Repos.DB.Callback().Update().Before("gorm:update").Register(cb, func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*models.Job); tx.Statement.Table == "jobs" && ok {
			failedSaves.Add(1)
			_ = tx.AddError(errors.New("fixture envelope save unavailable"))
		}
	}))
	defer func() { _ = deps.Repos.DB.Callback().Update().Remove(cb) }()
	w := doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/rescrape", batchRescrapeMovies(rt)), http.MethodPost, "/batch/"+job.GetID()+"/rescrape", `{"movie_ids":["EVIDENCE-001"],"selected_scrapers":["stub-no-poster"],"show_offline_evidence":true}`)
	require.Equal(t, http.StatusInternalServerError, w.Code)
	require.Contains(t, w.Body.String(), "bulk rescrape envelope persist failed")
	require.Contains(t, w.Body.String(), "fixture envelope save unavailable")
	require.NotContains(t, w.Body.String(), `"succeeded"`)
	require.Equal(t, int32(1), source.calls.Load())
	require.Positive(t, failedSaves.Load())
	after, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.True(t, rt.WaitBackgroundTasks(time.Second))
	require.NoError(t, deps.Repos.DB.Callback().Update().Remove(cb))
	require.NoError(t, deps.JobStore.DeleteJob(job.GetID()))
}

func TestOfflineEvidenceShutdownJoinsFailedCancellationSave(t *testing.T) {
	_, file, _, deps, source := writeEvidenceFixture(t, "fixture")
	rt := testkit.GetTestRuntime(deps)
	entered, _, release := registerCreateJobBarrier(t, deps.Repos.DB.DB, "evidence_shutdown_create_barrier")
	var failedSaves atomic.Int32
	const saveCB = "evidence_shutdown_cancel_save_failure"
	require.NoError(t, deps.Repos.DB.Callback().Update().Before("gorm:update").Register(saveCB, func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*models.Job); tx.Statement.Table == "jobs" && ok {
			failedSaves.Add(1)
			_ = tx.AddError(errors.New("fixture cancellation save unavailable"))
		}
	}))
	defer func() { _ = deps.Repos.DB.Callback().Update().Remove(saveCB) }()
	r := newTestRouter(http.MethodPost, "/batch/scrape", batchScrape(rt))
	payload, err := json.Marshal(map[string]any{"files": []string{file}, "selected_scrapers": []string{source.Name()}, "show_offline_evidence": true})
	require.NoError(t, err)
	reqCtx, cancelReq := context.WithCancel(t.Context())
	req := httptest.NewRequest(http.MethodPost, "/batch/scrape", bytes.NewReader(payload)).WithContext(reqCtx)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	served, shutdown := make(chan struct{}), make(chan struct{})
	var shutdownOnce sync.Once
	startShutdown := func() { shutdownOnce.Do(func() { go func() { rt.Shutdown(); close(shutdown) }() }) }
	defer func() {
		cancelReq()
		release()
		startShutdown()
		waitSignal(t, served, "handler cleanup")
		waitSignal(t, shutdown, "shutdown cleanup")
	}()
	go func() { r.ServeHTTP(w, req); close(served) }()
	waitSignal(t, entered, "job creation barrier")
	startShutdown()
	waitSignal(t, rt.ServerCtx().Done(), "shutdown cancel")
	select {
	case <-shutdown:
		t.Fatal("shutdown escaped admitted creation")
	default:
	}
	release()
	waitSignal(t, served, "handler join")
	waitSignal(t, shutdown, "shutdown join")
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Contains(t, w.Body.String(), "cancel admitted job")
	require.Contains(t, w.Body.String(), "fixture cancellation save unavailable")
	require.NotContains(t, w.Body.String(), `"job_id"`)
	require.Zero(t, source.calls.Load())
	require.Positive(t, failedSaves.Load())
	var jobs []models.Job
	require.NoError(t, deps.Repos.DB.Find(&jobs).Error)
	require.Len(t, jobs, 1)
	require.Equal(t, models.JobStatusPending, jobs[0].Status)
	job, ok := deps.JobStore.GetBatchJob(jobs[0].ID)
	require.True(t, ok)
	require.Equal(t, models.JobStatusCancelled, job.GetStatus().Status)
	require.True(t, rt.WaitBackgroundTasks(time.Second))
}

func TestOfflineEvidenceCancellationDuringDiscoveryDoesNotCreateJob(t *testing.T) {
	_, file, cfg, deps, source := writeEvidenceFixture(t, "owned source")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls atomic.Int32
	const cb = "cancel_discovery_cache_load"
	require.NoError(t, deps.Repos.DB.Callback().Query().After("gorm:query").Register(cb, func(*gorm.DB) {
		if calls.CompareAndSwap(0, 1) {
			cancel()
		}
	}))
	t.Cleanup(func() { _ = deps.Repos.DB.Callback().Query().Remove(cb) })
	owned := *deps
	rt := core.NewAPIRuntime(&owned)
	rt.SetConfig(cfg)
	t.Cleanup(rt.Shutdown)
	out, err := StartScrapeUseCase(ctx, rt, StartScrapeInput{Files: []string{file}, ShowOfflineEvidence: true})
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, out)
	require.Equal(t, int32(1), calls.Load())
	require.Zero(t, source.calls.Load())
	require.Empty(t, deps.JobStore.ListJobs())
	var count int64
	require.NoError(t, deps.Repos.DB.Model(&models.Job{}).Count(&count).Error)
	require.Zero(t, count)
	require.True(t, rt.WaitBackgroundTasks(time.Second))
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Equal(t, "owned source", string(data))
}

type shutdownBoundaryStore struct {
	worker.JobStoreInterface
	entered, resume chan struct{}
	releases        atomic.Int32
}

func (s *shutdownBoundaryStore) AcquireRescrapeAccess(id string) (worker.ControlledJob, func(), error) {
	job, rel, err := s.JobStoreInterface.AcquireRescrapeAccess(id)
	if err != nil {
		return job, rel, err
	}
	close(s.entered)
	<-s.resume
	return job, func() { s.releases.Add(1); rel() }, nil
}

func TestOfflineEvidenceShutdownBetweenRescrapeAdmissions(t *testing.T) {
	for _, bulk := range []bool{false, true} {
		name := "single"
		if bulk {
			name = "bulk"
		}
		t.Run(name, func(t *testing.T) {
			_, file, cfg, deps, source := writeEvidenceFixture(t, "owned source")
			job := createJobWithWF(deps, cfg, []string{file})
			setJobStatus(job, models.JobStatusCompleted)
			setJobResult(job, file, &resultstore.MovieResult{ResultID: "stable", Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: file, MovieID: "EVIDENCE-001"}, Movie: &models.Movie{ID: "EVIDENCE-001", Title: "committed"}})
			require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))
			beforeResult, _, ok := job.Results().GetFileResultByResultID("stable")
			require.True(t, ok)
			before, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
			require.NoError(t, err)
			store := &shutdownBoundaryStore{JobStoreInterface: deps.JobStore, entered: make(chan struct{}), resume: make(chan struct{})}
			owned := *deps
			owned.JobStore = store
			rt := core.NewAPIRuntime(&owned)
			rt.SetConfig(cfg)
			served, shutdown := make(chan struct{}), make(chan struct{})
			var resumeOnce, shutdownOnce sync.Once
			resume := func() { resumeOnce.Do(func() { close(store.resume) }) }
			startShutdown := func() { shutdownOnce.Do(func() { go func() { rt.Shutdown(); close(shutdown) }() }) }
			var writes atomic.Int32
			observe := func(tx *gorm.DB) {
				if tx.Statement.Table == "jobs" {
					writes.Add(1)
				}
			}
			const cb = "shutdown_boundary_observe_job_write"
			require.NoError(t, deps.Repos.DB.Callback().Create().Before("gorm:create").Register(cb, observe))
			t.Cleanup(func() { _ = deps.Repos.DB.Callback().Create().Remove(cb) })
			require.NoError(t, deps.Repos.DB.Callback().Update().Before("gorm:update").Register(cb, observe))
			t.Cleanup(func() { _ = deps.Repos.DB.Callback().Update().Remove(cb) })
			r := gin.New()
			path := "/batch/" + job.GetID() + "/results/stable/rescrape"
			body := map[string]any{"selected_scrapers": []string{source.Name()}, "show_offline_evidence": true}
			if bulk {
				path = "/batch/" + job.GetID() + "/rescrape"
				body["movie_ids"] = []string{"EVIDENCE-001"}
				r.POST("/batch/:id/rescrape", batchRescrapeMovies(rt))
			} else {
				r.POST("/batch/:id/results/:resultId/rescrape", rescrapeBatchMovie(rt))
			}
			payload, err := json.Marshal(body)
			require.NoError(t, err)
			w := httptest.NewRecorder()
			t.Cleanup(func() {
				resume()
				startShutdown()
				waitSignal(t, served, "handler cleanup")
				waitSignal(t, shutdown, "runtime cleanup")
			})
			req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			go func() { defer close(served); r.ServeHTTP(w, req) }()
			waitSignal(t, store.entered, "real rescrape admission")
			startShutdown()
			waitSignal(t, rt.ServerCtx().Done(), "shutdown cancellation")
			select {
			case <-shutdown:
				t.Fatal("shutdown returned while handler owns admission")
			default:
			}
			resume()
			waitSignal(t, served, "handler response")
			waitSignal(t, shutdown, "shutdown join")
			require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
			require.Equal(t, map[string]any{"error": core.ErrOfflineEvidenceShuttingDown.Error()}, mustUnmarshal[map[string]any](t, w))
			require.Zero(t, source.calls.Load())
			require.Zero(t, writes.Load())
			require.Equal(t, int32(1), store.releases.Load())
			require.True(t, rt.WaitBackgroundTasks(time.Second))
			afterResult, _, ok := job.Results().GetFileResultByResultID("stable")
			require.True(t, ok)
			require.Equal(t, beforeResult, afterResult)
			after, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
			require.NoError(t, err)
			require.Equal(t, before, after)
			require.Len(t, deps.JobStore.ListJobs(), 1)
			data, err := os.ReadFile(file)
			require.NoError(t, err)
			require.Equal(t, "owned source", string(data))
			require.NoError(t, deps.JobStore.DeleteJob(job.GetID()))
		})
	}
}

func TestOfflineEvidenceStartAdmissionBoundaries(t *testing.T) {
	for _, shutdownBefore := range []bool{true, false} {
		name := "request_canceled_after_evidence_admission"
		if shutdownBefore {
			name = "shutdown_before_nested_admission"
		}
		t.Run(name, func(t *testing.T) {
			_, file, cfg, deps, source := writeEvidenceFixture(t, "owned source")
			owned := *deps
			rt := core.NewAPIRuntime(&owned)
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
				if shutdownBefore {
					go func() { rt.Shutdown(); close(shutdownDone) }()
					waitSignal(t, rt.ServerCtx().Done(), "server cancel")
					select {
					case <-shutdownDone:
						t.Fatal("shutdown did not wait for admitted request")
					default:
					}
				}
				bctx, rel, err := rt.BeginOfflineScrapeEvidenceForFiles(parent, requested, count)
				if err != nil {
					return bctx, rel, err
				}
				cancel()
				return bctx, func() { releases.Add(1); rel() }, nil
			}
			out, err := startScrapeUseCase(ctx, rt, input, begin)
			if shutdownBefore {
				require.ErrorIs(t, err, core.ErrOfflineEvidenceShuttingDown)
			} else {
				require.ErrorIs(t, err, context.Canceled)
			}
			require.Nil(t, out)
			require.Equal(t, int32(1), calls.Load())
			if shutdownBefore {
				waitSignal(t, shutdownDone, "outer admission")
				require.Zero(t, releases.Load())
			} else {
				require.Equal(t, int32(1), releases.Load())
			}
			require.True(t, rt.WaitBackgroundTasks(time.Second))
			require.Zero(t, source.calls.Load())
			require.Empty(t, deps.JobStore.ListJobs())
			var count int64
			require.NoError(t, deps.Repos.DB.Model(&models.Job{}).Count(&count).Error)
			require.Zero(t, count)
			data, err := os.ReadFile(file)
			require.NoError(t, err)
			require.Equal(t, "owned source", string(data))
			if !shutdownBefore {
				out, err = StartScrapeUseCase(t.Context(), rt, input)
				require.NoError(t, err)
				require.NotEmpty(t, out.JobID)
				require.True(t, rt.WaitBackgroundTasks(5*time.Second))
				require.Positive(t, source.calls.Load())
				require.Len(t, deps.JobStore.ListJobs(), 1)
			}
		})
	}
}
