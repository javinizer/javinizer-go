package worker

import (
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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

func TestJobStore_JobConfigEmitterWinsOverStoreFallback(t *testing.T) {
	store := NewInMemoryJobStore(WithEventEmitter(&recordingEmitter{}))
	own := &recordingEmitter{}

	job := store.CreateJobBatch([]string{"/in/a.mp4"}, &JobConfig{BatchJobDeps: BatchJobDeps{Emitter: own}})
	assert.Same(t, own, job.deps.Emitter)
}

func TestBatchJobFactory_EmitterReachesJobDeps(t *testing.T) {
	em := &recordingEmitter{}
	factory := NewBatchJobFactory(NewInMemoryJobStore(), nil, nil, nil, BatchJobConfig{}, em)

	job := factory.CreateJob([]string{"/in/a.mp4"}, BatchJobOptions{}).(*BatchJob)
	assert.Same(t, em, job.deps.Emitter)
}
