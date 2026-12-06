package worker

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBatchJobAdapter_GetTempDir(t *testing.T) {
	tempDir := t.TempDir()
	store := NewJobStore(nil, nil, nil, tempDir, nil, nil)
	job := store.CreateJob([]string{"/tmp/TEST-001.mp4"})

	getter, ok := job.(interface{ GetTempDir() string })
	require.True(t, ok, "CreateJob adapter must expose GetTempDir()")
	assert.Equal(t, tempDir, getter.GetTempDir())
}
