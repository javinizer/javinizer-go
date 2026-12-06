package batch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/api/apperrors"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

// batchScrape godoc
// @Summary Batch scrape movies
// @Description Scrape metadata for multiple movies in batch. Automatically discovers and includes all parts of multi-part files.
// @Tags web
// @Accept json
// @Produce json
// @Param request body contracts.BatchScrapeRequest true "Batch scrape parameters"
// @Success 200 {object} contracts.BatchScrapeResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Router /api/v1/batch/scrape [post]
func batchScrape(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		// Bound the request body (security F1): a body over 10MB is rejected before
		// JSON parsing. Mirrors actress/genre handlers; stdlib-enforced.
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 10<<20)

		var req contracts.BatchScrapeRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		admitted, err := rt.AdmitOfflineEvidenceOperation(req.ShowOfflineEvidence)
		if err != nil {
			c.JSON(http.StatusServiceUnavailable, contracts.ErrorResponse{Error: err.Error()})
			return
		}
		defer admitted()

		// Security: Validate all submitted files against directory security settings
		deps := rt.Deps()
		snap, snapErr := rt.SnapshotForProfile(c.Request.Context(), req.ProfileID)
		if snapErr != nil {
			if errors.Is(snapErr, core.ErrProfileNotFound) {
				c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: "profile not found"})
				return
			}
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: snapErr.Error()})
			return
		}
		apiCfg := snap.APIConfig()
		secCfg := apiCfg.SecurityConfig()
		validator := core.NewPathValidatorWithUNC(deps.GetFs(), secCfg.AllowedDirectories, secCfg.DeniedDirectories, secCfg.AllowUNC, secCfg.AllowedUNCServers)
		for _, filePath := range req.Files {
			if _, err := validator.ValidateFile(filePath); err != nil && !apperrors.IsPathError(err, apperrors.ErrPathNotExist) {
				c.JSON(http.StatusForbidden, contracts.ErrorResponse{Error: "Access denied to requested directory"})
				return
			}
		}

		// Sanitize + validate per-file manual inputs (scheme, CanHandleURL, length,
		// count) before starting the job; the sanitized map is what reaches the scrape.
		sanitizedManualInputs, err := validateAndSanitizeManualInputs(req.ManualInputs, req.Files, snap.Registry(), snap.Matcher())
		if err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		var update *bool
		if req.Has("update") {
			update = &req.Update
		}
		output, err := StartScrapeUseCase(c.Request.Context(), rt, StartScrapeInput{
			Files:               req.Files,
			ShowOfflineEvidence: req.ShowOfflineEvidence,
			Destination:         req.Destination,
			OperationMode:       req.OperationMode,
			Preset:              req.Preset,
			ScalarStrategy:      req.ScalarStrategy,
			ArrayStrategy:       req.ArrayStrategy,
			Update:              update,
			ApplyPlan:           req.ApplyPlan,
			MirrorPresence: planMirrors{
				destinationPresent: req.Has("destination"),
				operationPresent:   req.Has("operation_mode"),
				presetPresent:      req.Has("preset"),
				scalarPresent:      req.Has("scalar_strategy"),
				arrayPresent:       req.Has("array_strategy"),
				updatePresent:      req.Has("update"),
			},
			SelectedScrapers: req.SelectedScrapers,
			Strict:           req.Strict,
			Force:            req.Force,
			ManualInputs:     sanitizedManualInputs,
			ProfileID:        req.ProfileID,
		})
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, core.ErrProfileNotFound) {
				status = http.StatusNotFound
			} else if req.ShowOfflineEvidence && (errors.Is(err, core.ErrOfflineEvidenceShuttingDown) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
				status = http.StatusServiceUnavailable
			}
			c.JSON(status, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		c.JSON(http.StatusOK, contracts.BatchScrapeResponse{
			JobID: output.JobID,
		})
	}
}

// getBatchJob godoc
// @Summary Get batch job status
// @Description Retrieve the status of a batch scraping job
// @Tags web
// @Produce json
// @Param id path string true "Job ID"
// @Success 200 {object} contracts.BatchJobResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Router /api/v1/batch/{id} [get]
func getBatchJob(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		deps := rt.Deps()
		jobID := c.Param("id")
		includeData := c.Query("include_data") == "true"

		if includeData {
			getBatchJobFull(rt, deps, c, jobID)
		} else {
			getBatchJobSlim(deps, c, jobID)
		}
	}
}

func getBatchJobFull(rt *core.APIRuntime, deps *core.APIDeps, c *gin.Context, jobID string) {
	job, ok := deps.GetJobStore().GetJob(jobID)
	if !ok {
		c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: jobNotFoundMessage, Code: jobNotFoundCode, Params: map[string]any{jobIDKey: jobID}})
		return
	}

	logging.Debugf("[GET /batch/%s] Returning full job with %d results, completed=%d, failed=%d",
		jobID, len(job.Results), job.Completed, job.Failed)

	if err := refreshBatchJobMovies(c, deps, job); err != nil {
		c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: fmt.Sprintf("failed to refresh batch movie projections: %v", err)})
		return
	}
	resp := buildBatchJobResponse(job)
	projectJobDisplayTitles(c.Request.Context(), rt, job, resp)
	enrichBatchJobResponse(c.Request.Context(), deps, resp)
	c.JSON(http.StatusOK, resp)
}

func projectJobDisplayTitles(ctx context.Context, rt *core.APIRuntime, job *worker.BatchJobStatus, resp *contracts.BatchJobResponse) {
	if rt == nil || job == nil || resp == nil {
		return
	}
	if job.Status == models.JobStatusOrganized || job.Status == models.JobStatusReverted {
		return
	}
	snap, err := snapshotForJobID(ctx, rt, job.ID.String())
	if err != nil || snap == nil {
		return
	}
	factory, err := snap.WorkflowFactory()
	if err != nil || factory == nil {
		return
	}
	for filePath, result := range job.Results {
		if result == nil || result.Movie == nil {
			continue
		}
		respResult := resp.Results[filePath]
		if respResult == nil || respResult.Movie == nil {
			continue
		}
		respResult.Movie.DisplayTitle = factory.RenderDisplayTitle(ctx, result.Movie)
	}
}

func refreshBatchJobMovies(c *gin.Context, deps *core.APIDeps, job *worker.BatchJobStatus) error {
	if deps == nil || deps.Repos.MovieProjectionRepo == nil || job == nil {
		return nil
	}
	contentIDs := make([]string, 0, len(job.Results)*2)
	canonicalIDs := make([]string, 0, len(job.Results)*2)
	for _, result := range job.Results {
		if result == nil || result.Movie == nil {
			continue
		}
		resultContentIDs, resultCanonicalIDs := movieProjectionLookupIDs(result.Movie, result.FileMatchInfo.MovieID)
		contentIDs = append(contentIDs, resultContentIDs...)
		canonicalIDs = append(canonicalIDs, resultCanonicalIDs...)
	}
	projection, err := deps.Repos.MovieProjectionRepo.FindAuthoritativeProjections(c.Request.Context(), contentIDs, canonicalIDs)
	if err != nil {
		return err
	}
	type refreshedResult struct {
		filePath string
		result   *resultstore.MovieResult
	}
	refreshed := make([]refreshedResult, 0, len(job.Results))
	for filePath, result := range job.Results {
		if result == nil || result.Movie == nil {
			continue
		}
		current := findAuthoritativeMovieProjection(projection, result.Movie, result.FileMatchInfo.MovieID)
		if current == nil {
			continue
		}
		copyResult := *result
		copyMovie := result.Movie.Clone()
		authority := current.Clone()
		copyMovie.Actresses = authority.Actresses
		copyMovie.Credits = authority.Credits
		copyMovie.UpdatedAt = authority.UpdatedAt
		copyResult.Movie = copyMovie
		refreshed = append(refreshed, refreshedResult{filePath: filePath, result: &copyResult})
	}
	if len(refreshed) == 0 {
		return nil
	}
	live, ok := deps.GetJobStore().GetBatchJob(string(job.ID))
	if !ok {
		return fmt.Errorf("job %s vanished during authoritative movie refresh", job.ID)
	}
	marker, ok := live.(interface{ MarkPersistedMovie(string, string, uint64) })
	if !ok {
		return fmt.Errorf("job %s cannot record authoritative movie refresh", job.ID)
	}
	for _, item := range refreshed {
		marker.MarkPersistedMovie(item.filePath, item.result.ResultID, item.result.Revision)
	}
	for _, item := range refreshed {
		job.Results[item.filePath] = item.result
	}
	return nil
}

func getBatchJobSlim(deps *core.APIDeps, c *gin.Context, jobID string) {
	status, ok := deps.GetJobStore().GetJob(jobID)
	if !ok {
		c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: jobNotFoundMessage, Code: jobNotFoundCode, Params: map[string]any{jobIDKey: jobID}})
		return
	}

	logging.Debugf("[GET /batch/%s] Returning slim job with %d results, completed=%d, failed=%d",
		jobID, len(status.Results), status.Completed, status.Failed)

	resp := buildBatchJobSlimResponse(status)
	enrichBatchJobSlimResponse(c.Request.Context(), deps, resp)
	c.JSON(http.StatusOK, resp)
}

// cancelBatchJob godoc
// @Summary Cancel batch job
// @Description Cancel a running batch scraping job
// @Tags web
// @Produce json
// @Param id path string true "Job ID"
// @Success 200 {object} map[string]string
// @Failure 404 {object} contracts.ErrorResponse
// @Router /api/v1/batch/{id}/cancel [post]
func cancelBatchJob(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		deps := rt.Deps()
		snap := rt.Snapshot()
		job, err := prepareBatchRequest(snap, c, withSkipRunningCheck())
		if err != nil {
			return
		}

		status := job.GetStatus().Status
		switch status {
		case models.JobStatusCompleted, models.JobStatusFailed, models.JobStatusCancelled, models.JobStatusOrganized, models.JobStatusReverted:
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: fmt.Sprintf("Job is already %s", string(status))})
			return
		}

		job.Cancel()

		tempDir := job.GetStatus().TempDir
		if tempDir == "" {
			tempDir = snap.APIConfig().BatchConfig().TempDir
		}

		// Wait for the job to reach a terminal state before cleaning up temp posters.
		// Cancel() only sets the cancelled flag and cancels the context — the job's
		// scrape/apply goroutines may still be running and reading/writing poster files.
		// Deleting the temp poster directory while they're active causes file-not-found
		// errors or partial writes.
		go func() {
			select {
			case <-job.Done():
			case <-time.After(5 * time.Second):
				logging.Warnf("CancelJob: timed out waiting for job %s to finish, proceeding with cleanup", job.GetID())
			}
			cleanupJobTempPosters(deps.GetFs(), job.GetID(), tempDir)
		}()

		c.JSON(http.StatusOK, gin.H{messageResponseKey: "Job cancelled successfully"})
	}
}

// deleteBatchJob godoc
// @Summary Delete batch job
// @Description Delete a completed or cancelled batch job and its temp files. Running jobs must be cancelled first.
// @Tags web
// @Produce json
// @Param id path string true "Job ID"
// @Success 200 {object} map[string]string
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 410 {object} contracts.ErrorResponse "job already deleted (tombstone)"
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/batch/{id} [delete]
func deleteBatchJob(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		deps := rt.Deps()
		jobID := c.Param("id")

		if err := deps.GetJobStore().DeleteJob(jobID); err != nil {
			switch {
			case errors.Is(err, worker.ErrJobNotFound):
				c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: err.Error(), Code: jobNotFoundCode, Params: map[string]any{jobIDKey: jobID}})
			case errors.Is(err, worker.ErrJobGone):
				// Recently deleted — distinguishable tombstone (410) so clients
				// stop retrying instead of re-GET-ing a phantom row.
				c.JSON(http.StatusGone, contracts.ErrorResponse{Error: err.Error(), Code: "JOB_GONE", Params: map[string]any{jobIDKey: jobID}})
			case strings.Contains(err.Error(), "cannot delete running job"):
				c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			default:
				c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: fmt.Sprintf("Failed to delete job: %v", err)})
			}
			return
		}

		c.JSON(http.StatusOK, gin.H{messageResponseKey: "Job deleted successfully"})
	}
}

// listBatchJobs godoc
// @Summary List batch jobs
// @Description Get a paginated list of batch jobs with operation counts. Only job metadata is included; use GET /batch/{id} with include_data=true for full results.
// @Tags web
// @Produce json
// @Param limit query int false "Maximum number of jobs to return (default 50, max 200)" minimum(1) maximum(200) default(50)
// @Param offset query int false "Number of jobs to skip (default 0)" minimum(0) default(0)
// @Success 200 {object} contracts.BatchJobListResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/batch [get]
func listBatchJobs(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		deps := rt.Deps()
		// Parse pagination parameters with sensible defaults
		limit := 50
		offset := 0

		if l, err := strconv.Atoi(c.Query("limit")); err == nil && l > 0 {
			limit = l
			if limit > 200 {
				limit = 200
			}
		}
		if o, err := strconv.Atoi(c.Query("offset")); err == nil && o >= 0 {
			offset = o
		}

		output, err := ListJobsUseCase(c.Request.Context(), deps, ListJobsInput{
			Limit:  limit,
			Offset: offset,
		})
		if err != nil {
			logging.Errorf("Failed to list batch jobs: %v", err)
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: "failed to list jobs"})
			return
		}

		c.JSON(http.StatusOK, contracts.BatchJobListResponse{
			Jobs:  output.Jobs,
			Total: output.Total,
		})
	}
}

// parseAndConvertJobResults handles the three DB persistence formats for job results
// and converts them into BatchFileResult for API responses. It delegates the actual
// format detection and parsing to jobpersist.ParseResultsJSON, then converts
// MovieResult → BatchFileResult via movieResultToResponse.
//
// fs is used to drop cropped_poster_url values whose temp artifact is missing on
// disk (worker.ClearMissingTempPosters), keeping the list view consistent with the
// detail view so the frontend falls back to poster_url instead of a broken image.
// A nil fs falls back to the real filesystem.
func parseAndConvertJobResults(job *models.Job, fs afero.Fs) map[string]*contracts.BatchFileResult {
	if job.Results == "" {
		return make(map[string]*contracts.BatchFileResult)
	}

	parsed, err := jobpersist.ParseResultsJSON([]byte(job.Results))
	if err != nil {
		logging.Warnf("Failed to parse results for job %s: %v", job.ID, err)
		return make(map[string]*contracts.BatchFileResult)
	}

	var excluded map[string]bool
	_ = json.Unmarshal([]byte(job.Excluded), &excluded)
	jobpersist.ProjectApplyRetryFailures(parsed.Results, excluded, parsed.ApplyRetryFailures)

	// Drop cropped_poster_url values pointing at temp posters that no longer
	// exist on disk (e.g. after upgrade from a version that did not preserve the
	// temp dir). Mirrors reconstructBatchJob so list and detail views agree.
	worker.ClearMissingTempPosters(fs, job.TempDir, job.ID, parsed.Results)

	results := make(map[string]*contracts.BatchFileResult, len(parsed.Results))
	for filePath, mr := range parsed.Results {
		var prov *resultstore.ProvenanceData
		if parsed.Provenance != nil {
			prov = parsed.Provenance[filePath]
		}
		result := movieResultToResponse(mr, prov)
		if result.ResultID == "" {
			// Deterministic UUID for legacy records that lack result_id.
			// Uses uuid.NewSHA1 so the same file path always gets the same ID
			// across API calls, preventing UI state thrash on polling.
			result.ResultID = uuid.NewSHA1(uuid.NameSpaceURL, []byte(filePath)).String()
		}
		results[filePath] = result
	}
	return results
}
