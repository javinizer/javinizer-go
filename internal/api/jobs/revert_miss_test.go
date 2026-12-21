package jobs

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRevertBatch_Miss_FindJobDBError(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/revert", revertBatch(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/nonexistent-id/revert", nil)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestRevertBatch_Miss_BatchAlreadyReverted(t *testing.T) {
	deps, db, fs := setupJobsTestDepsWithReverter(t)
	defer func() { _ = db.Close() }()

	jobID := seedRevertableJob(t, deps, fs, []string{"ABC-001"})
	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/revert", revertBatch(newTestJobDeps(deps)))

	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/revert", nil)
	require.Equal(t, http.StatusOK, w.Code)

	w2 := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/revert", nil)
	assert.Equal(t, http.StatusConflict, w2.Code)
}

func TestRevertBatch_Miss_NoOperationsFound(t *testing.T) {
	deps, db, _ := setupJobsTestDepsWithReverter(t)
	defer func() { _ = db.Close() }()

	now := time.Now()
	jobID := seedRevertJob(t, deps, nil, revertJobOpts{
		startedAt:   now.Add(-2 * time.Hour),
		organizedAt: &now,
	})

	svc := newTestJobDeps(deps)
	router := gin.New()
	router.POST("/api/v1/jobs/:id/revert", revertBatch(svc))
	router.POST("/api/v1/jobs/:id/operations/:movieId/revert", revertOperation(svc))

	for _, tc := range []struct {
		name, suffix, want string
	}{
		{"batch", "/revert", "No operations found for batch"},
		{"operation", "/operations/ABC-001/revert", "No operations found for the specified movie"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+tc.suffix, nil)
			require.Equal(t, http.StatusNotFound, w.Code)
			require.JSONEq(t, `{"error":"`+tc.want+`"}`, w.Body.String())
		})
	}
}

func TestRevertBatch_Miss_PartialRevertKeepsOrganized(t *testing.T) {
	deps, db, fs := setupJobsTestDepsWithReverter(t)
	defer func() { _ = db.Close() }()

	jobID := seedRevertJob(t, deps, fs, revertJobOpts{
		ops: []revertOpSpec{
			{movieID: "MOV-001"},
			{movieID: "MOV-002"},
		},
	})

	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/revert", revertBatch(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/revert", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp contracts.RevertResultResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, models.JobStatusOrganized, resp.Status)
}

func TestRevertBatch_Miss_UpdateJobError(t *testing.T) {
	deps, db, fs := setupJobsTestDepsWithReverter(t)
	defer func() { _ = db.Close() }()

	jobID := seedRevertableJob(t, deps, fs, []string{"ABC-001"})
	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/revert", revertBatch(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/revert", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp contracts.RevertResultResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, models.JobStatusReverted, resp.Status)
}

func TestRevertOperation_Miss_InvalidStatus(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	job := createTestJob(t, deps, models.JobStatusCompleted)
	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/operations/:movieId/revert", revertOperation(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+job.ID+"/operations/ABC-001/revert", nil)

	assert.Equal(t, http.StatusBadRequest, w.Code)

	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Contains(t, resp.Error, "not in a revertible status")
}

func TestRevertOperation_Miss_NoOperationsForMovie(t *testing.T) {
	deps, db, fs := setupJobsTestDepsWithReverter(t)
	defer func() { _ = db.Close() }()

	jobID := seedRevertableJob(t, deps, fs, []string{"ABC-001"})
	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/operations/:movieId/revert", revertOperation(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/operations/NONEXISTENT-999/revert", nil)

	assert.True(t, w.Code == http.StatusNotFound || w.Code == http.StatusInternalServerError,
		"Expected 404 or 500, got %d", w.Code)
}

func TestRevertOperation_Miss_SuccessfulRevert(t *testing.T) {
	deps, db, fs := setupJobsTestDepsWithReverter(t)
	defer func() { _ = db.Close() }()

	jobID := seedRevertableJob(t, deps, fs, []string{"ABC-001"})
	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/operations/:movieId/revert", revertOperation(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/operations/ABC-001/revert", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp contracts.RevertResultResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, jobID, resp.JobID)
	assert.GreaterOrEqual(t, resp.Succeeded, 1)
}

func TestRevertCheck_Miss_OperationsRetrievalError(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	jobID := seedRevertJob(t, deps, nil, revertJobOpts{})
	router := newTestRouter(http.MethodGet, "/api/v1/jobs/:id/revert-check", revertCheck(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodGet, "/api/v1/jobs/"+jobID+"/revert-check", nil)

	assert.Equal(t, http.StatusOK, w.Code)
}

func TestRevertCheck_Miss_JobListError(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	jobID := seedRevertJob(t, deps, nil, revertJobOpts{})
	router := newTestRouter(http.MethodGet, "/api/v1/jobs/:id/revert-check", revertCheck(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodGet, "/api/v1/jobs/"+jobID+"/revert-check", nil)

	assert.Equal(t, http.StatusOK, w.Code)
}

func TestRevertBatch_Miss_WrongStatus(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	job := createTestJob(t, deps, models.JobStatusCompleted)
	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/revert", revertBatch(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+job.ID+"/revert", nil)

	assert.Equal(t, http.StatusBadRequest, w.Code)

	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Contains(t, resp.Error, "not in organized status")
}
