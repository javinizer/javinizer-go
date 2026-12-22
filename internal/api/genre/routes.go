package genre

import (
	"github.com/gin-gonic/gin"
)

type invalidateCaches func()

// RegisterRoutes registers all genre and word replacement routes.
func RegisterRoutes(protected *gin.RouterGroup, deps GenreDeps, invalidate invalidateCaches) {
	protected.GET("/genres", listGenres(deps))

	ignored := protected.Group("/genres/ignored")
	ignored.GET("", listIgnoredGenres(deps))
	ignored.POST("", addIgnoredGenre(deps))
	ignored.PUT("", replaceIgnoredGenres(deps))
	ignored.DELETE("", deleteIgnoredGenre(deps))

	favorites := protected.Group("/genres/favorites")
	favorites.GET("", listFavoriteGenres(deps))
	favorites.POST("", addFavoriteGenre(deps))
	favorites.PUT("", replaceFavoriteGenres(deps))
	favorites.DELETE("", deleteFavoriteGenre(deps))

	replacements := protected.Group("/genres/replacements")
	replacements.GET("", listGenreReplacements(deps))
	replacements.POST("", createGenreReplacement(deps, invalidate))
	replacements.PUT("", updateGenreReplacement(deps, invalidate))
	replacements.DELETE("", deleteGenreReplacement(deps, invalidate))
	replacements.GET("/export", exportGenreReplacements(deps))
	replacements.POST("/import", importGenreReplacements(deps, invalidate))

	wordReplacements := protected.Group("/words/replacements")
	wordReplacements.GET("", listWordReplacements(deps))
	wordReplacements.POST("", createWordReplacement(deps, invalidate))
	wordReplacements.PUT("", updateWordReplacement(deps, invalidate))
	wordReplacements.DELETE("", deleteWordReplacement(deps, invalidate))
	wordReplacements.GET("/export", exportReplacements(deps.WordReplacementRepo))
	wordReplacements.POST("/import", importWordReplacements(deps, invalidate))
}
