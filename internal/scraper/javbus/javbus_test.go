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

const detailPageHTML = `<!DOCTYPE html><html><head><title>ABC-123</title></head><body><div class="container"><h3>ABC-123 标题</h3><div id="info"><p><span class="header">品番:</span> <a href="/">ABC-123</a></p><p><span class="header">発売日:</span> 2024-01-15</p><p><span class="header">収録時間:</span> 120</p><p><span class="header">監督:</span> Director Name</p><p><span class="header">メーカー:</span> <a href="/">Maker Name</a></p><p><span class="header">レーベル:</span> <a href="/">Label Name</a></p><p><span class="header">ジャンル:</span> <a href="/">Genre1</a> <a href="/">Genre2</a></p><p><span class="header">出演者:</span> <a href="/">Actress A</a></p></div><a class="bigImage" href="https://example.com/cover.jpg"><img src="https://example.com/cover.jpg" title="ABC-123"></a></div></body></html>`

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type javbusRoundTripper struct {
	responses map[string]string
	lastReqs  []string
}

func (rt *javbusRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.lastReqs = append(rt.lastReqs, req.URL.String())
	if body, ok := rt.responses[req.URL.String()]; ok {
		return htmlResp(req, http.StatusOK, body), nil
	}
	return htmlResp(req, http.StatusNotFound, "not found"), nil
}

type statusRoundTripper struct {
	status    int
	body      string
	finalPath string
}

func (rt *statusRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	resp := htmlResp(req, rt.status, rt.body)
	if rt.finalPath != "" {
		finalURL := *req.URL
		finalURL.Path = rt.finalPath
		resp.Request = req.Clone(req.Context())
		resp.Request.URL = &finalURL
	}
	return resp, nil
}

func htmlResp(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"text/html; charset=UTF-8"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func mustDoc(t *testing.T, html string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)
	return doc
}

func newTransportScraper(baseURL string, rt http.RoundTripper, wait time.Duration) *scraper {
	c := resty.New().SetRetryCount(0)
	if rt != nil {
		c.SetTransport(rt)
	}
	return &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      c,
			Enabled:     true,
			BaseURL:     baseURL,
			RateLimiter: ratelimit.NewLimiter(wait),
			Settings:    models.ScraperSettings{Enabled: true, Language: "ja", BaseURL: baseURL},
		},
		language: "ja",
	}
}

func newJBTestScraper(server *httptest.Server, enabled bool) *scraper {
	s := newTransportScraper("https://www.javbus.com", roundTripFunc(func(req *http.Request) (*http.Response, error) {
		p := req.Clone(req.Context())
		p.URL.Scheme, p.URL.Host, p.Host = "http", server.Listener.Addr().String(), server.Listener.Addr().String()
		return http.DefaultTransport.RoundTrip(p)
	}), 0)
	s.Enabled = enabled
	s.Settings.Enabled = enabled
	s.Client.SetTimeout(5 * time.Second)
	return s
}

func newServer(t *testing.T, fn http.HandlerFunc) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(fn)
	t.Cleanup(ts.Close)
	return ts
}

func newTestScraperWithServer(t *testing.T, ts *httptest.Server) *scraper {
	t.Helper()
	target, err := url.Parse(ts.URL)
	require.NoError(t, err)
	s := newScraper(&models.ScraperSettings{Enabled: true, Language: "ja", BaseURL: ts.URL}, nil, models.FlareSolverrConfig{})
	tr := ts.Client().Transport.(*http.Transport).Clone()
	tr.Proxy = nil
	t.Cleanup(tr.CloseIdleConnections)
	s.Client.SetRetryCount(0).SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || !((req.URL.Scheme == "https" && req.URL.Host == "www.javbus.com") || (req.URL.Scheme == target.Scheme && req.URL.Host == target.Host)) {
			return nil, fmt.Errorf("unexpected fixture request: %s %s", req.Method, req.URL)
		}
		if req.URL.RequestURI() != "/search/ABC-123&type=0&parent=uc" && req.URL.RequestURI() != "/ja/ABC-123" {
			return nil, fmt.Errorf("unexpected fixture path: %s", req.URL.RequestURI())
		}
		local := req.Clone(req.Context())
		local.URL.Scheme, local.URL.Host, local.Host = target.Scheme, target.Host, target.Host
		resp, err := tr.RoundTrip(local)
		if resp != nil {
			resp.Request = req
		}
		return resp, err
	}))
	return s
}

func TestExtractors(t *testing.T) {
	assert.Equal(t,
		[]string{"https://pics.dmm.co.jp/digital/video/abc001/abc001jp-1.jpg", "https://pics.dmm.co.jp/digital/video/abc001/abc001jp-2.jpg"},
		extractScreenshotURLs(mustDoc(t, `<div id="sample-waterfall"><a class="sample-box" href="https://pics.dmm.co.jp/digital/video/abc001/abc001jp-1.jpg"><img src="/pics/sample/abc_1.jpg" /></a><a class="sample-box" href="https://pics.dmm.co.jp/digital/video/abc001/abc001jp-2.jpg"><img src="/pics/sample/abc_2.jpg" /></a></div>`), "https://www.javbus.com/ja/ABC-001"),
	)
	assert.Equal(t,
		[]string{"https://www.javbus.com/pics/sample/abc_1.jpg", "https://www.javbus.com/pics/sample/abc_2.jpg"},
		extractScreenshotURLs(mustDoc(t, `<div id="sample-waterfall"><div class="photo-frame"><img src="/pics/sample/abc_1.jpg" /></div><div class="photo-frame"><img data-src="/pics/sample/abc_2.jpg" /></div></div>`), "https://www.javbus.com/ja/ABC-001"),
	)
	assert.Equal(t,
		[]string{"https://example.com/valid.jpg"},
		extractScreenshotURLs(mustDoc(t, `<a class="sample-box" href=" "></a><a class="sample-box"><img data-original="https://example.com/valid.jpg"></a>`), "https://www.javbus.com"),
	)

	assert.Empty(t, extractActresses(mustDoc(t, `<div id="star-div"><div id="avatar-waterfall"><a class="avatar-box" href="https://www.javbus.com/star/12no"><span>画像を拡大</span></a><a class="avatar-box" href="https://www.javbus.com/star/12np"><span><img</span></a><a class="avatar-box" href="https://www.javbus.com/star/12nq"><span><i</span></a></div></div>`), ""))
	got := extractActresses(mustDoc(t, `<div id="star-div"><div id="avatar-waterfall"><a class="avatar-box" href="https://www.javbus.com/star/abc"><div class="photo-frame"><img src="https://img.example/star.jpg" title="河合あすな"></div></a></div></div>`), "")
	require.Len(t, got, 1)
	assert.Equal(t, "河合あすな", got[0].JapaneseName)
	assert.Equal(t, "https://img.example/star.jpg", got[0].ThumbURL)
	assert.Equal(t, []models.ActressInfo{{FirstName: "Solo"}, {FirstName: "Ada", LastName: "Van Example"}, {JapaneseName: "花子"}, {FirstName: "\u200b"}},
		extractActresses(mustDoc(t, `<div id="info"><a href="/star/1">&#x3000;&nbsp;&#9;</a><a href="/star/1"> Solo </a><a href="/star/1"> Ada&nbsp;Van&#x2009;Example </a><a href="/star/1">花子</a><a href="/star/1">Solo</a><a href="/star/1">&#x200b;</a></div>`), ""))

	for _, tc := range []struct{ name, html, want string }{
		{"data-src", `<a class="bigImage"><img data-src="/pics/cover/abc_b.jpg"></a>`, "https://www.javbus.com/pics/cover/abc_b.jpg"},
		{"data-original", `<div id="cover"><img data-original="/pics/cover/def_b.jpg"></div>`, "https://www.javbus.com/pics/cover/def_b.jpg"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, extractCoverURL(mustDoc(t, tc.html), "https://www.javbus.com/IPX-535"))
		})
	}

	assert.Equal(t, []string{"Genre1", "Genre2", "Genre3"}, extractGenres(mustDoc(t, `<div id="genre-toggle"><a>Genre1</a><a>Genre2</a></div><div id="info"><a href="/genre/abc">Genre3</a></div>`)))
	assert.Equal(t, []string{"Genre1", "Genre2"}, extractGenres(mustDoc(t, `<div id="genre-toggle"><a>Genre1</a><a>Genre2</a><a>Genre1</a></div>`)))
	assert.Equal(t, "https://www.javbus.com/trailer.mp4", extractTrailerURL(mustDoc(t, `<video><source src="https://www.javbus.com/trailer.mp4"></video>`)))

	assert.True(t, isJavbusChallengePage(`<html>age verification javbus</html>`))
	assert.True(t, isJavbusChallengePage(`<html>/doc/driver-verify</html>`))
	assert.False(t, isJavbusChallengePage(`<html>Normal page</html>`))
	assert.False(t, isJavbusChallengePage(""))

	assert.True(t, isInvalidActressName(""))
	assert.True(t, isInvalidActressName("出演者"))
	assert.True(t, isInvalidActressName("<script>"))
	assert.False(t, isInvalidActressName("Valid Name"))

	for _, u := range []string{"https://example.com/image.jpg", "https://example.com/image.JPEG", "https://example.com/image.png", "https://example.com/image.webp", "https://example.com/image.gif", "https://example.com/image.bmp", "https://example.com/image.avif"} {
		assert.True(t, isLikelyImageURL(u), u)
	}
	for _, u := range []string{"", "://invalid", "https://example.com/image.mp4", "https://example.com/image.html"} {
		assert.False(t, isLikelyImageURL(u), u)
	}

	s := newScraper(&models.ScraperSettings{Enabled: true, RateLimit: 100}, nil, models.FlareSolverrConfig{})
	res, err := s.ParseHTML(mustDoc(t, `<html><div id="info"><p>Other: value</p></div></html>`), "https://www.javbus.com/unknown")
	require.NoError(t, err)
	assert.Equal(t, "", res.ID)
	assert.Empty(t, s.findDetailURL(`<a class="movie-box" href="">empty</a>`, "https://www.javbus.com", "ABC-123"))

	ls := &scraper{BaseScraper: scraperutil.BaseScraper{BaseURL: "https://www.javbus.com"}, language: "en"}
	assert.Contains(t, ls.applyLanguageToURL("https://www.javbus.com/IPX-535"), "/en/")
	ls.language = "ja"
	assert.Contains(t, ls.applyLanguageToURL("https://www.javbus.com/IPX-535"), "/ja/")
	ls.language = "en"
	assert.Contains(t, ls.applyLanguageToURL("https://www.javbus.com/ja/IPX-535"), "/en/")
	assert.Equal(t, "://invalid", ls.applyLanguageToURL("://invalid"))
}

func TestSettingsProxyAndExtractID(t *testing.T) {
	require.ErrorContains(t, validateScraperSettings(&models.ScraperSettings{Language: "fr"}), "language must be")
	require.Error(t, validateScraperSettings(&models.ScraperSettings{Language: "ja", BaseURL: "https://untrusted.example"}))

	s := &scraper{BaseScraper: scraperutil.BaseScraper{BaseURL: "https://www.javbus.com", Enabled: true}}
	for _, host := range []string{"javbus.com", "javbus.org", "sub.javbus.com"} {
		_, _, ok := s.ResolveDownloadProxyForHost(host)
		assert.True(t, ok, host)
	}
	for _, host := range []string{"", "example.com"} {
		_, _, ok := s.ResolveDownloadProxyForHost(host)
		assert.False(t, ok, host)
	}

	for _, tt := range []struct {
		url, want, errSub string
	}{
		{"https://www.javbus.com/ABC-123", "ABC-123", ""},
		{"https://www.javbus.com/en/ABC-123", "ABC-123", ""},
		{"https://www.javbus.com/ja/ABC-123", "ABC-123", ""},
		{"https://www.javbus.com/en/ABC-123/extra", "", "multiple path segments"},
		{"https://www.javbus.com/ja/", "", "URL has no ID path segment, not a detail page"},
		{"https://www.javbus.com", "", "URL has no path"},
		{"://bad", "", "failed to parse URL"},
	} {
		t.Run(tt.url, func(t *testing.T) {
			id, err := s.ExtractIDFromURL(tt.url)
			if tt.errSub != "" {
				require.ErrorContains(t, err, tt.errSub)
				assert.Empty(t, id)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.want, id)
			}
		})
	}
}

func TestGetURLAndFetchErrors(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusUnavailableForLegalReasons, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var hits atomic.Int32
			srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(status)
			})
			_, err := newTransportScraper(srv.URL, nil, 0).GetURL(context.Background(), "IPX-535")
			se, ok := models.AsScraperError(err)
			require.True(t, ok)
			assert.Equal(t, status, se.StatusCode)
			if status != http.StatusServiceUnavailable {
				assert.Equal(t, int32(1), hits.Load())
			}
		})
	}
	t.Run("transport error", func(t *testing.T) {
		s := newTransportScraper("https://javbus.local", roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("dial tcp failed")
		}), 0)
		_, err := s.GetURL(context.Background(), "IPX-535")
		require.ErrorContains(t, err, "dial tcp failed")
	})
	t.Run("empty id", func(t *testing.T) {
		_, err := newTransportScraper("https://www.javbus.com", nil, 0).GetURL(context.Background(), "")
		require.ErrorContains(t, err, "empty")
	})
	t.Run("challenge error", func(t *testing.T) {
		srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprint(w, `<html><head><title>Age Verification JavBus - JavBus</title></head></html>`)
		})
		_, err := newTransportScraper(srv.URL, nil, 0).GetURL(context.Background(), "ABC-123")
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, models.ScraperErrorKindBlocked, se.Kind)
	})
	t.Run("driver-verify and cloudflare", func(t *testing.T) {
		_, _, err := newTransportScraper("https://www.javbus.com", &statusRoundTripper{status: http.StatusFound, body: `<html><body>/doc/driver-verify?referer=/IPX-001</body></html>`, finalPath: "/doc/driver-verify"}, 0).fetchPageCtx(context.Background(), "https://www.javbus.com/CHL-001")
		require.Error(t, err)
		_, _, err = newTransportScraper("https://www.javbus.com", &javbusRoundTripper{responses: map[string]string{
			"https://www.javbus.com/CF-001": `<html><body><title>Just a moment...</title><p>Cloudflare attention required. Checking your browser before accessing. DDoS protection by Cloudflare. Ray ID: abc123. cf-ray: xyz. /cdn-cgi/ path.</p></body></html>`,
		}}, 0).fetchPageCtx(context.Background(), "https://www.javbus.com/CF-001")
		require.Error(t, err)
	})
	t.Run("rate limit cancelled", func(t *testing.T) {
		requests := make(map[string]int)
		t.Cleanup(func() { assert.Equal(t, map[string]int{}, requests) })
		s := newTransportScraper("https://www.javbus.com", roundTripFunc(func(req *http.Request) (*http.Response, error) {
			requests[req.Method+" "+req.URL.String()]++
			return nil, context.Canceled
		}), 10*time.Second)
		require.NoError(t, s.RateLimiter.Wait(context.Background()))
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		_, err := s.GetURL(ctx, "CNC-001")
		require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
		assert.ErrorIs(t, err, context.DeadlineExceeded)
	})
}

func TestSearchAndScrapeURL(t *testing.T) {
	t.Run("scrape url mock server", func(t *testing.T) {
		ts := newServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=UTF-8")
			_, _ = fmt.Fprint(w, detailPageHTML)
		})
		res, err := newTestScraperWithServer(t, ts).ScrapeURL(context.Background(), "https://www.javbus.com/ABC-123")
		require.NoError(t, err)
		assert.Equal(t, "ABC-123", res.ID)
		assert.Equal(t, "https://www.javbus.com/ja/ABC-123", res.SourceURL)
		_, err = newTestScraperWithServer(t, ts).ScrapeURL(context.Background(), "https://example.com/ABC-123")
		assert.Error(t, err)
	})
	t.Run("disabled search", func(t *testing.T) {
		_, err := newScraper(&models.ScraperSettings{Enabled: false}, nil, models.FlareSolverrConfig{}).Search(context.Background(), "ABC-123")
		assert.ErrorContains(t, err, "disabled")
	})
	t.Run("non-200 and cancellation", func(t *testing.T) {
		ts := newServer(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "search") {
				_, _ = fmt.Fprint(w, `<a class="movie-box" href="/ERR-001" title="ERR-001"><date>ERR-001</date></a>`)
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
		})
		_, err := newJBTestScraper(ts, true).ScrapeURL(context.Background(), "https://www.javbus.com/ABC-123")
		require.Error(t, err)
		res, err := newTransportScraper(ts.URL, nil, 0).Search(context.Background(), "ERR-001")
		assert.Nil(t, res)
		assert.Error(t, err)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err = newJBTestScraper(ts, true).ScrapeURL(ctx, "https://www.javbus.com/ABC-123")
		require.Error(t, err)
		_, err = newJBTestScraper(ts, true).Search(ctx, "ABC-123")
		require.Error(t, err)

		calls := 0
		s := newTransportScraper("https://www.javbus.com", roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			require.ErrorIs(t, req.Context().Err(), context.Canceled)
			return nil, req.Context().Err()
		}), 0)
		res, err = s.Search(ctx, "https://www.javbus.com/ABC-123")
		require.Nil(t, res)
		require.ErrorIs(t, err, context.Canceled)
		require.ErrorContains(t, err, "failed to fetch JavBus detail page")
		require.Equal(t, 1, calls)
	})

	t.Run("opaque result and cover fallbacks", func(t *testing.T) {
		const (
			baseURL       = "https://www.javbus.org"
			searchURL     = baseURL + "/search/ABC-123&type=0&parent=uc"
			uncensoredURL = baseURL + "/uncensored/search/ABC-123&type=0&parent=uc"
			detailURL     = baseURL + "/ja/detail/opaque-fixture"
			uniqueResult  = `<a class="movie-box" href="/detail/opaque-fixture" title="Fixture result"><date>ABC-123</date></a>`
		)
		for _, tt := range []struct {
			name, searchHTML, coverHTML, wantCover string
			wantNotFound                           bool
		}{
			{"blank preferred uses later", uniqueResult, `<a class="bigImage" href=" "><img src=" "></a><div id="cover"><img src="/fixtures/cover.png"></div>`, baseURL + "/fixtures/cover.png", false},
			{"preferred keeps precedence", uniqueResult, `<a class="bigImage" href="/fixtures/preferred.png"><img src="/fixtures/thumbnail.png"></a><div id="cover"><img src="/fixtures/cover.png"></div>`, baseURL + "/fixtures/preferred.png", false},
			{"ambiguous opaque results", `<a class="movie-box" href="/detail/first-fixture" title="First fixture"></a><a class="movie-box" href="/detail/second-fixture" title="Second fixture"></a>`, "", "", true},
		} {
			t.Run(tt.name, func(t *testing.T) {
				settings := models.ScraperSettings{Enabled: true, Language: "ja", BaseURL: baseURL}
				require.NoError(t, settings.Validate("javbus"))
				require.NoError(t, validateScraperSettings(&settings))
				s := newScraper(&settings, nil, models.FlareSolverrConfig{})
				t.Cleanup(func() { require.NoError(t, s.Close()) })

				responses := map[string]string{searchURL: tt.searchHTML}
				wantReqs := []string{searchURL, detailURL}
				if tt.wantNotFound {
					responses[uncensoredURL] = tt.searchHTML
					wantReqs = []string{searchURL, uncensoredURL}
				} else {
					responses[detailURL] = `<html><head><title>ABC-123 Quiet River - JavBus</title></head><body>` + tt.coverHTML + `</body></html>`
				}
				tr := &javbusRoundTripper{responses: responses}
				var methods []string
				s.Client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
					methods = append(methods, req.Method)
					return tr.RoundTrip(req)
				}))
				res, err := s.Search(context.Background(), "ABC-123")
				require.Equal(t, wantReqs, tr.lastReqs)
				require.Equal(t, []string{http.MethodGet, http.MethodGet}, methods)
				if tt.wantNotFound {
					require.Nil(t, res)
					se, ok := models.AsScraperError(err)
					require.True(t, ok)
					require.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
					return
				}
				require.NoError(t, err)
				require.Equal(t, "ABC-123", res.ID)
				require.Equal(t, "ABC-123", res.ContentID)
				require.Equal(t, "Quiet River", res.Title)
				require.Equal(t, "Quiet River", res.OriginalTitle)
				require.Equal(t, "javbus", res.Source)
				require.Equal(t, "ja", res.Language)
				require.Equal(t, detailURL, res.SourceURL)
				require.Equal(t, tt.wantCover, res.CoverURL)
				require.Equal(t, tt.wantCover, res.PosterURL)
				require.True(t, res.ShouldCropPoster)
				require.Empty(t, res.ScreenshotURL)
				require.Empty(t, res.TrailerURL)
			})
		}
	})

	t.Run("rejects detail page for another title", func(t *testing.T) {
		const baseURL = "https://www.javbus.org"
		s := newScraper(&models.ScraperSettings{Enabled: true, Language: "ja", BaseURL: baseURL}, nil, models.FlareSolverrConfig{})
		t.Cleanup(func() { require.NoError(t, s.Close()) })
		s.Client.SetTransport(&javbusRoundTripper{responses: map[string]string{
			baseURL + "/search/BF-342&type=0&parent=uc": `<a class="movie-box" href="/BF-342"><date>BF-342</date></a>`,
			baseURL + "/ja/BF-342":                      `<html><head><title>ABF-342 Other - JavBus</title></head><body><p><span class="header">識別碼:</span> <span>ABF-342</span></p></body></html>`,
		}})
		res, err := s.Search(context.Background(), "BF-342")
		require.Nil(t, res)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
	})
}

func TestRejectedHTMLPublicRoutes(t *testing.T) {
	rejected := strings.Repeat("<dl>", 511)
	_, err := goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 510)))
	require.NoError(t, err)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(rejected))
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	for _, search := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "search"}[search], func(t *testing.T) {
			calls := 0
			s := newTransportScraper("https://www.javbus.com", roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, "/ja/ABC-123", r.URL.Path)
				return htmlResp(r, 200, rejected), nil
			}), 0)
			var res *models.ScraperResult
			if search {
				res, err = s.Search(context.Background(), "https://www.javbus.com/ABC-123")
			} else {
				res, err = s.ScrapeURL(context.Background(), "https://www.javbus.com/ABC-123")
			}
			require.Nil(t, res)
			require.ErrorContains(t, err, "failed to parse JavBus detail page")
			require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
			require.Equal(t, 1, calls)
		})
	}
	require.Empty(t, newTransportScraper("https://www.javbus.com", nil, 0).findDetailURL(rejected, "https://www.javbus.com", "ABC-123"))
}
