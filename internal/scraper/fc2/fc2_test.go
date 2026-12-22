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

	"github.com/PuerkitoBio/goquery"
	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testSettings() *models.ScraperSettings {
	return &models.ScraperSettings{
		Enabled:   true,
		RateLimit: 0,
	}
}

func TestExtractIDFromURL_FC2(t *testing.T) {
	s := newScraper(testSettings(), nil, models.FlareSolverrConfig{})

	tests := []struct {
		name     string
		url      string
		expected string
		wantErr  bool
	}{
		{"article URL", "https://adult.contents.fc2.com/article/12345678/", "FC2-PPV-12345678", false},
		{"with query params", "https://adult.contents.fc2.com/article/12345678/?lang=en", "FC2-PPV-12345678", false},
		{"invalid URL", "https://www.example.com/ABC-123", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := s.ExtractIDFromURL(tt.url)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tt.expected, got)
			}
		})
	}
}

func TestNameAndEnabled(t *testing.T) {
	settings := testSettings()
	s := newScraper(settings, nil, models.FlareSolverrConfig{})

	assert.Equal(t, "fc2", s.Name())
	assert.True(t, s.IsEnabled())

	disabledSettings := models.ScraperSettings{Enabled: false, RateLimit: 0}
	s = newScraper(&disabledSettings, nil, models.FlareSolverrConfig{})
	assert.False(t, s.IsEnabled())
}

func TestGetURL(t *testing.T) {
	s := newScraper(testSettings(), nil, models.FlareSolverrConfig{})

	u, err := s.GetURL(context.Background(), "PPV-4847718")
	assert.NoError(t, err)
	assert.Equal(t, "https://adult.contents.fc2.com/article/4847718/", u)

	u, err = s.GetURL(context.Background(), "https://adult.contents.fc2.com/article/4847718/?lang=en")
	assert.NoError(t, err)
	assert.Equal(t, "https://adult.contents.fc2.com/article/4847718/", u)

	_, err = s.GetURL(context.Background(), "ABP-123")
	assert.Error(t, err)
}

func TestParseRuntime(t *testing.T) {
	assert.Equal(t, 31, parseRuntime("30:39"))
	assert.Equal(t, 65, parseRuntime("1:04:31"))
	assert.Equal(t, 120, parseRuntime("120min"))
	assert.Equal(t, 0, parseRuntime(""))
}

func TestToFloat64(t *testing.T) {
	tests := []struct {
		name  string
		input interface{}
		want  float64
	}{
		{name: "float64", input: 1.5, want: 1.5},
		{name: "float32", input: float32(1.5), want: 1.5},
		{name: "int", input: 5, want: 5},
		{name: "int64", input: int64(10), want: 10},
		{name: "json.Number valid", input: json.Number("123.45"), want: 123.45},
		{name: "json.Number invalid", input: json.Number("not a number"), want: 0},
		{name: "string valid", input: "42.5", want: 42.5},
		{name: "string invalid", input: "not a number", want: 0},
		{name: "invalid type", input: []byte{1, 2, 3}, want: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, toFloat64(tt.input))
		})
	}
}

func TestToInt(t *testing.T) {
	tests := []struct {
		name  string
		input interface{}
		want  int
	}{
		{name: "int", input: 5, want: 5},
		{name: "int64", input: int64(10), want: 10},
		{name: "float64", input: 10.7, want: 10},
		{name: "float32", input: float32(10.7), want: 10},
		{name: "json.Number int", input: json.Number("123"), want: 123},
		{name: "json.Number float", input: json.Number("123.45"), want: 123},
		{name: "string valid", input: "42", want: 42},
		{name: "string invalid", input: "not a number", want: 0},
		{name: "invalid type", input: []byte{1, 2, 3}, want: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, toInt(tt.input))
		})
	}
}

func TestExtractInfoValue(t *testing.T) {
	html := `<div class="items_article_softDevice"><p>販売日 : 2026/02/13</p></div>
<div class="items_article_softDevice"><p>商品ID : FC2 PPV 4847718</p></div>`

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	assert.NoError(t, err)

	assert.Equal(t, "2026/02/13", extractInfoValue(doc, "販売日"))
	assert.Equal(t, "FC2 PPV 4847718", extractInfoValue(doc, "商品ID"))
	assert.Equal(t, "", extractInfoValue(doc, "不存在的标签"))
}

func TestStripSiteSuffix(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "with FC2 suffix pipe", input: "Sample Title | FC2", want: "Sample Title"},
		{name: "with FC2 suffix fullwidth", input: "Sample Title ｜ FC2", want: "Sample Title"},
		{name: "no suffix", input: "Sample Title", want: "Sample Title"},
		{name: "with FC2 in middle", input: "FC2 | Sample Title", want: "FC2 | Sample Title"},
		{name: "empty", input: "", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, stripSiteSuffix(tt.input))
		})
	}
}

func TestExtractArticleID(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "article URL", input: "https://adult.contents.fc2.com/article/4847718/", want: "4847718"},
		{name: "compact ID", input: "FC2-PPV-4847718", want: "4847718"},
		{name: "PPV short", input: "PPV-4847718", want: "4847718"},
		{name: "plain ID", input: "4847718", want: "4847718"},
		{name: "invalid", input: "ABP-123", want: ""},
		{name: "empty", input: "", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, extractArticleID(tt.input))
		})
	}
}

func TestFC2DetailIdentityPrecedenceAcrossCallers(t *testing.T) {
	const inputURL = "https://adult.contents.fc2.com/article/1234567/?fixture=space%20kept"
	const htmlBody = `<title>Fixture title</title><p>商品ID: FC2 PPV 7654321</p>`
	settings := &models.ScraperSettings{Enabled: true, BaseURL: "https://mirror.invalid/catalog"}
	s := newScraper(settings, nil, models.FlareSolverrConfig{})
	s.Client.SetRetryCount(0)
	var requests []string
	s.Client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, http.MethodGet, req.Method)
		requests = append(requests, req.URL.String())
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/html"}},
			Body:       io.NopCloser(strings.NewReader(htmlBody)),
		}, nil
	}))

	direct, err := s.ScrapeURL(t.Context(), inputURL)
	require.NoError(t, err)
	require.NotNil(t, direct)
	require.Equal(t, "FC2-PPV-7654321", direct.ID, "HTML ID takes precedence over the direct page URL")
	require.Equal(t, direct.ID, direct.ContentID)
	require.Equal(t, inputURL, direct.SourceURL)
	require.Equal(t, "Fixture title", direct.Title)

	search, err := s.Search(t.Context(), "FC2-PPV-1234567")
	require.EqualError(t, err, models.NewScraperNotFoundError("FC2", "movie FC2-PPV-1234567 not found on FC2").Error())
	require.Nil(t, search, "keyword Search retains its mismatch rejection")
	require.Equal(t, []string{inputURL, "https://mirror.invalid/catalog/article/1234567/"}, requests)

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlBody))
	require.NoError(t, err)
	parsed := ParseHTML(doc, htmlBody, inputURL)
	require.Equal(t, direct, parsed, "plain HTML parser uses the same metadata and precedence")
}

func TestFC2ParseHTMLKeepsNoIdentityOptional(t *testing.T) {
	const body = `<title>Fixture without a product ID</title>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	require.NoError(t, err)
	require.Nil(t, ParseHTML(doc, body, "https://mirror.invalid/catalog"))
	const sourceURL = "https://contents.fc2.com/article/0012345/"
	parsed := ParseHTML(doc, body, sourceURL)
	require.NotNil(t, parsed)
	require.Equal(t, "FC2-PPV-0012345", parsed.ID)
	require.Equal(t, sourceURL, parsed.SourceURL)
}

func TestParseReleaseDateDeep2_Invalid(t *testing.T) {
	assert.Nil(t, parseReleaseDate(""))
	assert.Nil(t, parseReleaseDate("not-a-date"))
	assert.Nil(t, parseReleaseDate("2024-13-45"))
}

func TestNormalizeURLDeep2_ProtocolRelative(t *testing.T) {
	url := normalizeURL("//example.com/image.jpg", "https://adult.contents.fc2.com/article/123/")
	assert.Equal(t, "https://example.com/image.jpg", url)
}

func TestExtractTagsDeep2(t *testing.T) {
	html := `<div class="items_article_TagArea">
		<a class="tagTag">Tag1</a><a class="tagTag">Tag2</a><a class="tagTag">Tag1</a>
	</div>`
	doc, _ := goquery.NewDocumentFromReader(strings.NewReader(html))

	tags := extractTags(doc)
	assert.Equal(t, []string{"Tag1", "Tag2"}, tags)
}

func TestParseDetailPageFinal_NoArticleID(t *testing.T) {
	htmlStr := `<html><body></body></html>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlStr))
	if err != nil {
		t.Fatalf("Failed to parse HTML: %v", err)
	}
	result := parseDetailPage(doc, htmlStr, "https://adult.contents.fc2.com/article/99999/", "")
	if result == nil || result.ID == "" {
		t.Log("parseDetailPage with empty articleID returns nil or empty ID - acceptable")
	}
}

func TestFC2IDWithoutPPVResolvesToArticle(t *testing.T) {
	for _, input := range []string{
		"FC2-1234567",
		"FC2_1234567",
		"fc2 1234567",
		"FC21234567",
		"FC2-1234567.mp4",
		"FC2-1234567-C",
		"FC2-1234567_1",
		"FC2-1234567 日本語",
	} {
		t.Run(input, func(t *testing.T) {
			var requestedPath string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requestedPath = r.URL.Path
				_, _ = w.Write([]byte(buildFC2DetailHTMLFull("1234567", "Test FC2 Movie", "A great movie", "2024/01/15", "60", "TestMaker", nil, "https://pics.fc2.com/cover.jpg", "")))
			}))
			defer server.Close()
			s := newFC2HTTPTScraper(server, true)

			query, ok := s.ResolveSearchQuery(input)
			require.True(t, ok)
			assert.Equal(t, "FC2-PPV-1234567", query)

			result, err := s.Search(context.Background(), input)
			require.NoError(t, err)
			assert.Equal(t, "/article/1234567/", requestedPath)
			assert.Equal(t, "FC2-PPV-1234567", result.ID)
		})
	}
}

func TestFC2DoesNotClaimFC2InsideOtherTokens(t *testing.T) {
	s := newScraper(testSettings(), nil, models.FlareSolverrConfig{})
	for _, input := range []string{
		"ABCFC2-12345",
		"HEYFC2 123456",
		"https://javdb.com/v/abcfc212345",
		"FC2-12345678901",
		"FC2-PPV-12345678901",
		"FC2-12345abc",
		"https://javdb.com/v/fc212345abc",
		"FC2-PPV-12345abc",
	} {
		t.Run(input, func(t *testing.T) {
			_, ok := s.ResolveSearchQuery(input)
			assert.False(t, ok)
		})
	}
}

func TestMiss2_ScrapeURL_UnhandledURL(t *testing.T) {
	s := newFC2HTTPTScraper(httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})), true)
	_, err := s.ScrapeURL(context.Background(), "https://example.com/test")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not handled")
}

func TestMiss2_ScrapeURL_NoArticleID(t *testing.T) {
	s := newFC2HTTPTScraper(httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})), true)
	_, err := s.ScrapeURL(context.Background(), "https://fc2.com/no-article-id-here")
	require.Error(t, err)
}

// --- Search: non-200 status ---

func TestMiss2_Search_Non200Status(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	s := newFC2HTTPTScraper(server, true)
	_, err := s.Search(context.Background(), "1234567")
	require.Error(t, err)
}

func buildFC2DetailHTMLFull(articleID, title, description, releaseDate, runtime, maker string, genres []string, coverURL string, ratingJSON string) string {
	genreHTML := ""
	for _, g := range genres {
		genreHTML += fmt.Sprintf(`<a class="tagTag" href="/genre/1">%s</a>`, g)
	}

	ldJSON := ""
	if ratingJSON != "" {
		ldJSON = fmt.Sprintf(`<script type="application/ld+json">%s</script>`, ratingJSON)
	}

	return fmt.Sprintf(`<html>
<head>
<meta property="og:title" content="FC2 PPV %s %s"/>
<meta property="og:image" content="%s"/>
<meta property="og:description" content="%s"/>
<meta property="og:video" content="https://example.com/trailer.mp4"/>
%s
</head>
<body>
<div class="items_article_MainitemThumb">
<img src="%s" alt="cover"/>
<div class="items_article_info">%s</div>
</div>
<div class="items_article_headerInfo">
<a href="/users/1">%s</a>
</div>
<div class="items_article_softDevice">
<p>販売日： %s</p>
</div>
<div class="items_article_TagArea">%s</div>
<div class="items_article_SampleImagesArea">
<a href="https://pics.fc2.com/sample1.jpg">Sample 1</a>
<a href="https://pics.fc2.com/sample2.jpg">Sample 2</a>
</div>
</body>
</html>`, articleID, title, coverURL, description, ldJSON, coverURL, runtime, maker, releaseDate, genreHTML)
}

func TestMiss_Search_Disabled(t *testing.T) {
	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      resty.New(),
			Enabled:     false,
			BaseURL:     "https://adult.contents.fc2.com",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: false},
		},
	}
	_, err := s.Search(context.Background(), "FC2-PPV-1234567")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disabled")
}

func TestMiss_Search_NotFound(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ts.Close()

	s := newFC2HTTPTScraper(ts, true)
	_, err := s.Search(context.Background(), "FC2-PPV-9999999")
	require.Error(t, err)
}

func TestMiss_Search_SoftNotFound(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		fmt.Fprint(w, `<html><body>お探しの商品が見つかりませんでした</body></html>`)
	}))
	defer ts.Close()

	s := newFC2HTTPTScraper(ts, true)
	_, err := s.Search(context.Background(), "FC2-PPV-1234567")
	require.Error(t, err)
}

func TestMiss_ScrapeURL_SoftNotFound(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		fmt.Fprint(w, `<html><body>this page may have been deleted</body></html>`)
	}))
	defer ts.Close()

	s := newFC2HTTPTScraper(ts, true)
	_, err := s.ScrapeURL(context.Background(), "https://adult.contents.fc2.com/article/1234567/")
	require.Error(t, err)
}

func TestMiss_GetURL_EmptyID(t *testing.T) {
	s := newFC2HTTPTScraper(httptest.NewServer(nil), true)
	_, err := s.GetURL(context.Background(), "")
	require.Error(t, err)
}

func TestOfflineMetadataRegisteredBaseURLValidation(t *testing.T) {
	registry := scraperutil.NewScraperRegistry()
	Register(registry)
	validate := registry.GetValidateFn("fc2")
	require.NotNil(t, validate)
	for _, tt := range []struct {
		name    string
		baseURL string
		wantErr string
	}{
		{name: "optional empty value"},
		{name: "https", baseURL: "https://adult.contents.fc2.com"},
		{name: "trimmed http", baseURL: " http://contents.fc2.com/ "},
		{name: "unsupported scheme", baseURL: "file:///fixture", wantErr: "fc2.base_url must be a valid HTTP or HTTPS URL"},
		{name: "malformed URL", baseURL: "https://[bad", wantErr: "fc2.base_url must be a valid URL"},
		{name: "missing host", baseURL: "https:///article/1234567", wantErr: "fc2.base_url must be a valid HTTP or HTTPS URL with a host"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			settings := &models.ScraperSettings{BaseURL: tt.baseURL}
			original := settings.Clone()
			err := validate(settings)
			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.wantErr)
			}
			assert.Equal(t, original, *settings, "validation must not rewrite the caller's configuration")
		})
	}
}

func TestOfflineMetadataCanceledPublicFetchDoesNotDispatch(t *testing.T) {
	for _, method := range []string{"ScrapeURL", "Search"} {
		t.Run(method, func(t *testing.T) {
			s := newScraper(&models.ScraperSettings{Enabled: true, RateLimit: 1000}, nil, models.FlareSolverrConfig{})
			s.Client.SetRetryCount(0)
			calls := 0
			s.Client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				return nil, errors.New("canceled request reached transport")
			}))
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			var result *models.ScraperResult
			var err error
			if method == "ScrapeURL" {
				result, err = s.ScrapeURL(ctx, "https://adult.contents.fc2.com/article/1234567/")
			} else {
				result, err = s.Search(ctx, "FC2-PPV-1234567")
			}
			require.ErrorIs(t, err, context.Canceled)
			assert.Nil(t, result)
			assert.Zero(t, calls, "the positive-delay limiter must honor pre-cancellation before transport dispatch")
		})
	}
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
				result, err = s.Search(context.Background(), "https://adult.contents.fc2.com/article/1234567/")
			} else {
				result, err = s.ScrapeURL(context.Background(), "https://adult.contents.fc2.com/article/1234567/")
			}
			require.Nil(t, result)
			require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
			require.Equal(t, 1, calls)
		})
	}
}

func TestRatingSkipsMalformedAndIncompleteStructuredData(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<script type="application/ld+json"> </script><script type="application/ld+json">broken</script><script type="application/ld+json">{}</script><script type="application/ld+json">{"aggregateRating":[]}</script><script type="application/ld+json">{"aggregateRating":{"ratingValue":0,"reviewCount":0}}</script><script type="application/ld+json">{"aggregateRating":{"ratingValue":4.5,"reviewCount":12}}</script><script type="application/ld+json">{"aggregateRating":{"ratingValue":1,"reviewCount":2}}</script>`))
	require.NoError(t, err)
	require.Equal(t, &models.Rating{Score: 4.5, Votes: 12}, extractRating(doc))
	require.Empty(t, normalizeURL("http://%", "https://fc2.com"))
	require.Empty(t, normalizeURL("/image.jpg", "http://%"))
}

func TestInfoAndScreenshotFiltering(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<div class="items_article_softDevice"><p>unrelated</p><p>Runtime</p></div><div class="items_article_SampleImagesArea"><a href=""></a><a href="/one.jpg"></a><a href="/one.jpg"></a></div>`))
	require.NoError(t, err)
	require.Empty(t, extractInfoValue(doc, " "))
	require.Equal(t, "Runtime", extractInfoValue(doc, "Runtime"))
	require.Equal(t, []string{"https://fc2.com/one.jpg"}, extractScreenshotURLs(doc, "https://fc2.com"))
}

func TestSearchKeepsArticleURLAndIDContract(t *testing.T) {
	for _, tc := range []struct {
		name    string
		base    string
		input   string
		wantURL string
	}{
		{
			name:    "canonical ID with surrounding space",
			base:    " https://mirror.invalid/catalog/ ",
			input:   "  FC2-PPV-1234567  ",
			wantURL: "https://mirror.invalid/catalog/article/1234567/",
		},
		{
			name:    "article URL is an ID source",
			base:    "https://mirror.invalid:8443/catalog%2Farchive",
			input:   "https://contents.fc2.com/article/1234567/?label=sample%20title",
			wantURL: "https://mirror.invalid:8443/catalog%2Farchive/article/1234567/",
		},
		{
			name:    "alternate catalog link with explicit token",
			base:    "http://[::1]:8080/demo%20catalog",
			input:   "https://catalog.invalid:9443/items/FC2-PPV-1234567?label=sample%20title",
			wantURL: "http://[::1]:8080/demo%20catalog/article/1234567/",
		},
		{
			name:  "encoded article digits are not canonical input",
			base:  "https://mirror.invalid/catalog/",
			input: "https://contents.fc2.com/article/%31%32%33%34%35%36%37/",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: tc.base}, nil, models.FlareSolverrConfig{})
			s.Client.SetRetryCount(0)
			calls := 0
			s.Client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, http.MethodGet, req.Method)
				require.Equal(t, tc.wantURL, req.URL.String())
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/html"}},
					Body: io.NopCloser(strings.NewReader(
						`<title>Fixture title</title><p>商品ID: FC2 PPV 1234567</p>`)),
				}, nil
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
			require.NotNil(t, result)
			require.Equal(t, 1, calls)
			require.Equal(t, tc.wantURL, result.SourceURL)
			require.Equal(t, "FC2-PPV-1234567", result.ID)
			require.Equal(t, "Fixture title", result.Title)
		})
	}
}

func TestScraper_ResolveDownloadProxyForHost_Uncovered(t *testing.T) {
	dlProxy := &models.ProxyConfig{Enabled: true, Profile: "dl"}
	s := newScraper(&models.ScraperSettings{Enabled: true, DownloadProxy: dlProxy}, nil, models.FlareSolverrConfig{})

	t.Run("fc2.com returns proxy", func(t *testing.T) {
		dl, _, ok := s.ResolveDownloadProxyForHost("fc2.com")
		assert.True(t, ok)
		assert.Equal(t, dlProxy, dl)
	})
	t.Run("subdomain of fc2.com returns proxy", func(t *testing.T) {
		_, _, ok := s.ResolveDownloadProxyForHost("adult.contents.fc2.com")
		assert.True(t, ok)
	})
	t.Run("unrelated host returns false", func(t *testing.T) {
		_, _, ok := s.ResolveDownloadProxyForHost("example.com")
		assert.False(t, ok)
	})
	t.Run("empty host returns false", func(t *testing.T) {
		_, _, ok := s.ResolveDownloadProxyForHost("")
		assert.False(t, ok)
	})
}

// TestParseRuntimeV3 tests parseRuntime with various formats
func TestParseRuntimeV3(t *testing.T) {
	tests := []struct {
		input string
		want  int
	}{
		{"1:30:00", 90},
		{"45:30", 46},
		{"120 minutes", 120},
		{"90min", 90},
		{"", 0},
		{"invalid", 0},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, parseRuntime(tt.input))
	}
}
