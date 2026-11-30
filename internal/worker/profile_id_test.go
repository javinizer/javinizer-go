package worker

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
)

func setupWorkerProfileTestDB(t *testing.T) (*database.DB, database.JobRepositoryInterface) {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return db, database.NewJobRepository(db)
}

func TestBatchJob_ProfileIDLifecycleAndPersistence(t *testing.T) {
	_, jobRepo := setupWorkerProfileTestDB(t)
	store := NewJobStore(jobRepo, nil, nil, "", nil, nil)
	factory := NewBatchJobFactory(store, nil, nil, nil, BatchJobConfig{}, nil)

	job := factory.CreateJob([]string{"/video/IPX-001.mp4"}, BatchJobOptions{
		ID:        "job-prof-1",
		ProfileID: "prof-a",
	})
	assert.Equal(t, "prof-a", job.GetProfileID())
	assert.Equal(t, "prof-a", job.GetStatus().ProfileID)

	editable, ok := store.GetJobForEdit("job-prof-1")
	require.True(t, ok)
	assert.Equal(t, "prof-a", editable.GetProfileID())

	ctrl, ok := store.GetJobForControl("job-prof-1")
	require.True(t, ok)
	assert.Equal(t, "prof-a", ctrl.GetProfileID())

	require.NoError(t, job.SetProfileID("prof-b"))
	assert.Equal(t, "prof-b", job.GetProfileID())
	assert.Equal(t, "prof-b", job.GetStatus().ProfileID)
	assert.Equal(t, "prof-b", editable.GetProfileID())

	row, err := jobRepo.FindByID(context.Background(), "job-prof-1")
	require.NoError(t, err)
	assert.Equal(t, "prof-b", row.ProfileID)

	reconstructedStore := NewJobStore(jobRepo, nil, nil, "", nil, nil)
	reloaded, ok := reconstructedStore.GetBatchJob("job-prof-1")
	require.True(t, ok)
	assert.Equal(t, "prof-b", reloaded.GetProfileID())
	assert.Equal(t, "prof-b", reloaded.GetStatus().ProfileID)

	reloaded.SetJobStatus(models.JobStatusCompleted)
	require.NoError(t, reloaded.SetProfileID("prof-c"))
	assert.Equal(t, "prof-c", reloaded.GetProfileID())

	rowAfterSwap, err := jobRepo.FindByID(context.Background(), "job-prof-1")
	require.NoError(t, err)
	assert.Equal(t, "prof-c", rowAfterSwap.ProfileID)
}

func TestBatchJob_SetProfileIDGuardsAndErrors(t *testing.T) {
	store := NewInMemoryJobStore()
	job := store.CreateJob([]string{"/video/IPX-002.mp4"}, &JobConfig{
		ID:        "job-prof-guard",
		ProfileID: "prof-initial",
	})

	job.SetJobStatus(models.JobStatusRunning)
	err := job.SetProfileID("prof-new")
	require.Error(t, err)
	assert.Equal(t, "prof-initial", job.GetProfileID())

	job.SetJobStatus(models.JobStatusCompleted)
	require.NoError(t, job.SetProfileID("prof-updated"))
	assert.Equal(t, "prof-updated", job.GetProfileID())

	rawJob := store.CreateJobBatch([]string{"/video/IPX-003.mp4"}, &JobConfig{
		ID:        "job-prof-persist-err",
		ProfileID: "prof-keep",
	})
	rawJob.mu.Lock()
	rawJob.deps.PersistFn = func() error {
		return errors.New("disk full")
	}
	rawJob.mu.Unlock()

	err = rawJob.controller.SetProfileID("prof-fail")
	require.Error(t, err)
	assert.Equal(t, "prof-keep", rawJob.GetProfileID())

	rawJob.lifecycle.markDeleted()
	err = rawJob.controller.SetProfileID("prof-deleted")
	require.ErrorIs(t, err, ErrJobGone)
	assert.Equal(t, "prof-keep", rawJob.GetProfileID())
}

func TestBatchJob_StandaloneAndCandidateEnvelopeProfileID(t *testing.T) {
	_, jobRepo := setupWorkerProfileTestDB(t)
	store := NewJobStore(jobRepo, nil, nil, "", nil, nil, WithSkipStartupRecovery())
	factory := NewBatchJobFactory(store, nil, nil, nil, BatchJobConfig{}, nil)

	standalone := factory.CreateStandaloneJob([]string{"/video/A.mp4"}, BatchJobOptions{ProfileID: "prof-standalone"})
	assert.Equal(t, "prof-standalone", standalone.GetProfileID())
	require.NoError(t, standalone.SetProfileID("prof-standalone-2"))
	assert.Equal(t, "prof-standalone-2", standalone.GetProfileID())

	persistentStandalone := factory.CreatePersistentStandaloneJob([]string{"/video/B.mp4"}, BatchJobOptions{
		ID:        "job-persistent-standalone",
		ProfileID: "prof-ps",
	})
	assert.Equal(t, "prof-ps", persistentStandalone.GetProfileID())
	row, err := jobRepo.FindByID(context.Background(), "job-persistent-standalone")
	require.NoError(t, err)
	assert.Equal(t, "prof-ps", row.ProfileID)

	rawJob := store.CreateJobBatch([]string{"/video/C.mp4"}, &JobConfig{
		ID:        "job-envelope-prof",
		ProfileID: "prof-env",
	})
	env, err := store.candidateEnvelope(rawJob, nil, nil, nil)
	require.NoError(t, err)
	require.NotNil(t, env)
	assert.Equal(t, "prof-env", env.ProfileID)
}

func TestBatchJob_ProfileIDConcurrentAccess(t *testing.T) {
	store := NewInMemoryJobStore()
	job := store.CreateJob([]string{"/video/R.mp4"}, &JobConfig{
		ID:        "job-race-prof",
		ProfileID: "prof-0",
	})

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			if n%2 == 0 {
				_ = job.SetProfileID("prof-even")
			} else {
				_ = job.SetProfileID("prof-odd")
			}
			_ = job.GetProfileID()
			_ = job.GetStatus().ProfileID
		}(i)
	}
	wg.Wait()
}
