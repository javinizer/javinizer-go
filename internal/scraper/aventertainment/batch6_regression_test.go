package aventertainment

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type batch6AVERT func(*http.Request) (*http.Response, error)

func (f batch6AVERT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBatch6_GetURLCtxPropagatesErrorsAndAborts(t *testing.T) {
	t.Run("cancelled context before search", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), BaseURL: "https://ave.local", RateLimiter: ratelimit.NewLimiter(0)}, language: "en"}
		_, err := s.GetURL(ctx, "STARS-123")
		require.ErrorIs(t, err, context.Canceled)
	})

	for _, status := range []int{http.StatusForbidden, http.StatusUnavailableForLegalReasons, http.StatusTooManyRequests} {
		t.Run("search "+http.StatusText(status), func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(status)
			}))
			defer srv.Close()

			s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), BaseURL: srv.URL, RateLimiter: ratelimit.NewLimiter(0)}, language: "en"}
			_, err := s.GetURL(context.Background(), "STARS-123")
			require.Error(t, err)
			se, ok := models.AsScraperError(err)
			require.True(t, ok)
			assert.Equal(t, status, se.StatusCode)
			assert.Equal(t, int32(1), hits.Load())
		})
	}

	t.Run("search cloudflare challenge aborts", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<html><title>Just a moment...</title><body>Checking your browser before accessing</body></html>`))
		}))
		defer srv.Close()

		s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), BaseURL: srv.URL, RateLimiter: ratelimit.NewLimiter(0)}, language: "en"}
		_, err := s.GetURL(context.Background(), "STARS-123")
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, models.ScraperErrorKindBlocked, se.Kind)
		assert.Equal(t, int32(1), hits.Load())
	})

	t.Run("search 503 surfaced instead of NotFound", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), BaseURL: srv.URL, RateLimiter: ratelimit.NewLimiter(0)}, language: "en"}
		_, err := s.GetURL(context.Background(), "STARS-123")
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, http.StatusServiceUnavailable, se.StatusCode)
	})

	t.Run("search transport and deadline errors", func(t *testing.T) {
		s := &scraper{
			BaseScraper: scraperutil.BaseScraper{
				Client: resty.New().SetRetryCount(0).SetTransport(batch6AVERT(func(*http.Request) (*http.Response, error) {
					return nil, errors.New("network unreachable")
				})),
				BaseURL:     "https://ave.local",
				RateLimiter: ratelimit.NewLimiter(0),
			},
			language: "en",
		}
		_, err := s.GetURL(context.Background(), "STARS-123")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "network unreachable")

		sDeadline := &scraper{
			BaseScraper: scraperutil.BaseScraper{
				Client: resty.New().SetRetryCount(0).SetTransport(batch6AVERT(func(*http.Request) (*http.Response, error) {
					return nil, context.DeadlineExceeded
				})),
				BaseURL:     "https://ave.local",
				RateLimiter: ratelimit.NewLimiter(0),
			},
			language: "en",
		}
		_, err = sDeadline.GetURL(context.Background(), "STARS-123")
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("candidate inspection aborts on 403 and ctx cancel and surfaces 503", func(t *testing.T) {
		for _, mode := range []string{"403", "503", "cancel"} {
			t.Run(mode, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				var detailHits atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.Contains(r.URL.Path, "/ppv/search") {
						w.WriteHeader(http.StatusOK)
						_, _ = w.Write([]byte(`<a href="/ppv/detail/1001">item1</a><a href="/ppv/detail/1002">item2</a>`))
						return
					}
					hit := detailHits.Add(1)
					if mode == "cancel" && hit == 1 {
						w.WriteHeader(http.StatusOK)
						_, _ = w.Write([]byte(`<html><body>Other product</body></html>`))
						cancel()
						return
					}
					if mode == "403" {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					w.WriteHeader(http.StatusServiceUnavailable)
				}))
				defer srv.Close()

				s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), BaseURL: srv.URL, RateLimiter: ratelimit.NewLimiter(0)}, language: "en"}
				_, err := s.GetURL(ctx, "STARS-123")
				require.Error(t, err)
				switch mode {
				case "403":
					se, ok := models.AsScraperError(err)
					require.True(t, ok)
					assert.Equal(t, http.StatusForbidden, se.StatusCode)
					assert.Equal(t, int32(1), detailHits.Load())
				case "503":
					se, ok := models.AsScraperError(err)
					require.True(t, ok)
					assert.Equal(t, http.StatusServiceUnavailable, se.StatusCode)
				case "cancel":
					assert.ErrorIs(t, err, context.Canceled)
					assert.Equal(t, int32(1), detailHits.Load())
				}
			})
		}
	})
}

type cancelOnCloseBody struct {
	io.ReadCloser
	onClose func()
}

func (b *cancelOnCloseBody) Close() error {
	err := b.ReadCloser.Close()
	if b.onClose != nil {
		b.onClose()
	}
	return err
}

func TestBatch6_GetURLCtxCancelBetweenCandidates(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var detailHits atomic.Int32
	client := resty.New().SetRetryCount(0).SetTransport(batch6AVERT(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/ppv/search") {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/html"}},
				Body:       io.NopCloser(strings.NewReader(`<a href="/ppv/detail/1001">item1</a><a href="/ppv/detail/1002">item2</a>`)),
				Request:    r,
			}, nil
		}
		detailHits.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/html"}},
			Body: &cancelOnCloseBody{
				ReadCloser: io.NopCloser(strings.NewReader(`<html><body>Other product</body></html>`)),
				onClose:    cancel,
			},
			Request: r,
		}, nil
	}))
	s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: client, BaseURL: "https://ave.local", RateLimiter: ratelimit.NewLimiter(0)}, language: "en"}
	_, err := s.GetURL(ctx, "STARS-123")
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, int32(1), detailHits.Load())
}

func TestBatch6_ParseDateSingleDigitUSFormat(t *testing.T) {
	got := parseDate("3/5/2024")
	require.NotNil(t, got)
	assert.Equal(t, time.Date(2024, 3, 5, 0, 0, 0, 0, time.UTC), *got)
}

func TestBatch6_ExtractIDPreservesSTARSAndDLDSS(t *testing.T) {
	assert.Equal(t, "STARS-123", extractID("STARS-123"))
	assert.Equal(t, "DLDSS-123", extractID("DLDSS-123"))
	assert.Equal(t, "IPX-123", extractID("dl-IPX-123"))
	assert.Equal(t, "SSIS-001", extractID("st_SSIS-001"))
}
