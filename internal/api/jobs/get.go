package jobs

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/database"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
)

// getJob godoc
// @Summary Get a single batch job
// @Description Get details for a specific batch job by ID
// @Tags jobs
// @Produce json
// @Param id path string true "Job ID"
// @Success 200 {object} contracts.JobListItem
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/jobs/{id} [get]
func getJob(deps JobDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		jobID := c.Param("id")

		result, err := deps.GetJobWithStats(c.Request.Context(), jobID)
		if err != nil {
			if database.IsNotFound(err) {
				c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: jobNotFoundMessage, Code: jobNotFoundCode, Params: map[string]any{jobIDKey: jobID}})
				return
			}
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: retrieveJobErrorMessage})
			return
		}

		c.JSON(http.StatusOK, jobWithStatsToListItem(result))
	}
}
