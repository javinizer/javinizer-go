package javdb

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBatch6_CookieStoreDedupAndConcurrentRequests(t *testing.T) {
	var mu sync.Mutex
	seenHeaders := make([]string, 0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenHeaders = append(seenHeaders, r.Header.Get("Cookie"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<html><title>OK</title></html>"))
	}))
	defer srv.Close()

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      resty.New(),
			BaseURL:     srv.URL,
			RateLimiter: ratelimit.NewLimiter(0),
		},
	}

	s.cookies.Store(nil)
	assert.Nil(t, s.cookies.Snapshot())

	s.cookies.Store([]http.Cookie{
		{Name: "cf_clearance", Value: "v1"},
		{Name: "", Value: "ignored"},
	})
	s.cookies.Store([]http.Cookie{
		{Name: "cf_clearance", Value: "v2"},
		{Name: "over18", Value: "1"},
	})

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(3)
		go func() {
			defer wg.Done()
			s.cookies.Store([]http.Cookie{{Name: "cf_clearance", Value: "v3"}})
		}()
		go func() {
			defer wg.Done()
			html, err := s.fetchPageCtx(context.Background(), srv.URL+"/v/abc")
			assert.NoError(t, err)
			assert.Contains(t, html, "OK")
		}()
		go func() {
			defer wg.Done()
			html, err := s.fetchPageDirectCtx(context.Background(), srv.URL+"/v/def")
			assert.NoError(t, err)
			assert.Contains(t, html, "OK")
		}()
	}
	wg.Wait()

	assert.Empty(t, s.Client.Cookies)
	assert.Len(t, s.cookies.Snapshot(), 2)
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, seenHeaders, 12)
	for _, h := range seenHeaders {
		assert.Contains(t, h, "cf_clearance=")
		assert.Contains(t, h, "over18=1")
	}
}

func TestBatch6_FetchPageDirectResponsePreservesCauseAndRedactsURL(t *testing.T) {
	s := &scraper{}
	urlErr := &url.Error{
		Op:  "Get",
		URL: "https://user:secretpass@javdb.com/v/abc?token=supersecret",
		Err: errors.New("connection refused"),
	}

	_, err := s.fetchPageDirectResponse(nil, urlErr)
	require.Error(t, err)
	assert.ErrorIs(t, err, urlErr)
	se, ok := models.AsScraperError(err)
	require.True(t, ok)
	assert.Equal(t, urlErr, se.Cause)
	assert.Equal(t, "request failed: connection refused", se.Message)
	assert.NotContains(t, se.Message, "secretpass")
	assert.NotContains(t, se.Message, "supersecret")
	assert.NotContains(t, se.Message, "javdb.com")

	_, ctxErr := s.fetchPageDirectResponse(nil, context.DeadlineExceeded)
	require.ErrorIs(t, ctxErr, context.DeadlineExceeded)
}

func TestBatch6_NewScraperInvalidProxyFallbackPreservesTimeoutAndHeaders(t *testing.T) {
	globalProxy := &models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "bad",
		Profiles:       map[string]models.ProxyProfile{"bad": {URL: "http://proxy.invalid/%zz"}},
	}
	s := newScraper(&models.ScraperSettings{Enabled: true, UserAgent: "JDB-Test-UA"}, globalProxy, models.FlareSolverrConfig{})
	require.NotNil(t, s.Client)
	assert.Equal(t, httpclient.DefaultTimeout, s.Client.GetClient().Timeout)
	assert.Equal(t, httpclient.DefaultRetryCount, s.Client.RetryCount)
	assert.Equal(t, "JDB-Test-UA", s.Client.Header.Get("User-Agent"))
	assert.Equal(t, "gzip", s.Client.Header.Get("Accept-Encoding"))
}

func TestBatch6_NewScraperProxyRoutingAndOptOut(t *testing.T) {
	globalProxy := &models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "default",
		Profiles:       map[string]models.ProxyProfile{"default": {URL: "http://proxy.example.com:8080"}},
	}

	proxied := newScraper(&models.ScraperSettings{Enabled: true}, globalProxy, models.FlareSolverrConfig{})
	transport, ok := proxied.Client.GetClient().Transport.(*http.Transport)
	require.True(t, ok)
	assert.NotNil(t, transport.Proxy)

	direct := newScraper(&models.ScraperSettings{
		Enabled: true,
		Proxy:   &models.ProxyConfig{Enabled: false},
	}, globalProxy, models.FlareSolverrConfig{})
	directTransport, ok := direct.Client.GetClient().Transport.(*http.Transport)
	require.True(t, ok)
	assert.Nil(t, directTransport.Proxy)
}

func TestBatch6_ParseRatingDoesNotFabricateVotesFromDecimals(t *testing.T) {
	r := parseRating("4.25")
	require.NotNil(t, r)
	assert.InDelta(t, 8.5, r.Score, 0.001)
	assert.Equal(t, 0, r.Votes)

	rWithVotes := parseRating("4.25分, 由123人評價")
	require.NotNil(t, rWithVotes)
	assert.InDelta(t, 8.5, rWithVotes.Score, 0.001)
	assert.Equal(t, 123, rWithVotes.Votes)
}
