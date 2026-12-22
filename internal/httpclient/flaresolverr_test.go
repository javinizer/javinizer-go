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
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveURL_ReusesPersistentSessionAndTTL(t *testing.T) {
	type fsReq struct {
		Cmd               string `json:"cmd"`
		Session           string `json:"session"`
		SessionTTLMinutes int    `json:"session_ttl_minutes"`
	}

	var (
		mu             sync.Mutex
		createCalls    int
		requestCalls   int
		requestSess    []string
		requestTTLMins []int
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { _ = r.Body.Close() }()

		var req fsReq
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))

		mu.Lock()
		defer mu.Unlock()

		switch req.Cmd {
		case "sessions.create":
			createCalls++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","session":"persist-1"}`))
		case "request.get":
			requestCalls++
			requestSess = append(requestSess, req.Session)
			requestTTLMins = append(requestTTLMins, req.SessionTTLMinutes)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","solution":{"response":"<html>ok</html>","cookies":[],"userAgent":"ua"}}`))
		default:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"status":"error","message":"unexpected cmd"}`))
		}
	}))
	defer server.Close()

	cfg := models.FlareSolverrConfig{
		Enabled:    true,
		URL:        server.URL,
		Timeout:    30,
		MaxRetries: 1,
		SessionTTL: 300,
	}

	fs, err := newFlareSolverr(&cfg)
	require.NoError(t, err)
	require.NotNil(t, fs)

	_, _, err = fs.ResolveURLCtx(context.Background(), "https://example.com/page1")
	require.NoError(t, err)
	_, _, err = fs.ResolveURLCtx(context.Background(), "https://example.com/page2")
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 1, createCalls, "persistent session should be created once")
	assert.Equal(t, 2, requestCalls)
	assert.Equal(t, []string{"persist-1", "persist-1"}, requestSess)
	assert.Equal(t, []int{5, 5}, requestTTLMins, "session_ttl_minutes should be derived from config session_ttl")
}

func TestNewRestyClientWithFlareSolverr_Disabled(t *testing.T) {
	fsCfg := models.FlareSolverrConfig{
		Enabled: false,
		URL:     "http://localhost:8191/v1",
	}
	proxyProfile := &models.ProxyProfile{}

	result, err := NewRestyClientWithFlareSolverr(
		proxyProfile,
		fsCfg,
		30*time.Second,
		3,
	)

	require.NoError(t, err)
	assert.NotNil(t, result.Client)
	assert.Nil(t, result.FlareSolverr) // FlareSolverr should be nil when disabled
}

func TestFlareSolverr_SessionResetOnFailure(t *testing.T) {
	var (
		mu           sync.Mutex
		createCalls  int
		requestCalls int
		destroyCalls int
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { _ = r.Body.Close() }()
		var req map[string]interface{}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))

		mu.Lock()
		switch req["cmd"] {
		case "sessions.create":
			createCalls++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","session":"persist-1"}`))
		case "sessions.destroy":
			destroyCalls++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "request.get":
			requestCalls++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"error","message":"session invalid"}`))
		default:
			mu.Unlock()
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()

	cfg := models.FlareSolverrConfig{
		Enabled:    true,
		URL:        server.URL,
		Timeout:    30,
		MaxRetries: 1,
		SessionTTL: 300,
	}

	fs, err := newFlareSolverr(&cfg)
	require.NoError(t, err)

	_, _, err = fs.ResolveURLCtx(context.Background(), "https://example.com/page1")
	// Error expected since we return error responses
	assert.Error(t, err)

	mu.Lock()
	defer mu.Unlock()
	assert.Greater(t, destroyCalls, 0, "session should be destroyed on failure")
}

func TestResolveURL_CachesCookiesInSession(t *testing.T) {
	var (
		mu         sync.Mutex
		requestNum int
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { _ = r.Body.Close() }()

		var req map[string]interface{}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))

		w.Header().Set("Content-Type", "application/json")

		switch req["cmd"] {
		case "sessions.create":
			_, _ = w.Write([]byte(`{"status":"ok","session":"persist-1"}`))
		case "request.get":
			mu.Lock()
			currentReq := requestNum
			requestNum++
			mu.Unlock()

			if currentReq == 0 {
				// First request: return cookies
				_, _ = w.Write([]byte(`{"status":"ok","solution":{"response":"<html>page1</html>","cookies":[{"name":"cf_clearance","value":"token123"},{"name":"__cf_bm","value":"abc"}],"userAgent":"ua"}}`))
			} else {
				// Second request: return empty cookies (simulating server not returning cookies)
				_, _ = w.Write([]byte(`{"status":"ok","solution":{"response":"<html>page2</html>","cookies":[],"userAgent":"ua"}}`))
			}
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()

	cfg := models.FlareSolverrConfig{
		Enabled:    true,
		URL:        server.URL,
		Timeout:    30,
		MaxRetries: 1,
		SessionTTL: 300,
	}

	fs, err := newFlareSolverr(&cfg)
	require.NoError(t, err)

	// First request: should return cookies from response
	_, cookies1, err := fs.ResolveURLCtx(context.Background(), "https://example.com/page1")
	require.NoError(t, err)
	require.Len(t, cookies1, 2, "first request should return cookies from response")
	assert.Equal(t, "cf_clearance", cookies1[0].Name)
	assert.Equal(t, "token123", cookies1[0].Value)
	assert.Equal(t, "__cf_bm", cookies1[1].Name)
	assert.Equal(t, "abc", cookies1[1].Value)

	// Second request: should return cached cookies even though server returned empty
	_, cookies2, err := fs.ResolveURLCtx(context.Background(), "https://example.com/page2")
	require.NoError(t, err)
	require.Len(t, cookies2, 2, "second request should return cached cookies when server returns empty")
	assert.Equal(t, "cf_clearance", cookies2[0].Name)
	assert.Equal(t, "token123", cookies2[0].Value)
	assert.Equal(t, "__cf_bm", cookies2[1].Name)
	assert.Equal(t, "abc", cookies2[1].Value)
}

func TestFlareSolverrCloseDestroysOwnedPersistentSession(t *testing.T) {
	var mu sync.Mutex
	var commands []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request flareSolverrRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
		mu.Lock()
		commands = append(commands, request.Cmd)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch request.Cmd {
		case "sessions.create":
			_, _ = w.Write([]byte(`{"status":"ok","session":"owned"}`))
		case "request.get":
			_, _ = w.Write([]byte(`{"status":"ok","solution":{"response":"ok"}}`))
		case "sessions.destroy":
			require.Equal(t, "owned", request.Session)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		default:
			t.Errorf("unexpected command %s", request.Cmd)
		}
	}))
	defer server.Close()
	fs, err := newFlareSolverr(&models.FlareSolverrConfig{URL: server.URL, Timeout: 1})
	require.NoError(t, err)
	_, _, err = fs.ResolveURLCtx(context.Background(), "https://example.com")
	require.NoError(t, err)
	require.NoError(t, fs.Close())
	require.NoError(t, fs.Close())
	mu.Lock()
	require.Equal(t, []string{"sessions.create", "request.get", "sessions.destroy"}, commands)
	mu.Unlock()
}

func TestFlareSolverrCloseOwnsOnlyCreatedSessions(t *testing.T) {
	var mu sync.Mutex
	var destroyed []string
	creates := 0
	failDestroy := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req flareSolverrRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch req.Cmd {
		case "sessions.create":
			creates++
			fmt.Fprintf(w, `{"status":"ok","session":"owned-%d"}`, creates)
		case "request.get":
			_, _ = w.Write([]byte(`{"status":"ok","solution":{"response":"ok"}}`))
		case "sessions.destroy":
			destroyed = append(destroyed, req.Session)
			if failDestroy {
				failDestroy = false
				w.WriteHeader(500)
				return
			}
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		default:
			t.Errorf("unexpected command %q", req.Cmd)
		}
	}))
	defer server.Close()
	fs, err := newFlareSolverr(&models.FlareSolverrConfig{URL: server.URL, Timeout: 1})
	require.NoError(t, err)
	first, err := fs.createSession(context.Background())
	require.NoError(t, err)
	require.Error(t, fs.destroySession(context.Background(), first))
	_, err = fs.createSession(context.Background())
	require.NoError(t, err)
	// Borrowed IDs must not become owned merely because they are used.
	_, _, err = fs.resolveURLWithSession(context.Background(), "https://example.com", "borrowed")
	require.NoError(t, err)
	require.NoError(t, fs.Close())
	mu.Lock()
	require.Equal(t, []string{"owned-1", "owned-1", "owned-2"}, destroyed)
	mu.Unlock()
	_, _, err = fs.ResolveURLCtx(context.Background(), "https://example.com")
	require.ErrorIs(t, err, errFlareSolverrClosed)
	require.Empty(t, fs.persistentSessionID)
	count := 0
	fs.sessions.Range(func(_, _ any) bool { count++; return true })
	require.Zero(t, count)
}

func TestFlareSolverrCloseWaitsForAdmittedRequest(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	var commands []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	defer server.Close()
	fs, err := newFlareSolverr(&models.FlareSolverrConfig{URL: server.URL, Timeout: 2})
	require.NoError(t, err)
	requested := make(chan error, 1)
	go func() { _, _, err := fs.ResolveURLCtx(context.Background(), "https://example.com"); requested <- err }()
	<-entered
	closed := make(chan error, 1)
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
	defer mu.Unlock()
	require.Equal(t, []string{"sessions.create", "request.get", "sessions.destroy"}, commands)
}

func TestFlareSolverrCloseBoundsCleanupAndRemembersFailure(t *testing.T) {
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
		require.Positive(t, time.Until(deadline))
		require.LessOrEqual(t, time.Until(deadline), flareSolverrCleanupTimeout)
		return nil, context.DeadlineExceeded
	}))
	err = fs.Close()
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Equal(t, err, fs.Close())
	require.Equal(t, 2, calls)
}

func TestFlareSolverrCloseRetriesFailedResetAndConcurrentClosers(t *testing.T) {
	var mu sync.Mutex
	creates := 0
	var destroyed []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req flareSolverrRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch req.Cmd {
		case "sessions.create":
			creates++
			fmt.Fprintf(w, `{"status":"ok","session":"owned-%d"}`, creates)
		case "request.get":
			if req.Session == "owned-1" {
				w.WriteHeader(500)
				return
			}
			_, _ = w.Write([]byte(`{"status":"ok","solution":{"response":"ok"}}`))
		case "sessions.destroy":
			destroyed = append(destroyed, req.Session)
			if len(destroyed) == 1 {
				w.WriteHeader(500)
				return
			}
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		default:
			t.Errorf("unexpected command %q", req.Cmd)
		}
	}))
	defer server.Close()
	fs, err := newFlareSolverr(&models.FlareSolverrConfig{URL: server.URL, Timeout: 1})
	require.NoError(t, err)
	_, _, err = fs.ResolveURLCtx(context.Background(), "https://example.com")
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
	defer mu.Unlock()
	require.Equal(t, 2, creates)
	require.Equal(t, []string{"owned-1", "owned-1", "owned-2"}, destroyed)
}

// This loopback fixture models TRAWL v1.9.0's HTTP envelope and optional-session
// validation, without starting TRAWL, a browser, or any target URL request.
// https://github.com/germondai/trawl/blob/c4210ea2b6a089ecf00a22f9e9b4f517b6b388ae/apps/api/src/validation.ts
func newFlareSolverrCompatFixture(t *testing.T, path string, createStatus int) (*httptest.Server, <-chan map[string]any) {
	t.Helper()
	requests := make(chan map[string]any, 16)
	validID := regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
				fmt.Fprint(w, `{"status":"error","message":"session ID must contain 1-128 letters, numbers, underscores or hyphens","solution":{}}`)
				return
			}
		}
		switch body["cmd"] {
		case "sessions.create":
			w.WriteHeader(createStatus)
			if createStatus != http.StatusOK {
				fmt.Fprint(w, `{"status":"error","message":"session creation unavailable"}`)
				return
			}
			fmt.Fprint(w, `{"status":"ok","message":"Session is ready.","startTimestamp":1,"endTimestamp":2,"version":"2.0.0","session":"fixture-session"}`)
		case "request.get":
			fmt.Fprint(w, `{"status":"ok","message":"","startTimestamp":1,"endTimestamp":2,"version":"2.0.0","solution":{"url":"http://fixture.invalid/page","status":200,"headers":{},"response":"<html>fixture</html>","cookies":[{"name":"demo","value":"1","domain":"fixture.invalid","path":"/","expires":123,"httpOnly":true,"secure":false}],"userAgent":"fixture"}}`)
		case "sessions.destroy":
			fmt.Fprint(w, `{"status":"ok","message":"The session has been removed.","version":"2.0.0"}`)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	return server, requests
}

func newFlareSolverrCompatClient(t *testing.T, endpoint string) *FlareSolverr {
	t.Helper()
	fs, err := newFlareSolverr(&models.FlareSolverrConfig{
		URL: endpoint, Enabled: true, Timeout: 2, SessionTTL: 300,
	})
	require.NoError(t, err)
	return fs
}

func TestFlareSolverr_TrawlSessionCompatibility(t *testing.T) {
	for _, path := range []string{"/v1", "/gateway/v1"} {
		t.Run(path, func(t *testing.T) {
			server, requests := newFlareSolverrCompatFixture(t, path, http.StatusOK)
			fs := newFlareSolverrCompatClient(t, server.URL+path)
			fs.requestProxy = &flareSolverrProxy{URL: "http://proxy.invalid:8080", Username: "fixture-user", Password: "fixture-password"}
			for i := 0; i < 2; i++ {
				html, cookies, err := fs.ResolveURLCtx(context.Background(), "http://fixture.invalid/page")
				require.NoError(t, err)
				assert.Equal(t, "<html>fixture</html>", html)
				require.Len(t, cookies, 1)
				assert.Equal(t, "demo", cookies[0].Name)
				assert.Equal(t, "1", cookies[0].Value)
			}
			require.NoError(t, fs.destroySession(context.Background(), "fixture-session"))
			require.Len(t, requests, 4)
			create := <-requests
			assert.Equal(t, "sessions.create", create["cmd"])
			assert.NotContains(t, create, "session", "empty session IDs must be omitted, not serialized as empty strings")
			assert.Equal(t, map[string]any{"url": "http://proxy.invalid:8080", "username": "fixture-user", "password": "fixture-password"}, create["proxy"])
			for i := 0; i < 2; i++ {
				request := <-requests
				assert.Equal(t, "request.get", request["cmd"])
				assert.Equal(t, "fixture-session", request["session"])
				assert.Equal(t, "http://fixture.invalid/page", request["url"])
				assert.Equal(t, float64(5), request["session_ttl_minutes"])
				assert.Equal(t, float64(2000), request["maxTimeout"])
				assert.Equal(t, create["proxy"], request["proxy"])
			}
			destroy := <-requests
			assert.Equal(t, "sessions.destroy", destroy["cmd"])
			assert.Equal(t, "fixture-session", destroy["session"])
			_, cached := fs.sessions.Load("fixture-session")
			assert.False(t, cached)
		})
	}
}

func TestFlareSolverr_TrawlOneOffFallback(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusTooManyRequests} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			server, requests := newFlareSolverrCompatFixture(t, "/v1", status)
			fs := newFlareSolverrCompatClient(t, server.URL+"/v1")
			html, _, err := fs.ResolveURLCtx(context.Background(), "http://fixture.invalid/page")
			require.NoError(t, err)
			assert.Equal(t, "<html>fixture</html>", html)
			require.Len(t, requests, 2)
			create := <-requests
			assert.Equal(t, "sessions.create", create["cmd"])
			assert.NotContains(t, create, "session")
			request := <-requests
			assert.Equal(t, "request.get", request["cmd"])
			assert.NotContains(t, request, "session")
			assert.NotContains(t, request, "session_ttl_minutes")
		})
	}
}

func TestFlareSolverr_SessionEnvelopeErrors(t *testing.T) {
	for _, tt := range []struct {
		name string
		body string
		want string
	}{
		{"empty_status", `{}`, "response did not confirm success"},
		{"empty_error_message", `{"status":"error"}`, "response did not confirm success"},
		{"missing_session_id", `{"status":"ok"}`, "successful response is missing a session ID"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, tt.body)
			}))
			defer server.Close()
			fs := newFlareSolverrCompatClient(t, server.URL)
			_, err := fs.createSession(context.Background())
			require.ErrorContains(t, err, tt.want)
			if tt.name != "missing_session_id" {
				err = fs.destroySession(context.Background(), "fixture-session")
				require.ErrorContains(t, err, "response did not confirm success")
			}
		})
	}
}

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
