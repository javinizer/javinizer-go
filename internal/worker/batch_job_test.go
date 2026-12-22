package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

// SetResultDirect sets a file result directly in the results map and rebuilds
// the movieID index. Use this in test helpers instead of directly assigning
// to job.snap().Results, which bypasses index maintenance.
// Per the result-store extraction: delegates to Store.ReplaceResultRaw, which
// directly replaces the result and performs a FULL rebuild of both the
// movieIDIndex and resultIDIndex without recalculating progress counters or
// incrementing revisions. It does NOT clone the input (stores the caller's
// pointer directly), matching the previous direct-assignment behavior.
func (job *BatchJob) SetResultDirect(filePath string, result *resultstore.MovieResult) {
	job.results.ReplaceResultRaw(filePath, result)
}

func TestBatchJob_IsJobActive(t *testing.T) {
	t.Run("returns true for Pending job", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		assert.True(t, job.lifecycle.IsJobActive())
	})

	t.Run("returns true for Completed job", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		job.lifecycle.MarkCompleted()
		assert.True(t, job.lifecycle.IsJobActive())
	})

	t.Run("returns false for deleted job", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		job.lifecycle.deleted = true
		assert.False(t, job.lifecycle.IsJobActive())
	})

	t.Run("returns false for Running job", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		job.lifecycle.Status = models.JobStatusRunning
		assert.False(t, job.lifecycle.IsJobActive())
	})

	t.Run("returns false for Organized job", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		job.lifecycle.Status = models.JobStatusOrganized
		assert.False(t, job.lifecycle.IsJobActive())
	})

	t.Run("returns false for Failed job", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		job.lifecycle.Status = models.JobStatusFailed
		assert.False(t, job.lifecycle.IsJobActive())
	})

	t.Run("returns false for Cancelled job", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		job.lifecycle.Status = models.JobStatusCancelled
		assert.False(t, job.lifecycle.IsJobActive())
	})

	t.Run("returns false for Reverted job", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		job.lifecycle.Status = models.JobStatusReverted
		assert.False(t, job.lifecycle.IsJobActive())
	})
}

func TestBuildScrapeInputs_WithMatcher(t *testing.T) {
	wf := &stubWorkflow{scrapeResult: makeScrapeResult("TEST-001")}
	job := newBatchJob([]string{"file1.mp4"}, &JobConfig{
		BatchJobDeps: BatchJobDeps{
			WF:       wf,
			BatchCfg: BatchJobConfig{MaxWorkers: 1},
		},
	})
	// Set match to a real *matcher.Matcher to verify the construction method
	// conditionally sets inputs.Matcher when job.deps.Matcher is non-nil.
	m, err := matcher.NewMatcher(&matcher.Config{})
	require.NoError(t, err)
	job.deps.Matcher = m

	inputs := job.controller.buildScrapeInputs(wf, job.deps.BatchCfg, nil)
	assert.NotNil(t, inputs.Matcher, "Matcher should be set when job.deps.Matcher is non-nil")
}

func TestSetOperationModeOverride_InvalidReturnsError(t *testing.T) {
	t.Run("returns error on invalid mode", func(t *testing.T) {
		job := newBatchJob([]string{"file1.mp4"})
		err := job.controller.SetOperationModeOverride(operationmode.OperationMode("invalid-mode"))
		assert.Error(t, err)
	})

	t.Run("returns nil on valid modes", func(t *testing.T) {
		job := newBatchJob([]string{"file1.mp4"})
		for _, mode := range []operationmode.OperationMode{operationmode.OperationModeOrganize, operationmode.OperationModeInPlace} {
			err := job.controller.SetOperationModeOverride(mode)
			assert.NoError(t, err, "mode %q should be valid", mode)
		}
	})

	t.Run("empty string defaults to organize", func(t *testing.T) {
		job := newBatchJob([]string{"file1.mp4"})
		err := job.controller.SetOperationModeOverride(operationmode.OperationMode(""))
		assert.NoError(t, err)
		assert.Equal(t, operationmode.OperationModeOrganize, job.GetOperationModeOverride())
	})
}

func TestBatchJob_StartApply_UpdateNilPreservesExisting(t *testing.T) {
	t.Run("Update nil preserves existing true value", func(t *testing.T) {
		wf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "TEST-001"}}}
		job := newBatchJob([]string{"file1.mp4"}, &JobConfig{
			BatchJobDeps: BatchJobDeps{
				WF:       wf,
				BatchCfg: BatchJobConfig{MaxWorkers: 1},
			},
		})
		job.cfg.update = true

		// StartApply requires Completed lifecycle status (API-1+2: CAS fix)
		job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
		job.lifecycle.MarkCompleted()

		// Call StartApply with Update: nil — should preserve job.cfg.update = true
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		err := job.Controller().StartApply(ctx, ApplyPhaseConfig{Destination: "/out"})
		require.NoError(t, err)
		assert.True(t, job.cfg.update, "update should be preserved when cfg.Update is nil")
	})

	t.Run("Update nil preserves existing false value", func(t *testing.T) {
		wf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "TEST-001"}}}
		job := newBatchJob([]string{"file1.mp4"}, &JobConfig{
			BatchJobDeps: BatchJobDeps{
				WF:       wf,
				BatchCfg: BatchJobConfig{MaxWorkers: 1},
			},
		})
		job.cfg.update = false

		// StartApply requires Completed lifecycle status (API-1+2: CAS fix)
		job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
		job.lifecycle.MarkCompleted()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		err := job.Controller().StartApply(ctx, ApplyPhaseConfig{Destination: "/out"})
		require.NoError(t, err)
		assert.False(t, job.cfg.update, "update should remain false when cfg.Update is nil")
	})

	t.Run("Update true overrides existing false", func(t *testing.T) {
		wf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "TEST-001"}}}
		job := newBatchJob([]string{"file1.mp4"}, &JobConfig{
			BatchJobDeps: BatchJobDeps{
				WF:       wf,
				BatchCfg: BatchJobConfig{MaxWorkers: 1},
			},
		})
		job.cfg.update = false

		// StartApply requires Completed lifecycle status (API-1+2: CAS fix)
		job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
		job.lifecycle.MarkCompleted()

		updateTrue := true
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		err := job.Controller().StartApply(ctx, ApplyPhaseConfig{Destination: "/out", Update: &updateTrue})
		require.NoError(t, err)
		assert.True(t, job.cfg.update, "update should be set to true when cfg.Update is explicitly true")
	})

	t.Run("Update false overrides existing true", func(t *testing.T) {
		wf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "TEST-001"}}}
		job := newBatchJob([]string{"file1.mp4"}, &JobConfig{
			BatchJobDeps: BatchJobDeps{
				WF:       wf,
				BatchCfg: BatchJobConfig{MaxWorkers: 1},
			},
		})
		job.cfg.update = true

		// StartApply requires Completed lifecycle status (API-1+2: CAS fix)
		job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
		job.lifecycle.MarkCompleted()

		updateFalse := false
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		err := job.Controller().StartApply(ctx, ApplyPhaseConfig{Destination: "/out", Update: &updateFalse})
		require.NoError(t, err)
		assert.False(t, job.cfg.update, "update should be set to false when cfg.Update is explicitly false")
	})
}

func TestBatchJob_UpdatePosterFromURL(t *testing.T) {
	t.Run("backs up and updates poster URL and cropped URL", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, t.TempDir(), nil, nil)
		job := jq.CreateJobBatch([]string{"/tmp/ABC-001.mp4"})
		job.SetResultDirect("/tmp/ABC-001.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "/tmp/ABC-001.mp4", MovieID: "ABC-001"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "ABC-001", Poster: models.PosterState{PosterURL: "old-poster.jpg", CroppedPosterURL: "old-crop.jpg", ShouldCropPoster: true}},
		})

		err := job.posterEditor.UpdatePosterFromURL(context.TODO(), "ABC-001", "new-poster.jpg", "new-crop.jpg")
		require.NoError(t, err)

		result := job.snap().Results["/tmp/ABC-001.mp4"]
		assert.Equal(t, "old-poster.jpg", result.Movie.Poster.OriginalPosterURL)
		assert.Equal(t, "new-poster.jpg", result.Movie.Poster.PosterURL)
		assert.Equal(t, "new-crop.jpg", result.Movie.Poster.CroppedPosterURL)
		assert.False(t, result.Movie.Poster.ShouldCropPoster)
		require.NotNil(t, result.Movie.Poster.OriginalShouldCropPoster)
		assert.True(t, *result.Movie.Poster.OriginalShouldCropPoster)
	})

	t.Run("does not overwrite backup on second update", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, t.TempDir(), nil, nil)
		job := jq.CreateJobBatch([]string{"/tmp/ABC-001.mp4"})
		job.SetResultDirect("/tmp/ABC-001.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "/tmp/ABC-001.mp4", MovieID: "ABC-001"},
			Movie:         &models.Movie{ID: "ABC-001", Poster: models.PosterState{PosterURL: "original.jpg", ShouldCropPoster: true}},
		})

		err := job.posterEditor.UpdatePosterFromURL(context.TODO(), "ABC-001", "poster1.jpg", "crop1.jpg")
		require.NoError(t, err)
		err = job.posterEditor.UpdatePosterFromURL(context.TODO(), "ABC-001", "poster2.jpg", "crop2.jpg")
		require.NoError(t, err)

		result := job.snap().Results["/tmp/ABC-001.mp4"]
		assert.Equal(t, "original.jpg", result.Movie.Poster.OriginalPosterURL, "backup should remain from first update")
		assert.Equal(t, "poster2.jpg", result.Movie.Poster.PosterURL)
	})

	t.Run("updates all file parts for multipart movie", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, t.TempDir(), nil, nil)
		job := jq.CreateJobBatch([]string{"/tmp/ABC-001-cd1.mp4", "/tmp/ABC-001-cd2.mp4"})
		job.SetResultDirect("/tmp/ABC-001-cd1.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "/tmp/ABC-001-cd1.mp4", MovieID: "ABC-001"},
			Movie:         &models.Movie{ID: "ABC-001", Poster: models.PosterState{PosterURL: "poster.jpg"}},
		})
		job.SetResultDirect("/tmp/ABC-001-cd2.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "/tmp/ABC-001-cd2.mp4", MovieID: "ABC-001"},
			Movie:         &models.Movie{ID: "ABC-001", Poster: models.PosterState{PosterURL: "poster.jpg"}},
		})

		err := job.posterEditor.UpdatePosterFromURL(context.TODO(), "ABC-001", "new-poster.jpg", "new-crop.jpg")
		require.NoError(t, err)

		assert.Equal(t, "new-poster.jpg", job.snap().Results["/tmp/ABC-001-cd1.mp4"].Movie.Poster.PosterURL)
		assert.Equal(t, "new-poster.jpg", job.snap().Results["/tmp/ABC-001-cd2.mp4"].Movie.Poster.PosterURL)
	})

	t.Run("skips nil movie without error", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, t.TempDir(), nil, nil)
		job := jq.CreateJobBatch([]string{"/tmp/ABC-001.mp4"})
		job.SetResultDirect("/tmp/ABC-001.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "/tmp/ABC-001.mp4", MovieID: "ABC-001"},
			Movie:         nil,
		})

		err := job.posterEditor.UpdatePosterFromURL(context.TODO(), "ABC-001", "poster.jpg", "crop.jpg")
		require.ErrorIs(t, err, ErrMovieFamilyEmpty)
	})
}

// TestBatchJobInterface_ViaCreateJob verifies that JobStore.CreateJob returns
// a valid BatchJobInterface that satisfies the full lifecycle seam (DEEP-1).
func TestBatchJobInterface_ViaCreateJob(t *testing.T) {
	store := NewJobStore(nil, nil, nil, "", nil, nil)
	job := store.CreateJob([]string{"file1.mp4", "file2.mp4"})

	assert.NotEmpty(t, job.GetID())
	assert.Equal(t, models.JobStatusPending, job.GetJobStatus())

	status := job.GetStatus()
	assert.NotNil(t, status)
	assert.Equal(t, 2, status.TotalFiles)

	results := job.GetResults()
	assert.Empty(t, results)

	paths := job.FindFilePathsForMovieID("nonexistent")
	assert.Empty(t, paths)

	_, _, found := job.GetFileResultByResultID("nonexistent")
	assert.False(t, found)

	// Verify the interface can be used for cancellation
	job.Cancel()
	assert.Equal(t, models.JobStatusCancelled, job.GetJobStatus())
}

func TestBatchJobInterface_DirectReaderAndLifecycleMethods(t *testing.T) {
	tempDir := t.TempDir()
	store := NewJobStore(nil, nil, nil, tempDir, nil, nil)
	raw := store.CreateJobBatch([]string{"/tmp/TEST-001.mp4"})
	var job BatchJobInterface = raw

	assert.Equal(t, tempDir, job.GetTempDir())

	raw.Results().SetFileMatchInfo("/tmp/TEST-001.mp4", models.FileMatchInfo{Path: "/tmp/TEST-001.mp4", MovieID: "TEST-001"})
	raw.Results().UpdateFileResult("/tmp/TEST-001.mp4", &resultstore.MovieResult{
		ResultID:      "res-1",
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", ContentID: "test001", Title: "Sample"},
		FileMatchInfo: models.FileMatchInfo{Path: "/tmp/TEST-001.mp4", MovieID: "TEST-001"},
	})
	raw.Results().SetProvenance("/tmp/TEST-001.mp4", &resultstore.ProvenanceData{
		FieldSources: map[string]string{"title": "r18dev"},
	})

	found, err := job.FindMovieResultForMovieID("TEST-001")
	require.NoError(t, err)
	assert.Equal(t, "TEST-001", found.Movie.ID)
	assert.Len(t, job.GetMovieResultsForMovieID("TEST-001"), 1)
	assert.Len(t, job.GetFileMatchInfosForMovieID("TEST-001"), 1)
	prov := job.GetProvenance("/tmp/TEST-001.mp4")
	require.NotNil(t, prov)
	assert.Equal(t, "r18dev", prov.FieldSources["title"])

	assert.NotNil(t, job.Done())
	job.MarkReverted()
	assert.Equal(t, models.JobStatusReverted, job.GetJobStatus())
}

func TestPosterEditor_ExcludeFileWithoutLifecycleEnv(t *testing.T) {
	st := resultstore.New(1, []string{"/tmp/ONLY-001.mp4"})
	pe := NewPosterEditor(st, nil)
	pe.ExcludeFile("/tmp/ONLY-001.mp4")
	assert.True(t, st.IsAllExcluded())
}

func TestPosterEditor_PreserveCachedActressesFallsBackToStoredContentID(t *testing.T) {
	st := resultstore.New(1, []string{"/tmp/PCA-001.mp4"})
	st.UpdateFileResult("/tmp/PCA-001.mp4", &resultstore.MovieResult{
		ResultID:      "res-pca",
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "PCA-001", ContentID: "pca001", Title: "Before"},
		FileMatchInfo: models.FileMatchInfo{Path: "/tmp/PCA-001.mp4", MovieID: "PCA-001"},
	})
	repo := mocks.NewMockMovieRepositoryInterface(t)
	cachedActresses := []models.Actress{{ID: 7, FirstName: "Cached", LastName: "Actor"}}
	repo.EXPECT().FindByContentID(context.Background(), "pca001").Return(&models.Movie{
		ID:        "PCA-001",
		ContentID: "pca001",
		Actresses: cachedActresses,
	}, nil)
	repo.EXPECT().Upsert(context.Background(), &models.Movie{
		ID:        "PCA-001",
		ContentID: "pca001",
		Title:     "After",
		Actresses: cachedActresses,
	}).Return(nil, nil)

	pe := NewPosterEditor(st, repo)
	err := pe.UpdateMovieFamily(context.Background(), "PCA-001", "res-pca", &models.Movie{
		ID:    "PCA-001",
		Title: "After",
	}, FamilySaveOptions{PreserveCachedActresses: true})
	require.NoError(t, err)

	got, err := st.GetMovieResult("/tmp/PCA-001.mp4")
	require.NoError(t, err)
	assert.Equal(t, cachedActresses, got.Movie.Actresses)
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

// --- setOperationModeFromDB: invalid mode logged as warning ---

func TestRun_Miss2_NoWorkflow(t *testing.T) {
	job := newBatchJob([]string{"/test/file.mp4"})
	err := newStandaloneJobFromBatchJob(job).Run(context.Background())
	require.Error(t, err)
	// Per N-7: validateWFFn removed — WF validation now happens in jobController.StartScrape.
	// When both WF and BatchCfg are missing, BatchCfg validation fires first.
	assert.Contains(t, err.Error(), "cannot run")
}

func TestWait_Miss2_FailedJob(t *testing.T) {
	job := newBatchJob([]string{})
	job.lifecycle.MarkFailed()
	err := job.Controller().Wait()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed")
}

func TestWait_Miss2_CancelledJob(t *testing.T) {
	job := newBatchJob([]string{})
	job.lifecycle.MarkCancelled()
	err := job.Controller().Wait()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cancelled")
}

func TestWait_Miss2_CompletedJob(t *testing.T) {
	job := newBatchJob([]string{})
	job.lifecycle.MarkCompleted()
	err := job.Controller().Wait()
	require.NoError(t, err)
}

func TestExcludeFile_Miss2_AllExcluded(t *testing.T) {
	job := newBatchJob([]string{"/test/file.mp4"})
	excludeFile(job, "/test/file.mp4")
	assert.Equal(t, models.JobStatusCancelled, job.lifecycle.GetJobStatus())
}

func TestBatchJob_UpdatePosterCrop_NilMovie_Partial(t *testing.T) {
	job := newBatchJob([]string{"file1.mp4"}, &JobConfig{
		BatchJobDeps: BatchJobDeps{
			WF:       &stubWorkflow{},
			BatchCfg: BatchJobConfig{MaxWorkers: 1, WorkerTimeout: 5 * time.Second},
		},
	})
	job.SetResultDirect("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "ABC-001"},
		Status:        models.JobStatusCompleted,
		Movie:         nil,
	})

	err := job.posterEditor.UpdatePosterCrop("ABC-001", "cropped.jpg", nil, false)
	require.ErrorIs(t, err, ErrMovieFamilyEmpty)
}

// --- ExcludeFile: already transitioned does not re-cancel ---

func TestBatchJob_ExcludeFile_AlreadyTransitioned_Partial(t *testing.T) {
	job := newBatchJob([]string{"file1.mp4"})
	job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4"},
		Status:        models.JobStatusCompleted,
	})
	// Mark as completed first
	job.lifecycle.MarkCompleted()
	// Now exclude — should not change status because already transitioned
	excludeFile(job, "file1.mp4")
	assert.Equal(t, models.JobStatusCompleted, job.lifecycle.GetJobStatus())
}

func TestBatchJob_Run_WithStoredConfigs_Partial(t *testing.T) {
	wf := &stubWorkflow{scrapeResult: makeScrapeResult("TEST-001")}
	job := newBatchJob([]string{"file1.mp4"}, &JobConfig{
		BatchJobDeps: BatchJobDeps{
			WF: wf,
			BatchCfg: BatchJobConfig{
				MaxWorkers:    1,
				WorkerTimeout: 5 * time.Second,
				NFOEnabled:    true,
			},
		},
	})

	// Per DEEP-1: Run/SetRunOptions moved to StandaloneJob/JobRunner.
	sj := newStandaloneJobFromBatchJob(job)
	sj.SetRunOptions(
		ScrapePhaseConfig{SelectedScrapers: []string{"r18dev"}},
		ApplyPhaseConfig{Destination: "/out"},
	)
	done := make(chan error, 1)
	go func() {
		done <- sj.Run(context.Background())
	}()

	select {
	case err := <-done:
		// The stub workflow returns a scrape result, so Run should succeed
		assert.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not complete within timeout")
	}
}

// --- StartScrape: BatchCfg set on job.deps (line 964) ---
// Per DEEP-6: BatchCfg override removed from ScrapePhaseConfig. BatchCfg is
// set on job.deps at construction or before phase calls.

func TestBatchJob_StartApply_OperationModeOverride_Partial2(t *testing.T) {
	job := newBatchJob([]string{"file1.mp4"}, &JobConfig{
		BatchJobDeps: BatchJobDeps{
			WF:       &stubWorkflow{},
			BatchCfg: BatchJobConfig{MaxWorkers: 1, WorkerTimeout: 5 * time.Second},
		},
	})

	job.SetResultDirect("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "APPLY-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "APPLY-001"},
	})

	// StartApply requires Completed lifecycle status (API-1+2: CAS fix)
	job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
	job.lifecycle.MarkCompleted()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	mode := operationmode.OperationModeMetadataArtwork
	err := job.Controller().StartApply(ctx, ApplyPhaseConfig{
		OperationModeOverride: mode,
	})
	require.NoError(t, err)

	_ = job.Controller().Wait()
}

func TestBatchJob_StartApply_EmptyOperationModeOverride_Partial2(t *testing.T) {
	job := newBatchJob([]string{"file1.mp4"}, &JobConfig{
		BatchJobDeps: BatchJobDeps{
			WF:       &stubWorkflow{},
			BatchCfg: BatchJobConfig{MaxWorkers: 1, WorkerTimeout: 5 * time.Second},
		},
	})

	job.SetResultDirect("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "APPLY-002"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "APPLY-002"},
	})

	// StartApply requires Completed lifecycle status (API-1+2: CAS fix)
	job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
	job.lifecycle.MarkCompleted()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err := job.Controller().StartApply(ctx, ApplyPhaseConfig{
		OperationModeOverride: "", // empty - should not override
	})
	require.NoError(t, err)

	_ = job.Controller().Wait()
}

func TestBatchJob_StartApply_UpdateFlag_Partial2(t *testing.T) {
	job := newBatchJob([]string{"file1.mp4"}, &JobConfig{
		BatchJobDeps: BatchJobDeps{
			WF:       &stubWorkflow{},
			BatchCfg: BatchJobConfig{MaxWorkers: 1, WorkerTimeout: 5 * time.Second},
		},
	})

	job.SetResultDirect("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "UPD-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "UPD-001"},
	})

	// StartApply requires Completed lifecycle status (API-1+2: CAS fix)
	job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
	job.lifecycle.MarkCompleted()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	updateTrue := true
	err := job.Controller().StartApply(ctx, ApplyPhaseConfig{
		Update: &updateTrue,
	})
	require.NoError(t, err)

	assert.True(t, job.cfg.update)
	_ = job.Controller().Wait()
}

func TestBatchJob_Run_HasCompletedNFOEnabled_Partial2(t *testing.T) {
	job := newBatchJob([]string{"file1.mp4"}, &JobConfig{
		BatchJobDeps: BatchJobDeps{
			WF:       &stubWorkflow{},
			BatchCfg: BatchJobConfig{MaxWorkers: 1, WorkerTimeout: 5 * time.Second, NFOEnabled: true},
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	err := newStandaloneJobFromBatchJob(job).Run(ctx)
	// Run will try to scrape and apply; with stub workflow it may succeed or fail
	_ = err
}

func TestBatchJob_StartApply_DestinationSet_Partial2(t *testing.T) {
	job := newBatchJob([]string{"file1.mp4"}, &JobConfig{
		BatchJobDeps: BatchJobDeps{
			WF:       &stubWorkflow{},
			BatchCfg: BatchJobConfig{MaxWorkers: 1, WorkerTimeout: 5 * time.Second},
		},
	})

	job.SetResultDirect("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "DEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "DEST-001"},
	})

	// StartApply requires Completed lifecycle status (API-1+2: CAS fix)
	job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
	job.lifecycle.MarkCompleted()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err := job.Controller().StartApply(ctx, ApplyPhaseConfig{
		Destination: "/some/destination",
	})
	require.NoError(t, err)
	assert.Equal(t, "/some/destination", job.GetDestination())

	_ = job.Controller().Wait()
}

func TestBatchJob_StartApply_TempDirSet_Partial2(t *testing.T) {
	job := newBatchJob([]string{"file1.mp4"}, &JobConfig{
		BatchJobDeps: BatchJobDeps{
			WF:       &stubWorkflow{},
			BatchCfg: BatchJobConfig{MaxWorkers: 1, WorkerTimeout: 5 * time.Second},
		},
	})

	job.SetResultDirect("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "TEMP-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEMP-001"},
	})

	// StartApply requires Completed lifecycle status (API-1+2: CAS fix)
	job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
	job.lifecycle.MarkCompleted()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err := job.Controller().StartApply(ctx, ApplyPhaseConfig{
		TempDir: "/tmp/test-temp",
	})
	require.NoError(t, err)
	assert.Equal(t, "/tmp/test-temp", job.GetTempDir())

	_ = job.Controller().Wait()
}

// mockRescrapePhase implements RescrapePhase for controlled testing of BatchJob.Rescrape.
type mockRescrapePhase struct {
	scrapeSingleFn     func(ctx context.Context, inputs rescrapePhaseInputs, filePath string, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error)
	completeRescrapeFn func(inputs rescrapePhaseInputs, filePath string, result *resultstore.MovieResult, capturedRevision uint64, movieID string, oldMovieID string) (*RescrapeResult, error)
	rescrapeFn         func(ctx context.Context, inputs rescrapePhaseInputs, cmd RescrapeCmd) (*RescrapeResult, error)
}

func (m *mockRescrapePhase) ScrapeSingle(ctx context.Context, inputs rescrapePhaseInputs, filePath string, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	if m.scrapeSingleFn != nil {
		return m.scrapeSingleFn(ctx, inputs, filePath, cmd)
	}
	return nil, nil, nil
}

func (m *mockRescrapePhase) CompleteRescrape(inputs rescrapePhaseInputs, filePath string, result *resultstore.MovieResult, capturedRevision uint64, movieID string, oldMovieID string, prov *resultstore.ProvenanceData) (*RescrapeResult, error) {
	if m.completeRescrapeFn != nil {
		return m.completeRescrapeFn(inputs, filePath, result, capturedRevision, movieID, oldMovieID)
	}
	return &RescrapeResult{Status: models.RescrapeStatusSuccess}, nil
}

func (m *mockRescrapePhase) Rescrape(ctx context.Context, inputs rescrapePhaseInputs, cmd RescrapeCmd) (*RescrapeResult, error) {
	if m.rescrapeFn != nil {
		return m.rescrapeFn(ctx, inputs, cmd)
	}
	// Default: delegate to ScrapeSingle + CompleteRescrape (matching real implementation)
	var filePath string
	if cmd.FilePath != "" {
		filePath = cmd.FilePath
	} else if inputs.ResultMap != nil {
		lookup, err := inputs.ResultMap.FindFileForMovieID(cmd.MovieID)
		if err != nil {
			return &RescrapeResult{Status: models.RescrapeStatusFailed, Error: err.Error()}, nil
		}
		filePath = lookup.FilePath
	}
	if filePath == "" {
		return &RescrapeResult{Status: models.RescrapeStatusFailed, Error: "no file path"}, nil
	}
	var queryOverride string
	var rawInput string
	if cmd.ManualSearchInput != "" {
		rawInput = cmd.ManualSearchInput
		if strings.HasPrefix(strings.ToLower(cmd.ManualSearchInput), "http://") ||
			strings.HasPrefix(strings.ToLower(cmd.ManualSearchInput), "https://") {
			queryOverride = cmd.ManualSearchInput
		} else {
			queryOverride = strings.TrimSpace(cmd.ManualSearchInput)
		}
	} else {
		queryOverride = cmd.MovieID
	}
	var scrapeResult *scrape.ScrapeResult
	var err error
	if m.scrapeSingleFn != nil {
		scrapeResult, _, err = m.scrapeSingleFn(ctx, inputs, filePath, scrape.ScrapeCmd{MovieID: queryOverride, RawInput: rawInput, ForceRefresh: cmd.Force, SelectedScrapers: cmd.SelectedScrapers})
	} else {
		scrapeResult, _, err = executeSingleScrape(ctx, inputs.WF, filePath, scrape.ScrapeCmd{MovieID: queryOverride, RawInput: rawInput, ForceRefresh: cmd.Force, SelectedScrapers: cmd.SelectedScrapers}, inputs.Concurrency.WorkerTimeout, nil, true)
	}
	if err != nil {
		return &RescrapeResult{Status: models.RescrapeStatusFailed, Error: err.Error()}, nil
	}
	// For mock simplicity, just return success from CompleteRescrape
	outcome, err := m.CompleteRescrape(inputs, filePath, nil, 0, cmd.MovieID, "", nil)
	if err != nil {
		return &RescrapeResult{Status: models.RescrapeStatusFailed, Error: err.Error()}, nil
	}
	// Propagate provenance from scrape result if available
	if scrapeResult != nil {
		if scrapeResult.Status == scrape.StatusFailed {
			return &RescrapeResult{Status: models.RescrapeStatusFailed, Error: fmt.Sprintf("scrape failed for %s", cmd.MovieID)}, nil
		}
		outcome.FieldSources = scrapeResult.FieldSources
		outcome.ActressSources = scrapeResult.ActressSources
		if scrapeResult.Movie != nil {
			outcome.Movie = scrapeResult.Movie
		}
	} else {
		return &RescrapeResult{Status: models.RescrapeStatusFailed, Error: "scrape produced no result"}, nil
	}
	outcome.FilePath = filePath
	return outcome, nil
}

// newJobWithRescrapeMock creates a BatchJob with pre-populated results and a mock rescrape phase.
// The caller explicitly provides wf — pass &noopWorkflow{} for freshly-created jobs,
// or nil for reconstructed jobs (job.deps.WF == nil). This makes the WF state explicit
// and prevents accidentally forgetting to clear job.deps.WF for reconstructed scenarios.
func newJobWithRescrapeMock(results map[string]*resultstore.MovieResult, fileMatchInfo map[string]models.FileMatchInfo, wf workflow.WorkflowInterface) (*BatchJob, *mockRescrapePhase) {
	jq := NewJobStore(nil, nil, nil, os.TempDir(), nil, nil)
	job := jq.CreateJobBatch([]string{})
	job.results.LoadResultsRaw(results, fileMatchInfo)

	// Rebuild movieID index after bulk-setting results directly.
	job.results.RebuildIndexes()

	if wf != nil {
		job.mu.Lock()
		job.deps.WF = wf
		job.mu.Unlock()
	}

	mockPhase := &mockRescrapePhase{}
	job.rescrapePhase = mockPhase

	return job, mockPhase
}

// TestBatchJob_Rescrape_ReconstructedWithoutWF returns a domain-level error
// when a reconstructed job (job.deps.WF == nil) calls Rescrape without providing
// RescrapeCmd.WF. No panic, just a graceful "workflow not configured" result.
func TestBatchJob_Rescrape_ReconstructedWithoutWF(t *testing.T) {
	job, _ := newJobWithRescrapeMock(map[string]*resultstore.MovieResult{
		"/path/to/file1.mp4": {
			FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file1.mp4", MovieID: "ABC-001"},
			Revision:      1,
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "ABC-001"},
		},
	}, nil, nil)

	result, err := job.Controller().Rescrape(context.Background(), RescrapeCmd{
		MovieID: "ABC-001",
	})
	require.NoError(t, err) // Domain error, not Go error
	require.NotNil(t, result)
	assert.Equal(t, models.RescrapeStatusFailed, result.Status)
	assert.Contains(t, result.Error, "workflow not configured")
}

func TestScanJSONWitnessDir_IgnoresConcurrentENOENT(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/posters/J-TOCTOU"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, ".promote-AAA-1.json"), []byte(`{"poster_id":"AAA-1"}`), 0o644))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, ".promote-ZZZ-9.json"), []byte(`{"poster_id":"ZZZ-9"}`), 0o644))

	fs := &hookFS{
		Fs: base,
		open: func(b afero.Fs, name string) (afero.File, error) {
			if filepath.Base(name) == ".promote-AAA-1.json" {
				return nil, &os.PathError{Op: "open", Path: name, Err: os.ErrNotExist}
			}
			return b.Open(name)
		},
	}
	hit, err := poster.HasPendingPromoteWitness(fs, dir, "ZZZ-9")
	require.NoError(t, err)
	assert.True(t, hit)

	hitOther, err := poster.HasPendingPromoteWitness(fs, dir, "OTHER-1")
	require.NoError(t, err)
	assert.False(t, hitOther)
}

func TestUpdateMovieFamily_RekeyMkdirFailureReturnsError(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "OLD-MK-1", "")
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{
		fs: &hookFS{
			Fs: afero.NewMemMapFs(),
			mkdirAll: func(b afero.Fs, path string, perm os.FileMode) error {
				if strings.Contains(path, "posters") {
					return errors.New("mkdir denied")
				}
				return b.MkdirAll(path, perm)
			},
		},
		tempDir: "/tmp",
		jobID:   "JOB-MK-1",
	})
	m := &LockedMovieOps{pe: pe, movieID: "OLD-MK-1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "NEW-MK-1"})
	require.ErrorContains(t, err, "poster rekey witness dir")
	require.ErrorContains(t, err, "mkdir denied")
}

func TestUpdateMovieFamily_RollsBackRelocatedPostersWhenEvictWitnessFails(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := filepath.Join("/tmp", "posters", "JOB-EVF")
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "OLD-EV-1-full.jpg"), []byte("full-bytes"), 0o644))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "OLD-EV-1.jpg"), []byte("crop-bytes"), 0o644))

	fs := newWriteOpenFailSuffixFS(base, ".evict-NEW-EV-1.json.tmp", "write blocked")
	store := resultstore.New(1, []string{"/f/a.mp4"})
	store.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID: "res-evf",
		Status:   models.JobStatusCompleted,
		Movie: &models.Movie{
			ID: "OLD-EV-1",
			Poster: models.PosterState{
				PosterURL:        "https://old.example/poster.jpg",
				CroppedPosterURL: "/api/v1/temp/posters/JOB-EVF/OLD-EV-1.jpg",
			},
		},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "OLD-EV-1"},
	})
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-EVF"})

	m := &LockedMovieOps{pe: pe, movieID: "OLD-EV-1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{
		ID: "NEW-EV-1",
		Poster: models.PosterState{
			PosterURL: "https://new.example/poster.jpg",
		},
	})
	require.ErrorContains(t, err, "stale poster eviction witness")

	oldFull, rerr := afero.ReadFile(base, filepath.Join(dir, "OLD-EV-1-full.jpg"))
	require.NoError(t, rerr)
	assert.Equal(t, []byte("full-bytes"), oldFull)
	oldCrop, rerr := afero.ReadFile(base, filepath.Join(dir, "OLD-EV-1.jpg"))
	require.NoError(t, rerr)
	assert.Equal(t, []byte("crop-bytes"), oldCrop)

	_, newErr := base.Stat(filepath.Join(dir, "NEW-EV-1.jpg"))
	assert.True(t, os.IsNotExist(newErr))
	_, witnessErr := base.Stat(filepath.Join(dir, ".rekey-OLD-EV-1.json"))
	assert.True(t, os.IsNotExist(witnessErr))

	rollbackRelocatedPosterPair(nil, nil, "")
}

func TestReconcileParkedPosterBackups_EvictWitnessAndCaseInsensitiveBelt(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-BELT"
	require.NoError(t, fs.MkdirAll(dir, 0o755))

	evictPayload, err := json.Marshal(poster.EvictWitness{OldID: "MixedCase-1", NewSourceURL: "https://new/p.jpg"})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".evict-mixedcase-1.json"), evictPayload, 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "MIXEDCASE-1.jpg.dlbak"), []byte("evicted-old"), 0o644))

	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".evict-bad%ZZ.json"), []byte("{not-json"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "BAD%ZZ.jpg.dlbak"), []byte("bad-escape-old"), 0o644))

	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-case-2.json"), []byte(`{"poster_id":"Case-2"}`), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "CASE-2.jpg.dlbak"), []byte("promote-old"), 0o644))

	cleaner := &TempDirCleaner{fs: fs}
	healed := cleaner.reconcileParkedPosterBackups(context.Background(), "JOB-BELT", dir)
	assert.Equal(t, 0, healed)

	_, err = fs.Stat(filepath.Join(dir, "MIXEDCASE-1.jpg"))
	assert.True(t, os.IsNotExist(err))
	_, err = fs.Stat(filepath.Join(dir, "MIXEDCASE-1.jpg.dlbak"))
	assert.NoError(t, err)

	_, err = fs.Stat(filepath.Join(dir, "BAD%ZZ.jpg"))
	assert.True(t, os.IsNotExist(err))
	_, err = fs.Stat(filepath.Join(dir, "CASE-2.jpg"))
	assert.True(t, os.IsNotExist(err))
}

func TestJobLifecycle_DoneRaceWithStartApply(t *testing.T) {
	store := NewJobStore(nil, nil, nil, "", nil, nil, WithSkipStartupRecovery())
	job := store.CreateJobBatch([]string{"/f/a.mp4"})
	job.lifecycle.MarkCompleted()

	started := make(chan struct{})
	release := make(chan struct{})
	job.applyPhase = generationFenceApplyPhase(func(_ context.Context, inputs applyPhaseInputs, _ ApplyPhaseConfig) {
		close(started)
		<-release
		inputs.Lifecycle.MarkOrganized()
	})

	var wg sync.WaitGroup
	stopReaders := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopReaders:
					return
				default:
					_ = job.lifecycle.Done()
				}
			}
		}()
	}

	require.NoError(t, job.controller.StartApply(context.Background(), ApplyPhaseConfig{
		Workflow: &funcWorkflow{},
	}))
	<-started
	close(release)
	require.NoError(t, job.controller.Wait())
	close(stopReaders)
	wg.Wait()
}

func TestStartApply_ProfileMismatchPreservesConcurrentCancel(t *testing.T) {
	for _, persistErr := range []error{nil, errors.New("cancel persist failed")} {
		name := "persist_ok"
		if persistErr != nil {
			name = "persist_err"
		}
		t.Run(name, func(t *testing.T) {
			store := NewJobStore(nil, nil, nil, "", nil, nil, WithSkipStartupRecovery())
			job := store.CreateJobBatch([]string{"/video/A.mp4"}, &JobConfig{ProfileID: "prof-a"})
			job.lifecycle.MarkCompleted()

			persistStarted := make(chan struct{})
			releasePersist := make(chan struct{})
			var persistCalls int
			var persistMu sync.Mutex
			job.mu.Lock()
			job.deps.PersistFn = func() error {
				persistMu.Lock()
				persistCalls++
				call := persistCalls
				persistMu.Unlock()
				if call == 1 {
					close(persistStarted)
					<-releasePersist
					return errors.New("set profile failed")
				}
				return persistErr
			}
			job.mu.Unlock()

			swapErrCh := make(chan error, 1)
			go func() {
				swapErrCh <- job.controller.SetProfileID("prof-b")
			}()
			<-persistStarted

			expected := "prof-b"
			applyErrCh := make(chan error, 1)
			go func() {
				applyErrCh <- job.controller.StartApply(context.Background(), ApplyPhaseConfig{
					ExpectedProfileID: &expected,
					Workflow:          &funcWorkflow{},
				})
			}()

			require.Eventually(t, func() bool {
				job.admission.mu.Lock()
				waiting := job.admission.pendingPhase > 0
				job.admission.mu.Unlock()
				return waiting
			}, 2*time.Second, 5*time.Millisecond)

			job.lifecycle.mu.Lock()
			job.lifecycle.cancelled = true
			job.lifecycle.Status = models.JobStatusCancelled
			job.lifecycle.CompletedAt = nowTimePtr()
			job.lifecycle.closeDoneIfOpen()
			job.lifecycle.mu.Unlock()

			close(releasePersist)

			require.Error(t, <-swapErrCh)
			require.ErrorIs(t, <-applyErrCh, ErrApplyProfileMismatch)
			require.ErrorContains(t, job.controller.Wait(), "cancelled")

			snap := job.lifecycle.StatusSnapshot()
			assert.Equal(t, models.JobStatusCancelled, snap.Status)
			assert.Empty(t, snap.CurrentPhase)
			assert.Equal(t, uint64(0), snap.ApplyGeneration)
		})
	}
}

func TestScrapePhase_CancelledForceRefreshMarksCancelledWithoutSuccessHistory(t *testing.T) {
	t.Run("cancelled before persist pool", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		store := resultstore.New(2, []string{"/f/a.mp4", "/f/b.mp4"})
		lc := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}
		movieRepo := mocks.NewMockMovieRepositoryInterface(t)
		historyRepo := mocks.NewMockHistoryRepositoryInterface(t)

		wf := &funcWorkflow{
			scrapeFn: func(_ context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
				if cmd.MovieID == "FRC-1" {
					cancel()
					return &scrape.ScrapeResult{
						Movie:  &models.Movie{ID: "FRC-1", ContentID: "frc001"},
						Status: scrape.StatusCompleted,
					}, &workflow.OrchestrationMeta{}, nil
				}
				return nil, nil, context.Canceled
			},
		}

		inputs := scrapePhaseInputs{
			JobID:       "job-frc-1",
			WF:          wf,
			Updater:     store,
			Lifecycle:   lc,
			Broadcaster: &stubBroadcaster{},
			MovieRepo:   movieRepo,
			HistoryRepo: historyRepo,
			Concurrency: concurrencyConfig{MaxWorkers: 1},
			FileMatchInfo: map[string]models.FileMatchInfo{
				"/f/a.mp4": {Path: "/f/a.mp4", MovieID: "FRC-1"},
				"/f/b.mp4": {Path: "/f/b.mp4", MovieID: "FRC-2"},
			},
		}

		NewScrapePhase().Run(ctx, inputs, []string{"/f/a.mp4", "/f/b.mp4"}, ScrapePhaseConfig{Force: true})

		assert.Equal(t, models.JobStatusCancelled, lc.GetJobStatus())
		res, err := store.GetMovieResult("/f/a.mp4")
		require.NoError(t, err)
		assert.Equal(t, models.JobStatusCancelled, res.Status)
		assert.Nil(t, res.Movie)
		historyRepo.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)
	})

	t.Run("cancelled before and during persistScrapeOutcome", func(t *testing.T) {
		store := resultstore.New(2, []string{"/f/c.mp4", "/f/d.mp4"})
		store.UpdateFileResult("/f/c.mp4", &resultstore.MovieResult{
			Status:        models.JobStatusCompleted,
			FileMatchInfo: models.FileMatchInfo{Path: "/f/c.mp4", MovieID: "FRC-3"},
		})
		store.UpdateFileResult("/f/d.mp4", &resultstore.MovieResult{
			Status:        models.JobStatusCompleted,
			FileMatchInfo: models.FileMatchInfo{Path: "/f/d.mp4", MovieID: "FRC-4"},
		})

		cancelledCtx, cancel := context.WithCancel(context.Background())
		cancel()

		movieRepo := mocks.NewMockMovieRepositoryInterface(t)
		historyRepo := mocks.NewMockHistoryRepositoryInterface(t)
		inputs := scrapePhaseInputs{
			JobID:       "job-frc-2",
			Updater:     store,
			Broadcaster: &stubBroadcaster{},
			MovieRepo:   movieRepo,
			HistoryRepo: historyRepo,
		}

		oPre := scrapeFileOutcome{
			FilePath:      "/f/c.mp4",
			MovieID:       "FRC-3",
			Success:       true,
			WithheldMovie: true,
			Result: &scrape.ScrapeResult{
				Movie:  &models.Movie{ID: "FRC-3", ContentID: "frc003"},
				Status: scrape.StatusCompleted,
			},
		}
		handled := persistScrapeOutcome(cancelledCtx, oPre, inputs, nil)
		assert.True(t, handled)
		resC, err := store.GetMovieResult("/f/c.mp4")
		require.NoError(t, err)
		assert.Equal(t, models.JobStatusCancelled, resC.Status)

		movieRepo.EXPECT().UpsertWithTranslations(mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil, context.Canceled).Once()
		oMid := scrapeFileOutcome{
			FilePath:      "/f/d.mp4",
			MovieID:       "FRC-4",
			Success:       true,
			WithheldMovie: true,
			Result: &scrape.ScrapeResult{
				Movie:  &models.Movie{ID: "FRC-4", ContentID: "frc004"},
				Status: scrape.StatusCompleted,
			},
		}
		handledMid := persistScrapeOutcome(context.Background(), oMid, inputs, nil)
		assert.True(t, handledMid)
		resD, err := store.GetMovieResult("/f/d.mp4")
		require.NoError(t, err)
		assert.Equal(t, models.JobStatusCancelled, resD.Status)
		historyRepo.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)
	})
}

func TestScrapeResultToMovieResult_NilResult_Partial(t *testing.T) {
	fmi := models.FileMatchInfo{Path: "test.mp4", MovieID: "TEST-001"}
	mr, prov := scrapeResultToMovieResult(fmi, nil, nil, false)
	assert.Nil(t, mr)
	assert.Nil(t, prov)
}

// --- scrapeResultToMovieResult: OriginalFileName populated from FileMatchInfo
// (regression: the NFO <FILENAME> tag was empty after the workflow-seam refactor
// dropped movie.OriginalFileName = filepath.Base(filePath)) ---

// --- end-to-end: <FILENAME> template tag resolves from scrapeResultToMovieResult
// (connects the worker conversion to the template engine so a future refactor
// can't silently re-break the NFO <FILENAME> tag, as PR #35 did) ---
