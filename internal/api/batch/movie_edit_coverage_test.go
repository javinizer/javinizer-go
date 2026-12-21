package batch

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/stretchr/testify/assert"

	"github.com/javinizer/javinizer-go/internal/api/testkit"
)

func TestUpdateBatchMovie_InvalidJSONBody(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")
	job := deps.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
	job.Controller().SetJobStatus(models.JobStatusCompleted) // D16 admission gate

	router := newTestRouter(http.MethodPatch, "/batch/:id/results/:resultId", updateBatchMovie(testkit.GetTestRuntime(deps)))

	w := performJSONRequest(router, "PATCH", "/batch/"+job.GetID()+"/results/ABC-123", bytes.NewBufferString("{bad"))

	assert.Equal(t, 400, w.Code)
}

func TestUpdateBatchMovie_SuccessWithDBUpsert(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := deps.JobStore.CreateJobBatch([]string{"/path/to/IPX-535.mp4"})
	job.Controller().SetJobStatus(models.JobStatusCompleted) // D16 admission gate
	setJobResult(job, "/path/to/IPX-535.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/IPX-535.mp4", MovieID: "IPX-535"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "IPX-535", Title: "Original"},
		StartedAt:     time.Now(),
	})

	body, _ := json.Marshal(contracts.UpdateMovieRequest{Movie: &contracts.MovieView{ID: "IPX-535", Title: "Updated"}})
	router := newTestRouter(http.MethodPatch, "/batch/:id/results/:resultId", updateBatchMovie(testkit.GetTestRuntime(deps)))

	w := performJSONRequest(router, "PATCH", "/batch/"+job.GetID()+"/results/IPX-535", bytes.NewBuffer(body))

	assert.Equal(t, 200, w.Code)
}

func TestUpdateBatchMoviePosterCrop_InvalidJSONBody(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")
	job := deps.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
	job.Controller().SetJobStatus(models.JobStatusCompleted) // D16 admission gate

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-crop", updateBatchMoviePosterCrop(testkit.GetTestRuntime(deps)))

	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/results/ABC-123/poster-crop", bytes.NewBufferString("{bad"))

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

func TestUpdateBatchMoviePosterCrop_JobNotFoundEdit(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-crop", updateBatchMoviePosterCrop(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.PosterCropRequest{X: 0, Y: 0, Width: 100, Height: 100})
	w := performJSONRequest(router, "POST", "/batch/nonexistent/results/ABC-123/poster-crop", bytes.NewBuffer(body))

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

func TestUpdateBatchMoviePosterFromURL_BadJSON(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(testkit.GetTestRuntime(deps)))

	w := performJSONRequest(router, "POST", "/batch/job1/results/ABC-123/poster-from-url", bytes.NewBufferString("{bad"))

	assert.Equal(t, 400, w.Code)
}

func TestUpdateBatchMoviePosterFromURL_TraversalMovieID(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.PosterFromURLRequest{URL: "https://example.com/poster.jpg"})
	w := performJSONRequest(router, "POST", "/batch/job1/movies/../etc/poster-from-url", bytes.NewBuffer(body))

	assert.Equal(t, 404, w.Code)
}

func TestUpdateBatchMoviePosterFromURL_EditJobNotFound(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.PosterFromURLRequest{URL: "https://example.com/poster.jpg"})
	w := performJSONRequest(router, "POST", "/batch/nonexistent/results/ABC-123/poster-from-url", bytes.NewBuffer(body))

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

func TestUpdateBatchMoviePosterFromURL_InvalidURLFormat(t *testing.T) {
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

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.PosterFromURLRequest{URL: "not-a-valid-url"})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/results/IPX-535/poster-from-url", bytes.NewBuffer(body))

	assert.Equal(t, 400, w.Code)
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

func TestUpdateBatchMoviePosterFromURL_EmptyMovieIDParam(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.PosterFromURLRequest{URL: "https://example.com/poster.jpg"})
	w := performJSONRequest(router, "POST", "/batch/job1/results//poster-from-url", bytes.NewBuffer(body))

	assert.True(t, w.Code == 400 || w.Code == 404)
}

func TestUpdateBatchMoviePosterFromURL_DotMovieIDParam(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.PosterFromURLRequest{URL: "https://example.com/poster.jpg"})
	w := performJSONRequest(router, "POST", "/batch/job1/results/./poster-from-url", bytes.NewBuffer(body))

	assert.Equal(t, 404, w.Code)
}

func TestUpdateBatchMovie_MultiPartFileUpdate(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := deps.JobStore.CreateJobBatch([]string{"/path/to/IPX-535-CD1.mp4", "/path/to/IPX-535-CD2.mp4"})
	job.Controller().SetJobStatus(models.JobStatusCompleted) // D16 admission gate
	movie := &models.Movie{ID: "IPX-535", Title: "Original"}
	setJobResult(job, "/path/to/IPX-535-CD1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/IPX-535-CD1.mp4", MovieID: "IPX-535"},
		Status:        models.JobStatusCompleted,
		Movie:         movie,
		StartedAt:     time.Now(),
	})
	setJobResult(job, "/path/to/IPX-535-CD2.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/IPX-535-CD2.mp4", MovieID: "IPX-535"},
		Status:        models.JobStatusCompleted,
		Movie:         movie,
		StartedAt:     time.Now(),
	})

	updatedMovie := &contracts.MovieView{ID: "IPX-535", Title: "Updated"}
	body, _ := json.Marshal(contracts.UpdateMovieRequest{Movie: updatedMovie})

	router := newTestRouter(http.MethodPatch, "/batch/:id/results/:resultId", updateBatchMovie(testkit.GetTestRuntime(deps)))

	w := performJSONRequest(router, "PATCH", "/batch/"+job.GetID()+"/results/IPX-535", bytes.NewBuffer(body))

	assert.Equal(t, 200, w.Code)
}
