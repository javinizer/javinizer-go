package caribbeancom

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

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

func mustDoc(t *testing.T, html string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)
	return doc
}

func newTransportScraper(rt http.RoundTripper, enabled bool) *scraper {
	c := resty.New().SetRetryCount(0).SetTimeout(5 * time.Second)
	if rt != nil {
		c.SetTransport(rt)
	}
	return &scraper{BaseScraper: scraperutil.BaseScraper{Client: c, Enabled: enabled, BaseURL: "https://www.caribbeancom.com", RateLimiter: ratelimit.NewLimiter(0), Settings: models.ScraperSettings{Enabled: enabled, Language: "ja", BaseURL: "https://www.caribbeancom.com"}}, language: "ja"}
}

func newCaribServer(t *testing.T, fn http.HandlerFunc) *scraper {
	t.Helper()
	if fn == nil {
		fn = func(http.ResponseWriter, *http.Request) {}
	}
	srv := httptest.NewServer(fn)
	t.Cleanup(srv.Close)
	return newTransportScraper(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		p := req.Clone(req.Context())
		p.URL.Scheme, p.URL.Host, p.Host = "http", srv.Listener.Addr().String(), srv.Listener.Addr().String()
		return http.DefaultTransport.RoundTrip(p)
	}), true)
}

func utf16LE(s string) []byte {
	out := []byte{0xff, 0xfe}
	for _, u := range utf16.Encode([]rune(s)) {
		var b [2]byte
		binary.LittleEndian.PutUint16(b[:], u)
		out = append(out, b[:]...)
	}
	return out
}

func TestResolveSearchQueryAndLanguage(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	assert.Equal(t, "caribbeancom", s.Name())
	for _, tc := range []struct {
		in, want string
		ok       bool
	}{
		{"120614-753", "120614-753", true}, {"120614_753", "120614-753", true},
		{"020326_01", "020326-001", true}, {"carib-012345-001", "012345-001", true},
		{"1PONDO-060317-439", "", false}, {"060317_439-1pon", "", false}, {"020326_01-10MU", "", false},
		{"pacopacomama-060317_439", "", false}, {"060317_439-CARIBPR", "", false}, {"060317_439-MURAMURA", "", false},
		{"https://www.caribbeancom.com/moviepages/120614-753/index.html", "120614-753", true},
		{"120614_753-carib-1080p", "120614-753", true}, {"abc-123", "", false}, {"", "", false}, {"INVALID", "", false},
	} {
		got, ok := s.ResolveSearchQuery(tc.in)
		assert.Equal(t, tc.ok, ok, tc.in)
		assert.Equal(t, tc.want, got, tc.in)
	}
	sEn := newScraper(&models.ScraperSettings{Enabled: true, Language: "en"}, nil, models.FlareSolverrConfig{})
	sJa := newScraper(&models.ScraperSettings{Enabled: true, Language: "ja"}, nil, models.FlareSolverrConfig{})
	assert.Equal(t, "https://en.caribbeancom.com/eng/moviepages/120614-753/index.html", sEn.applyLanguage("https://www.caribbeancom.com/moviepages/120614-753/index.html"))
	assert.Equal(t, "https://www.caribbeancom.com/moviepages/120614-753/index.html", sJa.applyLanguage("https://en.caribbeancom.com/eng/moviepages/120614-753/index.html"))
	assert.Equal(t, "http://%", sJa.applyLanguage("http://%"))
	assert.Equal(t, "https://www.caribbeancom.com:8443/", sJa.applyLanguage("https://en.caribbeancom.com:8443/eng"))
}

func TestExtractAndParseHelpers(t *testing.T) {
	for _, tc := range [][4]string{
		{`{"movie_id":"120614-753"}`, "", "120614-753", "120614-753"},
		{"", "https://www.caribbeancom.com/moviepages/120614-753/index.html", "120614-753", "120614-753"},
		{"", "", "120614_753", "120614-753"}, {"", "", "", ""},
	} {
		assert.Equal(t, tc[3], extractMovieID(tc[0], tc[1], tc[2]))
	}
	for in, want := range map[string]int{"T01H23M45S": 84, "T00H45M30S": 46, "T02H": 120, "01:23:45": 84, "01:23": 83, "123 min": 123, "123 分": 123, "": 0, "not a time": 0} {
		assert.Equal(t, want, parseRuntime(in), in)
	}
	for in, want := range map[string]string{"2024/01/15": "2024-01-15", "2024-1-5": "2024-01-05", "2024/13/15": "", "2024/01/32": "", "": "", "not a date": ""} {
		got := parseReleaseDate(in)
		if want == "" {
			assert.Nil(t, got, in)
		} else {
			require.NotNil(t, got, in)
			assert.Equal(t, want, got.Format("2006-01-02"))
		}
	}
	for _, id := range []string{"10124-001", "1101240-001", "023124-001", "130124-001", "023124-123"} {
		require.Nil(t, parseReleaseDateFromID(id), id)
	}
	leap := parseReleaseDateFromID("022924-001")
	require.NotNil(t, leap)
	assert.Equal(t, "2024-02-29", leap.Format("2006-01-02"))

	assert.Contains(t, extractTrailerURL(`sample_flash_url = 'https://example.com/trailer2.swf'`, "https://www.caribbeancom.com"), "example.com")
	assert.NotNil(t, ParseHTML(mustDoc(t, `<li class="movie-spec"><span class="spec-title">配信日</span><span class="spec-content">2023/01/15</span></li>`), `var Movie = {"movie_id":"011523-001"};`, "https://www.caribbeancom.com/moviepages/011523-001/", "ja").ReleaseDate)
	assert.Len(t, extractGenres(mustDoc(t, `<li class="movie-spec"><span class="spec-title">タグ：</span><span class="spec-content"><a>Tag1</a><a>Tag2</a><a>Tag1</a></span></li>`)), 2)

	doc := mustDoc(t, `<li class="movie-spec"><span class="spec-title">Runtime:</span> 120 minutes</li><a class="gallery-item"></a><a class="gallery-item" href="/one.jpg" data-is_sample="1"></a><a class="gallery-item" href="/one.jpg"></a><a class="gallery-item" href="/private.jpg" data-is_sample="0"></a>`)
	assert.Equal(t, "Runtime: 120 minutes", extractSpecValue(doc, []string{"Runtime"}))
	assert.Equal(t, []string{"https://www.caribbeancom.com/one.jpg"}, extractScreenshots(doc, "https://www.caribbeancom.com"))

	for _, tc := range []struct {
		html, id string
		want     bool
	}{
		{`<p>Nothing</p>`, "", false}, {`<meta property="og:image" content="https://pics.carib.com/cover.jpg"/>`, "060924-001", true},
		{`<img src="/moviepages/060924-001/images/l_l.jpg"/>`, "060924-001", true}, {`<html></html>`, "060924-001", true},
	} {
		assert.Equal(t, tc.want, extractCoverURL(mustDoc(t, tc.html), tc.html, "https://www.caribbeancom.com", tc.id) != "")
	}
	for html, want := range map[string]bool{`<script>var Movie = {"movie_id": "012345-001"};</script>`: true, `<script>var Movie = null;</script>`: false, "": false, `<div class="movie-info">content</div>`: true, `<div class="error404-wrap">not found</div>`: false} {
		assert.Equal(t, want, isMovieDetailPage(mustDoc(t, html), html))
	}
}

func TestCharsetFallbackContractPublicMetadata(t *testing.T) {
	const sjisTitle = "\x83\x65\x83\x58\x83\x67"
	page := func(meta, title string) string {
		return `<html><head>` + meta + `<title>` + title + `</title></head><body><h1 itemprop="name">` + title + `</h1></body></html>`
	}
	for _, tc := range []struct {
		name, ct, title string
		body            []byte
	}{
		{"header beats meta", "text/html; charset=Shift_JIS", "テスト", []byte(page(`<meta charset="utf-8">`, sjisTitle))},
		{"meta selects Shift-JIS", "text/html", "テスト", []byte(page(`<meta charset="Shift_JIS">`, sjisTitle))},
		{"BOM beats header", "text/html; charset=Shift_JIS", "雪の映画", utf16LE(page("", "雪の映画"))},
		{"unknown defaults Windows-1252", "text/html; charset=not-a-charset", "Price €", []byte(page("", "Price \x80"))},
		{"malformed Shift-JIS", "text/html; charset=Shift_JIS", "テスト\ufffd", []byte(page("", sjisTitle+"\x82"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s := newTransportScraper(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {tc.ct}}, Request: req, Body: io.NopCloser(bytes.NewReader(tc.body))}, nil
			}), true)
			res, err := s.ScrapeURL(context.Background(), "https://www.caribbeancom.com/moviepages/120614-753/index.html")
			require.NoError(t, err)
			assert.Equal(t, []string{"120614-753", tc.title, tc.title, "caribbeancom"}, []string{res.ID, res.Title, res.OriginalTitle, res.Source})
			assert.Equal(t, 1, calls)
		})
	}
}

func TestSearchScrapeErrorsProxyAndE2E(t *testing.T) {
	_, err := newTransportScraper(nil, false).Search(context.Background(), "012345-001")
	require.ErrorContains(t, err, "disabled")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = newCaribServer(t, nil).Search(ctx, "012425-001")
	require.Error(t, err)
	for _, tc := range []struct {
		fn      func(*scraper) error
		wantSub string
	}{
		{func(s *scraper) error {
			_, e := s.ScrapeURL(context.Background(), "https://example.com/test")
			return e
		}, "not handled"},
		{func(s *scraper) error {
			_, e := s.ScrapeURL(context.Background(), "https://www.caribbeancom.com/other/page")
			return e
		}, ""},
		{func(s *scraper) error { _, e := s.GetURL(context.Background(), ""); return e }, ""},
		{func(s *scraper) error { _, e := s.Search(context.Background(), "INVALID-ID"); return e }, ""},
	} {
		err := tc.fn(newCaribServer(t, nil))
		require.Error(t, err)
		if tc.wantSub != "" {
			require.ErrorContains(t, err, tc.wantSub)
		}
	}
	for _, tc := range []struct {
		name, body string
		status     int
		search     bool
	}{
		{"404", "", 404, true}, {"search non-200 detail", "", 500, true},
		{"search soft 404", `<script>var Movie = null;</script>`, 200, true},
		{"scrape soft 404", `<div class="error404-wrap">Not Found</div>`, 200, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newCaribServer(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.status == 500 && strings.Contains(r.URL.RawQuery, "q=") {
					_, _ = fmt.Fprint(w, `<a href="https://www.caribbeancom.com/moviepages/012425-001/">012425-001</a>`)
					return
				}
				w.Header().Set("Content-Type", "text/html; charset=UTF-8")
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			})
			if tc.search {
				_, err = s.Search(context.Background(), "012425-001")
			} else {
				_, err = s.ScrapeURL(context.Background(), "https://www.caribbeancom.com/moviepages/012345-001/index.html")
			}
			require.Error(t, err)
		})
	}

	dlProxy := &models.ProxyConfig{Enabled: true, Profile: "dl"}
	ps := &scraper{BaseScraper: scraperutil.BaseScraper{Settings: models.ScraperSettings{DownloadProxy: dlProxy, Proxy: &models.ProxyConfig{Enabled: true, Profile: "sc"}}}}
	for host, want := range map[string]bool{"caribbeancom.com": true, "www.caribbeancom.com": true, "en.caribbeancom.com": true, "example.com": false, "": false} {
		dl, _, ok := ps.ResolveDownloadProxyForHost(host)
		assert.Equal(t, want, ok, host)
		if want {
			assert.Equal(t, dlProxy, dl)
		}
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		_, _ = fmt.Fprint(w, `<html><head><meta property="og:image" content="https://pics.carib.com/cover.jpg"/><meta property="og:title" content="Test Movie | 無修正アダルト動画 カリビアンコム"/></head><body><div id="moviepages"><div class="movie-info section"><h1 itemprop="name">Test Movie | 無修正アダルト動画 カリビアンコム</h1><p itemprop="description">Desc</p><ul><li class="movie-spec"><span class="spec-title">配信日</span><span class="spec-content">2024-06-09</span></li><li class="movie-spec"><span class="spec-title">再生時間</span><span class="spec-content">60 min</span></li><li class="movie-spec"><span class="spec-title">出演</span><span class="spec-content"><a itemprop="actor"><span itemprop="name">Actress A</span></a></span></li><li class="movie-spec"><span class="spec-title">タグ</span><span class="spec-content"><a>Action</a><a>Drama</a></span></li></ul><a class="fancy-gallery" href="https://pics.carib.com/sample1.jpg" data-is_sample="1">s1</a></div></div>var Movie = {"movie_id": "060924-001", "sample_flash_url": "https://example.com/trailer.swf"};</body></html>`)
	}))
	defer ts.Close()
	s := newTransportScraper(nil, true)
	s.Client.SetBaseURL(ts.URL)
	s.BaseURL = ts.URL
	res, err := s.Search(context.Background(), "060924-001")
	require.NoError(t, err)
	assert.Equal(t, "060924-001", res.ID)
	assert.NotEmpty(t, res.Title)
}

func TestOfflineHTMLNestingLimit(t *testing.T) {
	_, err := goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 510)))
	require.NoError(t, err)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 511)))
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	for _, search := range []bool{false, true} {
		calls := 0
		s := newTransportScraper(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(strings.Repeat("<dl>", 511)))}, nil
		}), true)
		var res *models.ScraperResult
		if search {
			res, err = s.Search(context.Background(), "https://www.caribbeancom.com/moviepages/120614-753/index.html")
		} else {
			res, err = s.ScrapeURL(context.Background(), "https://www.caribbeancom.com/moviepages/120614-753/index.html")
		}
		require.Nil(t, res)
		require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
		require.Equal(t, 1, calls)
	}
}

func TestExtractRating(t *testing.T) {
	page := `<div class="movie-info section"><ul><li class="movie-spec"><span class="spec-title">ユーザー評価</span> <span class="spec-content rating meta-rating">%s</span></li></ul></div><div class="meta-rating">★★</div>`
	assert.Equal(t, &models.Rating{Score: 8}, extractRating(mustDoc(t, fmt.Sprintf(page, "★★★★"))))
	assert.Nil(t, extractRating(mustDoc(t, fmt.Sprintf(page, ""))))
}
