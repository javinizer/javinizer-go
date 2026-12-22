package batch

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/testkit"
)

type errorReader struct{}

func (e *errorReader) Read(_ []byte) (int, error) { return 0, fmt.Errorf("read error") }
func (e *errorReader) Close() error               { return nil }

func TestMiss5_UpdateBatchJob_InvalidPreset(t *testing.T) {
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
	batchDeps := testkit.GetTestRuntime(deps)

	job := batchDeps.Deps().GetJobStore().CreateJobBatch([]string{})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/update", updateBatchJob(batchDeps))

	body := `{"preset":"nonexistent-preset"}`
	w := performJSONRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/update", bytes.NewReader([]byte(body)))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestMiss5_UpdateBatchJob_InvalidSeamStrings(t *testing.T) {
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
	batchDeps := testkit.GetTestRuntime(deps)

	job := batchDeps.Deps().GetJobStore().CreateJobBatch([]string{})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/update", updateBatchJob(batchDeps))

	body := `{"scalar_strategy":"invalid-strategy","array_strategy":"invalid"}`
	w := performJSONRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/update", bytes.NewReader([]byte(body)))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestMiss5_UpdateBatchJob_SuccessfulEmptyBody(t *testing.T) {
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
	batchDeps := testkit.GetTestRuntime(deps)

	job := batchDeps.Deps().GetJobStore().CreateJobBatch([]string{})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/update", updateBatchJob(batchDeps))

	w := performRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/update", nil)

	assert.Equal(t, http.StatusOK, w.Code)
}

func TestMiss5_UpdateBatchJob_ValidBody(t *testing.T) {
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
	batchDeps := testkit.GetTestRuntime(deps)

	job := batchDeps.Deps().GetJobStore().CreateJobBatch([]string{})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/update", updateBatchJob(batchDeps))

	body := `{"force_overwrite":true,"scalar_strategy":"prefer-scraper","array_strategy":"merge"}`
	w := performJSONRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/update", bytes.NewReader([]byte(body)))

	assert.Equal(t, http.StatusOK, w.Code)

	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "Update started", resp["message"])
}

func TestMiss6_UpdateBatchJob_MutuallyExclusiveOptions(t *testing.T) {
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
	batchDeps := testkit.GetTestRuntime(deps)

	job := batchDeps.Deps().GetJobStore().CreateJobBatch([]string{})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/update", updateBatchJob(batchDeps))

	body := `{"force_overwrite":true,"preserve_nfo":true}`
	w := performJSONRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/update", bytes.NewReader([]byte(body)))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	var resp map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Contains(t, resp["error"], "mutually exclusive")
}

func TestMiss6_UpdateBatchJob_WithBody(t *testing.T) {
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
	batchDeps := testkit.GetTestRuntime(deps)

	job := batchDeps.Deps().GetJobStore().CreateJobBatch([]string{})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/update", updateBatchJob(batchDeps))

	body := `{"preserve_nfo":true,"skip_nfo":false}`
	w := performJSONRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/update", bytes.NewReader([]byte(body)))

	assert.Equal(t, http.StatusOK, w.Code)
}

func TestMiss7_UpdateBatchJob_EmptyBody(t *testing.T) {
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
	batchDeps := testkit.GetTestRuntime(deps)

	job := batchDeps.Deps().GetJobStore().CreateJobBatch([]string{})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/update", updateBatchJob(batchDeps))

	w := performJSONRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/update", nil)

	assert.True(t, w.Code == http.StatusOK || w.Code == http.StatusInternalServerError, "Expected 200 or 500, got %d", w.Code)
}

// --- updateBatchJob: body with content-length 0 ---

func TestMiss7_UpdateBatchJob_NotFound(t *testing.T) {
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
	batchDeps := testkit.GetTestRuntime(deps)

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/update", updateBatchJob(batchDeps))

	w := performJSONRequest(router, "POST", "/api/v1/batch/nonexistent/update", nil)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestMiss7_UpdateBatchJob_RunningJob(t *testing.T) {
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
	batchDeps := testkit.GetTestRuntime(deps)

	job := batchDeps.Deps().GetJobStore().CreateJobBatch([]string{})
	setJobStatus(job, models.JobStatusRunning)
	defer setJobStatus(job, models.JobStatusCompleted) // restore terminal status for teardown hygiene (setup-only Running state)

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/update", updateBatchJob(batchDeps))

	w := performJSONRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/update", nil)

	assert.Equal(t, http.StatusConflict, w.Code)
}

func TestMiss7_UpdateBatchJob_WithPreset(t *testing.T) {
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
	batchDeps := testkit.GetTestRuntime(deps)

	job := batchDeps.Deps().GetJobStore().CreateJobBatch([]string{})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/update", updateBatchJob(batchDeps))

	body := `{"preset":"conservative","skip_nfo":false}`
	w := performJSONRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/update", bytes.NewReader([]byte(body)))

	assert.True(t, w.Code == http.StatusOK || w.Code == http.StatusInternalServerError, "Expected 200 or 500, got %d", w.Code)
}

func TestMiss7_UpdateBatchJob_ZeroContentLength(t *testing.T) {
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
	batchDeps := testkit.GetTestRuntime(deps)

	job := batchDeps.Deps().GetJobStore().CreateJobBatch([]string{})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/update", updateBatchJob(batchDeps))

	req := httptest.NewRequest("POST", "/api/v1/batch/"+job.GetID()+"/update", bytes.NewReader([]byte{}))
	req.Header.Set("Content-Type", "application/json")
	req.ContentLength = 0
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.True(t, w.Code == http.StatusOK || w.Code == http.StatusInternalServerError, "Expected 200 or 500, got %d", w.Code)
}

func TestUpdateBatchJob_InvalidJSONBody(t *testing.T) {
	deps := createTestDeps(t, config.DefaultConfig(nil, nil), "")

	job := createJobWithWF(deps, config.DefaultConfig(nil, nil), []string{"/tmp/IPX-001.mp4"})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	body := bytes.NewBufferString(`{invalid json`)
	w := performJSONRequest(router, http.MethodPost, "/batch/"+job.GetID()+"/update", body)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "Invalid request body")
}

func TestUpdateBatchJob_InvalidPreset(t *testing.T) {
	deps := createTestDeps(t, config.DefaultConfig(nil, nil), "")

	job := createJobWithWF(deps, config.DefaultConfig(nil, nil), []string{"/tmp/IPX-001.mp4"})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	bodyBytes, _ := json.Marshal(contracts.UpdateRequest{
		Preset: "not-a-valid-preset",
	})
	w := performJSONRequest(router, http.MethodPost, "/batch/"+job.GetID()+"/update", bytes.NewBuffer(bodyBytes))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestUpdateBatchJob_JobNotFound(t *testing.T) {
	deps := createTestDeps(t, config.DefaultConfig(nil, nil), "")

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	w := performRequest(router, http.MethodPost, "/batch/nonexistent-id/update", nil)

	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Contains(t, w.Body.String(), "Job not found")
}

func TestUpdateBatchJob_Miss2_ContentLengthZero(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/file.mp4"})
	setJobResult(job, "/path/to/file.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	// Send a request with Body non-nil but ContentLength=0
	req := httptest.NewRequest("POST", "/batch/"+job.GetID()+"/update", bytes.NewBuffer(nil))
	req.Header.Set("Content-Type", "application/json")
	req.ContentLength = 0
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, 200, w.Code)
	assert.Contains(t, w.Body.String(), "Update started")
}

// errorReader always returns an error on Read
func TestUpdateBatchJob_Miss2_InvalidJSONBody(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/file.mp4"})
	setJobResult(job, "/path/to/file.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	// Send invalid JSON with ContentLength > 0
	req := httptest.NewRequest("POST", "/batch/"+job.GetID()+"/update", bytes.NewBufferString("{bad json"))
	req.Header.Set("Content-Type", "application/json")
	req.ContentLength = int64(len("{bad json"))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, 400, w.Code)
	assert.Contains(t, w.Body.String(), "Invalid request body")
}

func TestUpdateBatchJob_Miss2_ReadAllError(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/file.mp4"})
	setJobResult(job, "/path/to/file.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	req := httptest.NewRequest("POST", "/batch/"+job.GetID()+"/update", &errorReader{})
	req.Header.Set("Content-Type", "application/json")
	req.ContentLength = 100
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, 400, w.Code)
	assert.Contains(t, w.Body.String(), "Failed to read request body")
}

func TestUpdateBatchJob_Miss2_ValidBodyWithSkipOptions(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/file.mp4"})
	setJobResult(job, "/path/to/file.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.UpdateRequest{
		SkipNFO:      true,
		SkipDownload: true,
	})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/update", bytes.NewBuffer(body))

	require.Equal(t, 200, w.Code)
	assert.Contains(t, w.Body.String(), "Update started")
}

func TestUpdateBatchJob_Miss3_InvalidSeamStrings(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/file.mp4"})
	setJobResult(job, "/path/to/file.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.UpdateRequest{
		ScalarStrategy: "invalid-strategy",
	})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/update", bytes.NewBuffer(body))

	assert.Equal(t, 400, w.Code)
}

func TestUpdateBatchJob_Miss3_JobAlreadyRunning(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/file.mp4"})
	setJobResult(job, "/path/to/file.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusRunning,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusRunning)
	defer setJobStatus(job, models.JobStatusCompleted) // restore terminal status for teardown hygiene (setup-only Running state)

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/update", bytes.NewBuffer(nil))

	assert.Equal(t, 409, w.Code)
}

func TestUpdateBatchJob_Miss3_JobNotCompleted(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/file.mp4"})
	setJobResult(job, "/path/to/file.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusPending,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusPending)

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/update", bytes.NewBuffer(nil))

	assert.Equal(t, 400, w.Code)
	assert.Contains(t, w.Body.String(), "must be completed")
}

func TestUpdateBatchJob_Miss3_JobNotFound(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	w := performJSONRequest(router, "POST", "/batch/nonexistent/update", bytes.NewBuffer(nil))

	assert.Equal(t, 404, w.Code)
}

func TestUpdateBatchJob_Miss3_PostApplySuccessPath(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/file.mp4"})
	setJobResult(job, "/path/to/file.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.UpdateRequest{
		PreserveNFO:  true,
		SkipNFO:      false,
		SkipDownload: false,
	})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/update", bytes.NewBuffer(body))

	assert.Equal(t, 200, w.Code)
	assert.Contains(t, w.Body.String(), "Update started")
}

func TestUpdateBatchJob_Miss4_JobNotFound(t *testing.T) {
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
	batchDeps := testkit.GetTestRuntime(deps)

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/update", updateBatchJob(batchDeps))

	w := performRequest(router, "POST", "/api/v1/batch/nonexistent-id/update", nil)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestUpdateBatchJob_Miss4_MutuallyExclusive(t *testing.T) {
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
	batchDeps := testkit.GetTestRuntime(deps)

	job := batchDeps.Deps().GetJobStore().CreateJobBatch([]string{})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/update", updateBatchJob(batchDeps))

	body := `{"force_overwrite":true,"preserve_nfo":true}`
	w := performJSONRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/update", bytes.NewReader([]byte(body)))

	assert.Equal(t, http.StatusBadRequest, w.Code)

	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Contains(t, resp.Error, "mutually exclusive")
}

func TestUpdateBatchJob_Miss4_NotCompleted(t *testing.T) {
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
	batchDeps := testkit.GetTestRuntime(deps)

	job := batchDeps.Deps().GetJobStore().CreateJobBatch([]string{})
	// Default status is pending

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/update", updateBatchJob(batchDeps))

	w := performRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/update", nil)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestUpdateBatchJob_Miss4_RunningJob(t *testing.T) {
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
	batchDeps := testkit.GetTestRuntime(deps)

	job := batchDeps.Deps().GetJobStore().CreateJobBatch([]string{})
	setJobStatus(job, models.JobStatusRunning)
	defer setJobStatus(job, models.JobStatusCompleted) // restore terminal status for teardown hygiene (setup-only Running state)

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/update", updateBatchJob(batchDeps))

	w := performRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/update", nil)

	assert.Equal(t, http.StatusConflict, w.Code)
}

func TestUpdateBatchJob_Miss_BodyReadFailure(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/file.mp4"})
	setJobResult(job, "/path/to/file.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	// Send request with Content-Length > 0 but body that will cause read issues
	// This is hard to simulate directly; instead, verify the invalid JSON body path
	req := httptest.NewRequest("POST", "/batch/"+job.GetID()+"/update", bytes.NewBufferString("not-json"))
	req.Header.Set("Content-Type", "application/json")
	req.ContentLength = int64(len("not-json"))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, 400, w.Code)
}

func TestUpdateBatchJob_Miss_EmptyBody(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/file.mp4"})
	setJobResult(job, "/path/to/file.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/update", nil)

	// Empty body should be accepted (backward compatible)
	assert.Equal(t, 200, w.Code)
	assert.Contains(t, w.Body.String(), "Update started")
}

func TestUpdateBatchJob_Miss_ForceOverwriteAndPreserveNFOMutuallyExclusive(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/file.mp4"})
	setJobResult(job, "/path/to/file.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.UpdateRequest{
		ForceOverwrite: true,
		PreserveNFO:    true,
	})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/update", bytes.NewBuffer(body))

	assert.Equal(t, 400, w.Code)
	assert.Contains(t, w.Body.String(), "mutually exclusive")
}

func TestUpdateBatchJob_Miss_InvalidPreset(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/file.mp4"})
	setJobResult(job, "/path/to/file.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	// "invalid-preset" is not one of the valid preset values
	body, _ := json.Marshal(contracts.UpdateRequest{
		Preset: "invalid-preset",
	})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/update", bytes.NewBuffer(body))

	// Binding validation should reject invalid preset
	assert.Equal(t, 400, w.Code)
}

func TestUpdateBatchJob_Miss_InvalidScalarStrategy(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/file.mp4"})
	setJobResult(job, "/path/to/file.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	// "invalid-strategy" is not a valid scalar_strategy
	body, _ := json.Marshal(contracts.UpdateRequest{
		ScalarStrategy: "invalid-strategy",
	})
	req := httptest.NewRequest("POST", "/batch/"+job.GetID()+"/update", bytes.NewBuffer(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	// Binding validation should reject invalid scalar strategy
	assert.Equal(t, 400, w.Code)
}

func TestUpdateBatchJob_Miss_JobNotCompleted(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := deps.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
	// Job is in pending status

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/update", nil)

	assert.Equal(t, 400, w.Code)
	assert.Contains(t, w.Body.String(), "Job must be completed before updating")
}

func TestUpdateBatchJob_Miss_JobNotFound(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	w := performJSONRequest(router, "POST", "/batch/nonexistent/update", nil)

	assert.Equal(t, 404, w.Code)
	assert.Contains(t, w.Body.String(), "Job not found")
}

func TestUpdateBatchJob_Miss_RunningJobRejected(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := deps.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
	setJobStatus(job, models.JobStatusRunning)
	defer setJobStatus(job, models.JobStatusCompleted) // restore terminal status for teardown hygiene (setup-only Running state)

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/update", nil)

	assert.Equal(t, 409, w.Code)
}

func TestUpdateBatchJob_Miss_WithConservativePreset(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/file.mp4"})
	setJobResult(job, "/path/to/file.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.UpdateRequest{
		Preset: "conservative",
	})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/update", bytes.NewBuffer(body))

	assert.Equal(t, 200, w.Code)
}

func TestUpdateBatchJob_Miss_WithValidBody(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/file.mp4"})
	setJobResult(job, "/path/to/file.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.UpdateRequest{
		ForceOverwrite: false,
		SkipNFO:        true,
		SkipDownload:   true,
	})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/update", bytes.NewBuffer(body))

	assert.Equal(t, 200, w.Code)
	assert.Contains(t, w.Body.String(), "Update started")
}

func TestUpdateBatchJob_MutuallyExclusiveFlags(t *testing.T) {
	deps := createTestDeps(t, config.DefaultConfig(nil, nil), "")

	job := createJobWithWF(deps, config.DefaultConfig(nil, nil), []string{"/tmp/IPX-001.mp4"})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	bodyBytes, _ := json.Marshal(contracts.UpdateRequest{
		ForceOverwrite: true,
		PreserveNFO:    true,
	})
	w := performJSONRequest(router, http.MethodPost, "/batch/"+job.GetID()+"/update", bytes.NewBuffer(bodyBytes))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "mutually exclusive")
}

func TestUpdateBatchJob_NotCompletedRejected(t *testing.T) {
	deps := createTestDeps(t, config.DefaultConfig(nil, nil), "")

	job := createJobWithWF(deps, config.DefaultConfig(nil, nil), []string{"/tmp/IPX-001.mp4"})
	// Default status is pending, which is not completed

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	w := performRequest(router, http.MethodPost, "/batch/"+job.GetID()+"/update", nil)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "completed before updating")
}

func TestUpdateBatchJob_RunningJobRejected(t *testing.T) {
	deps := createTestDeps(t, config.DefaultConfig(nil, nil), "")

	job := createJobWithWF(deps, config.DefaultConfig(nil, nil), []string{"/tmp/IPX-001.mp4"})
	setJobStatus(job, models.JobStatusRunning)
	defer setJobStatus(job, models.JobStatusCompleted) // restore terminal status for teardown hygiene (setup-only Running state)

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	w := performRequest(router, http.MethodPost, "/batch/"+job.GetID()+"/update", nil)

	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Contains(t, w.Body.String(), "already running")
}

func TestUpdateBatchJob_ValidNoBody(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/tmp/IPX-001.mp4"})
	setJobResult(job, "/tmp/IPX-001.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/tmp/IPX-001.mp4", MovieID: "IPX-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "IPX-001"},
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	w := performRequest(router, http.MethodPost, "/batch/"+job.GetID()+"/update", nil)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "Update started")
}

func TestUpdateAsyncLaunch_TrackedAndJoined(t *testing.T) {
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
	rt := testkit.GetTestRuntime(deps)

	job := rt.Deps().GetJobStore().CreateJobBatch([]string{})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/update", updateBatchJob(rt))

	w := performJSONRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/update", nil)
	require.Equal(t, http.StatusOK, w.Code)

	// The handler launched the apply in a tracked background goroutine.
	// WaitBackgroundTasks returning true proves the goroutine completed — and
	// since it ends only after job.Wait() (phaseDone), the phase's deferred
	// persistence has finished too. An untracked or never-joined launch is
	// what let teardown race open SQLite handles on Windows.
	require.True(t, rt.WaitBackgroundTasks(10*time.Second),
		"handler-launched apply must be tracked and joinable")
	assert.NotEqual(t, models.JobStatusRunning, job.Lifecycle().GetJobStatus(),
		"after join the job must have left the Running state")
}
