package httpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestFS(t *testing.T, endpoint string) *FlareSolverr {
	t.Helper()
	fs, err := newFlareSolverr(&models.FlareSolverrConfig{
		URL: endpoint, Enabled: true, Timeout: 2, MaxRetries: 1, SessionTTL: 300,
	})
	require.NoError(t, err)
	return fs
}

func TestFlareSolverr_SessionReuseCookiesAndReset(t *testing.T) {
	t.Run("reuses persistent session, derives TTL, and caches cookies", func(t *testing.T) {
		var (
			mu         sync.Mutex
			creates    int
			reqs       int
			sessions   []string
			ttlMinutes []int
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req flareSolverrRequest
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			w.Header().Set("Content-Type", "application/json")
			mu.Lock()
			defer mu.Unlock()
			switch req.Cmd {
			case "sessions.create":
				creates++
				_, _ = w.Write([]byte(`{"status":"ok","session":"persist-1"}`))
			case "request.get":
				reqs++
				sessions = append(sessions, req.Session)
				ttlMinutes = append(ttlMinutes, req.SessionTTLMinutes)
				if reqs == 1 {
					_, _ = w.Write([]byte(`{"status":"ok","solution":{"response":"<html>p1</html>","cookies":[{"name":"cf_clearance","value":"tok"},{"name":"__cf_bm","value":"abc"}],"userAgent":"ua"}}`))
				} else {
					_, _ = w.Write([]byte(`{"status":"ok","solution":{"response":"<html>p2</html>","cookies":[],"userAgent":"ua"}}`))
				}
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
		defer srv.Close()

		fs := newTestFS(t, srv.URL)
		_, c1, err := fs.ResolveURLCtx(context.Background(), "https://example.com/page1")
		require.NoError(t, err)
		require.Len(t, c1, 2)
		assert.Equal(t, "cf_clearance", c1[0].Name)

		_, c2, err := fs.ResolveURLCtx(context.Background(), "https://example.com/page2")
		require.NoError(t, err)
		require.Len(t, c2, 2)
		assert.Equal(t, "tok", c2[0].Value)

		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, 1, creates)
		assert.Equal(t, 2, reqs)
		assert.Equal(t, []string{"persist-1", "persist-1"}, sessions)
		assert.Equal(t, []int{5, 5}, ttlMinutes)
	})

	t.Run("resets session on error response", func(t *testing.T) {
		var destroys atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req flareSolverrRequest
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			w.Header().Set("Content-Type", "application/json")
			switch req.Cmd {
			case "sessions.create":
				_, _ = w.Write([]byte(`{"status":"ok","session":"persist-1"}`))
			case "sessions.destroy":
				destroys.Add(1)
				_, _ = w.Write([]byte(`{"status":"ok"}`))
			case "request.get":
				_, _ = w.Write([]byte(`{"status":"error","message":"session invalid"}`))
			}
		}))
		defer srv.Close()

		fs := newTestFS(t, srv.URL)
		_, _, err := fs.ResolveURLCtx(context.Background(), "https://example.com/page1")
		assert.Error(t, err)
		assert.Greater(t, destroys.Load(), int32(0))
	})

	t.Run("sends failed solve once and recovers on next request", func(t *testing.T) {
		var mu sync.Mutex
		commands := map[string]int{}
		failSolve := true
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
					_, _ = io.WriteString(w, `{"status":"error","message":"Timeout after 5.0 seconds."}`)
					return
				}
				_, _ = io.WriteString(w, `{"status":"ok","solution":{"response":"<html>next</html>"}}`)
			default:
				_, _ = io.WriteString(w, `{"status":"ok"}`)
			}
		}))
		t.Cleanup(srv.Close)

		fs := newTestFS(t, srv.URL)
		t.Cleanup(func() { _ = fs.Close() })

		_, _, err := fs.ResolveURLCtx(context.Background(), "https://example.com/page1")
		var httpErr *flareSolverrHTTPError
		require.ErrorAs(t, err, &httpErr)
		assert.Equal(t, http.StatusInternalServerError, httpErr.StatusCode)
		mu.Lock()
		assert.Equal(t, 1, commands["request.get"])
		assert.Equal(t, 1, commands["sessions.create"])
		failSolve = false
		mu.Unlock()

		html, _, err := fs.ResolveURLCtx(context.Background(), "https://example.com/page2")
		require.NoError(t, err)
		assert.Equal(t, "<html>next</html>", html)
	})
}

func TestFlareSolverr_CloseSemantics(t *testing.T) {
	t.Run("destroys owned persistent session idempotently", func(t *testing.T) {
		var mu sync.Mutex
		var commands []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req flareSolverrRequest
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			mu.Lock()
			commands = append(commands, req.Cmd)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			switch req.Cmd {
			case "sessions.create":
				_, _ = w.Write([]byte(`{"status":"ok","session":"owned"}`))
			case "request.get":
				_, _ = w.Write([]byte(`{"status":"ok","solution":{"response":"ok"}}`))
			case "sessions.destroy":
				require.Equal(t, "owned", req.Session)
				_, _ = w.Write([]byte(`{"status":"ok"}`))
			}
		}))
		defer srv.Close()

		fs := newTestFS(t, srv.URL)
		_, _, err := fs.ResolveURLCtx(context.Background(), "https://example.com")
		require.NoError(t, err)
		require.NoError(t, fs.Close())
		require.NoError(t, fs.Close())
		mu.Lock()
		require.Equal(t, []string{"sessions.create", "request.get", "sessions.destroy"}, commands)
		mu.Unlock()
	})

	t.Run("owns only created sessions and rejects after close", func(t *testing.T) {
		var mu sync.Mutex
		var destroyed []string
		creates, failDestroy := 0, true
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req flareSolverrRequest
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			mu.Lock()
			defer mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			switch req.Cmd {
			case "sessions.create":
				creates++
				_, _ = fmt.Fprintf(w, `{"status":"ok","session":"owned-%d"}`, creates)
			case "request.get":
				_, _ = w.Write([]byte(`{"status":"ok","solution":{"response":"ok"}}`))
			case "sessions.destroy":
				destroyed = append(destroyed, req.Session)
				if failDestroy {
					failDestroy = false
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				_, _ = w.Write([]byte(`{"status":"ok"}`))
			}
		}))
		defer srv.Close()

		fs := newTestFS(t, srv.URL)
		first, err := fs.createSession(context.Background())
		require.NoError(t, err)
		require.Error(t, fs.destroySession(context.Background(), first))
		_, err = fs.createSession(context.Background())
		require.NoError(t, err)
		_, _, err = fs.resolveURLWithSession(context.Background(), "https://example.com", "borrowed")
		require.NoError(t, err)
		require.NoError(t, fs.Close())
		mu.Lock()
		require.Equal(t, []string{"owned-1", "owned-1", "owned-2"}, destroyed)
		mu.Unlock()
		_, _, err = fs.ResolveURLCtx(context.Background(), "https://example.com")
		require.ErrorIs(t, err, errFlareSolverrClosed)
		require.Empty(t, fs.persistentSessionID)
	})

	t.Run("waits for admitted request before destroying", func(t *testing.T) {
		entered, release := make(chan struct{}), make(chan struct{})
		var mu sync.Mutex
		var commands []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req flareSolverrRequest
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			mu.Lock()
			commands = append(commands, req.Cmd)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			switch req.Cmd {
			case "sessions.create":
				_, _ = w.Write([]byte(`{"status":"ok","session":"owned"}`))
			case "request.get":
				close(entered)
				<-release
				_, _ = w.Write([]byte(`{"status":"ok","solution":{"response":"ok"}}`))
			case "sessions.destroy":
				_, _ = w.Write([]byte(`{"status":"ok"}`))
			}
		}))
		defer srv.Close()

		fs := newTestFS(t, srv.URL)
		requested, closed := make(chan error, 1), make(chan error, 1)
		go func() { _, _, err := fs.ResolveURLCtx(context.Background(), "https://example.com"); requested <- err }()
		<-entered
		go func() { closed <- fs.Close() }()
		select {
		case err := <-closed:
			t.Fatalf("Close returned while request active: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
		close(release)
		require.NoError(t, <-requested)
		require.NoError(t, <-closed)
		mu.Lock()
		require.Equal(t, []string{"sessions.create", "request.get", "sessions.destroy"}, commands)
		mu.Unlock()
	})

	t.Run("bounds cleanup timeout and remembers failure", func(t *testing.T) {
		fs, err := newFlareSolverr(&models.FlareSolverrConfig{URL: "http://fixture.invalid", Timeout: 60})
		require.NoError(t, err)
		fs.ownedSessions = map[string]struct{}{"owned-1": {}, "owned-2": {}}
		calls := 0
		var firstDeadline time.Time
		fs.client.SetTransport(recoveryRoundTripper(func(req *http.Request) (*http.Response, error) {
			calls++
			deadline, ok := req.Context().Deadline()
			require.True(t, ok)
			if firstDeadline.IsZero() {
				firstDeadline = deadline
			} else {
				require.Equal(t, firstDeadline, deadline)
			}
			require.LessOrEqual(t, time.Until(deadline), flareSolverrCleanupTimeout)
			return nil, context.DeadlineExceeded
		}))
		err = fs.Close()
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, err, fs.Close())
		require.Equal(t, 2, calls)
	})

	t.Run("retries failed reset and serializes concurrent closers", func(t *testing.T) {
		var mu sync.Mutex
		creates := 0
		var destroyed []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req flareSolverrRequest
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			mu.Lock()
			defer mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			switch req.Cmd {
			case "sessions.create":
				creates++
				_, _ = fmt.Fprintf(w, `{"status":"ok","session":"owned-%d"}`, creates)
			case "request.get":
				if req.Session == "owned-1" {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				_, _ = w.Write([]byte(`{"status":"ok","solution":{"response":"ok"}}`))
			case "sessions.destroy":
				destroyed = append(destroyed, req.Session)
				if len(destroyed) == 1 {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				_, _ = w.Write([]byte(`{"status":"ok"}`))
			}
		}))
		defer srv.Close()

		fs := newTestFS(t, srv.URL)
		_, _, err := fs.ResolveURLCtx(context.Background(), "https://example.com")
		require.Error(t, err)
		_, _, err = fs.ResolveURLCtx(context.Background(), "https://example.com")
		require.NoError(t, err)
		results := make(chan error, 8)
		for range 8 {
			go func() { results <- fs.Close() }()
		}
		for range 8 {
			require.NoError(t, <-results)
		}
		mu.Lock()
		require.Equal(t, 2, creates)
		require.Equal(t, []string{"owned-1", "owned-1", "owned-2"}, destroyed)
		mu.Unlock()
	})
}

func newFlareSolverrCompatFixture(t *testing.T, path string, createStatus int) (*httptest.Server, <-chan map[string]any) {
	t.Helper()
	requests := make(chan map[string]any, 16)
	validID := regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		requests <- body
		w.Header().Set("Content-Type", "application/json")
		if raw, exists := body["session"]; exists {
			id, ok := raw.(string)
			if !ok || !validID.MatchString(id) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprint(w, `{"status":"error","message":"invalid session"}`)
				return
			}
		}
		switch body["cmd"] {
		case "sessions.create":
			w.WriteHeader(createStatus)
			if createStatus != http.StatusOK {
				_, _ = fmt.Fprint(w, `{"status":"error","message":"unavailable"}`)
				return
			}
			_, _ = fmt.Fprint(w, `{"status":"ok","session":"fixture-session"}`)
		case "request.get":
			_, _ = fmt.Fprint(w, `{"status":"ok","solution":{"response":"<html>fixture</html>","cookies":[{"name":"demo","value":"1"}],"userAgent":"fixture"}}`)
		case "sessions.destroy":
			_, _ = fmt.Fprint(w, `{"status":"ok"}`)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, requests
}

func TestFlareSolverr_CompatErrorsCancellationAndConcurrency(t *testing.T) {
	t.Run("trawl session compatibility and proxy", func(t *testing.T) {
		for _, path := range []string{"/v1", "/gateway/v1"} {
			srv, reqs := newFlareSolverrCompatFixture(t, path, http.StatusOK)
			fs := newTestFS(t, srv.URL+path)
			fs.requestProxy = &flareSolverrProxy{URL: "http://proxy.invalid:8080", Username: "u", Password: "p"}
			for range 2 {
				html, cookies, err := fs.ResolveURLCtx(context.Background(), "http://fixture.invalid/page")
				require.NoError(t, err)
				assert.Equal(t, "<html>fixture</html>", html)
				require.Len(t, cookies, 1)
			}
			require.NoError(t, fs.destroySession(context.Background(), "fixture-session"))
			require.Len(t, reqs, 4)
			create := <-reqs
			assert.Equal(t, "sessions.create", create["cmd"])
			assert.NotContains(t, create, "session")
			for range 2 {
				req := <-reqs
				assert.Equal(t, "fixture-session", req["session"])
				assert.Equal(t, float64(5), req["session_ttl_minutes"])
				assert.Equal(t, create["proxy"], req["proxy"])
			}
			destroy := <-reqs
			assert.Equal(t, "sessions.destroy", destroy["cmd"])
			_, cached := fs.sessions.Load("fixture-session")
			assert.False(t, cached)
		}
	})

	t.Run("one-off fallback on create failure", func(t *testing.T) {
		for _, status := range []int{http.StatusBadRequest, http.StatusTooManyRequests} {
			srv, reqs := newFlareSolverrCompatFixture(t, "/v1", status)
			fs := newTestFS(t, srv.URL+"/v1")
			html, _, err := fs.ResolveURLCtx(context.Background(), "http://fixture.invalid/page")
			require.NoError(t, err)
			assert.Equal(t, "<html>fixture</html>", html)
			require.Len(t, reqs, 2)
			<-reqs
			req := <-reqs
			assert.NotContains(t, req, "session")
		}
	})

	t.Run("session envelope errors", func(t *testing.T) {
		for _, tc := range []struct{ name, body, want string }{
			{"empty", `{}`, "response did not confirm success"},
			{"error_no_msg", `{"status":"error"}`, "response did not confirm success"},
			{"error_msg", `{"status":"error","message":"session creation failed"}`, "session creation failed"},
			{"missing_id", `{"status":"ok"}`, "successful response is missing a session ID"},
		} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, tc.body)
			}))
			fs := newTestFS(t, srv.URL)
			_, err := fs.createSession(context.Background())
			require.ErrorContains(t, err, tc.want, tc.name)
			if tc.name == "empty" || tc.name == "error_no_msg" {
				require.ErrorContains(t, fs.destroySession(context.Background(), "fixture-session"), "response did not confirm success")
			}
			srv.Close()
		}
	})

	t.Run("SetTransport and cancellation", func(t *testing.T) {
		fs := newTestFS(t, "http://127.0.0.1:8191/v1")
		fs.SetTransport(newDirectTransport())
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, _, err := fs.ResolveURLCtx(ctx, "https://example.com")
		assert.ErrorIs(t, err, context.Canceled)

		ctx2, cancel2 := context.WithCancel(context.Background())
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls++
			cancel2()
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()
		_, _, err = newTestFS(t, srv.URL).ResolveURLCtx(ctx2, "https://example.com")
		assert.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, 1, calls)

		ctx3, cancel3 := context.WithCancel(context.Background())
		calls3 := 0
		srv3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls3++
			var req flareSolverrRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "application/json")
			if req.Cmd == "sessions.create" {
				_, _ = w.Write([]byte(`{"status":"ok","session":"sess-1"}`))
				return
			}
			cancel3()
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv3.Close()
		_, _, err = newTestFS(t, srv3.URL).ResolveURLCtx(ctx3, "https://example.com")
		assert.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, 2, calls3)
	})

	t.Run("concurrency, timeout buffer, URL cap, and reset no-ops", func(t *testing.T) {
		fsTimeout, err := newFlareSolverr(&models.FlareSolverrConfig{URL: "http://127.0.0.1:8191/v1", Timeout: 30})
		require.NoError(t, err)
		assert.Equal(t, 30*time.Second+flareSolverrHTTPTimeoutBuffer, fsTimeout.client.GetClient().Timeout)

		var createCalls, inHandler atomic.Int32
		bothEntered := make(chan struct{})
		var once sync.Once
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req flareSolverrRequest
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			w.Header().Set("Content-Type", "application/json")
			switch req.Cmd {
			case "sessions.create":
				createCalls.Add(1)
				time.Sleep(20 * time.Millisecond)
				_, _ = w.Write([]byte(`{"status":"ok","session":"shared-sess"}`))
			case "request.get":
				if inHandler.Add(1) == 2 {
					once.Do(func() { close(bothEntered) })
				}
				select {
				case <-bothEntered:
				case <-time.After(2 * time.Second):
					w.WriteHeader(http.StatusGatewayTimeout)
					return
				}
				_, _ = w.Write([]byte(`{"status":"ok","solution":{"response":"<html>ok</html>","cookies":[{"name":"c","value":"v"}]}}`))
			case "sessions.destroy":
				_, _ = w.Write([]byte(`{"status":"ok"}`))
			}
		}))
		defer srv.Close()

		fs := newTestFS(t, srv.URL)
		defer func() { _ = fs.Close() }()
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i := range 2 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				_, _, errs[idx] = fs.ResolveURLCtx(context.Background(), "https://example.com/p")
			}(i)
		}
		wg.Wait()
		require.NoError(t, errs[0])
		require.NoError(t, errs[1])
		assert.Equal(t, int32(1), createCalls.Load())

		s := &flareSolverrSession{Token: "s1"}
		assert.Nil(t, s.getCookies())
		for i := 0; i < maxSessionTrackedURLs+5; i++ {
			s.addURL("https://example.com/" + string(rune('a'+(i%26))))
		}
		assert.Len(t, s.URLs, maxSessionTrackedURLs)

		fsStale := &FlareSolverr{persistentSessionID: "newer-session"}
		fsStale.resetPersistentSession("older-session")
		fsStale.resetPersistentSession("")
		assert.Equal(t, "newer-session", fsStale.persistentSessionID)

		reqProxy := buildFlareSolverrRequestProxy(&models.ProxyProfile{URL: "http://user:pass@proxy.example.com:8080"})
		require.NotNil(t, reqProxy)
		assert.Equal(t, "http://proxy.example.com:8080", reqProxy.URL)
		assert.Equal(t, "user", reqProxy.Username)
		assert.Equal(t, "pass", reqProxy.Password)
	})
}
