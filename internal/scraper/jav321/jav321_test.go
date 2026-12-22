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

func htmlResponse(req *http.Request, statusCode int, body string) *http.Response {
	return &http.Response{
		StatusCode: statusCode,
		Header:     http.Header{"Content-Type": []string{"text/html; charset=UTF-8"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func newStaticHTMLTransport(responses map[string]string) http.RoundTripper {
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodPost && req.URL.Path == "/search" {
			if body, ok := responses["/search"]; ok {
				return htmlResponse(req, http.StatusOK, body), nil
			}
		}
		for path, body := range responses {
			if strings.Contains(req.URL.String(), path) || strings.Contains(path, req.URL.Path) {
				return htmlResponse(req, http.StatusOK, body), nil
			}
		}
		return htmlResponse(req, http.StatusNotFound, "not found"), nil
	})
}

func testSettings(baseURL string) *models.ScraperSettings {
	return &models.ScraperSettings{Enabled: true, RateLimit: 0, BaseURL: baseURL}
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
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}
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
		{"not-a-url", "", true},
		{"://bad-url", "", true},
		{"https://jp.jav321.com/search/ABC-123", "", true},
	} {
		t.Run(tt.url, func(t *testing.T) {
			got, err := s.ExtractIDFromURL(tt.url)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.want, got)
			}
		})
	}

	for _, tc := range []struct {
		host string
		want bool
	}{
		{"jav321.com", true},
		{"", false},
		{"example.com", false},
	} {
		_, _, ok := s.ResolveDownloadProxyForHost(tc.host)
		assert.Equal(t, tc.want, ok, tc.host)
	}

	for _, tc := range []struct{ in, want string }{
		{"T28-623", "T28-623"},
		{"300MIUM-123", "300MIUM-123"},
		{"IPX-535HD", "IPX-535HD"},
		{"DV-818AI", "DV-818AI"},
		{"https://www2.jav321.com/video/t28-623", "T28-623"},
		{"https://www2.jav321.com/", ""},
		{"ABC-123", "ABC-123"},
		{"ABC123", "ABC123"},
		{"abc_123", ""},
		{"invalid", ""},
		{"", ""},
	} {
		assert.Equal(t, tc.want, extractID(tc.in), tc.in)
	}

	assert.Equal(t, "H90 Busty Part1 S1", stripTrailingID("H90 Busty Part1 S1 T28-623"))
	assert.Equal(t, "H90 Busty Part1 S1", stripTrailingID("IPX-535HD H90 Busty Part1 S1"))
	assert.Equal(t, "H90 Busty Part1 S1", stripTitleID("H90 Busty Part1 S1 ipx535", "IPX535"))

	for _, tc := range []struct{ name, src, page, want string }{
		{"empty page ID", "https://www.jav321.com/video/261ara-193", "", ""},
		{"already prefixed", "https://www.jav321.com/video/261ara-193", "261ARA-193", "261ARA-193"},
		{"invalid URL", "://bad", "ARA-193", "ARA-193"},
		{"non video path", "https://www.jav321.com/other/261ara-193", "ARA-193", "ARA-193"},
		{"compact DMM path", "https://jp.jav321.com/video/118abf00342", "ABF-342", "ABF-342"},
		{"no numeric prefix", "https://jp.jav321.com/video/ara-193", "ARA-193", "ARA-193"},
		{"conflicting page ID", "https://www.jav321.com/video/261ara-193", "OTHER-999", "OTHER-999"},
		{"suffix differs", "https://www.jav321.com/video/261ara-193", "ARA-193Z", "ARA-193Z"},
		{"preserves prefix", "https://www.jav321.com/video/261ara-193", "ARA-193", "261ARA-193"},
		{"trailing slash", "https://en.jav321.com/video/261ara-308/", "ARA-308", "261ARA-308"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, preferPrefixedVideoPathID(tc.src, tc.page))
		})
	}
}

func TestParsers(t *testing.T) {
	res := parseDetailPage(mustDoc(t, `<html><head><meta property="og:title" content="Fallback Title - JAV321"><meta name="description" content="short"><meta property="og:description" content="window.ads should be ignored because it looks like ad markup"></head><body><b>ID</b> : XYZ-999<br><b>description</b> : This fallback description is long enough to pass validation.<br><b>actor</b> : Jane Doe | 花子<br><a href="/snapshot/a"></a><a href="/snapshot/b"></a></body></html>`), "https://jp.jav321.com/video/xyz999", "XYZ-999")
	assert.Equal(t, "This fallback description is long enough to pass validation.", res.Description)
	assert.Equal(t, "Fallback Title", res.Title)
	assert.Equal(t, []string{"https://jp.jav321.com/snapshot/a", "https://jp.jav321.com/snapshot/b"}, res.ScreenshotURL)

	for _, tc := range []struct {
		name, section string
		want          []models.ActressInfo
	}{
		{"delimiter-only", ` , / | ・ 、 `, []models.ActressInfo{}},
		{"overlong skipped", `<a href="/actor/long">` + strings.Repeat("x", 81) + `</a> <a href="/actor/alice">Alice Smith</a>`, []models.ActressInfo{{FirstName: "Alice", LastName: "Smith"}}},
		{"blank and duplicate anchors", `<a href="/actor/empty"> </a><a href="/actor/alice">Alice Smith</a><a href="/actor/alice-again">Alice Smith</a><a href="/actor/bob">Bob Jones</a>`, []models.ActressInfo{{FirstName: "Alice", LastName: "Smith"}, {FirstName: "Bob", LastName: "Jones"}}},
		{"duplicate plaintext", `Alice / Alice / Bob`, []models.ActressInfo{{FirstName: "Alice"}, {FirstName: "Bob"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const src = "https://jp.jav321.com/video/abc00123"
			got := ParseHTML(mustDoc(t, `<html><head><title>Fixture title</title></head><body><b>品番</b>: ABC-123<br><b>出演者</b>: `+tc.section+`<br></body></html>`), src)
			require.Equal(t, "ABC-123", got.ID)
			require.Equal(t, "Fixture title", got.Title)
			require.Equal(t, src, got.SourceURL)
			require.Equal(t, tc.want, got.Actresses)
		})
	}

	got := ParseHTML(mustDoc(t, `<html><body><div class="panel-heading"><h3>H90 Busty Part1 S1 T28-623</h3></div><div><b>品番</b>: T28-623<br><b>出演者</b>: <a href="/star/1">桜もも（別名）</a><br></div></body></html>`), "https://jp.jav321.com/video/t28623")
	assert.Equal(t, "T28-623", got.ID)
	assert.Equal(t, "H90 Busty Part1 S1", got.Title)
	require.Len(t, got.Actresses, 1)
	assert.Equal(t, "桜もも(別名)", got.Actresses[0].JapaneseName)

	fb := parseDetailPage(mustDoc(t, `<div class="panel-heading"><h3>H90 Busty Part1 S1</h3></div>`), "https://jp.jav321.com/video/abc123", "ABC-123")
	assert.Equal(t, "ABC-123", fb.ID)
	assert.Equal(t, "H90 Busty Part1 S1", fb.Title)
	assert.Equal(t, "T28-623", ParseHTML(mustDoc(t, `<div class="panel-heading"><h3>H90 Busty Part1 S1 T28-623</h3></div>`), "https://jp.jav321.com/video/t28623").ID)
	assert.Equal(t, "ABC-999", ParseHTML(mustDoc(t, `<html><head><title>H90 Busty Part1 S1 ABC-999 - JAV321</title></head></html>`), "https://jp.jav321.com/video/abc999").ID)

	assert.Equal(t, "Maker Name", extractLabeledAnchorValue(`<b>メーカー</b>: <a href="/maker/1">Maker Name</a><br>`, []string{"メーカー"}))
	assert.Equal(t, []string{"Genre1", "Genre2"}, extractGenres(mustDoc(t, `<a href="/genre/1">Genre1</a><a href="/genre/2">Genre2</a><a href="/genre/1">Genre1</a>`)))
	assert.Equal(t, "https://example.com/cover.jpg", extractCoverURL(mustDoc(t, `<html><head><meta property="og:image" content="https://example.com/cover.jpg"></head></html>`), "https://jp.jav321.com"))
	assert.NotNil(t, ParseHTML(mustDoc(t, `<div class="panel-heading"><h3>Title</h3></div><b>発売日</b> : 2023-01-15<br>`), "https://jav321.com/movie/abp-420").ReleaseDate)
	assert.Equal(t, 120, ParseHTML(mustDoc(t, `<div class="panel-heading"><h3>Title</h3></div><b>収録時間</b> : 120分<br>`), "https://jav321.com/movie/abp-420").Runtime)
	assert.Equal(t, []string{"https://www.jav321.com/one.jpg"}, extractScreenshotURLs(mustDoc(t, `<a href="/snapshot/1"><img src=" "></a><a href="/snapshot/2"><img src="/one.jpg"></a><a href="/snapshot/3"><img src="/one.jpg"></a>`), "https://www.jav321.com"))
}

func TestSearchAndScrapeURL(t *testing.T) {
	t.Run("search success", func(t *testing.T) {
		s := newTransportScraper("https://jp.jav321.com", newStaticHTMLTransport(map[string]string{
			"/search":        `<html><body><a href="/video/IPX-456">IPX-456 テスト映画</a></body></html>`,
			"/video/IPX-456": `<html><body><div class="col-md-12"><h3>IPX-456 テスト映画</h3><table><tr><td>品番：</td><td>IPX-456</td></tr><tr><td>配信開始日：</td><td>2024-03-15</td></tr><tr><td>収録時間：</td><td>90分</td></tr><tr><td>メーカー：</td><td><a>TestMaker</a></td></tr></table></div></body></html>`,
		}), 0)
		res, err := s.Search(context.Background(), "IPX-456")
		require.NoError(t, err)
		assert.Equal(t, "IPX-456", res.ID)
	})
	t.Run("search URL returns not found", func(t *testing.T) {
		s := newTransportScraper("https://jp.jav321.com", nil, 0)
		_, err := s.ScrapeURL(context.Background(), "https://jp.jav321.com/search?sn=IPX-123")
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
	})
	t.Run("unhandled URL empty ID disabled", func(t *testing.T) {
		s := newScraper(testSettings("https://jp.jav321.com"), nil, models.FlareSolverrConfig{})
		_, err := s.ScrapeURL(context.Background(), "https://example.com/test")
		require.ErrorContains(t, err, "not handled")
		_, err = s.GetURL(context.Background(), "")
		require.ErrorContains(t, err, "cannot be empty")
		st := testSettings("https://jp.jav321.com")
		st.Enabled = false
		_, err = newScraper(st, nil, models.FlareSolverrConfig{}).Search(context.Background(), "ABC-123")
		require.ErrorContains(t, err, "disabled")
	})
	t.Run("search non-200", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()
		_, err := newScraper(testSettings(srv.URL), nil, models.FlareSolverrConfig{}).GetURL(context.Background(), "ABC-123")
		require.Error(t, err)
	})
	for _, status := range []int{0, 502} {
		t.Run(fmt.Sprintf("detail_failure_%d", status), func(t *testing.T) {
			calls := 0
			s := newTransportScraper("https://www.jav321.com", roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				if status == 0 {
					return nil, io.ErrUnexpectedEOF
				}
				return htmlResponse(req, status, ""), nil
			}), 0)
			res, err := s.Search(context.Background(), "https://www.jav321.com/video/ABC-123")
			require.Nil(t, res)
			require.Equal(t, 1, calls)
			if status == 0 {
				require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			} else {
				se, ok := models.AsScraperError(err)
				require.True(t, ok)
				require.Equal(t, models.ScraperErrorKindUnavailable, se.Kind)
				require.Equal(t, http.StatusBadGateway, se.StatusCode)
			}
		})
	}
	for _, tc := range []struct{ name, html string }{
		{"one unmatched link", `<div><a href="/video/opaque">title without ID</a></div>`},
		{"multiple unmatched links", `<div><a href="/video/one">one</a><a href="/video/two">two</a></div>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s := newTransportScraper("https://www.jav321.com", roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, http.MethodPost, req.Method)
				require.Equal(t, "/search", req.URL.Path)
				require.NoError(t, req.ParseForm())
				require.Equal(t, "ABC-123", req.Form.Get("sn"))
				return htmlResponse(req, 200, tc.html), nil
			}), 0)
			found, err := s.GetURL(context.Background(), "ABC-123")
			require.Empty(t, found)
			require.Equal(t, 1, calls)
			require.Error(t, err)
		})
	}
	t.Run("cancelled get url", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		found, err := newTransportScraper("https://www.jav321.com", nil, time.Hour).GetURL(ctx, "ABC-123")
		require.Empty(t, found)
		require.ErrorIs(t, err, context.Canceled)
	})
	t.Run("preserves prefixed video path ID", func(t *testing.T) {
		s := newTransportScraper("https://www.jav321.com", roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return htmlResponse(req, http.StatusOK, `<html><body><div class="panel-heading"><h3>Riri-chan ara-193</h3></div><b>品番</b>: ara-193<br></body></html>`), nil
		}), 0)
		got, err := s.ScrapeURL(context.Background(), "https://www.jav321.com/video/261ara-193")
		require.NoError(t, err)
		assert.Equal(t, "261ARA-193", got.ID)
		assert.Equal(t, "261ARA-193", got.ContentID)
		assert.Equal(t, "Riri-chan", got.Title)
	})
	for _, tc := range []struct {
		name, query, redir, pageID, msgContains string
	}{
		{"bare number redirect", "82", "/video/adn00823", "ADN-823", ""},
		{"wrong title detail page", "BF-342", "/video/bf00342", "ABF-342", "Jav321 page is ABF-342"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/search" {
					http.Redirect(w, r, srv.URL+tc.redir, http.StatusFound)
					return
				}
				_, _ = fmt.Fprintf(w, `<html><body><h3>Other title</h3><b>品番</b>: %s<br></body></html>`, tc.pageID)
			}))
			defer srv.Close()
			res, err := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: srv.URL}, nil, models.FlareSolverrConfig{}).Search(context.Background(), tc.query)
			require.Nil(t, res)
			se, ok := models.AsScraperError(err)
			require.True(t, ok, "error %v", err)
			assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
			if tc.msgContains != "" {
				assert.Contains(t, se.Message, tc.msgContains)
			}
		})
	}
}

func TestOfflineHTMLNestingLimit(t *testing.T) {
	deep := strings.Repeat("<dl>", 511)
	_, err := goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 510)))
	require.NoError(t, err)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(deep))
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	for _, mode := range []string{"direct", "search", "geturl"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			s := newTransportScraper("https://www.jav321.com", roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				return htmlResponse(req, 200, deep), nil
			}), 0)
			switch mode {
			case "direct":
				res, err := s.ScrapeURL(context.Background(), "https://www.jav321.com/video/ABC-123")
				require.Nil(t, res)
				require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
			case "search":
				res, err := s.Search(context.Background(), "https://www.jav321.com/video/ABC-123")
				require.Nil(t, res)
				require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
			case "geturl":
				target, err := s.GetURL(context.Background(), "ABC-123")
				require.Empty(t, target)
				require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
			}
			require.Equal(t, 1, calls)
		})
	}
}
