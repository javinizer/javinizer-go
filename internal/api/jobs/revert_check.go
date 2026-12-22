package jobs

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/models"
)

// @Summary Check for overlapping batches before revert
// @Description Returns advisory information about later batches that share file paths with the target batch. This does NOT block the revert — it provides warnings only (D-07).
// @Tags jobs
// @Produce json
// @Param id path string true "Job ID"
// @Success 200 {object} contracts.RevertCheckResponse
// @Failure 403 {object} contracts.ErrorResponse "Revert is disabled"
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/jobs/{id}/revert-check [get]
func revertCheck(deps JobDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		job, jobID, ok := requireRevertJob(c, deps)
		if !ok {
			return
		}
		targetOps, err := deps.BatchFileOpRepo.FindByBatchJobID(c.Request.Context(), jobID)
		if core.WriteErrorMsgIf(c, http.StatusInternalServerError, err, "Failed to retrieve operations") {
			return
		}

		targetPaths := make(map[string]bool)
		for _, op := range targetOps {
			if op.RevertStatus == models.RevertStatusApplied {
				targetPaths[op.OriginalPath] = true
				targetPaths[op.NewPath] = true
			}
		}
		overlappingBatches := []contracts.OverlapInfo{}
		if len(targetPaths) == 0 {
			c.JSON(http.StatusOK, contracts.RevertCheckResponse{JobID: jobID, OverlappingBatches: overlappingBatches})
			return
		}

		allJobs, err := deps.JobRepo.List(c.Request.Context())
		if core.WriteErrorMsgIf(c, http.StatusInternalServerError, err, "Failed to retrieve job list") {
			return
		}

		for i := range allJobs {
			laterJob := &allJobs[i]
			if laterJob.ID == jobID || laterJob.Status == models.JobStatusReverted ||
				laterJob.StartedAt.Before(job.StartedAt) ||
				(laterJob.StartedAt.Equal(job.StartedAt) && laterJob.ID <= jobID) {
				continue
			}
			laterOps, err := deps.BatchFileOpRepo.FindByBatchJobID(c.Request.Context(), laterJob.ID)
			if core.WriteErrorMsgIf(c, http.StatusInternalServerError, err, "Failed to evaluate overlapping batches") {
				return
			}
			overlapCount := 0
			for _, laterOp := range laterOps {
				if laterOp.RevertStatus == models.RevertStatusApplied && (targetPaths[laterOp.OriginalPath] || targetPaths[laterOp.NewPath]) {
					overlapCount++
				}
			}
			if overlapCount > 0 {
				createdAt := ""
				if !laterJob.StartedAt.IsZero() {
					createdAt = laterJob.StartedAt.UTC().Format("2006-01-02T15:04:05Z")
				}
				overlappingBatches = append(overlappingBatches, contracts.OverlapInfo{
					JobID: laterJob.ID, CreatedAt: createdAt, OperationCount: overlapCount,
				})
			}
		}
		c.JSON(http.StatusOK, contracts.RevertCheckResponse{JobID: jobID, OverlappingBatches: overlappingBatches})
	}
}
