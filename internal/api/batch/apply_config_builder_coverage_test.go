package batch

import (
	"testing"

	"github.com/javinizer/javinizer-go/internal/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestApplyProgressHelpers_NilAndGenerationPaths(t *testing.T) {
	assert.Equal(t, uint64(0), loadApplyGeneration(nil))
	assert.Nil(t, stampJobCountsForApply(nil, nil))

	var got *websocket.ProgressMessage
	generation := uint64(13)
	bcast := makeOrganizeFileFailedBroadcaster(&stubControlledJob{}, false, func(msg *websocket.ProgressMessage) {
		got = msg
	}, &generation)
	bcast("/source/movie.mp4", "organize failed")

	require.NotNil(t, got)
	assert.Equal(t, "failed", string(got.Status))
	assert.Equal(t, "organize failed", got.Error)
	assert.Equal(t, uint64(13), got.ApplyGeneration)
}
