package worker

import (
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func TestJobProgressCounts(t *testing.T) {
	fs := afero.NewMemMapFs()
	store := NewJobStore(nil, nil, nil, "", nil, fs)
	iface := store.CreateJob([]string{"/a.mp4", "/b.mp4"})

	rawJob := store.jobs[models.JobID(iface.GetID())]
	require.NotNil(t, rawJob)
	rawJob.results.UpdateFileResult("/a.mp4", &resultstore.MovieResult{
		ResultID: "res-a",
		Status:   models.JobStatusCompleted,
		Movie:    &models.Movie{ID: "IPX-100"},
	})
	rawJob.lifecycle.mu.Lock()
	rawJob.lifecycle.applyGeneration = 4
	rawJob.lifecycle.mu.Unlock()

	counts := iface.GetProgressCounts()
	assert.Equal(t, JobProgressCounts{TotalFiles: 2, Completed: 1, Failed: 0, ApplyGeneration: 4}, counts)

	admitted, err := rawJob.results.GetMovieResult("/a.mp4")
	require.NoError(t, err)
	rawJob.recordApplyRetryFailure("/a.mp4", admitted, "retry failed")

	countsWithRetry := iface.GetProgressCounts()
	assert.Equal(t, JobProgressCounts{TotalFiles: 2, Completed: 0, Failed: 1, ApplyGeneration: 4}, countsWithRetry)
}
