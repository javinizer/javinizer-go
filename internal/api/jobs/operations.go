package jobs

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/models"
)

// @Summary List operations for a batch job
// @Description Get all file operations for a specific batch job with before/after paths
// @Tags jobs
// @Produce json
// @Param id path string true "Job ID"
// @Success 200 {object} contracts.OperationListResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/jobs/{id}/operations [get]
func listOperations(deps JobDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		job, jobID, ok := findJobForRequest(c, deps)
		if !ok {
			return
		}
		ops, err := deps.BatchFileOpRepo.FindByBatchJobID(c.Request.Context(), jobID)
		if core.WriteErrorMsgIf(c, http.StatusInternalServerError, err, "Failed to retrieve operations") {
			return
		}
		items := core.MapSlice(ops, func(op models.BatchFileOperation) contracts.OperationItem {
			return contracts.OperationItem{
				ID: op.ID, MovieID: op.MovieID, OriginalPath: op.OriginalPath, NewPath: op.NewPath,
				OperationType: op.OperationType, RevertStatus: op.RevertStatus,
				RevertedAt: contracts.FormatTimePtr(op.RevertedAt), InPlaceRenamed: op.InPlaceRenamed,
				CreatedAt: op.CreatedAt.Format(time.RFC3339),
			}
		})
		c.JSON(http.StatusOK, contracts.OperationListResponse{
			JobID: jobID, JobStatus: job.Status, Operations: items, Total: int64(len(items)),
		})
	}
}
