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

	"github.com/PuerkitoBio/goquery"
	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testSettings(baseURL string) models.ScraperSettings {
	return models.ScraperSettings{
		Enabled:   true,
		RateLimit: 0,
		BaseURL:   baseURL,
	}
}

// TestGetURLErrorPaths tests GetURL error scenarios
func TestGetURLErrorPaths(t *testing.T) {
	tests := []struct {
		name         string
		searchStatus int
		directStatus int
		input        string
		search403    bool
		direct404    bool
		searchFail   bool
		directFail   bool
		wantURL      string
		wantErr      bool
	}{
		{
			name:         "search succeeds",
			input:        "MIDE-123",
			directStatus: 200,
			wantURL:      "https://www.mgstage.com/product/product_detail/MIDE-123/",
			wantErr:      false,
		},
		{
			name:         "search 403, direct succeeds",
			input:        "MIDE-123",
			searchStatus: 403,
			directStatus: 200,
			wantURL:      "https://www.mgstage.com/product/product_detail/MIDE-123/",
			wantErr:      false,
		},
		{
			name:         "search 403, direct 404",
			input:        "MIDE-123",
			searchStatus: 403,
			direct404:    true,
			wantErr:      true,
		},
		{
			name:         "search succeeds, returns matching product",
			input:        "MIDE-123",
			directStatus: 200,
			wantURL:      "https://www.mgstage.com/product/product_detail/MIDE-123/",
			wantErr:      false,
		},
		{
			name:       "both search and direct fail",
			input:      "MIDE-123",
			searchFail: true,
			directFail: true,
			wantErr:    true,
		},
		{
			name:         "search returns non-matching product, direct succeeds",
			input:        "MIDE-123",
			directStatus: 200,
			wantURL:      "https://www.mgstage.com/product/product_detail/MIDE-123/",
			wantErr:      false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := resty.New()

			rt := &routeRoundTripper{
				routes: make(map[string]mockHTTPResponse),
			}

			searchURI := "/search/cSearch.php?search_word=mide123&type=top&page=1&list_cnt=120"
			if tt.search403 {
				rt.routes[searchURI] = mockHTTPResponse{statusCode: http.StatusForbidden}
			} else if tt.searchFail {
				rt.routes[searchURI] = mockHTTPResponse{statusCode: http.StatusInternalServerError}
			} else {
				// Return search results that don't match - forces direct URL usage
				rt.routes[searchURI] = mockHTTPResponse{
					statusCode: http.StatusOK,
					body:       `<html><body><p>No exact match for this ID</p></body></html>`,
				}
			}

			directURI := "/product/product_detail/MIDE-123/"
			if tt.direct404 {
				rt.routes[directURI] = mockHTTPResponse{statusCode: http.StatusNotFound}
			} else if tt.directFail {
				rt.routes[directURI] = mockHTTPResponse{statusCode: http.StatusInternalServerError}
			} else if tt.directStatus == 200 {
				rt.routes[directURI] = mockHTTPResponse{
					statusCode: http.StatusOK,
					body:       `<html><head><title>MIDE-123 Test | MGStage</title></head><body><table><tr><th>品番：</th><td>MIDE-123</td></tr></table></body></html>`,
				}
			}

			client.SetTransport(rt)

			scraper := &scraper{
				BaseScraper: scraperutil.BaseScraper{
					Client:      client,
					Enabled:     true,
					RateLimiter: ratelimit.NewLimiter(0),
				},
			}

			url, err := scraper.GetURL(context.Background(), "MIDE-123")

			if tt.wantErr {
				assert.Error(t, err)
				assert.Empty(t, url)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tt.wantURL, url)
			}
		})
	}
}

// TestCleanTitle_GenericLandingDrop tests generic landing page title detection and drop
func TestCleanTitle_GenericLandingDrop(t *testing.T) {
	title := "エロ動画・アダルトビデオ -MGS動画＜プレステージ グループ＞"
	result := cleanTitle(title)
	assert.Equal(t, "", result)
}

// TestResolveDownloadProxyForHost tests proxy resolution for MGStage hosts
func TestResolveDownloadProxyForHost(t *testing.T) {
	tests := []struct {
		name          string
		host          string
		downloadProxy *models.ProxyConfig
		proxyOverride *models.ProxyConfig
		wantMatch     bool
	}{
		{
			name:          "mgstage host with proxy",
			host:          "www.mgstage.com",
			downloadProxy: &models.ProxyConfig{Enabled: true, Profile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: "http://proxy.example.com"}}},
			proxyOverride: &models.ProxyConfig{Enabled: false},
			wantMatch:     true,
		},
		{
			name:          "libredmm host (not mgstage)",
			host:          "www.libredmm.com",
			downloadProxy: &models.ProxyConfig{Enabled: true},
			proxyOverride: &models.ProxyConfig{},
			wantMatch:     false,
		},
		{
			name:          "empty host",
			host:          "",
			downloadProxy: &models.ProxyConfig{Enabled: true},
			proxyOverride: &models.ProxyConfig{},
			wantMatch:     false,
		},
		{
			name:          "MGStage subdomain",
			host:          "cdn.mgstage.com",
			downloadProxy: &models.ProxyConfig{Enabled: true},
			proxyOverride: &models.ProxyConfig{},
			wantMatch:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scraper := &scraper{
				BaseScraper: scraperutil.BaseScraper{
					Settings: models.ScraperSettings{
						DownloadProxy: tt.downloadProxy,
						Proxy:         tt.proxyOverride,
					},
				},
			}

			download, override, matched := scraper.ResolveDownloadProxyForHost(tt.host)

			assert.Equal(t, tt.wantMatch, matched)
			if tt.wantMatch {
				assert.Equal(t, tt.downloadProxy, download)
				assert.Equal(t, tt.proxyOverride, override)
			} else {
				assert.Nil(t, download)
				assert.Nil(t, override)
			}
		})
	}
}

// TestResolveSearchQuery tests search query resolution
func TestResolveSearchQuery(t *testing.T) {
	tests := []struct {
		name   string
		input  string
		want   string
		wantOk bool
	}{
		{
			name:   "MGStage product URL",
			input:  "https://www.mgstage.com/product/product_detail/MIDE-123/",
			want:   "MIDE-123",
			wantOk: true,
		},
		{
			name:   "prefixed ID embedded in text",
			input:  "folder/259LUXU-1806_filename.mp4",
			want:   "259LUXU-1806",
			wantOk: true,
		},
		{
			name:   "plain ID recognized",
			input:  "IPX-123",
			want:   "IPX-123",
			wantOk: true,
		},
		{
			name:   "empty input",
			input:  "",
			want:   "",
			wantOk: false,
		},
		{
			name:   "whitespace trimmed plain ID",
			input:  "  MIDE-123  ",
			want:   "MIDE-123",
			wantOk: true,
		},
		{
			name:   "URL with query params",
			input:  "https://www.mgstage.com/product/product_detail/SIRO-5615/?ref=search",
			want:   "SIRO-5615",
			wantOk: true,
		},
		{
			name:   "underscore in ID",
			input:  "https://www.mgstage.com/product/product_detail/mide_123/",
			want:   "MIDE-123",
			wantOk: true,
		},
		{
			name:   "prefixed ID without hyphen",
			input:  "file_259LUXU1806.mp4",
			want:   "259LUXU-1806",
			wantOk: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := testSettings("https://www.mgstage.com")
			scraper := newScraper(&settings, nil, models.FlareSolverrConfig{})

			result, ok := scraper.ResolveSearchQuery(tt.input)
			assert.Equal(t, tt.wantOk, ok)
			assert.Equal(t, tt.want, result)
		})
	}
}

// TestResolveSearchQuery_PlainID tests that plain MGStage IDs are now recognized
func TestResolveSearchQuery_PlainID(t *testing.T) {
	tests := []struct {
		name   string
		input  string
		want   string
		wantOk bool
	}{
		{
			name:   "GANA ID",
			input:  "GANA-2850",
			want:   "GANA-2850",
			wantOk: true,
		},
		{
			name:   "SIRO ID lowercase",
			input:  "siro-5615",
			want:   "SIRO-5615",
			wantOk: true,
		},
		{
			name:   "invalid format - no hyphen",
			input:  "GANA2850",
			want:   "",
			wantOk: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := testSettings("https://www.mgstage.com")
			scraper := newScraper(&settings, nil, models.FlareSolverrConfig{})

			result, ok := scraper.ResolveSearchQuery(tt.input)
			assert.Equal(t, tt.wantOk, ok)
			assert.Equal(t, tt.want, result)
		})
	}
}

type mockHTTPResponse struct {
	statusCode int
	body       string
}

type routeRoundTripper struct {
	routes map[string]mockHTTPResponse
}

func (r *routeRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	route, ok := r.routes[req.URL.RequestURI()]
	if !ok {
		route = mockHTTPResponse{
			statusCode: http.StatusNotFound,
			body:       "",
		}
	}

	return &http.Response{
		StatusCode: route.statusCode,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(route.body)),
		Request:    req,
	}, nil
}

func (s *scraper) checkDirectURL(ctx context.Context, directURL string) bool {
	ok, _ := s.checkDirectURLWithErr(ctx, directURL)
	return ok
}

func TestBatch6_GetURLCtxPropagatesErrorsInsteadOfNotFound(t *testing.T) {
	t.Run("search 403 aborts before prefix expansion", func(t *testing.T) {
		var hits atomic.Int32
		client := resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			return &http.Response{
				StatusCode: http.StatusForbidden,
				Body:       io.NopCloser(strings.NewReader("blocked")),
				Request:    r,
			}, nil
		}))
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: client, RateLimiter: ratelimit.NewLimiter(0)}, productClient: client}
		_, err := s.GetURL(context.Background(), "GANA-2850")
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, http.StatusForbidden, se.StatusCode)
		assert.Equal(t, int32(1), hits.Load())
	})

	t.Run("prefix direct probe 503 aborts immediately", func(t *testing.T) {
		var hits atomic.Int32
		client := resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			n := hits.Add(1)
			status := http.StatusNotFound
			if n == 1 {
				status = http.StatusOK
			} else if n == 3 {
				status = http.StatusServiceUnavailable
			}
			return &http.Response{
				StatusCode: status,
				Body:       io.NopCloser(strings.NewReader("<html></html>")),
				Request:    r,
			}, nil
		}))
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: client, RateLimiter: ratelimit.NewLimiter(0)}, productClient: client}
		_, err := s.GetURL(context.Background(), "GANA-2850")
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, http.StatusServiceUnavailable, se.StatusCode)
		assert.Equal(t, int32(3), hits.Load())
	})

	t.Run("direct probe transport error aborts", func(t *testing.T) {
		var hits atomic.Int32
		client := resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if hits.Add(1) == 1 {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader("<html></html>")),
					Request:    r,
				}, nil
			}
			return nil, errors.New("connection reset")
		}))
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: client, RateLimiter: ratelimit.NewLimiter(0)}, productClient: client}
		_, err := s.GetURL(context.Background(), "GANA-2850")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "connection reset")
		assert.Equal(t, int32(2), hits.Load())
	})
}

func TestBatch6_ExtractRatingStopsAtFirstAggregateStarAndVotes(t *testing.T) {
	html := `<html><body>
		<div class="summary"><span class="star_icon"></span><span class="star_40"></span><span class="review_cnt">N/A</span><span class="review_cnt">42</span></div>
		<div class="customer_review"><span class="star_10"></span><span class="review_cnt">1</span></div>
	</body></html>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)

	r := extractRating(doc)
	require.NotNil(t, r)
	assert.InDelta(t, 8.0, r.Score, 0.001)
	assert.Equal(t, 42, r.Votes)
}

func TestCleanTitleDeep2_Colon(t *testing.T) {
	assert.Equal(t, "My Movie", cleanTitle("My Movie：エロ動画"))
}

func TestHttpStatusErrorDeep2_ProxyBlocked(t *testing.T) {
	s := &scraper{BaseScraper: scraperutil.BaseScraper{Settings: models.ScraperSettings{}}, usingProxy: true}
	err := s.httpStatusError("detail", 403)
	assert.Contains(t, err.Error(), "proxy likely blocked")
}

func TestIsGenericMGStageDescriptionDeep2(t *testing.T) {
	assert.True(t, isGenericMGStageDescription("MGS動画 エロ動画"))
	assert.False(t, isGenericMGStageDescription("This is a real description"))
	assert.False(t, isGenericMGStageDescription(""))
}

func TestMiss2_IsGenericMGStageTitle(t *testing.T) {
	assert.True(t, isGenericMGStageTitle("エロ動画・アダルトビデオ -MGS動画＜プレステージ グループ＞"))
	assert.False(t, isGenericMGStageTitle("My Movie"))
	assert.False(t, isGenericMGStageTitle(""))
}

func TestMiss2_NormalizeMGStageIDToken(t *testing.T) {
	id, ok := normalizeMGStageIDToken("GANA-2850")
	assert.True(t, ok)
	assert.Equal(t, "GANA-2850", id)

	// Compact ID format: 259GANA2850 -> 259GANA-2850
	id, ok = normalizeMGStageIDToken("259GANA2850")
	assert.True(t, ok)
	assert.Equal(t, "259GANA-2850", id)

	id, ok = normalizeMGStageIDToken("")
	assert.False(t, ok)

	id, ok = normalizeMGStageIDToken("INVALID")
	assert.False(t, ok)
}

func TestMiss2_HasProductSignals(t *testing.T) {
	// With tableID
	assert.True(t, hasProductSignals(&models.ScraperResult{}, "SIRO-5615"))

	// With runtime
	assert.True(t, hasProductSignals(&models.ScraperResult{Runtime: 120}, ""))

	// With maker
	assert.True(t, hasProductSignals(&models.ScraperResult{Maker: "Test"}, ""))

	// With genres
	assert.True(t, hasProductSignals(&models.ScraperResult{Genres: []string{"test"}}, ""))

	// With cover URL
	assert.True(t, hasProductSignals(&models.ScraperResult{CoverURL: "https://example.com/cover.jpg"}, ""))

	// Nil result
	assert.False(t, hasProductSignals(nil, ""))

	// Empty result
	assert.False(t, hasProductSignals(&models.ScraperResult{}, ""))
}

func TestMiss2_MGStageIDsMatch(t *testing.T) {
	assert.True(t, mgstageIDsMatch("GANA-2850", "200GANA-2850"))
	assert.True(t, mgstageIDsMatch("GANA-2850", "GANA-2850"))
	assert.False(t, mgstageIDsMatch("GANA-2850", "SIRO-5615"))
	assert.False(t, mgstageIDsMatch("", "GANA-2850"))
	assert.False(t, mgstageIDsMatch("GANA-2850", ""))
}

func TestMiss2_ScrapeURL_UnhandledURL(t *testing.T) {
	s := newMGStageHTTPTScraper(httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("should not make request")
	})), true)
	_, err := s.ScrapeURL(context.Background(), "https://example.com/test")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not handled")
}

// --- ScrapeURL: non-200 status ---

func TestMiss2_ScrapeURL_RateLimiterError(t *testing.T) {
	s := newMGStageHTTPTScraper(httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})), true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := s.ScrapeURL(ctx, "https://www.mgstage.com/product/product_detail/SIRO-5615/")
	require.Error(t, err)
}

func TestMiss2_Search_CancelledContext(t *testing.T) {
	s := newMGStageHTTPTScraper(httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})), true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := s.Search(ctx, "SIRO-5615")
	require.Error(t, err)
}

func TestMiss2_ExtractDescription_NilDoc(t *testing.T) {
	assert.Equal(t, "", extractDescription(nil))
}

func TestMiss2_ExtractDescription_MetaFallback(t *testing.T) {
	html := `<html><head><meta property="og:description" content="OG Description"/></head><body></body></html>`
	doc := docFromHTMLMGS(t, html)
	desc := extractDescription(doc)
	assert.Equal(t, "OG Description", desc)
}

func TestMiss2_Search_Success(t *testing.T) {
	detailHTML := buildMGStageMissDetailHTML("SIRO-5615", "Test Title", "2024/01/15", "60", "TestMaker", "TestLabel", "TestSeries", "Description", []string{"Genre1"}, []string{"Actress1"})
	searchHTML := buildMGStageSearchHTML("SIRO-5615")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "cSearch.php") {
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, searchHTML)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, detailHTML)
	}))
	defer server.Close()

	s := newMGStageHTTPTScraper(server, true)
	result, err := s.Search(context.Background(), "SIRO-5615")
	require.NoError(t, err)
	assert.Equal(t, "mgstage", result.Source)
	assert.Equal(t, "SIRO-5615", result.ID)
}

func TestMiss2_Search_IDMismatch(t *testing.T) {
	detailHTML := buildMGStageMissDetailHTML("OTHER-001", "Test Title", "2024/01/15", "60", "TestMaker", "TestLabel", "TestSeries", "Description", []string{"Genre1"}, []string{"Actress1"})
	searchHTML := buildMGStageSearchHTML("SIRO-5615")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "cSearch.php") {
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, searchHTML)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, detailHTML)
	}))
	defer server.Close()

	s := newMGStageHTTPTScraper(server, true)
	_, err := s.Search(context.Background(), "SIRO-5615")
	require.Error(t, err)
}

func docFromHTMLMGS(t *testing.T, html string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)
	return doc
}

func TestMiss2_ScrapeURL_ExtractIDFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	s := newMGStageHTTPTScraper(server, true)
	// This URL passes CanHandleURL but fails ExtractIDFromURL
	_, err := s.ScrapeURL(context.Background(), "https://www.mgstage.com/other/path/")
	require.Error(t, err)
}

// mgstageSite fakes www.mgstage.com: searches find nothing, product pages in
// products answer with their 品番, and any other product page redirects to
// the home page as MGStage does for unknown IDs.
type mgstageSite struct {
	mu       sync.Mutex
	products map[string]bool
	requests []string
}

func (f *mgstageSite) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req.URL.Path)
	f.mu.Unlock()
	resp := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader("<html></html>"))}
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

func newSiteScraper(t *testing.T, products ...string) (*scraper, *mgstageSite) {
	t.Helper()
	site := &mgstageSite{products: map[string]bool{}}
	for _, p := range products {
		site.products[p] = true
	}
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	s.Client.SetTransport(site)
	s.productClient.SetTransport(site)
	return s, site
}

func TestGetURL_GuessedPrefixHit(t *testing.T) {
	s, site := newSiteScraper(t, "259LUXU-1500")

	got, err := s.GetURL(context.Background(), "LUXU-1500")

	require.NoError(t, err)
	assert.Equal(t, "https://www.mgstage.com/product/product_detail/259LUXU-1500/", got)
	assert.NotContains(t, site.requests, "/", "the home page is never downloaded")
}

func buildMGStageSearchHTML(productIDs ...string) string {
	links := ""
	for _, id := range productIDs {
		links += fmt.Sprintf(`<a href="/product/product_detail/%s/">%s</a>`, id, id)
	}
	return fmt.Sprintf(`<html><body>%s</body></html>`, links)
}

func buildMGStageMissDetailHTML(id, title, date, runtime, maker, label, series, description string, genres, actresses []string) string {
	genreLinks := ""
	for _, g := range genres {
		genreLinks += fmt.Sprintf(`<a href="/genre/1">%s</a>`, g)
	}

	actressLinks := ""
	for _, a := range actresses {
		actressLinks += fmt.Sprintf(`<a href="/actress/1">%s</a>`, a)
	}

	return fmt.Sprintf(`<html>
<head>
<title>「%s」：エロ動画・アダルトビデオ -MGS動画＜プレステージ グループ＞</title>
</head>
<body>
<div class="detail_data">
<table>
<tr><th>品番：</th><td>%s</td></tr>
<tr><th>配信開始日：</th><td>%s</td></tr>
<tr><th>収録時間：</th><td>%s 分</td></tr>
<tr><th>メーカー：</th><td><a href="/maker/1">%s</a></td></tr>
<tr><th>レーベル：</th><td><a href="/label/1">%s</a></td></tr>
<tr><th>シリーズ：</th><td><a href="/series/1">%s</a></td></tr>
<tr><th>ジャンル：</th><td>%s</td></tr>
<tr><th>出演：</th><td>%s</td></tr>
</table>
</div>
<p class="txt introduction">%s</p>
<a class="link_magnify" href="https://www.mgstage.com/images/jacket/%s.jpg">Enlarge</a>
<a class="sample_image" href="https://www.mgstage.com/sample/sample01.jpg">Sample 1</a>
<a class="sample_image" href="https://www.mgstage.com/sample/sample02.jpg">Sample 2</a>
</body>
</html>`, title, id, date, runtime, maker, label, series, genreLinks, actressLinks, description, id)
}

func TestMiss_ScrapeURL_Success(t *testing.T) {
	detailHTML := buildMGStageMissDetailHTML("SIRO-5615", "ScrapeURL Test Movie", "2024/02/20", "90", "StudioA", "LabelA", "SeriesA", "Desc", []string{"Creampie"}, []string{"Sato Hanako"})

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		fmt.Fprint(w, detailHTML)
	}))
	defer ts.Close()

	s := newMGStageHTTPTScraper(ts, true)
	result, err := s.ScrapeURL(context.Background(), "https://www.mgstage.com/product/product_detail/SIRO-5615/")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "mgstage", result.Source)
	assert.Contains(t, result.Title, "ScrapeURL Test Movie")
}

func TestMiss_ScrapeURL_IDMismatch(t *testing.T) {
	// Page returns different ID than what's in the URL
	detailHTML := buildMGStageMissDetailHTML("OTHER-9999", "Wrong Movie", "2024/01/01", "60", "M", "L", "S", "D", nil, nil)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		fmt.Fprint(w, detailHTML)
	}))
	defer ts.Close()

	s := newMGStageHTTPTScraper(ts, true)
	_, err := s.ScrapeURL(context.Background(), "https://www.mgstage.com/product/product_detail/GANA-2850/")
	require.Error(t, err)
}

func TestOfflineEdgesSiblingMetadata(t *testing.T) {
	// A leading unrelated column prevents the first-header row extractor from
	// matching. The following sibling pairs must retain the first matching value.
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<table class="detail_data"><tr>
 <th>Other</th><td>Ignore</td>
 <th>品番：</th><td> 200GANA-123 </td><th>品番：</th><td>WRONG-999</td>
 <th>メーカー：</th><td><a> Fixture Studio </a></td><th>メーカー：</th><td><a>Wrong Studio</a></td>
 <th>ジャンル：</th><td><a>Drama</a><a>Drama</a><a> </a><a>Comedy</a></td>
 <th>出演：</th><td><a>山田 花子</a><a>山田 花子</a><a> </a><a>佐藤 花子</a></td>
 </tr></table>`))
	require.NoError(t, err)
	require.Equal(t, "200GANA-123", extractTableValue(doc, "品番："))
	require.Equal(t, "Fixture Studio", extractTableLinkValue(doc, "メーカー："))
	require.Empty(t, extractTableValue(doc, "Missing"))
	require.Empty(t, extractTableLinkValue(doc, "Missing"))
	require.Equal(t, []string{"Drama", "Comedy"}, extractGenres(doc))
	cast := extractActresses(doc)
	require.Len(t, cast, 2)
	require.Equal(t, "山田 花子", cast[0].JapaneseName)
	require.Equal(t, "佐藤 花子", cast[1].JapaneseName)
	reg := scraperutil.NewScraperRegistry()
	Register(reg)
	require.Nil(t, reg.GetValidateFn("mgstage"))
}

func TestOfflineEdgesRedirectedDetailAndMissingTrailer(t *testing.T) {
	calls := 0
	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			RateLimiter: ratelimit.NewLimiter(0),
			Client: resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, productURLForTest, req.URL.String())
				// Model the final response URL after a redirect without contacting a server.
				final := req.Clone(req.Context())
				final.URL = &url.URL{Scheme: "https", Host: "www.mgstage.com", Path: "/age-check/"}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Request: final, Body: io.NopCloser(strings.NewReader(`<table><tr><th>品番：</th><td>200GANA-123</td></tr></table>`))}, nil
			})),
		},
	}
	require.False(t, s.checkDirectURL(context.Background(), productURLForTest), "an age-check response must not become a product match")
	require.Equal(t, 1, calls)
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<iframe title="empty trailer"></iframe>`))
	require.NoError(t, err)
	require.Empty(t, extractTrailerURL(doc, s.Client))
	require.Equal(t, 1, calls, "missing trailer source must not dispatch HTTP")
}

// scriptedMGStageTransport serves absolute production URLs entirely in memory.
// Unexpected requests fail the test instead of silently reaching a network.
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
	response, ok := s.routes[uri]
	if !ok {
		s.t.Errorf("unexpected MGStage fixture request: %s", req.URL)
		return nil, fmt.Errorf("unexpected MGStage fixture request: %s", req.URL)
	}
	return &http.Response{
		StatusCode: response.statusCode,
		Header:     http.Header{"Content-Type": []string{"text/html; charset=UTF-8"}},
		Body:       io.NopCloser(strings.NewReader(response.body)),
		Request:    req,
	}, nil
}

func newScriptedMGStageScraper(t *testing.T, enabled bool, routes map[string]mockHTTPResponse) *scraper {
	t.Helper()
	transport := &scriptedMGStageTransport{t: t, routes: routes, requests: make(map[string]int)}
	t.Cleanup(func() {
		for uri := range routes {
			assert.Equal(t, 1, transport.requests[uri], "fixture route must be exercised exactly once: %s", uri)
		}
	})
	return &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      resty.New().SetTransport(transport),
			Enabled:     enabled,
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: enabled},
		},
	}
}

func newMissingMGStageScraper(t *testing.T, enabled bool) *scraper {
	t.Helper()
	return newScriptedMGStageScraper(t, enabled, map[string]mockHTTPResponse{
		"/search/cSearch.php?search_word=INVALID-ID&type=top&page=1&list_cnt=120": {statusCode: http.StatusNotFound},
		"/product/product_detail/INVALID-ID/":                                     {statusCode: http.StatusNotFound},
	})
}

// x/net/html's documented 512-node limit includes implied html/body nodes.
// These fixtures are only about 2KB and do not require a failing reader seam.
func TestOfflineHTMLNestingLimit(t *testing.T) {
	_, err := goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 510)))
	require.NoError(t, err)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 511)))
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	t.Run("direct detail", func(t *testing.T) {
		s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
		calls := 0
		s.Client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(strings.Repeat("<dl>", 511)))}, nil
		}))
		s.productClient = s.Client
		result, err := s.ScrapeURL(context.Background(), "https://www.mgstage.com/product/product_detail/200GANA-1234/")
		require.Nil(t, result)
		require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
		require.Equal(t, 1, calls)
	})
}

func TestOfflineNestingLimitSearchAndDirectProbe(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	deep := strings.Repeat("<dl>", 511)
	require.Empty(t, s.findProductInSearchResults(deep, "200GANA-1234"))
	calls := 0
	s.Client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		body := deep
		if strings.Contains(req.URL.Path, "search") {
			body = `<a href="/product/product_detail/200GANA-1234/">200GANA-1234</a>`
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	s.productClient = s.Client
	require.False(t, s.checkDirectURL(context.Background(), "https://www.mgstage.com/product/product_detail/200GANA-1234/"))
	require.Equal(t, 1, calls)
	calls = 0
	result, err := s.Search(context.Background(), "200GANA-1234")
	require.Nil(t, result)
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	require.Equal(t, 2, calls)
}

// Search does not check enablement directly; pin its deterministic not-found result.
func TestSearchV3_Disabled(t *testing.T) {
	s := newMissingMGStageScraper(t, false)
	_, err := s.Search(context.Background(), "INVALID-ID")
	require.Error(t, err)
	scraperErr, ok := models.AsScraperError(err)
	require.True(t, ok)
	assert.Equal(t, models.ScraperErrorKindNotFound, scraperErr.Kind)
}

// TestFetchPageCtxV3_Removed removed - mgstage doesn't have fetchPageCtx

// TestScrapeURLV4_StatusCodeErrors tests ScrapeURL with various HTTP status codes
func TestScrapeURLV4_StatusCodeErrors(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
		wantError  string
	}{
		{"404", 404, "page not found"},
		{"403", 403, "access blocked"},
		{"429", 429, "rate limited"},
		{"500", 500, "MGStage detail returned status code 500"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newScriptedMGStageScraper(t, true, map[string]mockHTTPResponse{
				"/product/product_detail/SIRO-1234/": {statusCode: tt.statusCode},
			})
			result, err := s.ScrapeURL(context.Background(), "https://www.mgstage.com/product/product_detail/SIRO-1234/")
			require.Error(t, err)
			assert.EqualError(t, err, tt.wantError)
			assert.Nil(t, result)
		})
	}
}
