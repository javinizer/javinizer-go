package genre

import (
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

type wordReplacementImportRequest struct {
	Replacements    []wordReplacementCreateRequest `json:"replacements"`
	IncludeDefaults bool                           `json:"includeDefaults"`
}

func validateMatchModeParam(mode string) bool {
	return mode == "" || models.IsValidMatchMode(mode)
}

func validateWordMatchMode(mode string) string {
	if !validateMatchModeParam(mode) {
		return "match_mode must be literal or wildcard"
	}
	return ""
}

func wordReplacementSpec(deps GenreDeps) replacementSpec[models.WordReplacement] {
	return replacementSpec[models.WordReplacement]{
		label:        "word replacement",
		repo:         deps.WordReplacementRepo,
		originalOf:   func(r *models.WordReplacement) string { return r.Original },
		validateMode: validateWordMatchMode,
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
		build: func(orig, repl, matchMode string) *models.WordReplacement {
			return &models.WordReplacement{Original: orig, Replacement: repl, MatchMode: matchMode}
		},
		apply: func(existing *models.WordReplacement, repl, matchMode string) {
			existing.Replacement = repl
			if matchMode != "" {
				existing.MatchMode = matchMode
			}
		},
		applyIfChanged: func(existing *models.WordReplacement, repl, mode string) bool {
			if existing.Replacement == repl && existing.MatchMode == mode {
				return false
			}
			existing.Replacement = repl
			existing.MatchMode = mode
			return true
		},
	}
}

func listWordReplacements(deps GenreDeps) gin.HandlerFunc {
	return listReplacements(200, 500, deps.WordReplacementRepo)
}

func createWordReplacement(deps GenreDeps, invalidate invalidateCaches) gin.HandlerFunc {
	return createReplacementHandler(wordReplacementSpec(deps), invalidate)
}

func updateWordReplacement(deps GenreDeps, invalidate invalidateCaches) gin.HandlerFunc {
	return updateReplacementHandler(wordReplacementSpec(deps), invalidate)
}

func deleteWordReplacement(deps GenreDeps, invalidate invalidateCaches) gin.HandlerFunc {
	return deleteReplacementHandler(wordReplacementSpec(deps), invalidate)
}

func exportWordReplacements(deps GenreDeps) gin.HandlerFunc {
	return exportReplacements(deps.WordReplacementRepo)
}

func importWordReplacements(deps GenreDeps, invalidate invalidateCaches) gin.HandlerFunc {
	return importReplacementsHandler(wordReplacementSpec(deps), invalidate)
}
