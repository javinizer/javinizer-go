package httpclient

import (
	"context"
	"encoding/json"
	"errors"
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
	fs, err := newFlareSolverr(&models.FlareSolverrConfig{URL: endpoint, Enabled: true, Timeout: 2, MaxRetries: 1, SessionTTL: 300})
	require.NoError(t, err)
	return fs
}

func newFSServer(t *testing.T, handle func(http.ResponseWriter, flareSolverrRequest)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req flareSolverrRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		w.Header().Set("Content-Type", "application/json")
		handle(w, req)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func fsOK(w http.ResponseWriter, body string) { _, _ = io.WriteString(w, body) }

func TestFlareSolverr_SessionReuseCookiesAndReset(t *testing.T) {
	var mu sync.Mutex
	var creates, reqs int
	var sessions []string
	var ttls []int
	srv := newFSServer(t, func(w http.ResponseWriter, req flareSolverrRequest) {
		mu.Lock()
		defer mu.Unlock()
		switch req.Cmd {
		case "sessions.create":
			creates++
			fsOK(w, `{"status":"ok","session":"persist-1"}`)
		case "request.get":
			reqs++
			sessions, ttls = append(sessions, req.Session), append(ttls, req.SessionTTLMinutes)
			if reqs == 1 {
				fsOK(w, `{"status":"ok","solution":{"response":"<html>p1</html>","cookies":[{"name":"cf_clearance","value":"tok"},{"name":"__cf_bm","value":"abc"}],"userAgent":"ua"}}`)
			} else {
				fsOK(w, `{"status":"ok","solution":{"response":"<html>p2</html>","cookies":[],"userAgent":"ua"}}`)
			}
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	fs := newTestFS(t, srv.URL)
	_, c1, err := fs.ResolveURLCtx(context.Background(), "https://example.com/page1")
	require.True(t, err == nil && len(c1) == 2 && c1[0].Name == "cf_clearance")
	_, c2, err := fs.ResolveURLCtx(context.Background(), "https://example.com/page2")
	require.True(t, err == nil && len(c2) == 2 && c2[0].Value == "tok")
	mu.Lock()
	assert.Equal(t, []any{1, 2, []string{"persist-1", "persist-1"}, []int{5, 5}}, []any{creates, reqs, sessions, ttls})
	mu.Unlock()

	var destroys atomic.Int32
	srvReset := newFSServer(t, func(w http.ResponseWriter, req flareSolverrRequest) {
		switch req.Cmd {
		case "sessions.create":
			fsOK(w, `{"status":"ok","session":"persist-1"}`)
		case "sessions.destroy":
			destroys.Add(1)
			fsOK(w, `{"status":"ok"}`)
		case "request.get":
			fsOK(w, `{"status":"error","message":"session invalid"}`)
		}
	})
	_, _, err = newTestFS(t, srvReset.URL).ResolveURLCtx(context.Background(), "https://example.com/page1")
	assert.True(t, err != nil && destroys.Load() > 0)

	var m2 sync.Mutex
	cmds, failSolve := map[string]int{}, true
	srvRec := newFSServer(t, func(w http.ResponseWriter, req flareSolverrRequest) {
		m2.Lock()
		cmds[req.Cmd]++
		fail := failSolve
		m2.Unlock()
		switch req.Cmd {
		case "sessions.create":
			fsOK(w, `{"status":"ok","session":"s1"}`)
		case "request.get":
			if fail {
				w.WriteHeader(500)
				fsOK(w, `{"status":"error","message":"Timeout after 5.0 seconds."}`)
				return
			}
			fsOK(w, `{"status":"ok","solution":{"response":"<html>next</html>"}}`)
		default:
			fsOK(w, `{"status":"ok"}`)
		}
	})
	fsRec := newTestFS(t, srvRec.URL)
	t.Cleanup(func() { _ = fsRec.Close() })
	_, _, err = fsRec.ResolveURLCtx(context.Background(), "https://example.com/page1")
	var httpErr *flareSolverrHTTPError
	require.True(t, errors.As(err, &httpErr) && httpErr.StatusCode == 500)
	m2.Lock()
	assert.Equal(t, []int{1, 1}, []int{cmds["request.get"], cmds["sessions.create"]})
	failSolve = false
	m2.Unlock()
	html, _, err := fsRec.ResolveURLCtx(context.Background(), "https://example.com/page2")
	require.True(t, err == nil && html == "<html>next</html>")
}

func TestFlareSolverr_CloseSemantics(t *testing.T) {
	t.Run("idempotent destroy", func(t *testing.T) {
		var mu sync.Mutex
		var cmds []string
		srv := newFSServer(t, func(w http.ResponseWriter, req flareSolverrRequest) {
			mu.Lock()
			cmds = append(cmds, req.Cmd)
			mu.Unlock()
			switch req.Cmd {
			case "sessions.create":
				fsOK(w, `{"status":"ok","session":"owned"}`)
			case "request.get":
				fsOK(w, `{"status":"ok","solution":{"response":"ok"}}`)
			case "sessions.destroy":
				require.Equal(t, "owned", req.Session)
				fsOK(w, `{"status":"ok"}`)
			}
		})
		fs := newTestFS(t, srv.URL)
		_, _, err := fs.ResolveURLCtx(context.Background(), "https://example.com")
		require.NoError(t, err)
		require.NoError(t, fs.Close())
		require.NoError(t, fs.Close())
		mu.Lock()
		require.Equal(t, []string{"sessions.create", "request.get", "sessions.destroy"}, cmds)
		mu.Unlock()
	})

	t.Run("owns only created sessions", func(t *testing.T) {
		var mu sync.Mutex
		var destroyed []string
		creates, failDestroy := 0, true
		srv := newFSServer(t, func(w http.ResponseWriter, req flareSolverrRequest) {
			mu.Lock()
			defer mu.Unlock()
			switch req.Cmd {
			case "sessions.create":
				creates++
				_, _ = fmt.Fprintf(w, `{"status":"ok","session":"owned-%d"}`, creates)
			case "request.get":
				fsOK(w, `{"status":"ok","solution":{"response":"ok"}}`)
			case "sessions.destroy":
				destroyed = append(destroyed, req.Session)
				if failDestroy {
					failDestroy = false
					w.WriteHeader(500)
					return
				}
				fsOK(w, `{"status":"ok"}`)
			}
		})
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
		require.True(t, err == errFlareSolverrClosed && fs.persistentSessionID == "")
	})

	t.Run("waits for active request", func(t *testing.T) {
		entered, release := make(chan struct{}), make(chan struct{})
		var mu sync.Mutex
		var cmds []string
		srv := newFSServer(t, func(w http.ResponseWriter, req flareSolverrRequest) {
			mu.Lock()
			cmds = append(cmds, req.Cmd)
			mu.Unlock()
			switch req.Cmd {
			case "sessions.create":
				fsOK(w, `{"status":"ok","session":"owned"}`)
			case "request.get":
				close(entered)
				<-release
				fsOK(w, `{"status":"ok","solution":{"response":"ok"}}`)
			case "sessions.destroy":
				fsOK(w, `{"status":"ok"}`)
			}
		})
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
		require.Equal(t, []string{"sessions.create", "request.get", "sessions.destroy"}, cmds)
		mu.Unlock()
	})

	t.Run("cleanup timeout and concurrent closers", func(t *testing.T) {
		fs, err := newFlareSolverr(&models.FlareSolverrConfig{URL: "http://fixture.invalid", Timeout: 60})
		require.NoError(t, err)
		fs.ownedSessions = map[string]struct{}{"owned-1": {}, "owned-2": {}}
		calls := 0
		var firstDL time.Time
		fs.client.SetTransport(recoveryRoundTripper(func(req *http.Request) (*http.Response, error) {
			calls++
			dl, ok := req.Context().Deadline()
			require.True(t, ok)
			if firstDL.IsZero() {
				firstDL = dl
			} else {
				require.Equal(t, firstDL, dl)
			}
			require.LessOrEqual(t, time.Until(dl), flareSolverrCleanupTimeout)
			return nil, context.DeadlineExceeded
		}))
		err = fs.Close()
		require.True(t, err != nil && err == fs.Close() && calls == 2)

		var mu sync.Mutex
		creates := 0
		var destroyed []string
		srv := newFSServer(t, func(w http.ResponseWriter, req flareSolverrRequest) {
			mu.Lock()
			defer mu.Unlock()
			switch req.Cmd {
			case "sessions.create":
				creates++
				_, _ = fmt.Fprintf(w, `{"status":"ok","session":"owned-%d"}`, creates)
			case "request.get":
				if req.Session == "owned-1" {
					w.WriteHeader(500)
					return
				}
				fsOK(w, `{"status":"ok","solution":{"response":"ok"}}`)
			case "sessions.destroy":
				destroyed = append(destroyed, req.Session)
				if len(destroyed) == 1 {
					w.WriteHeader(500)
					return
				}
				fsOK(w, `{"status":"ok"}`)
			}
		})
		fs2 := newTestFS(t, srv.URL)
		_, _, err = fs2.ResolveURLCtx(context.Background(), "https://example.com")
		require.Error(t, err)
		_, _, err = fs2.ResolveURLCtx(context.Background(), "https://example.com")
		require.NoError(t, err)
		results := make(chan error, 8)
		for range 8 {
			go func() { results <- fs2.Close() }()
		}
		for range 8 {
			require.NoError(t, <-results)
		}
		mu.Lock()
		require.Equal(t, []any{2, []string{"owned-1", "owned-1", "owned-2"}}, []any{creates, destroyed})
		mu.Unlock()
	})
}

func newFlareSolverrCompatFixture(t *testing.T, path string, createStatus int) (*httptest.Server, <-chan map[string]any) {
	t.Helper()
	requests, validID := make(chan map[string]any, 16), regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid JSON", 400)
			return
		}
		requests <- body
		w.Header().Set("Content-Type", "application/json")
		if raw, ok := body["session"]; ok {
			if id, ok := raw.(string); !ok || !validID.MatchString(id) {
				w.WriteHeader(400)
				fsOK(w, `{"status":"error","message":"invalid session"}`)
				return
			}
		}
		switch body["cmd"] {
		case "sessions.create":
			w.WriteHeader(createStatus)
			if createStatus != 200 {
				fsOK(w, `{"status":"error","message":"unavailable"}`)
				return
			}
			fsOK(w, `{"status":"ok","session":"fixture-session"}`)
		case "request.get":
			fsOK(w, `{"status":"ok","solution":{"response":"<html>fixture</html>","cookies":[{"name":"demo","value":"1"}],"userAgent":"fixture"}}`)
		case "sessions.destroy":
			fsOK(w, `{"status":"ok"}`)
		default:
			w.WriteHeader(400)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, requests
}

func TestFlareSolverr_CompatErrorsCancellationAndConcurrency(t *testing.T) {
	for _, path := range []string{"/v1", "/gateway/v1"} {
		srv, reqs := newFlareSolverrCompatFixture(t, path, 200)
		fs := newTestFS(t, srv.URL+path)
		fs.requestProxy = &flareSolverrProxy{URL: "http://proxy.invalid:8080", Username: "u", Password: "p"}
		for range 2 {
			html, cookies, err := fs.ResolveURLCtx(context.Background(), "http://fixture.invalid/page")
			require.True(t, err == nil && html == "<html>fixture</html>" && len(cookies) == 1)
		}
		require.NoError(t, fs.destroySession(context.Background(), "fixture-session"))
		require.Len(t, reqs, 4)
		create := <-reqs
		assert.Equal(t, "sessions.create", create["cmd"])
		assert.NotContains(t, create, "session")
		for range 2 {
			req := <-reqs
			assert.Equal(t, []any{"fixture-session", float64(5), create["proxy"]}, []any{req["session"], req["session_ttl_minutes"], req["proxy"]})
		}
		assert.Equal(t, "sessions.destroy", (<-reqs)["cmd"])
		_, cached := fs.sessions.Load("fixture-session")
		assert.False(t, cached)
	}

	for _, status := range []int{400, 429} {
		srv, reqs := newFlareSolverrCompatFixture(t, "/v1", status)
		html, _, err := newTestFS(t, srv.URL+"/v1").ResolveURLCtx(context.Background(), "http://fixture.invalid/page")
		require.True(t, err == nil && html == "<html>fixture</html>" && len(reqs) == 2)
		<-reqs
		assert.NotContains(t, <-reqs, "session")
	}

	for _, tc := range []struct{ name, body, want string }{
		{"empty", `{}`, "response did not confirm success"}, {"error_no_msg", `{"status":"error"}`, "response did not confirm success"},
		{"error_msg", `{"status":"error","message":"session creation failed"}`, "session creation failed"}, {"missing_id", `{"status":"ok"}`, "successful response is missing a session ID"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fsOK(w, tc.body)
		}))
		fs := newTestFS(t, srv.URL)
		_, err := fs.createSession(context.Background())
		require.ErrorContains(t, err, tc.want, tc.name)
		if tc.name == "empty" || tc.name == "error_no_msg" {
			require.ErrorContains(t, fs.destroySession(context.Background(), "fixture-session"), "response did not confirm success")
		}
		srv.Close()
	}

	fs := newTestFS(t, "http://127.0.0.1:8191/v1")
	fs.SetTransport(newDirectTransport())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := fs.ResolveURLCtx(ctx, "https://example.com")
	assert.ErrorIs(t, err, context.Canceled)

	ctx2, cancel2 := context.WithCancel(context.Background())
	calls := 0
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls++; cancel2(); w.WriteHeader(500) }))
	defer srv2.Close()
	_, _, err = newTestFS(t, srv2.URL).ResolveURLCtx(ctx2, "https://example.com")
	assert.True(t, err != nil && calls == 1)

	ctx3, cancel3 := context.WithCancel(context.Background())
	calls3 := 0
	srv3 := newFSServer(t, func(w http.ResponseWriter, req flareSolverrRequest) {
		calls3++
		if req.Cmd == "sessions.create" {
			fsOK(w, `{"status":"ok","session":"sess-1"}`)
			return
		}
		cancel3()
		w.WriteHeader(500)
	})
	_, _, err = newTestFS(t, srv3.URL).ResolveURLCtx(ctx3, "https://example.com")
	assert.True(t, err != nil && calls3 == 2)

	fsT, err := newFlareSolverr(&models.FlareSolverrConfig{URL: "http://127.0.0.1:8191/v1", Timeout: 30})
	require.NoError(t, err)
	assert.Equal(t, 30*time.Second+flareSolverrHTTPTimeoutBuffer, fsT.client.GetClient().Timeout)

	var createCalls, inHandler atomic.Int32
	bothEntered := make(chan struct{})
	var once sync.Once
	srvC := newFSServer(t, func(w http.ResponseWriter, req flareSolverrRequest) {
		switch req.Cmd {
		case "sessions.create":
			createCalls.Add(1)
			time.Sleep(20 * time.Millisecond)
			fsOK(w, `{"status":"ok","session":"shared-sess"}`)
		case "request.get":
			if inHandler.Add(1) == 2 {
				once.Do(func() { close(bothEntered) })
			}
			select {
			case <-bothEntered:
			case <-time.After(2 * time.Second):
				w.WriteHeader(504)
				return
			}
			fsOK(w, `{"status":"ok","solution":{"response":"<html>ok</html>","cookies":[{"name":"c","value":"v"}]}}`)
		case "sessions.destroy":
			fsOK(w, `{"status":"ok"}`)
		}
	})
	fsC := newTestFS(t, srvC.URL)
	defer func() { _ = fsC.Close() }()
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, _, errs[idx] = fsC.ResolveURLCtx(context.Background(), "https://example.com/p")
		}(i)
	}
	wg.Wait()
	require.True(t, errs[0] == nil && errs[1] == nil && createCalls.Load() == 1)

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
	rp := buildFlareSolverrRequestProxy(&models.ProxyProfile{URL: "http://user:pass@proxy.example.com:8080"})
	require.NotNil(t, rp)
	assert.Equal(t, []string{"http://proxy.example.com:8080", "user", "pass"}, []string{rp.URL, rp.Username, rp.Password})
}
