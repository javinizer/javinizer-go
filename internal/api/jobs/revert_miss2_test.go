package jobs

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRevertBatch_Miss2_SuccessFullRevert(t *testing.T) {
	deps, db, fs := setupJobsTestDepsWithReverter(t)
	defer func() { _ = db.Close() }()

	jobID := seedRevertableJob(t, deps, fs, []string{"FULL-001"})
	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/revert", revertBatch(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/revert", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp contracts.RevertResultResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, models.JobStatusReverted, resp.Status)
	assert.Equal(t, 1, resp.Succeeded)
	assert.Equal(t, 0, resp.Failed)
}

func TestRevertBatch_Miss2_PartialRevert(t *testing.T) {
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

func TestRevertBatch_Miss2_AlreadyReverted(t *testing.T) {
	deps, db, fs := setupJobsTestDepsWithReverter(t)
	defer func() { _ = db.Close() }()

	jobID := seedRevertableJob(t, deps, fs, []string{"REV-001"})
	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/revert", revertBatch(newTestJobDeps(deps)))

	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/revert", nil)
	require.Equal(t, http.StatusOK, w.Code)

	w2 := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/revert", nil)
	assert.Equal(t, http.StatusConflict, w2.Code)
}

func TestRevertOperation_Miss2_Success(t *testing.T) {
	deps, db, fs := setupJobsTestDepsWithReverter(t)
	defer func() { _ = db.Close() }()

	jobID := seedRevertableJob(t, deps, fs, []string{"SINGLE-001"})
	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/operations/:movieId/revert", revertOperation(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/operations/SINGLE-001/revert", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp contracts.RevertResultResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, jobID, resp.JobID)
	assert.GreaterOrEqual(t, resp.Succeeded, 1)
}

func TestRevertOperation_Miss2_InvalidStatus(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	job := createTestJob(t, deps, models.JobStatusCompleted)
	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/operations/:movieId/revert", revertOperation(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+job.ID+"/operations/ABC-001/revert", nil)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}
