package worker

import (
	"context"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFindFileForMovieID_Miss_StaleIndexNilResult(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4"})

	// Set a result then nil it out — simulates stale index
	job.SetResultDirect("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "STALE-001"},
		Status:        models.JobStatusCompleted,
	})
	// Clear it but the index entry may persist
	job.results.ReplaceResultRaw("file1.mp4", nil)

	_, err := job.results.FindFileForMovieID("STALE-001")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestFindFileForMovieID_Miss_MultipleFilesPartNumberSorting(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4", "file2.mp4"})

	job.SetResultDirect("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "MULTI-001", PartNumber: 2, PartSuffix: "b"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "MULTI-001"},
	})
	job.SetResultDirect("file2.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file2.mp4", MovieID: "MULTI-001", PartNumber: 1, PartSuffix: "a"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "MULTI-001"},
	})

	result, err := job.results.FindFileForMovieID("MULTI-001")
	require.NoError(t, err)
	assert.Contains(t, []string{"file1.mp4", "file2.mp4"}, result.FilePath)
}

func TestFindFileForMovieID_Miss_ZeroPartNumber(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4", "file2.mp4"})

	job.SetResultDirect("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "ZERO-001", PartNumber: 0},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "ZERO-001"},
	})
	job.SetResultDirect("file2.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file2.mp4", MovieID: "ZERO-001", PartNumber: 1},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "ZERO-001"},
	})

	result, err := job.results.FindFileForMovieID("ZERO-001")
	require.NoError(t, err)
	assert.Contains(t, []string{"file1.mp4", "file2.mp4"}, result.FilePath)
}

func TestFindFileForMovieID_Miss_SuffixOrder(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4", "file2.mp4"})

	job.SetResultDirect("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "SUFF-001", PartNumber: 1, PartSuffix: "b"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "SUFF-001"},
	})
	job.SetResultDirect("file2.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file2.mp4", MovieID: "SUFF-001", PartNumber: 1, PartSuffix: "a"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "SUFF-001"},
	})

	result, err := job.results.FindFileForMovieID("SUFF-001")
	require.NoError(t, err)
	// Just verify it returns one of the files (sorting behavior uses sort.Strings in resultstore)
	assert.Contains(t, []string{"file1.mp4", "file2.mp4"}, result.FilePath)
}

func TestFindFileForMovieID_Miss_CapturedRevisionAndOldMovieID(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4"})

	job.SetResultDirect("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "ORIG-001"},
		Status:        models.JobStatusCompleted,
		Revision:      42,
		Movie:         &models.Movie{ID: "CHANGED-001"},
	})

	result, err := job.results.FindFileForMovieID("CHANGED-001")
	require.NoError(t, err)
	assert.Equal(t, "file1.mp4", result.FilePath)
	assert.Equal(t, uint64(42), result.CapturedRevision)
	assert.Equal(t, "CHANGED-001", result.OldMovieID)
}

func TestFindFileForMovieID_Miss_OldMovieIDFromFileMatchInfo(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4"})

	job.SetResultDirect("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "FMID-001"},
		Status:        models.JobStatusCompleted,
		Revision:      1,
		Movie:         nil,
	})

	result, err := job.results.FindFileForMovieID("FMID-001")
	require.NoError(t, err)
	assert.Equal(t, "file1.mp4", result.FilePath)
	assert.Equal(t, "FMID-001", result.OldMovieID)
}

func TestFindMovieResultForMovieID_Miss_NoMovie(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4"})

	job.SetResultDirect("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "NOMOV-001"},
		Status:        models.JobStatusCompleted,
		Movie:         nil,
	})

	_, err := job.results.FindMovieResultForMovieID("NOMOV-001")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no movie result found")
}

func TestUpdatePosterFromURL_Miss_NoFilePaths(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{})

	err := job.posterEditor.UpdatePosterFromURL(context.TODO(), "NOFILE-001", "https://example.com/poster.jpg", "https://example.com/cropped.jpg")
	require.ErrorIs(t, err, ErrMovieFamilyEmpty)
}

func TestUpdatePosterCrop_Miss_NoFilePaths(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{})

	err := job.posterEditor.UpdatePosterCrop("NOFILE-001", "https://example.com/cropped.jpg", nil, false)
	require.ErrorIs(t, err, ErrMovieFamilyEmpty)
}

func TestFindFileForMovieID_Miss_NoResult(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4"})

	_, err := job.results.FindFileForMovieID("PRERES-001")
	assert.Error(t, err)
}

func TestRun_Miss_NoWorkflow(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4"})

	err := newStandaloneJobFromBatchJob(job).Run(context.Background())
	require.Error(t, err)
	// Per N-7: validateWFFn removed — WF validation now happens in jobController.StartScrape.
	// When both WF and BatchCfg are missing, BatchCfg validation fires first.
	assert.Contains(t, err.Error(), "cannot run")
}

func TestRun_Miss_NoBatchConfig(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4"})
	job.deps.WF = &funcWorkflow{
		scrapeFn: func(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
			return &scrape.ScrapeResult{Status: scrape.StatusCompleted}, nil, nil
		},
		applyFn: func(context.Context, workflow.ApplyCmd) (*workflow.ApplyResult, error) {
			return &workflow.ApplyResult{}, nil
		},
	}

	err := newStandaloneJobFromBatchJob(job).Run(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "batch config not configured")
}

func TestStartApply_Miss_NoWorkflow(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4"})

	// StartApply requires Completed status (API-1+2: CAS fix for double-start race)
	job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
	job.lifecycle.MarkCompleted()

	err := job.Controller().StartApply(context.Background(), ApplyPhaseConfig{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "workflow not configured")
}

func TestStartScrape_Miss_NoWorkflow(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4"})

	err := job.Controller().StartScrape(context.Background(), []string{"file1.mp4"}, ScrapePhaseConfig{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "workflow not configured")
}

func TestRescrape_Miss_NoWorkflow(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4"})

	result, err := job.Controller().Rescrape(context.Background(), RescrapeCmd{MovieID: "NFW-001"})
	require.NoError(t, err)
	assert.Equal(t, models.RescrapeStatusFailed, result.Status)
}

// --- StartApply: with WF set on job.deps ---
// Per DEEP-6: WF override removed from ApplyPhaseConfig. WF is set on job.deps
// via SetWorkflow before calling phase methods.

func TestStartApply_Miss_CfgWFOverride(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4"})
	job.deps.BatchCfg = BatchJobConfig{MaxWorkers: 1}
	job.deps.WF = &funcWorkflow{
		scrapeFn: func(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
			return &scrape.ScrapeResult{Status: scrape.StatusCompleted}, nil, nil
		},
		applyFn: func(context.Context, workflow.ApplyCmd) (*workflow.ApplyResult, error) {
			return &workflow.ApplyResult{}, nil
		},
	}

	// StartApply requires Completed status (API-1+2: CAS fix for double-start race)
	job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
	job.lifecycle.MarkCompleted()

	err := job.Controller().StartApply(context.Background(), ApplyPhaseConfig{
		Destination:           "/tmp/test",
		OperationModeOverride: "organize",
		TempDir:               t.TempDir(),
	})
	require.NoError(t, err)
}

// --- StartScrape: with WF set on job.deps ---
// Per DEEP-6: WF override removed from ScrapePhaseConfig. WF is set on job.deps
// via SetWorkflow before calling phase methods.

func TestStartScrape_Miss_CfgWFOverride(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4"})
	job.deps.BatchCfg = BatchJobConfig{MaxWorkers: 1}
	job.deps.WF = &funcWorkflow{
		scrapeFn: func(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
			return &scrape.ScrapeResult{Status: scrape.StatusCompleted}, nil, nil
		},
		applyFn: func(context.Context, workflow.ApplyCmd) (*workflow.ApplyResult, error) {
			return &workflow.ApplyResult{}, nil
		},
	}

	err := job.Controller().StartScrape(context.Background(), []string{"file1.mp4"}, ScrapePhaseConfig{})
	require.NoError(t, err)
}
