package javbus

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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

const detailPageHTML = `<!DOCTYPE html><html><head><title>ABC-123</title></head><body><div class="container"><h3>ABC-123 标题</h3><div id="info"><p><span class="header">品番:</span> <a href="/">ABC-123</a></p><p><span class="header">発売日:</span> 2024-01-15</p><p><span class="header">収録時間:</span> 120</p><p><span class="header">監督:</span> Director</p><p><span class="header">メーカー:</span> <a href="/">Maker</a></p><p><span class="header">レーベル:</span> <a href="/">Label</a></p><p><span class="header">ジャンル:</span> <a href="/">G1</a> <a href="/">G2</a></p><p><span class="header">出演者:</span> <a href="/">Actress A</a></p></div><a class="bigImage" href="https://example.com/cover.jpg"><img src="https://example.com/cover.jpg" title="ABC-123"></a></div></body></html>`

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func htmlResp(req *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"text/html; charset=UTF-8"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}
}

func mustDoc(t *testing.T, html string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)
	return doc
}

func newJBScraper(baseURL string, rt http.RoundTripper, wait time.Duration) *scraper {
	c := resty.New().SetRetryCount(0).SetTimeout(5 * time.Second)
	if rt != nil {
		c.SetTransport(rt)
	}
	return &scraper{BaseScraper: scraperutil.BaseScraper{Client: c, Enabled: true, BaseURL: baseURL, RateLimiter: ratelimit.NewLimiter(wait), Settings: models.ScraperSettings{Enabled: true, Language: "ja", BaseURL: baseURL}}, language: "ja"}
}

func newServer(t *testing.T, fn http.HandlerFunc) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(fn)
	t.Cleanup(ts.Close)
	return ts
}

func proxyToServer(srv *httptest.Server) *scraper {
	return newJBScraper("https://www.javbus.com", roundTripFunc(func(req *http.Request) (*http.Response, error) {
		p := req.Clone(req.Context())
		p.URL.Scheme, p.URL.Host, p.Host = "http", srv.Listener.Addr().String(), srv.Listener.Addr().String()
		resp, err := http.DefaultTransport.RoundTrip(p)
		if resp != nil {
			resp.Request = req
		}
		return resp, err
	}), 0)
}

func mapTransport(responses map[string]string, reqs *[]string) http.RoundTripper {
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if reqs != nil {
			*reqs = append(*reqs, req.URL.String())
		}
		if body, ok := responses[req.URL.String()]; ok {
			return htmlResp(req, 200, body), nil
		}
		return htmlResp(req, 404, "not found"), nil
	})
}

func assertErrKind(t *testing.T, err error, want models.ScraperErrorKind) {
	t.Helper()
	se, ok := models.AsScraperError(err)
	require.True(t, ok, "err = %v", err)
	assert.Equal(t, want, se.Kind)
}

func TestExtractors(t *testing.T) {
	assert.Equal(t, []string{"https://pics.dmm.co.jp/digital/video/abc001/abc001jp-1.jpg", "https://pics.dmm.co.jp/digital/video/abc001/abc001jp-2.jpg"},
		extractScreenshotURLs(mustDoc(t, `<div id="sample-waterfall"><a class="sample-box" href="https://pics.dmm.co.jp/digital/video/abc001/abc001jp-1.jpg"></a><a class="sample-box" href="https://pics.dmm.co.jp/digital/video/abc001/abc001jp-2.jpg"></a></div>`), "https://www.javbus.com/ja/ABC-001"))
	assert.Equal(t, []string{"https://www.javbus.com/pics/sample/abc_1.jpg", "https://www.javbus.com/pics/sample/abc_2.jpg"},
		extractScreenshotURLs(mustDoc(t, `<div id="sample-waterfall"><div class="photo-frame"><img src="/pics/sample/abc_1.jpg"></div><div class="photo-frame"><img data-src="/pics/sample/abc_2.jpg"></div></div>`), "https://www.javbus.com/ja/ABC-001"))
	assert.Equal(t, []string{"https://example.com/valid.jpg"}, extractScreenshotURLs(mustDoc(t, `<a class="sample-box" href=" "></a><a class="sample-box"><img data-original="https://example.com/valid.jpg"></a>`), "https://www.javbus.com"))

	assert.Empty(t, extractActresses(mustDoc(t, `<div id="avatar-waterfall"><a class="avatar-box" href="/star/1"><span>画像を拡大</span></a><a class="avatar-box" href="/star/2"><span><img</span></a><a class="avatar-box" href="/star/3"><span><i</span></a></div>`), ""))
	assert.Equal(t, []models.ActressInfo{{JapaneseName: "河合あすな", ThumbURL: "https://img.example/star.jpg"}},
		extractActresses(mustDoc(t, `<div id="avatar-waterfall"><a class="avatar-box" href="/star/abc"><img src="https://img.example/star.jpg" title="河合あすな"></a></div>`), ""))
	assert.Equal(t, []models.ActressInfo{{FirstName: "Solo"}, {FirstName: "Ada", LastName: "Van Example"}, {JapaneseName: "花子"}, {FirstName: "\u200b"}},
		extractActresses(mustDoc(t, `<div id="info"><a href="/star/1">&#x3000;&nbsp;&#9;</a><a href="/star/1"> Solo </a><a href="/star/1"> Ada&nbsp;Van&#x2009;Example </a><a href="/star/1">花子</a><a href="/star/1">Solo</a><a href="/star/1">&#x200b;</a></div>`), ""))

	for _, tc := range [][2]string{{`<a class="bigImage"><img data-src="/pics/cover/abc_b.jpg"></a>`, "https://www.javbus.com/pics/cover/abc_b.jpg"}, {`<div id="cover"><img data-original="/pics/cover/def_b.jpg"></div>`, "https://www.javbus.com/pics/cover/def_b.jpg"}} {
		assert.Equal(t, tc[1], extractCoverURL(mustDoc(t, tc[0]), "https://www.javbus.com/IPX-535"))
	}
	assert.Equal(t, []string{"G1", "G2", "G3"}, extractGenres(mustDoc(t, `<div id="genre-toggle"><a>G1</a><a>G2</a></div><div id="info"><a href="/genre/abc">G3</a></div>`)))
	assert.Equal(t, []string{"G1", "G2"}, extractGenres(mustDoc(t, `<div id="genre-toggle"><a>G1</a><a>G2</a><a>G1</a></div>`)))
	assert.Equal(t, "https://www.javbus.com/trailer.mp4", extractTrailerURL(mustDoc(t, `<video><source src="https://www.javbus.com/trailer.mp4"></video>`)))

	for s, want := range map[string]bool{`age verification javbus`: true, `/doc/driver-verify`: true, `Normal page`: false, "": false} {
		assert.Equal(t, want, isJavbusChallengePage(s))
	}
	for s, want := range map[string]bool{"": true, "出演者": true, "<script>": true, "Valid": false} {
		assert.Equal(t, want, isInvalidActressName(s))
	}
	for _, u := range []string{"https://e.com/a.jpg", "https://e.com/a.JPEG", "https://e.com/a.png", "https://e.com/a.webp", "https://e.com/a.gif", "https://e.com/a.bmp", "https://e.com/a.avif"} {
		assert.True(t, isLikelyImageURL(u), u)
	}
	for _, u := range []string{"", "://bad", "https://e.com/a.mp4", "https://e.com/a.html"} {
		assert.False(t, isLikelyImageURL(u), u)
	}
	s := newScraper(&models.ScraperSettings{Enabled: true, RateLimit: 100}, nil, models.FlareSolverrConfig{})
	res, err := s.ParseHTML(mustDoc(t, `<div id="info"><p>Other: v</p></div>`), "https://www.javbus.com/unknown")
	require.NoError(t, err)
	assert.Empty(t, res.ID)
	assert.Empty(t, s.findDetailURL(`<a class="movie-box" href="">empty</a>`, "https://www.javbus.com", "ABC-123"))

	ls := &scraper{BaseScraper: scraperutil.BaseScraper{BaseURL: "https://www.javbus.com"}, language: "en"}
	assert.Contains(t, ls.applyLanguageToURL("https://www.javbus.com/IPX-535"), "/en/")
	assert.Contains(t, ls.applyLanguageToURL("https://www.javbus.com/ja/IPX-535"), "/en/")
	ls.language = "ja"
	assert.Contains(t, ls.applyLanguageToURL("https://www.javbus.com/IPX-535"), "/ja/")
	assert.Equal(t, "://invalid", ls.applyLanguageToURL("://invalid"))
}

func TestSettingsProxyAndExtractID(t *testing.T) {
	require.ErrorContains(t, validateScraperSettings(&models.ScraperSettings{Language: "fr"}), "language must be")
	require.Error(t, validateScraperSettings(&models.ScraperSettings{Language: "ja", BaseURL: "https://untrusted.example"}))
	s := &scraper{BaseScraper: scraperutil.BaseScraper{BaseURL: "https://www.javbus.com", Enabled: true}}
	for host, want := range map[string]bool{"javbus.com": true, "javbus.org": true, "sub.javbus.com": true, "": false, "example.com": false} {
		_, _, ok := s.ResolveDownloadProxyForHost(host)
		assert.Equal(t, want, ok, host)
	}
	for _, tt := range [][3]string{
		{"https://www.javbus.com/ABC-123", "ABC-123", ""}, {"https://www.javbus.com/en/ABC-123", "ABC-123", ""},
		{"https://www.javbus.com/ja/ABC-123", "ABC-123", ""}, {"https://www.javbus.com/en/ABC-123/extra", "", "multiple path segments"},
		{"https://www.javbus.com/ja/", "", "URL has no ID path segment"}, {"https://www.javbus.com", "", "URL has no path"},
		{"://bad", "", "failed to parse URL"},
	} {
		id, err := s.ExtractIDFromURL(tt[0])
		if tt[2] != "" {
			require.ErrorContains(t, err, tt[2], tt[0])
			assert.Empty(t, id)
		} else {
			require.NoError(t, err, tt[0])
			assert.Equal(t, tt[1], id)
		}
	}
}

func TestGetURLAndFetchErrors(t *testing.T) {
	for _, status := range []int{403, 451, 429, 503} {
		var hits atomic.Int32
		srv := newServer(t, func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(status) })
		_, err := newJBScraper(srv.URL, nil, 0).GetURL(context.Background(), "IPX-535")
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, status, se.StatusCode)
		if status != 503 {
			assert.Equal(t, int32(1), hits.Load())
		}
	}
	_, err := newJBScraper("https://javbus.local", roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("dial tcp failed") }), 0).GetURL(context.Background(), "IPX-535")
	require.ErrorContains(t, err, "dial tcp failed")
	_, err = newJBScraper("https://www.javbus.com", nil, 0).GetURL(context.Background(), "")
	require.ErrorContains(t, err, "empty")

	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `<title>Age Verification JavBus - JavBus</title>`)
	})
	_, err = newJBScraper(srv.URL, nil, 0).GetURL(context.Background(), "ABC-123")
	assertErrKind(t, err, models.ScraperErrorKindBlocked)
	_, _, err = newJBScraper("https://www.javbus.com", roundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp := htmlResp(req, 302, `/doc/driver-verify?referer=/IPX-001`)
		final := *req.URL
		final.Path = "/doc/driver-verify"
		resp.Request = req.Clone(req.Context())
		resp.Request.URL = &final
		return resp, nil
	}), 0).fetchPageCtx(context.Background(), "https://www.javbus.com/CHL-001")
	require.Error(t, err)
	_, _, err = newJBScraper("https://www.javbus.com", mapTransport(map[string]string{
		"https://www.javbus.com/CF-001": `<title>Just a moment...</title>Cloudflare attention required. Checking your browser before accessing. DDoS protection by Cloudflare. Ray ID: abc. cf-ray: xyz. /cdn-cgi/`,
	}, nil), 0).fetchPageCtx(context.Background(), "https://www.javbus.com/CF-001")
	require.Error(t, err)

	s := newJBScraper("https://www.javbus.com", roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Error("unexpected HTTP request")
		return nil, context.Canceled
	}), 10*time.Second)
	require.NoError(t, s.RateLimiter.Wait(context.Background()))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	_, err = s.GetURL(ctx, "CNC-001")
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestSearchAndScrapeURL(t *testing.T) {
	okSrv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		_, _ = fmt.Fprint(w, detailPageHTML)
	})
	res, err := proxyToServer(okSrv).ScrapeURL(context.Background(), "https://www.javbus.com/ABC-123")
	require.NoError(t, err)
	assert.Equal(t, []string{"ABC-123", "https://www.javbus.com/ja/ABC-123"}, []string{res.ID, res.SourceURL})
	_, err = proxyToServer(okSrv).ScrapeURL(context.Background(), "https://example.com/ABC-123")
	assert.Error(t, err)
	_, err = newScraper(&models.ScraperSettings{Enabled: false}, nil, models.FlareSolverrConfig{}).Search(context.Background(), "ABC-123")
	assert.ErrorContains(t, err, "disabled")

	errSrv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "search") {
			_, _ = fmt.Fprint(w, `<a class="movie-box" href="/ERR-001"><date>ERR-001</date></a>`)
			return
		}
		w.WriteHeader(500)
	})
	_, err = proxyToServer(errSrv).ScrapeURL(context.Background(), "https://www.javbus.com/ABC-123")
	require.Error(t, err)
	res, err = newJBScraper(errSrv.URL, nil, 0).Search(context.Background(), "ERR-001")
	assert.Nil(t, res)
	assert.Error(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = proxyToServer(errSrv).ScrapeURL(ctx, "https://www.javbus.com/ABC-123")
	require.Error(t, err)
	_, err = proxyToServer(errSrv).Search(ctx, "ABC-123")
	require.Error(t, err)
	calls := 0
	res, err = newJBScraper("https://www.javbus.com", roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		require.ErrorIs(t, req.Context().Err(), context.Canceled)
		return nil, req.Context().Err()
	}), 0).Search(ctx, "https://www.javbus.com/ABC-123")
	require.Nil(t, res)
	require.ErrorContains(t, err, "failed to fetch JavBus detail page")
	require.Equal(t, 1, calls)

	const (
		baseURL       = "https://www.javbus.org"
		searchURL     = baseURL + "/search/ABC-123&type=0&parent=uc"
		uncensoredURL = baseURL + "/uncensored/search/ABC-123&type=0&parent=uc"
		detailURL     = baseURL + "/ja/detail/opaque-fixture"
		uniqueResult  = `<a class="movie-box" href="/detail/opaque-fixture"><date>ABC-123</date></a>`
	)
	for _, tt := range []struct {
		searchHTML, coverHTML, wantCover string
		wantNotFound                     bool
	}{
		{uniqueResult, `<a class="bigImage" href=" "><img src=" "></a><div id="cover"><img src="/fixtures/cover.png"></div>`, baseURL + "/fixtures/cover.png", false},
		{uniqueResult, `<a class="bigImage" href="/fixtures/preferred.png"><img src="/fixtures/thumbnail.png"></a><div id="cover"><img src="/fixtures/cover.png"></div>`, baseURL + "/fixtures/preferred.png", false},
		{`<a class="movie-box" href="/detail/first"></a><a class="movie-box" href="/detail/second"></a>`, "", "", true},
	} {
		settings := models.ScraperSettings{Enabled: true, Language: "ja", BaseURL: baseURL}
		require.NoError(t, settings.Validate("javbus"))
		require.NoError(t, validateScraperSettings(&settings))
		s := newScraper(&settings, nil, models.FlareSolverrConfig{})
		responses := map[string]string{searchURL: tt.searchHTML}
		wantReqs := []string{searchURL, detailURL}
		if tt.wantNotFound {
			responses[uncensoredURL], wantReqs = tt.searchHTML, []string{searchURL, uncensoredURL}
		} else {
			responses[detailURL] = `<title>ABC-123 Quiet River - JavBus</title>` + tt.coverHTML
		}
		var gotReqs []string
		s.Client.SetTransport(mapTransport(responses, &gotReqs))
		res, err := s.Search(context.Background(), "ABC-123")
		require.NoError(t, s.Close())
		require.Equal(t, wantReqs, gotReqs)
		if tt.wantNotFound {
			require.Nil(t, res)
			assertErrKind(t, err, models.ScraperErrorKindNotFound)
			continue
		}
		require.NoError(t, err)
		assert.Equal(t, []string{"ABC-123", "ABC-123", "Quiet River", "Quiet River", "javbus", "ja", detailURL, tt.wantCover, tt.wantCover},
			[]string{res.ID, res.ContentID, res.Title, res.OriginalTitle, res.Source, res.Language, res.SourceURL, res.CoverURL, res.PosterURL})
		require.True(t, res.ShouldCropPoster)
		require.Empty(t, res.ScreenshotURL)
		require.Empty(t, res.TrailerURL)
	}

	ws := newScraper(&models.ScraperSettings{Enabled: true, Language: "ja", BaseURL: baseURL}, nil, models.FlareSolverrConfig{})
	t.Cleanup(func() { require.NoError(t, ws.Close()) })
	ws.Client.SetTransport(mapTransport(map[string]string{
		baseURL + "/search/BF-342&type=0&parent=uc": `<a class="movie-box" href="/BF-342"><date>BF-342</date></a>`,
		baseURL + "/ja/BF-342":                      `<title>ABF-342 Other - JavBus</title><p><span class="header">識別碼:</span> <span>ABF-342</span></p>`,
	}, nil))
	res, err = ws.Search(context.Background(), "BF-342")
	require.Nil(t, res)
	assertErrKind(t, err, models.ScraperErrorKindNotFound)
}

func TestRejectedHTMLPublicRoutes(t *testing.T) {
	rejected := strings.Repeat("<dl>", 511)
	_, err := goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 510)))
	require.NoError(t, err)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(rejected))
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	for _, search := range []bool{false, true} {
		calls := 0
		s := newJBScraper("https://www.javbus.com", roundTripFunc(func(r *http.Request) (*http.Response, error) {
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
	}
	require.Empty(t, newJBScraper("https://www.javbus.com", nil, 0).findDetailURL(rejected, "https://www.javbus.com", "ABC-123"))
}

func TestDetailPageMetadata(t *testing.T) {
	res, err := newJBScraper("https://www.javbus.com", nil, 0).ParseHTML(mustDoc(t, `<head><title>IPX-535 Title - JavBus</title><meta name="description" content="【発売日】2020-09-12，【収録時間】120分，(IPX-535)Title"></head>
<p class="star-show"><span class="header">出演者</span>:</p><ul><div id="star_r62" class="star-box"><li><a href="https://www.javbus.com/ja/star/r62"><img src="/pics/actress/r62_a.jpg" title="桜空もも"></a><div class="star-name"><a href="https://www.javbus.com/ja/star/r62" title="桜空もも">桜空もも</a></div></li></div>
<div id="star_x1" class="star-box"><li><a href="https://www.javbus.com/ja/star/x1"><img src="/pics/actress/nowprinting.gif" title="新人"></a></li></div></ul>`), "https://www.javbus.com/ja/IPX-535")
	require.NoError(t, err)
	assert.Empty(t, res.Description)
	assert.Equal(t, []models.ActressInfo{{JapaneseName: "桜空もも", ThumbURL: "https://www.javbus.com/pics/actress/r62_a.jpg"}, {JapaneseName: "新人"}}, res.Actresses)
}
