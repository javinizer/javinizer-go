package movie

import (
	"net/http"

	"github.com/gin-gonic/gin"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/scrape"
)

// @Summary Rescrape movie with specific scrapers
// @Description Rescrape movie metadata using selected scrapers only
// @Tags movies
// @Accept json
// @Produce json
// @Param id path string true "Movie ID" example:"IPX-535"
// @Param request body contracts.RescrapeRequest true "Rescrape options"
// @Success 200 {object} contracts.MovieResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/movies/{id}/rescrape [post]
func rescrapeMovie(deps MovieDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		movieID := c.Param("id")
		req, ok := core.BindJSON[contracts.RescrapeRequest](c)
		if !ok {
			return
		}
		scrapeCtx, releaseEvidence, ok := deps.beginEvidenceForRequest(c, req.ShowOfflineEvidence)
		if !ok {
			return
		}
		defer releaseEvidence()

		if len(req.SelectedScrapers) == 0 {
			core.WriteError(c, http.StatusBadRequest, "selected_scrapers cannot be empty")
			return
		}
		logging.Infof("API rescrape request for %s with scrapers: %v", movieID, req.SelectedScrapers)

		wf, ok := deps.requireWorkflow(c)
		if !ok {
			return
		}
		result, meta, err := wf.Scrape(scrapeCtx, scrape.ScrapeCmd{
			MovieID: movieID, ForceRefresh: req.Force, SelectedScrapers: req.SelectedScrapers,
		})
		if scrapeCtx.Err() != nil {
			core.WriteError(c, http.StatusGatewayTimeout, "scrape timed out")
			return
		}
		if core.WriteErrorIf(c, http.StatusInternalServerError, err) {
			return
		}
		if result.Status == scrape.StatusFailed {
			errMsg := "No results from selected scrapers"
			if result.Message != "" {
				errMsg = result.Message
			}
			core.WriteError(c, failedScrapeStatus(result), errMsg)
			return
		}
		if !deps.finalizeScrapePoster(c, scrapeCtx, req.ShowOfflineEvidence, result.Movie) {
			return
		}
		c.JSON(http.StatusOK, contracts.MovieResponse{
			Movie:                  contracts.MovieViewFromModel(result.Movie),
			OfflineEvidence:        result.OfflineEvidence.Clone(),
			TranslationWarning:     derefTranslationWarning(meta.TranslationWarning),
			TranslationWarningCode: meta.TranslationWarningCode,
		})
	}
}
