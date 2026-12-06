package history

import (
	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/database"
)

// RegisterRoutes wires history API endpoints directly to the history repository.
func RegisterRoutes(protected *gin.RouterGroup, writeProtected *gin.RouterGroup, repo database.HistoryRepositoryInterface) {
	protected.GET("/history", getHistory(repo))
	protected.GET("/history/stats", getHistoryStats(repo))
	writeProtected.DELETE("/history/:id", deleteHistory(repo))
	writeProtected.DELETE("/history", deleteHistoryBulk(repo))
}
