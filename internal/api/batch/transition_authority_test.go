package batch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	actressapi "github.com/javinizer/javinizer-go/internal/api/actress"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	workermocks "github.com/javinizer/javinizer-go/internal/mocks/worker"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

func TestBatchRefreshPrefersContentIdentityOverMatcherAlias(t *testing.T) {
	deps := createTestDeps(t, &config.Config{}, "")
	actress := models.Actress{FirstName: "Current", LastName: "Performer", Verified: true, Origin: "user"}
	require.NoError(t, deps.Repos.DB.Create(&actress).Error)
	movie := models.Movie{ContentID: "CONTENT-401", ID: "CANONICAL-401", Title: "Current"}
	require.NoError(t, deps.Repos.DB.Create(&movie).Error)
	require.NoError(t, deps.Repos.DB.Create(&models.MovieCredit{MovieContentID: movie.ContentID, ActressID: actress.ID, CreditedName: "Current Credit"}).Error)
	require.NoError(t, deps.Repos.DB.Exec("INSERT INTO movie_actresses (movie_content_id, actress_id) VALUES (?, ?)", movie.ContentID, actress.ID).Error)
	job := deps.JobStore.CreateJobBatch([]string{"part1.mp4", "part2.mp4"})
	for i, path := range []string{"part1.mp4", "part2.mp4"} {
		setJobResult(job, path, &resultstore.MovieResult{ResultID: path, Revision: uint64(i + 1), FileMatchInfo: models.FileMatchInfo{MovieID: "MATCHER-ALIAS", PartNumber: i + 1}, Movie: &models.Movie{ContentID: movie.ContentID, ID: movie.ID, Actresses: []models.Actress{{FirstName: "Stale"}}}})
	}
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/batch/"+job.GetID()+"?include_data=true", nil)
	getBatchJobFull(nil, deps, c, job.GetID())
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Contains(t, recorder.Body.String(), "Current")
	require.NotContains(t, recorder.Body.String(), "Stale")
}

type authorityLookupRepo struct {
	database.MovieRepositoryInterface
	findByContentID func(context.Context, string) (*models.Movie, error)
	findByID        func(context.Context, string) (*models.Movie, error)
}

func (r authorityLookupRepo) FindByContentID(ctx context.Context, id string) (*models.Movie, error) {
	return r.findByContentID(ctx, id)
}

func (r authorityLookupRepo) FindByID(ctx context.Context, id string) (*models.Movie, error) {
	return r.findByID(ctx, id)
}

type authorityProjectionRepo struct {
	authorityLookupRepo
	findProjection func(context.Context, []string, []string) (*database.AuthoritativeMovieProjection, error)
}

func (r authorityProjectionRepo) FindAuthoritativeProjections(ctx context.Context, contentIDs, canonicalIDs []string) (*database.AuthoritativeMovieProjection, error) {
	return r.findProjection(ctx, contentIDs, canonicalIDs)
}

func TestAuthoritativeMovieLookupFallbacksAndErrors(t *testing.T) {
	ctx := context.Background()
	require.Nil(t, func() *models.Movie {
		movie, err := findAuthoritativeMovie(ctx, nil, &models.Movie{}, "")
		require.NoError(t, err)
		return movie
	}())
	require.Nil(t, func() *models.Movie {
		movie, err := findAuthoritativeMovie(ctx, authorityLookupRepo{}, nil, "")
		require.NoError(t, err)
		return movie
	}())

	contentMovie := &models.Movie{ContentID: "content-hit", ID: "CONTENT-HIT"}
	contentRepo := authorityLookupRepo{
		findByContentID: func(context.Context, string) (*models.Movie, error) { return contentMovie, nil },
		findByID:        func(context.Context, string) (*models.Movie, error) { return nil, database.ErrNotFound },
	}
	movie, err := findAuthoritativeMovie(ctx, contentRepo, &models.Movie{ContentID: "content-hit"}, "")
	require.NoError(t, err)
	require.Same(t, contentMovie, movie)

	boom := errors.New("read failed")
	repo := authorityLookupRepo{
		findByContentID: func(context.Context, string) (*models.Movie, error) { return nil, database.ErrNotFound },
		findByID: func(_ context.Context, id string) (*models.Movie, error) {
			switch id {
			case "canonical":
				return &models.Movie{ID: "canonical"}, nil
			case "missing":
				return nil, database.ErrNotFound
			default:
				return nil, boom
			}
		},
	}
	movie, err = findAuthoritativeMovie(ctx, repo, &models.Movie{ContentID: "content", ID: "canonical"}, "alias")
	require.NoError(t, err)
	require.Equal(t, "canonical", movie.ID)
	movie, err = findAuthoritativeMovie(ctx, repo, &models.Movie{ID: "missing"}, "missing")
	require.NoError(t, err)
	require.Nil(t, movie)
	_, err = findAuthoritativeMovie(ctx, repo, &models.Movie{ID: "broken"}, "alias")
	require.ErrorIs(t, err, boom)

	contentFailure := authorityLookupRepo{
		findByContentID: func(context.Context, string) (*models.Movie, error) { return nil, boom },
		findByID:        func(context.Context, string) (*models.Movie, error) { return nil, nil },
	}
	_, err = findAuthoritativeMovie(ctx, contentFailure, &models.Movie{ContentID: "content"}, "")
	require.ErrorIs(t, err, boom)

	aliasRepo := authorityLookupRepo{
		findByContentID: func(context.Context, string) (*models.Movie, error) { return nil, database.ErrNotFound },
		findByID: func(_ context.Context, id string) (*models.Movie, error) {
			if id == "alias" {
				return nil, database.ErrNotFound
			}
			return &models.Movie{ID: "other"}, nil
		},
	}
	movie, err = findAuthoritativeMovie(ctx, aliasRepo, &models.Movie{}, "alias")
	require.NoError(t, err)
	require.Nil(t, movie)
	movie, err = findAuthoritativeMovie(ctx, aliasRepo, &models.Movie{}, "other")
	require.NoError(t, err)
	require.Equal(t, "other", movie.ID)
	_, err = findAuthoritativeMovie(ctx, repo, &models.Movie{}, "boom")
	require.ErrorIs(t, err, boom)
}

func TestAuthoritativePreviewFallbackAndDisplayError(t *testing.T) {
	cfg := newDisplayTitlePreviewConfig("<TITLE>")
	deps := createTestDeps(t, cfg, "")
	job := deps.JobStore.CreateJobBatch([]string{"preview.mp4"})
	snapshot := &models.Movie{ContentID: "missing-content", ID: "missing-id", Title: "Snapshot", Credits: []models.MovieCredit{{CreditedName: "Authority"}}}
	setJobResult(job, "preview.mp4", &resultstore.MovieResult{ResultID: "result", Movie: snapshot})
	movie, resolveErr := authoritativePreviewMovie(context.Background(), deps, job.GetID(), "result", nil)
	require.Nil(t, resolveErr)
	require.NotSame(t, snapshot, movie)
	require.Equal(t, "Authority", movie.Credits[0].CreditedName)
	movie, resolveErr = authoritativePreviewMovie(context.Background(), deps, job.GetID(), "result", &contracts.MovieView{Title: "Edited"})
	require.Nil(t, resolveErr)
	require.Equal(t, snapshot.ID, movie.ID)
	require.Equal(t, snapshot.ContentID, movie.ContentID)

	_, resolveErr = authoritativePreviewMovie(context.Background(), deps, "missing-job", "result", nil)
	require.Equal(t, http.StatusNotFound, resolveErr.Status)
	_, resolveErr = authoritativePreviewMovie(context.Background(), deps, job.GetID(), "missing-result", nil)
	require.Equal(t, http.StatusNotFound, resolveErr.Status)

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(testkit.GetTestRuntime(deps)))
	body, err := json.Marshal(contracts.DisplayTitlePreviewRequest{Movie: &contracts.MovieView{Title: "Edited"}})
	require.NoError(t, err)
	w := performJSONRequest(router, http.MethodPost, "/batch/missing-job/results/result/display-title-preview", bytes.NewReader(body))
	require.Equal(t, http.StatusNotFound, w.Code)
}

func TestReviewActressOrder(t *testing.T) {
	deps := createTestDeps(t, newDisplayTitlePreviewConfig("<ACTORS:EN,LAST>"), "")
	cast := []models.Actress{{FirstName: "Rio", LastName: "Sakamoto", Verified: true, Origin: "user"}, {FirstName: "Kozue", LastName: "Minami", Verified: true, Origin: "user"}}
	require.NoError(t, deps.Repos.DB.Create(&cast).Error)
	stored, err := deps.Repos.MovieRepo.Upsert(t.Context(), &models.Movie{ContentID: "mism00459", ID: "MISM-459", Title: "Order", Actresses: cast})
	require.NoError(t, err)
	job := deps.JobStore.CreateJobBatch([]string{"MISM-459.mp4"})
	job.Controller().SetJobStatus(models.JobStatusCompleted)
	setJobResult(job, "MISM-459.mp4", &resultstore.MovieResult{ResultID: "order", Revision: 1, Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: "MISM-459.mp4", MovieID: stored.ID}, Movie: stored, PersistedMovie: true})
	router := gin.New()
	rt := testkit.GetTestRuntime(deps)
	router.POST("/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(rt))
	router.PATCH("/batch/:id/results/:resultId", updateBatchMovie(rt))
	path := "/batch/" + job.GetID() + "/results/order"
	revision := uint64(1)
	preview := func(view *contracts.MovieView, status int) string {
		res := doJSON(t, router, http.MethodPost, path+"/display-title-preview", contracts.DisplayTitlePreviewRequest{Movie: view})
		require.Equal(t, status, res.Code, res.Body.String())
		var out contracts.DisplayTitlePreviewResponse
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &out))
		return out.DisplayTitle
	}
	save := func(view *contracts.MovieView, status int) *contracts.MovieView {
		res := doJSON(t, router, http.MethodPatch, path, contracts.UpdateMovieRequest{Movie: view, ExpectedResultRevision: &revision})
		require.Equal(t, status, res.Code, res.Body.String())
		var out contracts.MovieResponse
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &out))
		if out.Revision != nil {
			revision = *out.Revision
		}
		return out.Movie
	}
	view := contracts.MovieViewFromModel(stored)
	view.ActressOrder = "manual"
	view.Actresses = contracts.ActressViewSliceFromModels([]models.Actress{cast[1], cast[0]})
	view.Credits[0].OverrideName = "Not writable"
	view.Credits[0].UserOverride = true
	const sorted = "Minami Kozue, Sakamoto Rio"
	require.Equal(t, sorted, preview(view, http.StatusOK))
	unchanged, err := deps.Repos.MovieRepo.FindByContentID(t.Context(), stored.ContentID)
	require.NoError(t, err)
	require.Nil(t, unchanged.Credits[0].ManualOrder)
	saved := save(view, http.StatusOK)
	require.Equal(t, sorted, saved.DisplayTitle)
	require.Empty(t, saved.ActressOrder)
	require.NotEqual(t, view.ActressOrderVersion, saved.ActressOrderVersion)
	require.Len(t, saved.Credits, 2)
	require.Equal(t, 1, *saved.Credits[0].ManualOrder)
	require.Equal(t, 0, *saved.Credits[1].ManualOrder)
	require.False(t, saved.Credits[0].UserOverride)
	preview(view, http.StatusConflict)
	save(view, http.StatusConflict)
	bad := *saved
	bad.ActressOrder = "manual"
	bad.Actresses = nil
	preview(&bad, http.StatusBadRequest)
	save(&bad, http.StatusBadRequest)
	saved.ActressOrder = "reset"
	const original = "Sakamoto Rio, Minami Kozue"
	require.Equal(t, original, preview(saved, http.StatusOK))
	reset := save(saved, http.StatusOK)
	require.Equal(t, original, reset.DisplayTitle)
	require.Nil(t, reset.Credits[0].ManualOrder)
	require.Nil(t, reset.Credits[1].ManualOrder)
}

// Use actual GET JSON so omitted nested names really are omitted on the wire.
// Reject the second rename after the first has written inside the transaction,
// then verify every table and both in-memory family results are unchanged.
func TestNestedActressRenameRejectsEmptyNamesAtomically(t *testing.T) {
	for _, mode := range []string{"id-only", "empty", "whitespace", "thumbnail"} {
		t.Run(mode, func(t *testing.T) {
			deps := createTestDeps(t, newDisplayTitlePreviewConfig("<ACTORS>"), "")
			actors := []models.Actress{{FirstName: "First", LastName: "Actor", Origin: "scraper"}, {JapaneseName: "名前", Verified: true, Origin: "user"}}
			require.NoError(t, deps.Repos.DB.Create(&actors).Error)
			movie, err := deps.Repos.MovieRepo.Upsert(t.Context(), &models.Movie{ContentID: "EMPTY-NAME-1", ID: "EMPTY-NAME-1", Title: "Stored title", Actresses: actors})
			require.NoError(t, err)
			// The valid first rename deletes translations, retargets aliases,
			// reconciles a collision, quarantines candidates and dirties rendering.
			contender := models.Actress{FirstName: "Accepted rename", LastName: "Actor", Origin: "scraper"}
			require.NoError(t, deps.Repos.DB.Create(&contender).Error)
			require.NoError(t, deps.Repos.DB.Create(&models.ActressTranslation{ActressID: actors[0].ID, Language: "en", FirstName: "Translated"}).Error)
			alias := models.ActressAlias{AliasName: "Historical Actor", CanonicalName: actors[0].FullName()}
			require.NoError(t, deps.Repos.DB.Create(&alias).Error)
			require.Len(t, movie.Credits, 2)
			collision := models.CreditCollision{CreditID: movie.Credits[0].ID, MovieContentID: movie.ContentID, Field: models.CreditFieldCreditedName, ReportedValue: contender.FullName(), CanonicalValue: actors[0].FullName(), Status: models.CollisionStatusOpen}
			require.Equal(t, actors[0].ID, movie.Credits[0].ActressID)
			require.NoError(t, deps.Repos.DB.Create(&collision).Error)
			job := deps.JobStore.CreateJobBatch([]string{"synthetic-part1.mp4", "synthetic-part2.mp4"})
			job.Controller().SetJobStatus(models.JobStatusCompleted)
			for i, path := range []string{"synthetic-part1.mp4", "synthetic-part2.mp4"} {
				setJobResult(job, path, &resultstore.MovieResult{ResultID: fmt.Sprintf("part%d", i+1), Revision: 1, Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: movie.ID, PartNumber: i + 1}, Movie: movie.Clone(), PersistedMovie: true})
			}
			router := gin.New()
			rt := testkit.GetTestRuntime(deps)
			router.GET("/batch/:id", getBatchJob(rt))
			router.PATCH("/batch/:id/results/:resultId", updateBatchMovie(rt))
			router.POST("/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(rt))
			router.POST("/batch/:id/results/:resultId/preview", previewOrganize(rt))
			wire := doJSON(t, router, http.MethodGet, "/batch/"+job.GetID()+"?include_data=true", nil)
			require.Equal(t, http.StatusOK, wire.Code, wire.Body.String())
			var response struct {
				Results map[string]struct {
					Movie map[string]any `json:"movie"`
				} `json:"results"`
			}
			require.NoError(t, json.Unmarshal(wire.Body.Bytes(), &response))
			body := response.Results["synthetic-part1.mp4"].Movie
			require.Equal(t, movie.ContentID, body["code"])
			require.NotEmpty(t, body["cast_version"])
			invalid := map[string]any{"id": actors[1].ID}
			if mode != "id-only" {
				blank := ""
				if mode == "whitespace" {
					blank = " \t\n\u3000"
				}
				invalid["first_name"], invalid["last_name"], invalid["japanese_name"] = blank, blank, blank
			}
			if mode == "thumbnail" {
				invalid["thumb_edited"], invalid["thumb_url"] = true, "new-thumb"
			}
			body["actresses"] = []any{map[string]any{"id": actors[0].ID, "first_name": "Accepted rename", "last_name": "Actor"}, invalid}
			body["title"] = "Must roll back"
			beforeDB := previewTableSnapshot(t, deps.Repos.DB)
			// Prove the first rename has real side effects to roll back, using
			// the same transaction-scoped helper without the invalid second row.
			require.NoError(t, deps.Repos.DB.WithPreviewTx(t.Context(), func(u database.EditUnit) error {
				require.NoError(t, worker.ApplyActressRenames(t.Context(), u.Actresses, []worker.ActressRenamePlan{{ID: actors[0].ID, FirstName: contender.FirstName, LastName: contender.LastName}}))
				txDB := u.Actresses.(*database.ActressRepository).GetDB()
				changed, err := u.Actresses.FindByID(t.Context(), actors[0].ID)
				require.NoError(t, err)
				require.True(t, changed.AmbiguityQuarantined)
				var translations int64
				require.NoError(t, txDB.Model(&models.ActressTranslation{}).Where("actress_id = ?", actors[0].ID).Count(&translations).Error)
				require.Zero(t, translations)
				var changedAlias models.ActressAlias
				require.NoError(t, txDB.First(&changedAlias, alias.ID).Error)
				require.Equal(t, contender.FullName(), changedAlias.CanonicalName)
				var changedCollision models.CreditCollision
				require.NoError(t, txDB.First(&changedCollision, collision.ID).Error)
				require.Equal(t, contender.FullName(), changedCollision.CanonicalValue)
				var changedMovie models.Movie
				require.NoError(t, txDB.First(&changedMovie, "content_id = ?", movie.ContentID).Error)
				require.Greater(t, changedMovie.RenderGeneration, movie.RenderGeneration)
				return nil
			}))
			require.Equal(t, beforeDB, previewTableSnapshot(t, deps.Repos.DB))
			beforeResults := make([]*resultstore.MovieResult, 0, 2)
			for _, path := range []string{"synthetic-part1.mp4", "synthetic-part2.mp4"} {
				result, err := job.Results().GetMovieResult(path)
				require.NoError(t, err)
				beforeResults = append(beforeResults, result)
			}
			path := "/batch/" + job.GetID() + "/results/part1"
			for _, endpoint := range []struct{ method, suffix string }{{http.MethodPost, "/display-title-preview"}, {http.MethodPost, "/preview"}, {http.MethodPatch, ""}} {
				t.Run(endpoint.method+endpoint.suffix, func(t *testing.T) {
					result := doJSON(t, router, endpoint.method, path+endpoint.suffix, map[string]any{"movie": body, "operation_mode": "in-place", "expected_result_revisions": map[string]uint64{"part1": 1, "part2": 1}})
					require.Equal(t, http.StatusBadRequest, result.Code, "%s: %s", endpoint.suffix, result.Body.String())
					require.Contains(t, result.Body.String(), fmt.Sprintf("actress %d must retain at least one non-empty name", actors[1].ID))
					require.Equal(t, beforeDB, previewTableSnapshot(t, deps.Repos.DB), endpoint.suffix)
					for i, file := range []string{"synthetic-part1.mp4", "synthetic-part2.mp4"} {
						after, err := job.Results().GetMovieResult(file)
						require.NoError(t, err)
						require.Equal(t, beforeResults[i], after, endpoint.suffix)
					}
				})
			}
		})
	}
}

// TestMovieResultToResponse_TranslationWarning proves the full batch result
// carries both translation warning fields from the embedded OrchestrationState.
func TestMovieResultToResponse_TranslationWarning(t *testing.T) {
	warning := "Translation (Google Translate (free)): rate limited - retry later"
	mr := &resultstore.MovieResult{
		ResultID: "r-1",
		FileMatchInfo: models.FileMatchInfo{
			Path:    "/videos/IPX-900.mp4",
			MovieID: "IPX-900",
		},
		Status: models.JobStatusCompleted,
		OrchestrationState: models.OrchestrationState{
			TranslationWarning:     &warning,
			TranslationWarningCode: "rate_limited",
		},
	}

	full := movieResultToResponse(mr, nil)
	require.NotNil(t, full)
	assert.Equal(t, warning, full.TranslationWarning)
	assert.Equal(t, "rate_limited", full.TranslationWarningCode)

	slim := movieResultToSlimResponse(mr, nil)
	require.NotNil(t, slim)
	assert.Equal(t, "rate_limited", slim.TranslationWarningCode,
		"slim payload carries the code for mid-run badges")
}

func TestMovieResultToResponse_NilInput(t *testing.T) {
	result := movieResultToResponse(nil, nil)
	assert.Nil(t, result)
}

func TestMovieResultToSlimResponse_NilInput(t *testing.T) {
	result := movieResultToSlimResponse(nil, nil)
	assert.Nil(t, result)
}

// makeBatchJobStatus creates a BatchJobStatus via JSON round-trip since
// batchJobBase is unexported.
func makeBatchJobStatus(t *testing.T, jsonStr string) *worker.BatchJobStatus {
	t.Helper()
	var status worker.BatchJobStatus
	require.NoError(t, json.Unmarshal([]byte(jsonStr), &status))
	return &status
}

// Save and both preview paths must make the same intent decision even when an
// explicit restore equals the old cached cast. Preview must leave no writes.
func TestCreditEchoPreviewMatchesSave(t *testing.T) {
	for _, mode := range []string{"old echo", "legacy echo", "explicit restore"} {
		for _, omitCode := range []bool{false, true} {
			for _, parts := range []int{1, 2} {
				t.Run(fmt.Sprintf("%s/omitCode=%v/parts=%d", mode, omitCode, parts), func(t *testing.T) {
					f := newSuppressionFixtureWithConfig(t, parts, newDisplayTitlePreviewConfig("<ACTORS>"))
					require.NoError(t, f.deps.Repos.DB.Model(&models.Actress{}).Where("id = ?", f.actress.ID).Updates(map[string]any{"name_key": "name canonical", "verified": false, "origin": "scrape"}).Error)
					baseline := f.stored(t)
					for i, path := range f.paths {
						setJobResult(f.job, path, &resultstore.MovieResult{ResultID: fmt.Sprintf("suppression-result-%d", i), Revision: 1, Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: f.movie.ID}, Movie: baseline.Clone(), PersistedMovie: true})
					}
					rt := testkit.GetTestRuntime(f.deps)
					f.router.POST("/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(rt))
					old := f.read(t)
					view := old.Results[f.paths[0]].Movie
					require.Equal(t, "name canonical", view.Actresses[0].NameKey)
					f.suppress(t)
					fresh := f.read(t)
					require.Empty(t, fresh.Results[f.paths[0]].Movie.Actresses)
					request := contracts.UpdateMovieRequest{Movie: view}
					switch mode {
					case "legacy echo":
						view.CastVersion = ""
					case "explicit restore":
						view.CastVersion = fresh.Results[f.paths[0]].Movie.CastVersion
						request.ExpectedResultRevisions = map[string]uint64{}
						for _, result := range fresh.Results {
							request.ExpectedResultRevisions[result.ResultID] = result.Revision
						}
					}
					if omitCode {
						view.Code = ""
					}
					view.Title = "Edited title"
					// Read-only fields cannot opt out of suppression or replace the
					// canonical candidate, including in rollback reconciliation.
					view.Actresses[0].NameKey = "forged"
					view.Actresses[0].Verified = true
					view.Actresses[0].Origin = "forged"
					view.Credits[0].Suppressed = false
					view.Credits[0].OverrideName = "forged override"
					beforeTables := previewTableSnapshot(t, f.deps.Repos.DB)
					beforeInput, err := json.Marshal(view)
					require.NoError(t, err)
					beforeJob, err := f.job.Results().GetMovieResult(f.paths[0])
					require.NoError(t, err)
					preview := doJSON(t, f.router, http.MethodPost, "/batch/"+f.job.GetID()+"/results/suppression-result-0/display-title-preview", contracts.DisplayTitlePreviewRequest{Movie: view})
					require.Equal(t, http.StatusOK, preview.Code, preview.Body.String())
					var projected contracts.DisplayTitlePreviewResponse
					require.NoError(t, json.Unmarshal(preview.Body.Bytes(), &projected))
					organize, _, resolveErr := ResolvePreviewData(t.Context(), f.deps, f.job.GetID(), "suppression-result-0", contracts.OrganizePreviewRequest{Movie: view})
					require.Nil(t, resolveErr)
					factory, err := rt.Snapshot().WorkflowFactory()
					require.NoError(t, err)
					require.Equal(t, projected.DisplayTitle, factory.RenderDisplayTitle(t.Context(), organize))
					require.Equal(t, beforeTables, previewTableSnapshot(t, f.deps.Repos.DB))
					afterInput, err := json.Marshal(view)
					require.NoError(t, err)
					require.Equal(t, beforeInput, afterInput)
					afterJob, err := f.job.Results().GetMovieResult(f.paths[0])
					require.NoError(t, err)
					require.Equal(t, beforeJob, afterJob)
					response := f.patch(t, request, http.StatusOK)
					saved := f.stored(t)
					require.Equal(t, projected.DisplayTitle, saved.DisplayTitle)
					require.Equal(t, projected.DisplayTitle, response.Movie.DisplayTitle)
					require.Equal(t, mode != "explicit restore", saved.Credits[0].Suppressed)
					require.Equal(t, "name canonical", saved.Credits[0].Actress.NameKey)
					require.False(t, saved.Credits[0].Actress.Verified)
					require.Equal(t, "scrape", saved.Credits[0].Actress.Origin)
					require.Equal(t, "Saved override", saved.Credits[0].OverrideName)
					if mode == "explicit restore" {
						require.NotEmpty(t, projected.DisplayTitle)
					} else {
						require.Empty(t, projected.DisplayTitle)
					}
					for _, path := range f.paths {
						live, err := f.job.Results().GetMovieResult(path)
						require.NoError(t, err)
						require.Equal(t, saved.DisplayTitle, live.Movie.DisplayTitle)
						require.Equal(t, fresh.Results[path].Revision+1, live.Revision)
					}
				})
			}
		}
	}
}

// Decode the wire DTO directly. BatchFileResult's persistence compatibility
// decoder consumes content_id instead of code and would lose this identity.
type suppressionWireBatch struct {
	Results map[string]struct {
		Movie    *contracts.MovieView `json:"movie"`
		Revision uint64               `json:"revision"`
		ResultID string               `json:"result_id"`
	} `json:"results"`
}

type suppressionFixture struct {
	deps    *core.APIDeps
	router  *gin.Engine
	job     *worker.BatchJob
	movie   models.Movie
	actress models.Actress
	credit  models.MovieCredit
	paths   []string
}

func newSuppressionFixture(t *testing.T, parts int) *suppressionFixture {
	t.Helper()
	return newSuppressionFixtureWithConfig(t, parts, config.DefaultConfig(nil, nil))
}

func newSuppressionFixtureWithConfig(t *testing.T, parts int, cfg *config.Config) *suppressionFixture {
	t.Helper()
	cfg.System.TempDir = t.TempDir()
	f := &suppressionFixture{deps: createTestDeps(t, cfg, "")}
	f.actress = models.Actress{FirstName: "Canonical", LastName: "Name", Verified: true, Origin: "user"}
	require.NoError(t, f.deps.Repos.DB.Create(&f.actress).Error)
	f.movie = models.Movie{ID: "SUPPRESS-API", ContentID: "suppress-api", Title: "Before", DisplayTitle: "Before"}
	require.NoError(t, f.deps.Repos.DB.Create(&f.movie).Error)
	require.NoError(t, f.deps.Repos.DB.Exec("INSERT INTO movie_actresses(movie_content_id,actress_id) VALUES(?,?)", f.movie.ContentID, f.actress.ID).Error)
	f.credit = models.MovieCredit{MovieContentID: f.movie.ContentID, ActressID: f.actress.ID, CreditedName: "Reported", Origin: "user", OverrideName: "Saved override", UserOverride: true, OrderPinned: true, OrderIndex: 3}
	require.NoError(t, f.deps.Repos.DB.Create(&f.credit).Error)
	before, err := f.deps.Repos.MovieRepo.FindByContentID(t.Context(), f.movie.ContentID)
	require.NoError(t, err)
	for i := 0; i < parts; i++ {
		f.paths = append(f.paths, fmt.Sprintf("synthetic-%d.mp4", i))
	}
	f.job = f.deps.JobStore.CreateJobBatch(f.paths)
	f.job.Controller().SetJobStatus(models.JobStatusCompleted)
	for i, p := range f.paths {
		setJobResult(f.job, p, &resultstore.MovieResult{ResultID: fmt.Sprintf("suppression-result-%d", i), Revision: 1, Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: p, MovieID: f.movie.ID}, Movie: before.Clone(), PersistedMovie: true})
	}
	rt := testkit.GetTestRuntime(f.deps)
	f.router = gin.New()
	f.router.GET("/batch/:id", getBatchJob(rt))
	f.router.PATCH("/batch/:id/results/:resultId", updateBatchMovie(rt))
	root := f.router.Group("/")
	actressapi.RegisterRoutes(root, root, actressapi.NewActressDeps(f.deps.Repos.ContentRepos, f.deps.Repos.TranslationRepos))
	return f
}

func (f *suppressionFixture) read(t *testing.T) suppressionWireBatch {
	t.Helper()
	r := doJSON(t, f.router, http.MethodGet, "/batch/"+f.job.GetID()+"?include_data=true", nil)
	require.Equal(t, http.StatusOK, r.Code, r.Body.String())
	var out suppressionWireBatch
	require.NoError(t, json.Unmarshal(r.Body.Bytes(), &out))
	require.Equal(t, f.movie.ContentID, out.Results[f.paths[0]].Movie.Code)
	return out
}

func (f *suppressionFixture) suppress(t *testing.T) {
	t.Helper()
	r := doJSON(t, f.router, http.MethodPost, fmt.Sprintf("/actresses/credits/%d/suppress", f.credit.ID), map[string]bool{"suppressed": true})
	require.Equal(t, http.StatusOK, r.Code, r.Body.String())
}

func (f *suppressionFixture) patch(t *testing.T, req contracts.UpdateMovieRequest, want int) *contracts.MovieResponse {
	t.Helper()
	r := doJSON(t, f.router, http.MethodPatch, "/batch/"+f.job.GetID()+"/results/suppression-result-0", req)
	require.Equal(t, want, r.Code, r.Body.String())
	if want != http.StatusOK {
		return nil
	}
	var out contracts.MovieResponse
	require.NoError(t, json.Unmarshal(r.Body.Bytes(), &out))
	return &out
}

func (f *suppressionFixture) stored(t *testing.T) *models.Movie {
	t.Helper()
	m, err := f.deps.Repos.MovieRepo.FindByContentID(t.Context(), f.movie.ContentID)
	require.NoError(t, err)
	return m
}

func TestCreditSuppressionMultipartAtomicity(t *testing.T) {
	for _, failure := range []string{"none", "stale-sibling", "missing-sibling", "envelope"} {
		t.Run(failure, func(t *testing.T) {
			f := newSuppressionFixture(t, 2)
			old := f.read(t)
			f.suppress(t)
			req := contracts.UpdateMovieRequest{Movie: old.Results[f.paths[0]].Movie, ExpectedResultRevisions: map[string]uint64{"suppression-result-0": 1, "suppression-result-1": 1}}
			req.Movie.Code = ""
			req.Movie.Title = "Family after"
			want := http.StatusOK
			switch failure {
			case "stale-sibling":
				req.ExpectedResultRevisions["suppression-result-1"] = 0
				want = http.StatusConflict
			case "missing-sibling":
				delete(req.ExpectedResultRevisions, "suppression-result-1")
				want = http.StatusConflict
			case "envelope":
				require.NoError(t, f.deps.Repos.DB.Exec("CREATE TRIGGER fail_suppression_envelope BEFORE UPDATE ON jobs BEGIN SELECT RAISE(ABORT, 'synthetic envelope failure'); END").Error)
				want = http.StatusInternalServerError
			}
			response := f.patch(t, req, want)
			saved := f.stored(t)
			require.True(t, saved.Credits[0].Suppressed)
			require.Equal(t, "Saved override", saved.Credits[0].OverrideName)
			require.Empty(t, saved.Actresses)
			for _, p := range f.paths {
				result, err := f.job.Results().GetMovieResult(p)
				require.NoError(t, err)
				if want == http.StatusOK {
					require.Equal(t, uint64(2), result.Revision)
					require.Empty(t, result.Movie.Actresses)
					require.Equal(t, uint64(2), response.Revisions[result.ResultID])
				} else {
					require.Equal(t, uint64(1), result.Revision)
					require.Len(t, result.Movie.Actresses, 1)
				}
			}
			if want == http.StatusOK {
				require.Equal(t, "Family after", saved.Title)
				require.Equal(t, int64(2), saved.RenderGeneration)
			} else {
				require.Equal(t, "Before", saved.Title)
				require.Equal(t, int64(1), saved.RenderGeneration)
			}
		})
	}
}

func TestDuplicateCastInvalidRenameAtomic(t *testing.T) {
	f := newSuppressionFixture(t, 2)
	rt := testkit.GetTestRuntime(f.deps)
	f.router.POST("/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(rt))
	f.router.POST("/batch/:id/results/:resultId/preview", previewOrganize(rt))
	initial := f.read(t)
	view := initial.Results[f.paths[0]].Movie
	view.Actresses = append(view.Actresses, view.Actresses[0])
	view.Actresses[0].FirstName = "Temporary accepted name"
	view.Actresses[1].FirstName = ""
	view.Actresses[1].LastName = ""
	view.Actresses[1].JapaneseName = ""
	request := map[string]any{"movie": view, "expected_result_revisions": map[string]uint64{"suppression-result-0": 1, "suppression-result-1": 1}, "operation_mode": "in-place"}
	before := previewTableSnapshot(t, f.deps.Repos.DB)
	path := "/batch/" + f.job.GetID() + "/results/suppression-result-0"
	for _, suffix := range []string{"/display-title-preview", "/preview", ""} {
		method := http.MethodPost
		if suffix == "" {
			method = http.MethodPatch
		}
		response := doJSON(t, f.router, method, path+suffix, request)
		require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
		require.Equal(t, before, previewTableSnapshot(t, f.deps.Repos.DB))
		for _, file := range f.paths {
			live, err := f.job.Results().GetMovieResult(file)
			require.NoError(t, err)
			require.Equal(t, uint64(1), live.Revision)
			require.Len(t, live.Movie.Actresses, 1)
			require.Equal(t, f.actress.FirstName, live.Movie.Actresses[0].FirstName)
		}
	}
}

func TestFindAuthoritativeMovieProjectionPrecedence(t *testing.T) {
	contentIDs, canonicalIDs := movieProjectionLookupIDs(nil, "alias")
	require.Nil(t, contentIDs)
	require.Nil(t, canonicalIDs)
	movie, canonicalAmbiguous := projectionMovieByCanonicalID(nil, "")
	require.Nil(t, movie)
	require.False(t, canonicalAmbiguous)
	require.Nil(t, projectionMovieByContentID(nil, "alias"))
	require.Nil(t, projectionMovieByContentID(&database.AuthoritativeMovieProjection{}, "alias"))
	require.Nil(t, findAuthoritativeMovieProjection(nil, &models.Movie{}, ""))
	require.Nil(t, findAuthoritativeMovieProjection(&database.AuthoritativeMovieProjection{}, nil, ""))
	content := &models.Movie{ContentID: "content", ID: "CONTENT"}
	canonical := &models.Movie{ContentID: "canonical-content", ID: "canonical"}
	alias := &models.Movie{ContentID: "alias-content", ID: "alias"}
	projection := &database.AuthoritativeMovieProjection{ByContentID: map[string]*models.Movie{"content": content}, ByCanonicalID: map[string]*models.Movie{"canonical": canonical, "alias": alias}}
	require.Same(t, content, findAuthoritativeMovieProjection(projection, &models.Movie{ContentID: "content", ID: "canonical"}, "alias"))
	require.Same(t, canonical, findAuthoritativeMovieProjection(projection, &models.Movie{ID: "canonical"}, "alias"))
	require.Same(t, alias, findAuthoritativeMovieProjection(projection, &models.Movie{ID: "missing"}, "alias"))
	require.Nil(t, findAuthoritativeMovieProjection(projection, &models.Movie{ID: "missing"}, "missing"))

	collisionCanonical := &models.Movie{ContentID: "canonical-content", ID: "collision"}
	collisionContent := &models.Movie{ContentID: "collision", ID: "other"}
	collision := &database.AuthoritativeMovieProjection{
		ByContentID:   map[string]*models.Movie{"collision": collisionContent},
		ByCanonicalID: map[string]*models.Movie{"collision": collisionCanonical},
	}
	require.Same(t, collisionCanonical, findAuthoritativeMovieProjection(collision, &models.Movie{ID: "missing"}, "collision"), "alias canonical ID must retain FindByID precedence over content ID")

	ambiguous := &database.AuthoritativeMovieProjection{
		ByContentID:           map[string]*models.Movie{"alias": {ContentID: "alias", ID: "safe-alias"}},
		ByCanonicalID:         map[string]*models.Movie{"alias": {ContentID: "safe-alias", ID: "alias"}},
		AmbiguousCanonicalIDs: map[string]struct{}{"duplicate": {}},
	}
	require.Nil(t, findAuthoritativeMovieProjection(ambiguous, &models.Movie{ID: "duplicate"}, "alias"), "an ambiguous snapshot canonical ID must fail closed before alias fallback")
	ambiguous.AmbiguousCanonicalIDs["alias"] = struct{}{}
	require.Nil(t, findAuthoritativeMovieProjection(ambiguous, &models.Movie{ID: "missing"}, "alias"), "an ambiguous alias canonical ID must fail closed before content fallback")
	require.Nil(t, findAuthoritativeMovieProjection(&database.AuthoritativeMovieProjection{ByContentID: map[string]*models.Movie{"content": {ContentID: "wrong"}}}, &models.Movie{ContentID: "content"}, ""))
	require.Nil(t, findAuthoritativeMovieProjection(&database.AuthoritativeMovieProjection{ByCanonicalID: map[string]*models.Movie{"alias": {ID: "wrong"}}}, &models.Movie{}, "alias"))
}

func TestProjectJobDisplayTitles_UnavailableWorkflowFactoryNoOps(t *testing.T) {
	cfg := &config.Config{}
	cfg.Matching.RegexEnabled = true
	cfg.Matching.RegexPattern = "[invalid"
	deps := createTestDeps(t, cfg, "")
	rt := core.NewAPIRuntime(deps)
	job := &worker.BatchJobStatus{
		ID:     models.JobID("job-no-factory"),
		Status: models.JobStatusCompleted,
		Results: map[string]*resultstore.MovieResult{
			"a.mp4": {Movie: &models.Movie{ID: "IPX-535", Title: "Title"}},
		},
	}
	resp := &contracts.BatchJobResponse{
		Results: map[string]*contracts.BatchFileResult{
			"a.mp4": {Movie: &contracts.MovieView{ID: "IPX-535", Title: "Title", DisplayTitle: "Original"}},
		},
	}
	projectJobDisplayTitles(context.Background(), rt, job, resp)
	require.Equal(t, "Original", resp.Results["a.mp4"].Movie.DisplayTitle)
}

func TestProcessBulkRescrapeMovie_BadMergePreset(t *testing.T) {
	mockJob := workermocks.NewMockBatchJobInterface(t)
	out := processBulkRescrapeMovie(context.Background(), "batch-test", "MV-BM", mockJob, &contracts.BatchRescrapeRequest{Preset: "bogus"})
	require.Equal(t, models.RescrapeStatusFailed, out.Status)
	assert.Contains(t, out.Error, "invalid merge options")
}

func TestProcessBulkRescrapeMovie_GoneStatus(t *testing.T) {
	ctx := context.Background()
	job := &stubControlledJob{rescrapeResult: &worker.RescrapeResult{Status: models.RescrapeStatusGone}}

	result := processBulkRescrapeMovie(ctx, "batch-test", "ABC-123", job, &contracts.BatchRescrapeRequest{})

	assert.Equal(t, models.RescrapeStatusFailed, result.Status)
	assert.Contains(t, result.Error, "deleted during rescrape")
}

func TestProcessBulkRescrapeMovie_ConflictStatus(t *testing.T) {
	ctx := context.Background()
	job := &stubControlledJob{rescrapeResult: &worker.RescrapeResult{Status: models.RescrapeStatusConflict}}

	result := processBulkRescrapeMovie(ctx, "batch-test", "ABC-123", job, &contracts.BatchRescrapeRequest{})

	assert.Equal(t, models.RescrapeStatusFailed, result.Status)
	assert.Contains(t, result.Error, "Concurrent rescrape conflict")
}

// stubControlledJob implements worker.BatchJobInterface for processBulkRescrapeMovie tests.
type stubControlledJob struct {
	rescrapeResult *worker.RescrapeResult
	rescrapeErr    error
	status         *worker.BatchJobStatus // optional; nil by default preserves prior behavior
}

func (s *stubControlledJob) GetID() string { return "stub-job" }

func (s *stubControlledJob) GetProfileID() string { return "" }

func (s *stubControlledJob) GetJobStatus() models.JobStatus { return models.JobStatusCompleted }

func (s *stubControlledJob) GetStatus() *worker.BatchJobStatus { return s.status }

func (s *stubControlledJob) GetProgressCounts() worker.JobProgressCounts {
	if s.status == nil {
		return worker.JobProgressCounts{}
	}
	return worker.JobProgressCounts{
		TotalFiles:      s.status.TotalFiles,
		Completed:       s.status.Completed,
		Failed:          s.status.Failed,
		ApplyGeneration: s.status.ApplyGeneration,
	}
}

func (s *stubControlledJob) GetTempDir() string {
	if s.status != nil {
		return s.status.TempDir
	}
	return ""
}

func (s *stubControlledJob) MarkPersistedMovie(string, string, uint64) {}

func (s *stubControlledJob) GetMovieResult(fp string) (*resultstore.MovieResult, error) {
	if s.status != nil {
		return s.status.Results[fp], nil
	}
	return nil, nil
}

func (s *stubControlledJob) Subscribe() worker.JobEventSubscriber { return nil }

func (s *stubControlledJob) GetCurrentPhase() string { return "" }

func (s *stubControlledJob) UpdateMovieFamily(context.Context, string, string, *models.Movie, worker.FamilySaveOptions) error {
	return nil
}

func (s *stubControlledJob) UpdateMovieFamilyWithEcho(context.Context, string, string, *models.Movie, worker.FamilySaveOptions) (*uint64, map[string]uint64, error) {
	return nil, nil, nil
}

func (s *stubControlledJob) ExcludeMovieFamily(context.Context, string) error { return nil }

func (s *stubControlledJob) WithMovieEditLock(_ string, fn func(*worker.LockedMovieOps) error) error {
	return fn(&worker.LockedMovieOps{})
}

func (s *stubControlledJob) FindFilePathsForMovieID(string) []string { return nil }

func (s *stubControlledJob) FindMovieResultForMovieID(string) (*resultstore.MovieResult, error) {
	return nil, nil
}

func (s *stubControlledJob) GetMovieResultsForMovieID(string) []*resultstore.MovieResult { return nil }

func (s *stubControlledJob) GetFileMatchInfosForMovieID(string) []models.FileMatchInfo { return nil }

func (s *stubControlledJob) GetFileResultByResultID(string) (*resultstore.MovieResult, string, bool) {
	return nil, "", false
}

func (s *stubControlledJob) StartScrape(context.Context, []string, worker.ScrapePhaseConfig) error {
	return nil
}

func (s *stubControlledJob) StartApply(context.Context, worker.ApplyPhaseConfig) error { return nil }

func (s *stubControlledJob) Wait() error { return nil }

func (s *stubControlledJob) Rescrape(_ context.Context, _ worker.RescrapeCmd) (*worker.RescrapeResult, error) {
	return s.rescrapeResult, s.rescrapeErr
}

func (s *stubControlledJob) RescrapeDeferred(_ context.Context, _ string, _ worker.RescrapeCmd) (*worker.RescrapeResult, error) {
	return s.rescrapeResult, s.rescrapeErr
}

func (s *stubControlledJob) FinalizeRescrapes(string) {}

func (s *stubControlledJob) Cancel() {}

func (s *stubControlledJob) MarkReverted() {}

func (s *stubControlledJob) Done() <-chan struct{} { return nil }

func (s *stubControlledJob) SetWorkflow(workflow.WorkflowInterface) {}

func (s *stubControlledJob) SetBatchCfg(worker.BatchJobConfig) {}

func (s *stubControlledJob) SetJobStatus(models.JobStatus) {}

func (s *stubControlledJob) SetOperationModeOverride(operationmode.OperationMode) error { return nil }

func (s *stubControlledJob) SetProfileID(string) error { return nil }

func (s *stubControlledJob) SetPersistError(string) {}

func (s *stubControlledJob) GetResults() []resultstore.MovieResult { return nil }

// JobEditor methods (required by BatchJobInterface)
func (s *stubControlledJob) UpdateMovie(context.Context, string, *models.Movie) error { return nil }

func (s *stubControlledJob) ExcludeFile(string) {}

func (s *stubControlledJob) UpdatePosterCrop(string, string, *models.CropBounds, bool) error {
	return nil
}

func (s *stubControlledJob) UpdatePosterFromURL(context.Context, string, string, string) error {
	return nil
}

func (s *stubControlledJob) ApplyFieldOverride(context.Context, string, string, string) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
	return nil, nil, nil
}

func (s *stubControlledJob) ApplyFieldOverrideWithRevisions(context.Context, string, string, string) (*resultstore.MovieResult, *resultstore.ProvenanceData, map[string]uint64, error) {
	return nil, nil, nil, nil
}

func (s *stubControlledJob) GetProvenance(string) *resultstore.ProvenanceData { return nil }

func TestDeleteBatchJob_Success(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := deps.JobStore.CreateJobBatch([]string{"/path/to/IPX-700.mp4"})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodDelete, "/batch/:id", deleteBatchJob(testkit.GetTestRuntime(deps)))

	w := performRequest(router, "DELETE", "/batch/"+job.GetID(), nil)

	assert.Equal(t, 200, w.Code)
}

func TestDeleteBatchJob_RunningJobRejected(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := deps.JobStore.CreateJobBatch([]string{"/path/to/IPX-700.mp4"})
	setJobStatus(job, models.JobStatusRunning)
	defer setJobStatus(job, models.JobStatusCompleted) // restore terminal status for teardown hygiene (setup-only Running state)

	router := newTestRouter(http.MethodDelete, "/batch/:id", deleteBatchJob(testkit.GetTestRuntime(deps)))

	w := performRequest(router, "DELETE", "/batch/"+job.GetID(), nil)

	assert.Equal(t, 400, w.Code)
}

func TestPR260BatchFullGetProjectionFailureDoesNotReturnSnapshot(t *testing.T) {
	deps := createTestDeps(t, &config.Config{}, "")
	job := deps.JobStore.CreateJobBatch([]string{"failure.mp4"})
	movie := &models.Movie{ContentID: "PR260-canceled-get", ID: "PR260-canceled-get", Title: "snapshot"}
	setJobResult(job, "failure.mp4", &resultstore.MovieResult{Movie: movie, FileMatchInfo: models.FileMatchInfo{MovieID: movie.ID}})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/batch/"+job.GetID()+"?include_data=true", nil).WithContext(ctx)
	getBatchJobFull(nil, deps, c, job.GetID())
	require.Equal(t, http.StatusInternalServerError, recorder.Code)
	require.Contains(t, recorder.Body.String(), "failed to refresh batch movie projections")
	require.NotContains(t, recorder.Body.String(), "snapshot")
	require.True(t, strings.Contains(recorder.Body.String(), "canceled"))
}
