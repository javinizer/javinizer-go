package aventertainment

import (
	"context"
	"errors"
	"fmt"
	"io"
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
	"golang.org/x/net/html"
)

// TestResolveSearchQuery tests the ID normalization and format resolution
func TestResolveSearchQuery(t *testing.T) {
	settings := testSettings(true)
	scraper := newScraper(&settings, nil, models.FlareSolverrConfig{})

	tests := []struct {
		name   string
		input  string
		want   string
		wantOk bool
	}{
		{
			name:   "standard IPX format returns as-is",
			input:  "IPX-123",
			want:   "",
			wantOk: false, // Standard IDs don't need transformation
		},
		{
			name:   "OnePondo format with underscore",
			input:  "1pon_020326_001",
			want:   "1pon_020326_001",
			wantOk: true,
		},
		{
			name:   "OnePondo format with dash",
			input:  "1pon-020326-001",
			want:   "1pon_020326_001",
			wantOk: true,
		},
		{
			name:   "Caribbeancom format",
			input:  "carib_020326_001",
			want:   "carib_020326_001",
			wantOk: true,
		},
		{
			name:   "Caribbeancom without hyphen",
			input:  "caribbean_020326_001",
			want:   "carib_020326_001",
			wantOk: true,
		},
		{
			name:   "Caribbeancom lowercase",
			input:  "CARIB_020326_001",
			want:   "carib_020326_001",
			wantOk: true,
		},
		{
			name:   "OnePondo embedded in filename",
			input:  "050419_844-1pon-1080p",
			want:   "1pon_050419_844",
			wantOk: true,
		},
		{
			name:   "Caribbeancom embedded in filename",
			input:  "021226_001-carib-720p",
			want:   "carib_021226_001",
			wantOk: true,
		},
		{
			name:   "Bare date format defaults to 1pondo",
			input:  "050419_844",
			want:   "1pon_050419_844",
			wantOk: true,
		},
		{
			name:   "empty input returns empty",
			input:  "",
			want:   "",
			wantOk: false,
		},
		{
			name:   "input with path uses basename",
			input:  "/path/to/1pon_020326_001.mp4",
			want:   "1pon_020326_001",
			wantOk: true,
		},
		{
			name:   "input with backslash path",
			input:  `C:\Videos\carib_020326_001.avi`,
			want:   "carib_020326_001",
			wantOk: true,
		},
		{
			name:   "input with extension",
			input:  "1pon_020326_001.mp4",
			want:   "1pon_020326_001",
			wantOk: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := scraper.ResolveSearchQuery(tt.input)
			assert.Equal(t, tt.wantOk, ok, "ResolveSearchQuery should return correct ok value")
			assert.Equal(t, tt.want, got, "ResolveSearchQuery should return correct transformed query")
		})
	}
}

// TestExtractDescription tests description extraction from document
func TestExtractDescription(t *testing.T) {
	tests := []struct {
		name     string
		html     string
		selector string
		want     string
	}{
		{
			name:     "product-description block",
			html:     `<div class="product-description">This is the product description.</div>`,
			selector: ".product-description",
			want:     "This is the product description.",
		},
		{
			name:     "product-detail description",
			html:     `<div class="product-detail"><div class="description">Detailed description here.</div></div>`,
			selector: ".product-detail .description",
			want:     "Detailed description here.",
		},
		{
			name:     "value-description block",
			html:     `<div class="value-description">Value description text.</div>`,
			selector: ".value-description",
			want:     "Value description text.",
		},
		{
			name:     "meta description tag",
			html:     `<meta name="description" content="Meta description content">`,
			selector: "meta[name='description']",
			want:     "Meta description content",
		},
		{
			name:     "empty description returns empty",
			html:     `<div class="product-description"></div>`,
			selector: ".product-description",
			want:     "",
		},
		{
			name:     "description with script tags",
			html:     `<div class="product-description">Real text<script>var x=1;</script>More text</div>`,
			selector: ".product-description",
			want:     "Real textMore text",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(tt.html))
			require.NoError(t, err)

			got := extractDescription(doc)
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestExtractGenres tests genre extraction from selection
func TestExtractGenres(t *testing.T) {
	tests := []struct {
		name     string
		html     string
		wantLen  int
		wantGens []string
	}{
		{
			name:     "multiple genres from category links",
			html:     `<div class="value-category"><a href="#">Action</a><a href="#">Romance</a><a href="#">Drama</a></div>`,
			wantLen:  3,
			wantGens: []string{"Action", "Romance", "Drama"},
		},
		{
			name:     "genre from cat_id link",
			html:     `<div><a href="/cat?cat_id=123">Horror</a></div>`,
			wantLen:  1,
			wantGens: []string{"Horror"},
		},
		{
			name:     "genre from dept link",
			html:     `<div><a href="/genre?dept=456">Comedy</a></div>`,
			wantLen:  1,
			wantGens: []string{"Comedy"},
		},
		{
			name:     "duplicates are removed",
			html:     `<div class="value-category"><a href="#">Action</a><a href="#">Action</a><a href="#">Romance</a></div>`,
			wantLen:  2,
			wantGens: []string{"Action", "Romance"},
		},
		{
			name:     "nil selection returns nil",
			html:     "",
			wantLen:  0,
			wantGens: nil,
		},
		{
			name:     "empty selection returns empty slice",
			html:     `<div></div>`,
			wantLen:  0,
			wantGens: []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(tt.html))
			require.NoError(t, err)

			var scope *goquery.Selection
			if tt.html != "" {
				scope = doc.Selection
			}

			got := extractGenres(scope)
			assert.Len(t, got, tt.wantLen)
			for _, gen := range tt.wantGens {
				assert.Contains(t, got, gen)
			}
		})
	}
}

// TestExtractPosterURL tests poster URL extraction
func TestExtractPosterURL(t *testing.T) {
	tests := []struct {
		name string
		html string
		base string
		want string
	}{
		{
			name: "PlayerCover img src",
			html: `<div><img id="PlayerCover" src="/vodimages/xlarge/ipx123.jpg"/></div>`,
			base: "https://www.aventertainments.com",
			want: "https://www.aventertainments.com/vodimages/xlarge/ipx123.jpg",
		},
		{
			name: "og:image meta tag",
			html: `<meta property="og:image" content="https://cdn.example.com/poster.jpg"/>`,
			base: "https://www.aventertainments.com",
			want: "https://cdn.example.com/poster.jpg",
		},
		{
			name: "no poster returns empty",
			html: `<div>No poster info</div>`,
			base: "https://www.aventertainments.com",
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(tt.html))
			require.NoError(t, err)

			got := extractPosterURL(doc, tt.html, tt.base)
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestExtractCoverURL tests cover URL extraction
func TestExtractCoverURL(t *testing.T) {
	tests := []struct {
		name string
		html string
		base string
		want string
	}{
		{
			name: "lightbox gallery link",
			html: `<a href="/vodimages/gallery/large/ipx123/cover.jpg" class="lightbox"></a>`,
			base: "https://www.aventertainments.com",
			want: "https://www.aventertainments.com/vodimages/gallery/large/ipx123/cover.jpg",
		},
		{
			name: "vodimages/gallery/large pattern",
			html: `<div>link to /vodimages/gallery/large/ipx123/cover.jpg here</div>`,
			base: "https://www.aventertainments.com",
			want: "https://www.aventertainments.com/vodimages/gallery/large/ipx123/cover.jpg",
		},
		{
			name: "no cover returns empty",
			html: `<div>No cover info</div>`,
			base: "https://www.aventertainments.com",
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(tt.html))
			require.NoError(t, err)

			got := extractCoverURL(doc, tt.html, tt.base)
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestExtractDetailInfo tests extraction of detailed movie information
func TestExtractDetailInfo(t *testing.T) {
	html := `
		<!DOCTYPE html>
		<html>
		<body>
			<div class="section-title">
				<h1>IPX-123 - Test Movie Title</h1>
			</div>
			<div class="product-info-block-rev">
				<div class="single-info">
					<span class="title">商品番号</span>
					<span class="value">IPX-123</span>
					<span class="tag-title">IPX-123</span>
				</div>
				<div class="single-info">
					<span class="title">発売日</span>
					<span class="value">03/15/2024</span>
				</div>
				<div class="single-info">
					<span class="title">収録時間</span>
					<span class="value">120 分</span>
				</div>
				<div class="single-info">
					<span class="title">スタジオ</span>
					<span class="value"><a href="#">Test Studio</a></span>
				</div>
				<div class="single-info">
					<span class="title">カテゴリ</span>
					<span class="value-category"><a href="#">Action</a><a href="#">Drama</a></span>
				</div>
				<div class="single-info">
					<span class="title">主演女優</span>
					<span class="value"><a href="/ppv_actressdetail/1">Actress One</a><a href="/ppv_actressdetail/2">Actress Two</a></span>
				</div>
			</div>
		</body>
		</html>
	`

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)

	result := extractDetailInfo(doc)

	assert.Equal(t, "IPX-123 - Test Movie Title", result.Title)
	assert.Equal(t, "IPX-123", result.ProductID)
	assert.Equal(t, "03/15/2024", result.ReleaseDateRaw)
	assert.Equal(t, "120 分", result.RuntimeRaw)
	assert.Equal(t, "Test Studio", result.Studio)
	assert.Len(t, result.Categories, 2)
	assert.Contains(t, result.Categories, "Action")
	assert.Contains(t, result.Categories, "Drama")
	assert.Len(t, result.Actresses, 2)
}

// TestExtractDetailLinks tests extraction of detail page links from HTML
func TestExtractDetailLinks(t *testing.T) {
	html := `
		<html>
		<body>
			<a href="/ppv/detail/123/1/1/new_detail">Movie 1</a>
			<a href="/ppv/detail/456/2/1/new_detail">Movie 2</a>
			<a href="/ppv/search?keyword=ipx">Search</a>
			<a href="https://external.com">External</a>
		</body>
		</html>
	`

	links := extractDetailLinks(html, "https://www.aventertainments.com")

	assert.Len(t, links, 2)
	assert.Contains(t, links, "https://www.aventertainments.com/ppv/detail/123/1/1/new_detail")
	assert.Contains(t, links, "https://www.aventertainments.com/ppv/detail/456/2/1/new_detail")
}

// TestParseDetailPage tests the parseDetailPage function directly
func TestParseDetailPage(t *testing.T) {
	html := `
		<!DOCTYPE html>
		<html>
		<head><title>IPX-123 - Test Title</title></head>
		<body>
			<span class="tag-title">IPX-123</span>
			<h1 class="section-title">Test Title</h1>
			<div class="product-info-block-rev">
				<div class="single-info">
					<span class="title">商品番号</span>
					<span class="value">IPX-123</span>
				</div>
				<div class="single-info">
					<span class="title">発売日</span>
					<span class="value">2024-03-15</span>
				</div>
				<div class="single-info">
					<span class="title">収録時間</span>
					<span class="value">120 分</span>
				</div>
				<div class="single-info">
					<span class="title">スタジオ</span>
					<span class="value"><a href="#">Test Studio</a></span>
				</div>
			</div>
			<div class="product-description">Test description text</div>
			<div class="value-category"><a href="#">Action</a></div>
			<div class="single-info">
				<span class="title">主演女優</span>
				<span class="value"><a href="/ppv_actressdetail/1">田中愛</a></span>
			</div>
			<div id="PlayerCover"><img src="/vodimages/xlarge/poster.jpg"/></div>
			<a href="/vodimages/gallery/large/ipx123/cover.jpg" class="lightbox"></a>
			<a href="/vodimages/screenshot/large/ipx123/screenshot.jpg" class="lightbox"></a>
		</body>
		</html>
	`

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)

	result := parseDetailPage(doc, html, "https://www.aventertainments.com/ppv/detail/123", "IPX-123", "en", false)

	assert.Equal(t, "aventertainment", result.Source)
	assert.Equal(t, "IPX-123", result.ID)
	// Title may include ID prefix
	assert.Contains(t, result.Title, "Test Title")
	assert.Equal(t, "Test Studio", result.Maker)
	assert.Equal(t, "Test description text", result.Description)
	assert.Len(t, result.Genres, 1)
	assert.Contains(t, result.Genres, "Action")
	assert.Len(t, result.Actresses, 1)
	// Japanese actress name should be in JapaneseName field
	assert.Equal(t, "田中愛", result.Actresses[0].JapaneseName)
	assert.NotNil(t, result.ReleaseDate)
	assert.Equal(t, 120, result.Runtime)
}

func TestParseRuntimeDeep2_PlainNumber(t *testing.T) {
	assert.Equal(t, 90, parseRuntime("90"))
	assert.Equal(t, 0, parseRuntime(""))
}

func TestFindMakerDeep2_HTMLPatterns(t *testing.T) {
	html := `<span class="title">Studio</span><span class="value"><a href="/ppv/studio?id=1">Test Studio</a></span>`
	result := findMaker(html)
	assert.Equal(t, "Test Studio", result)
}

func mustDoc(t *testing.T, html string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)
	return doc
}

func TestParseHTML_ExtractsRuntime(t *testing.T) {
	html := `<span class="title">収録時間</span><span class="value">1:30</span> <meta property="og:title" content="Title">`
	doc := mustDoc(t, html)
	result := ParseHTML(doc, html, "https://www.aventertainments.com/ppv/detail/123", "en", false)
	assert.Equal(t, 90, result.Runtime)
}

func TestBatch6_GetURLCtxPropagatesErrorsAndAborts(t *testing.T) {
	t.Run("cancelled context before search", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), BaseURL: "https://ave.local", RateLimiter: ratelimit.NewLimiter(0)}, language: "en"}
		_, err := s.GetURL(ctx, "STARS-123")
		require.ErrorIs(t, err, context.Canceled)
	})

	for _, status := range []int{http.StatusForbidden, http.StatusUnavailableForLegalReasons, http.StatusTooManyRequests} {
		t.Run("search "+http.StatusText(status), func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(status)
			}))
			defer srv.Close()

			s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), BaseURL: srv.URL, RateLimiter: ratelimit.NewLimiter(0)}, language: "en"}
			_, err := s.GetURL(context.Background(), "STARS-123")
			require.Error(t, err)
			se, ok := models.AsScraperError(err)
			require.True(t, ok)
			assert.Equal(t, status, se.StatusCode)
			assert.Equal(t, int32(1), hits.Load())
		})
	}

	t.Run("search cloudflare challenge aborts", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<html><title>Just a moment...</title><body>Checking your browser before accessing</body></html>`))
		}))
		defer srv.Close()

		s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), BaseURL: srv.URL, RateLimiter: ratelimit.NewLimiter(0)}, language: "en"}
		_, err := s.GetURL(context.Background(), "STARS-123")
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, models.ScraperErrorKindBlocked, se.Kind)
		assert.Equal(t, int32(1), hits.Load())
	})

	t.Run("search 503 surfaced instead of NotFound", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), BaseURL: srv.URL, RateLimiter: ratelimit.NewLimiter(0)}, language: "en"}
		_, err := s.GetURL(context.Background(), "STARS-123")
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, http.StatusServiceUnavailable, se.StatusCode)
	})

	t.Run("search transport and deadline errors", func(t *testing.T) {
		s := &scraper{
			BaseScraper: scraperutil.BaseScraper{
				Client: resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
					return nil, errors.New("network unreachable")
				})),
				BaseURL:     "https://ave.local",
				RateLimiter: ratelimit.NewLimiter(0),
			},
			language: "en",
		}
		_, err := s.GetURL(context.Background(), "STARS-123")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "network unreachable")

		sDeadline := &scraper{
			BaseScraper: scraperutil.BaseScraper{
				Client: resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
					return nil, context.DeadlineExceeded
				})),
				BaseURL:     "https://ave.local",
				RateLimiter: ratelimit.NewLimiter(0),
			},
			language: "en",
		}
		_, err = sDeadline.GetURL(context.Background(), "STARS-123")
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("candidate inspection aborts on 403 and ctx cancel and surfaces 503", func(t *testing.T) {
		for _, mode := range []string{"403", "503", "cancel"} {
			t.Run(mode, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				var detailHits atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.Contains(r.URL.Path, "/ppv/search") {
						w.WriteHeader(http.StatusOK)
						_, _ = w.Write([]byte(`<a href="/ppv/detail/1001">item1</a><a href="/ppv/detail/1002">item2</a>`))
						return
					}
					hit := detailHits.Add(1)
					if mode == "cancel" && hit == 1 {
						w.WriteHeader(http.StatusOK)
						_, _ = w.Write([]byte(`<html><body>Other product</body></html>`))
						cancel()
						return
					}
					if mode == "403" {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					w.WriteHeader(http.StatusServiceUnavailable)
				}))
				defer srv.Close()

				s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), BaseURL: srv.URL, RateLimiter: ratelimit.NewLimiter(0)}, language: "en"}
				_, err := s.GetURL(ctx, "STARS-123")
				require.Error(t, err)
				switch mode {
				case "403":
					se, ok := models.AsScraperError(err)
					require.True(t, ok)
					assert.Equal(t, http.StatusForbidden, se.StatusCode)
					assert.Equal(t, int32(1), detailHits.Load())
				case "503":
					se, ok := models.AsScraperError(err)
					require.True(t, ok)
					assert.Equal(t, http.StatusServiceUnavailable, se.StatusCode)
				case "cancel":
					assert.ErrorIs(t, err, context.Canceled)
					assert.Equal(t, int32(1), detailHits.Load())
				}
			})
		}
	})
}

type cancelOnCloseBody struct {
	io.ReadCloser
	onClose func()
}

func (b *cancelOnCloseBody) Close() error {
	err := b.ReadCloser.Close()
	if b.onClose != nil {
		b.onClose()
	}
	return err
}

func TestBatch6_GetURLCtxCancelBetweenCandidates(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var detailHits atomic.Int32
	client := resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/ppv/search") {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/html"}},
				Body:       io.NopCloser(strings.NewReader(`<a href="/ppv/detail/1001">item1</a><a href="/ppv/detail/1002">item2</a>`)),
				Request:    r,
			}, nil
		}
		detailHits.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/html"}},
			Body: &cancelOnCloseBody{
				ReadCloser: io.NopCloser(strings.NewReader(`<html><body>Other product</body></html>`)),
				onClose:    cancel,
			},
			Request: r,
		}, nil
	}))
	s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: client, BaseURL: "https://ave.local", RateLimiter: ratelimit.NewLimiter(0)}, language: "en"}
	_, err := s.GetURL(ctx, "STARS-123")
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, int32(1), detailHits.Load())
}

func TestCurrentScopeAVEParseAndLanguage(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<title>Example - AV Entertainment</title><div class="product-description">Meaningful description<script>bad()</script><style>bad</style><a data-target="#more">Read more</a></div>`))
	require.NoError(t, err)
	s := &scraper{language: "ja"}
	result, err := s.ParseHTML(doc, "https://www.aventertainments.com/ppv/detail/ABP-123/")
	require.NoError(t, err)
	require.Equal(t, "Meaningful description", result.Description)
	require.Equal(t, "ja", result.Language)
	require.Equal(t, "http://%", s.applyLanguage("http://%"))
	require.Contains(t, s.applyLanguage("https://www.aventertainments.com/ppv/detail/12345/?languageID=1"), "languageID=2")
	s.language = "en"
	require.Contains(t, s.applyLanguage("https://www.aventertainments.com/ppv/detail/12345/?languageID=2"), "languageID=1")
	doc, err = goquery.NewDocumentFromReader(strings.NewReader(`<meta name="description" content=""><title>No description</title>`))
	require.NoError(t, err)
	require.Empty(t, extractDescription(doc))
	links := extractDetailLinks(`<a href=" ">empty</a><a href="/ppv/detail/12345/">one</a><a href="/ppv/detail/12345/">duplicate</a>`, "https://www.aventertainments.com")
	require.Equal(t, []string{"https://www.aventertainments.com/ppv/detail/12345/"}, links)
}

func TestCurrentScopeAVERawMediaFallbacks(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<html></html>`))
	require.NoError(t, err)
	base := "https://www.aventertainments.com"
	require.Equal(t, base+"/vodimages/gallery/large/fixture.jpg", extractCoverURL(doc, `script has vodimages/gallery/large/fixture.jpg`, base))
	shots := extractScreenshotURLs(doc, `href='https://www.aventertainments.com/vodimages/screenshot/large/fixture.jpg' href='https://www.aventertainments.com/vodimages/screenshot/large/fixture.jpg' src='https://www.aventertainments.com/vodimages/gallery/large/fixture/001.webp'`, base, true)
	require.Equal(t, []string{base + "/vodimages/screenshot/large/fixture.jpg", base + "/vodimages/gallery/large/fixture/001.webp"}, shots)
}

func TestCurrentScopeAVESearchDetailFailure(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		transportErr bool
	}{
		{name: "non-success status", status: http.StatusBadGateway},
		{name: "read failure", transportErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s := &scraper{
				BaseScraper: scraperutil.BaseScraper{
					Enabled:     true,
					RateLimiter: ratelimit.NewLimiter(0),
					Client: resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
						calls++
						if tc.transportErr {
							return nil, io.ErrUnexpectedEOF
						}
						return &http.Response{StatusCode: tc.status, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(""))}, nil
					})),
				},
				language: "en",
			}
			result, err := s.Search(context.Background(), "https://www.aventertainments.com/ppv/detail/12345/")
			require.Nil(t, result)
			require.Error(t, err)
			require.Equal(t, 1, calls)
			if tc.transportErr {
				require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			} else {
				classified, ok := models.AsScraperError(err)
				require.True(t, ok)
				require.Equal(t, tc.status, classified.StatusCode)
			}
		})
	}
}

func aveIDGuardServer(t *testing.T, detailIDs ...string) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		if r.URL.Path == "/ppv/search" {
			for i := range detailIDs {
				fmt.Fprintf(w, `<a href="/ppv/detail/%d/">result</a>`, 1000+i)
			}
			return
		}
		for i, id := range detailIDs {
			if r.URL.Path == fmt.Sprintf("/ppv/detail/%d/", 1000+i) {
				fmt.Fprint(w, buildAVEDetailHTML(id, "Title of "+id, "01/15/2024", "60 min", "Studio", "Desc", nil, nil))
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func TestSearchRejectsResultsForOtherTitles(t *testing.T) {
	for _, tc := range []struct {
		name      string
		requested string
		listed    []string
	}{
		{name: "only result is another title", requested: "ABC-123", listed: []string{"ABC-999"}},
		{name: "only result has a longer series", requested: "PBD-123", listed: []string{"CWPBD-123"}},
		{name: "ARS-123 rejects STARS-123", requested: "ARS-123", listed: []string{"STARS-123"}},
		{name: "MIX-100 rejects AMIX-100", requested: "MIX-100", listed: []string{"AMIX-100"}},
		{name: "S2M-055 rejects S2M-056", requested: "S2M-055", listed: []string{"S2M-056"}},
		{name: "S2M-055 rejects S2MBD-055", requested: "S2M-055", listed: []string{"S2MBD-055"}},
		{name: "n1234 rejects n1235", requested: "n1234", listed: []string{"n1235"}},
		{name: "10mu_020326_01 rejects 10mu_020326_02", requested: "10mu_020326_01", listed: []string{"10mu_020326_02"}},
		{name: "10mu_020326_01 rejects 1pon_020326_01", requested: "10mu_020326_01", listed: []string{"1pon_020326_01"}},
		{name: "ambiguous prefix tie rejects", requested: "LUXU-1500", listed: []string{"259LUXU-1500", "300LUXU-1500"}},
		{name: "IPX-535 rejects IPX-535HD suffix mismatch", requested: "IPX-535", listed: []string{"IPX-535HD"}},
		{name: "unparsed numeric query rejects other title", requested: "12345", listed: []string{"ABC-999"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newAVEHTTPTScraper(aveIDGuardServer(t, tc.listed...), true)
			result, err := s.Search(context.Background(), tc.requested)
			require.Nil(t, result)
			scraperErr, ok := models.AsScraperError(err)
			require.True(t, ok, "want a scraper error, got %v", err)
			require.Equal(t, models.ScraperErrorKindNotFound, scraperErr.Kind)
		})
	}
}

func TestSearchMatchesValidIDFormats(t *testing.T) {
	for _, tc := range []struct {
		name      string
		requested string
		listed    []string
		wantID    string
		wantIndex int
	}{
		{name: "S2M-055", requested: "S2M-055", listed: []string{"S2M-056", "S2M-055"}, wantID: "S2M-055", wantIndex: 1},
		{name: "S2MBD-012", requested: "S2MBD-012", listed: []string{"S2MBD-012"}, wantID: "S2MBD-012", wantIndex: 0},
		{name: "MCB3DBD-25", requested: "MCB3DBD-25", listed: []string{"MCB3DBD-25"}, wantID: "MCB3DBD-25", wantIndex: 0},
		{name: "CW3D2BD-12", requested: "CW3D2BD-12", listed: []string{"CW3D2BD-12"}, wantID: "CW3D2BD-12", wantIndex: 0},
		{name: "n1234 exact", requested: "n1234", listed: []string{"n1235", "n1234"}, wantID: "N1234", wantIndex: 1},
		{name: "n1234 uppercase page", requested: "n1234", listed: []string{"N1234"}, wantID: "N1234", wantIndex: 0},
		{name: "N1234 zero-padded page", requested: "N1234", listed: []string{"n01234"}, wantID: "N01234", wantIndex: 0},
		{name: "10mu_020326_01", requested: "10mu_020326_01", listed: []string{"10mu_020326_02", "10mu_020326_01"}, wantID: "10MU-020326-01", wantIndex: 1},
		{name: "10mu_020326_01 hyphenated page", requested: "10mu_020326_01", listed: []string{"10MU-020326-01"}, wantID: "10MU-020326-01", wantIndex: 0},
		{name: "pacopa_020326_123", requested: "pacopa_020326_123", listed: []string{"pacopa_020326_123"}, wantID: "PACOPA-020326-123", wantIndex: 0},
		{name: "heyzo_hd_1234", requested: "heyzo_hd_1234", listed: []string{"heyzo_hd_1234"}, wantID: "HEYZO-HD-1234", wantIndex: 0},
		{name: "IPX-535", requested: "IPX-535", listed: []string{"IPX-535"}, wantID: "IPX-535", wantIndex: 0},
		{name: "IPX-535 zero-padded page", requested: "IPX-535", listed: []string{"IPX-00535"}, wantID: "IPX-00535", wantIndex: 0},
		{name: "SKYHD-123", requested: "SKYHD-123", listed: []string{"SKYHD-123"}, wantID: "SKYHD-123", wantIndex: 0},
		{name: "HEYZO-1234", requested: "HEYZO-1234", listed: []string{"HEYZO-1234"}, wantID: "HEYZO-1234", wantIndex: 0},
		{name: "1pon_020326_001", requested: "1pon_020326_001", listed: []string{"1PON-020326-001"}, wantID: "1PON-020326-001", wantIndex: 0},
		{name: "carib_020326_001", requested: "carib_020326_001", listed: []string{"CARIB-020326-001"}, wantID: "CARIB-020326-001", wantIndex: 0},
		{name: "050419_844-1pon-1080p", requested: "050419_844-1pon-1080p", listed: []string{"1PON-050419-844"}, wantID: "1PON-050419-844", wantIndex: 0},
		{name: "021226_001-carib-720p", requested: "021226_001-carib-720p", listed: []string{"CARIB-021226-001"}, wantID: "CARIB-021226-001", wantIndex: 0},
		{name: "259LUXU-1500 exact page", requested: "259LUXU-1500", listed: []string{"ABC-999", "259LUXU-1500"}, wantID: "259LUXU-1500", wantIndex: 1},
		{name: "259LUXU-1500 prefers exact over unprefixed", requested: "259LUXU-1500", listed: []string{"LUXU-1500", "259LUXU-1500"}, wantID: "259LUXU-1500", wantIndex: 1},
		{name: "259LUXU-1500 accepts unprefixed page", requested: "259LUXU-1500", listed: []string{"ABC-999", "LUXU-1500"}, wantID: "LUXU-1500", wantIndex: 1},
		{name: "LUXU-1500 accepts prefixed page", requested: "LUXU-1500", listed: []string{"ABC-999", "259LUXU-1500"}, wantID: "259LUXU-1500", wantIndex: 1},
		{name: "dl-IPX-123", requested: "dl-IPX-123", listed: []string{"IPX-123"}, wantID: "IPX-123", wantIndex: 0},
		{name: "IPX-123 against dl-IPX-123 page", requested: "IPX-123", listed: []string{"dl-IPX-123"}, wantID: "IPX-123", wantIndex: 0},
		{name: "st_SSIS-001", requested: "st_SSIS-001", listed: []string{"SSIS-001"}, wantID: "SSIS-001", wantIndex: 0},
		{name: "DL_CWPBD-163", requested: "DL_CWPBD-163", listed: []string{"CWPBD-163"}, wantID: "CWPBD-163", wantIndex: 0},
		{name: "CWPBD-163 against DL_CWPBD-163 page", requested: "CWPBD-163", listed: []string{"DL_CWPBD-163"}, wantID: "CWPBD-163", wantIndex: 0},
		{name: "IPX-535HD exact", requested: "IPX-535HD", listed: []string{"IPX-535", "IPX-535HD"}, wantID: "IPX-535HD", wantIndex: 1},
		{name: "IPX-535H matches IPX-535HD page", requested: "IPX-535H", listed: []string{"IPX-535HD"}, wantID: "IPX-535HD", wantIndex: 0},
		{name: "PBD-123 over earlier CWPBD-123", requested: "PBD-123", listed: []string{"CWPBD-123", "PBD-123"}, wantID: "PBD-123", wantIndex: 1},
		{name: "ST-001 studio series", requested: "ST-001", listed: []string{"ST-001"}, wantID: "ST-001", wantIndex: 0},
		{name: "DL-123 studio series", requested: "DL-123", listed: []string{"DL-123"}, wantID: "DL-123", wantIndex: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newAVEHTTPTScraper(aveIDGuardServer(t, tc.listed...), true)
			result, err := s.Search(context.Background(), tc.requested)
			require.NoError(t, err)
			require.Equal(t, tc.wantID, result.ID)
			wantPath := fmt.Sprintf("/ppv/detail/%d/", 1000+tc.wantIndex)
			require.True(t, strings.Contains(result.SourceURL, wantPath), "got %s, want %s", result.SourceURL, wantPath)
		})
	}
}

func TestMiss2_ExtractIDFromURL_PathBased(t *testing.T) {
	s := newAVEHTTPTScraper(httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})), true)
	id, err := s.ExtractIDFromURL("https://www.aventertainments.com/ppv/detail/12345")
	require.NoError(t, err)
	assert.NotEmpty(t, id)
}

func TestMiss2_ScrapeURL_UnhandledURL(t *testing.T) {
	s := newAVEHTTPTScraper(httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})), true)
	_, err := s.ScrapeURL(context.Background(), "https://example.com/test")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not handled")
}

func TestMiss2_ScrapeURL_RateLimiterError(t *testing.T) {
	s := newAVEHTTPTScraper(httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})), true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := s.ScrapeURL(ctx, "https://www.aventertainments.com/ppv/detail/123/1/1/new_detail")
	require.Error(t, err)
}

func TestMiss2_Search_Disabled(t *testing.T) {
	s := newAVEHTTPTScraper(httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})), false)
	_, err := s.Search(context.Background(), "ABC-123")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disabled")
}

func TestMiss2_GetURLCtx_EmptyID(t *testing.T) {
	s := newAVEHTTPTScraper(httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})), true)
	_, err := s.GetURL(context.Background(), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot be empty")
}

func TestMiss2_FindDate(t *testing.T) {
	assert.Equal(t, "2024/01/15", findDate(`発売日</span><span class="value">2024/01/15</span>`))
	assert.Equal(t, "", findDate("no date here"))
}

func buildAVEDetailHTML(productID, title, releaseDate, runtime, studio, description string, genres, actresses []string) string {
	genreHTML := ""
	for _, g := range genres {
		genreHTML += fmt.Sprintf(`<a href="/ppv/cat?cat_id=1">%s</a>`, g)
	}

	actressHTML := ""
	for _, a := range actresses {
		actressHTML += fmt.Sprintf(`<a href="/ppv/idoldetail?id=1">%s</a>`, a)
	}

	categoriesBlock := ""
	if genreHTML != "" {
		categoriesBlock = fmt.Sprintf(`<div class="value-category">%s</div>`, genreHTML)
	}

	return fmt.Sprintf(`<html>
<head>
<title>%s - AV Entertainment</title>
<meta property="og:title" content="%s"/>
</head>
<body>
<div class="section-title"><h1>%s</h1></div>
<div class="product-info-block-rev">
  <div class="single-info">
    <span class="title">Product ID</span>
    <span class="value">%s</span>
    <span class="tag-title">%s</span>
  </div>
  <div class="single-info">
    <span class="title">Studio</span>
    <span class="value"><a href="/ppv/studio?studio=1">%s</a></span>
  </div>
  <div class="single-info">
    <span class="title">Release Date</span>
    <span class="value">%s</span>
  </div>
  <div class="single-info">
    <span class="title">Runtime</span>
    <span class="value">%s</span>
  </div>
  <div class="single-info">
    <span class="title">Actress</span>
    <span class="value">%s</span>
  </div>
  %s
</div>
<div class="product-description">%s</div>
<div id="PlayerCover"><img src="/vodimages/xlarge/test.jpg"/></div>
<a class="lightbox" href="/vodimages/screenshot/large/test-01.jpg">Screenshot</a>
</body>
</html>`, title, title, title, productID, productID, studio, releaseDate, runtime, actressHTML, categoriesBlock, description)
}

func TestMiss_ScrapeURL_InvalidHTML(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		fmt.Fprint(w, `<html><body>some content</body></html>`)
	}))
	defer ts.Close()

	s := newAVEHTTPTScraper(ts, true)
	result, err := s.ScrapeURL(context.Background(), "https://www.aventertainments.com/ppv/detail/12345/1/1/new_detail?item_no=1pon-012345-001")
	require.NoError(t, err)
	require.NotNil(t, result)
	// Should still return a result even with minimal HTML
	assert.Equal(t, "aventertainment", result.Source)
}

func TestMiss_ExtractActresses_Nil(t *testing.T) {
	actresses := extractActresses(nil)
	assert.Nil(t, actresses)
}

func TestMissingHTMLAdapterPreservesScriptCover(t *testing.T) {
	const sourceURL = "https://www.aventertainments.com/ppv/detail/IPX123/"
	const coverURL = "https://www.aventertainments.com/vodimages/gallery/large/ipx123/cover.jpg"
	const rawHTML = `<html><head><title>Script cover movie - AV Entertainment</title></head><body>
<span class="tag-title">IPX123</span>
<div class="product-description">Description remains intact.</div>
<script>const coverMarkup = "<a class='lightbox' href='` + coverURL + `'>Cover</a>";</script>
</body></html>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(rawHTML))
	require.NoError(t, err)
	require.Zero(t, doc.Find("a.lightbox, #PlayerCover img, meta[property='og:image']").Length(), "cover exists only in script text, not the DOM")
	settings := models.ScraperSettings{Language: "ja", ScrapeBonusScreens: true}
	s := newScraper(&settings, nil, models.FlareSolverrConfig{})
	s.Client.SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Error("HTML parsing must not fetch media or pages")
		return nil, fmt.Errorf("unexpected fixture request")
	}))
	var parser models.HTMLParser = s
	got, err := parser.ParseHTML(doc, sourceURL)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, "IPX123", got.ID)
	require.Equal(t, "IPX123", got.ContentID)
	require.Equal(t, "aventertainment", got.Source)
	require.Equal(t, sourceURL, got.SourceURL)
	require.Equal(t, "ja", got.Language)
	require.Equal(t, "Script cover movie", got.Title)
	require.Equal(t, "Script cover movie", got.OriginalTitle)
	require.Equal(t, "Description remains intact.", got.Description)
	require.Equal(t, coverURL, got.CoverURL, "retain the original absolute URL rather than resolving a raw path relative to the detail page")
	require.Equal(t, coverURL, got.PosterURL)
	require.True(t, got.ShouldCropPoster)
	require.Empty(t, got.ScreenshotURL, "the original cover is not a bonus screenshot")
}

func TestMissingHTMLAdapterRejectsUnrenderableDocument(t *testing.T) {
	// This public adapter accepts caller-owned DOMs, which can contain nodes
	// that the HTTP HTML parser would never produce.
	root := &html.Node{Type: html.DocumentNode}
	invalid := &html.Node{Type: html.ErrorNode}
	root.AppendChild(invalid)
	doc := goquery.NewDocumentFromNode(root)
	settings := models.ScraperSettings{Language: "en"}
	s := newScraper(&settings, nil, models.FlareSolverrConfig{})
	s.Client.SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Error("a rejected document must not trigger HTTP")
		return nil, fmt.Errorf("unexpected fixture request")
	}))
	var parser models.HTMLParser = s
	got, err := parser.ParseHTML(doc, "https://www.aventertainments.com/ppv/detail/IPX123/")
	require.Nil(t, got, "unrenderable input must not yield a partial result")
	require.ErrorContains(t, err, "aventertainment: failed to render document to HTML")
	require.Same(t, invalid, root.FirstChild, "the caller-owned DOM must remain unchanged")
	require.Same(t, root, invalid.Parent)
	require.Equal(t, html.ErrorNode, invalid.Type)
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
				result, err = s.Search(context.Background(), "https://www.aventertainments.com/product_lists.aspx?item_no=ABC-123")
			} else {
				result, err = s.ScrapeURL(context.Background(), "https://www.aventertainments.com/product_lists.aspx?item_no=ABC-123")
			}
			require.Nil(t, result)
			require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
			require.Equal(t, 1, calls)
		})
	}
}

func TestOfflineNestingLimitRejectsSearchLinks(t *testing.T) {
	require.Empty(t, extractDetailLinks(strings.Repeat("<dl>", 511), "https://www.aventertainments.com"))
}

func TestScreenshotCollectorDeduplicatesResolvedURLs(t *testing.T) {
	const base = "https://example.invalid/detail/"
	const content = `<a class="lightbox" href=" "></a>
<a class="lightbox" href="/vodimages/screenshot/large/first.webp"></a>
<a class="lightbox" href="https://example.invalid/vodimages/screenshot/large/first.webp"></a>
<a class="lightbox" href="/vodimages/screenshot/large/second.jpg"></a>
<img src="/vodimages/gallery/large/fixture/001.webp">
<img src="https://example.invalid/vodimages/gallery/large/fixture/001.webp">`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(content))
	require.NoError(t, err)
	standard := []string{
		"https://example.invalid/vodimages/screenshot/large/first.webp",
		"https://example.invalid/vodimages/screenshot/large/second.jpg",
	}
	require.Equal(t, standard, extractScreenshotURLs(doc, content, base, false))
	require.Equal(t, append(standard, "https://example.invalid/vodimages/gallery/large/fixture/001.webp"),
		extractScreenshotURLs(doc, content, base, true))
}

func TestPerformerNamesNormalizeWhitespaceWithoutEmptyEntries(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<a href="/ppv/idoldetail/1">&#x3000;&nbsp;&#9;</a><a href="/ppv/idoldetail/1"> Solo </a><a href="/ppv/idoldetail/1"> Ada&nbsp;Van&#x2009;Example </a><a href="/ppv/idoldetail/1">花子</a><a href="/ppv/idoldetail/1">Solo</a><a href="/ppv/idoldetail/1">&#x200b;</a>`))
	require.NoError(t, err)
	got := extractActresses(doc.Selection)
	require.Equal(t, []models.ActressInfo{
		{FirstName: "Solo"},
		{FirstName: "Ada", LastName: "Van Example"},
		{JapaneseName: "花子"},
		{FirstName: "\u200b"},
	}, got)
}

// TestExtractIDFromURLV3 tests ExtractIDFromURL
func TestExtractIDFromURLV3(t *testing.T) {
	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      resty.New(),
			Enabled:     true,
			BaseURL:     "https://www.aventertainment.com",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}

	t.Run("valid product URL", func(t *testing.T) {
		id, err := scraper.ExtractIDFromURL("https://www.aventertainment.com/product/AB-123/")
		require.NoError(t, err)
		assert.NotEmpty(t, id)
	})

	t.Run("invalid URL", func(t *testing.T) {
		_, err := scraper.ExtractIDFromURL("://invalid")
		require.Error(t, err)
	})
}
