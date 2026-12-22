package actress

import (
	"context"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
)

// ActressDeps holds the repositories that actress handlers need.
type ActressDeps struct {
	database.ContentRepos
	database.TranslationRepos
}

// NewActressDeps creates an ActressDeps from domain-oriented sub-structs.
func NewActressDeps(content database.ContentRepos, translation database.TranslationRepos) ActressDeps {
	return ActressDeps{
		ContentRepos:     content,
		TranslationRepos: translation,
	}
}

func (d ActressDeps) safeFindTranslationsByIDs(ctx context.Context, actressIDs []uint, lang string) (map[uint][]models.ActressTranslation, error) {
	if d.ActressTranslationRepo == nil {
		return nil, nil
	}
	return d.ActressTranslationRepo.FindByActressIDsAndLanguage(ctx, actressIDs, lang)
}

func (d ActressDeps) safeFindTranslationByActress(ctx context.Context, actressID uint, lang string) (*models.ActressTranslation, error) {
	if d.ActressTranslationRepo == nil {
		return nil, nil
	}
	return d.ActressTranslationRepo.FindByActressAndLanguage(ctx, actressID, lang)
}
