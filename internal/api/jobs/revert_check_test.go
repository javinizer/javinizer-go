package jobs

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/testkit"
)

func TestRevertCheck_RevertDisabled(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	cfg := deps.CoreDeps.GetConfig()
	cfg.Output.Operation.AllowRevert = false
	testkit.GetTestRuntime(deps).InitAPIConfig() // Refresh APIConfig snapshot after mutating config

	router := newTestRouter(http.MethodGet, "/api/v1/jobs/:id/revert-check", revertCheck(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodGet, "/api/v1/jobs/some-id/revert-check", nil)

	assert.Equal(t, http.StatusForbidden, w.Code)

	var resp contracts.ErrorResponse
	err := json.Unmarshal(w.Body.Bytes(), &resp)
	require.NoError(t, err)
	assert.Contains(t, resp.Error, "Revert is disabled")
}

func TestRevertCheck_JobNotFound(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	router := newTestRouter(http.MethodGet, "/api/v1/jobs/:id/revert-check", revertCheck(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodGet, "/api/v1/jobs/nonexistent-id/revert-check", nil)

	assert.Equal(t, http.StatusNotFound, w.Code)

	var resp contracts.ErrorResponse
	err := json.Unmarshal(w.Body.Bytes(), &resp)
	require.NoError(t, err)
	assert.Contains(t, resp.Error, "Job not found")
}

func TestRevertCheck_NoAppliedOperations(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	jobID := seedRevertJob(t, deps, nil, revertJobOpts{
		startedAt: time.Now().Add(-2 * time.Hour),
	})

	router := newTestRouter(http.MethodGet, "/api/v1/jobs/:id/revert-check", revertCheck(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodGet, "/api/v1/jobs/"+jobID+"/revert-check", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp contracts.RevertCheckResponse
	err := json.Unmarshal(w.Body.Bytes(), &resp)
	require.NoError(t, err)
	assert.Equal(t, jobID, resp.JobID)
	assert.Empty(t, resp.OverlappingBatches)
}

func TestRevertCheck_WithAppliedOps_NoOverlaps(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	jobID := seedRevertJob(t, deps, nil, revertJobOpts{
		destination: "/dest/organized",
		startedAt:   time.Now().Add(-2 * time.Hour),
		ops:         []revertOpSpec{{movieID: "ABC-001", newPath: "/dest/ABC-001.mp4"}},
	})

	router := newTestRouter(http.MethodGet, "/api/v1/jobs/:id/revert-check", revertCheck(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodGet, "/api/v1/jobs/"+jobID+"/revert-check", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp contracts.RevertCheckResponse
	err := json.Unmarshal(w.Body.Bytes(), &resp)
	require.NoError(t, err)
	assert.Equal(t, jobID, resp.JobID)
	assert.Empty(t, resp.OverlappingBatches)
}

func TestRevertCheck_WithOverlappingBatches(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	now := time.Now()
	targetJobID := seedRevertJob(t, deps, nil, revertJobOpts{
		destination: "/dest/target",
		startedAt:   now.Add(-2 * time.Hour),
		ops:         []revertOpSpec{{movieID: "ABC-001", newPath: "/dest/ABC-001.mp4"}},
	})
	laterJobID := seedRevertJob(t, deps, nil, revertJobOpts{
		destination: "/dest/later",
		startedAt:   now.Add(-1 * time.Hour),
		ops:         []revertOpSpec{{movieID: "ABC-001", originalPath: "/dest/ABC-001.mp4", newPath: "/dest2/ABC-001.mp4"}},
	})

	router := newTestRouter(http.MethodGet, "/api/v1/jobs/:id/revert-check", revertCheck(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodGet, "/api/v1/jobs/"+targetJobID+"/revert-check", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp contracts.RevertCheckResponse
	err := json.Unmarshal(w.Body.Bytes(), &resp)
	require.NoError(t, err)
	assert.Equal(t, targetJobID, resp.JobID)
	require.Len(t, resp.OverlappingBatches, 1)
	assert.Equal(t, laterJobID, resp.OverlappingBatches[0].JobID)
	assert.Equal(t, 1, resp.OverlappingBatches[0].OperationCount)
}

func TestRevertCheck_SkipsRevertedJobs(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	now := time.Now()
	targetJobID := seedRevertJob(t, deps, nil, revertJobOpts{
		destination: "/dest/target",
		startedAt:   now.Add(-2 * time.Hour),
		ops:         []revertOpSpec{{movieID: "ABC-001", newPath: "/dest/ABC-001.mp4"}},
	})
	seedRevertJob(t, deps, nil, revertJobOpts{
		status:      models.JobStatusReverted,
		totalFiles:  1,
		completed:   1,
		destination: "/dest/reverted",
		startedAt:   now.Add(-1 * time.Hour),
		revertedAt:  &now,
	})

	router := newTestRouter(http.MethodGet, "/api/v1/jobs/:id/revert-check", revertCheck(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodGet, "/api/v1/jobs/"+targetJobID+"/revert-check", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp contracts.RevertCheckResponse
	err := json.Unmarshal(w.Body.Bytes(), &resp)
	require.NoError(t, err)
	assert.Empty(t, resp.OverlappingBatches)
}

func TestRevertCheck_SkipsEarlierJobs(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	now := time.Now()
	targetJobID := seedRevertJob(t, deps, nil, revertJobOpts{
		destination: "/dest/target",
		startedAt:   now.Add(-2 * time.Hour),
		ops:         []revertOpSpec{{movieID: "ABC-001", newPath: "/dest/ABC-001.mp4"}},
	})
	seedRevertJob(t, deps, nil, revertJobOpts{
		totalFiles:  1,
		completed:   1,
		destination: "/dest/earlier",
		startedAt:   now.Add(-3 * time.Hour),
	})

	router := newTestRouter(http.MethodGet, "/api/v1/jobs/:id/revert-check", revertCheck(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodGet, "/api/v1/jobs/"+targetJobID+"/revert-check", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp contracts.RevertCheckResponse
	err := json.Unmarshal(w.Body.Bytes(), &resp)
	require.NoError(t, err)
	assert.Empty(t, resp.OverlappingBatches, "Earlier jobs should not appear as overlapping")
}
