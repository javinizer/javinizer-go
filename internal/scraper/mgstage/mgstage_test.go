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

const productURLForTest = "https://www.mgstage.com/product/product_detail/200GANA-123/"

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type mockHTTPResponse struct {
	statusCode int
	body       string
}

type routeRoundTripper struct{ routes map[string]mockHTTPResponse }

func (r *routeRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	route, ok := r.routes[req.URL.RequestURI()]
	if !ok {
		route = mockHTTPResponse{statusCode: http.StatusNotFound}
	}
	return httpResp(req, route.statusCode, route.body), nil
}

type scriptedMGStageTransport struct {
	t        *testing.T
	routes   map[string]mockHTTPResponse
	requests map[string]int
}

func (s *scriptedMGStageTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	assert.Equal(s.t, http.MethodGet, req.Method)
	assert.Equal(s.t, "https", req.URL.Scheme)
	assert.Equal(s.t, "www.mgstage.com", req.URL.Host)
	uri := req.URL.RequestURI()
	s.requests[uri]++
	resp, ok := s.routes[uri]
	if !ok {
		s.t.Errorf("unexpected MGStage fixture request: %s", req.URL)
		return nil, fmt.Errorf("unexpected MGStage fixture request: %s", req.URL)
	}
	return httpResp(req, resp.statusCode, resp.body), nil
}

type mgstageSite struct {
	mu       sync.Mutex
	products map[string]bool
	requests []string
}

func (f *mgstageSite) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req.URL.Path)
	f.mu.Unlock()
	resp := httpResp(req, http.StatusOK, "<html></html>")
	if id, ok := strings.CutPrefix(req.URL.Path, "/product/product_detail/"); ok {
		id = strings.TrimSuffix(id, "/")
		if !f.products[id] {
			resp.StatusCode = http.StatusFound
			resp.Header.Set("Location", "https://www.mgstage.com/")
			return resp, nil
		}
		resp.Body = io.NopCloser(strings.NewReader(`<table><tr><th>品番：</th><td>` + id + `</td></tr></table>`))
	}
	return resp, nil
}

func httpResp(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"text/html; charset=UTF-8"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func testSettings(baseURL string) models.ScraperSettings {
	return models.ScraperSettings{Enabled: true, RateLimit: 0, BaseURL: baseURL}
}

func newTransportScraper(enabled bool, rt http.RoundTripper, wait time.Duration) *scraper {
	c := resty.New().SetRetryCount(0)
	if rt != nil {
		c.SetTransport(rt)
	}
	return &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      c,
			Enabled:     enabled,
			RateLimiter: ratelimit.NewLimiter(wait),
			Settings:    models.ScraperSettings{Enabled: enabled},
		},
		productClient: c,
	}
}

func newMGStageHTTPTScraper(server *httptest.Server, enabled bool) *scraper {
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		proxyReq := req.Clone(req.Context())
		proxyReq.URL.Scheme = "http"
		proxyReq.URL.Host = server.Listener.Addr().String()
		proxyReq.Host = server.Listener.Addr().String()
		return http.DefaultTransport.RoundTrip(proxyReq)
	})
	s := newTransportScraper(enabled, rt, 0)
	s.Client.SetTimeout(5 * time.Second)
	return s
}

func newScriptedMGStageScraper(t *testing.T, enabled bool, routes map[string]mockHTTPResponse) *scraper {
	t.Helper()
	tr := &scriptedMGStageTransport{t: t, routes: routes, requests: make(map[string]int)}
	t.Cleanup(func() {
		for uri := range routes {
			assert.Equal(t, 1, tr.requests[uri], "fixture route must be exercised exactly once: %s", uri)
		}
	})
	return newTransportScraper(enabled, tr, 0)
}

func newDetailServer(t *testing.T, searchHTML, detailHTML string) *httptest.Server {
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
	return ts
}

func docFromHTML(t *testing.T, html string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)
	return doc
}

func (s *scraper) checkDirectURL(ctx context.Context, directURL string) bool {
	ok, _ := s.checkDirectURLWithErr(ctx, directURL)
	return ok
}

func buildDetailHTML(id, title, date, runtime, maker, label, series, desc string, genres, actresses []string) string {
	var gl, al strings.Builder
	for _, g := range genres {
		fmt.Fprintf(&gl, `<a href="/genre/1">%s</a>`, g)
	}
	for _, a := range actresses {
		fmt.Fprintf(&al, `<a href="/actress/1">%s</a>`, a)
	}
	return fmt.Sprintf(`<html><head><title>「%s」：エロ動画・アダルトビデオ -MGS動画＜プレステージ グループ＞</title></head><body><div class="detail_data"><table><tr><th>品番：</th><td>%s</td></tr><tr><th>配信開始日：</th><td>%s</td></tr><tr><th>収録時間：</th><td>%s 分</td></tr><tr><th>メーカー：</th><td><a href="/maker/1">%s</a></td></tr><tr><th>レーベル：</th><td><a href="/label/1">%s</a></td></tr><tr><th>シリーズ：</th><td><a href="/series/1">%s</a></td></tr><tr><th>ジャンル：</th><td>%s</td></tr><tr><th>出演：</th><td>%s</td></tr></table></div><p class="txt introduction">%s</p><a class="link_magnify" href="https://www.mgstage.com/images/jacket/%s.jpg">Enlarge</a><a class="sample_image" href="https://www.mgstage.com/sample/sample01.jpg">Sample 1</a><a class="sample_image" href="https://www.mgstage.com/sample/sample02.jpg">Sample 2</a></body></html>`, title, id, date, runtime, maker, label, series, gl.String(), al.String(), desc, id)
}

func TestGetURL(t *testing.T) {
	const searchURI = "/search/cSearch.php?search_word=mide123&type=top&page=1&list_cnt=120"
	const directURI = "/product/product_detail/MIDE-123/"
	for _, tt := range []struct {
		name         string
		searchStatus int
		directStatus int
		directBody   string
		wantURL      string
		wantErr      bool
	}{
		{"search miss direct ok", http.StatusOK, http.StatusOK, `<html><head><title>MIDE-123 Test | MGStage</title></head><body><table><tr><th>品番：</th><td>MIDE-123</td></tr></table></body></html>`, "https://www.mgstage.com" + directURI, false},
		{"search 403 direct ok", http.StatusForbidden, http.StatusOK, `<html><head><title>MIDE-123 Test | MGStage</title></head><body><table><tr><th>品番：</th><td>MIDE-123</td></tr></table></body></html>`, "https://www.mgstage.com" + directURI, false},
		{"search 403 direct 404", http.StatusForbidden, http.StatusNotFound, "", "", true},
		{"both fail", http.StatusInternalServerError, http.StatusInternalServerError, "", "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newTransportScraper(true, &routeRoundTripper{routes: map[string]mockHTTPResponse{
				searchURI: {statusCode: tt.searchStatus, body: `<html><body><p>No exact match</p></body></html>`},
				directURI: {statusCode: tt.directStatus, body: tt.directBody},
			}}, 0)
			got, err := s.GetURL(context.Background(), "MIDE-123")
			if tt.wantErr {
				assert.Error(t, err)
				assert.Empty(t, got)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tt.wantURL, got)
			}
		})
	}

	t.Run("guessed prefix hit", func(t *testing.T) {
		site := &mgstageSite{products: map[string]bool{"259LUXU-1500": true}}
		s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
		s.Client.SetTransport(site)
		s.productClient.SetTransport(site)
		got, err := s.GetURL(context.Background(), "LUXU-1500")
		require.NoError(t, err)
		assert.Equal(t, "https://www.mgstage.com/product/product_detail/259LUXU-1500/", got)
		assert.NotContains(t, site.requests, "/")
	})
}

func TestGetURLCtxPropagatesErrors(t *testing.T) {
	t.Run("search 403 aborts before prefix expansion", func(t *testing.T) {
		var hits atomic.Int32
		s := newTransportScraper(true, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			return httpResp(r, http.StatusForbidden, "blocked"), nil
		}), 0)
		_, err := s.GetURL(context.Background(), "GANA-2850")
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, http.StatusForbidden, se.StatusCode)
		assert.Equal(t, int32(1), hits.Load())
	})
	t.Run("prefix direct probe 503 aborts immediately", func(t *testing.T) {
		var hits atomic.Int32
		s := newTransportScraper(true, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			n := hits.Add(1)
			status := http.StatusNotFound
			if n == 1 {
				status = http.StatusOK
			} else if n == 3 {
				status = http.StatusServiceUnavailable
			}
			return httpResp(r, status, "<html></html>"), nil
		}), 0)
		_, err := s.GetURL(context.Background(), "GANA-2850")
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, http.StatusServiceUnavailable, se.StatusCode)
		assert.Equal(t, int32(3), hits.Load())
	})
	t.Run("direct probe transport error aborts", func(t *testing.T) {
		var hits atomic.Int32
		s := newTransportScraper(true, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if hits.Add(1) == 1 {
				return httpResp(r, http.StatusOK, "<html></html>"), nil
			}
			return nil, errors.New("connection reset")
		}), 0)
		_, err := s.GetURL(context.Background(), "GANA-2850")
		require.ErrorContains(t, err, "connection reset")
		assert.Equal(t, int32(2), hits.Load())
	})
}

func TestResolveDownloadProxyForHost(t *testing.T) {
	dl := &models.ProxyConfig{Enabled: true, Profile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: "http://proxy.example.com"}}}
	ov := &models.ProxyConfig{Enabled: false}
	for _, tt := range []struct {
		name, host string
		wantMatch  bool
	}{
		{"www host", "www.mgstage.com", true},
		{"subdomain", "cdn.mgstage.com", true},
		{"other host", "www.libredmm.com", false},
		{"empty host", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := &scraper{BaseScraper: scraperutil.BaseScraper{Settings: models.ScraperSettings{DownloadProxy: dl, Proxy: ov}}}
			gotDL, gotOV, matched := s.ResolveDownloadProxyForHost(tt.host)
			assert.Equal(t, tt.wantMatch, matched)
			if tt.wantMatch {
				assert.Equal(t, dl, gotDL)
				assert.Equal(t, ov, gotOV)
			} else {
				assert.Nil(t, gotDL)
				assert.Nil(t, gotOV)
			}
		})
	}
}

func TestResolveSearchQuery(t *testing.T) {
	settings := testSettings("https://www.mgstage.com")
	s := newScraper(&settings, nil, models.FlareSolverrConfig{})
	for _, tt := range []struct {
		input, want string
		wantOk      bool
	}{
		{"https://www.mgstage.com/product/product_detail/MIDE-123/", "MIDE-123", true},
		{"https://www.mgstage.com/product/product_detail/SIRO-5615/?ref=search", "SIRO-5615", true},
		{"https://www.mgstage.com/product/product_detail/mide_123/", "MIDE-123", true},
		{"https://www.mgstage.com/product/product_detail/legacy/", "LEGACY", true},
		{"folder/259LUXU-1806_filename.mp4", "259LUXU-1806", true},
		{"file_259LUXU1806.mp4", "259LUXU-1806", true},
		{"IPX-123", "IPX-123", true},
		{"  MIDE-123  ", "MIDE-123", true},
		{"GANA-2850", "GANA-2850", true},
		{"siro-5615", "SIRO-5615", true},
		{"GANA2850", "", false},
		{"", "", false},
	} {
		t.Run(tt.input, func(t *testing.T) {
			got, ok := s.ResolveSearchQuery(tt.input)
			assert.Equal(t, tt.wantOk, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestHelpersAndParsers(t *testing.T) {
	assert.Equal(t, "", cleanTitle("エロ動画・アダルトビデオ -MGS動画＜プレステージ グループ＞"))
	assert.Equal(t, "Example", cleanTitle("Example: Site suffix"))
	assert.Equal(t, "My Movie", cleanTitle("My Movie：エロ動画"))

	s := &scraper{usingProxy: true}
	assert.Contains(t, s.httpStatusError("detail", 403).Error(), "proxy likely blocked")

	assert.True(t, isGenericMGStageDescription("MGS動画 エロ動画"))
	assert.False(t, isGenericMGStageDescription("This is a real description"))
	assert.False(t, isGenericMGStageDescription(""))
	assert.True(t, isGenericMGStageTitle("エロ動画・アダルトビデオ -MGS動画＜プレステージ グループ＞"))
	assert.False(t, isGenericMGStageTitle("My Movie"))
	assert.False(t, isGenericMGStageTitle(""))

	for _, tc := range []struct {
		in, want string
		ok       bool
	}{
		{"GANA-2850", "GANA-2850", true},
		{"259GANA2850", "259GANA-2850", true},
		{"", "", false},
		{"INVALID", "", false},
	} {
		got, ok := normalizeMGStageIDToken(tc.in)
		assert.Equal(t, tc.ok, ok)
		assert.Equal(t, tc.want, got)
	}

	assert.True(t, hasProductSignals(&models.ScraperResult{}, "SIRO-5615"))
	assert.True(t, hasProductSignals(&models.ScraperResult{Runtime: 120}, ""))
	assert.True(t, hasProductSignals(&models.ScraperResult{Maker: "Test"}, ""))
	assert.True(t, hasProductSignals(&models.ScraperResult{Genres: []string{"test"}}, ""))
	assert.True(t, hasProductSignals(&models.ScraperResult{CoverURL: "https://example.com/cover.jpg"}, ""))
	assert.False(t, hasProductSignals(nil, ""))
	assert.False(t, hasProductSignals(&models.ScraperResult{}, ""))

	assert.True(t, mgstageIDsMatch("GANA-2850", "200GANA-2850"))
	assert.True(t, mgstageIDsMatch("GANA-2850", "GANA-2850"))
	assert.False(t, mgstageIDsMatch("GANA-2850", "SIRO-5615"))
	assert.False(t, mgstageIDsMatch("", "GANA-2850"))
	assert.False(t, mgstageIDsMatch("GANA-2850", ""))

	assert.Equal(t, "", extractDescription(nil))
	assert.Equal(t, "OG Description", extractDescription(docFromHTML(t, `<html><head><meta property="og:description" content="OG Description"/></head></html>`)))

	rating := extractRating(docFromHTML(t, `<div class="summary"><span class="star_icon"></span><span class="star_40"></span><span class="review_cnt">N/A</span><span class="review_cnt">42</span></div><div class="customer_review"><span class="star_10"></span><span class="review_cnt">1</span></div>`))
	require.NotNil(t, rating)
	assert.InDelta(t, 8.0, rating.Score, 0.001)
	assert.Equal(t, 42, rating.Votes)

	assert.Equal(t, productURLForTest, (&scraper{}).findProductInSearchResults(`<a href="`+productURLForTest+`">one</a><a href="/product/product_detail/200GANA-123/">two</a>`, "200GANA-123"))

	for _, tt := range []struct{ name, html, want string }{
		{"first enlargement wins", `<a class="enlarge" href="/jacket-a.jpg"></a><a class="enlarge" href="/jacket-b.jpg"></a>`, baseURL + "/jacket-a.jpg"},
		{"first thumbnail wins", `<img src="/jacket/ps.jpg"><img src="/cover/ps.jpg">`, baseURL + "/jacket/pl.jpg"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, extractCoverURL(docFromHTML(t, tt.html)))
		})
	}

	doc := docFromHTML(t, `<table class="detail_data"><tr><th>Other</th><td>Ignore</td><th>品番：</th><td> 200GANA-123 </td><th>品番：</th><td>WRONG-999</td><th>メーカー：</th><td><a> Fixture Studio </a></td><th>メーカー：</th><td><a>Wrong Studio</a></td><th>ジャンル：</th><td><a>Drama</a><a>Drama</a><a> </a><a>Comedy</a></td><th>出演：</th><td><a>山田 花子</a><a>山田 花子</a><a> </a><a>佐藤 花子</a></td></tr></table><a class="sample_image"></a>`)
	assert.Equal(t, "200GANA-123", extractTableValue(doc, "品番："))
	assert.Equal(t, "Fixture Studio", extractTableLinkValue(doc, "メーカー："))
	assert.Empty(t, extractTableValue(doc, "Missing"))
	assert.Empty(t, extractTableLinkValue(doc, "Missing"))
	assert.Equal(t, []string{"Drama", "Comedy"}, extractGenres(doc))
	assert.Empty(t, extractScreenshots(doc))
	cast := extractActresses(doc)
	require.Len(t, cast, 2)
	assert.Equal(t, "山田 花子", cast[0].JapaneseName)
	assert.Equal(t, "佐藤 花子", cast[1].JapaneseName)

	plainDoc := docFromHTML(t, `<table class="detail_data"><tr><th>出演：</th><td><a> </a><a>山田 花子</a><a>山田 花子</a></td></tr><tr><th>ジャンル：</th><td>Drama</td></tr></table>`)
	assert.Equal(t, []string{"Drama"}, extractGenres(plainDoc))
	plainCast := extractActresses(plainDoc)
	require.Len(t, plainCast, 1)
	assert.Equal(t, "山田 花子", plainCast[0].JapaneseName)

	reg := scraperutil.NewScraperRegistry()
	Register(reg)
	assert.Nil(t, reg.GetValidateFn("mgstage"))
}

func TestSearchAndScrapeURL(t *testing.T) {
	searchHTML := `<html><body><a href="/product/product_detail/SIRO-5615/">SIRO-5615</a></body></html>`
	t.Run("search success", func(t *testing.T) {
		detail := buildDetailHTML("SIRO-5615", "Test Title", "2024/01/15", "60", "TestMaker", "TestLabel", "TestSeries", "Description", []string{"Genre1"}, []string{"Actress1"})
		s := newMGStageHTTPTScraper(newDetailServer(t, searchHTML, detail), true)
		res, err := s.Search(context.Background(), "SIRO-5615")
		require.NoError(t, err)
		assert.Equal(t, "mgstage", res.Source)
		assert.Equal(t, "SIRO-5615", res.ID)
	})
	t.Run("search id mismatch", func(t *testing.T) {
		detail := buildDetailHTML("OTHER-001", "Test Title", "2024/01/15", "60", "M", "L", "S", "D", []string{"G"}, []string{"A"})
		s := newMGStageHTTPTScraper(newDetailServer(t, searchHTML, detail), true)
		_, err := s.Search(context.Background(), "SIRO-5615")
		require.Error(t, err)
	})
	t.Run("scrape url success", func(t *testing.T) {
		detail := buildDetailHTML("SIRO-5615", "ScrapeURL Test Movie", "2024/02/20", "90", "StudioA", "LabelA", "SeriesA", "Desc", []string{"Creampie"}, []string{"Sato Hanako"})
		s := newMGStageHTTPTScraper(newDetailServer(t, "", detail), true)
		res, err := s.ScrapeURL(context.Background(), "https://www.mgstage.com/product/product_detail/SIRO-5615/")
		require.NoError(t, err)
		assert.Equal(t, "mgstage", res.Source)
		assert.Contains(t, res.Title, "ScrapeURL Test Movie")
	})
	t.Run("scrape url id mismatch", func(t *testing.T) {
		detail := buildDetailHTML("OTHER-9999", "Wrong Movie", "2024/01/01", "60", "M", "L", "S", "D", nil, nil)
		s := newMGStageHTTPTScraper(newDetailServer(t, "", detail), true)
		_, err := s.ScrapeURL(context.Background(), "https://www.mgstage.com/product/product_detail/GANA-2850/")
		require.Error(t, err)
	})
	t.Run("scrape url unhandled", func(t *testing.T) {
		s := newMGStageHTTPTScraper(newDetailServer(t, "", ""), true)
		_, err := s.ScrapeURL(context.Background(), "https://example.com/test")
		require.ErrorContains(t, err, "not handled")
	})
	t.Run("scrape url extract id fails", func(t *testing.T) {
		s := newMGStageHTTPTScraper(newDetailServer(t, "", ""), true)
		_, err := s.ScrapeURL(context.Background(), "https://www.mgstage.com/other/path/")
		require.Error(t, err)
	})
	t.Run("search disabled returns not found", func(t *testing.T) {
		s := newScriptedMGStageScraper(t, false, map[string]mockHTTPResponse{
			"/search/cSearch.php?search_word=INVALID-ID&type=top&page=1&list_cnt=120": {statusCode: http.StatusNotFound},
			"/product/product_detail/INVALID-ID/":                                     {statusCode: http.StatusNotFound},
		})
		_, err := s.Search(context.Background(), "INVALID-ID")
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
	})
	t.Run("rejects landing page", func(t *testing.T) {
		s := newScriptedMGStageScraper(t, true, map[string]mockHTTPResponse{
			"/product/product_detail/200GANA-123/": {statusCode: http.StatusOK, body: `<title>MGStage</title>`},
		})
		res, err := s.ScrapeURL(context.Background(), productURLForTest)
		require.Nil(t, res)
		require.ErrorContains(t, err, "not found")
		res, err = s.ParseHTML(docFromHTML(t, `<title>MGStage</title>`), "https://www.mgstage.com/")
		require.Nil(t, res)
		require.ErrorContains(t, err, "movie unknown not found")
	})
	for _, tt := range []struct {
		code int
		want string
	}{
		{404, "page not found"},
		{403, "access blocked"},
		{429, "rate limited"},
		{500, "MGStage detail returned status code 500"},
	} {
		t.Run(fmt.Sprintf("status_%d", tt.code), func(t *testing.T) {
			s := newScriptedMGStageScraper(t, true, map[string]mockHTTPResponse{
				"/product/product_detail/SIRO-1234/": {statusCode: tt.code},
			})
			res, err := s.ScrapeURL(context.Background(), "https://www.mgstage.com/product/product_detail/SIRO-1234/")
			require.EqualError(t, err, tt.want)
			assert.Nil(t, res)
		})
	}
}

func TestCancellationAndFailures(t *testing.T) {
	t.Run("before requests", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		s := newTransportScraper(true, roundTripFunc(func(*http.Request) (*http.Response, error) {
			t.Error("cancelled rate-limit wait must not dispatch HTTP")
			return nil, context.Canceled
		}), time.Hour)
		res, err := s.ScrapeURL(ctx, productURLForTest)
		require.Nil(t, res)
		require.ErrorIs(t, err, context.Canceled)
		found, err := s.searchByID(ctx, "200GANA-123")
		require.Empty(t, found)
		require.ErrorIs(t, err, context.Canceled)
		require.False(t, s.checkDirectURL(ctx, productURLForTest))
		_, err = s.Search(ctx, "SIRO-5615")
		require.Error(t, err)

		sHTTP := newMGStageHTTPTScraper(newDetailServer(t, "", ""), true)
		sHTTP.productClient = nil
		_, err = sHTTP.ScrapeURL(ctx, "https://www.mgstage.com/product/product_detail/SIRO-5615/")
		require.Error(t, err)
		_, err = sHTTP.searchByID(ctx, "SIRO-5615")
		require.Error(t, err)
		require.False(t, sHTTP.checkDirectURL(ctx, productURLForTest))
	})
	t.Run("between search and detail", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		calls := 0
		s := newTransportScraper(true, roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			require.Equal(t, "/search/cSearch.php", req.URL.Path)
			cancel()
			return httpResp(req, http.StatusOK, `<a href="`+productURLForTest+`">matched</a>`), nil
		}), time.Hour)
		res, err := s.Search(ctx, "200GANA-123")
		require.Nil(t, res)
		require.ErrorIs(t, err, context.Canceled)
		require.Equal(t, 1, calls)
	})
	for _, tc := range []struct {
		name         string
		status       int
		body         string
		transportErr bool
		wantContains string
	}{
		{"detail status", http.StatusBadGateway, "", false, "502"},
		{"detail transport", 0, "", true, ""},
		{"detail landing page", http.StatusOK, `<title>MGStage</title>`, false, "not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s := newTransportScraper(true, roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					require.Equal(t, "/search/cSearch.php", req.URL.Path)
					return httpResp(req, http.StatusOK, `<a href="`+productURLForTest+`">matched</a>`), nil
				}
				require.Equal(t, "/product/product_detail/200GANA-123/", req.URL.Path)
				if tc.transportErr {
					return nil, io.ErrUnexpectedEOF
				}
				return httpResp(req, tc.status, tc.body), nil
			}), 0)
			res, err := s.Search(context.Background(), "200GANA-123")
			require.Nil(t, res)
			require.Equal(t, 2, calls)
			if tc.transportErr {
				require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			} else {
				require.ErrorContains(t, err, tc.wantContains)
			}
		})
	}
	t.Run("redirected detail and missing trailer", func(t *testing.T) {
		calls := 0
		s := newTransportScraper(true, roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			final := req.Clone(req.Context())
			final.URL = &url.URL{Scheme: "https", Host: "www.mgstage.com", Path: "/age-check/"}
			return &http.Response{StatusCode: 200, Header: make(http.Header), Request: final, Body: io.NopCloser(strings.NewReader(`<table><tr><th>品番：</th><td>200GANA-123</td></tr></table>`))}, nil
		}), 0)
		require.False(t, s.checkDirectURL(context.Background(), productURLForTest))
		require.Equal(t, 1, calls)
		require.Empty(t, extractTrailerURL(docFromHTML(t, `<iframe title="empty trailer"></iframe>`), s.Client))
		require.Equal(t, 1, calls)
	})
}

func TestOfflineHTMLNestingLimit(t *testing.T) {
	deep := strings.Repeat("<dl>", 511)
	_, err := goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 510)))
	require.NoError(t, err)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(deep))
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")

	t.Run("direct detail", func(t *testing.T) {
		calls := 0
		s := newTransportScraper(true, roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			return httpResp(req, 200, deep), nil
		}), 0)
		res, err := s.ScrapeURL(context.Background(), "https://www.mgstage.com/product/product_detail/200GANA-1234/")
		require.Nil(t, res)
		require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
		require.Equal(t, 1, calls)
	})
	t.Run("search and direct probe", func(t *testing.T) {
		calls := 0
		s := newTransportScraper(true, roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			body := deep
			if strings.Contains(req.URL.Path, "search") {
				body = `<a href="/product/product_detail/200GANA-1234/">200GANA-1234</a>`
			}
			return httpResp(req, 200, body), nil
		}), 0)
		require.Empty(t, s.findProductInSearchResults(deep, "200GANA-1234"))
		require.Empty(t, s.findProductInSearchResults(`<a href="/product/product_detail/OTHER-999/">OTHER</a>`, "200GANA-1234"))
		require.False(t, s.checkDirectURL(context.Background(), "https://www.mgstage.com/product/product_detail/200GANA-1234/"))
		require.Equal(t, 1, calls)
		calls = 0
		res, err := s.Search(context.Background(), "200GANA-1234")
		require.Nil(t, res)
		require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
		require.Equal(t, 2, calls)
	})
}
