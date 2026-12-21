package jobs

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/testkit"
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

func TestRevertBatch_Success(t *testing.T) {
	deps, db, fs := setupJobsTestDepsWithReverter(t)
	defer func() { _ = db.Close() }()

	jobID := seedRevertableJob(t, deps, fs, []string{"ABC-001"})

	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/revert", revertBatch(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/revert", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp contracts.RevertResultResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, jobID, resp.JobID)
	assert.Equal(t, models.JobStatusReverted, resp.Status)
	assert.Equal(t, 1, resp.Total)
	assert.Equal(t, 1, resp.Succeeded)
	assert.Equal(t, 0, resp.Failed)
	assert.Empty(t, resp.Errors)

	// Verify file was moved back
	_, err := afero.Exists(fs, "/src/ABC-001.mp4")
	assert.NoError(t, err)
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

func TestRevertBatch_NoOperationsFound(t *testing.T) {
	deps, db, _ := setupJobsTestDepsWithReverter(t)
	defer func() { _ = db.Close() }()

	now := time.Now()
	jobID := seedRevertJob(t, deps, nil, revertJobOpts{
		startedAt:   now.Add(-2 * time.Hour),
		organizedAt: &now,
	})

	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/revert", revertBatch(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/revert", nil)

	assert.Equal(t, http.StatusNotFound, w.Code)

	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Contains(t, resp.Error, "No operations found")
}

func TestRevertBatch_MultipleMovies(t *testing.T) {
	deps, db, fs := setupJobsTestDepsWithReverter(t)
	defer func() { _ = db.Close() }()

	jobID := seedRevertableJob(t, deps, fs, []string{"ABC-001", "ABC-002"})
	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/revert", revertBatch(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/revert", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp contracts.RevertResultResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, 2, resp.Total)
	assert.Equal(t, 2, resp.Succeeded)
	assert.Equal(t, 0, resp.Failed)
	assert.Empty(t, resp.Errors)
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

func TestRevertOperation_Success(t *testing.T) {
	deps, db, fs := setupJobsTestDepsWithReverter(t)
	defer func() { _ = db.Close() }()

	jobID := seedRevertableJob(t, deps, fs, []string{"ABC-001", "ABC-002"})

	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/operations/:movieId/revert", revertOperation(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/operations/ABC-001/revert", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp contracts.RevertResultResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, jobID, resp.JobID)
	assert.GreaterOrEqual(t, resp.Succeeded, 1)
}

func TestRevertOperation_AlreadyReverted(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	deps.Reverter = history.NewReverter(afero.NewOsFs(), deps.Repos.BatchFileOpRepo)

	ctx := t.Context()
	jobID := createTestJob(t, deps, models.JobStatusOrganized).ID
	dir := t.TempDir()
	source := func(id string) string { return filepath.Join(dir, "incoming", id+".mp4") }
	organized := func(id string) string { return filepath.Join(dir, "organized", id, id+".mp4") }
	for _, id := range []string{"ABC-001", "ABC-002"} {
		require.NoError(t, os.MkdirAll(filepath.Dir(source(id)), 0o755))
		require.NoError(t, os.MkdirAll(filepath.Dir(organized(id)), 0o755))
		require.NoError(t, os.WriteFile(organized(id), []byte("test-content-"+id), 0o644))
		require.NoError(t, deps.Repos.BatchFileOpRepo.Create(ctx, &models.BatchFileOperation{
			BatchJobID: jobID, MovieID: id, OriginalPath: source(id), NewPath: organized(id),
			OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied,
		}))
	}

	router := gin.New()
	v1 := router.Group("/api/v1")
	RegisterRoutes(v1, v1, newTestJobDeps(deps))

	// First revert succeeds
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/operations/ABC-001/revert", nil)
	require.Equal(t, http.StatusOK, w.Code)

	// Only the requested movie was reverted. Repeating it must not touch the
	// restored file, the sibling's pending operation, or the organized job.
	rows, err := deps.Repos.BatchFileOpRepo.FindByBatchJobID(ctx, jobID)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	statuses := map[string]models.RevertStatusEnum{}
	for _, row := range rows {
		statuses[row.MovieID] = row.RevertStatus
	}
	require.Equal(t, models.RevertStatusReverted, statuses["ABC-001"])
	require.Equal(t, models.RevertStatusApplied, statuses["ABC-002"])
	jobBeforeRetry, err := deps.Repos.JobRepo.FindByID(ctx, jobID)
	require.NoError(t, err)
	require.Equal(t, models.JobStatusOrganized, jobBeforeRetry.Status)
	writes := map[string]string{source("ABC-001"): "test-content-ABC-001", organized("ABC-002"): "test-content-ABC-002"}
	beforeFiles := make(map[string]os.FileInfo, len(writes))
	for path, want := range writes {
		data, err := os.ReadFile(path)
		require.NoError(t, err, path)
		require.Equal(t, want, string(data), path)
		beforeFiles[path], err = os.Stat(path)
		require.NoError(t, err, path)
	}
	for _, path := range []string{organized("ABC-001"), source("ABC-002")} {
		require.NoFileExists(t, path)
	}

	w2 := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/operations/ABC-001/revert", nil)

	require.Equal(t, http.StatusConflict, w2.Code, w2.Body.String())
	require.JSONEq(t, `{"error":"Operation already reverted"}`, w2.Body.String())
	after, err := deps.Repos.BatchFileOpRepo.FindByBatchJobID(ctx, jobID)
	require.NoError(t, err)
	require.ElementsMatch(t, rows, after)
	jobAfterRetry, err := deps.Repos.JobRepo.FindByID(ctx, jobID)
	require.NoError(t, err)
	require.Equal(t, jobBeforeRetry, jobAfterRetry)
	for path, want := range writes {
		data, err := os.ReadFile(path)
		require.NoError(t, err, path)
		require.Equal(t, want, string(data), path)
		info, err := os.Stat(path)
		require.NoError(t, err, path)
		require.True(t, os.SameFile(beforeFiles[path], info), path)
		require.Equal(t, beforeFiles[path].ModTime(), info.ModTime(), path)
	}
	for _, path := range []string{organized("ABC-001"), source("ABC-002")} {
		require.NoFileExists(t, path)
	}
}

func TestRevertOperation_NoOpRemainsSuccessful(t *testing.T) {
	for _, withPriorRevert := range []bool{false, true} {
		t.Run(map[bool]string{false: "no-op only", true: "no-op plus reverted"}[withPriorRevert], func(t *testing.T) {
			deps, db, fs := setupJobsTestDepsWithReverter(t)
			t.Cleanup(func() { _ = db.Close() })
			jobID := seedRevertableJob(t, deps, fs, []string{"ABC-002"})
			ctx := t.Context()
			const sharedPath = "/dest/ABC-002/ABC-002.mp4"
			ops := deps.Repos.BatchFileOpRepo
			require.NoError(t, ops.Create(ctx, &models.BatchFileOperation{
				BatchJobID: jobID, MovieID: "ABC-001", OriginalPath: "/src/ABC-001.mp4",
				NewPath: sharedPath, OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusNoOp,
			}))
			if withPriorRevert {
				require.NoError(t, ops.Create(ctx, &models.BatchFileOperation{
					BatchJobID: jobID, MovieID: "ABC-001", OriginalPath: "/src/older-ABC-001.mp4",
					OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusReverted,
				}))
			}
			before, err := ops.FindByBatchJobID(ctx, jobID)
			require.NoError(t, err)
			router := newTestRouter(http.MethodPost, "/jobs/:id/operations/:movieId/revert", revertOperation(newTestJobDeps(deps)))
			response := performRequest(router, http.MethodPost, "/jobs/"+jobID+"/operations/ABC-001/revert", nil)
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			var result contracts.RevertResultResponse
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
			require.Equal(t, models.JobStatusOrganized, result.Status)
			require.Zero(t, result.Total)
			require.Zero(t, result.Succeeded)
			require.Zero(t, result.Failed)
			require.Empty(t, result.Errors)
			after, err := ops.FindByBatchJobID(ctx, jobID)
			require.NoError(t, err)
			require.ElementsMatch(t, before, after)
			pending, err := afero.ReadFile(fs, sharedPath)
			require.NoError(t, err)
			require.Equal(t, "test-content-ABC-002", string(pending))
		})
	}
}

func TestRevertOperation_NoOperationsForMovie(t *testing.T) {
	deps, db, fs := setupJobsTestDepsWithReverter(t)
	defer func() { _ = db.Close() }()

	jobID := seedRevertableJob(t, deps, fs, []string{"ABC-001"})

	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/operations/:movieId/revert", revertOperation(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/operations/NONEXISTENT-999/revert", nil)

	assert.Equal(t, http.StatusNotFound, w.Code)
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

func TestRevertBatch_AllRevertedUpdatesJobStatus(t *testing.T) {
	deps, db, fs := setupJobsTestDepsWithReverter(t)
	defer func() { _ = db.Close() }()

	jobID := seedRevertableJob(t, deps, fs, []string{"MOV-001"})
	router := newTestRouter(http.MethodPost, "/api/v1/jobs/:id/revert", revertBatch(newTestJobDeps(deps)))
	w := performRequest(router, http.MethodPost, "/api/v1/jobs/"+jobID+"/revert", nil)

	require.Equal(t, http.StatusOK, w.Code)

	var resp contracts.RevertResultResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, models.JobStatusReverted, resp.Status)

	// Verify the job was updated in the DB
	updatedJob, err := deps.Repos.JobRepo.FindByID(context.Background(), jobID)
	require.NoError(t, err)
	assert.Equal(t, models.JobStatusReverted, updatedJob.Status)
	assert.NotNil(t, updatedJob.RevertedAt)
}
