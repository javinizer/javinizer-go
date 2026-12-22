package jobs

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/models"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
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
		phaseFilter := c.Query("phase")
		limit := 0
		if raw := c.Query("limit"); raw != "" {
			if parsed, parseErr := strconv.Atoi(raw); parseErr == nil && parsed > 0 {
				limit = parsed
			}
		}

		results, err := deps.ListJobsWithStatsByStatusAndPhase(c.Request.Context(), statusFilter, phaseFilter, limit)
		if err != nil {
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: "Failed to retrieve jobs"})
			return
		}

		items := make([]contracts.JobListItem, 0)

		visitMatchingJobStatus(results, models.JobStatus(statusFilter), func(result *JobWithStats) models.JobStatus {
			return result.Job.Status
		}, func(result *JobWithStats) {
			item := jobWithStatsToListItem(result)

			if result.Job.Status == models.JobStatusRunning {
				job := result.Job
				snapshot, _ := jobpersist.Decode(&job)
				item.CurrentPhase = snapshot.CurrentPhase
			}

			items = append(items, item)
		})

		c.JSON(http.StatusOK, contracts.JobListResponse{Jobs: items})
	}
}
