package batch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

const (
	errorResponseKey          = "error"
	jobNotFoundMessage        = "Job not found"
	factoryUnavailableMessage = "batch job factory unavailable — workflow factory not ready; retry the request"
	jobIDKey                  = "job_id"
	movieIDKey                = "movie_id"
	jobNotFoundCode           = "JOB_NOT_FOUND"
)

func cleanupJobTempPosters(fs afero.Fs, jobID string, tempDir string) {
	if err := poster.ValidateJobID(jobID); err != nil {
		logging.Warnf("[Job] Refusing to clean temp poster dir with invalid job ID: %v", err)
		return
	}
	if err := poster.CleanJobTempDir(fs, tempDir, jobID); err != nil {
		logging.Warnf("[Job %s] Failed to clean temp poster dir: %v", jobID, err)
	} else {
		logging.Debugf("[Job %s] Cleaned up temporary poster directory: %s", jobID, poster.TempPosterDir(tempDir, jobID))
	}
}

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
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 10<<20)
		req, ok := core.BindJSON[contracts.BatchScrapeRequest](c)
		if !ok {
			return
		}
		admitted, err := rt.AdmitOfflineEvidenceOperation(req.ShowOfflineEvidence)
		if core.WriteErrorIf(c, http.StatusServiceUnavailable, err) {
			return
		}
		defer admitted()

		snap, ok := core.SnapshotProfileOrError(c, rt, req.ProfileID)
		if !ok {
			return
		}
		secCfg := snap.APIConfig().SecurityConfig()
		validator := core.NewPathValidatorWithUNC(rt.Deps().GetFs(), secCfg.AllowedDirectories, secCfg.DeniedDirectories, secCfg.AllowUNC, secCfg.AllowedUNCServers)
		for _, filePath := range req.Files {
			if _, err := validator.ValidateFile(filePath); err != nil && !apperrors.IsPathError(err, apperrors.ErrPathNotExist) {
				core.WriteError(c, http.StatusForbidden, "Access denied to requested directory")
				return
			}
		}

		sanitizedManualInputs, err := validateAndSanitizeManualInputs(req.ManualInputs, req.Files, snap.Registry(), snap.Matcher())
		if core.WriteErrorIf(c, http.StatusBadRequest, err) {
			return
		}

		var update *bool
		if req.Has("update") {
			update = &req.Update
		}
		output, err := StartScrapeUseCase(c.Request.Context(), rt, StartScrapeInput{
			Files: req.Files, ShowOfflineEvidence: req.ShowOfflineEvidence,
			Destination: req.Destination, OperationMode: req.OperationMode,
			Preset: req.Preset, ScalarStrategy: req.ScalarStrategy, ArrayStrategy: req.ArrayStrategy,
			Update: update, ApplyPlan: req.ApplyPlan,
			MirrorPresence: planMirrors{
				destinationPresent: req.Has("destination"), operationPresent: req.Has("operation_mode"),
				presetPresent: req.Has("preset"), scalarPresent: req.Has("scalar_strategy"),
				arrayPresent: req.Has("array_strategy"), updatePresent: req.Has("update"),
			},
			SelectedScrapers: req.SelectedScrapers, Strict: req.Strict, Force: req.Force,
			ManualInputs: sanitizedManualInputs, validatedSnapshot: snap,
		})
		if err != nil {
			status := http.StatusBadRequest
			if req.ShowOfflineEvidence && (errors.Is(err, core.ErrOfflineEvidenceShuttingDown) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
				status = http.StatusServiceUnavailable
			}
			core.WriteError(c, status, err.Error())
			return
		}
		c.JSON(http.StatusOK, contracts.BatchScrapeResponse{JobID: output.JobID})
	}
}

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
		if c.Query("include_data") == "true" {
			getBatchJobFull(rt, deps, c, jobID)
		} else {
			getBatchJobSlim(deps, c, jobID)
		}
	}
}

func getBatchJobFull(rt *core.APIRuntime, deps *core.APIDeps, c *gin.Context, jobID string) {
	job, ok := deps.GetJobStore().GetJob(jobID)
	if !ok {
		core.WriteJobNotFound(c, jobID)
		return
	}
	logging.Debugf("[GET /batch/%s] Returning full job with %d results, completed=%d, failed=%d",
		jobID, len(job.Results), job.Completed, job.Failed)
	if err := refreshBatchJobMovies(c, deps, job); err != nil {
		core.WriteError(c, http.StatusInternalServerError, fmt.Sprintf("failed to refresh batch movie projections: %v", err))
		return
	}
	resp := buildBatchJobResponse(job)
	projectJobDisplayTitles(c.Request.Context(), rt, job, resp)
	enrichBatchJobResponse(c.Request.Context(), deps, resp)
	c.JSON(http.StatusOK, resp)
}

func getBatchJobSlim(deps *core.APIDeps, c *gin.Context, jobID string) {
	status, ok := deps.GetJobStore().GetJob(jobID)
	if !ok {
		core.WriteJobNotFound(c, jobID)
		return
	}
	logging.Debugf("[GET /batch/%s] Returning slim job with %d results, completed=%d, failed=%d",
		jobID, len(status.Results), status.Completed, status.Failed)
	resp := buildBatchJobSlimResponse(status)
	enrichBatchJobSlimResponse(c.Request.Context(), deps, resp)
	c.JSON(http.StatusOK, resp)
}

func projectJobDisplayTitles(ctx context.Context, rt *core.APIRuntime, job *worker.BatchJobStatus, resp *contracts.BatchJobResponse) {
	if rt == nil || job == nil || resp == nil {
		return
	}
	snap, err := snapshotForJobID(ctx, rt, job.ID.String())
	if err != nil || snap == nil {
		return
	}
	resp.ActressSortOrder = snap.Config().Output.Template.ActressSortOrder
	if job.Status == models.JobStatusOrganized || job.Status == models.JobStatusReverted {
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
		if respResult := resp.Results[filePath]; respResult != nil && respResult.Movie != nil {
			respResult.Movie.DisplayTitle = factory.RenderDisplayTitle(ctx, result.Movie)
		}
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
		copyMovie.Actresses, copyMovie.Credits, copyMovie.UpdatedAt = authority.Actresses, authority.Credits, authority.UpdatedAt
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
	for _, item := range refreshed {
		live.MarkPersistedMovie(item.filePath, item.result.ResultID, item.result.Revision)
		job.Results[item.filePath] = item.result
	}
	return nil
}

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
			core.WriteError(c, http.StatusBadRequest, fmt.Sprintf("Job is already %s", string(status)))
			return
		}

		job.Cancel()
		tempDir := job.GetStatus().TempDir
		if tempDir == "" {
			tempDir = snap.APIConfig().BatchConfig().TempDir
		}
		go func() {
			select {
			case <-job.Done():
			case <-time.After(5 * time.Second):
				logging.Warnf("CancelJob: timed out waiting for job %s to finish, proceeding with cleanup", job.GetID())
			}
			cleanupJobTempPosters(deps.GetFs(), job.GetID(), tempDir)
		}()

		core.WriteOKMessage(c, "Job cancelled successfully")
	}
}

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
		jobID := c.Param("id")
		if err := rt.Deps().GetJobStore().DeleteJob(jobID); err != nil {
			switch {
			case errors.Is(err, worker.ErrJobNotFound):
				c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: err.Error(), Code: jobNotFoundCode, Params: map[string]any{jobIDKey: jobID}})
			case errors.Is(err, worker.ErrJobGone):
				c.JSON(http.StatusGone, contracts.ErrorResponse{Error: err.Error(), Code: "JOB_GONE", Params: map[string]any{jobIDKey: jobID}})
			case strings.Contains(err.Error(), "cannot delete running job"):
				core.WriteError(c, http.StatusBadRequest, err.Error())
			default:
				core.WriteError(c, http.StatusInternalServerError, fmt.Sprintf("Failed to delete job: %v", err))
			}
			return
		}
		core.WriteOKMessage(c, "Job deleted successfully")
	}
}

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
		limit, offset := core.ParsePagination(c, 50, 200)
		output, err := ListJobsUseCase(c.Request.Context(), rt.Deps(), ListJobsInput{Limit: limit, Offset: offset})
		if err != nil {
			logging.Errorf("Failed to list batch jobs: %v", err)
			core.WriteError(c, http.StatusInternalServerError, "failed to list jobs")
			return
		}
		c.JSON(http.StatusOK, contracts.BatchJobListResponse{Jobs: output.Jobs, Total: output.Total})
	}
}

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
	worker.ClearMissingTempPosters(fs, job.TempDir, job.ID, parsed.Results)

	results := make(map[string]*contracts.BatchFileResult, len(parsed.Results))
	for filePath, mr := range parsed.Results {
		var prov *resultstore.ProvenanceData
		if parsed.Provenance != nil {
			prov = parsed.Provenance[filePath]
		}
		result := movieResultToResponse(mr, prov)
		if result.ResultID == "" {
			result.ResultID = uuid.NewSHA1(uuid.NameSpaceURL, []byte(filePath)).String()
		}
		results[filePath] = result
	}
	return results
}
