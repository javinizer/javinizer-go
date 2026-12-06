package system

import (
	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/core"
)

// RegisterRoutes registers the protected system routes on the given router groups.
func RegisterRoutes(protected *gin.RouterGroup, writeProtected *gin.RouterGroup, rt *core.APIRuntime) {
	protected.GET("/config", getConfig(rt.Deps()))
	writeProtected.PUT("/config", updateConfig(rt))
	writeProtected.PUT("/config/security", updateSecurityConfig(rt))
	protected.GET("/scrapers", getAvailableScrapers(rt))
	nameOverrides := newJavLibraryNameOverrides(rt)
	protected.GET("/scrapers/javlibrary/name-overrides/:sourceID", nameOverrides.get)
	writeProtected.PUT("/scrapers/javlibrary/name-overrides/:sourceID", nameOverrides.put)
	writeProtected.POST("/proxy/test", testProxy(rt))
	writeProtected.POST("/translation/models", getTranslationModels(rt.Deps()))
	writeProtected.POST("/translation/deepl/usage", getDeepLUsage(rt.Deps()))
}

// RegisterCoreRoutes registers the public core routes (e.g. health check) on the router.
func RegisterCoreRoutes(router *gin.Engine, rt *core.APIRuntime) {
	deps := rt.Deps()
	router.GET("/health", healthCheck(deps))
}
