package database

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func createTestMovie(id string) *models.Movie {
	releaseDate := time.Date(2023, 5, 15, 0, 0, 0, 0, time.UTC)
	return &models.Movie{
		ContentID:     strings.ToLower(strings.ReplaceAll(id, "-", "")),
		ID:            id,
		DisplayTitle:  "Test Movie " + id,
		Title:         "Test Title " + id,
		OriginalTitle: "テストタイトル" + id,
		Description:   "Test description for movie " + id,
		ReleaseDate:   &releaseDate,
		ReleaseYear:   2023,
		Runtime:       120,
		Director:      "Test Director",
		Maker:         "Test Studio",
		Label:         "Test Label",
		Series:        "Test Series",
		RatingScore:   4.5,
		RatingVotes:   100,
		Poster:        models.PosterState{PosterURL: "http://example.com/poster.jpg", CoverURL: "http://example.com/cover.jpg"},
		TrailerURL:    "http://example.com/trailer.mp4",
		SourceName:    "test",
		SourceURL:     "http://example.com/movie/" + id,
	}
}

func TestMovieRepository_Update(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewMovieRepository(db)
	movie := createTestMovie("IPX-010")
	err := repo.Create(context.TODO(), movie)
	require.NoError(t, err)
	movie.Title = "Updated Title"
	movie.Runtime = 150
	err = repo.Update(context.TODO(), movie)
	require.NoError(t, err)
	found, err := repo.FindByID(context.TODO(), "IPX-010")
	require.NoError(t, err)
	assert.Equal(t, "Updated Title", found.Title)
	assert.Equal(t, 150, found.Runtime)
}

func TestMovieRepository_FindByContentID(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewMovieRepository(db)
	movie := createTestMovie("IPX-031")
	movie.ContentID = "credit-query-failure"
	require.NoError(t, repo.Create(context.TODO(), movie))
	dropTable(t, db, "movie_credits")
	found, err := repo.FindByContentID(context.TODO(), movie.ContentID)
	require.ErrorContains(t, err, "list credits for movie credit-query-failure")
	require.Nil(t, found)
}

func TestMovieRepository_Delete(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewMovieRepository(db)
	err := repo.Delete(context.TODO(), "NONEXISTENT-999")
	assert.NoError(t, err, "Deleting non-existent movie should not error")
}

func TestMovieRepository_List(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewMovieRepository(db)
	movies, err := repo.List(context.TODO(), 10, 0)
	require.NoError(t, err)
	assert.Len(t, movies, 0)
}

func TestMovieRepository_EnsureActressesExist(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewMovieRepository(db)
	t.Run("Actresses are reused by JapaneseName", func(t *testing.T) {
		movie1 := createTestMovie("IPX-082")
		movie1.Actresses = []models.Actress{
			{JapaneseName: "山田太郎", FirstName: "Taro", LastName: "Yamada"},
		}
		_, err := repo.Upsert(context.TODO(), movie1)
		require.NoError(t, err)
		movie2 := createTestMovie("IPX-083")
		movie2.Actresses = []models.Actress{
			{JapaneseName: "山田太郎", FirstName: "Different", LastName: "Name"},
		}
		_, err = repo.Upsert(context.TODO(), movie2)
		require.NoError(t, err)
		actressRepo := NewActressRepository(db)
		actress, err := actressRepo.FindByJapaneseName(context.TODO(), "山田太郎")
		require.NoError(t, err)
		assert.Equal(t, "山田太郎", actress.JapaneseName)
		found1, err := repo.FindByID(context.TODO(), "IPX-082")
		require.NoError(t, err)
		found2, err := repo.FindByID(context.TODO(), "IPX-083")
		require.NoError(t, err)
		if len(found1.Actresses) > 0 && len(found2.Actresses) > 0 {
			assert.Equal(t, found1.Actresses[0].ID, found2.Actresses[0].ID)
		}
	})
	t.Run("Actresses with no identifying info are skipped", func(t *testing.T) {
		movie := createTestMovie("IPX-084")
		movie.Actresses = []models.Actress{
			{},
		}
		_, err := repo.Upsert(context.TODO(), movie)
		require.NoError(t, err)
		found, err := repo.FindByID(context.TODO(), "IPX-084")
		require.NoError(t, err)
		assert.Len(t, found.Actresses, 0)
	})
}

func TestMovieTagRepository_AddTag(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewMovieTagRepository(db)
	err := repo.AddTag(context.TODO(), "IPX-535", "Favorite")
	assert.NoError(t, err)
	err = repo.AddTag(context.TODO(), "IPX-535", "Favorite")
	assert.Error(t, err, "Adding duplicate tag should fail")
	err = repo.AddTag(context.TODO(), "IPX-535", "Watched")
	assert.NoError(t, err)
	err = repo.AddTag(context.TODO(), "ABC-123", "Favorite")
	assert.NoError(t, err)
}

func TestMovieTranslationRepository(t *testing.T) {
	db := openTestDB(t)
	require.NoError(t, NewMovieRepository(db).Create(context.TODO(), createTestMovie("IPX-TRANS-001")))
	assert.NoError(t, newMovieTranslationRepository(db).Delete(context.TODO(), "NONEXISTENT", "xx"))
}
