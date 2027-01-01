package r18devdump

import (
	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/core"
)

// RegisterRoutes registers the r18.dev dump management routes.
func RegisterRoutes(protected *gin.RouterGroup, writeProtected *gin.RouterGroup, rt *core.APIRuntime) {
	dump := newDumpHandler(rt)
	protected.GET("/r18dev/dump/status", dump.getStatus)
	protected.GET("/r18dev/dump/latest", dump.getLatest)
	protected.GET("/r18dev/dump/search", dump.search)
	writeProtected.POST("/r18dev/dump/download", dump.startDownload)
	writeProtected.POST("/r18dev/dump/update", dump.startUpdate)
	writeProtected.POST("/r18dev/dump/upload", dump.startUpload)
	writeProtected.DELETE("/r18dev/dump", dump.clearDump)
}
