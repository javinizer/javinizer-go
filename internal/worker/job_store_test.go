package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func TestJobStore_CreateGetDeleteList(t *testing.T) {
	t.Run("Create and get job", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		files := []string{"file1.mp4", "file2.mkv", "file3.avi"}

		job := jq.CreateJobBatch(files)

		assert.NotEmpty(t, job.ID)
		assert.Equal(t, models.JobStatusPending, job.lifecycle.Status)
		assert.Equal(t, 3, job.prog().TotalFiles)
		assert.Equal(t, files, job.snap().Files)
		assert.NotNil(t, job.snap().Results)
		assert.Empty(t, job.snap().Results)
		assert.Equal(t, 0, job.prog().Completed)
		assert.Equal(t, 0, job.prog().Failed)
		assert.Equal(t, 0.0, job.prog().Progress)
		assert.False(t, job.StartedAt.IsZero())
		assert.Nil(t, job.lifecycle.CompletedAt)

		// Retrieve the job
		retrieved, ok := jq.GetJob(job.ID.String())
		require.True(t, ok, "Job should exist")
		assert.Equal(t, job.ID, retrieved.ID)
		assert.Equal(t, job.prog().TotalFiles, retrieved.TotalFiles)
	})

	t.Run("Get non-existent job", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)

		retrieved, ok := jq.GetJob("non-existent-id")
		assert.False(t, ok, "Job should not exist")
		assert.Nil(t, retrieved)
	})

	t.Run("Delete job", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		files := []string{"file1.mp4"}

		job := jq.CreateJobBatch(files)
		jobID := job.ID

		_, ok := jq.GetJob(jobID.String())
		require.True(t, ok, "Job should exist before deletion")

		jq.DeleteJob(jobID.String())

		_, ok = jq.GetJob(jobID.String())
		assert.False(t, ok, "Job should not exist after deletion")
	})

	t.Run("List jobs", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)

		// Initially empty
		jobs := jq.ListJobs()
		assert.Empty(t, jobs)

		job1 := jq.CreateJobBatch([]string{"file1.mp4"})
		job2 := jq.CreateJobBatch([]string{"file2.mkv", "file3.avi"})
		job3 := jq.CreateJobBatch([]string{"file4.mp4"})

		// List should contain all jobs
		jobs = jq.ListJobs()
		assert.Len(t, jobs, 3)

		jobIDs := make(map[string]bool)
		for _, job := range jobs {
			jobIDs[job.ID.String()] = true
		}
		assert.True(t, jobIDs[job1.ID.String()], "Job1 should be in list")
		assert.True(t, jobIDs[job2.ID.String()], "Job2 should be in list")
		assert.True(t, jobIDs[job3.ID.String()], "Job3 should be in list")

		jq.DeleteJob(job2.ID.String())

		// List should have 2 jobs
		jobs = jq.ListJobs()
		assert.Len(t, jobs, 2)
	})

	t.Run("Empty files list", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{})

		assert.Equal(t, 0, job.prog().TotalFiles)
		assert.Empty(t, job.snap().Files)
	})
}

func TestBatchJob_StatusTransitions(t *testing.T) {
	t.Run("MarkStarted", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})

		assert.Equal(t, models.JobStatusPending, job.lifecycle.Status)
		initialStartTime := job.StartedAt

		time.Sleep(10 * time.Millisecond) // Ensure time difference

		job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})

		assert.Equal(t, models.JobStatusRunning, job.lifecycle.Status)
		assert.True(t, job.StartedAt.After(initialStartTime), "StartedAt should be updated")
		assert.Nil(t, job.lifecycle.CompletedAt)
	})

	t.Run("MarkCompleted", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})

		beforeCompletion := time.Now()
		job.lifecycle.MarkCompleted()
		afterCompletion := time.Now()

		assert.Equal(t, models.JobStatusCompleted, job.lifecycle.Status)
		assert.Equal(t, 100.0, job.prog().Progress)
		require.NotNil(t, job.lifecycle.CompletedAt)
		assert.True(t, job.lifecycle.CompletedAt.After(beforeCompletion) || job.lifecycle.CompletedAt.Equal(beforeCompletion))
		assert.True(t, job.lifecycle.CompletedAt.Before(afterCompletion) || job.lifecycle.CompletedAt.Equal(afterCompletion))
	})

	t.Run("MarkFailed", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})

		beforeFailure := time.Now()
		job.lifecycle.MarkFailed()
		afterFailure := time.Now()

		assert.Equal(t, models.JobStatusFailed, job.lifecycle.Status)
		require.NotNil(t, job.lifecycle.CompletedAt)
		assert.True(t, job.lifecycle.CompletedAt.After(beforeFailure) || job.lifecycle.CompletedAt.Equal(beforeFailure))
		assert.True(t, job.lifecycle.CompletedAt.Before(afterFailure) || job.lifecycle.CompletedAt.Equal(afterFailure))
	})

	t.Run("MarkCancelled", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})

		beforeCancellation := time.Now()
		job.lifecycle.MarkCancelled()
		afterCancellation := time.Now()

		assert.Equal(t, models.JobStatusCancelled, job.lifecycle.Status)
		require.NotNil(t, job.lifecycle.CompletedAt)
		assert.True(t, job.lifecycle.CompletedAt.After(beforeCancellation) || job.lifecycle.CompletedAt.Equal(beforeCancellation))
		assert.True(t, job.lifecycle.CompletedAt.Before(afterCancellation) || job.lifecycle.CompletedAt.Equal(afterCancellation))
	})

	t.Run("MarkReverted", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
		job.lifecycle.MarkCompleted()
		job.lifecycle.MarkOrganized()

		beforeReverted := time.Now()
		job.lifecycle.MarkReverted()
		afterReverted := time.Now()

		assert.Equal(t, models.JobStatusReverted, job.lifecycle.Status)
		require.NotNil(t, job.lifecycle.RevertedAt)
		assert.True(t, job.lifecycle.RevertedAt.After(beforeReverted) || job.lifecycle.RevertedAt.Equal(beforeReverted))
		assert.True(t, job.lifecycle.RevertedAt.Before(afterReverted) || job.lifecycle.RevertedAt.Equal(afterReverted))
	})

	t.Run("Full workflow: pending -> running -> completed", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		files := []string{"file1.mp4", "file2.mkv"}
		job := jq.CreateJobBatch(files)

		assert.Equal(t, models.JobStatusPending, job.lifecycle.Status)

		// Mark as running
		job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
		assert.Equal(t, models.JobStatusRunning, job.lifecycle.Status)
		assert.Nil(t, job.lifecycle.CompletedAt)

		// Process files
		now := time.Now()
		job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4"},
			Status:        models.JobStatusCompleted,
			StartedAt:     now,
		})
		job.results.UpdateFileResult("file2.mkv", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "file2.mkv"},
			Status:        models.JobStatusCompleted,
			StartedAt:     now,
		})

		// Mark as completed
		job.lifecycle.MarkCompleted()
		assert.Equal(t, models.JobStatusCompleted, job.lifecycle.Status)
		assert.NotNil(t, job.lifecycle.CompletedAt)
		assert.Equal(t, 100.0, job.prog().Progress)
	})

	t.Run("Revert workflow: organized -> reverted", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
		job.lifecycle.MarkCompleted()
		job.lifecycle.MarkOrganized()

		assert.Equal(t, models.JobStatusOrganized, job.lifecycle.Status)

		// Done channel should be closed after MarkOrganized
		select {
		case <-job.lifecycle.done:
		default:
			t.Fatal("Done channel should be closed after MarkOrganized")
		}

		job.lifecycle.MarkReverted()
		assert.Equal(t, models.JobStatusReverted, job.lifecycle.Status)
		require.NotNil(t, job.lifecycle.RevertedAt)
	})
}

func TestBatchJob_GetStatus(t *testing.T) {
	t.Run("Returns copy with all fields", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		files := []string{"file1.mp4", "file2.mkv"}
		job := jq.CreateJobBatch(files)
		job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})

		now := time.Now()
		job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4"},
			Status:        models.JobStatusCompleted,
			StartedAt:     now,
		})

		status := job.GetStatus()

		assert.Equal(t, job.ID, status.ID)
		assert.Equal(t, job.lifecycle.Status, status.Status)
		assert.Equal(t, job.prog().TotalFiles, status.TotalFiles)
		assert.Equal(t, job.prog().Completed, status.Completed)
		assert.Equal(t, job.prog().Failed, status.Failed)
		assert.Equal(t, job.snap().Files, status.Files)
		assert.Equal(t, job.prog().Progress, status.Progress)
		assert.Equal(t, job.StartedAt, status.StartedAt)
		assert.Len(t, status.Results, 1)
	})

	t.Run("Deep copy of MovieResults - map and MovieResults are independent", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		files := []string{"file1.mp4", "file2.mkv"}
		job := jq.CreateJobBatch(files)

		now := time.Now()
		result1 := &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "IPX-123"},
			Status:        models.JobStatusCompleted,
			StartedAt:     now,
		}
		job.results.UpdateFileResult("file1.mp4", result1)

		status := job.GetStatus()

		// Verify resultstore.MovieResult objects are NOT shared (deep copy)
		// MovieResults should be independent to prevent concurrent mutations
		assert.NotSame(t, job.snap().Results["file1.mp4"], status.Results["file1.mp4"],
			"resultstore.MovieResult pointers should be different (deep copy)")

		assert.Equal(t, job.snap().Results["file1.mp4"].FileMatchInfo.MovieID, status.Results["file1.mp4"].FileMatchInfo.MovieID,
			"resultstore.MovieResult fields should be equal")

		// Modifying a resultstore.MovieResult in the copy should NOT affect original
		status.Results["file1.mp4"].FileMatchInfo.MovieID = "MODIFIED-999"
		assert.Equal(t, "IPX-123", job.snap().Results["file1.mp4"].FileMatchInfo.MovieID,
			"Original resultstore.MovieResult should remain unchanged (deep copy)")
		assert.Equal(t, "MODIFIED-999", status.Results["file1.mp4"].FileMatchInfo.MovieID,
			"Copy resultstore.MovieResult should be modified")

		// Adding new entries to the copy's map doesn't affect original
		status.Results["file2.mkv"] = &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "file2.mkv"},
			Status:        models.JobStatusCompleted,
			StartedAt:     now,
		}
		assert.Len(t, status.Results, 2, "Copy should have 2 results")
		assert.Len(t, job.snap().Results, 1, "Original should still have 1 result (map is independent)")
	})

	t.Run("Copies CompletedAt correctly when nil", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})

		status := job.GetStatus()

		assert.Nil(t, job.lifecycle.CompletedAt)
		assert.Nil(t, status.CompletedAt)
	})

	t.Run("Copies CompletedAt correctly when set", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		job.lifecycle.MarkCompleted()

		status := job.GetStatus()

		require.NotNil(t, job.lifecycle.CompletedAt)
		require.NotNil(t, status.CompletedAt)
		assert.Equal(t, *job.lifecycle.CompletedAt, *status.CompletedAt)

		assert.NotSame(t, job.lifecycle.CompletedAt, status.CompletedAt, "CompletedAt should be copied, not shared")
	})

	t.Run("Empty results map is copied correctly", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})

		status := job.GetStatus()

		assert.Empty(t, status.Results)
		assert.NotNil(t, status.Results)
	})
}

// TestConcurrent_GetStatusAndUpdateFileResult validates thread-safe snapshot access
// This test catches race conditions where handlers read job state while workers update it
func TestConcurrent_GetStatusAndUpdateFileResult(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4", "file2.mkv", "file3.avi"})

	now := time.Now()
	job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "IPX-100"},
		Status:        models.JobStatusRunning,
		StartedAt:     now,
	})

	done := make(chan struct{})
	go func() {
		for i := 0; i < 1000; i++ {
			// Rapidly update multiple file results
			job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
				FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "IPX-" + fmt.Sprintf("%d", i)},
				Status:        models.JobStatusRunning,
				StartedAt:     now,
			})
			job.results.UpdateFileResult("file2.mkv", &resultstore.MovieResult{
				FileMatchInfo: models.FileMatchInfo{Path: "file2.mkv", MovieID: "IPX-" + fmt.Sprintf("%d", i+1000)},
				Status:        models.JobStatusCompleted,
				StartedAt:     now,
			})
		}
		close(done)
	}()

	// Simulate handler reading job state concurrently (the safe pattern)
	for i := 0; i < 1000; i++ {
		// GetStatus() returns a thread-safe snapshot
		status := job.GetStatus()

		// Iterate over results (safe because it's a copy)
		for filePath, result := range status.Results {
			assert.NotEmpty(t, filePath)
			if result != nil {
				assert.NotEmpty(t, result.FileMatchInfo.Path)
			}
		}
	}

	<-done
}

// TestConcurrent_DirectMapAccessIsUnsafe demonstrates the race condition
// This test would fail with -race if we directly accessed job.snap().Results without GetStatus()
// Run with: go test -race -run TestConcurrent_DirectMapAccessIsUnsafe
func TestConcurrent_DirectMapAccessIsUnsafe(t *testing.T) {
	t.Skip("This test demonstrates unsafe pattern - skip to avoid race detector failures")

	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4"})

	now := time.Now()
	job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "IPX-1"},
		Status:        models.JobStatusRunning,
		StartedAt:     now,
	})

	done := make(chan struct{})
	go func() {
		for i := 0; i < 1000; i++ {
			job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
				FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: fmt.Sprintf("IPX-%d", i)},
				Status:        models.JobStatusRunning,
				StartedAt:     now,
			})
		}
		close(done)
	}()

	// UNSAFE: Direct map access without GetStatus() - WOULD FAIL WITH -race
	for i := 0; i < 1000; i++ {
		// This would cause: fatal error: concurrent map iteration and map write
		for filePath := range job.snap().Results {
			_ = filePath
		}
	}

	<-done
}

func TestJobStore_GetJobForControl(t *testing.T) {
	t.Run("returns ControlledJob for existing job", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})

		controlled, ok := jq.GetJobForControl(job.ID.String())
		require.True(t, ok)
		require.NotNil(t, controlled)

		// Verify ControlledJob has read + phase control + cancel methods
		assert.Equal(t, job.ID.String(), controlled.GetID())
		status := controlled.GetStatus()
		assert.True(t, status.Status == models.JobStatusPending || status.Status == models.JobStatusCompleted)

		// Verify cancel is available (from JobCanceller)
		controlled.Cancel()
	})

	t.Run("returns nil and false for nonexistent job", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)

		controlled, ok := jq.GetJobForControl("nonexistent")
		assert.False(t, ok)
		assert.Nil(t, controlled)
	})
}

// TestMarkReverted_StatusAndTimestamp verifies MarkReverted sets status and timestamp
func TestMarkReverted_StatusAndTimestamp(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4"})
	job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
	job.lifecycle.MarkCompleted()
	job.lifecycle.MarkOrganized()

	beforeReverted := time.Now()
	job.lifecycle.MarkReverted()

	assert.Equal(t, models.JobStatusReverted, job.lifecycle.Status)
	require.NotNil(t, job.lifecycle.RevertedAt)
	assert.True(t, job.lifecycle.RevertedAt.After(beforeReverted) || job.lifecycle.RevertedAt.Equal(beforeReverted))
}

// TestMarkReverted_DoneChannelClosed verifies Done channel is closed after MarkReverted
func TestMarkReverted_DoneChannelClosed(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4"})
	job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
	job.lifecycle.MarkCompleted()
	job.lifecycle.MarkOrganized()

	// Done channel should be closed after MarkOrganized
	select {
	case <-job.lifecycle.done:
	default:
		t.Fatal("Done channel should be closed after MarkOrganized")
	}

	// MarkReverted should still work (idempotent close)
	job.lifecycle.MarkReverted()
	assert.Equal(t, models.JobStatusReverted, job.lifecycle.Status)

	// Done channel should still be closed
	select {
	case <-job.lifecycle.done:
	default:
		t.Fatal("Done channel should be closed after MarkReverted")
	}
}

// TestCleanupOldOrganizedJobs_DoesNotDeleteReverted verifies that the cleanup
// goroutine does NOT delete any jobs (it is now a no-op per D-05/HIST-11).

// TestBatchJob_PersistError tests PersistError field getter/setter and GetStatus
func TestBatchJob_PersistError(t *testing.T) {
	t.Run("GetPersistError and SetPersistError", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})

		assert.Empty(t, job.persistError)

		job.controller.SetPersistError("create failed: disk full")
		assert.Equal(t, "create failed: disk full", job.persistError)

		job.controller.SetPersistError("")
		assert.Empty(t, job.persistError)
	})

	t.Run("GetStatus snapshot includes PersistError", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})

		job.controller.SetPersistError("update failed: connection refused")
		snapshot := job.GetStatus()

		assert.Equal(t, "update failed: connection refused", snapshot.PersistError)
	})

	t.Run("PersistError in snapshot is independent copy", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})

		job.controller.SetPersistError("some error")
		snapshot := job.GetStatus()

		job.controller.SetPersistError("different error")
		assert.Equal(t, "some error", snapshot.PersistError, "snapshot should not be affected by later mutation")
	})

	t.Run("concurrent read/write PersistError", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})

		done := make(chan struct{})
		go func() {
			defer close(done)
			for i := 0; i < 100; i++ {
				job.controller.SetPersistError(fmt.Sprintf("error %d", i))
			}
		}()

		for i := 0; i < 100; i++ {
			_ = job.GetPersistError()
		}

		<-done
	})
}

// TestJobStore_PersistToDatabase_SetsPersistError tests that persistToDatabase stores errors
func TestJobStore_PersistToDatabase_SetsPersistError(t *testing.T) {
	t.Run("upsert failure sets PersistError", func(t *testing.T) {
		mockRepo := mocks.NewMockJobRepositoryInterface(t)
		mockRepo.On("List", mock.Anything).Return([]models.Job{}, nil).Once()
		mockRepo.On("Upsert", mock.Anything, mock.AnythingOfType("*models.Job")).Return(fmt.Errorf("disk full")).Once()

		jq := NewJobStore(mockRepo, nil, nil, "", nil, nil)
		job := &BatchJob{
			ID: "test-job-1",
			lifecycle: &JobLifecycle{
				Status: models.JobStatusPending,
				done:   make(chan struct{}),
			},
			results: resultstore.NewFromSnapshot(1, []string{"file1.mp4"}, make(map[string]*resultstore.MovieResult), nil, make(map[string]models.FileMatchInfo), make(map[string]bool), 0, 0, 0),
		}
		job.controller = newJobController(job)
		jq.mu.Lock()
		jq.jobs["test-job-1"] = job
		jq.mu.Unlock()

		jq.persistence.PersistJob(job)
		assert.Contains(t, job.persistError, "upsert failed")

		mockRepo.AssertExpectations(t)
	})

	t.Run("upsert failure sets PersistError (connection refused)", func(t *testing.T) {
		mockRepo := mocks.NewMockJobRepositoryInterface(t)
		mockRepo.On("List", mock.Anything).Return([]models.Job{}, nil).Once()
		mockRepo.On("Upsert", mock.Anything, mock.AnythingOfType("*models.Job")).Return(fmt.Errorf("connection refused")).Once()

		jq := NewJobStore(mockRepo, nil, nil, "", nil, nil)
		job := &BatchJob{
			ID: "test-job-2",
			lifecycle: &JobLifecycle{
				Status: models.JobStatusRunning,
				done:   make(chan struct{}),
			},
			results: resultstore.NewFromSnapshot(1, []string{"file1.mp4"}, make(map[string]*resultstore.MovieResult), nil, make(map[string]models.FileMatchInfo), make(map[string]bool), 0, 0, 0),
		}
		job.controller = newJobController(job)
		jq.mu.Lock()
		jq.jobs["test-job-2"] = job
		jq.mu.Unlock()

		jq.persistence.PersistJob(job)
		assert.Contains(t, job.persistError, "upsert failed")

		mockRepo.AssertExpectations(t)
	})

	t.Run("success clears PersistError", func(t *testing.T) {
		mockRepo := mocks.NewMockJobRepositoryInterface(t)
		mockRepo.On("List", mock.Anything).Return([]models.Job{}, nil).Once()
		mockRepo.On("Upsert", mock.Anything, mock.AnythingOfType("*models.Job")).Return(nil).Once()

		jq := NewJobStore(mockRepo, nil, nil, "", nil, nil)
		job := &BatchJob{
			ID: "test-job-3",
			lifecycle: &JobLifecycle{
				Status: models.JobStatusRunning,
				done:   make(chan struct{}),
			},
			results: resultstore.NewFromSnapshot(1, []string{"file1.mp4"}, make(map[string]*resultstore.MovieResult), nil, make(map[string]models.FileMatchInfo), make(map[string]bool), 0, 0, 0),
		}
		job.controller = newJobController(job)
		jq.mu.Lock()
		jq.jobs["test-job-3"] = job
		jq.mu.Unlock()

		job.controller.SetPersistError("previous error")
		jq.persistence.PersistJob(job)
		assert.Empty(t, job.persistError)

		mockRepo.AssertExpectations(t)
	})
}

// TestJobStore_PersistToDatabase_AtomicSnapshot verifies that persistToDatabase
// produces consistent snapshots even when concurrent MarkCompleted calls
// transition the job state during persistence. Before the simultaneous 3-lock
// fix, a concurrent MarkCompleted could set lifecycle.Status="completed" while
// results still showed partial progress (Progress<100), producing an
// inconsistent DB row. The snapshot is not taken under simultaneous locks —
// Store.SnapshotForStatus() acquires its own read lock independently. The test
// verifies the weaker invariant that Status=completed implies Progress=100
// (enforced by MarkCompleted via ForceCompleteProgress), not true
// cross-manager atomicity.
func TestJobStore_PersistToDatabase_AtomicSnapshot(t *testing.T) {
	t.Run("no Status=completed with Progress<100 in persisted snapshots", func(t *testing.T) {
		// Create a job with 5 files, 3 completed, 2 pending.
		// Progress = 60%, lifecycle.Status = Running.
		job := &BatchJob{
			ID: "atomic-test-job",
			lifecycle: &JobLifecycle{
				Status: models.JobStatusRunning,
				done:   make(chan struct{}),
			},
			results: resultstore.NewFromSnapshot(5, []string{"f1.mp4", "f2.mp4", "f3.mp4", "f4.mp4", "f5.mp4"}, make(map[string]*resultstore.MovieResult), nil, make(map[string]models.FileMatchInfo), make(map[string]bool), 3, 0, 60.0),
		}
		job.controller = newJobController(job)
		job.attachLifecycleCallback()
		for i := 1; i <= 3; i++ {
			key := fmt.Sprintf("f%d.mp4", i)
			job.results.ReplaceResultRaw(key, &resultstore.MovieResult{
				FileMatchInfo: models.FileMatchInfo{Path: key, MovieID: fmt.Sprintf("ID-%d", i)},
				Status:        models.JobStatusCompleted,
				StartedAt:     time.Now(),
			})
		}
		for i := 4; i <= 5; i++ {
			key := fmt.Sprintf("f%d.mp4", i)
			job.results.ReplaceResultRaw(key, &resultstore.MovieResult{
				FileMatchInfo: models.FileMatchInfo{Path: key},
				Status:        models.JobStatusPending,
				StartedAt:     time.Now(),
			})
		}

		// Capture all persisted DB rows via mock Upsert.
		var capturedSnapshots []models.Job
		var snapshotsMu sync.Mutex

		mockRepo := mocks.NewMockJobRepositoryInterface(t)
		mockRepo.On("List", mock.Anything).Return([]models.Job{}, nil).Once()
		mockRepo.On("Upsert", mock.Anything, mock.AnythingOfType("*models.Job")).
			Run(func(args mock.Arguments) {
				dbJob := args[1].(*models.Job)
				snapshotsMu.Lock()
				// Deep copy to avoid later mutation
				snapshot := *dbJob
				capturedSnapshots = append(capturedSnapshots, snapshot)
				snapshotsMu.Unlock()
			}).
			Return(nil).
			Times(100)

		jq := NewJobStore(mockRepo, nil, nil, "", nil, nil)
		jq.mu.Lock()
		jq.jobs["atomic-test-job"] = job
		jq.mu.Unlock()

		var wg sync.WaitGroup
		wg.Add(2)

		// Goroutine 1: MarkCompleted after yielding to scheduler for better interleaving
		go func() {
			defer wg.Done()
			runtime.Gosched()
			job.lifecycle.MarkCompleted()
		}()

		// Goroutine 2: persistToDatabase 100 times, yielding each iteration
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				jq.persistence.PersistJob(job)
				runtime.Gosched()
			}
		}()

		wg.Wait()

		// Assert: every captured row with Status=completed must have Progress=100.
		// MarkCompleted forces Progress to 100 when setting Status=completed, so
		// a consistent snapshot must never show Status=completed with Progress<100.
		// MarkCompleted calls recalculateProgress() which updates Completed/Failed,
		// then forces Progress=100 if it was <100. We only assert Progress==100
		// because the forced-100 override may not match Completed/TotalFiles * 100
		// when some results are still Pending.
		snapshotsMu.Lock()
		defer snapshotsMu.Unlock()
		for i, snapshot := range capturedSnapshots {
			if snapshot.Status == models.JobStatusCompleted {
				assert.Equal(t, 100.0, snapshot.Progress,
					"captured snapshot %d: Status=completed but Progress=%.1f (should be 100)",
					i, snapshot.Progress)
			}

			// The specific bug this fix prevents: Status=completed AND Progress<100
			if snapshot.Status == models.JobStatusCompleted {
				assert.False(t, snapshot.Progress < 100.0,
					"captured snapshot %d: BUG — Status=completed with Progress=%.1f < 100 (inconsistent snapshot)",
					i, snapshot.Progress)
			}
		}

		mockRepo.AssertExpectations(t)
	})
}

func TestBatchJob_GettersSetters(t *testing.T) {
	t.Run("GetOperationModeOverride and SetOperationModeOverride", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})

		assert.Equal(t, operationmode.OperationMode(""), job.GetOperationModeOverride())

		job.controller.SetOperationModeOverride(operationmode.OperationModeOrganize)
		assert.Equal(t, operationmode.OperationModeOrganize, job.GetOperationModeOverride())

		job.controller.SetOperationModeOverride(operationmode.OperationMode(""))
		assert.Equal(t, operationmode.OperationModeOrganize, job.GetOperationModeOverride())
	})

	t.Run("GetDestination and SetDestination", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})

		assert.Empty(t, job.GetDestination())

		job.cfg.destination = "/output/dir"
		assert.Equal(t, "/output/dir", job.GetDestination())
	})

	t.Run("GetFiles returns a copy", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4", "file2.mkv"})

		files := job.results.GetFiles()
		assert.Equal(t, []string{"file1.mp4", "file2.mkv"}, files)

		files[0] = "modified"
		originalFiles := job.results.GetFiles()
		assert.Equal(t, "file1.mp4", originalFiles[0], "mutation of returned slice should not affect job")
	})

	t.Run("GetCompleted, GetFailed, GetTotalFiles", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4", "file2.mkv", "file3.avi"})

		assert.Equal(t, 0, job.prog().Completed)
		assert.Equal(t, 0, job.prog().Failed)
		assert.Equal(t, 3, job.prog().TotalFiles)

		now := time.Now()
		job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4"},
			Status:        models.JobStatusCompleted,
			StartedAt:     now,
		})
		job.results.UpdateFileResult("file2.mkv", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "file2.mkv"},
			Status:        models.JobStatusFailed,
			Error:         "test error",
			StartedAt:     now,
		})

		assert.Equal(t, 1, job.prog().Completed)
		assert.Equal(t, 1, job.prog().Failed)
		assert.Equal(t, 3, job.prog().TotalFiles)
	})

	t.Run("concurrent access without race", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4", "file2.mkv", "file3.avi"})

		done := make(chan struct{})

		go func() {
			defer close(done)
			for i := 0; i < 100; i++ {
				job.mu.Lock()
				job.cfg.operationMode = "organize"
				job.cfg.destination = "/test/dir"
				job.mu.Unlock()
				_ = job.GetOperationModeOverride()
				_ = job.GetDestination()
				_ = job.results.GetFiles()
				_ = job.prog().Completed
				_ = job.prog().Failed
				_ = job.prog().TotalFiles
			}
		}()

		for i := 0; i < 100; i++ {
			_ = job.GetOperationModeOverride()
			_ = job.GetDestination()
			_ = job.results.GetFiles()
			_ = job.prog().Completed
			_ = job.prog().Failed
			_ = job.prog().TotalFiles
		}

		<-done
	})

	t.Run("GetFileMatchInfo", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})

		info := models.FileMatchInfo{MovieID: "ABC-123", IsMultiPart: true, PartNumber: 1}
		job.results.SetFileMatchInfo("file1.mp4", info)

		retrieved, ok := job.results.GetFileMatchInfo("file1.mp4")
		assert.True(t, ok)
		assert.Equal(t, "ABC-123", retrieved.MovieID)
		assert.True(t, retrieved.IsMultiPart)

		_, ok = job.results.GetFileMatchInfo("nonexistent.mp4")
		assert.False(t, ok)
	})
}

func TestBatchJob_GetStatusSlim(t *testing.T) {
	t.Skip("GetStatusSlim removed")
	t.Run("slim snapshot has correct status fields", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4", "file2.mkv"})

		now := time.Now()
		job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "ABC-123"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "ABC-123", Title: "Test Movie"},
			StartedAt:     now,
		})

		slim := job.GetStatus()

		assert.Equal(t, job.ID, slim.ID)
		assert.Equal(t, models.JobStatusPending, slim.Status)
		assert.Equal(t, 2, slim.TotalFiles)
		assert.Equal(t, 1, slim.Completed)
		assert.Equal(t, 0, slim.Failed)
		assert.InDelta(t, 50.0, slim.Progress, 0.01)
	})

	t.Run("slim snapshot excludes Data", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})

		now := time.Now()
		job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "ABC-123"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "ABC-123", Title: "Test Movie"},
			StartedAt:     now,
		})

		slim := job.GetStatus()

		result, ok := slim.Results["file1.mp4"]
		require.True(t, ok)
		assert.Equal(t, "ABC-123", result.FileMatchInfo.MovieID)
		assert.Equal(t, models.JobStatusCompleted, result.Status)
	})

	t.Run("GetStatus still includes Data", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})

		now := time.Now()
		job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "ABC-123"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "ABC-123", Title: "Test Movie"},
			StartedAt:     now,
		})

		full := job.GetStatus()

		result, ok := full.Results["file1.mp4"]
		require.True(t, ok)
		assert.Equal(t, "ABC-123", result.FileMatchInfo.MovieID)
		assert.NotNil(t, result.Movie, "Full result should contain Movie")
		require.NotNil(t, result.Movie)
		assert.Equal(t, "ABC-123", result.Movie.ID)
		assert.Equal(t, "Test Movie", result.Movie.Title)
	})

	t.Run("TranslationWarning deep-copied in GetStatus", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})

		warning := "Translation failed: rate limited"
		job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4"},
			Status:        models.JobStatusCompleted,
			StartedAt:     time.Now(),
			OrchestrationState: models.OrchestrationState{
				TranslationWarning: &warning,
			},
		})

		status := job.GetStatus()
		result, ok := status.Results["file1.mp4"]
		require.True(t, ok)
		require.NotNil(t, result.TranslationWarning)
		assert.Equal(t, warning, *result.TranslationWarning)

		*result.TranslationWarning = "modified"
		status2 := job.GetStatus()
		result2, ok := status2.Results["file1.mp4"]
		require.True(t, ok)
		require.NotNil(t, result2.TranslationWarning)
		assert.Equal(t, warning, *result2.TranslationWarning, "mutation of snapshot should not affect source")
	})

	t.Run("TranslationWarning deep-copied in GetStatusSlim", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})

		warning := "Translation failed: empty result"
		job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4"},
			Status:        models.JobStatusCompleted,
			StartedAt:     time.Now(),
			OrchestrationState: models.OrchestrationState{
				TranslationWarning: &warning,
			},
		})

		slim := job.GetStatus()
		result, ok := slim.Results["file1.mp4"]
		require.True(t, ok)
		require.NotNil(t, result.TranslationWarning)
		assert.Equal(t, warning, *result.TranslationWarning)

		*result.TranslationWarning = "modified"
		slim2 := job.GetStatus()
		result2, ok := slim2.Results["file1.mp4"]
		require.True(t, ok)
		require.NotNil(t, result2.TranslationWarning)
		assert.Equal(t, warning, *result2.TranslationWarning, "mutation of slim snapshot should not affect source")
	})

	t.Run("GetID and GetJobStatus", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})

		assert.Equal(t, job.ID.String(), job.GetID())
		assert.Equal(t, models.JobStatusPending, job.lifecycle.GetJobStatus())

		job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
	})

}

func TestReconstructBatchJob_InvalidJobID(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	dbJob := &models.Job{
		ID:         "",
		Status:     models.JobStatusCompleted,
		TotalFiles: 1,
	}
	job := jq.reconstructBatchJob(dbJob)
	assert.NotNil(t, job)
}

func TestReconstructBatchJob_InvalidOperationMode(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	dbJob := &models.Job{
		ID:                    "ABC-001",
		Status:                models.JobStatusCompleted,
		TotalFiles:            1,
		OperationModeOverride: "invalid-mode",
	}
	job := jq.reconstructBatchJob(dbJob)
	assert.NotNil(t, job)
}

// freshStore returns an empty JobStore with no DB seams.
func freshStore(t *testing.T) *JobStore {
	t.Helper()
	return NewJobStore(nil, nil, nil, "", nil, nil)
}

func seedJobLifecycle(t *testing.T, s *JobStore, status models.JobStatus, phase string) *BatchJob {
	t.Helper()
	job := newBatchJob([]string{"/f/a.mp4"})
	job.lifecycle.Status = status
	job.lifecycle.SetCurrentPhase(phase)
	id := job.ID.String()
	s.mu.Lock()
	s.jobs[job.ID] = job
	s.mu.Unlock()
	_ = id
	return job
}

func TestAcquireEditAccessMatrix(t *testing.T) {
	s := freshStore(t)

	t.Run("unknown is not-found", func(t *testing.T) {
		_, _, err := s.AcquireEditAccess("nope")
		require.ErrorIs(t, err, ErrJobNotFound)
	})
	t.Run("tombstoned is gone", func(t *testing.T) {
		s2 := freshStore(t)
		s2.tombstones.Mark("gone-job")
		_, _, err := s2.AcquireEditAccess("gone-job")
		require.ErrorIs(t, err, ErrJobGone)
	})
	t.Run("running scrape phase is busy", func(t *testing.T) {
		s3 := freshStore(t)
		job := seedJobLifecycle(t, s3, models.JobStatusRunning, string(JobPhaseScrape))
		_, _, err := s3.AcquireEditAccess(job.ID.String())
		require.ErrorIs(t, err, ErrEditNotAdmitted)
	})
	t.Run("completed admits", func(t *testing.T) {
		s4 := freshStore(t)
		job := seedJobLifecycle(t, s4, models.JobStatusCompleted, "")
		gotJob, release, err := s4.AcquireEditAccess(job.ID.String())
		require.NoError(t, err)
		require.NotNil(t, gotJob)
		release()
	})
	t.Run("apply phase admits", func(t *testing.T) {
		s5 := freshStore(t)
		job := seedJobLifecycle(t, s5, models.JobStatusRunning, string(JobPhaseApply))
		_, release, err := s5.AcquireEditAccess(job.ID.String())
		require.NoError(t, err)
		release()
	})
	t.Run("deleted lifecycle is gone even without tombstone", func(t *testing.T) {
		s6 := freshStore(t)
		job := seedJobLifecycle(t, s6, models.JobStatusCompleted, "")
		job.lifecycle.SetDeleted(true)
		_, _, err := s6.AcquireEditAccess(job.ID.String())
		require.ErrorIs(t, err, ErrJobGone)
	})
}

func TestAcquireRescrapeAccessMatrix(t *testing.T) {
	t.Run("pending admits", func(t *testing.T) {
		s := freshStore(t)
		job := seedJobLifecycle(t, s, models.JobStatusPending, "")
		ctrl, release, err := s.AcquireRescrapeAccess(job.ID.String())
		require.NoError(t, err)
		require.NotNil(t, ctrl)
		release()
	})
	t.Run("running scrape rejected", func(t *testing.T) {
		s := freshStore(t)
		job := seedJobLifecycle(t, s, models.JobStatusRunning, string(JobPhaseScrape))
		_, _, err := s.AcquireRescrapeAccess(job.ID.String())
		var busy *EditPhaseBusyError
		require.ErrorAs(t, err, &busy)
	})
	// The acquired release is returned on the controlled seam type-assertion
	// failure path; *BatchJob from newBatchJob always satisfies ControlledJob.
	t.Run("unknown is not-found", func(t *testing.T) {
		s := freshStore(t)
		_, _, err := s.AcquireRescrapeAccess("nope")
		require.ErrorIs(t, err, ErrJobNotFound)
	})
}

func TestAcquireExclusionAccessMatrix(t *testing.T) {
	t.Run("running phase rejects exclusion", func(t *testing.T) {
		s := freshStore(t)
		job := seedJobLifecycle(t, s, models.JobStatusRunning, string(JobPhaseApply))
		_, _, err := s.AcquireExclusionAccess(job.ID.String())
		require.ErrorIs(t, err, ErrEditNotAdmitted)
	})
	t.Run("completed admits", func(t *testing.T) {
		s := freshStore(t)
		job := seedJobLifecycle(t, s, models.JobStatusCompleted, "")
		gotJob, release, err := s.AcquireExclusionAccess(job.ID.String())
		require.NoError(t, err)
		require.NotNil(t, gotJob)
		release()
	})
}

func TestAcquireSharedLeaseArms(t *testing.T) {
	s := freshStore(t)
	_, err := s.AcquireSharedLease("nope")
	require.ErrorIs(t, err, ErrJobNotFound)
	s.tombstones.Mark("gone")
	_, err = s.AcquireSharedLease("gone")
	require.ErrorIs(t, err, ErrJobGone)
}

func TestJobStoreGoneLookups(t *testing.T) {
	s := freshStore(t)
	_, ok := s.GetBatchJob("nope")
	assert.False(t, ok)
	s.tombstones.Mark("dead")
	_, ok = s.GetBatchJob("dead")
	assert.False(t, ok)
	assert.True(t, s.IsTombstoned("dead"))
	assert.True(t, s.JobGone("dead"))
	assert.False(t, s.JobGone("fresh"))
}

func TestPersistJobSkipsTombstonedAndDeleted(t *testing.T) {
	jobRepo := mocks.NewMockJobRepositoryInterface(t)
	jobRepo.EXPECT().List(mock.Anything).Return([]models.Job{}, nil).Maybe()
	s := NewJobStore(jobRepo, nil, nil, "", nil, nil)
	job := seedJobLifecycle(t, s, models.JobStatusCompleted, "")
	s.tombstones.Mark(job.ID.String())
	require.ErrorIs(t, s.PersistJob(job), ErrJobGone)
	s.tombstones.Unmark(job.ID.String())
	job.lifecycle.SetDeleted(true)
	require.ErrorIs(t, s.PersistJob(job), ErrJobGone)
}

func TestJobStore_WithEventEmitter_FeedsNewAndReconstructedJobs(t *testing.T) {
	storeEmitter := &recordingEmitter{}
	store := NewInMemoryJobStore(WithEventEmitter(storeEmitter))

	fresh := store.CreateJobBatch([]string{"/in/a.mp4"})
	assert.Same(t, storeEmitter, fresh.deps.Emitter, "a job built without its own emitter falls back to the store's")

	reconstructed := store.reconstructBatchJob(&models.Job{ID: "reconstructed", Status: models.JobStatusCompleted})
	require.NotNil(t, reconstructed)
	assert.Same(t, storeEmitter, reconstructed.deps.Emitter, "a job reloaded after a restart still audits")

	inputs := reconstructed.controller.buildApplyInputs(nil, BatchJobConfig{}, ApplyPhaseConfig{}, nil)
	assert.Same(t, storeEmitter, inputs.Emitter, "the apply phase receives the job's emitter")
}

func TestBatchJobFactory_EmitterReachesJobDeps(t *testing.T) {
	em := &recordingEmitter{}
	factory := NewBatchJobFactory(NewInMemoryJobStore(), nil, nil, nil, BatchJobConfig{}, em)

	job := factory.CreateJob([]string{"/in/a.mp4"}, BatchJobOptions{}).(*BatchJob)
	assert.Same(t, em, job.deps.Emitter)
}

func newHistoryTestDB(t *testing.T) *database.DB {
	t.Helper()
	cfg := &database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"}
	db, err := database.New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return db
}

func TestJobStore_HistoryRepo_RehydratedInSetReconstructionDeps(t *testing.T) {
	db := newHistoryTestDB(t)
	repos := db.Repositories()
	jq := NewJobStore(nil, nil, nil, "", nil, nil, WithHistoryRepo(repos.HistoryRepo))
	job := jq.CreateJobBatch([]string{"file1.mp4"})
	job.deps.HistoryRepo = nil
	jq.SetReconstructionDeps(nil, nil, BatchJobConfig{})
	assert.NotNil(t, job.deps.HistoryRepo)
	assert.Equal(t, repos.HistoryRepo, job.deps.HistoryRepo)
}

func TestTrackApplyResults_PanicOnlyNotDoubleWritten(t *testing.T) {
	repo := &countingHistoryRepo{}
	outcomes := []applyFileOutcome{
		{FilePath: "a.mp4", MovieID: "A-001", Failed: true, ErrorMsg: "apply error", Success: false},
		{FilePath: "b.mp4", MovieID: "B-001", Panic: true, Failed: true, PanicMsg: "boom"},
		{FilePath: "c.mp4", MovieID: "C-001", Success: true},
	}
	var org, fail int64
	trackApplyResults(applyPhaseInputs{HistoryRepo: repo}, outcomes, &org, &fail)
	assert.Equal(t, int64(1), org)
	assert.Equal(t, int64(2), fail)
	assert.Equal(t, 1, repo.createCount(), "only panic outcome should be written from trackApplyResults")
}

type failingHistoryRepo struct {
	database.HistoryRepositoryInterface
	err       error
	callCount int
}

func (r *failingHistoryRepo) Create(_ context.Context, _ *models.History) error {
	r.callCount++
	return r.err
}

type countingHistoryRepo struct {
	database.HistoryRepositoryInterface
	mu    sync.Mutex
	count int
}

func (r *countingHistoryRepo) createCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.count
}

func (r *countingHistoryRepo) Create(_ context.Context, _ *models.History) error {
	r.mu.Lock()
	r.count++
	r.mu.Unlock()
	return nil
}

// --- StartStaleTempCleanup (lines 460-485) ---

func TestJobStore_StartStaleTempCleanup_RunsOnStartup(t *testing.T) {
	memFS := afero.NewMemMapFs()
	tmpDir := t.TempDir()
	postersDir := filepath.Join(tmpDir, "posters")

	// Create an orphaned directory (job doesn't exist in DB)
	orphanDir := filepath.Join(postersDir, "orphan-job-id")
	require.NoError(t, memFS.MkdirAll(orphanDir, 0755))

	mockRepo := mocks.NewMockJobRepositoryInterface(t)
	mockRepo.On("List", mock.Anything).Return([]models.Job{}, nil).Once()
	// The startup cleanup will call FindByID for "orphan-job-id"
	mockRepo.On("FindByID", mock.Anything, "orphan-job-id").Return(nil, nil).Once()

	jq := NewJobStore(mockRepo, nil, nil, tmpDir, nil, memFS)
	stop := jq.StartStaleTempCleanup()

	// Give the startup cleanup a moment to run
	time.Sleep(200 * time.Millisecond)

	// Close stop
	close(stop)
	time.Sleep(100 * time.Millisecond)

	// The orphaned directory should be removed
	exists, _ := afero.Exists(memFS, orphanDir)
	assert.False(t, exists, "orphaned temp directory should be cleaned up on startup")

	mockRepo.AssertExpectations(t)
}

// --- CleanupStaleTempDirs (lines 400-458) ---

func TestLatestTerminalTime_OnlyRevertedAt(t *testing.T) {
	ts := time.Now().UTC()
	job := &models.Job{RevertedAt: &ts}
	result := latestInactiveTime(job)
	require.NotNil(t, result)
	assert.Equal(t, ts, *result)
}

// Suppress os import
var _ = os.ReadFile

// TestJobStore_CleanupStaleTempDirs_TransientDBErrorDoesNotDelete verifies that
// a transient DB error (not ErrNotFound) from FindByID does NOT cause the temp
// dir to be deleted — the cleaner should skip and retry on the next cycle.
func TestJobStore_CleanupStaleTempDirs_TransientDBErrorDoesNotDelete(t *testing.T) {
	memFS := afero.NewMemMapFs()
	tmpDir := t.TempDir()
	postersDir := filepath.Join(tmpDir, "posters")
	jobDir := filepath.Join(postersDir, "active-job")
	require.NoError(t, memFS.MkdirAll(jobDir, 0755))

	mockRepo := mocks.NewMockJobRepositoryInterface(t)
	mockRepo.On("List", mock.Anything).Return([]models.Job{}, nil).Once()
	// Return a generic DB error (NOT ErrNotFound) — transient failure.
	mockRepo.On("FindByID", mock.Anything, "active-job").Return(nil, fmt.Errorf("connection refused")).Once()

	jq := NewJobStore(mockRepo, nil, nil, tmpDir, nil, memFS)

	removed, err := jq.CleanupStaleTempDirs(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, removed, "transient DB error must not cause deletion")

	// Directory must still exist.
	exists, _ := afero.Exists(memFS, jobDir)
	assert.True(t, exists, "temp dir must survive a transient DB error")
}

func TestJobStore_ReconstructBatchJob(t *testing.T) {
	t.Parallel()

	t.Run("basic_reconstruction", func(t *testing.T) {
		jq := &JobStore{
			jobs: make(map[models.JobID]*BatchJob),
		}

		now := time.Now()
		dbJob := &models.Job{
			ID:          "test-job-123",
			Status:      models.JobStatusCompleted,
			TotalFiles:  10,
			Completed:   8,
			Failed:      2,
			Progress:    80,
			Destination: "/dest/path",
			TempDir:     "/tmp/test",
			StartedAt:   now,
		}

		result := jq.reconstructBatchJob(dbJob)
		assert.NotNil(t, result)
		assert.Equal(t, models.JobID("test-job-123"), result.ID)
		assert.Equal(t, models.JobStatusCompleted, result.lifecycle.Status)
		assert.Equal(t, 10, result.prog().TotalFiles)
		assert.Equal(t, 8, result.prog().Completed)
		assert.Equal(t, 2, result.prog().Failed)
		assert.Equal(t, float64(80), result.prog().Progress)
		assert.Equal(t, "/dest/path", result.cfg.destination)
		assert.Equal(t, "/tmp/test", result.cfg.tempDir)
		assert.NotNil(t, result.snap().Results)
		assert.NotNil(t, result.snap().Excluded)
		assert.NotNil(t, result.snap().FileMatchInfo)
		assert.NotNil(t, result.lifecycle.done)
	})

	t.Run("parse_files_json", func(t *testing.T) {
		jq := &JobStore{jobs: make(map[models.JobID]*BatchJob)}

		files := []string{"/path/file1.mp4", "/path/file2.mp4"}
		filesJSON, err := json.Marshal(files)
		require.NoError(t, err)

		dbJob := &models.Job{
			ID:     "test-job",
			Status: models.JobStatusPending,
			Files:  string(filesJSON),
		}

		result := jq.reconstructBatchJob(dbJob)
		assert.NotNil(t, result)
		assert.Equal(t, 2, len(result.snap().Files))
		assert.Equal(t, "/path/file1.mp4", result.snap().Files[0])
	})

	t.Run("parse_results_json", func(t *testing.T) {
		jq := &JobStore{jobs: make(map[models.JobID]*BatchJob)}

		results := map[string]*resultstore.MovieResult{
			"/path/file1.mp4": {
				Status:        models.JobStatusCompleted,
				FileMatchInfo: models.FileMatchInfo{MovieID: "ABC-123"},
				Movie:         &models.Movie{ID: "ABC-123"},
			},
		}
		resultsJSON, err := json.Marshal(results)
		require.NoError(t, err)

		dbJob := &models.Job{
			ID:      "test-job",
			Status:  models.JobStatusPending,
			Results: string(resultsJSON),
		}

		result := jq.reconstructBatchJob(dbJob)
		assert.NotNil(t, result)
		assert.Equal(t, 1, len(result.snap().Results))
		assert.Equal(t, models.JobStatusCompleted, result.snap().Results["/path/file1.mp4"].Status)
	})

	t.Run("parse_excluded_json", func(t *testing.T) {
		jq := &JobStore{jobs: make(map[models.JobID]*BatchJob)}

		excluded := map[string]bool{
			"/path/file1.mp4": true,
		}
		excludedJSON, err := json.Marshal(excluded)
		require.NoError(t, err)

		dbJob := &models.Job{
			ID:       "test-job",
			Status:   models.JobStatusPending,
			Excluded: string(excludedJSON),
		}

		result := jq.reconstructBatchJob(dbJob)
		assert.NotNil(t, result)
		assert.True(t, result.snap().Excluded["/path/file1.mp4"])
	})

	t.Run("parse_file_match_info_json", func(t *testing.T) {
		jq := &JobStore{jobs: make(map[models.JobID]*BatchJob)}

		matchInfo := map[string]models.FileMatchInfo{
			"/path/file1.mp4": {
				MovieID:     "ABC-123",
				IsMultiPart: true,
				PartNumber:  1,
			},
		}
		matchInfoJSON, err := json.Marshal(matchInfo)
		require.NoError(t, err)

		dbJob := &models.Job{
			ID:            "test-job",
			Status:        models.JobStatusPending,
			FileMatchInfo: string(matchInfoJSON),
		}

		result := jq.reconstructBatchJob(dbJob)
		assert.NotNil(t, result)
		assert.Equal(t, "ABC-123", result.snap().FileMatchInfo["/path/file1.mp4"].MovieID)
	})

	t.Run("close_done_channel_for_terminal_states", func(t *testing.T) {
		jq := &JobStore{jobs: make(map[models.JobID]*BatchJob)}

		statuses := []models.JobStatus{models.JobStatusCompleted, models.JobStatusFailed, models.JobStatusCancelled, models.JobStatusOrganized, models.JobStatusReverted}
		for _, status := range statuses {
			dbJob := &models.Job{
				ID:     "test-job",
				Status: status,
			}

			result := jq.reconstructBatchJob(dbJob)
			assert.NotNil(t, result)

			select {
			case <-result.lifecycle.done:
				// Channel is closed, as expected
			default:
				t.Errorf("Done channel should be closed for status %s", status)
			}
		}
	})

	t.Run("done_channel_closed_for_all_reconstructed_states", func(t *testing.T) {
		jq := &JobStore{jobs: make(map[models.JobID]*BatchJob)}

		statuses := []models.JobStatus{models.JobStatusPending, models.JobStatusRunning, models.JobStatusCompleted, models.JobStatusFailed, models.JobStatusCancelled, models.JobStatusOrganized, models.JobStatusReverted}
		for _, status := range statuses {
			dbJob := &models.Job{
				ID:     "test-job",
				Status: status,
			}

			result := jq.reconstructBatchJob(dbJob)
			assert.NotNil(t, result)

			select {
			case <-result.lifecycle.done:
				// Channel is closed, as expected for all reconstructed jobs
			default:
				t.Errorf("Done channel should be closed for reconstructed status %s", status)
			}
		}
	})

	t.Run("temp_poster_exists", func(t *testing.T) {
		jq := &JobStore{jobs: make(map[models.JobID]*BatchJob)}

		tempDir := t.TempDir()
		posterDir := filepath.Join(tempDir, "posters", "test-job")
		require.NoError(t, os.MkdirAll(posterDir, 0755))

		posterPath := filepath.Join(posterDir, "ABC-123.jpg")
		require.NoError(t, os.WriteFile(posterPath, []byte("fake poster"), 0644))

		results := map[string]*resultstore.MovieResult{
			"/path/file1.mp4": {
				Status:        "completed",
				FileMatchInfo: models.FileMatchInfo{MovieID: "ABC-123"},
				Movie:         &models.Movie{ID: "ABC-123", Poster: models.PosterState{CroppedPosterURL: "temp://ABC-123"}},
			},
		}
		resultsJSON, _ := json.Marshal(results)

		dbJob := &models.Job{
			ID:      "test-job",
			Status:  models.JobStatusCompleted,
			TempDir: tempDir,
			Results: string(resultsJSON),
		}

		result := jq.reconstructBatchJob(dbJob)
		assert.NotNil(t, result)
		movie := result.snap().Results["/path/file1.mp4"].Movie
		assert.Equal(t, "temp://ABC-123", movie.Poster.CroppedPosterURL, "Poster URL should not be cleared when file exists")
	})

	t.Run("temp_poster_missing", func(t *testing.T) {
		jq := &JobStore{jobs: make(map[models.JobID]*BatchJob)}

		tempDir := t.TempDir()

		results := map[string]*resultstore.MovieResult{
			"/path/file1.mp4": {
				Status:        "completed",
				FileMatchInfo: models.FileMatchInfo{MovieID: "ABC-123"},
				Movie:         &models.Movie{ID: "ABC-123", Poster: models.PosterState{CroppedPosterURL: "temp://ABC-123"}},
			},
		}
		resultsJSON, _ := json.Marshal(results)

		dbJob := &models.Job{
			ID:      "test-job",
			Status:  models.JobStatusCompleted,
			TempDir: tempDir,
			Results: string(resultsJSON),
		}

		result := jq.reconstructBatchJob(dbJob)
		assert.NotNil(t, result)
		movie := result.snap().Results["/path/file1.mp4"].Movie
		assert.Equal(t, "", movie.Poster.CroppedPosterURL, "Poster URL should be cleared when file is missing")
	})

	t.Run("invalid_files_json", func(t *testing.T) {
		jq := &JobStore{jobs: make(map[models.JobID]*BatchJob)}

		dbJob := &models.Job{
			ID:     "test-job",
			Status: models.JobStatusPending,
			Files:  "invalid json",
		}

		result := jq.reconstructBatchJob(dbJob)
		assert.NotNil(t, result)
		assert.Equal(t, 0, len(result.snap().Files), "Files should be empty on parse error")
	})

	t.Run("invalid_results_json", func(t *testing.T) {
		jq := &JobStore{jobs: make(map[models.JobID]*BatchJob)}

		dbJob := &models.Job{
			ID:      "test-job",
			Status:  models.JobStatusPending,
			Results: "invalid json",
		}

		result := jq.reconstructBatchJob(dbJob)
		assert.NotNil(t, result)
		assert.Equal(t, 0, len(result.snap().Results), "Results should be empty on parse error")
	})

	t.Run("nil_result_data", func(t *testing.T) {
		jq := &JobStore{jobs: make(map[models.JobID]*BatchJob)}

		tempDir := t.TempDir()

		results := map[string]*resultstore.MovieResult{
			"/path/file1.mp4": {
				Status:        "completed",
				FileMatchInfo: models.FileMatchInfo{MovieID: "ABC-123"},
				Movie:         &models.Movie{ID: "ABC-123", Poster: models.PosterState{CroppedPosterURL: "temp://ABC-123"}},
			},
		}
		resultsJSON, _ := json.Marshal(results)

		dbJob := &models.Job{
			ID:      "test-job",
			Status:  models.JobStatusCompleted,
			TempDir: tempDir,
			Results: string(resultsJSON),
		}

		result := jq.reconstructBatchJob(dbJob)
		assert.NotNil(t, result)
		// Should not panic or error
	})

	t.Run("result_data_not_movie", func(t *testing.T) {
		// Simulate a legacy DB record with a non-movie Data field (string instead of Movie).
		// ParseResultsJSON should handle this gracefully — the non-movie Data is ignored.
		legacyResults := map[string]any{
			"/path/file1.mp4": map[string]any{
				"status":    "completed",
				"movie_id":  "ABC-123",
				"data_type": "movie",
				"data":      "not a movie",
			},
		}
		resultsJSON, _ := json.Marshal(legacyResults)

		parsed, err := jobpersist.ParseResultsJSON(resultsJSON)
		require.NoError(t, err)
		require.Contains(t, parsed.Results, "/path/file1.mp4")
		// Should not panic — the non-movie Data is simply ignored
		assert.Nil(t, parsed.Results["/path/file1.mp4"].Movie)
	})

	t.Run("ParseJobResultsJSON_legacy_format_with_movie_data", func(t *testing.T) {
		legacyResults := map[string]any{
			"/path/file1.mp4": map[string]any{
				"file_path": "/path/file1.mp4",
				"movie_id":  "ABC-123",
				"status":    "completed",
				"data_type": "movie",
				"data": map[string]any{
					"id":    "ABC-123",
					"title": "Test Movie",
				},
				"started_at": "2026-01-01T00:00:00Z",
			},
		}
		resultsJSON, _ := json.Marshal(legacyResults)

		parsed, err := jobpersist.ParseResultsJSON(resultsJSON)
		require.NoError(t, err)
		require.Contains(t, parsed.Results, "/path/file1.mp4")

		mr := parsed.Results["/path/file1.mp4"]
		assert.Equal(t, "ABC-123", mr.FileMatchInfo.MovieID)
		assert.Equal(t, models.JobStatusCompleted, mr.Status)
		require.NotNil(t, mr.Movie, "legacy-format JSON with data_type should produce non-nil Movie")
		assert.Equal(t, "ABC-123", mr.Movie.ID)
		assert.Equal(t, "Test Movie", mr.Movie.Title)
	})

	t.Run("ParseJobResultsJSON_legacy_format_with_provenance", func(t *testing.T) {
		legacyResults := map[string]any{
			"/path/file1.mp4": map[string]any{
				"file_path": "/path/file1.mp4",
				"movie_id":  "ABC-123",
				"status":    "completed",
				"data_type": "movie",
				"data": map[string]any{
					"id":    "ABC-123",
					"title": "Test Movie",
				},
				"field_sources":   map[string]string{"title": "r18dev"},
				"actress_sources": map[string]string{"actress_0": "dmm"},
				"started_at":      "2026-01-01T00:00:00Z",
			},
		}
		resultsJSON, _ := json.Marshal(legacyResults)

		parsed, err := jobpersist.ParseResultsJSON(resultsJSON)
		require.NoError(t, err)
		require.NotNil(t, parsed.Provenance["/path/file1.mp4"])
		assert.Equal(t, "r18dev", parsed.Provenance["/path/file1.mp4"].FieldSources["title"])
		assert.Equal(t, "dmm", parsed.Provenance["/path/file1.mp4"].ActressSources["actress_0"])
	})

	t.Run("new_format_preferred_over_legacy", func(t *testing.T) {
		jq := &JobStore{jobs: make(map[models.JobID]*BatchJob)}

		newResults := map[string]*resultstore.MovieResult{
			"/path/file1.mp4": {
				FileMatchInfo: models.FileMatchInfo{Path: "/path/file1.mp4", MovieID: "ABC-123"},
				Status:        models.JobStatusCompleted,
				Movie: &models.Movie{
					ID:    "ABC-123",
					Title: "New Format Movie",
				},
				StartedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
			},
		}
		resultsJSON, _ := json.Marshal(newResults)

		dbJob := &models.Job{
			ID:      "test-job",
			Status:  models.JobStatusCompleted,
			Results: string(resultsJSON),
		}

		result := jq.reconstructBatchJob(dbJob)
		require.NotNil(t, result)
		require.Contains(t, result.snap().Results, "/path/file1.mp4")

		mr := result.snap().Results["/path/file1.mp4"]
		require.NotNil(t, mr.Movie)
		assert.Equal(t, "New Format Movie", mr.Movie.Title)
	})

	t.Run("reverted_status_copies_reverted_at", func(t *testing.T) {
		jq := &JobStore{jobs: make(map[models.JobID]*BatchJob)}

		revertedAt := time.Date(2026, 4, 12, 10, 30, 0, 0, time.UTC)
		organizedAt := time.Date(2026, 4, 12, 9, 0, 0, 0, time.UTC)

		dbJob := &models.Job{
			ID:          "test-job-reverted",
			Status:      models.JobStatusReverted,
			OrganizedAt: &organizedAt,
			RevertedAt:  &revertedAt,
		}

		result := jq.reconstructBatchJob(dbJob)
		require.NotNil(t, result)
		assert.Equal(t, models.JobStatusReverted, result.lifecycle.Status)
		require.NotNil(t, result.lifecycle.RevertedAt)
		assert.Equal(t, revertedAt, *result.lifecycle.RevertedAt)
		require.NotNil(t, result.lifecycle.OrganizedAt)
		assert.Equal(t, organizedAt, *result.lifecycle.OrganizedAt)

		// Verify Done channel is closed for reverted status
		select {
		case <-result.lifecycle.done:
			// Channel is closed, as expected
		default:
			t.Error("Done channel should be closed for reverted status")
		}
	})
}

// stubReconMatcher is a minimal MatcherInterface for reconstruction tests.
type stubReconMatcher struct{}

func (s *stubReconMatcher) Match(_ []models.FileMatchInfo) []matcher.MatchResult  { return nil }
func (s *stubReconMatcher) MatchFile(_ models.FileMatchInfo) *matcher.MatchResult { return nil }
func (s *stubReconMatcher) MatchString(_ string) string                           { return "TEST-001" }

// mockMovieRepoForReconstruct is a minimal MovieRepositoryInterface for reconstruction tests.
// Uses the generated mock so the interface stays in sync automatically.
func newMockMovieRepoForReconstruct(t *testing.T) *mocks.MockMovieRepositoryInterface {
	return mocks.NewMockMovieRepositoryInterface(t)
}

// TestReconstructBatchJob_RestoresMovieRepo verifies that wireJobDeps sets
// job.deps.MovieRepo on reconstructed jobs so that jobEditorImpl.UpdateMovie()
// persists edits to the database instead of silently skipping DB persistence.
func TestReconstructBatchJob_RestoresMovieRepo(t *testing.T) {
	t.Parallel()

	mockRepo := &mockJobRepoForPersist{}
	mockMovieRepo := newMockMovieRepoForReconstruct(t)
	jq := NewJobStore(mockRepo, nil, mockMovieRepo, t.TempDir(), nil, nil)

	dbJob := &models.Job{
		ID:         "test-recon-movie-repo",
		Status:     models.JobStatusCompleted,
		TotalFiles: 1,
		Completed:  1,
	}

	reconstructed := jq.reconstructBatchJob(dbJob)
	require.NotNil(t, reconstructed)

	// The critical assertion: MovieRepo must be set on the reconstructed job
	// so that jobEditorImpl (created via getAdapters) can persist movie edits.
	reconstructed.mu.RLock()
	movieRepo := reconstructed.deps.MovieRepo
	reconstructed.mu.RUnlock()
	assert.NotNil(t, movieRepo, "reconstructed job should have MovieRepo set for DB persistence")
}

// TestReconstructBatchJob_RestoresBatchCfgAndPosterGen verifies that
// reconstructBatchJob restores BatchCfg, PosterGen, and Matcher from the
// JobStore's reconstruction deps, so post-restart apply/rescrape uses the
// correct configuration (e.g. NFOEnabled) and can generate posters.
func TestReconstructBatchJob_RestoresBatchCfgAndPosterGen(t *testing.T) {
	t.Parallel()

	m := &stubReconMatcher{}
	pg := funcPosterGen{}
	batchCfg := BatchJobConfig{
		MaxWorkers:    4,
		WorkerTimeout: 45 * time.Second,
		NFOEnabled:    true,
	}

	mockRepo := &mockJobRepoForPersist{}
	jq := NewJobStore(mockRepo, nil, nil, t.TempDir(), nil, nil)
	jq.SetReconstructionDeps(m, pg, batchCfg)

	dbJob := &models.Job{
		ID:         "test-recon-infra-deps",
		Status:     models.JobStatusCompleted,
		TotalFiles: 1,
		Completed:  1,
	}

	reconstructed := jq.reconstructBatchJob(dbJob)
	require.NotNil(t, reconstructed)

	reconstructed.mu.RLock()
	defer reconstructed.mu.RUnlock()

	assert.Equal(t, m, reconstructed.deps.Matcher, "reconstructed job should have Matcher restored")
	assert.Equal(t, pg, reconstructed.deps.PosterGen, "reconstructed job should have PosterGen restored")
	assert.Equal(t, 4, reconstructed.deps.BatchCfg.MaxWorkers, "reconstructed job should have BatchCfg.MaxWorkers restored")
	assert.True(t, reconstructed.deps.BatchCfg.NFOEnabled, "reconstructed job should have BatchCfg.NFOEnabled restored")
}

func TestSetReconstructionDeps_RehydratesExistingJobs(t *testing.T) {
	t.Parallel()

	mockRepo := &mockJobRepoForPersist{}
	jq := NewJobStore(mockRepo, nil, nil, t.TempDir(), nil, nil)

	// Simulate a job loaded from DB at startup (before SetReconstructionDeps)
	dbJob := &models.Job{
		ID:         "test-rehydrate",
		Status:     models.JobStatusCompleted,
		TotalFiles: 1,
		Completed:  1,
	}
	reconstructed := jq.reconstructBatchJob(dbJob)
	require.NotNil(t, reconstructed)

	// Add to store's map (simulates loadFromDatabase adding reconstructed jobs)
	jq.mu.Lock()
	jq.jobs[reconstructed.ID] = reconstructed
	jq.mu.Unlock()

	// Before SetReconstructionDeps: infra deps are nil/zero
	reconstructed.mu.RLock()
	assert.Nil(t, reconstructed.deps.Matcher)
	assert.Nil(t, reconstructed.deps.PosterGen)
	assert.False(t, reconstructed.deps.BatchCfg.NFOEnabled)
	reconstructed.mu.RUnlock()

	// Now set reconstruction deps — simulates factory being built after startup
	m := &stubReconMatcher{}
	pg := funcPosterGen{}
	batchCfg := BatchJobConfig{NFOEnabled: true, MaxWorkers: 2}
	jq.SetReconstructionDeps(m, pg, batchCfg)

	// The existing job should now have the deps set
	reconstructed.mu.RLock()
	defer reconstructed.mu.RUnlock()
	assert.Equal(t, m, reconstructed.deps.Matcher, "existing job should have Matcher re-hydrated")
	assert.Equal(t, pg, reconstructed.deps.PosterGen, "existing job should have PosterGen re-hydrated")
	assert.True(t, reconstructed.deps.BatchCfg.NFOEnabled, "existing job should have BatchCfg re-hydrated")
}

type deleteDrainPersistence struct {
	noopJobPersistence
	resume   <-chan struct{}
	persists int
	deletes  int
}

func (p *deleteDrainPersistence) PersistJob(*BatchJob) error {
	p.persists++
	<-p.resume
	return nil
}

func (p *deleteDrainPersistence) DeleteJobFromDB(string) error {
	p.deletes++
	return nil
}

func TestDeleteJobRechecksDeletedLifecycleAfterPersistenceDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		resume := make(chan struct{})
		persistence := &deleteDrainPersistence{resume: resume}
		store := NewInMemoryJobStore(WithPersistence(persistence))
		job := seedJobLifecycle(t, store, models.JobStatusCompleted, "")
		flight := store.persistFlightForJob(job)
		defer func() {
			if resume != nil {
				close(resume)
			}
		}()
		persisted := make(chan error, 1)
		go func() { persisted <- store.PersistJob(job) }()
		synctest.Wait()
		require.Equal(t, 1, persistence.persists, "the real store persistence path must reach its backend before deletion")

		deleted := make(chan error, 1)
		go func() { deleted <- store.DeleteJob(job.ID.String()) }()
		synctest.Wait()
		flight.mu.Lock()
		fenced := flight.exclusive
		flight.mu.Unlock()
		require.True(t, fenced, "deletion must be waiting after admission, while persistence drains")
		select {
		case err := <-deleted:
			t.Fatalf("deletion crossed an active persistence flight: %v", err)
		default:
		}

		job.lifecycle.SetDeleted(true)
		close(resume)
		resume = nil
		require.NoError(t, <-persisted)
		require.ErrorIs(t, <-deleted, ErrJobGone)
		require.Zero(t, persistence.deletes, "the late lifecycle change must prevent a second durable deletion")
		require.False(t, store.IsTombstoned(job.ID.String()), "a refused deletion must not publish a tombstone")
		require.Same(t, job, store.jobs[job.ID], "the refusal must leave the registered job untouched")
		require.ErrorIs(t, store.PersistJob(job), ErrJobGone, "subsequent persistence must observe the deleted lifecycle")
		require.Equal(t, 1, persistence.persists, "the stale job must never reach the persistence backend again")
		unfence, err := flight.acquireExclusive(t.Context())
		require.NoError(t, err, "refusal must release the persistence fence")
		unfence()
		release, ok := job.admission.TryAdmitExclusive()
		require.True(t, ok, "refusal must release the admission lease")
		release()
	})
}
