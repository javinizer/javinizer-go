package genre

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
)

// --- exportGenreReplacements: repo.List error branch ---

func TestExportGenreReplacements_RepoError(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)
	mockRepo.EXPECT().List(context.Background()).Return(nil, errors.New("db down"))

	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodGet, "/export", exportGenreReplacements(deps))

	w := performRequest(router, "GET", "/export", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "internal server error")
}

// --- updateWordReplacement: FindByOriginal non-NotFound error ---

func TestUpdateWordReplacement_FindByOriginalError(t *testing.T) {
	mockRepo := mocks.NewMockWordReplacementRepositoryInterface(t)
	mockRepo.EXPECT().FindByOriginal(context.Background(), "test").Return(nil, errors.New("conn refused"))

	deps := NewGenreDeps(database.ReplacementRepos{WordReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodPut, "/update", updateWordReplacement(deps, func() {}))

	w := performJSONRequest(router, "PUT", "/update", strings.NewReader(`{"original":"test","replacement":"new"}`))

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "internal server error")
}

// --- updateWordReplacement: Upsert error ---

func TestUpdateWordReplacement_UpsertError(t *testing.T) {
	mockRepo := mocks.NewMockWordReplacementRepositoryInterface(t)
	mockRepo.EXPECT().FindByOriginal(context.Background(), "word").Return(
		&models.WordReplacement{Original: "word", Replacement: "old"}, nil)
	mockRepo.EXPECT().Upsert(context.Background(), &models.WordReplacement{Original: "word", Replacement: "new"}).Return(errors.New("write fail"))

	deps := NewGenreDeps(database.ReplacementRepos{WordReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodPut, "/update", updateWordReplacement(deps, func() {}))

	w := performJSONRequest(router, "PUT", "/update", strings.NewReader(`{"original":"word","replacement":"new"}`))

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "internal server error")
}

// --- exportWordReplacements: repo.List error branch ---

func TestExportWordReplacements_RepoError(t *testing.T) {
	mockRepo := mocks.NewMockWordReplacementRepositoryInterface(t)
	mockRepo.EXPECT().List(context.Background()).Return(nil, errors.New("db error"))

	deps := NewGenreDeps(database.ReplacementRepos{WordReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodGet, "/export", exportWordReplacements(deps))

	w := performRequest(router, "GET", "/export", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "internal server error")
}
