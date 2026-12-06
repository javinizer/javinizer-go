package actress

import (
	"github.com/gin-gonic/gin"
)

// RegisterRoutes registers the actress CRUD, search, merge, and import/export routes on the given router groups.
func RegisterRoutes(protected *gin.RouterGroup, writeProtected *gin.RouterGroup, deps ActressDeps) {
	protected.GET("/actresses", listActresses(deps))
	protected.GET("/actresses/:id", getActress(deps))
	writeProtected.POST("/actresses", createActress(deps))
	writeProtected.PUT("/actresses/:id", updateActress(deps))
	writeProtected.DELETE("/actresses/:id", deleteActress(deps))
	protected.GET("/actresses/search", searchActresses(deps))
	protected.GET("/actresses/alias-group", getAliasGroup(deps))
	writeProtected.POST("/actresses/merge/preview", previewActressMerge(deps))
	writeProtected.POST("/actresses/merge", mergeActresses(deps))
	protected.GET("/actresses/export", exportActresses(deps))
	writeProtected.POST("/actresses/import", importActresses(deps))
	protected.GET("/actresses/candidates", ListCandidates(deps))
	writeProtected.POST("/actresses/candidates/:id/promote", PromoteCandidate(deps))
	writeProtected.POST("/actresses/candidates/:id/dismiss", DismissCandidate(deps))
	writeProtected.POST("/actresses/candidates/:id/restore", RestoreCandidate(deps))
	protected.GET("/actresses/collisions", ListCollisions(deps))
	writeProtected.POST("/actresses/collisions/:id/resolve", ResolveCollision(deps))
	writeProtected.POST("/actresses/credits/:id/override", UpdateCreditOverride(deps))
	writeProtected.POST("/actresses/credits/:id/suppress", SuppressCredit(deps))
}
