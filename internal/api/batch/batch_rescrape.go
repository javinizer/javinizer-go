package batch

import (
	"context"
	"fmt"
	"net/http"
	"sync"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/panicutil"
	"github.com/javinizer/javinizer-go/internal/worker"
)

const bulkRescrapeWorkers = 5
const bulkRescrapeMaxMovies = 100

// bulkRescrapePool runs the bulk rescrape worker pool. It accepts a job,
// movie IDs, request parameters, a batch job factory, and a progress
// broadcast function, and returns per-movie results.
func bulkRescrapePool(
	ctx context.Context,
	job worker.BatchJobInterface,
	movieIDs []string,
	req *contracts.BatchRescrapeRequest,
	progressFn func(movieID string, result *contracts.BulkRescrapeMovieResult, progress float64),
) ([]contracts.BulkRescrapeMovieResult, []*worker.RescrapeRecoveryHandle) {
	type rescrapeMovieResult struct {
		movieID string
		result  *contracts.BulkRescrapeMovieResult
	}

	var mu sync.Mutex
	var completedCount int
	results := make([]contracts.BulkRescrapeMovieResult, 0, len(movieIDs))

	var recoveryMu sync.Mutex
	var recoveryHandles []*worker.RescrapeRecoveryHandle

	movieChan := make(chan string, len(movieIDs))
	resultChan := make(chan rescrapeMovieResult, len(movieIDs))

	workerCount := bulkRescrapeWorkers
	if workerCount > len(movieIDs) {
		workerCount = len(movieIDs)
	}

	var wg sync.WaitGroup
	for i := 0; i < workerCount; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for movieID := range movieChan {
				r, rec := func() (result *contracts.BulkRescrapeMovieResult, recovery *worker.RescrapeRecoveryHandle) {
					defer func() {
						if recovered := recover(); recovered != nil {
							logging.Errorf("Batch rescrape worker panicked on movie %s: %v", movieID, panicutil.FormatRecover(recovered))
							result = &contracts.BulkRescrapeMovieResult{
								MovieID: movieID,
								Status:  models.RescrapeStatusFailed,
								Error:   "Rescrape failed unexpectedly",
							}
						}
					}()
					return processBulkRescrapeMovie(ctx, movieID, job, req)
				}()
				if rec != nil {
					// codex cloud P1: carry the recovery handle through the pool —
					// the caller finalizes it ONLY after the envelope lands.
					recoveryMu.Lock()
					recoveryHandles = append(recoveryHandles, rec)
					recoveryMu.Unlock()
				}
				resultChan <- rescrapeMovieResult{movieID: movieID, result: r}
			}
		}()
	}

	for _, movieID := range movieIDs {
		movieChan <- movieID
	}
	close(movieChan)

	go func() {
		wg.Wait()
		close(resultChan)
	}()

	for mr := range resultChan {
		mu.Lock()
		results = append(results, *mr.result)
		completedCount++
		if progressFn != nil {
			progressFn(mr.movieID, mr.result, float64(completedCount)/float64(len(movieIDs))*100)
		}
		mu.Unlock()
	}

	return results, recoveryHandles
}

func batchRescrapeMovies(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		jobID := c.Param("id")

		var req contracts.BulkRescrapeRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		admitted, admissionErr := rt.AdmitOfflineEvidenceOperation(req.ShowOfflineEvidence)
		if admissionErr != nil {
			c.JSON(http.StatusServiceUnavailable, contracts.ErrorResponse{Error: admissionErr.Error()})
			return
		}
		defer admitted()
		deps := rt.Deps()

		if len(req.MovieIDs) == 0 {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "movie_ids is required and must not be empty"})
			return
		}

		if len(req.MovieIDs) > bulkRescrapeMaxMovies {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: fmt.Sprintf("movie_ids must not exceed %d items", bulkRescrapeMaxMovies)})
			return
		}

		rescrapeReq := &contracts.BatchRescrapeRequest{
			ShowOfflineEvidence: req.ShowOfflineEvidence,
			Force:               req.Force,
			SelectedScrapers:    req.SelectedScrapers,
			Preset:              req.Preset,
			ScalarStrategy:      req.ScalarStrategy,
			ArrayStrategy:       req.ArrayStrategy,
		}

		if httpStatus, errMsg := validateRescrapeRequest(rescrapeReq); errMsg != "" {
			writeErrorResponse(c, httpStatus, false, errMsg)
			return
		}

		ctrlJob, lease, ok := acquireRescrapeJob(c, deps.GetJobStore(), jobID, false)
		if !ok {
			return
		}
		defer lease()

		scrapeCtx, releaseEvidence, admissionErr := rt.BeginOfflineScrapeEvidenceForFiles(c.Request.Context(), req.ShowOfflineEvidence, len(req.MovieIDs))
		if admissionErr != nil {
			c.JSON(http.StatusServiceUnavailable, contracts.ErrorResponse{Error: admissionErr.Error()})
			return
		}
		defer releaseEvidence()
		if req.ShowOfflineEvidence && scrapeCtx.Err() != nil {
			c.JSON(http.StatusServiceUnavailable, contracts.ErrorResponse{Error: "scrape cancelled"})
			return
		}

		rtSnap, snapErr := snapshotForJob(c.Request.Context(), rt, ctrlJob)
		if snapErr != nil {
			core.RespondInternalError(c, snapErr)
			return
		}
		if rtSnap.BatchJobFactory() == nil {
			c.JSON(http.StatusServiceUnavailable, contracts.ErrorResponse{Error: factoryUnavailableMessage})
			return
		}
		orch := NewRescrapeOrchestrator(RescrapeDeps{
			JobStore:  deps.GetJobStore(),
			WfFactory: &apiWorkflowFactory{snap: rtSnap},
			Persist:   deps.GetJobStore(),
			Broadcast: &runtimeStateBroadcaster{rs: rt.GetRuntime()},
			ServerCtx: rt.ServerCtx(),
		})

		result, err := orch.BulkRescrape(scrapeCtx, jobID, req.MovieIDs, rescrapeReq)
		if err != nil {
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		jobResponse := buildBatchJobResponse(result.JobStatus)
		enrichBatchJobResponse(c.Request.Context(), deps, jobResponse)

		c.JSON(http.StatusOK, contracts.BulkRescrapeResponse{
			Results:   result.Results,
			Succeeded: result.Succeeded,
			Failed:    result.Failed,
			Job:       jobResponse,
		})
	}
}

func processBulkRescrapeMovie(ctx context.Context, movieID string, job worker.BatchJobInterface, req *contracts.BatchRescrapeRequest) (*contracts.BulkRescrapeMovieResult, *worker.RescrapeRecoveryHandle) {
	mergeOpts, mergeEnabled, mergeErr := resolveRescrapeMergeOptions(req)
	if mergeErr != nil {
		return &contracts.BulkRescrapeMovieResult{
			MovieID: movieID,
			Status:  models.RescrapeStatusFailed,
			Error:   fmt.Sprintf("invalid merge options: %v", mergeErr),
		}, nil
	}
	cmd := worker.RescrapeCmd{
		MovieID:           movieID,
		ManualSearchInput: req.ManualSearchInput,
		SelectedScrapers:  req.SelectedScrapers,
		Force:             req.Force,
		Merge:             mergeOpts,
		MergeEnabled:      mergeEnabled,
	}
	result, err := job.Rescrape(ctx, cmd)
	if err != nil {
		return &contracts.BulkRescrapeMovieResult{
			MovieID: movieID,
			Status:  models.RescrapeStatusFailed,
			Error:   fmt.Sprintf("Rescrape failed: %v", err),
		}, nil
	}

	if result.Status == models.RescrapeStatusGone {
		return &contracts.BulkRescrapeMovieResult{
			MovieID: movieID,
			Status:  models.RescrapeStatusFailed,
			Error:   "Job was deleted during rescrape",
		}, nil
	}

	if result.Status == models.RescrapeStatusConflict {
		return &contracts.BulkRescrapeMovieResult{
			MovieID: movieID,
			Status:  models.RescrapeStatusFailed,
			Error:   "Concurrent rescrape conflict",
		}, nil
	}

	if result.Status == models.RescrapeStatusFailed {
		return &contracts.BulkRescrapeMovieResult{
			MovieID: movieID,
			Status:  models.RescrapeStatusFailed,
			Error:   result.Error,
		}, nil
	}

	return &contracts.BulkRescrapeMovieResult{
		MovieID:                movieID,
		Status:                 models.RescrapeStatusSuccess,
		Movie:                  contracts.MovieViewFromModel(result.Movie),
		TranslationWarningCode: result.TranslationWarningCode,
	}, result.PosterRecovery
}
