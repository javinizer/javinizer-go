package movie

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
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

		var req contracts.RescrapeRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		scrapeCtx, releaseEvidence, admissionErr := deps.beginEvidence(c.Request.Context(), req.ShowOfflineEvidence)
		if admissionErr != nil {
			c.JSON(http.StatusServiceUnavailable, contracts.ErrorResponse{Error: admissionErr.Error()})
			return
		}
		defer releaseEvidence()
		if req.ShowOfflineEvidence && scrapeCtx.Err() != nil {
			c.JSON(http.StatusGatewayTimeout, contracts.ErrorResponse{Error: scrapeCancelledMessage})
			return
		}

		if len(req.SelectedScrapers) == 0 {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "selected_scrapers cannot be empty"})
			return
		}

		logging.Infof("API rescrape request for %s with scrapers: %v", movieID, req.SelectedScrapers)

		cmd := scrape.ScrapeCmd{
			MovieID:          movieID,
			ForceRefresh:     req.Force,
			SelectedScrapers: req.SelectedScrapers,
		}

		wf := deps.getWorkflow()
		if wf == nil {
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: "workflow not available"})
			return
		}
		result, meta, err := wf.Scrape(scrapeCtx, cmd)
		if scrapeCtx.Err() != nil {
			c.JSON(http.StatusGatewayTimeout, contracts.ErrorResponse{Error: "scrape timed out"})
			return
		}
		if err != nil {
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		if result.Status == scrape.StatusFailed {
			errMsg := "No results from selected scrapers"
			if result.Message != "" {
				errMsg = result.Message
			}
			c.JSON(failedScrapeStatus(result), contracts.ErrorResponse{Error: errMsg})
			return
		}

		if pg := deps.getPosterGen(); pg != nil && result.Movie != nil {
			_ = pg.GeneratePoster(evidencePosterContext(c.Request.Context(), scrapeCtx, req.ShowOfflineEvidence), models.SentinelJobID().String(), result.Movie)
		}

		if req.ShowOfflineEvidence && scrapeCtx.Err() != nil {
			c.JSON(http.StatusGatewayTimeout, contracts.ErrorResponse{Error: scrapeCancelledMessage})
			return
		}

		resp := contracts.MovieResponse{Movie: contracts.MovieViewFromModel(result.Movie), OfflineEvidence: result.OfflineEvidence.Clone()}
		if meta.TranslationWarning != nil {
			resp.TranslationWarning = *meta.TranslationWarning
		}
		resp.TranslationWarningCode = meta.TranslationWarningCode
		c.JSON(http.StatusOK, resp)
	}
}
