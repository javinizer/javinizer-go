package genre

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
)

type genreListResponse struct {
	Genres []models.Genre `json:"genres"`
	Count  int            `json:"count"`
}

// listGenres godoc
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
		if err != nil {
			core.RespondInternalError(c, err)
			return
		}

		includeLang := strings.TrimSpace(c.Query("include_translations"))
		if includeLang != "" {
			genreIDs := make([]uint, len(genres))
			for i, g := range genres {
				genreIDs[i] = g.ID
			}
			transMap, err := deps.safeFindTranslationsByIDsAndLanguage(c.Request.Context(), genreIDs, includeLang)
			if err != nil {
				// Translation lookup is best-effort; continue without translations
			} else if transMap != nil {
				for i := range genres {
					genres[i].Translations = transMap[genres[i].ID]
				}
			}
		}

		c.JSON(http.StatusOK, genreListResponse{
			Genres: genres,
			Count:  len(genres),
		})
	}
}

// listGenreReplacements godoc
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
	return listReplacements(500, 1000, func(ctx context.Context) ([]models.GenreReplacement, error) {
		return deps.GenreReplacementRepo.List(ctx)
	})
}

func updateGenreReplacement(deps GenreDeps, invalidate invalidateCaches) gin.HandlerFunc {
	return updateReplacementHandler(replacementUpdateSpec[models.GenreReplacement]{
		notFoundMessage: "genre replacement not found",
		findByOriginal: func(ctx context.Context, orig string) (*models.GenreReplacement, error) {
			return deps.GenreReplacementRepo.FindByOriginal(ctx, orig)
		},
		upsert: func(ctx context.Context, r *models.GenreReplacement) error {
			return deps.GenreReplacementRepo.Upsert(ctx, r)
		},
		apply: func(existing *models.GenreReplacement, repl, _ string) {
			existing.Replacement = repl
		},
	}, invalidate)
}

// createGenreReplacement godoc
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
	return createReplacementHandler(replacementCreateSpec[models.GenreReplacement]{
		findByOriginal: func(ctx context.Context, orig string) (*models.GenreReplacement, error) {
			return deps.GenreReplacementRepo.FindByOriginal(ctx, orig)
		},
		create: func(ctx context.Context, r *models.GenreReplacement) error {
			return deps.GenreReplacementRepo.Create(ctx, r)
		},
		build: func(orig, repl, _ string) *models.GenreReplacement {
			return &models.GenreReplacement{Original: orig, Replacement: repl}
		},
	}, invalidate)
}

type replacementDeleteRepo[T any] interface {
	FindByID(ctx context.Context, id uint) (*T, error)
	DeleteByID(ctx context.Context, id uint) error
	FindByOriginal(ctx context.Context, original string) (*T, error)
	Delete(ctx context.Context, original string) error
}

func deleteReplacementByIDOrOriginal[T any](
	label string,
	repo replacementDeleteRepo[T],
	originalOf func(*T) string,
	invalidate invalidateCaches,
) gin.HandlerFunc {
	return func(c *gin.Context) {
		idStr := c.Query("id")
		original := strings.TrimSpace(c.Query(originalKey))

		var (
			found *T
			err   error
			delFn func(context.Context) error
		)

		if idStr != "" {
			id, parseErr := strconv.ParseUint(idStr, 10, 64)
			if parseErr != nil {
				c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "id must be a number"})
				return
			}
			found, err = repo.FindByID(c.Request.Context(), uint(id))
			delFn = func(ctx context.Context) error { return repo.DeleteByID(ctx, uint(id)) }
		} else if original != "" {
			found, err = repo.FindByOriginal(c.Request.Context(), original)
			delFn = func(ctx context.Context) error { return repo.Delete(ctx, original) }
		} else {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "id or original query parameter is required"})
			return
		}

		if err != nil {
			if database.IsNotFound(err) {
				c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: label + " not found"})
				return
			}
			core.RespondInternalError(c, err)
			return
		}

		if err := delFn(c.Request.Context()); err != nil {
			core.RespondInternalError(c, err)
			return
		}

		invalidate()
		c.JSON(http.StatusOK, gin.H{messageResponseKey: label + " deleted", originalKey: originalOf(found)})
	}
}

// deleteGenreReplacement godoc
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
	return deleteReplacementByIDOrOriginal(
		"genre replacement",
		deps.GenreReplacementRepo,
		func(r *models.GenreReplacement) string { return r.Original },
		invalidate,
	)
}

type importSummaryResponse struct {
	Imported int `json:"imported"`
	Skipped  int `json:"skipped"`
	Errors   int `json:"errors"`
}

func exportGenreReplacements(deps GenreDeps) gin.HandlerFunc {
	return exportReplacements(func(ctx context.Context) ([]models.GenreReplacement, error) {
		return deps.GenreReplacementRepo.List(ctx)
	})
}

func importGenreReplacements(deps GenreDeps, invalidate invalidateCaches) gin.HandlerFunc {
	return importReplacementsHandler(replacementImportSpec[models.GenreReplacement]{
		findByOriginal: func(ctx context.Context, orig string) (*models.GenreReplacement, error) {
			return deps.GenreReplacementRepo.FindByOriginal(ctx, orig)
		},
		create: func(ctx context.Context, r *models.GenreReplacement) error {
			return deps.GenreReplacementRepo.Create(ctx, r)
		},
		upsert: func(ctx context.Context, r *models.GenreReplacement) error {
			return deps.GenreReplacementRepo.Upsert(ctx, r)
		},
		build: func(orig, repl, _ string) *models.GenreReplacement {
			return &models.GenreReplacement{Original: orig, Replacement: repl}
		},
		applyIfChanged: func(existing *models.GenreReplacement, repl, _ string) bool {
			if existing.Replacement == repl {
				return false
			}
			existing.Replacement = repl
			return true
		},
	}, invalidate)
}
