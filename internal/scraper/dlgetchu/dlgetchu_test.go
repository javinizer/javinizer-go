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
	return &models.ScraperSettings{Enabled: true, BaseURL: baseURL}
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

func dlgetchuResult(itemID, title string) string {
	return fmt.Sprintf(`<table><tr><td><a href="https://dl.getchu.com/i/item%[1]s"><img src="/data/item_img/1/%[1]s/%[1]ssmall.jpg"></a></td><td><div><a href="https://dl.getchu.com/i/item%[1]s">%[2]s</a> (ブランド：<a href="https://dl.getchu.com/search/search_list.php?action=search&mode=search&brand_id=1">Brand</a>)</div></td></tr></table>`, itemID, title)
}

func idGuardServer(t *testing.T, results string) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch {
		case r.URL.Path == "/search/search_list.php" && r.URL.Query().Get("action") == "search":
			_, _ = fmt.Fprint(w, `<table><tr><td class="m_main_l"><a href="https://dl.getchu.com/i/item4099999">Ranking #1</a></td><td class="m_main_c"><table><tr><td class="waku_title_pro"><div>検索結果<br></div></td></tr><tr><td class="waku_main">`+results+`</td></tr></table><table><tr><td class="waku_title_pro"><div>商業作品｜詳細検索<br></div></td></tr><tr><td class="waku_main"><form action="/search/search_list.php"></form></td></tr></table></td><td class="m_main_r"><a href="/i/item4088888">Pickup</a></td></tr></table>`)
		case r.URL.Query().Has("search_keyword"):
			_, _ = fmt.Fprint(w, `<div>新着作品</div><a href="/i/item4077777">New arrival</a>`)
		case strings.HasPrefix(r.URL.Path, "/i/item"):
			id := strings.TrimPrefix(r.URL.Path, "/i/item")
			_, _ = fmt.Fprintf(w, `<meta property="og:title" content="Item %[1]s"><div>作品ID：%[1]s</div>`, id)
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
	u, err := s.GetURL(context.Background(), "https://dl.getchu.com/i/item12345")
	require.NoError(t, err)
	assert.Equal(t, "https://dl.getchu.com/i/item12345", u)
	u, err = s.GetURL(context.Background(), "")
	assert.Error(t, err)
	assert.Empty(t, u)
	for host, want := range map[string]bool{"dl.getchu.com": true, "www.getchu.com": true, "": false, "example.com": false} {
		_, _, ok := s.ResolveDownloadProxyForHost(host)
		assert.Equal(t, want, ok, host)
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
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := baseScraper("http://dl.getchu.local", nil).GetURL(ctx, id)
		require.ErrorIs(t, err, context.Canceled)
	}
	for _, status := range []int{403, 451, 429, 503} {
		for _, id := range []string{"12345", "non-numeric"} {
			if status == 503 && id == "non-numeric" {
				continue
			}
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(status)
			}))
			_, err := baseScraper(srv.URL, nil).GetURL(context.Background(), id)
			srv.Close()
			se, ok := models.AsScraperError(err)
			require.True(t, ok)
			assert.Equal(t, status, se.StatusCode)
			if status != 503 {
				assert.Equal(t, int32(1), hits.Load())
			}
		}
	}
	var cfHits atomic.Int32
	cfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfHits.Add(1)
		_, _ = w.Write([]byte(`<title>Just a moment...</title>Checking your browser before accessing`))
	}))
	_, err := baseScraper(cfSrv.URL, nil).GetURL(context.Background(), "12345")
	cfSrv.Close()
	se, ok := models.AsScraperError(err)
	require.True(t, ok)
	assert.Equal(t, models.ScraperErrorKindBlocked, se.Kind)
	assert.Equal(t, int32(1), cfHits.Load())

	for _, tc := range []struct {
		id, wantSub string
		err         error
	}{{"non-numeric", "connection refused", errors.New("connection refused")}, {"12345", "", context.DeadlineExceeded}} {
		c := resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, tc.err }))
		_, err := baseScraper("http://dl.getchu.local", c).GetURL(context.Background(), tc.id)
		if tc.wantSub != "" {
			require.ErrorContains(t, err, tc.wantSub)
		} else {
			require.ErrorIs(t, err, tc.err)
		}
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/i/item12345" {
			w.WriteHeader(503)
			return
		}
		http.NotFound(w, r)
	}))
	defer ts.Close()
	_, err = newScraper(testSettings(ts.URL), nil, models.FlareSolverrConfig{}).GetURL(context.Background(), "12345")
	se, ok = models.AsScraperError(err)
	require.True(t, ok)
	require.Equal(t, 503, se.StatusCode)
}

func TestExtractIDAndParseHTML(t *testing.T) {
	s := baseScraper("https://www.dlsite.com", nil)
	for _, tc := range []struct {
		in, want string
		wantErr  bool
	}{
		{"12345", "12345", false}, {"1234abc", "", true}, {"id=67890", "67890", false}, {"no id here", "", true},
		{"https://dl.getchu.com/i/item12345", "12345", false}, {"http://dl.getchu.com/item?id=67890", "67890", false},
		{"https://dl.getchu.com/i/itemlegacy/", "legacy", false}, {"https://www.dlsite.com/i/item123456", "123456", false},
		{"://invalid", "", true},
	} {
		got, err := s.ExtractIDFromURL(tc.in)
		assert.Equal(t, tc.wantErr, err != nil, tc.in)
		if !tc.wantErr {
			assert.Equal(t, tc.want, got)
		}
	}
	assert.Equal(t, []string{"Genre1", "Genre2"}, extractGenres(`<a href="genre_id=1">Genre1</a><a href="genre_id=2">Genre2</a><a href="genre_id=1">Genre1</a>`))
	for _, tc := range []struct {
		html string
		fn   func(*models.ScraperResult)
	}{
		{`９０分 <meta property="og:title" content="Title">`, func(r *models.ScraperResult) { assert.Equal(t, 90, r.Runtime) }},
		{`<a href="dojin_circle_detail.php?id=1">Maker A</a> <meta property="og:title" content="Title">`, func(r *models.ScraperResult) { assert.Equal(t, "Maker A", r.Maker) }},
		{`作品内容</td><td>This is a detailed description.</td> <meta property="og:title" content="Title">`, func(r *models.ScraperResult) { assert.Equal(t, "This is a detailed description.", r.Description) }},
	} {
		tc.fn(ParseHTML(mustDoc(t, tc.html), tc.html, "http://dl.getchu.com/i/item123456"))
	}
	coverHTML := `<meta property="og:title" content="Cover Test"><img src="/data/item_img/abc/12345top.jpg">`
	assert.NotEmpty(t, parseDetailPage(mustDoc(t, coverHTML), coverHTML, "http://dl.getchu.com/i/item12345", "12345").CoverURL)
	doujinHTML := `<div id="work_name"><a>Test Doujin Work</a></div><div class="work_maker"><a>Circle A</a></div><table><tr><th>販売日</th><td>2024/01/15</td></tr></table>`
	assert.Equal(t, "RJ123456", parseDetailPage(mustDoc(t, doujinHTML), doujinHTML, "https://dl.getchu.com/work/=/product_id/RJ123456", "RJ123456").ID)
}

func TestSearchIDMatchingAndScrapeURL(t *testing.T) {
	for _, results := range []string{`該当データがありません`, dlgetchuResult("4011111", "ABP-1234 another title") + dlgetchuResult("4022222", "Unrelated cosplay"), `<a href="/i/itemlegacy">ABP-123</a>`, dlgetchuResult("4011111", "ABP-123 vol.1") + dlgetchuResult("4022222", "ABP-123 vol.2")} {
		ts := idGuardServer(t, results)
		res, err := newScraper(testSettings(ts.URL), nil, models.FlareSolverrConfig{}).Search(context.Background(), "ABP-123")
		require.Nil(t, res)
		se, ok := models.AsScraperError(err)
		require.True(t, ok, "got %v", err)
		require.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
	}
	ts := idGuardServer(t, dlgetchuResult("4011111", "Unrelated cosplay")+dlgetchuResult("4022222", "【ABP-123】 Wanted title"))
	res, err := newScraper(testSettings(ts.URL), nil, models.FlareSolverrConfig{}).Search(context.Background(), "ABP-123")
	require.NoError(t, err)
	assert.Equal(t, "4022222", res.ID)
	assert.Equal(t, ts.URL+"/i/item4022222", res.SourceURL)

	const sourceURL = "https://dl.getchu.com/detail/featured"
	calls := 0
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	s.Client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, http.MethodGet, req.Method)
		require.Equal(t, sourceURL, req.URL.String())
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html; charset=utf-8"}}, Request: req, Body: io.NopCloser(strings.NewReader(`<title>Fixture title</title><div>作品ID: 12345</div><a href="/data/item_img/demo/first.jpg" class="highslide">1</a><a href="/data/item_img/demo/first.jpg" class="highslide">dup</a><a href="/data/item_img/demo/second.webp" class="highslide">2</a>`))}, nil
	}))
	res, err = s.ScrapeURL(context.Background(), sourceURL)
	require.NoError(t, err)
	assert.Equal(t, 1, calls)
	assert.Equal(t, []string{"12345", "12345", "Fixture title", "dlgetchu", sourceURL}, []string{res.ID, res.ContentID, res.Title, res.Source, res.SourceURL})
	assert.Equal(t, []string{"https://dl.getchu.com/data/item_img/demo/first.jpg", "https://dl.getchu.com/data/item_img/demo/second.webp"}, res.ScreenshotURL)

	calls = 0
	s2 := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: "https://dl.getchu.com"}, nil, models.FlareSolverrConfig{})
	t.Cleanup(func() { require.NoError(t, s2.Close()) })
	s2.Client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, "https://dl.getchu.com/i/item12345", req.URL.String())
		return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader("<title>Fixture title</title>"))}, nil
	}))
	got, err := s2.GetURL(context.Background(), " 12345 ")
	require.NoError(t, err)
	assert.Equal(t, "https://dl.getchu.com/i/item12345", got)
	assert.Equal(t, 1, calls)
}

func TestOfflineFailuresAndNestingLimit(t *testing.T) {
	for _, status := range []int{0, 502} {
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
			require.Equal(t, 502, se.StatusCode)
		}
	}

	_, err := goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 510)))
	require.NoError(t, err)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 511)))
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	for _, tc := range []struct {
		input  string
		scrape bool
	}{{"ABP-123", false}, {"https://dl.getchu.com/i/item1234567", true}, {"https://dl.getchu.com/i/item1234567", false}} {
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
	}
}

func TestParseRuntime(t *testing.T) {
	for in, want := range map[string]int{
		"【収録時間】11:28<br />":        11,
		"【収録時間】1:05:10<br />":      65,
		"【収録時間 】55分36秒<br />":      55,
		"収録時間：約６０分":                60,
		"９０分":                      90,
		"5分間我慢できずに<br />":          0,
		"5分間我慢できずに【収録時間】30分<br />": 30,
	} {
		assert.Equal(t, want, parseRuntime(in), in)
	}
}
