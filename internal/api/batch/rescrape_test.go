package batch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/fscase"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

type boundaryWorkflow struct{ workflow.WorkflowInterface }
type boundaryWorkflowFactory struct {
	err   error
	calls int
}

func (f *boundaryWorkflowFactory) GetBatchWorkflow(string) (workflow.WorkflowInterface, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return &boundaryWorkflow{}, nil
}

type boundaryPersister struct{ calls int }

func (p *boundaryPersister) PersistJobByID(string) error { p.calls++; return nil }

type blockedRescrapeScraper struct {
	noPosterStubScraper
	started, release chan struct{}
}

func (s *blockedRescrapeScraper) Name() string { return "slow-scraper" }
func (s *blockedRescrapeScraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	close(s.started)
	select {
	case <-s.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	res, err := s.noPosterStubScraper.Search(ctx, id)
	res.Source = s.Name()
	return res, err
}

func rescrapeTestEnv(t *testing.T, scraper models.Scraper) (*config.Config, *core.APIDeps, *gin.Engine) {
	t.Helper()
	cfg := config.DefaultConfig(nil, nil)
	deps := createTestDeps(t, cfg, "")
	deps.CoreDeps.GetRegistry().RegisterInstance(scraper)
	return cfg, deps, newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/rescrape", rescrapeBatchMovie(testkit.GetTestRuntime(deps)))
}

func postRescrape(t *testing.T, r http.Handler, jobID, rid string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return doJSON(t, r, http.MethodPost, "/batch/"+jobID+"/results/"+rid+"/rescrape", body)
}

func TestBatchRescrapeMovies(t *testing.T) {
	seed := func(q worker.JobStoreInterface, id string) string {
		j := q.CreateJobBatch([]string{"/path/to/" + id + ".mp4"})
		addMovieResult(j, "/path/to/"+id+".mp4", id, "Test")
		return j.GetID()
	}
	for _, tt := range []struct {
		name     string
		setup    func(worker.JobStoreInterface) string
		body     any
		want     int
		validate func(*testing.T, *contracts.BulkRescrapeResponse)
	}{
		{"empty movie_ids", func(q worker.JobStoreInterface) string { return seed(q, "IPX-535") }, contracts.BulkRescrapeRequest{MovieIDs: []string{}, SelectedScrapers: []string{"r18dev"}}, 400, nil},
		{"no scrapers", func(q worker.JobStoreInterface) string { return seed(q, "IPX-535") }, contracts.BulkRescrapeRequest{MovieIDs: []string{"IPX-535"}}, 400, nil},
		{"job not found", func(worker.JobStoreInterface) string { return "nonexistent-job" }, contracts.BulkRescrapeRequest{MovieIDs: []string{"IPX-535"}, SelectedScrapers: []string{"r18dev"}}, 404, nil},
		{"invalid JSON", func(q worker.JobStoreInterface) string {
			return q.CreateJobBatch([]string{"/path/to/IPX-535.mp4"}).GetID()
		}, "{invalid-json", 400, nil},
		{"mixed", func(q worker.JobStoreInterface) string { return seed(q, "IPX-535") }, contracts.BulkRescrapeRequest{MovieIDs: []string{"IPX-535", "NONEXISTENT-999"}, SelectedScrapers: []string{"r18dev"}}, 200, func(t *testing.T, resp *contracts.BulkRescrapeResponse) {
			assert.True(t, len(resp.Results) == 2 && resp.Job != nil)
			found := false
			for _, r := range resp.Results {
				found = found || (r.MovieID == "NONEXISTENT-999" && r.Status == models.RescrapeStatusFailed)
			}
			assert.True(t, found)
		}},
		{"all missing", func(q worker.JobStoreInterface) string { return seed(q, "ABC-123") }, contracts.BulkRescrapeRequest{MovieIDs: []string{"MISSING-001", "MISSING-002"}, SelectedScrapers: []string{"r18dev"}}, 200, func(t *testing.T, resp *contracts.BulkRescrapeResponse) {
			assert.True(t, len(resp.Results) == 2 && resp.Succeeded == 0 && resp.Failed == 2)
		}},
	} {
		cfg := config.DefaultConfig(nil, nil)
		cfg.Scrapers.Priority, cfg.API.Security.AllowedDirectories = []string{"r18dev"}, []string{"/path", "/test"}
		deps := createTestDeps(t, cfg, "")
		w := doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/movies/batch-rescrape", batchRescrapeMovies(testkit.GetTestRuntime(deps))), http.MethodPost, "/batch/"+tt.setup(deps.JobStore)+"/movies/batch-rescrape", tt.body)
		assert.Equal(t, tt.want, w.Code, tt.name+": "+w.Body.String())
		if tt.validate != nil && w.Code == 200 {
			resp := mustUnmarshal[contracts.BulkRescrapeResponse](t, w)
			tt.validate(t, &resp)
		}
	}
}

func TestRescrapeRejectsPendingJobCancelledAfterAdmission(t *testing.T) {
	_, file, cfg, deps, src := writeEvidenceFixture(t, "original source")
	job := createJobWithWF(deps, cfg, []string{file})
	setJobResult(job, file, &resultstore.MovieResult{ResultID: "stable", Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: file, MovieID: "CANCEL-001"}, Movie: &models.Movie{ID: "CANCEL-001", Title: "original result"}})
	require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))
	beforeResult, _, _ := job.Results().GetFileResultByResultID("stable")
	beforeRow, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
	require.NoError(t, err)
	var admissions, releases int
	owned := *deps
	owned.JobStore = &stubJobStore{
		JobStoreInterface: deps.JobStore,
		acquireRescrape: func(id string) (worker.ControlledJob, func(), error) {
			j, rel, err := deps.JobStore.AcquireRescrapeAccess(id)
			if err != nil {
				return j, rel, err
			}
			admissions++
			j.Cancel()
			return j, func() { releases++; rel() }, nil
		},
	}
	rt := core.NewAPIRuntime(&owned)
	rt.SetConfig(cfg)
	t.Cleanup(rt.Shutdown)
	r := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/rescrape", rescrapeBatchMovie(rt))
	body := `{"selected_scrapers":["stub-no-poster"],"show_offline_evidence":true}`
	w := postRescrape(t, r, job.GetID(), "stable", body)
	require.True(t, w.Code == 409 && admissions == 1 && releases == 1 && src.calls.Load() == 0)
	require.JSONEq(t, `{"error":"Cannot rescrape cancelled job"}`, w.Body.String())
	afterResult, _, _ := job.Results().GetFileResultByResultID("stable")
	afterRow, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
	require.True(t, err == nil && rt.WaitBackgroundTasks(time.Second))
	require.Equal(t, beforeResult, afterResult)
	require.Equal(t, beforeRow, afterRow)
	require.NoError(t, deps.JobStore.DeleteJob(job.GetID()))
	w = postRescrape(t, r, job.GetID(), "stable", body)
	require.True(t, w.Code == 410 && admissions == 1 && src.calls.Load() == 0)
	require.JSONEq(t, `{"error":"Job has been deleted","skipped":true}`, w.Body.String())
}

func TestRescrapeOrchestratorContracts(t *testing.T) {
	for _, bulk := range []bool{false, true} {
		for _, missing := range []bool{false, true} {
			wf := &boundaryWorkflowFactory{err: errors.New("factory unavailable")}
			var setWF bool
			var stored worker.BatchJobInterface
			if !missing {
				stored = &stubBatchJob{setWorkflowFn: func(workflow.WorkflowInterface) { setWF = true }}
			}
			orch := NewRescrapeOrchestrator(RescrapeDeps{JobStore: &stubJobStore{job: stored}, WfFactory: wf})
			var err error
			if bulk {
				_, err = orch.BulkRescrape(context.Background(), "job", []string{"TEST-001"}, &contracts.BatchRescrapeRequest{})
			} else {
				_, err = orch.Rescrape(context.Background(), "job", "TEST-001", "file", &contracts.BatchRescrapeRequest{})
			}
			if missing {
				require.True(t, strings.Contains(err.Error(), "not found") && wf.calls == 0)
			} else {
				require.True(t, strings.Contains(err.Error(), "workflow init failed") && wf.calls == 1)
			}
			require.False(t, setWF)
		}
	}
	_, err := NewRescrapeOrchestrator(RescrapeDeps{JobStore: &stubJobStore{job: &stubBatchJob{}}, WfFactory: &boundaryWorkflowFactory{}}).Rescrape(context.Background(), "job", "TEST-001", "file", &contracts.BatchRescrapeRequest{ScalarStrategy: "invalid"})
	require.ErrorContains(t, err, "invalid merge options")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	observed := make(chan error, 1)
	job := &stubBatchJob{rescrapeFn: func(ctx context.Context, _ worker.RescrapeCmd) (*worker.RescrapeResult, error) {
		select {
		case <-ctx.Done():
			observed <- ctx.Err()
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
			err := errors.New("cancellation not propagated")
			observed <- err
			return nil, err
		}
	}}
	p := &boundaryPersister{}
	res, err := NewRescrapeOrchestrator(RescrapeDeps{JobStore: &stubJobStore{job: job}, WfFactory: &boundaryWorkflowFactory{}, Persist: p}).BulkRescrape(ctx, "job", []string{"TEST-001"}, &contracts.BatchRescrapeRequest{})
	require.NoError(t, err)
	require.ErrorIs(t, <-observed, context.Canceled)
	require.True(t, res.Failed == 1 && res.Succeeded == 0 && p.calls == 1 && strings.Contains(res.Results[0].Error, "context canceled"))
}

func TestUpdateBatchMoviePosterCrop_EdgePaths(t *testing.T) {
	chdirTemp(t)
	cfg := config.DefaultConfig(nil, nil)
	deps := createTestDeps(t, cfg, "")
	r := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-crop", updateBatchMoviePosterCrop(testkit.GetTestRuntime(deps)))
	assert.Equal(t, 404, doJSON(t, r, http.MethodPost, "/batch/job-any/movies/../bad/poster-crop", `{"x":1,"y":1,"width":10,"height":10}`).Code)
	assert.Equal(t, 400, doJSON(t, r, http.MethodPost, "/batch/missing/results/IPX-100/poster-crop", "{bad-json").Code)
	assertStatusContains(t, doJSON(t, r, http.MethodPost, "/batch/does-not-exist/results/IPX-100/poster-crop", `{"x":0,"y":0,"width":10,"height":10}`), 404, "Job not found")

	j1 := createJobWithWF(deps, cfg, []string{"/tmp/IPX-777.mp4"})
	setJobStatus(j1, models.JobStatusCompleted)
	setJobResult(j1, "/tmp/IPX-777.mp4", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/tmp/IPX-777.mp4", MovieID: "IPX-777"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "../bad"}})
	assertStatusContains(t, postCrop(t, r, j1, "IPX-777", contracts.PosterCropRequest{Width: 10, Height: 10}), 400, "invalid movie ID for poster operation")

	j2 := createJobWithWF(deps, cfg, []string{"/tmp/IPX-778.mp4"})
	setJobStatus(j2, models.JobStatusCompleted)
	addMovieResult(j2, "/tmp/IPX-778.mp4", "IPX-778", "Fallback Crop")
	writeJPEG(t, filepath.Join("data", "temp", "posters", j2.GetID(), "IPX-778.jpg"), 900, 600)
	assertStatusContains(t, postCrop(t, r, j2, "IPX-778", contracts.PosterCropRequest{X: 100, Width: 472, Height: 600}), 200, "/api/v1/temp/posters/"+j2.GetID()+"/IPX-778.jpg")

	j3 := createJobWithWF(deps, cfg, []string{"/tmp/ALT-001.mp4"})
	setJobStatus(j3, models.JobStatusCompleted)
	setJobResult(j3, "/tmp/ALT-001.mp4", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/tmp/ALT-001.mp4", MovieID: "LEGACY-001"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "ALT-001", Title: "Movie ID Fallback"}})
	writeJPEG(t, filepath.Join("data", "temp", "posters", j3.GetID(), "ALT-001-full.jpg"), 1000, 600)
	require.Equal(t, 200, postCrop(t, r, j3, "LEGACY-001", contracts.PosterCropRequest{X: 200, Width: 472, Height: 600}).Code)
	res := j3.GetStatus().Results["/tmp/ALT-001.mp4"]
	assert.True(t, res.FileMatchInfo.MovieID == "LEGACY-001" && strings.Contains(res.Movie.Poster.CroppedPosterURL, "/api/v1/temp/posters/"+j3.GetID()+"/ALT-001.jpg") && !res.Movie.Poster.ShouldCropPoster)
}

func TestRescrapeWitnessGoneTrailingAndProgressAndMultipart(t *testing.T) {
	chdirTemp(t)
	cfg := &config.Config{System: config.SystemConfig{TempDir: "data/temp"}}
	deps := createTestDeps(t, cfg, "")
	deps.CoreDeps.GetRegistry().RegisterInstance(&noPosterStubScraper{})
	jw := createJobWithWF(deps, cfg, []string{"/tmp/IPXC-9.mp4"})
	addMovieResult(jw, "/tmp/IPXC-9.mp4", "IPXC-9", "Old Title")
	dir := filepath.Join("data/temp", "posters", jw.GetID())
	require.NoError(t, deps.GetFs().MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(deps.GetFs(), filepath.Join(dir, ".promote-IPXC-9.json"), []byte("{}"), 0o644))
	rr := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/rescrape", rescrapeBatchMovie(testkit.GetTestRuntime(deps)))
	assert.Equal(t, 409, postRescrape(t, rr, jw.GetID(), "IPXC-9", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"stub-no-poster"}, ManualSearchInput: "IPXC-9"}).Code)

	cfg2, deps2, r2 := rescrapeTestEnv(t, &noPosterStubScraper{})
	jg := createJobWithWF(deps2, cfg2, []string{"/tmp/IPXG-9.mp4"})
	addMovieResult(jg, "/tmp/IPXG-9.mp4", "IPXG-9", "Old Title")
	jg.Results().SetGoneChecker(func() bool { return true })
	assertStatusContains(t, postRescrape(t, r2, jg.GetID(), "IPXG-9", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"stub-no-poster"}, ManualSearchInput: "IPXG-9"}), 410, "deleted during rescrape")

	jt := deps2.JobStore.CreateJobBatch(nil)
	setJobStatus(jt, models.JobStatusCompleted)
	rt2 := gin.New()
	g := rt2.Group("/api/v1")
	RegisterRoutes(g, g, testkit.GetTestRuntime(deps2))
	path, valid := "/api/v1/batch/"+jt.GetID()+"/results/missing/rescrape", `{"manual_search_input":"IPX-001"}`
	assert.JSONEq(t, `{"error":"invalid request body"}`, doJSON(t, rt2, http.MethodPost, path, valid+strings.Repeat(" ", 64*1024)+`{"operation_mode":`).Body.String())
	_, rel, err := deps2.JobStore.AcquireRescrapeAccess(jt.GetID())
	require.NoError(t, err)
	rel()
	w := doJSON(t, rt2, http.MethodPost, path, valid)
	require.True(t, w.Code == 404)
	require.JSONEq(t, `{"error":"Result missing not found in job"}`, w.Body.String())

	for _, tc := range []struct {
		res      *contracts.BulkRescrapeMovieResult
		id, code string
		args     map[string]any
	}{
		{nil, "IPX-535", "", nil},
		{&contracts.BulkRescrapeMovieResult{Status: models.RescrapeStatusSuccess}, "IPX-535", "SCRAPE_SUCCEEDED", map[string]any{"movie_id": "IPX-535"}},
		{&contracts.BulkRescrapeMovieResult{Status: models.RescrapeStatusSuccess}, "", "SCRAPE_SUCCEEDED", map[string]any{}},
		{&contracts.BulkRescrapeMovieResult{Status: models.RescrapeStatusFailed, Error: "boom"}, "IPX-535", "SCRAPE_FAILED", map[string]any{"movie_id": "IPX-535", "error": "boom"}},
		{&contracts.BulkRescrapeMovieResult{Status: models.RescrapeStatusFailed}, "IPX-535", "SCRAPE_FAILED", map[string]any{"movie_id": "IPX-535"}},
		{&contracts.BulkRescrapeMovieResult{Status: models.RescrapeStatusGone}, "IPX-535", "", nil},
	} {
		code, args := rescrapeProgressCode(tc.res, tc.id)
		assert.Equal(t, tc.code, code)
		assert.Equal(t, tc.args, args)
	}

	jm := createJobWithWF(deps2, cfg2, []string{"/tmp/IPX-001-A.mp4", "/tmp/IPX-001-B.mp4"})
	setJobResult(jm, "/tmp/IPX-001-A.mp4", &resultstore.MovieResult{ResultID: "IPX-001-A", FileMatchInfo: models.FileMatchInfo{Path: "/tmp/IPX-001-A.mp4", MovieID: "IPX-001"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "IPX-001", Title: "Multi-part A"}})
	setJobResult(jm, "/tmp/IPX-001-B.mp4", &resultstore.MovieResult{ResultID: "IPX-001-B", FileMatchInfo: models.FileMatchInfo{Path: "/tmp/IPX-001-B.mp4", MovieID: "IPX-001"}, Status: models.JobStatusCompleted})
	require.Equal(t, 200, postRescrape(t, r2, jm.GetID(), "IPX-001-A", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"stub-no-poster"}, ManualSearchInput: "IPX-002"}).Code)
	st := jm.GetStatus()
	assert.True(t, st.Results["/tmp/IPX-001-A.mp4"].FileMatchInfo.MovieID == "IPX-002" && st.Results["/tmp/IPX-001-B.mp4"].FileMatchInfo.MovieID == "IPX-001" && st.Results["/tmp/IPX-001-B.mp4"].Movie == nil)
}

func TestRescrapeBatchMovie_JobLifecycleAndCASAndConcurrency(t *testing.T) {
	cfg, deps, r := rescrapeTestEnv(t, &noPosterStubScraper{})
	for _, tc := range []struct {
		name, substr string
		status       models.JobStatus
		deleted      bool
		want         int
	}{
		{"running", "Cannot rescrape", models.JobStatusRunning, false, 409},
		{"organized", "Cannot rescrape", models.JobStatusOrganized, false, 409},
		{"completed", "", models.JobStatusCompleted, false, 200},
		{"failed", "Cannot rescrape", models.JobStatusFailed, false, 409},
		{"cancelled", "Cannot rescrape", models.JobStatusCancelled, false, 409},
		{"deleted cancelled", "deleted", models.JobStatusCancelled, true, 410},
		{"deleted organized", "deleted", models.JobStatusOrganized, true, 410},
	} {
		job := createJobWithWF(deps, cfg, []string{"/tmp/IPX-100.mp4"})
		addMovieResult(job, "/tmp/IPX-100.mp4", "IPX-100", "Title")
		setJobStatus(job, tc.status)
		if tc.status == models.JobStatusRunning {
			defer setJobStatus(job, models.JobStatusCompleted)
		}
		if tc.deleted {
			setJobDeleted(job, true)
		}
		w := postRescrape(t, r, job.GetID(), "IPX-100", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"stub-no-poster"}, ManualSearchInput: "IPX-100"})
		assert.Equal(t, tc.want, w.Code, tc.name)
		if tc.substr != "" {
			assert.Contains(t, w.Body.String(), tc.substr, tc.name)
		}
	}

	jc := createJobWithWF(deps, cfg, []string{"/tmp/IPX-200-A.mp4"})
	addMovieResult(jc, "/tmp/IPX-200-A.mp4", "IPX-200", "Title")
	require.NoError(t, jc.Results().SetFileResultRevision("/tmp/IPX-200-A.mp4", 5))
	require.Equal(t, 200, postRescrape(t, r, jc.GetID(), "IPX-200", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"stub-no-poster"}, ManualSearchInput: "IPX-200"}).Code)
	assert.Equal(t, uint64(6), jc.GetStatus().Results["/tmp/IPX-200-A.mp4"].Revision)

	started, release := make(chan struct{}), make(chan struct{})
	scfg, sdeps, sr := rescrapeTestEnv(t, &blockedRescrapeScraper{started: started, release: release})
	js := createJobWithWF(sdeps, scfg, []string{"/tmp/IPX-300.mp4"})
	addMovieResult(js, "/tmp/IPX-300.mp4", "IPX-300", "Title")
	var cw *httptest.ResponseRecorder
	done := make(chan struct{})
	go func() {
		defer close(done)
		cw = postRescrape(t, sr, js.GetID(), "IPX-300", `{"selected_scrapers":["slow-scraper"],"manual_search_input":"IPX-300"}`)
	}()
	waitSignal(t, started, "scraper Search")
	require.NoError(t, js.Results().SetFileResultRevision("/tmp/IPX-300.mp4", 2))
	close(release)
	<-done
	assert.Equal(t, 409, cw.Code)

	jr := createJobWithWF(deps, cfg, []string{"/tmp/IPX-300.mp4"})
	addMovieResult(jr, "/tmp/IPX-300.mp4", "IPX-300", "Original")
	var wg sync.WaitGroup
	wg.Add(2)
	for range 2 {
		go func() {
			defer wg.Done()
			postRescrape(t, r, jr.GetID(), "IPX-300", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"stub-no-poster"}, ManualSearchInput: "IPX-300"})
		}()
	}
	wg.Wait()
	res := jr.GetStatus().Results["/tmp/IPX-300.mp4"]
	require.True(t, res != nil && res.Status == models.JobStatusCompleted && res.Movie.ID == "IPX-300")
}

func TestRescrapeNormalizationValidationAndOverwriteCleanup(t *testing.T) {
	cfg, deps, r := rescrapeTestEnv(t, &noPosterStubScraper{name: "poster-gen"})
	seedOne := func(id string) (*worker.BatchJob, string) {
		fp := "/tmp/" + id + ".mp4"
		j := createJobWithWF(deps, cfg, []string{fp})
		addMovieResult(j, fp, id, "Original")
		return j, fp
	}
	j1, fp1 := seedOne("ipx-400")
	require.Equal(t, 200, postRescrape(t, r, j1.GetID(), "ipx-400", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"poster-gen"}, ManualSearchInput: "IPX-400"}).Code)
	assert.Equal(t, "IPX-400", j1.GetStatus().Results[fp1].Movie.ID)

	j2, _ := seedOne("IPX-500")
	w := postRescrape(t, r, j2.GetID(), "IPX-500", contracts.BatchRescrapeRequest{ManualSearchInput: "https://unsupported-site.com/video/12345"})
	assert.True(t, w.Code == 500 || w.Code == 422, "got %d", w.Code)

	j3, _ := seedOne("IPX-600")
	assert.Equal(t, 200, postRescrape(t, r, j3.GetID(), "IPX-600", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"poster-gen"}, ManualSearchInput: "IPX\u200B-600"}).Code)
	assertStatusContains(t, postRescrape(t, r, j3.GetID(), "IPX-600", contracts.BatchRescrapeRequest{ManualSearchInput: "   \t\n   "}), 400, "cannot be empty")

	j4, fp4 := seedOne("IPX-900")
	oldPoster := filepath.Join(cfg.System.TempDir, "posters", j4.GetID(), "IPX-900.jpg")
	writeJPEG(t, oldPoster, 900, 600)
	require.Equal(t, 200, postRescrape(t, r, j4.GetID(), "IPX-900", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"poster-gen"}, ManualSearchInput: "IPX-901"}).Code)
	assert.NoFileExists(t, oldPoster)
	assert.Equal(t, "IPX-901", j4.GetStatus().Results[fp4].FileMatchInfo.MovieID)

	if fscase.NewFSCaseCache(afero.NewMemMapFs()).IsCaseInsensitive(t.TempDir()) {
		j5, _ := seedOne("ipx-800")
		pp := filepath.Join(cfg.System.TempDir, "posters", j5.GetID(), "ipx-800.jpg")
		writeJPEG(t, pp, 900, 600)
		require.Equal(t, 200, postRescrape(t, r, j5.GetID(), "ipx-800", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"poster-gen"}, ManualSearchInput: "IPX-800"}).Code)
		assert.FileExists(t, pp)
	}
	for _, req := range []contracts.BatchRescrapeRequest{
		{SelectedScrapers: []string{"poster-gen"}, ManualSearchInput: "IPX-700"},
		{SelectedScrapers: []string{"poster-gen"}, ManualSearchInput: "IPX-700", Preset: "conservative"},
		{SelectedScrapers: []string{"poster-gen"}, ManualSearchInput: "IPX-700", ScalarStrategy: "prefer-nfo"},
		{SelectedScrapers: []string{"poster-gen"}, ManualSearchInput: "IPX-700", ArrayStrategy: "merge"},
		{SelectedScrapers: []string{"poster-gen"}, ManualSearchInput: "IPX-700", Preset: "conservative", ScalarStrategy: "prefer-nfo", ArrayStrategy: "merge"},
	} {
		j, _ := seedOne("IPX-700")
		assert.Equal(t, 200, postRescrape(t, r, j.GetID(), "IPX-700", req).Code)
	}

	jc := createJobWithWF(deps, cfg, []string{"/tmp/test-video.mp4"})
	addMovieResult(jc, "/tmp/test-video.mp4", "ABC-001", "Original Movie")
	pdir := filepath.Join(cfg.System.TempDir, "posters", jc.GetID())
	for _, id := range []string{"ABC-001", "ABC-002", "ABC-003"} {
		writeJPEG(t, filepath.Join(pdir, id+".jpg"), 900, 600)
	}
	var statuses [2]atomic.Int32
	var wg sync.WaitGroup
	for i, target := range []string{"ABC-002", "ABC-003"} {
		wg.Add(1)
		go func(idx int, mid string) {
			defer wg.Done()
			statuses[idx].Store(int32(postRescrape(t, r, jc.GetID(), "ABC-001", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"poster-gen"}, ManualSearchInput: mid}).Code))
		}(i, target)
	}
	wg.Wait()
	okCount, validCount := 0, 0
	for _, s := range []int32{statuses[0].Load(), statuses[1].Load()} {
		if s == 200 {
			okCount++
			validCount++
		} else if s == 409 || s == 404 {
			validCount++
		}
	}
	require.True(t, validCount == 2 && okCount >= 1)
	assert.Contains(t, []string{"ABC-002", "ABC-003"}, jc.GetStatus().Results["/tmp/test-video.mp4"].FileMatchInfo.MovieID)
	assert.NoFileExists(t, filepath.Join(pdir, "ABC-001.jpg"))
	entries, err := os.ReadDir(pdir)
	require.NoError(t, err)
	jpgs := 0
	for _, e := range entries {
		if !e.IsDir() && filepath.Ext(e.Name()) == ".jpg" {
			jpgs++
		}
	}
	assert.LessOrEqual(t, jpgs, 2)

	jo := createJobWithWF(deps, cfg, []string{"/tmp/test-video.mp4"})
	addMovieResult(jo, "/tmp/test-video.mp4", "ABC-001", "Original Movie")
	odir := filepath.Join(cfg.System.TempDir, "posters", jo.GetID())
	writeJPEG(t, filepath.Join(odir, "ABC-001.jpg"), 900, 600)
	writeJPEG(t, filepath.Join(odir, "ABC-002.jpg"), 900, 600)
	var done1 atomic.Bool
	var s2 atomic.Int32
	wg.Add(2)
	go func() {
		defer wg.Done()
		postRescrape(t, r, jo.GetID(), "ABC-001", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"poster-gen"}, ManualSearchInput: "ABC-002"})
		done1.Store(true)
	}()
	go func() {
		defer wg.Done()
		for !done1.Load() {
			time.Sleep(10 * time.Millisecond)
		}
		s2.Store(int32(postRescrape(t, r, jo.GetID(), "ABC-001", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"poster-gen"}, ManualSearchInput: "ABC-001"}).Code))
	}()
	wg.Wait()
	require.Equal(t, 200, int(s2.Load()))
	assert.Equal(t, "ABC-001", jo.GetStatus().Results["/tmp/test-video.mp4"].FileMatchInfo.MovieID)
	assert.NoFileExists(t, filepath.Join(odir, "ABC-001.jpg"))
	assert.NoFileExists(t, filepath.Join(odir, "ABC-002.jpg"))

	js := createJobWithWF(deps, cfg, []string{"/tmp/test-video.mp4"})
	addMovieResult(js, "/tmp/test-video.mp4", "ABC-001", "Original Movie")
	require.Equal(t, 200, postRescrape(t, r, js.GetID(), "ABC-001", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"poster-gen"}, ManualSearchInput: "ABC-002"}).Code)
	require.Equal(t, 200, postRescrape(t, r, js.GetID(), "ABC-001", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"poster-gen"}, ManualSearchInput: "ABC-003"}).Code)
	assert.Equal(t, "ABC-003", js.GetStatus().Results["/tmp/test-video.mp4"].FileMatchInfo.MovieID)
}
