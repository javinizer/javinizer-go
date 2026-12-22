package history

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	_ "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/database"
)

// @Summary Delete a history record
// @Description Delete a single history record by ID
// @Tags history
// @Produce json
// @Param id path int true "History record ID"
// @Success 200 {object} map[string]string
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/history/{id} [delete]
func deleteHistory(repo database.HistoryRepositoryInterface) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, err := strconv.ParseUint(c.Param("id"), 10, 32)
		if core.WriteErrorMsgIf(c, http.StatusBadRequest, err, "Invalid history ID") {
			return
		}
		if _, err := repo.FindByID(c.Request.Context(), uint(id)); err != nil {
			if database.IsNotFound(err) {
				core.WriteError(c, http.StatusNotFound, "History record not found")
			} else {
				core.WriteError(c, http.StatusInternalServerError, retrieveHistoryErrorMessage)
			}
			return
		}
		if core.WriteErrorMsgIf(c, http.StatusInternalServerError, repo.Delete(c.Request.Context(), uint(id)), "Failed to delete history record") {
			return
		}
		core.WriteOKMessage(c, "History record deleted")
	}
}

// @Summary Delete history records in bulk
// @Description Delete multiple history records based on criteria
// @Tags history
// @Produce json
// @Param older_than_days query int false "Delete records older than N days"
// @Param movie_id query string false "Delete all records for a specific movie"
// @Success 200 {object} DeleteHistoryBulkResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/history [delete]
func deleteHistoryBulk(repo database.HistoryRepositoryInterface) gin.HandlerFunc {
	return func(c *gin.Context) {
		olderThanDaysStr := c.Query("older_than_days")
		movieID := c.Query("movie_id")

		if olderThanDaysStr == "" && movieID == "" {
			core.WriteError(c, http.StatusBadRequest, "Must specify either older_than_days or movie_id")
			return
		}
		if olderThanDaysStr != "" && movieID != "" {
			core.WriteError(c, http.StatusBadRequest, "Cannot specify both older_than_days and movie_id")
			return
		}

		ctx := c.Request.Context()
		var deleted int64
		if movieID != "" {
			count, err := repo.CountFiltered(ctx, database.HistoryFilter{MovieID: movieID})
			if core.WriteErrorMsgIf(c, http.StatusInternalServerError, err, "Failed to delete history") {
				return
			}
			if core.WriteErrorMsgIf(c, http.StatusInternalServerError, repo.DeleteByMovieID(ctx, movieID), "Failed to delete history") {
				return
			}
			deleted = count
		} else {
			days, err := strconv.Atoi(olderThanDaysStr)
			if err != nil || days < 1 {
				core.WriteError(c, http.StatusBadRequest, "Invalid older_than_days value")
				return
			}
			countBefore, err := repo.Count(ctx)
			if core.WriteErrorMsgIf(c, http.StatusInternalServerError, err, countHistoryErrorMessage) {
				return
			}
			if core.WriteErrorMsgIf(c, http.StatusInternalServerError, repo.DeleteOlderThan(ctx, time.Now().AddDate(0, 0, -days)), "Failed to delete history") {
				return
			}
			countAfter, err := repo.Count(ctx)
			if core.WriteErrorMsgIf(c, http.StatusInternalServerError, err, countHistoryErrorMessage) {
				return
			}
			deleted = countBefore - countAfter
		}

		c.JSON(http.StatusOK, DeleteHistoryBulkResponse{Deleted: deleted})
	}
}
