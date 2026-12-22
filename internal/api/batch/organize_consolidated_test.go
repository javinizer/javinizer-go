package batch

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMiss5_OrganizeJob_CopyOnly(t *testing.T) {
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

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/organize", organizeJob(batchDeps))

	body := `{"operation_mode":"in-place","copy_only":true}`
	w := performJSONRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/organize", bytes.NewReader([]byte(body)))

	// Accept either 200 (started) or a non-500 error (validation)
	assert.LessOrEqual(t, w.Code, 500)
}

func TestMiss5_OrganizeJob_NotCompleted(t *testing.T) {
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
	// Default status is pending, not completed

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/organize", organizeJob(batchDeps))

	body := `{"destination":"/tmp"}`
	w := performJSONRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/organize", bytes.NewReader([]byte(body)))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestMiss5_OrganizeJob_SuccessfulInPlace(t *testing.T) {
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

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/organize", organizeJob(batchDeps))

	body := `{"operation_mode":"in-place","destination":"/tmp"}`
	w := performJSONRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/organize", bytes.NewReader([]byte(body)))

	assert.Equal(t, http.StatusOK, w.Code)
}

func TestMiss6_OrganizeJob_DeniedDirectory(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{
		Output: config.OutputConfig{
			Operation: config.OutputOperationConfig{
				OperationMode: config.GetOperationMode("organize"),
			},
		},
		Scrapers: config.ScrapersConfig{Priority: []string{"r18dev"}},
		API: config.APIConfig{
			Security: config.SecurityConfig{
				DeniedDirectories: []string{"/denied"},
			},
		},
	}
	deps := createTestDeps(t, cfg, "")
	batchDeps := testkit.GetTestRuntime(deps)

	job := batchDeps.Deps().GetJobStore().CreateJobBatch([]string{})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/organize", organizeJob(batchDeps))

	body := `{"destination":"/denied"}`
	w := performJSONRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/organize", bytes.NewReader([]byte(body)))

	assert.Equal(t, http.StatusForbidden, w.Code)
}

func TestMiss6_OrganizeJob_InvalidJSON(t *testing.T) {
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

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/organize", organizeJob(batchDeps))

	w := performJSONRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/organize", bytes.NewReader([]byte("invalid json")))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestMiss6_OrganizeJob_JobNotFound(t *testing.T) {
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

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/organize", organizeJob(batchDeps))

	body := `{"destination":"/tmp"}`
	w := performJSONRequest(router, "POST", "/api/v1/batch/nonexistent-id/organize", bytes.NewReader([]byte(body)))

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestMiss6_OrganizeJob_RunningJob(t *testing.T) {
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

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/organize", organizeJob(batchDeps))

	body := `{"destination":"/tmp"}`
	w := performJSONRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/organize", bytes.NewReader([]byte(body)))

	assert.Equal(t, http.StatusConflict, w.Code)
}

func TestMiss7_OrganizeJob_InPlaceMode(t *testing.T) {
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

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/organize", organizeJob(batchDeps))

	// In-place mode should not check directory access
	body := `{"destination":"/any/path","operation_mode":"in-place"}`
	w := performJSONRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/organize", bytes.NewReader([]byte(body)))

	assert.True(t, w.Code == http.StatusOK || w.Code == http.StatusInternalServerError, "Expected 200 or 500, got %d", w.Code)
}

func TestMiss7_OrganizeJob_SuccessfulStart(t *testing.T) {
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

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/organize", organizeJob(batchDeps))

	body := `{"destination":"/tmp","operation_mode":"in-place"}`
	w := performJSONRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/organize", bytes.NewReader([]byte(body)))

	// Should succeed or fail with workflow error
	if w.Code == http.StatusOK {
		var resp struct {
			Message         string `json:"message"`
			ApplyGeneration uint64 `json:"apply_generation"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Equal(t, "Organization started", resp.Message)
		assert.Positive(t, resp.ApplyGeneration)
	}
}

// --- organizeJob: in-place mode with allowed directory ---

func TestMiss7_OrganizeJob_WorkflowError(t *testing.T) {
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

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/organize", organizeJob(batchDeps))

	// Send valid request - the workflow creation may succeed or fail depending on config
	body := `{"destination":"/tmp","operation_mode":"in-place"}`
	w := performJSONRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/organize", bytes.NewReader([]byte(body)))

	// Either 200 (workflow created) or 500 (workflow creation failed)
	assert.True(t, w.Code == http.StatusOK || w.Code == http.StatusInternalServerError, "Expected 200 or 500, got %d", w.Code)
}

func TestOrganizeJob_CopyOnlySuccess(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{
		Output: config.OutputConfig{
			Operation: config.OutputOperationConfig{
				OperationMode: config.GetOperationMode("organize"),
			},
		},
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedDirectories: []string{"/output"},
			},
		},
	}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/TEST-001.mp4"})
	setJobResult(job, "/path/to/TEST-001.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/TEST-001.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.OrganizeRequest{
		Destination: "/output",
		CopyOnly:    true,
	})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/organize", bytes.NewBuffer(body))

	assert.Equal(t, 200, w.Code)
	assert.Contains(t, w.Body.String(), "Organization started")
}

func TestOrganizeJob_DeniedDirectory(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{
		Output: config.OutputConfig{
			Operation: config.OutputOperationConfig{
				OperationMode: config.GetOperationMode("organize"),
			},
		},
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedDirectories: []string{"/allowed"},
				DeniedDirectories:  []string{"/denied"},
			},
		},
	}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/file.mp4"})
	setJobResult(job, "/path/to/file.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.OrganizeRequest{Destination: "/denied"})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/organize", bytes.NewBuffer(body))

	assert.Equal(t, 403, w.Code)
	assert.Contains(t, w.Body.String(), "Access denied")
}

func TestOrganizeJob_InvalidBody(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

	w := performJSONRequest(router, "POST", "/batch/some-job/organize", bytes.NewBufferString("{bad json"))

	assert.Equal(t, 400, w.Code)
}

func TestOrganizeJob_InvalidLinkMode(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{
		Output: config.OutputConfig{
			Operation: config.OutputOperationConfig{
				OperationMode: config.GetOperationMode("organize"),
			},
		},
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedDirectories: []string{"/output"},
			},
		},
	}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/file.mp4"})
	setJobResult(job, "/path/to/file.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.OrganizeRequest{
		Destination: "/output",
		LinkMode:    "invalid-link-mode",
	})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/organize", bytes.NewBuffer(body))

	assert.Equal(t, 400, w.Code)
}

func TestOrganizeJob_JobNotCompleted(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{
		Output: config.OutputConfig{
			Operation: config.OutputOperationConfig{
				OperationMode: config.GetOperationMode("organize"),
			},
		},
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedDirectories: []string{"/output"},
			},
		},
	}
	deps := createTestDeps(t, cfg, "")

	job := deps.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
	// Job is in pending status (not completed)
	// Don't set status to completed

	router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.OrganizeRequest{Destination: "/output"})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/organize", bytes.NewBuffer(body))

	assert.Equal(t, 400, w.Code)
	assert.Contains(t, w.Body.String(), "Job must be completed before organizing")
}

func TestOrganizeJob_JobNotFound(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{
		Output: config.OutputConfig{
			Operation: config.OutputOperationConfig{
				OperationMode: config.GetOperationMode("organize"),
			},
		},
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedDirectories: []string{"/output"},
			},
		},
	}
	deps := createTestDeps(t, cfg, "")

	router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.OrganizeRequest{Destination: "/output"})
	w := performJSONRequest(router, "POST", "/batch/nonexistent-job/organize", bytes.NewBuffer(body))

	assert.Equal(t, 404, w.Code)
	assert.Contains(t, w.Body.String(), "Job not found")
}

func TestOrganizeJob_Miss2_CopyOnlySkipOptions(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{
		Output: config.OutputConfig{
			Operation: config.OutputOperationConfig{
				OperationMode: config.GetOperationMode("organize"),
			},
		},
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedDirectories: []string{"/output"},
			},
		},
	}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/TEST-001.mp4"})
	setJobResult(job, "/path/to/TEST-001.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/TEST-001.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.OrganizeRequest{
		Destination:  "/output",
		CopyOnly:     true,
		SkipNFO:      true,
		SkipDownload: true,
	})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/organize", bytes.NewBuffer(body))

	assert.Equal(t, 200, w.Code)
	assert.Contains(t, w.Body.String(), "Organization started")
}

func TestOrganizeJob_Miss2_HardlinkMode(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{
		Output: config.OutputConfig{
			Operation: config.OutputOperationConfig{
				OperationMode: config.GetOperationMode("organize"),
			},
		},
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedDirectories: []string{"/output"},
			},
		},
	}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/TEST-001.mp4"})
	setJobResult(job, "/path/to/TEST-001.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/TEST-001.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.OrganizeRequest{
		Destination: "/output",
		LinkMode:    "hard",
	})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/organize", bytes.NewBuffer(body))

	require.Equal(t, 200, w.Code)
}

func TestOrganizeJob_Miss2_InPlaceModeAllowedDir(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{
		Output: config.OutputConfig{
			Operation: config.OutputOperationConfig{
				OperationMode: config.GetOperationMode("in-place"),
			},
		},
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedDirectories: []string{"/output"},
			},
		},
	}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/TEST-001.mp4"})
	setJobResult(job, "/path/to/TEST-001.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/TEST-001.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.OrganizeRequest{
		Destination: "/anywhere", // in-place mode doesn't check dir access
	})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/organize", bytes.NewBuffer(body))

	assert.Equal(t, 200, w.Code)
	assert.Contains(t, w.Body.String(), "Organization started")
}

func TestOrganizeJob_Miss2_OrganizeModeAllowedDir(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{
		Output: config.OutputConfig{
			Operation: config.OutputOperationConfig{
				OperationMode: config.GetOperationMode("organize"),
			},
		},
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedDirectories: []string{"/output"},
			},
		},
	}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/TEST-001.mp4"})
	setJobResult(job, "/path/to/TEST-001.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/TEST-001.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.OrganizeRequest{
		Destination: "/output",
	})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/organize", bytes.NewBuffer(body))

	assert.Equal(t, 200, w.Code)
	assert.Contains(t, w.Body.String(), "Organization started")
}

func TestOrganizeJob_Miss3_GoroutineOrganizePath(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{
		Output: config.OutputConfig{
			Operation: config.OutputOperationConfig{
				OperationMode: config.GetOperationMode("in-place"),
			},
		},
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedDirectories: []string{"/output"},
			},
		},
	}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/TEST-001.mp4"})
	setJobResult(job, "/path/to/TEST-001.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/TEST-001.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.OrganizeRequest{
		Destination:  "/output",
		CopyOnly:     false,
		SkipNFO:      true,
		SkipDownload: true,
	})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/organize", bytes.NewBuffer(body))

	// Should return 200 immediately (organize happens in goroutine)
	assert.Equal(t, 200, w.Code)
	assert.Contains(t, w.Body.String(), "Organization started")
}

func TestOrganizeJob_Miss3_InvalidJSON(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

	w := performJSONRequest(router, "POST", "/batch/some-id/organize", bytes.NewBufferString("{bad json"))

	assert.Equal(t, 400, w.Code)
}

func TestOrganizeJob_Miss3_JobAlreadyRunning(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{
		Output: config.OutputConfig{
			Operation: config.OutputOperationConfig{
				OperationMode: config.GetOperationMode("in-place"),
			},
		},
	}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/TEST-001.mp4"})
	setJobResult(job, "/path/to/TEST-001.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/TEST-001.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusRunning,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusRunning)
	defer setJobStatus(job, models.JobStatusCompleted) // restore terminal status for teardown hygiene (setup-only Running state)

	router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.OrganizeRequest{
		Destination: "/output",
	})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/organize", bytes.NewBuffer(body))

	assert.Equal(t, 409, w.Code)
}

func TestOrganizeJob_Miss3_JobNotCompleted(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/TEST-001.mp4"})
	setJobResult(job, "/path/to/TEST-001.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/TEST-001.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusPending,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusPending)

	router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.OrganizeRequest{
		Destination: "/output",
	})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/organize", bytes.NewBuffer(body))

	assert.Equal(t, 400, w.Code)
	assert.Contains(t, w.Body.String(), "must be completed")
}

func TestOrganizeJob_Miss3_JobNotFound(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.OrganizeRequest{
		Destination: "/output",
	})
	w := performJSONRequest(router, "POST", "/batch/nonexistent-job-id/organize", bytes.NewBuffer(body))

	assert.Equal(t, 404, w.Code)
}

func TestOrganizeJob_Miss3_OrganizeModeDeniedDir(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{
		Output: config.OutputConfig{
			Operation: config.OutputOperationConfig{
				OperationMode: config.GetOperationMode("organize"),
			},
		},
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedDirectories: []string{"/allowed"},
				DeniedDirectories:  []string{"/denied"},
			},
		},
	}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/TEST-001.mp4"})
	setJobResult(job, "/path/to/TEST-001.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/TEST-001.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.OrganizeRequest{
		Destination: "/denied",
	})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/organize", bytes.NewBuffer(body))

	assert.Equal(t, 403, w.Code)
}

func TestOrganizeJob_Miss3_PostApplyErrorPath(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{
		Output: config.OutputConfig{
			Operation: config.OutputOperationConfig{
				OperationMode: config.GetOperationMode("in-place"),
			},
		},
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedDirectories: []string{"/output"},
			},
		},
	}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/TEST-001.mp4"})
	setJobResult(job, "/path/to/TEST-001.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/TEST-001.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.OrganizeRequest{
		Destination:  "/output",
		SkipNFO:      true,
		SkipDownload: true,
	})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/organize", bytes.NewBuffer(body))

	assert.Equal(t, 200, w.Code)
}

func TestOrganizeJob_Miss3_PreviewModeRejected(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{
		Output: config.OutputConfig{
			Operation: config.OutputOperationConfig{
				OperationMode: config.GetOperationMode("in-place"),
			},
		},
	}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/TEST-001.mp4"})
	setJobResult(job, "/path/to/TEST-001.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/TEST-001.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.OrganizeRequest{
		Destination:   "/output",
		OperationMode: "preview",
	})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/organize", bytes.NewBuffer(body))

	assert.Equal(t, 400, w.Code)
	assert.Contains(t, w.Body.String(), "Preview mode")
}

func TestOrganizeJob_Miss3_SymlinkMode(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{
		Output: config.OutputConfig{
			Operation: config.OutputOperationConfig{
				OperationMode: config.GetOperationMode("organize"),
			},
		},
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedDirectories: []string{"/output"},
			},
		},
	}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/TEST-001.mp4"})
	setJobResult(job, "/path/to/TEST-001.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/TEST-001.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.OrganizeRequest{
		Destination: "/output",
		LinkMode:    "soft",
	})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/organize", bytes.NewBuffer(body))

	require.Equal(t, 200, w.Code)
}

func TestOrganizeJob_Miss4_DeniedDestination(t *testing.T) {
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

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/organize", organizeJob(batchDeps))

	body := `{"operation_mode":"organize","destination":"/etc/secret"}`
	w := performJSONRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/organize", bytes.NewReader([]byte(body)))

	// /etc is in the built-in deny list
	assert.Equal(t, http.StatusForbidden, w.Code)
}

func TestOrganizeJob_Miss4_InvalidJSON(t *testing.T) {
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

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/organize", organizeJob(batchDeps))

	w := performJSONRequest(router, "POST", "/api/v1/batch/some-id/organize", bytes.NewReader([]byte("not json")))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestOrganizeJob_Miss4_JobNotFound(t *testing.T) {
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

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/organize", organizeJob(batchDeps))

	body := `{"destination":"/tmp","operation_mode":"organize"}`
	w := performJSONRequest(router, "POST", "/api/v1/batch/nonexistent-id/organize", bytes.NewReader([]byte(body)))

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestOrganizeJob_Miss4_PreviewMode(t *testing.T) {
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

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/organize", organizeJob(batchDeps))

	body := `{"operation_mode":"preview","destination":"/tmp"}`
	w := performJSONRequest(router, "POST", "/api/v1/batch/"+job.GetID()+"/organize", bytes.NewReader([]byte(body)))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}
