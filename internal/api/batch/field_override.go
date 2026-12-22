package batch

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
)

// @Summary Get per-source raw scraper results for a movie
// @Description Returns each successful scraper's raw ScraperResult for the movie, used by the review-page source viewer to offer per-field overrides. ScraperResults are persisted in the job envelope and survive server restarts. A synthesized single-source fallback is returned only for legacy envelopes persisted before this feature or when provenance was never set.
// @Tags web
// @Produce json
// @Param id path string true "Job ID"
// @Param resultId path string true "Result ID"
// @Success 200 {object} contracts.SourceResultsResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Router /api/v1/batch/{id}/results/{resultId}/sources [get]
func getBatchMovieSources(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		job, ok := rt.Deps().GetJobStore().GetBatchJob(c.Param("id"))
		if !ok {
			core.WriteError(c, http.StatusNotFound, jobNotFoundMessage)
			return
		}
		resultID := c.Param("resultId")
		result, filePath, found := job.GetFileResultByResultID(resultID)
		if !found {
			core.WriteError(c, http.StatusNotFound, fmt.Sprintf("Result %s not found in job", resultID))
			return
		}

		prov := job.GetProvenance(filePath)
		results := []*models.ScraperResult{}
		if prov != nil && prov.ScraperResults != nil {
			results = prov.ScraperResults
		}
		if len(results) == 0 && result != nil && result.Movie != nil {
			if synth := scrape.ScraperResultFromCachedMovie(result.Movie); synth != nil {
				results = []*models.ScraperResult{synth}
			}
		}
		response := contracts.SourceResultsResponse{Results: results}
		if prov != nil {
			response.OfflineEvidence = prov.OfflineEvidence.Clone()
		}
		c.JSON(http.StatusOK, response)
	}
}

// @Summary Override a field with a source's value
// @Description Cherry-pick a single field's value from the named source's raw scraper results, overwriting the aggregated movie field and updating provenance attribution. Mirrors the original Javinizer "Replace" button (javinizergui.ps1:2538).
// @Tags web
// @Accept json
// @Produce json
// @Param id path string true "Job ID"
// @Param resultId path string true "Result ID"
// @Param request body contracts.FieldOverrideRequest true "Field + source override"
// @Success 200 {object} contracts.FieldOverrideResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 409 {object} contracts.ErrorResponse "job busy (pending or scrape-phase) or content-id change rejected"
// @Failure 410 {object} contracts.ErrorResponse "job deleted"
// @Failure 500 {object} contracts.ErrorResponse "transactional commit failed; all writes rolled back"
// @Router /api/v1/batch/{id}/results/{resultId}/field-override [post]
func overrideBatchMovieField(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		jobID, resultID := c.Param("id"), c.Param("resultId")
		req, ok := core.BindJSON[contracts.FieldOverrideRequest](c)
		if !ok {
			return
		}
		job, release, admitted := admitOrWriteError(c, rt.Deps().GetJobStore().AcquireEditAccess)
		if !admitted {
			return
		}
		defer release()

		result, prov, revisions, err := job.ApplyFieldOverrideWithRevisions(c.Request.Context(), resultID, req.Field, req.Source)
		if err != nil {
			logging.Debugf("[FieldOverride] %s/%s field=%s source=%s: %v", jobID, resultID, req.Field, req.Source, err)
			if mapBatchEditError(c, err) {
				return
			}
			status := http.StatusInternalServerError
			if strings.Contains(err.Error(), "unsupported field") ||
				strings.Contains(err.Error(), "did not contribute") ||
				strings.Contains(err.Error(), "no provenance available") {
				status = http.StatusBadRequest
			}
			core.WriteError(c, status, err.Error())
			return
		}

		resp := contracts.FieldOverrideResponse{Revisions: revisions}
		if result != nil {
			if result.Movie != nil {
				resp.Movie = contracts.MovieViewFromModel(result.Movie)
			}
			rv := result.Revision
			resp.Revision = &rv
		}
		if prov != nil {
			resp.FieldSources, resp.ActressSources = prov.FieldSources, prov.ActressSources
		}
		c.JSON(http.StatusOK, resp)
	}
}
