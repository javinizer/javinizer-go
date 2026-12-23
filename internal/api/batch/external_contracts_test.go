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

func doReq(r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func runEmptyIDScrape(t *testing.T, content, wfName string, wrap func(workflow.WorkflowInterface, *worker.BatchJobInterface) workflow.WorkflowInterface) (string, os.FileInfo, *config.Config, *core.APIDeps, worker.BatchJobInterface, resultstore.MovieResult) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, ".mp4")
	require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
	info, err := os.Stat(file)
	require.NoError(t, err)
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = filepath.Join(dir, "work")
	deps := testkit.CreateTestDeps(t, cfg, "")
	snap := testkit.GetTestRuntime(deps).Snapshot()
	wf, err := snap.BatchWorkflow(wfName)
	require.NoError(t, err)
	require.NotNil(t, snap.BatchJobFactory())
	var job worker.BatchJobInterface
	if wrap != nil {
		wf = wrap(wf, &job)
	}
	job = snap.BatchJobFactory().CreateJob([]string{file}, worker.BatchJobOptions{WF: wf})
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
	require.True(t, len(results) == 1 && results[0].Status == models.JobStatusFailed && strings.Contains(results[0].Error, "empty MovieID"))
	return file, info, cfg, deps, job, results[0]
}

func assertUnchangedFile(t *testing.T, path, content string, orig os.FileInfo) {
	t.Helper()
	cur, err := os.Stat(path)
	require.NoError(t, err)
	data, err := os.ReadFile(path)
	require.True(t, err == nil && os.SameFile(orig, cur) && string(data) == content)
}

func newBatchRouter(rt *core.APIRuntime) *gin.Engine {
	r := gin.New()
	g := r.Group("/api/v1")
	batch.RegisterRoutes(g, g, rt)
	return r
}

func TestPartialScanRuntimeRefusesApplyWithoutMutatingCompletedJob(t *testing.T) {
	source, sourceInfo, cfg, deps, job, failed := runEmptyIDScrape(t, "owned source", "partial-runtime-admission", nil)
	owned, healthy := filepath.Dir(source), testkit.GetTestRuntime(deps)
	require.Equal(t, models.JobStatusCompleted, job.GetStatus().Status)
	partialRepos := deps.Repos
	partialRepos.MovieRepo = nil
	partial := core.NewAPIRuntime(&core.APIDeps{CoreDeps: &commandutil.CoreDeps{DB: deps.CoreDeps.DB, ScraperRegistry: deps.CoreDeps.GetRegistry()}, Repos: partialRepos, JobStore: deps.JobStore})
	partial.SetConfig(cfg.Clone())
	partial.EnsureRuntime()
	t.Cleanup(func() {
		partial.Shutdown()
		partial.GetRuntime().Shutdown()
		require.True(t, partial.WaitBackgroundTasks(5*time.Second))
	})
	scanOnly, err := partial.Snapshot().ScanOnlyWorkflow()
	require.True(t, err == nil && scanOnly != nil && partial.Snapshot().BatchJobFactory() != nil)
	before := job.GetStatus()
	durableBefore, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
	require.NoError(t, err)

	rejected := doReq(newBatchRouter(partial), http.MethodPost, "/api/v1/batch/"+job.GetID()+"/update", `{"skip_nfo":true,"skip_download":true}`)
	require.Equal(t, 500, rejected.Code)
	require.JSONEq(t, `{"error":"Failed to create workflow: workflow: scraper must not be nil for full workflow"}`, rejected.Body.String())
	require.True(t, partial.WaitBackgroundTasks(time.Second))
	durableAfter, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
	require.True(t, err == nil && durableBefore.ID == durableAfter.ID)
	require.Equal(t, before, job.GetStatus())
	require.Equal(t, []resultstore.MovieResult{failed}, job.GetResults())
	require.Equal(t, durableBefore, durableAfter)
	for _, table := range []string{"movies", "batch_file_operations"} {
		var count int64
		require.True(t, deps.CoreDeps.DB.DB.Table(table).Count(&count).Error == nil && count == 0)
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
	recovered := doReq(newBatchRouter(healthy), http.MethodPost, "/api/v1/batch/"+job.GetID()+"/update", `{"skip_nfo":true,"skip_download":true}`)
	applySettled = make(chan struct{})
	var applyErr error
	go func() { applyErr = job.Wait(); close(applySettled) }()
	require.Equal(t, 200, recovered.Code, recovered.Body.String())
	select {
	case <-applySettled:
		require.NoError(t, applyErr)
	case <-time.After(10 * time.Second):
		t.Fatal("recovered apply did not settle")
	}
	require.True(t, healthy.WaitBackgroundTasks(5*time.Second) && job.GetStatus().ApplyGeneration > before.ApplyGeneration && job.GetStatus().Status == models.JobStatusCompleted)
	assertUnchangedFile(t, source, "owned source", sourceInfo)
	require.NoFileExists(t, filepath.Join(owned, ".nfo"))
}

func TestMovieEditUnavailableFactoryKeepsDurableTitleFallbackAndRecovers(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "owned-review.mp4")
	require.NoError(t, os.WriteFile(file, []byte("unchanged video"), 0o600))
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir, cfg.Matching.RegexEnabled, cfg.Matching.RegexPattern, cfg.Metadata.NFO.Format.DisplayTitle = filepath.Join(dir, "work"), true, "(unclosed[", "[<ID>] <TITLE>"
	deps := testkit.CreateTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	factory, err := rt.Snapshot().WorkflowFactory()
	require.True(t, factory == nil && strings.Contains(err.Error(), "workflow factory not available"))
	actor := models.Actress{FirstName: "Kept", LastName: "Identity", Verified: true, Origin: "user"}
	require.NoError(t, deps.Repos.ActressRepo.Create(t.Context(), &actor))
	authority, err := deps.Repos.MovieRepo.Upsert(t.Context(), &models.Movie{ContentID: "owned-fallback-content", ID: "FALL-001", Title: "Before", DisplayTitle: "[FALL-001] Before", Actresses: []models.Actress{actor}})
	require.True(t, err == nil && len(authority.Credits) == 1)
	crop := &models.CropBounds{X: 0.1, Y: 0.2, Width: 0.5, Height: 0.6, SourceAspect: 1.5}
	authority.Poster.PosterCropBounds, authority.Poster.PosterCropSourceFull = crop, true
	original := authority.Clone()
	job := deps.JobStore.CreateJobBatch([]string{file})
	job.Controller().SetJobStatus(models.JobStatusCompleted)
	const rid = "owned-fallback-result"
	job.Results().UpdateFileResult(file, &resultstore.MovieResult{ResultID: rid, Revision: 1, Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: file, MovieID: authority.ID}, Movie: authority, PersistedMovie: true})
	router, endpoint := newBatchRouter(rt), "/api/v1/batch/"+job.GetID()+"/results/"+rid

	patch := func(title string, rev uint64) contracts.MovieResponse {
		t.Helper()
		cur, _, ok := job.Results().GetFileResultByResultID(rid)
		require.True(t, ok)
		view := contracts.MovieViewFromModel(cur.Movie)
		view.Title, view.DisplayTitle, view.PosterCropBounds = title, "untrusted stale derived title", nil
		payload, _ := json.Marshal(contracts.UpdateMovieRequest{Movie: view, ExpectedResultRevision: &rev})
		var wire, movieWire map[string]json.RawMessage
		_ = json.Unmarshal(payload, &wire)
		_ = json.Unmarshal(wire["movie"], &movieWire)
		delete(movieWire, "poster_crop_bounds")
		wire["movie"], _ = json.Marshal(movieWire)
		payload, _ = json.Marshal(wire)
		w := doReq(router, http.MethodPatch, endpoint, string(payload))
		require.Equal(t, 200, w.Code, w.Body.String())
		var res contracts.MovieResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
		return res
	}
	verify := func(title, display string, res contracts.MovieResponse) uint64 {
		t.Helper()
		require.True(t, res.Movie.Title == title && res.Movie.DisplayTitle == display && res.Revision != nil)
		stored, err := deps.Repos.MovieRepo.FindByContentID(t.Context(), original.ContentID)
		require.True(t, err == nil && stored.Title == title && stored.DisplayTitle == display && stored.ContentID == original.ContentID && stored.ID == original.ID)
		require.Equal(t, original.Actresses, stored.Actresses)
		require.Equal(t, original.Credits, stored.Credits)
		cur, path, ok := job.Results().GetFileResultByResultID(rid)
		require.True(t, ok && path == file && cur.ResultID == rid && cur.Revision == *res.Revision && cur.Movie.DisplayTitle == display && cur.Movie.Poster.PosterCropSourceFull)
		require.Equal(t, crop, cur.Movie.Poster.PosterCropBounds)
		durable, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
		require.NoError(t, err)
		var env jobpersist.JobResultsEnvelope
		require.NoError(t, durable.ParseResults(&env))
		expJSON, _ := json.Marshal(cur)
		durJSON, _ := json.Marshal(env.Domain[file])
		require.JSONEq(t, string(expJSON), string(durJSON))
		data, err := os.ReadFile(file)
		require.True(t, err == nil && string(data) == "unchanged video")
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
			require.True(t, ev.Level == "warning" && strings.Contains(ev.Message, "workflow factory not available"))
			warnings++
		}
	}
	require.Equal(t, 1, warnings)
	require.NoError(t, logging.InitLogger(nil))
	valid := cfg.Clone()
	valid.Matching.RegexEnabled = false
	rt.SetConfig(valid)
	factory, err = rt.Snapshot().WorkflowFactory()
	require.True(t, err == nil && factory != nil && verify("Recovered", "[FALL-001] Recovered", patch("Recovered", rev)) > rev)
	require.True(t, cfg.Matching.RegexPattern == "(unclosed[" && cfg.Matching.RegexEnabled)
	require.Equal(t, original, authority)
}

func TestFailedRealScrapePreviewReportsMissingMovieFamily(t *testing.T) {
	file, orig, _, deps, job, failed := runEmptyIDScrape(t, "unchanged preview input", "failed-preview-family", nil)
	resolved, src, ok := job.GetFileResultByResultID(failed.ResultID)
	require.True(t, ok && src == file && failed.ResultID != "" && failed.FileMatchInfo.MovieID == "" && failed.Movie == nil && len(job.GetMovieResultsForMovieID("")) == 0)
	require.Equal(t, failed, *resolved)
	before := job.GetStatus()
	movie, files, resolveErr := batch.ResolvePreviewData(t.Context(), deps, job.GetID(), failed.ResultID, contracts.OrganizePreviewRequest{})
	require.True(t, movie == nil && files == nil && resolveErr != nil && resolveErr.Status == 404 && resolveErr.Error() == "Movie  not found in job")
	r := newBatchRouter(testkit.GetTestRuntime(deps))
	for _, tc := range []struct{ id, want string }{{failed.ResultID, `{"error":"Movie  not found in job"}`}, {"unknown-result", `{"error":"Result unknown-result not found in job"}`}} {
		w := doReq(r, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/results/"+tc.id+"/preview", `{"operation_mode":"metadata-artwork"}`)
		require.Equal(t, 404, w.Code, w.Body.String())
		require.JSONEq(t, tc.want, w.Body.String())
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
	require.True(t, len(running.results) == 1 && running.results[0].Status == models.JobStatusRunning && running.results[0].ResultID != "" && running.indexed)
	require.True(t, failed.FileMatchInfo.MovieID == "" && failed.ResultID == running.results[0].ResultID && failed.Revision > running.results[0].Revision)
	assertUnchangedFile(t, file, "unchanged input", orig)
	resolved, path, ok := job.GetFileResultByResultID(failed.ResultID)
	require.True(t, ok && path == file)
	require.Equal(t, failed, *resolved)
}
