package actress

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
)

func TestResolveCollisionKeepIdentity(t *testing.T) {
	db, _ := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	defer func() { _ = db.Close() }()
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	repos := db.Repositories()

	require.NoError(t, repos.ActressRepo.Create(t.Context(), &models.Actress{
		DMMID: 42, JapaneseName: "正規アイドル", Verified: true, Origin: "user",
	}))
	movie := &models.Movie{ContentID: "mov-1", ID: "mov-1", Credits: []models.MovieCredit{{
		CreditedName: "まったく違う名前", Source: "dmm", Origin: "scrape",
		Scraped: models.Actress{DMMID: 42},
	}}}
	movie.Credits[0].MovieContentID = "mov-1"
	_, err := repos.MovieRepo.UpsertWithTranslations(t.Context(), movie, nil, nil)
	require.NoError(t, err)

	open, err := repos.CreditCollisionRepo.ListOpenByMovie(t.Context(), "mov-1")
	require.NoError(t, err)
	require.Len(t, open, 1)

	deps := NewActressDeps(repos.ContentRepos, repos.TranslationRepos)
	r := gin.New()
	group := r.Group("/")
	RegisterRoutes(group, group, deps)

	body, _ := json.Marshal(map[string]string{"resolution": "keep_identity"})
	w := performJSONRequest(r, http.MethodPost, "/actresses/collisions/"+itoa(uint(open[0].ID))+"/resolve", bytes.NewReader(body))
	require.Equal(t, http.StatusOK, w.Code)

	var resp struct {
		RemainingOpen int `json:"remaining_open"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, 0, resp.RemainingOpen)

	stillOpen, err := repos.CreditCollisionRepo.HasOpenForMovie(t.Context(), "mov-1")
	require.NoError(t, err)
	assert.False(t, stillOpen)
}

func itoa(v uint) string {
	if v == 0 {
		return "0"
	}
	digits := ""
	for v > 0 {
		digits = string(rune('0'+v%10)) + digits
		v /= 10
	}
	return digits
}

func TestCollisionEndpointsExposeAndEnforceAllowedResolutions(t *testing.T) {
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	repos := db.Repositories()
	candidate := models.Actress{FirstName: "Candidate", LastName: "Identity", Verified: false, Origin: "scrape"}
	require.NoError(t, db.Create(&candidate).Error)
	movie := models.Movie{ContentID: "allowed-actions", ID: "allowed-actions"}
	require.NoError(t, db.Create(&movie).Error)
	credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: candidate.ID, CreditedName: "Identity Candidate"}
	require.NoError(t, db.Create(&credit).Error)
	collision := models.CreditCollision{CreditID: credit.ID, MovieContentID: movie.ContentID, Field: models.CreditFieldIdentityLink, ReportedValue: "Identity Candidate", CanonicalValue: "Identity Candidate", Status: models.CollisionStatusOpen}
	require.NoError(t, db.Create(&collision).Error)

	deps := NewActressDeps(repos.ContentRepos, repos.TranslationRepos)
	router := gin.New()
	root := router.Group("/")
	RegisterRoutes(root, root, deps)

	list := performRequest(router, http.MethodGet, "/actresses/collisions?movie_id=allowed-actions", nil)
	require.Equal(t, http.StatusOK, list.Code)
	var response struct {
		Collisions []struct {
			ID               uint     `json:"id"`
			Allowed          []string `json:"allowed_resolutions"`
			CurrentActressID uint     `json:"current_actress_id"`
		} `json:"collisions"`
	}
	require.NoError(t, json.Unmarshal(list.Body.Bytes(), &response))
	require.Len(t, response.Collisions, 1)
	require.ElementsMatch(t, []string{models.CollisionResolutionAdoptCanonical, models.CollisionResolutionReassign}, response.Collisions[0].Allowed)
	require.Equal(t, candidate.ID, response.Collisions[0].CurrentActressID)

	body, err := json.Marshal(map[string]string{"resolution": models.CollisionResolutionKeepIdentity})
	require.NoError(t, err)
	rejected := performJSONRequest(router, http.MethodPost, "/actresses/collisions/"+itoa(collision.ID)+"/resolve", bytes.NewReader(body))
	require.Equal(t, http.StatusBadRequest, rejected.Code)
	require.NoError(t, db.First(&collision, collision.ID).Error)
	require.Equal(t, models.CollisionStatusOpen, collision.Status)
}

func TestListCollisionsResolutionPolicyFailures(t *testing.T) {
	t.Run("database dependency missing", func(t *testing.T) {
		db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
		repos := db.Repositories()
		deps := NewActressDeps(repos.ContentRepos, repos.TranslationRepos)
		deps.DB = nil
		router := gin.New()
		root := router.Group("/")
		RegisterRoutes(root, root, deps)
		response := performRequest(router, http.MethodGet, "/actresses/collisions?movie_id=missing-db", nil)
		require.Equal(t, http.StatusInternalServerError, response.Code)
		require.Contains(t, response.Body.String(), databaseNotConfiguredError)
	})

	t.Run("orphaned collision credit", func(t *testing.T) {
		db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
		repos := db.Repositories()
		orphan := models.CreditCollision{CreditID: 999, MovieContentID: "orphan-policy", Field: models.CreditFieldCreditedName, Status: models.CollisionStatusOpen}
		require.NoError(t, db.Create(&orphan).Error)
		deps := NewActressDeps(repos.ContentRepos, repos.TranslationRepos)
		router := gin.New()
		root := router.Group("/")
		RegisterRoutes(root, root, deps)
		response := performRequest(router, http.MethodGet, "/actresses/collisions?movie_id=orphan-policy", nil)
		require.Equal(t, http.StatusInternalServerError, response.Code)
		require.Contains(t, response.Body.String(), "load collision credit 999")
	})
}

func TestResolveCollisionAdoptAliasOwnershipConflictReturns409(t *testing.T) {
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	repos := db.Repositories()
	ownerA := models.Actress{JapaneseName: "Owner A", Verified: true, Origin: database.ActressOriginUser}
	ownerB := models.Actress{JapaneseName: "Owner B", Verified: true, Origin: database.ActressOriginUser}
	require.NoError(t, db.Create(&ownerA).Error)
	require.NoError(t, db.Create(&ownerB).Error)
	require.NoError(t, repos.ActressAliasRepo.Create(t.Context(), &models.ActressAlias{AliasName: "Stage Name", CanonicalName: ownerA.JapaneseName}))
	movie := models.Movie{ContentID: "alias-owner-conflict", ID: "alias-owner-conflict", RenderGeneration: 9}
	require.NoError(t, db.Create(&movie).Error)
	credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: ownerB.ID, CreditedName: "Ｓｔａｇｅ　Ｎａｍｅ"}
	require.NoError(t, db.Create(&credit).Error)
	collision := models.CreditCollision{CreditID: credit.ID, MovieContentID: movie.ContentID, Field: models.CreditFieldCreditedName, ReportedValue: credit.CreditedName, CanonicalValue: ownerB.JapaneseName, Status: models.CollisionStatusOpen}
	require.NoError(t, db.Create(&collision).Error)

	router := gin.New()
	root := router.Group("/")
	RegisterRoutes(root, root, NewActressDeps(repos.ContentRepos, repos.TranslationRepos))
	body, err := json.Marshal(map[string]string{"resolution": models.CollisionResolutionAdoptAlias})
	require.NoError(t, err)
	response := performJSONRequest(router, http.MethodPost, "/actresses/collisions/"+itoa(collision.ID)+"/resolve", bytes.NewReader(body))
	require.Equal(t, http.StatusConflict, response.Code, response.Body.String())

	found, err := repos.ActressAliasRepo.FindByAliasName(t.Context(), "stage name")
	require.NoError(t, err)
	require.Equal(t, ownerA.JapaneseName, found.CanonicalName)
	require.NoError(t, db.First(&collision, collision.ID).Error)
	require.Equal(t, models.CollisionStatusOpen, collision.Status)
	require.NoError(t, db.First(&movie, "content_id = ?", movie.ContentID).Error)
	require.EqualValues(t, 9, movie.RenderGeneration)
}

func candidateDismissalEnv(t *testing.T) (*database.DB, *gin.Engine) {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	repos := db.Repositories()
	router := gin.New()
	v1 := router.Group("/api/v1")
	RegisterRoutes(v1, v1, NewActressDeps(repos.ContentRepos, repos.TranslationRepos))
	return db, router
}

func candidateRequest(router http.Handler, method, path string) *httptest.ResponseRecorder {
	response := performRequest(router, method, "/api/v1/actresses/"+path, nil)
	return response
}

func TestCandidateDismissalRoutesAndPagination(t *testing.T) {
	db, router := candidateDismissalEnv(t)
	timestamp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	candidates := []models.Actress{
		{FirstName: "First", Origin: database.ActressOriginScrape, UpdatedAt: timestamp},
		{FirstName: "Second", Origin: database.ActressOriginScrape, UpdatedAt: timestamp},
		{FirstName: "Third", Origin: database.ActressOriginScrape, UpdatedAt: timestamp},
		{FirstName: "Verified", Verified: true, Origin: database.ActressOriginUser, UpdatedAt: timestamp},
	}
	require.NoError(t, db.Create(&candidates).Error)
	for _, candidate := range candidates[:2] {
		for range 2 {
			response := candidateRequest(router, http.MethodPost, "candidates/"+itoa(candidate.ID)+"/dismiss")
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			require.JSONEq(t, `{"ok":true}`, response.Body.String())
		}
	}
	for _, tc := range []struct {
		query string
		total int64
		id    uint
	}{
		{"", 1, candidates[2].ID},
		{"?dismissed=false", 1, candidates[2].ID},
		{"?dismissed=true&limit=1&offset=0", 2, candidates[0].ID},
		{"?dismissed=true&limit=1&offset=1", 2, candidates[1].ID},
	} {
		response := candidateRequest(router, http.MethodGet, "candidates"+tc.query)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var result candidateListResponse
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
		require.Equal(t, tc.total, result.Total)
		require.Len(t, result.Candidates, 1)
		require.Equal(t, tc.id, result.Candidates[0].ID)
	}
	response := candidateRequest(router, http.MethodGet, "candidates?dismissed=true&limit=1&offset=2")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var result candidateListResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
	require.Equal(t, int64(2), result.Total)
	require.Empty(t, result.Candidates)
	response = candidateRequest(router, http.MethodPost, "candidates/"+itoa(candidates[0].ID)+"/promote")
	require.Equal(t, http.StatusConflict, response.Code, response.Body.String())
	for range 2 {
		response = candidateRequest(router, http.MethodPost, "candidates/"+itoa(candidates[0].ID)+"/restore")
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	}
	response = candidateRequest(router, http.MethodPost, "candidates/"+itoa(candidates[0].ID)+"/promote")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	response = candidateRequest(router, http.MethodGet, "candidates?dismissed=true")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
	require.Equal(t, int64(1), result.Total)
	require.Len(t, result.Candidates, 1)
	require.Equal(t, candidates[1].ID, result.Candidates[0].ID)
}

func TestCandidateDismissalRouteValidation(t *testing.T) {
	db, router := candidateDismissalEnv(t)
	verified := models.Actress{FirstName: "Verified", Verified: true}
	require.NoError(t, db.Create(&verified).Error)
	for _, action := range []string{"dismiss", "restore"} {
		const invalidID = `{"error":"invalid candidate id"}`
		for _, tc := range []struct {
			id   string
			code int
			body string
		}{
			{"0", http.StatusBadRequest, invalidID},
			{"-1", http.StatusBadRequest, invalidID},
			{"abc", http.StatusBadRequest, invalidID},
			{"18446744073709551616", http.StatusBadRequest, invalidID},
			{"99999", http.StatusNotFound, `{"error":"candidate not found"}`},
			{itoa(verified.ID), http.StatusConflict, `{"error":"identity is already verified"}`},
		} {
			response := candidateRequest(router, http.MethodPost, "candidates/"+tc.id+"/"+action)
			require.Equal(t, tc.code, response.Code, response.Body.String())
			require.JSONEq(t, tc.body, response.Body.String())
		}
	}
	for _, query := range []string{"?dismissed=oops", "?dismissed="} {
		response := candidateRequest(router, http.MethodGet, "candidates"+query)
		require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	}
}

func TestCandidateDismissalRoutesMissingDatabase(t *testing.T) {
	router := newTestRouter(http.MethodGet, "/api/v1/actresses/candidates", ListCandidates(ActressDeps{}))
	response := candidateRequest(router, http.MethodGet, "candidates?dismissed=true")
	require.Equal(t, http.StatusInternalServerError, response.Code, response.Body.String())
	router.POST("/api/v1/actresses/candidates/:id/dismiss", DismissCandidate(ActressDeps{}))
	router.POST("/api/v1/actresses/candidates/:id/restore", RestoreCandidate(ActressDeps{}))
	for _, action := range []string{"dismiss", "restore"} {
		response := candidateRequest(router, http.MethodPost, "candidates/1/"+action)
		require.Equal(t, http.StatusInternalServerError, response.Code, response.Body.String())
	}
}

func TestMergeSourceCanonicalReplacesStaleTargetTranslationForPublicGet(t *testing.T) {
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	repos := db.Repositories()
	target := models.Actress{FirstName: "Target", LastName: "Person", Verified: true, Origin: database.ActressOriginUser}
	source := models.Actress{FirstName: "Source", LastName: "Person", Verified: true, Origin: database.ActressOriginUser}
	require.NoError(t, db.Create(&target).Error)
	require.NoError(t, db.Create(&source).Error)
	targetTranslation := models.ActressTranslation{ActressID: target.ID, Language: "en", DisplayName: "Stale Target Translation", SourceName: target.FullName()}
	sourceTranslation := models.ActressTranslation{ActressID: source.ID, Language: "en", DisplayName: "Fresh Source Translation", SourceName: source.FullName()}
	require.NoError(t, db.Create(&targetTranslation).Error)
	require.NoError(t, db.Create(&sourceTranslation).Error)

	returned := mergeAndGetActressWithTranslations(t, repos, target.ID, source.ID, map[string]string{"first_name": "source", "last_name": "source"})
	require.Len(t, returned.Translations, 1)
	require.Equal(t, sourceTranslation.ID, returned.Translations[0].ID)
	require.Equal(t, "Fresh Source Translation", returned.Translations[0].DisplayName)

	var rows []models.ActressTranslation
	require.NoError(t, db.Order("id").Find(&rows).Error)
	require.Len(t, rows, 1)
	require.Equal(t, sourceTranslation.ID, rows[0].ID)
	require.Equal(t, target.ID, rows[0].ActressID)
}

func TestMergeSourceCanonicalDeletesTargetOnlyStaleTranslationForPublicGet(t *testing.T) {
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	repos := db.Repositories()
	target := models.Actress{FirstName: "Target", LastName: "Person", Verified: true, Origin: database.ActressOriginUser}
	source := models.Actress{FirstName: "Source", LastName: "Person", Verified: true, Origin: database.ActressOriginUser}
	require.NoError(t, db.Create(&target).Error)
	require.NoError(t, db.Create(&source).Error)
	targetTranslation := models.ActressTranslation{ActressID: target.ID, Language: "en", DisplayName: "Stale Target Translation", SourceName: target.FullName()}
	require.NoError(t, db.Create(&targetTranslation).Error)

	returned := mergeAndGetActressWithTranslations(t, repos, target.ID, source.ID, map[string]string{"first_name": "source", "last_name": "source"})
	require.Empty(t, returned.Translations)
	var rows int64
	require.NoError(t, db.Model(&models.ActressTranslation{}).Count(&rows).Error)
	require.Zero(t, rows)
}

func mergeAndGetActressWithTranslations(t *testing.T, repos database.Repositories, targetID, sourceID uint, resolutions map[string]string) models.Actress {
	t.Helper()
	router := gin.New()
	v1 := router.Group("/api/v1")
	RegisterRoutes(v1, v1, NewActressDeps(repos.ContentRepos, repos.TranslationRepos))
	mergeBody, err := json.Marshal(map[string]any{"target_id": targetID, "source_id": sourceID, "resolutions": resolutions})
	require.NoError(t, err)
	mergeResponse := performJSONRequest(router, http.MethodPost, "/api/v1/actresses/merge", bytes.NewReader(mergeBody))
	require.Equal(t, http.StatusOK, mergeResponse.Code, mergeResponse.Body.String())

	getResponse := performRequest(router, http.MethodGet, "/api/v1/actresses/"+itoa(targetID)+"?include_translations=en", nil)
	require.Equal(t, http.StatusOK, getResponse.Code, getResponse.Body.String())
	var returned models.Actress
	require.NoError(t, json.Unmarshal(getResponse.Body.Bytes(), &returned))
	return returned
}

func TestPromoteCandidateErrorStatusMapping(t *testing.T) {
	tests := []struct {
		name     string
		setup    func(*mocks.MockActressRepositoryInterface)
		wantCode int
	}{
		{name: "missing", setup: func(repo *mocks.MockActressRepositoryInterface) {
			repo.EXPECT().FindByID(mock.Anything, uint(1)).Return(nil, database.ErrNotFound)
		}, wantCode: http.StatusNotFound},
		{name: "lookup database error", setup: func(repo *mocks.MockActressRepositoryInterface) {
			repo.EXPECT().FindByID(mock.Anything, uint(1)).Return(nil, errors.New("lookup failed"))
		}, wantCode: http.StatusInternalServerError},
		{name: "repository validation", setup: func(repo *mocks.MockActressRepositoryInterface) {
			repo.EXPECT().FindByID(mock.Anything, uint(1)).Return(&models.Actress{ID: 1, FirstName: "Valid"}, nil)
			repo.EXPECT().PromoteCandidate(mock.Anything, uint(1), "Valid", "", "", "").Return(database.ErrInvalidLookup)
		}, wantCode: http.StatusBadRequest},
		{name: "already verified race", setup: func(repo *mocks.MockActressRepositoryInterface) {
			repo.EXPECT().FindByID(mock.Anything, uint(1)).Return(&models.Actress{ID: 1, FirstName: "Valid"}, nil)
			repo.EXPECT().PromoteCandidate(mock.Anything, uint(1), "Valid", "", "", "").Return(database.ErrCandidateAlreadyVerified)
		}, wantCode: http.StatusConflict},
		{name: "promotion database error", setup: func(repo *mocks.MockActressRepositoryInterface) {
			repo.EXPECT().FindByID(mock.Anything, uint(1)).Return(&models.Actress{ID: 1, FirstName: "Valid"}, nil)
			repo.EXPECT().PromoteCandidate(mock.Anything, uint(1), "Valid", "", "", "").Return(errors.New("promotion failed"))
		}, wantCode: http.StatusInternalServerError},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			repo := mocks.NewMockActressRepositoryInterface(t)
			test.setup(repo)
			router := newTestRouter(http.MethodPost, "/candidates/:id/promote", PromoteCandidate(ActressDeps{ContentRepos: database.ContentRepos{ActressRepo: repo}}))
			response := performRequest(router, http.MethodPost, "/candidates/1/promote", nil)
			require.Equal(t, test.wantCode, response.Code, response.Body.String())
		})
	}
}

func TestPromoteCandidateNormalizesResolvedCanonicalFields(t *testing.T) {
	tests := []struct {
		name      string
		candidate models.Actress
		body      string
		wantCode  int
		wantFirst string
		wantLast  string
		wantJP    string
		wantThumb string
	}{
		{name: "present whitespace clears all fields and rejects missing canonical name", candidate: models.Actress{FirstName: "Scraped", LastName: "Person", JapaneseName: "候補", ThumbURL: "https://example.test/scraped.jpg"}, body: `{"first_name":" ","last_name":"\t","japanese_name":"  ","thumb_url":"\n"}`, wantCode: http.StatusBadRequest},
		{name: "omitted fields keep scraped values", candidate: models.Actress{FirstName: "Scraped", LastName: "Person", JapaneseName: "候補", ThumbURL: "https://example.test/scraped.jpg"}, body: `{"first_name":"  Override  "}`, wantCode: http.StatusOK, wantFirst: "Override", wantLast: "Person", wantJP: "候補", wantThumb: "https://example.test/scraped.jpg"},
		{name: "present empty optional fields clear", candidate: models.Actress{FirstName: "Scraped", LastName: "Person", JapaneseName: "候補", ThumbURL: "https://example.test/scraped.jpg"}, body: `{"last_name":"","japanese_name":"","thumb_url":""}`, wantCode: http.StatusOK, wantFirst: "Scraped"},
		{name: "present empty first clears while omitted japanese remains", candidate: models.Actress{FirstName: "Scraped", LastName: "Person", JapaneseName: "候補", ThumbURL: "https://example.test/scraped.jpg"}, body: `{"first_name":""}`, wantCode: http.StatusOK, wantLast: "Person", wantJP: "候補", wantThumb: "https://example.test/scraped.jpg"},
		{name: "present empty first rejects when japanese is empty", candidate: models.Actress{FirstName: "Scraped", LastName: "Person", ThumbURL: "https://example.test/scraped.jpg"}, body: `{"first_name":""}`, wantCode: http.StatusBadRequest},
		{name: "malformed thumbnail URL", candidate: models.Actress{FirstName: "Scraped", ThumbURL: "https://example.test/scraped.jpg"}, body: `{"thumb_url":"not a url"}`, wantCode: http.StatusBadRequest},
		{name: "non HTTP thumbnail URL", candidate: models.Actress{FirstName: "Scraped", ThumbURL: "https://example.test/scraped.jpg"}, body: `{"thumb_url":"ftp://example.test/image.jpg"}`, wantCode: http.StatusBadRequest},
		{name: "valid HTTP thumbnail URL", candidate: models.Actress{FirstName: "Scraped"}, body: `{"thumb_url":"http://example.test/image.jpg"}`, wantCode: http.StatusOK, wantFirst: "Scraped", wantThumb: "http://example.test/image.jpg"},
		{name: "trim overrides", candidate: models.Actress{FirstName: "Scraped"}, body: `{"first_name":"  Override  ","last_name":"  Name  ","thumb_url":"  https://example.test/override.jpg  "}`, wantCode: http.StatusOK, wantFirst: "Override", wantLast: "Name", wantThumb: "https://example.test/override.jpg"},
		{name: "id only empty object", candidate: models.Actress{DMMID: 701}, body: `{}`, wantCode: http.StatusBadRequest},
		{name: "id only whitespace body", candidate: models.Actress{DMMID: 702}, body: "  \n\t", wantCode: http.StatusBadRequest},
		{name: "whitespace existing and body", candidate: models.Actress{DMMID: 702, FirstName: " ", JapaneseName: "\t"}, body: `{"first_name":" ","japanese_name":"\n"}`, wantCode: http.StatusBadRequest},
		{name: "last only", candidate: models.Actress{LastName: "Only"}, body: `{}`, wantCode: http.StatusBadRequest},
		{name: "japanese only", candidate: models.Actress{}, body: `{"japanese_name":"  日本名  "}`, wantCode: http.StatusOK, wantJP: "日本名"},
		{name: "first only", candidate: models.Actress{}, body: `{"first_name":"  First  "}`, wantCode: http.StatusOK, wantFirst: "First"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })
			require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
			test.candidate.Origin = database.ActressOriginScrape
			test.candidate.AmbiguityQuarantined = true
			require.NoError(t, db.Create(&test.candidate).Error)
			movie := models.Movie{ContentID: "promotion-validation", ID: "promotion-validation", RenderGeneration: 9}
			require.NoError(t, db.Create(&movie).Error)
			credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: test.candidate.ID, CreditedName: "reported"}
			require.NoError(t, db.Create(&credit).Error)
			collision := models.CreditCollision{CreditID: credit.ID, MovieContentID: movie.ContentID, Field: models.CreditFieldIdentityLink, Status: models.CollisionStatusOpen}
			require.NoError(t, db.Create(&collision).Error)
			translation := models.ActressTranslation{ActressID: test.candidate.ID, Language: "en", DisplayName: "untouched"}
			require.NoError(t, db.Create(&translation).Error)

			router := gin.New()
			repos := db.Repositories()
			v1 := router.Group("/api/v1")
			RegisterRoutes(v1, v1, NewActressDeps(repos.ContentRepos, repos.TranslationRepos))
			response := performJSONRequest(router, http.MethodPost, "/api/v1/actresses/candidates/"+itoa(test.candidate.ID)+"/promote", bytes.NewBufferString(test.body))
			require.Equal(t, test.wantCode, response.Code, response.Body.String())

			var stored models.Actress
			require.NoError(t, db.First(&stored, test.candidate.ID).Error)
			if test.wantCode == http.StatusOK {
				require.True(t, stored.Verified)
				require.Equal(t, test.wantFirst, stored.FirstName)
				require.Equal(t, test.wantLast, stored.LastName)
				require.Equal(t, test.wantJP, stored.JapaneseName)
				require.Equal(t, test.wantThumb, stored.ThumbURL)
				var returned models.Actress
				require.NoError(t, json.Unmarshal(response.Body.Bytes(), &returned))
				require.Equal(t, stored.FirstName, returned.FirstName)
				return
			}
			require.False(t, stored.Verified)
			require.Equal(t, test.candidate.FirstName, stored.FirstName)
			require.Equal(t, test.candidate.LastName, stored.LastName)
			require.Equal(t, test.candidate.JapaneseName, stored.JapaneseName)
			require.Equal(t, test.candidate.ThumbURL, stored.ThumbURL)
			require.True(t, stored.AmbiguityQuarantined)
			require.NoError(t, db.First(&translation, translation.ID).Error)
			require.NoError(t, db.First(&credit, credit.ID).Error)
			require.Equal(t, test.candidate.ID, credit.ActressID)
			require.NoError(t, db.First(&collision, collision.ID).Error)
			require.Equal(t, models.CollisionStatusOpen, collision.Status)
			require.NoError(t, db.First(&movie, "content_id = ?", movie.ContentID).Error)
			require.False(t, movie.RenderDirty)
			require.Equal(t, int64(9), movie.RenderGeneration)
		})
	}
}
