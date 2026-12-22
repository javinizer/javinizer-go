package aventertainment

import (
	"net/http"
	"net/http/httptest"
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

func newAVEHTTPTScraper(server *httptest.Server, enabled bool) *scraper {
	client := resty.New()
	client.SetTransport(newRewriteTransport(server))
	client.SetTimeout(5 * time.Second)

	return &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     enabled,
			BaseURL:     "https://www.aventertainments.com",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: enabled, Language: "en", BaseURL: "https://www.aventertainments.com"},
		},
		language: "en",
	}
}
