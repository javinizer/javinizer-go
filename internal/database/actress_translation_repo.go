package database

import (
	"context"
	"fmt"

	"github.com/javinizer/javinizer-go/internal/models"
	"gorm.io/gorm"
)

// ActressTranslationRepository persists localized name translations for actresses.
type ActressTranslationRepository struct {
	base translationRepo[models.ActressTranslation, uint]
}

func newActressTranslationRepository(db *DB) *ActressTranslationRepository {
	return &ActressTranslationRepository{
		base: newTranslationRepo(db, translationRepoSpec[models.ActressTranslation, uint]{
			ownerColumn:       "actress_id",
			entityPrefix:      "actress translation",
			batchLabel:        "actress translations batch",
			normalizeLanguage: true,
			pluralForOwner: func(actressID uint) string {
				return fmt.Sprintf("actress translations for actress %d", actressID)
			},
			ownerIDOf:   func(t *models.ActressTranslation) uint { return t.ActressID },
			languageOf:  func(t *models.ActressTranslation) string { return t.Language },
			setLanguage: func(t *models.ActressTranslation, lang string) { t.Language = lang },
			copyIdentity: func(dst, src *models.ActressTranslation) {
				dst.ID = src.ID
				dst.CreatedAt = src.CreatedAt
			},
		}),
	}
}

// Upsert inserts the actress translation or updates the existing record matched by actress and language.
func (r *ActressTranslationRepository) Upsert(ctx context.Context, translation *models.ActressTranslation) error {
	return r.base.upsert(ctx, translation)
}

// UpsertTx inserts or updates the actress translation within the provided transaction.
func (r *ActressTranslationRepository) UpsertTx(tx *gorm.DB, translation *models.ActressTranslation) error {
	return r.base.upsertTx(tx, translation)
}

// FindByActressAndLanguage returns the translation for the given actress in the given language.
func (r *ActressTranslationRepository) FindByActressAndLanguage(ctx context.Context, actressID uint, language string) (*models.ActressTranslation, error) {
	return r.base.findByOwnerAndLanguage(ctx, actressID, language)
}

// FindAllByActress returns every translation stored for the given actress.
func (r *ActressTranslationRepository) FindAllByActress(ctx context.Context, actressID uint) ([]models.ActressTranslation, error) {
	return r.base.findAllByOwner(ctx, actressID)
}

// FindByActressIDsAndLanguage returns translations grouped by actress ID for the given actress IDs and language.
func (r *ActressTranslationRepository) FindByActressIDsAndLanguage(ctx context.Context, actressIDs []uint, language string) (map[uint][]models.ActressTranslation, error) {
	return r.base.findByOwnerIDsAndLanguage(ctx, actressIDs, language)
}

// Delete removes the translation for the given actress in the given language.
func (r *ActressTranslationRepository) Delete(ctx context.Context, actressID uint, language string) error {
	return r.base.deleteByOwnerAndLanguage(ctx, actressID, language)
}
