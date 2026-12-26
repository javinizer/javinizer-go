package mgstage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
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

const testProductURL = "https://www.mgstage.com/product/product_detail/200GANA-123/"

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type mockResp struct {
	status int
	body   string
}

func httpResp(req *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"text/html; charset=UTF-8"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}
}

func newTransportScraper(enabled bool, rt http.RoundTripper, wait time.Duration) *scraper {
	c := resty.New().SetRetryCount(0).SetTimeout(5 * time.Second)
	if rt != nil {
		c.SetTransport(rt)
	}
	return &scraper{BaseScraper: scraperutil.BaseScraper{Client: c, Enabled: enabled, RateLimiter: ratelimit.NewLimiter(wait), Settings: models.ScraperSettings{Enabled: enabled}}, productClient: c}
}

func newHTTPTestScraper(t *testing.T, searchHTML, detailHTML string) *scraper {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		if searchHTML != "" && strings.Contains(r.URL.Path, "cSearch.php") {
			_, _ = fmt.Fprint(w, searchHTML)
			return
		}
		_, _ = fmt.Fprint(w, detailHTML)
	}))
	t.Cleanup(ts.Close)
	return newTransportScraper(true, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		p := req.Clone(req.Context())
		p.URL.Scheme, p.URL.Host, p.Host = "http", ts.Listener.Addr().String(), ts.Listener.Addr().String()
		return http.DefaultTransport.RoundTrip(p)
	}), 0)
}

func newScriptedScraper(t *testing.T, enabled bool, routes map[string]mockResp) *scraper {
	t.Helper()
	reqs := make(map[string]int)
	t.Cleanup(func() {
		for uri := range routes {
			assert.Equal(t, 1, reqs[uri], uri)
		}
	})
	return newTransportScraper(enabled, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		assert.Equal(t, http.MethodGet, req.Method)
		assert.Equal(t, "www.mgstage.com", req.URL.Host)
		uri := req.URL.RequestURI()
		reqs[uri]++
		resp, ok := routes[uri]
		if !ok {
			return nil, fmt.Errorf("unexpected request: %s", req.URL)
		}
		return httpResp(req, resp.status, resp.body), nil
	}), 0)
}

func docFromHTML(t *testing.T, html string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)
	return doc
}

func assertStatusErr(t *testing.T, err error, code int) {
	t.Helper()
	se, ok := models.AsScraperError(err)
	require.True(t, ok, "err = %v", err)
	assert.Equal(t, code, se.StatusCode)
}

func (s *scraper) checkDirectURL(ctx context.Context, directURL string) bool {
	ok, _ := s.checkDirectURLWithErr(ctx, directURL)
	return ok
}

func detailHTML(id, title string) string {
	return fmt.Sprintf(`<html><head><title>「%s」：エロ動画・アダルトビデオ -MGS動画＜プレステージ グループ＞</title></head><body><div class="detail_data"><table><tr><th>品番：</th><td>%s</td></tr><tr><th>配信開始日：</th><td>2024/01/15</td></tr><tr><th>収録時間：</th><td>60 分</td></tr><tr><th>メーカー：</th><td><a href="/maker/1">M</a></td></tr><tr><th>レーベル：</th><td><a href="/label/1">L</a></td></tr><tr><th>シリーズ：</th><td><a href="/series/1">S</a></td></tr><tr><th>ジャンル：</th><td><a href="/genre/1">G1</a></td></tr><tr><th>出演：</th><td><a href="/actress/1">A1</a></td></tr></table></div><p class="txt introduction">Desc</p><a class="link_magnify" href="https://www.mgstage.com/images/jacket/%s.jpg">Enlarge</a><a class="sample_image" href="https://www.mgstage.com/sample/s1.jpg">1</a></body></html>`, title, id, id)
}

func TestGetURL(t *testing.T) {
	const searchURI = "/search/cSearch.php?search_word=mide123&type=top&page=1&list_cnt=120"
	const directURI = "/product/product_detail/MIDE-123/"
	okBody := `<title>MIDE-123 Test | MGStage</title><table><tr><th>品番：</th><td>MIDE-123</td></tr></table>`
	for _, tt := range []struct {
		sStat, dStat int
		dBody, want  string
		wantErr      bool
	}{
		{200, 200, okBody, "https://www.mgstage.com" + directURI, false},
		{403, 200, okBody, "https://www.mgstage.com" + directURI, false},
		{403, 404, "", "", true}, {500, 500, "", "", true},
	} {
		routes := map[string]mockResp{searchURI: {tt.sStat, `<p>No match</p>`}, directURI: {tt.dStat, tt.dBody}}
		got, err := newTransportScraper(true, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			resp, ok := routes[r.URL.RequestURI()]
			if !ok {
				resp = mockResp{404, ""}
			}
			return httpResp(r, resp.status, resp.body), nil
		}), 0).GetURL(context.Background(), "MIDE-123")
		assert.Equal(t, tt.wantErr, err != nil)
		assert.Equal(t, tt.want, got)
	}

	var mu sync.Mutex
	var reqs []string
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		reqs = append(reqs, req.URL.Path)
		mu.Unlock()
		resp := httpResp(req, 200, "<html></html>")
		if id, ok := strings.CutPrefix(req.URL.Path, "/product/product_detail/"); ok {
			if id = strings.TrimSuffix(id, "/"); id != "259LUXU-1500" {
				resp.StatusCode = 302
				resp.Header.Set("Location", "https://www.mgstage.com/")
				return resp, nil
			}
			resp.Body = io.NopCloser(strings.NewReader(`<table><tr><th>品番：</th><td>` + id + `</td></tr></table>`))
		}
		return resp, nil
	})
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	s.Client.SetTransport(rt)
	s.productClient.SetTransport(rt)
	got, err := s.GetURL(context.Background(), "LUXU-1500")
	require.NoError(t, err)
	assert.Equal(t, "https://www.mgstage.com/product/product_detail/259LUXU-1500/", got)
	assert.NotContains(t, reqs, "/")

	for _, tc := range []struct {
		fn       func(int32, *http.Request) (*http.Response, error)
		wantCode int
		wantErr  string
		wantHits int32
	}{
		{func(_ int32, r *http.Request) (*http.Response, error) { return httpResp(r, 403, "blocked"), nil }, 403, "", 1},
		{func(n int32, r *http.Request) (*http.Response, error) {
			st := map[int32]int{1: 200, 3: 503}[n]
			if st == 0 {
				st = 404
			}
			return httpResp(r, st, "<html></html>"), nil
		}, 503, "", 3},
		{func(n int32, r *http.Request) (*http.Response, error) {
			if n == 1 {
				return httpResp(r, 200, "<html></html>"), nil
			}
			return nil, errors.New("connection reset")
		}, 0, "connection reset", 2},
	} {
		var hits atomic.Int32
		_, err := newTransportScraper(true, roundTripFunc(func(r *http.Request) (*http.Response, error) { return tc.fn(hits.Add(1), r) }), 0).GetURL(context.Background(), "GANA-2850")
		if tc.wantCode != 0 {
			assertStatusErr(t, err, tc.wantCode)
		} else {
			require.ErrorContains(t, err, tc.wantErr)
		}
		assert.Equal(t, tc.wantHits, hits.Load())
	}
}

func TestProxyAndResolveQuery(t *testing.T) {
	dl := &models.ProxyConfig{Enabled: true, Profile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: "http://proxy.example.com"}}}
	ov := &models.ProxyConfig{Enabled: false}
	ps := &scraper{BaseScraper: scraperutil.BaseScraper{Settings: models.ScraperSettings{DownloadProxy: dl, Proxy: ov}}}
	for host, want := range map[string]bool{"www.mgstage.com": true, "cdn.mgstage.com": true, "www.libredmm.com": false, "": false} {
		gotDL, gotOV, matched := ps.ResolveDownloadProxyForHost(host)
		assert.Equal(t, want, matched, host)
		if want {
			assert.Equal(t, dl, gotDL)
			assert.Equal(t, ov, gotOV)
		} else {
			assert.Nil(t, gotDL)
			assert.Nil(t, gotOV)
		}
	}
	s := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: "https://www.mgstage.com"}, nil, models.FlareSolverrConfig{})
	for _, tt := range []struct {
		in, want string
		ok       bool
	}{
		{"https://www.mgstage.com/product/product_detail/MIDE-123/", "MIDE-123", true},
		{"https://www.mgstage.com/product/product_detail/SIRO-5615/?ref=search", "SIRO-5615", true},
		{"https://www.mgstage.com/product/product_detail/mide_123/", "MIDE-123", true},
		{"https://www.mgstage.com/product/product_detail/legacy/", "LEGACY", true},
		{"folder/259LUXU-1806_filename.mp4", "259LUXU-1806", true}, {"file_259LUXU1806.mp4", "259LUXU-1806", true},
		{"IPX-123", "IPX-123", true}, {"  MIDE-123  ", "MIDE-123", true}, {"GANA-2850", "GANA-2850", true},
		{"siro-5615", "SIRO-5615", true}, {"GANA2850", "", false}, {"", "", false},
	} {
		got, ok := s.ResolveSearchQuery(tt.in)
		assert.Equal(t, tt.ok, ok, tt.in)
		assert.Equal(t, tt.want, got, tt.in)
	}
}

func TestHelpersAndParsers(t *testing.T) {
	assert.Equal(t, []string{"", "Example", "My Movie"}, []string{
		cleanTitle("エロ動画・アダルトビデオ -MGS動画＜プレステージ グループ＞"),
		cleanTitle("Example: Site suffix"), cleanTitle("My Movie：エロ動画"),
	})
	assert.Contains(t, (&scraper{usingProxy: true}).httpStatusError("detail", 403).Error(), "proxy likely blocked")
	assert.True(t, isGenericMGStageDescription("MGS動画 エロ動画"))
	assert.False(t, isGenericMGStageDescription("real") || isGenericMGStageDescription(""))
	assert.True(t, isGenericMGStageTitle("エロ動画・アダルトビデオ -MGS動画＜プレステージ グループ＞"))
	assert.False(t, isGenericMGStageTitle("My Movie") || isGenericMGStageTitle(""))

	for _, tc := range []struct {
		in, want string
		ok       bool
	}{{"GANA-2850", "GANA-2850", true}, {"259GANA2850", "259GANA-2850", true}, {"", "", false}, {"INVALID", "", false}} {
		got, ok := normalizeMGStageIDToken(tc.in)
		assert.Equal(t, tc.ok, ok)
		assert.Equal(t, tc.want, got)
	}
	for _, r := range []*models.ScraperResult{{Runtime: 120}, {Maker: "T"}, {Genres: []string{"t"}}, {CoverURL: "https://example.com/c.jpg"}} {
		assert.True(t, hasProductSignals(r, ""))
	}
	assert.True(t, hasProductSignals(&models.ScraperResult{}, "SIRO-5615"))
	assert.False(t, hasProductSignals(nil, "") || hasProductSignals(&models.ScraperResult{}, ""))
	assert.True(t, mgstageIDsMatch("GANA-2850", "200GANA-2850") && mgstageIDsMatch("GANA-2850", "GANA-2850"))
	assert.False(t, mgstageIDsMatch("GANA-2850", "SIRO-5615") || mgstageIDsMatch("", "GANA-2850") || mgstageIDsMatch("GANA-2850", ""))

	assert.Empty(t, extractDescription(nil))
	assert.Equal(t, "OG Description", extractDescription(docFromHTML(t, `<meta property="og:description" content="OG Description"/>`)))
	rating := extractRating(docFromHTML(t, `<div class="summary"><span class="star_icon"></span><span class="star_40"></span><span class="review_cnt">N/A</span><span class="review_cnt">42</span></div><div class="customer_review"><span class="star_10"></span><span class="review_cnt">1</span></div>`))
	require.NotNil(t, rating)
	assert.InDelta(t, 8.0, rating.Score, 0.001)
	assert.Equal(t, 42, rating.Votes)

	assert.Equal(t, testProductURL, (&scraper{}).findProductInSearchResults(`<a href="`+testProductURL+`">1</a><a href="/product/product_detail/200GANA-123/">2</a>`, "200GANA-123"))
	assert.Equal(t, baseURL+"/jacket-a.jpg", extractCoverURL(docFromHTML(t, `<a class="enlarge" href="/jacket-a.jpg"></a><a class="enlarge" href="/jacket-b.jpg"></a>`)))
	assert.Equal(t, baseURL+"/jacket/pl.jpg", extractCoverURL(docFromHTML(t, `<img src="/jacket/ps.jpg"><img src="/cover/ps.jpg">`)))

	doc := docFromHTML(t, `<table class="detail_data"><tr><th>Other</th><td>Ignore</td><th>品番：</th><td> 200GANA-123 </td><th>品番：</th><td>WRONG-999</td><th>メーカー：</th><td><a> Fixture Studio </a></td><th>メーカー：</th><td><a>Wrong</a></td><th>ジャンル：</th><td><a>Drama</a><a>Drama</a><a> </a><a>Comedy</a></td><th>出演：</th><td><a>山田 花子</a><a>山田 花子</a><a> </a><a>佐藤 花子</a></td></tr></table><a class="sample_image"></a>`)
	assert.Equal(t, []string{"200GANA-123", "Fixture Studio", "", ""}, []string{extractTableValue(doc, "品番："), extractTableLinkValue(doc, "メーカー："), extractTableValue(doc, "Missing"), extractTableLinkValue(doc, "Missing")})
	assert.Equal(t, []string{"Drama", "Comedy"}, extractGenres(doc))
	assert.Empty(t, extractScreenshots(doc))
	assert.Equal(t, []models.ActressInfo{{JapaneseName: "山田 花子"}, {JapaneseName: "佐藤 花子"}}, extractActresses(doc))

	plainDoc := docFromHTML(t, `<table class="detail_data"><tr><th>出演：</th><td><a> </a><a>山田 花子</a><a>山田 花子</a></td></tr><tr><th>ジャンル：</th><td>Drama</td></tr></table>`)
	assert.Equal(t, []string{"Drama"}, extractGenres(plainDoc))
	assert.Equal(t, []models.ActressInfo{{JapaneseName: "山田 花子"}}, extractActresses(plainDoc))

	reg := scraperutil.NewScraperRegistry()
	Register(reg)
	assert.Nil(t, reg.GetValidateFn("mgstage"))
}

func TestSearchAndScrapeURL(t *testing.T) {
	const searchHTML = `<a href="/product/product_detail/SIRO-5615/">SIRO-5615</a>`
	for _, tc := range []struct {
		search, detail, input, wantID string
		scrape, wantErr               bool
	}{
		{searchHTML, detailHTML("SIRO-5615", "Test Title"), "SIRO-5615", "SIRO-5615", false, false},
		{searchHTML, detailHTML("OTHER-001", "Test Title"), "SIRO-5615", "", false, true},
		{"", detailHTML("SIRO-5615", "ScrapeURL Test"), "https://www.mgstage.com/product/product_detail/SIRO-5615/", "SIRO-5615", true, false},
		{"", detailHTML("OTHER-9999", "Wrong"), "https://www.mgstage.com/product/product_detail/GANA-2850/", "", true, true},
		{"", "", "https://example.com/test", "", true, true},
		{"", "", "https://www.mgstage.com/other/path/", "", true, true},
	} {
		s := newHTTPTestScraper(t, tc.search, tc.detail)
		var (
			res *models.ScraperResult
			err error
		)
		if tc.scrape {
			res, err = s.ScrapeURL(context.Background(), tc.input)
		} else {
			res, err = s.Search(context.Background(), tc.input)
		}
		if tc.wantErr {
			require.Error(t, err, tc.input)
		} else {
			require.NoError(t, err)
			assert.Equal(t, "mgstage", res.Source)
			assert.Equal(t, tc.wantID, res.ID)
		}
	}

	ds := newScriptedScraper(t, false, map[string]mockResp{
		"/search/cSearch.php?search_word=INVALID-ID&type=top&page=1&list_cnt=120": {404, ""},
		"/product/product_detail/INVALID-ID/":                                     {404, ""},
	})
	_, err := ds.Search(context.Background(), "INVALID-ID")
	se, ok := models.AsScraperError(err)
	require.True(t, ok)
	assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)

	ls := newScriptedScraper(t, true, map[string]mockResp{"/product/product_detail/200GANA-123/": {200, `<title>MGStage</title>`}})
	res, err := ls.ScrapeURL(context.Background(), testProductURL)
	require.Nil(t, res)
	require.ErrorContains(t, err, "not found")
	res, err = ls.ParseHTML(docFromHTML(t, `<title>MGStage</title>`), "https://www.mgstage.com/")
	require.Nil(t, res)
	require.ErrorContains(t, err, "movie unknown not found")

	for code, want := range map[int]string{404: "page not found", 403: "access blocked", 429: "rate limited", 500: "MGStage detail returned status code 500"} {
		s := newScriptedScraper(t, true, map[string]mockResp{"/product/product_detail/SIRO-1234/": {code, ""}})
		res, err := s.ScrapeURL(context.Background(), "https://www.mgstage.com/product/product_detail/SIRO-1234/")
		require.EqualError(t, err, want)
		assert.Nil(t, res)
	}
}

func TestCancellationAndFailures(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := newTransportScraper(true, roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Error("must not dispatch HTTP")
		return nil, context.Canceled
	}), time.Hour)
	res, err := s.ScrapeURL(ctx, testProductURL)
	require.Nil(t, res)
	require.ErrorIs(t, err, context.Canceled)
	found, err := s.searchByID(ctx, "200GANA-123")
	require.Empty(t, found)
	require.ErrorIs(t, err, context.Canceled)
	require.False(t, s.checkDirectURL(ctx, testProductURL))
	_, err = s.Search(ctx, "SIRO-5615")
	require.Error(t, err)
	sHTTP := newHTTPTestScraper(t, "", "")
	sHTTP.productClient = nil
	_, err = sHTTP.ScrapeURL(ctx, "https://www.mgstage.com/product/product_detail/SIRO-5615/")
	require.Error(t, err)
	_, err = sHTTP.searchByID(ctx, "SIRO-5615")
	require.Error(t, err)
	require.False(t, sHTTP.checkDirectURL(ctx, testProductURL))

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	calls := 0
	s2 := newTransportScraper(true, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		cancel2()
		return httpResp(req, 200, `<a href="`+testProductURL+`">matched</a>`), nil
	}), time.Hour)
	res, err = s2.Search(ctx2, "200GANA-123")
	require.Nil(t, res)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, calls)

	for _, tc := range []struct {
		body, want string
		status     int
		tErr       bool
	}{{"", "502", 502, false}, {"", "", 0, true}, {`<title>MGStage</title>`, "not found", 200, false}} {
		n := 0
		ds := newTransportScraper(true, roundTripFunc(func(req *http.Request) (*http.Response, error) {
			n++
			if n == 1 {
				return httpResp(req, 200, `<a href="`+testProductURL+`">matched</a>`), nil
			}
			if tc.tErr {
				return nil, io.ErrUnexpectedEOF
			}
			return httpResp(req, tc.status, tc.body), nil
		}), 0)
		res, err := ds.Search(context.Background(), "200GANA-123")
		require.Nil(t, res)
		require.Equal(t, 2, n)
		if tc.tErr {
			require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		} else {
			require.ErrorContains(t, err, tc.want)
		}
	}

	rCalls := 0
	rs := newTransportScraper(true, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		rCalls++
		final := req.Clone(req.Context())
		final.URL = &url.URL{Scheme: "https", Host: "www.mgstage.com", Path: "/age-check/"}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Request: final, Body: io.NopCloser(strings.NewReader(`<table><tr><th>品番：</th><td>200GANA-123</td></tr></table>`))}, nil
	}), 0)
	require.False(t, rs.checkDirectURL(context.Background(), testProductURL))
	require.Equal(t, 1, rCalls)
}

func TestScrapeURLTrailer(t *testing.T) {
	const (
		detailURI  = "/product/product_detail/200GANA-123/"
		sampleURI  = "/sampleplayer/sampleRespons.php?pid=own-1"
		ownSample  = `<p class="sample_movie_btn"><a href="/sampleplayer/sampleplayer.html/own-1" class="button_sample"></a></p>`
		related    = `<div class="rank_list"><p class="sample_movie_btn"><a href="/sampleplayer/sampleplayer.html/other-2" class="button_sample"></a></p></div>`
		streamJSON = `{"url":"https:\/\/sample.mgstage.com\/sample\/nanpatv\/200gana\/123\/200gana-123_20260512T183005.ism\/request?uid=1&amp;pid=own-1"}`
	)
	page := func(sample string) mockResp {
		return mockResp{200, strings.Replace(detailHTML("200GANA-123", "T"), `<div class="detail_data">`, `<div class="detail_data">`+sample, 1) + related}
	}
	for name, tc := range map[string]struct {
		routes map[string]mockResp
		want   string
	}{
		"own sample":             {map[string]mockResp{detailURI: page(ownSample), sampleURI: {200, streamJSON}}, "https://sample.mgstage.com/sample/nanpatv/200gana/123/200gana-123_20260512T183005.mp4"},
		"only related samples":   {map[string]mockResp{detailURI: page("")}, ""},
		"sample has no url":      {map[string]mockResp{detailURI: page(ownSample), sampleURI: {200, `{"url":""}`}}, ""},
		"sample is not a stream": {map[string]mockResp{detailURI: page(ownSample), sampleURI: {200, `{"url":"https://sample.mgstage.com/age-check"}`}}, ""},
		"sample lookup fails":    {map[string]mockResp{detailURI: page(ownSample), sampleURI: {500, "error"}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := newScriptedScraper(t, true, tc.routes).ScrapeURL(context.Background(), testProductURL)
			require.NoError(t, err)
			assert.Equal(t, "200GANA-123", res.ID)
			assert.Equal(t, tc.want, res.TrailerURL)
		})
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := newScriptedScraper(t, true, nil)
	assert.Empty(t, s.fetchTrailerURL(ctx, docFromHTML(t, `<div class="detail_data">`+ownSample+`</div>`)))
}

func TestOfflineHTMLNestingLimit(t *testing.T) {
	deep := strings.Repeat("<dl>", 511)
	_, err := goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 510)))
	require.NoError(t, err)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(deep))
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	calls := 0
	s := newTransportScraper(true, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		body := deep
		if strings.Contains(req.URL.Path, "search") {
			body = `<a href="/product/product_detail/200GANA-1234/">200GANA-1234</a>`
		}
		return httpResp(req, 200, body), nil
	}), 0)
	res, err := s.ScrapeURL(context.Background(), "https://www.mgstage.com/product/product_detail/200GANA-1234/")
	require.Nil(t, res)
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	require.Equal(t, 1, calls)
	require.Empty(t, s.findProductInSearchResults(deep, "200GANA-1234"))
	require.Empty(t, s.findProductInSearchResults(`<a href="/product/product_detail/OTHER-999/">OTHER</a>`, "200GANA-1234"))
	calls = 0
	require.False(t, s.checkDirectURL(context.Background(), "https://www.mgstage.com/product/product_detail/200GANA-1234/"))
	require.Equal(t, 1, calls)
	calls = 0
	res, err = s.Search(context.Background(), "200GANA-1234")
	require.Nil(t, res)
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	require.Equal(t, 2, calls)
}

func TestReviewRatingAndPlainTextCast(t *testing.T) {
	rating := func(review string) *models.Rating {
		return extractRating(docFromHTML(t, `<table><tr><th>評価：</th><td class="review">`+review+`</td></tr></table>`))
	}
	assert.Equal(t, &models.Rating{Score: 8.2, Votes: 11}, rating(`<span class="star_45_49"></span>4.1 (11 件)`))
	assert.Nil(t, rating(`<span class="star_00"></span>0.0 (0 件)`))

	for cell, want := range map[string][]models.ActressInfo{
		"みら 22歳 アパレル関係":                   {{JapaneseName: "みら"}},
		`<a href="/s">西城奈々美 34歳 宝石販売</a>`: {{JapaneseName: "西城奈々美"}},
		`<a href="/s">乙都さきの</a>`:          {{JapaneseName: "乙都さきの"}},
		"":                                {},
		"----":                            {},
	} {
		assert.Equal(t, want, extractActresses(docFromHTML(t, `<table><tr><th>出演：</th><td> `+cell+` </td></tr></table>`)), cell)
	}
}
