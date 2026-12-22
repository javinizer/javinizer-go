package jobs

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/eventlog"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker"
)

func buildRevertResponse(jobID string, jobStatus models.JobStatus, result *history.RevertBatchResult) contracts.RevertResultResponse {
	resp := contracts.RevertResultResponse{
		JobID: jobID, Status: jobStatus, Total: result.Total,
		Succeeded: result.Succeeded, Skipped: result.Skipped, Failed: result.Failed,
	}
	for _, o := range result.Outcomes {
		if o.Outcome != models.RevertOutcomeReverted {
			resp.Errors = append(resp.Errors, contracts.RevertFileError{
				OperationID: o.OperationID, MovieID: o.MovieID,
				OriginalPath: o.OriginalPath, NewPath: o.NewPath,
				Error: o.Error, Outcome: o.Outcome, Reason: o.Reason,
			})
		}
	}
	return resp
}

func syncLiveEnvelopeGeneration(store worker.JobStoreInterface, jobID string, generation uint64) {
	if syncer, ok := store.(interface{ SyncEnvelopeGeneration(string, uint64) bool }); ok {
		syncer.SyncEnvelopeGeneration(jobID, generation)
	}
}

func emitRevertEvent(ctx context.Context, emitter eventlog.EventEmitter, message string, jobID string, result *history.RevertBatchResult, extraFields map[string]any) {
	if emitter == nil {
		return
	}
	sev := models.SeverityInfo
	if result.Failed > 0 && result.Succeeded > 0 {
		sev = models.SeverityWarn
	} else if result.Failed > 0 {
		sev = models.SeverityError
	}
	fields := map[string]any{jobIDKey: jobID, "succeeded": result.Succeeded, "skipped": result.Skipped, "failed": result.Failed}
	for k, v := range extraFields {
		fields[k] = v
	}
	_ = emitter.EmitOrganizeEvent(ctx, "revert", message, sev, fields)
}

func writeRevertError(c *gin.Context, err error, conflict, notFound, failure string) {
	switch {
	case errors.Is(err, history.ErrBatchAlreadyReverted):
		core.WriteError(c, http.StatusConflict, conflict)
	case errors.Is(err, history.ErrNoOperationsFound):
		core.WriteError(c, http.StatusNotFound, notFound)
	default:
		core.WriteError(c, http.StatusInternalServerError, failure)
	}
}

func finalizeRevertedJob(c *gin.Context, deps JobDeps, job *models.Job, jobID string) bool {
	if core.WriteErrorMsgIf(c, http.StatusInternalServerError, history.MarkJobReverted(c.Request.Context(), deps.JobRepo, job), "Failed to persist reverted status") {
		return false
	}
	if batchJob, ok := deps.JobStore.GetJobForControl(jobID); ok {
		batchJob.MarkReverted()
	}
	syncLiveEnvelopeGeneration(deps.JobStore, jobID, job.EnvelopeGeneration)
	return true
}

// @Summary Revert a batch job
// @Description Revert all file organization operations for a batch job, moving files back to original paths
// @Tags jobs
// @Produce json
// @Param id path string true "Job ID"
// @Success 200 {object} contracts.RevertResultResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 403 {object} contracts.ErrorResponse "Revert is disabled"
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 409 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/jobs/{id}/revert [post]
func revertBatch(deps JobDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		job, jobID, ok := requireRevertJob(c, deps)
		if !ok {
			return
		}
		if job.Status == models.JobStatusReverted {
			core.WriteError(c, http.StatusConflict, "Batch already reverted")
			return
		}
		if job.Status != models.JobStatusOrganized {
			core.WriteError(c, http.StatusBadRequest, "Job is not in organized status")
			return
		}

		result, err := deps.Reverter.RevertBatch(c.Request.Context(), jobID)
		if err != nil {
			writeRevertError(c, err, "Batch already reverted", "No operations found for batch", "Failed to revert batch")
			return
		}

		jobStatus := models.JobStatusOrganized
		if result.Failed == 0 && result.Skipped == 0 {
			if !finalizeRevertedJob(c, deps, job, jobID) {
				return
			}
			jobStatus = models.JobStatusReverted
		}
		c.JSON(http.StatusOK, buildRevertResponse(jobID, jobStatus, result))
		emitRevertEvent(c.Request.Context(), deps.EventEmitter, fmt.Sprintf("Batch revert completed for job %s", jobID), jobID, result, nil)
	}
}

// @Summary Revert a specific movie within a batch job
// @Description Revert file operations for a specific movie within a batch job
// @Tags jobs
// @Produce json
// @Param id path string true "Job ID"
// @Param movieId path string true "Movie ID"
// @Success 200 {object} contracts.RevertResultResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 403 {object} contracts.ErrorResponse "Revert is disabled"
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 409 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/jobs/{id}/operations/{movieId}/revert [post]
func revertOperation(deps JobDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		job, jobID, ok := requireRevertJob(c, deps)
		if !ok {
			return
		}
		movieID := c.Param("movieId")
		if job.Status != models.JobStatusOrganized && job.Status != models.JobStatusReverted {
			core.WriteError(c, http.StatusBadRequest, "Job is not in a revertible status")
			return
		}

		result, err := deps.Reverter.RevertScrape(c.Request.Context(), jobID, movieID)
		if err != nil {
			writeRevertError(c, err, "Operation already reverted", "No operations found for the specified movie", "Failed to revert operation")
			return
		}

		hasPending, err := history.HasPendingRevertOperations(c.Request.Context(), deps.BatchFileOpRepo, jobID)
		if core.WriteErrorMsgIf(c, http.StatusInternalServerError, err, "Failed to verify revert completion") {
			return
		}

		jobStatus := models.JobStatusOrganized
		if !hasPending {
			if !finalizeRevertedJob(c, deps, job, jobID) {
				return
			}
			jobStatus = models.JobStatusReverted
		}
		c.JSON(http.StatusOK, buildRevertResponse(jobID, jobStatus, result))
		emitRevertEvent(c.Request.Context(), deps.EventEmitter, fmt.Sprintf("Reverted movie %s in job %s", movieID, jobID), jobID, result, map[string]any{"movie_id": movieID})
	}
}
