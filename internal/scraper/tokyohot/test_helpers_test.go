package tokyohot

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func htmlResponse(req *http.Request, statusCode int, body string) *http.Response {
	return &http.Response{
		StatusCode: statusCode,
		Header:     http.Header{"Content-Type": []string{"text/html; charset=UTF-8"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func newRewriteTransport(server *httptest.Server) http.RoundTripper {
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		proxyReq := req.Clone(req.Context())
		proxyReq.URL.Scheme = "http"
		proxyReq.URL.Host = server.Listener.Addr().String()
		proxyReq.Host = server.Listener.Addr().String()
		return http.DefaultTransport.RoundTrip(proxyReq)
	})
}

func newTHHTTPTScraper(server *httptest.Server, enabled bool) *scraper {
	client := resty.New()
	client.SetTransport(newRewriteTransport(server))
	client.SetTimeout(5 * time.Second)

	return &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     enabled,
			BaseURL:     "https://www.tokyo-hot.com",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: enabled, BaseURL: "https://www.tokyo-hot.com"},
		},
	}
}
