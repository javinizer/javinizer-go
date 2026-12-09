package javlibrary

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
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

func TestFetchPageCtxPropagatesContextErrorDuringSolve(t *testing.T) {
	challengeHTML := `<html><head><title>Just a moment...</title></head><body>Checking your browser before accessing</body></html>`

	cases := []struct {
		name           string
		directStatus   int
		directBody     string
		cancelOnSolve  bool
		timeout        time.Duration
		wantContextErr error
	}{
		{
			name:           "direct 403 canceled during solve",
			directStatus:   http.StatusForbidden,
			directBody:     "forbidden",
			cancelOnSolve:  true,
			wantContextErr: context.Canceled,
		},
		{
			name:           "direct challenge deadline exceeded during solve",
			directStatus:   http.StatusOK,
			directBody:     challengeHTML,
			timeout:        150 * time.Millisecond,
			wantContextErr: context.DeadlineExceeded,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var solves atomic.Int32
			solveStarted := make(chan struct{}, 1)
			solver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct{ Cmd string }
				require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
				w.Header().Set("Content-Type", "application/json")
				switch req.Cmd {
				case "sessions.create":
					_, _ = io.WriteString(w, `{"status":"ok","session":"s1"}`)
				case "request.get":
					solves.Add(1)
					select {
					case solveStarted <- struct{}{}:
					default:
					}
					<-r.Context().Done()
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
				return &http.Response{
					StatusCode: tc.directStatus,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(tc.directBody)),
					Request:    req,
				}, nil
			}))

			var (
				ctx    context.Context
				cancel context.CancelFunc
			)
			if tc.cancelOnSolve {
				ctx, cancel = context.WithCancel(context.Background())
				done := make(chan struct{})
				defer close(done)
				go func() {
					select {
					case <-solveStarted:
						cancel()
					case <-done:
					}
				}()
			} else {
				ctx, cancel = context.WithTimeout(context.Background(), tc.timeout)
			}
			defer cancel()

			html, err := s.fetchPageCtx(ctx, "https://www.javlibrary.com/en/?v=fixture")

			require.ErrorIs(t, err, tc.wantContextErr)
			_, isScraperErr := models.AsScraperError(err)
			assert.False(t, isScraperErr)
			assert.Empty(t, html)
			assert.Equal(t, int32(1), solves.Load())
		})
	}
}
