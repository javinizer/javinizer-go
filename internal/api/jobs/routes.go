package jobs

import (
	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/middleware"
)

// RegisterRoutes registers the jobs API routes on the given router groups,
// guarding :id routes with ValidateJobID.
func RegisterRoutes(protected *gin.RouterGroup, writeProtected *gin.RouterGroup, deps JobDeps) {
	protected.GET("/jobs", listJobs(deps))

	readJobs := protected.Group("/jobs", middleware.ValidateJobID())
	{
		readJobs.GET("/:id", getJob(deps))
		readJobs.GET("/:id/operations", listOperations(deps))
		readJobs.GET("/:id/revert-check", revertCheck(deps))
	}

	writeJobs := writeProtected.Group("/jobs", middleware.ValidateJobID())
	{
		writeJobs.POST("/:id/revert", revertBatch(deps))
		writeJobs.POST("/:id/operations/:movieId/revert", revertOperation(deps))
	}
}
