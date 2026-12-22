package genre

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	_ "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/database"
)

type replacementRepo[T any] interface {
	List(ctx context.Context) ([]T, error)
	FindByOriginal(ctx context.Context, original string) (*T, error)
	Create(ctx context.Context, item *T) error
	Upsert(ctx context.Context, item *T) error
	FindByID(ctx context.Context, id uint) (*T, error)
	DeleteByID(ctx context.Context, id uint) error
	Delete(ctx context.Context, original string) error
}

type replacementListResponse[T any] struct {
	Replacements []T   `json:"replacements"`
	Count        int   `json:"count"`
	Total        int64 `json:"total"`
	Limit        int   `json:"limit"`
	Offset       int   `json:"offset"`
}

func listReplacements[T any](defaultLimit, maxLimit int, repo replacementRepo[T]) gin.HandlerFunc {
	return func(c *gin.Context) {
		limit, offset := core.ParsePagination(c, defaultLimit, maxLimit)
		replacements, err := repo.List(c.Request.Context())
		if core.WriteInternalErrorIf(c, err) {
			return
		}
		total := int64(len(replacements))
		offset, end := core.PaginationBounds(len(replacements), limit, offset)
		paged := replacements[offset:end]
		c.JSON(http.StatusOK, replacementListResponse[T]{
			Replacements: paged, Count: len(paged), Total: total, Limit: limit, Offset: offset,
		})
	}
}

func exportReplacements[T any](repo replacementRepo[T]) gin.HandlerFunc {
	return func(c *gin.Context) {
		replacements, err := repo.List(c.Request.Context())
		if core.WriteInternalErrorIf(c, err) {
			return
		}
		c.JSON(http.StatusOK, replacements)
	}
}

type replacementSpec[T any] struct {
	label          string
	repo           replacementRepo[T]
	originalOf     func(*T) string
	validateMode   func(matchMode string) string
	normalizeMode  func(mode string) (string, bool)
	shouldSkip     func(includeDefaults bool, orig string) bool
	build          func(orig, repl, matchMode string) *T
	apply          func(existing *T, repl, matchMode string)
	applyIfChanged func(existing *T, repl, mode string) bool
}

func bindReplacementRequest(c *gin.Context, validateMode func(string) string) (wordReplacementCreateRequest, bool) {
	req, ok := core.BindJSON[wordReplacementCreateRequest](c)
	if !ok {
		return req, false
	}
	req.Original = strings.TrimSpace(req.Original)
	req.Replacement = strings.TrimSpace(req.Replacement)
	if req.Original == "" {
		core.WriteError(c, http.StatusBadRequest, originalRequiredMessage)
		return req, false
	}
	if validateMode != nil {
		if msg := validateMode(req.MatchMode); msg != "" {
			core.WriteError(c, http.StatusBadRequest, msg)
			return req, false
		}
	}
	return req, true
}

func createReplacementHandler[T any](spec replacementSpec[T], invalidate invalidateCaches) gin.HandlerFunc {
	return func(c *gin.Context) {
		req, ok := bindReplacementRequest(c, spec.validateMode)
		if !ok {
			return
		}
		ctx := c.Request.Context()
		existing, err := spec.repo.FindByOriginal(ctx, req.Original)
		if err != nil && !database.IsNotFound(err) {
			core.RespondInternalError(c, err)
			return
		}
		if existing != nil {
			c.JSON(http.StatusOK, existing)
			return
		}
		replacement := spec.build(req.Original, req.Replacement, req.MatchMode)
		if err := spec.repo.Create(ctx, replacement); err != nil {
			if database.IsDuplicateKey(err) {
				if existing, findErr := spec.repo.FindByOriginal(ctx, req.Original); findErr == nil && existing != nil {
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

func updateReplacementHandler[T any](spec replacementSpec[T], invalidate invalidateCaches) gin.HandlerFunc {
	return func(c *gin.Context) {
		req, ok := bindReplacementRequest(c, spec.validateMode)
		if !ok {
			return
		}
		ctx := c.Request.Context()
		existing, err := spec.repo.FindByOriginal(ctx, req.Original)
		if err != nil && !database.IsNotFound(err) {
			core.RespondInternalError(c, err)
			return
		}
		if existing == nil {
			core.WriteError(c, http.StatusNotFound, spec.label+" not found")
			return
		}
		spec.apply(existing, req.Replacement, req.MatchMode)
		if core.WriteInternalErrorIf(c, spec.repo.Upsert(ctx, existing)) {
			return
		}
		invalidate()
		c.JSON(http.StatusOK, existing)
	}
}

func deleteReplacementHandler[T any](spec replacementSpec[T], invalidate invalidateCaches) gin.HandlerFunc {
	return func(c *gin.Context) {
		idStr := c.Query("id")
		original := strings.TrimSpace(c.Query(originalKey))
		ctx := c.Request.Context()

		var (
			found *T
			err   error
			delFn func(context.Context) error
		)
		if idStr != "" {
			id, parseErr := strconv.ParseUint(idStr, 10, 64)
			if core.WriteErrorMsgIf(c, http.StatusBadRequest, parseErr, "id must be a number") {
				return
			}
			found, err = spec.repo.FindByID(ctx, uint(id))
			delFn = func(ctx context.Context) error { return spec.repo.DeleteByID(ctx, uint(id)) }
		} else if original != "" {
			found, err = spec.repo.FindByOriginal(ctx, original)
			delFn = func(ctx context.Context) error { return spec.repo.Delete(ctx, original) }
		} else {
			core.WriteError(c, http.StatusBadRequest, "id or original query parameter is required")
			return
		}

		if err != nil {
			core.WriteLookupError(c, err, spec.label+" not found")
			return
		}
		if core.WriteInternalErrorIf(c, delFn(ctx)) {
			return
		}

		invalidate()
		c.JSON(http.StatusOK, gin.H{messageResponseKey: spec.label + " deleted", originalKey: spec.originalOf(found)})
	}
}

func importReplacementsHandler[T any](spec replacementSpec[T], invalidate invalidateCaches) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxImportBodySize)
		req, ok := core.BindJSON[wordReplacementImportRequest](c)
		if !ok {
			return
		}
		ctx := c.Request.Context()
		var imported, skipped, errorsCount int
		for _, item := range req.Replacements {
			orig, repl := strings.TrimSpace(item.Original), strings.TrimSpace(item.Replacement)
			if orig == "" {
				errorsCount++
				continue
			}
			mode := ""
			if spec.normalizeMode != nil {
				var ok bool
				if mode, ok = spec.normalizeMode(item.MatchMode); !ok {
					errorsCount++
					continue
				}
			}
			if spec.shouldSkip != nil && spec.shouldSkip(req.IncludeDefaults, orig) {
				skipped++
				continue
			}
			existing, err := spec.repo.FindByOriginal(ctx, orig)
			if err != nil && !database.IsNotFound(err) {
				errorsCount++
				continue
			}
			changed := false
			if existing == nil {
				if err := spec.repo.Create(ctx, spec.build(orig, repl, mode)); err != nil {
					errorsCount++
					continue
				}
				changed = true
			} else if spec.applyIfChanged(existing, repl, mode) {
				if err := spec.repo.Upsert(ctx, existing); err != nil {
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
		c.JSON(http.StatusOK, importSummaryResponse{Imported: imported, Skipped: skipped, Errors: errorsCount})
	}
}
