package genre

import (
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/database"
)

type replacementListResponse[T any] struct {
	Replacements []T   `json:"replacements"`
	Count        int   `json:"count"`
	Total        int64 `json:"total"`
	Limit        int   `json:"limit"`
	Offset       int   `json:"offset"`
}

func listReplacements[T any](defaultLimit, maxLimit int, list func(context.Context) ([]T, error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		limit, offset := core.ParsePagination(c, defaultLimit, maxLimit)
		replacements, err := list(c.Request.Context())
		if err != nil {
			core.RespondInternalError(c, err)
			return
		}
		total := int64(len(replacements))
		offset, end := core.PaginationBounds(len(replacements), limit, offset)
		paged := replacements[offset:end]
		c.JSON(http.StatusOK, replacementListResponse[T]{
			Replacements: paged,
			Count:        len(paged),
			Total:        total,
			Limit:        limit,
			Offset:       offset,
		})
	}
}

func exportReplacements[T any](list func(context.Context) ([]T, error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		replacements, err := list(c.Request.Context())
		if err != nil {
			core.RespondInternalError(c, err)
			return
		}
		c.JSON(http.StatusOK, replacements)
	}
}

type replacementCreateSpec[T any] struct {
	findByOriginal func(context.Context, string) (*T, error)
	create         func(context.Context, *T) error
	build          func(orig, repl, matchMode string) *T
	validateMode   func(matchMode string) string
}

func createReplacementHandler[T any](spec replacementCreateSpec[T], invalidate invalidateCaches) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req wordReplacementCreateRequest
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
		if spec.validateMode != nil {
			if msg := spec.validateMode(req.MatchMode); msg != "" {
				c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: msg})
				return
			}
		}
		existing, err := spec.findByOriginal(c.Request.Context(), req.Original)
		if err != nil && !database.IsNotFound(err) {
			core.RespondInternalError(c, err)
			return
		}
		if existing != nil {
			c.JSON(http.StatusOK, existing)
			return
		}
		replacement := spec.build(req.Original, req.Replacement, req.MatchMode)
		if err := spec.create(c.Request.Context(), replacement); err != nil {
			if database.IsDuplicateKey(err) {
				if existing, findErr := spec.findByOriginal(c.Request.Context(), req.Original); findErr == nil && existing != nil {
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

type replacementUpdateSpec[T any] struct {
	notFoundMessage string
	findByOriginal  func(context.Context, string) (*T, error)
	upsert          func(context.Context, *T) error
	apply           func(existing *T, repl, matchMode string)
	validateMode    func(matchMode string) string
}

func updateReplacementHandler[T any](spec replacementUpdateSpec[T], invalidate invalidateCaches) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req wordReplacementUpdateRequest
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
		if spec.validateMode != nil {
			if msg := spec.validateMode(req.MatchMode); msg != "" {
				c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: msg})
				return
			}
		}
		existing, err := spec.findByOriginal(c.Request.Context(), req.Original)
		if err != nil && !database.IsNotFound(err) {
			core.RespondInternalError(c, err)
			return
		}
		if existing == nil {
			c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: spec.notFoundMessage})
			return
		}
		spec.apply(existing, req.Replacement, req.MatchMode)
		if err := spec.upsert(c.Request.Context(), existing); err != nil {
			core.RespondInternalError(c, err)
			return
		}
		invalidate()
		c.JSON(http.StatusOK, existing)
	}
}

type replacementImportSpec[T any] struct {
	findByOriginal func(context.Context, string) (*T, error)
	create         func(context.Context, *T) error
	upsert         func(context.Context, *T) error
	normalizeMode  func(mode string) (string, bool)
	shouldSkip     func(includeDefaults bool, orig string) bool
	build          func(orig, repl, mode string) *T
	applyIfChanged func(existing *T, repl, mode string) bool
}

func importReplacementsHandler[T any](spec replacementImportSpec[T], invalidate invalidateCaches) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxImportBodySize)
		var req wordReplacementImportRequest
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
			mode := ""
			if spec.normalizeMode != nil {
				var ok bool
				mode, ok = spec.normalizeMode(item.MatchMode)
				if !ok {
					errorsCount++
					continue
				}
			}
			if spec.shouldSkip != nil && spec.shouldSkip(req.IncludeDefaults, orig) {
				skipped++
				continue
			}
			existing, err := spec.findByOriginal(c.Request.Context(), orig)
			if err != nil && !database.IsNotFound(err) {
				errorsCount++
				continue
			}
			changed := false
			if existing == nil {
				if err := spec.create(c.Request.Context(), spec.build(orig, repl, mode)); err != nil {
					errorsCount++
					continue
				}
				changed = true
			} else if spec.applyIfChanged(existing, repl, mode) {
				if err := spec.upsert(c.Request.Context(), existing); err != nil {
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
