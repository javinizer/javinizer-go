package genre

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	_ "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/models"
)

type genreListResponse struct {
	Genres []models.Genre `json:"genres"`
	Count  int            `json:"count"`
}

type importSummaryResponse struct {
	Imported int `json:"imported"`
	Skipped  int `json:"skipped"`
	Errors   int `json:"errors"`
}

func genreReplacementSpec(deps GenreDeps) replacementSpec[models.GenreReplacement] {
	return replacementSpec[models.GenreReplacement]{
		label:      "genre replacement",
		repo:       deps.GenreReplacementRepo,
		originalOf: func(r *models.GenreReplacement) string { return r.Original },
		build: func(orig, repl, _ string) *models.GenreReplacement {
			return &models.GenreReplacement{Original: orig, Replacement: repl}
		},
		apply: func(existing *models.GenreReplacement, repl, _ string) { existing.Replacement = repl },
		applyIfChanged: func(existing *models.GenreReplacement, repl, _ string) bool {
			if existing.Replacement == repl {
				return false
			}
			existing.Replacement = repl
			return true
		},
	}
}

// @Summary List genres
// @Description Get a list of all genres, optionally including translations
// @Tags genres
// @Produce json
// @Param include_translations query string false "Language code to include translations for (e.g., 'en')"
// @Success 200 {object} genreListResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/genres [get]
func listGenres(deps GenreDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		genres, err := deps.GenreRepo.List(c.Request.Context())
		if core.WriteInternalErrorIf(c, err) {
			return
		}
		if includeLang := strings.TrimSpace(c.Query("include_translations")); includeLang != "" {
			genreIDs := core.MapSlice(genres, func(g models.Genre) uint { return g.ID })
			if transMap, err := deps.safeFindTranslationsByIDsAndLanguage(c.Request.Context(), genreIDs, includeLang); err == nil && transMap != nil {
				for i := range genres {
					genres[i].Translations = transMap[genres[i].ID]
				}
			}
		}
		c.JSON(http.StatusOK, genreListResponse{Genres: genres, Count: len(genres)})
	}
}

// @Summary List genre replacements
// @Description Get a paginated list of genre replacement rules
// @Tags genres
// @Produce json
// @Param limit query int false "Max results" default(50)
// @Param offset query int false "Skip results" default(0)
// @Success 200 {object} replacementListResponse[models.GenreReplacement]
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/genres/replacements [get]
func listGenreReplacements(deps GenreDeps) gin.HandlerFunc {
	return listReplacements(500, 1000, deps.GenreReplacementRepo)
}

func updateGenreReplacement(deps GenreDeps, invalidate invalidateCaches) gin.HandlerFunc {
	return updateReplacementHandler(genreReplacementSpec(deps), invalidate)
}

// @Summary Create genre replacement
// @Description Create a new genre replacement rule mapping an original genre to a replacement
// @Tags genres
// @Accept json
// @Produce json
// @Param request body wordReplacementCreateRequest true "Genre replacement details"
// @Success 201 {object} models.GenreReplacement
// @Success 200 {object} models.GenreReplacement "Already exists"
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/genres/replacements [post]
func createGenreReplacement(deps GenreDeps, invalidate invalidateCaches) gin.HandlerFunc {
	return createReplacementHandler(genreReplacementSpec(deps), invalidate)
}

// @Summary Delete genre replacement
// @Description Delete a genre replacement rule by original genre name
// @Tags genres
// @Produce json
// @Param id query int false "Replacement ID to delete"
// @Param original query string false "Original genre name to delete (alternative to id)"
// @Success 200 {object} map[string]string
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/genres/replacements [delete]
func deleteGenreReplacement(deps GenreDeps, invalidate invalidateCaches) gin.HandlerFunc {
	return deleteReplacementHandler(genreReplacementSpec(deps), invalidate)
}

func exportGenreReplacements(deps GenreDeps) gin.HandlerFunc {
	return exportReplacements(deps.GenreReplacementRepo)
}

func importGenreReplacements(deps GenreDeps, invalidate invalidateCaches) gin.HandlerFunc {
	return importReplacementsHandler(genreReplacementSpec(deps), invalidate)
}
