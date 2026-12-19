package javlibrary

import (
	"context"
	"net/http"
	"net/http/httptest"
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

func TestBatch6_CookieStoreDedupAndConcurrentSnapshot(t *testing.T) {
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
		{Name: "over18", Value: "18"},
	})
	snap := s.cookies.Snapshot()
	require.Len(t, snap, 2)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			s.cookies.Store([]http.Cookie{{Name: "cf_clearance", Value: "v3"}})
		}()
		go func() {
			defer wg.Done()
			html, err := s.fetchPageCtx(context.Background(), srv.URL+"/page")
			assert.NoError(t, err)
			assert.Contains(t, html, "OK")
		}()
	}
	wg.Wait()

	assert.Empty(t, s.Client.Cookies)
	assert.Len(t, s.cookies.Snapshot(), 2)
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, seenHeaders, 8)
	for _, h := range seenHeaders {
		assert.Contains(t, h, "cf_clearance=")
		assert.Contains(t, h, "over18=18")
	}
}

func TestBatch6_NewScraperInvalidProxyFallbackPreservesTimeoutAndHeaders(t *testing.T) {
	globalProxy := &models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "bad",
		Profiles:       map[string]models.ProxyProfile{"bad": {URL: "http://proxy.invalid/%zz"}},
	}
	s := newScraper(&models.ScraperSettings{Enabled: true, UserAgent: "JL-Test-UA"}, globalProxy, models.FlareSolverrConfig{})
	require.NotNil(t, s.Client)
	assert.Equal(t, httpclient.DefaultTimeout, s.Client.GetClient().Timeout)
	assert.Equal(t, httpclient.DefaultRetryCount, s.Client.RetryCount)
	assert.Equal(t, "JL-Test-UA", s.Client.Header.Get("User-Agent"))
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
