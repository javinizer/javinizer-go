package scraperutil

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
)

type stubFlareSolverr struct {
	fn func(context.Context, string) (string, []http.Cookie, error)
}

func (s *stubFlareSolverr) ResolveURLCtx(ctx context.Context, targetURL string) (string, []http.Cookie, error) {
	return s.fn(ctx, targetURL)
}

func TestCookieStore_NilEmptyOverwriteAndConcurrent(t *testing.T) {
	var nilStore *CookieStore
	nilStore.Store([]http.Cookie{{Name: "a", Value: "1"}})
	assert.Nil(t, nilStore.Snapshot())

	var store CookieStore
	store.Store(nil)
	store.Store([]http.Cookie{{Name: "", Value: "skip"}})
	assert.Nil(t, store.Snapshot())

	store.Store([]http.Cookie{{Name: "cf_clearance", Value: "v1"}})
	store.Store([]http.Cookie{{Name: "cf_clearance", Value: "v2"}, {Name: "over18", Value: "1"}})
	snap := store.Snapshot()
	require.Len(t, snap, 2)
	snap[0].Value = "mutated"

	var wg sync.WaitGroup
	for range 6 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			store.Store([]http.Cookie{{Name: "cf_clearance", Value: "v3"}})
		}()
		go func() {
			defer wg.Done()
			_ = store.Snapshot()
		}()
	}
	wg.Wait()

	byName := make(map[string]string, 2)
	for _, c := range store.Snapshot() {
		byName[c.Name] = c.Value
	}
	assert.Equal(t, map[string]string{"cf_clearance": "v3", "over18": "1"}, byName)
}

func TestFetchSessionPage_ValidationRateLimitAndClassify(t *testing.T) {
	sentinel := errors.New("bad url")
	_, err := FetchSessionPage(context.Background(), "http://example.com", SessionFetchOptions{
		DisplayName: "Test", ValidateURL: func(string) error { return sentinel },
	})
	assert.ErrorIs(t, err, sentinel)

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	limiter := ratelimit.NewLimiter(time.Second)
	_, err = FetchSessionPage(canceled, "http://example.com", SessionFetchOptions{DisplayName: "Test", Limiter: limiter})
	assert.ErrorIs(t, err, context.Canceled)

	wrapped := errors.New("wrapped")
	_, err = FetchSessionPage(canceled, "http://example.com", SessionFetchOptions{
		DisplayName: "Test", Limiter: limiter, WrapRateLimitError: func(error) error { return wrapped },
	})
	assert.ErrorIs(t, err, wrapped)

	rawErr := errors.New("boom")
	_, err = ClassifySessionResponse(nil, rawErr, SessionFetchOptions{DisplayName: "Test"})
	assert.ErrorIs(t, err, rawErr)
	_, err = ClassifySessionResponse(nil, rawErr, SessionFetchOptions{
		DisplayName: "Test", WrapDirectError: func(error) error { return wrapped },
	})
	assert.ErrorIs(t, err, wrapped)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html>plain</html>"))
	}))
	defer srv.Close()
	resp, err := resty.New().R().Get(srv.URL)
	require.NoError(t, err)
	html, err := ClassifySessionResponse(resp, nil, SessionFetchOptions{DisplayName: "Test"})
	require.NoError(t, err)
	assert.Equal(t, "<html>plain</html>", html)
}

func TestFetchSessionPage_DirectAndEscalationPaths(t *testing.T) {
	const challengeHTML = `<html><title>Just a moment...</title><p>Enable JavaScript and cookies to continue</p></html>`
	const restrictedHTML = `<html><p>restricted region</p></html>`

	var mode atomic.Int32
	var seenCookie atomic.Value
	seenCookie.Store("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenCookie.Store(r.Header.Get("Cookie"))
		switch mode.Load() {
		case 0:
			_, _ = w.Write([]byte("<html>ok</html>"))
		case 1:
			_, _ = w.Write([]byte(challengeHTML))
		case 2:
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("forbidden"))
		case 3:
			_, _ = w.Write([]byte(restrictedHTML))
		}
	}))
	defer srv.Close()

	blockedErr := errors.New("region blocked")
	var store CookieStore
	store.Store([]http.Cookie{{Name: "sid", Value: "abc"}})
	baseOpts := func() SessionFetchOptions {
		return SessionFetchOptions{
			DisplayName: "Test", Client: resty.New(), Cookies: &store,
			RedactURL: func(string) string { return "redacted-url" },
			CheckBlocked: func(html string) error {
				if html == restrictedHTML {
					return blockedErr
				}
				return nil
			},
		}
	}

	mode.Store(0)
	html, err := FetchSessionPage(context.Background(), srv.URL+"/ok", baseOpts())
	require.NoError(t, err)
	assert.Equal(t, "<html>ok</html>", html)
	assert.Contains(t, seenCookie.Load().(string), "sid=abc")

	for _, tc := range []struct {
		mode       int32
		directOnly bool
		solver     func(context.Context, string) (string, []http.Cookie, error)
		wantHTML   string
		wantErr    error
		wantKind   models.ScraperErrorKind
		wantStatus int
	}{
		{3, false, nil, "", blockedErr, "", 0},
		{1, true, nil, "", nil, models.ScraperErrorKindBlocked, 0},
		{3, true, nil, "", blockedErr, "", 0},
		{1, false, func(context.Context, string) (string, []http.Cookie, error) {
			return "<html>solved</html>", []http.Cookie{{Name: "cf", Value: "solved"}}, nil
		}, "<html>solved</html>", nil, "", 0},
		{2, false, func(context.Context, string) (string, []http.Cookie, error) { return restrictedHTML, nil, nil }, "", blockedErr, "", 0},
		{1, false, func(context.Context, string) (string, []http.Cookie, error) { return challengeHTML, nil, nil }, "", nil, models.ScraperErrorKindBlocked, 0},
		{2, false, func(context.Context, string) (string, []http.Cookie, error) { return "", nil, errors.New("down") }, "", nil, "", http.StatusForbidden},
	} {
		mode.Store(tc.mode)
		opts := baseOpts()
		opts.DirectOnly = tc.directOnly
		if tc.solver != nil {
			opts.FlareSolverr = &stubFlareSolverr{fn: tc.solver}
		}
		got, err := FetchSessionPage(context.Background(), srv.URL+"/p", opts)
		switch {
		case tc.wantHTML != "":
			require.NoError(t, err)
			assert.Equal(t, tc.wantHTML, got)
		case tc.wantErr != nil:
			assert.ErrorIs(t, err, tc.wantErr)
		default:
			se, ok := models.AsScraperError(err)
			require.True(t, ok)
			if tc.wantKind != "" {
				assert.Equal(t, tc.wantKind, se.Kind)
			}
			if tc.wantStatus != 0 {
				assert.Equal(t, tc.wantStatus, se.StatusCode)
			}
		}
	}
	assert.Len(t, store.Snapshot(), 2)

	mode.Store(1)
	ctx, cancel := context.WithCancel(context.Background())
	opts := baseOpts()
	opts.FlareSolverr = &stubFlareSolverr{fn: func(context.Context, string) (string, []http.Cookie, error) {
		cancel()
		return "", nil, errors.New("aborted")
	}}
	_, err = FetchSessionPage(ctx, srv.URL+"/cancel", opts)
	assert.ErrorIs(t, err, context.Canceled)
}
