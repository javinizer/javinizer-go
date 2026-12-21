package database

import (
	"context"

	"github.com/javinizer/javinizer-go/internal/models"
)

// GenreReplacementRepository persists genre replacement mappings in the database.
type GenreReplacementRepository struct {
	replacementRepoBase[models.GenreReplacement]
}

// NewGenreReplacementRepository returns a GenreReplacementRepository backed by db.
func NewGenreReplacementRepository(db *DB) *GenreReplacementRepository {
	return &GenreReplacementRepository{
		replacementRepoBase: newReplacementRepoBase(db, replacementRepoSpec[models.GenreReplacement]{
			entityName: "genre replacement",
			updateCols: []string{"replacement", colUpdatedAt},
			newEntity:  func() models.GenreReplacement { return models.GenreReplacement{} },
			originalOf: func(g *models.GenreReplacement) string { return g.Original },
			replOf:     func(g *models.GenreReplacement) string { return g.Replacement },
			setUpdated: func(g *models.GenreReplacement, db *DB) { g.UpdatedAt = db.NowFunc() },
		}),
	}
}

// Create inserts a new genre replacement, returning a duplicate-key error on conflict.
func (r *GenreReplacementRepository) Create(ctx context.Context, replacement *models.GenreReplacement) error {
	return r.create(ctx, replacement)
}

// Upsert inserts replacement or updates the existing entry matched by its original genre.
func (r *GenreReplacementRepository) Upsert(ctx context.Context, replacement *models.GenreReplacement) error {
	return r.upsert(ctx, replacement)
}

// FindByOriginal returns the genre replacement matching the given original genre string.
func (r *GenreReplacementRepository) FindByOriginal(ctx context.Context, original string) (*models.GenreReplacement, error) {
	return r.findByOriginal(ctx, original)
}

// List returns all stored genre replacements.
func (r *GenreReplacementRepository) List(ctx context.Context) ([]models.GenreReplacement, error) {
	return r.ListAll(ctx)
}

// FindByID returns the genre replacement with the given primary key.
func (r *GenreReplacementRepository) FindByID(ctx context.Context, id uint) (*models.GenreReplacement, error) {
	return r.BaseRepository.FindByID(ctx, id)
}

// DeleteByID removes the genre replacement with the given primary key.
func (r *GenreReplacementRepository) DeleteByID(ctx context.Context, id uint) error {
	return r.BaseRepository.Delete(ctx, id)
}

// Delete removes the genre replacement matching the given original genre string.
func (r *GenreReplacementRepository) Delete(ctx context.Context, original string) error {
	return r.deleteByOriginal(ctx, original)
}

// GetReplacementMap returns a map from original genre to its replacement for all stored entries.
func (r *GenreReplacementRepository) GetReplacementMap(ctx context.Context) (map[string]string, error) {
	return r.getReplacementMap(ctx)
}
