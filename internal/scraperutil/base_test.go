package scraperutil

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/encoding"
	"golang.org/x/text/transform"
)

func TestMatchesHostSuffixAndURLMatchesHost(t *testing.T) {
	assert.False(t, MatchesHostSuffix("", "example.com"))
	assert.False(t, MatchesHostSuffix("example.com", "", "other.com"))
	assert.True(t, MatchesHostSuffix("EXAMPLE.COM", "example.com"))
	assert.True(t, MatchesHostSuffix("sub.example.com", "example.com"))
	assert.False(t, MatchesHostSuffix("notexample.com", "example.com"))

	assert.True(t, URLMatchesHost("https://www.dmm.co.jp/mono/dvd/", "dmm.co.jp", "dmm.com"))
	assert.False(t, URLMatchesHost("https://libredmm.com/movies/1", "dmm.co.jp", "dmm.com"))
	assert.False(t, URLMatchesHost("://bad-url", "dmm.co.jp"))
}

func TestResolveDownloadProxyForHost(t *testing.T) {
	dlProxy := &models.ProxyConfig{Enabled: true, Profile: "dl"}
	scrapeProxy := &models.ProxyConfig{Enabled: true, Profile: "scrape"}
	settings := &models.ScraperSettings{DownloadProxy: dlProxy, Proxy: scrapeProxy}

	gotDL, gotScrape, ok := ResolveDownloadProxyForHost("cdn.example.com", settings, "example.com")
	assert.True(t, ok)
	assert.Equal(t, dlProxy, gotDL)
	assert.Equal(t, scrapeProxy, gotScrape)

	gotDL, gotScrape, ok = ResolveDownloadProxyForHost("other.org", settings, "example.com")
	assert.False(t, ok)
	assert.Nil(t, gotDL)
	assert.Nil(t, gotScrape)

	gotDL, gotScrape, ok = ResolveDownloadProxyForHost("example.com", nil, "example.com")
	assert.False(t, ok)
	assert.Nil(t, gotDL)
	assert.Nil(t, gotScrape)
}

func TestFetchHTML(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<html><body>hello</body></html>"))
		case "/cf":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<html><title>Just a moment...</title><body>cf-browser-verification</body></html>"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := resty.New()
	limiter := ratelimit.NewLimiter(0)

	html, status, err := FetchHTML(context.Background(), limiter, client, srv.URL+"/ok", "TestSite", true)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, html, "hello")

	html, status, err = FetchHTML(context.Background(), nil, client, srv.URL+"/cf", "TestSite", true)
	assert.Empty(t, html)
	assert.Equal(t, http.StatusOK, status)
	var scraperErr *models.ScraperError
	require.ErrorAs(t, err, &scraperErr)
	assert.Equal(t, models.ScraperErrorKindBlocked, scraperErr.Kind)

	html, status, err = FetchHTML(context.Background(), nil, client, srv.URL+"/cf", "TestSite", false)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, html, "Just a moment")

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err = FetchHTML(canceledCtx, ratelimit.NewLimiter(10), client, srv.URL+"/ok", "TestSite", true)
	assert.ErrorIs(t, err, context.Canceled)

	errClient := resty.New().SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("network down")
	}))
	_, _, err = FetchHTML(context.Background(), nil, errClient, srv.URL+"/ok", "TestSite", true)
	require.Error(t, err)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestFetchDocument(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<html><title>ok</title></html>"))
		case "/deep":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(strings.Repeat("<dl>", 511)))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := resty.New()

	doc, html, err := FetchDocument(context.Background(), nil, client, srv.URL+"/ok", "TestSite", true)
	require.NoError(t, err)
	assert.Equal(t, "ok", doc.Find("title").Text())
	assert.Contains(t, html, "<title>ok</title>")

	_, _, err = FetchDocument(context.Background(), nil, client, srv.URL+"/missing", "TestSite", true)
	var scraperErr *models.ScraperError
	require.ErrorAs(t, err, &scraperErr)
	assert.Equal(t, models.ScraperErrorKindNotFound, scraperErr.Kind)

	_, _, err = FetchDocument(context.Background(), nil, client, srv.URL+"/deep", "TestSite", true)
	require.ErrorContains(t, err, "failed to parse TestSite detail page:")

	errClient := resty.New().SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("network down")
	}))
	_, _, err = FetchDocument(context.Background(), nil, errClient, srv.URL+"/ok", "TestSite", true)
	require.ErrorContains(t, err, "failed to fetch TestSite detail page:")
}

func TestClassifyProbeError(t *testing.T) {
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	sentinel := errors.New("generic failure")
	abort, err := ClassifyProbeError(canceledCtx, "TestSite", 0, sentinel)
	assert.True(t, abort)
	assert.ErrorIs(t, err, sentinel)

	blocked := models.NewScraperStatusError("TestSite", http.StatusForbidden, "blocked")
	abort, err = ClassifyProbeError(context.Background(), "TestSite", 0, blocked)
	assert.True(t, abort)
	assert.ErrorIs(t, err, blocked)

	limited := models.NewScraperStatusError("TestSite", http.StatusTooManyRequests, "limited")
	abort, err = ClassifyProbeError(context.Background(), "TestSite", 0, limited)
	assert.True(t, abort)
	assert.ErrorIs(t, err, limited)

	abort, err = ClassifyProbeError(context.Background(), "TestSite", 0, sentinel)
	assert.False(t, abort)
	assert.ErrorIs(t, err, sentinel)

	for _, status := range []int{http.StatusForbidden, http.StatusUnavailableForLegalReasons, http.StatusTooManyRequests} {
		abort, err = ClassifyProbeError(context.Background(), "TestSite", status, nil)
		assert.True(t, abort)
		var scraperErr *models.ScraperError
		require.ErrorAs(t, err, &scraperErr)
		assert.Equal(t, status, scraperErr.StatusCode)
	}

	abort, err = ClassifyProbeError(context.Background(), "TestSite", http.StatusInternalServerError, nil)
	assert.False(t, abort)
	var scraperErr *models.ScraperError
	require.ErrorAs(t, err, &scraperErr)
	assert.Equal(t, http.StatusInternalServerError, scraperErr.StatusCode)

	for _, status := range []int{http.StatusOK, http.StatusNotFound} {
		abort, err = ClassifyProbeError(context.Background(), "TestSite", status, nil)
		assert.False(t, abort)
		assert.NoError(t, err)
	}
}

func TestBaseScraper(t *testing.T) {
	dlProxy := &models.ProxyConfig{Enabled: true, Profile: "dl"}
	scrapeProxy := &models.ProxyConfig{Enabled: true, Profile: "scrape"}
	settings := models.ScraperSettings{
		Enabled:       true,
		BaseURL:       " https://mirror.example.com/// ",
		RateLimit:     25,
		Proxy:         scrapeProxy,
		DownloadProxy: dlProxy,
		Cookies:       map[string]string{"k": "v"},
	}
	client := resty.New()
	result := &httpclient.ScraperClientResult{
		Client:       client,
		ProxyEnabled: true,
		ProxyProfile: &models.ProxyProfile{URL: "http://user:pass@proxy.example.com:8080"},
	}

	base := NewBaseScraper("Example", "https://default.example.com", &settings, result)
	assert.True(t, base.IsEnabled())
	assert.Same(t, client, base.Client)
	assert.Equal(t, "https://mirror.example.com", base.BaseURL)
	require.NotNil(t, base.RateLimiter)
	assert.NoError(t, base.Close())
	assert.Same(t, dlProxy, base.Settings.DownloadProxy)
	assert.Same(t, scrapeProxy, base.Settings.Proxy)

	cfg := base.Config()
	require.NotNil(t, cfg)
	assert.Equal(t, "v", cfg.Cookies["k"])
	cfg.Cookies["k"] = "caller-mutated"
	assert.Equal(t, "v", base.Config().Cookies["k"])

	noLog := NewBaseScraper("", "", &models.ScraperSettings{}, &httpclient.ScraperClientResult{Client: client})
	assert.False(t, noLog.IsEnabled())
	assert.Equal(t, "", noLog.BaseURL)
}

func TestNormalizeLanguage(t *testing.T) {
	testCases := []struct {
		name  string
		input string
		want  string
	}{
		{"ja lowercase", "ja", "ja"},
		{"ja uppercase", "JA", "ja"},
		{"ja mixed case", "Ja", "ja"},
		{"ja with whitespace", " ja ", "ja"},
		{"en lowercase", "en", "en"},
		{"en uppercase", "EN", "en"},
		{"en mixed case", "En", "en"},
		{"zh", "zh", "zh"},
		{"zh uppercase", "ZH", "zh"},
		{"cn maps to zh", "cn", "zh"},
		{"cn uppercase", "CN", "zh"},
		{"tw maps to zh", "tw", "zh"},
		{"tw uppercase", "TW", "zh"},
		{"empty defaults to en", "", "en"},
		{"unknown language defaults to en", "fr", "en"},
		{"korean defaults to en", "ko", "en"},
		{"japanese word defaults to en", " japanese", "en"},
		{"english word defaults to en", " english", "en"},

		{"variant1 - r18dev binary ja check", "ja", "ja"},
		{"variant1 - r18dev non-ja returns en", "en", "en"},

		{"variant2 - javbus three-way en", "en", "en"},
		{"variant2 - javbus three-way ja", "ja", "ja"},
		{"variant2 - javbus three-way zh", "zh", "zh"},
		{"variant2 - javbus cn to zh", "cn", "zh"},

		{"variant3 - caribbeancom en returns en", "en", "en"},
		{"variant3 - caribbeancom non-en defaults to en (not ja)", "ja", "ja"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := NormalizeLanguage(tc.input)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestParseDate(t *testing.T) {
	testCases := []struct {
		name  string
		input string
		want  *time.Time
	}{
		{"ISO format", "2024-01-15", datePtr(2024, 1, 15)},
		{"slash format", "2024/01/15", datePtr(2024, 1, 15)},
		{"dot format", "2024.01.15", datePtr(2024, 1, 15)},
		{"US format MM-DD-YYYY", "01-15-2024", datePtr(2024, 1, 15)},
		{"empty string", "", nil},
		{"invalid date", "not a date", nil},
		{"whitespace tolerance", "  2024-01-15  ", datePtr(2024, 1, 15)},
		{"whitespace with tabs", "2024-01-15\t", datePtr(2024, 1, 15)},
		{"date with trailing text", "2024-01-15 extra", nil},
		{"single digit month", "2024-1-05", nil},
		{"year only", "2024", nil},
		{"ISO with different date", "2023-12-31", datePtr(2023, 12, 31)},
		{"feb 29 leap year", "2024-02-29", datePtr(2024, 2, 29)},

		{"variant1 - javbus ISO", "2024-01-15", datePtr(2024, 1, 15)},
		{"variant1 - javbus slash", "2024/01/15", datePtr(2024, 1, 15)},
		{"variant1 - javbus dot", "2024.01.15", datePtr(2024, 1, 15)},

		{"variant2 - aventertainment US format", "01-15-2024", datePtr(2024, 1, 15)},

		{"date with non-breaking space", "2024\u00a0-\u00a001\u00a0-\u00a015", nil},
		{"date with tabs around", "\t2024-01-15\t", datePtr(2024, 1, 15)},
		{"slash format with whitespace", " 2024/01/15 ", datePtr(2024, 1, 15)},
		{"dot format with whitespace", "2024.01.15 ", datePtr(2024, 1, 15)},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseDate(tc.input)
			if tc.want == nil {
				assert.Nil(t, got)
			} else {
				assert.NotNil(t, got)
				assert.Equal(t, tc.want.Year(), got.Year())
				assert.Equal(t, tc.want.Month(), got.Month())
				assert.Equal(t, tc.want.Day(), got.Day())
			}
		})
	}
}

func TestResolveURL(t *testing.T) {
	testCases := []struct {
		name string
		base string
		raw  string
		want string
	}{
		{"empty string returns empty", "https://example.com", "", ""},
		{"absolute https URL passthrough", "https://example.com", "https://other.com/page", "https://other.com/page"},
		{"absolute http URL passthrough", "https://example.com", "http://other.com/page", "http://other.com/page"},
		{"protocol-relative URL", "https://example.com", "//cdn.example.com/img.jpg", "https://cdn.example.com/img.jpg"},
		{"absolute path resolved against base", "https://example.com/page/item", "/img/photo.jpg", "https://example.com/img/photo.jpg"},
		{"absolute path with base trailing slash", "https://example.com/", "/img/photo.jpg", "https://example.com/img/photo.jpg"},
		{"relative path resolved against base", "https://example.com/dir/", "photo.jpg", "https://example.com/dir/photo.jpg"},
		{"relative path with subdirectory", "https://example.com/dir/sub/", "photo.jpg", "https://example.com/dir/sub/photo.jpg"},
		{"base URL with query string", "https://example.com/page?q=test", "/img/photo.jpg", "https://example.com/img/photo.jpg"},
		{"raw URL with whitespace", "https://example.com", "  https://other.com/img.jpg  ", "https://other.com/img.jpg"},
		{"base URL with port", "https://example.com:8080", "/img/photo.jpg", "https://example.com:8080/img/photo.jpg"},

		{"variant1 - javbus style absolute path clears query", "https://example.com/page?q=1", "/img/photo.jpg", "https://example.com/img/photo.jpg"},
		{"variant1 - javbus style relative path", "https://example.com/dir/page", "photo.jpg", "https://example.com/dir/photo.jpg"},

		{"variant2 - javdb string concat absolute path", "https://example.com", "/img/photo.jpg", "https://example.com/img/photo.jpg"},

		{"variant3 - aventertainment ResolveReference relative", "https://example.com/dir/", "photo.jpg", "https://example.com/dir/photo.jpg"},

		{"whitespace only raw returns empty", "https://example.com/foo/bar", "   ", ""},
		{"parent directory traversal", "https://example.com/foo/bar", "../baz", "https://example.com/baz"},
		{"absolute path clears fragment", "https://example.com/page#section", "/img/photo.jpg", "https://example.com/img/photo.jpg"},
		{"relative path without trailing slash", "https://example.com/dir/page", "photo.jpg", "https://example.com/dir/photo.jpg"},
		{"libredmm style relative path", "https://example.com/foo/bar", "qux", "https://example.com/foo/qux"},

		{"caribbeancom fragment cleared on absolute path", "https://example.com/page#anchor", "/img/photo.jpg", "https://example.com/img/photo.jpg"},

		{"javbus absolute path clears query", "https://www.javbus.com/en/ABC-123?page=2", "/pics/1.jpg", "https://www.javbus.com/pics/1.jpg"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveURL(tc.base, tc.raw)
			assert.Equal(t, tc.want, got)
		})
	}
}

func datePtr(year int, month time.Month, day int) *time.Time {
	t := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	return &t
}

func TestNormalizeID(t *testing.T) {
	testCases := []struct {
		name  string
		input string
		want  string
	}{
		{"standard format", "IPX-123", "ipx123"},
		{"with spaces and underscores", "  ABC_456  ", "abc456"},
		{"empty string", "", ""},
		{"whitespace only", "   ", ""},
		{"mixed case with hyphens", "ABC-123-def", "abc123def"},
		{"already normalized", "abc123", "abc123"},
		{"special characters", "IPX!@#123", "ipx123"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := NormalizeID(tc.input)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestParseLabelNumber(t *testing.T) {
	testCases := []struct {
		input, label, number string
		ok                   bool
	}{
		{"STAR-835", "star", "835", true},
		{" star835 ", "star", "835", true},
		{"KMDS-00078", "kmds", "078", true},
		{"ABP-12", "abp", "012", true},
		{"SDDE-1234", "sdde", "1234", true},
		{"1star00835", "star", "835", true},
		{"118abf194", "abf", "194", true},
		{"1stars00138", "stars", "138", true},
		{"h_1472smkcx003", "smkcx", "003", true},
		{"300MIUM-123", "", "", false},
		{"FC2-PPV-123", "", "", false},
		{"", "", "", false},
	}
	for _, tc := range testCases {
		label, number, ok := ParseLabelNumber(tc.input)
		assert.Equal(t, tc.ok, ok, tc.input)
		assert.Equal(t, tc.label, label, tc.input)
		assert.Equal(t, tc.number, number, tc.input)
	}
}

func TestHasJapanese(t *testing.T) {
	testCases := []struct {
		name  string
		input string
		want  bool
	}{
		{"english only", "hello", false},
		{"hiragana", "こんにちは", true},
		{"kanji", "漢字", true},
		{"katakana", "カタカナ", true},
		{"mixed japanese and english", "hello世界", true},
		{"empty string", "", false},
		{"numbers only", "12345", false},
		{"latin with accents", "café", false},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := HasJapanese(tc.input)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestIsHTTPURL(t *testing.T) {
	testCases := []struct {
		name  string
		input string
		want  bool
	}{
		{"https url", "https://example.com", true},
		{"http url with path", "http://test.com/path", true},
		{"ftp scheme", "ftp://bad.com", false},
		{"not a url", "not a url", false},
		{"empty string", "", false},
		{"url with whitespace", "  https://example.com  ", true},
		{"scheme only no host", "https://", false},
		{"javascript scheme", "javascript:alert(1)", false},
		{"url with query", "https://example.com?q=test", true},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := IsHTTPURL(tc.input)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestRegisterModule_ValidModule(t *testing.T) {
	reg := NewScraperRegistry()
	reg.Register(ScraperRegistration{
		Name:        "test-scraper",
		Description: "Test test-scraper",
		Constructor: func(deps ScraperDeps) (models.Scraper, error) {
			return nil, nil
		},
		ValidateFn: func(ss *models.ScraperSettings) error { return nil },
		Options:    []models.ScraperOption{},
		Defaults:   models.ScraperSettings{},
		Priority:   50,
	})

	assert.NotNil(t, reg.GetValidateFn("test-scraper"))
	_, exists := reg.GetOptions("test-scraper")
	assert.True(t, exists)
}

func TestGetDefaults(t *testing.T) {
	reg := NewScraperRegistry()

	defaults := reg.GetDefaults()
	assert.Empty(t, defaults)

	reg.Register(ScraperRegistration{
		Name:     "with-defaults",
		Defaults: models.ScraperSettings{Enabled: true},
		Priority: 100,
	})

	defaults = reg.GetDefaults()
	assert.Len(t, defaults, 1)
	assert.Equal(t, 100, defaults["with-defaults"].Priority)
}

func TestResetConstructors(t *testing.T) {
	reg := NewScraperRegistry()
	reg.Register(ScraperRegistration{
		Name:        "to-reset",
		Constructor: ScraperConstructor(func(deps ScraperDeps) (models.Scraper, error) { return nil, nil }),
	})

	reg = NewScraperRegistry()

	_, exists := reg.GetScraperConstructor("to-reset")
	assert.False(t, exists)
}

func TestOptionBuilders(t *testing.T) {
	rl := RateLimitOption()
	assert.Equal(t, "rate_limit", rl.Key)
	assert.Equal(t, "Rate Limit", rl.Label)
	assert.Equal(t, "Delay between requests in milliseconds to avoid rate limiting", rl.Description)
	assert.Equal(t, "number", rl.Type)
	assert.Nil(t, rl.Default)
	require.NotNil(t, rl.Min)
	assert.Equal(t, 0, *rl.Min)
	require.NotNil(t, rl.Max)
	assert.Equal(t, 5000, *rl.Max)
	assert.Equal(t, "ms", rl.Unit)

	drl := DefaultRateLimitOption(1000, 60000)
	assert.Equal(t, "rate_limit", drl.Key)
	assert.Equal(t, "Delay between requests in milliseconds", drl.Description)
	assert.Equal(t, 1000, drl.Default)
	assert.Equal(t, 0, *drl.Min)
	assert.Equal(t, 60000, *drl.Max)
	assert.Equal(t, "ms", drl.Unit)

	base := BaseURLOption("Example base URL", "")
	assert.Equal(t, "base_url", base.Key)
	assert.Equal(t, "Base URL", base.Label)
	assert.Equal(t, "Example base URL", base.Description)
	assert.Equal(t, "string", base.Type)
	assert.Nil(t, base.Default)

	baseDefault := BaseURLOption("Example base URL", "https://example.com")
	assert.Equal(t, "https://example.com", baseDefault.Default)

	lang := LanguageOption("en",
		models.ScraperChoice{Value: "en", Label: "English"},
		models.ScraperChoice{Value: "ja", Label: "Japanese"},
	)
	assert.Equal(t, "language", lang.Key)
	assert.Equal(t, "Language", lang.Label)
	assert.Equal(t, "Language for metadata fields", lang.Description)
	assert.Equal(t, "select", lang.Type)
	assert.Equal(t, "en", lang.Default)
	assert.Len(t, lang.Choices, 2)
}

func TestValidateLanguage(t *testing.T) {
	require.NoError(t, ValidateLanguage("s", "", "en", "ja"))
	require.NoError(t, ValidateLanguage("s", "en", "en", "ja"))
	require.NoError(t, ValidateLanguage("s", "ja", "en", "ja"))
	assert.EqualError(t, ValidateLanguage("aventertainment", "fr", "en", "ja"), "aventertainment: language must be 'en' or 'ja', got \"fr\"")
	assert.EqualError(t, ValidateLanguage("javbus", "fr", "en", "ja", "zh"), "javbus: language must be 'en', 'ja', or 'zh', got \"fr\"")
	assert.EqualError(t, ValidateLanguage("javlibrary", "fr", "en", "ja", "cn", "tw"), "javlibrary: language must be 'en', 'ja', 'cn', or 'tw', got \"fr\"")
}

func TestRedactSourceURL(t *testing.T) {
	assert.Equal(t, "://bad", RedactSourceURL("://bad"))
	assert.Equal(t, "https://example.com/search?id=ABC-123&keyword=test", RedactSourceURL("https://user:pass@example.com/search?id=ABC-123&keyword=test&token=sec&code=123&X-Amz-Signature=sig#frag"))
	assert.Equal(t, "https://example.com/video", RedactSourceURL("https://example.com/video?sid=abc&jwt=xyz"))
}

func TestResolveURLReferenceContract(t *testing.T) {
	cases := []struct{ name, base, raw, want string }{
		{"query only", "https://example.com/dir/page?old=1#old", "?new=2", "https://example.com/dir/page?new=2"},
		{"empty query", "https://example.com/dir/page?old=1#old", "?", "https://example.com/dir/page?"},
		{"fragment only", "https://example.com/dir/page?old=1#old", "#new", "https://example.com/dir/page?old=1#new"},
		{"escaped relative", "https://example.com/dir/page", "../a%2Fb?q=%2F#part", "https://example.com/a%2Fb?q=%2F#part"},
		{"absolute other scheme", "https://example.com/dir/page", "ftp://cdn.example.com/a/../b", "ftp://cdn.example.com/b"},
		{"opaque reference", "https://example.com/dir/page", "mailto:user@example.com", "mailto:user@example.com"},
		{"opaque base", "mailto:user@example.com?old=1", "#part", "mailto:user@example.com?old=1#part"},
		{"relative base", "dir/page", "../image.jpg", "/image.jpg"},
		{"empty base", "", "image.jpg", "/image.jpg"},
		{"malformed base", "https://[", "  image.jpg  ", "image.jpg"},
		{"malformed reference", "https://example.com/dir/page", "  bad%zz  ", "bad%zz"},
		{"malformed absolute passthrough", "https://[", "https://other.com/%zz", "https://other.com/%zz"},
		{"protocol relative passthrough", "https://[", "//other.com/%zz", "https://other.com/%zz"},
		{"root path resolves query and fragment", "https://example.com/dir?q=1#old", "/image.jpg?q=2#part", "https://example.com/image.jpg?q=2#part"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { require.Equal(t, tc.want, ResolveURL(tc.base, tc.raw)) })
	}
}

type failingHTMLTransformer struct{ transform.NopResetter }

func (failingHTMLTransformer) Transform(_, _ []byte, _ bool) (int, int, error) {
	return 0, 0, errors.New("synthetic decode error")
}

type failingHTMLEncoding struct{}

func (failingHTMLEncoding) NewDecoder() *encoding.Decoder {
	return &encoding.Decoder{Transformer: failingHTMLTransformer{}}
}

func (failingHTMLEncoding) NewEncoder() *encoding.Encoder {
	return encoding.Nop.NewEncoder()
}

func TestDecodeHTMLResponse_DecoderErrorFallback(t *testing.T) {
	orig := determineHTMLEncoding
	t.Cleanup(func() { determineHTMLEncoding = orig })
	determineHTMLEncoding = func([]byte, string) (encoding.Encoding, string, bool) {
		return failingHTMLEncoding{}, "synthetic", true
	}

	header := http.Header{"Content-Type": {"text/html; charset=utf-8"}}
	resp := (&resty.Response{RawResponse: &http.Response{Header: header}}).SetBody([]byte("raw-fallback"))
	require.Equal(t, "raw-fallback", DecodeHTMLResponse(resp))
}

func TestRegistrationCatalog_PrioritiesTiebreaker(t *testing.T) {
	cat := newregistrationCatalog()
	cat.Register(ScraperRegistration{Name: "beta", Priority: 2})
	cat.Register(ScraperRegistration{Name: "alpha", Priority: 2})

	priorities := cat.Priorities()
	require.Len(t, priorities, 2)
	assert.Equal(t, "alpha", priorities[0])
	assert.Equal(t, "beta", priorities[1])
}

func TestScraperRegistry_Uncovered(t *testing.T) {
	reg := NewScraperRegistry()

	t.Run("Get returns false for unregistered", func(t *testing.T) {
		_, ok := reg.Get("nonexistent")
		assert.False(t, ok)
	})

	t.Run("Names returns empty for no registrations", func(t *testing.T) {
		names := reg.Names()
		assert.Empty(t, names)
	})

	t.Run("Priorities returns empty for no registrations", func(t *testing.T) {
		priorities := reg.Priorities()
		assert.Empty(t, priorities)
	})

	t.Run("IsRegistered returns false for unregistered", func(t *testing.T) {
		assert.False(t, reg.IsRegistered("nonexistent"))
	})

	t.Run("Names returns registered names", func(t *testing.T) {
		reg.Register(ScraperRegistration{Name: "test1", Priority: 1})
		reg.Register(ScraperRegistration{Name: "test2", Priority: 2})
		names := reg.Names()
		assert.Len(t, names, 2)
		assert.Contains(t, names, "test1")
		assert.Contains(t, names, "test2")
	})

	t.Run("Priorities returns sorted names", func(t *testing.T) {
		priorities := reg.Priorities()
		require.Len(t, priorities, 2)
		assert.Equal(t, "test2", priorities[0])
		assert.Equal(t, "test1", priorities[1])
	})

	t.Run("IsRegistered returns true for registered", func(t *testing.T) {
		assert.True(t, reg.IsRegistered("test1"))
	})

	t.Run("Get returns registration", func(t *testing.T) {
		r, ok := reg.Get("test1")
		require.True(t, ok)
		assert.Equal(t, "test1", r.Name)
	})

	t.Run("GetAllDefaults", func(t *testing.T) {
		settings := reg.GetAllDefaults()
		assert.NotNil(t, settings)
	})

	t.Run("GetAllDefaults", func(t *testing.T) {
		defaults := reg.GetAllDefaults()
		assert.NotNil(t, defaults)
	})

}
