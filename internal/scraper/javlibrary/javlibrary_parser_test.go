package javlibrary

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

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
	s.Client.SetTransport(newURLRewriteTransport(server.Client().Transport, server.URL))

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

func TestExtractTrailerURL(t *testing.T) {
	settings := models.ScraperSettings{
		Enabled:  true,
		Language: "en",
		BaseURL:  "https://www.javlibrary.com",
	}
	s := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{})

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

func TestSearch_DirectPageURL_FetchError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}))
	defer server.Close()

	client := resty.New()
	client.SetTransport(newURLRewriteTransport(http.DefaultTransport, server.URL))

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
	client.SetTransport(newURLRewriteTransport(http.DefaultTransport, server.URL))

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
