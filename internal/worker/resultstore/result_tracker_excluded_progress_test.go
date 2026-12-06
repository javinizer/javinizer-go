package resultstore

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/javinizer/javinizer-go/internal/models"
)

func TestResultTracker_ProgressWithExcludedFiles(t *testing.T) {
	rt := New(2, []string{"/a.mp4", "/b.mp4"})
	rt.MarkExcluded("/a.mp4")

	rt.UpdateFileResult("/b.mp4", &MovieResult{
		Status: models.JobStatusCompleted,
	})

	prog := rt.ProgressSnapshot()
	assert.Equal(t, 1, prog.Completed)
	assert.Equal(t, 0, prog.Failed)
	assert.InDelta(t, 100.0, prog.Progress, 0.001)

	rt.UpdateFileResult("/b.mp4", &MovieResult{
		Status: models.JobStatusFailed,
	})
	prog = rt.ProgressSnapshot()
	assert.Equal(t, 0, prog.Completed)
	assert.Equal(t, 1, prog.Failed)
	assert.InDelta(t, 100.0, prog.Progress, 0.001)
}
