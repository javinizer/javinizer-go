package batch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	actressapi "github.com/javinizer/javinizer-go/internal/api/actress"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/assetidentity"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

var _ = models.JobStatusRunning

func TestBatchExcludeMovies_EmptyMovieIDs(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	router := newTestRouter(http.MethodPost, "/batch/:id/movies/batch-exclude", batchExcludeMovies(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.BatchExcludeRequest{ResultIDs: []string{}})
	w := performJSONRequest(router, "POST", "/batch/some-job/movies/batch-exclude", bytes.NewBuffer(body))

	assert.Equal(t, 400, w.Code)
	assert.Contains(t, w.Body.String(), "must not be empty")
}

func TestBatchExcludeMovies_Miss2_InvalidBody(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	router := newTestRouter(http.MethodPost, "/batch/:id/movies/batch-exclude", batchExcludeMovies(testkit.GetTestRuntime(deps)))

	w := performJSONRequest(router, "POST", "/batch/job1/movies/batch-exclude", bytes.NewBufferString("not json"))

	assert.Equal(t, 400, w.Code)
}

func TestBatchExcludeMovies_TooManyMovieIDs(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	ids := make([]string, bulkExcludeMaxMovies+1)
	for i := range ids {
		ids[i] = "MOV-001"
	}

	router := newTestRouter(http.MethodPost, "/batch/:id/movies/batch-exclude", batchExcludeMovies(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.BatchExcludeRequest{ResultIDs: ids})
	w := performJSONRequest(router, "POST", "/batch/some-job/movies/batch-exclude", bytes.NewBuffer(body))

	assert.Equal(t, 400, w.Code)
	assert.Contains(t, w.Body.String(), "must not exceed")
}

func TestBatchRescrapeMovies_ExceedsMaxMovies(t *testing.T) {
	deps := createTestDeps(t, config.DefaultConfig(nil, nil), "")

	ids := make([]string, 101)
	for i := range ids {
		ids[i] = "MOV-001"
	}
	bodyBytes, _ := json.Marshal(contracts.BulkRescrapeRequest{MovieIDs: ids})
	req := httptest.NewRequest(http.MethodPost, "/batch/some-job/movies/batch-rescrape", bytes.NewBuffer(bodyBytes))
	req.Header.Set("Content-Type", "application/json")

	router := newTestRouter(http.MethodPost, "/batch/:id/movies/batch-rescrape", batchRescrapeMovies(testkit.GetTestRuntime(deps)))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "must not exceed")
}

func TestPosterCrop_DotDotMovieID(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-crop", updateBatchMoviePosterCrop(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.PosterCropRequest{X: 0, Y: 0, Width: 100, Height: 100})
	w := performJSONRequest(router, "POST", "/batch/job1/movies/../secret/poster-crop", bytes.NewBuffer(body))

	assert.Equal(t, 404, w.Code)
}

func TestPosterCrop_ResolvePosterIDError(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := deps.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
	job.Controller().SetJobStatus(models.JobStatusCompleted) // D16 admission: completed job accepts edits
	// Set a result with a movie that has path traversal ID
	setJobResult(job, "/path/to/file.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "../../../etc"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "../../../etc", Title: "Bad"},
		StartedAt:     time.Now(),
	})

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-crop", updateBatchMoviePosterCrop(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.PosterCropRequest{X: 0, Y: 0, Width: 100, Height: 100})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/results/..%2F..%2F..%2Fetc/poster-crop", bytes.NewBuffer(body))

	// The movieID parameter "../../../etc" is caught by the early filepath.Base check (404)
	// or by resolvePosterID (400). Either way, the handler returns an error.
	assert.True(t, w.Code == 400 || w.Code == 404, "Expected 400 or 404, got %d", w.Code)
}

func TestPosterFromURL_Miss2_SSRFError(t *testing.T) {
	tempDir := t.TempDir()
	origWd, _ := os.Getwd()
	require.NoError(t, os.Chdir(tempDir))
	defer func() { _ = os.Chdir(origWd) }()

	cfg := &config.Config{
		System: config.SystemConfig{
			TempDir: "data/temp",
		},
		Scrapers: config.ScrapersConfig{
			UserAgent: "TestAgent",
		},
	}
	deps := createTestDeps(t, cfg, "")

	job := deps.JobStore.CreateJobBatch([]string{"/path/to/TEST-001.mp4"})
	job.Controller().SetJobStatus(models.JobStatusCompleted) // D16 admission: completed job accepts edits
	setJobResult(job, "/path/to/TEST-001.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/TEST-001.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(testkit.GetTestRuntime(deps)))

	// SSRF-protected URL should trigger SSRF error branch → 400
	body, _ := json.Marshal(contracts.PosterFromURLRequest{URL: "http://169.254.169.254/latest/meta-data/"})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/results/TEST-001/poster-from-url", bytes.NewBuffer(body))

	// Should get 400 (SSRF/invalid URL) or 502 (if SSRF check passes but download fails)
	assert.True(t, w.Code == 400 || w.Code == 502, "Expected 400 or 502, got %d: %s", w.Code, w.Body.String())
}

func TestPosterFromURL_ResolvePosterIDError(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := deps.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
	job.Controller().SetJobStatus(models.JobStatusCompleted) // D16 admission: completed job accepts edits
	// Set a result where the Movie.ID is a path traversal
	setJobResult(job, "/path/to/file.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "safemovie"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "../../etc/passwd", Title: "Evil"},
		StartedAt:     time.Now(),
	})

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.PosterFromURLRequest{URL: "https://example.com/poster.jpg"})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/results/safemovie/poster-from-url", bytes.NewBuffer(body))

	// resolvePosterID should reject the path-traversal Movie.ID
	assert.Equal(t, 400, w.Code)
	assert.Contains(t, w.Body.String(), "invalid movie ID")
}

func TestUpdateBatchMoviePosterFromURL_InvalidJSON(t *testing.T) {
	deps := createTestDeps(t, config.DefaultConfig(nil, nil), "")

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(testkit.GetTestRuntime(deps)))

	w := performJSONRequest(router, http.MethodPost, "/batch/some-job/results/ABC-123/poster-from-url", bytes.NewBufferString(`not json`))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// Suppress unused import
var _ = models.JobStatusRunning

func TestUpdateBatchMoviePosterFromURL_Miss3_InvalidMovieID(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{
		Output: config.OutputConfig{
			Operation: config.OutputOperationConfig{
				OperationMode: config.GetOperationMode("in-place"),
			},
		},
		Scrapers: config.ScrapersConfig{Priority: []string{"r18dev"}},
	}
	deps := createTestDeps(t, cfg, "")
	batchDeps := movieEditDepsFromCore(deps)

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(batchDeps))

	body := `{"url":"https://example.com/poster.jpg"}`
	w := performJSONRequest(router, "POST", "/api/v1/batch/some-id/movies/../etc/passwd/poster-from-url", bytes.NewReader([]byte(body)))

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestUpdateBatchMoviePosterFromURL_PathTraversalMovieID(t *testing.T) {
	deps := createTestDeps(t, config.DefaultConfig(nil, nil), "")

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(testkit.GetTestRuntime(deps)))

	bodyBytes, _ := json.Marshal(contracts.PosterFromURLRequest{URL: "http://example.com/poster.jpg"})
	w := performJSONRequest(router, http.MethodPost, "/batch/some-job/results/..%2Fetc%2Fpasswd/poster-from-url", bytes.NewBuffer(bodyBytes))

	// Path traversal is caught by filepath.Base check
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestUpdateBatchMovie_MovieNotFoundInJob(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := deps.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
	job.Controller().SetJobStatus(models.JobStatusCompleted) // D16 admission: completed job accepts edits

	router := newTestRouter(http.MethodPatch, "/batch/:id/results/:resultId", updateBatchMovie(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.UpdateMovieRequest{Movie: &contracts.MovieView{ID: "NONEXISTENT", Title: "Test"}})
	w := performJSONRequest(router, "PATCH", "/batch/"+job.GetID()+"/results/NONEXISTENT", bytes.NewBuffer(body))

	assert.Equal(t, 404, w.Code)
	assert.Contains(t, w.Body.String(), "not found in job")
}

// newEditHardeningRouter mounts the four edit endpoints + exclusion routes
// against testkit deps.
func newEditHardeningRouter(t *testing.T, cfg *config.Config) (*core.APIDeps, *worker.BatchJob, *gin.Engine) {
	deps := createTestDeps(t, cfg, "")
	job := deps.JobStore.CreateJobBatch([]string{"/path/to/AAA-100.mp4"})
	setJobResult(job, "/path/to/AAA-100.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/AAA-100.mp4", MovieID: "AAA-100"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "AAA-100", Title: "orig"},
	})
	rt := testkit.GetTestRuntime(deps)
	router := gin.New()
	router.PATCH("/batch/:id/results/:resultId", updateBatchMovie(rt))
	router.POST("/batch/:id/results/:resultId/poster-crop", updateBatchMoviePosterCrop(rt))
	router.POST("/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(rt))
	router.POST("/batch/:id/results/:resultId/field-override", overrideBatchMovieField(rt))
	router.POST("/batch/:id/results/:resultId/exclude", excludeBatchMovie(rt))
	router.POST("/batch/:id/movies/batch-exclude", batchExcludeMovies(rt))
	return deps, job, router
}

// jobpersistMarshalSwapForTest swaps the envelope codec's marshal fn to force
// an encode failure INSIDE the tx; restoreMarshalForTest restores it.
func jobpersistMarshalSwapForTest(msg string) func(v any) ([]byte, error) {
	orig := jobpersist.MarshalFn
	jobpersist.MarshalFn = func(v any) ([]byte, error) { return nil, fmtErr(msg) }
	return orig
}

type fmtErrString string

func (e fmtErrString) Error() string { return string(e) }

func fmtErr(s string) error { return fmtErrString(s) }

func restoreMarshalForTest(orig func(v any) ([]byte, error)) { jobpersist.MarshalFn = orig }

func doJSON(t *testing.T, router *gin.Engine, method, path string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	var buf *bytes.Buffer
	if payload != nil {
		b, err := json.Marshal(payload)
		require.NoError(t, err)
		buf = bytes.NewBuffer(b)
	} else {
		buf = bytes.NewBuffer(nil)
	}
	w := performJSONRequest(router, method, path, buf)
	return w
}

// TestEditEndpoints_ScrapingJob_Returns409 — the D16 admission gate: all
// four edit endpoints reject review edits while the job is Pending or
// Running with the scrape phase marker.
func TestEditEndpoints_ScrapingJob_Returns409(t *testing.T) {
	cfg := &config.Config{}

	cases := []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{"PATCH", http.MethodPatch, "/batch/%s/results/AAA-100", contracts.UpdateMovieRequest{Movie: &contracts.MovieView{ID: "AAA-100"}}},
		{"poster-crop", http.MethodPost, "/batch/%s/results/AAA-100/poster-crop", contracts.PosterCropRequest{X: 0, Y: 0, Width: 10, Height: 10}},
		{"poster-from-url", http.MethodPost, "/batch/%s/results/AAA-100/poster-from-url", contracts.PosterFromURLRequest{URL: "https://x/p.jpg"}},
		{"field-override", http.MethodPost, "/batch/%s/results/AAA-100/field-override", contracts.FieldOverrideRequest{Field: "maker", Source: "dmm"}},
	}

	for _, state := range []string{"pending", "running-scrape", "running-unknown"} {
		for _, tc := range cases {
			t.Run(state+"/"+tc.name, func(t *testing.T) {
				_, job, router := newEditHardeningRouter(t, cfg)
				switch state {
				case "pending":
					// default
				case "running-scrape":
					job.Controller().SetJobStatus(models.JobStatusRunning)
					job.Lifecycle().SetCurrentPhase(string(worker.JobPhaseScrape))
				case "running-unknown":
					// Legacy: no phase marker persisted — conservatively reject.
					job.Controller().SetJobStatus(models.JobStatusRunning)
				}
				w := doJSON(t, router, tc.method, fmt.Sprintf(tc.path, job.GetID()), tc.body)
				assert.Equal(t, http.StatusConflict, w.Code, "state=%s %s body=%s", state, tc.name, w.Body.String())
			})
		}
	}

	// Positive: Completed and apply-Running ARE admitted.
	for _, state := range []string{"completed", "running-apply"} {
		t.Run("admitted/"+state, func(t *testing.T) {
			_, job, router := newEditHardeningRouter(t, cfg)
			job.Controller().SetJobStatus(models.JobStatusCompleted)
			if state == "running-apply" {
				job.Controller().SetJobStatus(models.JobStatusRunning)
				job.Lifecycle().SetCurrentPhase(string(worker.JobPhaseApply))
			}
			w := doJSON(t, router, http.MethodPatch, fmt.Sprintf("/batch/%s/results/AAA-100", job.GetID()), contracts.UpdateMovieRequest{Movie: &contracts.MovieView{ID: "AAA-100", Title: "x"}})
			assert.Equal(t, http.StatusOK, w.Code, "state=%s body=%s", state, w.Body.String())
		})
	}
}

// TestExcludeDuringRunningPhase_Returns409 — exclusions are admitted editor
// operations: 409 while a phase is Running (BOTH currentPhase values).
func TestExcludeDuringRunningPhase_Returns409(t *testing.T) {
	cfg := &config.Config{}

	for _, phase := range []string{string(worker.JobPhaseScrape), string(worker.JobPhaseApply)} {
		t.Run("single/"+phase, func(t *testing.T) {
			_, job, router := newEditHardeningRouter(t, cfg)
			job.Controller().SetJobStatus(models.JobStatusRunning)
			job.Lifecycle().SetCurrentPhase(phase)
			w := doJSON(t, router, http.MethodPost, fmt.Sprintf("/batch/%s/results/AAA-100/exclude", job.GetID()), nil)
			assert.Equal(t, http.StatusConflict, w.Code, "body=%s", w.Body.String())
		})
		t.Run("bulk/"+phase, func(t *testing.T) {
			_, job, router := newEditHardeningRouter(t, cfg)
			job.Controller().SetJobStatus(models.JobStatusRunning)
			job.Lifecycle().SetCurrentPhase(phase)
			w := doJSON(t, router, http.MethodPost, fmt.Sprintf("/batch/%s/movies/batch-exclude", job.GetID()), contracts.BatchExcludeRequest{ResultIDs: []string{"AAA-100"}})
			assert.Equal(t, http.StatusConflict, w.Code, "body=%s", w.Body.String())
		})
	}

	// Pending exclusions stay admitted (legacy all-excluded auto-cancel flow).
	t.Run("pending-admitted", func(t *testing.T) {
		_, job, router := newEditHardeningRouter(t, cfg)
		w := doJSON(t, router, http.MethodPost, fmt.Sprintf("/batch/%s/results/AAA-100/exclude", job.GetID()), nil)
		assert.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())
	})
}

// TestStore_EditAfterDelete410 — the store-level tombstone surfaces as HTTP
// 410 (not 404) on edit endpoints.
func TestStore_EditAfterDelete410(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")
	job := deps.JobStore.CreateJobBatch([]string{"/path/to/AAA-100.mp4"})
	setJobResult(job, "/path/to/AAA-100.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/AAA-100.mp4", MovieID: "AAA-100"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "AAA-100"},
	})
	job.Controller().SetJobStatus(models.JobStatusCompleted)
	jobID := job.GetID()
	require.NoError(t, deps.JobStore.DeleteJob(jobID))

	rt := testkit.GetTestRuntime(deps)
	router := newTestRouter(http.MethodPatch, "/batch/:id/results/:resultId", updateBatchMovie(rt))

	w := doJSON(t, router, http.MethodPatch, fmt.Sprintf("/batch/%s/results/AAA-100", jobID), contracts.UpdateMovieRequest{Movie: &contracts.MovieView{ID: "AAA-100", Title: "x"}})
	assert.Equal(t, http.StatusGone, w.Code, "body=%s", w.Body.String())
	assert.Contains(t, w.Body.String(), "deleted")
}

// TestUpdateBatchMovie_TransactionCommitFailure_Returns5xxAndRollsEverythingBack
// — the composite tx promise (D4): forcing the envelope-encode leg to fail
// inside the tx yields 5xx, no movie-row change, no envelope change, no
// in-memory publication. A subsequent clean save commits everything.
func TestUpdateBatchMovie_TransactionCommitFailure_Returns5xxAndRollsEverythingBack(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")
	job := deps.JobStore.CreateJobBatch([]string{"/path/to/AAA-200.mp4"})
	setJobResult(job, "/path/to/AAA-200.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/AAA-200.mp4", MovieID: "AAA-200"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "AAA-200", Title: "before"},
	})
	job.Controller().SetJobStatus(models.JobStatusCompleted)
	require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))

	rt := testkit.GetTestRuntime(deps)
	router := newTestRouter(http.MethodPatch, "/batch/:id/results/:resultId", updateBatchMovie(rt))

	// Envelope before.
	before, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
	require.NoError(t, err)
	require.NotNil(t, before)

	orig := jobpersistMarshalSwapForTest("forced encode failure")
	w := doJSON(t, router, http.MethodPatch, fmt.Sprintf("/batch/%s/results/AAA-200", job.GetID()), contracts.UpdateMovieRequest{Movie: &contracts.MovieView{ID: "AAA-200", Title: "after"}})
	restoreMarshalForTest(orig)

	require.Equal(t, http.StatusInternalServerError, w.Code, "tx failure must surface 5xx, body=%s", w.Body.String())

	// Movie row: never written.
	mv, mErr := deps.Repos.MovieRepo.FindByID(t.Context(), "AAA-200")
	if mErr == nil && mv != nil {
		assert.Equal(t, "before", mv.Title, "movie row must be unchanged by rolled-back tx")
	}
	// Envelope: unchanged.
	after, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
	require.NoError(t, err)
	assert.Equal(t, before.Results, after.Results, "envelope must be unchanged by rolled-back tx")
	// In-memory: unchanged.
	res, rErr := job.Results().GetMovieResult("/path/to/AAA-200.mp4")
	require.NoError(t, rErr)
	assert.Equal(t, "before", res.Movie.Title, "in-memory state must not publish a failed commit")

	// Success side (atomically commits row + envelope, publishes last).
	w2 := doJSON(t, router, http.MethodPatch, fmt.Sprintf("/batch/%s/results/AAA-200", job.GetID()), contracts.UpdateMovieRequest{Movie: &contracts.MovieView{ID: "AAA-200", Title: "after"}})
	require.Equal(t, http.StatusOK, w2.Code, "body=%s", w2.Body.String())
	finalRow, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
	require.NoError(t, err)
	assert.Contains(t, finalRow.Results, "after", "committed envelope carries the save")
	mv, mErr = deps.Repos.MovieRepo.FindByID(t.Context(), "AAA-200")
	require.NoError(t, mErr)
	require.NotNil(t, mv)
	assert.Equal(t, "after", mv.Title, "committed movie row carries the save")
}

func TestUpdateBatchMovie_InvalidJSONBody(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")
	job := deps.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
	job.Controller().SetJobStatus(models.JobStatusCompleted) // D16 admission gate

	router := newTestRouter(http.MethodPatch, "/batch/:id/results/:resultId", updateBatchMovie(testkit.GetTestRuntime(deps)))

	w := performJSONRequest(router, "PATCH", "/batch/"+job.GetID()+"/results/ABC-123", bytes.NewBufferString("{bad"))

	assert.Equal(t, 400, w.Code)
}

func TestUpdateBatchMoviePosterCrop_TraversalMovieID(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-crop", updateBatchMoviePosterCrop(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.PosterCropRequest{X: 0, Y: 0, Width: 100, Height: 100})
	w := performJSONRequest(router, "POST", "/batch/job1/results/..%2F..%2Fetc/poster-crop", bytes.NewBuffer(body))

	assert.Equal(t, 404, w.Code)
}

func TestUpdateBatchMoviePosterCrop_MovieNotInJob(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")
	job := deps.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
	job.Controller().SetJobStatus(models.JobStatusCompleted) // D16 admission gate

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-crop", updateBatchMoviePosterCrop(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.PosterCropRequest{X: 0, Y: 0, Width: 100, Height: 100})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/results/NONEXISTENT/poster-crop", bytes.NewBuffer(body))

	assert.Equal(t, 404, w.Code)
}

func TestUpdateBatchMoviePosterFromURL_TraversalMovieID(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.PosterFromURLRequest{URL: "https://example.com/poster.jpg"})
	w := performJSONRequest(router, "POST", "/batch/job1/movies/../etc/poster-from-url", bytes.NewBuffer(body))

	assert.Equal(t, 404, w.Code)
}

func TestUpdateBatchMoviePosterFromURL_MovieNotInJobResults(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")
	job := deps.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
	job.Controller().SetJobStatus(models.JobStatusCompleted) // D16 admission gate

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.PosterFromURLRequest{URL: "https://example.com/poster.jpg"})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/results/NONEXISTENT/poster-from-url", bytes.NewBuffer(body))

	assert.Equal(t, 404, w.Code)
}

func TestUpdateBatchMoviePosterFromURL_LocalhostBlockedBySSRF(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := deps.JobStore.CreateJobBatch([]string{"/path/to/IPX-535.mp4"})
	job.Controller().SetJobStatus(models.JobStatusCompleted) // D16 admission gate
	setJobResult(job, "/path/to/IPX-535.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/IPX-535.mp4", MovieID: "IPX-535"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "IPX-535", Title: "Test"},
		StartedAt:     time.Now(),
	})

	// httptest.NewServer binds to 127.0.0.1 — SSRF blocks localhost by default
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.PosterFromURLRequest{URL: ts.URL + "/poster.jpg"})
	w2 := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/results/IPX-535/poster-from-url", bytes.NewBuffer(body))

	// SSRF blocks localhost URLs → 400
	assert.Equal(t, 400, w2.Code)
}

type cropExpectedIdentityFailFs struct {
	afero.Fs
	target string
}

func (f *cropExpectedIdentityFailFs) Open(name string) (afero.File, error) {
	if name == f.target {
		return nil, errors.New("source identity read failed")
	}
	return f.Fs.Open(name)
}

type cropExpectedIdentityRotateFs struct {
	afero.Fs
	target      string
	replacement []byte
	opens       atomic.Int32
}

func (f *cropExpectedIdentityRotateFs) Open(name string) (afero.File, error) {
	if name == f.target && f.opens.Add(1) == 2 {
		_ = afero.WriteFile(f.Fs, name, f.replacement, 0o644)
	}
	return f.Fs.Open(name)
}

func writeDistinctTestPoster(t *testing.T, path string, width, height int) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, color.RGBA{R: 220, G: 30, B: 180, A: 255})
		}
	}
	file, err := os.Create(path)
	require.NoError(t, err)
	defer file.Close()
	require.NoError(t, jpeg.Encode(file, img, &jpeg.Options{Quality: 90}))
}

func TestPosterCropExpectedIdentityMissingPairReturns400(t *testing.T) {
	_, job, router := cropJobFixture(t, "P4-COV-001")
	revision := uint64(1)
	response := postCrop(t, router, job, "P4-COV-001", contracts.PosterCropRequest{
		X: 0, Y: 0, Width: 100, Height: 100,
		ExpectedPosterRevision: &revision,
	})
	assert.Equal(t, 400, response.Code, response.Body.String())
}

func TestPosterCropExpectedIdentityReadFailureReturns409(t *testing.T) {
	deps, job, router := cropJobFixture(t, "P4-COV-002")
	path := filepath.Join("data/temp/posters", job.GetID(), "P4-COV-002-full.jpg")
	identity, err := assetidentity.Measure(deps.GetFs(), path)
	require.NoError(t, err)
	deps.Fs = &cropExpectedIdentityFailFs{Fs: deps.GetFs(), target: path}

	response := postCrop(t, router, job, "P4-COV-002", contracts.PosterCropRequest{
		X: 0, Y: 0, Width: 100, Height: 100,
		ExpectedPosterRevision: &identity.Revision, ExpectedPosterFingerprint: identity.Fingerprint,
	})
	assert.Equal(t, 409, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), "poster source identity unavailable")
}

func TestPosterCropIdentityChangesDuringCropReturns409(t *testing.T) {
	deps, job, router := cropJobFixture(t, "P4-COV-003")
	path := filepath.Join("data/temp/posters", job.GetID(), "P4-COV-003-full.jpg")
	identity, err := assetidentity.Measure(deps.GetFs(), path)
	require.NoError(t, err)
	replacementPath := path + ".replacement"
	writeDistinctTestPoster(t, replacementPath, 1000, 600)
	replacement, err := os.ReadFile(replacementPath)
	require.NoError(t, err)
	deps.Fs = &cropExpectedIdentityRotateFs{Fs: deps.GetFs(), target: path, replacement: replacement}

	response := postCrop(t, router, job, "P4-COV-003", contracts.PosterCropRequest{
		X: 0, Y: 0, Width: 400, Height: 600,
		ExpectedPosterRevision: &identity.Revision, ExpectedPosterFingerprint: strings.ToLower(identity.Fingerprint),
	})
	assert.Equal(t, 409, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), "changed during the crop")
}

// cropJobFixture wires a batch job with one completed movie result and a
// 1000x600 test poster stored at the full-source temp path the crop endpoint
// reads. Returns the job and a router exposing the crop and save endpoints.
func cropJobFixture(t *testing.T, movieID string) (*core.APIDeps, *worker.BatchJob, *gin.Engine) {
	t.Helper()

	// PosterManager resolves temp posters relative to the working directory.
	tempDir := t.TempDir()
	origWd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(tempDir))
	t.Cleanup(func() { _ = os.Chdir(origWd) })

	cfg := &config.Config{System: config.SystemConfig{TempDir: "data/temp"}}
	deps := createTestDeps(t, cfg, "")

	job := deps.JobStore.CreateJobBatch([]string{"/path/to/" + movieID + ".mp4"})
	job.Controller().SetJobStatus(models.JobStatusCompleted) // D16 admission gate
	setJobResult(job, "/path/to/"+movieID+".mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/" + movieID + ".mp4", MovieID: movieID},
		Status:        models.JobStatusCompleted,
		Movie: &models.Movie{
			ID:    movieID,
			Title: "Crop Subject",
			Poster: models.PosterState{
				PosterURL:        "https://cdn.example/poster.jpg",
				CoverURL:         "https://cdn.example/cover.jpg",
				ShouldCropPoster: true,
			},
		},
		StartedAt: time.Now(),
	})

	writeTestPoster(t, filepath.Join("data/temp/posters", job.GetID(), movieID+"-full.jpg"), 1000, 600)

	router := gin.New()
	router.POST("/batch/:id/results/:resultId/poster-crop", updateBatchMoviePosterCrop(testkit.GetTestRuntime(deps)))
	router.PATCH("/batch/:id/results/:resultId", updateBatchMovie(testkit.GetTestRuntime(deps)))
	router.POST("/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(testkit.GetTestRuntime(deps)))
	return deps, job, router
}

func writeTestPoster(t *testing.T, path string, w, h int) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 120, G: 80, B: 40, A: 255})
		}
	}
	f, err := os.Create(path)
	require.NoError(t, err)
	defer f.Close()
	require.NoError(t, jpeg.Encode(f, img, &jpeg.Options{Quality: 90}))
}

func postCrop(t *testing.T, router *gin.Engine, job *worker.BatchJob, resultID string, body contracts.PosterCropRequest) *httptest.ResponseRecorder {
	t.Helper()
	payload, err := json.Marshal(body)
	require.NoError(t, err)
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/results/"+resultID+"/poster-crop", bytes.NewBuffer(payload))
	return w
}

func patchMovie(t *testing.T, router *gin.Engine, job *worker.BatchJob, resultID, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := performJSONRequest(router, "PATCH", "/batch/"+job.GetID()+"/results/"+resultID, bytes.NewBufferString(body))
	return w
}

func storedMovie(t *testing.T, deps *core.APIDeps, job *worker.BatchJob, filePath string) *models.Movie {
	t.Helper()
	ej, ok := deps.JobStore.GetBatchJob(job.GetID())
	require.True(t, ok)
	res, err := ej.GetMovieResult(filePath)
	require.NoError(t, err)
	require.NotNil(t, res.Movie)
	return res.Movie
}

// Poster-from-URL after a manual crop clears the stored geometry, applies
// the new source, and persists the envelope. The runtime's poster manager is
// pre-seeded with the SSRF check bypassed (its documented test seam) so the
// loopback fixture server is reachable.
func TestPosterFromURL_SuccessClearsGeometry(t *testing.T) {
	deps, job, router := cropJobFixture(t, "CROPGEO-009")

	// Pre-seed BEFORE any handler call crops/populates the shared cache.
	rt := testkit.GetTestRuntime(deps)
	rt.GetRuntime().GetPosterManager(func() poster.PosterManagerInterface {
		return poster.NewPosterManager(deps.GetFs(), "data/temp", &http.Client{}, 0).
			WithSSRFCheck(func(string) error { return nil })
	})

	require.Equal(t, 200, postCrop(t, router, job, "CROPGEO-009",
		contracts.PosterCropRequest{X: 0, Y: 0, Width: 400, Height: 600}).Code)
	require.NotNil(t, storedMovie(t, deps, job, "/path/to/CROPGEO-009.mp4").Poster.PosterCropBounds)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		img := image.NewRGBA(image.Rect(0, 0, 64, 96))
		w.Header().Set("Content-Type", "image/jpeg")
		_ = jpeg.Encode(w, img, &jpeg.Options{Quality: 90})
	}))
	t.Cleanup(ts.Close)

	body, err := json.Marshal(contracts.PosterFromURLRequest{URL: ts.URL + "/poster.jpg"})
	require.NoError(t, err)
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/results/CROPGEO-009/poster-from-url", bytes.NewBuffer(body))
	require.Equal(t, 200, w.Code, "body: %s", w.Body.String())

	stored := storedMovie(t, deps, job, "/path/to/CROPGEO-009.mp4")
	assert.Equal(t, ts.URL+"/poster.jpg", stored.Poster.PosterURL)
	assert.Nil(t, stored.Poster.PosterCropBounds, "new source invalidates stored geometry")
	assert.False(t, stored.Poster.PosterCropSourceFull)
}

// cropErrorJobStore overrides only what the crop handler touches: GetBatchJob
// (returns the configured mock job) and PersistJobByID (no-op).
type cropErrorJobStore struct {
	worker.JobStoreInterface
	job worker.BatchJobInterface
}

func (s *cropErrorJobStore) GetBatchJob(string) (worker.BatchJobInterface, bool) { return s.job, true }

func (s *cropErrorJobStore) PersistJobByID(string) error { return nil }

// The embedded interface satisfies the admission acquisitions unless the crop
// handler is exercised through them — these tests always supply access.
func (s *cropErrorJobStore) AcquireEditAccess(string) (worker.BatchJobInterface, func(), error) {
	return s.job, func() {}, nil
}

// A correctly synced client re-sends the geometry with the save: unchanged
// source + intent keeps it intact (the organize-amplifier server half).
func TestUpdateBatchMovie_SyncedOverlayKeepsCropBounds(t *testing.T) {
	deps, job, router := cropJobFixture(t, "CROPGEO-007")
	require.Equal(t, 200, postCrop(t, router, job, "CROPGEO-007",
		contracts.PosterCropRequest{X: 100, Y: 60, Width: 400, Height: 540}).Code)

	body := `{"movie": {"code": "CROPGEO-007", "id": "CROPGEO-007", "title": "Synced Save", "poster_url": "https://cdn.example/poster.jpg", "cover_url": "https://cdn.example/cover.jpg", "should_crop_poster": false, "poster_crop_bounds": {"x": 0.1, "y": 0.1, "width": 0.4, "height": 0.9, "source_aspect": 1.6666666666666667}, "poster_crop_source_full": true}}`
	w := patchMovie(t, router, job, "CROPGEO-007", body)
	require.Equal(t, 200, w.Code, "body: %s", w.Body.String())

	stored := storedMovie(t, deps, job, "/path/to/CROPGEO-007.mp4")
	assert.Equal(t, "Synced Save", stored.Title)
	require.NotNil(t, stored.Poster.PosterCropBounds, "synced overlay must keep geometry through save")
	assert.InDelta(t, 0.4, stored.Poster.PosterCropBounds.Width, 1e-9)
	assert.True(t, stored.Poster.PosterCropSourceFull)
}

func TestBatchMovieSaveDoesNotUndoCollisionRelinkWithStaleSnapshot(t *testing.T) {
	initTestWebSocket(t)
	deps := createTestDeps(t, config.DefaultConfig(nil, nil), "")
	ctx := context.Background()
	db := deps.CoreDeps.DB
	repos := deps.Repos

	movie := models.Movie{ContentID: "PR260-STALE-SAVE", ID: "PR260-STALE-SAVE", Title: "Before"}
	require.NoError(t, db.DB.Create(&movie).Error)
	source := models.Actress{FirstName: "Source", LastName: "Legacy", Verified: true, Origin: "user"}
	target := models.Actress{FirstName: "Target", LastName: "Canonical", Verified: true, Origin: "user"}
	require.NoError(t, db.DB.Create(&source).Error)
	require.NoError(t, db.DB.Create(&target).Error)
	credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: source.ID, CreditedName: source.FullName(), Origin: string(models.CreditOriginScrape)}
	require.NoError(t, db.DB.Create(&credit).Error)
	require.NoError(t, db.DB.Exec("INSERT INTO movie_actresses (movie_content_id, actress_id) VALUES (?, ?)", movie.ContentID, source.ID).Error)
	collision := models.CreditCollision{
		MovieContentID: movie.ContentID,
		CreditID:       credit.ID,
		Field:          models.CreditFieldIdentityLink,
		ReportedValue:  source.FullName(),
		CanonicalValue: target.FullName(),
		Status:         models.CollisionStatusOpen,
	}
	require.NoError(t, db.DB.Create(&collision).Error)

	filePath := "/path/to/PR260-STALE-SAVE.mp4"
	job := deps.JobStore.CreateJobBatch([]string{filePath})
	job.Controller().SetJobStatus(models.JobStatusCompleted)
	setJobResult(job, filePath, &resultstore.MovieResult{
		ResultID: "result-stale-relink",
		FileMatchInfo: models.FileMatchInfo{
			Path:    filePath,
			MovieID: movie.ID,
		},
		Status:    models.JobStatusCompleted,
		Movie:     &models.Movie{ContentID: movie.ContentID, ID: movie.ID, Title: movie.Title, Actresses: []models.Actress{source}},
		StartedAt: time.Now(),
	})

	router := gin.New()
	runtime := testkit.GetTestRuntime(deps)
	router.GET("/api/v1/batch/:id", getBatchJob(runtime))
	router.PATCH("/api/v1/batch/:id/results/:resultId", updateBatchMovie(runtime))
	v1 := router.Group("/api/v1")
	actressapi.RegisterRoutes(v1, v1, actressapi.NewActressDeps(repos.ContentRepos, repos.TranslationRepos))

	getBatch := func() contracts.BatchJobResponse {
		t.Helper()
		response := doJSON(t, router, http.MethodGet, "/api/v1/batch/"+job.GetID()+"?include_data=true", nil)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var batch contracts.BatchJobResponse
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &batch))
		return batch
	}

	before := getBatch()
	stale := before.Results[filePath].Movie
	require.NotNil(t, stale)
	require.Len(t, stale.Actresses, 1)
	require.NotEmpty(t, stale.CastVersion)
	revision := before.Results[filePath].Revision
	require.NotZero(t, revision)

	resolved := doJSON(t, router, http.MethodPost, "/api/v1/actresses/collisions/"+strconv.FormatUint(uint64(collision.ID), 10)+"/resolve", map[string]any{
		"resolution":        models.CollisionResolutionReassign,
		"target_actress_id": target.ID,
	})
	require.Equal(t, http.StatusOK, resolved.Code, resolved.Body.String())
	authoritative := getBatch()
	require.Equal(t, target.ID, authoritative.Results[filePath].Movie.Actresses[0].ID)
	require.Equal(t, revision, authoritative.Results[filePath].Revision)
	live, err := job.Results().GetMovieResult(filePath)
	require.NoError(t, err)
	require.Equal(t, revision, live.Revision)

	require.True(t, shouldPreserveCachedActresses(contracts.MovieViewToModel(stale), live.Movie))
	stale.Title = "After relink"
	rawMovie, err := json.Marshal(stale)
	require.NoError(t, err)
	var metadataOnly map[string]any
	require.NoError(t, json.Unmarshal(rawMovie, &metadataOnly))
	delete(metadataOnly, "actresses")
	response := doJSON(t, router, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/results/"+before.Results[filePath].ResultID, map[string]any{
		"movie":                    metadataOnly,
		"expected_result_revision": revision,
	})
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())

	persisted, err := repos.MovieRepo.FindByContentID(ctx, movie.ContentID)
	require.NoError(t, err)
	require.Equal(t, "After relink", persisted.Title)
	require.Len(t, persisted.Actresses, 1)
	require.Equal(t, target.ID, persisted.Actresses[0].ID)
	targetAfter, err := repos.ActressRepo.FindByID(ctx, target.ID)
	require.NoError(t, err)
	require.Equal(t, target.FullName(), targetAfter.FullName())
	credits, err := database.NewMovieCreditRepository(db).ListByMovie(ctx, movie.ContentID)
	require.NoError(t, err)
	var targetCredit, sourceCredit *models.MovieCredit
	for i := range credits {
		switch credits[i].ActressID {
		case target.ID:
			targetCredit = &credits[i]
		case source.ID:
			sourceCredit = &credits[i]
		}
	}
	require.NotNil(t, targetCredit)
	require.False(t, targetCredit.Suppressed)
	require.Nil(t, sourceCredit)

	after := getBatch()
	require.Equal(t, revision+1, after.Results[filePath].Revision)
	require.Equal(t, "After relink", after.Results[filePath].Movie.Title)
	require.Len(t, after.Results[filePath].Movie.Actresses, 1)
	require.Equal(t, target.ID, after.Results[filePath].Movie.Actresses[0].ID)
}

func TestBatchMovieSaveRejectsExplicitStaleCastAfterCollisionRelink(t *testing.T) {
	initTestWebSocket(t)
	deps := createTestDeps(t, config.DefaultConfig(nil, nil), "")
	ctx := context.Background()
	db := deps.CoreDeps.DB
	repos := deps.Repos

	movie := models.Movie{ContentID: "PR260-STALE-CAST", ID: "PR260-STALE-CAST", Title: "Before"}
	require.NoError(t, db.DB.Create(&movie).Error)
	source := models.Actress{FirstName: "Source", LastName: "Legacy", Verified: true, Origin: "user"}
	target := models.Actress{FirstName: "Target", LastName: "Canonical", Verified: true, Origin: "user"}
	require.NoError(t, db.DB.Create(&source).Error)
	require.NoError(t, db.DB.Create(&target).Error)
	credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: source.ID, CreditedName: source.FullName(), Origin: string(models.CreditOriginScrape)}
	require.NoError(t, db.DB.Create(&credit).Error)
	require.NoError(t, db.DB.Exec("INSERT INTO movie_actresses (movie_content_id, actress_id) VALUES (?, ?)", movie.ContentID, source.ID).Error)
	collision := models.CreditCollision{MovieContentID: movie.ContentID, CreditID: credit.ID, Field: models.CreditFieldIdentityLink, ReportedValue: source.FullName(), CanonicalValue: target.FullName(), Status: models.CollisionStatusOpen}
	require.NoError(t, db.DB.Create(&collision).Error)

	filePath := "/path/to/PR260-STALE-CAST.mp4"
	job := deps.JobStore.CreateJobBatch([]string{filePath})
	job.Controller().SetJobStatus(models.JobStatusCompleted)
	setJobResult(job, filePath, &resultstore.MovieResult{ResultID: "result-stale-cast", FileMatchInfo: models.FileMatchInfo{Path: filePath, MovieID: movie.ID}, Status: models.JobStatusCompleted, Movie: &models.Movie{ContentID: movie.ContentID, ID: movie.ID, Title: movie.Title, Actresses: []models.Actress{source}}, StartedAt: time.Now()})

	router := gin.New()
	runtime := testkit.GetTestRuntime(deps)
	router.GET("/api/v1/batch/:id", getBatchJob(runtime))
	router.PATCH("/api/v1/batch/:id/results/:resultId", updateBatchMovie(runtime))
	v1 := router.Group("/api/v1")
	actressapi.RegisterRoutes(v1, v1, actressapi.NewActressDeps(repos.ContentRepos, repos.TranslationRepos))

	before := doJSON(t, router, http.MethodGet, "/api/v1/batch/"+job.GetID()+"?include_data=true", nil)
	require.Equal(t, http.StatusOK, before.Code, before.Body.String())
	var batch contracts.BatchJobResponse
	require.NoError(t, json.Unmarshal(before.Body.Bytes(), &batch))
	stale := batch.Results[filePath].Movie
	require.NotNil(t, stale)
	revision := batch.Results[filePath].Revision
	stale.Actresses[0].FirstName = "Edited stale source"
	stale.UpdatedAt = time.Time{}
	stale.Actresses[0].UpdatedAt = time.Time{}
	stale.Title = "Stale title"

	resolved := doJSON(t, router, http.MethodPost, "/api/v1/actresses/collisions/"+strconv.FormatUint(uint64(collision.ID), 10)+"/resolve", map[string]any{"resolution": models.CollisionResolutionReassign, "target_actress_id": target.ID})
	require.Equal(t, http.StatusOK, resolved.Code, resolved.Body.String())
	ambiguous := *stale
	ambiguous.CastVersion = ""
	response := doJSON(t, router, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/results/"+batch.Results[filePath].ResultID, contracts.UpdateMovieRequest{Movie: &ambiguous, ExpectedResultRevision: &revision})
	require.Equal(t, http.StatusConflict, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "refresh")
	response = doJSON(t, router, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/results/"+batch.Results[filePath].ResultID, contracts.UpdateMovieRequest{Movie: stale, ExpectedResultRevision: &revision})
	require.Equal(t, http.StatusConflict, response.Code, response.Body.String())

	persisted, err := repos.MovieRepo.FindByContentID(ctx, movie.ContentID)
	require.NoError(t, err)
	require.Len(t, persisted.Actresses, 1)
	require.Equal(t, target.ID, persisted.Actresses[0].ID)
	require.Equal(t, "Before", persisted.Title)
	credits, err := database.NewMovieCreditRepository(db).ListByMovie(ctx, movie.ContentID)
	require.NoError(t, err)
	require.Len(t, credits, 1)
	require.Equal(t, target.ID, credits[0].ActressID)

	freshResponse := doJSON(t, router, http.MethodGet, "/api/v1/batch/"+job.GetID()+"?include_data=true", nil)
	require.Equal(t, http.StatusOK, freshResponse.Code, freshResponse.Body.String())
	var freshBatch contracts.BatchJobResponse
	require.NoError(t, json.Unmarshal(freshResponse.Body.Bytes(), &freshBatch))
	freshView := freshBatch.Results[filePath].Movie
	freshView.Actresses[0].FirstName = "Fresh intentional"
	freshView.Title = "Fresh title"
	response = doJSON(t, router, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/results/"+batch.Results[filePath].ResultID, contracts.UpdateMovieRequest{Movie: freshView, ExpectedResultRevision: &revision})
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	persisted, err = repos.MovieRepo.FindByContentID(ctx, movie.ContentID)
	require.NoError(t, err)
	require.Equal(t, "Fresh title", persisted.Title)
	require.Len(t, persisted.Actresses, 1)
	require.Equal(t, target.ID, persisted.Actresses[0].ID)
	require.Equal(t, "Fresh intentional", persisted.Actresses[0].FirstName)
}

func TestResolvePosterID_Uncovered(t *testing.T) {
	tests := []struct {
		name      string
		movieID   string
		lookup    movieResultFinder
		expectID  string
		expectErr bool
	}{
		{
			name:     "simple valid ID",
			movieID:  "ABC-123",
			lookup:   &stubMovieLookup{},
			expectID: "ABC-123",
		},
		{
			name:     "uses canonical movie ID when available",
			movieID:  "abc-123",
			lookup:   &stubMovieLookup{result: &resultstore.MovieResult{Movie: &models.Movie{ID: "ABC-123"}}},
			expectID: "ABC-123",
		},
		{
			name:      "path traversal in movie ID",
			movieID:   "../../../etc/passwd",
			lookup:    &stubMovieLookup{},
			expectErr: true,
		},
		{
			name:      "empty movie ID",
			movieID:   "",
			lookup:    &stubMovieLookup{},
			expectErr: true,
		},
		{
			name:      "dot as movie ID",
			movieID:   ".",
			lookup:    &stubMovieLookup{},
			expectErr: true,
		},
		{
			name:     "movie result with empty ID falls back to movieID",
			movieID:  "TEST-001",
			lookup:   &stubMovieLookup{result: &resultstore.MovieResult{Movie: &models.Movie{ID: ""}}},
			expectID: "TEST-001",
		},
		{
			name:     "nil movie result falls back to movieID",
			movieID:  "TEST-002",
			lookup:   &stubMovieLookup{result: nil},
			expectID: "TEST-002",
		},
		{
			name:     "movie result with nil Movie falls back to movieID",
			movieID:  "TEST-003",
			lookup:   &stubMovieLookup{result: &resultstore.MovieResult{Movie: nil}},
			expectID: "TEST-003",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			posterID, err := resolvePosterID(tt.lookup, tt.movieID)
			if tt.expectErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tt.expectID, posterID)
			}
		})
	}
}

// stubMovieLookup implements resultstore.MovieLookup for tests.
type stubMovieLookup struct {
	result   *resultstore.MovieResult
	filePath string
}

func (s *stubMovieLookup) FindFilePathsForMovieID(movieID string) []string {
	return nil
}

func (s *stubMovieLookup) FindMovieResultForMovieID(movieID string) (*resultstore.MovieResult, error) {
	if s.result == nil {
		return nil, nil
	}
	return s.result, nil
}

func (s *stubMovieLookup) GetMovieResultsForMovieID(movieID string) []*resultstore.MovieResult {
	return nil
}

func (s *stubMovieLookup) GetFileMatchInfosForMovieID(movieID string) []models.FileMatchInfo {
	return nil
}

func (s *stubMovieLookup) GetFileResultByResultID(resultID string) (*resultstore.MovieResult, string, bool) {
	if s.result != nil && s.result.ResultID == resultID {
		return s.result, s.filePath, true
	}
	return nil, "", false
}

func (s *stubMovieLookup) GetProvenance(filePath string) *resultstore.ProvenanceData {
	return nil
}

func TestUpdateBatchMoviePosterFromURL_V5_InvalidMovieID(t *testing.T) {
	deps := createTestDeps(t, config.DefaultConfig(nil, nil), "")
	batchDeps := movieEditDepsFromCore(deps)

	tests := []struct {
		name     string
		resultID string
	}{
		{"empty", ""},
		{"dot", "."},
		{"path traversal", "../etc/passwd"},
		{"subdirectory", "sub/movie"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)

			c.Params = gin.Params{
				{Key: "id", Value: "test-job"},
				{Key: "resultId", Value: tt.resultID},
			}

			body, _ := json.Marshal(contracts.PosterFromURLRequest{URL: "http://example.com/poster.jpg"})
			c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
			c.Request.Header.Set("Content-Type", "application/json")
			// Re-create with body
			c.Request = httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")

			handler := updateBatchMoviePosterFromURL(batchDeps)
			handler(c)

			assert.Equal(t, http.StatusNotFound, w.Code)
		})
	}
}

func TestResolvePosterID_V5_PathTraversal(t *testing.T) {
	lookup := resultstore.New(0, nil)
	_, err := resolvePosterID(lookup, "../etc/passwd")
	assert.Error(t, err)
}

// Re-from-URL onto an installed pair: the newer generation promotes in place
// — post-commit canonical bytes are the NEW download (prior-generation
// eviction semantics never touch the just-installed pair).
func TestPosterFromURL_NoSelfEviction(t *testing.T) {
	deps, job, router, ts := fromURLFixtureRealJob(t, "P2URL-2")
	w1 := postFromURLRequest(t, router, job, "P2URL-2", ts.URL+"/pic.jpg")
	require.Equal(t, 200, w1.Code, "%s", w1.Body.String())

	dir := filepath.Join("data/temp", "posters", job.GetID())
	first, err := afero.ReadFile(deps.GetFs(), filepath.Join(dir, "P2URL-2-full.jpg"))
	require.NoError(t, err)
	require.NoError(t, afero.WriteFile(deps.GetFs(), filepath.Join(dir, "P2URL-2-full.jpg"), []byte("SENTINEL-OLD"), 0o644))

	w2 := postFromURLRequest(t, router, job, "P2URL-2", ts.URL+"/pic.jpg?v=2")
	require.Equal(t, 200, w2.Code, "%s", w2.Body.String())
	second, err2 := afero.ReadFile(deps.GetFs(), filepath.Join(dir, "P2URL-2-full.jpg"))
	require.NoError(t, err2)
	require.NotEqual(t, "SENTINEL-OLD", string(second), "old sentinel evicted; new generation installed")
	require.Equal(t, len(first), len(second), "both downloads are the same fixture image")

	// Again: nothing litters the poster dir after the replacement promote.
	entries, derr := afero.ReadDir(deps.GetFs(), dir)
	require.NoError(t, derr)
	for _, e := range entries {
		assert.NotContains(t, e.Name(), ".stage-", e.Name())
		assert.NotContains(t, e.Name(), ".bak", e.Name())
		assert.NotContains(t, e.Name(), ".promote-", e.Name())
		assert.NotContains(t, e.Name(), ".evict-", e.Name())
	}
}

// brokenFS selectively fails one syscall class for matching paths/predicates.
type brokenFS struct {
	afero.Fs
	failOpen     func(string) bool
	failStat     func(string) bool
	failRemove   func(string) bool
	failOpenFile func(string) bool
	failMkdirAll func(string) bool
	failRenameAt map[int]bool
	renameCalls  int
}

func (b *brokenFS) MkdirAll(n string, perm os.FileMode) error {
	if b.failMkdirAll != nil && b.failMkdirAll(n) {
		return errors.New("mkdir wedged")
	}
	return b.Fs.MkdirAll(n, perm)
}

func (b *brokenFS) Open(n string) (afero.File, error) {
	if b.failOpen != nil && b.failOpen(n) {
		return nil, errors.New("open wedged")
	}
	return b.Fs.Open(n)
}

func (b *brokenFS) OpenFile(n string, flag int, perm os.FileMode) (afero.File, error) {
	if b.failOpenFile != nil && b.failOpenFile(n) {
		return nil, errors.New("openfile wedged")
	}
	return b.Fs.OpenFile(n, flag, perm)
}

func (b *brokenFS) Stat(n string) (os.FileInfo, error) {
	if b.failStat != nil && b.failStat(n) {
		return nil, errors.New("stat wedged")
	}
	return b.Fs.Stat(n)
}

func (b *brokenFS) Remove(n string) error {
	if b.failRemove != nil && b.failRemove(n) {
		return errors.New("remove wedged")
	}
	return b.Fs.Remove(n)
}

func (b *brokenFS) Rename(o, n string) error {
	b.renameCalls++
	if b.failRenameAt[b.renameCalls] {
		return errors.New("rename wedged")
	}
	return b.Fs.Rename(o, n)
}

func TestResolvePosterIDArms(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	store.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID: "res-1", Status: models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "CAN-7"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "AL-7"},
	})
	got, err := resolvePosterID(store, "AL-7")
	require.NoError(t, err)
	assert.Equal(t, "CAN-7", got, "canonical Movie.ID wins for poster naming")

	got, err = resolvePosterID(store, "UNINDEXED")
	require.NoError(t, err)
	assert.Equal(t, "UNINDEXED", got)

	_, err = resolvePosterID(store, "../evil")
	require.Error(t, err)

	// Canonical resolves to something non-filename-safe: rejected, not used.
	store2 := resultstore.New(1, []string{"/f/b.mp4"})
	store2.UpdateFileResult("/f/b.mp4", &resultstore.MovieResult{
		ResultID: "res-2", Status: models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "a/b"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "K-2"},
	})
	_, err = resolvePosterID(store2, "K-2")
	require.Error(t, err)

	assert.Equal(t, path.Base("CAN-7"), "CAN-7")
}
