package mgstage

import (
	"context"
	"net/http"
	"testing"

	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/assert"
)

// Cancellation is observed at the transport seam without consulting a resolver
// or socket. Keep the production URL and verify the caller forwarded its context.
func newCancelledFixtureClient(t *testing.T, expected map[string]int) *resty.Client {
	t.Helper()
	requests := make(map[string]int)
	t.Cleanup(func() { assert.Equal(t, expected, requests) })
	return resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests[req.Method+" "+req.URL.String()]++
		assert.ErrorIs(t, req.Context().Err(), context.Canceled)
		return nil, context.Canceled
	}))
}
