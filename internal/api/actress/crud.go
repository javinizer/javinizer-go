package actress

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
)

type actressRequest struct {
	DMMID        int    `json:"dmm_id"`
	FirstName    string `json:"first_name"`
	LastName     string `json:"last_name"`
	JapaneseName string `json:"japanese_name"`
	ThumbURL     string `json:"thumb_url"`
	Aliases      string `json:"aliases"`
}

type actressesResponse struct {
	Actresses []models.Actress `json:"actresses"`
	Count     int              `json:"count"`
	Total     int64            `json:"total"`
	Limit     int              `json:"limit"`
	Offset    int              `json:"offset"`
}

var validActressSortColumns = map[string]bool{
	"id": true, "dmm_id": true, "japanese_name": true,
	"first_name": true, "last_name": true,
	"created_at": true, "updated_at": true, "name": true,
}

func normalizeActressRequest(req *actressRequest) {
	req.FirstName = strings.TrimSpace(req.FirstName)
	req.LastName = strings.TrimSpace(req.LastName)
	req.JapaneseName = strings.TrimSpace(req.JapaneseName)
	req.ThumbURL = strings.TrimSpace(req.ThumbURL)
	req.Aliases = strings.TrimSpace(req.Aliases)
}

func validateActressRequest(req *actressRequest) error {
	if req.DMMID < 0 {
		return errors.New("dmm_id must be greater than or equal to 0")
	}
	if req.FirstName == "" && req.JapaneseName == "" {
		return errors.New("either first_name or japanese_name is required")
	}
	return nil
}

func parseSort(c *gin.Context) (string, string, error) {
	sortBy := strings.TrimSpace(strings.ToLower(c.Query("sort_by")))
	sortOrder := strings.TrimSpace(strings.ToLower(c.Query("sort_order")))
	if sortBy == "" {
		sortBy = "name"
	}
	if sortOrder == "" {
		sortOrder = "asc"
	}
	if !validActressSortColumns[sortBy] {
		return "", "", fmt.Errorf("invalid sort_by value: %q", sortBy)
	}
	if sortOrder != "asc" && sortOrder != "desc" {
		return "", "", fmt.Errorf("invalid sort_order value: %q", sortOrder)
	}
	return sortBy, sortOrder, nil
}

func parseActressID(c *gin.Context) (uint, bool) {
	return core.ParsePositiveUintParam(c, "id", "invalid actress id")
}

func findActressByIDParam(c *gin.Context, deps ActressDeps) (*models.Actress, bool) {
	id, ok := parseActressID(c)
	if !ok {
		return nil, false
	}
	actress, err := deps.ActressRepo.FindByID(c.Request.Context(), id)
	if err != nil {
		core.WriteLookupRawError(c, err, actressNotFoundMessage)
		return nil, false
	}
	return actress, true
}

func bindActressRequest(c *gin.Context) (actressRequest, bool) {
	req, ok := core.BindJSON[actressRequest](c)
	if !ok {
		return req, false
	}
	normalizeActressRequest(&req)
	if core.WriteErrorIf(c, http.StatusBadRequest, validateActressRequest(&req)) {
		return req, false
	}
	return req, true
}

func applyActressFields(dst *models.Actress, req actressRequest) {
	dst.DMMID = req.DMMID
	dst.FirstName = req.FirstName
	dst.LastName = req.LastName
	dst.JapaneseName = req.JapaneseName
	dst.ThumbURL = req.ThumbURL
	dst.Aliases = req.Aliases
}

// @Summary List actresses
// @Description Get a paginated list of actresses with optional search query and sorting
// @Tags actress
// @Produce json
// @Param q query string false "Search names or DMM ID"
// @Param filter query string false "Filter actresses: missing_dmm, has_dmm, missing_thumbnail, missing_japanese_name, japanese_name_only, missing_metadata"
// @Param sort_by query string false "Sort column (id, dmm_id, japanese_name, first_name, last_name, created_at, updated_at, name)" default(name)
// @Param sort_order query string false "Sort direction (asc, desc)" default(asc)
// @Param limit query int false "Max results" default(50)
// @Param offset query int false "Skip results" default(0)
// @Param include_translations query string false "Language code to include translations for (e.g., 'en')"
// @Success 200 {object} actressesResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/actresses [get]
func listActresses(deps ActressDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		limit, offset := core.ParsePagination(c, 50, 500)
		query := strings.TrimSpace(c.Query("q"))
		filter := strings.TrimSpace(c.Query("filter"))
		sortBy, sortOrder, err := parseSort(c)
		if core.WriteErrorIf(c, http.StatusBadRequest, err) {
			return
		}
		if filter != "" {
			if _, ok := database.ValidActressFilter(filter); !ok {
				core.WriteError(c, http.StatusBadRequest, fmt.Sprintf("unsupported filter: %s", filter))
				return
			}
		}

		catalogQuery := database.ActressCatalogQuery{
			Query: query, Filter: filter, Limit: limit, Offset: offset, SortBy: sortBy, SortOrder: sortOrder,
		}
		total, err := deps.ActressRepo.CountCatalog(c.Request.Context(), catalogQuery)
		if core.WriteErrorIf(c, http.StatusInternalServerError, err) {
			return
		}
		actresses, err := deps.ActressRepo.ListCatalog(c.Request.Context(), catalogQuery)
		if core.WriteErrorIf(c, http.StatusInternalServerError, err) {
			return
		}

		if includeLang := strings.ToLower(strings.TrimSpace(c.Query("include_translations"))); includeLang != "" {
			actressIDs := core.MapSlice(actresses, func(a models.Actress) uint { return a.ID })
			if transMap, err := deps.safeFindTranslationsByIDs(c.Request.Context(), actressIDs, includeLang); err == nil && transMap != nil {
				for i := range actresses {
					actresses[i].Translations = transMap[actresses[i].ID]
				}
			}
		}

		c.JSON(http.StatusOK, actressesResponse{
			Actresses: actresses, Count: len(actresses), Total: total, Limit: limit, Offset: offset,
		})
	}
}

// @Summary Get actress by ID
// @Description Retrieve a single actress by their database ID
// @Tags actress
// @Produce json
// @Param id path uint true "models.Actress ID"
// @Param include_translations query string false "Language code to include translations for (e.g., 'en')"
// @Success 200 {object} models.Actress
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/actresses/{id} [get]
func getActress(deps ActressDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		actress, ok := findActressByIDParam(c, deps)
		if !ok {
			return
		}
		if includeLang := strings.ToLower(strings.TrimSpace(c.Query("include_translations"))); includeLang != "" {
			if t, err := deps.safeFindTranslationByActress(c.Request.Context(), actress.ID, includeLang); err == nil && t != nil {
				actress.Translations = append(actress.Translations, *t)
			}
		}
		c.JSON(http.StatusOK, actress)
	}
}

// @Summary Create actress
// @Description Create a new actress record with the provided details
// @Tags actress
// @Accept json
// @Produce json
// @Param request body actressRequest true "models.Actress details"
// @Success 201 {object} models.Actress
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/actresses [post]
func createActress(deps ActressDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		req, ok := bindActressRequest(c)
		if !ok {
			return
		}
		actress := &models.Actress{}
		applyActressFields(actress, req)
		if core.WriteErrorIf(c, http.StatusInternalServerError, deps.ActressRepo.Create(c.Request.Context(), actress)) {
			return
		}
		c.JSON(http.StatusCreated, actress)
	}
}

// @Summary Update actress
// @Description Update an existing actress record by ID
// @Tags actress
// @Accept json
// @Produce json
// @Param id path uint true "models.Actress ID"
// @Param request body actressRequest true "Updated actress details"
// @Success 200 {object} models.Actress
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/actresses/{id} [put]
func updateActress(deps ActressDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		existing, ok := findActressByIDParam(c, deps)
		if !ok {
			return
		}
		req, ok := bindActressRequest(c)
		if !ok {
			return
		}
		applyActressFields(existing, req)

		if req.DMMID > 0 {
			dup, err := deps.ActressRepo.FindByDMMID(c.Request.Context(), req.DMMID)
			if err != nil && !database.IsNotFound(err) {
				core.WriteError(c, http.StatusInternalServerError, err.Error())
				return
			}
			if dup != nil && dup.ID != existing.ID {
				core.WriteError(c, http.StatusConflict, fmt.Sprintf("DMM ID %d is already used by actress #%d", req.DMMID, dup.ID))
				return
			}
		}

		if core.WriteErrorIf(c, http.StatusInternalServerError, deps.ActressRepo.Update(c.Request.Context(), existing)) {
			return
		}
		c.JSON(http.StatusOK, existing)
	}
}

// @Summary Delete actress
// @Description Delete an actress record by ID
// @Tags actress
// @Produce json
// @Param id path uint true "models.Actress ID"
// @Success 200 {object} map[string]string
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/actresses/{id} [delete]
func deleteActress(deps ActressDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		existing, ok := findActressByIDParam(c, deps)
		if !ok {
			return
		}
		if core.WriteErrorIf(c, http.StatusInternalServerError, deps.ActressRepo.Delete(c.Request.Context(), existing.ID)) {
			return
		}
		c.JSON(http.StatusOK, gin.H{"message": "actress deleted", "id": existing.ID})
	}
}

type actressesImportRequest struct {
	Actresses            []actressImportItem `json:"actresses"`
	OverwriteNames       bool                `json:"overwrite_names"`
	OverwriteLegacyNames bool                `json:"overwrite_legacy_names"`
}

type actressImportItem struct {
	ID           uint   `json:"id"`
	DMMID        int    `json:"dmm_id"`
	FirstName    string `json:"first_name"`
	LastName     string `json:"last_name"`
	JapaneseName string `json:"japanese_name"`
	ThumbURL     string `json:"thumb_url"`
	Aliases      string `json:"aliases"`
}

type importSummaryResponse = database.ActressImportSummary

func exportActresses(deps ActressDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		const chunkSize = 1000
		offset := 0
		chunk, err := deps.ActressRepo.List(c.Request.Context(), chunkSize, offset)
		if core.WriteInternalErrorIf(c, err) {
			return
		}
		c.Header("Content-Type", "application/json")
		enc := json.NewEncoder(c.Writer)
		if _, err := c.Writer.Write([]byte("[")); err != nil {
			return
		}
		first := true
		for len(chunk) > 0 {
			for _, actress := range chunk {
				if !first {
					if _, err := c.Writer.Write([]byte(",")); err != nil {
						return
					}
				}
				if err := enc.Encode(actress); err != nil {
					return
				}
				first = false
			}
			offset += len(chunk)
			chunk, err = deps.ActressRepo.List(c.Request.Context(), chunkSize, offset)
			if err != nil {
				logging.Errorf("exportActresses: streaming aborted: %v", err)
				return
			}
		}
		_, _ = c.Writer.Write([]byte("]"))
	}
}

func importActresses(deps ActressDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 10<<20)
		req, ok := core.BindJSON[actressesImportRequest](c)
		if !ok {
			return
		}
		if req.OverwriteLegacyNames && !req.OverwriteNames {
			core.WriteError(c, http.StatusBadRequest, "overwrite_legacy_names requires overwrite_names")
			return
		}
		var summary importSummaryResponse
		opts := database.ActressImportOptions{OverwriteNames: req.OverwriteNames, OverwriteLegacyNames: req.OverwriteLegacyNames}

		for _, item := range req.Actresses {
			fields := actressRequest{
				DMMID: item.DMMID, FirstName: item.FirstName, LastName: item.LastName,
				JapaneseName: item.JapaneseName, ThumbURL: item.ThumbURL, Aliases: item.Aliases,
			}
			normalizeActressRequest(&fields)
			if fields.DMMID < 0 || (fields.FirstName == "" && fields.JapaneseName == "" && (!req.OverwriteNames || (item.ID == 0 && item.DMMID == 0))) {
				summary.Errors++
				continue
			}
			incoming := &models.Actress{}
			applyActressFields(incoming, fields)
			if req.OverwriteNames {
				incoming.ID = item.ID
			}
			result, err := deps.ActressRepo.ImportUpsertWithOptions(c.Request.Context(), incoming, opts)
			summary.Record(result, err)
		}

		c.JSON(http.StatusOK, summary)
	}
}

var _ = contracts.ErrorResponse{}
