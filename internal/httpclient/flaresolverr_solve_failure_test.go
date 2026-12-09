package httpclient

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// FlareSolverr v3 answers a failed solve with HTTP 500 and this envelope
// (flaresolverr_service.py controller_v1_endpoint and _resolve_challenge).
// Each attempt can take the whole maxTimeout, so one page must be sent once.
func TestResolveURLCtxSendsFailedSolveOnce(t *testing.T) {
	var mu sync.Mutex
	commands := map[string]int{}
	failSolve := true
	solver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req flareSolverrRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		mu.Lock()
		commands[req.Cmd]++
		fail := failSolve
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch req.Cmd {
		case "sessions.create":
			_, _ = io.WriteString(w, `{"status":"ok","session":"s1"}`)
		case "request.get":
			if fail {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"status":"error","message":"Error: Error solving the challenge. Timeout after 5.0 seconds."}`)
				return
			}
			_, _ = io.WriteString(w, `{"status":"ok","solution":{"response":"<html>next</html>"}}`)
		default:
			_, _ = io.WriteString(w, `{"status":"ok"}`)
		}
	}))
	t.Cleanup(solver.Close)

	fs, err := newFlareSolverr(&models.FlareSolverrConfig{URL: solver.URL, Timeout: 5})
	require.NoError(t, err)
	t.Cleanup(func() { _ = fs.Close() })

	_, _, err = fs.ResolveURLCtx(context.Background(), "https://example.com/page1")
	var httpErr *flareSolverrHTTPError
	require.ErrorAs(t, err, &httpErr)
	assert.Equal(t, http.StatusInternalServerError, httpErr.StatusCode)
	mu.Lock()
	assert.Equal(t, 1, commands["request.get"], "a failed solve must not be resent")
	assert.Equal(t, 1, commands["sessions.create"])
	failSolve = false
	mu.Unlock()

	html, _, err := fs.ResolveURLCtx(context.Background(), "https://example.com/page2")
	require.NoError(t, err)
	assert.Equal(t, "<html>next</html>", html)
}
