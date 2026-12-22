package desktop

import (
	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/core"
)

// RegisterRoutes wires the desktop bundle upgrade endpoints onto the router groups.
func RegisterRoutes(protected *gin.RouterGroup, writeProtected *gin.RouterGroup, deps *core.APIDeps) {
	writeProtected.POST("/desktop/upgrade", upgrade(deps.CoreDeps))
	protected.GET("/desktop/upgrade/status", upgradeStatus(deps.CoreDeps))
}
