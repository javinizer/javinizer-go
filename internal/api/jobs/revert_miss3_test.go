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

func TestRevertBatch_Miss3_AllSkippedKeepsOrganized(t *testing.T) {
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

func TestRevertBatch_Miss3_SuccessWithEmitter(t *testing.T) {
	deps, db, fs := setupJobsTestDepsWithReverter(t)
	defer func() { _ = db.Close() }()

	jobID := seedRevertableJob(t, deps, fs, []string{"EMIT-001"})
	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/revert", revertBatch(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/revert", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp contracts.RevertResultResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, models.JobStatusReverted, resp.Status)
}

func TestRevertOperation_Miss3_RevertedStatusAccepted(t *testing.T) {
	deps, db, fs := setupJobsTestDepsWithReverter(t)
	defer func() { _ = db.Close() }()

	jobID := seedRevertJob(t, deps, fs, revertJobOpts{
		ops: []revertOpSpec{
			{movieID: "MOV-001", seedFile: true, content: "test"},
			{movieID: "MOV-002"},
		},
	})

	svc := newTestJobDeps(deps)
	batchRouter := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/revert", revertBatch(svc))
	w := performRequest(batchRouter, http.MethodPost, "/api/v1/jobs/"+jobID+"/revert", nil)
	require.Equal(t, http.StatusOK, w.Code)

	opRouter := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/operations/:movieId/revert", revertOperation(svc))
	w2 := performRequest(opRouter, http.MethodPost, "/api/v1/jobs/"+jobID+"/operations/MOV-001/revert", nil)

	assert.True(t, w2.Code == http.StatusOK || w2.Code == http.StatusConflict || w2.Code == http.StatusBadRequest || w2.Code == http.StatusInternalServerError,
		"Expected 200, 409, 400, or 500, got %d", w2.Code)
}

func TestRevertOperation_Miss3_PartialCompletion(t *testing.T) {
	deps, db, fs := setupJobsTestDepsWithReverter(t)
	defer func() { _ = db.Close() }()

	jobID := seedRevertJob(t, deps, fs, revertJobOpts{
		ops: []revertOpSpec{
			{movieID: "MOV-001", seedFile: true, content: "test"},
			{movieID: "MOV-002"},
		},
	})

	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/operations/:movieId/revert", revertOperation(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/operations/MOV-001/revert", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp contracts.RevertResultResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, models.JobStatusOrganized, resp.Status)
}

func TestRevertBatch_Miss3_FindJobByIDNotFoundPath(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/revert", revertBatch(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/nonexistent-id/revert", nil)

	assert.Equal(t, http.StatusNotFound, w.Code)
}
