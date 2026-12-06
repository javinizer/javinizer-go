package httpclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFlareSolverr_SetTransportAndContextCancellation(t *testing.T) {
	t.Run("SetTransport replaces transport and pre-cancelled context aborts immediately", func(t *testing.T) {
		fs, err := newFlareSolverr(&models.FlareSolverrConfig{
			URL:     "http://127.0.0.1:8191/v1",
			Timeout: 5,
		})
		require.NoError(t, err)
		fs.SetTransport(newDirectTransport())

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, _, err = fs.ResolveURLCtx(ctx, "https://example.com")
		assert.ErrorIs(t, err, context.Canceled)
	})

	t.Run("cancellation during session creation aborts without one-off fallback", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls++
			cancel()
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()

		fs, err := newFlareSolverr(&models.FlareSolverrConfig{URL: srv.URL, Timeout: 5})
		require.NoError(t, err)

		_, _, err = fs.ResolveURLCtx(ctx, "https://example.com")
		assert.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, 1, calls)
	})

	t.Run("cancellation during session request aborts without recreating session", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			var req flareSolverrRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "application/json")
			if req.Cmd == "sessions.create" {
				_, _ = w.Write([]byte(`{"status":"ok","session":"sess-1"}`))
				return
			}
			cancel()
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()

		fs, err := newFlareSolverr(&models.FlareSolverrConfig{URL: srv.URL, Timeout: 5})
		require.NoError(t, err)

		_, _, err = fs.ResolveURLCtx(ctx, "https://example.com")
		assert.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, 2, calls)
	})
}
