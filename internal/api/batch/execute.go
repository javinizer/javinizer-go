package batch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"sync/atomic"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

// prepareAndLaunchApply handles the common workflow for organize and update handlers:
// get batch workflow → set WF on job → launch StartApply and track its phase.
// StartApply is invoked before the response so pre-phase launch failures are
// definitive; the long-running phase is still joined in a tracked goroutine.
// Per S-8: extracted to eliminate the 60% code duplication between organizeJob and updateBatchJob.
func prepareAndLaunchApply(
	c *gin.Context,
	rt *core.APIRuntime,
	snap *core.RuntimeSnapshot,
	job worker.BatchJobInterface,
	applyOpts worker.ApplyPhaseConfig,
	successMessage string,
) {
	wf, wfErr := snap.BatchWorkflow(job.GetID())
	if wfErr != nil {
		c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: fmt.Sprintf("Failed to create workflow: %v", wfErr)})
		return
	}

	applyOpts.Workflow = wf
	batchCfg := snap.WorkerBatchConfig()
	applyOpts.BatchCfg = &batchCfg

	// Track before launching so teardown can join the apply phase (including
	// its deferred persistence). StartApply itself runs only the admission and
	// phase-goroutine setup, then returns; the long-running work is joined below.
	done := rt.TrackBackgroundTask()
	if err := job.StartApply(rt.ServerCtx(), applyOpts); err != nil {
		if errors.Is(err, worker.ErrApplyGenerationMismatch) {
			done()
			c.AbortWithStatusJSON(http.StatusConflict, contracts.ErrorResponse{
				Error: err.Error(),
				Code:  "APPLY_GENERATION_MISMATCH",
			})
			return
		}
		if errors.Is(err, worker.ErrApplyProfileMismatch) {
			done()
			c.AbortWithStatusJSON(http.StatusConflict, contracts.ErrorResponse{
				Error: err.Error(),
				Code:  "APPLY_PROFILE_MISMATCH",
			})
			return
		}
		logging.Errorf("BatchJob.StartApply failed: %v", err)
		if perr := rt.Deps().GetJobStore().PersistJobByID(job.GetID()); perr != nil {
			logging.Warnf("[Apply] envelope persist failed for job %s: %v", job.GetID(), perr)
		}
		done()
		c.AbortWithStatusJSON(http.StatusInternalServerError, contracts.ErrorResponse{
			Error: fmt.Sprintf("Failed to start apply: %v", err),
			Code:  "APPLY_NOT_STARTED",
		})
		return
	}
	go func() {
		defer done()
		if err := job.Wait(); err != nil {
			logging.Warnf("job %s Wait() returned: %v", job.GetID(), err)
		}
	}()

	response := contracts.ApplyStartResponse{Message: successMessage}
	// StartApply stamps this request's admission receipt before starting work.
	// A later job snapshot could already belong to another apply generation.
	// Nil/zero refs (including canceled admissions) cannot prove a launch.
	if applyOpts.ApplyGenerationRef != nil {
		if generation := atomic.LoadUint64(applyOpts.ApplyGenerationRef); generation != 0 {
			response.ApplyGeneration = generation
		}
	}
	c.JSON(http.StatusOK, response)
}

// organizeJob godoc
// @Summary Organize batch job files
// @Description Organize files from a completed scrape job (move files, download artwork, create NFO)
// @Tags web
// @Accept json
// @Produce json
// @Param id path string true "Job ID"
// @Param request body contracts.OrganizeRequest true "Organization parameters"
// @Success 200 {object} contracts.ApplyStartResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 409 {object} contracts.ErrorResponse "Apply generation mismatch or persisted update plan must go through the update endpoint"
// @Router /api/v1/batch/{id}/organize [post]
func organizeJob(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req contracts.OrganizeRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		job, err := prepareBatchRequest(rt.Snapshot(), c, withRequireCompleted("Job must be completed before organizing"))
		if err != nil {
			return
		}

		snap, capturedProfileID, snapErr := snapshotForJobWithProfileID(c.Request.Context(), rt, job)
		if snapErr != nil {
			core.RespondInternalError(c, snapErr)
			return
		}

		factory := snap.BatchJobFactory()
		if factory == nil {
			c.JSON(http.StatusServiceUnavailable, contracts.ErrorResponse{Error: factoryUnavailableMessage})
			return
		}
		applyOpts, resolveErr := resolveOrganizeApplyConfig(snap, factory, job, req)
		if resolveErr != nil {
			if errors.Is(resolveErr, ErrApplyEndpointConflict) {
				c.JSON(http.StatusConflict, contracts.ErrorResponse{Error: resolveErr.Error()})
			} else if resolveErr.Error() == "access denied to requested directory" {
				c.JSON(http.StatusForbidden, contracts.ErrorResponse{Error: "Access denied to requested directory"})
			} else if resolveErr.Error() == "preview mode should use the preview endpoint, not organize" {
				c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "Preview mode should use the preview endpoint, not organize"})
			} else {
				c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: resolveErr.Error()})
			}
			return
		}
		applyOpts.ExpectedProfileID = &capturedProfileID

		review, reviewErr := reviewVideoCollisions(c.Request.Context(), snap, job, applyOpts)
		if reviewErr != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: reviewErr.Error()})
			return
		}
		if review.Unresolved > 0 {
			code := "VIDEO_COLLISION_UNRESOLVED"
			for _, item := range review.Items {
				if item.Kind == videoCollisionKindStale {
					code = "VIDEO_COLLISION_STALE"
					break
				}
			}
			c.JSON(http.StatusConflict, contracts.ErrorResponse{Error: "Resolve video collisions before Apply", Code: code, VideoCollisionReview: review})
			return
		}
		prepareAndLaunchApply(c, rt, snap, job, applyOpts, "Organization started")
	}
}

// updateBatchJob godoc
// @Summary Update batch job files
// @Description Generate NFOs and download media files in place without moving video files
// @Tags web
// @Accept json
// @Produce json
// @Param id path string true "Job ID"
// @Param request body contracts.UpdateRequest false "Update options (optional, backward compatible)"
// @Success 200 {object} contracts.ApplyStartResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 409 {object} contracts.ErrorResponse "Apply generation mismatch or persisted organize plan must go through the organize endpoint"
// @Router /api/v1/batch/{id}/update [post]
func updateBatchJob(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		deps := rt.Deps()
		jobID := c.Param("id")

		job, ok := deps.GetJobStore().GetBatchJob(jobID)
		if !ok {
			c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: jobNotFoundMessage})
			return
		}

		if job.GetJobStatus() == models.JobStatusRunning {
			c.JSON(http.StatusConflict, gin.H{errorResponseKey: "job is already running"})
			return
		}

		status := job.GetStatus()
		if status.Status != models.JobStatusCompleted {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "Job must be completed before updating"})
			return
		}

		var req contracts.UpdateRequest
		if c.Request.Body != nil && c.Request.ContentLength != 0 {
			bodyBytes, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20))
			if err != nil {
				c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "Failed to read request body"})
				return
			}
			if len(bodyBytes) > 0 {
				c.Request.Body = io.NopCloser(bytes.NewReader(bodyBytes))
				if err := c.ShouldBindJSON(&req); err != nil {
					c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "Invalid request body: " + err.Error()})
					return
				}
				if req.ForceOverwrite && req.PreserveNFO {
					c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "force_overwrite and preserve_nfo are mutually exclusive"})
					return
				}
			}
		}

		snap, capturedProfileID, snapErr := snapshotForJobWithProfileID(c.Request.Context(), rt, job)
		if snapErr != nil {
			core.RespondInternalError(c, snapErr)
			return
		}
		factory := snap.BatchJobFactory()
		if factory == nil {
			c.JSON(http.StatusServiceUnavailable, contracts.ErrorResponse{Error: factoryUnavailableMessage})
			return
		}
		applyOpts, err := resolveUpdateApplyConfig(snap, factory, job, req)
		if err != nil {
			statusCode := http.StatusBadRequest
			if errors.Is(err, ErrApplyEndpointConflict) {
				statusCode = http.StatusConflict
			}
			c.JSON(statusCode, contracts.ErrorResponse{Error: err.Error()})
			return
		}
		applyOpts.ExpectedProfileID = &capturedProfileID

		prepareAndLaunchApply(c, rt, snap, job, applyOpts, "Update started")
	}
}

// previewOrganize godoc
// @Summary Preview organize output
// @Description Generate a preview of the expected output structure for a movie
// @Tags web
// @Accept json
// @Produce json
// @Param id path string true "Job ID"
// @Param resultId path string true "Result ID"
// @Param request body contracts.OrganizePreviewRequest true "Preview parameters"
// @Success 200 {object} contracts.OrganizePreviewResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Router /api/v1/batch/{id}/results/{resultId}/preview [post]
func previewOrganize(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		jobID := c.Param("id")
		resultID := c.Param("resultId")

		var req contracts.OrganizePreviewRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		snap, snapErr := snapshotForJobID(c.Request.Context(), rt, jobID)
		if snapErr != nil {
			core.RespondInternalError(c, snapErr)
			return
		}
		apiCfg := snap.APIConfig()
		batchCfg := apiCfg.BatchConfig()
		secCfg := apiCfg.SecurityConfig()

		operationInput := req.OperationMode
		destination := req.Destination
		skipNFO := req.SkipNFO
		skipDownload := req.SkipDownload
		forceNFO := false
		forceRenameFile := false
		var effectiveApply *applyplan.EffectivePlan
		if previewJob, ok := rt.Deps().GetJobStore().GetBatchJob(jobID); ok {
			status := previewJob.GetStatus()
			if status != nil && status.ApplyPlan != nil {
				var err error
				overrides, mergeErr := reviewOverridesForPreview(req)
				if mergeErr != nil {
					c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: mergeErr.Error()})
					return
				}
				effectiveApply, err = effectiveFromOverrides(status.ApplyPlan, overrides)
				if err != nil {
					c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
					return
				}
				projection, _ := applyplan.Project(effectiveApply.Plan)
				operationInput = string(projection.OperationMode)
				destination = projection.Destination
				skipNFO = projection.SkipNFO
				skipDownload = projection.SkipDownload
				forceNFO = !projection.SkipNFO
				forceRenameFile = projection.ForceRenameFile
			}
		}
		resolvedPreview, resolveErr := workflow.ResolveSeamStrings(workflow.SeamStringsInput{
			OperationMode: func() string {
				if operationInput != "" {
					return operationInput
				}
				return batchCfg.OperationMode
			}(),
		})
		if resolveErr != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: resolveErr.Error()})
			return
		}
		effectiveMode := resolvedPreview.OperationMode
		if effectiveMode == operationmode.OperationModeOrganize || effectiveMode == operationmode.OperationModePreview {
			deps := rt.Deps()
			if destination == "" {
				c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "destination is required for organize and preview modes"})
				return
			}
			if !isDirAllowed(deps.GetFs(), destination, secCfg) {
				c.JSON(http.StatusForbidden, contracts.ErrorResponse{Error: "Access denied to requested directory"})
				return
			}
		}

		movieData, fileMatchInfos, previewResolveErr := ResolvePreviewData(c.Request.Context(), rt.Deps(), jobID, resultID, req)
		if previewResolveErr != nil {
			previewResolveErr.Write(c)
			return
		}

		// Generate preview for all file results (multi-part support)
		wf, wfErr := snap.BatchWorkflow(jobID)
		if wfErr != nil {
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: fmt.Sprintf("Failed to create workflow for preview: %v", wfErr)})
			return
		}
		selectedSources := map[string]bool{}
		var reviewGeneration uint64
		if previewJob, ok := rt.Deps().GetJobStore().GetBatchJob(jobID); ok {
			status := previewJob.GetStatus()
			reviewGeneration = status.ApplyGeneration
			for source := range status.Results {
				selectedSources[source] = true
			}
		}
		previewResult, previewErr := wf.Preview(c.Request.Context(), workflow.PreviewCmd{
			VideoCollisionSelectedSources: selectedSources,
			VideoCollisionScope:           jobID,
			VideoCollisionGeneration:      reviewGeneration,
			Movie:                         movieData,
			FileResults:                   fileMatchInfos,
			Destination:                   destination,
			OperationMode:                 resolvedPreview.OperationMode,
			SkipNFO:                       skipNFO,
			SkipDownload:                  skipDownload,
			ForceNFO:                      forceNFO,
			ForceRenameFile:               forceRenameFile,
		})
		if previewErr != nil {
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: fmt.Sprintf("Preview failed: %v", previewErr)})
			return
		}
		preview := previewResultToResponse(previewResult)
		preview.EffectiveApply = effectiveApply
		c.JSON(http.StatusOK, preview)
	}
}

// previewResolveError is a structured error that knows how to write itself
// as an HTTP response, decoupling the resolution logic from gin.Context.
type previewResolveError struct {
	Status int
	Err    string
}

func (e *previewResolveError) Error() string { return e.Err }

// Write sends the error as a JSON response on the given gin.Context.
func (e *previewResolveError) Write(c *gin.Context) {
	c.JSON(e.Status, contracts.ErrorResponse{Error: e.Err})
}

// ResolvePreviewData resolves the movie data and file match infos needed for
// a preview request. It looks up the job, finds the result by resultID,
// resolves the movie (including multi-part), and returns sorted file match
// infos. Returns a previewResolveError for HTTP-layer errors so the caller
// can write the response.
func ResolvePreviewData(ctx context.Context, deps *core.APIDeps, jobID string, resultID string, req contracts.OrganizePreviewRequest) (*models.Movie, []models.FileMatchInfo, *previewResolveError) {
	job, ok := deps.GetJobStore().GetBatchJob(jobID)
	if !ok {
		return nil, nil, &previewResolveError{Status: http.StatusNotFound, Err: jobNotFoundMessage}
	}

	// Resolve the result by resultID to get the movieID for multi-part lookup
	result, _, found := lookupResultByResultID(job, resultID)
	if !found {
		return nil, nil, &previewResolveError{Status: http.StatusNotFound, Err: fmt.Sprintf("Result %s not found in job", resultID)}
	}

	movieID := result.FileMatchInfo.MovieID

	fileResults := job.GetMovieResultsForMovieID(movieID)
	if len(fileResults) == 0 {
		return nil, nil, &previewResolveError{Status: http.StatusNotFound, Err: fmt.Sprintf("Movie %s not found in job", movieID)}
	}

	movieData, authorityErr := authoritativePreviewMovie(ctx, deps, jobID, resultID, req.Movie)
	if authorityErr != nil {
		return nil, nil, authorityErr
	}

	// Sort fileResults by PartNumber to ensure deterministic order
	// (map iteration order is random in Go, so fileResults[0] might not be part 1)
	sort.Slice(fileResults, func(i, j int) bool {
		return fileResults[i].FileMatchInfo.PartNumber < fileResults[j].FileMatchInfo.PartNumber
	})

	// Extract FileMatchInfos from the sorted results to preserve PartNumber order
	fileMatchInfos := make([]models.FileMatchInfo, 0, len(fileResults))
	for _, result := range fileResults {
		fileMatchInfos = append(fileMatchInfos, result.FileMatchInfo)
	}

	return movieData, fileMatchInfos, nil
}
