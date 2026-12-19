package dlgetchu

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type batch6DLGetchuRT func(*http.Request) (*http.Response, error)

func (f batch6DLGetchuRT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBatch6_GetURLCtxPropagatesErrorsAndAborts(t *testing.T) {
	t.Run("cancelled context before direct check", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), BaseURL: "http://dl.getchu.local", RateLimiter: ratelimit.NewLimiter(0)}}
		_, err := s.GetURL(ctx, "12345")
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("cancelled context before search loop", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), BaseURL: "http://dl.getchu.local", RateLimiter: ratelimit.NewLimiter(0)}}
		_, err := s.GetURL(ctx, "non-numeric")
		require.ErrorIs(t, err, context.Canceled)
	})

	for _, status := range []int{http.StatusForbidden, http.StatusUnavailableForLegalReasons, http.StatusTooManyRequests} {
		t.Run("direct "+http.StatusText(status), func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(status)
			}))
			defer srv.Close()

			s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), BaseURL: srv.URL, RateLimiter: ratelimit.NewLimiter(0)}}
			_, err := s.GetURL(context.Background(), "12345")
			require.Error(t, err)
			se, ok := models.AsScraperError(err)
			require.True(t, ok)
			assert.Equal(t, status, se.StatusCode)
			assert.Equal(t, int32(1), hits.Load())
		})

		t.Run("search "+http.StatusText(status), func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(status)
			}))
			defer srv.Close()

			s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), BaseURL: srv.URL, RateLimiter: ratelimit.NewLimiter(0)}}
			_, err := s.GetURL(context.Background(), "non-numeric")
			require.Error(t, err)
			se, ok := models.AsScraperError(err)
			require.True(t, ok)
			assert.Equal(t, status, se.StatusCode)
			assert.Equal(t, int32(1), hits.Load())
		})
	}

	t.Run("cloudflare challenge aborts immediately", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<html><title>Just a moment...</title><body>Checking your browser before accessing</body></html>`))
		}))
		defer srv.Close()

		s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), BaseURL: srv.URL, RateLimiter: ratelimit.NewLimiter(0)}}
		_, err := s.GetURL(context.Background(), "12345")
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, models.ScraperErrorKindBlocked, se.Kind)
		assert.Equal(t, int32(1), hits.Load())
	})

	t.Run("503 surfaced instead of NotFound", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), BaseURL: srv.URL, RateLimiter: ratelimit.NewLimiter(0)}}
		_, err := s.GetURL(context.Background(), "12345")
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, http.StatusServiceUnavailable, se.StatusCode)
	})

	t.Run("transport error surfaced and ctx canceled during fetch aborts", func(t *testing.T) {
		s := &scraper{
			BaseScraper: scraperutil.BaseScraper{
				Client: resty.New().SetRetryCount(0).SetTransport(batch6DLGetchuRT(func(*http.Request) (*http.Response, error) {
					return nil, errors.New("connection refused")
				})),
				BaseURL:     "http://dl.getchu.local",
				RateLimiter: ratelimit.NewLimiter(0),
			},
		}
		_, err := s.GetURL(context.Background(), "non-numeric")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "connection refused")

		sCancel := &scraper{
			BaseScraper: scraperutil.BaseScraper{
				Client: resty.New().SetRetryCount(0).SetTransport(batch6DLGetchuRT(func(*http.Request) (*http.Response, error) {
					return nil, context.DeadlineExceeded
				})),
				BaseURL:     "http://dl.getchu.local",
				RateLimiter: ratelimit.NewLimiter(0),
			},
		}
		_, err = sCancel.GetURL(context.Background(), "12345")
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})
}
