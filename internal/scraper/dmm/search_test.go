package dmm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestParseHTMLActressDisabled tests that actress scraping respects the configuration.
func TestParseHTMLActressDisabled(t *testing.T) {
	htmlContent, err := os.ReadFile(filepath.Join("testdata", "dmm_search_success.html.golden"))
	require.NoError(t, err)

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(htmlContent)))
	require.NoError(t, err)

	settings := models.ScraperSettings{
		Enabled: true,
	}
	scraper := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{}, createTestDMMOptions(false, false))

	stubDMMMetadataRequests(t, scraper)
	result, err := scraper.parseHTML(context.Background(), doc, "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=abc00123/")
	require.NoError(t, err)
	require.NotNil(t, result)

	// Actresses should be nil or empty when scrapeActress is false
	if result.Actresses != nil {
		assert.Len(t, result.Actresses, 0, "Actresses should be empty when scraping is disabled")
	}
}

// TestParseHTMLMultipleActresses tests extraction of multiple actresses.
func TestParseHTMLMultipleActresses(t *testing.T) {
	htmlContent, err := os.ReadFile(filepath.Join("testdata", "dmm_search_multi_actress.html.golden"))
	require.NoError(t, err)

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(htmlContent)))
	require.NoError(t, err)

	settings := models.ScraperSettings{
		Enabled:       true,
		ScrapeActress: ptrBool(true),
	}
	scraper := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{}, createTestDMMOptions(true, false))

	stubDMMMetadataRequests(t, scraper)
	result, err := scraper.parseHTML(context.Background(), doc, "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=ghi00789/")
	require.NoError(t, err)
	require.NotNil(t, result)

	require.NotNil(t, result.Actresses)
	assert.Len(t, result.Actresses, 7, "Should extract all 7 actresses from multi-actress movie")

	// Verify actress names are unique (no duplicates)
	seen := make(map[string]bool)
	for _, actress := range result.Actresses {
		assert.NotEmpty(t, actress.FirstName)
		assert.False(t, seen[actress.FirstName], "Actress names should be unique")
		seen[actress.FirstName] = true
	}
}

func TestScrapeURL_Miss2_StatusGeneric(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer server.Close()

	client := resty.New()
	client.SetTransport(&dmmTestTransport{server: server})

	s := &scraper{
		enabled:     true,
		rateLimiter: ratelimit.NewLimiter(0),
		client:      client,
		settings:    models.ScraperSettings{Enabled: true},
	}

	_, err := s.ScrapeURL(context.Background(), "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=test001/")
	require.Error(t, err)
}

// --- Search: non-200 status returns error ---

// --- tryDirectURLs: all direct URLs return non-200/non-302 ---

type dmmTestError struct {
	msg string
}

func (e *dmmTestError) Error() string {
	return e.msg
}

func TestSearch_Miss4_NonBrowserRateLimiterFails(t *testing.T) {
	repo := newDMMTestRepo(t)
	require.NoError(t, repo.Create(context.TODO(), &models.ContentIDMapping{
		SearchID:  "RLNF-001",
		ContentID: "rlnf00001",
		Source:    "dmm",
	}))

	searchHTML := `<html><body><a href="/digital/videoa/-/detail/=/cid=rlnf00001/">RLNF-001</a></body></html>`

	transport := &dmmSearchSuccessRoundTripper{
		responses: map[string]struct {
			status int
			body   string
		}{
			searchURLFor("rlnf00001"): {status: http.StatusOK, body: searchHTML},
			searchURLFor("rlnf-001"):  {status: http.StatusOK, body: searchHTML},
			searchURLFor("rlnf001"):   {status: http.StatusOK, body: searchHTML},
		},
	}

	settings := models.ScraperSettings{Enabled: true}
	scraper := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{},
		dmmOptions{ScrapeActress: false, Browser: models.BrowserConfig{Enabled: false, Timeout: 30}, ContentIDRepo: repo})
	scraper.client.SetTransport(transport)

	// Cancel context so rate limiter wait fails in the else branch of Search
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := scraper.Search(ctx, "RLNF-001")
	require.Error(t, err)
}

// --- Search: non-200 status from detail page (else branch) ---

func TestScrapeURL_Miss4_BrowserModeVideoDMM(t *testing.T) {
	s := &scraper{
		enabled:       true,
		rateLimiter:   ratelimit.NewLimiter(0),
		client:        resty.New(),
		settings:      models.ScraperSettings{Enabled: true},
		useBrowser:    true,
		browserConfig: models.BrowserConfig{Enabled: true, Timeout: 1},
	}

	stubDMMBrowser(t, s, "https://video.dmm.co.jp/av/content/?id=test001/", "", errors.New("fixture browser failed"))
	_, err := s.ScrapeURL(context.Background(), "https://video.dmm.co.jp/av/content/?id=test001/")
	require.Error(t, err)
}

// --- ScrapeURL: 429 status returns rate-limited error ---

// --- ScrapeURL: other non-200 status (e.g., 302) ---

func TestGetURLCtx_Miss4_SearchRequestFails(t *testing.T) {
	repo := newDMMTestRepo(t)
	require.NoError(t, repo.Create(context.TODO(), &models.ContentIDMapping{
		SearchID:  "SRF-001",
		ContentID: "srf00001",
		Source:    "dmm",
	}))

	client := resty.New()
	client.SetTransport(newErrorTransport(&dmmTestError{msg: "connection refused"}))

	settings := models.ScraperSettings{Enabled: true}
	scraper := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{},
		dmmOptions{ScrapeActress: false, Browser: models.BrowserConfig{Enabled: false, Timeout: 30}, ContentIDRepo: repo})
	scraper.client.SetTransport(newErrorTransport(&dmmTestError{msg: "connection refused"}))

	_, err := scraper.GetURL(context.Background(), "SRF-001")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "connection refused")
}

// --- Search: failed to parse HTML from browser mode ---
// Already covered by TestSearch_Miss4_BrowserMode_VideoDMM above.

// --- ScrapeURL: non-DMM URL returns not found ---

func TestMiss5_CanHandleURL(t *testing.T) {
	s := &scraper{settings: models.ScraperSettings{Enabled: true}}
	assert.True(t, s.CanHandleURL("https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=test001/"))
	assert.True(t, s.CanHandleURL("https://video.dmm.co.jp/av/content/?id=test001"))
	assert.True(t, s.CanHandleURL("https://www.dmm.com/digital/videoa/-/detail/=/cid=test001/"))
	assert.False(t, s.CanHandleURL("https://pics.dmm.co.jp/images/test.jpg"))
	assert.False(t, s.CanHandleURL("https://awsimgsrc.dmm.co.jp/images/test.jpg"))
	assert.False(t, s.CanHandleURL("https://example.com/test"))
	assert.False(t, s.CanHandleURL("://bad-url"))
}

func TestMiss5_ExtractIDFromURL(t *testing.T) {
	s := &scraper{settings: models.ScraperSettings{Enabled: true}}

	id, err := s.ExtractIDFromURL("https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=ipx00535/")
	require.NoError(t, err)
	assert.Equal(t, "ipx00535", id)

	id, err = s.ExtractIDFromURL("https://video.dmm.co.jp/av/content/?id=ipx00535")
	require.NoError(t, err)
	assert.Equal(t, "ipx00535", id)

	_, err = s.ExtractIDFromURL("https://example.com/no-cid-here")
	require.Error(t, err)
}

func TestMiss5_ResolveDownloadProxyForHost(t *testing.T) {
	s := &scraper{settings: models.ScraperSettings{Enabled: true}}

	dp, sp, ok := s.ResolveDownloadProxyForHost("dmm.co.jp")
	assert.True(t, ok)
	dp, sp, ok = s.ResolveDownloadProxyForHost("pics.dmm.co.jp")
	assert.True(t, ok)
	dp, sp, ok = s.ResolveDownloadProxyForHost("dmm.com")
	assert.True(t, ok)
	dp, sp, ok = s.ResolveDownloadProxyForHost("libredmm.com")
	assert.False(t, ok)
	dp, sp, ok = s.ResolveDownloadProxyForHost("")
	assert.False(t, ok)
	dp, sp, ok = s.ResolveDownloadProxyForHost("example.com")
	assert.False(t, ok)
	_ = dp
	_ = sp
}

func TestMiss5_ExtractBackgroundImageURL(t *testing.T) {
	assert.Equal(t, "https://pics.dmm.co.jp/test.jpg", extractBackgroundImageURL(`background-image: url("https://pics.dmm.co.jp/test.jpg");`))
	assert.Equal(t, "//pics.dmm.co.jp/test.jpg", extractBackgroundImageURL(`background-image: url(//pics.dmm.co.jp/test.jpg);`))
	assert.Equal(t, "", extractBackgroundImageURL("no background-image here"))
	assert.Equal(t, "", extractBackgroundImageURL(""))
}

func TestMiss5_HiraganaToRomaji_Combined(t *testing.T) {
	assert.Equal(t, "kya", hiraganaToRomaji("きゃ"))
	assert.Equal(t, "syu", hiraganaToRomaji("しゅ"))
	assert.Equal(t, "tyo", hiraganaToRomaji("ちょ"))
	assert.Equal(t, "nyu", hiraganaToRomaji("にゅ"))
	assert.Equal(t, "hyo", hiraganaToRomaji("ひょ"))
	assert.Equal(t, "mya", hiraganaToRomaji("みゃ"))
	assert.Equal(t, "ryu", hiraganaToRomaji("りゅ"))
}

func TestMiss5_HiraganaToRomaji_Gemination(t *testing.T) {
	assert.Equal(t, "tte", hiraganaToRomaji("って"))
}

// --- parseHTML: new site (video.dmm.co.jp) minimal ---
// Skipped: parseHTML with isNewSite requires full JSON-LD and client setup
// which causes nil pointer issues in minimal test fixtures.

func TestMiss5_ExtractDirector(t *testing.T) {
	html := `<html><body><a href="?director=123">Director Name</a></body></html>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)

	s := &scraper{settings: models.ScraperSettings{Enabled: true}}
	dir := s.extractDirector(doc)
	assert.NotEmpty(t, dir)
}

func TestMiss6_ScrapeURL_Status404(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
	}))
	defer server.Close()

	client := resty.New()
	client.SetTransport(&dmmTestTransport{server: server})

	s := &scraper{
		client:      client,
		enabled:     true,
		rateLimiter: ratelimit.NewLimiter(0),
		settings:    models.ScraperSettings{Enabled: true},
	}

	_, err := s.ScrapeURL(context.Background(), "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=ipx00535/")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestMiss6_ScrapeURL_Status429(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(429)
	}))
	defer server.Close()

	client := resty.New()
	client.SetTransport(&dmmTestTransport{server: server})

	s := &scraper{
		client:      client,
		enabled:     true,
		rateLimiter: ratelimit.NewLimiter(0),
		settings:    models.ScraperSettings{Enabled: true},
	}

	_, err := s.ScrapeURL(context.Background(), "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=ipx00535/")
	require.Error(t, err)
}

func TestMiss6_ScrapeURL_Status451(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(451)
	}))
	defer server.Close()

	client := resty.New()
	client.SetTransport(&dmmTestTransport{server: server})

	s := &scraper{
		client:      client,
		enabled:     true,
		rateLimiter: ratelimit.NewLimiter(0),
		settings:    models.ScraperSettings{Enabled: true},
	}

	_, err := s.ScrapeURL(context.Background(), "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=ipx00535/")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "geo-restriction")
}

func TestMiss6_ScrapeURL_StatusOther(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(302)
	}))
	defer server.Close()

	client := resty.New()
	client.SetTransport(&dmmTestTransport{server: server})

	s := &scraper{
		client:      client,
		enabled:     true,
		rateLimiter: ratelimit.NewLimiter(0),
		settings:    models.ScraperSettings{Enabled: true},
	}

	_, err := s.ScrapeURL(context.Background(), "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=ipx00535/")
	require.Error(t, err)
}

func TestMiss7_UrlPriority_AllTypes(t *testing.T) {
	tests := []struct {
		url      string
		expected int
	}{
		{"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=abc123/", 350},
		{"https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=abc123/", 300},
		{"https://www.dmm.co.jp/digital/videoc/-/detail/=/cid=abc123/", 300},
		{"https://video.dmm.co.jp/amateur/content/abc123/", 250},
		{"https://video.dmm.co.jp/av/content/?id=abc123", 200},
		{"https://www.dmm.co.jp/monthly/premium/-/detail/=/cid=abc123/", 150},
		{"https://www.dmm.co.jp/monthly/standard/-/detail/=/cid=abc123/", 100},
		{"https://www.dmm.co.jp/rental/ppr/-/detail/=/cid=abc123/", 0},
		{"https://www.dmm.co.jp/unknown/path/", 0},
	}

	for _, tc := range tests {
		assert.Equal(t, tc.expected, urlPriority(tc.url), "urlPriority(%s)", tc.url)
	}
}

// --- Search: non-browser mode with successful fetch and parse ---

func TestGetURLCtx_CancelledContext(t *testing.T) {
	repo := newDMMTestRepo(t)
	require.NoError(t, repo.Create(context.TODO(), &models.ContentIDMapping{
		SearchID:  "IPX-535",
		ContentID: "ipx00535",
		Source:    "dmm",
	}))

	settings := models.ScraperSettings{Enabled: true}
	scraper := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{},
		dmmOptions{ScrapeActress: false, Browser: models.BrowserConfig{Enabled: false, Timeout: 30}, ContentIDRepo: repo})

	stubDMMCanceledRequest(t, scraper, "https://www.dmm.co.jp/search/=/searchstr=ipx535/")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := scraper.GetURL(ctx, "IPX-535")
	require.ErrorContains(t, err, context.Canceled.Error())
}

func TestGetURLCtx_AllSearchQueriesFail(t *testing.T) {
	repo := newDMMTestRepo(t)
	require.NoError(t, repo.Create(context.TODO(), &models.ContentIDMapping{
		SearchID:  "SSIS-100",
		ContentID: "ssis00100",
		Source:    "dmm",
	}))

	transport := &dmmSearchSuccessRoundTripper{
		responses: map[string]struct {
			status int
			body   string
		}{
			searchURLFor("ssis100"):    {status: http.StatusInternalServerError, body: "error"},
			searchURLFor("ssis-100"):   {status: http.StatusInternalServerError, body: "error"},
			searchURLFor("ssis00100"):  {status: http.StatusInternalServerError, body: "error"},
			digitalURLFor("ssis00100"): {status: http.StatusOK, body: "<html><body>ok</body></html>"},
		},
	}

	settings := models.ScraperSettings{Enabled: true}
	scraper := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{},
		dmmOptions{ScrapeActress: false, Browser: models.BrowserConfig{Enabled: false, Timeout: 30}, ContentIDRepo: repo})
	scraper.client.SetTransport(transport)

	_, err := scraper.GetURL(context.Background(), "SSIS-100")
	require.Error(t, err)
	se, ok := models.AsScraperError(err)
	require.True(t, ok)
	assert.Equal(t, http.StatusInternalServerError, se.StatusCode)
}

// --- getURLCtx: search returns low-priority candidates, supplements with direct URLs ---

// --- Search: success via non-browser path ---

// Search: browser-mode fetch failure for a video.dmm.co.jp product page.
// The cached markerless mapping skips resolution, the URL finder falls back
// to direct URLs, and only the video.dmm.co.jp amateur page answers — so
// Search must fetch it through the browser and surface the hook's failure
// instead of falling back to the HTTP client.
func TestSearch_BrowserFetchErrorVideoDMM(t *testing.T) {
	s, _ := newRemasterTestScraper(t)
	s.useBrowser = true
	s.browserFetch = func(ctx context.Context, url string) (pageSnapshot, error) {
		return pageSnapshot{}, errors.New("no local chrome")
	}
	s.cacheContentID(context.Background(), "ABF-030", "118abf030")
	s.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
		if strings.Contains(u, "video.dmm.co.jp/amateur/content/") {
			return 200, `<html><body><h1 id="title" class="item">Amateur</h1></body></html>`
		}
		return 404, ""
	}})

	_, err := s.Search(context.Background(), "ABF-030")
	require.Error(t, err, "the browser fetch failure must surface")
	assert.Contains(t, err.Error(), "browser fetch failed")
}

// Search: HTTP fetch failure for the selected product page. The URL finder
// finds the candidate from the search results, but the product-page GET
// fails at the transport level — Search must surface the fetch error.
func TestSearch_ProductPageFetchError(t *testing.T) {
	s, _ := newRemasterTestScraper(t)
	s.cacheContentID(context.Background(), "HTTP-001", "http00001")
	s.client.SetTransport(&detailFetchErrorRoundTripper{
		searchHTML: `<html><body><a href="/digital/videoa/-/detail/=/cid=http00001/">HTTP-001</a></body></html>`,
	})

	_, err := s.Search(context.Background(), "HTTP-001")
	require.Error(t, err, "the product-page fetch failure must surface")
	assert.Contains(t, err.Error(), "failed to fetch data from DMM")
}

// detailFetchErrorRoundTripper serves search pages but fails every
// product-page fetch, pinning Search's HTTP-fetch error return.
type detailFetchErrorRoundTripper struct{ searchHTML string }

func (rt *detailFetchErrorRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.Contains(req.URL.String(), "/detail/=") {
		return nil, errors.New("connection reset")
	}
	header := make(http.Header)
	header.Set("Content-Type", "text/html")
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(rt.searchHTML)),
		Request:    req,
	}, nil
}

// --- extractCandidateURLs: non-http URL skipped ---

func TestExtractCandidateURLs_NonHTTPURLSkipped(t *testing.T) {
	html := `<html><body>
		<a href="javascript:void(0)">JS Link</a>
		<a href="mailto:test@example.com">Email Link</a>
	</body></html>`

	doc, err := goqueryDoc(html)
	require.NoError(t, err)

	s := &scraper{
		enabled:    true,
		useBrowser: false,
		settings:   models.ScraperSettings{Enabled: true},
	}

	candidates := s.extractCandidateURLs(doc, "test001")
	assert.Empty(t, candidates)
}

func goqueryDoc(html string) (*goquery.Document, error) {
	return goquery.NewDocumentFromReader(strings.NewReader(html))
}

func docFromHTMLDMM(t *testing.T, raw string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("goquery.NewDocumentFromReader() error = %v", err)
	}
	return doc
}

func newTestDMMScraper(t *testing.T) *scraper {
	t.Helper()
	s := &scraper{
		enabled:     true,
		rateLimiter: ratelimit.NewLimiter(0),
		client:      resty.New(),
		settings:    models.ScraperSettings{Enabled: true},
	}
	stubDMMMetadataRequests(t, s)
	return s
}

type dmmTestTransport struct {
	server *httptest.Server
}

func (rt *dmmTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	proxyReq := req.Clone(req.Context())
	proxyReq.URL.Scheme = "http"
	proxyReq.URL.Host = rt.server.Listener.Addr().String()
	resp, err := http.DefaultTransport.RoundTrip(proxyReq)
	if resp != nil {
		resp.Request = req
	}
	return resp, err
}

func TestSearchUnprovenT28PrefixKeepsPageBoundary(t *testing.T) {
	for _, cid := range []string{"55t28123h", "n_600t28123h", "55t28123ai", "n_600t28123ai"} {
		tID, t28ID := "T-28123H", "T28-123H"
		if strings.HasSuffix(cid, "ai") {
			tID, t28ID = "T-28999AI", "T28-456AI"
		}
		for _, page := range []struct{ display, wantID string }{
			{tID, tID}, {t28ID, t28ID}, {"", ""}, {"unknown", ""},
		} {
			t.Run(cid+"/"+page.display, func(t *testing.T) {
				result, err := searchT28Fixture(t, cid, cid, page.display)
				require.NoError(t, err)
				require.NotNil(t, result)
				assert.Equal(t, cid, result.ContentID)
				assert.Equal(t, page.wantID, result.ID)
			})
		}
	}
}

func searchT28Fixture(t *testing.T, query, cid, display string) (*models.ScraperResult, error) {
	t.Helper()
	s, repo := newRemasterTestScraper(t)
	require.NoError(t, repo.Create(context.Background(), &models.ContentIDMapping{
		SearchID: query, ContentID: cid, Source: s.Name(),
	}))
	s.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
		if strings.Contains(u, "/search/=") {
			return 200, `<a href="/mono/dvd/-/detail/=/cid=` + cid + `/">candidate</a>`
		}
		if strings.Contains(u, "cid="+cid+"/") {
			return 200, `<html><body><h1 id='title' class='item'>Fixture product</h1><table><tr><td>品番：</td><td>` + display + `</td></tr></table></body></html>`
		}
		return 404, ""
	}})
	return s.Search(context.Background(), query)
}
