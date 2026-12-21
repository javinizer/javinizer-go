package genre

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newFullGenreDeps(t *testing.T) (GenreDeps, *database.DB) {
	t.Helper()
	db := newGenreTestDB(t)
	repos := db.Repositories()
	deps := NewGenreDeps(repos.ReplacementRepos, repos.TranslationRepos)
	return deps, db
}

func TestListGenres_Uncovered(t *testing.T) {
	deps, _ := newFullGenreDeps(t)

	// Seed genre via repo
	_, err := deps.GenreRepo.FindOrCreate(context.Background(), "Action")
	require.NoError(t, err)
	_, err = deps.GenreRepo.FindOrCreate(context.Background(), "Drama")
	require.NoError(t, err)

	router := gin.New()
	v1 := router.Group("/api/v1")
	v1.GET("/genres", listGenres(deps))

	w := performRequest(router, "GET", "/api/v1/genres", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp genreListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, 2, resp.Count)
	assert.Len(t, resp.Genres, 2)
}

func TestListGenres_WithTranslations_Uncovered(t *testing.T) {
	deps, _ := newFullGenreDeps(t)

	_, err := deps.GenreRepo.FindOrCreate(context.Background(), "Action")
	require.NoError(t, err)

	router := gin.New()
	v1 := router.Group("/api/v1")
	v1.GET("/genres", listGenres(deps))

	w := performRequest(router, "GET", "/api/v1/genres?include_translations=en", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp genreListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, 1, resp.Count)
}

func TestListGenres_RepoError_Uncovered(t *testing.T) {
	deps := NewGenreDeps(
		database.ReplacementRepos{GenreRepo: &errorGenreRepo{}},
		database.TranslationRepos{},
	)

	router := gin.New()
	v1 := router.Group("/api/v1")
	v1.GET("/genres", listGenres(deps))

	w := performRequest(router, "GET", "/api/v1/genres", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestSafeFindTranslationsByIDsAndLanguage_NilRepo(t *testing.T) {
	deps := GenreDeps{} // No translation repo
	result, err := deps.safeFindTranslationsByIDsAndLanguage(context.Background(), []uint{1, 2}, "en")
	assert.NoError(t, err)
	assert.Nil(t, result)
}

func TestNewGenreDeps_Uncovered(t *testing.T) {
	replacement := database.ReplacementRepos{}
	translation := database.TranslationRepos{}
	deps := NewGenreDeps(replacement, translation)
	assert.NotNil(t, deps)
}

// errorGenreRepo always returns an error
type errorGenreRepo struct{}

func (e *errorGenreRepo) FindOrCreate(ctx context.Context, name string) (*models.Genre, error) {
	return nil, assert.AnError
}
func (e *errorGenreRepo) List(ctx context.Context) ([]models.Genre, error) {
	return nil, assert.AnError
}

func TestListGenresStillReturnsGenresWhenTranslationTableUnavailable(t *testing.T) {
	deps, db := newFullGenreDeps(t)
	genre, err := deps.GenreRepo.FindOrCreate(t.Context(), "Action")
	require.NoError(t, err)
	require.NoError(t, db.Migrator().DropTable(&models.GenreTranslation{}))
	_, err = deps.GenreTranslationRepo.FindByGenreIDsAndLanguage(t.Context(), []uint{genre.ID}, "en")
	require.Error(t, err, "the real translation query must fail in this fixture")

	router := newTestRouter(http.MethodGet, "/genres", listGenres(deps))
	response := performRequest(router, http.MethodGet, "/genres?include_translations=en", nil)

	require.Equal(t, http.StatusOK, response.Code)
	var body genreListResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
	require.Equal(t, 1, body.Count)
	require.Len(t, body.Genres, 1)
	require.Equal(t, genre.ID, body.Genres[0].ID)
	require.Equal(t, "Action", body.Genres[0].Name)
	require.Empty(t, body.Genres[0].Translations)
}
