package batch

import (
	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/middleware"
)

// RegisterRoutes registers the batch job API routes on the given protected router group.
func RegisterRoutes(protected *gin.RouterGroup, writeProtected *gin.RouterGroup, rt *core.APIRuntime) {
	protected.GET("/batch", listBatchJobs(rt))
	writeProtected.POST("/batch/scrape", batchScrape(rt))

	readBatch := protected.Group("/batch", middleware.ValidateJobID())
	{
		readBatch.GET("/:id", getBatchJob(rt))
		readBatch.GET("/:id/results/:resultId/sources", getBatchMovieSources(rt))
		readBatch.GET("/:id/results/:resultId/existing-nfo", getExistingNFO(rt))
		readBatch.POST("/:id/results/:resultId/preview", previewOrganize(rt))
		readBatch.POST("/:id/results/:resultId/display-title-preview", previewDisplayTitle(rt))
		readBatch.POST("/:id/video-collisions", videoCollisionReview(rt))
	}

	writeBatch := writeProtected.Group("/batch", middleware.ValidateJobID())
	{
		writeBatch.DELETE("/:id", deleteBatchJob(rt))
		writeBatch.PATCH("/:id/profile", updateBatchJobProfile(rt))
		writeBatch.POST("/:id/cancel", cancelBatchJob(rt))
		writeBatch.PATCH("/:id/results/:resultId", updateBatchMovie(rt))
		writeBatch.POST("/:id/movies/batch-exclude", batchExcludeMovies(rt))
		writeBatch.POST("/:id/movies/batch-rescrape", batchRescrapeMovies(rt))
		writeBatch.POST("/:id/results/:resultId/poster-crop", updateBatchMoviePosterCrop(rt))
		writeBatch.POST("/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(rt))
		writeBatch.POST("/:id/results/:resultId/field-override", overrideBatchMovieField(rt))
		writeBatch.POST("/:id/results/:resultId/exclude", excludeBatchMovie(rt))
		writeBatch.POST("/:id/results/:resultId/rescrape", rescrapeBatchMovie(rt))
		writeBatch.POST("/:id/organize", organizeJob(rt))
		writeBatch.POST("/:id/update", updateBatchJob(rt))
	}
}
