package movie

import (
	"github.com/gin-gonic/gin"
)

// RegisterRoutes registers the movie API endpoints on the given protected router group.
func RegisterRoutes(protected *gin.RouterGroup, writeProtected *gin.RouterGroup, deps MovieDeps) {
	protected.GET("/movies/:id", getMovie(deps))
	protected.GET("/movies", listMovies(deps))
	writeProtected.POST("/scrape", scrapeMovie(deps))
	writeProtected.POST("/movies/:id/rescrape", rescrapeMovie(deps))
	writeProtected.POST("/movies/:id/compare-nfo", compareNFO(deps))
}
