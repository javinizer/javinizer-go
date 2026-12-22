package tokyohot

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

func testSettings(baseURL string) *models.ScraperSettings {
	return &models.ScraperSettings{
		Enabled:   true,
		Language:  "en",
		RateLimit: 0,
		BaseURL:   baseURL,
	}
}

func TestSearch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/product/":
			if got := r.URL.Query().Get("q"); got != "N1234" {
				t.Fatalf("query q = %q, want N1234", got)
			}
			_, _ = fmt.Fprint(w, `<html><body><a href="/product/N1234/">N1234 Amazing Movie</a></body></html>`)
		case "/product/N1234/":
			_, _ = fmt.Fprint(w, `<html><head><title>Amazing Movie | Tokyo-Hot</title></head><body>
<dl class="info">
  <dt>Product ID</dt><dd>N1234</dd>
  <dt>Release</dt><dd>2026/02/14</dd>
  <dt>Length</dt><dd>01:05:31</dd>
  <dt>Maker</dt><dd><a href="/maker/test">Tokyo Hot</a></dd>
  <dt>Series</dt><dd><a href="/series/test">Series X</a></dd>
  <dt>Model</dt><dd>Jane Doe / 花子</dd>
  <dt>Genre</dt><dd>Drama / Romance</dd>
</dl>
<div class="sentence">Story description for the TokyoHot parser test.</div>
<img src="/images/jacket.jpg">
<div class="scap"><a href="/gallery/1.jpg">one</a><a href="/gallery/2.jpg">two</a></div>
<video><source src="/trailers/n1234.mp4"></video>
</body></html>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	s := newScraper(testSettings(server.URL), nil, models.FlareSolverrConfig{})
	result, err := s.Search(context.Background(), "N1234")
	if err != nil {
		t.Fatalf("Search returned error: %v", err)
	}

	if result.Source != "tokyohot" {
		t.Fatalf("Source = %q, want tokyohot", result.Source)
	}
	if result.SourceURL != server.URL+"/product/N1234/?lang=en" {
		t.Fatalf("SourceURL = %q", result.SourceURL)
	}
	if result.ID != "N1234" || result.ContentID != "N1234" {
		t.Fatalf("unexpected IDs: %q %q", result.ID, result.ContentID)
	}
	if result.Title != "Amazing Movie" {
		t.Fatalf("Title = %q", result.Title)
	}
	if result.Description != "Story description for the TokyoHot parser test." {
		t.Fatalf("Description = %q", result.Description)
	}
	if result.Maker != "Tokyo Hot" || result.Series != "Series X" {
		t.Fatalf("unexpected maker/series: %q %q", result.Maker, result.Series)
	}
	if result.Runtime != 66 {
		t.Fatalf("Runtime = %d, want 66", result.Runtime)
	}
	if result.ReleaseDate == nil {
		t.Fatal("ReleaseDate is nil")
	}
	wantDate := time.Date(2026, 2, 14, 0, 0, 0, 0, time.UTC)
	if !result.ReleaseDate.Equal(wantDate) {
		t.Fatalf("ReleaseDate = %v, want %v", result.ReleaseDate, wantDate)
	}
	if len(result.Genres) != 2 || result.Genres[0] != "Drama" || result.Genres[1] != "Romance" {
		t.Fatalf("Genres = %#v", result.Genres)
	}
	if len(result.Actresses) != 3 {
		t.Fatalf("Actresses len = %d, want 3", len(result.Actresses))
	}
	if result.Actresses[0].FirstName != "Jane" {
		t.Fatalf("unexpected first actress: %#v", result.Actresses[0])
	}
	if result.Actresses[1].FirstName != "Doe" {
		t.Fatalf("unexpected second actress: %#v", result.Actresses[1])
	}
	if result.Actresses[2].JapaneseName != "花子" {
		t.Fatalf("unexpected third actress: %#v", result.Actresses[2])
	}
	if result.CoverURL != server.URL+"/images/jacket.jpg" || result.PosterURL != result.CoverURL {
		t.Fatalf("unexpected cover URLs: %q %q", result.CoverURL, result.PosterURL)
	}
	if len(result.ScreenshotURL) != 2 {
		t.Fatalf("ScreenshotURL len = %d, want 2", len(result.ScreenshotURL))
	}
	if result.TrailerURL != server.URL+"/trailers/n1234.mp4" {
		t.Fatalf("TrailerURL = %q", result.TrailerURL)
	}
}

func TestResolveSearchQuery(t *testing.T) {
	s := newScraper(testSettings("https://www.tokyo-hot.com"), nil, models.FlareSolverrConfig{})

	tests := []struct {
		name  string
		input string
		want  string
		ok    bool
	}{
		{"N prefix hyphen", "N-1234", "N-1234", true},
		{"N prefix no hyphen", "N1234", "N-1234", true},
		{"KEED prefix hyphen - not claimed", "KEED-528", "", false},
		{"Red prefix hyphen - not claimed", "Red-015", "", false},
		{"lowercase n prefix", "n-1234", "N-1234", true},
		{"lowercase no hyphen", "n1234", "N-1234", true},
		{"product URL", "https://www.tokyo-hot.com/product/N1234/", "N1234", true},
		{"product URL KEED", "https://www.tokyo-hot.com/product/KEED528/", "KEED528", true},
		{"product URL with query", "https://www.tokyo-hot.com/product/N1234/?lang=en", "N1234", true},
		{"standard JAV ID not matched", "IPX-535", "", false},
		{"empty string", "", "", false},
		{"whitespace only", "   ", "", false},
		{"FC2 not matched", "FC2-PPV-123456", "", false},
		{"short number", "N-1", "", false},
		{"two letter prefix", "AB-123", "AB-123", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := s.ResolveSearchQuery(tt.input)
			if ok != tt.ok || got != tt.want {
				t.Errorf("ResolveSearchQuery(%q) = (%q, %v), want (%q, %v)", tt.input, got, ok, tt.want, tt.ok)
			}
		})
	}
}

// TestScraper_Name tests the Name method
func TestScraper_Name(t *testing.T) {
	settings := testSettings("https://www.tokyo-hot.com")
	scraper := newScraper(settings, nil, models.FlareSolverrConfig{})
	assert.Equal(t, "tokyohot", scraper.Name())
}

// TestScraper_GetURL_EmptyID tests GetURL with empty ID
func TestScraper_GetURL_EmptyID(t *testing.T) {
	settings := testSettings("https://www.tokyo-hot.com")
	scraper := newScraper(settings, nil, models.FlareSolverrConfig{})

	_, err := scraper.GetURL(context.Background(), "")
	assert.Error(t, err, "GetURL should fail for empty ID")
	assert.Contains(t, err.Error(), "cannot be empty")
}

// TestResolveDownloadProxyForHost tests proxy resolution
func TestResolveDownloadProxyForHost(t *testing.T) {
	settings := testSettings("https://www.tokyo-hot.com")
	scraper := newScraper(settings, nil, models.FlareSolverrConfig{})

	tests := []struct {
		name     string
		host     string
		expected bool
	}{
		{
			name:     "TokyoHot host",
			host:     "www.tokyo-hot.com",
			expected: true,
		},
		{
			name:     "Empty host",
			host:     "",
			expected: false,
		},
		{
			name:     "Non-TokyoHot host",
			host:     "example.com",
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, ok := scraper.ResolveDownloadProxyForHost(tt.host)
			assert.Equal(t, tt.expected, ok, "Should match expected result for %s", tt.host)
		})
	}
}

// TestSearchDisabled tests Search behavior when scraper is disabled
func TestSearchDisabled(t *testing.T) {
	settings := testSettings("https://www.tokyo-hot.com")
	settings.Enabled = false
	s := newScraper(settings, nil, models.FlareSolverrConfig{})

	result, err := s.Search(context.Background(), "N1234")

	assert.Nil(t, result)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "TokyoHot scraper is disabled")
}

// TestSearchWithHTTPError tests Search behavior when HTTP fails
func TestSearchWithHTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("Not Found"))
	}))
	defer server.Close()

	settings := testSettings(server.URL)
	s := newScraper(settings, nil, models.FlareSolverrConfig{})

	result, err := s.Search(context.Background(), "N1234")

	assert.Nil(t, result)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "status code 404")
}

// TestExtractScreenshotURLEdgeCases tests edge cases in screenshot URL extraction
func TestExtractScreenshotURLEdgeCases(t *testing.T) {
	html := `
<div class="scap">
  <a href="/gallery/1.jpg">one</a>
  <a href="/gallery/2.jpg">two</a>
</div>
<img src="/thumb/vcap_1.jpg" class="highslide">`

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)

	screenshots := extractScreenshotURLs(doc, "https://www.tokyo-hot.com")

	assert.Len(t, screenshots, 3)
	assert.Contains(t, screenshots, "https://www.tokyo-hot.com/gallery/1.jpg")
	assert.Contains(t, screenshots, "https://www.tokyo-hot.com/gallery/2.jpg")
	assert.Contains(t, screenshots, "https://www.tokyo-hot.com/thumb/vcap_1.jpg")
}

func TestParseDetailPageFinal_RuntimeMinutes(t *testing.T) {
	htmlStr := `<html><head><title>Test</title></head><body>
<dl class="info">
<dt>収録時間</dt><dd>90</dd>
</dl>
</body></html>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlStr))
	if err != nil {
		t.Fatalf("Failed to parse HTML: %v", err)
	}
	result := parseDetailPage(doc, "https://www.tokyo-hot.com/product/test/", "TEST-001", "ja")
	if result.Runtime != 90 {
		t.Errorf("expected runtime 90, got %d", result.Runtime)
	}
}

func TestMiss2_ScrapeURL_UnhandledURL(t *testing.T) {
	s := newScraper(testSettings("https://www.tokyo-hot.com"), nil, models.FlareSolverrConfig{})
	_, err := s.ScrapeURL(context.Background(), "https://example.com/test")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not handled")
}

// --- ScrapeURL: non-200 ---

func TestMiss2_Search_CancelledContext(t *testing.T) {
	s := newTHHTTPTScraper(httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})), true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := s.Search(ctx, "N1234")
	require.Error(t, err)
}

func TestMiss2_ApplyLanguage(t *testing.T) {
	s := &scraper{language: "en"}
	assert.Contains(t, s.applyLanguage("https://www.tokyo-hot.com/product/N1234/"), "lang=en")

	s2 := &scraper{language: "ja"}
	assert.Contains(t, s2.applyLanguage("https://www.tokyo-hot.com/product/N1234/"), "lang=ja")

	s3 := &scraper{language: "zh"}
	assert.Contains(t, s3.applyLanguage("https://www.tokyo-hot.com/product/N1234/"), "lang=zh-TW")
}

func TestSearch_Forbidden(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("q") != "" {
			_, _ = fmt.Fprint(w, `<html><body><a href="/product/N1234/">N1234</a></body></html>`)
			return
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()

	settings := testSettings(server.URL)
	s := newScraper(settings, nil, models.FlareSolverrConfig{})
	_, err := s.Search(context.Background(), "N1234")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "status code 403")
}

// --- getURLCtx: search page returns non-200 ---

func TestSearch_CloudflareChallenge(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("q") != "" {
			_, _ = fmt.Fprint(w, `<html><body><a href="/product/N1234/">N1234</a></body></html>`)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `<html><head><title>Just a moment...</title></head><body>
<script>cf-challenge</script></body></html>`)
	}))
	defer server.Close()

	settings := testSettings(server.URL)
	s := newScraper(settings, nil, models.FlareSolverrConfig{})
	_, err := s.Search(context.Background(), "N1234")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Cloudflare")
}

func TestExtractIDFromURL_InvalidURL(t *testing.T) {
	settings := testSettings("https://www.tokyo-hot.com")
	s := newScraper(settings, nil, models.FlareSolverrConfig{})
	_, err := s.ExtractIDFromURL("://bad-url")
	require.Error(t, err)
}

func TestMetadataLinksAndMediaFiltering(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<dl class="info"><dt>Maker</dt><dd>Plain studio</dd><dt>Play</dt><dd>Drama,Drama</dd><dd><a href="?type=genre">Additional</a><a href="?type=genre">Additional</a></dd></dl><div class="scap"><a href=" "></a><a href="/one.jpg"></a><a href="/one.jpg"></a></div><source src="/trailer.mp4">`))
	require.NoError(t, err)
	require.Equal(t, "Plain studio", extractInfoLinkValue(doc, []string{"Maker"}))
	require.Equal(t, []string{"Drama", "Additional"}, extractGenres(doc))
	require.Equal(t, []string{"https://www.tokyo-hot.com/one.jpg"}, extractScreenshotURLs(doc, "https://www.tokyo-hot.com"))
	require.Equal(t, "https://www.tokyo-hot.com/trailer.mp4", extractTrailerURL(doc, "https://www.tokyo-hot.com"))
	require.Equal(t, "http://%", (&scraper{}).applyLanguage("http://%"))
	id, err := (&scraper{}).ExtractIDFromURL("https://www.tokyo-hot.com/archive/n1234/")
	require.NoError(t, err)
	require.Equal(t, "N1234", id)
}

func TestOfflineMetadataScrapeOpaquePathUsesHTMLProductID(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true, Language: "en"}, nil, models.FlareSolverrConfig{})
	s.Client.SetRetryCount(0)
	calls := 0
	s.Client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		assert.Equal(t, http.MethodGet, req.Method)
		assert.Equal(t, "https://www.tokyo-hot.com/pages/detail?lang=en", req.URL.String())
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/html"}},
			Body: io.NopCloser(strings.NewReader(`<html><title>Fixture title | TokyoHot</title>
				<dl class="info"><dt>Product ID</dt><dd>n4567</dd></dl></html>`)),
			Request: req,
		}, nil
	}))
	result, err := s.ScrapeURL(context.Background(), "https://www.tokyo-hot.com/pages/detail")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "N4567", result.ID)
	assert.Equal(t, "N4567", result.ContentID)
	assert.Equal(t, "Fixture title", result.Title)
	assert.Equal(t, "tokyohot", result.Source)
	assert.Equal(t, "en", result.Language)
	assert.Equal(t, "https://www.tokyo-hot.com/pages/detail?lang=en", result.SourceURL)
	assert.Equal(t, 1, calls)
}

// x/net/html's documented 512-node limit includes implied html/body nodes.
// These fixtures are only about 2KB and do not require a failing reader seam.
func TestOfflineHTMLNestingLimit(t *testing.T) {
	_, err := goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 510)))
	require.NoError(t, err)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 511)))
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	for _, search := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct detail", true: "search detail"}[search], func(t *testing.T) {
			s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
			calls := 0
			s.Client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(strings.Repeat("<dl>", 511)))}, nil
			}))
			var result *models.ScraperResult
			if search {
				result, err = s.Search(context.Background(), "https://www.tokyo-hot.com/product/TEST-123/")
			} else {
				result, err = s.ScrapeURL(context.Background(), "https://www.tokyo-hot.com/product/TEST-123/")
			}
			require.Nil(t, result)
			require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
			require.Equal(t, 1, calls)
		})
	}
}

func TestOfflineNestingLimitTokyoSearch(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	calls := 0
	s.Client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(strings.Repeat("<dl>", 511)))}, nil
	}))
	target, err := s.GetURL(context.Background(), "TEST-123")
	require.Empty(t, target)
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	require.Equal(t, 1, calls)
}

func TestResolveSearchQueryUnderscoreProductURL(t *testing.T) {
	s := newScraper(testSettings("https://www.tokyo-hot.com"), nil, models.FlareSolverrConfig{})
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	for _, tc := range []struct {
		name, input, want string
		ok                bool
	}{
		{"underscore product", "https://www.tokyo-hot.com/product/AB_123", "AB-123", true},
		{"case and surrounding space", "  https://www.tokyo-hot.com/product/ab_123  ", "AB-123", true},
		{"short identifier", "AB_123", "AB-123", true},
		{"unrelated host", "https://example.test/product/AB_123", "", false},
		{"invalid product", "https://www.tokyo-hot.com/product/AB_invalid", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := s.ResolveSearchQuery(tc.input)
			require.Equal(t, tc.ok, ok)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestPerformerNameTokensPreserveSiteSeparators(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<dl class="info"><dt>Model</dt><dd>
 &#x3000;Alice&nbsp;Bob&#x2009;Carol / 花子、Alice | &#x200b; ／ Dana
 </dd></dl>`))
	require.NoError(t, err)
	require.Equal(t, []models.ActressInfo{
		{FirstName: "Alice"}, {FirstName: "Bob"}, {FirstName: "Carol"},
		{JapaneseName: "花子"}, {FirstName: "\u200b"}, {FirstName: "Dana"},
	}, extractActresses(doc))
}

// A live n1234 page links the jacket, shows recommended products' list
// thumbnails as <img>, and has its own frame as the player poster.
const detailWithRecommendations = `<html><body>
<a href="https://my.cdn.tokyo-hot.com/media/n1234/jacket/n1234.jpg"><img src="https://my.cdn.tokyo-hot.com/static/images/package.png"></a>
<video poster="https://my.cdn.tokyo-hot.com/media/n1234/list_image/n1234_1280_720/820x462_default.jpg"></video>
<ul class="list"><li><a href="/product/ma0508/"><img src="https://my.cdn.tokyo-hot.com/media/ma0508/list_image/20180819171747/460x268_default.jpg"></a></li></ul>
</body></html>`

func TestExtractCoverURL_UsesOwnImages(t *testing.T) {
	tests := []struct{ name, html, want string }{
		{name: "linked jacket", html: detailWithRecommendations, want: "https://my.cdn.tokyo-hot.com/media/n1234/jacket/n1234.jpg"},
		{name: "player poster before recommendations", html: strings.Replace(detailWithRecommendations, "/jacket/n1234.jpg", "/other.jpg", 1), want: "https://my.cdn.tokyo-hot.com/media/n1234/list_image/n1234_1280_720/820x462_default.jpg"},
		{name: "sample player poster", html: `<div class="sample-player-shell" data-sample-player data-poster="https://my.cdn.tokyo-hot.com/media/k1454/list_image/1280_720/820x462_default.jpg"></div>
<meta property="og:image" content="https://my.cdn.tokyo-hot.com/static/images/social.png">`, want: "https://my.cdn.tokyo-hot.com/media/k1454/list_image/1280_720/820x462_default.jpg"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(tt.html))
			require.NoError(t, err)
			assert.Equal(t, tt.want, extractCoverURL(doc, "https://www.tokyo-hot.com"))
		})
	}
}

func TestSearch_RejectsPageForAnotherTitle(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/product/" {
			_, _ = fmt.Fprint(w, `<a href="/product/bks016/">(作品番号: BKS-016)</a>`)
			return
		}
		_, _ = fmt.Fprint(w, `<html><head><title>Other | Tokyo-Hot</title></head><body><dl class="info"><dt>作品番号</dt><dd>shima0455</dd></dl></body></html>`)
	}))
	defer server.Close()
	s := newScraper(testSettings(server.URL), nil, models.FlareSolverrConfig{})

	result, err := s.Search(context.Background(), "BKS-016")

	require.Nil(t, result)
	se, ok := models.AsScraperError(err)
	require.True(t, ok, "error %v", err)
	assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
}

// From a live search for n1234: the clear-search chip names the query, and
// another card's title carries a Latin token.
const searchN1234 = `<a href="/product/?lang=ja">n1234 ×</a>
<a href="/product/?vendor=VR3000">VR3000</a>
<a href="/product/n1749/"><div class="title">東熱激情 OL 特集part12</div><div class="actor">(作品番号: n1749)</div></a>
<a href="/product/n1234/"><div class="title">美脚美少女</div><div class="actor">(作品番号: n1234)</div></a>`

func TestGetURL_MatchesProductCardsOnly(t *testing.T) {
	tests := []struct{ name, html, id, want string }{
		{name: "real card behind the search chip", html: searchN1234, id: "n1234", want: "/product/n1234/"},
		{name: "number only in the card text", html: `<a href="/product/98765/">(作品番号: BKS-016)</a>`, id: "BKS-016", want: "/product/98765/"},
		{name: "label in any case", html: `<a href="/product/98766/">(product id: BKS-017)</a>`, id: "BKS-017", want: "/product/98766/"},
		{name: "chip alone is not a product", html: `<a href="/product/?lang=ja">BKS-016 ×</a>`, id: "BKS-016"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprint(w, tt.html)
			}))
			defer server.Close()
			s := newScraper(testSettings(server.URL), nil, models.FlareSolverrConfig{})

			got, err := s.GetURL(context.Background(), tt.id)

			if tt.want == "" {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Contains(t, got, server.URL+tt.want)
		})
	}
}

func TestExtractCoverURLDeep2_OGImage(t *testing.T) {
	html := `<meta property="og:image" content="https://example.com/og_image.jpg">`
	doc, _ := goquery.NewDocumentFromReader(strings.NewReader(html))

	url := extractCoverURL(doc, "https://www.tokyo-hot.com")
	assert.Equal(t, "https://example.com/og_image.jpg", url)
}

func mustDoc(t *testing.T, html string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)
	return doc
}

func TestParseHTML_ExtractsReleaseDate(t *testing.T) {
	html := `<html><body>
		<dl class="info"><dt>Release Date</dt><dd>2023-01-15</dd></dl>
		</body></html>`
	doc := mustDoc(t, html)
	result := ParseHTML(doc, "https://www.tokyohot.com/product/?q=n1234", "ja")
	assert.NotNil(t, result.ReleaseDate)
}

// TestSearchV3_SuccessWithMockServer tests Search with a mock server
func TestSearchV3_SuccessWithMockServer(t *testing.T) {
	searchHTML := `
<!DOCTYPE html>
<html><body>
<a href="/product/KB-123/">KB-123 Test</a>
</body></html>`

	detailHTML := `
<!DOCTYPE html>
<html>
<head><title>KB-123 Test Movie | Tokyo Hot</title></head>
<body>
<div class="detail-spec">
<dl><dt>Release Date</dt><dd>2024/01/15</dd></dl>
<dl><dt>Duration</dt><dd>01:30:00</dd></dl>
</div>
<div class="actor"><a>Actress One</a></div>
<img src="https://example.com/cover.jpg" />
</body>
</html>`

	callCount := 0
	client := resty.New()
	httpClient := client.GetClient()
	httpClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		callCount++
		body := searchHTML
		if callCount > 1 {
			body = detailHTML
		}
		return htmlResponse(req, 200, body), nil
	})

	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     "https://www.tokyo-hot.com",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}

	result, err := scraper.Search(context.Background(), "KB-123")
	require.NoError(t, err)
	require.NotNil(t, result)
}
