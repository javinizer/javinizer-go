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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestHostMatchingAndDownloadProxy(t *testing.T) {
	assert.False(t, MatchesHostSuffix("", "example.com"))
	assert.False(t, MatchesHostSuffix("example.com", "", "other.com"))
	assert.True(t, MatchesHostSuffix("EXAMPLE.COM", "example.com"))
	assert.True(t, MatchesHostSuffix("sub.example.com", "example.com"))
	assert.False(t, MatchesHostSuffix("notexample.com", "example.com"))
	assert.True(t, URLMatchesHost("https://www.dmm.co.jp/mono/dvd/", "dmm.co.jp", "dmm.com"))
	assert.False(t, URLMatchesHost("https://libredmm.com/movies/1", "dmm.co.jp", "dmm.com"))
	assert.False(t, URLMatchesHost("://bad-url", "dmm.co.jp"))

	dl := &models.ProxyConfig{Enabled: true, Profile: "dl"}
	sc := &models.ProxyConfig{Enabled: true, Profile: "scrape"}
	s := &models.ScraperSettings{DownloadProxy: dl, Proxy: sc}

	gotDL, gotSC, ok := ResolveDownloadProxyForHost("cdn.example.com", s, "example.com")
	assert.True(t, ok)
	assert.Equal(t, dl, gotDL)
	assert.Equal(t, sc, gotSC)

	for _, tc := range []struct {
		host string
		cfg  *models.ScraperSettings
	}{{"other.org", s}, {"example.com", nil}} {
		gotDL, gotSC, ok = ResolveDownloadProxyForHost(tc.host, tc.cfg, "example.com")
		assert.False(t, ok)
		assert.Nil(t, gotDL)
		assert.Nil(t, gotSC)
	}
}

func TestFetchHTMLAndDocument(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/ok":
			_, _ = w.Write([]byte("<html><title>ok</title><body>hello</body></html>"))
		case "/cf":
			_, _ = w.Write([]byte("<html><title>Just a moment...</title><body>cf-browser-verification</body></html>"))
		case "/deep":
			_, _ = w.Write([]byte(strings.Repeat("<dl>", 511)))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := resty.New()
	errClient := resty.New().SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("network down")
	}))

	html, status, err := FetchHTML(context.Background(), ratelimit.NewLimiter(0), client, srv.URL+"/ok", "TestSite", true)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, html, "hello")

	html, status, err = FetchHTML(context.Background(), nil, client, srv.URL+"/cf", "TestSite", true)
	assert.Empty(t, html)
	assert.Equal(t, http.StatusOK, status)
	var se *models.ScraperError
	require.ErrorAs(t, err, &se)
	assert.Equal(t, models.ScraperErrorKindBlocked, se.Kind)

	html, status, err = FetchHTML(context.Background(), nil, client, srv.URL+"/cf", "TestSite", false)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, html, "Just a moment")

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err = FetchHTML(canceledCtx, ratelimit.NewLimiter(10), client, srv.URL+"/ok", "TestSite", true)
	assert.ErrorIs(t, err, context.Canceled)
	_, _, err = FetchHTML(context.Background(), nil, errClient, srv.URL+"/ok", "TestSite", true)
	require.Error(t, err)

	doc, html, err := FetchDocument(context.Background(), nil, client, srv.URL+"/ok", "TestSite", true)
	require.NoError(t, err)
	assert.Equal(t, "ok", doc.Find("title").Text())
	assert.Contains(t, html, "<title>ok</title>")

	_, _, err = FetchDocument(context.Background(), nil, client, srv.URL+"/missing", "TestSite", true)
	require.ErrorAs(t, err, &se)
	assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)

	_, _, err = FetchDocument(context.Background(), nil, client, srv.URL+"/deep", "TestSite", true)
	require.ErrorContains(t, err, "failed to parse TestSite detail page:")
	_, _, err = FetchDocument(context.Background(), nil, errClient, srv.URL+"/ok", "TestSite", true)
	require.ErrorContains(t, err, "failed to fetch TestSite detail page:")
}

func TestClassifyProbeError(t *testing.T) {
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	sentinel := errors.New("generic failure")
	blocked := models.NewScraperStatusError("TestSite", http.StatusForbidden, "blocked")
	limited := models.NewScraperStatusError("TestSite", http.StatusTooManyRequests, "limited")

	for _, tc := range []struct {
		ctx       context.Context
		status    int
		inErr     error
		wantAbort bool
		wantErr   error
		wantCode  int
	}{
		{canceledCtx, 0, sentinel, true, sentinel, 0},
		{context.Background(), 0, blocked, true, blocked, 0},
		{context.Background(), 0, limited, true, limited, 0},
		{context.Background(), 0, sentinel, false, sentinel, 0},
		{context.Background(), http.StatusForbidden, nil, true, nil, http.StatusForbidden},
		{context.Background(), http.StatusUnavailableForLegalReasons, nil, true, nil, http.StatusUnavailableForLegalReasons},
		{context.Background(), http.StatusTooManyRequests, nil, true, nil, http.StatusTooManyRequests},
		{context.Background(), http.StatusInternalServerError, nil, false, nil, http.StatusInternalServerError},
		{context.Background(), http.StatusOK, nil, false, nil, 0},
		{context.Background(), http.StatusNotFound, nil, false, nil, 0},
	} {
		abort, err := ClassifyProbeError(tc.ctx, "TestSite", tc.status, tc.inErr)
		assert.Equal(t, tc.wantAbort, abort)
		switch {
		case tc.wantErr != nil:
			assert.ErrorIs(t, err, tc.wantErr)
		case tc.wantCode != 0:
			var se *models.ScraperError
			require.ErrorAs(t, err, &se)
			assert.Equal(t, tc.wantCode, se.StatusCode)
		default:
			assert.NoError(t, err)
		}
	}
}

func TestBaseScraperAndOptionBuilders(t *testing.T) {
	dl := &models.ProxyConfig{Enabled: true, Profile: "dl"}
	sc := &models.ProxyConfig{Enabled: true, Profile: "scrape"}
	settings := models.ScraperSettings{
		Enabled: true, BaseURL: " https://mirror.example.com/// ", RateLimit: 25,
		Proxy: sc, DownloadProxy: dl, Cookies: map[string]string{"k": "v"},
	}
	client := resty.New()
	base := NewBaseScraper("Example", "https://default.example.com", &settings, &httpclient.ScraperClientResult{
		Client: client, ProxyEnabled: true, ProxyProfile: &models.ProxyProfile{URL: "http://user:pass@proxy.example.com:8080"},
	})
	assert.True(t, base.IsEnabled())
	assert.Same(t, client, base.Client)
	assert.Equal(t, "https://mirror.example.com", base.BaseURL)
	require.NotNil(t, base.RateLimiter)
	assert.NoError(t, base.Close())
	cfg := base.Config()
	require.NotNil(t, cfg)
	cfg.Cookies["k"] = "mutated"
	assert.Equal(t, "v", base.Config().Cookies["k"])

	noLog := NewBaseScraper("", "", &models.ScraperSettings{}, &httpclient.ScraperClientResult{Client: client})
	assert.False(t, noLog.IsEnabled())
	assert.Equal(t, "", noLog.BaseURL)

	rl := RateLimitOption()
	assert.Equal(t, "rate_limit", rl.Key)
	assert.Equal(t, 5000, *rl.Max)
	drl := DefaultRateLimitOption(1000, 60000)
	assert.Equal(t, 1000, drl.Default)
	assert.Equal(t, 60000, *drl.Max)
	assert.Nil(t, BaseURLOption("desc", "").Default)
	assert.Equal(t, "https://example.com", BaseURLOption("desc", "https://example.com").Default)
	lang := LanguageOption("en", models.ScraperChoice{Value: "en", Label: "English"}, models.ScraperChoice{Value: "ja", Label: "Japanese"})
	assert.Equal(t, "select", lang.Type)
	assert.Len(t, lang.Choices, 2)

	require.NoError(t, ValidateLanguage("s", "", "en", "ja"))
	require.NoError(t, ValidateLanguage("s", "ja", "en", "ja"))
	assert.EqualError(t, ValidateLanguage("aventertainment", "fr", "en", "ja"), `aventertainment: language must be 'en' or 'ja', got "fr"`)
	assert.EqualError(t, ValidateLanguage("javbus", "fr", "en", "ja", "zh"), `javbus: language must be 'en', 'ja', or 'zh', got "fr"`)
	assert.EqualError(t, ValidateLanguage("javlibrary", "fr", "en", "ja", "cn", "tw"), `javlibrary: language must be 'en', 'ja', 'cn', or 'tw', got "fr"`)

	assert.Equal(t, "://bad", RedactSourceURL("://bad"))
	assert.Equal(t, "https://example.com/search?id=ABC-123&keyword=test", RedactSourceURL("https://user:pass@example.com/search?id=ABC-123&keyword=test&token=sec&code=123&X-Amz-Signature=sig#frag"))
	assert.Equal(t, "https://example.com/video", RedactSourceURL("https://example.com/video?sid=abc&jwt=xyz"))
}

func TestNormalizeHelpersAndParsing(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"ja", "ja"}, {"JA", "ja"}, {" ja ", "ja"}, {"en", "en"}, {"EN", "en"},
		{"zh", "zh"}, {"ZH", "zh"}, {"cn", "zh"}, {"CN", "zh"}, {"tw", "zh"}, {"TW", "zh"},
		{"", "en"}, {"fr", "en"}, {"ko", "en"}, {" japanese", "en"},
	} {
		assert.Equal(t, tc.want, NormalizeLanguage(tc.in), tc.in)
	}

	datePtr := func(y int, m time.Month, d int) *time.Time {
		v := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
		return &v
	}
	for _, tc := range []struct {
		in   string
		want *time.Time
	}{
		{"2024-01-15", datePtr(2024, 1, 15)}, {"2024/01/15", datePtr(2024, 1, 15)},
		{"2024.01.15", datePtr(2024, 1, 15)}, {"01-15-2024", datePtr(2024, 1, 15)},
		{"  2024-01-15\t", datePtr(2024, 1, 15)}, {"2024-02-29", datePtr(2024, 2, 29)},
		{"", nil}, {"not a date", nil}, {"2024-01-15 extra", nil}, {"2024-1-05", nil}, {"2024", nil},
		{"2024\u00a0-\u00a001\u00a0-\u00a015", nil},
	} {
		got := ParseDate(tc.in)
		if tc.want == nil {
			assert.Nil(t, got, tc.in)
		} else {
			require.NotNil(t, got, tc.in)
			assert.Equal(t, *tc.want, *got, tc.in)
		}
	}

	for _, tc := range []struct{ in, want string }{
		{"IPX-123", "ipx123"}, {"  ABC_456  ", "abc456"}, {"", ""}, {"   ", ""},
		{"ABC-123-def", "abc123def"}, {"IPX!@#123", "ipx123"},
	} {
		assert.Equal(t, tc.want, NormalizeID(tc.in), tc.in)
	}

	for _, tc := range []struct {
		in, label, num string
		ok             bool
	}{
		{"STAR-835", "star", "835", true}, {" star835 ", "star", "835", true},
		{"KMDS-00078", "kmds", "078", true}, {"ABP-12", "abp", "012", true},
		{"SDDE-1234", "sdde", "1234", true}, {"1star00835", "star", "835", true},
		{"118abf194", "abf", "194", true}, {"1stars00138", "stars", "138", true},
		{"h_1472smkcx003", "smkcx", "003", true},
		{"300MIUM-123", "", "", false}, {"FC2-PPV-123", "", "", false}, {"", "", "", false},
	} {
		l, n, ok := ParseLabelNumber(tc.in)
		assert.Equal(t, tc.ok, ok, tc.in)
		assert.Equal(t, tc.label, l, tc.in)
		assert.Equal(t, tc.num, n, tc.in)
	}

	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"hello", false}, {"こんにちは", true}, {"漢字", true}, {"カタカナ", true},
		{"hello世界", true}, {"", false}, {"12345", false}, {"café", false},
	} {
		assert.Equal(t, tc.want, HasJapanese(tc.in), tc.in)
	}

	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"https://example.com", true}, {"http://test.com/path", true}, {"  https://example.com?q=test  ", true},
		{"ftp://bad.com", false}, {"not a url", false}, {"", false}, {"https://", false}, {"javascript:alert(1)", false},
	} {
		assert.Equal(t, tc.want, IsHTTPURL(tc.in), tc.in)
	}
}

func TestResolveURL(t *testing.T) {
	for _, tc := range []struct{ base, raw, want string }{
		{"https://example.com", "", ""},
		{"https://example.com/foo/bar", "   ", ""},
		{"https://example.com", "https://other.com/page", "https://other.com/page"},
		{"https://example.com", "http://other.com/page", "http://other.com/page"},
		{"https://example.com", "//cdn.example.com/img.jpg", "https://cdn.example.com/img.jpg"},
		{"https://example.com/page/item", "/img/photo.jpg", "https://example.com/img/photo.jpg"},
		{"https://example.com/", "/img/photo.jpg", "https://example.com/img/photo.jpg"},
		{"https://example.com/dir/", "photo.jpg", "https://example.com/dir/photo.jpg"},
		{"https://example.com/dir/page", "photo.jpg", "https://example.com/dir/photo.jpg"},
		{"https://example.com/foo/bar", "../baz", "https://example.com/baz"},
		{"https://example.com:8080/page?q=1#sec", "/img/photo.jpg", "https://example.com:8080/img/photo.jpg"},
		{"https://example.com", "  https://other.com/img.jpg  ", "https://other.com/img.jpg"},
		{"https://example.com/dir/page?old=1#old", "?new=2", "https://example.com/dir/page?new=2"},
		{"https://example.com/dir/page?old=1#old", "?", "https://example.com/dir/page?"},
		{"https://example.com/dir/page?old=1#old", "#new", "https://example.com/dir/page?old=1#new"},
		{"https://example.com/dir/page", "../a%2Fb?q=%2F#part", "https://example.com/a%2Fb?q=%2F#part"},
		{"https://example.com/dir/page", "ftp://cdn.example.com/a/../b", "ftp://cdn.example.com/b"},
		{"https://example.com/dir/page", "mailto:user@example.com", "mailto:user@example.com"},
		{"mailto:user@example.com?old=1", "#part", "mailto:user@example.com?old=1#part"},
		{"dir/page", "../image.jpg", "/image.jpg"},
		{"", "image.jpg", "/image.jpg"},
		{"https://[", "  image.jpg  ", "image.jpg"},
		{"https://example.com/dir/page", "  bad%zz  ", "bad%zz"},
		{"https://[", "https://other.com/%zz", "https://other.com/%zz"},
		{"https://[", "//other.com/%zz", "https://other.com/%zz"},
		{"https://example.com/dir?q=1#old", "/image.jpg?q=2#part", "https://example.com/image.jpg?q=2#part"},
	} {
		assert.Equal(t, tc.want, ResolveURL(tc.base, tc.raw), "%q + %q", tc.base, tc.raw)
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
func (failingHTMLEncoding) NewEncoder() *encoding.Encoder { return encoding.Nop.NewEncoder() }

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

func TestScraperRegistryCatalog(t *testing.T) {
	reg := NewScraperRegistry()
	_, ok := reg.Get("nonexistent")
	assert.False(t, ok)
	assert.Empty(t, reg.Names())
	assert.Empty(t, reg.Priorities())
	assert.False(t, reg.IsRegistered("nonexistent"))
	assert.Empty(t, reg.GetDefaults())
	assert.NotNil(t, reg.GetAllDefaults())

	reg.Register(ScraperRegistration{
		Name: "beta", Description: "Beta", Priority: 2,
		Constructor: func(ScraperDeps) (models.Scraper, error) { return nil, nil },
		ValidateFn:  func(*models.ScraperSettings) error { return nil },
		Options:     []models.ScraperOption{},
		Defaults:    models.ScraperSettings{Enabled: true},
	})
	reg.Register(ScraperRegistration{Name: "alpha", Priority: 2})
	reg.Register(ScraperRegistration{Name: "top", Priority: 100, Defaults: models.ScraperSettings{Enabled: true}})

	assert.NotNil(t, reg.GetValidateFn("beta"))
	_, exists := reg.GetOptions("beta")
	assert.True(t, exists)
	assert.True(t, reg.IsRegistered("alpha"))
	r, ok := reg.Get("beta")
	require.True(t, ok)
	assert.Equal(t, "beta", r.Name)
	assert.Len(t, reg.Names(), 3)
	assert.Equal(t, []string{"top", "alpha", "beta"}, reg.Priorities())
	assert.Equal(t, 100, reg.GetDefaults()["top"].Priority)
	assert.NotNil(t, reg.GetAllDefaults())

	fresh := NewScraperRegistry()
	_, exists = fresh.GetScraperConstructor("beta")
	assert.False(t, exists)
	_, ok = newregistrationCatalog().GetOptions("does-not-exist")
	assert.False(t, ok)
}
