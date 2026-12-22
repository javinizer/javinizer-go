package dlgetchu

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

func testSettings(baseURL string) *models.ScraperSettings {
	return &models.ScraperSettings{Enabled: true, RateLimit: 0, BaseURL: baseURL}
}

func baseScraper(baseURL string, client *resty.Client) *scraper {
	if client == nil {
		client = resty.New()
	}
	return &scraper{BaseScraper: scraperutil.BaseScraper{Client: client, Enabled: true, BaseURL: baseURL, RateLimiter: ratelimit.NewLimiter(0), Settings: models.ScraperSettings{Enabled: true, BaseURL: baseURL}}}
}

func mustDoc(t *testing.T, html string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)
	return doc
}

func dlgetchuSearchPage(results string) string {
	return `<html><body><table><tr><td class="m_main_l"><a href="https://dl.getchu.com/i/item4099999">Ranking #1</a></td>
<td class="m_main_c"><table><tr><td class="waku_title_pro" align="left"><div>検索結果<br></div></td></tr>
<tr><td class="waku_main" align="center">` + results + `</td></tr></table>
<table><tr><td class="waku_title_pro" align="left"><div>商業作品｜詳細検索<br></div></td></tr>
<tr><td class="waku_main" align="center"><form action="/search/search_list.php"></form></td></tr></table></td>
<td class="m_main_r"><a href="/i/item4088888">Pickup</a></td></tr></table></body></html>`
}

func dlgetchuResult(itemID, title string) string {
	return fmt.Sprintf(`<table><tr><td><a href="https://dl.getchu.com/i/item%[1]s"><img src="/data/item_img/1/%[1]s/%[1]ssmall.jpg"></a></td><td><div><a href="https://dl.getchu.com/i/item%[1]s">%[2]s</a> (ブランド：<a href="https://dl.getchu.com/search/search_list.php?action=search&mode=search&brand_id=1">Brand</a>)</div></td></tr></table>`, itemID, title)
}

func dlgetchuIDGuardServer(t *testing.T, results string) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch {
		case r.URL.Path == "/search/search_list.php" && r.URL.Query().Get("action") == "search":
			_, _ = fmt.Fprint(w, dlgetchuSearchPage(results))
		case r.URL.Query().Has("search_keyword"):
			_, _ = fmt.Fprint(w, `<html><body><div>新着作品</div><a href="/i/item4077777">New arrival</a></body></html>`)
		case strings.HasPrefix(r.URL.Path, "/i/item"):
			id := strings.TrimPrefix(r.URL.Path, "/i/item")
			_, _ = fmt.Fprintf(w, `<html><head><meta property="og:title" content="Item %[1]s"></head><body><div>作品ID：%[1]s</div></body></html>`, id)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

func TestBasicScraperBehavior(t *testing.T) {
	s := newScraper(testSettings("https://dl.getchu.com"), nil, models.FlareSolverrConfig{})
	assert.Equal(t, "dlgetchu", s.Name())

	for _, tc := range []struct {
		id, want string
		wantErr  bool
	}{
		{"https://dl.getchu.com/i/item12345", "https://dl.getchu.com/i/item12345", false},
		{"", "", true},
	} {
		t.Run("getURL/"+tc.id, func(t *testing.T) {
			u, err := s.GetURL(context.Background(), tc.id)
			if tc.wantErr {
				assert.Error(t, err)
				assert.Empty(t, u)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tc.want, u)
			}
		})
	}

	for _, tc := range []struct {
		host string
		want bool
	}{
		{"dl.getchu.com", true}, {"www.getchu.com", true}, {"", false}, {"example.com", false},
	} {
		t.Run("proxy/"+tc.host, func(t *testing.T) {
			_, _, ok := s.ResolveDownloadProxyForHost(tc.host)
			assert.Equal(t, tc.want, ok)
		})
	}

	ds := testSettings("https://dl.getchu.com")
	ds.Enabled = false
	res, err := newScraper(ds, nil, models.FlareSolverrConfig{}).Search(context.Background(), "12345")
	assert.Nil(t, res)
	assert.ErrorContains(t, err, "DLgetchu scraper is disabled")

	_, err = newScraper(testSettings("http://dl.getchu.com"), nil, models.FlareSolverrConfig{}).ScrapeURL(context.Background(), "https://example.com/i/item12345")
	require.ErrorContains(t, err, "not handled")
}

func TestGetURLCtxPropagatesErrorsAndAborts(t *testing.T) {
	for _, id := range []string{"12345", "non-numeric"} {
		t.Run("canceled/"+id, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err := baseScraper("http://dl.getchu.local", nil).GetURL(ctx, id)
			require.ErrorIs(t, err, context.Canceled)
		})
	}

	for _, status := range []int{http.StatusForbidden, http.StatusUnavailableForLegalReasons, http.StatusTooManyRequests} {
		for _, tc := range []struct{ label, id string }{{"direct", "12345"}, {"search", "non-numeric"}} {
			t.Run(tc.label+"_"+http.StatusText(status), func(t *testing.T) {
				var hits atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					hits.Add(1)
					w.WriteHeader(status)
				}))
				defer srv.Close()
				_, err := baseScraper(srv.URL, nil).GetURL(context.Background(), tc.id)
				se, ok := models.AsScraperError(err)
				require.True(t, ok)
				assert.Equal(t, status, se.StatusCode)
				assert.Equal(t, int32(1), hits.Load())
			})
		}
	}

	t.Run("cloudflare challenge", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<html><title>Just a moment...</title><body>Checking your browser before accessing</body></html>`))
		}))
		defer srv.Close()
		_, err := baseScraper(srv.URL, nil).GetURL(context.Background(), "12345")
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, models.ScraperErrorKindBlocked, se.Kind)
		assert.Equal(t, int32(1), hits.Load())
	})

	t.Run("503 surfaced", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
		defer srv.Close()
		_, err := baseScraper(srv.URL, nil).GetURL(context.Background(), "12345")
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, http.StatusServiceUnavailable, se.StatusCode)
	})

	t.Run("transport errors", func(t *testing.T) {
		c := resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("connection refused")
		}))
		_, err := baseScraper("http://dl.getchu.local", c).GetURL(context.Background(), "non-numeric")
		require.ErrorContains(t, err, "connection refused")

		cc := resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, context.DeadlineExceeded
		}))
		_, err = baseScraper("http://dl.getchu.local", cc).GetURL(context.Background(), "12345")
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("detail error when search missing", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/i/item12345" {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			http.NotFound(w, r)
		}))
		defer ts.Close()
		_, err := newScraper(testSettings(ts.URL), nil, models.FlareSolverrConfig{}).GetURL(context.Background(), "12345")
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		require.Equal(t, http.StatusServiceUnavailable, se.StatusCode)
	})
}

func TestExtractIDAndParseHTML(t *testing.T) {
	s := baseScraper("https://www.dlsite.com", nil)
	for _, tc := range []struct {
		input, want string
		wantErr     bool
	}{
		{"12345", "12345", false},
		{"1234abc", "", true},
		{"id=67890", "67890", false},
		{"no id here", "", true},
		{"https://dl.getchu.com/i/item12345", "12345", false},
		{"http://dl.getchu.com/item?id=67890", "67890", false},
		{"https://dl.getchu.com/i/itemlegacy/", "legacy", false},
		{"https://www.dlsite.com/i/item123456", "123456", false},
		{"://invalid", "", true},
	} {
		t.Run("extract/"+tc.input, func(t *testing.T) {
			got, err := s.ExtractIDFromURL(tc.input)
			if tc.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tc.want, got)
			}
		})
	}

	assert.Equal(t, []string{"Genre1", "Genre2"}, extractGenres(`<a href="genre_id=1">Genre1</a><a href="genre_id=2">Genre2</a><a href="genre_id=1">Genre1</a>`))

	r1 := ParseHTML(mustDoc(t, `９０分 <meta property="og:title" content="Title">`), `９０分 <meta property="og:title" content="Title">`, "http://dl.getchu.com/i/item123456")
	assert.Equal(t, 90, r1.Runtime)
	r2 := ParseHTML(mustDoc(t, `<a href="dojin_circle_detail.php?id=1">Maker A</a> <meta property="og:title" content="Title">`), `<a href="dojin_circle_detail.php?id=1">Maker A</a> <meta property="og:title" content="Title">`, "http://dl.getchu.com/i/item123456")
	assert.Equal(t, "Maker A", r2.Maker)
	r3 := ParseHTML(mustDoc(t, `作品内容</td><td>This is a detailed description.</td> <meta property="og:title" content="Title">`), `作品内容</td><td>This is a detailed description.</td> <meta property="og:title" content="Title">`, "http://dl.getchu.com/i/item123456")
	assert.Equal(t, "This is a detailed description.", r3.Description)

	coverHTML := `<html><body><meta property="og:title" content="Cover Test"><img src="/data/item_img/abc/12345top.jpg"></body></html>`
	assert.NotEmpty(t, parseDetailPage(mustDoc(t, coverHTML), coverHTML, "http://dl.getchu.com/i/item12345", "12345").CoverURL)

	doujinHTML := `<html><body><div id="work_name"><a>Test Doujin Work</a></div><div class="work_maker"><a>Circle A</a></div><table><tr><th>販売日</th><td>2024/01/15</td></tr></table></body></html>`
	assert.Equal(t, "RJ123456", parseDetailPage(mustDoc(t, doujinHTML), doujinHTML, "https://dl.getchu.com/work/=/product_id/RJ123456", "RJ123456").ID)
}

func TestSearchIDMatching(t *testing.T) {
	for _, tc := range []struct{ name, results string }{
		{"no works found", `該当データがありません`},
		{"other titles", dlgetchuResult("4011111", "ABP-1234 another title") + dlgetchuResult("4022222", "Unrelated cosplay")},
		{"no item number", `<a href="/i/itemlegacy">ABP-123</a>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts := dlgetchuIDGuardServer(t, tc.results)
			res, err := newScraper(testSettings(ts.URL), nil, models.FlareSolverrConfig{}).Search(context.Background(), "ABP-123")
			require.Nil(t, res)
			se, ok := models.AsScraperError(err)
			require.True(t, ok, "got %v", err)
			require.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
		})
	}

	ts := dlgetchuIDGuardServer(t, dlgetchuResult("4011111", "Unrelated cosplay")+dlgetchuResult("4022222", "【ABP-123】 Wanted title"))
	res, err := newScraper(testSettings(ts.URL), nil, models.FlareSolverrConfig{}).Search(context.Background(), "ABP-123")
	require.NoError(t, err)
	require.Equal(t, "4022222", res.ID)
	require.Equal(t, ts.URL+"/i/item4022222", res.SourceURL)
}

func TestScrapeURLAndNumericCandidate(t *testing.T) {
	const sourceURL = "https://dl.getchu.com/detail/featured"
	const html = `<html><head><title>Fixture title</title></head><body><div>作品ID: 12345</div>
<a href="/data/item_img/demo/first.jpg" class="highslide">First</a>
<a href="/data/item_img/demo/first.jpg" class="highslide">Duplicate</a>
<a href="/data/item_img/demo/second.webp" class="highslide">Second</a></body></html>`
	calls := 0
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	s.Client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, http.MethodGet, req.Method)
		require.Equal(t, sourceURL, req.URL.String())
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/html; charset=utf-8"}}, Request: req, Body: io.NopCloser(strings.NewReader(html))}, nil
	}))
	res, err := s.ScrapeURL(context.Background(), sourceURL)
	require.NoError(t, err)
	require.Equal(t, 1, calls)
	require.Equal(t, "12345", res.ID)
	require.Equal(t, "12345", res.ContentID)
	require.Equal(t, "Fixture title", res.Title)
	require.Equal(t, "dlgetchu", res.Source)
	require.Equal(t, sourceURL, res.SourceURL)
	require.Equal(t, []string{"https://dl.getchu.com/data/item_img/demo/first.jpg", "https://dl.getchu.com/data/item_img/demo/second.webp"}, res.ScreenshotURL)

	const wantURL = "https://dl.getchu.com/i/item12345"
	calls = 0
	s2 := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: "https://dl.getchu.com"}, nil, models.FlareSolverrConfig{})
	t.Cleanup(func() { require.NoError(t, s2.Close()) })
	s2.Client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, wantURL, req.URL.String())
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader("<title>Fixture title</title>"))}, nil
	}))
	got, err := s2.GetURL(context.Background(), " 12345 ")
	require.NoError(t, err)
	require.Equal(t, wantURL, got)
	require.Equal(t, 1, calls)
}

func TestOfflineDetailSearchPropagatesFetchFailure(t *testing.T) {
	for _, status := range []int{0, 502} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			calls := 0
			c := resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				if status == 0 {
					return nil, io.ErrUnexpectedEOF
				}
				return &http.Response{StatusCode: status, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(""))}, nil
			}))
			res, err := baseScraper("https://dl.getchu.com", c).Search(context.Background(), "https://dl.getchu.com/i/item12345")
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
}

func TestOfflineHTMLNestingLimit(t *testing.T) {
	_, err := goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 510)))
	require.NoError(t, err)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 511)))
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	for _, tc := range []struct {
		name, input string
		scrape      bool
	}{
		{"keyword search", "ABP-123", false},
		{"direct detail", "https://dl.getchu.com/i/item1234567", true},
		{"search detail", "https://dl.getchu.com/i/item1234567", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
			s.Client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(strings.Repeat("<dl>", 511)))}, nil
			}))
			var res *models.ScraperResult
			if tc.scrape {
				res, err = s.ScrapeURL(context.Background(), tc.input)
			} else {
				res, err = s.Search(context.Background(), tc.input)
			}
			require.Nil(t, res)
			require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
			require.Equal(t, 1, calls)
		})
	}
}
