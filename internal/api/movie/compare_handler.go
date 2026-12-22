package movie

import (
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"

	"github.com/gin-gonic/gin"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/workflow"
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
		if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
			core.WriteError(c, http.StatusBadRequest, "invalid request body: "+err.Error())
			return
		}
		if req.NFOPath == "" {
			core.WriteError(c, http.StatusBadRequest, "nfo_path is required for comparison")
			return
		}

		validatedPath, err := validateNFOPathWithSecurity(req.NFOPath, deps.getSecurityConfig())
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, ErrNFONotFound) {
				status = http.StatusNotFound
			} else if errors.Is(err, ErrNFOAccessDenied) {
				status = http.StatusForbidden
			}
			core.WriteError(c, status, err.Error())
			return
		}

		wf, ok := deps.requireWorkflow(c)
		if !ok {
			return
		}
		resolved, resolveErr := workflow.ResolveSeamStrings(workflow.SeamStringsInput{
			Preset: req.Preset, ScalarStrategy: req.ScalarStrategy, ArrayStrategy: req.ArrayStrategy,
		})
		if core.WriteErrorIf(c, http.StatusBadRequest, resolveErr) {
			return
		}

		compareCtx := c.Request.Context()
		result, err := wf.Compare(compareCtx, workflow.CompareCmd{
			MovieID: movieID, NFOPath: validatedPath,
			ScalarStrategy: resolved.ScalarStrategy, ArrayStrategy: resolved.ArrayStrategy,
			SelectedScrapers: req.SelectedScrapers,
		})
		if compareCtx.Err() != nil {
			core.WriteError(c, http.StatusGatewayTimeout, "compare timed out")
			return
		}
		if err != nil {
			writeCompareError(c, err)
			return
		}

		response := contracts.NFOComparisonResponse{
			MovieID: movieID, NFOExists: result.NFOExists, NFOPath: result.NFOPath,
			NFOData:     contracts.MovieViewFromModel(result.NFOData),
			ScrapedData: contracts.MovieViewFromModel(result.ScrapedData),
			MergedData:  contracts.MovieViewFromModel(result.Movie),
		}
		if result.MergeStats != nil {
			response.MergeStats = &contracts.MergeStatistics{
				TotalFields: result.MergeStats.TotalFields, FromScraper: result.MergeStats.FromScraper,
				FromNFO: result.MergeStats.FromNFO, MergedArrays: result.MergeStats.MergedArrays,
				ConflictsResolved: result.MergeStats.ConflictsResolved, EmptyFields: result.MergeStats.EmptyFields,
			}
		}
		if len(result.Differences) > 0 {
			response.Provenance = make(map[string]contracts.DataSource, len(result.Differences))
			response.Differences = make([]contracts.FieldDifference, len(result.Differences))
			for i, d := range result.Differences {
				response.Provenance[strings.ToLower(d.Field)] = deriveProvenanceSource(d)
				response.Differences[i] = contracts.FieldDifference{
					Field: d.Field, NFOValue: d.NFOValue, ScrapedValue: d.ScrapedValue, MergedValue: d.MergedValue,
				}
			}
		}
		c.JSON(http.StatusOK, response)
	}
}

func writeCompareError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, workflow.ErrInvalidPreset):
		core.WriteError(c, http.StatusBadRequest, err.Error())
	case errors.Is(err, workflow.ErrNFOParseFailed):
		core.WriteError(c, http.StatusInternalServerError, "Failed to parse NFO file")
	case errors.Is(err, workflow.ErrScrapeUnavailable):
		core.WriteError(c, http.StatusGatewayTimeout, "No scraped data available for comparison: scrapers timed out or were unreachable")
	case errors.Is(err, workflow.ErrScrapeFailed), errors.Is(err, workflow.ErrScrapeNoResult):
		core.WriteError(c, http.StatusNotFound, "No scraped data available for comparison")
	default:
		core.WriteError(c, http.StatusInternalServerError, err.Error())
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
	return contracts.DataSource{Source: source}
}
