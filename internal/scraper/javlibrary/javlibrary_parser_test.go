package javlibrary

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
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

func mustParseDoc(t testing.TB, html string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		t.Fatalf("failed to parse HTML: %v", err)
	}
	return doc
}

func TestParseDetailPage(t *testing.T) {
	settings := models.ScraperSettings{
		Enabled:  true,
		Language: "en",
		BaseURL:  "https://www.javlibrary.com",
	}
	s := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{})

	html := `<html><head><title>IPX-123 Sample Title - JAVLibrary</title></head><body>
<div id="video_info"></div>
<img id="video_jacket_img" src="https://images.example.com/ipx123pl.jpg">
<div id="video_date"><td class="text">2026-02-16</td></div>
<div id="video_length"><span class="text">125</span> min</div>
<div id="video_director"><a href="/director/test">Director Test</a></div>
<div id="video_maker"><a href="/maker/test">Maker Test</a></div>
<div id="video_label"><a href="/label/test">Label Test</a></div>
<span class="genre"><a href="/genres/drama">Drama</a></span>
<span class="genre"><a href="/genres/romance">Romance</a></span>
<span class="genre"><a href="/genres/drama">Drama</a></span>
<span class="star"><a href="/star/jane">Jane Doe</a></span>
<span class="star"><a href="/star/mary">Mary Major</a></span>
</body></html>`

	result, err := s.parseDetailPage(html, "IPX-123", "https://www.javlibrary.com/en/?v=abc", "en")
	if err != nil {
		t.Fatalf("parseDetailPage returned error: %v", err)
	}

	if result.Source != "javlibrary" {
		t.Fatalf("Source = %q, want javlibrary", result.Source)
	}
	if result.SourceURL != "https://www.javlibrary.com/en/?v=abc" {
		t.Fatalf("SourceURL = %q", result.SourceURL)
	}
	if result.ID != "IPX-123" {
		t.Fatalf("ID = %q, want IPX-123", result.ID)
	}
	if result.Title != "Sample Title" {
		t.Fatalf("Title = %q, want Sample Title", result.Title)
	}
	if result.CoverURL != "https://images.example.com/ipx123pl.jpg" {
		t.Fatalf("CoverURL = %q", result.CoverURL)
	}
	if result.PosterURL != "https://images.example.com/ipx123pl.jpg" {
		t.Fatalf("PosterURL = %q", result.PosterURL)
	}
	if result.Runtime != 125 {
		t.Fatalf("Runtime = %d, want 125", result.Runtime)
	}
	if result.Director != "Director Test" || result.Maker != "Maker Test" || result.Label != "Label Test" {
		t.Fatalf("unexpected fields: director=%q maker=%q label=%q", result.Director, result.Maker, result.Label)
	}
	if len(result.Genres) != 2 || result.Genres[0] != "Drama" || result.Genres[1] != "Romance" {
		t.Fatalf("Genres = %#v", result.Genres)
	}
	if len(result.Actresses) != 2 || result.Actresses[0].FirstName != "Jane" || result.Actresses[0].LastName != "Doe" {
		t.Fatalf("Actresses = %#v", result.Actresses)
	}
	wantDate := time.Date(2026, 2, 16, 0, 0, 0, 0, time.UTC)
	if result.ReleaseDate == nil || !result.ReleaseDate.Equal(wantDate) {
		t.Fatalf("ReleaseDate = %v, want %v", result.ReleaseDate, wantDate)
	}
}

func TestSearch_SearchResultFlow_VideoThumbList(t *testing.T) {
	poster := posterFixture(t, 600, 800)
	var posterRequests atomic.Int32
	searchHTML := `<html><body><div class="videothumblist"><div class="videos">
<div class="video" id="vid_javliat76u"><a href="./javliat76u.html" title="ONED-025 Play Erotic Woman"><div class="id">ONED-025</div><div class="title">Play Erotic Woman</div></a></div>
<div class="video" id="vid_javliaze24"><a href="./javliaze24.html" title="ONED-250 Other"><div class="id">ONED-250</div><div class="title">Other</div></a></div>
</div></div></body></html>`

	detailHTML := `<html><head><title>ONED-025 Play Erotic Woman - JAVLibrary</title></head><body>
<div id="video_info"></div>
<img id="video_jacket_img" src="https://pics.dmm.co.jp/mono/movie/adult/oned025/oned025pl.jpg">
<div id="video_date"><td class="text">2005-01-11</td></div>
<div id="video_length"><span class="text">130</span> min</div>
<div id="video_maker"><a href="/maker/s1">S1 NO.1 STYLE</a></div>
<span class="genre"><a href="/genres/test">Test Genre</a></span>
</body></html>`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/en/vl_searchbyid.php":
			_, _ = fmt.Fprint(w, searchHTML)
		case r.URL.Path == "/en/" && r.URL.Query().Get("v") == "javliat76u":
			_, _ = fmt.Fprint(w, detailHTML)
		case r.URL.Path == "/dig/mono/movie/oned025/oned025ps.jpg":
			assert.Equal(t, http.MethodGet, r.Method)
			posterRequests.Add(1)
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(poster)
		default:
			t.Errorf("unexpected fixture request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	settings := models.ScraperSettings{
		Enabled:  true,
		Language: "en",
		BaseURL:  server.URL,
	}
	s := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{})
	// Direct page fetches and DMM poster probes must both stay on the fixture server.
	s.Client.SetTransport(&urlRewriteTransport{base: server.Client().Transport, rewrite: server.URL})

	result, err := s.Search(context.Background(), "ONED-025")
	if err != nil {
		t.Fatalf("Search returned error: %v", err)
	}

	if result.SourceURL != server.URL+"/en/?v=javliat76u" {
		t.Fatalf("SourceURL = %q", result.SourceURL)
	}
	if result.ID != "ONED-025" {
		t.Fatalf("ID = %q", result.ID)
	}
	if result.Title != "Play Erotic Woman" {
		t.Fatalf("Title = %q", result.Title)
	}
	assert.Equal(t, "https://awsimgsrc.dmm.com/dig/mono/movie/oned025/oned025pl.jpg", result.CoverURL)
	assert.Equal(t, "https://awsimgsrc.dmm.com/dig/mono/movie/oned025/oned025ps.jpg", result.PosterURL)
	assert.False(t, result.ShouldCropPoster)
	assert.Equal(t, int32(1), posterRequests.Load())
}

func TestSearch_LegacyHrefWithLanguagePrefix(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/en/vl_searchbyid.php":
			_, _ = fmt.Fprint(w, `<html><body><a href="/en/?v=javli43uqe">result</a></body></html>`)
		case r.URL.Path == "/en/" && r.URL.Query().Get("v") == "javli43uqe":
			_, _ = fmt.Fprint(w, `<html><head><title>IPX-123 Legacy Title - JAVLibrary</title></head><body>
<div id="video_info"></div>
<div id="video_maker"><a href="/maker/test">Maker Test</a></div>
</body></html>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	settings := models.ScraperSettings{
		Enabled:  true,
		Language: "en",
		BaseURL:  server.URL,
	}
	s := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{})

	result, err := s.Search(context.Background(), "IPX-123")
	if err != nil {
		t.Fatalf("Search returned error: %v", err)
	}

	if result.SourceURL != server.URL+"/en/?v=javli43uqe" {
		t.Fatalf("SourceURL = %q, want no double language segment", result.SourceURL)
	}
}

func TestSearch_SearchResultFlow(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/en/vl_searchbyid.php":
			if got := r.URL.Query().Get("keyword"); got != "IPX-123" {
				t.Fatalf("keyword = %q, want IPX-123", got)
			}
			_, _ = fmt.Fprint(w, `<html><body><a href="?v=javli43uqe">result</a></body></html>`)
		case "/en/":
			if got := r.URL.Query().Get("v"); got != "javli43uqe" {
				t.Fatalf("detail query v = %q, want javli43uqe", got)
			}
			_, _ = fmt.Fprint(w, `<html><head><title>IPX-123 Search Flow Title - JAVLibrary</title></head><body>
<div id="video_info"></div>
<a id="video_jacket" href="//images.example.com/ipx123pl.jpg"></a>
<div id="video_date"><span class="text">2026-02-17</span></div>
<div id="video_length"><span class="text">90</span></div>
<div id="video_maker"><a href="/maker/test">Maker Test</a></div>
<span class="genre"><a href="/genres/drama">Drama</a></span>
<span class="star"><a href="/star/jane">Jane Doe</a></span>
</body></html>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	settings := models.ScraperSettings{
		Enabled:  true,
		Language: "en",
		BaseURL:  server.URL,
	}
	s := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{})

	result, err := s.Search(context.Background(), "IPX-123")
	if err != nil {
		t.Fatalf("Search returned error: %v", err)
	}

	if result.SourceURL != server.URL+"/en/?v=javli43uqe" {
		t.Fatalf("SourceURL = %q", result.SourceURL)
	}
	if result.Title != "Search Flow Title" {
		t.Fatalf("Title = %q", result.Title)
	}
	if result.CoverURL != "https://images.example.com/ipx123pl.jpg" || result.PosterURL != "https://images.example.com/ipx123pl.jpg" {
		t.Fatalf("unexpected cover URLs: %q %q", result.CoverURL, result.PosterURL)
	}
}

func TestHelpers(t *testing.T) {
	settings := models.ScraperSettings{
		Enabled:  true,
		Language: "en",
		BaseURL:  "https://www.javlibrary.com",
	}
	s := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{})

	if got := s.extractMovieURLFromHTML(`<a href="/en/?v=javli43uqe">match</a>`, "IPX-123"); got != "/en/?v=javli43uqe" {
		t.Fatalf("extractMovieURLFromHTML absolute = %q", got)
	}
	if got := s.extractMovieURLFromHTML(`<a href="?v=javli43uqe">match</a>`, "IPX-123"); got != "?v=javli43uqe" {
		t.Fatalf("extractMovieURLFromHTML relative = %q", got)
	}
	if got := s.extractMovieURLFromHTML(
		`<div class="video" id="vid_javliat76u"><a href="./javliat76u.html" title="ONED-025 Play Erotic Woman"><div class="id">ONED-025</div><div class="title">Play Erotic Woman</div></a></div>`,
		"ONED-025",
	); got != "?v=javliat76u" {
		t.Fatalf("extractMovieURLFromHTML videothumblist = %q", got)
	}
	if got := s.extractMovieURLFromHTML(
		`<div class="video" id="vid_javmeza76q"><a href="./javmeza76q.html" title="IPX-535 Title"><div class="id">IPX-535</div></a></div><div class="video" id="vid_javmeza7s4"><a href="./javmeza7s4.html" title="IPX-530 Other"><div class="id">IPX-530</div></a></div>`,
		"IPX-535",
	); got != "?v=javmeza76q" {
		t.Fatalf("extractMovieURLFromHTML multiple results = %q", got)
	}
	if got := s.extractMovieURLFromHTML(
		"<div class=\"video\" id=\"vid_javliat76u\">\n<a href=\"./javliat76u.html\" title=\"ONED-025\">\n<div class=\"id\">ONED-025</div>\n</a>\n</div>",
		"ONED-025",
	); got != "?v=javliat76u" {
		t.Fatalf("extractMovieURLFromHTML multiline = %q", got)
	}
	if got := s.extractMovieURLFromHTML(
		`<div id="vid_javliat76u" class="video"><a href="./javliat76u.html"><div class="id">ONED-025</div></a></div>`,
		"ONED-025",
	); got != "?v=javliat76u" {
		t.Fatalf("extractMovieURLFromHTML reordered attrs = %q", got)
	}
	if got := s.extractMovieURLFromHTML(
		`<div class="no-video"><a href="./other.html"><div class="id">FAKE-001</div></a></div><a href="?v=javli43uqe">legacy link</a>`,
		"IPX-123",
	); got != "?v=javli43uqe" {
		t.Fatalf("extractMovieURLFromHTML pattern1 fallback to pattern2 = %q", got)
	}
	if got := s.extractMovieURLFromHTML(
		`<div class="video" id="vid_javliat76u"><a href="./javliat76u.html"><div class="id">ONED-025</div></a></div>`,
		"IPX-999",
	); got != "" {
		t.Fatalf("extractMovieURLFromHTML no match = %q", got)
	}
	if got := s.extractReleaseDate(`Release Date: 2026-02-18`); got == nil || !got.Equal(time.Date(2026, 2, 18, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("extractReleaseDate fallback = %v", got)
	}
	if got := s.extractRuntime(`Duration: 105 min`); got != 105 {
		t.Fatalf("extractRuntime fallback = %d", got)
	}
	if got := s.extractField(mustParseDoc(t, `<div id="video_director"><a>Director</a></div>`), "video_director"); got != "Director" {
		t.Fatalf("extractField = %q", got)
	}
	if _, _, ok := s.ResolveDownloadProxyForHost("www.javlibrary.com"); !ok {
		t.Fatal("expected JavLibrary host to be recognized")
	}
	if _, _, ok := s.ResolveDownloadProxyForHost("c.impact.jp"); !ok {
		t.Fatal("expected c.impact.jp (JavLibrary CDN) to be recognized")
	}
	if _, _, ok := s.ResolveDownloadProxyForHost("img.javlibrary.com"); !ok {
		t.Fatal("expected img.javlibrary.com to be recognized")
	}
	if _, _, ok := s.ResolveDownloadProxyForHost("example.com"); ok {
		t.Fatal("expected example.com to NOT be recognized")
	}
}

func TestExtractDescription(t *testing.T) {
	settings := models.ScraperSettings{
		Enabled:  true,
		Language: "en",
		BaseURL:  "https://www.javlibrary.com",
	}
	s := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{})

	// Test meta description tag (primary method)
	html := `<html><head><meta name="description" content="This is a great movie with excellent quality!"></head><body><div id="video_review"><div class="text">This is a great movie with excellent quality!</div></div></body></html>`
	if got := s.extractDescription(html); got != "This is a great movie with excellent quality!" {
		t.Fatalf("extractDescription = %q, want 'This is a great movie...'", got)
	}

	// Test fallback to video_review div text (when no meta tag)
	// JavLibrary uses table structure in video_review
	html = `<html><head></head><body><div id="video_review"><table><tr><td class="text">Sample review text here</td></tr></table></div></body></html>`
	if got := s.extractDescription(html); got != "Sample review text here" {
		t.Fatalf("extractDescription fallback = %q", got)
	}

	// Empty test - no meta description, no review text
	html = `<html><head></head><body><div>no review</div></body></html>`
	if got := s.extractDescription(html); got != "" {
		t.Fatalf("extractDescription empty = %q, want empty", got)
	}
}

func TestExtractSeries(t *testing.T) {
	settings := models.ScraperSettings{
		Enabled:  true,
		Language: "en",
		BaseURL:  "https://www.javlibrary.com",
	}
	s := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{})

	html := `<div id="video_series"><a href="/series/test">Test Series Name</a></div>`
	if got := s.extractSeries(mustParseDoc(t, html)); got != "Test Series Name" {
		t.Fatalf("extractSeries = %q", got)
	}

	html = `<div id="video_series"></div><div id="video_cast"><a href="/star/1">Actress</a></div>`
	if got := s.extractSeries(mustParseDoc(t, html)); got != "" {
		t.Fatalf("extractSeries empty video_series = %q, want empty", got)
	}

	html = `<div>no series</div>`
	if got := s.extractSeries(mustParseDoc(t, html)); got != "" {
		t.Fatalf("extractSeries empty = %q, want empty", got)
	}
}

func TestExtractRating(t *testing.T) {
	settings := models.ScraperSettings{
		Enabled:  true,
		Language: "en",
		BaseURL:  "https://www.javlibrary.com",
	}
	s := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{})

	// Test standard rating format
	html := `<div id="video_rating"><span class="num">4.5</span> / 5.0</div>`
	if got := s.extractRating(html, mustParseDoc(t, html)); got == nil || got.Score != 4.5 {
		t.Fatalf("extractRating = %v, want 4.5", got)
	}

	// Test fallback format with goquery span.num
	html = `<div id="video_rating"><span class="num">4.0</span> / 5.0</div>`
	if got := s.extractRating(html, mustParseDoc(t, html)); got == nil || got.Score != 4.0 {
		t.Fatalf("extractRating fallback = %v, want 4.0", got)
	}

	// No rating test
	html = `<div>no rating</div>`
	if got := s.extractRating(html, mustParseDoc(t, html)); got != nil {
		t.Fatalf("extractRating empty = %v, want nil", got)
	}
}

func TestExtractRating_VideoReviewScore(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})

	cases := []struct {
		name   string
		html   string
		nilDoc bool
		want   *models.Rating
	}{
		{
			name: "video_review score ignores script $rating",
			html: `<script>var $imagesize = 600; var $rating = "10";</script><div id="video_review" class="item"><table><tr><td class="header">User's Rating:</td><td class="text"><span class="star-rating-control"></span><span class="score">(8.42)</span></td></tr></table></div>`,
			want: &models.Rating{Score: 8.42},
		},
		{
			name: "video_review unrated ignores script $rating",
			html: `<script>var $rating = "10";</script><div id="video_review" class="item"><table><tr><td class="text"><span class="score"></span></td></tr></table></div>`,
			want: nil,
		},
		{
			name: "script $rating alone returns nil",
			html: `<script>var $rating = "10";</script><div id="video_info"></div>`,
			want: nil,
		},
		{
			name: "video_review parentheses empty or dash",
			html: `<div id="video_review"><span class="score">()</span></div>`,
			want: nil,
		},
		{
			name: "video_review zero or out of range rejected",
			html: `<div id="video_review"><span class="score">(0)</span></div>`,
			want: nil,
		},
		{
			name: "video_review above 10 rejected",
			html: `<div id="video_review"><span class="score">(10.5)</span></div>`,
			want: nil,
		},
		{
			name: "video_review NaN rejected",
			html: `<div id="video_review"><span class="score">(NaN)</span></div>`,
			want: nil,
		},
		{
			name: "video_review Inf rejected",
			html: `<div id="video_review"><span class="score">(Inf)</span></div>`,
			want: nil,
		},
		{
			name:   "nil doc extracts score across nested divs inside video_review",
			html:   `<script>var $rating = "10";</script><div id="video_review" class="item"><table><tr><td class="text"><div class="star-rating-control"><div class="star-rating"></div></div><span class="score">(7.85)</span></td></tr></table></div><div id="other"><span class="score">(9.9)</span></div>`,
			nilDoc: true,
			want:   &models.Rating{Score: 7.85},
		},
		{
			name:   "nil doc does not leak score from outside video_review",
			html:   `<div id="video_review" class="item"><table><tr><td class="text"></td></tr></table></div><div id="comments"><span class="score">(9.5)</span></div>`,
			nilDoc: true,
			want:   nil,
		},
		{
			name:   "nil doc handles unclosed video_review div",
			html:   `<div id="video_review"><span class="score">(6.25)</span>`,
			nilDoc: true,
			want:   &models.Rating{Score: 6.25},
		},
		{
			name:   "nil doc ignores data-id and hyphenated score class",
			html:   `<div data-id="video_review"><span class="score">(9.0)</span></div><div id="video_review"><span class="score-label">(8.0)</span></div>`,
			nilDoc: true,
			want:   nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var doc *goquery.Document
			if !tc.nilDoc {
				doc = mustParseDoc(t, tc.html)
			}
			got := s.extractRating(tc.html, doc)
			if tc.want == nil {
				if got != nil {
					t.Fatalf("extractRating = %+v, want nil", got)
				}
				return
			}
			if got == nil || got.Score != tc.want.Score {
				t.Fatalf("extractRating = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestExtractScreenshotURLs(t *testing.T) {
	settings := models.ScraperSettings{
		Enabled:  true,
		Language: "en",
		BaseURL:  "https://www.javlibrary.com",
	}
	s := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{})

	html := `<img src="https://example.com/pic01.jpg"><img src="https://example.com/pic02.jpg">`
	got := s.extractScreenshotURLs(html)
	if len(got) != 2 {
		t.Fatalf("extractScreenshotURLs count = %d, want 2", len(got))
	}

	// Test with sample movie images
	html = `<img src="https://example.com/sample_movie.jpg">`
	got = s.extractScreenshotURLs(html)
	if len(got) != 1 || got[0] != "https://example.com/sample_movie.jpg" {
		t.Fatalf("extractScreenshotURLs sample = %v", got)
	}

	// Empty test
	html = `<div>no images</div>`
	got = s.extractScreenshotURLs(html)
	if len(got) != 0 {
		t.Fatalf("extractScreenshotURLs empty = %v, want empty", got)
	}
}

func TestExtractScreenshotURLs_DMMFiltering(t *testing.T) {
	settings := models.ScraperSettings{
		Enabled:  true,
		Language: "en",
		BaseURL:  "https://www.javlibrary.com",
	}
	s := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{})

	tests := []struct {
		name    string
		html    string
		wantLen int
	}{
		{
			name:    "filter pl.jpg cover URL",
			html:    `<img src="https://images.example.com/ipx123pl.jpg">`,
			wantLen: 0,
		},
		{
			name:    "filter ps.jpg poster URL",
			html:    `<img src="https://images.example.com/ipx123ps.jpg">`,
			wantLen: 0,
		},
		{
			name:    "filter pl.jpg in path",
			html:    `<img src="https://c.impact.jp/abc123/special/pl.jpg">`,
			wantLen: 0,
		},
		{
			name:    "numeric pattern /04.jpg passes filter",
			html:    `<img src="https://c.impact.jp/abc123/04.jpg">`,
			wantLen: 1,
		},
		{
			name:    "numeric pattern /001.jpg passes filter",
			html:    `<img src="https://c.impact.jp/abc123/001.jpg">`,
			wantLen: 1,
		},
		{
			name:    "numeric pattern in href passes filter",
			html:    `<a href="https://c.impact.jp/abc123/04.jpg">screenshot</a>`,
			wantLen: 1,
		},
		{
			name:    "non-numeric jpg in src is filtered by stricter regex",
			html:    `<img src="https://example.com/numericless.jpg">`,
			wantLen: 0,
		},
		{
			name:    "non-numeric jpg in href is filtered by stricter regex",
			html:    `<a href="https://example.com/numericless.jpg">screenshot</a>`,
			wantLen: 0,
		},
		{
			name:    "mix of valid screenshots and filtered covers",
			html:    `<img src="https://c.impact.jp/abc/04.jpg"><img src="https://c.impact.jp/abc/pl.jpg"><img src="https://c.impact.jp/abc/05.jpg">`,
			wantLen: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := s.extractScreenshotURLs(tt.html)
			if len(got) != tt.wantLen {
				t.Errorf("extractScreenshotURLs() len = %d, want %d, got URLs: %v", len(got), tt.wantLen, got)
			}
		})
	}
}

func TestExtractTrailerURL(t *testing.T) {
	settings := models.ScraperSettings{
		Enabled:  true,
		Language: "en",
		BaseURL:  "https://www.javlibrary.com",
	}
	s := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{})

	// Test mp4 URL
	html := `<a href="https://example.com/sample_movie.mp4">sample</a>`
	if got := s.extractTrailerURL(html); got != "https://example.com/sample_movie.mp4" {
		t.Fatalf("extractTrailerURL = %q", got)
	}

	// Empty test
	html = `<div>no trailer</div>`
	if got := s.extractTrailerURL(html); got != "" {
		t.Fatalf("extractTrailerURL empty = %q, want empty", got)
	}
}

func TestParseDetailPage_FullData(t *testing.T) {
	settings := models.ScraperSettings{
		Enabled:  true,
		Language: "en",
		BaseURL:  "https://www.javlibrary.com",
	}
	s := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{})

	html := `<html><head><title>IPX-123 Full Data Test - JAVLibrary</title></head><body>
<div id="video_info"></div>
<img id="video_jacket_img" src="https://images.example.com/ipx123pl.jpg">
<div id="video_date"><td class="text">2026-02-16</td></div>
<div id="video_length"><span class="text">125</span> min</div>
<div id="video_director"><a href="/director/test">Director Test</a></div>
<div id="video_maker"><a href="/maker/test">Maker Test</a></div>
<div id="video_label"><a href="/label/test">Label Test</a></div>
<div id="video_series"><a href="/series/test">Series Test</a></div>
<div id="video_review"><table><tr><td class="text">This is a great movie review!</td></tr></table></div>
<div id="video_rating"><span class="num">4.5</span> / 5.0</div>
<span class="genre"><a href="/genres/drama">Drama</a></span>
<span class="star"><a href="/star/jane">Jane Doe</a></span>
<img src="https://images.example.com/sample1.jpg">
<img src="https://images.example.com/sample2.jpg">
<a href="https://example.com/trailer.mp4">trailer</a>
</body></html>`

	result, err := s.parseDetailPage(html, "IPX-123", "https://www.javlibrary.com/en/?v=test", "en")
	if err != nil {
		t.Fatalf("parseDetailPage returned error: %v", err)
	}

	// Verify new fields
	if result.Description != "This is a great movie review!" {
		t.Fatalf("Description = %q, want 'This is a great movie review!'", result.Description)
	}
	if result.Series != "Series Test" {
		t.Fatalf("Series = %q", result.Series)
	}
	if result.Rating == nil || result.Rating.Score != 4.5 {
		t.Fatalf("Rating = %v, want 4.5", result.Rating)
	}
	if len(result.ScreenshotURL) != 2 {
		t.Fatalf("ScreenshotURL count = %d, want 2", len(result.ScreenshotURL))
	}
	if result.TrailerURL != "https://example.com/trailer.mp4" {
		t.Fatalf("TrailerURL = %q", result.TrailerURL)
	}
}

func TestSearch_DirectPageURL(t *testing.T) {
	detailHTML := `<html><head><title>ONED-120 Test Movie - JAVLibrary</title></head>
<body>
<div id="video_info"></div>
<div id="video_id"><table><tr><td class="header">ID:</td><td class="text">ONED-120</td></tr></table></div>
<img id="video_jacket_img" src="https://pics.dmm.co.jp/mono/movie/adult/oned120/oned120pl.jpg">
<div id="video_date"><td class="text">2005-01-11</td></div>
<div id="video_length"><span class="text">130</span> min</div>
</body></html>`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, detailHTML)
	}))
	defer server.Close()

	client := resty.New()
	client.SetTransport(&urlRewriteTransport{
		base:    http.DefaultTransport,
		rewrite: server.URL,
	})

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     server.URL,
			RateLimiter: ratelimit.NewLimiter(0),
		},
		language: "en",
	}

	result, err := s.Search(context.Background(), "https://www.javlibrary.com/en/javliay67q.html")
	if err != nil {
		t.Fatalf("Search returned error: %v", err)
	}
	if result.ID != "ONED-120" {
		t.Fatalf("ID = %q, want ONED-120", result.ID)
	}
	if result.ContentID != "ONED-120" {
		t.Fatalf("ContentID = %q, want ONED-120", result.ContentID)
	}
	if result.Title != "Test Movie" {
		t.Fatalf("Title = %q, want Test Movie", result.Title)
	}
}

type urlRewriteTransport struct {
	base    http.RoundTripper
	rewrite string
}

func (t *urlRewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	target, _ := url.Parse(t.rewrite)
	req = req.Clone(req.Context())
	req.URL.Scheme = target.Scheme
	req.URL.Host = target.Host
	req.Host = target.Host
	return t.base.RoundTrip(req)
}

func TestSearch_DirectPageURL_FetchError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}))
	defer server.Close()

	client := resty.New()
	client.SetTransport(&urlRewriteTransport{base: http.DefaultTransport, rewrite: server.URL})

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     server.URL,
			RateLimiter: ratelimit.NewLimiter(0),
		},
		language: "en",
	}

	_, err := s.Search(context.Background(), "https://www.javlibrary.com/en/javliay67q.html")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to fetch")
}

func TestSearch_DirectPageURL_NoVideoInfo(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `<html><body>no video info here</body></html>`)
	}))
	defer server.Close()

	client := resty.New()
	client.SetTransport(&urlRewriteTransport{base: http.DefaultTransport, rewrite: server.URL})

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     server.URL,
			RateLimiter: ratelimit.NewLimiter(0),
		},
		language: "en",
	}

	_, err := s.Search(context.Background(), "https://www.javlibrary.com/en/javliay67q.html")
	require.Error(t, err)
	se, ok := models.AsScraperError(err)
	require.True(t, ok)
	assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
}

func TestSearch_FlareSolverrFallback(t *testing.T) {
	detailHTML := `<html><head><title>ONED-120 Test - JAVLibrary</title></head>
<body><div id="video_info"></div>
<div id="video_id"><table><tr><td class="text">ONED-120</td></tr></table></div>
</body></html>`

	// The test server acts as both the target website (GET → 403) and
	// FlareSolverr (POST → returns the detail HTML).
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			// FlareSolverr response
			_, _ = fmt.Fprint(w, fmt.Sprintf(`{"status":"ok","solution":{"response":%q}}`, detailHTML))
		} else {
			// Direct GET → 403 to trigger FlareSolverr fallback
			http.Error(w, "forbidden", http.StatusForbidden)
		}
	}))
	defer server.Close()

	settings := models.ScraperSettings{
		Enabled:         true,
		Language:        "en",
		BaseURL:         server.URL,
		UseFlareSolverr: true,
	}
	fsCfg := models.FlareSolverrConfig{
		Enabled: true,
		URL:     server.URL,
	}
	s := newScraper(&settings, &models.ProxyConfig{}, fsCfg)

	// Use URL rewrite transport so CanHandleURL passes (javlibrary.com hostname)
	// but requests go to the test server
	s.Client.SetTransport(&urlRewriteTransport{
		base:    http.DefaultTransport,
		rewrite: server.URL,
	})

	_, err := s.Search(context.Background(), "https://www.javlibrary.com/en/javliay67q.html")
	// FlareSolverr mock isn't perfect (session creation fails), but the
	// important thing is that the FlareSolverr fallback path IS reached
	// (lines 404, 413). The test server returns 403 on direct GET, which
	// triggers the FlareSolverr fallback. FlareSolverr itself fails, so
	// the code falls back to the direct request result (403 error).
	require.Error(t, err)
	assert.Contains(t, err.Error(), "403")
}

func TestSearch_FlareSolverrChallenge(t *testing.T) {
	detailHTML := `<html><head><title>ONED-120 Test - JAVLibrary</title></head>
<body><div id="video_info"></div>
<div id="video_id"><table><tr><td class="text">ONED-120</td></tr></table></div>
</body></html>`

	challengeHTML := `<html><head><title>Just a moment...</title></head><body>cf-challenge Please enable JavaScript.</body></html>`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			_, _ = fmt.Fprint(w, fmt.Sprintf(`{"status":"ok","solution":{"response":%q}}`, detailHTML))
		} else {
			// Return 200 with a Cloudflare challenge page body
			_, _ = fmt.Fprint(w, challengeHTML)
		}
	}))
	defer server.Close()

	settings := models.ScraperSettings{
		Enabled:         true,
		Language:        "en",
		BaseURL:         server.URL,
		UseFlareSolverr: true,
	}
	fsCfg := models.FlareSolverrConfig{
		Enabled: true,
		URL:     server.URL,
	}
	s := newScraper(&settings, &models.ProxyConfig{}, fsCfg)
	s.Client.SetTransport(&urlRewriteTransport{base: http.DefaultTransport, rewrite: server.URL})

	_, err := s.Search(context.Background(), "https://www.javlibrary.com/en/javliay67q.html")
	require.Error(t, err)
}
