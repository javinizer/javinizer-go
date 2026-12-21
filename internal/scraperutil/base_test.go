package scraperutil

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
)

func TestMatchesHostSuffixAndURLMatchesHost(t *testing.T) {
	assert.False(t, MatchesHostSuffix("", "example.com"))
	assert.False(t, MatchesHostSuffix("example.com", "", "other.com"))
	assert.True(t, MatchesHostSuffix("EXAMPLE.COM", "example.com"))
	assert.True(t, MatchesHostSuffix("sub.example.com", "example.com"))
	assert.False(t, MatchesHostSuffix("notexample.com", "example.com"))

	assert.True(t, URLMatchesHost("https://www.dmm.co.jp/mono/dvd/", "dmm.co.jp", "dmm.com"))
	assert.False(t, URLMatchesHost("https://libredmm.com/movies/1", "dmm.co.jp", "dmm.com"))
	assert.False(t, URLMatchesHost("://bad-url", "dmm.co.jp"))
}

func TestResolveDownloadProxyForHost(t *testing.T) {
	dlProxy := &models.ProxyConfig{Enabled: true, Profile: "dl"}
	scrapeProxy := &models.ProxyConfig{Enabled: true, Profile: "scrape"}
	settings := &models.ScraperSettings{DownloadProxy: dlProxy, Proxy: scrapeProxy}

	gotDL, gotScrape, ok := ResolveDownloadProxyForHost("cdn.example.com", settings, "example.com")
	assert.True(t, ok)
	assert.Equal(t, dlProxy, gotDL)
	assert.Equal(t, scrapeProxy, gotScrape)

	gotDL, gotScrape, ok = ResolveDownloadProxyForHost("other.org", settings, "example.com")
	assert.False(t, ok)
	assert.Nil(t, gotDL)
	assert.Nil(t, gotScrape)

	gotDL, gotScrape, ok = ResolveDownloadProxyForHost("example.com", nil, "example.com")
	assert.False(t, ok)
	assert.Nil(t, gotDL)
	assert.Nil(t, gotScrape)
}

func TestResolveBaseURL(t *testing.T) {
	assert.Equal(t, "https://default.example.com", ResolveBaseURL("   ", "https://default.example.com/"))
	assert.Equal(t, "https://custom.example.com", ResolveBaseURL(" https://custom.example.com/// ", "https://default.example.com"))
}

func TestCheckHTTPStatus(t *testing.T) {
	assert.NoError(t, CheckHTTPStatus("TestSite", http.StatusOK))

	var scraperErr *models.ScraperError
	err := CheckHTTPStatus("TestSite", http.StatusNotFound)
	require.ErrorAs(t, err, &scraperErr)
	assert.Equal(t, models.ScraperErrorKindNotFound, scraperErr.Kind)

	err = CheckHTTPStatus("TestSite", http.StatusTooManyRequests)
	require.ErrorAs(t, err, &scraperErr)
	assert.Equal(t, http.StatusTooManyRequests, scraperErr.StatusCode)

	for _, status := range []int{http.StatusForbidden, http.StatusUnavailableForLegalReasons} {
		err = CheckHTTPStatus("TestSite", status)
		require.ErrorAs(t, err, &scraperErr)
		assert.Equal(t, status, scraperErr.StatusCode)
	}

	err = CheckHTTPStatus("TestSite", http.StatusInternalServerError)
	require.ErrorAs(t, err, &scraperErr)
	assert.Equal(t, http.StatusInternalServerError, scraperErr.StatusCode)
}

func TestFetchHTML(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<html><body>hello</body></html>"))
		case "/cf":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<html><title>Just a moment...</title><body>cf-browser-verification</body></html>"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := resty.New()
	limiter := ratelimit.NewLimiter(0)

	html, status, err := FetchHTML(context.Background(), limiter, client, srv.URL+"/ok", "TestSite", true)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, html, "hello")

	html, status, err = FetchHTML(context.Background(), nil, client, srv.URL+"/cf", "TestSite", true)
	assert.Empty(t, html)
	assert.Equal(t, http.StatusOK, status)
	var scraperErr *models.ScraperError
	require.ErrorAs(t, err, &scraperErr)
	assert.Equal(t, models.ScraperErrorKindBlocked, scraperErr.Kind)

	html, status, err = FetchHTML(context.Background(), nil, client, srv.URL+"/cf", "TestSite", false)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, html, "Just a moment")

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err = FetchHTML(canceledCtx, ratelimit.NewLimiter(10), client, srv.URL+"/ok", "TestSite", true)
	assert.ErrorIs(t, err, context.Canceled)

	errClient := resty.New().SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("network down")
	}))
	_, _, err = FetchHTML(context.Background(), nil, errClient, srv.URL+"/ok", "TestSite", true)
	require.Error(t, err)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestFetchDocument(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<html><title>ok</title></html>"))
		case "/deep":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(strings.Repeat("<dl>", 511)))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := resty.New()

	doc, html, err := FetchDocument(context.Background(), nil, client, srv.URL+"/ok", "TestSite", true)
	require.NoError(t, err)
	assert.Equal(t, "ok", doc.Find("title").Text())
	assert.Contains(t, html, "<title>ok</title>")

	_, _, err = FetchDocument(context.Background(), nil, client, srv.URL+"/missing", "TestSite", true)
	var scraperErr *models.ScraperError
	require.ErrorAs(t, err, &scraperErr)
	assert.Equal(t, models.ScraperErrorKindNotFound, scraperErr.Kind)

	_, _, err = FetchDocument(context.Background(), nil, client, srv.URL+"/deep", "TestSite", true)
	require.ErrorContains(t, err, "failed to parse TestSite detail page:")

	errClient := resty.New().SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("network down")
	}))
	_, _, err = FetchDocument(context.Background(), nil, errClient, srv.URL+"/ok", "TestSite", true)
	require.ErrorContains(t, err, "failed to fetch TestSite detail page:")
}

func TestClassifyProbeError(t *testing.T) {
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	sentinel := errors.New("generic failure")
	abort, err := ClassifyProbeError(canceledCtx, "TestSite", 0, sentinel)
	assert.True(t, abort)
	assert.ErrorIs(t, err, sentinel)

	blocked := models.NewScraperStatusError("TestSite", http.StatusForbidden, "blocked")
	abort, err = ClassifyProbeError(context.Background(), "TestSite", 0, blocked)
	assert.True(t, abort)
	assert.ErrorIs(t, err, blocked)

	limited := models.NewScraperStatusError("TestSite", http.StatusTooManyRequests, "limited")
	abort, err = ClassifyProbeError(context.Background(), "TestSite", 0, limited)
	assert.True(t, abort)
	assert.ErrorIs(t, err, limited)

	abort, err = ClassifyProbeError(context.Background(), "TestSite", 0, sentinel)
	assert.False(t, abort)
	assert.ErrorIs(t, err, sentinel)

	for _, status := range []int{http.StatusForbidden, http.StatusUnavailableForLegalReasons, http.StatusTooManyRequests} {
		abort, err = ClassifyProbeError(context.Background(), "TestSite", status, nil)
		assert.True(t, abort)
		var scraperErr *models.ScraperError
		require.ErrorAs(t, err, &scraperErr)
		assert.Equal(t, status, scraperErr.StatusCode)
	}

	abort, err = ClassifyProbeError(context.Background(), "TestSite", http.StatusInternalServerError, nil)
	assert.False(t, abort)
	var scraperErr *models.ScraperError
	require.ErrorAs(t, err, &scraperErr)
	assert.Equal(t, http.StatusInternalServerError, scraperErr.StatusCode)

	for _, status := range []int{http.StatusOK, http.StatusNotFound} {
		abort, err = ClassifyProbeError(context.Background(), "TestSite", status, nil)
		assert.False(t, abort)
		assert.NoError(t, err)
	}
}
