package batch_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/batch"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

func runEmptyIDScrape(t *testing.T, content, wfName string, wrap func(workflow.WorkflowInterface, *worker.BatchJobInterface) workflow.WorkflowInterface) (string, os.FileInfo, *config.Config, *core.APIDeps, worker.BatchJobInterface, resultstore.MovieResult) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, ".mp4")
	require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
	f, err := os.Open(file)
	require.NoError(t, err)
	info, statErr := f.Stat()
	require.NoError(t, statErr)
	require.NoError(t, f.Close())
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = filepath.Join(dir, "work")
	deps := testkit.CreateTestDeps(t, cfg, "")
	snap := testkit.GetTestRuntime(deps).Snapshot()
	wf, err := snap.BatchWorkflow(wfName)
	require.NoError(t, err)
	factory := snap.BatchJobFactory()
	require.NotNil(t, factory)
	var job worker.BatchJobInterface
	if wrap != nil {
		wf = wrap(wf, &job)
	}
	job = factory.CreateJob([]string{file}, worker.BatchJobOptions{WF: wf})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	require.NoError(t, job.StartScrape(ctx, []string{file}, worker.ScrapePhaseConfig{}))
	settled := make(chan struct{})
	var scrapeErr error
	go func() { scrapeErr = job.Wait(); close(settled) }()
	t.Cleanup(func() { cancel(); <-settled })
	select {
	case <-settled:
		require.NoError(t, scrapeErr)
	case <-ctx.Done():
		t.Fatal("real scrape did not settle")
	}
	results := job.GetResults()
	require.Len(t, results, 1)
	require.Equal(t, models.JobStatusFailed, results[0].Status)
	require.Contains(t, results[0].Error, "empty MovieID")
	return file, info, cfg, deps, job, results[0]
}

func assertUnchangedFile(t *testing.T, path, content string, orig os.FileInfo) {
	t.Helper()
	cur, err := os.Stat(path)
	require.NoError(t, err)
	require.True(t, os.SameFile(orig, cur))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, content, string(data))
}

func TestPartialScanRuntimeRefusesApplyWithoutMutatingCompletedJob(t *testing.T) {
	source, sourceInfo, cfg, deps, job, failed := runEmptyIDScrape(t, "owned source", "partial-runtime-admission", nil)
	owned := filepath.Dir(source)
	healthy := testkit.GetTestRuntime(deps)
	require.Equal(t, models.JobStatusCompleted, job.GetStatus().Status)
	results := []resultstore.MovieResult{failed}

	partialRepos := deps.Repos
	partialRepos.MovieRepo = nil
	partial := core.NewAPIRuntime(&core.APIDeps{
		CoreDeps: &commandutil.CoreDeps{DB: deps.CoreDeps.DB, ScraperRegistry: deps.CoreDeps.GetRegistry()},
		Repos:    partialRepos, JobStore: deps.JobStore,
	})
	partial.SetConfig(cfg.Clone())
	partial.EnsureRuntime()
	t.Cleanup(func() {
		partial.Shutdown()
		partial.GetRuntime().Shutdown()
		require.True(t, partial.WaitBackgroundTasks(5*time.Second))
	})
	scanOnly, err := partial.Snapshot().ScanOnlyWorkflow()
	require.NoError(t, err)
	require.NotNil(t, scanOnly)
	require.NotNil(t, partial.Snapshot().BatchJobFactory())
	before := job.GetStatus()
	durableBefore, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
	require.NoError(t, err)

	reqApply := func(rt *core.APIRuntime) *httptest.ResponseRecorder {
		t.Helper()
		r := gin.New()
		batch.RegisterRoutes(r.Group("/api/v1"), rt)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/batch/"+job.GetID()+"/update", strings.NewReader(`{"skip_nfo":true,"skip_download":true}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	rejected := reqApply(partial)
	require.Equal(t, http.StatusInternalServerError, rejected.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rejected.Body.Bytes(), &body))
	require.Equal(t, map[string]any{"error": "Failed to create workflow: workflow: scraper must not be nil for full workflow"}, body)
	require.True(t, partial.WaitBackgroundTasks(time.Second))
	require.Equal(t, before, job.GetStatus())
	require.Equal(t, results, job.GetResults())
	durableAfter, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
	require.NoError(t, err)
	require.Equal(t, durableBefore, durableAfter)
	for _, table := range []string{"movies", "batch_file_operations"} {
		var count int64
		require.NoError(t, deps.CoreDeps.DB.DB.Table(table).Count(&count).Error)
		require.Zero(t, count)
	}
	assertUnchangedFile(t, source, "owned source", sourceInfo)
	require.NoFileExists(t, filepath.Join(owned, ".nfo"))

	var applySettled chan struct{}
	t.Cleanup(func() {
		healthy.Shutdown()
		if applySettled != nil {
			<-applySettled
		} else {
			_ = job.Wait()
		}
		require.True(t, healthy.WaitBackgroundTasks(5*time.Second))
	})
	recovered := reqApply(healthy)
	applySettled = make(chan struct{})
	var applyErr error
	go func() { applyErr = job.Wait(); close(applySettled) }()
	require.Equal(t, http.StatusOK, recovered.Code, recovered.Body.String())
	select {
	case <-applySettled:
		require.NoError(t, applyErr)
	case <-time.After(10 * time.Second):
		t.Fatal("recovered apply did not settle")
	}
	require.True(t, healthy.WaitBackgroundTasks(5*time.Second))
	require.Greater(t, job.GetStatus().ApplyGeneration, before.ApplyGeneration)
	require.Equal(t, models.JobStatusCompleted, job.GetStatus().Status)
	assertUnchangedFile(t, source, "owned source", sourceInfo)
	require.NoFileExists(t, filepath.Join(owned, ".nfo"))
}

func TestMovieEditUnavailableFactoryKeepsDurableTitleFallbackAndRecovers(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "owned-review.mp4")
	require.NoError(t, os.WriteFile(file, []byte("unchanged video"), 0o600))
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = filepath.Join(dir, "work")
	cfg.Matching.RegexEnabled, cfg.Matching.RegexPattern = true, "(unclosed["
	cfg.Metadata.NFO.Format.DisplayTitle = "[<ID>] <TITLE>"
	deps := testkit.CreateTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	factory, err := rt.Snapshot().WorkflowFactory()
	require.ErrorContains(t, err, "workflow factory not available")
	require.Nil(t, factory)
	actor := models.Actress{FirstName: "Kept", LastName: "Identity", Verified: true, Origin: "user"}
	require.NoError(t, deps.Repos.ActressRepo.Create(t.Context(), &actor))
	authority, err := deps.Repos.MovieRepo.Upsert(t.Context(), &models.Movie{ContentID: "owned-fallback-content", ID: "FALL-001", Title: "Before", DisplayTitle: "[FALL-001] Before", Actresses: []models.Actress{actor}})
	require.NoError(t, err)
	require.Len(t, authority.Credits, 1)
	crop := &models.CropBounds{X: 0.1, Y: 0.2, Width: 0.5, Height: 0.6, SourceAspect: 1.5}
	authority.Poster.PosterCropBounds, authority.Poster.PosterCropSourceFull = crop, true
	original := authority.Clone()
	job := deps.JobStore.CreateJobBatch([]string{file})
	job.Controller().SetJobStatus(models.JobStatusCompleted)
	const rid = "owned-fallback-result"
	job.Results().UpdateFileResult(file, &resultstore.MovieResult{ResultID: rid, Revision: 1, Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: file, MovieID: authority.ID}, Movie: authority, PersistedMovie: true})
	router := gin.New()
	batch.RegisterRoutes(router.Group("/api/v1"), rt)
	endpoint := "/api/v1/batch/" + job.GetID() + "/results/" + rid

	patch := func(title string, rev uint64) contracts.MovieResponse {
		t.Helper()
		cur, _, ok := job.Results().GetFileResultByResultID(rid)
		require.True(t, ok)
		view := contracts.MovieViewFromModel(cur.Movie)
		view.Title, view.DisplayTitle, view.PosterCropBounds = title, "untrusted stale derived title", nil
		payload, err := json.Marshal(contracts.UpdateMovieRequest{Movie: view, ExpectedResultRevision: &rev})
		require.NoError(t, err)
		var wire, movieWire map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(payload, &wire))
		require.NoError(t, json.Unmarshal(wire["movie"], &movieWire))
		delete(movieWire, "poster_crop_bounds")
		wire["movie"], err = json.Marshal(movieWire)
		require.NoError(t, err)
		payload, err = json.Marshal(wire)
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPatch, endpoint, bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var res contracts.MovieResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
		return res
	}
	verify := func(title, display string, res contracts.MovieResponse) uint64 {
		t.Helper()
		require.Equal(t, title, res.Movie.Title)
		require.Equal(t, display, res.Movie.DisplayTitle)
		require.NotNil(t, res.Revision)
		stored, err := deps.Repos.MovieRepo.FindByContentID(t.Context(), original.ContentID)
		require.NoError(t, err)
		require.Equal(t, title, stored.Title)
		require.Equal(t, display, stored.DisplayTitle)
		require.Equal(t, original.ContentID, stored.ContentID)
		require.Equal(t, original.ID, stored.ID)
		require.Equal(t, original.Actresses, stored.Actresses)
		require.Equal(t, original.Credits, stored.Credits)
		cur, path, ok := job.Results().GetFileResultByResultID(rid)
		require.True(t, ok)
		require.Equal(t, file, path)
		require.Equal(t, rid, cur.ResultID)
		require.Equal(t, *res.Revision, cur.Revision)
		require.Equal(t, display, cur.Movie.DisplayTitle)
		require.Equal(t, crop, cur.Movie.Poster.PosterCropBounds)
		require.True(t, cur.Movie.Poster.PosterCropSourceFull)
		durable, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
		require.NoError(t, err)
		var env jobpersist.JobResultsEnvelope
		require.NoError(t, durable.ParseResults(&env))
		require.Contains(t, env.Domain, file)
		expJSON, err := json.Marshal(cur)
		require.NoError(t, err)
		durJSON, err := json.Marshal(env.Domain[file])
		require.NoError(t, err)
		require.JSONEq(t, string(expJSON), string(durJSON))
		data, err := os.ReadFile(file)
		require.NoError(t, err)
		require.Equal(t, "unchanged video", string(data))
		return *res.Revision
	}

	logPath := filepath.Join(dir, "fallback.jsonl")
	require.NoError(t, logging.InitLogger(&logging.Config{Level: "warn", Format: "json", Output: logPath}))
	t.Cleanup(func() { logging.CloseLogger(); require.NoError(t, logging.InitLogger(nil)) })
	rev := verify("Edited while unavailable", "Edited while unavailable", patch("Edited while unavailable", 1))
	require.Greater(t, rev, uint64(1))
	logging.CloseLogger()
	data, err := os.ReadFile(logPath)
	require.NoError(t, err)
	warnings := 0
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var ev struct {
			Level   string `json:"level"`
			Message string `json:"msg"`
		}
		require.NoError(t, json.Unmarshal([]byte(line), &ev))
		if strings.HasPrefix(ev.Message, "Failed to create workflow for display-title re-derive on save:") {
			require.Equal(t, "warning", ev.Level)
			require.Contains(t, ev.Message, "workflow factory not available")
			warnings++
		}
	}
	require.Equal(t, 1, warnings)
	require.NoError(t, logging.InitLogger(nil))
	valid := cfg.Clone()
	valid.Matching.RegexEnabled = false
	rt.SetConfig(valid)
	factory, err = rt.Snapshot().WorkflowFactory()
	require.NoError(t, err)
	require.NotNil(t, factory)
	require.Greater(t, verify("Recovered", "[FALL-001] Recovered", patch("Recovered", rev)), rev)
	require.Equal(t, "(unclosed[", cfg.Matching.RegexPattern)
	require.True(t, cfg.Matching.RegexEnabled)
	require.Equal(t, original, authority)
}

func TestFailedRealScrapePreviewReportsMissingMovieFamily(t *testing.T) {
	file, orig, _, deps, job, failed := runEmptyIDScrape(t, "unchanged preview input", "failed-preview-family", nil)
	require.NotEmpty(t, failed.ResultID)
	require.Empty(t, failed.FileMatchInfo.MovieID)
	require.Nil(t, failed.Movie)
	resolved, src, ok := job.GetFileResultByResultID(failed.ResultID)
	require.True(t, ok)
	require.Equal(t, file, src)
	require.Equal(t, failed, *resolved)
	require.Empty(t, job.GetMovieResultsForMovieID(""))
	before := job.GetStatus()
	movie, files, resolveErr := batch.ResolvePreviewData(t.Context(), deps, job.GetID(), failed.ResultID, contracts.OrganizePreviewRequest{})
	require.Nil(t, movie)
	require.Nil(t, files)
	require.NotNil(t, resolveErr)
	require.Equal(t, http.StatusNotFound, resolveErr.Status)
	require.Equal(t, "Movie  not found in job", resolveErr.Error())
	r := gin.New()
	batch.RegisterRoutes(r.Group("/api/v1"), testkit.GetTestRuntime(deps))
	for _, tc := range []struct{ id, want string }{{failed.ResultID, "Movie  not found in job"}, {"unknown-result", "Result unknown-result not found in job"}} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/batch/"+job.GetID()+"/results/"+tc.id+"/preview", strings.NewReader(`{"operation_mode":"metadata-artwork"}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
		var body map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		require.Equal(t, map[string]any{"error": tc.want}, body)
	}
	require.Equal(t, before, job.GetStatus())
	require.Equal(t, []resultstore.MovieResult{failed}, job.GetResults())
	assertUnchangedFile(t, file, "unchanged preview input", orig)
}

type observeRunningResultWorkflow struct {
	workflow.WorkflowInterface
	observe func()
}

func (w *observeRunningResultWorkflow) Scrape(ctx context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	w.observe()
	return w.WorkflowInterface.Scrape(ctx, cmd)
}

func TestFailedRealScrapeKeepsPublishedResultIDResolvable(t *testing.T) {
	type observed struct {
		results []resultstore.MovieResult
		indexed bool
	}
	obs := make(chan observed, 1)
	file, orig, _, _, job, failed := runEmptyIDScrape(t, "unchanged input", "failed-result-identity", func(wf workflow.WorkflowInterface, jp *worker.BatchJobInterface) workflow.WorkflowInterface {
		return &observeRunningResultWorkflow{WorkflowInterface: wf, observe: func() {
			rs := (*jp).GetResults()
			idx := false
			if len(rs) == 1 {
				_, _, idx = (*jp).GetFileResultByResultID(rs[0].ResultID)
			}
			obs <- observed{rs, idx}
		}}
	})
	var running observed
	select {
	case running = <-obs:
	default:
		t.Fatal("real workflow was never entered")
	}
	require.Len(t, running.results, 1)
	require.Equal(t, models.JobStatusRunning, running.results[0].Status)
	require.NotEmpty(t, running.results[0].ResultID)
	require.True(t, running.indexed)
	require.Empty(t, failed.FileMatchInfo.MovieID)
	require.Equal(t, running.results[0].ResultID, failed.ResultID)
	require.Greater(t, failed.Revision, running.results[0].Revision)
	assertUnchangedFile(t, file, "unchanged input", orig)
	resolved, path, ok := job.GetFileResultByResultID(failed.ResultID)
	require.True(t, ok)
	require.Equal(t, file, path)
	require.Equal(t, failed, *resolved)
}
