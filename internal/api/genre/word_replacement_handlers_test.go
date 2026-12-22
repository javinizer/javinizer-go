package genre

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
)

func newTestWordDeps(t *testing.T) (GenreDeps, *database.WordReplacementRepository) {
	t.Helper()
	db := newGenreTestDB(t)
	genreRepo := database.NewGenreReplacementRepository(db)
	wordRepo := database.NewWordReplacementRepository(db)
	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: genreRepo, WordReplacementRepo: wordRepo}, database.TranslationRepos{})
	return deps, wordRepo
}

func TestWordReplacementCreateEmptyOriginal(t *testing.T) {
	deps, _ := newTestWordDeps(t)

	router := gin.New()
	protected := router.Group("")
	RegisterRoutes(protected, deps, func() {})

	payload := map[string]string{"original": "", "replacement": "Test"}
	body, err := json.Marshal(payload)
	require.NoError(t, err)

	w := performJSONRequest(router, "POST", "/words/replacements", bytes.NewReader(body))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestWordReplacementCreateIdempotent(t *testing.T) {
	deps, _ := newTestWordDeps(t)

	router := gin.New()
	protected := router.Group("")
	RegisterRoutes(protected, deps, func() {})

	payload := map[string]string{"original": "R**e", "replacement": "Rape"}
	body, _ := json.Marshal(payload)

	w1 := performJSONRequest(router, "POST", "/words/replacements", bytes.NewReader(body))
	assert.Equal(t, http.StatusCreated, w1.Code)

	body2, _ := json.Marshal(payload)
	w2 := performJSONRequest(router, "POST", "/words/replacements", bytes.NewReader(body2))
	assert.Equal(t, http.StatusOK, w2.Code)
}

func TestWordReplacementDeleteByOriginal(t *testing.T) {
	deps, repo := newTestWordDeps(t)
	require.NoError(t, repo.Create(context.Background(), &models.WordReplacement{Original: "B***d", Replacement: "Blood"}))

	router := gin.New()
	protected := router.Group("")
	RegisterRoutes(protected, deps, func() {})

	w := performRequest(router, "DELETE", "/words/replacements?original=B***d", nil)

	assert.Equal(t, http.StatusOK, w.Code)
}

func TestWordReplacementDeleteByOriginalNotFound(t *testing.T) {
	deps, _ := newTestWordDeps(t)

	router := gin.New()
	protected := router.Group("")
	RegisterRoutes(protected, deps, func() {})

	w := performRequest(router, "DELETE", "/words/replacements?original=nonexistent", nil)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestWordReplacementExport(t *testing.T) {
	deps, repo := newTestWordDeps(t)
	require.NoError(t, repo.Create(context.Background(), &models.WordReplacement{Original: "R**e", Replacement: "Rape"}))

	router := gin.New()
	protected := router.Group("")
	RegisterRoutes(protected, deps, func() {})

	w := performRequest(router, "GET", "/words/replacements/export", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var replacements []models.WordReplacement
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &replacements))
	assert.Len(t, replacements, 1)
	assert.Equal(t, "R**e", replacements[0].Original)
}

func TestWordReplacementImport(t *testing.T) {
	deps, _ := newTestWordDeps(t)

	router := gin.New()
	protected := router.Group("")
	RegisterRoutes(protected, deps, func() {})

	importPayload := map[string]interface{}{
		"replacements": []map[string]string{
			{"original": "CENSORED1", "replacement": "Uncensored1"},
			{"original": "CENSORED2", "replacement": "Uncensored2"},
		},
		"includeDefaults": false,
	}
	body, _ := json.Marshal(importPayload)

	w := performJSONRequest(router, "POST", "/words/replacements/import", bytes.NewReader(body))

	assert.Equal(t, http.StatusOK, w.Code)

	var summary importSummaryResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &summary))
	assert.Equal(t, 2, summary.Imported)
	assert.Equal(t, 0, summary.Skipped)
	assert.Equal(t, 0, summary.Errors)
}

func TestWordReplacementImport_SkipsDefaults(t *testing.T) {
	deps, _ := newTestWordDeps(t)

	router := gin.New()
	protected := router.Group("")
	RegisterRoutes(protected, deps, func() {})

	importPayload := map[string]interface{}{
		"replacements": []map[string]string{
			{"original": "R**e", "replacement": "Rape"},
			{"original": "", "replacement": "Empty"},
		},
		"includeDefaults": false,
	}
	body, _ := json.Marshal(importPayload)

	w := performJSONRequest(router, "POST", "/words/replacements/import", bytes.NewReader(body))

	assert.Equal(t, http.StatusOK, w.Code)

	var summary importSummaryResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &summary))
	assert.Equal(t, 1, summary.Skipped)
	assert.Equal(t, 1, summary.Errors)
}

func TestWordReplacementImport_ExistingUnchanged(t *testing.T) {
	deps, repo := newTestWordDeps(t)
	require.NoError(t, repo.Create(context.Background(), &models.WordReplacement{Original: "CENSORED_X", Replacement: "UncensoredX"}))

	router := gin.New()
	protected := router.Group("")
	RegisterRoutes(protected, deps, func() {})

	importPayload := map[string]interface{}{
		"replacements": []map[string]string{
			{"original": "CENSORED_X", "replacement": "UncensoredX"},
		},
		"includeDefaults": false,
	}
	body, _ := json.Marshal(importPayload)

	w := performJSONRequest(router, "POST", "/words/replacements/import", bytes.NewReader(body))

	assert.Equal(t, http.StatusOK, w.Code)

	var summary importSummaryResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &summary))
	assert.Equal(t, 0, summary.Imported)
	assert.Equal(t, 1, summary.Skipped)
}

func TestListWordReplacements_Miss_RepoListError(t *testing.T) {
	mockRepo := mocks.NewMockWordReplacementRepositoryInterface(t)
	mockRepo.EXPECT().List(context.Background()).Return(nil, errors.New("db offline"))

	deps := NewGenreDeps(database.ReplacementRepos{WordReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodGet, "/replacements", listWordReplacements(deps))

	w := performRequest(router, "GET", "/replacements", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "internal server error")
}

func TestCreateWordReplacement_Miss_FindByOriginalError(t *testing.T) {
	mockRepo := mocks.NewMockWordReplacementRepositoryInterface(t)
	mockRepo.EXPECT().FindByOriginal(context.Background(), "F***").Return(nil, errors.New("conn refused"))

	deps := NewGenreDeps(database.ReplacementRepos{WordReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodPost, "/replacements", createWordReplacement(deps, func() {}))

	body := `{"original":"F***","replacement":"Fuck"}`
	w := performJSONRequest(router, "POST", "/replacements", strings.NewReader(body))

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "internal server error")
}

func TestDeleteWordReplacement_Miss_FindByOriginalError(t *testing.T) {
	mockRepo := mocks.NewMockWordReplacementRepositoryInterface(t)
	mockRepo.EXPECT().FindByOriginal(context.Background(), "F***").Return(nil, errors.New("conn refused"))

	deps := NewGenreDeps(database.ReplacementRepos{WordReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodDelete, "/replacements", deleteWordReplacement(deps, func() {}))

	w := performRequest(router, "DELETE", "/replacements?original=F***", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "internal server error")
}

func TestImportWordReplacements_Miss_FindByOriginalError(t *testing.T) {
	mockRepo := mocks.NewMockWordReplacementRepositoryInterface(t)
	mockRepo.EXPECT().FindByOriginal(context.Background(), "CENSORED").Return(nil, errors.New("db error"))

	deps := NewGenreDeps(database.ReplacementRepos{WordReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodPost, "/import", importWordReplacements(deps, func() {}))

	importPayload := map[string]interface{}{
		"replacements": []map[string]string{
			{"original": "CENSORED", "replacement": "Uncensored"},
		},
		"includeDefaults": false,
	}
	body, _ := json.Marshal(importPayload)
	w := performJSONRequest(router, "POST", "/import", bytes.NewReader(body))

	assert.Equal(t, http.StatusOK, w.Code)

	var summary importSummaryResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &summary))
	assert.Equal(t, 1, summary.Errors)
	assert.Equal(t, 0, summary.Imported)
}

func TestImportWordReplacements_Miss_EmptyOriginal(t *testing.T) {
	mockRepo := mocks.NewMockWordReplacementRepositoryInterface(t)

	deps := NewGenreDeps(database.ReplacementRepos{WordReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodPost, "/import", importWordReplacements(deps, func() {}))

	importPayload := map[string]interface{}{
		"replacements": []map[string]string{
			{"original": "", "replacement": "Value"},
		},
		"includeDefaults": false,
	}
	body, _ := json.Marshal(importPayload)
	w := performJSONRequest(router, "POST", "/import", bytes.NewReader(body))

	assert.Equal(t, http.StatusOK, w.Code)

	var summary importSummaryResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &summary))
	assert.Equal(t, 1, summary.Errors)
}

// PUT with an unknown mode is a 400 before any store call.
func TestUpdateWordReplacement_RejectsUnknownMatchMode(t *testing.T) {
	mockRepo := mocks.NewMockWordReplacementRepositoryInterface(t)

	deps := NewGenreDeps(database.ReplacementRepos{WordReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodPut, "/update", updateWordReplacement(deps, func() {}))

	body, _ := json.Marshal(map[string]string{"original": "チ*ポ", "replacement": "new", "match_mode": "regex"})
	w := performJSONRequest(router, "PUT", "/update", bytes.NewReader(body))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// PUT with an explicit mode switches it (wildcard back to literal).
func TestUpdateWordReplacement_ExplicitModeSwitch(t *testing.T) {
	stored := &models.WordReplacement{ID: 9, Original: "チ*ポ", Replacement: "x", MatchMode: models.MatchModeWildcard}
	want := *stored
	want.MatchMode = models.MatchModeLiteral

	mockRepo := mocks.NewMockWordReplacementRepositoryInterface(t)
	mockRepo.EXPECT().FindByOriginal(context.Background(), "チ*ポ").Return(stored, nil)
	mockRepo.EXPECT().Upsert(context.Background(), &want).Return(nil)

	deps := NewGenreDeps(database.ReplacementRepos{WordReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodPut, "/update", updateWordReplacement(deps, func() {}))

	body, _ := json.Marshal(map[string]string{"original": "チ*ポ", "replacement": "x", "match_mode": "literal"})
	w := performJSONRequest(router, "PUT", "/update", bytes.NewReader(body))

	assert.Equal(t, http.StatusOK, w.Code)
}

// Spec scenario "re-import updates mode only": same original+replacement with
// a different mode must count as an update, not a skip.
func TestImportWordReplacements_ModeOnlyChangeIsImported(t *testing.T) {
	stored := &models.WordReplacement{ID: 3, Original: "チ○ポ", Replacement: "チンポ", MatchMode: models.MatchModeLiteral}
	updated := *stored
	updated.MatchMode = models.MatchModeWildcard

	mockRepo := mocks.NewMockWordReplacementRepositoryInterface(t)
	mockRepo.EXPECT().FindByOriginal(context.Background(), "チ○ポ").Return(stored, nil)
	mockRepo.EXPECT().Upsert(context.Background(), &updated).Return(nil)

	deps := NewGenreDeps(database.ReplacementRepos{WordReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodPost, "/import", importWordReplacements(deps, func() {}))

	body, _ := json.Marshal(map[string]interface{}{
		"replacements": []map[string]string{{"original": "チ○ポ", "replacement": "チンポ", "match_mode": "wildcard"}},
	})
	w := performJSONRequest(router, "POST", "/import", bytes.NewReader(body))

	require.Equal(t, http.StatusOK, w.Code)
	var summary importSummaryResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &summary))
	assert.Equal(t, 1, summary.Imported)
	assert.Equal(t, 0, summary.Skipped)
}

// Import with an unknown per-item mode counts an error, never stores.
func TestImportWordReplacements_UnknownModeIsPerItemError(t *testing.T) {
	mockRepo := mocks.NewMockWordReplacementRepositoryInterface(t)

	deps := NewGenreDeps(database.ReplacementRepos{WordReplacementRepo: mockRepo}, database.TranslationRepos{})
	router := newTestRouter(http.MethodPost, "/import", importWordReplacements(deps, func() {}))

	body, _ := json.Marshal(map[string]interface{}{
		"replacements": []map[string]string{{"original": "A", "replacement": "B", "match_mode": "bogus"}},
	})
	w := performJSONRequest(router, "POST", "/import", bytes.NewReader(body))

	require.Equal(t, http.StatusOK, w.Code)
	var summary importSummaryResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &summary))
	assert.Equal(t, 1, summary.Errors)
	assert.Equal(t, 0, summary.Imported)
}
