package events

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	_ "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
)

var validEventTypes = map[models.EventCategory]bool{
	models.EventCategoryScraper: true, models.EventCategoryOrganize: true, models.EventCategorySystem: true,
}

var validSeverities = map[models.EventSeverity]bool{
	models.SeverityDebug: true, models.SeverityInfo: true, models.SeverityWarn: true, models.SeverityError: true,
}

type eventListResponse struct {
	Events []models.Event `json:"events"`
	Total  int64          `json:"total"`
}

func parseOptionalRFC3339(c *gin.Context, param, errMsg string) (*time.Time, bool) {
	raw := c.Query(param)
	if raw == "" {
		return nil, true
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if core.WriteErrorMsgIf(c, http.StatusBadRequest, err, errMsg) {
		return nil, false
	}
	return &parsed, true
}

// @Summary List events
// @Description Get a paginated list of structured events with composable type, severity, source, and date range filters
// @Tags events
// @Produce json
// @Param type query string false "Filter by event type (scraper, organize, system)"
// @Param severity query string false "Filter by severity (debug, info, warn, error)"
// @Param source query string false "Filter by source (e.g., r18dev, organizer, server)"
// @Param start query string false "Start date (ISO 8601, e.g., 2026-01-01T00:00:00Z)"
// @Param end query string false "End date (ISO 8601, e.g., 2026-01-31T23:59:59Z)"
// @Param limit query int false "Max events to return (default 50, max 200)" default(50)
// @Param offset query int false "Offset for pagination" default(0)
// @Success 200 {object} eventListResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/events [get]
func listEvents(eventRepo database.EventRepositoryInterface) gin.HandlerFunc {
	return func(c *gin.Context) {
		eventType := models.EventCategory(c.Query("type"))
		if eventType != "" && !validEventTypes[eventType] {
			core.WriteError(c, http.StatusBadRequest, "Invalid type filter. Must be one of: scraper, organize, system")
			return
		}
		severity := models.EventSeverity(c.Query("severity"))
		if severity != "" && !validSeverities[severity] {
			core.WriteError(c, http.StatusBadRequest, "Invalid severity filter. Must be one of: debug, info, warn, error")
			return
		}
		source := c.Query("source")
		if source != "" && len(strings.TrimSpace(source)) == 0 {
			core.WriteError(c, http.StatusBadRequest, "Source filter must not be empty")
			return
		}

		start, ok := parseOptionalRFC3339(c, "start", "Invalid start date format. Use ISO 8601 (e.g., 2026-01-01T00:00:00Z)")
		if !ok {
			return
		}
		end, ok := parseOptionalRFC3339(c, "end", "Invalid end date format. Use ISO 8601 (e.g., 2026-01-31T23:59:59Z)")
		if !ok {
			return
		}

		limit, offset := core.ParsePagination(c, 50, 200)
		filter := EventFilter{EventType: eventType, Severity: severity, Source: source, Start: start, End: end}

		events, err := eventRepo.FindFiltered(c.Request.Context(), filter, limit, offset)
		if core.WriteErrorMsgIf(c, http.StatusInternalServerError, err, "Failed to retrieve events") {
			return
		}
		total, err := eventRepo.CountFiltered(c.Request.Context(), filter)
		if core.WriteErrorMsgIf(c, http.StatusInternalServerError, err, "Failed to count events") {
			return
		}
		if events == nil {
			events = []models.Event{}
		}
		c.JSON(http.StatusOK, eventListResponse{Events: events, Total: total})
	}
}
