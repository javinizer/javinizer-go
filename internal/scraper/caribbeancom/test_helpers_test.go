package caribbeancom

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

func newRewriteTransport(server *httptest.Server) http.RoundTripper {
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		proxyReq := req.Clone(req.Context())
		proxyReq.URL.Scheme = "http"
		proxyReq.URL.Host = server.Listener.Addr().String()
		proxyReq.Host = server.Listener.Addr().String()
		return http.DefaultTransport.RoundTrip(proxyReq)
	})
}

func newStaticHTMLTransport(responses map[string]string) http.RoundTripper {
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if body, ok := responses[req.URL.String()]; ok {
			return htmlResponse(req, http.StatusOK, body), nil
		}
		for u, body := range responses {
			if strings.HasSuffix(u, req.URL.Path) {
				return htmlResponse(req, http.StatusOK, body), nil
			}
		}
		return &http.Response{
			StatusCode: http.StatusNotFound,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("not found")),
			Request:    req,
		}, nil
	})
}

func htmlResponse(req *http.Request, statusCode int, body string) *http.Response {
	return &http.Response{
		StatusCode: statusCode,
		Header:     http.Header{"Content-Type": []string{"text/html; charset=UTF-8"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

type mockTransport struct {
	err        error
	requests   []*http.Request
	response   string
	statusCode int
}

func (mt *mockTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	mt.requests = append(mt.requests, req)
	if mt.err != nil {
		return nil, mt.err
	}
	body := mt.response
	if body == "" {
		body = "<html><body>mock response</body></html>"
	}
	return htmlResponse(req, mt.statusCode, body), nil
}

func newCaribHTTPTScraper(server *httptest.Server, enabled bool) *scraper {
	client := resty.New()
	client.SetTransport(newRewriteTransport(server))
	client.SetTimeout(5 * time.Second)

	return &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     enabled,
			BaseURL:     "https://www.caribbeancom.com",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: enabled, Language: "ja", BaseURL: "https://www.caribbeancom.com"},
		},
		language: "ja",
	}
}
