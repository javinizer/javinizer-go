package batch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

func TestBatchRescrapeMovies(t *testing.T) {
	tests := []struct {
		name           string
		setupJob       func(worker.JobStoreInterface) (jobID string, movieIDs []string)
		requestBody    interface{}
		expectedStatus int
		validateFn     func(*testing.T, *contracts.BulkRescrapeResponse)
	}{
		{
			name: "empty movie_ids returns 400",
			setupJob: func(jq worker.JobStoreInterface) (string, []string) {
				job := jq.CreateJobBatch([]string{"/path/to/IPX-535.mp4"})
				setJobResult(job, "/path/to/IPX-535.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{Path: "/path/to/IPX-535.mp4", MovieID: "IPX-535"},
					Status:        models.JobStatusCompleted,
					Movie:         &models.Movie{ID: "IPX-535", Title: "Test"},
					StartedAt:     time.Now(),
				})
				return job.GetID(), []string{}
			},
			requestBody: contracts.BulkRescrapeRequest{
				MovieIDs:         []string{},
				SelectedScrapers: []string{"r18dev"},
			},
			expectedStatus: 400,
		},
		{
			name: "no scrapers returns 400",
			setupJob: func(jq worker.JobStoreInterface) (string, []string) {
				job := jq.CreateJobBatch([]string{"/path/to/IPX-535.mp4"})
				setJobResult(job, "/path/to/IPX-535.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{Path: "/path/to/IPX-535.mp4", MovieID: "IPX-535"},
					Status:        models.JobStatusCompleted,
					Movie:         &models.Movie{ID: "IPX-535", Title: "Test"},
					StartedAt:     time.Now(),
				})
				return job.GetID(), []string{"IPX-535"}
			},
			requestBody: contracts.BulkRescrapeRequest{
				MovieIDs: []string{"IPX-535"},
			},
			expectedStatus: 400,
		},
		{
			name: "job not found returns 404",
			setupJob: func(jq worker.JobStoreInterface) (string, []string) {
				return "nonexistent-job", []string{"IPX-535"}
			},
			requestBody: contracts.BulkRescrapeRequest{
				MovieIDs:         []string{"IPX-535"},
				SelectedScrapers: []string{"r18dev"},
			},
			expectedStatus: 404,
		},
		{
			name: "invalid JSON returns 400",
			setupJob: func(jq worker.JobStoreInterface) (string, []string) {
				job := jq.CreateJobBatch([]string{"/path/to/IPX-535.mp4"})
				return job.GetID(), []string{"IPX-535"}
			},
			requestBody:    "{invalid-json",
			expectedStatus: 400,
		},
		{
			name: "best-effort: mixed found and not-found movie IDs",
			setupJob: func(jq worker.JobStoreInterface) (string, []string) {
				job := jq.CreateJobBatch([]string{"/path/to/IPX-535.mp4"})
				setJobResult(job, "/path/to/IPX-535.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{Path: "/path/to/IPX-535.mp4", MovieID: "IPX-535"},
					Status:        models.JobStatusCompleted,
					Movie:         &models.Movie{ID: "IPX-535", Title: "Test"},
					StartedAt:     time.Now(),
				})
				return job.GetID(), []string{"IPX-535", "NONEXISTENT-999"}
			},
			requestBody: contracts.BulkRescrapeRequest{
				MovieIDs:         []string{"IPX-535", "NONEXISTENT-999"},
				SelectedScrapers: []string{"r18dev"},
			},
			expectedStatus: 200,
			validateFn: func(t *testing.T, resp *contracts.BulkRescrapeResponse) {
				assert.Len(t, resp.Results, 2)
				assert.NotNil(t, resp.Job)
				var foundNotFound bool
				for _, r := range resp.Results {
					if r.MovieID == "NONEXISTENT-999" && r.Status == models.RescrapeStatusFailed {
						foundNotFound = true
					}
				}
				assert.True(t, foundNotFound, "should have a failed result for NONEXISTENT-999")
			},
		},
		{
			name: "all movies not found still returns 200 with failed results",
			setupJob: func(jq worker.JobStoreInterface) (string, []string) {
				job := jq.CreateJobBatch([]string{"/path/to/ABC-123.mp4"})
				setJobResult(job, "/path/to/ABC-123.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{Path: "/path/to/ABC-123.mp4", MovieID: "ABC-123"},
					Status:        models.JobStatusCompleted,
					Movie:         &models.Movie{ID: "ABC-123", Title: "Test"},
					StartedAt:     time.Now(),
				})
				return job.GetID(), []string{"MISSING-001", "MISSING-002"}
			},
			requestBody: contracts.BulkRescrapeRequest{
				MovieIDs:         []string{"MISSING-001", "MISSING-002"},
				SelectedScrapers: []string{"r18dev"},
			},
			expectedStatus: 200,
			validateFn: func(t *testing.T, resp *contracts.BulkRescrapeResponse) {
				assert.Len(t, resp.Results, 2)
				assert.Equal(t, 0, resp.Succeeded)
				assert.Equal(t, 2, resp.Failed)
				for _, r := range resp.Results {
					assert.Equal(t, models.RescrapeStatusFailed, r.Status)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			initTestWebSocket(t)

			cfg := config.DefaultConfig(nil, nil)
			cfg.Scrapers.UserAgent = "Test Agent"
			cfg.Scrapers.Referer = "https://test.com"
			cfg.Scrapers.RequestTimeoutSeconds = 30
			cfg.Scrapers.Priority = []string{"r18dev"}
			cfg.Scrapers.Proxy = models.ProxyConfig{Enabled: false}
			cfg.API.Security.AllowedDirectories = []string{"/path", "/test"}

			deps := createTestDeps(t, cfg, "")

			jobID, _ := tt.setupJob(deps.JobStore)

			router := newTestRouter(http.MethodPost, "/batch/:id/movies/batch-rescrape", batchRescrapeMovies(testkit.GetTestRuntime(deps)))

			var body []byte
			var err error
			if str, ok := tt.requestBody.(string); ok {
				body = []byte(str)
			} else {
				body, err = json.Marshal(tt.requestBody)
				require.NoError(t, err)
			}

			w := performJSONRequest(router, "POST", "/batch/"+jobID+"/movies/batch-rescrape", bytes.NewBuffer(body))

			assert.Equal(t, tt.expectedStatus, w.Code, "Response body: %s", w.Body.String())

			if tt.validateFn != nil && w.Code == 200 {
				var resp contracts.BulkRescrapeResponse
				err := json.Unmarshal(w.Body.Bytes(), &resp)
				require.NoError(t, err)
				tt.validateFn(t, &resp)
			}
		})
	}
}

// A shared rescrape lease excludes phase starts and deletion, but does not
// exclude cancellation. Cancel the real pending job at that scheduling boundary
// without replacing admission results or manufacturing a lifecycle snapshot.
type cancelAfterRescrapeAdmissionStore struct {
	worker.JobStoreInterface
	admissions int
	releases   int
}

func (s *cancelAfterRescrapeAdmissionStore) AcquireRescrapeAccess(id string) (worker.ControlledJob, func(), error) {
	job, release, err := s.JobStoreInterface.AcquireRescrapeAccess(id)
	if err != nil {
		return job, release, err
	}
	s.admissions++
	job.Cancel()
	return job, func() { s.releases++; release() }, nil
}

func TestRescrapeRejectsPendingJobCancelledAfterAdmission(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "CANCEL-001.mp4")
	require.NoError(t, os.WriteFile(file, []byte("original source"), 0600))
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = t.TempDir()
	cfg.API.Security.AllowedDirectories = []string{dir}
	cfg.Scrapers.Priority = []string{"stub-no-poster"}
	deps := createTestDeps(t, cfg, "")
	source := &evidenceBatchSource{}
	deps.CoreDeps.GetRegistry().RegisterInstance(source)
	job := createJobWithWF(deps, cfg, []string{file})
	require.Equal(t, models.JobStatusPending, job.GetStatus().Status)
	setJobResult(job, file, &resultstore.MovieResult{
		ResultID: "stable", Status: models.JobStatusCompleted,
		FileMatchInfo: models.FileMatchInfo{Path: file, MovieID: "CANCEL-001"},
		Movie:         &models.Movie{ID: "CANCEL-001", Title: "original result"},
	})
	require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))
	beforeResult, _, found := job.Results().GetFileResultByResultID("stable")
	require.True(t, found)
	beforeRow, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
	require.NoError(t, err)
	store := &cancelAfterRescrapeAdmissionStore{JobStoreInterface: deps.JobStore}
	ownedDeps := *deps
	ownedDeps.JobStore = store
	rt := core.NewAPIRuntime(&ownedDeps)
	rt.SetConfig(cfg)
	t.Cleanup(rt.Shutdown)
	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/rescrape", rescrapeBatchMovie(rt))
	rescrape := func() *httptest.ResponseRecorder {
		response := performJSONRequest(router, http.MethodPost, "/batch/"+job.GetID()+"/results/stable/rescrape", strings.NewReader(`{"selected_scrapers":["stub-no-poster"],"show_offline_evidence":true}`))
		return response
	}
	response := rescrape()
	require.Equal(t, http.StatusConflict, response.Code, response.Body.String())
	require.JSONEq(t, `{"error":"Cannot rescrape cancelled job"}`, response.Body.String())
	require.Equal(t, 1, store.admissions)
	require.Equal(t, 1, store.releases)
	require.Equal(t, models.JobStatusCancelled, job.GetStatus().Status)
	require.Zero(t, source.calls.Load(), "cancellation must be checked before scraping")
	afterResult, _, found := job.Results().GetFileResultByResultID("stable")
	require.True(t, found)
	require.Equal(t, beforeResult, afterResult)
	afterRow, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
	require.NoError(t, err)
	require.Equal(t, beforeRow, afterRow, "rejected rescrape must not persist an envelope")
	contents, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Equal(t, "original source", string(contents))
	require.True(t, rt.WaitBackgroundTasks(time.Second), "evidence admission must be released")
	require.NoError(t, deps.JobStore.DeleteJob(job.GetID()), "shared lease must be released")

	response = rescrape()
	require.Equal(t, http.StatusGone, response.Code, response.Body.String())
	require.JSONEq(t, `{"error":"Job has been deleted","skipped":true}`, response.Body.String())
	require.Equal(t, 1, store.admissions, "tombstoned job must not acquire a new lease")
	require.Equal(t, 1, store.releases)
	require.Zero(t, source.calls.Load(), "tombstoned job must not scrape")
	require.True(t, rt.WaitBackgroundTasks(time.Second), "evidence admission must be released")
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

func TestRescrapeOrchestratorAdmissionFailures(t *testing.T) {
	for _, bulk := range []bool{false, true} {
		for _, missing := range []bool{false, true} {
			name := "single"
			if bulk {
				name = "bulk"
			}
			if missing {
				name += " missing job"
			} else {
				name += " workflow failure"
			}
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
					result, e := orch.BulkRescrape(context.Background(), "job", []string{"TEST-001"}, &contracts.BatchRescrapeRequest{})
					require.Nil(t, result)
					err = e
				} else {
					result, e := orch.Rescrape(context.Background(), "job", "TEST-001", "file", &contracts.BatchRescrapeRequest{})
					require.Nil(t, result)
					err = e
				}
				if missing {
					require.ErrorContains(t, err, "not found")
					require.Zero(t, wf.calls)
				} else {
					require.ErrorContains(t, err, "workflow init failed")
					require.Equal(t, 1, wf.calls)
				}
				require.False(t, job.setWorkflow, "failed admission must not change the job workflow")
			})
		}
	}
}

func TestSingleRescrapeRejectsInvalidMergeOptions(t *testing.T) {
	job := &boundaryJob{}
	orch := NewRescrapeOrchestrator(RescrapeDeps{JobStore: boundaryJobStore{job: job}, WfFactory: &boundaryWorkflowFactory{}})
	result, err := orch.Rescrape(context.Background(), "job", "TEST-001", "file", &contracts.BatchRescrapeRequest{ScalarStrategy: "invalid"})
	require.Nil(t, result)
	require.ErrorContains(t, err, "invalid merge options")
}

func TestBulkRescrapePropagatesCallerCancellation(t *testing.T) {
	caller, cancel := context.WithCancel(context.Background())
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
	persist := &boundaryPersister{}
	orch := NewRescrapeOrchestrator(RescrapeDeps{JobStore: boundaryJobStore{job: job}, WfFactory: &boundaryWorkflowFactory{}, Persist: persist})
	result, err := orch.BulkRescrape(caller, "job", []string{"TEST-001"}, &contracts.BatchRescrapeRequest{})
	require.NoError(t, err)
	select {
	case observedErr := <-observed:
		require.ErrorIs(t, observedErr, context.Canceled)
	default:
		t.Fatal("rescrape returned without invoking the worker")
	}
	require.Equal(t, 1, result.Failed)
	require.Zero(t, result.Succeeded)
	require.Equal(t, 1, persist.calls)
	require.Contains(t, result.Results[0].Error, "context canceled")
}

type noPosterStubScraper struct {
}

func (s *noPosterStubScraper) Name() string { return "stub-no-poster" }

func (s *noPosterStubScraper) Search(_ context.Context, id string) (*models.ScraperResult, error) {
	releaseDate, _ := time.Parse("2006-01-02", "2024-01-15")
	return &models.ScraperResult{
		Source:        s.Name(),
		ID:            id,
		ContentID:     id,
		Title:         "Rescrape Edge Test",
		OriginalTitle: "Rescrape Edge Test",
		ReleaseDate:   &releaseDate,
		Actresses:     []models.ActressInfo{{FirstName: "Edge", LastName: "Case"}},
		Genres:        []string{"Test"},
	}, nil
}

func (s *noPosterStubScraper) GetURL(_ context.Context, id string) (string, error) {
	return "https://example.invalid/" + id, nil
}

func (s *noPosterStubScraper) IsEnabled() bool { return true }

func (s *noPosterStubScraper) Close() error { return nil }

func (s *noPosterStubScraper) Config() *models.ScraperSettings {
	return &models.ScraperSettings{Enabled: true}
}

func writeJPEG(t *testing.T, path string, width, height int) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, color.RGBA{R: 120, G: 90, B: 40, A: 255})
		}
	}
	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, jpeg.Encode(f, img, &jpeg.Options{Quality: 90}))
	require.NoError(t, f.Close())
}

func TestUpdateBatchMoviePosterCrop_EdgePaths(t *testing.T) {
	initTestWebSocket(t)

	tempDir := t.TempDir()
	originalWD, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(tempDir))
	t.Cleanup(func() {
		_ = os.Chdir(originalWD)
	})

	cfg := config.DefaultConfig(nil, nil)
	deps := createTestDeps(t, cfg, "")
	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-crop", updateBatchMoviePosterCrop(testkit.GetTestRuntime(deps)))

	t.Run("rejects invalid movie id path", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/batch/job-any/movies/../bad/poster-crop", bytes.NewBufferString(`{"x":1,"y":1,"width":10,"height":10}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusNotFound, rec.Code)
	})

	t.Run("rejects invalid body", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/batch/missing/results/IPX-100/poster-crop", bytes.NewBufferString("{bad-json"))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
	})

	t.Run("job not found", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/batch/does-not-exist/results/IPX-100/poster-crop", bytes.NewBufferString(`{"x":0,"y":0,"width":10,"height":10}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusNotFound, rec.Code)
		assert.Contains(t, rec.Body.String(), "Job not found")
	})

	t.Run("invalid poster id derived from movie data", func(t *testing.T) {
		job := createJobWithWF(deps, cfg, []string{"/tmp/IPX-777.mp4"})
		job.Controller().SetJobStatus(models.JobStatusCompleted) // D16 admission gate
		setJobResult(job, "/tmp/IPX-777.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "/tmp/IPX-777.mp4", MovieID: "IPX-777"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "../bad"},
		})

		req := httptest.NewRequest(http.MethodPost, "/batch/"+job.GetID()+"/results/IPX-777/poster-crop", bytes.NewBufferString(`{"x":0,"y":0,"width":10,"height":10}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Contains(t, rec.Body.String(), "invalid movie ID for poster operation")
	})

	t.Run("falls back to existing cropped image when full image is missing", func(t *testing.T) {
		job := createJobWithWF(deps, cfg, []string{"/tmp/IPX-778.mp4"})
		job.Controller().SetJobStatus(models.JobStatusCompleted) // D16 admission gate
		setJobResult(job, "/tmp/IPX-778.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "/tmp/IPX-778.mp4", MovieID: "IPX-778"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "IPX-778", Title: "Fallback Crop"},
		})

		posterDir := filepath.Join("data", "temp", "posters", job.GetID())
		require.NoError(t, os.MkdirAll(posterDir, 0o755))
		writeJPEG(t, filepath.Join(posterDir, "IPX-778.jpg"), 900, 600)

		req := httptest.NewRequest(http.MethodPost, "/batch/"+job.GetID()+"/results/IPX-778/poster-crop", bytes.NewBufferString(`{"x":100,"y":0,"width":472,"height":600}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), "/api/v1/temp/posters/"+job.GetID()+"/IPX-778.jpg")
	})

	t.Run("movie lookup fallback by data movie id", func(t *testing.T) {
		job := createJobWithWF(deps, cfg, []string{"/tmp/ALT-001.mp4"})
		job.Controller().SetJobStatus(models.JobStatusCompleted) // D16 admission gate
		setJobResult(job, "/tmp/ALT-001.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "/tmp/ALT-001.mp4", MovieID: "LEGACY-001"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "ALT-001", Title: "Movie ID Fallback"},
		})

		posterDir := filepath.Join("data", "temp", "posters", job.GetID())
		require.NoError(t, os.MkdirAll(posterDir, 0o755))
		writeJPEG(t, filepath.Join(posterDir, "ALT-001-full.jpg"), 1000, 600)

		rec := performJSONRequest(router, http.MethodPost, "/batch/"+job.GetID()+"/results/LEGACY-001/poster-crop", bytes.NewBufferString(`{"x":200,"y":0,"width":472,"height":600}`))

		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		status := job.GetStatus()
		result := status.Results["/tmp/ALT-001.mp4"]
		require.NotNil(t, result)
		require.NotNil(t, result.Movie)
		// Codex P3-A: poster edits never restamp the matcher alias — the
		// canonical ID stays in Movie.ID and drives poster file naming.
		assert.Equal(t, "LEGACY-001", result.FileMatchInfo.MovieID, "alias is untouched by poster ops")
		assert.Contains(t, result.Movie.Poster.CroppedPosterURL, "/api/v1/temp/posters/"+job.GetID()+"/ALT-001.jpg")
		assert.False(t, result.Movie.Poster.ShouldCropPoster)
	})
}

// F-R14-2 integration: an admission conflict surfacing from Rescrape (here:
// an outstanding promote witness fencing the movie) reaches the client as
// 409, not a flattened 500.
func TestRescrapeBatchMovie_WitnessFenceConflictIs409(t *testing.T) {
	tempDir := t.TempDir()
	origWd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(tempDir))
	t.Cleanup(func() { _ = os.Chdir(origWd) })

	cfg := &config.Config{System: config.SystemConfig{TempDir: "data/temp"}}
	deps := createTestDeps(t, cfg, "")
	deps.CoreDeps.GetRegistry().RegisterInstance(&noPosterStubScraper{})
	job := createJobWithWF(deps, cfg, []string{"/tmp/IPXC-9.mp4"})
	setJobResult(job, "/tmp/IPXC-9.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/tmp/IPXC-9.mp4", MovieID: "IPXC-9"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "IPXC-9", Title: "Old Title"},
	})

	// Outstanding promote witness for the movie — fences regeneration.
	posterDir := filepath.Join("data", "temp", "posters", job.GetID())
	require.NoError(t, deps.GetFs().MkdirAll(posterDir, 0o755))
	require.NoError(t, afero.WriteFile(deps.GetFs(), filepath.Join(posterDir, ".promote-IPXC-9.json"), []byte("{}"), 0o644))

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/rescrape", rescrapeBatchMovie(testkit.GetTestRuntime(deps)))
	body, err := json.Marshal(contracts.BatchRescrapeRequest{
		SelectedScrapers:  []string{"stub-no-poster"},
		ManualSearchInput: "IPXC-9",
	})
	require.NoError(t, err)
	rec := performJSONRequest(router, http.MethodPost, "/batch/"+job.GetID()+"/results/IPXC-9/rescrape", bytes.NewBuffer(body))
	assert.Equal(t, http.StatusConflict, rec.Code, "witness fence must surface as 409: %s", rec.Body.String())
}

// The mid-rescrape Gone arm: a job whose results tracker flips gone between
// admission and commit gets the 410, never a false success.
func TestRescrapeBatchMovie_GoneMidRescrapeIs410(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	deps := createTestDeps(t, cfg, "")
	deps.CoreDeps.GetRegistry().RegisterInstance(&noPosterStubScraper{})
	job := createJobWithWF(deps, cfg, []string{"/tmp/IPXG-9.mp4"})
	setJobResult(job, "/tmp/IPXG-9.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/tmp/IPXG-9.mp4", MovieID: "IPXG-9"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "IPXG-9", Title: "Old Title"},
	})

	// The job object stays admission-passable, but the results tracker reports
	// gone at commit time — the race the Gone arm exists for.
	job.Results().SetGoneChecker(func() bool { return true })

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/rescrape", rescrapeBatchMovie(testkit.GetTestRuntime(deps)))
	body, err := json.Marshal(contracts.BatchRescrapeRequest{
		SelectedScrapers:  []string{"stub-no-poster"},
		ManualSearchInput: "IPXG-9",
	})
	require.NoError(t, err)
	rec := performJSONRequest(router, http.MethodPost, "/batch/"+job.GetID()+"/results/IPXG-9/rescrape", bytes.NewBuffer(body))
	assert.Equal(t, http.StatusGone, rec.Code, "mid-rescrape gone must be 410: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), "deleted during rescrape")
}

// TestRescrapeProgressCode exercises every branch of rescrapeProgressCode so
// the i18n MessageCode mapping added in PR #144 is fully covered: nil-result
// guard, success (with and without movieID), failed (with and without error),
// and the non-terminal default case.
func TestRescrapeProgressCode(t *testing.T) {
	tests := []struct {
		name     string
		result   *contracts.BulkRescrapeMovieResult
		movieID  string
		wantCode string
		wantArgs map[string]any
	}{
		{
			name:     "nil result returns empty code",
			result:   nil,
			movieID:  "IPX-535",
			wantCode: "",
			wantArgs: nil,
		},
		{
			name:     "success with movie ID stamps SCRAPE_SUCCEEDED",
			result:   &contracts.BulkRescrapeMovieResult{Status: models.RescrapeStatusSuccess},
			movieID:  "IPX-535",
			wantCode: "SCRAPE_SUCCEEDED",
			wantArgs: map[string]any{"movie_id": "IPX-535"},
		},
		{
			name:     "success with empty movie ID omits movie_id arg",
			result:   &contracts.BulkRescrapeMovieResult{Status: models.RescrapeStatusSuccess},
			movieID:  "",
			wantCode: "SCRAPE_SUCCEEDED",
			wantArgs: map[string]any{},
		},
		{
			name:     "failed with error stamps SCRAPE_FAILED and carries error",
			result:   &contracts.BulkRescrapeMovieResult{Status: models.RescrapeStatusFailed, Error: "boom"},
			movieID:  "IPX-535",
			wantCode: "SCRAPE_FAILED",
			wantArgs: map[string]any{"movie_id": "IPX-535", "error": "boom"},
		},
		{
			name:     "failed without error omits error arg",
			result:   &contracts.BulkRescrapeMovieResult{Status: models.RescrapeStatusFailed},
			movieID:  "IPX-535",
			wantCode: "SCRAPE_FAILED",
			wantArgs: map[string]any{"movie_id": "IPX-535"},
		},
		{
			name:     "non-terminal status returns empty code so Message stays authoritative",
			result:   &contracts.BulkRescrapeMovieResult{Status: models.RescrapeStatusGone},
			movieID:  "IPX-535",
			wantCode: "",
			wantArgs: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, args := rescrapeProgressCode(tc.result, tc.movieID)
			assert.Equal(t, tc.wantCode, code)
			assert.Equal(t, tc.wantArgs, args)
		})
	}
}

func TestRescrapeRejectsUnreadMalformedTrailingPayloadAndReleasesAdmission(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = t.TempDir()
	deps := createTestDeps(t, cfg, "")
	job := deps.JobStore.CreateJobBatch(nil)
	setJobStatus(job, models.JobStatusCompleted)
	router := gin.New()
	RegisterRoutes(router.Group("/api/v1"), testkit.GetTestRuntime(deps))
	path := "/api/v1/batch/" + job.GetID() + "/results/missing/rescrape"
	valid := `{"manual_search_input":"IPX-001"}`

	// A large legal whitespace gap leaves the malformed suffix beyond the
	// first JSON decoder's read-ahead. The shared request preparation must
	// reject it rather than silently proceeding with defaults or a scrape.
	payload := valid + strings.Repeat(" ", 64*1024) + `{"operation_mode":`
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.JSONEq(t, `{"error":"invalid request body"}`, rec.Body.String())
	require.Equal(t, models.JobStatusCompleted, job.GetStatus().Status)

	// The failed request acquired rescrape admission before preparation.
	// Verify that its early return releases the real store lease.
	_, release, err := deps.JobStore.AcquireRescrapeAccess(job.GetID())
	require.NoError(t, err)
	require.NotNil(t, release)
	release()

	// The same ordinary request without the malformed suffix gets past
	// parsing and admission to the expected missing-result response.
	req = httptest.NewRequest(http.MethodPost, path, strings.NewReader(valid))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	require.JSONEq(t, `{"error":"Result missing not found in job"}`, rec.Body.String())
	require.Equal(t, models.JobStatusCompleted, job.GetStatus().Status)
}
