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
			require.Equal(t, http.StatusServiceUnavailable, doJSON(t, newTestRouter(http.MethodPost, route.path, route.handler), http.MethodPost, route.path, route.body).Code)
		})
	}
	_, err := StartScrapeUseCase(t.Context(), rt, StartScrapeInput{ShowOfflineEvidence: true})
	require.ErrorIs(t, err, core.ErrOfflineEvidenceShuttingDown)
}

func TestOfflineEvidenceBatchAdmissionOwnsCreateJobUntilShutdownJoin(t *testing.T) {
	_, file, _, deps, source := writeEvidenceFixture(t, "fixture")
	rt := testkit.GetTestRuntime(deps)
	entered, release := registerCreateJobBarrier(t, deps.Repos.DB.DB, "evidence_create_barrier")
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
	require.True(t, w.Code == http.StatusServiceUnavailable && source.calls.Load() == 0)
	var jobs []models.Job
	require.NoError(t, deps.Repos.DB.Find(&jobs).Error)
	require.True(t, len(jobs) == 1 && jobs[0].Status == models.JobStatusCancelled)
}

func TestOfflineEvidenceAPIConvertersOwnHistoricalReport(t *testing.T) {
	report := &scrapeevidence.Report{Outcome: scrapeevidence.Available, SnapshotDigest: "historical", AdmittedAt: time.Now().UTC(), Observations: []scrapeevidence.Observation{{Source: "r18dev", SourceID: "007", Aliases: []string{"Whole alias"}}}}
	prov := &resultstore.ProvenanceData{OfflineEvidence: report}
	res := &resultstore.MovieResult{ResultID: "stable", Revision: 4, Movie: &models.Movie{ID: "TEST-001"}}
	full, slim := movieResultToResponse(res, prov), movieResultToSlimResponse(res, prov)
	full.OfflineEvidence.Observations[0].Aliases[0] = "changed"
	require.True(t, slim.OfflineEvidence.Observations[0].Aliases[0] == "Whole alias" && report.Observations[0].Aliases[0] == "Whole alias" && full.Revision == 4)
	require.True(t, movieResultToResponse(res, nil).OfflineEvidence == nil && movieResultToSlimResponse(res, nil).OfflineEvidence == nil)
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
				var job *worker.BatchJob
				job, beforeResult, before = seedEvidenceJob(t, deps, cfg, file)
				jobID = job.GetID()
				if route == "single rescrape" {
					r.POST("/batch/:id/results/:resultId/rescrape", rescrapeBatchMovie(rt))
					path = "/batch/" + jobID + "/results/stable/rescrape"
				} else {
					r.POST("/batch/:id/rescrape", batchRescrapeMovies(rt))
					path = "/batch/" + jobID + "/rescrape"
					body["movie_ids"] = []string{"EVIDENCE-001"}
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			w := doJSONCtx(t, r, ctx, http.MethodPost, path, body)
			require.True(t, w.Code == http.StatusServiceUnavailable && source.calls.Load() == 0 && rt.WaitBackgroundTasks(time.Second))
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
	job, _, before := seedEvidenceJob(t, deps, cfg, file)
	failedSaves, removeCB := registerJobSaveFail(t, deps.Repos.DB.DB, "evidence_bulk_envelope_save_failure", errors.New("fixture envelope save unavailable"))
	w := doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/rescrape", batchRescrapeMovies(rt)), http.MethodPost, "/batch/"+job.GetID()+"/rescrape", `{"movie_ids":["EVIDENCE-001"],"selected_scrapers":["stub-no-poster"],"show_offline_evidence":true}`)
	require.Equal(t, http.StatusInternalServerError, w.Code)
	require.True(t, containsAll(w.Body.String(), "bulk rescrape envelope persist failed", "fixture envelope save unavailable") && !bytes.Contains(w.Body.Bytes(), []byte(`"succeeded"`)))
	require.True(t, source.calls.Load() == 1 && failedSaves.Load() > 0)
	after, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.True(t, rt.WaitBackgroundTasks(time.Second))
	removeCB()
	require.NoError(t, deps.JobStore.DeleteJob(job.GetID()))
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !bytes.Contains([]byte(s), []byte(sub)) {
			return false
		}
	}
	return true
}

func TestOfflineEvidenceShutdownJoinsFailedCancellationSave(t *testing.T) {
	_, file, _, deps, source := writeEvidenceFixture(t, "fixture")
	rt := testkit.GetTestRuntime(deps)
	entered, release := registerCreateJobBarrier(t, deps.Repos.DB.DB, "evidence_shutdown_create_barrier")
	failedSaves, _ := registerJobSaveFail(t, deps.Repos.DB.DB, "evidence_shutdown_cancel_save_failure", errors.New("fixture cancellation save unavailable"))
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
	require.True(t, containsAll(w.Body.String(), "cancel admitted job", "fixture cancellation save unavailable") && !bytes.Contains(w.Body.Bytes(), []byte(`"job_id"`)))
	require.True(t, source.calls.Load() == 0 && failedSaves.Load() > 0)
	var jobs []models.Job
	require.NoError(t, deps.Repos.DB.Find(&jobs).Error)
	require.True(t, len(jobs) == 1 && jobs[0].Status == models.JobStatusPending)
	job, ok := deps.JobStore.GetBatchJob(jobs[0].ID)
	require.True(t, ok && job.GetStatus().Status == models.JobStatusCancelled && rt.WaitBackgroundTasks(time.Second))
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
	require.True(t, out == nil && calls.Load() == 1 && source.calls.Load() == 0 && len(deps.JobStore.ListJobs()) == 0)
	var count int64
	require.NoError(t, deps.Repos.DB.Model(&models.Job{}).Count(&count).Error)
	require.True(t, count == 0 && rt.WaitBackgroundTasks(time.Second))
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Equal(t, "owned source", string(data))
}

func TestOfflineEvidenceShutdownBetweenRescrapeAdmissions(t *testing.T) {
	for _, bulk := range []bool{false, true} {
		name := "single"
		if bulk {
			name = "bulk"
		}
		t.Run(name, func(t *testing.T) {
			_, file, cfg, deps, source := writeEvidenceFixture(t, "owned source")
			job, beforeResult, before := seedEvidenceJob(t, deps, cfg, file)
			entered, resumeCh := make(chan struct{}), make(chan struct{})
			var releases atomic.Int32
			owned := *deps
			owned.JobStore = &stubJobStore{
				JobStoreInterface: deps.JobStore,
				acquireRescrape: func(id string) (worker.ControlledJob, func(), error) {
					j, rel, err := deps.JobStore.AcquireRescrapeAccess(id)
					if err != nil {
						return j, rel, err
					}
					close(entered)
					<-resumeCh
					return j, func() { releases.Add(1); rel() }, nil
				},
			}
			rt := core.NewAPIRuntime(&owned)
			rt.SetConfig(cfg)
			served, shutdown := make(chan struct{}), make(chan struct{})
			var resumeOnce, shutdownOnce sync.Once
			resume := func() { resumeOnce.Do(func() { close(resumeCh) }) }
			startShutdown := func() { shutdownOnce.Do(func() { go func() { rt.Shutdown(); close(shutdown) }() }) }
			var writes atomic.Int32
			observe := func(tx *gorm.DB) {
				if tx.Statement.Table == "jobs" {
					writes.Add(1)
				}
			}
			const cb = "shutdown_boundary_observe_job_write"
			require.NoError(t, deps.Repos.DB.Callback().Create().Before("gorm:create").Register(cb, observe))
			require.NoError(t, deps.Repos.DB.Callback().Update().Before("gorm:update").Register(cb, observe))
			t.Cleanup(func() {
				_ = deps.Repos.DB.Callback().Create().Remove(cb)
				_ = deps.Repos.DB.Callback().Update().Remove(cb)
			})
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
			waitSignal(t, entered, "real rescrape admission")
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
			require.True(t, source.calls.Load() == 0 && writes.Load() == 0 && releases.Load() == 1 && rt.WaitBackgroundTasks(time.Second))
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
				require.True(t, requested && count == 1)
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
				waitSignal(t, shutdownDone, "outer admission")
				require.Zero(t, releases.Load())
			} else {
				require.ErrorIs(t, err, context.Canceled)
				require.Equal(t, int32(1), releases.Load())
			}
			require.True(t, out == nil && calls.Load() == 1 && rt.WaitBackgroundTasks(time.Second) && source.calls.Load() == 0 && len(deps.JobStore.ListJobs()) == 0)
			var count int64
			require.NoError(t, deps.Repos.DB.Model(&models.Job{}).Count(&count).Error)
			require.Zero(t, count)
			data, err := os.ReadFile(file)
			require.NoError(t, err)
			require.Equal(t, "owned source", string(data))
			if !shutdownBefore {
				out, err = StartScrapeUseCase(t.Context(), rt, input)
				require.NoError(t, err)
				require.True(t, out.JobID != "" && rt.WaitBackgroundTasks(5*time.Second) && source.calls.Load() > 0 && len(deps.JobStore.ListJobs()) == 1)
			}
		})
	}
}
