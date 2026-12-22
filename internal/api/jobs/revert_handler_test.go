package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker"
)

func TestRevertBatch_Disabled(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	cfg := deps.CoreDeps.GetConfig()
	cfg.Output.Operation.AllowRevert = false
	testkit.GetTestRuntime(deps).InitAPIConfig()

	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/revert", revertBatch(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/some-id/revert", nil)

	assert.Equal(t, http.StatusForbidden, w.Code)

	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Contains(t, resp.Error, "Revert is disabled")
}

func TestRevertBatch_NotFound(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/revert", revertBatch(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/nonexistent-id/revert", nil)

	assert.Equal(t, http.StatusNotFound, w.Code)

	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Contains(t, resp.Error, "Job not found")
}

func TestRevertBatch_WrongStatus(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	// Create a job with "completed" status (not "organized")
	job := createTestJob(t, deps, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/revert", revertBatch(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+job.ID+"/revert", nil)

	assert.Equal(t, http.StatusBadRequest, w.Code)

	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Contains(t, resp.Error, "not in organized status")
}

func TestRevertBatch_AlreadyReverted(t *testing.T) {
	deps, db, fs := setupJobsTestDepsWithReverter(t)
	defer func() { _ = db.Close() }()

	jobID := seedRevertableJob(t, deps, fs, []string{"ABC-001"})

	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/revert", revertBatch(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/revert", nil)
	require.Equal(t, http.StatusOK, w.Code)

	w2 := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/revert", nil)

	assert.Equal(t, http.StatusConflict, w2.Code)

	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w2.Body.Bytes(), &resp))
	assert.Contains(t, resp.Error, "already reverted")
}

func TestRevertOperation_Disabled(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	cfg := deps.CoreDeps.GetConfig()
	cfg.Output.Operation.AllowRevert = false
	testkit.GetTestRuntime(deps).InitAPIConfig()

	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/operations/:movieId/revert", revertOperation(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/some-id/operations/ABC-001/revert", nil)

	assert.Equal(t, http.StatusForbidden, w.Code)
}

func TestRevertOperation_NotFound(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/operations/:movieId/revert", revertOperation(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/nonexistent-id/operations/ABC-001/revert", nil)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestRevertOperation_WrongStatus(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	// Create a job with "completed" status — neither organized nor reverted
	job := createTestJob(t, deps, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/operations/:movieId/revert", revertOperation(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+job.ID+"/operations/ABC-001/revert", nil)

	assert.Equal(t, http.StatusBadRequest, w.Code)

	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Contains(t, resp.Error, "not in a revertible status")
}

func TestRevertBatch_PartialFailure(t *testing.T) {
	deps, db, fs := setupJobsTestDepsWithReverter(t)
	defer func() { _ = db.Close() }()

	jobID := seedRevertJob(t, deps, fs, revertJobOpts{
		ops: []revertOpSpec{
			{movieID: "ABC-001", seedFile: true, content: "test-content-1"},
			{movieID: "ABC-002"},
		},
	})

	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/revert", revertBatch(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/revert", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp contracts.RevertResultResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, 2, resp.Total)
	assert.GreaterOrEqual(t, resp.Succeeded, 1)
	// Job status should remain organized since not all reverted
	assert.Equal(t, models.JobStatusOrganized, resp.Status)
}

type boundaryFailureReverter struct {
	err   error
	calls int
}

func (r *boundaryFailureReverter) RevertBatch(context.Context, string) (*history.RevertBatchResult, error) {
	r.calls++
	if r.err != nil {
		return nil, r.err
	}
	return &history.RevertBatchResult{Total: 1, Succeeded: 1}, nil
}

func (r *boundaryFailureReverter) RevertScrape(ctx context.Context, jobID, _ string) (*history.RevertBatchResult, error) {
	return r.RevertBatch(ctx, jobID)
}

func TestRevertBackendErrorsDoNotMarkJobReverted(t *testing.T) {
	for _, single := range []bool{false, true} {
		for _, tc := range []struct {
			name   string
			err    error
			status int
		}{
			{"already reverted", history.ErrBatchAlreadyReverted, http.StatusConflict},
			{"no operations", history.ErrNoOperationsFound, http.StatusNotFound},
			{"backend failure", errors.New("private reverter failure"), http.StatusInternalServerError},
		} {
			name := "batch " + tc.name
			if single {
				name = "operation " + tc.name
			}
			t.Run(name, func(t *testing.T) {
				repo := mocks.NewMockJobRepositoryInterface(t)
				job := &models.Job{ID: "job", Status: models.JobStatusOrganized}
				repo.On("FindByID", mock.Anything, "job").Return(job, nil).Once()
				reverter := &boundaryFailureReverter{err: tc.err}
				deps := JobDeps{JobRepo: repo, Reverter: reverter, AllowRevert: true}
				router := gin.New()
				path := "/jobs/job/revert"
				if single {
					path = "/jobs/job/operations/MOV-001/revert"
					router.POST("/jobs/:id/operations/:movieId/revert", revertOperation(deps))
				} else {
					router.POST("/jobs/:id/revert", revertBatch(deps))
				}
				rec := performRequest(router, http.MethodPost, path, nil)
				require.Equal(t, tc.status, rec.Code)
				require.Equal(t, 1, reverter.calls)
				require.Equal(t, models.JobStatusOrganized, job.Status)
				require.Nil(t, job.RevertedAt)
				require.NotContains(t, rec.Body.String(), "private reverter failure")
				repo.AssertNotCalled(t, "Update", mock.Anything, mock.Anything)
			})
		}
	}
}

func TestRevertCompletionCountFailureDoesNotClaimCompletion(t *testing.T) {
	for _, failedStatus := range []models.RevertStatusEnum{models.RevertStatusApplied, models.RevertStatusFailed} {
		t.Run(string(failedStatus), func(t *testing.T) {
			repo := mocks.NewMockJobRepositoryInterface(t)
			ops := mocks.NewMockBatchFileOperationRepositoryInterface(t)
			job := &models.Job{ID: "job", Status: models.JobStatusOrganized}
			repo.On("FindByID", mock.Anything, "job").Return(job, nil).Once()
			failure := errors.New("private count failure")
			var appliedErr error
			if failedStatus == models.RevertStatusApplied {
				appliedErr = failure
			}
			ops.On("CountByBatchJobIDAndRevertStatus", mock.Anything, "job", models.RevertStatusApplied).Return(int64(0), appliedErr).Once()
			if failedStatus == models.RevertStatusFailed {
				ops.On("CountByBatchJobIDAndRevertStatus", mock.Anything, "job", models.RevertStatusFailed).Return(int64(0), failure).Once()
			}
			reverter := &boundaryFailureReverter{}
			deps := JobDeps{JobRepo: repo, BatchFileOpRepo: ops, Reverter: reverter, AllowRevert: true}
			router := newTestRouter(http.MethodPost, "/jobs/:id/operations/:movieId/revert", revertOperation(deps))
			rec := performRequest(router, http.MethodPost, "/jobs/job/operations/MOV-001/revert", nil)
			require.Equal(t, http.StatusInternalServerError, rec.Code)
			require.Contains(t, rec.Body.String(), "Failed to verify revert completion")
			require.NotContains(t, rec.Body.String(), "private count failure")
			require.Equal(t, 1, reverter.calls, "the operation finished, but batch completion remains unverified")
			require.Equal(t, models.JobStatusOrganized, job.Status)
			require.Nil(t, job.RevertedAt)
			repo.AssertNotCalled(t, "Update", mock.Anything, mock.Anything)
		})
	}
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

type statusPersistJobRepoP6 struct {
	database.JobRepositoryInterface
	job       *models.Job
	updateErr error
}

func (r *statusPersistJobRepoP6) FindByID(context.Context, string) (*models.Job, error) {
	job := *r.job
	return &job, nil
}

func (r *statusPersistJobRepoP6) Update(context.Context, *models.Job) error {
	return r.updateErr
}

type statusPersistBatchRepoP6 struct {
	database.BatchFileOperationRepositoryInterface
}

func (statusPersistBatchRepoP6) CountByBatchJobIDAndRevertStatus(context.Context, string, models.RevertStatusEnum) (int64, error) {
	return 0, nil
}

type successfulStatusReverterP6 struct{}

func (successfulStatusReverterP6) RevertBatch(context.Context, string) (*history.RevertBatchResult, error) {
	return &history.RevertBatchResult{Total: 1, Succeeded: 1}, nil
}

func (successfulStatusReverterP6) RevertScrape(context.Context, string, string) (*history.RevertBatchResult, error) {
	return &history.RevertBatchResult{Total: 1, Succeeded: 1}, nil
}

func TestRevertHandlersMarkLiveJobReverted(t *testing.T) {
	for _, tc := range []struct {
		name string
		path func(string) string
	}{
		{name: "batch", path: func(id string) string { return "/api/v1/jobs/" + id + "/revert" }},
		{name: "operation", path: func(id string) string { return "/api/v1/jobs/" + id + "/operations/MOV-001/revert" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := worker.NewInMemoryJobStore()
			liveJob := store.CreateJobBatch(nil)
			jobID := liveJob.ID.String()
			repo := &statusPersistJobRepoP6{
				job: &models.Job{ID: jobID, Status: models.JobStatusOrganized},
			}
			deps := NewJobDeps(repo, statusPersistBatchRepoP6{}, store, successfulStatusReverterP6{}, nil, true)
			router := gin.New()
			if tc.name == "batch" {
				router.POST("/api/v1/jobs/:id/revert", revertBatch(deps))
			} else {
				router.POST("/api/v1/jobs/:id/operations/:movieId/revert", revertOperation(deps))
			}
			w := performRequest(router, http.MethodPost, tc.path(jobID), nil)
			require.Equal(t, http.StatusOK, w.Code)
			_, ok := store.GetJobForControl(jobID)
			require.True(t, ok)
		})
	}
}

func TestRevertHandlersStatusPersistFailure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		route string
	}{
		{name: "batch", route: "/api/v1/jobs/p6-status-failure/revert"},
		{name: "operation", route: "/api/v1/jobs/p6-status-failure/operations/MOV-001/revert"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &statusPersistJobRepoP6{
				job:       &models.Job{ID: "p6-status-failure", Status: models.JobStatusOrganized},
				updateErr: errors.New("status update wedged"),
			}
			deps := NewJobDeps(repo, statusPersistBatchRepoP6{}, nil, successfulStatusReverterP6{}, nil, true)
			router := gin.New()
			if tc.name == "batch" {
				router.POST("/api/v1/jobs/:id/revert", revertBatch(deps))
			} else {
				router.POST("/api/v1/jobs/:id/operations/:movieId/revert", revertOperation(deps))
			}
			w := performRequest(router, http.MethodPost, tc.route, nil)
			require.Equal(t, http.StatusInternalServerError, w.Code)
		})
	}
}

func TestEmitRevertEvent_Severity(t *testing.T) {
	tests := []struct {
		name   string
		msg    string
		result *history.RevertBatchResult
		want   models.EventSeverity
	}{
		{"all success", "revert completed", &history.RevertBatchResult{Total: 2, Succeeded: 2}, models.SeverityInfo},
		{"partial failure", "revert partial", &history.RevertBatchResult{Total: 2, Succeeded: 1, Failed: 1}, models.SeverityWarn},
		{"all failed", "revert failed", &history.RevertBatchResult{Total: 2, Failed: 2}, models.SeverityError},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			emitter := &captureEventEmitter{}
			emitRevertEvent(context.Background(), emitter, tc.msg, "job-1", tc.result, nil)
			assert.Equal(t, tc.want, emitter.severity)
		})
	}
}

func TestEmitRevertEvent_ExtraFields(t *testing.T) {
	emitter := &captureEventEmitter{}
	result := &history.RevertBatchResult{Total: 1, Succeeded: 1}

	emitRevertEvent(context.Background(), emitter, "test", "job-1", result, map[string]any{"movie_id": "M1"})
	assert.NotNil(t, emitter.fields)
	assert.Equal(t, "M1", emitter.fields["movie_id"])
	assert.Equal(t, "job-1", emitter.fields["job_id"])
}

type captureEventEmitter struct {
	severity models.EventSeverity
	fields   map[string]any
}

func (e *captureEventEmitter) EmitScraperEvent(context.Context, string, string, models.EventSeverity, map[string]any) error {
	return nil
}

func (e *captureEventEmitter) EmitOrganizeEvent(_ context.Context, _, _ string, severity models.EventSeverity, fields map[string]any) error {
	e.severity = severity
	e.fields = fields
	return nil
}

func (e *captureEventEmitter) EmitSystemEvent(context.Context, string, string, models.EventSeverity, map[string]any) error {
	return nil
}

func (e *captureEventEmitter) Stats() (int64, int64) {
	return 0, 0
}
