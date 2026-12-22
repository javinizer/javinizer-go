package javlibrary

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newRewriteTransport(server *httptest.Server) http.RoundTripper {
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		proxyReq := req.Clone(req.Context())
		proxyReq.URL.Scheme = "http"
		proxyReq.URL.Host = server.Listener.Addr().String()
		proxyReq.Host = server.Listener.Addr().String()
		return http.DefaultTransport.RoundTrip(proxyReq)
	})
}

func newURLRewriteTransport(base http.RoundTripper, rewrite string) http.RoundTripper {
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		target, _ := url.Parse(rewrite)
		cloned := req.Clone(req.Context())
		cloned.URL.Scheme = target.Scheme
		cloned.URL.Host = target.Host
		cloned.Host = target.Host
		return base.RoundTrip(cloned)
	})
}

func newJLHTTPTScraper(server *httptest.Server, enabled bool) *scraper {
	client := resty.New()
	client.SetTransport(newRewriteTransport(server))
	client.SetTimeout(5 * time.Second)

	return &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     enabled,
			BaseURL:     "http://www.javlibrary.com",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: enabled, Language: "en", BaseURL: "http://www.javlibrary.com"},
		},
		language: "en",
	}
}
