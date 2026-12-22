package database

import (
	"context"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGenreReplacementRepository(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewGenreReplacementRepository(db)
	t.Run("List all replacements", func(t *testing.T) {
		replacements := []*models.GenreReplacement{
			{Original: "Test1", Replacement: "Replaced1"},
			{Original: "Test2", Replacement: "Replaced2"},
			{Original: "Test3", Replacement: "Replaced3"},
		}
		for _, r := range replacements {
			err := repo.Create(context.TODO(), r)
			require.NoError(t, err)
		}
		list, err := repo.List(context.TODO())
		require.NoError(t, err)
		assert.GreaterOrEqual(t, len(list), 3)
	})
	t.Run("GetReplacementMap", func(t *testing.T) {
		replacements := []*models.GenreReplacement{
			{Original: "Map1", Replacement: "MapValue1"},
			{Original: "Map2", Replacement: "MapValue2"},
			{Original: "Map3", Replacement: "MapValue3"},
		}
		for _, r := range replacements {
			err := repo.Upsert(context.TODO(), r)
			require.NoError(t, err)
		}
		replMap, err := repo.GetReplacementMap(context.TODO())
		require.NoError(t, err)
		assert.Equal(t, "MapValue1", replMap["Map1"])
		assert.Equal(t, "MapValue2", replMap["Map2"])
		assert.Equal(t, "MapValue3", replMap["Map3"])
	})
}

func TestGenreTranslationRepository(t *testing.T) {
	db := newDatabaseTestDB(t)
	genreRepo := newGenreRepository(db)
	genre, err := genreRepo.FindOrCreate(context.TODO(), "Action")
	require.NoError(t, err)
	repo := newGenreTranslationRepository(db)
	t.Run("FindByGenreAndLanguage not found", func(t *testing.T) {
		_, err := repo.FindByGenreAndLanguage(context.TODO(), genre.ID, "fr")
		assert.Error(t, err)
	})
	t.Run("Delete non-existent translation", func(t *testing.T) {
		err := repo.Delete(context.TODO(), 9999, "xx")
		assert.NoError(t, err, "Deleting non-existent translation should not error")
	})
}
