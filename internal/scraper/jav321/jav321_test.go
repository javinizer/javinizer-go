package jav321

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

func testSettings(baseURL string) *models.ScraperSettings {
	return &models.ScraperSettings{Enabled: true, BaseURL: baseURL}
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
	return &scraper{BaseScraper: scraperutil.BaseScraper{Client: c, Enabled: true, BaseURL: baseURL, RateLimiter: ratelimit.NewLimiter(wait), Settings: models.ScraperSettings{Enabled: true}}}
}

func TestExtractIDAndNameAndProxy(t *testing.T) {
	s := newScraper(testSettings("https://jp.jav321.com"), nil, models.FlareSolverrConfig{})
	assert.Equal(t, "jav321", s.Name())
	for _, tt := range []struct {
		url, want string
		wantErr   bool
	}{
		{"https://jp.jav321.com/video/abc123", "ABC123", false},
		{"https://jp.jav321.com/video/ABC-123/", "ABC-123", false},
		{"https://jp.jav321.com/search?sn=IPX-123", "IPX-123", false},
		{"not-a-url", "", true}, {"://bad-url", "", true}, {"https://jp.jav321.com/search/ABC-123", "", true},
	} {
		got, err := s.ExtractIDFromURL(tt.url)
		assert.Equal(t, tt.wantErr, err != nil, tt.url)
		if !tt.wantErr {
			assert.Equal(t, tt.want, got)
		}
	}
	for host, want := range map[string]bool{"jav321.com": true, "": false, "example.com": false} {
		_, _, ok := s.ResolveDownloadProxyForHost(host)
		assert.Equal(t, want, ok, host)
	}
	for in, want := range map[string]string{
		"T28-623": "T28-623", "300MIUM-123": "300MIUM-123", "IPX-535HD": "IPX-535HD", "DV-818AI": "DV-818AI",
		"https://www2.jav321.com/video/t28-623": "T28-623", "https://www2.jav321.com/": "",
		"ABC-123": "ABC-123", "ABC123": "ABC123", "abc_123": "", "invalid": "", "": "",
	} {
		assert.Equal(t, want, extractID(in), in)
	}
	assert.Equal(t, "H90 Busty Part1 S1", stripTrailingID("H90 Busty Part1 S1 T28-623"))
	assert.Equal(t, "H90 Busty Part1 S1", stripTrailingID("IPX-535HD H90 Busty Part1 S1"))
	assert.Equal(t, "H90 Busty Part1 S1", stripTitleID("H90 Busty Part1 S1 ipx535", "IPX535"))

	for _, tc := range [][3]string{
		{"https://www.jav321.com/video/261ara-193", "", ""},
		{"https://www.jav321.com/video/261ara-193", "261ARA-193", "261ARA-193"},
		{"://bad", "ARA-193", "ARA-193"},
		{"https://www.jav321.com/other/261ara-193", "ARA-193", "ARA-193"},
		{"https://jp.jav321.com/video/118abf00342", "ABF-342", "ABF-342"},
		{"https://jp.jav321.com/video/ara-193", "ARA-193", "ARA-193"},
		{"https://www.jav321.com/video/261ara-193", "OTHER-999", "OTHER-999"},
		{"https://www.jav321.com/video/261ara-193", "ARA-193Z", "ARA-193Z"},
		{"https://www.jav321.com/video/261ara-193", "ARA-193", "261ARA-193"},
		{"https://en.jav321.com/video/261ara-308/", "ARA-308", "261ARA-308"},
	} {
		assert.Equal(t, tc[2], preferPrefixedVideoPathID(tc[0], tc[1]))
	}
}

func TestParsers(t *testing.T) {
	res := parseDetailPage(mustDoc(t, `<meta property="og:title" content="Fallback Title - JAV321"><meta name="description" content="short"><meta property="og:description" content="window.ads should be ignored because it looks like ad markup"><b>ID</b> : XYZ-999<br><b>description</b> : This fallback description is long enough to pass validation.<br><b>actor</b> : Jane Doe | 花子<br><a href="/snapshot/a"></a><a href="/snapshot/b"></a>`), "https://jp.jav321.com/video/xyz999", "XYZ-999")
	assert.Equal(t, "This fallback description is long enough to pass validation.", res.Description)
	assert.Equal(t, "Fallback Title", res.Title)
	assert.Equal(t, []string{"https://jp.jav321.com/snapshot/a", "https://jp.jav321.com/snapshot/b"}, res.ScreenshotURL)

	for _, tc := range []struct {
		section string
		want    []models.ActressInfo
	}{
		{` , / | ・ 、 `, []models.ActressInfo{}},
		{`<a href="/actor/long">` + strings.Repeat("x", 81) + `</a> <a href="/actor/alice">Alice Smith</a>`, []models.ActressInfo{{FirstName: "Alice", LastName: "Smith"}}},
		{`<a href="/actor/empty"> </a><a href="/actor/alice">Alice Smith</a><a href="/actor/alice-again">Alice Smith</a><a href="/actor/bob">Bob Jones</a>`, []models.ActressInfo{{FirstName: "Alice", LastName: "Smith"}, {FirstName: "Bob", LastName: "Jones"}}},
		{`Alice / Alice / Bob`, []models.ActressInfo{{FirstName: "Alice"}, {FirstName: "Bob"}}},
	} {
		const src = "https://jp.jav321.com/video/abc00123"
		got := ParseHTML(mustDoc(t, `<title>Fixture title</title><b>品番</b>: ABC-123<br><b>出演者</b>: `+tc.section+`<br>`), src)
		assert.Equal(t, []string{"ABC-123", "Fixture title", src}, []string{got.ID, got.Title, got.SourceURL})
		assert.Equal(t, tc.want, got.Actresses)
	}
	got := ParseHTML(mustDoc(t, `<div class="panel-heading"><h3>H90 Busty Part1 S1 T28-623</h3></div><b>品番</b>: T28-623<br><b>出演者</b>: <a href="/star/1">桜もも（別名）</a><br>`), "https://jp.jav321.com/video/t28623")
	assert.Equal(t, []string{"T28-623", "H90 Busty Part1 S1"}, []string{got.ID, got.Title})
	assert.Equal(t, []models.ActressInfo{{JapaneseName: "桜もも(別名)"}}, got.Actresses)

	fb := parseDetailPage(mustDoc(t, `<div class="panel-heading"><h3>H90 Busty Part1 S1</h3></div>`), "https://jp.jav321.com/video/abc123", "ABC-123")
	assert.Equal(t, []string{"ABC-123", "H90 Busty Part1 S1"}, []string{fb.ID, fb.Title})
	assert.Equal(t, "T28-623", ParseHTML(mustDoc(t, `<div class="panel-heading"><h3>H90 Busty Part1 S1 T28-623</h3></div>`), "https://jp.jav321.com/video/t28623").ID)
	assert.Equal(t, "ABC-999", ParseHTML(mustDoc(t, `<title>H90 Busty Part1 S1 ABC-999 - JAV321</title>`), "https://jp.jav321.com/video/abc999").ID)
	assert.Equal(t, "Maker Name", extractLabeledAnchorValue(`<b>メーカー</b>: <a href="/maker/1">Maker Name</a><br>`, []string{"メーカー"}))
	assert.Equal(t, []string{"Genre1", "Genre2"}, extractGenres(mustDoc(t, `<a href="/genre/1">Genre1</a><a href="/genre/2">Genre2</a><a href="/genre/1">Genre1</a>`)))
	assert.Equal(t, "https://example.com/cover.jpg", extractCoverURL(mustDoc(t, `<meta property="og:image" content="https://example.com/cover.jpg">`), "https://jp.jav321.com"))
	assert.NotNil(t, ParseHTML(mustDoc(t, `<div class="panel-heading"><h3>Title</h3></div><b>発売日</b> : 2023-01-15<br>`), "https://jav321.com/movie/abp-420").ReleaseDate)
	assert.Equal(t, 120, ParseHTML(mustDoc(t, `<div class="panel-heading"><h3>Title</h3></div><b>収録時間</b> : 120分<br>`), "https://jav321.com/movie/abp-420").Runtime)
	assert.Equal(t, []string{"https://www.jav321.com/one.jpg"}, extractScreenshotURLs(mustDoc(t, `<a href="/snapshot/1"><img src=" "></a><a href="/snapshot/2"><img src="/one.jpg"></a><a href="/snapshot/3"><img src="/one.jpg"></a>`), "https://www.jav321.com"))
}

func TestParseTrailerURL(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"mgstage sample": {
			`<video id="vjs_sample_player"><source src="https://sample.mgstage.com/sample/nanpatv/200gana/3398/200gana-3398_20260512T183005.mp4" type="video/mp4"></video>`,
			"https://sample.mgstage.com/sample/nanpatv/200gana/3398/200gana-3398_20260512T183005.mp4",
		},
		"retired r18 host": {
			`<video id="vjs_sample_player"><source src="https://awscc3001.r18.com/litevideo/freepv/i/ipx/ipx00535/ipx00535_dmb_w.mp4" type="video/mp4"></video>`,
			"https://cc3001.dmm.co.jp/litevideo/freepv/i/ipx/ipx00535/ipx00535_dmb_w.mp4",
		},
		"relative source": {`<video><source src="/sample/a.mp4"></video>`, "https://www.jav321.com/sample/a.mp4"},
		"no video":        {`<img src="/a.jpg">`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			got := ParseHTML(mustDoc(t, `<b>品番</b>: ABC-123<br>`+tc.body), "https://www.jav321.com/video/abc-123")
			assert.Equal(t, tc.want, got.TrailerURL)
		})
	}
}

func assertErrKind(t *testing.T, err error, want models.ScraperErrorKind) {
	t.Helper()
	se, ok := models.AsScraperError(err)
	require.True(t, ok, "err = %v", err)
	assert.Equal(t, want, se.Kind)
}

func TestSearchAndScrapeURL(t *testing.T) {
	s := newTransportScraper("https://jp.jav321.com", roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodPost && req.URL.Path == "/search" {
			return htmlResponse(req, 200, `<a href="/video/IPX-456">IPX-456 テスト映画</a>`), nil
		}
		if strings.Contains(req.URL.String(), "/video/IPX-456") {
			return htmlResponse(req, 200, `<div class="col-md-12"><h3>IPX-456 テスト映画</h3><table><tr><td>品番：</td><td>IPX-456</td></tr><tr><td>配信開始日：</td><td>2024-03-15</td></tr><tr><td>収録時間：</td><td>90分</td></tr><tr><td>メーカー：</td><td><a>TestMaker</a></td></tr></table></div>`), nil
		}
		return htmlResponse(req, 404, "not found"), nil
	}), 0)
	res, err := s.Search(context.Background(), "IPX-456")
	require.NoError(t, err)
	assert.Equal(t, "IPX-456", res.ID)

	_, err = s.ScrapeURL(context.Background(), "https://jp.jav321.com/search?sn=IPX-123")
	assertErrKind(t, err, models.ScraperErrorKindNotFound)
	_, err = s.ScrapeURL(context.Background(), "https://example.com/test")
	require.ErrorContains(t, err, "not handled")
	_, err = s.GetURL(context.Background(), "")
	require.ErrorContains(t, err, "cannot be empty")
	off := testSettings("https://jp.jav321.com")
	off.Enabled = false
	_, err = newScraper(off, nil, models.FlareSolverrConfig{}).Search(context.Background(), "ABC-123")
	require.ErrorContains(t, err, "disabled")

	srv500 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	defer srv500.Close()
	_, err = newScraper(testSettings(srv500.URL), nil, models.FlareSolverrConfig{}).GetURL(context.Background(), "ABC-123")
	require.Error(t, err)

	for _, status := range []int{0, 502} {
		calls := 0
		ds := newTransportScraper("https://www.jav321.com", roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			if status == 0 {
				return nil, io.ErrUnexpectedEOF
			}
			return htmlResponse(req, status, ""), nil
		}), 0)
		res, err = ds.Search(context.Background(), "https://www.jav321.com/video/ABC-123")
		require.Nil(t, res)
		require.Equal(t, 1, calls)
		if status == 0 {
			require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		} else {
			assertErrKind(t, err, models.ScraperErrorKindUnavailable)
			se, _ := models.AsScraperError(err)
			require.Equal(t, 502, se.StatusCode)
		}
	}

	for _, body := range []string{`<a href="/video/opaque">title without ID</a>`, `<a href="/video/one">one</a><a href="/video/two">two</a>`} {
		calls := 0
		us := newTransportScraper("https://www.jav321.com", roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			require.Equal(t, http.MethodPost, req.Method)
			require.Equal(t, "/search", req.URL.Path)
			require.NoError(t, req.ParseForm())
			require.Equal(t, "ABC-123", req.Form.Get("sn"))
			return htmlResponse(req, 200, body), nil
		}), 0)
		found, err := us.GetURL(context.Background(), "ABC-123")
		require.Empty(t, found)
		require.Equal(t, 1, calls)
		require.Error(t, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	found, err := newTransportScraper("https://www.jav321.com", nil, time.Hour).GetURL(ctx, "ABC-123")
	require.Empty(t, found)
	require.ErrorIs(t, err, context.Canceled)

	ps := newTransportScraper("https://www.jav321.com", roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return htmlResponse(req, 200, `<div class="panel-heading"><h3>Riri-chan ara-193</h3></div><b>品番</b>: ara-193<br>`), nil
	}), 0)
	got, err := ps.ScrapeURL(context.Background(), "https://www.jav321.com/video/261ara-193")
	require.NoError(t, err)
	assert.Equal(t, []string{"261ARA-193", "261ARA-193", "Riri-chan"}, []string{got.ID, got.ContentID, got.Title})

	for _, tc := range []struct{ query, redir, pageID, msg string }{
		{"82", "/video/adn00823", "ADN-823", ""},
		{"BF-342", "/video/bf00342", "ABF-342", "Jav321 page is ABF-342"},
	} {
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/search" {
				http.Redirect(w, r, srv.URL+tc.redir, http.StatusFound)
				return
			}
			_, _ = fmt.Fprintf(w, `<h3>Other title</h3><b>品番</b>: %s<br>`, tc.pageID)
		}))
		res, err = newScraper(testSettings(srv.URL), nil, models.FlareSolverrConfig{}).Search(context.Background(), tc.query)
		srv.Close()
		require.Nil(t, res)
		assertErrKind(t, err, models.ScraperErrorKindNotFound)
		if tc.msg != "" {
			se, _ := models.AsScraperError(err)
			assert.Contains(t, se.Message, tc.msg)
		}
	}
}

func TestOfflineHTMLNestingLimit(t *testing.T) {
	deep := strings.Repeat("<dl>", 511)
	_, err := goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 510)))
	require.NoError(t, err)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(deep))
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	for _, mode := range []string{"direct", "search", "geturl"} {
		calls := 0
		s := newTransportScraper("https://www.jav321.com", roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			return htmlResponse(req, 200, deep), nil
		}), 0)
		switch mode {
		case "direct":
			res, e := s.ScrapeURL(context.Background(), "https://www.jav321.com/video/ABC-123")
			require.Nil(t, res)
			err = e
		case "search":
			res, e := s.Search(context.Background(), "https://www.jav321.com/video/ABC-123")
			require.Nil(t, res)
			err = e
		case "geturl":
			target, e := s.GetURL(context.Background(), "ABC-123")
			require.Empty(t, target)
			err = e
		}
		require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
		require.Equal(t, 1, calls)
	}
}

func TestDetailPageMetadata(t *testing.T) {
	const page = `<div class="panel-heading"><h3>作品タイトル 桜空もも <small>ipx-535 桜空もも</small></h3></div><div class="panel-body"><div class="row"><div class="col-md-9"><b>出演者</b>: %s<br><b>品番</b>: ipx-535<br><b>平均評価</b>: %s<br></div></div>
<div class="row"><div class="col-md-12"><video><source src="https://example.com/a.mp4"></video><script>videojs("vjs_sample_player")</script></div></div><div class="row"><div class="col-md-12">%s</div></div></div>`
	const plot = "事前周知なしでハメまくりシリーズ完全復活！"
	parse := func(cast, rating, text string) *models.ScraperResult {
		return ParseHTML(mustDoc(t, fmt.Sprintf(page, cast, rating, text)), "https://jp.jav321.com/video/ipx00535")
	}

	res := parse(`<a href="/star/1039157/1">桜空もも</a> &nbsp; `, "4.5", plot)
	assert.Equal(t, []string{"IPX-535", "作品タイトル 桜空もも", "作品タイトル 桜空もも", plot}, []string{res.ID, res.Title, res.OriginalTitle, res.Description})
	assert.Equal(t, &models.Rating{Score: 9}, res.Rating)
	assert.Equal(t, []models.ActressInfo{{JapaneseName: "桜空もも"}}, res.Actresses)

	res = parse("西城奈々美 34歳 宝石販売", "", "")
	assert.Empty(t, res.Description)
	assert.Nil(t, res.Rating)
	assert.Equal(t, []models.ActressInfo{{JapaneseName: "西城奈々美"}}, res.Actresses)
}
