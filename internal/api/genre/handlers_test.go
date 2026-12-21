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

func TestGenreReplacementCreate(t *testing.T) {
	deps, _ := newTestGenreDeps(t)
	router := setupGenreRouter(deps)

	payload := map[string]string{"original": "HD", "replacement": "High Definition"}
	body, err := json.Marshal(payload)
	require.NoError(t, err)

	w := performJSONRequest(router, "POST", "/genres/replacements", bytes.NewReader(body))

	assert.Equal(t, http.StatusCreated, w.Code)

	var created models.GenreReplacement
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	assert.Equal(t, "HD", created.Original)
	assert.Equal(t, "High Definition", created.Replacement)
}

func TestGenreReplacementCreateIdempotent(t *testing.T) {
	deps, _ := newTestGenreDeps(t)
	router := setupGenreRouter(deps)

	payload := map[string]string{"original": "HD", "replacement": "High Definition"}
	body, err := json.Marshal(payload)
	require.NoError(t, err)

	w1 := performJSONRequest(router, "POST", "/genres/replacements", bytes.NewReader(body))
	assert.Equal(t, http.StatusCreated, w1.Code)

	body2, _ := json.Marshal(payload)
	w2 := performJSONRequest(router, "POST", "/genres/replacements", bytes.NewReader(body2))

	assert.Equal(t, http.StatusOK, w2.Code)

	var existing models.GenreReplacement
	require.NoError(t, json.Unmarshal(w2.Body.Bytes(), &existing))
	assert.Equal(t, "HD", existing.Original)
}

func TestGenreReplacementDelete(t *testing.T) {
	deps, repo := newTestGenreDeps(t)
	entity := models.GenreReplacement{Original: "HD", Replacement: "High Definition"}
	require.NoError(t, repo.Create(context.Background(), &entity))

	router := setupGenreRouter(deps)

	w := performRequest(router, "DELETE", fmt.Sprintf("/genres/replacements?id=%d", entity.ID), nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "genre replacement deleted", resp["message"])
	assert.Equal(t, "HD", resp["original"])
}

func TestGenreReplacementDeleteNotFound(t *testing.T) {
	deps, _ := newTestGenreDeps(t)
	router := setupGenreRouter(deps)

	w := performRequest(router, "DELETE", "/genres/replacements?id=9999", nil)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestGenreReplacementDeleteWithSpecialCharacters(t *testing.T) {
	deps, repo := newTestGenreDeps(t)
	entity := models.GenreReplacement{Original: "Threesome / Foursome", Replacement: "Group"}
	require.NoError(t, repo.Create(context.Background(), &entity))

	router := setupGenreRouter(deps)

	w := performRequest(router, "DELETE", fmt.Sprintf("/genres/replacements?id=%d", entity.ID), nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "genre replacement deleted", resp["message"])
	assert.Equal(t, "Threesome / Foursome", resp["original"])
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

func TestGenreReplacementListPagination(t *testing.T) {
	deps, repo := newTestGenreDeps(t)

	for i := 0; i < 5; i++ {
		require.NoError(t, repo.Create(context.Background(), &models.GenreReplacement{
			Original:    "genre" + string(rune('A'+i)),
			Replacement: "Genre " + string(rune('A'+i)),
		}))
	}

	router := setupGenreRouter(deps)

	w := performRequest(router, "GET", "/genres/replacements?limit=2&offset=0", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp replacementListResponse[models.GenreReplacement]
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, int64(5), resp.Total)
	assert.Len(t, resp.Replacements, 2)
	assert.Equal(t, 2, resp.Limit)
	assert.Equal(t, 0, resp.Offset)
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

func TestGenreReplacementExport(t *testing.T) {
	deps, repo := newTestGenreDeps(t)
	require.NoError(t, repo.Create(context.Background(), &models.GenreReplacement{Original: "HD", Replacement: "High Definition"}))
	require.NoError(t, repo.Create(context.Background(), &models.GenreReplacement{Original: "VR", Replacement: "Virtual Reality"}))

	router := setupGenreRouter(deps)

	w := performRequest(router, "GET", "/genres/replacements/export", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var replacements []models.GenreReplacement
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &replacements))
	assert.Len(t, replacements, 2)
	assert.Equal(t, "HD", replacements[0].Original)
	assert.Equal(t, "VR", replacements[1].Original)
}

func TestGenreReplacementExportEmpty(t *testing.T) {
	deps, _ := newTestGenreDeps(t)
	router := setupGenreRouter(deps)

	w := performRequest(router, "GET", "/genres/replacements/export", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var replacements []models.GenreReplacement
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &replacements))
	assert.Len(t, replacements, 0)
}

func TestGenreReplacementImport(t *testing.T) {
	deps, _ := newTestGenreDeps(t)
	router := setupGenreRouter(deps)

	importPayload := map[string]interface{}{
		"replacements": []map[string]string{
			{"original": "HD", "replacement": "High Definition"},
			{"original": "VR", "replacement": "Virtual Reality"},
		},
	}
	body, _ := json.Marshal(importPayload)

	w := performJSONRequest(router, "POST", "/genres/replacements/import", bytes.NewReader(body))

	assert.Equal(t, http.StatusOK, w.Code)

	var summary importSummaryResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &summary))
	assert.Equal(t, 2, summary.Imported)
	assert.Equal(t, 0, summary.Skipped)
	assert.Equal(t, 0, summary.Errors)
}

func TestGenreReplacementImport_SkipsDefaults(t *testing.T) {
	deps, _ := newTestGenreDeps(t)
	router := setupGenreRouter(deps)

	importPayload := map[string]interface{}{
		"replacements": []map[string]string{
			{"original": "HD", "replacement": "High Definition"},
			{"original": "", "replacement": "Empty"},
		},
	}
	body, _ := json.Marshal(importPayload)

	w := performJSONRequest(router, "POST", "/genres/replacements/import", bytes.NewReader(body))

	assert.Equal(t, http.StatusOK, w.Code)

	var summary importSummaryResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &summary))
	assert.Equal(t, 1, summary.Imported)
	assert.Equal(t, 1, summary.Errors)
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

func TestGenreReplacementImport_ExistingUpdated(t *testing.T) {
	deps, repo := newTestGenreDeps(t)
	require.NoError(t, repo.Create(context.Background(), &models.GenreReplacement{Original: "HD", Replacement: "OldValue"}))

	router := setupGenreRouter(deps)

	importPayload := map[string]interface{}{
		"replacements": []map[string]string{
			{"original": "HD", "replacement": "HD Video"},
		},
	}
	body, _ := json.Marshal(importPayload)

	w := performJSONRequest(router, "POST", "/genres/replacements/import", bytes.NewReader(body))

	assert.Equal(t, http.StatusOK, w.Code)

	var summary importSummaryResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &summary))
	assert.Equal(t, 1, summary.Imported)
	assert.Equal(t, 0, summary.Skipped)
}
