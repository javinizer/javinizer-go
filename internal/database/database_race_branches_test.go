package database

import (
	"context"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestMovieTranslationRepositoryUpsertTx_DuplicateCreateRace(t *testing.T) {
	db := newDatabaseTestDB(t)
	movieRepo := NewMovieRepository(db)
	translationRepo := newMovieTranslationRepository(db)
	movie := createTestMovie("IPX-RACE-TX-001")
	require.NoError(t, movieRepo.Create(context.TODO(), movie))
	cbName := "test:inject_translation_duplicate"
	inserted := false
	require.NoError(t, db.DB.Callback().Create().Before("gorm:create").Register(cbName, func(tx *gorm.DB) {
		if inserted || tx.Statement == nil || tx.Statement.Schema == nil || tx.Statement.Schema.Table != "movie_translations" {
			return
		}
		dest, ok := tx.Statement.Dest.(*models.MovieTranslation)
		if !ok {
			return
		}
		inserted = true
		if err := db.DB.Exec(
			"INSERT INTO movie_translations (movie_id, language, title, created_at, updated_at) VALUES (?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)",
			dest.MovieID,
			dest.Language,
			"seeded",
		).Error; err != nil {
			_ = tx.AddError(err)
			return
		}
		_ = tx.AddError(gorm.ErrDuplicatedKey)
	}))
	defer func() { _ = db.DB.Callback().Create().Remove(cbName) }()
	translation := &models.MovieTranslation{
		MovieID:     movie.ContentID,
		Language:    "en",
		Title:       "Updated Title",
		Description: "Updated Description",
	}
	require.NoError(t, translationRepo.UpsertTx(db.DB, translation))
	stored, err := translationRepo.base.findByOwnerAndLanguage(context.TODO(), movie.ContentID, "en")
	require.NoError(t, err)
	assert.Equal(t, "Updated Title", stored.Title)
	assert.Equal(t, "Updated Description", stored.Description)
}

func TestMovieRepositoryUpsert_MissingIdentifiers(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewMovieRepository(db)
	_, err := repo.Upsert(context.TODO(), &models.Movie{Title: "No IDs"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "content_id is required")
}

func TestMovieRepositoryEnsureActressesExistTx_DuplicateCreateRetries(t *testing.T) {
	t.Run("retry by first and last name", func(t *testing.T) {
		db := newDatabaseTestDB(t)
		repo := NewMovieRepository(db)
		cbName := "test:inject_actress_duplicate_name_pair"
		inserted := false
		require.NoError(t, db.DB.Callback().Create().Before("gorm:create").Register(cbName, func(tx *gorm.DB) {
			if inserted || tx.Statement == nil || tx.Statement.Schema == nil || tx.Statement.Schema.Table != "actresses" {
				return
			}
			dest, ok := tx.Statement.Dest.(*models.Actress)
			if !ok {
				return
			}
			inserted = true
			if err := db.DB.Exec(
				"INSERT INTO actresses (dmm_id, japanese_name, first_name, last_name, thumb_url, created_at, updated_at) VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)",
				0,
				"",
				dest.FirstName,
				dest.LastName,
				"",
			).Error; err != nil {
				_ = tx.AddError(err)
				return
			}
			_ = tx.AddError(gorm.ErrDuplicatedKey)
		}))
		defer func() { _ = db.DB.Callback().Create().Remove(cbName) }()
		actresses := []models.Actress{{FirstName: "Retry", LastName: "Pair", ThumbURL: "https://example.com/pair.jpg"}}
		err := repo.upserter.ensureActressesExistTx(db.DB, actresses)
		require.NoError(t, err)
		assert.NotZero(t, actresses[0].ID)
		var stored models.Actress
		require.NoError(t, db.DB.First(&stored, actresses[0].ID).Error)
		assert.Equal(t, "https://example.com/pair.jpg", stored.ThumbURL)
	})
}
