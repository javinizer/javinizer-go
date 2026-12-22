package batch

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/assetidentity"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func lookupResultByResultID(job worker.BatchJobInterface, resultID string) (*resultstore.MovieResult, []string, bool) {
	result, filePath, found := job.GetFileResultByResultID(resultID)
	if !found {
		return nil, nil, false
	}
	filePaths := job.FindFilePathsForMovieID(result.FileMatchInfo.MovieID)
	if len(filePaths) == 0 {
		filePaths = []string{filePath}
	}
	return result, filePaths, true
}

func lookupResultOrNotFound(c *gin.Context, job worker.BatchJobInterface, resultID string) (*resultstore.MovieResult, []string, bool) {
	result, filePaths, found := lookupResultByResultID(job, resultID)
	if !found {
		core.WriteError(c, http.StatusNotFound, fmt.Sprintf("Result %s not found in job", resultID))
		return nil, nil, false
	}
	return result, filePaths, true
}

// @Summary Update movie in batch job
// @Description Update a movie's metadata within a batch job's results
// @Tags web
// @Accept json
// @Produce json
// @Param id path string true "Job ID"
// @Param resultId path string true "Result ID"
// @Param request body contracts.UpdateMovieRequest true "Updated movie data"
// @Success 200 {object} contracts.MovieResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 409 {object} contracts.ErrorResponse "job busy (pending or scrape-phase)"
// @Failure 410 {object} contracts.ErrorResponse "job deleted"
// @Failure 500 {object} contracts.ErrorResponse "transactional save failed; all writes rolled back"
// @Router /api/v1/batch/{id}/results/{resultId} [patch]
func shouldPreserveReviewCast(view *contracts.MovieView, baseline *models.Movie) bool {
	payload := contracts.MovieViewToModel(view)
	preserve := shouldPreserveCachedActresses(payload, baseline)
	if preserve && payload.Actresses != nil && baseline != nil &&
		strings.TrimSpace(view.CastVersion) != "" && view.CastVersion != models.ActressCastVersion(baseline.Actresses) && !castVersionMatchesEcho(view) {
		return false
	}
	return preserve
}

func castVersionMatchesEcho(view *contracts.MovieView) bool {
	cast := contracts.ActressViewSliceToModels(view.Actresses)
	for i, actress := range view.Actresses {
		cast[i].NameKey = actress.NameKey
		cast[i].Verified = actress.Verified
		cast[i].Origin = actress.Origin
	}
	return view.CastVersion == models.ActressCastVersion(cast)
}

func shouldPreserveCachedActresses(payload, baseline *models.Movie) bool {
	if payload != nil && payload.ActressOrder != "" {
		return false
	}
	if payload == nil || payload.Actresses == nil {
		return payload != nil
	}
	if baseline == nil || len(payload.Actresses) != len(baseline.Actresses) {
		return false
	}
	for i := range payload.Actresses {
		a, b := payload.Actresses[i], baseline.Actresses[i]
		if a.ThumbEdited || a.ID != b.ID || a.DMMID != b.DMMID || a.FirstName != b.FirstName || a.LastName != b.LastName || a.JapaneseName != b.JapaneseName || a.ThumbURL != b.ThumbURL || a.Aliases != b.Aliases {
			return false
		}
	}
	return true
}

func updateBatchMovie(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		resultID := c.Param("resultId")
		req, ok := core.BindJSON[contracts.UpdateMovieRequest](c)
		if !ok {
			return
		}
		job, release, admitted := admitOrWriteError(c, rt.Deps().GetJobStore().AcquireEditAccess)
		if !admitted {
			return
		}
		defer release()

		result, _, ok := lookupResultOrNotFound(c, job, resultID)
		if !ok {
			return
		}
		movieID := result.FileMatchInfo.MovieID

		if req.Movie != nil && req.Movie.PosterCropBounds != nil {
			fingerprint := strings.ToLower(strings.TrimSpace(req.Movie.PosterCropBounds.SourceFingerprint))
			if fingerprint != "" && !assetidentity.ValidFingerprint(fingerprint) {
				core.WriteError(c, http.StatusBadRequest, "poster_crop_bounds.source_fingerprint must be a 64-character SHA-256 hex digest")
				return
			}
			req.Movie.PosterCropBounds.SourceFingerprint = fingerprint
		}

		movie := contracts.MovieViewToModel(req.Movie)
		movie.DisplayTitle = movie.Title
		preserveCachedActresses := shouldPreserveReviewCast(req.Movie, result.Movie)
		if !preserveCachedActresses && (strings.TrimSpace(req.Movie.CastVersion) == "" || (req.ExpectedResultRevision == nil && len(req.ExpectedResultRevisions) == 0)) {
			core.WriteError(c, http.StatusConflict, "explicit cast changes require an authoritative cast version and result revision; refresh the batch and retry")
			return
		}
		var actressEditGuard *worker.ActressEditGuard
		if !preserveCachedActresses {
			actressEditGuard = &worker.ActressEditGuard{ExpectedCastVersion: req.Movie.CastVersion, ExpectedOrderVersion: req.Movie.ActressOrderVersion}
		}

		var renderDisplayTitle database.DisplayTitleRenderer
		if snap, sErr := snapshotForJob(c.Request.Context(), rt, job); sErr != nil {
			logging.Warnf("Failed to resolve profile snapshot for display-title re-derive on save: %v", sErr)
		} else if snap != nil {
			if factory, fErr := snap.WorkflowFactory(); fErr == nil && factory != nil {
				renderDisplayTitle = factory.RenderDisplayTitle
			} else if fErr != nil {
				logging.Warnf("Failed to create workflow for display-title re-derive on save: %v", fErr)
			}
		}

		opRev, opFam, opErr := job.UpdateMovieFamilyWithEcho(c.Request.Context(), movieID, resultID, movie, worker.FamilySaveOptions{
			CarryCropGeometry: !req.PosterCropBoundsFieldPresent, ExpectedResultRevision: req.ExpectedResultRevision,
			ExpectedResultRevisions: req.ExpectedResultRevisions, PreserveCachedActresses: preserveCachedActresses,
			ActressEditGuard: actressEditGuard, RenderDisplayTitle: renderDisplayTitle,
		})
		if opErr != nil {
			logging.Errorf("Failed to update movie family %s: %v", movieID, opErr)
			writeEditOpError(c, fmt.Errorf("failed to update movie: %w", opErr))
			return
		}
		c.JSON(http.StatusOK, contracts.MovieResponse{Movie: contracts.MovieViewFromModel(movie), Revision: opRev, Revisions: opFam})
	}
}

// @Summary Preview the rendered display_title template
// @Description Render the configured display_title template for the provided movie using the shared workflow template engine, without mutating persisted state. Used by the review page to show a live NFO title preview as the user edits the base title.
// @Tags web
// @Accept json
// @Produce json
// @Param id path string true "Job ID"
// @Param resultId path string true "Result ID"
// @Param request body contracts.DisplayTitlePreviewRequest true "Edited movie to render"
// @Success 200 {object} contracts.DisplayTitlePreviewResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/batch/{id}/results/{resultId}/display-title-preview [post]
func previewDisplayTitle(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		req, ok := core.BindJSON[contracts.DisplayTitlePreviewRequest](c)
		if !ok {
			return
		}
		if req.Movie == nil {
			core.WriteError(c, http.StatusBadRequest, "movie is required")
			return
		}
		snap, snapErr := snapshotForJobID(c.Request.Context(), rt, c.Param("id"))
		if core.WriteInternalErrorIf(c, snapErr) {
			return
		}
		factory, err := snap.WorkflowFactory()
		if err != nil || factory == nil {
			core.WriteError(c, http.StatusInternalServerError, fmt.Sprintf("Failed to create workflow for display-title preview: %v", err))
			return
		}
		movie, resolveErr := authoritativePreviewMovie(c.Request.Context(), rt.Deps(), c.Param("id"), c.Param("resultId"), req.Movie)
		if resolveErr != nil {
			resolveErr.Write(c)
			return
		}
		c.JSON(http.StatusOK, contracts.DisplayTitlePreviewResponse{DisplayTitle: factory.RenderDisplayTitle(c.Request.Context(), movie)})
	}
}

// @Summary Exclude movie from batch organization
// @Description Mark a movie in a batch job as excluded from file organization
// @Tags web
// @Produce json
// @Param id path string true "Job ID"
// @Param resultId path string true "Result ID"
// @Success 200 {object} map[string]string
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 409 {object} contracts.ErrorResponse "a phase is running"
// @Failure 410 {object} contracts.ErrorResponse "job deleted"
// @Router /api/v1/batch/{id}/results/{resultId}/exclude [post]
func excludeBatchMovie(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		jobID, resultID := c.Param("id"), c.Param("resultId")
		job, release, admitted := admitOrWriteError(c, rt.Deps().GetJobStore().AcquireExclusionAccess)
		if !admitted {
			return
		}
		defer release()

		result, filePaths, ok := lookupResultOrNotFound(c, job, resultID)
		if !ok {
			logging.Debugf("[ExcludeBatchMovie] No matches found for resultID=%s", resultID)
			return
		}
		movieID := result.FileMatchInfo.MovieID
		logging.Debugf("[ExcludeBatchMovie] Excluding family for movieID=%s (%d file(s))", movieID, len(filePaths))
		if err := job.ExcludeMovieFamily(c.Request.Context(), movieID); err != nil {
			writeEditOpError(c, err)
			return
		}
		logging.Infof("Movie %s (%d file(s)) excluded from batch job %s", movieID, len(filePaths), jobID)
		core.WriteOKMessage(c, "Movie excluded from organization")
	}
}

const bulkExcludeMaxMovies = 100

// @Summary Bulk exclude movies from batch organization
// @Description Exclude multiple movies from a batch job in a single request. Best-effort: excludes as many as possible and returns per-result failures.
// @Tags web
// @Accept json
// @Produce json
// @Param id path string true "Job ID"
// @Param request body contracts.BatchExcludeRequest true "Result IDs to exclude"
// @Success 200 {object} contracts.BatchExcludeResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 409 {object} contracts.ErrorResponse "a phase is running"
// @Failure 410 {object} contracts.ErrorResponse "job deleted"
// @Router /api/v1/batch/{id}/movies/batch-exclude [post]
func batchExcludeMovies(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		deps := rt.Deps()
		jobID := c.Param("id")
		req, ok := core.BindJSON[contracts.BatchExcludeRequest](c)
		if !ok {
			return
		}
		if len(req.ResultIDs) == 0 {
			core.WriteError(c, http.StatusBadRequest, "result_ids is required and must not be empty")
			return
		}
		if len(req.ResultIDs) > bulkExcludeMaxMovies {
			core.WriteError(c, http.StatusBadRequest, fmt.Sprintf("result_ids must not exceed %d items", bulkExcludeMaxMovies))
			return
		}

		job, release, admitted := admitOrWriteError(c, deps.GetJobStore().AcquireExclusionAccess)
		if !admitted {
			return
		}
		defer release()

		excluded := []string{}
		failed := []contracts.BatchExcludeFailed{}
		for _, resultID := range req.ResultIDs {
			result, _, found := lookupResultByResultID(job, resultID)
			if !found {
				failed = append(failed, contracts.BatchExcludeFailed{ResultID: resultID, Error: fmt.Sprintf("Result %s not found in job", resultID)})
				continue
			}
			movieID := result.FileMatchInfo.MovieID
			if err := job.ExcludeMovieFamily(c.Request.Context(), movieID); err != nil {
				failed = append(failed, contracts.BatchExcludeFailed{ResultID: resultID, Error: err.Error()})
				continue
			}
			excluded = append(excluded, movieID)
		}

		logging.Infof("Batch exclude: %d movie(s) excluded, %d failed from batch job %s", len(excluded), len(failed), jobID)
		jobResponse := buildBatchJobResponse(job.GetStatus())
		enrichBatchJobResponse(c.Request.Context(), deps, jobResponse)
		c.JSON(http.StatusOK, contracts.BatchExcludeResponse{Excluded: excluded, Failed: failed, Job: jobResponse})
	}
}
