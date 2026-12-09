package httpclient

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const retryTestTimeout = 200 * time.Millisecond

func TestRestyClients_TimedOutRequestIsNotRetried(t *testing.T) {
	newClients := map[string]func(t *testing.T) *resty.Client{
		"NewRestyClient": func(t *testing.T) *resty.Client {
			client, err := NewRestyClient(nil, retryTestTimeout, 3)
			require.NoError(t, err)
			return client
		},
		"NewRestyClientNoProxy": func(t *testing.T) *resty.Client {
			return NewRestyClientNoProxy(retryTestTimeout, 3)
		},
	}

	for name, newClient := range newClients {
		t.Run(name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				<-r.Context().Done()
			}))
			defer server.Close()

			start := time.Now()
			_, err := newClient(t).R().Get(server.URL)
			elapsed := time.Since(start)

			require.Error(t, err)
			var netErr net.Error
			require.True(t, errors.As(err, &netErr) && netErr.Timeout(), "want a timeout error, got %v", err)
			assert.Equal(t, int32(1), requests.Load(), "a timed-out request must not be retried")
			assert.Less(t, elapsed, 2*retryTestTimeout, "a timed-out request must fail at its timeout")
		})
	}
}

func TestRestyClient_RetriesConnectionDroppedBeforeResponse(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()

	client, err := NewRestyClient(nil, 5*time.Second, 3)
	require.NoError(t, err)

	resp, err := client.R().Get(server.URL)

	require.NoError(t, err)
	assert.Equal(t, "ok", resp.String())
	assert.Equal(t, 2, resp.Request.Attempt)
	assert.Equal(t, int32(2), requests.Load())
}

func TestRestyClient_UnparseableResultIsNotRetried(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{not json"))
	}))
	defer server.Close()

	var result struct{ Status string }
	_, err := NewRestyClientNoProxy(5*time.Second, 3).R().SetResult(&result).Post(server.URL)

	require.Error(t, err)
	assert.Equal(t, int32(1), requests.Load())
}
