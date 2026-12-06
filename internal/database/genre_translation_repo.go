package database

import (
	"context"
	"fmt"

	"github.com/javinizer/javinizer-go/internal/models"
	"gorm.io/gorm"
)

// GenreTranslationRepository persists and queries genre translation records.
type GenreTranslationRepository struct {
	base translationRepo[models.GenreTranslation, uint]
}

func newGenreTranslationRepository(db *DB) *GenreTranslationRepository {
	return &GenreTranslationRepository{
		base: newTranslationRepo(db, translationRepoSpec[models.GenreTranslation, uint]{
			ownerColumn:  "genre_id",
			entityPrefix: "genre translation",
			batchLabel:   "genre translations batch",
			pluralForOwner: func(genreID uint) string {
				return fmt.Sprintf("genre translations for genre %d", genreID)
			},
			ownerIDOf:  func(t *models.GenreTranslation) uint { return t.GenreID },
			languageOf: func(t *models.GenreTranslation) string { return t.Language },
			copyIdentity: func(dst, src *models.GenreTranslation) {
				dst.ID = src.ID
				dst.CreatedAt = src.CreatedAt
			},
		}),
	}
}

// Upsert inserts or updates the given genre translation using the repository's default context.
func (r *GenreTranslationRepository) Upsert(ctx context.Context, translation *models.GenreTranslation) error {
	return r.base.upsert(ctx, translation)
}

// UpsertTx inserts or updates the given genre translation within the provided transaction, tolerating duplicate-key races.
func (r *GenreTranslationRepository) UpsertTx(tx *gorm.DB, translation *models.GenreTranslation) error {
	return r.base.upsertTx(tx, translation)
}

// FindByGenreAndLanguage returns the translation for the given genre and language.
func (r *GenreTranslationRepository) FindByGenreAndLanguage(ctx context.Context, genreID uint, language string) (*models.GenreTranslation, error) {
	return r.base.findByOwnerAndLanguage(ctx, genreID, language)
}

// FindAllByGenre returns all translations stored for the given genre.
func (r *GenreTranslationRepository) FindAllByGenre(ctx context.Context, genreID uint) ([]models.GenreTranslation, error) {
	return r.base.findAllByOwner(ctx, genreID)
}

// FindByGenreIDsAndLanguage returns translations for the given genre IDs in the specified language, grouped by genre ID.
func (r *GenreTranslationRepository) FindByGenreIDsAndLanguage(ctx context.Context, genreIDs []uint, language string) (map[uint][]models.GenreTranslation, error) {
	return r.base.findByOwnerIDsAndLanguage(ctx, genreIDs, language)
}

// Delete removes the translation for the given genre and language.
func (r *GenreTranslationRepository) Delete(ctx context.Context, genreID uint, language string) error {
	return r.base.deleteByOwnerAndLanguage(ctx, genreID, language)
}
