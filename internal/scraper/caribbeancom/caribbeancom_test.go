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
	return &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      c,
			Enabled:     enabled,
			BaseURL:     "https://www.caribbeancom.com",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: enabled, Language: "ja", BaseURL: "https://www.caribbeancom.com"},
		},
		language: "ja",
	}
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
		p.URL.Scheme = "http"
		p.URL.Host = srv.Listener.Addr().String()
		p.Host = srv.Listener.Addr().String()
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

func detailHTML(movieID, title, date, runtime, actresses, genres, coverURL string) string {
	var movieJSON, actressHTML, genreHTML, ogImage string
	if movieID != "" {
		movieJSON = fmt.Sprintf(`var Movie = {"movie_id": "%s", "sample_flash_url": "https://example.com/trailer.swf"};`, movieID)
	}
	for _, a := range strings.Split(actresses, ",") {
		if a = strings.TrimSpace(a); a != "" {
			actressHTML += fmt.Sprintf(`<a itemprop="actor"><span itemprop="name">%s</span></a>`, a)
		}
	}
	for _, g := range strings.Split(genres, ",") {
		if g = strings.TrimSpace(g); g != "" {
			genreHTML += fmt.Sprintf(`<a>%s</a>`, g)
		}
	}
	if coverURL != "" {
		ogImage = fmt.Sprintf(`<meta property="og:image" content="%s"/>`, coverURL)
	}
	return fmt.Sprintf(`<html><head>%s<meta property="og:title" content="%s"/></head><body>
<div id="moviepages"><div class="movie-info section">
<h1 itemprop="name">%s</h1><p itemprop="description">A great Caribbean movie</p>
<ul>
<li class="movie-spec"><span class="spec-title">配信日</span><span class="spec-content">%s</span></li>
<li class="movie-spec"><span class="spec-title">再生時間</span><span class="spec-content">%s</span></li>
<li class="movie-spec"><span class="spec-title">出演</span><span class="spec-content">%s</span></li>
<li class="movie-spec"><span class="spec-title">タグ</span><span class="spec-content">%s</span></li>
</ul>
<a class="fancy-gallery" href="https://pics.carib.com/sample1.jpg" data-is_sample="1">s1</a>
</div></div>%s</body></html>`, ogImage, title, title, date, runtime, actressHTML, genreHTML, movieJSON)
}

func TestResolveSearchQuery(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	assert.Equal(t, "caribbeancom", s.Name())
	for _, tc := range []struct {
		name, input, want string
		ok                bool
	}{
		{"direct", "120614-753", "120614-753", true},
		{"underscore", "120614_753", "120614-753", true},
		{"two-digit suffix", "020326_01", "020326-001", true},
		{"carib prefix", "carib-012345-001", "012345-001", true},
		{"1Pondo prefix", "1PONDO-060317-439", "", false},
		{"1Pondo suffix", "060317_439-1pon", "", false},
		{"10Musume suffix", "020326_01-10MU", "", false},
		{"Pacopacomama prefix", "pacopacomama-060317_439", "", false},
		{"CARIBPR suffix", "060317_439-CARIBPR", "", false},
		{"MURAMURA suffix", "060317_439-MURAMURA", "", false},
		{"movie page url", "https://www.caribbeancom.com/moviepages/120614-753/index.html", "120614-753", true},
		{"embedded token", "120614_753-carib-1080p", "120614-753", true},
		{"invalid", "abc-123", "", false},
		{"empty", "", "", false},
		{"INVALID", "INVALID", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := s.ResolveSearchQuery(tc.input)
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestApplyLanguage(t *testing.T) {
	sEn := newScraper(&models.ScraperSettings{Enabled: true, Language: "en"}, nil, models.FlareSolverrConfig{})
	sJa := newScraper(&models.ScraperSettings{Enabled: true, Language: "ja"}, nil, models.FlareSolverrConfig{})
	assert.Equal(t, "https://en.caribbeancom.com/eng/moviepages/120614-753/index.html", sEn.applyLanguage("https://www.caribbeancom.com/moviepages/120614-753/index.html"))
	assert.Equal(t, "https://www.caribbeancom.com/moviepages/120614-753/index.html", sJa.applyLanguage("https://en.caribbeancom.com/eng/moviepages/120614-753/index.html"))
	assert.Equal(t, "http://%", sJa.applyLanguage("http://%"))
	assert.Equal(t, "https://www.caribbeancom.com:8443/", sJa.applyLanguage("https://en.caribbeancom.com:8443/eng"))
}

func TestExtractAndParseHelpers(t *testing.T) {
	for _, tc := range []struct{ name, html, url, fb, want string }{
		{"json", `{"movie_id":"120614-753"}`, "", "120614-753", "120614-753"},
		{"url", "", "https://www.caribbeancom.com/moviepages/120614-753/index.html", "120614-753", "120614-753"},
		{"token", "", "", "120614_753", "120614-753"},
		{"empty", "", "", "", ""},
	} {
		t.Run("movieID/"+tc.name, func(t *testing.T) { assert.Equal(t, tc.want, extractMovieID(tc.html, tc.url, tc.fb)) })
	}

	for _, tc := range []struct {
		in   string
		want int
	}{
		{"T01H23M45S", 84}, {"T00H45M30S", 46}, {"T02H", 120},
		{"01:23:45", 84}, {"01:23", 83}, {"123 min", 123}, {"123 分", 123},
		{"", 0}, {"not a time", 0},
	} {
		t.Run("runtime/"+tc.in, func(t *testing.T) { assert.Equal(t, tc.want, parseRuntime(tc.in)) })
	}

	for _, tc := range []struct{ in, want string }{
		{"2024/01/15", "2024-01-15"}, {"2024/13/15", ""}, {"2024/01/32", ""}, {"", ""}, {"not a date", ""},
	} {
		t.Run("date/"+tc.in, func(t *testing.T) {
			got := parseReleaseDate(tc.in)
			if tc.want == "" {
				assert.Nil(t, got)
			} else {
				require.NotNil(t, got)
				assert.Equal(t, tc.want, got.Format("2006-01-02"))
			}
		})
	}

	for _, id := range []string{"10124-001", "1101240-001", "023124-001", "130124-001", "023124-123"} {
		t.Run("badDateID/"+id, func(t *testing.T) { require.Nil(t, parseReleaseDateFromID(id)) })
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
		name, html, movieID string
		want                bool
	}{
		{"empty", `<p>Nothing</p>`, "", false},
		{"og:image", `<meta property="og:image" content="https://pics.carib.com/cover.jpg"/>`, "060924-001", true},
		{"path regex", `<img src="/moviepages/060924-001/images/l_l.jpg"/>`, "060924-001", true},
		{"id fallback", `<html></html>`, "060924-001", true},
	} {
		t.Run("cover/"+tc.name, func(t *testing.T) {
			got := extractCoverURL(mustDoc(t, tc.html), tc.html, "https://www.caribbeancom.com", tc.movieID)
			assert.Equal(t, tc.want, got != "")
		})
	}

	for _, tc := range []struct {
		name, html string
		want       bool
	}{
		{"movie_id", `<script>var Movie = {"movie_id": "012345-001"};</script>`, true},
		{"null", `<script>var Movie = null;</script>`, false},
		{"empty", ``, false},
		{"movie-info", `<div class="movie-info">content</div>`, true},
		{"404", `<div class="error404-wrap">not found</div>`, false},
	} {
		t.Run("detail/"+tc.name, func(t *testing.T) { assert.Equal(t, tc.want, isMovieDetailPage(mustDoc(t, tc.html), tc.html)) })
	}
}

func TestCharsetFallbackContractPublicMetadata(t *testing.T) {
	sjisTitle := "\x83\x65\x83\x58\x83\x67"
	page := func(meta, title string) string {
		return "<html><head>" + meta + "<title>" + title + "</title></head><body><h1 itemprop=\"name\">" + title + "</h1></body></html>"
	}
	for _, tc := range []struct {
		name, contentType string
		body              []byte
		title             string
	}{
		{"header beats meta", "text/html; charset=Shift_JIS", []byte(page(`<meta charset="utf-8">`, sjisTitle)), "テスト"},
		{"meta selects Shift-JIS", "text/html", []byte(page(`<meta charset="Shift_JIS">`, sjisTitle)), "テスト"},
		{"BOM beats header", "text/html; charset=Shift_JIS", utf16LE(page("", "雪の映画")), "雪の映画"},
		{"unknown label defaults to Windows-1252", "text/html; charset=not-a-charset", []byte(page("", "Price \x80")), "Price €"},
		{"malformed Shift-JIS is replacement data", "text/html; charset=Shift_JIS", []byte(page("", sjisTitle+"\x82")), "テスト�"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s := newTransportScraper(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {tc.contentType}}, Request: req, Body: io.NopCloser(bytes.NewReader(tc.body))}, nil
			}), true)
			result, err := s.ScrapeURL(context.Background(), "https://www.caribbeancom.com/moviepages/120614-753/index.html")
			require.NoError(t, err)
			require.Equal(t, "120614-753", result.ID)
			require.Equal(t, tc.title, result.Title)
			require.Equal(t, tc.title, result.OriginalTitle)
			require.Equal(t, "caribbeancom", result.Source)
			require.Equal(t, 1, calls)
		})
	}
}

func TestSearchAndScrapeErrors(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		s := newTransportScraper(nil, false)
		_, err := s.Search(context.Background(), "012345-001")
		require.ErrorContains(t, err, "disabled")
	})
	t.Run("cancelled", func(t *testing.T) {
		s := newCaribServer(t, nil)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := s.Search(ctx, "012425-001")
		require.Error(t, err)
	})
	t.Run("unhandled URL", func(t *testing.T) {
		_, err := newCaribServer(t, nil).ScrapeURL(context.Background(), "https://example.com/test")
		require.ErrorContains(t, err, "not handled")
	})
	t.Run("cannot extract ID", func(t *testing.T) {
		_, err := newCaribServer(t, nil).ScrapeURL(context.Background(), "https://www.caribbeancom.com/other/page")
		require.Error(t, err)
	})
	t.Run("empty GetURL", func(t *testing.T) {
		_, err := newCaribServer(t, nil).GetURL(context.Background(), "")
		require.Error(t, err)
	})
	t.Run("invalid ID", func(t *testing.T) {
		_, err := newCaribServer(t, nil).Search(context.Background(), "INVALID-ID")
		require.Error(t, err)
	})
	t.Run("404", func(t *testing.T) {
		s := newCaribServer(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) })
		_, err := s.Search(context.Background(), "999999-999")
		require.Error(t, err)
	})
	t.Run("search non-200 detail", func(t *testing.T) {
		s := newCaribServer(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.RawQuery, "q=") {
				_, _ = fmt.Fprint(w, `<html><body><a href="https://www.caribbeancom.com/moviepages/012425-001/">012425-001</a></body></html>`)
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
		})
		_, err := s.Search(context.Background(), "012425-001")
		require.Error(t, err)
	})
	t.Run("search soft 404", func(t *testing.T) {
		s := newCaribServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=UTF-8")
			_, _ = fmt.Fprint(w, `<html><body><script>var Movie = null;</script></body></html>`)
		})
		_, err := s.Search(context.Background(), "012345-001")
		require.Error(t, err)
	})
	t.Run("scrape soft 404", func(t *testing.T) {
		s := newCaribServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=UTF-8")
			_, _ = fmt.Fprint(w, `<html><body><div class="error404-wrap">Not Found</div></body></html>`)
		})
		_, err := s.ScrapeURL(context.Background(), "https://www.caribbeancom.com/moviepages/012345-001/index.html")
		require.Error(t, err)
	})
}

func TestResolveDownloadProxyForHost(t *testing.T) {
	dlProxy := &models.ProxyConfig{Enabled: true, Profile: "dl"}
	s := &scraper{BaseScraper: scraperutil.BaseScraper{Settings: models.ScraperSettings{DownloadProxy: dlProxy, Proxy: &models.ProxyConfig{Enabled: true, Profile: "sc"}}}}
	for _, tc := range []struct {
		host string
		want bool
	}{
		{"caribbeancom.com", true}, {"www.caribbeancom.com", true}, {"en.caribbeancom.com", true},
		{"example.com", false}, {"", false},
	} {
		t.Run(tc.host, func(t *testing.T) {
			dl, _, handled := s.ResolveDownloadProxyForHost(tc.host)
			assert.Equal(t, tc.want, handled)
			if tc.want {
				assert.Equal(t, dlProxy, dl)
			}
		})
	}
}

func TestOfflineHTMLNestingLimit(t *testing.T) {
	_, err := goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 510)))
	require.NoError(t, err)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 511)))
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	for _, search := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct detail", true: "search detail"}[search], func(t *testing.T) {
			calls := 0
			s := newTransportScraper(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(strings.Repeat("<dl>", 511)))}, nil
			}), true)
			var result *models.ScraperResult
			if search {
				result, err = s.Search(context.Background(), "https://www.caribbeancom.com/moviepages/120614-753/index.html")
			} else {
				result, err = s.ScrapeURL(context.Background(), "https://www.caribbeancom.com/moviepages/120614-753/index.html")
			}
			require.Nil(t, result)
			require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
			require.Equal(t, 1, calls)
		})
	}
}

func TestSearchFullE2E(t *testing.T) {
	html := detailHTML("060924-001", "Test Movie | 無修正アダルト動画 カリビアンコム", "2024-06-09", "60 min", "Actress A", "Action, Drama", "https://pics.carib.com/cover.jpg")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		_, _ = fmt.Fprint(w, html)
	}))
	defer ts.Close()
	s := newTransportScraper(nil, true)
	s.Client.SetBaseURL(ts.URL)
	s.BaseURL = ts.URL
	result, err := s.Search(context.Background(), "060924-001")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "060924-001", result.ID)
	assert.NotEmpty(t, result.Title)
	assert.NotNil(t, parseReleaseDate("2024-1-5"))
}
