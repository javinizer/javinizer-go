package batch

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func TestReviewActressOrder(t *testing.T) {
	gin.SetMode(gin.TestMode)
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
