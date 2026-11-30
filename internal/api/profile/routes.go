package profile

import (
	"github.com/gin-gonic/gin"

	"github.com/javinizer/javinizer-go/internal/api/core"
)

// RegisterRoutes mounts the profile API routes.
func RegisterRoutes(protected *gin.RouterGroup, writeProtected *gin.RouterGroup, rt *core.APIRuntime) {
	protected.GET("/profiles", listProfiles(rt))
	protected.GET("/profiles/:id", getProfile(rt))
	protected.GET("/profiles/:id/export", exportProfile(rt))

	writeProtected.POST("/profiles", createProfile(rt))
	writeProtected.PUT("/profiles/:id", updateProfile(rt))
	writeProtected.DELETE("/profiles/:id", deleteProfile(rt))
	writeProtected.POST("/profiles/import", importProfile(rt))
}
