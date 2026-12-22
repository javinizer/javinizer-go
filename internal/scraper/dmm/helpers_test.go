package dmm

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

var (
	testGlobalProxy        = &models.ProxyConfig{}
	testGlobalFlareSolverr = models.FlareSolverrConfig{}
)

const (
	redirectedShellHTML   = `<!doctype html><html><head><title>FANZA</title><script type="module" src="/assets/app.js"></script></head><body><div id="root"></div><script>window.app={}</script></body></html>`
	redirectedProductHTML = `<html><body><script type="application/ld+json">{"@type":"Product","name":"Verified product"}</script><section data-e2eid="actress-information"><a href="/av/list/?actress=123"><img src="https://pics.dmm.co.jp/mono/actjpgs/fixture.jpg">Fixture Actress</a></section><video><source src="https://media.example/fixture.mp4"></video></body></html>`
)

func ptrBool(b bool) *bool { return &b }

func createTestSettings(enabled bool, _ map[string]any) models.ScraperSettings {
	return models.ScraperSettings{Enabled: enabled}
}

func createTestDMMOptions(scrapeActress, useBrowser bool) dmmOptions {
	return dmmOptions{ScrapeActress: scrapeActress, Browser: models.BrowserConfig{Enabled: useBrowser, Timeout: 30}}
}

func dmmFixtureResponse(r *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

func newErrorTransport(err error) http.RoundTripper {
	return roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, err })
}

func newStatusTransport(status int) http.RoundTripper {
	return roundTripFunc(func(req *http.Request) (*http.Response, error) { return dmmFixtureResponse(req, status, ""), nil })
}

func boundaryDocument(t *testing.T, raw string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(raw))
	require.NoError(t, err)
	return doc
}

func searchURLFor(query string) string {
	return "https://www.dmm.co.jp/search/=/searchstr=" + query + "/"
}

func digitalURLFor(cid string) string {
	return "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=" + cid + "/"
}

func (s *scraper) tryDirectURLs(ctx context.Context, contentID string) []urlCandidate {
	candidates, _ := s.tryDirectURLsWithErr(ctx, contentID)
	return candidates
}

func fetchWithBrowser(parentCtx context.Context, targetURL string, timeout int, proxyProfile *models.ProxyProfile, envLookup func(string) string, fs afero.Fs) (string, error) {
	page, err := fetchWithBrowserConfig(parentCtx, targetURL, models.BrowserConfig{Timeout: timeout}, proxyProfile, envLookup, fs)
	return page.HTML, err
}

func newDMMTestRepo(t *testing.T) database.ContentIDMappingRepositoryInterface {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: config.LoggingConfig{Level: "error"}.Level})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return database.NewContentIDMappingRepository(db)
}

func stubDMMMetadataRequests(t *testing.T, s *scraper) {
	t.Helper()
	actressPage := regexp.MustCompile(`^/mono/dvd/-/list/=/article=actress/id=\d+/$`)
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		ok := (r.Method == http.MethodGet && r.URL.Host == "www.dmm.co.jp" && actressPage.MatchString(r.URL.Path)) ||
			(r.Method == http.MethodHead && r.URL.Host == "pics.dmm.co.jp" && strings.HasSuffix(r.URL.Path, ".jpg")) ||
			(r.Method == http.MethodGet && (r.URL.Host == "awsimgsrc.dmm.com" || r.URL.Host == "awsimgsrc.dmm.co.jp") && strings.HasSuffix(r.URL.Path, "ps.jpg"))
		if !ok {
			t.Errorf("unexpected metadata request: %s %s", r.Method, r.URL)
			return nil, fmt.Errorf("unexpected metadata request: %s %s", r.Method, r.URL)
		}
		return dmmFixtureResponse(r, http.StatusNotFound, ""), nil
	})
	s.client.SetTransport(rt)
	s.thumbnailClient = resty.New().SetTransport(rt).SetRedirectPolicy(resty.NoRedirectPolicy())
	s.mediaClient = resty.New().SetTransport(rt)
}

func newTestDMMScraper(t *testing.T) *scraper {
	t.Helper()
	s := &scraper{enabled: true, rateLimiter: ratelimit.NewLimiter(0), client: resty.New(), settings: models.ScraperSettings{Enabled: true}}
	stubDMMMetadataRequests(t, s)
	return s
}

func stubDMMBrowser(t *testing.T, s *scraper, wantURL, html string, wantErr error) {
	t.Helper()
	calls := 0
	s.browserFetch = func(ctx context.Context, url string) (pageSnapshot, error) {
		calls++
		assert.Equal(t, wantURL, url)
		assert.NoError(t, ctx.Err())
		return pageSnapshot{HTML: html, URL: url}, wantErr
	}
	t.Cleanup(func() { assert.Equal(t, 1, calls) })
}

func stubDMMCanceledRequest(t *testing.T, s *scraper, wantURL string) {
	t.Helper()
	calls := 0
	s.client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, wantURL, r.URL.String())
		if err := r.Context().Err(); err != nil {
			assert.ErrorIs(t, err, context.Canceled)
			return nil, err
		}
		t.Error("cancelled operation sent a request with a live context")
		return nil, fmt.Errorf("unexpected live request context")
	}))
	t.Cleanup(func() { assert.LessOrEqual(t, calls, 1) })
}

func newVideoSearchScraper(rt http.RoundTripper) *scraper {
	return &scraper{client: resty.New().SetTransport(rt), rateLimiter: ratelimit.NewLimiter(0), videoSearchLimiter: ratelimit.NewLimiter(0), settings: models.ScraperSettings{Enabled: true}}
}

func searchBody(contents ...string) string {
	return `{"data":{"legacySearchPPV":{"result":{"contents":[` + strings.Join(contents, ",") + `]}}}}`
}

func newRemasterTestScraper(t *testing.T) (*scraper, *database.ContentIDMappingRepository) {
	t.Helper()
	repo := newDMMTestRepo(t).(*database.ContentIDMappingRepository)
	settings := createTestSettings(true, nil)
	return newScraper(&settings, testGlobalProxy, testGlobalFlareSolverr, dmmOptions{Browser: models.BrowserConfig{Timeout: 30}, ContentIDRepo: repo}), repo
}

func newMappedDMM(t *testing.T, searchID, cid string) (*scraper, database.ContentIDMappingRepositoryInterface) {
	t.Helper()
	repo := newDMMTestRepo(t)
	require.NoError(t, repo.Create(context.Background(), &models.ContentIDMapping{SearchID: searchID, ContentID: cid, Source: "dmm"}))
	return newScraper(&models.ScraperSettings{Enabled: true}, &models.ProxyConfig{}, models.FlareSolverrConfig{}, dmmOptions{ContentIDRepo: repo}), repo
}

type remasterRoundTripper struct {
	serve   func(url string) (int, string)
	hits    []string
	detailN int
	searchN int
}

func (rt *remasterRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	u := req.URL.String()
	rt.hits = append(rt.hits, u)
	if strings.Contains(u, "/search/=") {
		rt.searchN++
	}
	if strings.Contains(u, "/detail/=") {
		rt.detailN++
	}
	status, body := rt.serve(u)
	resp := dmmFixtureResponse(req, status, body)
	resp.Header.Set("Content-Type", "text/html")
	return resp, nil
}

func newRemasterRT(t *testing.T, serve func(u string) (int, string)) (*scraper, *remasterRoundTripper) {
	t.Helper()
	s, _ := newRemasterTestScraper(t)
	rt := &remasterRoundTripper{serve: serve}
	s.client.SetTransport(rt)
	return s, rt
}

type dmmMockResp struct {
	status int
	body   string
}

type dmmSearchSuccessRoundTripper struct {
	responses map[string]dmmMockResp
	mu        sync.Mutex
	requested []string
}

func newDMMSearchRT(responses map[string]dmmMockResp) *dmmSearchSuccessRoundTripper {
	return &dmmSearchSuccessRoundTripper{responses: responses}
}

func (rt *dmmSearchSuccessRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	u := req.URL.String()
	rt.mu.Lock()
	rt.requested = append(rt.requested, u)
	rt.mu.Unlock()
	if resp, ok := rt.responses[u]; ok {
		return dmmFixtureResponse(req, resp.status, resp.body), nil
	}
	return dmmFixtureResponse(req, http.StatusNotFound, "<html><body>not found</body></html>"), nil
}

type dmmTestTransport struct{ server *httptest.Server }

func (rt *dmmTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	p := req.Clone(req.Context())
	p.URL.Scheme, p.URL.Host = "http", rt.server.Listener.Addr().String()
	resp, err := http.DefaultTransport.RoundTrip(p)
	if resp != nil {
		resp.Request = req
	}
	return resp, err
}

func TestExtractMP4AndRatingEdgeCases(t *testing.T) {
	for _, tc := range []struct{ in, sep, want string }{
		{"no url here", `"'`, ""}, {"https://example.com/no-stop-char.mp4", `"'`, ""},
		{`"https://example.com/not-video.jpg"`, `"`, ""}, {`"https:\/\/example.com\/sample.mp4"`, `"`, "https://example.com/sample.mp4"},
	} {
		assert.Equal(t, tc.want, extractMP4FromSnippet(tc.in, tc.sep))
	}
	doc := boundaryDocument(t, `<html><head><script type="application/ld+json">{"aggregateRating":{"ratingValue":"4.5","ratingCount":200}}</script></head></html>`)
	rating, votes := (&scraper{}).extractRatingNewSite(doc)
	assert.Equal(t, 0.0, rating)
	assert.Equal(t, 200, votes)
	res := &models.ScraperResult{}
	(&scraper{}).extractIdentifiers(res, doc, "https://www.dmm.co.jp/no-cid/", false)
	assert.Empty(t, res.ContentID)
}
