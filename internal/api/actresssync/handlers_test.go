package actresssync

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/actressnamesync"
	"github.com/javinizer/javinizer-go/internal/api/auth"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/token"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/database"
)

const (
	testReviewID  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testJobID     = "name-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	testSourceKey = "v1:r18dev:NDI"
	reviewBody    = `{"choices":[{"actress_id":7,"source_key":"v1:r18dev:NDI"}]}`
	confirmBody   = `{"review_id":"` + testReviewID + `","confirmed":true}`
	cancelBody    = `{"confirmed":true}`
)

func TestMain(m *testing.M) { gin.SetMode(gin.TestMode); os.Exit(m.Run()) }

func waitCh(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatal(msg)
	}
}

func TestRoutesDispatchBoundedInputs(t *testing.T) {
	for _, tc := range []struct {
		method, path, body, op string
		status, offset, limit  int
	}{
		{"GET", "/status", "", "status", 200, 0, 0},
		{"GET", "/sources", "", "sources", 200, 0, 50},
		{"GET", "/sources?q=%E5%90%8D%E5%89%8D&offset=2&limit=100", "", "sources", 200, 2, 100},
		{"GET", "/jobs", "", "jobs", 200, 0, 20},
		{"GET", "/jobs?cursor=" + testJobID + "&limit=32", "", "jobs", 200, 0, 32},
		{"GET", "/jobs/" + testJobID, "", "job", 200, 0, 0},
		{"GET", "/jobs/" + testJobID + "/tasks", "", "tasks", 200, 0, 50},
		{"GET", "/jobs/" + testJobID + "/tasks?offset=3&limit=100", "", "tasks", 200, 3, 100},
		{"POST", "/reviews", reviewBody, "review", 201, 0, 0},
		{"POST", "/jobs", confirmBody, "confirm", 202, 0, 0},
		{"POST", "/jobs/" + testJobID + "/cancel", cancelBody, "cancel", 200, 0, 0},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			f := newFixture(t)
			w := f.serve(newRequest(tc.method, tc.path, tc.body))
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
			calls := f.service.recorded()
			require.Len(t, calls, 1)
			require.Equal(t, tc.op, calls[0].method)
			require.Equal(t, tc.offset, calls[0].offset)
			require.Equal(t, tc.limit, calls[0].limit)
			switch tc.op {
			case "review":
				require.Equal(t, "token:token-alice", calls[0].principal)
				require.Equal(t, []database.ActressSyncChoice{{ActressID: 7, SourceKey: testSourceKey}}, calls[0].choices)
			case "confirm":
				require.Equal(t, "token:token-alice", calls[0].principal)
				require.True(t, calls[0].confirmed)
				require.Equal(t, testReviewID, calls[0].id)
			case "job", "tasks", "cancel":
				require.Equal(t, testJobID, calls[0].id)
			}
		})
	}
}

func TestReviewRequiresExactBoundedSelection(t *testing.T) {
	cases := map[string]string{
		"empty": "", "null": "null", "array": "[]", "no choices": "{}", "empty choices": `{"choices":[]}`,
		"unicode choices alias":   `{"choiceſ":[{"actress_id":7,"source_key":"key"}]}`,
		"unicode actress alias":   `{"choices":[{"actreſſ_id":7,"source_key":"key"}]}`,
		"uppercase choices alias": `{"CHOICES":[{"actress_id":7,"source_key":"key"}]}`,
		"null choices":            `{"choices":null}`, "zero actor": `{"choices":[{"actress_id":0,"source_key":"key"}]}`,
		"negative actor": `{"choices":[{"actress_id":-1,"source_key":"key"}]}`, "fraction actor": `{"choices":[{"actress_id":1.5,"source_key":"key"}]}`,
		"overflow actor": `{"choices":[{"actress_id":18446744073709551616,"source_key":"key"}]}`, "null actor": `{"choices":[{"actress_id":null,"source_key":"key"}]}`,
		"missing source": `{"choices":[{"actress_id":1}]}`, "null source": `{"choices":[{"actress_id":1,"source_key":null}]}`,
		"duplicate actor":  `{"choices":[{"actress_id":1,"source_key":"first"},{"actress_id":1,"source_key":"second"}]}`,
		"duplicate source": `{"choices":[{"actress_id":1,"source_key":"first"},{"actress_id":2,"source_key":"first"}]}`,
		"long source":      `{"choices":[{"actress_id":1,"source_key":"` + strings.Repeat("a", 513) + `"}]}`,
		"control source":   `{"choices":[{"actress_id":1,"source_key":"a\u0000b"}]}`,
		"dup top":          `{"choices":[],"choices":[{"actress_id":7,"source_key":"key"}]}`,
		"dup nested":       `{"choices":[{"actress_id":1,"actress_id":7,"source_key":"key"}]}`,
		"case dup":         `{"choices":[{"actress_id":1,"ACTRESS_ID":7,"source_key":"key"}]}`,
		"unknown nested":   `{"choices":[{"actress_id":7,"source_key":"key","after_name":"Injected"}]}`,
		"multi doc":        reviewBody + ` {}`, "invalid utf8": strings.Replace(reviewBody, "NDI", string([]byte{0xff}), 1),
		"too deep": `{"choices":` + strings.Repeat("[", 12) + `0` + strings.Repeat("]", 12) + `}`,
	}
	for _, field := range []string{"now", "max_age_seconds", "artifact_digest", "actor_token", "request_key", "principal", "owner", "lease_owner", "verified", "before_name", "after_name", "snapshot", "path"} {
		cases["client authority "+field] = strings.TrimSuffix(reviewBody, "}") + `,"` + field + `":"untrusted"}`
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			w := f.serve(newRequest("POST", "/reviews", body))
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.Empty(t, f.service.recorded())
		})
	}
	for _, count := range []int{500, 501} {
		t.Run(fmt.Sprintf("count %d", count), func(t *testing.T) {
			choices := make([]choiceRequest, count)
			for i := range choices {
				choices[i] = choiceRequest{ActressID: uint(i + 1), SourceKey: fmt.Sprintf("source-%d", i)}
			}
			data, err := json.Marshal(reviewRequest{Choices: choices})
			require.NoError(t, err)
			f := newFixture(t)
			w := f.serve(newRequest("POST", "/reviews", string(data)))
			if count == 500 {
				require.Equal(t, 201, w.Code, w.Body.String())
				require.Len(t, f.service.recorded()[0].choices, 500)
			} else {
				require.Equal(t, 400, w.Code)
				require.Empty(t, f.service.recorded())
			}
		})
	}
}

func TestWritesRequireExplicitConfirmation(t *testing.T) {
	for _, path := range []string{"/jobs", "/jobs/" + testJobID + "/cancel"} {
		bodies := []string{`{}`, `null`, `{"confirmed":false}`, `{"confirmed":null}`, `{"confirmed":"true"}`, `{"confirmed":1}`, `{"CONFIRMED":true}`, `{"confirmed":false,"Confirmed":true}`, `{"confirmed":true,"confirmed":false}`, `{"confirmed":true,"now":"2027-01-01"}`}
		if path == "/jobs" {
			bodies = append(bodies, `{"confirmed":true}`, `{"confirmed":true,"review_id":"not-issued"}`, `{"confirmed":true,"review_id":"`+strings.Repeat("A", 64)+`"}`)
		}
		for _, body := range bodies {
			t.Run(path+body, func(t *testing.T) {
				f := newFixture(t)
				w := f.serve(newRequest("POST", path, body))
				require.Equal(t, 400, w.Code, w.Body.String())
				require.Empty(t, f.service.recorded())
			})
		}
	}
}

func TestMalformedPaginationCannotReachService(t *testing.T) {
	for _, path := range []string{
		"/status?now=tomorrow", "/status?session=session-alice", "/sources?limit=0", "/sources?limit=101",
		"/sources?limit=-1", "/sources?offset=-1", "/sources?offset=01", "/sources?offset=%2B1",
		"/sources?offset=999999999999999999999999999999", "/sources?limit=10&limit=20", "/sources?offset=",
		"/sources?q=%FF", "/sources?q=%GG", "/sources?q=foo;offset=0", "/sources?q=" + strings.Repeat("a", 129),
		"/sources?q=" + strings.Repeat("a", maxQueryBytes), "/sources?path=/private/dump",
		"/jobs?limit=33", "/jobs?cursor=arbitrary", "/jobs?offset=1", "/jobs?cursor=" + strings.ToUpper(testJobID),
		"/jobs/not-a-job", "/jobs/name-../tasks", "/jobs/" + testJobID + "/tasks?limit=101", "/jobs/" + testJobID + "/tasks?offset=-1",
	} {
		t.Run(path[:min(len(path), 100)], func(t *testing.T) {
			f := newFixture(t)
			w := f.serve(newRequest("GET", path, ""))
			require.Equal(t, 400, w.Code, w.Body.String())
			require.Empty(t, f.service.recorded())
		})
	}
}

func TestErrorCategoriesNeverLeakUnderlyingDetails(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{actressnamesync.ErrInvalid, 400, "SYNC_INVALID_REQUEST"}, {actressnamesync.ErrDisabled, 503, "SYNC_DISABLED"},
		{actressnamesync.ErrUnavailable, 503, "SYNC_UNAVAILABLE"}, {actressnamesync.ErrStopping, 503, "SYNC_STOPPING"},
		{context.Canceled, 503, "SYNC_STOPPING"}, {context.DeadlineExceeded, 504, "SYNC_TIMEOUT"},
		{actressnamesync.ErrReviewExpired, 410, "SYNC_REVIEW_EXPIRED"}, {actressnamesync.ErrPrincipal, 403, "SYNC_REVIEW_PRINCIPAL"},
		{actressnamesync.ErrReviewCapacity, 429, "SYNC_CAPACITY"}, {database.ErrActressSyncQueueFull, 429, "SYNC_CAPACITY"},
		{database.ErrActressSyncProtected, 409, "SYNC_PROTECTED"}, {database.ErrActressSyncStale, 409, "SYNC_STALE"},
		{database.ErrActressSyncConflict, 409, "SYNC_CONFLICT"}, {database.ErrActressSyncLease, 409, "SYNC_CONFLICT"},
		{gorm.ErrRecordNotFound, 404, "SYNC_NOT_FOUND"}, {errors.New("secret raw error"), 500, "SYNC_INTERNAL"},
	} {
		t.Run(tc.code+tc.err.Error(), func(t *testing.T) {
			f := newFixture(t)
			f.service.err = fmt.Errorf("/private/artifact.sql actor-token-secret SELECT name FROM actors: %w", tc.err)
			w := f.serve(newRequest("POST", "/jobs", confirmBody))
			require.Equal(t, tc.status, w.Code)
			var payload contracts.ErrorResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &payload))
			require.Equal(t, tc.code, payload.Code)
			for _, secret := range []string{"/private/", "actor-token-secret", "SELECT", "secret raw error"} {
				require.NotContains(t, w.Body.String(), secret)
			}
			if tc.status == 429 {
				require.Equal(t, "5", w.Header().Get("Retry-After"))
			}
		})
	}
}

type shutdownAfterAdmission struct {
	*core.APIRuntime
	stopped chan struct{}
	cleanup func(func())
}

func (s *shutdownAfterAdmission) TrackServerTask() func() {
	done := s.APIRuntime.TrackServerTask()
	if done == nil {
		return nil
	}
	var once sync.Once
	onceDone := func() { once.Do(done) }
	s.cleanup(onceDone)
	go func() { s.Shutdown(); close(s.stopped) }()
	<-s.ServerCtx().Done()
	return onceDone
}

func TestShutdownBetweenAdmissionAndContextLinkSkipsService(t *testing.T) {
	f := newFixture(t)
	lifetime := &shutdownAfterAdmission{APIRuntime: f.runtime, stopped: make(chan struct{}), cleanup: t.Cleanup}
	f.handler.lifetime = lifetime
	resolved := false
	f.handler.service = func() syncService { resolved = true; return f.service }
	result, err := f.handler.call(context.Background(), func(context.Context, syncService) (any, error) {
		t.Fatal("operation must not run after admitted server shutdown")
		return nil, nil
	})
	require.Nil(t, result)
	require.ErrorIs(t, err, context.Canceled)
	require.False(t, resolved)
	waitCh(t, lifetime.stopped, "cancelled request did not release its shutdown join")
}

func TestShutdownCancelsAndJoinsAllServiceOperations(t *testing.T) {
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/sources/reload", "{}"}, {"GET", "/status", ""}, {"GET", "/sources", ""}, {"GET", "/jobs", ""},
		{"GET", "/jobs/" + testJobID, ""}, {"GET", "/jobs/" + testJobID + "/tasks", ""},
		{"POST", "/reviews", reviewBody}, {"POST", "/jobs", confirmBody}, {"POST", "/jobs/" + testJobID + "/cancel", cancelBody},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			f := newFixture(t)
			entered, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			t.Cleanup(unblock)
			f.service.hook = func(ctx context.Context, _ serviceCall) error {
				close(entered)
				<-ctx.Done()
				close(cancelled)
				<-release
				return ctx.Err()
			}
			response := make(chan *httptest.ResponseRecorder, 1)
			go func() { response <- f.serve(newRequest(tc.method, tc.path, tc.body)) }()
			waitCh(t, entered, "service was not entered")
			shutdown := make(chan struct{})
			go func() { f.runtime.Shutdown(); close(shutdown) }()
			waitCh(t, cancelled, "shutdown did not cancel the request")
			select {
			case <-shutdown:
				t.Fatal("shutdown returned before the database-bearing operation exited")
			default:
			}
			unblock()
			waitCh(t, shutdown, "shutdown did not join the request")
			select {
			case w := <-response:
				require.Equal(t, 503, w.Code, w.Body.String())
			case <-time.After(3 * time.Second):
				t.Fatal("request did not exit")
			}
		})
	}
}

func TestClientCancellationPropagatesWithoutStoppingServer(t *testing.T) {
	f := newFixture(t)
	entered := make(chan struct{})
	f.service.hook = func(ctx context.Context, _ serviceCall) error { close(entered); <-ctx.Done(); return ctx.Err() }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	response := make(chan *httptest.ResponseRecorder, 1)
	go func() { response <- f.serve(newRequest("GET", "/jobs", "").WithContext(ctx)) }()
	waitCh(t, entered, "request did not start")
	cancel()
	select {
	case w := <-response:
		require.Equal(t, 503, w.Code)
	case <-time.After(3 * time.Second):
		t.Fatal("request did not observe cancellation")
	}
	require.NoError(t, f.runtime.ServerCtx().Err())
}

func TestShutdownRejectsLateServiceAcquisition(t *testing.T) {
	f := newFixture(t)
	f.runtime.Shutdown()
	acquired := false
	f.handler.service = func() syncService { acquired = true; return f.service }
	require.Equal(t, 503, f.serve(newRequest("POST", "/jobs", confirmBody)).Code)
	require.False(t, acquired)
	require.Empty(t, f.service.recorded())
}

type blockedWriter struct {
	*httptest.ResponseRecorder
	entered chan struct{}
	release <-chan struct{}
}

func (w *blockedWriter) Write(data []byte) (int, error) {
	close(w.entered)
	<-w.release
	return w.ResponseRecorder.Write(data)
}

func TestBlockedResponseWriteCannotPinDatabaseShutdown(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{{"success", nil}, {"error", context.DeadlineExceeded}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.service.err = tc.err
			release := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			t.Cleanup(unblock)
			writer := &blockedWriter{ResponseRecorder: httptest.NewRecorder(), entered: make(chan struct{}), release: release}
			response := make(chan struct{})
			go func() { f.router.ServeHTTP(writer, newRequest("GET", "/status", "")); close(response) }()
			waitCh(t, writer.entered, "response write did not start")
			shutdown := make(chan struct{})
			go func() { f.runtime.Shutdown(); close(shutdown) }()
			waitCh(t, shutdown, "a blocked response write pinned the database join")
			select {
			case <-response:
				t.Fatal("writer fixture was not blocked")
			default:
			}
			require.Len(t, f.service.recorded(), 1)
			unblock()
			waitCh(t, response, "response did not exit")
		})
	}
}

func TestReloadHasNoCallerArtifactAuthority(t *testing.T) {
	for _, body := range []string{"", "{}", " \n {} \t"} {
		f := newFixture(t)
		w := f.serve(newRequest("POST", "/sources/reload", body))
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
		require.Equal(t, []serviceCall{{method: "reload"}}, f.service.recorded())
	}
	for _, body := range []string{
		`null`, `[]`, `{} {}`, `{"path":"/tmp"}`, `{"url":"https://example.com"}`, `{"now":"2026-01-01"}`,
		`{"artifact_digest":"` + testReviewID + `"}`, `{"snapshot":{}}`, `{"confirmed":true}`,
		`{"choices":[]}`, `{"path":"a","path":"b"}`, string([]byte{0xff}),
	} {
		t.Run(body, func(t *testing.T) {
			f := newFixture(t)
			require.Equal(t, 400, f.serve(newRequest("POST", "/sources/reload", body)).Code)
			require.Empty(t, f.service.recorded())
		})
	}
	for _, q := range []string{"path=/tmp", "artifact_digest=" + testReviewID, "q=test", "now=1"} {
		f := newFixture(t)
		require.Equal(t, 400, f.serve(newRequest("POST", "/sources/reload?"+q, "{}")).Code)
		require.Empty(t, f.service.recorded())
	}
	f := newFixture(t)
	require.Equal(t, 413, f.serve(newRequest("POST", "/sources/reload", strings.Repeat(" ", maxBodyBytes+1))).Code)
	require.Empty(t, f.service.recorded())
}

func TestReloadRequiresAuthenticationIntentOriginAndWriteRateLimit(t *testing.T) {
	for _, tc := range []struct {
		name   string
		modify func(*http.Request)
		status int
	}{
		{"authentication", func(r *http.Request) { r.Header.Del("Authorization") }, 401},
		{"intent", func(r *http.Request) { r.Header.Del(intentHeader) }, 403},
		{"origin", func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }, 403},
		{"content type", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 415},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			r := newRequest("POST", "/sources/reload", "{}")
			tc.modify(r)
			require.Equal(t, tc.status, f.serve(r).Code)
			require.Empty(t, f.service.recorded())
		})
	}
	f := newFixture(t, func(c *gin.Context) { c.AbortWithStatus(429) })
	require.Equal(t, 429, f.serve(newRequest("POST", "/sources/reload", "{}")).Code)
	require.Empty(t, f.service.recorded())
}

func TestReloadSafeErrorCategories(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{actressnamesync.ErrReloadBusy, 429, "SYNC_RELOAD_BUSY"},
		{actressnamesync.ErrReloadFailed, 503, "SYNC_RELOAD_FAILED"},
		{actressnamesync.ErrStaleGeneration, 409, "SYNC_STALE_GENERATION"},
	} {
		f := newFixture(t)
		f.service.err = fmt.Errorf("/private/artifact.json: %w", tc.err)
		w := f.serve(newRequest("POST", "/sources/reload", "{}"))
		require.Equal(t, tc.status, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), tc.code)
		require.NotContains(t, w.Body.String(), "/private/")
	}
}

type failedRequestBody struct{}

func (failedRequestBody) Read([]byte) (int, error) { return 0, errors.New("interrupted body") }
func (failedRequestBody) Close() error             { return nil }

func TestMalformedRequestBoundariesNeverInvokeService(t *testing.T) {
	for _, tc := range []struct{ name, method, path, body string }{
		{"job_query", "GET", "/jobs/" + testJobID + "?unknown=1", ""},
		{"tasks_query", "GET", "/jobs/" + testJobID + "/tasks?offset=%zz", ""},
		{"review_query", "POST", "/reviews?unknown=1", reviewBody},
		{"confirm_query", "POST", "/jobs?unknown=1", confirmBody},
		{"cancel_query", "POST", "/jobs/" + testJobID + "/cancel?unknown=1", cancelBody},
		{"missing_value", "POST", "/reviews", `{"choices":`},
		{"broken_object_key", "POST", "/reviews", `{"choices":[],"`},
		{"broken_array_value", "POST", "/reviews", `{"choices":[`},
		{"excessive_depth", "POST", "/reviews", `{"choices":` + strings.Repeat("[", 9) + strings.Repeat("]", 9) + `}`},
		{"bad_object_separator", "POST", "/reviews", `{"choices":[] "confirmed":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			require.Equal(t, 400, f.serve(newRequest(tc.method, tc.path, tc.body)).Code)
			require.Empty(t, f.service.recorded())
		})
	}
	f := newFixture(t)
	r := newRequest("POST", "/reviews", reviewBody)
	r.Body = io.NopCloser(failedRequestBody{})
	require.Equal(t, 400, f.serve(r).Code)
	require.Empty(t, f.service.recorded())

	dec := json.NewDecoder(strings.NewReader(`{}`))
	tok, err := dec.Token()
	require.NoError(t, err)
	require.Equal(t, json.Delim('{'), tok)
	require.ErrorIs(t, uniqueJSONKeys(dec, 0), errJSONShape)
}

func TestSecurityAuthAndPrincipal(t *testing.T) {
	t.Run("every route requires auth", func(t *testing.T) {
		for _, tc := range []struct{ method, path, body string }{
			{"GET", "/status", ""}, {"GET", "/sources", ""}, {"GET", "/jobs", ""}, {"GET", "/jobs/" + testJobID, ""},
			{"GET", "/jobs/" + testJobID + "/tasks", ""}, {"POST", "/reviews", reviewBody}, {"POST", "/jobs", confirmBody},
			{"POST", "/jobs/" + testJobID + "/cancel", cancelBody},
		} {
			f := newFixture(t)
			r := newRequest(tc.method, tc.path, tc.body)
			r.Header.Del("Authorization")
			require.Equal(t, 401, f.serve(r).Code)
			require.Empty(t, f.service.recorded())
		}
	})
	t.Run("principal from verified auth only", func(t *testing.T) {
		for _, tc := range []struct{ name, authz, cookie, hdr, want string }{
			{"bearer", "Bearer " + token.TokenPrefix + "alice", "", "", "token:token-alice"},
			{"second token", "bEaReR " + token.TokenPrefix + "bob", "", "", "token:token-bob"},
			{"cookie", "", "session-alice", "", "session:alice"},
			{"rotated session", "", "session-alice-rotated", "", "session:alice"},
			{"session header", "", "", "session-bob", "session:bob"},
			{"cookie precedence", "", "session-alice", "session-bob", "session:alice"},
			{"token precedence", "Bearer " + token.TokenPrefix + "bob", "session-alice", "session-alice", "token:token-bob"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newFixture(t)
				r := newRequest("POST", "/reviews", reviewBody)
				r.Header.Set("Authorization", tc.authz)
				if tc.cookie != "" {
					r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: tc.cookie})
				}
				if tc.hdr != "" {
					r.Header.Set("X-Session-ID", tc.hdr)
				}
				r.Header.Set("X-Principal", "session:attacker")
				r.Header.Set("token_id", "attacker")
				r.Header.Set("auth_username", "attacker")
				require.Equal(t, 201, f.serve(r).Code)
				require.Equal(t, tc.want, f.service.recorded()[0].principal)
			})
		}
	})
	t.Run("query session and invalid bearer rejected", func(t *testing.T) {
		for _, tc := range []struct{ name, path, authz, cookie, hdr string }{
			{"query session", "/reviews?session=session-alice", "", "", ""},
			{"query session read", "/status?session=session-alice", "", "", ""},
			{"invalid bearer with cookie", "/reviews", "Bearer invalid", "session-alice", ""},
			{"revoked bearer with cookie", "/reviews", "Bearer " + token.TokenPrefix + "revoked", "session-alice", ""},
			{"invalid cookie with valid header", "/reviews", "", "invalid", "session-alice"},
			{"invalid header with valid query", "/reviews?session=session-alice", "", "", "invalid"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newFixture(t)
				method := "POST"
				if strings.HasPrefix(tc.path, "/status") {
					method = "GET"
				}
				r := newRequest(method, tc.path, reviewBody)
				r.Header.Set("Authorization", tc.authz)
				if tc.cookie != "" {
					r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: tc.cookie})
				}
				if tc.hdr != "" {
					r.Header.Set("X-Session-ID", tc.hdr)
				}
				require.Equal(t, 401, f.serve(r).Code)
				require.Empty(t, f.service.recorded())
			})
		}
	})
	t.Run("incomplete auth context fails closed", func(t *testing.T) {
		for _, tc := range []struct{ method, username, tokenID string }{
			{"", "alice", ""}, {"token", "api_token", ""}, {"session", "", ""}, {"unrecognized", "alice", "token-alice"},
		} {
			f := newFixture(t)
			router := gin.New()
			g := router.Group("/api/v1", func(c *gin.Context) {
				c.Set("auth_method", tc.method)
				c.Set("auth_username", tc.username)
				c.Set("token_id", tc.tokenID)
			})
			f.handler.register(g, g)
			r := newRequest("POST", "/reviews", reviewBody)
			r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "session-alice"})
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			require.Equal(t, 401, w.Code)
			require.Empty(t, f.service.recorded())
		}
	})
	t.Run("confirmation cannot borrow another principal", func(t *testing.T) {
		f := newFixture(t)
		var reviewedBy string
		f.service.hook = func(_ context.Context, call serviceCall) error {
			if call.method == "review" {
				reviewedBy = call.principal
			}
			if call.method == "confirm" && call.principal != reviewedBy {
				return actressnamesync.ErrPrincipal
			}
			return nil
		}
		require.Equal(t, 201, f.serve(newRequest("POST", "/reviews", reviewBody)).Code)
		r := newRequest("POST", "/jobs", confirmBody)
		r.Header.Set("Authorization", "Bearer "+token.TokenPrefix+"bob")
		require.Equal(t, 403, f.serve(r).Code)
		r = newRequest("POST", "/jobs", confirmBody)
		r.Header.Del("Authorization")
		r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "session-alice"})
		require.Equal(t, 403, f.serve(r).Code)
		require.Equal(t, 202, f.serve(newRequest("POST", "/jobs", confirmBody)).Code)
	})
}

func TestWriteIntentAndOriginEnforcedOnEveryWrite(t *testing.T) {
	attacks := []struct {
		name   string
		mutate func(*http.Request)
		status int
	}{
		{"missing intent", func(r *http.Request) { r.Header.Del(intentHeader) }, 403},
		{"xhr intent", func(r *http.Request) { r.Header.Set(intentHeader, "XMLHttpRequest") }, 403},
		{"dup intent", func(r *http.Request) { r.Header.Add(intentHeader, intentValue) }, 403},
		{"foreign origin", func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }, 403},
		{"null origin", func(r *http.Request) { r.Header.Set("Origin", "null") }, 403},
		{"wildcard origin", func(r *http.Request) { r.Header.Set("Origin", "https://arbitrary.example") }, 403},
		{"multi origin", func(r *http.Request) {
			r.Header.Add("Origin", "http://api.example")
			r.Header.Add("Origin", "https://evil.example")
		}, 403},
		{"origin user info", func(r *http.Request) { r.Header.Set("Origin", "http://evil@api.example") }, 403},
		{"origin path", func(r *http.Request) { r.Header.Set("Origin", "http://api.example/") }, 403},
		{"origin query", func(r *http.Request) { r.Header.Set("Origin", "http://api.example?secret=x") }, 403},
		{"origin fragment", func(r *http.Request) { r.Header.Set("Origin", "http://api.example#") }, 403},
		{"origin invalid port", func(r *http.Request) { r.Header.Set("Origin", "http://api.example:bad") }, 403},
		{"origin prefix spoof", func(r *http.Request) { r.Header.Set("Origin", "http://api.example.evil") }, 403},
		{"different scheme", func(r *http.Request) { r.Header.Set("Origin", "https://api.example") }, 403},
		{"forwarded proto", func(r *http.Request) {
			r.Header.Set("Origin", "https://api.example")
			r.Header.Set("X-Forwarded-Proto", "https")
		}, 403},
		{"forwarded host", func(r *http.Request) {
			r.Header.Set("Origin", "https://evil.example")
			r.Header.Set("X-Forwarded-Host", "evil.example")
			r.Header.Set("X-Forwarded-Proto", "https")
		}, 403},
		{"cross-site fetch", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }, 403},
		{"missing type", func(r *http.Request) { r.Header.Del("Content-Type") }, 415},
		{"simple text", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 415},
		{"form", func(r *http.Request) { r.Header.Set("Content-Type", "application/x-www-form-urlencoded") }, 415},
		{"multipart", func(r *http.Request) { r.Header.Set("Content-Type", "multipart/form-data; boundary=abc") }, 415},
	}
	for _, tc := range []struct{ path, body string }{{"/reviews", reviewBody}, {"/jobs", confirmBody}, {"/jobs/" + testJobID + "/cancel", cancelBody}} {
		for _, a := range attacks {
			t.Run(tc.path+a.name, func(t *testing.T) {
				f := newFixture(t)
				r := newRequest("POST", tc.path, tc.body)
				r.Header.Del("Authorization")
				r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "session-alice"})
				a.mutate(r)
				require.Equal(t, a.status, f.serve(r).Code)
				require.Empty(t, f.service.recorded())
			})
		}
	}
	for _, tc := range []struct {
		name, origin string
		tls          bool
	}{
		{"cli", "", false}, {"same", "http://api.example", false}, {"same default port", "http://api.example:80", false},
		{"tls same", "https://api.example", true}, {"tls default port", "https://api.example:443", true},
		{"configured cross origin", "https://trusted.example", false}, {"configured desktop", "wails://wails.localhost", false},
	} {
		t.Run("allowed/"+tc.name, func(t *testing.T) {
			f := newFixture(t)
			r := newRequest("POST", "/reviews", reviewBody)
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if tc.tls {
				r.TLS = &tls.ConnectionState{}
			}
			r.Header.Set("Content-Type", "application/json; charset=utf-8")
			require.Equal(t, 201, f.serve(r).Code)
		})
	}
}

func TestRegisterRoutesNilRuntimeAndMissingServiceFailClosed(t *testing.T) {
	for _, nilRT := range []bool{true, false} {
		router := gin.New()
		deps := &core.APIDeps{Auth: authStub{}}
		authRT := core.NewAPIRuntime(deps)
		t.Cleanup(authRT.Shutdown)
		g := router.Group("/api/v1", auth.RequireTokenOrSession(authRT))
		var rt *core.APIRuntime
		if !nilRT {
			rt = core.NewAPIRuntime(deps)
			t.Cleanup(rt.Shutdown)
		}
		RegisterRoutes(g, g, rt)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, newRequest("GET", "/status", ""))
		require.Equal(t, 503, w.Code, w.Body.String())
	}
}

type authStub struct{ commandutil.AuthProvider }

func (authStub) IsInitialized() bool { return true }
func (authStub) AuthenticateSession(id string) (string, error) {
	switch id {
	case "session-alice", "session-alice-rotated":
		return "alice", nil
	case "session-bob":
		return "bob", nil
	default:
		return "", auth.ErrInvalidSession
	}
}
func (authStub) ValidateToken(_ context.Context, hash string) (string, error) {
	switch hash {
	case token.HashToken(token.TokenPrefix + "alice"):
		return "token-alice", nil
	case token.HashToken(token.TokenPrefix + "bob"):
		return "token-bob", nil
	default:
		return "", errors.New("bad credential")
	}
}
func (authStub) UpdateTokenLastUsed(context.Context, string) error { return nil }

type serviceCall struct {
	method, principal, id, query, digest string
	offset, limit                        int
	choices                              []database.ActressSyncChoice
	confirmed                            bool
}

type serviceStub struct {
	mu    sync.Mutex
	calls []serviceCall
	err   error
	hook  func(context.Context, serviceCall) error
}

func (s *serviceStub) called(ctx context.Context, call serviceCall) error {
	s.mu.Lock()
	s.calls = append(s.calls, call)
	s.mu.Unlock()
	if s.hook != nil {
		return s.hook(ctx, call)
	}
	return s.err
}
func (s *serviceStub) recorded() []serviceCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]serviceCall(nil), s.calls...)
}
func (s *serviceStub) Info(ctx context.Context) (actressnamesync.SourceInfo, error) {
	return actressnamesync.SourceInfo{Enabled: true, Available: true}, s.called(ctx, serviceCall{method: "status"})
}
func (s *serviceStub) Reload(ctx context.Context) (actressnamesync.SourceInfo, error) {
	return actressnamesync.SourceInfo{Enabled: true, Available: true}, s.called(ctx, serviceCall{method: "reload"})
}
func (s *serviceStub) SourcesAt(ctx context.Context, q string, off, lim int, d string) (*actressnamesync.SourcePage, error) {
	return &actressnamesync.SourcePage{Items: []actressnamesync.SourceChoice{{SourceKey: testSourceKey, JapaneseName: "名前"}}},
		s.called(ctx, serviceCall{method: "sources", query: q, offset: off, limit: lim, digest: d})
}
func (s *serviceStub) ReviewAt(ctx context.Context, p string, ch []database.ActressSyncChoice, d string) (*actressnamesync.Review, error) {
	return &actressnamesync.Review{ReviewID: testReviewID}, s.called(ctx, serviceCall{method: "review", principal: p, choices: ch, digest: d})
}
func (s *serviceStub) Confirm(ctx context.Context, p, id string, ok bool) (*actressnamesync.JobView, error) {
	return &actressnamesync.JobView{ID: testJobID}, s.called(ctx, serviceCall{method: "confirm", principal: p, id: id, confirmed: ok})
}
func (s *serviceStub) Job(ctx context.Context, id string) (*actressnamesync.JobView, error) {
	return &actressnamesync.JobView{ID: id}, s.called(ctx, serviceCall{method: "job", id: id})
}
func (s *serviceStub) Tasks(ctx context.Context, id string, off, lim int) (*actressnamesync.TaskPage, error) {
	return &actressnamesync.TaskPage{Items: []actressnamesync.TaskView{{ActressID: 7, Status: "applied"}}},
		s.called(ctx, serviceCall{method: "tasks", id: id, offset: off, limit: lim})
}
func (s *serviceStub) ListJobs(ctx context.Context, cur string, lim int) (*actressnamesync.JobPage, error) {
	return &actressnamesync.JobPage{Items: []actressnamesync.JobView{{ID: testJobID}}}, s.called(ctx, serviceCall{method: "jobs", id: cur, limit: lim})
}
func (s *serviceStub) Cancel(ctx context.Context, id string) (*actressnamesync.JobView, error) {
	return &actressnamesync.JobView{ID: id, Cancelled: true}, s.called(ctx, serviceCall{method: "cancel", id: id})
}

type fixture struct {
	router  *gin.Engine
	runtime *core.APIRuntime
	service *serviceStub
	handler *handler
}

func newFixture(t *testing.T, writeMW ...gin.HandlerFunc) *fixture {
	t.Helper()
	rt := core.NewAPIRuntime(&core.APIDeps{Auth: authStub{}})
	t.Cleanup(rt.Shutdown)
	svc := &serviceStub{}
	h := &handler{service: func() syncService { return svc }, lifetime: rt, origins: func() []string { return []string{"https://trusted.example", "*", "null", "wails://wails.localhost"} }}
	router := gin.New()
	protected := router.Group("/api/v1", auth.RequireTokenOrSession(rt))
	h.register(protected, protected.Group("", writeMW...))
	return &fixture{router: router, runtime: rt, service: svc, handler: h}
}

func newRequest(method, path, body string) *http.Request {
	r := httptest.NewRequest(method, "http://api.example/api/v1"+routePrefix+path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token.TokenPrefix+"alice")
	if method == http.MethodPost {
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(intentHeader, intentValue)
	}
	return r
}

func (f *fixture) serve(r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, r)
	return w
}
