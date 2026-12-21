package genre

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestWordDeps(t *testing.T) (GenreDeps, *database.WordReplacementRepository) {
	t.Helper()
	db := newGenreTestDB(t)
	genreRepo := database.NewGenreReplacementRepository(db)
	wordRepo := database.NewWordReplacementRepository(db)
	deps := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: genreRepo, WordReplacementRepo: wordRepo}, database.TranslationRepos{})
	return deps, wordRepo
}

func TestWordReplacementList(t *testing.T) {
	deps, repo := newTestWordDeps(t)

	require.NoError(t, repo.Create(context.Background(), &models.WordReplacement{Original: "F***", Replacement: "Fuck"}))
	require.NoError(t, repo.Create(context.Background(), &models.WordReplacement{Original: "R**e", Replacement: "Rape"}))

	router := gin.New()
	protected := router.Group("")
	RegisterRoutes(protected, deps, func() {})

	w := performRequest(router, "GET", "/words/replacements", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp replacementListResponse[models.WordReplacement]
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, int64(2), resp.Total)
	assert.Len(t, resp.Replacements, 2)
}

func TestWordReplacementListPagination(t *testing.T) {
	deps, repo := newTestWordDeps(t)

	for i := 0; i < 5; i++ {
		require.NoError(t, repo.Create(context.Background(), &models.WordReplacement{
			Original:    fmt.Sprintf("word%d", i),
			Replacement: fmt.Sprintf("Word%d", i),
		}))
	}

	router := gin.New()
	protected := router.Group("")
	RegisterRoutes(protected, deps, func() {})

	w := performRequest(router, "GET", "/words/replacements?limit=2&offset=0", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp replacementListResponse[models.WordReplacement]
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, int64(5), resp.Total)
	assert.Len(t, resp.Replacements, 2)
}

func TestWordReplacementCreate(t *testing.T) {
	deps, _ := newTestWordDeps(t)

	router := gin.New()
	protected := router.Group("")
	RegisterRoutes(protected, deps, func() {})

	payload := map[string]string{"original": "F***", "replacement": "Fuck"}
	body, err := json.Marshal(payload)
	require.NoError(t, err)

	w := performJSONRequest(router, "POST", "/words/replacements", bytes.NewReader(body))

	assert.Equal(t, http.StatusCreated, w.Code)

	var created models.WordReplacement
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	assert.Equal(t, "F***", created.Original)
	assert.Equal(t, "Fuck", created.Replacement)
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

func TestWordReplacementUpdate(t *testing.T) {
	deps, repo := newTestWordDeps(t)
	require.NoError(t, repo.Create(context.Background(), &models.WordReplacement{Original: "F***", Replacement: "Fuck"}))

	router := gin.New()
	protected := router.Group("")
	RegisterRoutes(protected, deps, func() {})

	payload := map[string]string{"original": "F***", "replacement": "Forcing"}
	body, _ := json.Marshal(payload)

	w := performJSONRequest(router, "PUT", "/words/replacements", bytes.NewReader(body))

	assert.Equal(t, http.StatusOK, w.Code)

	var updated models.WordReplacement
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &updated))
	assert.Equal(t, "Forcing", updated.Replacement)
}

func TestWordReplacementUpdateNotFound(t *testing.T) {
	deps, _ := newTestWordDeps(t)

	router := gin.New()
	protected := router.Group("")
	RegisterRoutes(protected, deps, func() {})

	payload := map[string]string{"original": "nonexistent", "replacement": "test"}
	body, _ := json.Marshal(payload)

	w := performJSONRequest(router, "PUT", "/words/replacements", bytes.NewReader(body))

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestWordReplacementDeleteByID(t *testing.T) {
	deps, repo := newTestWordDeps(t)
	wr := &models.WordReplacement{Original: "K**l", Replacement: "Kill"}
	require.NoError(t, repo.Create(context.Background(), wr))

	router := gin.New()
	protected := router.Group("")
	RegisterRoutes(protected, deps, func() {})

	w := performRequest(router, "DELETE", fmt.Sprintf("/words/replacements?id=%d", wr.ID), nil)

	assert.Equal(t, http.StatusOK, w.Code)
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

func TestWordReplacementDeleteMissingParam(t *testing.T) {
	deps, _ := newTestWordDeps(t)

	router := gin.New()
	protected := router.Group("")
	RegisterRoutes(protected, deps, func() {})

	w := performRequest(router, "DELETE", "/words/replacements", nil)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestWordReplacementDeleteNotFound(t *testing.T) {
	deps, _ := newTestWordDeps(t)

	router := gin.New()
	protected := router.Group("")
	RegisterRoutes(protected, deps, func() {})

	w := performRequest(router, "DELETE", "/words/replacements?id=9999", nil)

	assert.Equal(t, http.StatusNotFound, w.Code)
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

func TestWordReplacementImport_ExistingUpdated(t *testing.T) {
	deps, repo := newTestWordDeps(t)
	require.NoError(t, repo.Create(context.Background(), &models.WordReplacement{Original: "CENSORED_Y", Replacement: "OldValue"}))

	router := gin.New()
	protected := router.Group("")
	RegisterRoutes(protected, deps, func() {})

	importPayload := map[string]interface{}{
		"replacements": []map[string]string{
			{"original": "CENSORED_Y", "replacement": "NewValue"},
		},
		"includeDefaults": false,
	}
	body, _ := json.Marshal(importPayload)

	w := performJSONRequest(router, "POST", "/words/replacements/import", bytes.NewReader(body))

	assert.Equal(t, http.StatusOK, w.Code)

	var summary importSummaryResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &summary))
	assert.Equal(t, 1, summary.Imported)
	assert.Equal(t, 0, summary.Skipped)
}
