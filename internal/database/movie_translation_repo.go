package database

import (
	"context"
	"fmt"

	"github.com/javinizer/javinizer-go/internal/models"
	"gorm.io/gorm"
)

type movieTranslationRepository struct {
	base translationRepo[models.MovieTranslation, string]
}

func newMovieTranslationRepository(db *DB) *movieTranslationRepository {
	return &movieTranslationRepository{
		base: newTranslationRepo(db, translationRepoSpec[models.MovieTranslation, string]{
			ownerColumn:  "movie_id",
			entityPrefix: "translation",
			pluralForOwner: func(movieID string) string {
				return fmt.Sprintf("translations for movie %s", movieID)
			},
			ownerIDOf:  func(t *models.MovieTranslation) string { return t.MovieID },
			languageOf: func(t *models.MovieTranslation) string { return t.Language },
			copyIdentity: func(dst, src *models.MovieTranslation) {
				dst.ID = src.ID
				dst.CreatedAt = src.CreatedAt
			},
		}),
	}
}

func (r *movieTranslationRepository) Upsert(ctx context.Context, translation *models.MovieTranslation) error {
	return r.base.upsert(ctx, translation)
}

func (r *movieTranslationRepository) UpsertTx(tx *gorm.DB, translation *models.MovieTranslation) error {
	return r.base.upsertTx(tx, translation)
}

func (r *movieTranslationRepository) FindByMovieAndLanguage(ctx context.Context, movieID, language string) (*models.MovieTranslation, error) {
	return r.base.findByOwnerAndLanguage(ctx, movieID, language)
}

func (r *movieTranslationRepository) FindAllByMovie(ctx context.Context, movieID string) ([]models.MovieTranslation, error) {
	return r.base.findAllByOwner(ctx, movieID)
}

func (r *movieTranslationRepository) Delete(ctx context.Context, movieID, language string) error {
	return r.base.deleteByOwnerAndLanguage(ctx, movieID, language)
}
