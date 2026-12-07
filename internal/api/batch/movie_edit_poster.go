package batch

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/assetidentity"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/worker"
)

func resolveJobTempDir(job worker.BatchJobInterface, snap *core.RuntimeSnapshot) string {
	if job != nil {
		if tempDir := job.GetTempDir(); tempDir != "" {
			return tempDir
		}
	}
	return snap.APIConfig().TempDir
}

// updateBatchMoviePosterCrop godoc
// @Summary Update manual poster crop in batch job
// @Description Re-crop a temp poster for the review page using fixed-size crop coordinates
// @Tags web
// @Accept json
// @Produce json
// @Param id path string true "Job ID"
// @Param resultId path string true "Result ID"
// @Param request body contracts.PosterCropRequest true "Crop coordinates"
// @Success 200 {object} contracts.PosterCropResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 409 {object} contracts.ErrorResponse "job busy (pending or scrape-phase)"
// @Failure 410 {object} contracts.ErrorResponse "job deleted"
// @Failure 500 {object} contracts.ErrorResponse "transactional commit failed; all writes rolled back"
// @Router /api/v1/batch/{id}/results/{resultId}/poster-crop [post]
func updateBatchMoviePosterCrop(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		deps := rt.Deps()
		jobID := c.Param("id")
		resultID := c.Param("resultId")

		var req contracts.PosterCropRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		// Admission gate + lease (D1/D3/D16), held through measure+commit+response.
		job, release, admitted := admitOrWriteError(c, deps.GetJobStore().AcquireEditAccess)
		if !admitted {
			return
		}
		defer release()

		result, _, found := lookupResultByResultID(job, resultID)

		if !found {
			c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: fmt.Sprintf("Result %s not found in job", resultID)})
			return
		}

		movieID := result.FileMatchInfo.MovieID

		snap, snapErr := snapshotForJob(c.Request.Context(), rt, job)
		if snapErr != nil {
			core.RespondInternalError(c, snapErr)
			return
		}
		maxPosterHeight := snap.APIConfig().BatchConfig().MaxPosterHeight
		if req.MaxPosterHeight != nil {
			maxPosterHeight = *req.MaxPosterHeight
		}

		// Measure + commit under ONE family key (POSTER-WRITE-HARDENING D1):
		// a concurrent PATCH/crop to the same movie can no longer straddle the
		// measure-commit pair, and the geometry commit lands in the same
		// composite envelope tx. The preview write is backed up first so a
		// failed commit restores the previous bytes (codex P4-B).
		var bounds *models.CropBounds
		var croppedURL string
		var cropErr error
		var echoRev *uint64
		var echoFam map[string]uint64
		var promoteErr error
		var posterRevision *uint64
		var posterFingerprint string
		opErr := job.WithMovieEditLock(movieID, func(m *worker.LockedMovieOps) error {
			// Re-resolve the result family INSIDE the key (codex r38): if a
			// rekey moved the result to another movie between the handler's
			// pre-lock read and this lock acquisition, refusing guards against
			// cropping a stale sibling.
			if cur, _, rfound := job.GetFileResultByResultID(resultID); rfound && cur != nil && cur.FileMatchInfo.MovieID != "" &&
				!strings.EqualFold(strings.TrimSpace(cur.FileMatchInfo.MovieID), strings.TrimSpace(movieID)) {
				return &worker.EditAdmissionConflictError{Message: fmt.Sprintf("result %s moved to family %s during crop; retry", resultID, cur.FileMatchInfo.MovieID)}
			}
			// Re-resolve the poster ID inside the key (codex r26): a concurrent
			// rekey-PATCH may have moved the preview files to a NEW ID — the
			// pre-lock read would then crop stale-or-missing bytes.
			posterID, err := resolvePosterID(job, movieID)
			if err != nil {
				cropErr = err
				return nil //nolint:nilerr // captured to cropErr; mapped to 400 after lock release
			}

			// codex r51 P2/durability: the crop writes to a STAGED name and promotes
			// over the canonical pair only AFTER the state commit lands — a crash
			// mid-op leaves the canonical untouched (pre-commit) or a staged pair
			// plus a witness the startup reconciler completes. The crop manager
			// resolves its source by the handed name, so stage BOTH source legs
			// first; canonical <posterID>.jpg is never rewritten pre-commit.
			fs := rt.Deps().GetFs()
			tmpDir := resolveJobTempDir(job, snap)
			dir := poster.TempPosterDir(tmpDir, jobID)

			expectedRevision := req.ExpectedPosterRevision
			expectedFingerprint := strings.ToLower(strings.TrimSpace(req.ExpectedPosterFingerprint))
			if expectedRevision != nil || expectedFingerprint != "" {
				if expectedRevision == nil || expectedFingerprint == "" || !assetidentity.ValidFingerprint(expectedFingerprint) {
					cropErr = fmt.Errorf("expected_poster_revision and expected_poster_fingerprint must be supplied together; fingerprint must be a 64-character SHA-256 hex digest")
					return nil //nolint:nilerr // captured for the 400 response
				}
				fullPath := filepath.Join(dir, posterID+"-full.jpg")
				identity, ierr := assetidentity.Measure(fs, fullPath)
				if ierr == nil {
					if !assetidentity.Matches(identity, *expectedRevision, expectedFingerprint) {
						return &worker.EditAdmissionConflictError{Message: "poster source identity changed while opening the crop; retry"}
					}
				} else if !os.IsNotExist(ierr) {
					return &worker.EditAdmissionConflictError{Message: fmt.Sprintf("poster source identity unavailable: %v", ierr)}
				}
			}
			stageID := poster.NextStageID(posterID, "crop")
			if serr := poster.StagePairForCrop(fs, tmpDir, jobID, posterID, stageID); serr != nil {
				return &worker.EditAdmissionConflictError{Message: serr.Error()}
			}
			cropResult, err := snap.PosterManagerForTempDir(tmpDir).CropWithBounds(c.Request.Context(), jobID, stageID, req.X, req.Y, req.Width, req.Height, maxPosterHeight)
			if err != nil {
				poster.CleanupStagedPair(fs, tmpDir, jobID, stageID)
				cropErr = err
				return nil //nolint:nilerr // captured to cropErr; mapped to 400 after lock release
			}
			croppedURL = poster.RewriteTempPosterURL(cropResult.CroppedURL, jobID, stageID, posterID)
			if cropResult.SourceFingerprint != "" {
				posterFingerprint = cropResult.SourceFingerprint
				rv := cropResult.SourceRevision
				posterRevision = &rv
			}
			if expectedRevision != nil && !assetidentity.Matches(assetidentity.AssetRevision{Revision: cropResult.SourceRevision, Fingerprint: cropResult.SourceFingerprint}, *expectedRevision, expectedFingerprint) {
				poster.CleanupStagedPair(fs, tmpDir, jobID, stageID)
				return &worker.EditAdmissionConflictError{Message: "poster source identity changed during the crop; retry"}
			}
			if cropResult.SourceFull && cropResult.SourceWidth > 0 && cropResult.SourceHeight > 0 {
				bounds = &models.CropBounds{
					X:                 float64(req.X) / float64(cropResult.SourceWidth),
					Y:                 float64(req.Y) / float64(cropResult.SourceHeight),
					Width:             float64(req.Width) / float64(cropResult.SourceWidth),
					Height:            float64(req.Height) / float64(cropResult.SourceHeight),
					SourceAspect:      float64(cropResult.SourceWidth) / float64(cropResult.SourceHeight),
					SourceFingerprint: cropResult.SourceFingerprint,
				}
			}
			var prerev uint64
			if live, _, found := job.GetFileResultByResultID(resultID); found && live != nil {
				prerev = live.Revision
			}
			cwPath, werr := poster.WriteCropWitnessGuarded(fs, tmpDir, jobID, poster.CropWitness{
				PosterID: posterID, ResultID: resultID, StageID: stageID,
				CroppedURL: croppedURL, PrevRevision: prerev,
			})
			if werr != nil {
				poster.CleanupStagedPair(fs, tmpDir, jobID, stageID)
				return &worker.EditAdmissionConflictError{Message: fmt.Sprintf("poster crop witness: %v", werr)}
			}
			cerr := m.UpdatePosterCrop(croppedURL, bounds, bounds != nil)
			if cerr != nil {
				poster.CleanupStagedPair(fs, tmpDir, jobID, stageID)
				poster.RemoveCropWitness(fs, cwPath)
				return cerr
			}
			if pErr := poster.PromoteCroppedLegWithRetry(fs, tmpDir, jobID, stageID, posterID); pErr != nil {
				promoteErr = pErr
				logging.Warnf("crop promote %s→%s failed after retries (witness retained; crops fenced until reconciliation): %v", stageID, posterID, pErr)
			} else {
				poster.RemoveCropWitness(fs, cwPath)
				if rmErr := fs.Remove(filepath.Join(dir, stageID+"-full.jpg")); rmErr != nil && !os.IsNotExist(rmErr) {
					logging.Warnf("crop staged-full sweep %s: %v", stageID+"-full.jpg", rmErr)
				}
			}
			// audit F-R7-2: capture the CAS echo INSIDE the family key — reading
			// revisions after release would race a concurrent commit, healing
			// the client's baseline past content it never adopted.
			echoRev = currentResultRevision(job, resultID)
			echoFam = familyRevisions(job, resultID)
			return nil
		})
		if cropErr != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: cropErr.Error()})
			return
		}
		if opErr != nil {
			logging.Errorf("Failed to update poster crop in job state for %s: %v", movieID, opErr)
			writeEditOpError(c, opErr)
			return
		}
		// No PersistJobByID here — the crop commit IS the envelope write (D4).
		if promoteErr != nil {
			// local codex review P1: never answer 200 with the fresh URL while the
			// canonical bytes are still stale — report the deferred reconcile.
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: fmt.Sprintf("poster crop committed but canonical byte promotion failed after retries: %v — the stored image reconciles on next startup and further crop attempts are fenced until then", promoteErr)})
			return
		}

		// Echo the server-side baseline snapshot so the client Reset flow
		// restores exactly what the server would (no client-side guessing).
		resp := contracts.PosterCropResponse{CroppedPosterURL: croppedURL, PosterCropBounds: bounds, ShouldCropPoster: false, PosterCropSourceFull: bounds != nil, Revision: echoRev, Revisions: echoFam, PosterRevision: posterRevision, PosterFingerprint: posterFingerprint}
		if stored, _, found2 := lookupResultByResultID(job, resultID); found2 && stored.Movie != nil {
			resp.OriginalPosterURL = stored.Movie.Poster.OriginalPosterURL
			resp.OriginalCroppedPosterURL = stored.Movie.Poster.OriginalCroppedPosterURL
			resp.OriginalShouldCropPoster = stored.Movie.Poster.OriginalShouldCropPoster
		}
		c.JSON(http.StatusOK, resp)
	}
}

// updateBatchMoviePosterFromURL godoc
// @Summary Download poster from URL
// @Description Download a poster image from a URL and set it as the movie's poster in the batch job
// @Tags web
// @Accept json
// @Produce json
// @Param id path string true "Job ID"
// @Param resultId path string true "Result ID"
// @Param request body contracts.PosterFromURLRequest true "Poster URL"
// @Success 200 {object} contracts.PosterFromURLResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 409 {object} contracts.ErrorResponse "job busy (pending or scrape-phase)"
// @Failure 410 {object} contracts.ErrorResponse "job deleted"
// @Failure 500 {object} contracts.ErrorResponse "transactional commit failed; all writes rolled back"
// @Router /api/v1/batch/{id}/results/{resultId}/poster-from-url [post]
func updateBatchMoviePosterFromURL(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		deps := rt.Deps()
		jobID := c.Param("id")
		resultID := c.Param("resultId")

		var req contracts.PosterFromURLRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		// Admission gate + lease (D1/D3/D16). The lease spans the unlocked
		// network stage, the locked commit, and the response, so DeleteJob can
		// never reclaim the job's temp dir mid-op.
		job, release, admitted := admitOrWriteError(c, deps.GetJobStore().AcquireEditAccess)
		if !admitted {
			return
		}
		defer release()

		result, _, found := lookupResultByResultID(job, resultID)

		if !found {
			c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: fmt.Sprintf("Result %s not found in job", resultID)})
			return
		}

		movieID := result.FileMatchInfo.MovieID

		posterID, err := resolvePosterID(job, movieID)
		if err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		snap, snapErr := snapshotForJob(c.Request.Context(), rt, job)
		if snapErr != nil {
			core.RespondInternalError(c, snapErr)
			return
		}
		batchCfg := snap.APIConfig().BatchConfig()
		tmpDir := resolveJobTempDir(job, snap)

		// Stage → promote → commit (codex r18 / D6-lite): the network download
		// lands on a unique staged ID OUTSIDE the family key, so a slow remote
		// server never holds the lock window. Under the key we promote staged
		// bytes into the canonical names with a backup restore on failure.
		// Revision captured BEFORE the download — a stale revision on the
		// retry would compare against the post-download source.
		scalarRev := result.Revision
		stageID := poster.NextStageID(posterID, "stage")
		var dlErr error
		var croppedURL string
		var echoRev *uint64
		var echoFam map[string]uint64
		var posterRevision *uint64
		var posterFingerprint string
		posterResult, err := snap.PosterManagerForTempDir(tmpDir).DownloadFromURL(c.Request.Context(), jobID, stageID, req.URL, batchCfg.ScraperUserAgent, batchCfg.ScraperReferer)
		if err != nil {
			dlErr = err
		} else if posterResult != nil && posterResult.SourceFingerprint != "" {
			posterFingerprint = posterResult.SourceFingerprint
			rv := posterResult.SourceRevision
			posterRevision = &rv
		}
		var opErr error
		if dlErr == nil {
			opErr = job.WithMovieEditLock(movieID, func(m *worker.LockedMovieOps) error {
				backup := poster.BackupPair(rt.Deps().GetFs(), tmpDir, jobID, posterID)
				if live, _, found := job.GetFileResultByResultID(resultID); found && live != nil && live.FileMatchInfo.MovieID != "" &&
					!strings.EqualFold(strings.TrimSpace(live.FileMatchInfo.MovieID), strings.TrimSpace(movieID)) {
					backup.Restore()
					return &worker.EditAdmissionConflictError{Message: fmt.Sprintf("result %s moved to family %s during the URL download; retry", resultID, live.FileMatchInfo.MovieID)}
				}
				if live, _, found := job.GetFileResultByResultID(resultID); found && live.Revision != scalarRev {
					backup.Restore()
					return &worker.EditAdmissionConflictError{Message: "poster source changed while downloading; retry"}
				}
				pwPath, werr := poster.WritePromoteWitnessGuarded(rt.Deps().GetFs(), tmpDir, jobID, posterID, req.URL, resultID, scalarRev, backup)
				if werr != nil {
					backup.Restore()
					if errors.Is(werr, poster.ErrPromoteWitnessPending) {
						return &worker.EditAdmissionConflictError{Message: werr.Error()}
					}
					return fmt.Errorf("poster promote witness: %w", werr)
				}
				finalize, pErr := poster.PromoteStagedPair(rt.Deps().GetFs(), tmpDir, jobID, stageID, posterID)
				if pErr != nil {
					if backup.Restore() {
						poster.RemovePromoteWitness(rt.Deps().GetFs(), pwPath)
					}
					return pErr
				}
				croppedURL = poster.RewriteTempPosterURL(posterResult.CroppedURL, jobID, stageID, posterID)
				cerr := m.UpdatePosterFromURL(c.Request.Context(), req.URL, croppedURL)
				if cerr != nil {
					if backup.Restore() {
						finalize()
						poster.RemovePromoteWitness(rt.Deps().GetFs(), pwPath)
					}
					return cerr
				}
				finalize()
				poster.RemovePromoteWitness(rt.Deps().GetFs(), pwPath)
				echoRev = currentResultRevision(job, resultID)
				echoFam = familyRevisions(job, resultID)
				return nil
			})
			poster.CleanupStagedPair(rt.Deps().GetFs(), tmpDir, jobID, stageID)
		}
		if dlErr != nil {
			if strings.Contains(dlErr.Error(), "SSRF") || strings.Contains(dlErr.Error(), "invalid URL") {
				c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: dlErr.Error()})
			} else if strings.Contains(dlErr.Error(), "download") || strings.Contains(dlErr.Error(), "status") {
				c.JSON(http.StatusBadGateway, contracts.ErrorResponse{Error: dlErr.Error()})
			} else {
				c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: dlErr.Error()})
			}
			return
		}
		if opErr != nil {
			logging.Errorf("Failed to update poster from URL in job state for %s: %v", movieID, opErr)
			writeEditOpError(c, opErr)
			return
		}

		c.JSON(http.StatusOK, contracts.PosterFromURLResponse{
			CroppedPosterURL:  croppedURL,
			PosterURL:         req.URL,
			Revision:          echoRev,
			Revisions:         echoFam,
			PosterRevision:    posterRevision,
			PosterFingerprint: posterFingerprint,
		})
	}
}
