package r18devdump

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFinishDownload_NilFailErrDoesNotPanic(t *testing.T) {
	var broadcasts []string
	h := &dumpHandler{
		running: true,
		broadcastProgressFn: func(phase string, _, _ int64, _ string) {
			broadcasts = append(broadcasts, phase)
		},
	}

	assert.NotPanics(t, func() {
		h.finishDownload(false, nil)
	})
	assert.False(t, h.running)
	assert.Equal(t, "dump operation failed unexpectedly", h.lastError)
	assert.Empty(t, broadcasts)

	h.running = true
	h.finishDownload(false, errors.New("network dropped"))
	assert.False(t, h.running)
	assert.Equal(t, "network dropped", h.lastError)
	assert.Empty(t, broadcasts)

	h.running = true
	h.finishDownload(true, nil)
	assert.False(t, h.running)
	assert.Empty(t, h.lastError)
	assert.Equal(t, []string{"done"}, broadcasts)
}
