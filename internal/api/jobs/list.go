package jobs

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
)

// @Summary List batch jobs
// @Description Get a list of batch jobs with operation counts and optional status filter
// @Tags jobs
// @Produce json
// @Param status query string false "Filter by job status (organized, reverted, completed, etc.)"
// @Param phase query string false "Filter by durable phase marker (scrape, apply); empty matches all phases"
// @Param limit query int false "Maximum number of jobs to return (0 = unbounded)"
// @Success 200 {object} contracts.JobListResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/jobs [get]
func listJobs(deps JobDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		statusFilter := c.Query("status")
		limit := 0
		if parsed, err := strconv.Atoi(c.Query("limit")); err == nil && parsed > 0 {
			limit = parsed
		}

		results, err := deps.ListJobsWithStatsByStatusAndPhase(c.Request.Context(), statusFilter, c.Query("phase"), limit)
		if core.WriteErrorMsgIf(c, http.StatusInternalServerError, err, "Failed to retrieve jobs") {
			return
		}

		matched := filterMatchingStatus(results, statusFilter, func(r *JobWithStats) models.JobStatus { return r.Job.Status })
		items := core.MapSlice(matched, func(r JobWithStats) contracts.JobListItem {
			item := jobWithStatsToListItem(&r)
			if r.Job.Status == models.JobStatusRunning {
				job := r.Job
				snapshot, _ := jobpersist.Decode(&job)
				item.CurrentPhase = snapshot.CurrentPhase
			}
			return item
		})

		c.JSON(http.StatusOK, contracts.JobListResponse{Jobs: items})
	}
}
