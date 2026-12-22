package batch

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker"
)

func beginBatchRescrapeEvidence(c *gin.Context, rt *core.APIRuntime, showOfflineEvidence bool, count int) (context.Context, func(), bool) {
	scrapeCtx, releaseEvidence, err := rt.BeginOfflineScrapeEvidenceForFiles(c.Request.Context(), showOfflineEvidence, count)
	if core.WriteErrorIf(c, http.StatusServiceUnavailable, err) {
		return nil, nil, false
	}
	if showOfflineEvidence && scrapeCtx.Err() != nil {
		releaseEvidence()
		core.WriteError(c, http.StatusServiceUnavailable, "scrape cancelled")
		return nil, nil, false
	}
	return scrapeCtx, releaseEvidence, true
}

func newRescrapeOrchestrator(rt *core.APIRuntime, snap *core.RuntimeSnapshot, broadcast ProgressBroadcaster) *RescrapeOrchestrator {
	return NewRescrapeOrchestrator(RescrapeDeps{
		JobStore:  rt.Deps().GetJobStore(),
		WfFactory: &apiWorkflowFactory{snap: snap},
		Persist:   rt.Deps().GetJobStore(),
		Broadcast: broadcast,
		ServerCtx: rt.ServerCtx(),
	})
}

// @Summary Rescrape movie in batch job
// @Description Rescrape a specific movie within a batch job using selected scrapers or manual search input
// @Tags web
// @Accept json
// @Produce json
// @Param id path string true "Job ID"
// @Param resultId path string true "Result ID"
// @Param request body contracts.BatchRescrapeRequest true "Rescrape options"
// @Success 200 {object} contracts.BatchRescrapeResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 409 {object} contracts.ErrorResponse
// @Failure 410 {object} contracts.ErrorResponse
// @Failure 422 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/batch/{id}/results/{resultId}/rescrape [post]
func rescrapeBatchMovie(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		resultID := c.Param("resultId")
		var req contracts.BatchRescrapeRequest
		if core.WriteErrorIf(c, http.StatusBadRequest, bindSingleJSON(c, &req)) {
			return
		}
		admitted, admissionErr := rt.AdmitOfflineEvidenceOperation(req.ShowOfflineEvidence)
		if core.WriteErrorIf(c, http.StatusServiceUnavailable, admissionErr) {
			return
		}
		defer admitted()

		if httpStatus, errMsg := validateRescrapeRequest(&req); errMsg != "" {
			writeErrorResponse(c, httpStatus, false, errMsg)
			return
		}
		ctrlJob, lease, ok := acquireRescrapeJob(c, rt.Deps().GetJobStore(), c.Param("id"), true)
		if !ok {
			return
		}
		defer lease()

		snap, snapErr := snapshotForJob(c.Request.Context(), rt, ctrlJob)
		if core.WriteInternalErrorIf(c, snapErr) {
			return
		}

		logging.Infof("Batch rescrape request for job %s, result %s: scrapers=%v, manual_input=%s, force=%v",
			ctrlJob.GetID(), resultID, req.SelectedScrapers, scrape.RedactURLQuery(req.ManualSearchInput), req.Force)

		result, filePath, found := ctrlJob.GetFileResultByResultID(resultID)
		if !found {
			core.WriteError(c, http.StatusNotFound, fmt.Sprintf("Result %s not found in job", resultID))
			return
		}
		movieID := result.FileMatchInfo.MovieID
		if result.Movie != nil && result.Movie.ID != "" {
			movieID = result.Movie.ID
		}
		if statusSnap := ctrlJob.GetStatus(); rescrapeNotAllowed(statusSnap) {
			writeRescrapeUnavailable(c, statusSnap.Status, statusSnap.IsDeleted)
			return
		}

		scrapeCtx, releaseEvidence, ok := beginBatchRescrapeEvidence(c, rt, req.ShowOfflineEvidence, 1)
		if !ok {
			return
		}
		defer releaseEvidence()

		if snap.BatchJobFactory() == nil {
			core.WriteError(c, http.StatusServiceUnavailable, factoryUnavailableMessage)
			return
		}
		rescrapeResult, err := newRescrapeOrchestrator(rt, snap, nil).Rescrape(scrapeCtx, ctrlJob.GetID(), movieID, filePath, &req)
		if err != nil {
			writeRescrapeOpError(c, err)
			return
		}

		rr := rescrapeResult.RescrapeResult
		switch rr.Status {
		case models.RescrapeStatusGone:
			writeErrorResponse(c, http.StatusGone, true, "Job was deleted during rescrape")
			return
		case models.RescrapeStatusConflict:
			writeErrorResponse(c, http.StatusConflict, true, "File was concurrently rescraped, discarding stale result")
			return
		case models.RescrapeStatusFailed:
			core.WriteError(c, http.StatusUnprocessableEntity, fmt.Sprintf("Rescrape failed: %s", rr.Error))
			return
		}

		logging.Infof("[Rescrape] Verified update for job %s, result %s (movieID=%s): status=%s",
			ctrlJob.GetID(), resultID, movieID, rr.Status)

		c.JSON(http.StatusOK, contracts.BatchRescrapeResponse{
			Movie:                  contracts.MovieViewFromModel(rr.Movie),
			OfflineEvidence:        rr.OfflineEvidence.Clone(),
			FieldSources:           rr.FieldSources,
			ActressSources:         rr.ActressSources,
			TranslationWarning:     rr.TranslationWarning,
			TranslationWarningCode: rr.TranslationWarningCode,
			Revision:               rr.Revision,
			Revisions:              rr.Revisions,
		})
	}
}

func writeRescrapeOpError(c *gin.Context, err error) {
	var cfe *worker.EditAdmissionConflictError
	if errors.As(err, &cfe) {
		writeErrorResponse(c, http.StatusConflict, true, cfe.Error())
		return
	}
	core.WriteError(c, http.StatusInternalServerError, fmt.Sprintf("Rescrape failed: %v", err))
}

func acquireRescrapeJob(c *gin.Context, jobStore worker.JobStoreInterface, jobID string, notFoundSkipped bool) (worker.ControlledJob, func(), bool) {
	ctrlJob, lease, err := jobStore.AcquireRescrapeAccess(jobID)
	if err == nil {
		return ctrlJob, lease, true
	}
	switch {
	case errors.Is(err, worker.ErrJobGone):
		writeRescrapeUnavailable(c, "", true)
	case errors.Is(err, worker.ErrJobNotFound):
		writeErrorResponse(c, http.StatusNotFound, notFoundSkipped, jobNotFoundMessage)
	default:
		status := models.JobStatusPending
		var busy *worker.EditPhaseBusyError
		if errors.As(err, &busy) {
			status = busy.Status
		}
		writeRescrapeUnavailable(c, status, false)
	}
	return nil, nil, false
}

func writeRescrapeUnavailable(c *gin.Context, status models.JobStatus, deleted bool) {
	if deleted {
		writeErrorResponse(c, http.StatusGone, true, "Job has been deleted")
		return
	}
	writeErrorResponse(c, http.StatusConflict, false, fmt.Sprintf("Cannot rescrape %s job", status))
}
