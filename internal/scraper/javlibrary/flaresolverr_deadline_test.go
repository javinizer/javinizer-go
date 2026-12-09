package javlibrary

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A scrape whose request budget ran out while the direct request was pending
// must fail with that deadline instead of starting a FlareSolverr solve that
// nothing bounds.
func TestFetchPageCtxDoesNotSolveAfterDeadline(t *testing.T) {
	var solves atomic.Int32
	solver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Cmd string }
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		w.Header().Set("Content-Type", "application/json")
		switch req.Cmd {
		case "sessions.create":
			_, _ = io.WriteString(w, `{"status":"ok","session":"s1"}`)
		case "request.get":
			solves.Add(1)
			time.Sleep(time.Second)
			_, _ = io.WriteString(w, `{"status":"ok","solution":{"response":"<html>solved</html>"}}`)
		default:
			_, _ = io.WriteString(w, `{"status":"ok"}`)
		}
	}))
	t.Cleanup(solver.Close)

	s := newScraper(&models.ScraperSettings{Enabled: true, UseFlareSolverr: true}, nil, models.FlareSolverrConfig{
		Enabled: true, URL: solver.URL, Timeout: 5,
	})
	require.NotNil(t, s.flaresolverr)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	s.client = resty.New().SetTransport(solverBoundaryTransport(func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	}))

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	html, err := s.fetchPageCtx(ctx, "https://www.javlibrary.com/en/?v=fixture")

	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Empty(t, html)
	assert.Zero(t, solves.Load(), "FlareSolverr must not be asked to solve after the deadline")
}
