package tokyohot

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func htmlResponse(req *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"text/html; charset=UTF-8"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}
}

func mustDoc(t *testing.T, html string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)
	return doc
}

func newServer(t *testing.T, fn http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(fn)
	t.Cleanup(srv.Close)
	return srv
}

func newTHScraper(baseURL string) *scraper {
	return newScraper(&models.ScraperSettings{Enabled: true, Language: "en", BaseURL: baseURL}, nil, models.FlareSolverrConfig{})
}

func newTransportScraper(rt http.RoundTripper) *scraper {
	c := resty.New().SetRetryCount(0)
	c.SetTransport(rt)
	return &scraper{BaseScraper: scraperutil.BaseScraper{Client: c, Enabled: true, BaseURL: "https://www.tokyo-hot.com", RateLimiter: ratelimit.NewLimiter(0), Settings: models.ScraperSettings{Enabled: true, BaseURL: "https://www.tokyo-hot.com"}}}
}

func TestSearchAndErrors(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/product/":
			require.Equal(t, "N1234", r.URL.Query().Get("q"))
			_, _ = fmt.Fprint(w, `<a href="/product/N1234/">N1234 Amazing Movie</a>`)
		case "/product/N1234/":
			_, _ = fmt.Fprint(w, `<html><head><title>Amazing Movie | Tokyo-Hot</title></head><body><dl class="info"><dt>Product ID</dt><dd>N1234</dd><dt>Release</dt><dd>2026/02/14</dd><dt>Length</dt><dd>01:05:31</dd><dt>Maker</dt><dd><a href="/maker/test">Tokyo Hot</a></dd><dt>Series</dt><dd><a href="/series/test">Series X</a></dd><dt>Model</dt><dd>Jane Doe / 花子</dd><dt>Genre</dt><dd>Drama / Romance</dd></dl><div class="sentence">Story desc.</div><img src="/images/jacket.jpg"><div class="scap"><a href="/gallery/1.jpg">1</a><a href="/gallery/2.jpg">2</a></div><video><source src="/trailers/n1234.mp4"></video></body></html>`)
		default:
			http.NotFound(w, r)
		}
	})
	res, err := newTHScraper(srv.URL).Search(context.Background(), "N1234")
	require.NoError(t, err)
	assert.Equal(t, []string{"tokyohot", srv.URL + "/product/N1234/?lang=en", "N1234", "N1234", "Amazing Movie", "Story desc.", "Tokyo Hot", "Series X", srv.URL + "/images/jacket.jpg", srv.URL + "/images/jacket.jpg", srv.URL + "/trailers/n1234.mp4"},
		[]string{res.Source, res.SourceURL, res.ID, res.ContentID, res.Title, res.Description, res.Maker, res.Series, res.CoverURL, res.PosterURL, res.TrailerURL})
	assert.Equal(t, 66, res.Runtime)
	require.NotNil(t, res.ReleaseDate)
	assert.True(t, res.ReleaseDate.Equal(time.Date(2026, 2, 14, 0, 0, 0, 0, time.UTC)))
	assert.Equal(t, []string{"Drama", "Romance"}, res.Genres)
	assert.Equal(t, []models.ActressInfo{{FirstName: "Jane"}, {FirstName: "Doe"}, {JapaneseName: "花子"}}, res.Actresses)
	assert.Len(t, res.ScreenshotURL, 2)

	calls := 0
	alt := newTransportScraper(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return htmlResponse(req, 200, `<a href="/product/KB-123/">KB-123</a>`), nil
		}
		return htmlResponse(req, 200, `<title>KB-123 Test | Tokyo Hot</title><div class="detail-spec"><dl><dt>Release Date</dt><dd>2024/01/15</dd></dl><dl><dt>Duration</dt><dd>01:30:00</dd></dl></div><div class="actor"><a>Actress One</a></div><img src="https://example.com/cover.jpg" />`), nil
	}))
	got, err := alt.Search(context.Background(), "KB-123")
	require.NoError(t, err)
	require.NotNil(t, got)

	_, err = newScraper(&models.ScraperSettings{Enabled: false}, nil, models.FlareSolverrConfig{}).Search(context.Background(), "N1234")
	assert.ErrorContains(t, err, "TokyoHot scraper is disabled")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = newTransportScraper(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		p := req.Clone(req.Context())
		p.URL.Scheme, p.URL.Host, p.Host = "http", srv.Listener.Addr().String(), srv.Listener.Addr().String()
		return http.DefaultTransport.RoundTrip(p)
	})).Search(ctx, "N1234")
	require.Error(t, err)

	for _, tc := range []struct {
		name, detail, wantErr string
		status                int
	}{
		{"404", "Not Found", "status code 404", 404}, {"403", "", "status code 403", 403},
		{"cloudflare", `<title>Just a moment...</title><script>cf-challenge</script>`, "Cloudflare", 200},
	} {
		es := newServer(t, func(w http.ResponseWriter, r *http.Request) {
			if tc.status != 404 && r.URL.Query().Get("q") != "" {
				_, _ = fmt.Fprint(w, `<a href="/product/N1234/">N1234</a>`)
				return
			}
			w.WriteHeader(tc.status)
			_, _ = fmt.Fprint(w, tc.detail)
		})
		res, err := newTHScraper(es.URL).Search(context.Background(), "N1234")
		assert.Nil(t, res, tc.name)
		require.ErrorContains(t, err, tc.wantErr, tc.name)
	}

	ms := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/product/" {
			_, _ = fmt.Fprint(w, `<a href="/product/bks016/">(作品番号: BKS-016)</a>`)
			return
		}
		_, _ = fmt.Fprint(w, `<title>Other | Tokyo-Hot</title><dl class="info"><dt>作品番号</dt><dd>shima0455</dd></dl>`)
	})
	res, err = newTHScraper(ms.URL).Search(context.Background(), "BKS-016")
	require.Nil(t, res)
	se, ok := models.AsScraperError(err)
	require.True(t, ok)
	assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
}

func TestResolveSearchQueryAndProxy(t *testing.T) {
	s := newTHScraper("https://www.tokyo-hot.com")
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	assert.Equal(t, "tokyohot", s.Name())
	for _, tt := range []struct {
		in, want string
		ok       bool
	}{
		{"N-1234", "N-1234", true}, {"N1234", "N-1234", true}, {"n-1234", "N-1234", true}, {"n1234", "N-1234", true},
		{"KEED-528", "", false}, {"Red-015", "", false}, {"IPX-535", "", false}, {"", "", false}, {"   ", "", false},
		{"FC2-PPV-123456", "", false}, {"N-1", "", false}, {"AB-123", "AB-123", true}, {"AB_123", "AB-123", true},
		{"https://www.tokyo-hot.com/product/N1234/", "N1234", true}, {"https://www.tokyo-hot.com/product/KEED528/", "KEED528", true},
		{"https://www.tokyo-hot.com/product/N1234/?lang=en", "N1234", true}, {"https://www.tokyo-hot.com/product/AB_123", "AB-123", true},
		{"  https://www.tokyo-hot.com/product/ab_123  ", "AB-123", true}, {"https://example.test/product/AB_123", "", false},
		{"https://www.tokyo-hot.com/product/AB_invalid", "", false},
	} {
		got, ok := s.ResolveSearchQuery(tt.in)
		assert.Equal(t, tt.ok, ok, tt.in)
		assert.Equal(t, tt.want, got, tt.in)
	}
	for host, want := range map[string]bool{"www.tokyo-hot.com": true, "": false, "example.com": false} {
		_, _, ok := s.ResolveDownloadProxyForHost(host)
		assert.Equal(t, want, ok, host)
	}
	_, err := s.GetURL(context.Background(), "")
	assert.ErrorContains(t, err, "cannot be empty")
	_, err = s.ScrapeURL(context.Background(), "https://example.com/test")
	assert.ErrorContains(t, err, "not handled")
	_, err = s.ExtractIDFromURL("://bad-url")
	require.Error(t, err)
	id, err := s.ExtractIDFromURL("https://www.tokyo-hot.com/archive/n1234/")
	require.NoError(t, err)
	assert.Equal(t, "N1234", id)
	for lang, want := range map[string]string{"en": "lang=en", "ja": "lang=ja", "zh": "lang=zh-TW"} {
		assert.Contains(t, (&scraper{language: lang}).applyLanguage("https://www.tokyo-hot.com/product/N1234/"), want)
	}
	assert.Equal(t, "http://%", (&scraper{}).applyLanguage("http://%"))
}

func TestGetURLCardsAndParsers(t *testing.T) {
	const searchN1234 = `<a href="/product/?lang=ja">n1234 ×</a><a href="/product/?vendor=VR3000">VR3000</a><a href="/product/n1749/"><div class="title">東熱激情</div><div class="actor">(作品番号: n1749)</div></a><a href="/product/n1234/"><div class="title">美脚美少女</div><div class="actor">(作品番号: n1234)</div></a>`
	for _, tt := range []struct{ html, id, want string }{
		{searchN1234, "n1234", "/product/n1234/"},
		{`<a href="/product/98765/">(作品番号: BKS-016)</a>`, "BKS-016", "/product/98765/"},
		{`<a href="/product/98766/">(product id: BKS-017)</a>`, "BKS-017", "/product/98766/"},
		{`<a href="/product/?lang=ja">BKS-016 ×</a>`, "BKS-016", ""},
	} {
		srv := newServer(t, func(w http.ResponseWriter, r *http.Request) { _, _ = fmt.Fprint(w, tt.html) })
		got, err := newTHScraper(srv.URL).GetURL(context.Background(), tt.id)
		if tt.want == "" {
			require.Error(t, err)
		} else {
			require.NoError(t, err)
			assert.Contains(t, got, srv.URL+tt.want)
		}
	}

	assert.Equal(t, []string{"https://www.tokyo-hot.com/gallery/1.jpg", "https://www.tokyo-hot.com/gallery/2.jpg", "https://www.tokyo-hot.com/thumb/vcap_1.jpg"},
		extractScreenshotURLs(mustDoc(t, `<div class="scap"><a href="/gallery/1.jpg">1</a><a href="/gallery/2.jpg">2</a></div><img src="/thumb/vcap_1.jpg" class="highslide">`), "https://www.tokyo-hot.com"))
	assert.Equal(t, 90, parseDetailPage(mustDoc(t, `<title>Test</title><dl class="info"><dt>収録時間</dt><dd>90</dd></dl>`), "https://www.tokyo-hot.com/product/test/", "TEST-001", "ja").Runtime)
	assert.NotNil(t, ParseHTML(mustDoc(t, `<dl class="info"><dt>Release Date</dt><dd>2023-01-15</dd></dl>`), "https://www.tokyohot.com/product/?q=n1234", "ja").ReleaseDate)
	doc := mustDoc(t, `<dl class="info"><dt>Maker</dt><dd>Plain studio</dd><dt>Play</dt><dd>Drama,Drama</dd><dd><a href="?type=genre">Additional</a><a href="?type=genre">Additional</a></dd></dl><div class="scap"><a href=" "></a><a href="/one.jpg"></a><a href="/one.jpg"></a></div><source src="/trailer.mp4">`)
	assert.Equal(t, "Plain studio", extractInfoLinkValue(doc, []string{"Maker"}))
	assert.Equal(t, []string{"Drama", "Additional"}, extractGenres(doc))
	assert.Equal(t, []string{"https://www.tokyo-hot.com/one.jpg"}, extractScreenshotURLs(doc, "https://www.tokyo-hot.com"))
	assert.Equal(t, "https://www.tokyo-hot.com/trailer.mp4", extractTrailerURL(doc, "https://www.tokyo-hot.com"))
	assert.Equal(t, []models.ActressInfo{{FirstName: "Alice"}, {FirstName: "Bob"}, {FirstName: "Carol"}, {JapaneseName: "花子"}, {FirstName: "\u200b"}, {FirstName: "Dana"}},
		extractActresses(mustDoc(t, `<dl class="info"><dt>Model</dt><dd>&#x3000;Alice&nbsp;Bob&#x2009;Carol / 花子、Alice | &#x200b; ／ Dana</dd></dl>`)))

	const recs = `<a href="https://my.cdn.tokyo-hot.com/media/n1234/jacket/n1234.jpg"><img src="https://my.cdn.tokyo-hot.com/static/images/package.png"></a><video poster="https://my.cdn.tokyo-hot.com/media/n1234/list_image/n1234_1280_720/820x462_default.jpg"></video><ul class="list"><li><a href="/product/ma0508/"><img src="https://my.cdn.tokyo-hot.com/media/ma0508/list_image/20180819171747/460x268_default.jpg"></a></li></ul>`
	for _, tc := range [][2]string{
		{recs, "https://my.cdn.tokyo-hot.com/media/n1234/jacket/n1234.jpg"},
		{strings.Replace(recs, "/jacket/n1234.jpg", "/other.jpg", 1), "https://my.cdn.tokyo-hot.com/media/n1234/list_image/n1234_1280_720/820x462_default.jpg"},
		{`<div data-sample-player data-poster="https://my.cdn.tokyo-hot.com/media/k1454/list_image/1280_720/820x462_default.jpg"></div><meta property="og:image" content="https://my.cdn.tokyo-hot.com/static/images/social.png">`, "https://my.cdn.tokyo-hot.com/media/k1454/list_image/1280_720/820x462_default.jpg"},
		{`<meta property="og:image" content="https://example.com/og_image.jpg">`, "https://example.com/og_image.jpg"},
	} {
		assert.Equal(t, tc[1], extractCoverURL(mustDoc(t, tc[0]), "https://www.tokyo-hot.com"))
	}
}

func TestOfflineOpaquePathAndNestingLimit(t *testing.T) {
	calls := 0
	s := newTransportScraper(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		assert.Equal(t, "https://www.tokyo-hot.com/pages/detail?lang=en", req.URL.String())
		return htmlResponse(req, 200, `<title>Fixture title | TokyoHot</title><dl class="info"><dt>Product ID</dt><dd>n4567</dd></dl>`), nil
	}))
	s.language = "en"
	res, err := s.ScrapeURL(context.Background(), "https://www.tokyo-hot.com/pages/detail")
	require.NoError(t, err)
	assert.Equal(t, []string{"N4567", "N4567", "Fixture title", "tokyohot", "en", "https://www.tokyo-hot.com/pages/detail?lang=en"},
		[]string{res.ID, res.ContentID, res.Title, res.Source, res.Language, res.SourceURL})
	assert.Equal(t, 1, calls)

	deep := strings.Repeat("<dl>", 511)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 510)))
	require.NoError(t, err)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(deep))
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	for _, mode := range []string{"direct", "search", "geturl"} {
		n := 0
		ns := newTransportScraper(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			n++
			return htmlResponse(req, 200, deep), nil
		}))
		switch mode {
		case "direct":
			res, err = ns.ScrapeURL(context.Background(), "https://www.tokyo-hot.com/product/TEST-123/")
			require.Nil(t, res)
		case "search":
			res, err = ns.Search(context.Background(), "https://www.tokyo-hot.com/product/TEST-123/")
			require.Nil(t, res)
		case "geturl":
			var target string
			target, err = ns.GetURL(context.Background(), "TEST-123")
			require.Empty(t, target)
		}
		require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
		require.Equal(t, 1, n)
	}
}

func TestLocalizedDetailLabels(t *testing.T) {
	const page = `<title>Title | Tokyo-Hot</title><dl class="info"><dt>%s</dt><dd><a href="/product/?type=genre&amp;filter=x">Series X</a></dd><dt>%s</dt><dd><a href="/product/?vendor=x">Tokyo-Hot</a></dd><dt>%s</dt><dd>01:53:00</dd><dt>%s</dt><dd>n0814</dd></dl>
<div class="sample-player-shell" data-sample-player data-mp4-src="https://my.cdn.tokyo-hot.com/media/samples/21029.mp4"></div>`
	for lang, labels := range map[string][]any{
		"en": {"Theme", "Label", "Duration", "Product ID"},
		"ja": {"シリーズ", "レーベル", "収録時間", "作品番号"},
		"zh": {"系列", "レーベル", "収録時間", "作品號碼"},
	} {
		t.Run(lang, func(t *testing.T) {
			res := ParseHTML(mustDoc(t, fmt.Sprintf(page, labels...)), "https://my.tokyo-hot.com/product/21029/?lang="+lang, lang)
			assert.Equal(t, []string{"N0814", "Series X", "Tokyo-Hot", "https://my.cdn.tokyo-hot.com/media/samples/21029.mp4"}, []string{res.ID, res.Series, res.Label, res.TrailerURL})
			assert.Equal(t, 113, res.Runtime)
		})
	}
}
