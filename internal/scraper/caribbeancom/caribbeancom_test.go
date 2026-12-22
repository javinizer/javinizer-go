package caribbeancom

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/PuerkitoBio/goquery"
	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveSearchQuery(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})

	tests := []struct {
		name  string
		input string
		want  string
		ok    bool
	}{
		{name: "direct id", input: "120614-753", want: "120614-753", ok: true},
		{name: "underscore id", input: "120614_753", want: "120614-753", ok: true},
		{name: "two-digit suffix id", input: "020326_01", want: "020326-001", ok: true},
		{name: "1Pondo prefix", input: "1PONDO-060317-439", ok: false},
		{name: "1Pondo underscore suffix", input: "060317_439-1pon", ok: false},
		{name: "10Musume suffix", input: "020326_01-10MU", ok: false},
		{name: "Pacopacomama prefix", input: "pacopacomama-060317_439", ok: false},
		{name: "Caribbeancom Premium suffix", input: "060317_439-CARIBPR", ok: false},
		{name: "Muramura suffix", input: "060317_439-MURAMURA", ok: false},
		{name: "movie page url", input: "https://www.caribbeancom.com/moviepages/120614-753/index.html", want: "120614-753", ok: true},
		{name: "embedded token", input: "120614_753-carib-1080p", want: "120614-753", ok: true},
		{name: "invalid", input: "abc-123", want: "", ok: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := s.ResolveSearchQuery(tt.input)
			if ok != tt.ok || got != tt.want {
				t.Fatalf("ResolveSearchQuery(%q) = (%q, %v), want (%q, %v)", tt.input, got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestApplyLanguage(t *testing.T) {
	enSettings := models.ScraperSettings{Enabled: true, Language: "en"}
	sEn := newScraper(&enSettings, nil, models.FlareSolverrConfig{})

	jaSettings := models.ScraperSettings{Enabled: true, Language: "ja"}
	sJa := newScraper(&jaSettings, nil, models.FlareSolverrConfig{})

	enURL := sEn.applyLanguage("https://www.caribbeancom.com/moviepages/120614-753/index.html")
	if enURL != "https://en.caribbeancom.com/eng/moviepages/120614-753/index.html" {
		t.Fatalf("unexpected en URL: %s", enURL)
	}

	jaURL := sJa.applyLanguage("https://en.caribbeancom.com/eng/moviepages/120614-753/index.html")
	if jaURL != "https://www.caribbeancom.com/moviepages/120614-753/index.html" {
		t.Fatalf("unexpected ja URL: %s", jaURL)
	}
}

func TestExtractMovieID(t *testing.T) {
	tests := []struct {
		name       string
		html       string
		sourceURL  string
		fallbackID string
		want       string
	}{
		{
			name:       "from JSON",
			html:       `{"movie_id":"120614-753"}`,
			sourceURL:  "",
			fallbackID: "120614-753",
			want:       "120614-753",
		},
		{
			name:       "from URL",
			html:       "",
			sourceURL:  "https://www.caribbeancom.com/moviepages/120614-753/index.html",
			fallbackID: "120614-753",
			want:       "120614-753",
		},
		{
			name:       "from token regex",
			html:       "",
			sourceURL:  "",
			fallbackID: "120614_753",
			want:       "120614-753",
		},
		{
			name:       "fallback to normalized",
			html:       "",
			sourceURL:  "",
			fallbackID: "120614_753",
			want:       "120614-753",
		},
		{
			name:       "empty inputs",
			html:       "",
			sourceURL:  "",
			fallbackID: "",
			want:       "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, extractMovieID(tt.html, tt.sourceURL, tt.fallbackID))
		})
	}
}

func TestParseRuntime(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  int
	}{
		{name: "ISO format H M S", input: "T01H23M45S", want: 84},
		{name: "ISO format M S", input: "T00H45M30S", want: 46},
		{name: "ISO format only H", input: "T02H", want: 120},
		{name: "clock format", input: "01:23:45", want: 84},
		{name: "clock format no seconds", input: "01:23", want: 83},
		{name: "minute format", input: "123 min", want: 123},
		{name: "minute format with space", input: "123 分", want: 123},
		{name: "empty string", input: "", want: 0},
		{name: "invalid string", input: "not a time", want: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, parseRuntime(tt.input))
		})
	}
}

func TestParseReleaseDate(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "YMD format", input: "2024/01/15", want: "2024-01-15"},
		{name: "invalid YMD month", input: "2024/13/15", want: ""},
		{name: "invalid day", input: "2024/01/32", want: ""},
		{name: "empty", input: "", want: ""},
		{name: "invalid", input: "not a date", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parseReleaseDate(tt.input)
			if tt.want == "" {
				assert.Nil(t, result)
			} else {
				assert.NotNil(t, result)
				assert.Equal(t, tt.want, result.Format("2006-01-02"))
			}
		})
	}
}

func TestExtractTrailerURLDeep2_Assignment(t *testing.T) {
	html := `sample_flash_url = 'https://example.com/trailer2.swf'`
	url := extractTrailerURL(html, "https://www.caribbeancom.com")
	assert.Contains(t, url, "example.com")
}

func mustDoc(t *testing.T, html string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)
	return doc
}

func TestParseHTML_ExtractsReleaseDate(t *testing.T) {
	jsVars := `var Movie = {"movie_id":"011523-001"};`
	docHTML := `<html><body>
		<li class="movie-spec"><span class="spec-title">配信日</span><span class="spec-content">2023/01/15</span></li>
		</body></html>`
	doc := mustDoc(t, docHTML)
	result := ParseHTML(doc, jsVars, "https://www.caribbeancom.com/moviepages/011523-001/", "ja")
	assert.NotNil(t, result.ReleaseDate)
}

func charsetContractUTF16LE(s string) []byte {
	out := []byte{0xff, 0xfe}
	for _, unit := range utf16.Encode([]rune(s)) {
		var encoded [2]byte
		binary.LittleEndian.PutUint16(encoded[:], unit)
		out = append(out, encoded[:]...)
	}
	return out
}

func charsetContractScraper(body []byte, contentType string, status int, calls *int) *scraper {
	return &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Enabled:     true,
			BaseURL:     "https://www.caribbeancom.com",
			RateLimiter: ratelimit.NewLimiter(0),
			Client: resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				(*calls)++
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{contentType}}, Request: req, Body: io.NopCloser(bytes.NewReader(body))}, nil
			})),
		},
		language: "ja",
	}
}

func TestCharsetFallbackContractPublicMetadata(t *testing.T) {
	// The Japanese title is literal Shift-JIS, not an injected decoder result.
	sjisTitle := "\x83\x65\x83\x58\x83\x67"
	page := func(meta, title string) string {
		return "<html><head>" + meta + "<title>" + title + "</title></head><body><h1 itemprop=\"name\">" + title + "</h1></body></html>"
	}
	for _, tc := range []struct {
		name, contentType string
		body              []byte
		title             string
	}{
		{"header beats meta", "text/html; charset=Shift_JIS", []byte(page(`<meta charset="utf-8">`, sjisTitle)), "テスト"},
		{"meta selects Shift-JIS", "text/html", []byte(page(`<meta charset="Shift_JIS">`, sjisTitle)), "テスト"},
		{"BOM beats header", "text/html; charset=Shift_JIS", charsetContractUTF16LE(page("", "雪の映画")), "雪の映画"},
		{"unknown label defaults to Windows-1252", "text/html; charset=not-a-charset", []byte(page("", "Price \x80")), "Price €"},
		{"malformed Shift-JIS is replacement data", "text/html; charset=Shift_JIS", []byte(page("", sjisTitle+"\x82")), "テスト�"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s := charsetContractScraper(tc.body, tc.contentType, http.StatusOK, &calls)
			result, err := s.ScrapeURL(context.Background(), "https://www.caribbeancom.com/moviepages/120614-753/index.html")
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, "120614-753", result.ID)
			require.Equal(t, tc.title, result.Title)
			require.Equal(t, tc.title, result.OriginalTitle)
			require.Equal(t, "caribbeancom", result.Source)
			require.Equal(t, 1, calls)
		})
	}
}

func TestReleaseDateRequiresSixDigitCalendarDate(t *testing.T) {
	for _, id := range []string{"10124-001", "1101240-001", "023124-001", "130124-001"} {
		t.Run(id, func(t *testing.T) { require.Nil(t, parseReleaseDateFromID(id)) })
	}
	got := parseReleaseDateFromID("022924-001")
	require.NotNil(t, got)
	require.Equal(t, "2024-02-29", got.Format("2006-01-02"))
}

func TestExtractGenresFinal(t *testing.T) {
	htmlStr := `<html><body>
<li class="movie-spec"><span class="spec-title">タグ：</span><span class="spec-content">
<a>Tag1</a><a>Tag2</a><a>Tag1</a>
</span></li>
</body></html>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlStr))
	if err != nil {
		t.Fatalf("Failed to parse HTML: %v", err)
	}
	genres := extractGenres(doc)
	if len(genres) != 2 {
		t.Fatalf("expected 2 unique genres, got %d: %v", len(genres), genres)
	}
}

func TestMiss2_ScrapeURL_UnhandledURL(t *testing.T) {
	s := newCaribHTTPTScraper(httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})), true)
	_, err := s.ScrapeURL(context.Background(), "https://example.com/test")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not handled")
}

func TestMiss2_Search_CancelledContext(t *testing.T) {
	s := newCaribHTTPTScraper(httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})), true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := s.Search(ctx, "012425-001")
	require.Error(t, err)
}

// --- decodeBody ---
// (tested indirectly through fetchPageCtx)

func docFromHTMLCarib(t *testing.T, html string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)
	return doc
}

// --- extractScreenshots: non-sample excluded ---

func TestMiss2_ExtractCoverURL_Empty(t *testing.T) {
	html := `<html><body><p>Nothing</p></body></html>`
	doc := docFromHTMLCarib(t, html)
	url := extractCoverURL(doc, html, "https://www.caribbeancom.com", "")
	assert.Equal(t, "", url)
}

// --- Search: non-200 status ---

func TestMiss2_Search_Non200Status(t *testing.T) {
	searchHTML := `<html><body><a href="https://www.caribbeancom.com/moviepages/012425-001/">012425-001</a></body></html>`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RawQuery, "q=") {
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, searchHTML)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	s := newCaribHTTPTScraper(server, true)
	_, err := s.Search(context.Background(), "012425-001")
	require.Error(t, err)
}

func TestMiss_Search_Disabled(t *testing.T) {
	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      resty.New(),
			Enabled:     false,
			BaseURL:     "https://www.caribbeancom.com",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: false},
		},
		language: "ja",
	}
	_, err := s.Search(context.Background(), "012345-001")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disabled")
}

func TestMiss_Search_NotFound(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ts.Close()

	s := newCaribHTTPTScraper(ts, true)
	_, err := s.Search(context.Background(), "999999-999")
	require.Error(t, err)
}

func TestMiss_Search_InvalidIDFormat(t *testing.T) {
	s := newCaribHTTPTScraper(httptest.NewServer(nil), true)
	_, err := s.Search(context.Background(), "INVALID-ID")
	require.Error(t, err)
}

func TestMiss_Search_SoftNotFound(t *testing.T) {
	// Returns 200 but with var Movie = null
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		fmt.Fprint(w, `<html><body><script>var Movie = null;</script></body></html>`)
	}))
	defer ts.Close()

	s := newCaribHTTPTScraper(ts, true)
	_, err := s.Search(context.Background(), "012345-001")
	require.Error(t, err)
}

func TestMiss_ScrapeURL_SoftNotFound(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		fmt.Fprint(w, `<html><body><div class="error404-wrap">Not Found</div></body></html>`)
	}))
	defer ts.Close()

	s := newCaribHTTPTScraper(ts, true)
	_, err := s.ScrapeURL(context.Background(), "https://www.caribbeancom.com/moviepages/012345-001/index.html")
	require.Error(t, err)
}

func TestMiss_ScrapeURL_CannotExtractID(t *testing.T) {
	s := newCaribHTTPTScraper(httptest.NewServer(nil), true)
	_, err := s.ScrapeURL(context.Background(), "https://www.caribbeancom.com/other/page")
	require.Error(t, err)
}

func TestMiss_GetURL_EmptyID(t *testing.T) {
	s := newCaribHTTPTScraper(httptest.NewServer(nil), true)
	_, err := s.GetURL(context.Background(), "")
	require.Error(t, err)
}

func TestMiss_ResolveSearchQuery(t *testing.T) {
	s := newCaribHTTPTScraper(httptest.NewServer(nil), true)

	tests := []struct {
		input    string
		expected string
		ok       bool
	}{
		{"012345-001", "012345-001", true},
		{"012345_001", "012345-001", true},
		{"carib-012345-001", "012345-001", true},
		{"", "", false},
		{"INVALID", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			result, ok := s.ResolveSearchQuery(tt.input)
			assert.Equal(t, tt.ok, ok)
			if tt.expected != "" {
				assert.Equal(t, tt.expected, result)
			}
		})
	}
}

func TestMiss_ResolveDownloadProxyForHost(t *testing.T) {
	dlProxy := &models.ProxyConfig{Enabled: true, Profile: "dl"}
	scraperProxy := &models.ProxyConfig{Enabled: true, Profile: "sc"}
	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Settings: models.ScraperSettings{
				DownloadProxy: dlProxy,
				Proxy:         scraperProxy,
			},
		},
	}

	tests := []struct {
		host        string
		wantHandled bool
	}{
		{"caribbeancom.com", true},
		{"www.caribbeancom.com", true},
		{"en.caribbeancom.com", true},
		{"example.com", false},
		{"", false},
	}

	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			dl, _, handled := s.ResolveDownloadProxyForHost(tt.host)
			assert.Equal(t, tt.wantHandled, handled)
			if tt.wantHandled {
				assert.Equal(t, dlProxy, dl)
			}
		})
	}
}

func TestMiss_Name(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	assert.Equal(t, "caribbeancom", s.Name())
}

func TestMetadataFallbacksAndMediaFiltering(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<li class="movie-spec"><span class="spec-title">Runtime:</span> 120 minutes</li><a class="gallery-item"></a><a class="gallery-item" href="/one.jpg" data-is_sample="1"></a><a class="gallery-item" href="/one.jpg"></a><a class="gallery-item" href="/private.jpg" data-is_sample="0"></a>`))
	require.NoError(t, err)
	require.Equal(t, "Runtime: 120 minutes", extractSpecValue(doc, []string{"Runtime"}))
	require.Equal(t, []string{"https://www.caribbeancom.com/one.jpg"}, extractScreenshots(doc, "https://www.caribbeancom.com"))
	require.Nil(t, parseReleaseDateFromID("023124-123"), "nonexistent February31 must not normalize into March")
	s := &scraper{language: "ja"}
	require.Equal(t, "http://%", s.applyLanguage("http://%"))
	require.Equal(t, "https://www.caribbeancom.com:8443/", s.applyLanguage("https://en.caribbeancom.com:8443/eng"))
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
				result, err = s.Search(context.Background(), "https://www.caribbeancom.com/moviepages/120614-753/index.html")
			} else {
				result, err = s.ScrapeURL(context.Background(), "https://www.caribbeancom.com/moviepages/120614-753/index.html")
			}
			require.Nil(t, result)
			require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
			require.Equal(t, 1, calls)
		})
	}
}

func TestIsMovieDetailPage(t *testing.T) {
	tests := []struct {
		name     string
		html     string
		expected bool
	}{
		{"movie_id JSON present", `<script>var Movie = {"movie_id": "012345-001"};</script>`, true},
		{"null movie", `<script>var Movie = null;</script>`, false},
		{"empty html", ``, false},
		{"movie-info present", `<div class="movie-info">content</div>`, true},
		{"404 page", `<div class="error404-wrap">not found</div>`, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(tt.html))
			require.NoError(t, err)
			assert.Equal(t, tt.expected, isMovieDetailPage(doc, tt.html))
		})
	}
}

// buildCaribbeancomDetailHTML creates a complete Caribbeancom detail page
func buildCaribbeancomDetailHTML(movieID, title, date, runtime, actresses, genres, coverURL string) string {
	var movieJSON string
	if movieID != "" {
		movieJSON = fmt.Sprintf(`var Movie = {"movie_id": "%s", "sample_flash_url": "https://example.com/trailer.swf"};`, movieID)
	}

	actressHTML := ""
	for _, a := range strings.Split(actresses, ",") {
		a = strings.TrimSpace(a)
		if a != "" {
			actressHTML += fmt.Sprintf(`<a itemprop="actor"><span itemprop="name">%s</span></a>`, a)
		}
	}

	genreHTML := ""
	for _, g := range strings.Split(genres, ",") {
		g = strings.TrimSpace(g)
		if g != "" {
			genreHTML += fmt.Sprintf(`<a>%s</a>`, g)
		}
	}

	ogImage := ""
	if coverURL != "" {
		ogImage = fmt.Sprintf(`<meta property="og:image" content="%s"/>`, coverURL)
	}

	return fmt.Sprintf(`<html>
<head>
%s
<meta property="og:title" content="%s"/>
</head>
<body>
<div id="moviepages">
<div class="movie-info section">
	<h1 itemprop="name">%s</h1>
	<p itemprop="description">A great Caribbean movie</p>
	<ul>
		<li class="movie-spec"><span class="spec-title">配信日</span><span class="spec-content">%s</span></li>
		<li class="movie-spec"><span class="spec-title">再生時間</span><span class="spec-content">%s</span></li>
		<li class="movie-spec"><span class="spec-title">出演</span><span class="spec-content">%s</span></li>
		<li class="movie-spec"><span class="spec-title">タグ</span><span class="spec-content">%s</span></li>
	</ul>
	<a class="fancy-gallery" href="https://pics.carib.com/sample1.jpg" data-is_sample="1">s1</a>
</div>
</div>
%s
</body>
</html>`, ogImage, title, title, date, runtime, actressHTML, genreHTML, movieJSON)
}

// TestSearchV5_FullE2E tests Search with httptest server
func TestSearchV5_FullE2E(t *testing.T) {
	detailHTML := buildCaribbeancomDetailHTML("060924-001", "Test Movie | 無修正アダルト動画 カリビアンコム", "2024-06-09", "60 min", "Actress A", "Action, Drama", "https://pics.carib.com/cover.jpg")

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		fmt.Fprint(w, detailHTML)
	}))
	defer ts.Close()

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      resty.New().SetBaseURL(ts.URL),
			Enabled:     true,
			BaseURL:     ts.URL,
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
		language: "ja",
	}

	result, err := s.Search(context.Background(), "060924-001")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "060924-001", result.ID)
	assert.NotEmpty(t, result.Title)
}

// TestExtractCoverURLV5 tests cover URL extraction
func TestExtractCoverURLV5(t *testing.T) {
	tests := []struct {
		name     string
		html     string
		expected bool
	}{
		{"og:image", `<html><head><meta property="og:image" content="https://pics.carib.com/cover.jpg"/></head></html>`, true},
		{"cover path regex", `<html><img src="/moviepages/060924-001/images/l_l.jpg"/></html>`, true},
		{"movie ID fallback", `<html></html>`, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(tt.html))
			require.NoError(t, err)
			result := extractCoverURL(doc, tt.html, "https://www.caribbeancom.com", "060924-001")
			assert.Equal(t, tt.expected, result != "")
		})
	}
}
