package movie

import (
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/workflow"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
)

// @Summary Compare NFO with scraped data
// @Description Compare existing NFO file with freshly scraped metadata, showing differences and merge preview
// @Tags movies
// @Accept json
// @Produce json
// @Param id path string true "Movie ID" example:"IPX-535"
// @Param request body contracts.NFOComparisonRequest true "Comparison options"
// @Success 200 {object} contracts.NFOComparisonResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/movies/{id}/compare-nfo [post]
func compareNFO(deps MovieDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		movieID := c.Param("id")

		var req contracts.NFOComparisonRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			if !errors.Is(err, io.EOF) {
				c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "invalid request body: " + err.Error()})
				return
			}
			req = contracts.NFOComparisonRequest{}
		}

		if req.NFOPath == "" {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "nfo_path is required for comparison"})
			return
		}

		validatedPath, err := validateNFOPathWithSecurity(req.NFOPath, deps.getSecurityConfig())
		if err != nil {
			if errors.Is(err, ErrNFONotFound) {
				c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: err.Error()})
			} else if errors.Is(err, ErrNFOAccessDenied) {
				c.JSON(http.StatusForbidden, contracts.ErrorResponse{Error: err.Error()})
			} else {
				c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			}
			return
		}

		wf := deps.getWorkflow()
		if wf == nil {
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: "workflow not available"})
			return
		}

		resolved, resolveErr := workflow.ResolveSeamStrings(workflow.SeamStringsInput{
			Preset:         req.Preset,
			ScalarStrategy: req.ScalarStrategy,
			ArrayStrategy:  req.ArrayStrategy,
		})
		if resolveErr != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: resolveErr.Error()})
			return
		}

		compareCtx := c.Request.Context()
		result, err := wf.Compare(compareCtx, workflow.CompareCmd{
			MovieID:          movieID,
			NFOPath:          validatedPath,
			ScalarStrategy:   resolved.ScalarStrategy,
			ArrayStrategy:    resolved.ArrayStrategy,
			SelectedScrapers: req.SelectedScrapers,
		})
		if compareCtx.Err() != nil {
			c.JSON(http.StatusGatewayTimeout, contracts.ErrorResponse{Error: "compare timed out"})
			return
		}
		if err != nil {
			switch {
			case errors.Is(err, workflow.ErrInvalidPreset):
				c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			case errors.Is(err, workflow.ErrNFOParseFailed):
				c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: "Failed to parse NFO file"})
			case errors.Is(err, workflow.ErrScrapeUnavailable):
				c.JSON(http.StatusGatewayTimeout, contracts.ErrorResponse{Error: "No scraped data available for comparison: scrapers timed out or were unreachable"})
			case errors.Is(err, workflow.ErrScrapeFailed), errors.Is(err, workflow.ErrScrapeNoResult):
				c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: "No scraped data available for comparison"})
			case errors.Is(err, workflow.ErrMergeFailed):
				c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: err.Error()})
			default:
				c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: err.Error()})
			}
			return
		}

		response := contracts.NFOComparisonResponse{
			MovieID:     movieID,
			NFOExists:   result.NFOExists,
			NFOPath:     result.NFOPath,
			NFOData:     contracts.MovieViewFromModel(result.NFOData),
			ScrapedData: contracts.MovieViewFromModel(result.ScrapedData),
			MergedData:  contracts.MovieViewFromModel(result.Movie),
		}

		if len(result.Differences) > 0 {
			apiProvenance := make(map[string]contracts.DataSource, len(result.Differences))
			for _, d := range result.Differences {
				source := deriveProvenanceSource(d)
				apiProvenance[strings.ToLower(d.Field)] = source
			}
			response.Provenance = apiProvenance
		}

		if result.MergeStats != nil {
			response.MergeStats = &contracts.MergeStatistics{
				TotalFields:       result.MergeStats.TotalFields,
				FromScraper:       result.MergeStats.FromScraper,
				FromNFO:           result.MergeStats.FromNFO,
				MergedArrays:      result.MergeStats.MergedArrays,
				ConflictsResolved: result.MergeStats.ConflictsResolved,
				EmptyFields:       result.MergeStats.EmptyFields,
			}
		}

		if len(result.Differences) > 0 {
			response.Differences = make([]contracts.FieldDifference, len(result.Differences))
			for i, d := range result.Differences {
				response.Differences[i] = contracts.FieldDifference{
					Field:        d.Field,
					NFOValue:     d.NFOValue,
					ScrapedValue: d.ScrapedValue,
					MergedValue:  d.MergedValue,
				}
			}
		}

		c.JSON(http.StatusOK, response)
	}
}

func deriveProvenanceSource(d workflow.FieldDifference) contracts.DataSource {
	source := "merged"
	switch {
	case reflect.DeepEqual(d.MergedValue, d.NFOValue):
		source = "nfo"
	case reflect.DeepEqual(d.MergedValue, d.ScrapedValue):
		source = "scraper"
	}
	return contracts.DataSource{
		Source: source,
	}
}
