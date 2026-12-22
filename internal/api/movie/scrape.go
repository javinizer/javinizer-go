package movie

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

func redactURLCredentials(input string) string {
	u, err := url.Parse(input)
	if err != nil {
		return "redacted"
	}
	if u.Host == "" {
		if strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https") {
			return "redacted"
		}
		return input
	}
	if u.User != nil {
		u.User = url.UserPassword("redacted", "redacted")
	}
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

func failedScrapeStatus(result *scrape.ScrapeResult) int {
	if result.FailureKind == models.ScraperErrorKindUnavailable {
		return http.StatusGatewayTimeout
	}
	return http.StatusNotFound
}

func (d MovieDeps) beginEvidenceForRequest(c *gin.Context, showOfflineEvidence bool) (context.Context, func(), bool) {
	scrapeCtx, releaseEvidence, err := d.beginEvidence(c.Request.Context(), showOfflineEvidence)
	if core.WriteErrorIf(c, http.StatusServiceUnavailable, err) {
		return nil, nil, false
	}
	if showOfflineEvidence && scrapeCtx.Err() != nil {
		releaseEvidence()
		core.WriteError(c, http.StatusGatewayTimeout, scrapeCancelledMessage)
		return nil, nil, false
	}
	return scrapeCtx, releaseEvidence, true
}

func (d MovieDeps) requireWorkflow(c *gin.Context) (workflow.WorkflowInterface, bool) {
	wf := d.getWorkflow()
	if wf == nil {
		core.WriteError(c, http.StatusInternalServerError, "workflow not available")
		return nil, false
	}
	return wf, true
}

func (d MovieDeps) recordScrapeHistory(scrapeCtx context.Context, showOfflineEvidence bool, movieID, rawInput string, status models.HistoryStatus, errMsg string) {
	if d.HistoryRepo == nil {
		return
	}
	auditCtx, auditCancel := context.WithTimeout(evidenceAuditContext(scrapeCtx, showOfflineEvidence), 5*time.Second)
	defer auditCancel()
	_ = d.HistoryRepo.Create(auditCtx, &models.History{
		MovieID:      movieID,
		Operation:    models.HistoryOpScrape,
		OriginalPath: redactURLCredentials(rawInput),
		Status:       status,
		ErrorMessage: errMsg,
	})
}

func (d MovieDeps) finalizeScrapePoster(c *gin.Context, scrapeCtx context.Context, showOfflineEvidence bool, movie *models.Movie) bool {
	if pg := d.getPosterGen(); pg != nil && movie != nil {
		_ = pg.GeneratePoster(evidencePosterContext(c.Request.Context(), scrapeCtx, showOfflineEvidence), models.SentinelJobID().String(), movie)
	}
	if showOfflineEvidence && scrapeCtx.Err() != nil {
		core.WriteError(c, http.StatusGatewayTimeout, scrapeCancelledMessage)
		return false
	}
	return true
}

func derefTranslationWarning(w *string) string {
	if w == nil {
		return ""
	}
	return *w
}

// @Summary Scrape movie metadata
// @Description Scrape metadata from configured sources and cache in database
// @Tags movies
// @Accept json
// @Produce json
// @Param request body contracts.ScrapeRequest true "Movie ID to scrape"
// @Success 200 {object} contracts.ScrapeResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/scrape [post]
func scrapeMovie(deps MovieDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		req, ok := core.BindJSON[contracts.ScrapeRequest](c)
		if !ok {
			return
		}
		scrapeCtx, releaseEvidence, ok := deps.beginEvidenceForRequest(c, req.ShowOfflineEvidence)
		if !ok {
			return
		}
		defer releaseEvidence()

		req.ID = strings.TrimSpace(req.ID)
		if req.ID == "" {
			core.WriteError(c, http.StatusBadRequest, "id is required")
			return
		}
		if c.Request.Context().Err() != nil {
			core.WriteError(c, http.StatusServiceUnavailable, "Request cancelled by client")
			return
		}

		wf, ok := deps.requireWorkflow(c)
		if !ok {
			return
		}
		cmd := scrape.ScrapeCmd{RawInput: req.ID, ForceRefresh: req.Force, SelectedScrapers: req.SelectedScrapers}
		result, meta, err := wf.Scrape(scrapeCtx, cmd)
		safeInput := redactURLCredentials(cmd.RawInput)
		if scrapeCtx.Err() != nil {
			if !errors.Is(scrapeCtx.Err(), context.Canceled) {
				deps.recordScrapeHistory(scrapeCtx, req.ShowOfflineEvidence, safeInput, cmd.RawInput, models.HistoryStatusFailed, "scrape timed out")
			}
			core.WriteError(c, http.StatusGatewayTimeout, "scrape timed out")
			return
		}
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				deps.recordScrapeHistory(scrapeCtx, req.ShowOfflineEvidence, safeInput, cmd.RawInput, models.HistoryStatusFailed, scrape.RedactEmbeddedURLs(err.Error()))
			}
			core.WriteError(c, http.StatusInternalServerError, err.Error())
			return
		}
		if result.Status == scrape.StatusFailed {
			errMsg := "Movie not found"
			if result.Message != "" {
				errMsg = scrape.RedactEmbeddedURLs(result.Message)
			}
			movieID := safeInput
			for _, sr := range result.ScraperResults {
				if sr.ID != "" {
					movieID = sr.ID
					break
				}
			}
			deps.recordScrapeHistory(scrapeCtx, req.ShowOfflineEvidence, movieID, cmd.RawInput, models.HistoryStatusFailed, errMsg)
			core.WriteError(c, failedScrapeStatus(result), errMsg)
			return
		}

		if result.Movie != nil {
			deps.recordScrapeHistory(scrapeCtx, req.ShowOfflineEvidence, result.Movie.ID, cmd.RawInput, models.HistoryStatusSuccess, "")
		}
		if !deps.finalizeScrapePoster(c, scrapeCtx, req.ShowOfflineEvidence, result.Movie) {
			return
		}

		sourcesUsed := len(result.ScraperResults)
		if result.Cached {
			sourcesUsed = 0
		}
		c.JSON(http.StatusOK, contracts.ScrapeResponse{
			OfflineEvidence:        result.OfflineEvidence.Clone(),
			Cached:                 result.Cached,
			Movie:                  contracts.MovieViewFromModel(result.Movie),
			SourcesUsed:            sourcesUsed,
			TranslationWarning:     derefTranslationWarning(meta.TranslationWarning),
			TranslationWarningCode: meta.TranslationWarningCode,
		})
	}
}

// @Summary Get movie by ID
// @Description Retrieve movie metadata from cache by ID, optionally with provenance information
// @Tags movies
// @Produce json
// @Param id path string true "Movie ID" example:"IPX-535"
// @Success 200 {object} contracts.MovieResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Router /api/v1/movies/{id} [get]
func getMovie(deps MovieDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		movie, err := deps.FindByID(c.Request.Context(), c.Param("id"))
		if err != nil {
			core.WriteLookupError(c, err, "Movie not found")
			return
		}
		c.JSON(http.StatusOK, contracts.MovieResponse{Movie: contracts.MovieViewFromModel(movie)})
	}
}

// @Summary List cached movies
// @Description Get a paginated list of all movies cached in the database. Supports pagination via limit and offset query parameters. Returns movie count and basic metadata.
// @Tags movies
// @Produce json
// @Param limit query int false "Max number of movies to return" example:"20"
// @Param offset query int false "Number of movies to skip" example:"0"
// @Success 200 {object} contracts.MoviesResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/movies [get]
func listMovies(deps MovieDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		limit, offset := core.ParsePagination(c, 20, 500)
		movies, err := deps.List(c.Request.Context(), limit, offset)
		if core.WriteErrorIf(c, http.StatusInternalServerError, err) {
			return
		}
		c.JSON(http.StatusOK, contracts.MoviesResponse{
			Movies: contracts.MovieViewSliceFromModels(movies), Count: len(movies),
		})
	}
}
