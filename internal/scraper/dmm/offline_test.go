package dmm

import (
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func dmmFixtureResponse(r *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

// Metadata-only fixtures deliberately omit remote posters and actress photos.
// Assert the expected probe shapes and return a real HTTP 404, never a network
// failure masquerading as a passing test. Tests of successful media use explicit
// per-URL fixtures instead.
func stubDMMMetadataRequests(t *testing.T, s *scraper) {
	t.Helper()
	actressPage := regexp.MustCompile(`^/mono/dvd/-/list/=/article=actress/id=\d+/$`)
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		allowed := r.Method == http.MethodGet && r.URL.Host == "www.dmm.co.jp" && actressPage.MatchString(r.URL.Path)
		allowed = allowed || r.Method == http.MethodHead && r.URL.Host == "pics.dmm.co.jp" && strings.HasSuffix(r.URL.Path, ".jpg")
		allowed = allowed || r.Method == http.MethodGet && (r.URL.Host == "awsimgsrc.dmm.com" || r.URL.Host == "awsimgsrc.dmm.co.jp") && strings.HasSuffix(r.URL.Path, "ps.jpg")
		if !allowed {
			t.Errorf("unexpected metadata request: %s %s", r.Method, r.URL)
			return nil, fmt.Errorf("unexpected metadata request: %s %s", r.Method, r.URL)
		}
		return dmmFixtureResponse(r, http.StatusNotFound, ""), nil
	})
	s.client.SetTransport(rt)
	s.thumbnailClient = resty.New().SetTransport(rt).SetRedirectPolicy(resty.NoRedirectPolicy())
	s.mediaClient = resty.New().SetTransport(rt)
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
	t.Cleanup(func() { assert.Equal(t, 1, calls, "browser fetch must be exercised exactly once") })
}

func TestFetchBrowserHTML_DefaultValidatesBeforeLaunch(t *testing.T) {
	s := &scraper{}
	_, err := s.fetchBrowserPage(context.Background(), "")
	assert.ErrorContains(t, err, "browser URL is required")
}

// A zero-delay limiter can return immediately before noticing cancellation.
// Preserve the request's cancelled context without reaching a real transport.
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
	t.Cleanup(func() {
		assert.LessOrEqual(t, calls, 1, "a cancelled request must not be retried")
	})
}

func boundaryDocument(t *testing.T, html string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)
	return doc
}

func TestOfflineLegacyTrailerBoundaries(t *testing.T) {
	for _, tc := range []struct{ name, onclick, want string }{
		{"https", `video_url: 'https://media.example/sample.mp4'`, "https://media.example/sample.mp4"},
		{"http", `video_url: 'http://media.example/sample.mp4'`, "http://media.example/sample.mp4"},
		{"escaped quote", `video_url: &quot;https://media.example/sample.mp4\&quot; trailing`, "https://media.example/sample.mp4"},
		{"no terminator", `video_url: https://media.example/sample.mp4`, "https://media.example/sample.mp4"},
		{"missing scheme", `video_url: sample.mp4`, ""},
		{"unrelated", `play('https://media.example/sample.mp4')`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := boundaryDocument(t, `<a class="fn-sampleVideoBtn"></a><a class="fn-sampleVideoBtn" onclick="`+html.EscapeString(tc.onclick)+`"></a><a class="fn-sampleVideoBtn"></a>`)
			require.Equal(t, tc.want, (&scraper{}).extractTrailerURL(doc, "https://www.dmm.co.jp/mono/dvd/"))
		})
	}
}

func TestOfflineStructuredMetadataFallbacks(t *testing.T) {
	doc := boundaryDocument(t, `<meta property="og:title" content="Fallback title"><table><tr><th>メーカー</th><td><a>Fallback maker</a></td></tr><tr><td>2024/02/29 120分</td></tr></table><script type="application/ld+json">{"aggregateRating":{"ratingValue":4,"ratingCount":7}}</script>`)
	s := &scraper{}
	result := &models.ScraperResult{}
	s.extractTextualMetadata(result, doc, true, nil)
	require.Equal(t, "Fallback title", result.Title)
	require.Equal(t, result.Title, result.OriginalTitle)
	require.Equal(t, "Fallback maker", result.Maker)
	s.extractStructuredData(context.Background(), result, doc, "https://video.dmm.co.jp/av/content/?id=abc001", true, nil)
	require.NotNil(t, result.ReleaseDate)
	require.Equal(t, "2024-02-29", result.ReleaseDate.Format("2006-01-02"))
	require.Equal(t, 120, result.Runtime)
	require.Equal(t, &models.Rating{Score: 8, Votes: 7}, result.Rating)
	require.Empty(t, result.Actresses)
	legacy := &models.ScraperResult{}
	s.extractStructuredData(context.Background(), legacy, doc, "https://www.dmm.co.jp/mono/dvd/", false, nil)
	require.Equal(t, result.ReleaseDate, legacy.ReleaseDate)
}

func TestOfflineStreamingTrailerAndMalformedRatings(t *testing.T) {
	s := &scraper{}
	doc := boundaryDocument(t, `<video><source src="https://media.example/first.mp4"><source src="https://media.example/second.mp4"></video>`)
	require.Equal(t, "https://media.example/first.mp4", s.extractTrailerURLNewSite(doc))
	doc = boundaryDocument(t, `<video data-src="https://media.example/first.mp4"></video><video src="https://media.example/second.mp4"></video>`)
	require.Equal(t, "https://media.example/first.mp4", s.extractTrailerURLNewSite(doc))
	doc = boundaryDocument(t, `<script type="application/ld+json">invalid</script><script type="application/ld+json">{"aggregateRating":"invalid"}</script><script type="application/ld+json">{"aggregateRating":{"ratingValue":3,"ratingCount":2}}</script>`)
	rating, votes := s.extractRatingNewSite(doc)
	require.Equal(t, 6.0, rating)
	require.Equal(t, 2, votes)
}

func TestOfflineInvalidConfigurationAndEmptyCSS(t *testing.T) {
	require.Error(t, validateScraperSettings(&models.ScraperSettings{BaseURL: "https://untrusted.example/"}))
	for _, style := range []string{"background-image: url(", "background-image: url('')", "background-image: url(   )"} {
		require.Empty(t, extractBackgroundImageURL(style))
	}
	doc := boundaryDocument(t, `<a>no href</a><a href="cid=abc001">not an absolute or root-relative URL</a><a href="/mono/dvd/-/detail/=/cid=abc001/">valid</a>`)
	candidates := extractContentIDCandidates(doc, []string{"abc001"})
	require.NotEmpty(t, candidates)
	for _, candidate := range candidates {
		require.Equal(t, "abc001", candidate.contentID)
	}
	urls := (&scraper{}).extractCandidateURLs(doc, "abc001")
	require.Len(t, urls, 1)
	require.Equal(t, "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=abc001/", urls[0].url)
}

func TestOfflineActressLookupCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := &scraper{rateLimiter: ratelimit.NewLimiter(time.Hour)}
	variants, ok := s.extractRomajiVariantsFromActressPageCtx(ctx, 12345)
	require.Empty(t, variants)
	require.False(t, ok, "a cancelled lookup is not a definitive miss")
}

func TestOfflineNestingLimitDMMDetailSources(t *testing.T) {
	for _, browser := range []bool{false, true} {
		for _, search := range []bool{false, true} {
			name := map[bool]string{false: "http", true: "browser"}[browser] + map[bool]string{false: " direct", true: " search"}[search]
			t.Run(name, func(t *testing.T) {
				repo := newDMMTestRepo(t)
				require.NoError(t, repo.Create(context.Background(), &models.ContentIDMapping{SearchID: "SSIS-200", ContentID: "ssis00200", Source: "dmm"}))
				target := "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=ssis00200/"
				if browser {
					target = "https://video.dmm.co.jp/av/content/?id=ssis00200"
				}
				deep := strings.Repeat("<dl>", 511)
				s := newScraper(&models.ScraperSettings{Enabled: true, UseBrowser: browser}, nil, models.FlareSolverrConfig{}, dmmOptions{Browser: models.BrowserConfig{Enabled: browser}, ContentIDRepo: repo})
				s.client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
					body := deep
					if strings.Contains(req.URL.Path, "search") {
						body = `<a href="` + target + `">SSIS-200</a>`
					}
					return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(body))}, nil
				}))
				if browser {
					stubDMMBrowser(t, s, target, deep, nil)
				}
				var result *models.ScraperResult
				var err error
				if search {
					result, err = s.Search(context.Background(), "SSIS-200")
				} else {
					result, err = s.ScrapeURL(context.Background(), target)
				}
				require.Nil(t, result)
				require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
				cached, err := repo.FindBySearchID(context.Background(), "SSIS-200")
				require.NoError(t, err)
				require.Equal(t, "ssis00200", cached.ContentID)
			})
		}
	}
}

func TestOfflineNestingLimitDMMResolverAndActress(t *testing.T) {
	repo := newDMMTestRepo(t)
	s := &scraper{contentIDRepo: repo, rateLimiter: ratelimit.NewLimiter(0), client: resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(strings.Repeat("<dl>", 511)))}, nil
	}))}
	cid, err := s.ResolveContentIDCtx(context.Background(), "SSIS-200")
	require.Empty(t, cid)
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	variants, ok := s.extractRomajiVariantsFromActressPageCtx(context.Background(), 12345)
	require.Empty(t, variants)
	require.False(t, ok, "an unparseable page is not a definitive miss")
	_, err = repo.FindBySearchID(context.Background(), "SSIS-200")
	require.True(t, database.IsNotFound(err), "rejected search page must not create a mapping")
}
