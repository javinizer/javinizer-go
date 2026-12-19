package httpclient

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestApplyTransportHeaderTimeoutNilDialContext(t *testing.T) {
	tr := &http.Transport{}
	ApplyTransportHeaderTimeout(tr, 2*time.Second)
	assert.Equal(t, 2*time.Second, tr.ResponseHeaderTimeout)
	assert.Equal(t, 2*time.Second, tr.TLSHandshakeTimeout)
	require.NotNil(t, tr.DialContext)
}
