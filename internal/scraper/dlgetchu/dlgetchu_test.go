package dlgetchu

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
)

func testSettings(baseURL string) *models.ScraperSettings {
	return &models.ScraperSettings{
		Enabled:   true,
		RateLimit: 0,
		BaseURL:   baseURL,
	}
}

// TestScraper_Name tests the Name method
func TestScraper_Name(t *testing.T) {
	settings := testSettings("https://dl.getchu.com")
	scraper := newScraper(settings, nil, models.FlareSolverrConfig{})
	assert.Equal(t, "dlgetchu", scraper.Name())
}

// TestScraper_GetURL tests URL generation for various scenarios
func TestScraper_GetURL(t *testing.T) {
	tests := []struct {
		name        string
		id          string
		expectedErr bool
		expectedURL string
	}{
		{
			name:        "URL input - returns as-is",
			id:          "https://dl.getchu.com/i/item12345",
			expectedErr: false,
			expectedURL: "https://dl.getchu.com/i/item12345",
		},
		{
			name:        "Empty ID - returns error",
			id:          "",
			expectedErr: true,
			expectedURL: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := testSettings("https://dl.getchu.com")
			scraper := newScraper(settings, nil, models.FlareSolverrConfig{})
			url, err := scraper.GetURL(context.Background(), tt.id)
			if tt.expectedErr {
				assert.Error(t, err, "GetURL should fail for empty ID")
				assert.Empty(t, url)
			} else {
				assert.NoError(t, err, "GetURL should succeed for valid URL")
				assert.Equal(t, tt.expectedURL, url)
			}
		})
	}
}

// TestResolveDownloadProxyForHost tests proxy resolution
func TestResolveDownloadProxyForHost(t *testing.T) {
	settings := testSettings("https://dl.getchu.com")
	scraper := newScraper(settings, nil, models.FlareSolverrConfig{})

	tests := []struct {
		name     string
		host     string
		expected bool
	}{
		{
			name:     "DLGetchu host",
			host:     "dl.getchu.com",
			expected: true,
		},
		{
			name:     "Getchu host",
			host:     "www.getchu.com",
			expected: true,
		},
		{
			name:     "Empty host",
			host:     "",
			expected: false,
		},
		{
			name:     "Non-getchu host",
			host:     "example.com",
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, ok := scraper.ResolveDownloadProxyForHost(tt.host)
			assert.Equal(t, tt.expected, ok, "Should match expected result for %s", tt.host)
		})
	}
}

// TestSearchDisabled tests Search behavior when scraper is disabled
func TestSearchDisabled(t *testing.T) {
	settings := testSettings("https://dl.getchu.com")
	settings.Enabled = false
	s := newScraper(settings, nil, models.FlareSolverrConfig{})

	result, err := s.Search(context.Background(), "12345")

	assert.Nil(t, result)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "DLgetchu scraper is disabled")
}

func TestBatch6_GetURLCtxPropagatesErrorsAndAborts(t *testing.T) {
	t.Run("cancelled context before direct check", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), BaseURL: "http://dl.getchu.local", RateLimiter: ratelimit.NewLimiter(0)}}
		_, err := s.GetURL(ctx, "12345")
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("cancelled context before search loop", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), BaseURL: "http://dl.getchu.local", RateLimiter: ratelimit.NewLimiter(0)}}
		_, err := s.GetURL(ctx, "non-numeric")
		require.ErrorIs(t, err, context.Canceled)
	})

	for _, status := range []int{http.StatusForbidden, http.StatusUnavailableForLegalReasons, http.StatusTooManyRequests} {
		t.Run("direct "+http.StatusText(status), func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(status)
			}))
			defer srv.Close()

			s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), BaseURL: srv.URL, RateLimiter: ratelimit.NewLimiter(0)}}
			_, err := s.GetURL(context.Background(), "12345")
			require.Error(t, err)
			se, ok := models.AsScraperError(err)
			require.True(t, ok)
			assert.Equal(t, status, se.StatusCode)
			assert.Equal(t, int32(1), hits.Load())
		})

		t.Run("search "+http.StatusText(status), func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(status)
			}))
			defer srv.Close()

			s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), BaseURL: srv.URL, RateLimiter: ratelimit.NewLimiter(0)}}
			_, err := s.GetURL(context.Background(), "non-numeric")
			require.Error(t, err)
			se, ok := models.AsScraperError(err)
			require.True(t, ok)
			assert.Equal(t, status, se.StatusCode)
			assert.Equal(t, int32(1), hits.Load())
		})
	}

	t.Run("cloudflare challenge aborts immediately", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<html><title>Just a moment...</title><body>Checking your browser before accessing</body></html>`))
		}))
		defer srv.Close()

		s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), BaseURL: srv.URL, RateLimiter: ratelimit.NewLimiter(0)}}
		_, err := s.GetURL(context.Background(), "12345")
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, models.ScraperErrorKindBlocked, se.Kind)
		assert.Equal(t, int32(1), hits.Load())
	})

	t.Run("503 surfaced instead of NotFound", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), BaseURL: srv.URL, RateLimiter: ratelimit.NewLimiter(0)}}
		_, err := s.GetURL(context.Background(), "12345")
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, http.StatusServiceUnavailable, se.StatusCode)
	})

	t.Run("transport error surfaced and ctx canceled during fetch aborts", func(t *testing.T) {
		s := &scraper{
			BaseScraper: scraperutil.BaseScraper{
				Client: resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
					return nil, errors.New("connection refused")
				})),
				BaseURL:     "http://dl.getchu.local",
				RateLimiter: ratelimit.NewLimiter(0),
			},
		}
		_, err := s.GetURL(context.Background(), "non-numeric")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "connection refused")

		sCancel := &scraper{
			BaseScraper: scraperutil.BaseScraper{
				Client: resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
					return nil, context.DeadlineExceeded
				})),
				BaseURL:     "http://dl.getchu.local",
				RateLimiter: ratelimit.NewLimiter(0),
			},
		}
		_, err = sCancel.GetURL(context.Background(), "12345")
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})
}

func TestExtractIDFromURLDeep2(t *testing.T) {
	s := &scraper{}
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{"plain numeric ID", "12345", "12345", false},
		{"partial numeric (no match)", "1234abc", "", true},
		{"prefixed id=", "id=67890", "67890", false},
		{"no match", "no id here", "", true},
		{"item URL", "https://dl.getchu.com/i/item12345", "12345", false},
		{"id query URL", "http://dl.getchu.com/item?id=67890", "67890", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := s.ExtractIDFromURL(tt.input)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tt.want, got)
			}
		})
	}
}

func TestExtractGenresDeep2(t *testing.T) {
	html := `<a href="genre_id=1">Genre1</a><a href="genre_id=2">Genre2</a><a href="genre_id=1">Genre1</a>`
	genres := extractGenres(html)
	assert.Equal(t, []string{"Genre1", "Genre2"}, genres)
}

func mustDoc(t *testing.T, html string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)
	return doc
}

func TestParseHTML_ExtractsRuntime(t *testing.T) {
	html := `９０分 <meta property="og:title" content="Title">`
	doc := mustDoc(t, html)
	result := ParseHTML(doc, html, "http://dl.getchu.com/i/item123456")
	assert.Equal(t, 90, result.Runtime)
}

func TestParseHTML_ExtractsMaker(t *testing.T) {
	html := `<a href="dojin_circle_detail.php?id=1">Maker A</a> <meta property="og:title" content="Title">`
	doc := mustDoc(t, html)
	result := ParseHTML(doc, html, "http://dl.getchu.com/i/item123456")
	assert.Equal(t, "Maker A", result.Maker)
}

func TestParseHTML_ExtractsDescription(t *testing.T) {
	html := `作品内容</td><td>This is a detailed description.</td> <meta property="og:title" content="Title">`
	doc := mustDoc(t, html)
	result := ParseHTML(doc, html, "http://dl.getchu.com/i/item123456")
	assert.Equal(t, "This is a detailed description.", result.Description)
}

func TestParseDetailPageFinal_WithCover(t *testing.T) {
	htmlStr := `<html><body>
<meta property="og:title" content="Cover Test">
<img src="/data/item_img/abc/12345top.jpg">
</body></html>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlStr))
	if err != nil {
		t.Fatalf("Failed to parse HTML: %v", err)
	}
	result := parseDetailPage(doc, htmlStr, "http://dl.getchu.com/i/item12345", "12345")
	if result.CoverURL == "" {
		t.Error("expected cover URL")
	}
}

// dlgetchuSearchPage is the shape of a live /search/search_list.php page
// (trimmed): a sidebar ranking, the 検索結果 box holding the results, and a
// detailed-search box below it.
func dlgetchuSearchPage(results string) string {
	return `<html><body><table><tr>
<td class="m_main_l"><a href="https://dl.getchu.com/i/item4099999">Ranking #1</a></td>
<td class="m_main_c">
<table><tr><td class="waku_title_pro" align="left"><div>検索結果<br></div></td></tr>
<tr><td class="waku_main" align="center">` + results + `</td></tr></table>
<table><tr><td class="waku_title_pro" align="left"><div>商業作品｜詳細検索<br></div></td></tr>
<tr><td class="waku_main" align="center"><form action="/search/search_list.php"></form></td></tr></table>
</td>
<td class="m_main_r"><a href="/i/item4088888">Pickup</a></td>
</tr></table></body></html>`
}

func dlgetchuResult(itemID, title string) string {
	return fmt.Sprintf(`<table><tr>
<td><a href="https://dl.getchu.com/i/item%[1]s"><img src="/data/item_img/1/%[1]s/%[1]ssmall.jpg"></a></td>
<td><div><a href="https://dl.getchu.com/i/item%[1]s">%[2]s</a> (ブランド：<a href="https://dl.getchu.com/search/search_list.php?action=search&mode=search&brand_id=1">Brand</a>)</div></td>
</tr></table>`, itemID, title)
}

// dlgetchuIDGuardServer answers the keyword search with results, and any
// other page that takes search_keyword (the site's section top pages, which
// ignore it) with a new-arrivals list.
func dlgetchuIDGuardServer(t *testing.T, results string) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch {
		case r.URL.Path == "/search/search_list.php" && r.URL.Query().Get("action") == "search":
			fmt.Fprint(w, dlgetchuSearchPage(results))
		case r.URL.Query().Has("search_keyword"):
			fmt.Fprint(w, `<html><body><div>新着作品</div><a href="/i/item4077777">New arrival</a></body></html>`)
		case strings.HasPrefix(r.URL.Path, "/i/item"):
			id := strings.TrimPrefix(r.URL.Path, "/i/item")
			fmt.Fprintf(w, `<html><head><meta property="og:title" content="Item %[1]s"></head><body><div>作品ID：%[1]s</div></body></html>`, id)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

func TestSearchRejectsLinksThatAreNotTheRequestedTitle(t *testing.T) {
	for _, tc := range []struct {
		name    string
		results string
	}{
		{name: "no works found", results: `該当データがありません`},
		{name: "results name other titles", results: dlgetchuResult("4011111", "ABP-1234 another title") + dlgetchuResult("4022222", "Unrelated cosplay")},
		{name: "matching title links no item number", results: `<a href="/i/itemlegacy">ABP-123</a>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts := dlgetchuIDGuardServer(t, tc.results)
			s := newScraper(testSettings(ts.URL), nil, models.FlareSolverrConfig{})
			result, err := s.Search(context.Background(), "ABP-123")
			require.Nil(t, result)
			scraperErr, ok := models.AsScraperError(err)
			require.True(t, ok, "want a scraper error, got %v", err)
			require.Equal(t, models.ScraperErrorKindNotFound, scraperErr.Kind)
		})
	}
}

func TestSearchTakesTheResultWhoseTitleCarriesTheRequestedID(t *testing.T) {
	ts := dlgetchuIDGuardServer(t, dlgetchuResult("4011111", "Unrelated cosplay")+dlgetchuResult("4022222", "【ABP-123】 Wanted title"))
	s := newScraper(testSettings(ts.URL), nil, models.FlareSolverrConfig{})
	result, err := s.Search(context.Background(), "ABP-123")
	require.NoError(t, err)
	require.Equal(t, "4022222", result.ID)
	require.Equal(t, ts.URL+"/i/item4022222", result.SourceURL)
}

func TestGetURLReportsTheDetailErrorWhenTheSearchPageIsMissing(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/i/item12345" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(ts.Close)
	s := newScraper(testSettings(ts.URL), nil, models.FlareSolverrConfig{})
	_, err := s.GetURL(context.Background(), "12345")
	scraperErr, ok := models.AsScraperError(err)
	require.True(t, ok, "want a scraper error, got %v", err)
	require.Equal(t, http.StatusServiceUnavailable, scraperErr.StatusCode)
}

func TestScrapeURLUsesPageIdentityAndDeduplicatesScreenshots(t *testing.T) {
	const sourceURL = "https://dl.getchu.com/detail/featured"
	const html = `<html><head><title>Fixture title</title></head><body>
<div>作品ID: 12345</div>
<a href="/data/item_img/demo/first.jpg" class="highslide">First</a>
<a href="/data/item_img/demo/first.jpg" class="highslide">Duplicate</a>
<a href="/data/item_img/demo/second.webp" class="highslide">Second</a>
</body></html>`
	calls := 0
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	s.Client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, http.MethodGet, req.Method)
		require.Equal(t, sourceURL, req.URL.String())
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/html; charset=utf-8"}}, Request: req, Body: io.NopCloser(strings.NewReader(html))}, nil
	}))

	// The URL has no item identifier: the fetched page must supply it instead.
	result, err := s.ScrapeURL(context.Background(), sourceURL)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, calls)
	require.Equal(t, "12345", result.ID)
	require.Equal(t, "12345", result.ContentID)
	require.Equal(t, "Fixture title", result.Title)
	require.Equal(t, "dlgetchu", result.Source)
	require.Equal(t, sourceURL, result.SourceURL)
	require.Equal(t, []string{
		"https://dl.getchu.com/data/item_img/demo/first.jpg",
		"https://dl.getchu.com/data/item_img/demo/second.webp",
	}, result.ScreenshotURL, "duplicates must not displace the next distinct screenshot")
}

func TestGetURLNumericCandidateAvoidsSearch(t *testing.T) {
	const wantURL = "https://dl.getchu.com/i/item12345"
	calls := 0
	s := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: "https://dl.getchu.com"}, nil, models.FlareSolverrConfig{})
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	s.Client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, http.MethodGet, req.Method)
		require.Equal(t, wantURL, req.URL.String(), "a valid numeric detail page must bypass keyword searches")
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader("<title>Fixture title</title>"))}, nil
	}))

	got, err := s.GetURL(context.Background(), " 12345 ")
	require.NoError(t, err)
	require.Equal(t, wantURL, got)
	require.Equal(t, 1, calls)
}

func TestScrapeURL_UnhandledURL(t *testing.T) {
	settings := testSettings("http://dl.getchu.com")
	s := newScraper(settings, nil, models.FlareSolverrConfig{})
	_, err := s.ScrapeURL(context.Background(), "https://example.com/i/item12345")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not handled")
}

// --- Search with httptest.NewServer: HTTP-level integration tests ---

// --- getURLCtx: numeric ID pattern (needs prefix like /item or id=) ---

func TestOfflineDetailSearchPropagatesFetchFailure(t *testing.T) {
	for _, status := range []int{0, 502} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			calls := 0
			s := &scraper{
				BaseScraper: scraperutil.BaseScraper{
					Enabled:     true,
					BaseURL:     "https://dl.getchu.com",
					RateLimiter: ratelimit.NewLimiter(0),
					Client: resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
						calls++
						if status == 0 {
							return nil, io.ErrUnexpectedEOF
						}
						return &http.Response{StatusCode: status, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(""))}, nil
					})),
				},
			}
			result, err := s.Search(context.Background(), "https://dl.getchu.com/i/item12345")
			require.Nil(t, result)
			require.Error(t, err)
			require.Equal(t, 1, calls)
			if status == 0 {
				require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			} else {
				classified, ok := models.AsScraperError(err)
				require.True(t, ok)
				require.Equal(t, models.ScraperErrorKindUnavailable, classified.Kind)
				require.Equal(t, http.StatusBadGateway, classified.StatusCode)
			}
		})
	}
}
func TestOfflineLegacyItemURLPreservesIdentifier(t *testing.T) {
	s := &scraper{}
	id, err := s.ExtractIDFromURL("https://dl.getchu.com/i/itemlegacy/")
	require.NoError(t, err)
	require.Equal(t, "legacy", id)
}

// x/net/html's documented 512-node limit includes implied html/body nodes.
// These fixtures are only about 2KB and do not require a failing reader seam.
func TestOfflineHTMLNestingLimit(t *testing.T) {
	_, err := goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 510)))
	require.NoError(t, err)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 511)))
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	t.Run("keyword search page", func(t *testing.T) {
		s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
		s.Client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(strings.Repeat("<dl>", 511)))}, nil
		}))
		result, err := s.Search(context.Background(), "ABP-123")
		require.Nil(t, result)
		require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	})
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
				result, err = s.Search(context.Background(), "https://dl.getchu.com/i/item1234567")
			} else {
				result, err = s.ScrapeURL(context.Background(), "https://dl.getchu.com/i/item1234567")
			}
			require.Nil(t, result)
			require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
			require.Equal(t, 1, calls)
		})
	}
}

// TestExtractIDFromURLV3 tests ExtractIDFromURL
func TestExtractIDFromURLV3(t *testing.T) {
	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      resty.New(),
			Enabled:     true,
			BaseURL:     "https://www.dlsite.com",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}

	t.Run("item URL", func(t *testing.T) {
		id, err := scraper.ExtractIDFromURL("https://www.dlsite.com/i/item123456")
		require.NoError(t, err)
		assert.NotEmpty(t, id)
	})

	t.Run("invalid URL", func(t *testing.T) {
		_, err := scraper.ExtractIDFromURL("://invalid")
		require.Error(t, err)
	})
}

func TestParseDetailPageV4(t *testing.T) {
	detailHTML := `<html>
<body>
<div id="work_name"><a>Test Doujin Work</a></div>
<div class="work_maker"><a>Circle A</a></div>
<table>
	<tr><th>販売日</th><td>2024/01/15</td></tr>
</table>
</body>
</html>`

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(detailHTML))
	require.NoError(t, err)

	result := parseDetailPage(doc, detailHTML, "https://dl.getchu.com/work/=/product_id/RJ123456", "RJ123456")
	require.NotNil(t, result)
	assert.Equal(t, "RJ123456", result.ID)
}
