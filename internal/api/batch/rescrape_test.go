package batch

import (
	"context"
	"errors"
	"fmt"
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

type cancelAfterRescrapeAdmissionStore struct {
	worker.JobStoreInterface
	admissions, releases int
}

func (s *cancelAfterRescrapeAdmissionStore) AcquireRescrapeAccess(id string) (worker.ControlledJob, func(), error) {
	job, rel, err := s.JobStoreInterface.AcquireRescrapeAccess(id)
	if err != nil {
		return job, rel, err
	}
	s.admissions++
	job.Cancel()
	return job, func() { s.releases++; rel() }, nil
}

type boundaryJobStore struct {
	worker.JobStoreInterface
	job worker.BatchJobInterface
}

func (s boundaryJobStore) GetBatchJob(string) (worker.BatchJobInterface, bool) {
	return s.job, s.job != nil
}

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

type boundaryJob struct {
	worker.BatchJobInterface
	setWorkflow bool
	run         func(context.Context, worker.RescrapeCmd) (*worker.RescrapeResult, error)
}

func (j *boundaryJob) SetWorkflow(workflow.WorkflowInterface) { j.setWorkflow = true }
func (j *boundaryJob) Rescrape(ctx context.Context, cmd worker.RescrapeCmd) (*worker.RescrapeResult, error) {
	return j.run(ctx, cmd)
}
func (j *boundaryJob) RescrapeDeferred(ctx context.Context, _ string, cmd worker.RescrapeCmd) (*worker.RescrapeResult, error) {
	return j.run(ctx, cmd)
}
func (j *boundaryJob) FinalizeRescrapes(string) {}
func (j *boundaryJob) GetStatus() *worker.BatchJobStatus {
	return &worker.BatchJobStatus{Status: models.JobStatusCompleted}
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

type posterGeneratingStubScraper struct {
	noPosterStubScraper
	tempDir string
}

func (s *posterGeneratingStubScraper) Name() string { return "poster-gen" }
func (s *posterGeneratingStubScraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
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

func TestBatchRescrapeMovies(t *testing.T) {
	tests := []struct {
		name     string
		setup    func(worker.JobStoreInterface) string
		body     any
		want     int
		validate func(*testing.T, *contracts.BulkRescrapeResponse)
	}{
		{"empty movie_ids", func(q worker.JobStoreInterface) string {
			j := q.CreateJobBatch([]string{"/path/to/IPX-535.mp4"})
			addMovieResult(j, "/path/to/IPX-535.mp4", "IPX-535", "Test")
			return j.GetID()
		}, contracts.BulkRescrapeRequest{MovieIDs: []string{}, SelectedScrapers: []string{"r18dev"}}, 400, nil},
		{"no scrapers", func(q worker.JobStoreInterface) string {
			j := q.CreateJobBatch([]string{"/path/to/IPX-535.mp4"})
			addMovieResult(j, "/path/to/IPX-535.mp4", "IPX-535", "Test")
			return j.GetID()
		}, contracts.BulkRescrapeRequest{MovieIDs: []string{"IPX-535"}}, 400, nil},
		{"job not found", func(worker.JobStoreInterface) string { return "nonexistent-job" }, contracts.BulkRescrapeRequest{MovieIDs: []string{"IPX-535"}, SelectedScrapers: []string{"r18dev"}}, 404, nil},
		{"invalid JSON", func(q worker.JobStoreInterface) string {
			return q.CreateJobBatch([]string{"/path/to/IPX-535.mp4"}).GetID()
		}, "{invalid-json", 400, nil},
		{"mixed found and missing", func(q worker.JobStoreInterface) string {
			j := q.CreateJobBatch([]string{"/path/to/IPX-535.mp4"})
			addMovieResult(j, "/path/to/IPX-535.mp4", "IPX-535", "Test")
			return j.GetID()
		}, contracts.BulkRescrapeRequest{MovieIDs: []string{"IPX-535", "NONEXISTENT-999"}, SelectedScrapers: []string{"r18dev"}}, 200, func(t *testing.T, resp *contracts.BulkRescrapeResponse) {
			assert.Len(t, resp.Results, 2)
			assert.NotNil(t, resp.Job)
			found := false
			for _, r := range resp.Results {
				found = found || (r.MovieID == "NONEXISTENT-999" && r.Status == models.RescrapeStatusFailed)
			}
			assert.True(t, found)
		}},
		{"all missing returns 200 failed", func(q worker.JobStoreInterface) string {
			j := q.CreateJobBatch([]string{"/path/to/ABC-123.mp4"})
			addMovieResult(j, "/path/to/ABC-123.mp4", "ABC-123", "Test")
			return j.GetID()
		}, contracts.BulkRescrapeRequest{MovieIDs: []string{"MISSING-001", "MISSING-002"}, SelectedScrapers: []string{"r18dev"}}, 200, func(t *testing.T, resp *contracts.BulkRescrapeResponse) {
			assert.Len(t, resp.Results, 2)
			assert.Zero(t, resp.Succeeded)
			assert.Equal(t, 2, resp.Failed)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.DefaultConfig(nil, nil)
			cfg.Scrapers.Priority = []string{"r18dev"}
			cfg.API.Security.AllowedDirectories = []string{"/path", "/test"}
			deps := createTestDeps(t, cfg, "")
			w := doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/movies/batch-rescrape", batchRescrapeMovies(testkit.GetTestRuntime(deps))), http.MethodPost, "/batch/"+tt.setup(deps.JobStore)+"/movies/batch-rescrape", tt.body)
			assert.Equal(t, tt.want, w.Code, w.Body.String())
			if tt.validate != nil && w.Code == 200 {
				resp := mustUnmarshal[contracts.BulkRescrapeResponse](t, w)
				tt.validate(t, &resp)
			}
		})
	}
}

func TestRescrapeRejectsPendingJobCancelledAfterAdmission(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "CANCEL-001.mp4")
	require.NoError(t, os.WriteFile(file, []byte("original source"), 0o600))
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = t.TempDir()
	cfg.API.Security.AllowedDirectories = []string{dir}
	cfg.Scrapers.Priority = []string{"stub-no-poster"}
	deps := createTestDeps(t, cfg, "")
	src := &evidenceBatchSource{}
	deps.CoreDeps.GetRegistry().RegisterInstance(src)
	job := createJobWithWF(deps, cfg, []string{file})
	setJobResult(job, file, &resultstore.MovieResult{ResultID: "stable", Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: file, MovieID: "CANCEL-001"}, Movie: &models.Movie{ID: "CANCEL-001", Title: "original result"}})
	require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))
	beforeResult, _, _ := job.Results().GetFileResultByResultID("stable")
	beforeRow, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
	require.NoError(t, err)
	store := &cancelAfterRescrapeAdmissionStore{JobStoreInterface: deps.JobStore}
	owned := *deps
	owned.JobStore = store
	rt := core.NewAPIRuntime(&owned)
	rt.SetConfig(cfg)
	t.Cleanup(rt.Shutdown)
	r := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/rescrape", rescrapeBatchMovie(rt))
	w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/stable/rescrape", `{"selected_scrapers":["stub-no-poster"],"show_offline_evidence":true}`)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.JSONEq(t, `{"error":"Cannot rescrape cancelled job"}`, w.Body.String())
	require.Equal(t, 1, store.admissions)
	require.Equal(t, 1, store.releases)
	require.Zero(t, src.calls.Load())
	afterResult, _, _ := job.Results().GetFileResultByResultID("stable")
	require.Equal(t, beforeResult, afterResult)
	afterRow, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
	require.NoError(t, err)
	require.Equal(t, beforeRow, afterRow)
	require.True(t, rt.WaitBackgroundTasks(time.Second))
	require.NoError(t, deps.JobStore.DeleteJob(job.GetID()))
	w = doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/stable/rescrape", `{"selected_scrapers":["stub-no-poster"],"show_offline_evidence":true}`)
	require.Equal(t, http.StatusGone, w.Code, w.Body.String())
	require.JSONEq(t, `{"error":"Job has been deleted","skipped":true}`, w.Body.String())
	require.Equal(t, 1, store.admissions)
	require.Zero(t, src.calls.Load())
}

func TestRescrapeOrchestratorContracts(t *testing.T) {
	for _, bulk := range []bool{false, true} {
		for _, missing := range []bool{false, true} {
			name := fmt.Sprintf("bulk=%v/missing=%v", bulk, missing)
			t.Run(name, func(t *testing.T) {
				wf := &boundaryWorkflowFactory{err: errors.New("factory unavailable")}
				job := &boundaryJob{}
				var stored worker.BatchJobInterface = job
				if missing {
					stored = nil
				}
				orch := NewRescrapeOrchestrator(RescrapeDeps{JobStore: boundaryJobStore{job: stored}, WfFactory: wf})
				var err error
				if bulk {
					res, e := orch.BulkRescrape(context.Background(), "job", []string{"TEST-001"}, &contracts.BatchRescrapeRequest{})
					require.Nil(t, res)
					err = e
				} else {
					res, e := orch.Rescrape(context.Background(), "job", "TEST-001", "file", &contracts.BatchRescrapeRequest{})
					require.Nil(t, res)
					err = e
				}
				if missing {
					require.ErrorContains(t, err, "not found")
					require.Zero(t, wf.calls)
				} else {
					require.ErrorContains(t, err, "workflow init failed")
					require.Equal(t, 1, wf.calls)
				}
				require.False(t, job.setWorkflow)
			})
		}
	}
	t.Run("invalid merge options", func(t *testing.T) {
		orch := NewRescrapeOrchestrator(RescrapeDeps{JobStore: boundaryJobStore{job: &boundaryJob{}}, WfFactory: &boundaryWorkflowFactory{}})
		res, err := orch.Rescrape(context.Background(), "job", "TEST-001", "file", &contracts.BatchRescrapeRequest{ScalarStrategy: "invalid"})
		require.Nil(t, res)
		require.ErrorContains(t, err, "invalid merge options")
	})
	t.Run("bulk propagates cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		observed := make(chan error, 1)
		job := &boundaryJob{run: func(ctx context.Context, _ worker.RescrapeCmd) (*worker.RescrapeResult, error) {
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
		res, err := NewRescrapeOrchestrator(RescrapeDeps{JobStore: boundaryJobStore{job: job}, WfFactory: &boundaryWorkflowFactory{}, Persist: p}).BulkRescrape(ctx, "job", []string{"TEST-001"}, &contracts.BatchRescrapeRequest{})
		require.NoError(t, err)
		require.ErrorIs(t, <-observed, context.Canceled)
		require.Equal(t, 1, res.Failed)
		require.Zero(t, res.Succeeded)
		require.Equal(t, 1, p.calls)
		require.Contains(t, res.Results[0].Error, "context canceled")
	})
}

func TestUpdateBatchMoviePosterCrop_EdgePaths(t *testing.T) {
	chdirTemp(t)
	cfg := config.DefaultConfig(nil, nil)
	deps := createTestDeps(t, cfg, "")
	r := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-crop", updateBatchMoviePosterCrop(testkit.GetTestRuntime(deps)))

	t.Run("invalid id path", func(t *testing.T) {
		assert.Equal(t, 404, doJSON(t, r, http.MethodPost, "/batch/job-any/movies/../bad/poster-crop", `{"x":1,"y":1,"width":10,"height":10}`).Code)
	})
	t.Run("invalid body", func(t *testing.T) {
		assert.Equal(t, 400, doJSON(t, r, http.MethodPost, "/batch/missing/results/IPX-100/poster-crop", "{bad-json").Code)
	})
	t.Run("job not found", func(t *testing.T) {
		w := doJSON(t, r, http.MethodPost, "/batch/does-not-exist/results/IPX-100/poster-crop", `{"x":0,"y":0,"width":10,"height":10}`)
		assert.Equal(t, 404, w.Code)
		assert.Contains(t, w.Body.String(), "Job not found")
	})
	t.Run("invalid poster id from movie", func(t *testing.T) {
		job := createJobWithWF(deps, cfg, []string{"/tmp/IPX-777.mp4"})
		setJobStatus(job, models.JobStatusCompleted)
		setJobResult(job, "/tmp/IPX-777.mp4", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/tmp/IPX-777.mp4", MovieID: "IPX-777"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "../bad"}})
		w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/IPX-777/poster-crop", `{"x":0,"y":0,"width":10,"height":10}`)
		assert.Equal(t, 400, w.Code)
		assert.Contains(t, w.Body.String(), "invalid movie ID for poster operation")
	})
	t.Run("fallback to cropped image", func(t *testing.T) {
		job := createJobWithWF(deps, cfg, []string{"/tmp/IPX-778.mp4"})
		setJobStatus(job, models.JobStatusCompleted)
		addMovieResult(job, "/tmp/IPX-778.mp4", "IPX-778", "Fallback Crop")
		writeJPEG(t, filepath.Join("data", "temp", "posters", job.GetID(), "IPX-778.jpg"), 900, 600)
		w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/IPX-778/poster-crop", `{"x":100,"y":0,"width":472,"height":600}`)
		require.Equal(t, 200, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), "/api/v1/temp/posters/"+job.GetID()+"/IPX-778.jpg")
	})
	t.Run("lookup fallback by movie id", func(t *testing.T) {
		job := createJobWithWF(deps, cfg, []string{"/tmp/ALT-001.mp4"})
		setJobStatus(job, models.JobStatusCompleted)
		setJobResult(job, "/tmp/ALT-001.mp4", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/tmp/ALT-001.mp4", MovieID: "LEGACY-001"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "ALT-001", Title: "Movie ID Fallback"}})
		writeJPEG(t, filepath.Join("data", "temp", "posters", job.GetID(), "ALT-001-full.jpg"), 1000, 600)
		w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/LEGACY-001/poster-crop", `{"x":200,"y":0,"width":472,"height":600}`)
		require.Equal(t, 200, w.Code, w.Body.String())
		res := job.GetStatus().Results["/tmp/ALT-001.mp4"]
		assert.Equal(t, "LEGACY-001", res.FileMatchInfo.MovieID)
		assert.Contains(t, res.Movie.Poster.CroppedPosterURL, "/api/v1/temp/posters/"+job.GetID()+"/ALT-001.jpg")
		assert.False(t, res.Movie.Poster.ShouldCropPoster)
	})
}

func TestRescrapeBatchMovie_WitnessAndGoneAndTrailingPayload(t *testing.T) {
	t.Run("witness fence is 409", func(t *testing.T) {
		chdirTemp(t)
		cfg := &config.Config{System: config.SystemConfig{TempDir: "data/temp"}}
		deps := createTestDeps(t, cfg, "")
		deps.CoreDeps.GetRegistry().RegisterInstance(&noPosterStubScraper{})
		job := createJobWithWF(deps, cfg, []string{"/tmp/IPXC-9.mp4"})
		addMovieResult(job, "/tmp/IPXC-9.mp4", "IPXC-9", "Old Title")
		dir := filepath.Join("data/temp", "posters", job.GetID())
		require.NoError(t, deps.GetFs().MkdirAll(dir, 0o755))
		require.NoError(t, afero.WriteFile(deps.GetFs(), filepath.Join(dir, ".promote-IPXC-9.json"), []byte("{}"), 0o644))
		r := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/rescrape", rescrapeBatchMovie(testkit.GetTestRuntime(deps)))
		w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/IPXC-9/rescrape", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"stub-no-poster"}, ManualSearchInput: "IPXC-9"})
		assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	})
	t.Run("gone mid rescrape is 410", func(t *testing.T) {
		cfg, _, r := rescrapeTestEnv(t, &noPosterStubScraper{})
		deps := createTestDeps(t, cfg, "")
		deps.CoreDeps.GetRegistry().RegisterInstance(&noPosterStubScraper{})
		_ = r
		r = newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/rescrape", rescrapeBatchMovie(testkit.GetTestRuntime(deps)))
		job := createJobWithWF(deps, cfg, []string{"/tmp/IPXG-9.mp4"})
		addMovieResult(job, "/tmp/IPXG-9.mp4", "IPXG-9", "Old Title")
		job.Results().SetGoneChecker(func() bool { return true })
		w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/IPXG-9/rescrape", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"stub-no-poster"}, ManualSearchInput: "IPXG-9"})
		assert.Equal(t, http.StatusGone, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), "deleted during rescrape")
	})
	t.Run("rejects malformed trailing payload and releases admission", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		cfg.System.TempDir = t.TempDir()
		deps := createTestDeps(t, cfg, "")
		job := deps.JobStore.CreateJobBatch(nil)
		setJobStatus(job, models.JobStatusCompleted)
		r := gin.New()
		RegisterRoutes(r.Group("/api/v1"), testkit.GetTestRuntime(deps))
		path := "/api/v1/batch/" + job.GetID() + "/results/missing/rescrape"
		valid := `{"manual_search_input":"IPX-001"}`
		w := doJSON(t, r, http.MethodPost, path, valid+strings.Repeat(" ", 64*1024)+`{"operation_mode":`)
		require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
		require.JSONEq(t, `{"error":"invalid request body"}`, w.Body.String())
		_, rel, err := deps.JobStore.AcquireRescrapeAccess(job.GetID())
		require.NoError(t, err)
		rel()
		w = doJSON(t, r, http.MethodPost, path, valid)
		require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
		require.JSONEq(t, `{"error":"Result missing not found in job"}`, w.Body.String())
	})
}

func TestRescrapeProgressCode(t *testing.T) {
	for _, tc := range []struct {
		name     string
		res      *contracts.BulkRescrapeMovieResult
		id, code string
		args     map[string]any
	}{
		{"nil", nil, "IPX-535", "", nil},
		{"success with id", &contracts.BulkRescrapeMovieResult{Status: models.RescrapeStatusSuccess}, "IPX-535", "SCRAPE_SUCCEEDED", map[string]any{"movie_id": "IPX-535"}},
		{"success empty id", &contracts.BulkRescrapeMovieResult{Status: models.RescrapeStatusSuccess}, "", "SCRAPE_SUCCEEDED", map[string]any{}},
		{"failed with err", &contracts.BulkRescrapeMovieResult{Status: models.RescrapeStatusFailed, Error: "boom"}, "IPX-535", "SCRAPE_FAILED", map[string]any{"movie_id": "IPX-535", "error": "boom"}},
		{"failed no err", &contracts.BulkRescrapeMovieResult{Status: models.RescrapeStatusFailed}, "IPX-535", "SCRAPE_FAILED", map[string]any{"movie_id": "IPX-535"}},
		{"non-terminal", &contracts.BulkRescrapeMovieResult{Status: models.RescrapeStatusGone}, "IPX-535", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, args := rescrapeProgressCode(tc.res, tc.id)
			assert.Equal(t, tc.code, code)
			assert.Equal(t, tc.args, args)
		})
	}
}

func TestRescrapeBatchMovie_MultiPartPosterCleanup_DataNilSibling(t *testing.T) {
	cfg, deps, r := rescrapeTestEnv(t, &noPosterStubScraper{})
	job := createJobWithWF(deps, cfg, []string{"/tmp/IPX-001-A.mp4", "/tmp/IPX-001-B.mp4"})
	setJobResult(job, "/tmp/IPX-001-A.mp4", &resultstore.MovieResult{ResultID: "IPX-001-A", FileMatchInfo: models.FileMatchInfo{Path: "/tmp/IPX-001-A.mp4", MovieID: "IPX-001"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "IPX-001", Title: "Multi-part A"}})
	setJobResult(job, "/tmp/IPX-001-B.mp4", &resultstore.MovieResult{ResultID: "IPX-001-B", FileMatchInfo: models.FileMatchInfo{Path: "/tmp/IPX-001-B.mp4", MovieID: "IPX-001"}, Status: models.JobStatusCompleted})
	w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/IPX-001-A/rescrape", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"stub-no-poster"}, ManualSearchInput: "IPX-002"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	st := job.GetStatus()
	assert.Equal(t, "IPX-002", st.Results["/tmp/IPX-001-A.mp4"].FileMatchInfo.MovieID)
	assert.Equal(t, "IPX-001", st.Results["/tmp/IPX-001-B.mp4"].FileMatchInfo.MovieID)
	assert.Nil(t, st.Results["/tmp/IPX-001-B.mp4"].Movie)
}

func TestRescrapeBatchMovie_JobLifecycleRace(t *testing.T) {
	cfg, deps, r := rescrapeTestEnv(t, &noPosterStubScraper{})
	for _, tc := range []struct {
		name    string
		status  models.JobStatus
		deleted bool
		want    int
		substr  string
	}{
		{"running", models.JobStatusRunning, false, http.StatusConflict, "Cannot rescrape"},
		{"organized", models.JobStatusOrganized, false, http.StatusConflict, "Cannot rescrape"},
		{"completed", models.JobStatusCompleted, false, http.StatusOK, ""},
		{"failed", models.JobStatusFailed, false, http.StatusConflict, "Cannot rescrape"},
		{"cancelled", models.JobStatusCancelled, false, http.StatusConflict, "Cannot rescrape"},
		{"deleted cancelled", models.JobStatusCancelled, true, http.StatusGone, "deleted"},
		{"deleted organized", models.JobStatusOrganized, true, http.StatusGone, "deleted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job := createJobWithWF(deps, cfg, []string{"/tmp/IPX-100.mp4"})
			addMovieResult(job, "/tmp/IPX-100.mp4", "IPX-100", "Title")
			setJobStatus(job, tc.status)
			if tc.status == models.JobStatusRunning {
				defer setJobStatus(job, models.JobStatusCompleted)
			}
			if tc.deleted {
				setJobDeleted(job, true)
			}
			w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/IPX-100/rescrape", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"stub-no-poster"}, ManualSearchInput: "IPX-100"})
			assert.Equal(t, tc.want, w.Code, w.Body.String())
			if tc.substr != "" {
				assert.Contains(t, w.Body.String(), tc.substr)
			}
		})
	}
}

func TestRescrapeBatchMovie_CASAndConcurrency(t *testing.T) {
	t.Run("CAS increments revision", func(t *testing.T) {
		cfg, deps, r := rescrapeTestEnv(t, &noPosterStubScraper{})
		job := createJobWithWF(deps, cfg, []string{"/tmp/IPX-200-A.mp4"})
		addMovieResult(job, "/tmp/IPX-200-A.mp4", "IPX-200", "Title")
		require.NoError(t, job.Results().SetFileResultRevision("/tmp/IPX-200-A.mp4", 5))
		w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/IPX-200/rescrape", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"stub-no-poster"}, ManualSearchInput: "IPX-200"})
		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, uint64(6), job.GetStatus().Results["/tmp/IPX-200-A.mp4"].Revision)
	})
	t.Run("concurrent revision change returns 409", func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		cfg, deps, r := rescrapeTestEnv(t, &blockedRescrapeScraper{started: started, release: release})
		job := createJobWithWF(deps, cfg, []string{"/tmp/IPX-300.mp4"})
		addMovieResult(job, "/tmp/IPX-300.mp4", "IPX-300", "Title")
		w := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			req := httptest.NewRequest(http.MethodPost, "/batch/"+job.GetID()+"/results/IPX-300/rescrape", strings.NewReader(`{"selected_scrapers":["slow-scraper"],"manual_search_input":"IPX-300"}`))
			req.Header.Set("Content-Type", "application/json")
			r.ServeHTTP(w, req)
		}()
		waitSignal(t, started, "scraper Search")
		require.NoError(t, job.Results().SetFileResultRevision("/tmp/IPX-300.mp4", 2))
		close(release)
		<-done
		assert.Equal(t, http.StatusConflict, w.Code)
	})
	t.Run("concurrent job state mutation safe", func(t *testing.T) {
		cfg, deps, r := rescrapeTestEnv(t, &noPosterStubScraper{})
		job := createJobWithWF(deps, cfg, []string{"/tmp/IPX-300.mp4"})
		addMovieResult(job, "/tmp/IPX-300.mp4", "IPX-300", "Original")
		var wg sync.WaitGroup
		wg.Add(2)
		for i := 0; i < 2; i++ {
			go func() {
				defer wg.Done()
				_ = doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/IPX-300/rescrape", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"stub-no-poster"}, ManualSearchInput: "IPX-300"})
			}()
		}
		wg.Wait()
		res := job.GetStatus().Results["/tmp/IPX-300.mp4"]
		require.NotNil(t, res)
		assert.Equal(t, models.JobStatusCompleted, res.Status)
		assert.Equal(t, "IPX-300", res.Movie.ID)
	})
}

func TestRescrapeBatchMovie_IDNormalizationAndValidationAndCleanup(t *testing.T) {
	t.Run("case normalization", func(t *testing.T) {
		cfg, deps, r := rescrapeTestEnv(t, &noPosterStubScraper{})
		job := createJobWithWF(deps, cfg, []string{"/tmp/ipx-400.mp4"})
		addMovieResult(job, "/tmp/ipx-400.mp4", "ipx-400", "Original")
		w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/ipx-400/rescrape", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"stub-no-poster"}, ManualSearchInput: "IPX-400"})
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, "IPX-400", job.GetStatus().Results["/tmp/ipx-400.mp4"].Movie.ID)
	})
	t.Run("unsupported URL fails", func(t *testing.T) {
		cfg, deps, r := rescrapeTestEnv(t, &noPosterStubScraper{})
		job := createJobWithWF(deps, cfg, []string{"/tmp/IPX-500.mp4"})
		addMovieResult(job, "/tmp/IPX-500.mp4", "IPX-500", "Original")
		w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/IPX-500/rescrape", contracts.BatchRescrapeRequest{ManualSearchInput: "https://unsupported-site.com/video/12345"})
		assert.True(t, w.Code == http.StatusInternalServerError || w.Code == http.StatusUnprocessableEntity, "got %d: %s", w.Code, w.Body.String())
	})
	t.Run("malformed input", func(t *testing.T) {
		cfg, deps, r := rescrapeTestEnv(t, &noPosterStubScraper{})
		job := createJobWithWF(deps, cfg, []string{"/tmp/IPX-600.mp4"})
		addMovieResult(job, "/tmp/IPX-600.mp4", "IPX-600", "Original")
		assert.Equal(t, http.StatusOK, doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/IPX-600/rescrape", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"stub-no-poster"}, ManualSearchInput: "IPX\u200B-600"}).Code)
		w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/IPX-600/rescrape", contracts.BatchRescrapeRequest{ManualSearchInput: "   \t\n   "})
		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "cannot be empty")
	})
	t.Run("poster cleanup on ID change", func(t *testing.T) {
		cfg, deps, r := rescrapeTestEnv(t, &noPosterStubScraper{})
		job := createJobWithWF(deps, cfg, []string{"/tmp/IPX-900.mp4"})
		addMovieResult(job, "/tmp/IPX-900.mp4", "IPX-900", "Original")
		oldPoster := filepath.Join(cfg.System.TempDir, "posters", job.GetID(), "IPX-900.jpg")
		writeJPEG(t, oldPoster, 900, 600)
		w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/IPX-900/rescrape", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"stub-no-poster"}, ManualSearchInput: "IPX-901"})
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.NoFileExists(t, oldPoster)
		assert.Equal(t, "IPX-901", job.GetStatus().Results["/tmp/IPX-900.mp4"].FileMatchInfo.MovieID)
	})
	t.Run("case-insensitive FS preserves poster", func(t *testing.T) {
		if !fscase.NewFSCaseCache(afero.NewMemMapFs()).IsCaseInsensitive(t.TempDir()) {
			t.Skip("case-sensitive FS")
		}
		cfg, deps, r := rescrapeTestEnv(t, &noPosterStubScraper{})
		job := createJobWithWF(deps, cfg, []string{"/tmp/IPX-800.mp4"})
		addMovieResult(job, "/tmp/IPX-800.mp4", "ipx-800", "Original")
		posterPath := filepath.Join(cfg.System.TempDir, "posters", job.GetID(), "ipx-800.jpg")
		writeJPEG(t, posterPath, 900, 600)
		require.Equal(t, http.StatusOK, doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/ipx-800/rescrape", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"stub-no-poster"}, ManualSearchInput: "IPX-800"}).Code)
		assert.FileExists(t, posterPath)
	})
	t.Run("update mode combinations", func(t *testing.T) {
		cfg, deps, r := rescrapeTestEnv(t, &noPosterStubScraper{})
		for _, tc := range []contracts.BatchRescrapeRequest{
			{SelectedScrapers: []string{"stub-no-poster"}, ManualSearchInput: "IPX-700"},
			{SelectedScrapers: []string{"stub-no-poster"}, ManualSearchInput: "IPX-700", Preset: "conservative"},
			{SelectedScrapers: []string{"stub-no-poster"}, ManualSearchInput: "IPX-700", ScalarStrategy: "prefer-nfo"},
			{SelectedScrapers: []string{"stub-no-poster"}, ManualSearchInput: "IPX-700", ArrayStrategy: "merge"},
			{SelectedScrapers: []string{"stub-no-poster"}, ManualSearchInput: "IPX-700", Preset: "conservative", ScalarStrategy: "prefer-nfo", ArrayStrategy: "merge"},
		} {
			job := createJobWithWF(deps, cfg, []string{"/tmp/IPX-700.mp4"})
			addMovieResult(job, "/tmp/IPX-700.mp4", "IPX-700", "")
			assert.Equal(t, http.StatusOK, doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/IPX-700/rescrape", tc).Code)
		}
	})
}

func TestRescrapeBatchMovie_OverwriteCleanupAndSequential(t *testing.T) {
	t.Run("concurrent overwrite cleanup", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		deps := createTestDeps(t, cfg, "")
		deps.CoreDeps.GetRegistry().RegisterInstance(&posterGeneratingStubScraper{tempDir: cfg.System.TempDir})
		r := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/rescrape", rescrapeBatchMovie(testkit.GetTestRuntime(deps)))
		job := createJobWithWF(deps, cfg, []string{"/tmp/test-video.mp4"})
		addMovieResult(job, "/tmp/test-video.mp4", "ABC-001", "Original Movie")
		posterDir := filepath.Join(cfg.System.TempDir, "posters", job.GetID())
		for _, id := range []string{"ABC-001", "ABC-002", "ABC-003"} {
			writeJPEG(t, filepath.Join(posterDir, id+".jpg"), 900, 600)
		}
		statuses := [2]atomic.Int32{}
		var wg sync.WaitGroup
		for i, target := range []string{"ABC-002", "ABC-003"} {
			wg.Add(1)
			go func(idx int, mid string) {
				defer wg.Done()
				statuses[idx].Store(int32(doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/ABC-001/rescrape", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"poster-gen"}, ManualSearchInput: mid}).Code))
			}(i, target)
		}
		wg.Wait()
		okCount, validCount := 0, 0
		for _, s := range []int32{statuses[0].Load(), statuses[1].Load()} {
			if s == http.StatusOK {
				okCount++
				validCount++
			} else if s == http.StatusConflict || s == http.StatusNotFound {
				validCount++
			}
		}
		require.Equal(t, 2, validCount)
		require.GreaterOrEqual(t, okCount, 1)
		finalID := job.GetStatus().Results["/tmp/test-video.mp4"].FileMatchInfo.MovieID
		assert.Contains(t, []string{"ABC-002", "ABC-003"}, finalID)
		assert.NoFileExists(t, filepath.Join(posterDir, "ABC-001.jpg"))
		entries, err := os.ReadDir(posterDir)
		require.NoError(t, err)
		jpgs := 0
		for _, e := range entries {
			if !e.IsDir() && filepath.Ext(e.Name()) == ".jpg" {
				jpgs++
			}
		}
		assert.LessOrEqual(t, jpgs, 2)
	})
	t.Run("concurrent overwrite resolves to original cleans intermediate", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		deps := createTestDeps(t, cfg, "")
		deps.CoreDeps.GetRegistry().RegisterInstance(&posterGeneratingStubScraper{tempDir: cfg.System.TempDir})
		r := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/rescrape", rescrapeBatchMovie(testkit.GetTestRuntime(deps)))
		job := createJobWithWF(deps, cfg, []string{"/tmp/test-video.mp4"})
		addMovieResult(job, "/tmp/test-video.mp4", "ABC-001", "Original Movie")
		posterDir := filepath.Join(cfg.System.TempDir, "posters", job.GetID())
		writeJPEG(t, filepath.Join(posterDir, "ABC-001.jpg"), 900, 600)
		writeJPEG(t, filepath.Join(posterDir, "ABC-002.jpg"), 900, 600)
		var wg sync.WaitGroup
		var done1 atomic.Bool
		var s2 atomic.Int32
		wg.Add(2)
		go func() {
			defer wg.Done()
			doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/ABC-001/rescrape", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"poster-gen"}, ManualSearchInput: "ABC-002"})
			done1.Store(true)
		}()
		go func() {
			defer wg.Done()
			for !done1.Load() {
				time.Sleep(10 * time.Millisecond)
			}
			s2.Store(int32(doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/ABC-001/rescrape", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"poster-gen"}, ManualSearchInput: "ABC-001"}).Code))
		}()
		wg.Wait()
		require.Equal(t, http.StatusOK, int(s2.Load()))
		assert.Equal(t, "ABC-001", job.GetStatus().Results["/tmp/test-video.mp4"].FileMatchInfo.MovieID)
		assert.NoFileExists(t, filepath.Join(posterDir, "ABC-001.jpg"))
		assert.NoFileExists(t, filepath.Join(posterDir, "ABC-002.jpg"))
	})
	t.Run("sequential overwrite succeeds via stable resultID", func(t *testing.T) {
		cfg, deps, r := rescrapeTestEnv(t, &noPosterStubScraper{})
		job := createJobWithWF(deps, cfg, []string{"/tmp/test-video.mp4"})
		addMovieResult(job, "/tmp/test-video.mp4", "ABC-001", "Original Movie")
		require.Equal(t, http.StatusOK, doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/ABC-001/rescrape", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"stub-no-poster"}, ManualSearchInput: "ABC-002"}).Code)
		require.Equal(t, http.StatusOK, doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/ABC-001/rescrape", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"stub-no-poster"}, ManualSearchInput: "ABC-003"}).Code)
		assert.Equal(t, "ABC-003", job.GetStatus().Results["/tmp/test-video.mp4"].FileMatchInfo.MovieID)
	})
}
