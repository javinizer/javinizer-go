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

const (
	bulkRescrapeWorkers   = 5
	bulkRescrapeMaxMovies = 100
)

func bulkRescrapeFailed(movieID, errMsg string) *contracts.BulkRescrapeMovieResult {
	return &contracts.BulkRescrapeMovieResult{MovieID: movieID, Status: models.RescrapeStatusFailed, Error: errMsg}
}

func bulkRescrapePool(
	ctx context.Context,
	batchID string,
	job worker.BatchJobInterface,
	movieIDs []string,
	req *contracts.BatchRescrapeRequest,
	progressFn func(movieID string, result *contracts.BulkRescrapeMovieResult, progress float64),
) []contracts.BulkRescrapeMovieResult {
	type rescrapeMovieResult struct {
		movieID string
		result  *contracts.BulkRescrapeMovieResult
	}

	var mu sync.Mutex
	var completedCount int
	results := make([]contracts.BulkRescrapeMovieResult, 0, len(movieIDs))
	movieChan := make(chan string, len(movieIDs))
	resultChan := make(chan rescrapeMovieResult, len(movieIDs))

	var wg sync.WaitGroup
	for range min(bulkRescrapeWorkers, len(movieIDs)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for movieID := range movieChan {
				r := func() (result *contracts.BulkRescrapeMovieResult) {
					defer func() {
						if recovered := recover(); recovered != nil {
							logging.Errorf("Batch rescrape worker panicked on movie %s: %v", movieID, panicutil.FormatRecover(recovered))
							result = bulkRescrapeFailed(movieID, "Rescrape failed unexpectedly")
						}
					}()
					return processBulkRescrapeMovie(ctx, batchID, movieID, job, req)
				}()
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
	return results
}

func batchRescrapeMovies(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		jobID := c.Param("id")
		req, ok := core.BindJSON[contracts.BulkRescrapeRequest](c)
		if !ok {
			return
		}
		admitted, admissionErr := rt.AdmitOfflineEvidenceOperation(req.ShowOfflineEvidence)
		if core.WriteErrorIf(c, http.StatusServiceUnavailable, admissionErr) {
			return
		}
		defer admitted()
		deps := rt.Deps()

		if len(req.MovieIDs) == 0 {
			core.WriteError(c, http.StatusBadRequest, "movie_ids is required and must not be empty")
			return
		}
		if len(req.MovieIDs) > bulkRescrapeMaxMovies {
			core.WriteError(c, http.StatusBadRequest, fmt.Sprintf("movie_ids must not exceed %d items", bulkRescrapeMaxMovies))
			return
		}

		rescrapeReq := &contracts.BatchRescrapeRequest{
			ShowOfflineEvidence: req.ShowOfflineEvidence, Force: req.Force, SelectedScrapers: req.SelectedScrapers,
			Preset: req.Preset, ScalarStrategy: req.ScalarStrategy, ArrayStrategy: req.ArrayStrategy,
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

		scrapeCtx, releaseEvidence, ok := beginBatchRescrapeEvidence(c, rt, req.ShowOfflineEvidence, len(req.MovieIDs))
		if !ok {
			return
		}
		defer releaseEvidence()

		rtSnap, _, ok := requireJobSnapshotWithFactory(c, rt, ctrlJob)
		if !ok {
			return
		}
		orch := newRescrapeOrchestrator(rt, rtSnap, &runtimeStateBroadcaster{rs: rt.GetRuntime()})
		result, err := orch.BulkRescrape(scrapeCtx, jobID, req.MovieIDs, rescrapeReq)
		if core.WriteErrorIf(c, http.StatusInternalServerError, err) {
			return
		}

		jobResponse := buildBatchJobResponse(result.JobStatus)
		enrichBatchJobResponse(c.Request.Context(), deps, jobResponse)
		c.JSON(http.StatusOK, contracts.BulkRescrapeResponse{
			Results: result.Results, Succeeded: result.Succeeded, Failed: result.Failed, Job: jobResponse,
		})
	}
}

func processBulkRescrapeMovie(ctx context.Context, batchID, movieID string, job worker.BatchJobInterface, req *contracts.BatchRescrapeRequest) *contracts.BulkRescrapeMovieResult {
	mergeOpts, mergeEnabled, mergeErr := resolveRescrapeMergeOptions(req)
	if mergeErr != nil {
		return bulkRescrapeFailed(movieID, fmt.Sprintf("invalid merge options: %v", mergeErr))
	}
	cmd := worker.RescrapeCmd{
		MovieID: movieID, ManualSearchInput: req.ManualSearchInput, SelectedScrapers: req.SelectedScrapers,
		Force: req.Force, Merge: mergeOpts, MergeEnabled: mergeEnabled,
	}
	result, err := job.RescrapeDeferred(ctx, batchID, cmd)
	if err != nil {
		return bulkRescrapeFailed(movieID, fmt.Sprintf("Rescrape failed: %v", err))
	}
	switch result.Status {
	case models.RescrapeStatusGone:
		return bulkRescrapeFailed(movieID, "Job was deleted during rescrape")
	case models.RescrapeStatusConflict:
		return bulkRescrapeFailed(movieID, "Concurrent rescrape conflict")
	case models.RescrapeStatusFailed:
		return bulkRescrapeFailed(movieID, result.Error)
	}
	return &contracts.BulkRescrapeMovieResult{
		MovieID: movieID, Status: models.RescrapeStatusSuccess,
		Movie: contracts.MovieViewFromModel(result.Movie), TranslationWarningCode: result.TranslationWarningCode,
	}
}
