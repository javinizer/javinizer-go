package jobs

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"

	"github.com/javinizer/javinizer-go/internal/api/testkit"
)

func TestGetJob_WithOpAndRevertCounts(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	svc := newTestJobDeps(deps)
	jobID := seedJobsData(t, deps)

	router := newTestRouter(http.MethodGet, "/api/v1/jobs/:id", getJob(svc))

	w := performRequest(router, http.MethodGet, "/api/v1/jobs/"+jobID, nil)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp contracts.JobListItem
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, jobID, resp.ID)
	assert.Equal(t, int64(3), resp.OperationCount)
	assert.Equal(t, int64(1), resp.RevertedCount)
}

func TestGetJob_AllTimestampFields(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	svc := newTestJobDeps(deps)
	now := time.Now()
	oneHourAgo := now.Add(-1 * time.Hour)
	twoHoursAgo := now.Add(-2 * time.Hour)

	jobID := uuid.New().String()
	job := &models.Job{
		ID: jobID, Status: models.JobStatusReverted,
		TotalFiles: 2, Completed: 2, Progress: 1.0,
		Destination: "/dest/test", StartedAt: twoHoursAgo,
		CompletedAt: &oneHourAgo, OrganizedAt: &oneHourAgo, RevertedAt: &now,
	}
	require.NoError(t, deps.Repos.JobRepo.Create(context.Background(), job))

	router := newTestRouter(http.MethodGet, "/api/v1/jobs/:id", getJob(svc))

	w := performRequest(router, http.MethodGet, "/api/v1/jobs/"+jobID, nil)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp contracts.JobListItem
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.NotNil(t, resp.CompletedAt)
	assert.NotNil(t, resp.OrganizedAt)
	assert.NotNil(t, resp.RevertedAt)
}

func TestListJobs_VerifyOperationCounts(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	svc := newTestJobDeps(deps)
	seedJobsData(t, deps)

	router := newTestRouter(http.MethodGet, "/api/v1/jobs", listJobs(svc))

	w := performRequest(router, http.MethodGet, "/api/v1/jobs", nil)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp contracts.JobListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Len(t, resp.Jobs, 3)

	for _, j := range resp.Jobs {
		if j.Status == models.JobStatusOrganized {
			assert.Equal(t, int64(3), j.OperationCount)
			assert.Equal(t, int64(1), j.RevertedCount)
		}
	}
}

func TestListOperations_RevertedAtPopulated(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	svc := newTestJobDeps(deps)
	jobID := seedJobsData(t, deps)

	router := newTestRouter(http.MethodGet, "/api/v1/jobs/:id/operations", listOperations(svc))

	w := performRequest(router, http.MethodGet, "/api/v1/jobs/"+jobID+"/operations", nil)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp contracts.OperationListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Len(t, resp.Operations, 3)

	var foundReverted bool
	for _, op := range resp.Operations {
		if op.RevertStatus == models.RevertStatusReverted {
			assert.NotNil(t, op.RevertedAt)
			foundReverted = true
		}
	}
	assert.True(t, foundReverted)
}

func TestRevertBatch_PartiallyFails(t *testing.T) {
	deps, db, fs := setupJobsTestDepsWithReverter(t)
	defer func() { _ = db.Close() }()

	jobID := seedRevertJob(t, deps, fs, revertJobOpts{
		ops: []revertOpSpec{
			{movieID: "PARTIAL-001", seedFile: true, content: "content"},
			{movieID: "PARTIAL-002"},
		},
	})

	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/revert", revertBatch(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/revert", nil)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp contracts.RevertResultResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, 2, resp.Total)
	// The missing file is skipped (anchor_missing), not failed
	assert.GreaterOrEqual(t, resp.Skipped+resp.Failed, 1)
}

func TestRevertOperation_FailedStatusRejected(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	svc := newTestJobDeps(deps)
	job := createTestJob(t, deps, models.JobStatusFailed)

	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/operations/:movieId/revert", revertOperation(svc))

	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+job.ID+"/operations/ABC-001/revert", nil)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestRevertCheck_DisabledConfig(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	cfg := deps.CoreDeps.GetConfig()
	cfg.Output.Operation.AllowRevert = false
	testkit.GetTestRuntime(deps).InitAPIConfig()
	defer func() { _ = db.Close() }()

	svc := newTestJobDeps(deps)

	router := newTestRouter(http.MethodGet, "/api/v1/jobs/:id/revert-check", revertCheck(svc))

	w := performRequest(router, http.MethodGet, "/api/v1/jobs/some-id/revert-check", nil)

	assert.Equal(t, http.StatusForbidden, w.Code)
}

func TestRevertCheck_NoOpsReturnsEmptyOverlaps(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	svc := newTestJobDeps(deps)
	jobID := uuid.New().String()
	job := &models.Job{
		ID: jobID, Status: models.JobStatusOrganized,
		TotalFiles: 0, Completed: 0, Progress: 1.0,
		Destination: "/dest", StartedAt: time.Now(),
	}
	require.NoError(t, deps.Repos.JobRepo.Create(context.Background(), job))

	router := newTestRouter(http.MethodGet, "/api/v1/jobs/:id/revert-check", revertCheck(svc))

	w := performRequest(router, http.MethodGet, "/api/v1/jobs/"+jobID+"/revert-check", nil)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp struct {
		OverlappingBatches []interface{} `json:"overlapping_batches"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Empty(t, resp.OverlappingBatches)
}

func TestRevertCheck_JobMissingReturns404(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	svc := newTestJobDeps(deps)

	router := newTestRouter(http.MethodGet, "/api/v1/jobs/:id/revert-check", revertCheck(svc))

	w := performRequest(router, http.MethodGet, "/api/v1/jobs/nonexistent/revert-check", nil)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestRevertCheck_OverlapAcrossJobs(t *testing.T) {
	deps, db, _ := setupJobsTestDepsWithReverter(t)
	defer func() { _ = db.Close() }()

	svc := newTestJobDeps(deps)
	now := time.Now()
	oneHourAgo := now.Add(-1 * time.Hour)
	twoHoursAgo := now.Add(-2 * time.Hour)

	targetJobID := seedRevertJob(t, deps, nil, revertJobOpts{
		startedAt:   twoHoursAgo,
		organizedAt: &oneHourAgo,
		ops:         []revertOpSpec{{movieID: "SHARED-001", newPath: "/dest/SHARED-001.mp4"}},
	})
	laterJobID := seedRevertJob(t, deps, nil, revertJobOpts{
		destination: "/dest2",
		startedAt:   oneHourAgo,
		organizedAt: &now,
		ops:         []revertOpSpec{{movieID: "SHARED-001", newPath: "/dest2/SHARED-001.mp4"}},
	})

	router := newTestRouter(http.MethodGet, "/api/v1/jobs/:id/revert-check", revertCheck(svc))
	w := performRequest(router, http.MethodGet, "/api/v1/jobs/"+targetJobID+"/revert-check", nil)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp struct {
		OverlappingBatches []struct {
			JobID string `json:"job_id"`
		} `json:"overlapping_batches"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Len(t, resp.OverlappingBatches, 1)
	assert.Equal(t, laterJobID, resp.OverlappingBatches[0].JobID)
}
