package fc2

import (
	"context"
	"encoding/json"
	"errors"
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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func testSettings() *models.ScraperSettings {
	return &models.ScraperSettings{Enabled: true, RateLimit: 0}
}

func mustDoc(t *testing.T, html string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)
	return doc
}

func newFC2Server(t *testing.T, fn http.HandlerFunc) *scraper {
	t.Helper()
	if fn == nil {
		fn = func(http.ResponseWriter, *http.Request) {}
	}
	srv := httptest.NewServer(fn)
	t.Cleanup(srv.Close)
	c := resty.New().SetTimeout(5 * time.Second).SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		p := req.Clone(req.Context())
		p.URL.Scheme = "http"
		p.URL.Host = srv.Listener.Addr().String()
		p.Host = srv.Listener.Addr().String()
		return http.DefaultTransport.RoundTrip(p)
	}))
	return &scraper{BaseScraper: scraperutil.BaseScraper{Client: c, Enabled: true, BaseURL: "https://adult.contents.fc2.com", RateLimiter: ratelimit.NewLimiter(0), Settings: models.ScraperSettings{Enabled: true, BaseURL: "https://adult.contents.fc2.com"}}}
}

func buildFC2HTML(articleID, title, desc, releaseDate, runtime, maker string, genres []string, coverURL, ratingJSON string) string {
	var genreHTML, ldJSON string
	for _, g := range genres {
		genreHTML += fmt.Sprintf(`<a class="tagTag" href="/genre/1">%s</a>`, g)
	}
	if ratingJSON != "" {
		ldJSON = fmt.Sprintf(`<script type="application/ld+json">%s</script>`, ratingJSON)
	}
	return fmt.Sprintf(`<html><head><meta property="og:title" content="FC2 PPV %s %s"/><meta property="og:image" content="%s"/><meta property="og:description" content="%s"/><meta property="og:video" content="https://example.com/trailer.mp4"/>%s</head><body>
<div class="items_article_MainitemThumb"><img src="%s" alt="cover"/><div class="items_article_info">%s</div></div>
<div class="items_article_headerInfo"><a href="/users/1">%s</a></div>
<div class="items_article_softDevice"><p>販売日： %s</p></div>
<div class="items_article_TagArea">%s</div>
<div class="items_article_SampleImagesArea"><a href="https://pics.fc2.com/sample1.jpg">Sample 1</a><a href="https://pics.fc2.com/sample2.jpg">Sample 2</a></div></body></html>`, articleID, title, coverURL, desc, ldJSON, coverURL, runtime, maker, releaseDate, genreHTML)
}

func TestBasicsAndHelpers(t *testing.T) {
	s := newScraper(testSettings(), nil, models.FlareSolverrConfig{})
	assert.Equal(t, "fc2", s.Name())
	assert.True(t, s.IsEnabled())
	assert.False(t, newScraper(&models.ScraperSettings{Enabled: false}, nil, models.FlareSolverrConfig{}).IsEnabled())

	u, err := s.GetURL(context.Background(), "PPV-4847718")
	assert.NoError(t, err)
	assert.Equal(t, "https://adult.contents.fc2.com/article/4847718/", u)
	u, err = s.GetURL(context.Background(), "https://adult.contents.fc2.com/article/4847718/?lang=en")
	assert.NoError(t, err)
	assert.Equal(t, "https://adult.contents.fc2.com/article/4847718/", u)
	_, err = s.GetURL(context.Background(), "ABP-123")
	assert.Error(t, err)

	for _, tc := range []struct {
		url, want string
		wantErr   bool
	}{
		{"https://adult.contents.fc2.com/article/12345678/", "FC2-PPV-12345678", false},
		{"https://adult.contents.fc2.com/article/12345678/?lang=en", "FC2-PPV-12345678", false},
		{"https://www.example.com/ABC-123", "", true},
	} {
		t.Run("extractURL/"+tc.url, func(t *testing.T) {
			got, err := s.ExtractIDFromURL(tc.url)
			if tc.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tc.want, got)
			}
		})
	}

	for _, tc := range []struct {
		in   string
		want int
	}{
		{"30:39", 31}, {"1:04:31", 65}, {"120min", 120}, {"1:30:00", 90}, {"45:30", 46}, {"120 minutes", 120}, {"90min", 90}, {"", 0}, {"invalid", 0},
	} {
		assert.Equal(t, tc.want, parseRuntime(tc.in), tc.in)
	}

	for _, tc := range []struct {
		in   any
		want float64
	}{
		{1.5, 1.5}, {float32(1.5), 1.5}, {5, 5}, {int64(10), 10},
		{json.Number("123.45"), 123.45}, {json.Number("not a number"), 0},
		{"42.5", 42.5}, {"not a number", 0}, {[]byte{1, 2, 3}, 0},
	} {
		assert.Equal(t, tc.want, toFloat64(tc.in))
	}

	for _, tc := range []struct {
		in   any
		want int
	}{
		{5, 5}, {int64(10), 10}, {10.7, 10}, {float32(10.7), 10},
		{json.Number("123"), 123}, {json.Number("123.45"), 123},
		{"42", 42}, {"not a number", 0}, {[]byte{1, 2, 3}, 0},
	} {
		assert.Equal(t, tc.want, toInt(tc.in))
	}

	for _, tc := range []struct{ in, want string }{
		{"Sample Title | FC2", "Sample Title"}, {"Sample Title ｜ FC2", "Sample Title"},
		{"Sample Title", "Sample Title"}, {"FC2 | Sample Title", "FC2 | Sample Title"}, {"", ""},
	} {
		assert.Equal(t, tc.want, stripSiteSuffix(tc.in))
	}

	for _, tc := range []struct{ in, want string }{
		{"https://adult.contents.fc2.com/article/4847718/", "4847718"},
		{"FC2-PPV-4847718", "4847718"}, {"PPV-4847718", "4847718"},
		{"4847718", "4847718"}, {"ABP-123", ""}, {"", ""},
	} {
		assert.Equal(t, tc.want, extractArticleID(tc.in))
	}

	doc := mustDoc(t, `<div class="items_article_softDevice"><p>販売日 : 2026/02/13</p></div><div class="items_article_softDevice"><p>商品ID : FC2 PPV 4847718</p></div>`)
	assert.Equal(t, "2026/02/13", extractInfoValue(doc, "販売日"))
	assert.Equal(t, "FC2 PPV 4847718", extractInfoValue(doc, "商品ID"))
	assert.Equal(t, "", extractInfoValue(doc, "不存在的标签"))

	for _, bad := range []string{"", "not-a-date", "2024-13-45"} {
		assert.Nil(t, parseReleaseDate(bad))
	}
	assert.Equal(t, "https://example.com/image.jpg", normalizeURL("//example.com/image.jpg", "https://adult.contents.fc2.com/article/123/"))
	assert.Empty(t, normalizeURL("http://%", "https://fc2.com"))
	assert.Empty(t, normalizeURL("/image.jpg", "http://%"))
	assert.Equal(t, []string{"Tag1", "Tag2"}, extractTags(mustDoc(t, `<div class="items_article_TagArea"><a class="tagTag">Tag1</a><a class="tagTag">Tag2</a><a class="tagTag">Tag1</a></div>`)))

	ratingDoc := mustDoc(t, `<script type="application/ld+json"> </script><script type="application/ld+json">broken</script><script type="application/ld+json">{}</script><script type="application/ld+json">{"aggregateRating":[]}</script><script type="application/ld+json">{"aggregateRating":{"ratingValue":0,"reviewCount":0}}</script><script type="application/ld+json">{"aggregateRating":{"ratingValue":4.5,"reviewCount":12}}</script><script type="application/ld+json">{"aggregateRating":{"ratingValue":1,"reviewCount":2}}</script>`)
	require.Equal(t, &models.Rating{Score: 4.5, Votes: 12}, extractRating(ratingDoc))

	infoDoc := mustDoc(t, `<div class="items_article_softDevice"><p>unrelated</p><p>Runtime</p></div><div class="items_article_SampleImagesArea"><a href=""></a><a href="/one.jpg"></a><a href="/one.jpg"></a></div>`)
	require.Empty(t, extractInfoValue(infoDoc, " "))
	require.Equal(t, "Runtime", extractInfoValue(infoDoc, "Runtime"))
	require.Equal(t, []string{"https://fc2.com/one.jpg"}, extractScreenshotURLs(infoDoc, "https://fc2.com"))

	_ = parseDetailPage(mustDoc(t, `<html><body></body></html>`), `<html><body></body></html>`, "https://adult.contents.fc2.com/article/99999/", "")
}

func TestFC2DetailIdentityPrecedenceAcrossCallers(t *testing.T) {
	const inputURL = "https://adult.contents.fc2.com/article/1234567/?fixture=space%20kept"
	const htmlBody = `<title>Fixture title</title><p>商品ID: FC2 PPV 7654321</p>`
	s := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: "https://mirror.invalid/catalog"}, nil, models.FlareSolverrConfig{})
	s.Client.SetRetryCount(0)
	var requests []string
	s.Client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, http.MethodGet, req.Method)
		requests = append(requests, req.URL.String())
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader(htmlBody))}, nil
	}))
	direct, err := s.ScrapeURL(t.Context(), inputURL)
	require.NoError(t, err)
	require.Equal(t, "FC2-PPV-7654321", direct.ID)
	require.Equal(t, direct.ID, direct.ContentID)
	require.Equal(t, inputURL, direct.SourceURL)
	require.Equal(t, "Fixture title", direct.Title)

	search, err := s.Search(t.Context(), "FC2-PPV-1234567")
	require.EqualError(t, err, models.NewScraperNotFoundError("FC2", "movie FC2-PPV-1234567 not found on FC2").Error())
	require.Nil(t, search)
	require.Equal(t, []string{inputURL, "https://mirror.invalid/catalog/article/1234567/"}, requests)
	require.Equal(t, direct, ParseHTML(mustDoc(t, htmlBody), htmlBody, inputURL))

	const noIDBody = `<title>Fixture without a product ID</title>`
	require.Nil(t, ParseHTML(mustDoc(t, noIDBody), noIDBody, "https://mirror.invalid/catalog"))
	parsed := ParseHTML(mustDoc(t, noIDBody), noIDBody, "https://contents.fc2.com/article/0012345/")
	require.NotNil(t, parsed)
	require.Equal(t, "FC2-PPV-0012345", parsed.ID)
}

func TestResolveSearchQueryAndArticleResolution(t *testing.T) {
	for _, input := range []string{"FC2-1234567", "FC2_1234567", "fc2 1234567", "FC21234567", "FC2-1234567.mp4", "FC2-1234567-C", "FC2-1234567_1", "FC2-1234567 日本語"} {
		t.Run("accept/"+input, func(t *testing.T) {
			var requestedPath string
			s := newFC2Server(t, func(w http.ResponseWriter, r *http.Request) {
				requestedPath = r.URL.Path
				_, _ = w.Write([]byte(buildFC2HTML("1234567", "Test FC2 Movie", "A great movie", "2024/01/15", "60", "TestMaker", nil, "https://pics.fc2.com/cover.jpg", "")))
			})
			q, ok := s.ResolveSearchQuery(input)
			require.True(t, ok)
			assert.Equal(t, "FC2-PPV-1234567", q)
			res, err := s.Search(context.Background(), input)
			require.NoError(t, err)
			assert.Equal(t, "/article/1234567/", requestedPath)
			assert.Equal(t, "FC2-PPV-1234567", res.ID)
		})
	}
	s := newScraper(testSettings(), nil, models.FlareSolverrConfig{})
	for _, input := range []string{"ABCFC2-12345", "HEYFC2 123456", "https://javdb.com/v/abcfc212345", "FC2-12345678901", "FC2-PPV-12345678901", "FC2-12345abc", "https://javdb.com/v/fc212345abc", "FC2-PPV-12345abc"} {
		t.Run("reject/"+input, func(t *testing.T) {
			_, ok := s.ResolveSearchQuery(input)
			assert.False(t, ok)
		})
	}
}

func TestSearchAndScrapeErrors(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), Enabled: false, BaseURL: "https://adult.contents.fc2.com", RateLimiter: ratelimit.NewLimiter(0)}}
		_, err := s.Search(context.Background(), "FC2-PPV-1234567")
		require.ErrorContains(t, err, "disabled")
	})
	t.Run("unhandled URL", func(t *testing.T) {
		_, err := newFC2Server(t, nil).ScrapeURL(context.Background(), "https://example.com/test")
		require.ErrorContains(t, err, "not handled")
	})
	t.Run("no article ID", func(t *testing.T) {
		_, err := newFC2Server(t, nil).ScrapeURL(context.Background(), "https://fc2.com/no-article-id-here")
		require.Error(t, err)
	})
	t.Run("empty GetURL", func(t *testing.T) {
		_, err := newFC2Server(t, nil).GetURL(context.Background(), "")
		require.Error(t, err)
	})
	for _, tc := range []struct {
		name, body string
		status     int
		scrape     bool
	}{
		{"search 500", "", http.StatusInternalServerError, false},
		{"search 404", "", http.StatusNotFound, false},
		{"search soft 404", `<html><body>お探しの商品が見つかりませんでした</body></html>`, http.StatusOK, false},
		{"scrape soft 404", `<html><body>this page may have been deleted</body></html>`, http.StatusOK, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newFC2Server(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html; charset=UTF-8")
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			})
			var err error
			if tc.scrape {
				_, err = s.ScrapeURL(context.Background(), "https://adult.contents.fc2.com/article/1234567/")
			} else {
				_, err = s.Search(context.Background(), "FC2-PPV-1234567")
			}
			require.Error(t, err)
		})
	}
}

func TestRegisteredValidationCancellationAndNesting(t *testing.T) {
	registry := scraperutil.NewScraperRegistry()
	Register(registry)
	validate := registry.GetValidateFn("fc2")
	require.NotNil(t, validate)
	for _, tc := range []struct{ name, baseURL, wantErr string }{
		{"empty", "", ""},
		{"https", "https://adult.contents.fc2.com", ""},
		{"trimmed http", " http://contents.fc2.com/ ", ""},
		{"bad scheme", "file:///fixture", "fc2.base_url must be a valid HTTP or HTTPS URL"},
		{"malformed", "https://[bad", "fc2.base_url must be a valid URL"},
		{"no host", "https:///article/1234567", "fc2.base_url must be a valid HTTP or HTTPS URL with a host"},
	} {
		t.Run("validate/"+tc.name, func(t *testing.T) {
			settings := &models.ScraperSettings{BaseURL: tc.baseURL}
			orig := settings.Clone()
			err := validate(settings)
			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantErr)
			}
			assert.Equal(t, orig, *settings)
		})
	}

	for _, method := range []string{"ScrapeURL", "Search"} {
		t.Run("canceled/"+method, func(t *testing.T) {
			s := newScraper(&models.ScraperSettings{Enabled: true, RateLimit: 1000}, nil, models.FlareSolverrConfig{})
			s.Client.SetRetryCount(0)
			calls := 0
			s.Client.SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return nil, errors.New("canceled request reached transport")
			}))
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			var res *models.ScraperResult
			var err error
			if method == "ScrapeURL" {
				res, err = s.ScrapeURL(ctx, "https://adult.contents.fc2.com/article/1234567/")
			} else {
				res, err = s.Search(ctx, "FC2-PPV-1234567")
			}
			require.ErrorIs(t, err, context.Canceled)
			assert.Nil(t, res)
			assert.Zero(t, calls)
		})
	}

	_, err := goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 510)))
	require.NoError(t, err)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 511)))
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	for _, search := range []bool{false, true} {
		t.Run(map[bool]string{false: "nesting/direct", true: "nesting/search"}[search], func(t *testing.T) {
			s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
			calls := 0
			s.Client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(strings.Repeat("<dl>", 511)))}, nil
			}))
			var res *models.ScraperResult
			if search {
				res, err = s.Search(context.Background(), "https://adult.contents.fc2.com/article/1234567/")
			} else {
				res, err = s.ScrapeURL(context.Background(), "https://adult.contents.fc2.com/article/1234567/")
			}
			require.Nil(t, res)
			require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
			require.Equal(t, 1, calls)
		})
	}
}

func TestSearchKeepsArticleURLAndIDContract(t *testing.T) {
	for _, tc := range []struct{ name, base, input, wantURL string }{
		{"canonical with space", " https://mirror.invalid/catalog/ ", "  FC2-PPV-1234567  ", "https://mirror.invalid/catalog/article/1234567/"},
		{"article URL source", "https://mirror.invalid:8443/catalog%2Farchive", "https://contents.fc2.com/article/1234567/?label=sample%20title", "https://mirror.invalid:8443/catalog%2Farchive/article/1234567/"},
		{"alternate link", "http://[::1]:8080/demo%20catalog", "https://catalog.invalid:9443/items/FC2-PPV-1234567?label=sample%20title", "http://[::1]:8080/demo%20catalog/article/1234567/"},
		{"encoded digits rejected", "https://mirror.invalid/catalog/", "https://contents.fc2.com/article/%31%32%33%34%35%36%37/", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: tc.base}, nil, models.FlareSolverrConfig{})
			s.Client.SetRetryCount(0)
			calls := 0
			s.Client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, tc.wantURL, req.URL.String())
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader(`<title>Fixture title</title><p>商品ID: FC2 PPV 1234567</p>`))}, nil
			}))
			legacyURL, legacyErr := s.GetURL(t.Context(), tc.input)
			result, err := s.Search(t.Context(), tc.input)
			if tc.wantURL == "" {
				require.Error(t, legacyErr)
				require.EqualError(t, err, legacyErr.Error())
				require.Nil(t, result)
				require.Zero(t, calls)
				return
			}
			require.NoError(t, legacyErr)
			require.Equal(t, tc.wantURL, legacyURL)
			require.NoError(t, err)
			require.Equal(t, 1, calls)
			require.Equal(t, tc.wantURL, result.SourceURL)
			require.Equal(t, "FC2-PPV-1234567", result.ID)
			require.Equal(t, "Fixture title", result.Title)
		})
	}
}

func TestResolveDownloadProxyForHost(t *testing.T) {
	dlProxy := &models.ProxyConfig{Enabled: true, Profile: "dl"}
	s := newScraper(&models.ScraperSettings{Enabled: true, DownloadProxy: dlProxy}, nil, models.FlareSolverrConfig{})
	for _, tc := range []struct {
		host string
		want bool
	}{
		{"fc2.com", true}, {"adult.contents.fc2.com", true}, {"example.com", false}, {"", false},
	} {
		t.Run(tc.host, func(t *testing.T) {
			dl, _, ok := s.ResolveDownloadProxyForHost(tc.host)
			assert.Equal(t, tc.want, ok)
			if tc.want {
				assert.Equal(t, dlProxy, dl)
			}
		})
	}
}
