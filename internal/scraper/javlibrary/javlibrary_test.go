package javlibrary

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperconfig"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/html"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newURLRewriteTransport(base http.RoundTripper, rewrite string) http.RoundTripper {
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		target, _ := url.Parse(rewrite)
		cloned := req.Clone(req.Context())
		cloned.URL.Scheme = target.Scheme
		cloned.URL.Host = target.Host
		cloned.Host = target.Host
		return base.RoundTrip(cloned)
	})
}

func newJLHTTPTScraper(server *httptest.Server, enabled bool) *scraper {
	client := resty.New()
	client.SetTransport(newURLRewriteTransport(http.DefaultTransport, "http://"+server.Listener.Addr().String()))
	client.SetTimeout(5 * time.Second)
	return &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client: client, Enabled: enabled, BaseURL: "http://www.javlibrary.com",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: enabled, Language: "en", BaseURL: "http://www.javlibrary.com"},
		},
		language: "en",
	}
}

func newJLDirect(baseURL string, rt http.RoundTripper) *scraper {
	client := resty.New()
	if rt != nil {
		client.SetTransport(rt)
	}
	return &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client: client, Enabled: true, BaseURL: baseURL, RateLimiter: ratelimit.NewLimiter(0),
		},
		language: "en",
	}
}

func htmlResp(req *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"text/html"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}
}

func mustParseDoc(t testing.TB, raw string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(raw))
	require.NoError(t, err)
	return doc
}

func posterFixture(t *testing.T, width, height int) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, image.NewGray(image.Rect(0, 0, width, height))))
	return buf.Bytes()
}

func nameOverrideSettings() models.ScraperSettings {
	return models.ScraperSettings{Enabled: true, Language: "en", ActressNameOverrides: scraperconfig.ActressNameOverrides{
		"aa6sc": {SourceName: "Yorimoto Shiori", FirstName: "Shiori", LastName: "Yorimoto"},
	}}
}

func (s *scraper) extractActresses(h string) []models.ActressInfo {
	actresses, _ := s.extractActressesWithEvidence(h)
	return actresses
}

func TestSearch_Flows(t *testing.T) {
	t.Run("videothumblist with poster probe", func(t *testing.T) {
		poster := posterFixture(t, 600, 800)
		var posterReqs atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/en/vl_searchbyid.php":
				_, _ = fmt.Fprint(w, `<html><body><div class="videothumblist"><div class="videos"><div class="video" id="vid_javliat76u"><a href="./javliat76u.html" title="ONED-025 Play Erotic Woman"><div class="id">ONED-025</div><div class="title">Play Erotic Woman</div></a></div><div class="video" id="vid_javliaze24"><a href="./javliaze24.html" title="ONED-250 Other"><div class="id">ONED-250</div><div class="title">Other</div></a></div></div></div></body></html>`)
			case r.URL.Path == "/en/" && r.URL.Query().Get("v") == "javliat76u":
				_, _ = fmt.Fprint(w, `<html><head><title>ONED-025 Play Erotic Woman - JAVLibrary</title></head><body><div id="video_info"></div><img id="video_jacket_img" src="https://pics.dmm.co.jp/mono/movie/adult/oned025/oned025pl.jpg"><div id="video_date"><td class="text">2005-01-11</td></div><div id="video_length"><span class="text">130</span> min</div><div id="video_maker"><a href="/maker/s1">S1 NO.1 STYLE</a></div><span class="genre"><a href="/genres/test">Test Genre</a></span></body></html>`)
			case r.URL.Path == "/dig/mono/movie/oned025/oned025ps.jpg":
				assert.Equal(t, http.MethodGet, r.Method)
				posterReqs.Add(1)
				w.Header().Set("Content-Type", "image/png")
				_, _ = w.Write(poster)
			default:
				t.Errorf("unexpected fixture request: %s %s", r.Method, r.URL)
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		s := newScraper(&models.ScraperSettings{Enabled: true, Language: "en", BaseURL: srv.URL}, &models.ProxyConfig{}, models.FlareSolverrConfig{})
		s.Client.SetTransport(newURLRewriteTransport(srv.Client().Transport, srv.URL))
		res, err := s.Search(context.Background(), "ONED-025")
		require.NoError(t, err)
		assert.Equal(t, srv.URL+"/en/?v=javliat76u", res.SourceURL)
		assert.Equal(t, "ONED-025", res.ID)
		assert.Equal(t, "Play Erotic Woman", res.Title)
		assert.Equal(t, "https://awsimgsrc.dmm.com/dig/mono/movie/oned025/oned025pl.jpg", res.CoverURL)
		assert.Equal(t, "https://awsimgsrc.dmm.com/dig/mono/movie/oned025/oned025ps.jpg", res.PosterURL)
		assert.False(t, res.ShouldCropPoster)
		assert.Equal(t, int32(1), posterReqs.Load())
	})
	for _, tc := range []struct {
		name, href, detail, wantTitle, wantCover string
	}{
		{"legacy href with language prefix", "/en/?v=javli43uqe", `<html><head><title>IPX-123 Legacy Title - JAVLibrary</title></head><body><div id="video_info"></div><div id="video_maker"><a href="/maker/test">Maker Test</a></div></body></html>`, "Legacy Title", ""},
		{"relative query href", "?v=javli43uqe", `<html><head><title>IPX-123 Search Flow Title - JAVLibrary</title></head><body><div id="video_info"></div><a id="video_jacket" href="//images.example.com/ipx123pl.jpg"></a><div id="video_date"><span class="text">2026-02-17</span></div><div id="video_length"><span class="text">90</span></div><div id="video_maker"><a href="/maker/test">Maker Test</a></div><span class="genre"><a href="/genres/drama">Drama</a></span><span class="star"><a href="/star/jane">Jane Doe</a></span></body></html>`, "Search Flow Title", "https://images.example.com/ipx123pl.jpg"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/en/vl_searchbyid.php":
					_, _ = fmt.Fprintf(w, `<html><body><a href="%s">result</a></body></html>`, tc.href)
				case r.URL.Path == "/en/" && r.URL.Query().Get("v") == "javli43uqe":
					_, _ = fmt.Fprint(w, tc.detail)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			res, err := newScraper(&models.ScraperSettings{Enabled: true, Language: "en", BaseURL: srv.URL}, &models.ProxyConfig{}, models.FlareSolverrConfig{}).Search(context.Background(), "IPX-123")
			require.NoError(t, err)
			assert.Equal(t, srv.URL+"/en/?v=javli43uqe", res.SourceURL)
			assert.Equal(t, tc.wantTitle, res.Title)
			if tc.wantCover != "" {
				assert.Equal(t, tc.wantCover, res.CoverURL)
				assert.Equal(t, tc.wantCover, res.PosterURL)
			}
		})
	}
}

func TestExtractRating_VideoReviewScore(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	for _, tc := range []struct {
		name, html string
		nilDoc     bool
		want       *models.Rating
	}{
		{"video_review score ignores script $rating", `<script>var $imagesize = 600; var $rating = "10";</script><div id="video_review" class="item"><table><tr><td class="header">User's Rating:</td><td class="text"><span class="star-rating-control"></span><span class="score">(8.42)</span></td></tr></table></div>`, false, &models.Rating{Score: 8.42}},
		{"video_review unrated ignores script $rating", `<script>var $rating = "10";</script><div id="video_review" class="item"><table><tr><td class="text"><span class="score"></span></td></tr></table></div>`, false, nil},
		{"script $rating alone returns nil", `<script>var $rating = "10";</script><div id="video_info"></div>`, false, nil},
		{"empty parens", `<div id="video_review"><span class="score">()</span></div>`, false, nil},
		{"zero rejected", `<div id="video_review"><span class="score">(0)</span></div>`, false, nil},
		{"above 10 rejected", `<div id="video_review"><span class="score">(10.5)</span></div>`, false, nil},
		{"NaN rejected", `<div id="video_review"><span class="score">(NaN)</span></div>`, false, nil},
		{"Inf rejected", `<div id="video_review"><span class="score">(Inf)</span></div>`, false, nil},
		{"nil doc nested divs", `<script>var $rating = "10";</script><div id="video_review" class="item"><table><tr><td class="text"><div class="star-rating-control"><div class="star-rating"></div></div><span class="score">(7.85)</span></td></tr></table></div><div id="other"><span class="score">(9.9)</span></div>`, true, &models.Rating{Score: 7.85}},
		{"nil doc no leak", `<div id="video_review" class="item"><table><tr><td class="text"></td></tr></table></div><div id="comments"><span class="score">(9.5)</span></div>`, true, nil},
		{"nil doc unclosed div", `<div id="video_review"><span class="score">(6.25)</span>`, true, &models.Rating{Score: 6.25}},
		{"nil doc ignores data-id and hyphenated class", `<div data-id="video_review"><span class="score">(9.0)</span></div><div id="video_review"><span class="score-label">(8.0)</span></div>`, true, nil},
		{"video_rating fallback", `<div id="video_rating"><span class="num">4.5</span> / 5.0</div>`, false, &models.Rating{Score: 4.5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var doc *goquery.Document
			if !tc.nilDoc {
				doc = mustParseDoc(t, tc.html)
			}
			assert.Equal(t, tc.want, s.extractRating(tc.html, doc))
		})
	}
}

func TestSearch_DirectPageURL_Errors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		notFound bool
	}{
		{"fetch error", http.StatusInternalServerError, "internal server error", false},
		{"no video info", http.StatusOK, `<html><body>no video info here</body></html>`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			s := newJLDirect(srv.URL, newURLRewriteTransport(http.DefaultTransport, srv.URL))
			_, err := s.Search(context.Background(), "https://www.javlibrary.com/en/javliay67q.html")
			require.Error(t, err)
			if tc.notFound {
				se, ok := models.AsScraperError(err)
				require.True(t, ok && se.Kind == models.ScraperErrorKindNotFound)
			} else {
				assert.Contains(t, err.Error(), "failed to fetch")
			}
		})
	}
}

func TestURLAndFieldHelpers(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: false, Language: "en", BaseURL: "http://www.javlibrary.com"}, &models.ProxyConfig{}, models.FlareSolverrConfig{})
	for _, tc := range []struct {
		url, want string
		wantErr   bool
	}{
		{"https://www.javlibrary.com/en/?v=javli123", "javli123", false},
		{"https://www.javlibrary.com/?v=javli456", "javli456", false},
		{"https://www.javlibrary.com/en/?keyword=IPX-535", "IPX-535", false},
		{"https://www.javlibrary.com/", "", true},
		{"https://www.javlibrary.com/abc", "", true},
		{"https://www.javlibrary.com/en/javliay67q.html", "javliay67q", false},
		{"https://www.javlibrary.com/ja/javc4dd12.html", "javc4dd12", false},
		{"https://www.javlibrary.com/ab.html", "ab", false},
		{"https://www.javlibrary.com/en/abcde.json", "abcde", false},
		{"https://www.javlibrary.com/en/javliat76u", "javliat76u", false},
		{"https://www.javlibrary.com/en/", "", true},
		{"://invalid", "", true},
	} {
		got, err := s.ExtractIDFromURL(tc.url)
		if tc.wantErr {
			assert.Error(t, err, tc.url)
		} else {
			assert.NoError(t, err, tc.url)
			assert.Equal(t, tc.want, got, tc.url)
		}
	}
	for _, tc := range []struct{ lang, want string }{
		{"ko", "en"}, {"fr", "en"}, {"xx", "en"}, {"cn", "cn"}, {"tw", "tw"},
	} {
		assert.Equal(t, tc.want, newScraper(&models.ScraperSettings{Language: tc.lang, BaseURL: "http://www.javlibrary.com"}, &models.ProxyConfig{}, models.FlareSolverrConfig{}).language)
	}
	_, err := s.Search(context.Background(), "IPX-123")
	assert.ErrorContains(t, err, "disabled")
	assert.Equal(t, "ONED-120", s.extractVideoID(`<div id="video_id" class="item"><table><tbody><tr><td class="header">ID:</td><td class="text">ONED-120</td></tr></tbody></table></div>`))
	assert.Equal(t, "", s.extractVideoID(`<div id="video_info">no video id</div>`))
	assert.Equal(t, "", s.extractVideoID(`<div id="video_title"></div><div id="video_release_date"><table><td class="text">2024-01-01</td></table></div>`))
	assert.Equal(t, "", s.extractVideoID(`<div id="video_id"><table><tr><td class="header">ID:</td></tr></table></div>`))
	redacted := redactPageURL("https://user:pass@www.javlibrary.com/en/?v=javmeABCDE&token=secret")
	assert.NotContains(t, redacted, "user:pass")
	assert.NotContains(t, redacted, "token=secret")
	assert.Contains(t, redacted, "v=javmeABCDE")
	assert.Equal(t, "://invalid", redactPageURL("://invalid"))
	assert.Equal(t, "en", languageFromURL("https://www.javlibrary.com/en/javliay67q.html", "ja"))
	assert.Equal(t, "ja", languageFromURL("https://www.javlibrary.com/ja/?v=javmeABCDE", "en"))
	assert.Equal(t, "en", languageFromURL("https://www.javlibrary.com/en/?v=javmeABCDE", "ja"))
	assert.Equal(t, "ja", languageFromURL("https://www.javlibrary.com/?v=javmeABCDE", "ja"))
	assert.Equal(t, "en", languageFromURL("://invalid", "en"))
	assert.Equal(t, "javmeABCDE", pageIDFromURL("https://www.javlibrary.com/en/?v=javmeABCDE"))
	assert.Equal(t, "javliay67q", pageIDFromURL("https://www.javlibrary.com/en/javliay67q.html"))
	assert.Equal(t, "test123", pageIDFromURL("https://www.javlibrary.com/en/test123.html"))
	assert.Equal(t, "", pageIDFromURL("://invalid"))
	assert.Equal(t, "", pageIDFromURL("https://www.javlibrary.com/"))
	assert.False(t, isDirectPageURL("://invalid-url"))
	assert.False(t, isDirectPageURL(""))
	assert.Equal(t, "https://example.com/sample_movie.mp4", s.extractTrailerURL(`<a href="https://example.com/sample_movie.mp4">sample</a>`))
	assert.Equal(t, "", s.extractTrailerURL(`<div>no trailer</div>`))
	assert.Contains(t, s.extractTrailerURL(`<a href="https://example.com/sample_video/sample.mp4">trailer</a>`), "sample.mp4")
	_ = s.extractTrailerURL(`<video src="https://example.com/sample.mp4">test</video>`)
	assert.Equal(t, 2024, s.extractReleaseDate(`Release Date: 2024-06-01`).Year())
	assert.Equal(t, 90, s.extractRuntime(`Length: 90 min`))
	assert.Equal(t, "A great movie description", s.extractDescription(`<meta name="description" content="A great movie description">`))
	_ = s.extractDescription(`<div id="video_review">` + strings.Repeat("This is a great movie with many scenes. ", 3) + `</div>`)
	for _, tc := range []struct {
		host string
		want bool
	}{
		{"javlibrary.com", true}, {"c.impact.jp", true}, {"example.com", false}, {"", false},
	} {
		_, _, ok := s.ResolveDownloadProxyForHost(tc.host)
		assert.Equal(t, tc.want, ok, tc.host)
	}
}

func TestBatch6_CookieStoreDedupAndConcurrentSnapshot(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Cookie"))
		mu.Unlock()
		_, _ = w.Write([]byte("<html><title>OK</title></html>"))
	}))
	defer srv.Close()
	s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), RateLimiter: ratelimit.NewLimiter(0)}}
	s.cookies.Store(nil)
	assert.Nil(t, s.cookies.Snapshot())
	s.cookies.Store([]http.Cookie{{Name: "cf_clearance", Value: "v1"}, {Name: "", Value: "ignored"}})
	s.cookies.Store([]http.Cookie{{Name: "cf_clearance", Value: "v2"}, {Name: "over18", Value: "18"}})
	require.Len(t, s.cookies.Snapshot(), 2)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); s.cookies.Store([]http.Cookie{{Name: "cf_clearance", Value: "v3"}}) }()
		go func() {
			defer wg.Done()
			html, err := s.fetchPageCtx(context.Background(), srv.URL+"/page")
			assert.NoError(t, err)
			assert.Contains(t, html, "OK")
		}()
	}
	wg.Wait()
	assert.Empty(t, s.Client.Cookies)
	assert.Len(t, s.cookies.Snapshot(), 2)
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, seen, 8)
	for _, h := range seen {
		assert.Contains(t, h, "cf_clearance=")
		assert.Contains(t, h, "over18=18")
	}
}

func TestCastNameOverrideAndEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, attrs, display string
		applied              bool
	}{
		{"live", ` href="vl_star.php?s=aa6sc" rel="tag"`, "Yorimoto Shiori", true},
		{"duplicate href conflicting", ` href="vl_star.php?s=aa6sc" href="vl_star.php?s=other"`, "Yorimoto Shiori", false},
		{"duplicate href reversed", ` href="vl_star.php?s=other" href="vl_star.php?s=aa6sc"`, "Yorimoto Shiori", false},
		{"duplicate href same", ` href="vl_star.php?s=aa6sc" href="vl_star.php?s=aa6sc"`, "Yorimoto Shiori", false},
		{"duplicate href case", ` href="vl_star.php?s=aa6sc" HREF="vl_star.php?s=other"`, "Yorimoto Shiori", false},
		{"uppercase href", ` HREF="vl_star.php?s=aa6sc"`, "Yorimoto Shiori", true},
		{"not anchor", `bbr href="vl_star.php?s=aa6sc"`, "Yorimoto Shiori", false},
		{"unquoted", ` href=vl_star.php?s=aa6sc rel=tag`, "Yorimoto Shiori", true},
		{"quoted href text", ` title='href="vl_star.php?s=other"' href="vl_star.php?s=aa6sc"`, "Yorimoto Shiori", true},
		{"boolean attribute", ` disabled href="vl_star.php?s=aa6sc"`, "Yorimoto Shiori", true},
		{"malformed quote", ` href="vl_star.php?s=aa6sc`, "Yorimoto Shiori", false},
		{"single quote", ` href='vl_star.php?s=aa6sc'`, "Yorimoto Shiori", true},
		{"localized", ` href="/en/vl_star.php?s=aa6sc"`, "Yorimoto Shiori", true},
		{"whitespace", ` href="vl_star.php?s=aa6sc"`, " Yorimoto　 Shiori ", true},
		{"other ID", ` href="vl_star.php?s=other"`, "Yorimoto Shiori", false},
		{"changed name", ` href="vl_star.php?s=aa6sc"`, "Yorimoto New", false},
		{"case", ` href="vl_star.php?s=aa6sc"`, "yorimoto Shiori", false},
		{"native", ` href="vl_star.php?s=aa6sc"`, "依本しおり", false},
		{"stage", ` href="vl_star.php?s=aa6sc"`, "RION", false},
		{"absent href", "", "Yorimoto Shiori", false},
		{"invalid URL", ` href="%zz"`, "Yorimoto Shiori", false},
		{"invalid query", ` href="vl_star.php?s=%zz"`, "Yorimoto Shiori", false},
		{"external", ` href="https://other.invalid/vl_star.php?s=aa6sc"`, "Yorimoto Shiori", false},
		{"protocol relative", ` href="//other.invalid/vl_star.php?s=aa6sc"`, "Yorimoto Shiori", false},
		{"other path", ` href="video.php?s=aa6sc"`, "Yorimoto Shiori", false},
		{"wrong language", ` href="/xx/vl_star.php?s=aa6sc"`, "Yorimoto Shiori", false},
		{"extra path", ` href="/en/other/vl_star.php?s=aa6sc"`, "Yorimoto Shiori", false},
		{"fragment", ` href="vl_star.php?s=aa6sc#other"`, "Yorimoto Shiori", false},
		{"duplicate ID", ` href="vl_star.php?s=aa6sc&amp;s=other"`, "Yorimoto Shiori", false},
		{"wrong query key", ` href="vl_star.php?other=aa6sc"`, "Yorimoto Shiori", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &scraper{BaseScraper: scraperutil.BaseScraper{Settings: nameOverrideSettings()}}
			res, applied := s.castNameOverride(tc.attrs, tc.display)
			require.Equal(t, tc.applied, applied)
			if applied {
				require.Equal(t, models.ActressInfo{FirstName: "Shiori", LastName: "Yorimoto"}, res)
			}
		})
	}
	s := &scraper{BaseScraper: scraperutil.BaseScraper{Settings: nameOverrideSettings()}}
	res, err := s.parseDetailPage(`<span class="star"><a href="vl_star.php?s=aa6sc">Yorimoto New</a></span>`, "TEST", "https://example.invalid/", "en")
	require.NoError(t, err)
	require.Equal(t, models.CastNameUnknownOrder, res.CastNameProvenance[0].State)
	require.Equal(t, "Yorimoto New", res.CastNameProvenance[0].DisplayName)
	require.Equal(t, models.ActressInfo{FirstName: "Yorimoto", LastName: "New"}, res.Actresses[0])
	require.Nil(t, castNameProvenance(nil, nil))
	require.Nil(t, castNameProvenance([]models.ActressInfo{{FirstName: "Test"}}, nil))

	raw, err := os.ReadFile("testdata/cast_name_overrides.html")
	require.NoError(t, err)
	for _, overridden := range []bool{false, true} {
		s := &scraper{}
		if overridden {
			s.Settings = nameOverrideSettings()
		}
		res, err := s.parseDetailPage(string(raw), "HJMO-732", "https://www.javlibrary.com/en/javme3q25q.html", "en")
		require.NoError(t, err)
		require.Len(t, res.CastNameEvidence, len(res.Actresses))
		require.Equal(t, models.CastNameEvidence{SourceID: "aa6sc", DisplayName: "Yorimoto Shiori", ManualOverride: overridden}, res.CastNameEvidence[0])
		require.Equal(t, models.CastNameEvidence{SourceID: "jnka", DisplayName: "Jenna Jameson"}, res.CastNameEvidence[1])
		before, err := json.Marshal(res)
		require.NoError(t, err)
		clone := res.Clone()
		clone.CastNameEvidence[0].SourceID = "changed"
		require.Equal(t, "aa6sc", res.CastNameEvidence[0].SourceID)
		clone.CastNameEvidence = nil
		after, err := json.Marshal(clone)
		require.NoError(t, err)
		require.JSONEq(t, string(before), string(after))
	}
}

func TestFetchPageCtxPropagatesContextErrorDuringSolve(t *testing.T) {
	challengeHTML := `<html><head><title>Just a moment...</title></head><body>Checking your browser before accessing</body></html>`
	for _, tc := range []struct {
		name           string
		directStatus   int
		directBody     string
		cancelOnSolve  bool
		timeout        time.Duration
		wantContextErr error
	}{
		{"direct 403 canceled during solve", http.StatusForbidden, "forbidden", true, 0, context.Canceled},
		{"direct challenge deadline exceeded during solve", http.StatusOK, challengeHTML, false, 150 * time.Millisecond, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var solves atomic.Int32
			started := make(chan struct{}, 1)
			solver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct{ Cmd string }
				require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
				w.Header().Set("Content-Type", "application/json")
				switch req.Cmd {
				case "sessions.create":
					_, _ = io.WriteString(w, `{"status":"ok","session":"s1"}`)
				case "request.get":
					solves.Add(1)
					select {
					case started <- struct{}{}:
					default:
					}
					<-r.Context().Done()
				default:
					_, _ = io.WriteString(w, `{"status":"ok"}`)
				}
			}))
			t.Cleanup(solver.Close)
			s := newScraper(&models.ScraperSettings{Enabled: true, UseFlareSolverr: true}, nil, models.FlareSolverrConfig{Enabled: true, URL: solver.URL, Timeout: 5})
			require.NotNil(t, s.flaresolverr)
			t.Cleanup(func() { require.NoError(t, s.Close()) })
			s.Client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return htmlResp(req, tc.directStatus, tc.directBody), nil
			}))
			var ctx context.Context
			var cancel context.CancelFunc
			if tc.cancelOnSolve {
				ctx, cancel = context.WithCancel(context.Background())
				done := make(chan struct{})
				defer close(done)
				go func() {
					select {
					case <-started:
						cancel()
					case <-done:
					}
				}()
			} else {
				ctx, cancel = context.WithTimeout(context.Background(), tc.timeout)
			}
			defer cancel()
			html, err := s.fetchPageCtx(ctx, "https://www.javlibrary.com/en/?v=fixture")
			require.ErrorIs(t, err, tc.wantContextErr)
			_, isScraperErr := models.AsScraperError(err)
			assert.False(t, isScraperErr)
			assert.Empty(t, html)
			assert.Equal(t, int32(1), solves.Load())
		})
	}
}

func TestSearchNeverReturnsAnotherTitle(t *testing.T) {
	detail := func(id string) string {
		return fmt.Sprintf(`<html><head><title>%s Title of %s - JAVLibrary</title></head><body><div id="video_info"><div id="video_id"><td class="text">%s</td></div><div id="video_date"><td class="text">2024-01-15</td></div><div id="video_length"><td class="text">120</td></div></div></body></html>`, id, id, id)
	}
	cards := func(ids ...string) string {
		var b strings.Builder
		for _, id := range ids {
			fmt.Fprintf(&b, `<div class="video" id="vid_%s"><div class="id">%s</div></div>`, strings.ToLower(strings.ReplaceAll(id, "-", "")), id)
		}
		return "<html><body>" + b.String() + "</body></html>"
	}
	for _, tc := range []struct {
		name, query, search, wantID string
		pages                       map[string]string
	}{
		{"longer numbers only", "ABC-12", cards("ABC-120", "ABC-121"), "", map[string]string{"abc120": detail("ABC-120"), "abc121": detail("ABC-121")}},
		{"zero-padded matches", "ABC-12", cards("ABC-120", "ABC-012"), "ABC-012", map[string]string{"abc120": detail("ABC-120"), "abc012": detail("ABC-012")}},
		{"lands on another detail", "ABC-12", detail("ABC-120"), "", nil},
		{"legacy link to another title", "ABC-12", `<html><body><a href="?v=abc120">ABC-120</a></body></html>`, "", map[string]string{"abc120": detail("ABC-120")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "vl_searchbyid") {
					_, _ = fmt.Fprint(w, tc.search)
					return
				}
				page, ok := tc.pages[r.URL.Query().Get("v")]
				if !ok {
					http.NotFound(w, r)
					return
				}
				_, _ = fmt.Fprint(w, page)
			}))
			defer ts.Close()
			res, err := newJLHTTPTScraper(ts, true).Search(t.Context(), tc.query)
			if tc.wantID != "" {
				require.NoError(t, err)
				require.Equal(t, tc.wantID, res.ID)
				return
			}
			var notFound *models.ScraperError
			require.ErrorAs(t, err, &notFound, "got result %+v", res)
			require.Equal(t, models.ScraperErrorKindNotFound, notFound.Kind)
		})
	}
}

func TestKeywordSearchKeepsURLBytesAndResult(t *testing.T) {
	const fixture = `<title>Fixture entry - JAVLibrary</title><div id="video_info"></div>`
	for _, tc := range []struct {
		name, base, lang, input, wantURL, html string
	}{
		{"unicode and reserved", "https://www.javlibrary.com:8443/catalog%2Farchive", "ja", "日本 + 100% & title", "https://www.javlibrary.com:8443/catalog%2Farchive/ja/vl_searchbyid.php?keyword=%E6%97%A5%E6%9C%AC+%2B+100%25+%26+title", fixture},
		{"no matches", "https://www.javlibrary.org", "en", "FIX-000", "https://www.javlibrary.org/en/vl_searchbyid.php?keyword=FIX-000", `<title>No results</title>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s := newJLDirect(tc.base, roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, http.MethodGet, req.Method)
				require.Equal(t, tc.wantURL, req.URL.String())
				require.Equal(t, tc.input, req.URL.Query().Get("keyword"))
				return htmlResp(req, http.StatusOK, tc.html), nil
			}))
			s.language = tc.lang
			u, err := s.GetURL(t.Context(), tc.input)
			require.NoError(t, err)
			require.Equal(t, tc.wantURL, u)
			require.Zero(t, calls)
			res, err := s.Search(t.Context(), tc.input)
			require.Equal(t, 1, calls)
			if tc.html != fixture {
				var notFound *models.ScraperError
				require.ErrorAs(t, err, &notFound)
				require.EqualError(t, err, models.NewScraperNotFoundError("JavLibrary", "movie FIX-000 not found on JavLibrary").Error())
				require.Nil(t, res)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantURL, res.SourceURL)
			require.Equal(t, tc.input, res.ID)
			require.Equal(t, "Fixture entry", res.Title)
			require.Equal(t, tc.lang, res.Language)
		})
	}
}

func TestOfflineEdgesAndErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><body><p>No video here</p></body></html>`))
	}))
	defer srv.Close()
	s := newJLHTTPTScraper(srv, true)
	_, err := s.ScrapeURL(context.Background(), "https://example.com/test")
	require.ErrorContains(t, err, "not handled")
	_, err = s.ScrapeURL(context.Background(), "http://www.javlibrary.com/en/?v=12345")
	require.Error(t, err)
	_, err = s.ScrapeURL(context.Background(), "https://www.javlibrary.com/en/invalid")
	require.Error(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = s.Search(ctx, "ABC-123")
	require.Error(t, err)

	for _, lang := range []string{"", "en", "ja", "cn", "tw"} {
		require.NoError(t, validateScraperSettings(&models.ScraperSettings{Language: lang, BaseURL: "https://www.javlibrary.com"}))
	}
	require.ErrorContains(t, validateScraperSettings(&models.ScraperSettings{Language: "fr"}), "language")
	require.Error(t, validateScraperSettings(&models.ScraperSettings{BaseURL: "https://unrelated.invalid"}))

	sCancel := &scraper{BaseScraper: scraperutil.BaseScraper{
		RateLimiter: ratelimit.NewLimiter(time.Hour),
		Client: resty.New().SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
			t.Error("cancelled fetch dispatched")
			return nil, io.ErrUnexpectedEOF
		})),
	}}
	body, err := sCancel.fetchPageCtx(ctx, "https://www.javlibrary.com/en/?v=fixture")
	require.Empty(t, body)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorContains(t, err, "rate limit wait failed")

	sFail := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	sFail.RateLimiter = ratelimit.NewLimiter(0)
	calls := 0
	sFail.Client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return htmlResp(req, 200, `<div class="video" id="vid_fixture"><div class="id">ABC-123</div></div>`), nil
		}
		return nil, io.ErrUnexpectedEOF
	}))
	res, err := sFail.Search(context.Background(), "ABC-123")
	require.Nil(t, res)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.ErrorContains(t, err, "failed to fetch detail page")
	require.Equal(t, 2, calls)

	root := &html.Node{Type: html.DocumentNode}
	root.AppendChild(&html.Node{Type: html.ErrorNode})
	res, err = (&scraper{}).ParseHTML(goquery.NewDocumentFromNode(root), "https://www.javlibrary.com/en/?v=fixture")
	require.Nil(t, res)
	require.ErrorContains(t, err, "javlibrary: failed to render document to HTML")

	reqs := 0
	s403 := newJLDirect("http://www.javlibrary.com", roundTripFunc(func(req *http.Request) (*http.Response, error) {
		reqs++
		return htmlResp(req, http.StatusForbidden, "forbidden"), nil
	}))
	_, err = s403.ScrapeURL(context.Background(), "http://www.javlibrary.com/en/?v=test")
	require.ErrorContains(t, err, "403")
	assert.Equal(t, 1, reqs)
}

type galleryBody struct {
	io.Reader
	closes int
}

func (b *galleryBody) Close() error { b.closes++; return nil }

func TestSearchGalleryNormalizationExcludesPoster(t *testing.T) {
	const page = "https://www.javlibrary.com/en/javfixture001.html"
	const media = "https://awsimgsrc.dmm.com/dig/digital/amateur/fixture001/fixture001"
	const other = "https://images.example.test/sample-2.jpg"
	doc := `<title>Fixture gallery - JAVLibrary</title><div id="video_info"></div><div id="video_id"><td class="text">FIX-001</td></div><img id="video_jacket_img" src="` + media + `pl.jpg"><img data-src="` + media + `PS.jpg"><img data-src="` + media + `PL.jpg"><img data-src="` + media + `jp-1.jpg"><img data-src="` + media + `ps.jpg"><img data-src="` + other + `">`
	s := newScraper(&models.ScraperSettings{Enabled: true, Language: "en"}, nil, models.FlareSolverrConfig{})
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	var requests []string
	var bodies []*galleryBody
	s.Client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests = append(requests, r.Method+" "+r.URL.String())
		status, content := http.StatusOK, doc
		switch {
		case r.Method == http.MethodGet && r.URL.String() == page:
		case r.Method == http.MethodGet && r.URL.String() == media+"ps.jpg":
			status, content = http.StatusNotFound, "not found"
		default:
			return nil, fmt.Errorf("unexpected owned fixture request: %s %s", r.Method, r.URL)
		}
		b := &galleryBody{Reader: strings.NewReader(content)}
		bodies = append(bodies, b)
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"text/html"}}, Body: b, Request: r}, nil
	}))
	res, err := s.Search(context.Background(), page)
	require.NoError(t, err)
	require.Equal(t, []string{media + "jp-1.jpg", other}, res.ScreenshotURL)
	require.Equal(t, "FIX-001", res.ID)
	require.Equal(t, "FIX-001", res.ContentID)
	require.Equal(t, "Fixture gallery", res.Title)
	require.Equal(t, "en", res.Language)
	require.Equal(t, page, res.SourceURL)
	require.Equal(t, media+"pl.jpg", res.CoverURL)
	require.Equal(t, res.CoverURL, res.PosterURL)
	require.True(t, res.ShouldCropPoster)
	require.Equal(t, []string{"GET " + page, "GET " + media + "ps.jpg"}, requests)
	for _, b := range bodies {
		require.Equal(t, 1, b.closes)
	}
}

func TestParseHTMLAdapterIdentityContract(t *testing.T) {
	for _, tc := range []struct{ name, url, pageID, wantID string }{
		{"page overrides slug", "https://www.javlibrary.com/en/URL-999/?v=opaque", "ABC-123", "ABC-123"},
		{"page survives malformed URL", "https://www.javlibrary.com/%zz", "ABC-123", "ABC-123"},
		{"last nonempty path segment", "https://www.javlibrary.com/en/ABC-123///?v=ignored#fragment", "", "ABC-123"},
		{"relative path", "/en/ABC-123/", "", "ABC-123"},
		{"root has no fallback ID", "https://www.javlibrary.com////?v=opaque", "", ""},
		{"query is not a product ID", "https://www.javlibrary.com?v=ABC-123", "", ""},
		{"malformed URL has no fallback ID", "https://www.javlibrary.com/%zz", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `<html><head><title>Adapter title - JAVLibrary</title></head><body>`
			if tc.pageID != "" {
				body += `<div id="video_id"><table><tr><td class="text">` + tc.pageID + `</td></tr></table></div>`
			}
			res, err := (&scraper{language: "ja"}).ParseHTML(mustParseDoc(t, body+`</body></html>`), tc.url)
			require.NoError(t, err)
			require.Equal(t, tc.wantID, res.ID)
			require.Equal(t, tc.wantID, res.ContentID)
			require.Equal(t, tc.url, res.SourceURL)
			require.Equal(t, "ja", res.Language)
			require.Equal(t, "javlibrary", res.Source)
			require.Equal(t, "Adapter title", res.Title)
			require.Empty(t, res.CoverURL)
		})
	}
}

func TestRejectedDocumentRetainsSafeMetadataFallback(t *testing.T) {
	_, err := goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 510)))
	require.NoError(t, err)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 511)))
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	for _, tc := range []struct {
		name, snippet string
		rating        *models.Rating
	}{
		{"missing rating", `<script>var $rating = "10";</script>`, nil},
		{"malformed rating", `<script>var $rating = "10";</script><div id="video_review"><table><tr><td class="text"><span class="score">(1..2)</span></td></tr></table></div>`, nil},
		{"valid rating", `<script>var $rating = "10";</script><div id="video_review" class="item"><table><tr><td class="text"><div class="star-rating-control"><div class="star-rating"></div></div><span class="score">(8.0)</span></td></tr></table></div>`, &models.Rating{Score: 8}},
	} {
		for _, search := range []bool{false, true} {
			t.Run(tc.name+"/"+map[bool]string{false: "direct detail", true: "search detail"}[search], func(t *testing.T) {
				s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
				calls := 0
				s.Client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
					calls++
					return htmlResp(req, 200, `<title>Known title - JAVLibrary</title><div id="video_info"></div>`+tc.snippet+strings.Repeat("<dl>", 511)), nil
				}))
				var res *models.ScraperResult
				if search {
					res, err = s.Search(context.Background(), "https://www.javlibrary.com/en/?v=javliay67q")
				} else {
					res, err = s.ScrapeURL(context.Background(), "https://www.javlibrary.com/en/?v=javliay67q")
				}
				require.NoError(t, err)
				require.Equal(t, "Known title", res.Title)
				require.Equal(t, "javliay67q", res.ID)
				require.Empty(t, res.Actresses)
				require.Equal(t, tc.rating, res.Rating)
				require.Equal(t, 1, calls)
			})
		}
	}
}

func TestGalleryFallbacksFilterInvalidMediaAndDeduplicate(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	h := `<img data-src="https://example.com/redirect.php?image=01.jpg"><img data-src="https://example.com/loading.jpg"><img data-src="https://example.com/moviepl.jpg"><img data-src="https://example.com/movieps.jpg"><div id="video_gallery"><a href="https://example.com/gallery.jpg">full image</a></div><a href="https://example.com/sample.jpg">sample</a><a href="https://example.com/sample.jpg">duplicate</a>`
	require.Equal(t, []string{"https://example.com/gallery.jpg", "https://example.com/sample.jpg"}, s.extractScreenshotURLs(h))
	require.Equal(t, "https://example.com/clip.mp4", s.extractTrailerURL(`<video src="https://example.com/clip.mp4">sample</video>`))
	require.Equal(t, "?v=valid123", s.extractMovieURLFromHTML(`<div class="video"><div class="id">ABC-123</div></div><div class="video" id="vid_valid123"><div class="id">ABC-123</div></div>`, "ABC-123"))
	actresses, _ := s.extractActressesWithEvidence(`<span class="star"><a href="vl_star.php?s=aa"> </a></span><span class="star"><a href="vl_star.php?s=bb">Alice</a></span><span class="star"><a href="vl_star.php?s=cc">Alice</a></span>`)
	require.Len(t, actresses, 1)
}
