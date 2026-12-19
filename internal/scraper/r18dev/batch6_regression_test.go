package r18dev

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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

type batch6R18RT func(*http.Request) (*http.Response, error)

func (f batch6R18RT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBatch6_AcceptEncodingIsGzip(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{}, nil)
	assert.Equal(t, "gzip", s.Client.Header.Get("Accept-Encoding"))
}

func TestBatch6_MaxRetriesZeroStillTriggersCooldownOn429(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	client := resty.New().SetRetryCount(0)
	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			RateLimiter: ratelimit.NewLimiter(0),
		},
		maxRetries:        0,
		respectRetryAfter: true,
		retryBackoffBase:  250 * time.Millisecond,
	}

	_, err := s.doRequestWithRetryCtx(context.Background(), srv.URL+"/test")
	require.Error(t, err)
	se, ok := models.AsScraperError(err)
	require.True(t, ok)
	assert.Equal(t, http.StatusTooManyRequests, se.StatusCode)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	waitErr := s.RateLimiter.Wait(ctx)
	assert.ErrorIs(t, waitErr, context.DeadlineExceeded)
}

func TestBatch6_ResolutionLoopsAbortOn403And5xxAndTransportAndCancel(t *testing.T) {
	t.Run("dvd_id loop aborts immediately on 403", func(t *testing.T) {
		var hits atomic.Int32
		client := resty.New().SetRetryCount(0).SetTransport(batch6R18RT(func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			return &http.Response{
				StatusCode: http.StatusForbidden,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader("forbidden")),
				Request:    r,
			}, nil
		}))
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Enabled: true, Client: client, RateLimiter: ratelimit.NewLimiter(0)}}
		res := &r18ContentIDResolver{scraper: s}
		_, ok, err := res.resolveURLWithErr(context.Background(), "IPX-535")
		assert.False(t, ok)
		require.Error(t, err)
		se, isSE := models.AsScraperError(err)
		require.True(t, isSE)
		assert.Equal(t, http.StatusForbidden, se.StatusCode)
		assert.Equal(t, int32(1), hits.Load())
	})

	t.Run("dvd_id loop aborts immediately on transport error", func(t *testing.T) {
		var hits atomic.Int32
		client := resty.New().SetRetryCount(0).SetTransport(batch6R18RT(func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			return nil, errors.New("connection refused")
		}))
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Enabled: true, Client: client, RateLimiter: ratelimit.NewLimiter(0)}}
		res := &r18ContentIDResolver{scraper: s}
		_, ok, err := res.resolveURLWithErr(context.Background(), "IPX-535")
		assert.False(t, ok)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "connection refused")
		assert.Equal(t, int32(1), hits.Load())
	})

	t.Run("dvd_id loop aborts on cancelled ctx", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Enabled: true, Client: resty.New(), RateLimiter: ratelimit.NewLimiter(0)}}
		res := &r18ContentIDResolver{scraper: s}
		_, ok, err := res.resolveURLWithErr(ctx, "IPX-535")
		assert.False(t, ok)
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("content-id variation loop aborts on 500, transport error, and cancel", func(t *testing.T) {
		for _, mode := range []string{"500", "transport", "cancel"} {
			t.Run(mode, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if mode == "cancel" {
					cancel()
				}
				var hits atomic.Int32
				client := resty.New().SetRetryCount(0).SetTransport(batch6R18RT(func(r *http.Request) (*http.Response, error) {
					hits.Add(1)
					if mode == "transport" {
						return nil, errors.New("dial failed")
					}
					return &http.Response{
						StatusCode: http.StatusInternalServerError,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader("err")),
						Request:    r,
					}, nil
				}))
				s := &scraper{BaseScraper: scraperutil.BaseScraper{Enabled: true, Client: client, RateLimiter: ratelimit.NewLimiter(0)}}
				_, err := s.resolveByContentIDVariations(ctx, "ABF-030")
				require.Error(t, err)
				switch mode {
				case "500":
					se, ok := models.AsScraperError(err)
					require.True(t, ok)
					assert.Equal(t, http.StatusInternalServerError, se.StatusCode)
					assert.Equal(t, int32(1), hits.Load())
				case "transport":
					assert.Contains(t, err.Error(), "dial failed")
					assert.Equal(t, int32(1), hits.Load())
				case "cancel":
					assert.ErrorIs(t, err, context.Canceled)
					assert.Equal(t, int32(0), hits.Load())
				}
			})
		}
	})
}

func TestBatch6_IsAbortableCandidateErr(t *testing.T) {
	ctx := context.Background()
	assert.True(t, isAbortableCandidateErr(ctx, context.Canceled))
	assert.True(t, isAbortableCandidateErr(ctx, models.NewScraperStatusError("R18", http.StatusTooManyRequests, "429")))
	assert.True(t, isAbortableCandidateErr(ctx, models.NewScraperStatusError("R18.dev", http.StatusForbidden, "403")))
	assert.False(t, isAbortableCandidateErr(ctx, models.NewScraperNotFoundError("R18.dev", "not found")))
	assert.True(t, isAbortableCandidateErr(ctx, &url.Error{Op: "Get", URL: "https://r18.dev", Err: errors.New("boom")}))
	assert.True(t, isAbortableCandidateErr(ctx, &batch6NetErr{}))
	assert.False(t, isAbortableCandidateErr(ctx, errors.New("candidate mismatch")))
}

type batch6NetErr struct{}

func (batch6NetErr) Error() string   { return "net err" }
func (batch6NetErr) Timeout() bool   { return true }
func (batch6NetErr) Temporary() bool { return true }

func TestBatch6_MediaClientHonorsDownloadProxy(t *testing.T) {
	reg := scraperutil.NewScraperRegistry()
	Register(reg)
	ctor, ok := reg.GetScraperConstructor("r18dev")
	require.True(t, ok)

	var dlHits atomic.Int32
	dlProxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dlHits.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer dlProxySrv.Close()

	globalProxy := &models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "dl",
		Profiles:       map[string]models.ProxyProfile{"dl": {URL: dlProxySrv.URL}},
	}
	sc, err := ctor(scraperutil.ScraperDeps{
		Settings:      models.ScraperSettings{Enabled: true, Proxy: &models.ProxyConfig{Enabled: false}},
		GlobalProxy:   globalProxy,
		DownloadProxy: &models.ProxyConfig{Enabled: true, Profile: "dl"},
	})
	require.NoError(t, err)
	rs := sc.(*scraper)
	require.NotNil(t, rs.mediaClient)
	assert.Same(t, rs.mediaClient, rs.mediaHTTPClient())
	_, _ = rs.mediaHTTPClient().R().SetContext(context.Background()).Head("http://127.0.0.1:1/test.jpg")
	assert.Equal(t, int32(1), dlHits.Load())

	rsSettings := newScraper(&models.ScraperSettings{
		Enabled:       true,
		Proxy:         &models.ProxyConfig{Enabled: false},
		DownloadProxy: &models.ProxyConfig{Enabled: true, Profile: "dl"},
	}, globalProxy, models.FlareSolverrConfig{}, nil)
	require.NotNil(t, rsSettings.mediaClient)
}
