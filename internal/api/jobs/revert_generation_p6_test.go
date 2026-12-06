package jobs

import (
	"testing"

	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/stretchr/testify/require"
)

func TestSyncLiveEnvelopeGenerationUsesOptionalStoreSeam(t *testing.T) {
	store := worker.NewInMemoryJobStore()
	job := store.CreateJobBatch(nil)

	syncLiveEnvelopeGeneration(store, job.ID.String(), 4)
	require.False(t, store.SyncEnvelopeGeneration(job.ID.String(), 3))
	syncLiveEnvelopeGeneration(store, "missing-p6-job", 5)
}
