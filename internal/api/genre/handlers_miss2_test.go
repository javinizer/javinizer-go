package genre

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- listGenres: repo.List error ---

func TestListGenres_Miss2_RepoListError(t *testing.T) {
	mockRepo := mocks.NewMockGenreRepositoryInterface(t)
	mockRepo.EXPECT().List(context.Background()).Return(nil, errors.New("db offline"))

	mockGenreReplRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)

	deps := NewGenreDeps(
		database.ReplacementRepos{GenreRepo: mockRepo, GenreReplacementRepo: mockGenreReplRepo},
		database.TranslationRepos{},
	)
	router := newTestRouter(http.MethodGet, "/genres", listGenres(deps))

	w := performRequest(router, "GET", "/genres", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "internal server error")
}

// --- listGenres: with translations ---

func TestListGenres_Miss2_WithTranslations(t *testing.T) {
	mockRepo := mocks.NewMockGenreRepositoryInterface(t)
	mockRepo.EXPECT().List(context.Background()).Return([]models.Genre{
		{ID: 1, Name: "HD"},
		{ID: 2, Name: "4K"},
	}, nil)

	mockTransRepo := mocks.NewMockGenreTranslationRepositoryInterface(t)
	mockTransRepo.EXPECT().FindByGenreIDsAndLanguage(context.Background(), []uint{1, 2}, "en").Return(
		map[uint][]models.GenreTranslation{
			1: {{GenreID: 1, Language: "en", Name: "High Definition"}},
		}, nil)

	mockGenreReplRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)

	deps := NewGenreDeps(
		database.ReplacementRepos{GenreRepo: mockRepo, GenreReplacementRepo: mockGenreReplRepo},
		database.TranslationRepos{GenreTranslationRepo: mockTransRepo},
	)
	router := newTestRouter(http.MethodGet, "/genres", listGenres(deps))

	w := performRequest(router, "GET", "/genres?include_translations=en", nil)

	assert.Equal(t, http.StatusOK, w.Code)
}

// --- listGenres: translation repo nil (best-effort skip) ---

func TestListGenres_Miss2_TranslationNilSkipped(t *testing.T) {
	mockRepo := mocks.NewMockGenreRepositoryInterface(t)
	mockRepo.EXPECT().List(context.Background()).Return([]models.Genre{
		{ID: 1, Name: "HD"},
	}, nil)

	mockGenreReplRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)

	deps := NewGenreDeps(
		database.ReplacementRepos{GenreRepo: mockRepo, GenreReplacementRepo: mockGenreReplRepo},
		database.TranslationRepos{}, // nil GenreTranslationRepo
	)
	router := newTestRouter(http.MethodGet, "/genres", listGenres(deps))

	w := performRequest(router, "GET", "/genres?include_translations=en", nil)

	assert.Equal(t, http.StatusOK, w.Code)
}

// --- updateGenreReplacement: not found returns 404 ---

func TestUpdateGenreReplacement_Miss2_NotFound(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)
	mockRepo.EXPECT().FindByOriginal(context.Background(), "HD").Return(nil, database.ErrNotFound)

	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodPut, "/replacements", updateGenreReplacement(deps, func() {}))

	body := `{"original":"HD","replacement":"HD Video"}`
	w := performJSONRequest(router, "PUT", "/replacements", strings.NewReader(body))

	assert.Equal(t, http.StatusNotFound, w.Code)
}

// --- updateGenreReplacement: empty original returns 400 ---

func TestUpdateGenreReplacement_Miss2_EmptyOriginal(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)

	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodPut, "/replacements", updateGenreReplacement(deps, func() {}))

	body := `{"original":"","replacement":"Value"}`
	w := performJSONRequest(router, "PUT", "/replacements", strings.NewReader(body))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "original is required")
}

// --- deleteGenreReplacement: no id or original returns 400 ---

func TestDeleteGenreReplacement_Miss2_NoParams(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)

	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodDelete, "/replacements", deleteGenreReplacement(deps, func() {}))

	w := performRequest(router, "DELETE", "/replacements", nil)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "id or original")
}

// --- deleteGenreReplacement: by ID, not found ---

func TestDeleteGenreReplacement_Miss2_NotFoundByID(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)
	mockRepo.EXPECT().FindByID(context.Background(), uint(999)).Return(nil, database.ErrNotFound)

	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodDelete, "/replacements", deleteGenreReplacement(deps, func() {}))

	w := performRequest(router, "DELETE", "/replacements?id=999", nil)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

// --- deleteGenreReplacement: by original, not found ---

func TestDeleteGenreReplacement_Miss2_NotFoundByOriginal(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)
	mockRepo.EXPECT().FindByOriginal(context.Background(), "NONEXISTENT").Return(nil, database.ErrNotFound)

	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodDelete, "/replacements", deleteGenreReplacement(deps, func() {}))

	w := performRequest(router, "DELETE", "/replacements?original=NONEXISTENT", nil)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

// --- createGenreReplacement: already exists returns 200 ---

func TestCreateGenreReplacement_Miss2_AlreadyExists(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)
	mockRepo.EXPECT().FindByOriginal(context.Background(), "HD").Return(
		&models.GenreReplacement{Original: "HD", Replacement: "High Definition"}, nil)

	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodPost, "/replacements", createGenreReplacement(deps, func() {}))

	body := `{"original":"HD","replacement":"HD Video"}`
	w := performJSONRequest(router, "POST", "/replacements", strings.NewReader(body))

	assert.Equal(t, http.StatusOK, w.Code)
}

// --- exportGenreReplacements: repo error ---

func TestExportGenreReplacements_Miss2_RepoError(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)
	mockRepo.EXPECT().List(context.Background()).Return(nil, errors.New("db offline"))

	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodGet, "/export", exportGenreReplacements(deps))

	w := performRequest(router, "GET", "/export", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

// --- importGenreReplacements: skipped (existing same replacement) ---

func TestImportGenreReplacements_Miss2_SkippedExisting(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)
	mockRepo.EXPECT().FindByOriginal(context.Background(), "HD").Return(
		&models.GenreReplacement{Original: "HD", Replacement: "High Definition"}, nil)

	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodPost, "/import", importGenreReplacements(deps, func() {}))

	importPayload := map[string]interface{}{
		"replacements": []map[string]string{
			{"original": "HD", "replacement": "High Definition"},
		},
	}
	body, _ := json.Marshal(importPayload)
	w := performJSONRequest(router, "POST", "/import", bytes.NewReader(body))

	assert.Equal(t, http.StatusOK, w.Code)

	var summary importSummaryResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &summary))
	assert.Equal(t, 1, summary.Skipped)
	assert.Equal(t, 0, summary.Imported)
}
