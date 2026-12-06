package genre

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type racingGenreReplacementRepo struct {
	database.GenreReplacementRepositoryInterface
	findCalls int
	existing  *models.GenreReplacement
}

func (r *racingGenreReplacementRepo) FindByOriginal(_ context.Context, _ string) (*models.GenreReplacement, error) {
	r.findCalls++
	if r.findCalls == 1 {
		return nil, gorm.ErrRecordNotFound
	}
	return r.existing, nil
}

func (r *racingGenreReplacementRepo) Create(_ context.Context, _ *models.GenreReplacement) error {
	return gorm.ErrDuplicatedKey
}

type racingWordReplacementRepo struct {
	database.WordReplacementRepositoryInterface
	findCalls int
	existing  *models.WordReplacement
}

func (r *racingWordReplacementRepo) FindByOriginal(_ context.Context, _ string) (*models.WordReplacement, error) {
	r.findCalls++
	if r.findCalls == 1 {
		return nil, gorm.ErrRecordNotFound
	}
	return r.existing, nil
}

func (r *racingWordReplacementRepo) Create(_ context.Context, _ *models.WordReplacement) error {
	return gorm.ErrDuplicatedKey
}

func TestCreateGenreReplacement_ConcurrentDuplicateKeyReturns200(t *testing.T) {
	gin.SetMode(gin.TestMode)

	existing := &models.GenreReplacement{ID: 42, Original: "Drama", Replacement: "Existing"}
	repo := &racingGenreReplacementRepo{existing: existing}
	deps := GenreDeps{ReplacementRepos: database.ReplacementRepos{GenreReplacementRepo: repo}}

	router := gin.New()
	router.POST("/genres/replacements", createGenreReplacement(deps, func() {}))

	req := httptest.NewRequest(http.MethodPost, "/genres/replacements", strings.NewReader(`{"original":"Drama","replacement":"NewValue"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var got models.GenreReplacement
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	assert.Equal(t, "Existing", got.Replacement)
}

func TestCreateWordReplacement_ConcurrentDuplicateKeyReturns200(t *testing.T) {
	gin.SetMode(gin.TestMode)

	existing := &models.WordReplacement{ID: 7, Original: "foo", Replacement: "bar", MatchMode: models.MatchModeLiteral}
	repo := &racingWordReplacementRepo{existing: existing}
	deps := GenreDeps{ReplacementRepos: database.ReplacementRepos{WordReplacementRepo: repo}}

	router := gin.New()
	router.POST("/words/replacements", createWordReplacement(deps, func() {}))

	req := httptest.NewRequest(http.MethodPost, "/words/replacements", strings.NewReader(`{"original":"foo","replacement":"baz"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var got models.WordReplacement
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	assert.Equal(t, "bar", got.Replacement)
}
