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
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

func requireJobSnapshotWithFactory(c *gin.Context, rt *core.APIRuntime, job jobProfileReader) (*core.RuntimeSnapshot, string, bool) {
	snap, profileID, err := snapshotForJobWithProfileID(c.Request.Context(), rt, job)
	if core.WriteInternalErrorIf(c, err) {
		return nil, "", false
	}
	if snap.BatchJobFactory() == nil {
		core.WriteError(c, http.StatusServiceUnavailable, factoryUnavailableMessage)
		return nil, "", false
	}
	return snap, profileID, true
}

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
		core.WriteError(c, http.StatusInternalServerError, fmt.Sprintf("Failed to create workflow: %v", wfErr))
		return
	}

	applyOpts.Workflow = wf
	batchCfg := snap.WorkerBatchConfig()
	applyOpts.BatchCfg = &batchCfg

	done := rt.TrackBackgroundTask()
	if err := job.StartApply(rt.ServerCtx(), applyOpts); err != nil {
		if errors.Is(err, worker.ErrApplyGenerationMismatch) {
			done()
			c.AbortWithStatusJSON(http.StatusConflict, contracts.ErrorResponse{Error: err.Error(), Code: "APPLY_GENERATION_MISMATCH"})
			return
		}
		if errors.Is(err, worker.ErrApplyProfileMismatch) {
			done()
			c.AbortWithStatusJSON(http.StatusConflict, contracts.ErrorResponse{Error: err.Error(), Code: "APPLY_PROFILE_MISMATCH"})
			return
		}
		logging.Errorf("BatchJob.StartApply failed: %v", err)
		if perr := rt.Deps().GetJobStore().PersistJobByID(job.GetID()); perr != nil {
			logging.Warnf("[Apply] envelope persist failed for job %s: %v", job.GetID(), perr)
		}
		done()
		c.AbortWithStatusJSON(http.StatusInternalServerError, contracts.ErrorResponse{
			Error: fmt.Sprintf("Failed to start apply: %v", err), Code: "APPLY_NOT_STARTED",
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
	if applyOpts.ApplyGenerationRef != nil {
		if generation := atomic.LoadUint64(applyOpts.ApplyGenerationRef); generation != 0 {
			response.ApplyGeneration = generation
		}
	}
	c.JSON(http.StatusOK, response)
}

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
		if core.WriteErrorIf(c, http.StatusBadRequest, bindSingleJSON(c, &req)) {
			return
		}
		job, err := prepareBatchRequest(rt.Snapshot(), c, withRequireCompleted("Job must be completed before organizing"))
		if err != nil {
			return
		}
		snap, capturedProfileID, ok := requireJobSnapshotWithFactory(c, rt, job)
		if !ok {
			return
		}
		applyOpts, resolveErr := resolveOrganizeApplyConfig(snap, job, req)
		if resolveErr != nil {
			switch {
			case errors.Is(resolveErr, ErrApplyEndpointConflict):
				core.WriteError(c, http.StatusConflict, resolveErr.Error())
			case errors.Is(resolveErr, ErrDirectoryAccessDenied):
				core.WriteError(c, http.StatusForbidden, "Access denied to requested directory")
			case errors.Is(resolveErr, ErrPreviewModeNotAllowed):
				core.WriteError(c, http.StatusBadRequest, "Preview mode should use the preview endpoint, not organize")
			default:
				core.WriteError(c, http.StatusBadRequest, resolveErr.Error())
			}
			return
		}
		applyOpts.ExpectedProfileID = &capturedProfileID

		review, reviewErr := reviewVideoCollisions(c.Request.Context(), snap, job, applyOpts)
		if core.WriteErrorIf(c, http.StatusBadRequest, reviewErr) {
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
			c.JSON(http.StatusConflict, contracts.ErrorResponse{
				Error: "Resolve video collisions before Apply", Code: code, VideoCollisionReview: review,
			})
			return
		}
		prepareAndLaunchApply(c, rt, snap, job, applyOpts, "Organization started")
	}
}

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
		job, ok := rt.Deps().GetJobStore().GetBatchJob(c.Param("id"))
		if !ok {
			core.WriteError(c, http.StatusNotFound, jobNotFoundMessage)
			return
		}
		if job.GetJobStatus() == models.JobStatusRunning {
			core.WriteError(c, http.StatusConflict, "job is already running")
			return
		}
		if job.GetStatus().Status != models.JobStatusCompleted {
			core.WriteError(c, http.StatusBadRequest, "Job must be completed before updating")
			return
		}

		var req contracts.UpdateRequest
		if c.Request.Body != nil && c.Request.ContentLength != 0 {
			bodyBytes, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20))
			if core.WriteErrorMsgIf(c, http.StatusBadRequest, err, "Failed to read request body") {
				return
			}
			if len(bodyBytes) > 0 {
				c.Request.Body = io.NopCloser(bytes.NewReader(bodyBytes))
				if err := c.ShouldBindJSON(&req); err != nil {
					core.WriteError(c, http.StatusBadRequest, "Invalid request body: "+err.Error())
					return
				}
				if req.ForceOverwrite && req.PreserveNFO {
					core.WriteError(c, http.StatusBadRequest, "force_overwrite and preserve_nfo are mutually exclusive")
					return
				}
			}
		}

		snap, capturedProfileID, ok := requireJobSnapshotWithFactory(c, rt, job)
		if !ok {
			return
		}
		applyOpts, err := resolveUpdateApplyConfig(snap, job, req)
		if err != nil {
			statusCode := http.StatusBadRequest
			if errors.Is(err, ErrApplyEndpointConflict) {
				statusCode = http.StatusConflict
			}
			core.WriteError(c, statusCode, err.Error())
			return
		}
		applyOpts.ExpectedProfileID = &capturedProfileID
		prepareAndLaunchApply(c, rt, snap, job, applyOpts, "Update started")
	}
}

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
		jobID, resultID := c.Param("id"), c.Param("resultId")
		req, ok := core.BindJSON[contracts.OrganizePreviewRequest](c)
		if !ok {
			return
		}
		snap, snapErr := snapshotForJobID(c.Request.Context(), rt, jobID)
		if core.WriteInternalErrorIf(c, snapErr) {
			return
		}
		apiCfg := snap.APIConfig()
		output := applyplan.Projection{
			OperationMode: operationmode.OperationMode(req.OperationMode), Destination: req.Destination,
			SkipNFO: req.SkipNFO, SkipDownload: req.SkipDownload,
		}
		var effectiveApply *applyplan.EffectivePlan
		if previewJob, ok := rt.Deps().GetJobStore().GetBatchJob(jobID); ok {
			if status := previewJob.GetStatus(); status != nil && status.ApplyPlan != nil {
				overrides, mergeErr := reviewOverridesForPreview(req)
				if core.WriteErrorIf(c, http.StatusBadRequest, mergeErr) {
					return
				}
				reviewed, err := effectiveFromOverrides(status.ApplyPlan, overrides)
				if core.WriteErrorIf(c, http.StatusBadRequest, err) {
					return
				}
				effectiveApply, output = &reviewed.EffectivePlan, *reviewed
			}
		}
		resolvedPreview, resolveErr := resolveOutputMode(output, apiCfg.BatchConfig().OperationMode, "")
		if core.WriteErrorIf(c, http.StatusBadRequest, resolveErr) {
			return
		}
		destination := output.Destination
		if resolvedPreview.OperationMode == operationmode.OperationModeOrganize || resolvedPreview.OperationMode == operationmode.OperationModePreview {
			if destination == "" {
				core.WriteError(c, http.StatusBadRequest, "destination is required for organize and preview modes")
				return
			}
			if !isDirAllowed(rt.Deps().GetFs(), destination, apiCfg.SecurityConfig()) {
				core.WriteError(c, http.StatusForbidden, "Access denied to requested directory")
				return
			}
		}

		movieData, fileMatchInfos, previewResolveErr := ResolvePreviewData(c.Request.Context(), rt.Deps(), jobID, resultID, req)
		if previewResolveErr != nil {
			previewResolveErr.Write(c)
			return
		}
		wf, wfErr := snap.BatchWorkflow(jobID)
		if wfErr != nil {
			core.WriteError(c, http.StatusInternalServerError, fmt.Sprintf("Failed to create workflow for preview: %v", wfErr))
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
			VideoCollisionSelectedSources: selectedSources, VideoCollisionScope: jobID, VideoCollisionGeneration: reviewGeneration,
			Movie: movieData, FileResults: fileMatchInfos, Destination: destination,
			OperationMode: resolvedPreview.OperationMode, SkipNFO: output.SkipNFO, SkipDownload: output.SkipDownload,
			ForceNFO: output.ForceNFO, ForceRenameFile: output.ForceRenameFile,
		})
		if previewErr != nil {
			core.WriteError(c, http.StatusInternalServerError, fmt.Sprintf("Preview failed: %v", previewErr))
			return
		}
		preview := previewResultToResponse(previewResult)
		preview.EffectiveApply = effectiveApply
		c.JSON(http.StatusOK, preview)
	}
}

func previewResultToResponse(result *workflow.PreviewResult) contracts.OrganizePreviewResponse {
	return contracts.OrganizePreviewResponse{
		VideoCollisions: result.VideoCollisions,
		FolderName:      result.FolderName,
		FileName:        result.FileName,
		SubfolderPath:   result.SubfolderPath,
		FullPath:        result.FullPath,
		VideoFiles:      result.VideoFiles,
		NFOPath:         result.NFOPath,
		NFOPaths:        result.NFOPaths,
		PosterPath:      result.PosterPath,
		FanartPath:      result.FanartPath,
		ExtrafanartPath: result.ExtrafanartPath,
		Screenshots:     result.Screenshots,
		TrailerPath:     result.TrailerPath,
		SourcePath:      result.SourcePath,
		OperationMode:   result.OperationMode,
	}
}

type previewResolveError struct {
	Status int
	Err    string
}

func (e *previewResolveError) Error() string        { return e.Err }
func (e *previewResolveError) Write(c *gin.Context) { core.WriteError(c, e.Status, e.Err) }

// ResolvePreviewData resolves the movie data and file match infos needed for a preview request.
func ResolvePreviewData(ctx context.Context, deps *core.APIDeps, jobID string, resultID string, req contracts.OrganizePreviewRequest) (*models.Movie, []models.FileMatchInfo, *previewResolveError) {
	job, ok := deps.GetJobStore().GetBatchJob(jobID)
	if !ok {
		return nil, nil, &previewResolveError{Status: http.StatusNotFound, Err: jobNotFoundMessage}
	}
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
	sort.Slice(fileResults, func(i, j int) bool {
		return fileResults[i].FileMatchInfo.PartNumber < fileResults[j].FileMatchInfo.PartNumber
	})
	return movieData, core.MapSlice(fileResults, func(r *resultstore.MovieResult) models.FileMatchInfo { return r.FileMatchInfo }), nil
}
