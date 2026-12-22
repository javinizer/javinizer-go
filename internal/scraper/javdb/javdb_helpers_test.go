package javdb

import (
	"context"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

func (s *scraper) fetchPageDirectResponse(resp *resty.Response, err error) (string, error) {
	return scraperutil.ClassifySessionResponse(resp, err, s.sessionFetchOptions(true))
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type staticRoundTripper struct {
	responses map[string]string
}

func (s *staticRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if body, ok := s.responses[req.URL.String()]; ok {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	}

	return &http.Response{
		StatusCode: http.StatusNotFound,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader("not found")),
		Request:    req,
	}, nil
}

func TestResolveDownloadProxyForHost(t *testing.T) {
	downloadProxy := &models.ProxyConfig{Enabled: true, Profile: "download", Profiles: map[string]models.ProxyProfile{"download": {URL: "http://download.example:8080"}}}
	overrideProxy := &models.ProxyConfig{Enabled: true, Profile: "override", Profiles: map[string]models.ProxyProfile{"override": {URL: "http://override.example:8080"}}}
	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Settings: models.ScraperSettings{
				DownloadProxy: downloadProxy,
				Proxy:         overrideProxy,
			},
		},
	}

	dp, op, ok := scraper.ResolveDownloadProxyForHost("img.jdbstatic.com")
	if !ok || !reflect.DeepEqual(dp, downloadProxy) || !reflect.DeepEqual(op, overrideProxy) {
		t.Fatalf("ResolveDownloadProxyForHost(jdbstatic) = (%v, %v, %v)", dp, op, ok)
	}

	dp, op, ok = scraper.ResolveDownloadProxyForHost("javdb.com")
	if !ok || !reflect.DeepEqual(dp, downloadProxy) || !reflect.DeepEqual(op, overrideProxy) {
		t.Fatalf("ResolveDownloadProxyForHost(javdb) = (%v, %v, %v)", dp, op, ok)
	}

	dp, op, ok = scraper.ResolveDownloadProxyForHost("example.com")
	if ok || dp != nil || op != nil {
		t.Fatalf("ResolveDownloadProxyForHost(example) = (%v, %v, %v)", dp, op, ok)
	}
}

func TestFindDetailURL_Fallbacks(t *testing.T) {
	t.Run("falls back to single detail link", func(t *testing.T) {
		client := resty.New()
		client.SetTransport(&staticRoundTripper{
			responses: map[string]string{
				"https://javdb.test/search?q=XYZ-999&f=all": `<html><body><div class="movie-list"><div class="item"><a href="/v/fallback"><div class="video-title">Other Title</div></a></div></div></body></html>`,
			},
		})

		scraper := &scraper{
			BaseScraper: scraperutil.BaseScraper{
				Client:      client,
				Enabled:     true,
				BaseURL:     "https://javdb.test",
				RateLimiter: ratelimit.NewLimiter(0),
				Settings:    models.ScraperSettings{Enabled: true},
			},
		}

		got, _, err := scraper.findDetailSelectionCtx(context.Background(), "XYZ-999")
		if err != nil {
			t.Fatalf("findDetailSelectionCtx() error = %v", err)
		}
		if got != "https://javdb.test/v/fallback" {
			t.Fatalf("findDetailSelectionCtx() = %q", got)
		}
	})

	t.Run("returns not found when nothing matches", func(t *testing.T) {
		client := resty.New()
		client.SetTransport(&staticRoundTripper{
			responses: map[string]string{
				"https://javdb.test/search?q=XYZ-999&f=all": `<html><body><div class="movie-list"></div></body></html>`,
			},
		})

		scraper := &scraper{
			BaseScraper: scraperutil.BaseScraper{
				Client:      client,
				Enabled:     true,
				BaseURL:     "https://javdb.test",
				RateLimiter: ratelimit.NewLimiter(0),
				Settings:    models.ScraperSettings{Enabled: true},
			},
		}

		_, _, err := scraper.findDetailSelectionCtx(context.Background(), "XYZ-999")
		if err == nil {
			t.Fatal("expected findDetailSelectionCtx to fail")
		}
		scraperErr, ok := models.AsScraperError(err)
		if !ok || scraperErr.Kind != models.ScraperErrorKindNotFound {
			t.Fatalf("expected scraper not found error, got %T: %v", err, err)
		}
	})
}
