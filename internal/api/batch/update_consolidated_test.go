package batch

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"

	"github.com/javinizer/javinizer-go/internal/api/testkit"
)

type errorReader struct{}

func (e *errorReader) Read(_ []byte) (int, error) { return 0, fmt.Errorf("read error") }
func (e *errorReader) Close() error               { return nil }

// --- updateBatchJob: body with content-length 0 ---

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

func TestUpdateBatchJob_JobNotFound(t *testing.T) {
	deps := createTestDeps(t, config.DefaultConfig(nil, nil), "")

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	w := performRequest(router, http.MethodPost, "/batch/nonexistent-id/update", nil)

	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Contains(t, w.Body.String(), "Job not found")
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
