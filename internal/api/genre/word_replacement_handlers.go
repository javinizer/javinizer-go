package genre

import (
	"context"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
)

const maxImportBodySize = 10 << 20

type wordReplacementCreateRequest struct {
	Original    string `json:"original"`
	Replacement string `json:"replacement"`
	MatchMode   string `json:"match_mode"`
}

type wordReplacementUpdateRequest struct {
	Original    string `json:"original"`
	Replacement string `json:"replacement"`
	MatchMode   string `json:"match_mode"`
}

// validateMatchModeParam rejects unknown modes; empty means "not provided". (#228)
func validateMatchModeParam(mode string) bool {
	return mode == "" || models.IsValidMatchMode(mode)
}

func validateWordMatchMode(mode string) string {
	if !validateMatchModeParam(mode) {
		return "match_mode must be literal or wildcard"
	}
	return ""
}

func listWordReplacements(deps GenreDeps) gin.HandlerFunc {
	return listReplacements(200, 500, func(ctx context.Context) ([]models.WordReplacement, error) {
		return deps.WordReplacementRepo.List(ctx)
	})
}

func createWordReplacement(deps GenreDeps, invalidate invalidateCaches) gin.HandlerFunc {
	return createReplacementHandler(replacementCreateSpec[models.WordReplacement]{
		findByOriginal: func(ctx context.Context, orig string) (*models.WordReplacement, error) {
			return deps.WordReplacementRepo.FindByOriginal(ctx, orig)
		},
		create: func(ctx context.Context, r *models.WordReplacement) error {
			return deps.WordReplacementRepo.Create(ctx, r)
		},
		validateMode: validateWordMatchMode,
		build: func(orig, repl, matchMode string) *models.WordReplacement {
			return &models.WordReplacement{Original: orig, Replacement: repl, MatchMode: matchMode}
		},
	}, invalidate)
}

func updateWordReplacement(deps GenreDeps, invalidate invalidateCaches) gin.HandlerFunc {
	return updateReplacementHandler(replacementUpdateSpec[models.WordReplacement]{
		notFoundMessage: "word replacement not found",
		findByOriginal: func(ctx context.Context, orig string) (*models.WordReplacement, error) {
			return deps.WordReplacementRepo.FindByOriginal(ctx, orig)
		},
		upsert: func(ctx context.Context, r *models.WordReplacement) error {
			return deps.WordReplacementRepo.Upsert(ctx, r)
		},
		validateMode: validateWordMatchMode,
		apply: func(existing *models.WordReplacement, repl, matchMode string) {
			existing.Replacement = repl
			if matchMode != "" {
				existing.MatchMode = matchMode
			}
		},
	}, invalidate)
}

func deleteWordReplacement(deps GenreDeps, invalidate invalidateCaches) gin.HandlerFunc {
	return deleteReplacementByIDOrOriginal(replacementDeleteOps{
		label: "word replacement",
		findByID: func(ctx context.Context, id uint) (string, error) {
			r, err := deps.WordReplacementRepo.FindByID(ctx, id)
			if err != nil {
				return "", err
			}
			return r.Original, nil
		},
		deleteByID: func(ctx context.Context, id uint) error {
			return deps.WordReplacementRepo.DeleteByID(ctx, id)
		},
		findByOriginal: func(ctx context.Context, orig string) (string, error) {
			r, err := deps.WordReplacementRepo.FindByOriginal(ctx, orig)
			if err != nil {
				return "", err
			}
			return r.Original, nil
		},
		deleteByOriginal: func(ctx context.Context, orig string) error {
			return deps.WordReplacementRepo.Delete(ctx, orig)
		},
	}, invalidate)
}

type wordReplacementImportRequest struct {
	Replacements    []wordReplacementCreateRequest `json:"replacements"`
	IncludeDefaults bool                           `json:"includeDefaults"`
}

func exportWordReplacements(deps GenreDeps) gin.HandlerFunc {
	return exportReplacements(func(ctx context.Context) ([]models.WordReplacement, error) {
		return deps.WordReplacementRepo.List(ctx)
	})
}

func importWordReplacements(deps GenreDeps, invalidate invalidateCaches) gin.HandlerFunc {
	return importReplacementsHandler(replacementImportSpec[models.WordReplacement]{
		findByOriginal: func(ctx context.Context, orig string) (*models.WordReplacement, error) {
			return deps.WordReplacementRepo.FindByOriginal(ctx, orig)
		},
		create: func(ctx context.Context, r *models.WordReplacement) error {
			return deps.WordReplacementRepo.Create(ctx, r)
		},
		upsert: func(ctx context.Context, r *models.WordReplacement) error {
			return deps.WordReplacementRepo.Upsert(ctx, r)
		},
		normalizeMode: func(mode string) (string, bool) {
			if !validateMatchModeParam(mode) {
				return "", false
			}
			if mode == "" {
				return models.MatchModeLiteral, true
			}
			return mode, true
		},
		shouldSkip: func(includeDefaults bool, orig string) bool {
			return !includeDefaults && database.IsDefaultWordReplacement(orig)
		},
		build: func(orig, repl, mode string) *models.WordReplacement {
			return &models.WordReplacement{Original: orig, Replacement: repl, MatchMode: mode}
		},
		applyIfChanged: func(existing *models.WordReplacement, repl, mode string) bool {
			if existing.Replacement == repl && existing.MatchMode == mode {
				return false
			}
			existing.Replacement = repl
			existing.MatchMode = mode
			return true
		},
	}, invalidate)
}
