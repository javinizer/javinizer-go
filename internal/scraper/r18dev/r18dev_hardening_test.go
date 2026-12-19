package r18dev

import (
	"context"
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
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraper/image/placeholder"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

type cancelAfter429Transport struct {
	cancel context.CancelFunc
}

func (tr cancelAfter429Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	tr.cancel()
	return &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{"Retry-After": []string{"3600"}},
		Body:       io.NopCloser(strings.NewReader("rate limited")),
		Request:    req,
	}, nil
}

func TestDoRequestWithRetryCtx_CapsHugeRetryAfterCooldown(t *testing.T) {
	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			RateLimiter: ratelimit.NewLimiter(0),
		},
		maxRetries:        100,
		respectRetryAfter: true,
	}

	assert.Equal(t, maxRateLimitWait, s.computeRateLimitWait(0, "3600"))
	assert.Equal(t, maxRateLimitWait, s.computeRateLimitWait(70, ""))
	assert.Equal(t, 2*time.Second, s.computeRateLimitWait(1, "1"))

	ctx, cancel := context.WithCancel(context.Background())
	client := resty.New()
	client.SetTransport(cancelAfter429Transport{cancel: cancel})
	s.Client = client

	_, err := s.doRequestWithRetryCtx(ctx, "https://r18.dev/test")
	require.ErrorIs(t, err, context.Canceled)

	start := time.Now()
	require.NoError(t, s.RateLimiter.Wait(context.Background()))
	assert.Less(t, time.Since(start), 50*time.Millisecond, "cancelled request must not poison shared limiter cooldown")
}

func TestSearch_AbortsVariationLoopsOnExhausted429(t *testing.T) {
	t.Run("dvd_id loop aborts on exhausted 429", func(t *testing.T) {
		var hits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer server.Close()

		client := resty.New()
		client.SetTransport(&missRoundTripper{server: server})

		s := &scraper{
			BaseScraper: scraperutil.BaseScraper{
				Enabled:     true,
				Client:      client,
				RateLimiter: ratelimit.NewLimiter(0),
			},
			maxRetries:        1,
			respectRetryAfter: false,
			retryBackoffBase:  time.Millisecond,
		}

		_, err := s.Search(context.Background(), "DASD-026")
		require.Error(t, err)
		assert.Equal(t, int32(2), hits.Load(), "Search must abort on first exhausted 429 instead of continuing through every dvd_id/content_id variation")
	})

	t.Run("content-id variation loop aborts on exhausted 429", func(t *testing.T) {
		var variationHits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "dvd_id=") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			variationHits.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer server.Close()

		client := resty.New()
		client.SetTransport(&missRoundTripper{server: server})

		s := &scraper{
			BaseScraper: scraperutil.BaseScraper{
				Enabled:     true,
				Client:      client,
				RateLimiter: ratelimit.NewLimiter(0),
			},
			maxRetries:        1,
			respectRetryAfter: false,
			retryBackoffBase:  time.Millisecond,
		}

		_, err := s.Search(context.Background(), "DASD-026")
		require.Error(t, err)
		assert.Equal(t, int32(2), variationHits.Load(), "content-id variation loop must abort on first exhausted 429")
	})

	t.Run("dump candidate loop aborts on exhausted 429", func(t *testing.T) {
		var hits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer server.Close()

		client := resty.New()
		client.SetTransport(&missRoundTripper{server: server})

		s := &scraper{
			BaseScraper: scraperutil.BaseScraper{
				Enabled:     true,
				Client:      client,
				RateLimiter: ratelimit.NewLimiter(0),
			},
			maxRetries:        1,
			respectRetryAfter: false,
			retryBackoffBase:  time.Millisecond,
			dumpLookup: &stubDumpLookup{
				matches: []models.DumpMatch{
					{ContentID: "dasd00026"},
					{ContentID: "dasd026"},
				},
			},
		}

		_, err := s.Search(context.Background(), "DASD-026")
		require.Error(t, err)
		assert.Equal(t, int32(2), hits.Load(), "dump candidate loop must abort on first exhausted 429")
	})
}

func TestParseResponse_SkipsDiscoverScreenshotsWhenPlaceholderFilterSkipped(t *testing.T) {
	var headHits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			headHits.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := resty.New()
	client.SetTransport(&missRoundTripper{server: server})

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Enabled:     true,
			Client:      client,
			RateLimiter: ratelimit.NewLimiter(0),
		},
	}

	respData := &r18Response{
		ContentID:     "dasd00026",
		DVDID:         "DASD-026",
		TitleEn:       "Test",
		JacketFullURL: "https://pics.dmm.co.jp/digital/video/dasd00026/dasd00026pl.jpg",
	}
	ctx := placeholder.WithSkipFilter(context.Background())
	res, err := s.parseResponse(ctx, respData, "https://r18.dev/test")
	require.NoError(t, err)
	assert.Empty(t, res.ScreenshotURL)
	assert.Equal(t, int32(0), headHits.Load(), "DiscoverScreenshots must not issue HEAD probes when screenshot filtering is skipped")
}

func TestResolveAwsimgsrcPoster_StopsOnCancelledContext(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	client := resty.New()
	client.SetTransport(&missRoundTripper{server: server})

	s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: client, RateLimiter: ratelimit.NewLimiter(0)}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	got := s.resolveAwsimgsrcPoster(ctx, "aajb00001", client.GetClient())
	assert.Empty(t, got)
	assert.Equal(t, int32(0), hits.Load())
}
