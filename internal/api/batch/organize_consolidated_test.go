package batch

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

// --- organizeJob: in-place mode with allowed directory ---

func TestOrganizeJob_InvalidBody(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

	w := performJSONRequest(router, "POST", "/batch/some-job/organize", bytes.NewBufferString("{bad json"))

	assert.Equal(t, 400, w.Code)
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
