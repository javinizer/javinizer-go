package javbus

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtractScreenshotURLs_PrefersSampleBoxHref(t *testing.T) {
	html := `
<html><body>
  <div id="sample-waterfall">
    <a class="sample-box" href="https://pics.dmm.co.jp/digital/video/abc001/abc001jp-1.jpg">
      <img src="/pics/sample/abc_1.jpg" />
    </a>
    <a class="sample-box" href="https://pics.dmm.co.jp/digital/video/abc001/abc001jp-2.jpg">
      <img src="/pics/sample/abc_2.jpg" />
    </a>
  </div>
</body></html>`

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		t.Fatalf("failed to build doc: %v", err)
	}

	got := extractScreenshotURLs(doc, "https://www.javbus.com/ja/ABC-001")
	if len(got) != 2 {
		t.Fatalf("expected exactly 2 screenshots from hrefs, got %d: %#v", len(got), got)
	}

	if got[0] != "https://pics.dmm.co.jp/digital/video/abc001/abc001jp-1.jpg" {
		t.Fatalf("expected first href screenshot, got %q", got[0])
	}
	if got[1] != "https://pics.dmm.co.jp/digital/video/abc001/abc001jp-2.jpg" {
		t.Fatalf("expected second href screenshot, got %q", got[1])
	}
}

func TestExtractScreenshotURLs_FallbackToPhotoFrameImages(t *testing.T) {
	html := `
<html><body>
  <div id="sample-waterfall">
    <div class="photo-frame"><img src="/pics/sample/abc_1.jpg" /></div>
    <div class="photo-frame"><img data-src="/pics/sample/abc_2.jpg" /></div>
  </div>
</body></html>`

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		t.Fatalf("failed to build doc: %v", err)
	}

	got := extractScreenshotURLs(doc, "https://www.javbus.com/ja/ABC-001")
	if len(got) != 2 {
		t.Fatalf("expected 2 fallback screenshots, got %d: %#v", len(got), got)
	}

	if got[0] != "https://www.javbus.com/pics/sample/abc_1.jpg" {
		t.Fatalf("expected fallback photo-frame image, got %q", got[0])
	}
	if got[1] != "https://www.javbus.com/pics/sample/abc_2.jpg" {
		t.Fatalf("expected fallback photo-frame image, got %q", got[1])
	}
}

func TestExtractActresses_SkipsMalformedPlaceholderNames(t *testing.T) {
	html := `
<html><body>
  <div id="star-div">
    <div id="avatar-waterfall">
      <a class="avatar-box" href="https://www.javbus.com/star/12no"><span>画像を拡大</span></a>
      <a class="avatar-box" href="https://www.javbus.com/star/12np"><span><img</span></a>
      <a class="avatar-box" href="https://www.javbus.com/star/12nq"><span><i</span></a>
    </div>
  </div>
</body></html>`

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		t.Fatalf("failed to build doc: %v", err)
	}

	got := extractActresses(doc, "")
	if len(got) != 0 {
		t.Fatalf("expected 0 actresses for malformed placeholders, got %d: %#v", len(got), got)
	}
}

func TestExtractActresses_ParsesValidStarNames(t *testing.T) {
	html := `
<html><body>
  <div id="star-div">
    <div id="avatar-waterfall">
      <a class="avatar-box" href="https://www.javbus.com/star/abc">
        <div class="photo-frame"><img src="https://img.example/star.jpg" title="河合あすな"></div>
      </a>
    </div>
  </div>
</body></html>`

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		t.Fatalf("failed to build doc: %v", err)
	}

	got := extractActresses(doc, "")
	if len(got) != 1 {
		t.Fatalf("expected 1 actress, got %d: %#v", len(got), got)
	}
	if got[0].JapaneseName != "河合あすな" {
		t.Fatalf("expected Japanese actress name, got %#v", got[0])
	}
	if got[0].ThumbURL != "https://img.example/star.jpg" {
		t.Fatalf("expected actress thumbnail url, got %#v", got[0])
	}
}

func TestBatch6_GetURLCtxPropagatesErrorsAndAbortsOnBlockOrRateLimit(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusUnavailableForLegalReasons, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(status)
			}))
			defer srv.Close()

			s := &scraper{
				BaseScraper: scraperutil.BaseScraper{
					Client:      resty.New(),
					BaseURL:     srv.URL,
					RateLimiter: ratelimit.NewLimiter(0),
				},
			}
			_, err := s.GetURL(context.Background(), "IPX-535")
			require.Error(t, err)
			se, ok := models.AsScraperError(err)
			require.True(t, ok)
			assert.Equal(t, status, se.StatusCode)
			assert.Equal(t, int32(1), hits.Load())
		})
	}

	t.Run("503 surfaced instead of NotFound", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		s := &scraper{
			BaseScraper: scraperutil.BaseScraper{
				Client:      resty.New(),
				BaseURL:     srv.URL,
				RateLimiter: ratelimit.NewLimiter(0),
			},
		}
		_, err := s.GetURL(context.Background(), "IPX-535")
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, http.StatusServiceUnavailable, se.StatusCode)
	})

	t.Run("transport error surfaced instead of NotFound", func(t *testing.T) {
		s := &scraper{
			BaseScraper: scraperutil.BaseScraper{
				Client: resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
					return nil, errors.New("dial tcp failed")
				})),
				BaseURL:     "https://javbus.local",
				RateLimiter: ratelimit.NewLimiter(0),
			},
		}
		_, err := s.GetURL(context.Background(), "IPX-535")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "dial tcp failed")
	})
}

func TestBatch6_ExtractCoverURLReadsDataSrcAndDataOriginal(t *testing.T) {
	cases := []struct {
		name string
		html string
		want string
	}{
		{
			name: "data-src",
			html: `<a class="bigImage"><img data-src="/pics/cover/abc_b.jpg"></a>`,
			want: "https://www.javbus.com/pics/cover/abc_b.jpg",
		},
		{
			name: "data-original",
			html: `<div id="cover"><img data-original="/pics/cover/def_b.jpg"></div>`,
			want: "https://www.javbus.com/pics/cover/def_b.jpg",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(tc.html))
			require.NoError(t, err)
			assert.Equal(t, tc.want, extractCoverURL(doc, "https://www.javbus.com/IPX-535"))
		})
	}
}

// Cancellation is observed at the transport seam without consulting a resolver
// or socket. Keep the production URL and verify the caller forwarded its context.
func newCancelledFixtureClient(t *testing.T, expected map[string]int) *resty.Client {
	t.Helper()
	requests := make(map[string]int)
	t.Cleanup(func() { assert.Equal(t, expected, requests) })
	return resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests[req.Method+" "+req.URL.String()]++
		assert.ErrorIs(t, req.Context().Err(), context.Canceled)
		return nil, context.Canceled
	}))
}

func TestExtractGenresFinal(t *testing.T) {
	htmlStr := `<html><body>
<div id="genre-toggle"><a>Genre1</a><a>Genre2</a></div>
<div id="info"><a href="/genre/abc">Genre3</a></div>
</body></html>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlStr))
	if err != nil {
		t.Fatalf("Failed to parse HTML: %v", err)
	}
	genres := extractGenres(doc)
	if len(genres) != 3 {
		t.Fatalf("expected 3 genres, got %d", len(genres))
	}
}

func TestExtractTrailerURLFinal(t *testing.T) {
	htmlStr := `<html><body>
<video><source src="https://www.javbus.com/trailer.mp4"></video>
</body></html>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlStr))
	if err != nil {
		t.Fatalf("Failed to parse HTML: %v", err)
	}
	url := extractTrailerURL(doc)
	if url != "https://www.javbus.com/trailer.mp4" {
		t.Errorf("expected trailer URL, got %s", url)
	}
}

// detailPageHTML returns a minimal but valid JavBus detail page
const detailPageHTML = `<!DOCTYPE html>
<html><head><title>ABC-123</title></head>
<body>
<div class="container">
  <h3>ABC-123 标题</h3>
  <div id="info">
    <p><span class="header">品番:</span> <a href="/">ABC-123</a></p>
    <p><span class="header">発売日:</span> 2024-01-15</p>
    <p><span class="header">収録時間:</span> 120</p>
    <p><span class="header">監督:</span> Director Name</p>
    <p><span class="header">メーカー:</span> <a href="/">Maker Name</a></p>
    <p><span class="header">レーベル:</span> <a href="/">Label Name</a></p>
    <p><span class="header">ジャンル:</span> <a href="/">Genre1</a> <a href="/">Genre2</a></p>
    <p><span class="header">出演者:</span> <a href="/">Actress A</a></p>
  </div>
  <a class="bigImage" href="https://example.com/cover.jpg"><img src="https://example.com/cover.jpg" title="ABC-123"></a>
</div>
</body></html>`

// configureJavbusFixtureServer rewrites requests to the local test server.

func newTestScraperWithServer(t *testing.T, ts *httptest.Server) *scraper {
	t.Helper()
	target, err := url.Parse(ts.URL)
	require.NoError(t, err)
	s := newScraper(&models.ScraperSettings{
		Enabled:   true,
		RateLimit: 0,
		Language:  "ja",
		BaseURL:   ts.URL,
	}, nil, models.FlareSolverrConfig{})
	transport := ts.Client().Transport.(*http.Transport).Clone()
	transport.Proxy = nil
	t.Cleanup(transport.CloseIdleConnections)
	s.Client.SetRetryCount(0)
	// A server's ordinary transport does not redirect absolute JavBus URLs.
	// Route only the expected fixture requests to loopback and reject the rest.
	s.Client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet ||
			!((req.URL.Scheme == "https" && req.URL.Host == "www.javbus.com") ||
				(req.URL.Scheme == target.Scheme && req.URL.Host == target.Host)) {
			t.Errorf("unexpected fixture request: %s %s", req.Method, req.URL)
			return nil, fmt.Errorf("unexpected fixture request: %s %s", req.Method, req.URL)
		}
		switch req.URL.RequestURI() {
		case "/search/ABC-123&type=0&parent=uc", "/ja/ABC-123":
		default:
			t.Errorf("unexpected fixture path: %s", req.URL.RequestURI())
			return nil, fmt.Errorf("unexpected fixture path: %s", req.URL.RequestURI())
		}
		local := req.Clone(req.Context())
		local.URL.Scheme = target.Scheme
		local.URL.Host = target.Host
		local.Host = target.Host
		response, err := transport.RoundTrip(local)
		if response != nil {
			response.Request = req
		}
		return response, err
	}))
	return s
}

func TestScraper_ScrapeURLWithMockServer(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		fmt.Fprint(w, detailPageHTML)
	}))
	defer ts.Close()

	s := newTestScraperWithServer(t, ts)

	t.Run("valid JavBus URL", func(t *testing.T) {
		// CanHandleURL checks the hostname, so use javbus.com URL with test server transport
		s2 := newTestScraperWithServer(t, ts)
		result, err := s2.ScrapeURL(context.Background(), "https://www.javbus.com/ABC-123")
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.Equal(t, "ABC-123", result.ID)
		assert.Equal(t, "https://www.javbus.com/ja/ABC-123", result.SourceURL)
	})

	t.Run("non-JavBus URL returns not found", func(t *testing.T) {
		_, err := s.ScrapeURL(context.Background(), "https://example.com/ABC-123")
		assert.Error(t, err)
	})
}

func TestScraper_DisabledSearch(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: false}, nil, models.FlareSolverrConfig{})
	_, err := s.Search(context.Background(), "ABC-123")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "disabled")
}

func TestExtractGenresDeep2(t *testing.T) {
	html := `<div id="genre-toggle"><a>Genre1</a><a>Genre2</a><a>Genre1</a></div>`
	doc, _ := goquery.NewDocumentFromReader(strings.NewReader(html))

	genres := extractGenres(doc)
	assert.Equal(t, []string{"Genre1", "Genre2"}, genres)
}

func TestIsJavbusChallengePageDeep2(t *testing.T) {
	assert.True(t, isJavbusChallengePage(`<html>age verification javbus</html>`))
	assert.True(t, isJavbusChallengePage(`<html>/doc/driver-verify</html>`))
	assert.False(t, isJavbusChallengePage(`<html>Normal page</html>`))
	assert.False(t, isJavbusChallengePage(""))
}

func TestParseHTML_NoMatchReturnsEmptyID(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true, RateLimit: 100}, nil, models.FlareSolverrConfig{})

	html := `<html><div id="info"><p>Other: value</p></div></html>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)

	result, err := s.ParseHTML(doc, "https://www.javbus.com/unknown")
	require.NoError(t, err)
	assert.Equal(t, "", result.ID)
}

func newJavbusTestScraper(baseURL string) *scraper {
	settings := models.ScraperSettings{
		Enabled:   true,
		Language:  "ja",
		RateLimit: 0,
		BaseURL:   baseURL,
	}
	return newScraper(&settings, nil, models.FlareSolverrConfig{})
}

func TestScraperGetURLReturnsChallengeError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `<html><head><title>Age Verification JavBus - JavBus</title></head></html>`)
	}))
	defer server.Close()

	scraper := newJavbusTestScraper(server.URL)
	_, err := scraper.GetURL(context.Background(), "ABC-123")
	if err == nil {
		t.Fatal("expected challenge error")
	}
	if scraperErr, ok := models.AsScraperError(err); !ok || scraperErr.Kind != models.ScraperErrorKindBlocked {
		t.Fatalf("expected blocked scraper error, got %#v", err)
	}
}

// javbusRoundTripper maps exact URLs to responses. Unconfigured requests stay
// visible as 404s instead of matching an unrelated path or URL substring.
type javbusRoundTripper struct {
	responses map[string]string
	statuses  map[string]int
	lastReqs  []string
}

func (rt *javbusRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.lastReqs = append(rt.lastReqs, req.URL.String())
	key := req.URL.String()
	if body, ok := rt.responses[key]; ok {
		status := 200
		if s, ok := rt.statuses[key]; ok {
			status = s
		}
		return &http.Response{
			StatusCode: status,
			Header:     http.Header{"Content-Type": []string{"text/html; charset=UTF-8"}},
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

func TestMiss2_ExtractIDFromURL_MultipleSegments(t *testing.T) {
	s := newJBTestScraper(httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})), true)
	_, err := s.ExtractIDFromURL("https://www.javbus.com/en/ABC-123/extra")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "multiple path segments")
}

// --- ScrapeURL: non-200 status from detail page ---

func TestMiss2_ScrapeURL_Non200Status(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("server error"))
	}))
	defer server.Close()

	s := newJBTestScraper(server, true)
	_, err := s.ScrapeURL(context.Background(), "https://www.javbus.com/ABC-123")
	require.Error(t, err)
}

func TestMiss2_ScrapeURL_RateLimiterError(t *testing.T) {
	s := newJBTestScraper(httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})), true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := s.ScrapeURL(ctx, "https://www.javbus.com/ABC-123")
	require.Error(t, err)
}

func TestMiss2_Search_CancelledContext(t *testing.T) {
	s := newJBTestScraper(httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})), true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := s.Search(ctx, "ABC-123")
	require.Error(t, err)
}

func TestMiss2_ResolveDownloadProxyForHost(t *testing.T) {
	s := &scraper{BaseScraper: scraperutil.BaseScraper{Settings: models.ScraperSettings{}}}

	dp, sp, ok := s.ResolveDownloadProxyForHost("javbus.com")
	assert.True(t, ok)
	dp, sp, ok = s.ResolveDownloadProxyForHost("javbus.org")
	assert.True(t, ok)
	dp, sp, ok = s.ResolveDownloadProxyForHost("sub.javbus.com")
	assert.True(t, ok)
	dp, sp, ok = s.ResolveDownloadProxyForHost("")
	assert.False(t, ok)
	dp, sp, ok = s.ResolveDownloadProxyForHost("example.com")
	assert.False(t, ok)
	_ = dp
	_ = sp
}

// --- extractActresses: text fallback from #info ---

// --- fetchPageCtx: driver-verify redirect detection ---

func TestFetchPageCtx_Miss_DriverVerifyChallenge(t *testing.T) {
	challengeHTML := `<html><body>/doc/driver-verify?referer=/IPX-001</body></html>`

	rt := &statusRoundTripper{
		status:    http.StatusFound,
		body:      challengeHTML,
		finalPath: "/doc/driver-verify",
	}

	client := resty.New()
	client.SetTransport(rt)

	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     "https://www.javbus.com",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}

	_, _, err := scraper.fetchPageCtx(context.Background(), "https://www.javbus.com/CHL-001")
	require.Error(t, err)
}

func TestFetchPageCtx_Miss_CloudflareChallenge(t *testing.T) {
	cfHTML := `<html><body><title>Just a moment...</title><p>Cloudflare attention required. Checking your browser before accessing. DDoS protection by Cloudflare. Ray ID: abc123. cf-ray: xyz. /cdn-cgi/ path.</p></body></html>`

	rt := &javbusRoundTripper{
		responses: map[string]string{
			"https://www.javbus.com/CF-001": cfHTML,
		},
	}

	client := resty.New()
	client.SetTransport(rt)

	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     "https://www.javbus.com",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}

	_, _, err := scraper.fetchPageCtx(context.Background(), "https://www.javbus.com/CF-001")
	require.Error(t, err)
}

// --- fetchPageCtx: JavBus driver-verify in body ---

func TestApplyLanguageToURL_Miss(t *testing.T) {
	scraper := &scraper{BaseScraper: scraperutil.BaseScraper{BaseURL: "https://www.javbus.com"}, language: "en"}
	assert.Contains(t, scraper.applyLanguageToURL("https://www.javbus.com/IPX-535"), "/en/")

	scraper.language = "ja"
	assert.Contains(t, scraper.applyLanguageToURL("https://www.javbus.com/IPX-535"), "/ja/")

	// URL already has language prefix
	scraper.language = "en"
	result := scraper.applyLanguageToURL("https://www.javbus.com/ja/IPX-535")
	assert.Contains(t, result, "/en/")

	// Invalid URL - should return as-is
	result = scraper.applyLanguageToURL("://invalid")
	assert.Equal(t, "://invalid", result)
}

func TestIsLikelyImageURL_Miss_EdgeCases(t *testing.T) {
	assert.False(t, isLikelyImageURL(""))
	assert.False(t, isLikelyImageURL("://invalid"))
	assert.True(t, isLikelyImageURL("https://example.com/image.jpg"))
	assert.True(t, isLikelyImageURL("https://example.com/image.JPEG"))
	assert.True(t, isLikelyImageURL("https://example.com/image.png"))
	assert.True(t, isLikelyImageURL("https://example.com/image.webp"))
	assert.True(t, isLikelyImageURL("https://example.com/image.gif"))
	assert.True(t, isLikelyImageURL("https://example.com/image.bmp"))
	assert.True(t, isLikelyImageURL("https://example.com/image.avif"))
	assert.False(t, isLikelyImageURL("https://example.com/image.mp4"))
	assert.False(t, isLikelyImageURL("https://example.com/image.html"))
}

// --- extractScreenshotURLs: fallback to data-src ---

// --- Search: non-200 detail page status ---

type statusRoundTripper struct {
	status    int
	body      string
	finalPath string
}

func (rt *statusRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	resp := &http.Response{
		StatusCode: rt.status,
		Header:     http.Header{"Content-Type": []string{"text/html; charset=UTF-8"}},
		Body:       io.NopCloser(strings.NewReader(rt.body)),
		Request:    req,
	}
	// Simulate a redirect by setting the final URL path
	if rt.finalPath != "" {
		finalURL := *req.URL
		finalURL.Path = rt.finalPath
		resp.Request = req.Clone(req.Context())
		resp.Request.URL = &finalURL
	}
	return resp, nil
}

// A primed limiter exercises cancellation while actually waiting, not HTTP failure.
func TestGetURLCtx_Miss_RateLimitCancelled(t *testing.T) {
	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      newCancelledFixtureClient(t, map[string]int{}),
			Enabled:     true,
			BaseURL:     "https://www.javbus.com",
			RateLimiter: ratelimit.NewLimiter(10 * time.Second),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}
	require.NoError(t, scraper.RateLimiter.Wait(context.Background()))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	_, err := scraper.GetURL(ctx, "CNC-001")
	require.Error(t, err)
	require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestPerformerNamesNormalizeWhitespaceWithoutEmptyEntries(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<div id="info"><a href="/star/1">&#x3000;&nbsp;&#9;</a><a href="/star/1"> Solo </a><a href="/star/1"> Ada&nbsp;Van&#x2009;Example </a><a href="/star/1">花子</a><a href="/star/1">Solo</a><a href="/star/1">&#x200b;</a></div>`))
	require.NoError(t, err)
	got := extractActresses(doc, "")
	require.Equal(t, []models.ActressInfo{
		{FirstName: "Solo"},
		{FirstName: "Ada", LastName: "Van Example"},
		{JapaneseName: "花子"},
		{FirstName: "\u200b"},
	}, got)
}

func TestRejectedHTMLPublicRoutes(t *testing.T) {
	rejected := strings.Repeat("<dl>", 511)
	_, err := goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 510)))
	require.NoError(t, err)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(rejected))
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	for _, search := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "search"}[search], func(t *testing.T) {
			s := newScraper(&models.ScraperSettings{Enabled: true, Language: "ja"}, nil, models.FlareSolverrConfig{})
			calls := 0
			s.Client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, "/ja/ABC-123", r.URL.Path)
				return &http.Response{StatusCode: 200, Header: make(http.Header), Request: r, Body: io.NopCloser(strings.NewReader(rejected))}, nil
			}))
			var result *models.ScraperResult
			var err error
			if search {
				result, err = s.Search(context.Background(), "https://www.javbus.com/ABC-123")
			} else {
				result, err = s.ScrapeURL(context.Background(), "https://www.javbus.com/ABC-123")
			}
			require.Nil(t, result)
			require.ErrorContains(t, err, "failed to parse JavBus detail page")
			require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
			require.Equal(t, 1, calls)
		})
	}
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	require.Empty(t, s.findDetailURL(rejected, "https://www.javbus.com", "ABC-123"))
}

func TestEmptyHTMLAttributesDoNotCreateMediaOrDetailURLs(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	require.Empty(t, s.findDetailURL(`<a class="movie-box" href="">empty</a>`, "https://www.javbus.com", "ABC-123"))
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<a class="sample-box" href=" "></a><a class="sample-box"><img data-original="https://example.com/valid.jpg"></a>`))
	require.NoError(t, err)
	require.Equal(t, []string{"https://example.com/valid.jpg"}, extractScreenshotURLs(doc, "https://www.javbus.com"))
}

func TestScraperSettingsRejectInvalidLanguageAndHost(t *testing.T) {
	require.ErrorContains(t, validateScraperSettings(&models.ScraperSettings{Language: "fr"}), "language must be")
	require.Error(t, validateScraperSettings(&models.ScraperSettings{Language: "ja", BaseURL: "https://untrusted.example"}))
}

func TestLanguageOnlyURLHasNoMovieID(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	id, err := s.ExtractIDFromURL("https://www.javbus.com/ja/")
	require.Empty(t, id)
	require.EqualError(t, err, "URL has no ID path segment, not a detail page")
}

func TestSearchPropagatesCanceledDetailRequest(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	calls := 0
	s.Client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		require.ErrorIs(t, req.Context().Err(), context.Canceled)
		return nil, req.Context().Err()
	}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := s.Search(ctx, "https://www.javbus.com/ABC-123")
	require.Nil(t, result)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorContains(t, err, "failed to fetch JavBus detail page")
	require.Equal(t, 1, calls)
}

func TestSearch_OpaqueResultAndCoverFallbacks(t *testing.T) {
	const (
		baseURL       = "https://www.javbus.org"
		searchURL     = baseURL + "/search/ABC-123&type=0&parent=uc"
		uncensoredURL = baseURL + "/uncensored/search/ABC-123&type=0&parent=uc"
		detailURL     = baseURL + "/ja/detail/opaque-fixture"
		uniqueResult  = `<a class="movie-box" href="/detail/opaque-fixture" title="Fixture result"><date>ABC-123</date></a>`
	)

	for _, tt := range []struct {
		name         string
		searchHTML   string
		coverHTML    string
		wantCover    string
		wantNotFound bool
	}{
		{
			name:       "blank preferred attributes use later cover",
			searchHTML: uniqueResult,
			coverHTML: `<a class="bigImage" href=" "><img src=" "></a>
<div id="cover"><img src="/fixtures/cover.png"></div>`,
			wantCover: baseURL + "/fixtures/cover.png",
		},
		{
			name:       "nonblank preferred cover keeps precedence",
			searchHTML: uniqueResult,
			coverHTML: `<a class="bigImage" href="/fixtures/preferred.png"><img src="/fixtures/thumbnail.png"></a>
<div id="cover"><img src="/fixtures/cover.png"></div>`,
			wantCover: baseURL + "/fixtures/preferred.png",
		},
		{
			name: "ambiguous opaque results do not fetch details or media",
			searchHTML: `<a class="movie-box" href="/detail/first-fixture" title="First fixture"></a>
<a class="movie-box" href="/detail/second-fixture" title="Second fixture"></a>`,
			wantNotFound: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			settings := models.ScraperSettings{
				Enabled: true, Language: "ja", BaseURL: baseURL, RateLimit: 0, RetryCount: 0,
			}
			require.NoError(t, settings.Validate("javbus"))
			require.NoError(t, validateScraperSettings(&settings))
			s := newScraper(&settings, nil, models.FlareSolverrConfig{})
			t.Cleanup(func() { require.NoError(t, s.Close()) })

			responses := map[string]string{searchURL: tt.searchHTML}
			wantRequests := []string{searchURL, detailURL}
			if tt.wantNotFound {
				responses[uncensoredURL] = tt.searchHTML
				wantRequests = []string{searchURL, uncensoredURL}
			} else {
				responses[detailURL] = `<html><head><title>ABC-123 Quiet River - JavBus</title></head><body>` + tt.coverHTML + `</body></html>`
			}
			// This owned exact-route fixture never dials. Unconfigured requests
			// return 404 and remain visible in the complete URL/method ledgers.
			transport := &javbusRoundTripper{responses: responses}
			var methods []string
			s.Client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				methods = append(methods, req.Method)
				return transport.RoundTrip(req)
			}))

			result, err := s.Search(context.Background(), "ABC-123")
			require.Equal(t, wantRequests, transport.lastReqs, "no extra search, detail, or media requests")
			require.Equal(t, []string{http.MethodGet, http.MethodGet}, methods)
			if tt.wantNotFound {
				require.Nil(t, result)
				require.Error(t, err)
				scraperErr, ok := models.AsScraperError(err)
				require.True(t, ok, "expected typed scraper not-found, got %v", err)
				require.Equal(t, models.ScraperErrorKindNotFound, scraperErr.Kind)
				return
			}

			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, "ABC-123", result.ID)
			require.Equal(t, "ABC-123", result.ContentID)
			require.Equal(t, "Quiet River", result.Title)
			require.Equal(t, "Quiet River", result.OriginalTitle)
			require.Equal(t, "javbus", result.Source)
			require.Equal(t, "ja", result.Language)
			require.Equal(t, detailURL, result.SourceURL)
			require.Equal(t, tt.wantCover, result.CoverURL)
			require.Equal(t, tt.wantCover, result.PosterURL)
			require.True(t, result.ShouldCropPoster)
			require.Empty(t, result.ScreenshotURL)
			require.Empty(t, result.TrailerURL)
		})
	}
}

func TestSearch_RejectsDetailPageForAnotherTitle(t *testing.T) {
	const baseURL = "https://www.javbus.org"
	settings := models.ScraperSettings{Enabled: true, Language: "ja", BaseURL: baseURL}
	s := newScraper(&settings, nil, models.FlareSolverrConfig{})
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	// The search card names the request, but the page behind it is another title.
	s.Client.SetTransport(&javbusRoundTripper{responses: map[string]string{
		baseURL + "/search/BF-342&type=0&parent=uc": `<a class="movie-box" href="/BF-342"><date>BF-342</date></a>`,
		baseURL + "/ja/BF-342": `<html><head><title>ABF-342 Other - JavBus</title></head><body>` +
			`<p><span class="header">識別碼:</span> <span>ABF-342</span></p></body></html>`,
	}})

	result, err := s.Search(context.Background(), "BF-342")

	require.Nil(t, result)
	se, ok := models.AsScraperError(err)
	require.True(t, ok, "error %v", err)
	assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
}

// TestIsInvalidActressNameV3 tests isInvalidActressName
func TestIsInvalidActressNameV3(t *testing.T) {
	assert.True(t, isInvalidActressName(""))
	assert.True(t, isInvalidActressName("出演者"))
	assert.True(t, isInvalidActressName("<script>"))
	assert.False(t, isInvalidActressName("Valid Name"))
}

// TestExtractIDFromURLV4 tests URL ID extraction
func TestExtractIDFromURLV4(t *testing.T) {
	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Enabled:  true,
			BaseURL:  "https://www.javbus.com",
			Settings: models.ScraperSettings{Enabled: true},
		},
	}

	tests := []struct {
		name        string
		url         string
		expected    string
		expectError bool
	}{
		{"standard detail", "https://www.javbus.com/ABC-123", "ABC-123", false},
		{"with language prefix", "https://www.javbus.com/en/ABC-123", "ABC-123", false},
		{"ja prefix", "https://www.javbus.com/ja/ABC-123", "ABC-123", false},
		{"no path", "https://www.javbus.com", "", true},
		{"invalid URL", "://bad", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, err := s.ExtractIDFromURL(tt.url)
			if tt.expectError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tt.expected, id)
			}
		})
	}
}

// Helper functions for building HTML test fixtures

// TestGetURLV5_EmptyID tests GetURL with empty ID
func TestGetURLV5_EmptyID(t *testing.T) {
	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      resty.New(),
			Enabled:     true,
			BaseURL:     "https://www.javbus.com",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}

	_, err := s.GetURL(context.Background(), "")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "empty")
}

// TestSearchV5_WithHTTPError tests Search when detail page returns error
func TestSearchV5_WithHTTPError(t *testing.T) {
	searchHTML := `<html><body>
<a class="movie-box" href="/ERR-001" title="ERR-001"><date>ERR-001</date></a>
</body></html>`

	callCount := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		if strings.Contains(r.URL.Path, "search") {
			fmt.Fprint(w, searchHTML)
			return
		}
		// Detail page returns 500
		w.WriteHeader(500)
	}))
	defer ts.Close()

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      resty.New().SetBaseURL(ts.URL),
			Enabled:     true,
			BaseURL:     ts.URL,
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
		language: "ja",
	}

	result, err := s.Search(context.Background(), "ERR-001")
	assert.Nil(t, result)
	assert.Error(t, err)
}
