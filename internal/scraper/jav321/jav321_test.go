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

func TestExtractIDFromURL(t *testing.T) {
	s := &scraper{BaseScraper: scraperutil.BaseScraper{BaseURL: "https://jp.jav321.com"}}

	tests := []struct {
		name     string
		url      string
		expected string
		wantErr  bool
	}{
		{"standard", "https://jp.jav321.com/video/abc123", "ABC123", false},
		{"with trailing slash", "https://jp.jav321.com/video/ABC-123/", "ABC-123", false},
		{"invalid URL", "not-a-url", "", true},
		{"wrong path", "https://jp.jav321.com/search/ABC-123", "", true},
		{"search URL with sn query", "https://jp.jav321.com/search?sn=IPX-123", "IPX-123", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := s.ExtractIDFromURL(tt.url)
			if tt.wantErr {
				if err == nil {
					t.Errorf("ExtractIDFromURL(%q) expected error, got nil", tt.url)
				}
			} else {
				if err != nil {
					t.Errorf("ExtractIDFromURL(%q) unexpected error: %v", tt.url, err)
				}
				if got != tt.expected {
					t.Errorf("ExtractIDFromURL(%q) = %q, want %q", tt.url, got, tt.expected)
				}
			}
		})
	}
}

func testSettings(baseURL string) *models.ScraperSettings {
	return &models.ScraperSettings{
		Enabled:   true,
		RateLimit: 0,
		BaseURL:   baseURL,
	}
}

func TestParseDetailPage_FallbackDescriptionAndScreenshots(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<html><head>
<meta property="og:title" content="Fallback Title - JAV321">
<meta name="description" content="short">
<meta property="og:description" content="window.ads should be ignored because it looks like ad markup">
</head><body>
<b>ID</b> : XYZ-999<br>
<b>description</b> : This fallback description is long enough to pass validation.<br>
<b>actor</b> : Jane Doe | 花子<br>
<a href="/snapshot/a"></a>
<a href="/snapshot/b"></a>
</body></html>`))
	if err != nil {
		t.Fatalf("parse html: %v", err)
	}

	result := parseDetailPage(doc, "https://jp.jav321.com/video/xyz999", "XYZ-999")
	if result.Description != "This fallback description is long enough to pass validation." {
		t.Fatalf("Description = %q", result.Description)
	}
	if result.Title != "Fallback Title" {
		t.Fatalf("Title = %q, want Fallback Title", result.Title)
	}
	if len(result.ScreenshotURL) != 2 {
		t.Fatalf("ScreenshotURL len = %d, want 2", len(result.ScreenshotURL))
	}
	if result.ScreenshotURL[0] != "https://jp.jav321.com/snapshot/a" {
		t.Fatalf("unexpected screenshot URL: %q", result.ScreenshotURL[0])
	}
}

func TestScrapeURL_SearchURLReturnsNotFound(t *testing.T) {
	s := &scraper{BaseScraper: scraperutil.BaseScraper{BaseURL: "https://jp.jav321.com"}}
	_, err := s.ScrapeURL(context.Background(), "https://jp.jav321.com/search?sn=IPX-123")
	if err == nil {
		t.Fatalf("ScrapeURL with search URL expected error, got nil")
	}
	se, ok := models.AsScraperError(err)
	if !ok {
		t.Fatalf("expected ScraperError, got %T: %v", err, err)
	}
	if se.Kind != models.ScraperErrorKindNotFound {
		t.Errorf("expected NotFound kind, got %v", se.Kind)
	}
}

func TestParseHTMLActressInputBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name    string
		section string
		want    []models.ActressInfo
	}{
		{
			name:    "delimiter-only names do not create empty actresses",
			section: ` , / | ・ 、 `,
			want:    []models.ActressInfo{},
		},
		{
			name:    "overlong name does not discard a valid neighbor",
			section: `<a href="/actor/long">` + strings.Repeat("x", 81) + `</a> <a href="/actor/alice">Alice Smith</a>`,
			want:    []models.ActressInfo{{FirstName: "Alice", LastName: "Smith"}},
		},
		{
			name:    "blank and duplicate anchors preserve distinct names",
			section: `<a href="/actor/empty"> </a><a href="/actor/alice">Alice Smith</a><a href="/actor/alice-again">Alice Smith</a><a href="/actor/bob">Bob Jones</a>`,
			want:    []models.ActressInfo{{FirstName: "Alice", LastName: "Smith"}, {FirstName: "Bob", LastName: "Jones"}},
		},
		{
			name:    "duplicate plaintext names preserve distinct names",
			section: `Alice / Alice / Bob`,
			want:    []models.ActressInfo{{FirstName: "Alice"}, {FirstName: "Bob"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const sourceURL = "https://jp.jav321.com/video/abc00123"
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<html><head><title>Fixture title</title></head><body><b>品番</b>: ABC-123<br><b>出演者</b>: ` + tc.section + `<br></body></html>`))
			require.NoError(t, err)
			result := ParseHTML(doc, sourceURL)
			require.Equal(t, "ABC-123", result.ID)
			require.Equal(t, "Fixture title", result.Title)
			require.Equal(t, sourceURL, result.SourceURL)
			require.Equal(t, tc.want, result.Actresses)
		})
	}
}

func TestBatch6_ExtractIDAndStripTitleIDAndParentheses(t *testing.T) {
	assert.Equal(t, "T28-623", extractID("T28-623"))
	assert.Equal(t, "300MIUM-123", extractID("300MIUM-123"))
	assert.Equal(t, "IPX-535HD", extractID("IPX-535HD"))
	assert.Equal(t, "DV-818AI", extractID("DV-818AI"))
	assert.Equal(t, "T28-623", extractID("https://www2.jav321.com/video/t28-623"))
	assert.Equal(t, "", extractID("https://www2.jav321.com/"))

	assert.Equal(t, "H90 Busty Part1 S1", stripTrailingID("H90 Busty Part1 S1 T28-623"))
	assert.Equal(t, "H90 Busty Part1 S1", stripTrailingID("IPX-535HD H90 Busty Part1 S1"))
	assert.Equal(t, "H90 Busty Part1 S1", stripTitleID("H90 Busty Part1 S1 ipx535", "IPX535"))

	html := `<html><body>
		<div class="panel-heading"><h3>H90 Busty Part1 S1 T28-623</h3></div>
		<div><b>品番</b>: T28-623<br><b>出演者</b>: <a href="/star/1">桜もも（別名）</a><br></div>
	</body></html>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)

	res := ParseHTML(doc, "https://jp.jav321.com/video/t28623")
	assert.Equal(t, "T28-623", res.ID)
	assert.Equal(t, "H90 Busty Part1 S1", res.Title)
	require.Len(t, res.Actresses, 1)
	assert.Equal(t, "桜もも(別名)", res.Actresses[0].JapaneseName)

	noLabelDoc, err := goquery.NewDocumentFromReader(strings.NewReader(`<html><body>
		<div class="panel-heading"><h3>H90 Busty Part1 S1</h3></div>
	</body></html>`))
	require.NoError(t, err)
	fallbackRes := parseDetailPage(noLabelDoc, "https://jp.jav321.com/video/abc123", "ABC-123")
	assert.Equal(t, "ABC-123", fallbackRes.ID)
	assert.Equal(t, "H90 Busty Part1 S1", fallbackRes.Title)

	headingIDDoc, err := goquery.NewDocumentFromReader(strings.NewReader(`<html><body>
		<div class="panel-heading"><h3>H90 Busty Part1 S1 T28-623</h3></div>
	</body></html>`))
	require.NoError(t, err)
	headingIDRes := ParseHTML(headingIDDoc, "https://jp.jav321.com/video/t28623")
	assert.Equal(t, "T28-623", headingIDRes.ID)

	titleOnlyDoc, err := goquery.NewDocumentFromReader(strings.NewReader(`<html><head><title>H90 Busty Part1 S1 ABC-999 - JAV321</title></head><body></body></html>`))
	require.NoError(t, err)
	titleOnlyRes := ParseHTML(titleOnlyDoc, "https://jp.jav321.com/video/abc999")
	assert.Equal(t, "ABC-999", titleOnlyRes.ID)
}

func TestExtractLabeledAnchorValueDeep2(t *testing.T) {
	html := `<b>メーカー</b>: <a href="/maker/1">Maker Name</a><br>`
	assert.Equal(t, "Maker Name", extractLabeledAnchorValue(html, []string{"メーカー"}))
}

func TestExtractIDDeep2_Formats(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"ABC-123", "ABC-123"},
		{"ABC123", "ABC123"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.expected, extractID(tt.input), "input=%q", tt.input)
	}
	// abc_123 doesn't match the ID regex (requires - or no separator, not _)
	assert.Equal(t, "", extractID("abc_123"))
	assert.Equal(t, "", extractID("invalid"))
	assert.Equal(t, "", extractID(""))
}

func TestExtractGenresDeep2(t *testing.T) {
	html := `<a href="/genre/1">Genre1</a><a href="/genre/2">Genre2</a><a href="/genre/1">Genre1</a>`
	doc, _ := goquery.NewDocumentFromReader(strings.NewReader(html))

	genres := extractGenres(doc)
	assert.Equal(t, []string{"Genre1", "Genre2"}, genres)
}

func TestExtractCoverURLDeep2_OGImage(t *testing.T) {
	html := `<html><head><meta property="og:image" content="https://example.com/cover.jpg"></head></html>`
	doc, _ := goquery.NewDocumentFromReader(strings.NewReader(html))

	url := extractCoverURL(doc, "https://jp.jav321.com")
	assert.Equal(t, "https://example.com/cover.jpg", url)
}

func mustDoc(t *testing.T, html string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)
	return doc
}

func TestParseHTML_ExtractsReleaseDate(t *testing.T) {
	html := `<html><body>
		<div class="panel-heading"><h3>Title</h3></div>
		<b>発売日</b> : 2023-01-15<br>
		</body></html>`
	doc := mustDoc(t, html)
	result := ParseHTML(doc, "https://jav321.com/movie/abp-420")
	assert.NotNil(t, result.ReleaseDate)
}

func TestParseHTML_ExtractsRuntime(t *testing.T) {
	html := `<html><body>
		<div class="panel-heading"><h3>Title</h3></div>
		<b>収録時間</b> : 120分<br>
		</body></html>`
	doc := mustDoc(t, html)
	result := ParseHTML(doc, "https://jav321.com/movie/abp-420")
	assert.Equal(t, 120, result.Runtime)
}

// TestSearchV2_Success tests Search with mock transport
func TestSearchV2_Success(t *testing.T) {
	detailHTML := `
<!DOCTYPE html>
<html>
<body>
<div class="col-md-12">
<h3>IPX-456 テスト映画</h3>
<table>
<tr><td>品番：</td><td>IPX-456</td></tr>
<tr><td>配信開始日：</td><td>2024-03-15</td></tr>
<tr><td>収録時間：</td><td>90分</td></tr>
<tr><td>メーカー：</td><td><a>TestMaker</a></td></tr>
</table>
</div>
</body>
</html>
`
	searchResultHTML := `
<!DOCTYPE html>
<html>
<body>
<a href="/video/IPX-456">IPX-456 テスト映画</a>
</body>
</html>
`

	client := resty.New()
	client.SetTransport(newStaticHTMLTransport(map[string]string{
		"/search":        searchResultHTML,
		"/video/IPX-456": detailHTML,
	}))

	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     "https://jp.jav321.com",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}

	result, err := scraper.Search(context.Background(), "IPX-456")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "IPX-456", result.ID)
}

func TestMiss2_ScrapeURL_UnhandledURL(t *testing.T) {
	s := newScraper(testSettings("https://jp.jav321.com"), nil, models.FlareSolverrConfig{})
	_, err := s.ScrapeURL(context.Background(), "https://example.com/test")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not handled")
}

// --- ScrapeURL: various statuses tested via Search instead ---
// (CanHandleURL checks hostname, so httptest server URLs won't pass)

func TestMiss2_GetURLCtx_EmptyID(t *testing.T) {
	s := newScraper(testSettings("https://jp.jav321.com"), nil, models.FlareSolverrConfig{})
	_, err := s.GetURL(context.Background(), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot be empty")
}

func TestMiss2_ResolveDownloadProxyForHost(t *testing.T) {
	s := newScraper(testSettings("https://jp.jav321.com"), nil, models.FlareSolverrConfig{})

	dp, sp, ok := s.ResolveDownloadProxyForHost("jav321.com")
	assert.True(t, ok)
	dp, sp, ok = s.ResolveDownloadProxyForHost("")
	assert.False(t, ok)
	dp, sp, ok = s.ResolveDownloadProxyForHost("example.com")
	assert.False(t, ok)
	_ = dp
	_ = sp
}

func TestGetURL_MissTest_SearchNon200(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	settings := testSettings(server.URL)
	s := newScraper(settings, nil, models.FlareSolverrConfig{})
	_, err := s.GetURL(context.Background(), "ABC-123")
	require.Error(t, err)
}

func TestSearch_MissTest_Disabled(t *testing.T) {
	settings := testSettings("https://jp.jav321.com")
	settings.Enabled = false
	s := newScraper(settings, nil, models.FlareSolverrConfig{})
	_, err := s.Search(context.Background(), "ABC-123")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disabled")
}

func TestExtractIDFromURL_MissTest_InvalidURL(t *testing.T) {
	settings := testSettings("https://jp.jav321.com")
	s := newScraper(settings, nil, models.FlareSolverrConfig{})
	_, err := s.ExtractIDFromURL("://bad-url")
	require.Error(t, err)
}

func TestOfflineDetailSearchPropagatesFetchFailure(t *testing.T) {
	for _, status := range []int{0, 502} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			calls := 0
			s := &scraper{
				BaseScraper: scraperutil.BaseScraper{
					Enabled:     true,
					BaseURL:     "https://www.jav321.com",
					RateLimiter: ratelimit.NewLimiter(0),
					Client: resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
						calls++
						if status == 0 {
							return nil, io.ErrUnexpectedEOF
						}
						return &http.Response{StatusCode: status, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(""))}, nil
					})),
				},
			}
			result, err := s.Search(context.Background(), "https://www.jav321.com/video/ABC-123")
			require.Nil(t, result)
			require.Error(t, err)
			require.Equal(t, 1, calls)
			if status == 0 {
				require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			} else {
				classified, ok := models.AsScraperError(err)
				require.True(t, ok)
				require.Equal(t, models.ScraperErrorKindUnavailable, classified.Kind)
				require.Equal(t, http.StatusBadGateway, classified.StatusCode)
			}
		})
	}
}
func TestOfflineSearchCandidateFallbacks(t *testing.T) {
	for _, tc := range []struct{ name, html, want string }{
		{"one unmatched link is another title", `<div><a href="/video/opaque">title without ID</a></div>`, ""},
		{"multiple unmatched links", `<div><a href="/video/one">one</a><a href="/video/two">two</a></div>`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s := &scraper{
				BaseScraper: scraperutil.BaseScraper{
					BaseURL:     "https://www.jav321.com",
					RateLimiter: ratelimit.NewLimiter(0),
					Client: resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
						calls++
						require.Equal(t, http.MethodPost, req.Method)
						require.Equal(t, "/search", req.URL.Path)
						require.NoError(t, req.ParseForm())
						require.Equal(t, "ABC-123", req.Form.Get("sn"))
						return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(tc.html))}, nil
					})),
				},
			}
			found, err := s.GetURL(context.Background(), "ABC-123")
			require.Equal(t, tc.want, found)
			require.Equal(t, 1, calls)
			if tc.want == "" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := &scraper{BaseScraper: scraperutil.BaseScraper{RateLimiter: ratelimit.NewLimiter(time.Hour)}}
	found, err := s.GetURL(ctx, "ABC-123")
	require.Empty(t, found)
	require.ErrorIs(t, err, context.Canceled)
}

func TestOfflineScreenshotsIgnoreBlankAndDuplicateImages(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<a href="/snapshot/1"><img src=" "></a><a href="/snapshot/2"><img src="/one.jpg"></a><a href="/snapshot/3"><img src="/one.jpg"></a>`))
	require.NoError(t, err)
	require.Equal(t, []string{"https://www.jav321.com/one.jpg"}, extractScreenshotURLs(doc, "https://www.jav321.com"))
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
				result, err = s.Search(context.Background(), "https://www.jav321.com/video/ABC-123")
			} else {
				result, err = s.ScrapeURL(context.Background(), "https://www.jav321.com/video/ABC-123")
			}
			require.Nil(t, result)
			require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
			require.Equal(t, 1, calls)
		})
	}
}

func TestOfflineNestingLimitJav321Search(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	calls := 0
	s.Client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(strings.Repeat("<dl>", 511)))}, nil
	}))
	target, err := s.GetURL(context.Background(), "ABC-123")
	require.Empty(t, target)
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	require.Equal(t, 1, calls)
}

func TestPreferPrefixedVideoPathID(t *testing.T) {
	tests := []struct {
		name      string
		sourceURL string
		pageID    string
		want      string
	}{
		{"empty page ID", "https://www.jav321.com/video/261ara-193", "", ""},
		{"already prefixed page ID", "https://www.jav321.com/video/261ara-193", "261ARA-193", "261ARA-193"},
		{"invalid source URL", "://bad", "ARA-193", "ARA-193"},
		{"non video path", "https://www.jav321.com/other/261ara-193", "ARA-193", "ARA-193"},
		{"compact DMM path without hyphen", "https://jp.jav321.com/video/118abf00342", "ABF-342", "ABF-342"},
		{"hyphenated path without numeric prefix", "https://jp.jav321.com/video/ara-193", "ARA-193", "ARA-193"},
		{"conflicting page ID", "https://www.jav321.com/video/261ara-193", "OTHER-999", "OTHER-999"},
		{"suffix differs", "https://www.jav321.com/video/261ara-193", "ARA-193Z", "ARA-193Z"},
		{"preserves studio prefix from URL path", "https://www.jav321.com/video/261ara-193", "ARA-193", "261ARA-193"},
		{"preserves studio prefix with trailing slash", "https://en.jav321.com/video/261ara-308/", "ARA-308", "261ARA-308"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, preferPrefixedVideoPathID(tc.sourceURL, tc.pageID))
		})
	}
}

func TestScrapeURL_PreservesPrefixedVideoPathID(t *testing.T) {
	const raw = "https://www.jav321.com/video/261ara-193"
	client := resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body := `<html><body><div class="panel-heading"><h3>Riri-chan ara-193</h3></div><b>品番</b>: ara-193<br></body></html>`
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/html; charset=UTF-8"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	}))
	s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: client, RateLimiter: ratelimit.NewLimiter(0)}}

	got, err := s.ScrapeURL(context.Background(), raw)
	require.NoError(t, err)
	assert.Equal(t, "261ARA-193", got.ID)
	assert.Equal(t, "261ARA-193", got.ContentID)
	assert.Equal(t, "Riri-chan", got.Title)
}

func TestSearch_RejectsRedirectForBareNumber(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search" {
			http.Redirect(w, r, server.URL+"/video/adn00823", http.StatusFound)
			return
		}
		_, _ = fmt.Fprint(w, `<html><body><h3>Other title</h3><b>品番</b>: ADN-823<br></body></html>`)
	}))
	defer server.Close()
	s := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: server.URL}, nil, models.FlareSolverrConfig{})

	result, err := s.Search(context.Background(), "82")

	require.Nil(t, result)
	se, ok := models.AsScraperError(err)
	require.True(t, ok, "error %v", err)
	assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
}

// The redirect path names the requested title, but the detail page itself
// reports another one; the page's own ID decides.
func TestSearch_RejectsDetailPageForAnotherTitle(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search" {
			http.Redirect(w, r, server.URL+"/video/bf00342", http.StatusFound)
			return
		}
		_, _ = fmt.Fprint(w, `<html><body><h3>Other title</h3><b>品番</b>: ABF-342<br></body></html>`)
	}))
	defer server.Close()
	s := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: server.URL}, nil, models.FlareSolverrConfig{})

	result, err := s.Search(context.Background(), "BF-342")

	require.Nil(t, result)
	se, ok := models.AsScraperError(err)
	require.True(t, ok, "error %v", err)
	assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
	assert.Contains(t, se.Message, "Jav321 page is ABF-342")
}

func TestScraper_Name_Uncovered(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	assert.Equal(t, "jav321", s.Name())
}
