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
	fn func(ctx context.Context, targetURL string) (string, []http.Cookie, error)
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
	assert.Nil(t, store.Snapshot())
	store.Store([]http.Cookie{{Name: "", Value: "skip"}})
	assert.Nil(t, store.Snapshot())

	store.Store([]http.Cookie{{Name: "cf_clearance", Value: "v1"}})
	store.Store([]http.Cookie{
		{Name: "cf_clearance", Value: "v2"},
		{Name: "over18", Value: "1"},
	})
	snap := store.Snapshot()
	require.Len(t, snap, 2)
	snap[0].Value = "mutated"

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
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
	assert.Equal(t, "v3", byName["cf_clearance"])
	assert.Equal(t, "1", byName["over18"])
}

func TestFetchSessionPage_ValidationAndRateLimit(t *testing.T) {
	sentinel := errors.New("bad url")
	_, err := FetchSessionPage(context.Background(), "http://example.com", SessionFetchOptions{
		DisplayName: "Test",
		ValidateURL: func(string) error { return sentinel },
	})
	assert.ErrorIs(t, err, sentinel)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	limiter := ratelimit.NewLimiter(time.Second)
	_, err = FetchSessionPage(ctx, "http://example.com", SessionFetchOptions{
		DisplayName: "Test",
		Limiter:     limiter,
	})
	assert.ErrorIs(t, err, context.Canceled)

	wrappedErr := errors.New("wrapped wait")
	ctx2, cancel2 := context.WithCancel(context.Background())
	cancel2()
	_, err = FetchSessionPage(ctx2, "http://example.com", SessionFetchOptions{
		DisplayName: "Test",
		Limiter:     limiter,
		WrapRateLimitError: func(error) error {
			return wrappedErr
		},
	})
	assert.ErrorIs(t, err, wrappedErr)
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
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html>ok</html>"))
		case 1:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(challengeHTML))
		case 2:
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("forbidden"))
		case 3:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(restrictedHTML))
		}
	}))
	defer srv.Close()

	blockedErr := errors.New("region blocked")
	checkBlocked := func(html string) error {
		if html == restrictedHTML {
			return blockedErr
		}
		return nil
	}

	var store CookieStore
	store.Store([]http.Cookie{{Name: "sid", Value: "abc"}})

	baseOpts := func() SessionFetchOptions {
		return SessionFetchOptions{
			DisplayName:  "Test",
			Client:       resty.New(),
			Cookies:      &store,
			RedactURL:    func(string) string { return "redacted-url" },
			CheckBlocked: checkBlocked,
		}
	}

	mode.Store(0)
	html, err := FetchSessionPage(context.Background(), srv.URL+"/ok", baseOpts())
	require.NoError(t, err)
	assert.Equal(t, "<html>ok</html>", html)
	assert.Contains(t, seenCookie.Load().(string), "sid=abc")

	mode.Store(3)
	_, err = FetchSessionPage(context.Background(), srv.URL+"/blocked", baseOpts())
	assert.ErrorIs(t, err, blockedErr)

	mode.Store(1)
	opts := baseOpts()
	opts.DirectOnly = true
	_, err = FetchSessionPage(context.Background(), srv.URL+"/direct-challenge", opts)
	se, ok := models.AsScraperError(err)
	require.True(t, ok)
	assert.Equal(t, models.ScraperErrorKindBlocked, se.Kind)

	mode.Store(3)
	opts = baseOpts()
	opts.DirectOnly = true
	_, err = FetchSessionPage(context.Background(), srv.URL+"/direct-blocked", opts)
	assert.ErrorIs(t, err, blockedErr)

	mode.Store(1)
	opts = baseOpts()
	opts.FlareSolverr = &stubFlareSolverr{
		fn: func(context.Context, string) (string, []http.Cookie, error) {
			return "<html>solved</html>", []http.Cookie{{Name: "cf", Value: "solved"}}, nil
		},
	}
	html, err = FetchSessionPage(context.Background(), srv.URL+"/solve", opts)
	require.NoError(t, err)
	assert.Equal(t, "<html>solved</html>", html)
	assert.Len(t, store.Snapshot(), 2)

	mode.Store(2)
	opts = baseOpts()
	opts.FlareSolverr = &stubFlareSolverr{
		fn: func(context.Context, string) (string, []http.Cookie, error) {
			return restrictedHTML, nil, nil
		},
	}
	_, err = FetchSessionPage(context.Background(), srv.URL+"/solve-blocked", opts)
	assert.ErrorIs(t, err, blockedErr)

	mode.Store(1)
	opts = baseOpts()
	opts.FlareSolverr = &stubFlareSolverr{
		fn: func(context.Context, string) (string, []http.Cookie, error) {
			return challengeHTML, nil, nil
		},
	}
	_, err = FetchSessionPage(context.Background(), srv.URL+"/solve-challenge", opts)
	se, ok = models.AsScraperError(err)
	require.True(t, ok)
	assert.Equal(t, models.ScraperErrorKindBlocked, se.Kind)

	ctx, cancel := context.WithCancel(context.Background())
	opts = baseOpts()
	opts.FlareSolverr = &stubFlareSolverr{
		fn: func(context.Context, string) (string, []http.Cookie, error) {
			cancel()
			return "", nil, errors.New("solver aborted")
		},
	}
	_, err = FetchSessionPage(ctx, srv.URL+"/solve-cancel", opts)
	assert.ErrorIs(t, err, context.Canceled)

	mode.Store(2)
	opts = baseOpts()
	opts.FlareSolverr = &stubFlareSolverr{
		fn: func(context.Context, string) (string, []http.Cookie, error) {
			return "", nil, errors.New("solver down")
		},
	}
	_, err = FetchSessionPage(context.Background(), srv.URL+"/solve-fallback", opts)
	se, ok = models.AsScraperError(err)
	require.True(t, ok)
	assert.Equal(t, http.StatusForbidden, se.StatusCode)
}

func TestClassifySessionResponse_ErrorsAndDirectSuccess(t *testing.T) {
	rawErr := errors.New("boom")
	_, err := ClassifySessionResponse(nil, rawErr, SessionFetchOptions{DisplayName: "Test"})
	assert.ErrorIs(t, err, rawErr)

	wrapped := errors.New("wrapped boom")
	_, err = ClassifySessionResponse(nil, rawErr, SessionFetchOptions{
		DisplayName: "Test",
		WrapDirectError: func(error) error {
			return wrapped
		},
	})
	assert.ErrorIs(t, err, wrapped)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<html>plain</html>"))
	}))
	defer srv.Close()

	resp, getErr := resty.New().R().Get(srv.URL)
	require.NoError(t, getErr)
	html, err := ClassifySessionResponse(resp, nil, SessionFetchOptions{DisplayName: "Test"})
	require.NoError(t, err)
	assert.Equal(t, "<html>plain</html>", html)
}
