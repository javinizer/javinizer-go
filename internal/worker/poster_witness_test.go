package worker

import (
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func TestPosterWitnessHelpersAndProgressCounts(t *testing.T) {
	assert.Equal(t, ".promote-A%2FB.json", PromoteWitnessName("A/B"))
	assert.Equal(t, ".crop-S%2F1.json", CropWitnessName("S/1"))

	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-CW"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".crop-bad.json"), []byte("{not-json"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".crop-other.json"), []byte(`{"poster_id":"OTHER-9"}`), 0o644))
	name, err := FindPendingCropWitness(fs, dir, "IPX-123")
	require.NoError(t, err)
	assert.Empty(t, name)

	store := NewJobStore(nil, nil, nil, "", nil, fs)
	iface := store.CreateJob([]string{"/a.mp4", "/b.mp4"})
	counter, ok := iface.(JobProgressCounter)
	require.True(t, ok)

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

	counts := counter.GetProgressCounts()
	assert.Equal(t, JobProgressCounts{TotalFiles: 2, Completed: 1, Failed: 0, ApplyGeneration: 4}, counts)

	admitted, err := rawJob.results.GetMovieResult("/a.mp4")
	require.NoError(t, err)
	rawJob.recordApplyRetryFailure("/a.mp4", admitted, "retry failed")

	countsWithRetry := counter.GetProgressCounts()
	assert.Equal(t, JobProgressCounts{TotalFiles: 2, Completed: 0, Failed: 1, ApplyGeneration: 4}, countsWithRetry)
}
