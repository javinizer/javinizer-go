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
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func mustDoc(t *testing.T, html string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)
	return doc
}

func htmlResp(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"text/html; charset=UTF-8"}}, Body: io.NopCloser(strings.NewReader(body))}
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
		p.URL.Scheme, p.URL.Host, p.Host = "http", srv.Listener.Addr().String(), srv.Listener.Addr().String()
		return http.DefaultTransport.RoundTrip(p)
	}))
	return &scraper{BaseScraper: scraperutil.BaseScraper{Client: c, Enabled: true, BaseURL: "https://adult.contents.fc2.com", RateLimiter: ratelimit.NewLimiter(0), Settings: models.ScraperSettings{Enabled: true, BaseURL: "https://adult.contents.fc2.com"}}}
}

func TestBasicsAndHelpers(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	assert.Equal(t, "fc2", s.Name())
	assert.True(t, s.IsEnabled())
	assert.False(t, newScraper(&models.ScraperSettings{Enabled: false}, nil, models.FlareSolverrConfig{}).IsEnabled())

	for _, tc := range []struct {
		in, want string
		wantErr  bool
	}{
		{"PPV-4847718", "https://adult.contents.fc2.com/article/4847718/", false},
		{"https://adult.contents.fc2.com/article/4847718/?lang=en", "https://adult.contents.fc2.com/article/4847718/", false},
		{"ABP-123", "", true}, {"", "", true},
	} {
		u, err := s.GetURL(context.Background(), tc.in)
		assert.Equal(t, tc.wantErr, err != nil, tc.in)
		assert.Equal(t, tc.want, u)
	}
	for _, tc := range []struct {
		url, want string
		wantErr   bool
	}{
		{"https://adult.contents.fc2.com/article/12345678/", "FC2-PPV-12345678", false},
		{"https://adult.contents.fc2.com/article/12345678/?lang=en", "FC2-PPV-12345678", false},
		{"https://www.example.com/ABC-123", "", true},
	} {
		got, err := s.ExtractIDFromURL(tc.url)
		assert.Equal(t, tc.wantErr, err != nil, tc.url)
		assert.Equal(t, tc.want, got)
	}

	for in, want := range map[string]int{"30:39": 31, "1:04:31": 65, "120min": 120, "1:30:00": 90, "45:30": 46, "120 minutes": 120, "90min": 90, "": 0, "invalid": 0} {
		assert.Equal(t, want, parseRuntime(in), in)
	}
	for _, tc := range []struct {
		in   any
		want float64
	}{
		{1.5, 1.5}, {float32(1.5), 1.5}, {5, 5}, {int64(10), 10}, {json.Number("123.45"), 123.45},
		{json.Number("not a number"), 0}, {"42.5", 42.5}, {"not a number", 0}, {[]byte{1, 2, 3}, 0},
	} {
		assert.Equal(t, tc.want, toFloat64(tc.in))
	}
	for _, tc := range []struct {
		in   any
		want int
	}{
		{5, 5}, {int64(10), 10}, {10.7, 10}, {float32(10.7), 10}, {json.Number("123"), 123},
		{json.Number("123.45"), 123}, {"42", 42}, {"not a number", 0}, {[]byte{1, 2, 3}, 0},
	} {
		assert.Equal(t, tc.want, toInt(tc.in))
	}
	for in, want := range map[string]string{"Sample Title | FC2": "Sample Title", "Sample Title ｜ FC2": "Sample Title", "Sample Title": "Sample Title", "FC2 | Sample Title": "FC2 | Sample Title", "": ""} {
		assert.Equal(t, want, stripSiteSuffix(in))
	}
	for in, want := range map[string]string{"https://adult.contents.fc2.com/article/4847718/": "4847718", "FC2-PPV-4847718": "4847718", "PPV-4847718": "4847718", "4847718": "4847718", "ABP-123": "", "": ""} {
		assert.Equal(t, want, extractArticleID(in))
	}

	doc := mustDoc(t, `<div class="items_article_softDevice"><p>販売日 : 2026/02/13</p></div><div class="items_article_softDevice"><p>商品ID : FC2 PPV 4847718</p></div>`)
	assert.Equal(t, "2026/02/13", extractInfoValue(doc, "販売日"))
	assert.Equal(t, "FC2 PPV 4847718", extractInfoValue(doc, "商品ID"))
	assert.Empty(t, extractInfoValue(doc, "不存在的标签"))
	for _, bad := range []string{"", "not-a-date", "2024-13-45"} {
		assert.Nil(t, parseReleaseDate(bad))
	}
	assert.Equal(t, "https://example.com/image.jpg", normalizeURL("//example.com/image.jpg", "https://adult.contents.fc2.com/article/123/"))
	assert.Empty(t, normalizeURL("http://%", "https://fc2.com"))
	assert.Empty(t, normalizeURL("/image.jpg", "http://%"))
	assert.Equal(t, []string{"Tag1", "Tag2"}, extractTags(mustDoc(t, `<div class="items_article_TagArea"><a class="tagTag">Tag1</a><a class="tagTag">Tag2</a><a class="tagTag">Tag1</a></div>`)))

	ratingDoc := mustDoc(t, `<script type="application/ld+json"> </script><script type="application/ld+json">broken</script><script type="application/ld+json">{}</script><script type="application/ld+json">{"aggregateRating":[]}</script><script type="application/ld+json">{"aggregateRating":{"ratingValue":0,"reviewCount":0}}</script><script type="application/ld+json">{"aggregateRating":{"ratingValue":4.5,"reviewCount":12}}</script><script type="application/ld+json">{"aggregateRating":{"ratingValue":1,"reviewCount":2}}</script>`)
	require.Equal(t, &models.Rating{Score: 9, Votes: 12}, extractRating(ratingDoc))

	infoDoc := mustDoc(t, `<div class="items_article_softDevice"><p>unrelated</p><p>Runtime</p></div><div class="items_article_SampleImagesArea"><a href=""></a><a href="/one.jpg"></a><a href="/one.jpg"></a></div>`)
	require.Empty(t, extractInfoValue(infoDoc, " "))
	require.Equal(t, "Runtime", extractInfoValue(infoDoc, "Runtime"))
	require.Equal(t, []string{"https://fc2.com/one.jpg"}, extractScreenshotURLs(infoDoc, "https://fc2.com"))
	_ = parseDetailPage(mustDoc(t, `<html></html>`), `<html></html>`, "https://adult.contents.fc2.com/article/99999/", "")
}

func TestFC2DetailIdentityPrecedenceAcrossCallers(t *testing.T) {
	const inputURL = "https://adult.contents.fc2.com/article/1234567/?fixture=space%20kept"
	const htmlBody = `<title>Fixture title</title><p>商品ID: FC2 PPV 7654321</p>`
	s := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: "https://mirror.invalid/catalog"}, nil, models.FlareSolverrConfig{})
	s.Client.SetRetryCount(0)
	var reqs []string
	s.Client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, http.MethodGet, req.Method)
		reqs = append(reqs, req.URL.String())
		return htmlResp(200, htmlBody), nil
	}))
	direct, err := s.ScrapeURL(t.Context(), inputURL)
	require.NoError(t, err)
	assert.Equal(t, []string{"FC2-PPV-7654321", "FC2-PPV-7654321", inputURL, "Fixture title"}, []string{direct.ID, direct.ContentID, direct.SourceURL, direct.Title})

	search, err := s.Search(t.Context(), "FC2-PPV-1234567")
	require.EqualError(t, err, models.NewScraperNotFoundError("FC2", "movie FC2-PPV-1234567 not found on FC2").Error())
	require.Nil(t, search)
	require.Equal(t, []string{inputURL, "https://mirror.invalid/catalog/article/1234567/"}, reqs)
	require.Equal(t, direct, ParseHTML(mustDoc(t, htmlBody), htmlBody, inputURL))

	const noIDBody = `<title>Fixture without a product ID</title>`
	require.Nil(t, ParseHTML(mustDoc(t, noIDBody), noIDBody, "https://mirror.invalid/catalog"))
	parsed := ParseHTML(mustDoc(t, noIDBody), noIDBody, "https://contents.fc2.com/article/0012345/")
	require.NotNil(t, parsed)
	require.Equal(t, "FC2-PPV-0012345", parsed.ID)
}

func TestResolveSearchQueryAndArticleResolution(t *testing.T) {
	for _, input := range []string{"FC2-1234567", "FC2_1234567", "fc2 1234567", "FC21234567", "FC2-1234567.mp4", "FC2-1234567-C", "FC2-1234567_1", "FC2-1234567 日本語"} {
		var requestedPath string
		s := newFC2Server(t, func(w http.ResponseWriter, r *http.Request) {
			requestedPath = r.URL.Path
			_, _ = w.Write([]byte(`<meta property="og:title" content="FC2 PPV 1234567 Test"/><meta property="og:image" content="https://pics.fc2.com/cover.jpg"/><div class="items_article_info">60</div><div class="items_article_headerInfo"><a href="/users/1">M</a></div><div class="items_article_softDevice"><p>販売日： 2024/01/15</p></div>`))
		})
		q, ok := s.ResolveSearchQuery(input)
		require.True(t, ok, input)
		assert.Equal(t, "FC2-PPV-1234567", q)
		res, err := s.Search(context.Background(), input)
		require.NoError(t, err)
		assert.Equal(t, "/article/1234567/", requestedPath)
		assert.Equal(t, "FC2-PPV-1234567", res.ID)
	}
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	for _, input := range []string{"ABCFC2-12345", "HEYFC2 123456", "https://javdb.com/v/abcfc212345", "FC2-12345678901", "FC2-PPV-12345678901", "FC2-12345abc", "https://javdb.com/v/fc212345abc", "FC2-PPV-12345abc"} {
		_, ok := s.ResolveSearchQuery(input)
		assert.False(t, ok, input)
	}
}

func TestSearchAndScrapeErrors(t *testing.T) {
	_, err := (&scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), BaseURL: "https://adult.contents.fc2.com", RateLimiter: ratelimit.NewLimiter(0)}}).Search(context.Background(), "FC2-PPV-1234567")
	require.ErrorContains(t, err, "disabled")
	_, err = newFC2Server(t, nil).ScrapeURL(context.Background(), "https://example.com/test")
	require.ErrorContains(t, err, "not handled")
	_, err = newFC2Server(t, nil).ScrapeURL(context.Background(), "https://fc2.com/no-article-id-here")
	require.Error(t, err)
	for _, tc := range []struct {
		body   string
		status int
		scrape bool
	}{{"", 500, false}, {"", 404, false}, {`お探しの商品が見つかりませんでした`, 200, false}, {`this page may have been deleted`, 200, true}} {
		s := newFC2Server(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=UTF-8")
			w.WriteHeader(tc.status)
			_, _ = fmt.Fprint(w, tc.body)
		})
		if tc.scrape {
			_, err = s.ScrapeURL(context.Background(), "https://adult.contents.fc2.com/article/1234567/")
		} else {
			_, err = s.Search(context.Background(), "FC2-PPV-1234567")
		}
		require.Error(t, err)
	}
}

func TestRegisteredValidationCancellationAndNesting(t *testing.T) {
	registry := scraperutil.NewScraperRegistry()
	Register(registry)
	validate := registry.GetValidateFn("fc2")
	require.NotNil(t, validate)
	for _, tc := range []struct{ baseURL, wantErr string }{
		{"", ""}, {"https://adult.contents.fc2.com", ""}, {" http://contents.fc2.com/ ", ""},
		{"file:///fixture", "fc2.base_url must be a valid HTTP or HTTPS URL"},
		{"https://[bad", "fc2.base_url must be a valid URL"},
		{"https:///article/1234567", "fc2.base_url must be a valid HTTP or HTTPS URL with a host"},
	} {
		settings := &models.ScraperSettings{BaseURL: tc.baseURL}
		orig := settings.Clone()
		err := validate(settings)
		if tc.wantErr == "" {
			require.NoError(t, err, tc.baseURL)
		} else {
			require.ErrorContains(t, err, tc.wantErr, tc.baseURL)
		}
		assert.Equal(t, orig, *settings)
	}

	s := newScraper(&models.ScraperSettings{Enabled: true, RateLimit: 1000}, nil, models.FlareSolverrConfig{})
	calls := 0
	s.Client.SetRetryCount(0).SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("canceled request reached transport")
	}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, call := range []func() (*models.ScraperResult, error){
		func() (*models.ScraperResult, error) {
			return s.ScrapeURL(ctx, "https://adult.contents.fc2.com/article/1234567/")
		},
		func() (*models.ScraperResult, error) { return s.Search(ctx, "FC2-PPV-1234567") },
	} {
		res, err := call()
		require.ErrorIs(t, err, context.Canceled)
		assert.Nil(t, res)
	}
	assert.Zero(t, calls)

	_, err := goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 510)))
	require.NoError(t, err)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 511)))
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	for _, search := range []bool{false, true} {
		ns := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
		n := 0
		ns.Client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			n++
			return htmlResp(200, strings.Repeat("<dl>", 511)), nil
		}))
		var res *models.ScraperResult
		if search {
			res, err = ns.Search(context.Background(), "https://adult.contents.fc2.com/article/1234567/")
		} else {
			res, err = ns.ScrapeURL(context.Background(), "https://adult.contents.fc2.com/article/1234567/")
		}
		require.Nil(t, res)
		require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
		require.Equal(t, 1, n)
	}
}

func TestSearchKeepsArticleURLAndIDContract(t *testing.T) {
	for _, tc := range [][3]string{
		{" https://mirror.invalid/catalog/ ", "  FC2-PPV-1234567  ", "https://mirror.invalid/catalog/article/1234567/"},
		{"https://mirror.invalid:8443/catalog%2Farchive", "https://contents.fc2.com/article/1234567/?label=sample%20title", "https://mirror.invalid:8443/catalog%2Farchive/article/1234567/"},
		{"http://[::1]:8080/demo%20catalog", "https://catalog.invalid:9443/items/FC2-PPV-1234567?label=sample%20title", "http://[::1]:8080/demo%20catalog/article/1234567/"},
		{"https://mirror.invalid/catalog/", "https://contents.fc2.com/article/%31%32%33%34%35%36%37/", ""},
	} {
		s := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: tc[0]}, nil, models.FlareSolverrConfig{})
		calls := 0
		s.Client.SetRetryCount(0).SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			require.Equal(t, tc[2], req.URL.String())
			return htmlResp(200, `<title>Fixture title</title><p>商品ID: FC2 PPV 1234567</p>`), nil
		}))
		legacyURL, legacyErr := s.GetURL(t.Context(), tc[1])
		result, err := s.Search(t.Context(), tc[1])
		if tc[2] == "" {
			require.Error(t, legacyErr)
			require.EqualError(t, err, legacyErr.Error())
			require.Nil(t, result)
			require.Zero(t, calls)
			continue
		}
		require.NoError(t, legacyErr)
		require.Equal(t, tc[2], legacyURL)
		require.NoError(t, err)
		require.Equal(t, 1, calls)
		assert.Equal(t, []string{tc[2], "FC2-PPV-1234567", "Fixture title"}, []string{result.SourceURL, result.ID, result.Title})
	}
}

func TestResolveDownloadProxyForHost(t *testing.T) {
	dlProxy := &models.ProxyConfig{Enabled: true, Profile: "dl"}
	s := newScraper(&models.ScraperSettings{Enabled: true, DownloadProxy: dlProxy}, nil, models.FlareSolverrConfig{})
	for host, want := range map[string]bool{"fc2.com": true, "adult.contents.fc2.com": true, "example.com": false, "": false} {
		dl, _, ok := s.ResolveDownloadProxyForHost(host)
		assert.Equal(t, want, ok, host)
		if want {
			assert.Equal(t, dlProxy, dl)
		}
	}
}

func TestExtractRatingScale(t *testing.T) {
	for in, want := range map[string]*models.Rating{
		`{"ratingValue":5,"bestRating":5,"reviewCount":1680}`: {Score: 10, Votes: 1680},
		`{"ratingValue":8,"bestRating":10,"reviewCount":3}`:   {Score: 8, Votes: 3},
		`{"ratingValue":4,"reviewCount":3}`:                   {Score: 8, Votes: 3},
	} {
		assert.Equal(t, want, extractRating(mustDoc(t, `<script type="application/ld+json">{"aggregateRating":`+in+`}</script>`)), in)
	}
}

func TestSampleVideoAndDescription(t *testing.T) {
	const page = `<title>FC2-PPV-4761557 Title | FC2</title><meta property="og:description" content="FC2-PPV-4761557 &amp;lt;FC2_VideoPlayer id=&quot;20250914dHZW2tbL&quot;&amp;gt;

１８歳色白バンドボーカル">%s`
	const embed = `<meta property="og:video" content="https://adult.contents.fc2.com/embed/4761557/">`
	const video = "https://vip-videoprem2190.fc2.com/up/cut.mp4?mid=abc"
	for name, tc := range map[string]struct {
		embed, sample string
		status        int
		want          string
	}{
		"sample video":  {embed, `{"path":"https:\/\/vip-videoprem2190.fc2.com\/up\/cut.mp4?mid=abc","code":200}`, 200, video},
		"no sample":     {"", "", 500, ""},
		"no path":       {embed, `{"code":404}`, 200, ""},
		"lookup fails":  {embed, "error", 500, ""},
		"unusable path": {embed, `{"path":"javascript:void(0)"}`, 200, ""},
	} {
		t.Run(name, func(t *testing.T) {
			sampleCalls := 0
			s := newFC2Server(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v2/videos/4761557/sample" {
					sampleCalls++
					assert.Equal(t, config.DefaultScraperUserAgent, r.Header.Get("User-Agent"))
					w.WriteHeader(tc.status)
					_, _ = fmt.Fprint(w, tc.sample)
					return
				}
				_, _ = fmt.Fprintf(w, page, tc.embed)
			})
			for _, fetch := range []func(context.Context, string) (*models.ScraperResult, error){s.Search, s.ScrapeURL} {
				res, err := fetch(context.Background(), "https://adult.contents.fc2.com/article/4761557/")
				require.NoError(t, err)
				assert.Equal(t, tc.want, res.TrailerURL)
				assert.Equal(t, "１８歳色白バンドボーカル", res.Description)
			}
			assert.Equal(t, tc.embed != "", sampleCalls > 0)
		})
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.Empty(t, newFC2Server(t, nil).fetchTrailerURL(ctx, mustDoc(t, embed), "4761557"))
}
