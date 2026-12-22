package genre

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
)

func newTestGenreRepo(t *testing.T) *database.GenreReplacementRepository {
	t.Helper()
	return database.NewGenreReplacementRepository(newGenreTestDB(t))
}

func newTestGenreDeps(t *testing.T) (GenreDeps, *database.GenreReplacementRepository) {
	t.Helper()
	repo := newTestGenreRepo(t)
	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: repo}, database.TranslationRepos{})
	return deps, repo
}

func setupGenreRouter(deps GenreDeps) *gin.Engine {
	router := gin.New()
	protected := router.Group("")
	RegisterRoutes(protected, deps, func() {})
	return router
}

func TestGenreReplacementList(t *testing.T) {
	deps, repo := newTestGenreDeps(t)

	require.NoError(t, repo.Create(context.Background(), &models.GenreReplacement{Original: "HD", Replacement: "High Definition"}))
	require.NoError(t, repo.Create(context.Background(), &models.GenreReplacement{Original: "VR", Replacement: "Virtual Reality"}))

	router := setupGenreRouter(deps)

	w := performRequest(router, "GET", "/genres/replacements", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp replacementListResponse[models.GenreReplacement]
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, int64(2), resp.Total)
	assert.Len(t, resp.Replacements, 2)
}

func TestGenreReplacementDeleteMissingOriginal(t *testing.T) {
	deps, _ := newTestGenreDeps(t)
	router := setupGenreRouter(deps)

	w := performRequest(router, "DELETE", "/genres/replacements", nil)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestGenreReplacementDeleteByOriginal(t *testing.T) {
	deps, repo := newTestGenreDeps(t)
	require.NoError(t, repo.Create(context.Background(), &models.GenreReplacement{Original: "HD", Replacement: "High Definition"}))

	router := setupGenreRouter(deps)

	w := performRequest(router, "DELETE", "/genres/replacements?original=HD", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "genre replacement deleted", resp["message"])
	assert.Equal(t, "HD", resp["original"])
}

func TestGenreReplacementDeleteByOriginalNotFound(t *testing.T) {
	deps, _ := newTestGenreDeps(t)
	router := setupGenreRouter(deps)

	w := performRequest(router, "DELETE", "/genres/replacements?original=nonexistent", nil)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestGenreReplacementCreateEmptyOriginal(t *testing.T) {
	deps, _ := newTestGenreDeps(t)
	router := setupGenreRouter(deps)

	payload := map[string]string{"original": "", "replacement": "High Definition"}
	body, err := json.Marshal(payload)
	require.NoError(t, err)

	w := performJSONRequest(router, "POST", "/genres/replacements", bytes.NewReader(body))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestGenreReplacementUpdate(t *testing.T) {
	deps, repo := newTestGenreDeps(t)
	require.NoError(t, repo.Create(context.Background(), &models.GenreReplacement{Original: "HD", Replacement: "High Definition"}))

	router := setupGenreRouter(deps)

	payload := map[string]string{"original": "HD", "replacement": "HD Video"}
	body, _ := json.Marshal(payload)

	w := performJSONRequest(router, "PUT", "/genres/replacements", bytes.NewReader(body))

	assert.Equal(t, http.StatusOK, w.Code)

	var updated models.GenreReplacement
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &updated))
	assert.Equal(t, "HD", updated.Original)
	assert.Equal(t, "HD Video", updated.Replacement)
}

func TestGenreReplacementUpdateNotFound(t *testing.T) {
	deps, _ := newTestGenreDeps(t)
	router := setupGenreRouter(deps)

	payload := map[string]string{"original": "nonexistent", "replacement": "test"}
	body, _ := json.Marshal(payload)

	w := performJSONRequest(router, "PUT", "/genres/replacements", bytes.NewReader(body))

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestGenreReplacementUpdateEmptyOriginal(t *testing.T) {
	deps, _ := newTestGenreDeps(t)
	router := setupGenreRouter(deps)

	payload := map[string]string{"original": "", "replacement": "test"}
	body, _ := json.Marshal(payload)

	w := performJSONRequest(router, "PUT", "/genres/replacements", bytes.NewReader(body))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestGenreReplacementImport_ExistingUnchanged(t *testing.T) {
	deps, repo := newTestGenreDeps(t)
	require.NoError(t, repo.Create(context.Background(), &models.GenreReplacement{Original: "HD", Replacement: "High Definition"}))

	router := setupGenreRouter(deps)

	importPayload := map[string]interface{}{
		"replacements": []map[string]string{
			{"original": "HD", "replacement": "High Definition"},
		},
	}
	body, _ := json.Marshal(importPayload)

	w := performJSONRequest(router, "POST", "/genres/replacements/import", bytes.NewReader(body))

	assert.Equal(t, http.StatusOK, w.Code)

	var summary importSummaryResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &summary))
	assert.Equal(t, 0, summary.Imported)
	assert.Equal(t, 1, summary.Skipped)
}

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
	existing := &models.GenreReplacement{ID: 42, Original: "Drama", Replacement: "Existing"}
	repo := &racingGenreReplacementRepo{existing: existing}
	deps := GenreDeps{ReplacementRepos: database.ReplacementRepos{GenreReplacementRepo: repo}}

	router := newTestRouter(http.MethodPost, "/genres/replacements", createGenreReplacement(deps, func() {}))

	w := performJSONRequest(router, http.MethodPost, "/genres/replacements", strings.NewReader(`{"original":"Drama","replacement":"NewValue"}`))

	require.Equal(t, http.StatusOK, w.Code)
	var got models.GenreReplacement
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	assert.Equal(t, "Existing", got.Replacement)
}

func TestCreateWordReplacement_ConcurrentDuplicateKeyReturns200(t *testing.T) {
	existing := &models.WordReplacement{ID: 7, Original: "foo", Replacement: "bar", MatchMode: models.MatchModeLiteral}
	repo := &racingWordReplacementRepo{existing: existing}
	deps := GenreDeps{ReplacementRepos: database.ReplacementRepos{WordReplacementRepo: repo}}

	router := newTestRouter(http.MethodPost, "/words/replacements", createWordReplacement(deps, func() {}))

	w := performJSONRequest(router, http.MethodPost, "/words/replacements", strings.NewReader(`{"original":"foo","replacement":"baz"}`))

	require.Equal(t, http.StatusOK, w.Code)
	var got models.WordReplacement
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	assert.Equal(t, "bar", got.Replacement)
}

func TestUpdateWordReplacement_FindByOriginalError(t *testing.T) {
	mockRepo := mocks.NewMockWordReplacementRepositoryInterface(t)
	mockRepo.EXPECT().FindByOriginal(context.Background(), "test").Return(nil, errors.New("conn refused"))

	deps := NewGenreDeps(database.ReplacementRepos{WordReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodPut, "/update", updateWordReplacement(deps, func() {}))

	w := performJSONRequest(router, "PUT", "/update", strings.NewReader(`{"original":"test","replacement":"new"}`))

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "internal server error")
}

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

func TestUpdateGenreReplacement_Miss2_EmptyOriginal(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)

	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodPut, "/replacements", updateGenreReplacement(deps, func() {}))

	body := `{"original":"","replacement":"Value"}`
	w := performJSONRequest(router, "PUT", "/replacements", strings.NewReader(body))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "original is required")
}

func TestDeleteGenreReplacement_Miss2_NotFoundByOriginal(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)
	mockRepo.EXPECT().FindByOriginal(context.Background(), "NONEXISTENT").Return(nil, database.ErrNotFound)

	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodDelete, "/replacements", deleteGenreReplacement(deps, func() {}))

	w := performRequest(router, "DELETE", "/replacements?original=NONEXISTENT", nil)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestExportGenreReplacements_Miss2_RepoError(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)
	mockRepo.EXPECT().List(context.Background()).Return(nil, errors.New("db offline"))

	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodGet, "/export", exportGenreReplacements(deps))

	w := performRequest(router, "GET", "/export", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestCreateGenreReplacement_Miss_FindByOriginalError(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)
	mockRepo.EXPECT().FindByOriginal(context.Background(), "HD").Return(nil, errors.New("conn refused")) // non-NotFound error

	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodPost, "/replacements", createGenreReplacement(deps, func() {}))

	body := `{"original":"HD","replacement":"High Definition"}`
	w := performJSONRequest(router, "POST", "/replacements", strings.NewReader(body))

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "internal server error")
}

func TestCreateGenreReplacement_Miss_CreateError(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)
	mockRepo.EXPECT().FindByOriginal(context.Background(), "HD").Return(nil, database.ErrNotFound)
	mockRepo.EXPECT().Create(context.Background(), &models.GenreReplacement{Original: "HD", Replacement: "High Definition"}).Return(errors.New("write fail"))

	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodPost, "/replacements", createGenreReplacement(deps, func() {}))

	body := `{"original":"HD","replacement":"High Definition"}`
	w := performJSONRequest(router, "POST", "/replacements", strings.NewReader(body))

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "internal server error")
}

func TestUpdateGenreReplacement_Miss_FindByOriginalError(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)
	mockRepo.EXPECT().FindByOriginal(context.Background(), "HD").Return(nil, errors.New("conn refused"))

	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodPut, "/replacements", updateGenreReplacement(deps, func() {}))

	body := `{"original":"HD","replacement":"HD Video"}`
	w := performJSONRequest(router, "PUT", "/replacements", strings.NewReader(body))

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "internal server error")
}

func TestDeleteGenreReplacement_Miss_DeleteByIDError(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)
	mockRepo.EXPECT().FindByID(context.Background(), uint(1)).Return(
		&models.GenreReplacement{Original: "HD", Replacement: "High Definition"}, nil)
	mockRepo.EXPECT().DeleteByID(context.Background(), uint(1)).Return(errors.New("delete fail"))

	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodDelete, "/replacements", deleteGenreReplacement(deps, func() {}))

	w := performRequest(router, "DELETE", "/replacements?id=1", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "internal server error")
}

func TestDeleteGenreReplacement_Miss_FindByOriginalError(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)
	mockRepo.EXPECT().FindByOriginal(context.Background(), "HD").Return(nil, errors.New("conn refused"))

	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodDelete, "/replacements", deleteGenreReplacement(deps, func() {}))

	w := performRequest(router, "DELETE", "/replacements?original=HD", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "internal server error")
}

func TestDeleteGenreReplacement_Miss_InvalidID(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)

	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodDelete, "/replacements", deleteGenreReplacement(deps, func() {}))

	w := performRequest(router, "DELETE", "/replacements?id=not-a-number", nil)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "id must be a number")
}

func TestImportGenreReplacements_Miss_InvalidJSON(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)

	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodPost, "/import", importGenreReplacements(deps, func() {}))

	w := performJSONRequest(router, "POST", "/import", strings.NewReader("{bad json"))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestImportGenreReplacements_Miss_FindByOriginalError(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)
	mockRepo.EXPECT().FindByOriginal(context.Background(), "HD").Return(nil, errors.New("db error"))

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
	assert.Equal(t, 1, summary.Errors)
	assert.Equal(t, 0, summary.Imported)
}

func TestImportGenreReplacements_Miss_CreateError(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)
	mockRepo.EXPECT().FindByOriginal(context.Background(), "HD").Return(nil, database.ErrNotFound)
	mockRepo.EXPECT().Create(context.Background(), &models.GenreReplacement{Original: "HD", Replacement: "High Definition"}).Return(errors.New("write fail"))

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
	assert.Equal(t, 1, summary.Errors)
	assert.Equal(t, 0, summary.Imported)
}

func TestImportGenreReplacements_Miss_UpsertError(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)
	mockRepo.EXPECT().FindByOriginal(context.Background(), "HD").Return(
		&models.GenreReplacement{Original: "HD", Replacement: "Old"}, nil)
	mockRepo.EXPECT().Upsert(context.Background(), &models.GenreReplacement{Original: "HD", Replacement: "New"}).Return(errors.New("upsert fail"))

	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodPost, "/import", importGenreReplacements(deps, func() {}))

	importPayload := map[string]interface{}{
		"replacements": []map[string]string{
			{"original": "HD", "replacement": "New"},
		},
	}
	body, _ := json.Marshal(importPayload)
	w := performJSONRequest(router, "POST", "/import", bytes.NewReader(body))

	assert.Equal(t, http.StatusOK, w.Code)

	var summary importSummaryResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &summary))
	assert.Equal(t, 1, summary.Errors)
	assert.Equal(t, 0, summary.Imported)
}

func TestImportGenreReplacements_Miss_EmptyOriginal(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)

	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodPost, "/import", importGenreReplacements(deps, func() {}))

	importPayload := map[string]interface{}{
		"replacements": []map[string]string{
			{"original": "", "replacement": "Value"},
		},
	}
	body, _ := json.Marshal(importPayload)
	w := performJSONRequest(router, "POST", "/import", bytes.NewReader(body))

	assert.Equal(t, http.StatusOK, w.Code)

	var summary importSummaryResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &summary))
	assert.Equal(t, 1, summary.Errors)
}

func TestCreateGenreReplacement_Miss_InvalidJSON(t *testing.T) {
	mockRepo := mocks.NewMockGenreReplacementRepositoryInterface(t)

	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodPost, "/replacements", createGenreReplacement(deps, func() {}))

	w := performJSONRequest(router, "POST", "/replacements", strings.NewReader("not json"))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func newFullGenreDeps(t *testing.T) (GenreDeps, *database.DB) {
	t.Helper()
	db := newGenreTestDB(t)
	repos := db.Repositories()
	deps := NewGenreDeps(repos.ReplacementRepos, repos.TranslationRepos)
	return deps, db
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

func setupNilStoreRouter() *gin.Engine {
	return setupListRouter(newListTestDeps(nil))
}

func setupStoreErrRouter() *gin.Engine {
	return setupListRouter(newListTestDeps(&fakeGenreConfigStore{err: fmt.Errorf("disk full")}))
}

func doRaw(router *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	w := performJSONRequest(router, method, path, strings.NewReader(body))
	return w
}

func TestIgnoredGenres_Replace_NotConfigured(t *testing.T) {
	w := doJSON(setupNilStoreRouter(), "PUT", "/genres/ignored", genreListUpdateRequest{Genres: []string{"VR"}})
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestIgnoredGenres_Replace_BindError(t *testing.T) {
	w := doRaw(setupListRouter(newListTestDeps(&fakeGenreConfigStore{})), "PUT", "/genres/ignored", "{bad json")
	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestIgnoredGenres_Replace_StoreError(t *testing.T) {
	w := doJSON(setupStoreErrRouter(), "PUT", "/genres/ignored", genreListUpdateRequest{Genres: []string{"VR"}})
	require.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestIgnoredGenres_Add_NotConfigured(t *testing.T) {
	w := doJSON(setupNilStoreRouter(), "POST", "/genres/ignored", genreAddRequest{Genre: "VR"})
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestIgnoredGenres_Add_BindError(t *testing.T) {
	w := doRaw(setupListRouter(newListTestDeps(&fakeGenreConfigStore{})), "POST", "/genres/ignored", "{bad json")
	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestIgnoredGenres_Delete_NotConfigured(t *testing.T) {
	w := doJSON(setupNilStoreRouter(), "DELETE", "/genres/ignored?genre=VR", nil)
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestIgnoredGenres_Delete_GetStoreError(t *testing.T) {
	w := doJSON(setupStoreErrRouter(), "DELETE", "/genres/ignored?genre=VR", nil)
	require.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestNoopStore_FavoritesAddReturns503(t *testing.T) {
	router := setupListRouter(newListTestDeps(noopGenreConfigStore{}))
	w := doJSON(router, "POST", "/genres/favorites", genreAddRequest{Genre: "VR"})
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
}

type fakeGenreConfigStore struct {
	mu        sync.Mutex
	ignored   []string
	favorites []string
	err       error
	setErr    error
}

func (f *fakeGenreConfigStore) GetIgnoreGenres(context.Context) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	return append([]string(nil), f.ignored...), nil
}

func (f *fakeGenreConfigStore) SetIgnoreGenres(_ context.Context, genres []string) error {
	if f.setErr != nil {
		return f.setErr
	}
	if f.err != nil {
		return f.err
	}
	f.ignored = append([]string(nil), genres...)
	return nil
}

func (f *fakeGenreConfigStore) GetFavoriteGenres(context.Context) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	return append([]string(nil), f.favorites...), nil
}

func (f *fakeGenreConfigStore) SetFavoriteGenres(_ context.Context, genres []string) error {
	if f.setErr != nil {
		return f.setErr
	}
	if f.err != nil {
		return f.err
	}
	f.favorites = append([]string(nil), genres...)
	return nil
}

func (f *fakeGenreConfigStore) AddIgnoreGenre(_ context.Context, genre string) ([]string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, false, f.err
	}
	if containsString(f.ignored, genre) {
		return cloneStrings(f.ignored), false, nil
	}
	if f.setErr != nil {
		return nil, false, f.setErr
	}
	f.ignored = append(cloneStrings(f.ignored), genre)
	return cloneStrings(f.ignored), true, nil
}

func (f *fakeGenreConfigStore) RemoveIgnoreGenre(_ context.Context, genre string) ([]string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, false, f.err
	}
	if !containsString(f.ignored, genre) {
		return cloneStrings(f.ignored), false, nil
	}
	if f.setErr != nil {
		return nil, false, f.setErr
	}
	f.ignored = removeString(f.ignored, genre)
	return cloneStrings(f.ignored), true, nil
}

func (f *fakeGenreConfigStore) AddFavoriteGenre(_ context.Context, genre string) ([]string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, false, f.err
	}
	if containsString(f.favorites, genre) {
		return cloneStrings(f.favorites), false, nil
	}
	if f.setErr != nil {
		return nil, false, f.setErr
	}
	f.favorites = append(cloneStrings(f.favorites), genre)
	return cloneStrings(f.favorites), true, nil
}

func (f *fakeGenreConfigStore) RemoveFavoriteGenre(_ context.Context, genre string) ([]string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, false, f.err
	}
	if !containsString(f.favorites, genre) {
		return cloneStrings(f.favorites), false, nil
	}
	if f.setErr != nil {
		return nil, false, f.setErr
	}
	f.favorites = removeString(f.favorites, genre)
	return cloneStrings(f.favorites), true, nil
}

func newListTestDeps(store GenreConfigStore) GenreDeps {
	deps := NewGenreDeps(database.ReplacementRepos{}, database.TranslationRepos{})
	deps.ConfigStore = store
	return deps
}

func setupListRouter(deps GenreDeps) *gin.Engine {
	router := gin.New()
	protected := router.Group("")
	ignored := protected.Group("/genres/ignored")
	ignored.GET("", listIgnoredGenres(deps))
	ignored.POST("", addIgnoredGenre(deps))
	ignored.PUT("", replaceIgnoredGenres(deps))
	ignored.DELETE("", deleteIgnoredGenre(deps))
	favorites := protected.Group("/genres/favorites")
	favorites.GET("", listFavoriteGenres(deps))
	favorites.POST("", addFavoriteGenre(deps))
	favorites.PUT("", replaceFavoriteGenres(deps))
	favorites.DELETE("", deleteFavoriteGenre(deps))
	return router
}

func doJSON(router *gin.Engine, method, path string, body any) *httptest.ResponseRecorder {
	var reader *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		reader = bytes.NewReader(b)
	} else {
		reader = bytes.NewReader(nil)
	}
	w := performJSONRequest(router, method, path, reader)
	return w
}

func TestIgnoredGenres_ListEmpty(t *testing.T) {
	router := setupListRouter(newListTestDeps(&fakeGenreConfigStore{}))
	w := doJSON(router, "GET", "/genres/ignored", nil)
	require.Equal(t, http.StatusOK, w.Code)

	var resp ignoredGenresResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Empty(t, resp.IgnoredGenres)
	assert.Equal(t, 0, resp.Count)
}

func TestIgnoredGenres_AddEmpty(t *testing.T) {
	router := setupListRouter(newListTestDeps(&fakeGenreConfigStore{}))
	w := doJSON(router, "POST", "/genres/ignored", genreAddRequest{Genre: "  "})
	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestIgnoredGenres_Delete(t *testing.T) {
	store := &fakeGenreConfigStore{ignored: []string{"Sample", "Trailer"}}
	router := setupListRouter(newListTestDeps(store))

	w := doJSON(router, "DELETE", "/genres/ignored?genre=Trailer", nil)
	require.Equal(t, http.StatusOK, w.Code)

	var resp ignoredGenresResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, []string{"Sample"}, resp.IgnoredGenres)
	assert.Equal(t, []string{"Sample"}, store.ignored)
}

func TestIgnoredGenres_DeleteNotFound(t *testing.T) {
	router := setupListRouter(newListTestDeps(&fakeGenreConfigStore{ignored: []string{"Sample"}}))
	w := doJSON(router, "DELETE", "/genres/ignored?genre=Missing", nil)
	require.Equal(t, http.StatusNotFound, w.Code)
}

func TestIgnoredGenres_DeleteMissingParam(t *testing.T) {
	router := setupListRouter(newListTestDeps(&fakeGenreConfigStore{}))
	w := doJSON(router, "DELETE", "/genres/ignored", nil)
	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestIgnoredGenres_ReplaceDedupesAndTrims(t *testing.T) {
	store := &fakeGenreConfigStore{}
	router := setupListRouter(newListTestDeps(store))

	w := doJSON(router, "PUT", "/genres/ignored", genreListUpdateRequest{Genres: []string{"  VR ", "HD", "VR", ""}})
	require.Equal(t, http.StatusOK, w.Code)

	var resp ignoredGenresResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, []string{"VR", "HD"}, resp.IgnoredGenres)
	assert.Equal(t, []string{"VR", "HD"}, store.ignored)
}

func TestIgnoredGenres_StoreError(t *testing.T) {
	store := &fakeGenreConfigStore{err: fmt.Errorf("disk full")}
	router := setupListRouter(newListTestDeps(store))

	w := doJSON(router, "GET", "/genres/ignored", nil)
	require.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestFavorites_AddIdempotent(t *testing.T) {
	store := &fakeGenreConfigStore{favorites: []string{"Drama"}}
	router := setupListRouter(newListTestDeps(store))

	w := doJSON(router, "POST", "/genres/favorites", genreAddRequest{Genre: "Drama"})
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, []string{"Drama"}, store.favorites)
}

func TestConfigStoreNotConfigured(t *testing.T) {
	deps := NewGenreDeps(database.ReplacementRepos{}, database.TranslationRepos{})
	deps.ConfigStore = nil
	router := setupListRouter(deps)

	w := doJSON(router, "GET", "/genres/ignored", nil)
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestUpdateWordReplacementRejectsBlankOriginalPR260(t *testing.T) {
	deps, _ := newTestWordDeps(t)
	router := newTestRouter(http.MethodPut, "/words/replacements", updateWordReplacement(deps, func() {}))
	response := performJSONRequest(router, http.MethodPut, "/words/replacements", bytes.NewBufferString(`{"original":"  ","replacement":"value"}`))
	assert.Equal(t, http.StatusBadRequest, response.Code)
}

func newGenreTestDB(t *testing.T) *database.DB {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func newTestRouter(method, path string, handler gin.HandlerFunc) *gin.Engine {
	router := gin.New()
	router.Handle(method, path, handler)
	return router
}

func performRequest(router http.Handler, method, target string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func performJSONRequest(router http.Handler, method, target string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}
