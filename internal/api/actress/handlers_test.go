package actress

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	mocks "github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
)

// Test helper to populate actress data
func setupActresses(t *testing.T, repo *database.ActressRepository, actresses []models.Actress) {
	t.Helper()
	for _, actress := range actresses {
		err := repo.Create(context.Background(), &actress)
		require.NoError(t, err, "Failed to create actress in test setup")
	}
}

func TestSearchActresses_SpecialCharacters(t *testing.T) {
	mockRepo := newMockActressRepo(t)
	setupActresses(t, mockRepo, []models.Actress{
		{DMMID: 1, FirstName: "Yui", LastName: "Hatano"},
	})

	router := newTestRouter(http.MethodGet, "/actresses/search", searchActresses(ActressDeps{ContentRepos: database.ContentRepos{ActressRepo: mockRepo}}))

	specialCharQueries := []string{
		"%",            // SQL wildcard
		"_",            // SQL wildcard
		"*",            // Glob pattern
		"../",          // Path traversal
		"<script>",     // XSS attempt
		"';alert(1)//", // XSS + SQL injection
	}

	for _, query := range specialCharQueries {
		t.Run("SpecialChar:"+query, func(t *testing.T) {
			w := performRequest(router, "GET", "/actresses/search?q="+query, nil)

			// Should handle gracefully
			assert.True(t, w.Code == 200 || w.Code == 400, "Should handle special characters safely")
		})
	}
}

func TestDeleteActress(t *testing.T) {
	tests := []struct {
		name           string
		actressID      string
		setupRepo      func(*database.ActressRepository)
		expectedStatus int
		expectedBody   string
	}{
		{
			name:           "delete existing actress",
			actressID:      "1",
			setupRepo:      func(repo *database.ActressRepository) {},
			expectedStatus: 200,
			expectedBody:   "actress deleted",
		},
		{
			name:           "delete non-existent actress",
			actressID:      "999",
			setupRepo:      func(repo *database.ActressRepository) {},
			expectedStatus: 404,
			expectedBody:   "actress not found",
		},
		{
			name:           "invalid actress ID - letters",
			actressID:      "abc",
			setupRepo:      func(repo *database.ActressRepository) {},
			expectedStatus: 400,
			expectedBody:   "invalid actress id",
		},
		{
			name:           "invalid actress ID - zero",
			actressID:      "0",
			setupRepo:      func(repo *database.ActressRepository) {},
			expectedStatus: 400,
			expectedBody:   "invalid actress id",
		},
		{
			name:           "invalid actress ID - negative",
			actressID:      "-1",
			setupRepo:      func(repo *database.ActressRepository) {},
			expectedStatus: 400,
			expectedBody:   "invalid actress id",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockRepo := newMockActressRepo(t)

			// Pre-populate with one actress for delete existing test
			if tt.setupRepo != nil && tt.actressID == "1" {
				_ = mockRepo.Create(context.Background(), &models.Actress{
					DMMID:     100,
					FirstName: "Test",
					LastName:  "models.Actress",
				})
			}

			router := newTestRouter(http.MethodDelete, "/actresses/:id", deleteActress(ActressDeps{ContentRepos: database.ContentRepos{ActressRepo: mockRepo}}))

			w := performRequest(router, http.MethodDelete, "/actresses/"+tt.actressID, nil)

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.expectedBody != "" {
				assert.Contains(t, w.Body.String(), tt.expectedBody)
			}
		})
	}
}

func TestImportActresses_InvalidJSON(t *testing.T) {
	repo := newMockActressRepo(t)

	router := newTestRouter(http.MethodPost, "/actresses/import", importActresses(ActressDeps{ContentRepos: database.ContentRepos{ActressRepo: repo}}))

	w := performJSONRequest(router, "POST", "/actresses/import", bytes.NewReader([]byte("invalid json")))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestUpdateActress_NotFound(t *testing.T) {
	repo := newMockActressRepo(t)

	router := newTestRouter(http.MethodPut, "/actresses/:id", updateActress(ActressDeps{ContentRepos: database.ContentRepos{ActressRepo: repo}}))

	payload := map[string]interface{}{
		"dmm_id":        999,
		"first_name":    "Updated",
		"japanese_name": "更新",
	}
	body, _ := json.Marshal(payload)

	w := performJSONRequest(router, "PUT", "/actresses/9999", bytes.NewReader(body))

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func toString(id uint) string {
	return strconv.FormatUint(uint64(id), 10)
}

func TestGetAliasGroup(t *testing.T) {
	db, aliasRepo := setupActressAliasTestDB(t)

	// Seed: 新セリナ is canonical; 青木桃/朝日芹奈/堤セリナ are her aliases.
	seed := []models.ActressAlias{
		{AliasName: "青木桃", CanonicalName: "新セリナ"},
		{AliasName: "朝日芹奈", CanonicalName: "新セリナ"},
		{AliasName: "堤セリナ", CanonicalName: "新セリナ"},
		{AliasName: "与田さくら", CanonicalName: "尾崎えりか"},
	}
	for _, a := range seed {
		require.NoError(t, aliasRepo.Create(context.Background(), &a))
	}

	deps := ActressDeps{ContentRepos: database.ContentRepos{ActressAliasRepo: aliasRepo}}
	router := newTestRouter(http.MethodGet, "/actresses/alias-group", getAliasGroup(deps))

	doGet := func(name string) (int, aliasGroupResponse) {
		path := "/actresses/alias-group"
		if name != "" {
			path += "?name=" + url.QueryEscape(name)
		}
		req := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		var resp aliasGroupResponse
		if w.Code == http.StatusOK {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		}
		return w.Code, resp
	}

	t.Run("alias input resolves to full group", func(t *testing.T) {
		code, resp := doGet("朝日芹奈")
		require.Equal(t, http.StatusOK, code)
		assert.Equal(t, "新セリナ", resp.Canonical)
		// Canonical first, then all aliases, deduplicated.
		require.Len(t, resp.Names, 4)
		assert.Equal(t, "新セリナ", resp.Names[0])
		assert.Contains(t, resp.Names, "青木桃")
		assert.Contains(t, resp.Names, "朝日芹奈")
		assert.Contains(t, resp.Names, "堤セリナ")
	})

	t.Run("canonical input resolves to full group", func(t *testing.T) {
		code, resp := doGet("新セリナ")
		require.Equal(t, http.StatusOK, code)
		assert.Equal(t, "新セリナ", resp.Canonical)
		require.Len(t, resp.Names, 4)
		assert.Equal(t, "新セリナ", resp.Names[0])
	})

	t.Run("unknown name returns empty group", func(t *testing.T) {
		code, resp := doGet("弥生みづき")
		require.Equal(t, http.StatusOK, code)
		assert.Empty(t, resp.Canonical)
		assert.Empty(t, resp.Names)
	})

	t.Run("missing name returns 400", func(t *testing.T) {
		w := performRequest(router, http.MethodGet, "/actresses/alias-group", nil)
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("whitespace-only name returns 400", func(t *testing.T) {
		code, _ := doGet("   ")
		assert.Equal(t, http.StatusBadRequest, code)
	})

	// Ensure DB is closed via t.Cleanup registered by setup helper.
	_ = db
}

// setupActressAliasTestDB creates an in-memory DB with migrations and returns
// the alias repository. The DB is closed via t.Cleanup.
func setupActressAliasTestDB(t *testing.T) (*database.DB, database.ActressAliasRepositoryInterface) {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	t.Cleanup(func() { _ = db.Close() })
	return db, db.Repositories().ActressAliasRepo
}

func TestGetAliasGroup_NilRepo(t *testing.T) {
	// ActressDeps with no alias repository wired — handler must short-circuit
	// with an empty 200 response rather than nil-deref.
	deps := ActressDeps{}
	router := newTestRouter(http.MethodGet, "/actresses/alias-group", getAliasGroup(deps))

	w := performRequest(router, http.MethodGet, "/actresses/alias-group?name=x", nil)
	require.Equal(t, http.StatusOK, w.Code)
	var resp aliasGroupResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Empty(t, resp.Canonical)
	assert.Empty(t, resp.Names)
}

func TestGetAliasGroup_RepoError(t *testing.T) {
	repo := mocks.NewMockActressAliasRepositoryInterface(t)
	repo.EXPECT().GetAliasGroup(mock.Anything, "朝日芹奈").
		Return(database.AliasGroup{}, errors.New("db unavailable"))
	deps := ActressDeps{ContentRepos: database.ContentRepos{ActressAliasRepo: repo}}
	router := newTestRouter(http.MethodGet, "/actresses/alias-group", getAliasGroup(deps))

	w := performRequest(router, http.MethodGet, "/actresses/alias-group?name="+url.QueryEscape("朝日芹奈"), nil)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

func catalogFilterRequest(t *testing.T, repo database.ActressRepositoryInterface, ctx context.Context, params url.Values) *httptest.ResponseRecorder {
	t.Helper()
	router := newTestRouter(http.MethodGet, "/actresses", listActresses(ActressDeps{ContentRepos: database.ContentRepos{ActressRepo: repo}}))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/actresses?"+params.Encode(), nil).WithContext(ctx))
	return w
}

func TestCatalogFiltersHTTPInvalidArguments(t *testing.T) {
	// Nil repositories ensure validation fails before any database call.
	for _, params := range []url.Values{
		{"filter": {"unknown"}}, {"filter": {"has_dmm OR 1=1"}}, {"filter": {"has_dmm,missing_thumbnail"}},
		{"filter": {"has_dmm"}, "sort_by": {"unknown"}}, {"filter": {"has_dmm"}, "sort_order": {"sideways"}},
	} {
		w := catalogFilterRequest(t, nil, t.Context(), params)
		require.Equal(t, 400, w.Code, w.Body.String())
	}
}

func TestCatalogFiltersHTTPCanceledContext(t *testing.T) {
	_, repo, _ := setupActressTestDB(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, query := range []string{"", "23"} {
		w := catalogFilterRequest(t, repo, ctx, url.Values{"filter": {"has_dmm"}, "q": {query}})
		require.Equal(t, http.StatusInternalServerError, w.Code)
		require.Contains(t, w.Body.String(), "context canceled")
	}
}

// Equal display names are not proof of equal identities. The response must
// describe the currently linked identity without resolving the collision.
func TestListCollisionsExplainsIdenticalIdentityNames(t *testing.T) {
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	candidate := models.Actress{DMMID: 1109243, FirstName: "Nagisa", LastName: "Hazuki", JapaneseName: "葉月なぎさ", Origin: "scrape"}
	require.NoError(t, db.Create(&candidate).Error)
	other := models.Actress{DMMID: 1034095, FirstName: "Nagisa", LastName: "Hazuki", JapaneseName: "葉月渚", Verified: true, Origin: "user"}
	require.NoError(t, db.Create(&other).Error)
	movie := models.Movie{ContentID: "identical-names", ID: "identical-names"}
	require.NoError(t, db.Create(&movie).Error)
	credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: candidate.ID, CreditedName: "Hazuki Nagisa"}
	require.NoError(t, db.Create(&credit).Error)
	collision := models.CreditCollision{CreditID: credit.ID, MovieContentID: movie.ContentID, Field: models.CreditFieldIdentityLink, ReportedValue: "Hazuki Nagisa", CanonicalValue: "Hazuki Nagisa", Status: models.CollisionStatusOpen}
	require.NoError(t, db.Create(&collision).Error)
	repos := db.Repositories()
	router := gin.New()
	root := router.Group("/")
	RegisterRoutes(root, root, NewActressDeps(repos.ContentRepos, repos.TranslationRepos))
	for _, linked := range []models.Actress{candidate, other} {
		require.NoError(t, db.Model(&credit).Update("actress_id", linked.ID).Error)
		response := performRequest(router, http.MethodGet, "/actresses/collisions?movie_id="+movie.ContentID, nil)
		require.Equal(t, http.StatusOK, response.Code)
		var body struct {
			Collisions []struct {
				models.CreditCollision
				CurrentActressID uint            `json:"current_actress_id"`
				CurrentActress   *models.Actress `json:"current_actress"`
			} `json:"collisions"`
		}
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
		require.Len(t, body.Collisions, 1)
		got := body.Collisions[0]
		require.Equal(t, got.ReportedValue, got.CanonicalValue)
		require.Equal(t, models.CollisionStatusOpen, got.Status)
		require.NotNil(t, got.CurrentActress, "identical names need current identity details, not a misleading text-only comparison")
		require.Equal(t, linked.ID, got.CurrentActressID)
		require.Equal(t, linked.ID, got.CurrentActress.ID)
		require.Equal(t, linked.DMMID, got.CurrentActress.DMMID)
		require.Equal(t, linked.JapaneseName, got.CurrentActress.JapaneseName)
		require.Equal(t, linked.FirstName, got.CurrentActress.FirstName)
		require.Equal(t, linked.LastName, got.CurrentActress.LastName)
		require.Equal(t, linked.Verified, got.CurrentActress.Verified)
	}
	require.NoError(t, db.First(&collision, collision.ID).Error)
	require.Equal(t, models.CollisionStatusOpen, collision.Status)
}

// failingActressRepo implements ActressRepositoryInterface with configurable errors.
type failingActressRepo struct {
	database.ActressRepositoryInterface
	createErr            error
	updateErr            error
	findByIDErr          error
	deleteErr            error
	searchErr            error
	countErr             error
	countSearchErr       error
	listSortedErr        error
	searchPagedSortedErr error
	previewMergeErr      error
	mergeErr             error
	findByIDResult       *models.Actress
}

func (r *failingActressRepo) Create(_ context.Context, _ *models.Actress) error {
	if r.createErr != nil {
		return r.createErr
	}
	return nil
}

func (r *failingActressRepo) Update(_ context.Context, _ *models.Actress) error {
	if r.updateErr != nil {
		return r.updateErr
	}
	return nil
}

func (r *failingActressRepo) FindByID(_ context.Context, _ uint) (*models.Actress, error) {
	if r.findByIDErr != nil {
		return nil, r.findByIDErr
	}
	if r.findByIDResult != nil {
		return r.findByIDResult, nil
	}
	return &models.Actress{DMMID: 1, FirstName: "Fallback"}, nil
}

func (r *failingActressRepo) FindByDMMID(_ context.Context, _ int) (*models.Actress, error) {
	return nil, database.ErrNotFound
}

func (r *failingActressRepo) Delete(_ context.Context, _ uint) error {
	if r.deleteErr != nil {
		return r.deleteErr
	}
	return nil
}

func (r *failingActressRepo) Search(_ context.Context, _ string) ([]models.Actress, error) {
	if r.searchErr != nil {
		return nil, r.searchErr
	}
	return nil, nil
}

func (r *failingActressRepo) Count(_ context.Context) (int64, error) {
	if r.countErr != nil {
		return 0, r.countErr
	}
	return 0, nil
}

func (r *failingActressRepo) CountCatalog(_ context.Context, q database.ActressCatalogQuery) (int64, error) {
	if q.Query != "" {
		if r.countSearchErr != nil {
			return 0, r.countSearchErr
		}
		return 0, nil
	}
	if r.countErr != nil {
		return 0, r.countErr
	}
	return 0, nil
}

func (r *failingActressRepo) ListCatalog(_ context.Context, q database.ActressCatalogQuery) ([]models.Actress, error) {
	if q.Query != "" {
		if r.searchPagedSortedErr != nil {
			return nil, r.searchPagedSortedErr
		}
		return nil, nil
	}
	if r.listSortedErr != nil {
		return nil, r.listSortedErr
	}
	return nil, nil
}

func (r *failingActressRepo) PreviewMerge(_ context.Context, _, _ uint) (*database.ActressMergePreview, error) {
	if r.previewMergeErr != nil {
		return nil, r.previewMergeErr
	}
	return &database.ActressMergePreview{
		Target:         models.Actress{ID: 1, FirstName: "Target"},
		Source:         models.Actress{ID: 2, FirstName: "Source"},
		ProposedMerged: models.Actress{ID: 1, FirstName: "Merged"},
	}, nil
}

func (r *failingActressRepo) Merge(_ context.Context, _, _ uint, _ map[string]string) (*database.ActressMergeResult, error) {
	if r.mergeErr != nil {
		return nil, r.mergeErr
	}
	return &database.ActressMergeResult{
		MergedActress: models.Actress{ID: 1, FirstName: "Merged"},
	}, nil
}

func makeDeps(repo *failingActressRepo) ActressDeps {
	return ActressDeps{ContentRepos: database.ContentRepos{ActressRepo: repo}}
}

func TestCreateActress_MalformedJSON(t *testing.T) {
	repo := &failingActressRepo{}
	router := newTestRouter(http.MethodPost, "/actresses", createActress(makeDeps(repo)))

	w := performJSONRequest(router, http.MethodPost, "/actresses", bytes.NewReader([]byte("not json")))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestCreateActress_ValidationError_NegativeDMMID(t *testing.T) {
	repo := &failingActressRepo{}
	router := newTestRouter(http.MethodPost, "/actresses", createActress(makeDeps(repo)))

	body, _ := json.Marshal(map[string]interface{}{
		"dmm_id":     -1,
		"first_name": "Test",
	})
	w := performJSONRequest(router, http.MethodPost, "/actresses", bytes.NewReader(body))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "dmm_id must be greater than or equal to 0")
}

func TestCreateActress_CreateRepoError(t *testing.T) {
	repo := &failingActressRepo{createErr: errors.New("db write failed")}
	router := newTestRouter(http.MethodPost, "/actresses", createActress(makeDeps(repo)))

	body, _ := json.Marshal(map[string]interface{}{
		"dmm_id":     1,
		"first_name": "Test",
	})
	w := performJSONRequest(router, http.MethodPost, "/actresses", bytes.NewReader(body))

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "db write failed")
}

func TestUpdateActress_InvalidID(t *testing.T) {
	repo := &failingActressRepo{}
	router := newTestRouter(http.MethodPut, "/actresses/:id", updateActress(makeDeps(repo)))

	body, _ := json.Marshal(map[string]interface{}{"dmm_id": 1, "first_name": "X"})
	w := performJSONRequest(router, http.MethodPut, "/actresses/abc", bytes.NewReader(body))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "invalid actress id")
}

func TestUpdateActress_FindByIDInternalError(t *testing.T) {
	repo := &failingActressRepo{findByIDErr: errors.New("connection lost")}
	router := newTestRouter(http.MethodPut, "/actresses/:id", updateActress(makeDeps(repo)))

	body, _ := json.Marshal(map[string]interface{}{"dmm_id": 1, "first_name": "X"})
	w := performJSONRequest(router, http.MethodPut, "/actresses/1", bytes.NewReader(body))

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "connection lost")
}

func TestUpdateActress_InvalidJSON(t *testing.T) {
	repo := &failingActressRepo{} // FindByID returns default actress
	router := newTestRouter(http.MethodPut, "/actresses/:id", updateActress(makeDeps(repo)))

	w := performJSONRequest(router, http.MethodPut, "/actresses/1", bytes.NewReader([]byte("{bad")))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestUpdateActress_ValidationError_MissingNames(t *testing.T) {
	repo := &failingActressRepo{}
	router := newTestRouter(http.MethodPut, "/actresses/:id", updateActress(makeDeps(repo)))

	body, _ := json.Marshal(map[string]interface{}{"dmm_id": 0})
	w := performJSONRequest(router, http.MethodPut, "/actresses/1", bytes.NewReader(body))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "either first_name or japanese_name is required")
}

func TestUpdateActress_UpdateRepoError(t *testing.T) {
	repo := &failingActressRepo{updateErr: errors.New("update failed")}
	router := newTestRouter(http.MethodPut, "/actresses/:id", updateActress(makeDeps(repo)))

	body, _ := json.Marshal(map[string]interface{}{"dmm_id": 1, "first_name": "X"})
	w := performJSONRequest(router, http.MethodPut, "/actresses/1", bytes.NewReader(body))

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "update failed")
}

func TestDeleteActress_FindByIDInternalError(t *testing.T) {
	repo := &failingActressRepo{findByIDErr: errors.New("db error")}
	router := newTestRouter(http.MethodDelete, "/actresses/:id", deleteActress(makeDeps(repo)))

	w := performRequest(router, http.MethodDelete, "/actresses/1", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "db error")
}

func TestDeleteActress_DeleteRepoError(t *testing.T) {
	repo := &failingActressRepo{deleteErr: errors.New("delete constraint")}
	router := newTestRouter(http.MethodDelete, "/actresses/:id", deleteActress(makeDeps(repo)))

	w := performRequest(router, http.MethodDelete, "/actresses/1", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "delete constraint")
}

func TestListActresses_ListSortedError(t *testing.T) {
	repo := &failingActressRepo{listSortedErr: errors.New("list fail")}
	router := newTestRouter(http.MethodGet, "/actresses", listActresses(makeDeps(repo)))

	w := performRequest(router, http.MethodGet, "/actresses", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "list fail")
}

func TestListActresses_TranslationErrorBestEffort(t *testing.T) {
	// Use a real DB so that list succeeds with data, but inject a translation repo that errors.
	_, repo, _ := setupActressTestDB(t)
	require.NoError(t, repo.Create(context.Background(), &models.Actress{DMMID: 1, FirstName: "Yui"}))

	// Translation repo that returns an error
	errTransRepo := &failingTransRepo{err: errors.New("translation lookup failed")}

	deps := ActressDeps{
		ContentRepos:     database.ContentRepos{ActressRepo: repo},
		TranslationRepos: database.TranslationRepos{ActressTranslationRepo: errTransRepo},
	}
	router := newTestRouter(http.MethodGet, "/actresses", listActresses(deps))

	w := performRequest(router, http.MethodGet, "/actresses?include_translations=en", nil)

	// Translation errors are best-effort; should still return 200
	assert.Equal(t, http.StatusOK, w.Code)
}

// failingTransRepo implements ActressTranslationRepositoryInterface with a configurable error.
type failingTransRepo struct {
	database.ActressTranslationRepositoryInterface
	err error
}

func (r *failingTransRepo) FindByActressIDsAndLanguage(_ context.Context, _ []uint, _ string) (map[uint][]models.ActressTranslation, error) {
	return nil, r.err
}

func TestSearchActresses_RepoError(t *testing.T) {
	repo := &failingActressRepo{searchErr: errors.New("search fail")}
	router := newTestRouter(http.MethodGet, "/actresses/search", searchActresses(makeDeps(repo)))

	w := performRequest(router, http.MethodGet, "/actresses/search?q=test", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "internal server error")
}

func TestPreviewActressMerge_InvalidJSON(t *testing.T) {
	repo := &failingActressRepo{}
	router := newTestRouter(http.MethodPost, "/actresses/merge/preview", previewActressMerge(makeDeps(repo)))

	w := performJSONRequest(router, http.MethodPost, "/actresses/merge/preview", bytes.NewReader([]byte("not json")))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestPreviewActressMerge_SourceNotFound(t *testing.T) {
	repo := &failingActressRepo{previewMergeErr: database.ErrNotFound}
	router := newTestRouter(http.MethodPost, "/actresses/merge/preview", previewActressMerge(makeDeps(repo)))

	body, _ := json.Marshal(map[string]interface{}{"target_id": 1, "source_id": 999})
	w := performJSONRequest(router, http.MethodPost, "/actresses/merge/preview", bytes.NewReader(body))

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestMergeActresses_InvalidJSON(t *testing.T) {
	repo := &failingActressRepo{}
	router := newTestRouter(http.MethodPost, "/actresses/merge", mergeActresses(makeDeps(repo)))

	w := performJSONRequest(router, http.MethodPost, "/actresses/merge", bytes.NewReader([]byte("not json")))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestMergeActresses_UniqueConstraintError(t *testing.T) {
	repo := &failingActressRepo{mergeErr: database.ErrActressMergeUniqueConstraint}
	router := newTestRouter(http.MethodPost, "/actresses/merge", mergeActresses(makeDeps(repo)))

	body, _ := json.Marshal(map[string]interface{}{
		"target_id":   1,
		"source_id":   2,
		"resolutions": map[string]string{"dmm_id": "source"},
	})
	w := performJSONRequest(router, http.MethodPost, "/actresses/merge", bytes.NewReader(body))

	assert.Equal(t, http.StatusConflict, w.Code)
}

func TestCreditEndpointValidation(t *testing.T) {
	for _, build := range []struct {
		name    string
		handler func(ActressDeps) gin.HandlerFunc
	}{
		{"promote", PromoteCandidate}, {"resolve", ResolveCollision}, {"override", UpdateCreditOverride}, {"suppress", SuppressCredit},
	} {
		t.Run(build.name, func(t *testing.T) {
			for _, tc := range []struct {
				id, body string
				status   int
			}{{"bad", "{}", 400}, {"1", "{", 400}} {
				r := newTestRouter(http.MethodPost, "/:id", build.handler(ActressDeps{}))
				w := httptest.NewRecorder()
				req := httptest.NewRequest("POST", "/"+tc.id, strings.NewReader(tc.body))
				req.Header.Set("Content-Type", "application/json")
				r.ServeHTTP(w, req)
				require.Equal(t, tc.status, w.Code, w.Body.String())
			}
			if build.name != "promote" {
				r := newTestRouter(http.MethodPost, "/:id", build.handler(ActressDeps{}))
				w := performJSONRequest(r, "POST", "/1", strings.NewReader("{}"))
				require.Equal(t, 500, w.Code)
				require.Contains(t, w.Body.String(), "database not configured")
			}
		})
	}
}

func TestCreditEndpointLifecycle(t *testing.T) {
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	repos := db.Repositories()
	deps := NewActressDeps(repos.ContentRepos, repos.TranslationRepos)
	actress := models.Actress{FirstName: "Candidate", LastName: "Name", ThumbURL: "original", Origin: "scrape"}
	require.NoError(t, db.Create(&actress).Error)
	movie := models.Movie{ContentID: "api-credit", ID: "api-credit", Title: "Test"}
	require.NoError(t, db.Create(&movie).Error)
	credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: actress.ID, Origin: "scrape"}
	require.NoError(t, db.Create(&credit).Error)
	collision := models.CreditCollision{MovieContentID: movie.ContentID, CreditID: credit.ID, Field: models.CreditFieldCreditedName, ReportedValue: "Reported", Status: models.CollisionStatusOpen}
	require.NoError(t, db.Create(&collision).Error)
	r := gin.New()
	root := r.Group("/")
	RegisterRoutes(root, root, deps)
	request := func(method, path, body string, status int) string {
		t.Helper()
		w := performJSONRequest(r, method, path, strings.NewReader(body))
		require.Equal(t, status, w.Code, w.Body.String())
		return w.Body.String()
	}
	request("GET", "/actresses/collisions", "", 400)
	require.Contains(t, request("GET", "/actresses/collisions?movie_id=api-credit", "", 200), "Reported")
	request("POST", "/actresses/candidates/999/promote", "{}", 404)
	request("POST", "/actresses/candidates/"+itoa(actress.ID)+"/promote", "{}", 200)
	require.NoError(t, db.First(&actress, actress.ID).Error)
	require.Equal(t, "Candidate", actress.FirstName)
	require.Equal(t, "original", actress.ThumbURL)
	require.NoError(t, db.First(&movie, "content_id = ?", movie.ContentID).Error)
	afterPromotion := movie.RenderGeneration
	request("PUT", "/actresses/"+itoa(actress.ID), `{"first_name":"Candidate","last_name":"Name","thumb_url":"original","aliases":"Matching Evidence"}`, 200)
	require.NoError(t, db.First(&movie, "content_id = ?", movie.ContentID).Error)
	require.Equal(t, afterPromotion, movie.RenderGeneration)
	request("POST", "/actresses/candidates/"+itoa(actress.ID)+"/promote", "{}", 409)
	request("POST", "/actresses/collisions/"+itoa(collision.ID)+"/resolve", `{"resolution":"invalid"}`, 400)
	for _, action := range []string{"override", "suppress"} {
		request("POST", "/actresses/credits/999/"+action, "{}", 404)
	}
	request("POST", "/actresses/credits/"+itoa(credit.ID)+"/override", `{"override_name":"Per movie","user_override":true}`, 200)
	require.NoError(t, db.First(&credit, credit.ID).Error)
	require.True(t, credit.UserOverride)
	require.Equal(t, "Per movie", credit.OverrideName)
	require.NoError(t, db.First(&movie, "content_id = ?", movie.ContentID).Error)
	afterOverride := movie.RenderGeneration
	request("POST", "/actresses/credits/"+itoa(credit.ID)+"/override", `{"override_name":"Per movie","user_override":true}`, 200)
	require.NoError(t, db.First(&movie, "content_id = ?", movie.ContentID).Error)
	require.Equal(t, afterOverride, movie.RenderGeneration)
	request("POST", "/actresses/credits/"+itoa(credit.ID)+"/suppress", `{"suppressed":true}`, 200)
	require.NoError(t, db.First(&credit, credit.ID).Error)
	require.True(t, credit.Suppressed)
	request("POST", "/actresses/collisions/"+itoa(collision.ID)+"/resolve", `{"resolution":"keep_identity"}`, 409)
	require.NoError(t, db.Close())
	request("GET", "/actresses/candidates", "", 500)
	request("GET", "/actresses/collisions?movie_id=api-credit", "", 500)
	request("POST", "/actresses/credits/"+itoa(credit.ID)+"/override", "{}", 500)
	request("POST", "/actresses/credits/"+itoa(credit.ID)+"/suppress", "{}", 500)
}

type crudFailureRepository struct {
	database.ActressRepositoryInterface
	record    models.Actress
	lookupErr error
	dmmErr    error
	updates   int
	chunks    [][]models.Actress
	listCalls int
	failList  int
}

func (r *crudFailureRepository) FindByID(context.Context, uint) (*models.Actress, error) {
	if r.lookupErr != nil {
		return nil, r.lookupErr
	}
	copy := r.record
	return &copy, nil
}

func (r *crudFailureRepository) FindByDMMID(context.Context, int) (*models.Actress, error) {
	return nil, r.dmmErr
}

func (r *crudFailureRepository) Update(_ context.Context, a *models.Actress) error {
	r.updates++
	r.record = *a
	return nil
}

func (r *crudFailureRepository) List(_ context.Context, limit, offset int) ([]models.Actress, error) {
	r.listCalls++
	if r.listCalls == r.failList {
		return nil, errors.New("stream repository unavailable")
	}
	if r.listCalls > len(r.chunks) {
		return nil, nil
	}
	return r.chunks[r.listCalls-1], nil
}

func crudFailureDeps(repo database.ActressRepositoryInterface) ActressDeps {
	return ActressDeps{ContentRepos: database.ContentRepos{ActressRepo: repo}}
}

func TestGetActressRepositoryFailure(t *testing.T) {
	repo := &crudFailureRepository{lookupErr: errors.New("lookup unavailable")}
	router := newTestRouter(http.MethodGet, "/actresses/:id", getActress(crudFailureDeps(repo)))
	rec := performRequest(router, http.MethodGet, "/actresses/1", nil)
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.Contains(t, rec.Body.String(), "lookup unavailable")
}

func TestUpdateActressDMMFailurePreservesStoredRecord(t *testing.T) {
	original := models.Actress{ID: 1, DMMID: 10, FirstName: "Original"}
	repo := &crudFailureRepository{record: original, dmmErr: errors.New("DMM lookup unavailable")}
	router := newTestRouter(http.MethodPut, "/actresses/:id", updateActress(crudFailureDeps(repo)))
	rec := performJSONRequest(router, http.MethodPut, "/actresses/1", strings.NewReader(`{"first_name":"Changed","dmm_id":20}`))
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.Contains(t, rec.Body.String(), "DMM lookup unavailable")
	require.Zero(t, repo.updates)
	require.Equal(t, original, repo.record)
}

func TestUpdateActressDuplicateDMMPreservesBothRecords(t *testing.T) {
	repo := newMockActressRepo(t)
	first := models.Actress{DMMID: 10, FirstName: "Original"}
	second := models.Actress{DMMID: 20, FirstName: "Other"}
	require.NoError(t, repo.Create(t.Context(), &first))
	require.NoError(t, repo.Create(t.Context(), &second))
	router := newTestRouter(http.MethodPut, "/actresses/:id", updateActress(crudFailureDeps(repo)))
	rec := performJSONRequest(router, http.MethodPut, "/actresses/"+strconv.FormatUint(uint64(first.ID), 10), strings.NewReader(`{"first_name":"Changed","dmm_id":20}`))
	require.Equal(t, http.StatusConflict, rec.Code)
	require.Contains(t, rec.Body.String(), "already used")
	stored, err := repo.FindByID(t.Context(), first.ID)
	require.NoError(t, err)
	require.Equal(t, first.FirstName, stored.FirstName)
	require.Equal(t, first.DMMID, stored.DMMID)
	other, err := repo.FindByID(t.Context(), second.ID)
	require.NoError(t, err)
	require.Equal(t, second.FirstName, other.FirstName)
	require.Equal(t, second.DMMID, other.DMMID)
}

type disconnectedExportWriter struct {
	*httptest.ResponseRecorder
	failAt int
	calls  int
}

func (w *disconnectedExportWriter) Write(p []byte) (int, error) {
	w.calls++
	if w.calls >= w.failAt {
		return 0, errors.New("client disconnected")
	}
	return w.ResponseRecorder.Write(p)
}

func TestExportActressesStopsAfterWriterFailure(t *testing.T) {
	records := []models.Actress{{ID: 1, FirstName: "First"}, {ID: 2, FirstName: "Second"}}
	first, _ := json.Marshal(records[0])
	second, _ := json.Marshal(records[1])
	for _, tc := range []struct {
		name              string
		failAt, listCalls int
		prefix            string
	}{
		{"opening bracket", 1, 1, ""},
		{"first encoded record", 2, 1, "["},
		{"separator", 3, 1, "[" + string(first) + "\n"},
		{"closing bracket", 5, 2, "[" + string(first) + "\n," + string(second) + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &crudFailureRepository{chunks: [][]models.Actress{records}}
			w := &disconnectedExportWriter{ResponseRecorder: httptest.NewRecorder(), failAt: tc.failAt}
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodGet, "/actresses/export", nil)
			exportActresses(crudFailureDeps(repo))(c)
			require.Equal(t, tc.failAt, w.calls, "streaming must stop at first failed write")
			require.Equal(t, tc.listCalls, repo.listCalls)
			require.Equal(t, tc.prefix, w.Body.String())
			require.False(t, json.Valid(w.Body.Bytes()), "a disconnected export must not masquerade as a complete JSON array")
		})
	}
}

func TestExportActressesStopsOnRepositoryFailure(t *testing.T) {
	for _, afterRecord := range []bool{false, true} {
		name := "before first record"
		failAt := 1
		var chunks [][]models.Actress
		if afterRecord {
			name = "after first record"
			failAt = 2
			chunks = [][]models.Actress{{{ID: 1, FirstName: "First"}}}
		}
		t.Run(name, func(t *testing.T) {
			repo := &crudFailureRepository{chunks: chunks, failList: failAt}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodGet, "/actresses/export", nil)
			exportActresses(crudFailureDeps(repo))(c)
			require.Equal(t, failAt, repo.listCalls)
			if afterRecord {
				require.False(t, json.Valid(rec.Body.Bytes()), "interrupted stream cannot be reported as complete")
				require.True(t, strings.HasPrefix(rec.Body.String(), "["))
				require.Contains(t, rec.Body.String(), "First")
			} else {
				require.Equal(t, http.StatusInternalServerError, rec.Code)
				require.True(t, json.Valid(rec.Body.Bytes()), "initial failure must return valid JSON error")
				require.False(t, strings.HasPrefix(rec.Body.String(), "["))
			}
		})
	}
}

// setupActressTestDB creates an in-memory DB with migrations for full handler tests.
func setupActressTestDB(t *testing.T) (*database.DB, database.ActressRepositoryInterface, database.ActressTranslationRepositoryInterface) {
	t.Helper()
	cfg := &config.Config{
		Database: config.DatabaseConfig{Type: "sqlite", DSN: ":memory:"},
		Logging:  config.LoggingConfig{Level: "error"},
	}
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	t.Cleanup(func() { _ = db.Close() })

	repos := db.Repositories()
	return db, repos.ActressRepo, repos.ActressTranslationRepo
}

func TestListActresses_WithTranslations(t *testing.T) {
	_, repo, transRepo := setupActressTestDB(t)

	actress := &models.Actress{DMMID: 1, FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣"}
	require.NoError(t, repo.Create(context.Background(), actress))

	require.NoError(t, transRepo.Upsert(context.Background(), &models.ActressTranslation{
		ActressID: actress.ID,
		Language:  "en",
		FirstName: "Yui EN",
		LastName:  "Hatano EN",
	}))

	deps := ActressDeps{
		ContentRepos:     database.ContentRepos{ActressRepo: repo},
		TranslationRepos: database.TranslationRepos{ActressTranslationRepo: transRepo},
	}
	router := newTestRouter(http.MethodGet, "/actresses", listActresses(deps))

	w := performRequest(router, http.MethodGet, "/actresses?include_translations=en&limit=10", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp actressesResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Actresses, 1)
	assert.Len(t, resp.Actresses[0].Translations, 1)
	assert.Equal(t, "Yui EN", resp.Actresses[0].Translations[0].FirstName)
}

func TestListActresses_TranslationRepoNil(t *testing.T) {
	_, repo, _ := setupActressTestDB(t)

	require.NoError(t, repo.Create(context.Background(), &models.Actress{DMMID: 1, FirstName: "Yui"}))

	// No translation repo configured
	deps := ActressDeps{ContentRepos: database.ContentRepos{ActressRepo: repo}}
	router := newTestRouter(http.MethodGet, "/actresses", listActresses(deps))

	w := performRequest(router, http.MethodGet, "/actresses?include_translations=en&limit=10", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp actressesResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Actresses, 1)
	assert.Empty(t, resp.Actresses[0].Translations, "No translations when repo is nil")
}

func TestGetActress_NotFound(t *testing.T) {
	_, repo, _ := setupActressTestDB(t)

	deps := ActressDeps{ContentRepos: database.ContentRepos{ActressRepo: repo}}
	router := newTestRouter(http.MethodGet, "/actresses/:id", getActress(deps))

	w := performRequest(router, http.MethodGet, "/actresses/99999", nil)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestGetActress_InvalidID(t *testing.T) {
	_, repo, _ := setupActressTestDB(t)

	deps := ActressDeps{ContentRepos: database.ContentRepos{ActressRepo: repo}}
	router := newTestRouter(http.MethodGet, "/actresses/:id", getActress(deps))

	w := performRequest(router, http.MethodGet, "/actresses/abc", nil)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestGetActress_TranslationBestEffort(t *testing.T) {
	_, repo, _ := setupActressTestDB(t)

	actress := &models.Actress{DMMID: 1, FirstName: "Yui"}
	require.NoError(t, repo.Create(context.Background(), actress))

	// No translation repo configured — should still succeed
	deps := ActressDeps{ContentRepos: database.ContentRepos{ActressRepo: repo}}
	router := newTestRouter(http.MethodGet, "/actresses/:id", getActress(deps))

	w := performRequest(router, http.MethodGet, "/actresses/"+toString(actress.ID)+"?include_translations=en", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var fetched models.Actress
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &fetched))
	assert.Empty(t, fetched.Translations, "No translations when repo is nil")
}

func TestCreateActress_Handler(t *testing.T) {
	_, repo, _ := setupActressTestDB(t)

	deps := ActressDeps{ContentRepos: database.ContentRepos{ActressRepo: repo}}
	router := newTestRouter(http.MethodPost, "/actresses", createActress(deps))

	payload := map[string]interface{}{
		"dmm_id":        100,
		"first_name":    "Test",
		"last_name":     "models.Actress",
		"japanese_name": "テスト",
		"thumb_url":     "https://example.com/img.jpg",
		"aliases":       "Alias1",
	}
	body, err := json.Marshal(payload)
	require.NoError(t, err)

	w := performJSONRequest(router, http.MethodPost, "/actresses", bytes.NewReader(body))

	assert.Equal(t, http.StatusCreated, w.Code)

	var created models.Actress
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	assert.Equal(t, "Test", created.FirstName)
	assert.Equal(t, "テスト", created.JapaneseName)
	assert.NotZero(t, created.ID)
	assert.True(t, created.Verified)
	assert.Equal(t, database.ActressOriginUser, created.Origin)
}

func TestHTTPImportLegacyOverrideRequestOnly(t *testing.T) {
	repo := newMockActressRepo(t)
	deps := ActressDeps{ContentRepos: database.ContentRepos{ActressRepo: repo}}
	router := gin.New()
	router.POST("/import", importActresses(deps))
	router.PUT("/actresses/:id", updateActress(deps))
	legacy := models.Actress{DMMID: 9732, FirstName: "Legacy", LastName: "Keep", ThumbURL: "keep.jpg", Origin: database.ActressOriginImport, Verified: true}
	require.NoError(t, repo.GetDB().Create(&legacy).Error)
	call := func(method, path, body string, status int) importSummaryResponse {
		response := performJSONRequest(router, method, path, bytes.NewBufferString(body))
		require.Equal(t, status, response.Code, response.Body.String())
		var result importSummaryResponse
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
		return result
	}
	// Forged provenance fields cannot opt in an upgraded row; aliases still replace.
	result := call("POST", "/import", `{"overwrite_names":true,"actresses":[{"dmm_id":9732,"first_name":"Forbidden","aliases":"Replacement","managed":true,"import_names_managed":true,"origin":"import"}]}`, 200)
	require.Equal(t, 1, result.Updated)
	got, err := repo.FindByID(t.Context(), legacy.ID)
	require.NoError(t, err)
	require.Equal(t, "Legacy", got.FirstName)
	require.Equal(t, "Replacement", got.Aliases)
	result = call("POST", "/import", `{"overwrite_names":true,"overwrite_legacy_names":true,"actresses":[{"dmm_id":9732,"first_name":"Allowed","aliases":"Replacement"}]}`, 200)
	require.Equal(t, 1, result.Updated)
	got, err = repo.FindByID(t.Context(), legacy.ID)
	require.NoError(t, err)
	require.Equal(t, "Allowed", got.FirstName)
	require.Equal(t, "Keep", got.LastName)
	require.Equal(t, "keep.jpg", got.ThumbURL)
	result = call("POST", "/import", `{"overwrite_names":true,"actresses":[{"dmm_id":9732,"last_name":"Forbidden","aliases":"Replacement"}]}`, 200)
	require.Equal(t, 1, result.Protected)
	call("PUT", fmt.Sprintf("/actresses/%d", legacy.ID), `{"dmm_id":9732,"first_name":"Manual","last_name":"Keep","thumb_url":"keep.jpg","aliases":"Replacement"}`, 200)
	result = call("POST", "/import", `{"overwrite_names":true,"overwrite_legacy_names":true,"actresses":[{"dmm_id":9732,"first_name":"Forbidden","aliases":"Replacement"}]}`, 200)
	require.Equal(t, 1, result.Protected)
	got, err = repo.FindByID(t.Context(), legacy.ID)
	require.NoError(t, err)
	require.Equal(t, "Manual", got.FirstName)
	require.Equal(t, database.ActressOriginUser, got.Origin)
	call("POST", "/import", `{"overwrite_legacy_names":true,"actresses":[{"dmm_id":98765,"first_name":"Must not create"}]}`, http.StatusBadRequest)
	_, err = repo.FindByDMMID(t.Context(), 98765)
	require.Error(t, err)
}

func newMockActressRepo(t *testing.T) *database.ActressRepository {
	return testkit.NewMockActressRepo(t)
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
