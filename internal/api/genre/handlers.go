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

type genreReplacementCreateRequest struct {
	Original    string `json:"original"`
	Replacement string `json:"replacement"`
}

type genreReplacementUpdateRequest struct {
	Original    string `json:"original"`
	Replacement string `json:"replacement"`
}

type genreReplacementListResponse struct {
	Replacements []models.GenreReplacement `json:"replacements"`
	Count        int                       `json:"count"`
	Total        int64                     `json:"total"`
	Limit        int                       `json:"limit"`
	Offset       int                       `json:"offset"`
}

// listGenreReplacements godoc
// @Summary List genre replacements
// @Description Get a paginated list of genre replacement rules
// @Tags genres
// @Produce json
// @Param limit query int false "Max results" default(50)
// @Param offset query int false "Skip results" default(0)
// @Success 200 {object} genreReplacementListResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/genres/replacements [get]
func listGenreReplacements(deps GenreDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		limit, offset := core.ParsePagination(c, 500, 1000)

		replacements, err := deps.GenreReplacementRepo.List(c.Request.Context())
		if err != nil {
			core.RespondInternalError(c, err)
			return
		}

		total := int64(len(replacements))

		offset, end := core.PaginationBounds(len(replacements), limit, offset)

		paged := replacements[offset:end]

		c.JSON(http.StatusOK, genreReplacementListResponse{
			Replacements: paged,
			Count:        len(paged),
			Total:        total,
			Limit:        limit,
			Offset:       offset,
		})
	}
}

func updateGenreReplacement(deps GenreDeps, invalidate invalidateCaches) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req genreReplacementUpdateRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		req.Original = strings.TrimSpace(req.Original)
		req.Replacement = strings.TrimSpace(req.Replacement)

		if req.Original == "" {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: originalRequiredMessage})
			return
		}

		existing, err := deps.GenreReplacementRepo.FindByOriginal(c.Request.Context(), req.Original)
		if err != nil {
			if !database.IsNotFound(err) {
				core.RespondInternalError(c, err)
				return
			}
		}
		if existing == nil {
			c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: "genre replacement not found"})
			return
		}

		existing.Replacement = req.Replacement

		if err := deps.GenreReplacementRepo.Upsert(c.Request.Context(), existing); err != nil {
			core.RespondInternalError(c, err)
			return
		}

		invalidate()

		c.JSON(http.StatusOK, existing)
	}
}

// createGenreReplacement godoc
// @Summary Create genre replacement
// @Description Create a new genre replacement rule mapping an original genre to a replacement
// @Tags genres
// @Accept json
// @Produce json
// @Param request body genreReplacementCreateRequest true "Genre replacement details"
// @Success 201 {object} models.GenreReplacement
// @Success 200 {object} models.GenreReplacement "Already exists"
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/genres/replacements [post]
func createGenreReplacement(deps GenreDeps, invalidate invalidateCaches) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req genreReplacementCreateRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		req.Original = strings.TrimSpace(req.Original)
		req.Replacement = strings.TrimSpace(req.Replacement)

		if req.Original == "" {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: originalRequiredMessage})
			return
		}

		existing, err := deps.GenreReplacementRepo.FindByOriginal(c.Request.Context(), req.Original)
		if err != nil && !database.IsNotFound(err) {
			core.RespondInternalError(c, err)
			return
		}
		if existing != nil {
			c.JSON(http.StatusOK, existing)
			return
		}

		replacement := &models.GenreReplacement{
			Original:    req.Original,
			Replacement: req.Replacement,
		}

		if err := deps.GenreReplacementRepo.Create(c.Request.Context(), replacement); err != nil {
			if database.IsDuplicateKey(err) {
				if existing, findErr := deps.GenreReplacementRepo.FindByOriginal(c.Request.Context(), req.Original); findErr == nil && existing != nil {
					c.JSON(http.StatusOK, existing)
					return
				}
			}
			core.RespondInternalError(c, err)
			return
		}

		invalidate()

		c.JSON(http.StatusCreated, replacement)
	}
}

type replacementDeleteOps struct {
	label            string
	findByID         func(context.Context, uint) (string, error)
	deleteByID       func(context.Context, uint) error
	findByOriginal   func(context.Context, string) (string, error)
	deleteByOriginal func(context.Context, string) error
}

func deleteReplacementByIDOrOriginal(ops replacementDeleteOps, invalidate invalidateCaches) gin.HandlerFunc {
	return func(c *gin.Context) {
		idStr := c.Query("id")
		original := strings.TrimSpace(c.Query(originalKey))

		if idStr != "" {
			id, err := strconv.ParseUint(idStr, 10, 64)
			if err != nil {
				c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "id must be a number"})
				return
			}

			orig, err := ops.findByID(c.Request.Context(), uint(id))
			if err != nil {
				if database.IsNotFound(err) {
					c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: ops.label + " not found"})
					return
				}
				core.RespondInternalError(c, err)
				return
			}

			if err := ops.deleteByID(c.Request.Context(), uint(id)); err != nil {
				core.RespondInternalError(c, err)
				return
			}

			invalidate()

			c.JSON(http.StatusOK, gin.H{messageResponseKey: ops.label + " deleted", originalKey: orig})
			return
		}

		if original != "" {
			orig, err := ops.findByOriginal(c.Request.Context(), original)
			if err != nil {
				if database.IsNotFound(err) {
					c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: ops.label + " not found"})
					return
				}
				core.RespondInternalError(c, err)
				return
			}

			if err := ops.deleteByOriginal(c.Request.Context(), original); err != nil {
				core.RespondInternalError(c, err)
				return
			}

			invalidate()

			c.JSON(http.StatusOK, gin.H{messageResponseKey: ops.label + " deleted", originalKey: orig})
			return
		}

		c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "id or original query parameter is required"})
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
	return deleteReplacementByIDOrOriginal(replacementDeleteOps{
		label: "genre replacement",
		findByID: func(ctx context.Context, id uint) (string, error) {
			r, err := deps.GenreReplacementRepo.FindByID(ctx, id)
			if err != nil {
				return "", err
			}
			return r.Original, nil
		},
		deleteByID: func(ctx context.Context, id uint) error {
			return deps.GenreReplacementRepo.DeleteByID(ctx, id)
		},
		findByOriginal: func(ctx context.Context, orig string) (string, error) {
			r, err := deps.GenreReplacementRepo.FindByOriginal(ctx, orig)
			if err != nil {
				return "", err
			}
			return r.Original, nil
		},
		deleteByOriginal: func(ctx context.Context, orig string) error {
			return deps.GenreReplacementRepo.Delete(ctx, orig)
		},
	}, invalidate)
}

type genreReplacementImportRequest struct {
	Replacements []genreReplacementCreateRequest `json:"replacements"`
}

type importSummaryResponse struct {
	Imported int `json:"imported"`
	Skipped  int `json:"skipped"`
	Errors   int `json:"errors"`
}

func exportGenreReplacements(deps GenreDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		replacements, err := deps.GenreReplacementRepo.List(c.Request.Context())
		if err != nil {
			core.RespondInternalError(c, err)
			return
		}

		c.JSON(http.StatusOK, replacements)
	}
}

func importGenreReplacements(deps GenreDeps, invalidate invalidateCaches) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 10<<20)

		var req genreReplacementImportRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		var imported, skipped, errorsCount int

		for _, item := range req.Replacements {
			orig := strings.TrimSpace(item.Original)
			repl := strings.TrimSpace(item.Replacement)

			if orig == "" {
				errorsCount++
				continue
			}

			existing, err := deps.GenreReplacementRepo.FindByOriginal(c.Request.Context(), orig)
			if err != nil && !database.IsNotFound(err) {
				errorsCount++
				continue
			}

			var changed bool

			if existing == nil {
				replacement := &models.GenreReplacement{
					Original:    orig,
					Replacement: repl,
				}
				if err := deps.GenreReplacementRepo.Create(c.Request.Context(), replacement); err != nil {
					errorsCount++
					continue
				}
				changed = true
			} else if existing.Replacement != repl {
				existing.Replacement = repl
				if err := deps.GenreReplacementRepo.Upsert(c.Request.Context(), existing); err != nil {
					errorsCount++
					continue
				}
				changed = true
			}

			if changed {
				imported++
			} else {
				skipped++
			}
		}

		if imported > 0 {
			invalidate()
		}

		c.JSON(http.StatusOK, importSummaryResponse{
			Imported: imported,
			Skipped:  skipped,
			Errors:   errorsCount,
		})
	}
}
