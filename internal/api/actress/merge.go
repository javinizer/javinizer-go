package actress

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/database"
)

func writeActressMergeError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, database.ErrActressMergeInvalidPolicy),
		errors.Is(err, database.ErrActressMergeInvalidID),
		errors.Is(err, database.ErrActressMergeSameID),
		errors.Is(err, database.ErrActressMergeInvalidField),
		errors.Is(err, database.ErrActressMergeInvalidDecision):
		core.WriteError(c, http.StatusBadRequest, err.Error())
	case database.IsNotFound(err):
		core.WriteError(c, http.StatusNotFound, actressNotFoundMessage)
	case errors.Is(err, database.ErrActressMergeUniqueConstraint):
		core.WriteError(c, http.StatusConflict, err.Error())
	default:
		core.RespondInternalError(c, err)
	}
}

// @Summary Preview actress merge
// @Description Build a merge preview and field conflict set for target/source actress IDs.
// @Tags actress
// @Accept json
// @Produce json
// @Param request body contracts.ActressMergePreviewRequest true "Merge preview request"
// @Success 200 {object} contracts.ActressMergePreviewResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 409 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/actresses/merge/preview [post]
func previewActressMerge(deps ActressDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		req, ok := core.BindJSON[contracts.ActressMergePreviewRequest](c)
		if !ok {
			return
		}
		preview, err := database.PreviewActressMerge(c.Request.Context(), deps.ActressRepo, req.TargetID, req.SourceID, database.ActressMergeOptions{Policy: req.Policy, Resolutions: req.Resolutions})
		if err != nil {
			writeActressMergeError(c, err)
			return
		}
		conflicts := core.MapSlice(preview.Conflicts, func(conflict database.ActressMergeConflict) contracts.ActressMergeConflict {
			return contracts.ActressMergeConflict{
				Field: conflict.Field, TargetValue: conflict.TargetValue,
				SourceValue: conflict.SourceValue, DefaultResolution: conflict.DefaultResolution,
			}
		})
		c.JSON(http.StatusOK, contracts.ActressMergePreviewResponse{
			Policy: preview.Policy, Fields: preview.Fields, Target: preview.Target, Source: preview.Source,
			ProposedMerged: preview.ProposedMerged, Conflicts: conflicts, DefaultResolutions: preview.DefaultResolutions,
		})
	}
}

// @Summary Merge duplicated actresses
// @Description Merge a source actress into a target actress with field-level target/source resolutions.
// @Tags actress
// @Accept json
// @Produce json
// @Param request body contracts.ActressMergeRequest true "Merge request"
// @Success 200 {object} contracts.ActressMergeResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 409 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/actresses/merge [post]
func mergeActresses(deps ActressDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		req, ok := core.BindJSON[contracts.ActressMergeRequest](c)
		if !ok {
			return
		}
		result, err := database.ApplyActressMerge(c.Request.Context(), deps.ActressRepo, req.TargetID, req.SourceID, database.ActressMergeOptions{Policy: req.Policy, Resolutions: req.Resolutions})
		if err != nil {
			writeActressMergeError(c, err)
			return
		}
		c.JSON(http.StatusOK, contracts.ActressMergeResponse{
			MergedActress: result.MergedActress, MergedFromID: result.MergedFromID,
			UpdatedMovies: result.UpdatedMovies, ConflictsResolved: result.ConflictsResolved, AliasesAdded: result.AliasesAdded,
		})
	}
}
