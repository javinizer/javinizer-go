package dmm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/remasterid"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// createTestSettings creates ScraperSettings for testing
func createTestSettings(enabled bool, extra map[string]any) models.ScraperSettings {
	_ = extra // extra is no longer used; scraper-specific fields moved to ScraperSettings
	settings := models.ScraperSettings{
		Enabled: enabled,
	}
	return settings
}

// createTestDMMOptions creates dmmOptions for testing
func createTestDMMOptions(scrapeActress, useBrowser bool) dmmOptions {
	return dmmOptions{
		ScrapeActress: scrapeActress,
		Browser: models.BrowserConfig{
			Enabled: useBrowser,
			Timeout: 30,
		},
	}
}

// testGlobalProxy is a non-nil proxy config used to avoid nil pointer dereference in NewHTTPClient
var testGlobalProxy = &models.ProxyConfig{}

// testGlobalFlareSolverr is a zero-value FlareSolverr config for testing
var testGlobalFlareSolverr = models.FlareSolverrConfig{}

func ptrBool(b bool) *bool { return &b }

// TestParseHTML_NewSite verifies parsing of video.dmm.co.jp HTML
func TestParseHTML_NewSite(t *testing.T) {
	htmlContent := `
<!DOCTYPE html>
<html>
<head>
	<meta property="og:title" content="Test New Site Title">
	<meta property="og:description" content="This is the description from new site.">
	<meta property="og:image" content="https://awsimgsrc.dmm.co.jp/pics_dig/video/ipx00535/ipx00535pl.jpg">
	<script type="application/ld+json">
	{
		"@context": "http://schema.org",
		"@type": "VideoObject",
		"name": "Test Video",
		"description": "This is the JSON-LD description.",
		"aggregateRating": {
			"ratingValue": 4.5,
			"ratingCount": 200
		}
	}
	</script>
</head>
<body>
	<h1>Test New Site Title</h1>

	<!-- Table with metadata -->
	<table>
		<tr>
			<th>メーカー</th>
			<td><a href="/maker/1">New Studio</a></td>
		</tr>
		<tr>
			<th>シリーズ</th>
			<td><a href="/series/1">New Series</a></td>
		</tr>
	</table>

	<!-- Screenshots -->
	<img src="https://awsimgsrc.dmm.co.jp/pics_dig/video/ipx00535/ipx00535-1.jpg" />
	<img src="https://awsimgsrc.dmm.co.jp/pics_dig/video/ipx00535/ipx00535-2.jpg" />
	<img src="https://awsimgsrc.dmm.co.jp/pics_dig/video/ipx00535/ipx00535pl.jpg" />
</body>
</html>
`

	settings := createTestSettings(true, nil)
	settings.ScrapeActress = ptrBool(true)
	scraper := newScraper(&settings, testGlobalProxy, testGlobalFlareSolverr, createTestDMMOptions(true, false))

	doc, err := parseHTMLString(htmlContent)
	require.NoError(t, err)

	stubDMMMetadataRequests(t, scraper)
	result, err := scraper.parseHTML(context.Background(), doc, "https://video.dmm.co.jp/av/content/?id=ipx00535")
	require.NoError(t, err)

	assert.Equal(t, "dmm", result.Source)
	assert.Equal(t, "Test New Site Title", result.Title)
	// Description can come from JSON-LD or og:description
	assert.NotEmpty(t, result.Description)
	assert.True(t, strings.Contains(result.Description, "JSON-LD description") || strings.Contains(result.Description, "new site"))
	assert.Equal(t, "New Studio", result.Maker)
	assert.Equal(t, "New Series", result.Series)
	assert.NotNil(t, result.Rating)
	assert.Equal(t, 9.0, result.Rating.Score) // 4.5 * 2 = 9.0
	assert.Equal(t, 200, result.Rating.Votes)
	assert.Contains(t, result.CoverURL, "pl.jpg") // Should contain cover file
	assert.Len(t, result.ScreenshotURL, 2)        // Should not include pl.jpg cover
}

// TestExtractRating_OldSite verifies rating extraction from old site
func TestExtractRating_OldSite(t *testing.T) {
	tests := []struct {
		name          string
		html          string
		expectNil     bool
		expectedScore float64
		expectedVotes int
	}{
		{
			name:          "word rating with votes",
			html:          `<html><head></head><body><strong>Four点</strong><p class="d-review__evaluates">評価数: <strong>50</strong></p></body></html>`,
			expectNil:     false,
			expectedScore: 8.0, // Four * 2 = 8.0
			expectedVotes: 50,
		},
		{
			name:          "numeric rating",
			html:          `<html><head></head><body><strong>4.5点</strong><p class="d-review__evaluates">評価数: <strong>100</strong></p></body></html>`,
			expectNil:     false,
			expectedScore: 9.0, // 4.5 * 2 = 9.0
			expectedVotes: 100,
		},
		{
			name:          "new dcd-review format",
			html:          `<html><head></head><body><div class="dcd-review__points"><p class="dcd-review__average">平均評価<strong>4.5</strong></p><p class="dcd-review__evaluates">総評価数<strong>2</strong>（1件のコメント）</p></div></body></html>`,
			expectNil:     false,
			expectedScore: 9.0, // 4.5 * 2 = 9.0
			expectedVotes: 2,
		},
		{
			name:          "hybrid new score + legacy votes fallback",
			html:          `<html><head></head><body><p class="dcd-review__average">平均評価<strong>4.5</strong></p><p class="d-review__evaluates">評価数: <strong>100</strong></p></body></html>`,
			expectNil:     false,
			expectedScore: 9.0, // 4.5 * 2 = 9.0
			expectedVotes: 100,
		},
		{
			name:      "no rating",
			html:      `<html><body>No rating</body></html>`,
			expectNil: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := createTestSettings(true, nil)
			scraper := newScraper(&settings, testGlobalProxy, testGlobalFlareSolverr, createTestDMMOptions(false, false))

			doc, err := parseHTMLString(tt.html)
			require.NoError(t, err)

			rating := scraper.extractRating(doc, false)

			if tt.expectNil {
				assert.Nil(t, rating)
			} else {
				require.NotNil(t, rating)
				assert.Equal(t, tt.expectedScore, rating.Score)
				assert.Equal(t, tt.expectedVotes, rating.Votes)
			}
		})
	}
}

// Helper function to parse HTML string into goquery document
func parseHTMLString(html string) (*goquery.Document, error) {
	reader := strings.NewReader(html)
	return goquery.NewDocumentFromReader(reader)
}

// TestExtractCandidateURLs_ExcludePatterns verifies excluded URL patterns
func TestExtractCandidateURLs_ExcludePatterns(t *testing.T) {
	tests := []struct {
		name             string
		html             string
		contentID        string
		enableBrowser    bool
		shouldBeExcluded bool
		description      string
	}{
		{
			name: "Rental product pages included as last resort",
			html: `
				<a href="https://www.dmm.co.jp/rental/-/detail/=/cid=mdb087/">Rental</a>
			`,
			contentID:        "mdb087",
			enableBrowser:    false,
			shouldBeExcluded: false,
			description:      "/rental/ product page URLs should be included as last resort",
		},
		{
			name: "Rental search pages excluded",
			html: `
				<a href="https://www.dmm.co.jp/rental/-/search/=/searchstr=mdb087/">Rental Search</a>
			`,
			contentID:        "mdb087",
			enableBrowser:    false,
			shouldBeExcluded: true,
			description:      "/rental/-/search/ URLs should be excluded",
		},
		{
			name: "Streaming excluded when browser mode disabled",
			html: `
				<a href="https://video.dmm.co.jp/av/content/?id=mdb087">Streaming</a>
			`,
			contentID:        "mdb087",
			enableBrowser:    false,
			shouldBeExcluded: true,
			description:      "video.dmm.co.jp should be excluded when browser mode is disabled",
		},
		{
			name: "Streaming included when browser mode enabled",
			html: `
				<a href="https://video.dmm.co.jp/av/content/?id=mdb087">Streaming</a>
			`,
			contentID:        "mdb087",
			enableBrowser:    true,
			shouldBeExcluded: false,
			description:      "video.dmm.co.jp should be included when browser mode is enabled",
		},
		{
			name: "Monthly standard not excluded",
			html: `
				<a href="https://www.dmm.co.jp/monthly/standard/-/detail/=/cid=61mdb087/">Monthly</a>
			`,
			contentID:        "61mdb087",
			enableBrowser:    false,
			shouldBeExcluded: false,
			description:      "/monthly/standard/ should not be excluded",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := createTestSettings(true, nil)
			settings.UseBrowser = tt.enableBrowser
			scraper := newScraper(&settings, testGlobalProxy, testGlobalFlareSolverr, createTestDMMOptions(false, tt.enableBrowser))

			doc, err := parseHTMLString(fmt.Sprintf("<html><body>%s</body></html>", tt.html))
			require.NoError(t, err)

			candidates := scraper.extractCandidateURLs(doc, tt.contentID)

			if tt.shouldBeExcluded {
				assert.Empty(t, candidates, tt.description)
			} else {
				assert.NotEmpty(t, candidates, tt.description)
			}
		})
	}
}

// TestGetURL_NoRepository verifies error when repository is nil
func TestGetURL_NoRepository(t *testing.T) {
	settings := createTestSettings(true, nil)

	// Create scraper with nil repository
	scraper := newScraper(&settings, testGlobalProxy, testGlobalFlareSolverr, createTestDMMOptions(false, false))

	_, err := scraper.GetURL(context.Background(), "ipx-535")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "movie not found on DMM")
}

func TestFilterPlaceholderScreenshots(t *testing.T) {
	ctx := context.Background()

	placeholderImage := make([]byte, 100)
	for i := range placeholderImage {
		placeholderImage[i] = byte(i)
	}
	hash := sha256.Sum256(placeholderImage)
	placeholderHash := hex.EncodeToString(hash[:])

	nonPlaceholderImage := make([]byte, 500)
	for i := range nonPlaceholderImage {
		nonPlaceholderImage[i] = byte(255 - i)
	}

	tests := []struct {
		name           string
		setupServer    func() *httptest.Server
		urls           []string
		thresholdBytes int64
		hashes         []string
		wantLen        int
	}{
		{
			name: "empty input returns empty output",
			setupServer: func() *httptest.Server {
				return nil
			},
			urls:           []string{},
			thresholdBytes: 10 * 1024,
			hashes:         []string{},
			wantLen:        0,
		},
		{
			name: "placeholder filtered out",
			setupServer: func() *httptest.Server {
				return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodHead {
						w.Header().Set("Content-Length", "100")
						return
					}
					w.Write(placeholderImage)
				}))
			},
			urls:           []string{"placeholder-url"},
			thresholdBytes: 10 * 1024,
			hashes:         []string{placeholderHash},
			wantLen:        0,
		},
		{
			name: "non-placeholder kept",
			setupServer: func() *httptest.Server {
				return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodHead {
						w.Header().Set("Content-Length", "500")
						return
					}
					w.Write(nonPlaceholderImage)
				}))
			},
			urls:           []string{"non-placeholder-url"},
			thresholdBytes: 10 * 1024,
			hashes:         []string{placeholderHash},
			wantLen:        1,
		},
		{
			name: "mixed URLs filtered correctly",
			setupServer: func() *httptest.Server {
				return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodHead {
						w.Header().Set("Content-Length", "100")
						return
					}
					w.Write(placeholderImage)
				}))
			},
			urls:           []string{"url1", "url2", "url3"},
			thresholdBytes: 10 * 1024,
			hashes:         []string{placeholderHash},
			wantLen:        0,
		},
		{
			name: "small image filtered via default hash match",
			setupServer: func() *httptest.Server {
				return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodHead {
						w.Header().Set("Content-Length", "100")
						return
					}
					w.Write(placeholderImage)
				}))
			},
			urls:           []string{"small-image"},
			thresholdBytes: 10 * 1024,
			hashes:         []string{placeholderHash},
			wantLen:        0,
		},
		{
			name: "large file kept",
			setupServer: func() *httptest.Server {
				return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodHead {
						w.Header().Set("Content-Length", "15360")
						return
					}
				}))
			},
			urls:           []string{"large-image"},
			thresholdBytes: 10 * 1024,
			hashes:         []string{},
			wantLen:        1,
		},
		{
			name: "404 response kept",
			setupServer: func() *httptest.Server {
				return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusNotFound)
				}))
			},
			urls:           []string{"missing-image"},
			thresholdBytes: 10 * 1024,
			hashes:         []string{},
			wantLen:        1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := tt.setupServer()
			if server != nil {
				defer server.Close()
			}

			// Replace URL placeholder with actual server URL
			urls := make([]string, len(tt.urls))
			for i, u := range tt.urls {
				if server != nil {
					urls[i] = server.URL
				} else {
					urls[i] = u
				}
			}

			settings := models.ScraperSettings{
				Enabled:                true,
				ExtraPlaceholderHashes: tt.hashes,
			}

			scraper := newScraper(&settings, testGlobalProxy, testGlobalFlareSolverr, createTestDMMOptions(false, false))
			require.NotNil(t, scraper)

			if tt.thresholdBytes != 10*1024 {
				scraper.settings.PlaceholderThresholdKB = int(tt.thresholdBytes / 1024)
			}

			filtered := scraper.filterPlaceholderScreenshots(ctx, urls)
			assert.Equal(t, tt.wantLen, len(filtered))
		})
	}
}

func TestStreamingAttributeSelectorsIgnoreMissingAndEmptyAttributes(t *testing.T) {
	s := &scraper{}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<html><body>
 <div></div><div style=""></div><div style="background-image: url(https://example.com/cover.jpg)"></div>
 <img><img src=""><img src="https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/abc/abc-1.jpg?size=large">
 <a>Trailer</a><a onclick="">Trailer</a><a onclick="video('https://example.com/trailer.mp4')">Trailer</a>
 </body></html>`))
	require.NoError(t, err)
	require.Equal(t, "https://example.com/cover.jpg", s.extractCoverURLNewSite(doc, "abc"))
	require.Equal(t, []string{"https://pics.dmm.co.jp/digital/video/abc/abc-1.jpg"}, s.extractScreenshotsNewSite(doc))
	require.Equal(t, "https://example.com/trailer.mp4", s.extractTrailerURLNewSite(doc))
}

func (s *scraper) tryDirectURLs(ctx context.Context, contentID string) []urlCandidate {
	candidates, _ := s.tryDirectURLsWithErr(ctx, contentID)
	return candidates
}

func fetchWithBrowser(parentCtx context.Context, targetURL string, timeout int, proxyProfile *models.ProxyProfile, envLookup func(string) string, fs afero.Fs) (string, error) {
	page, err := fetchWithBrowserConfig(parentCtx, targetURL, models.BrowserConfig{Timeout: timeout}, proxyProfile, envLookup, fs)
	return page.HTML, err
}

func TestBatch6_GetURLCtxWithResolutionAbortsOn403AndCtxCancel(t *testing.T) {
	t.Run("search 403 aborts immediately", func(t *testing.T) {
		repo := newDMMTestRepo(t)
		require.NoError(t, repo.Create(context.Background(), &models.ContentIDMapping{
			SearchID: "IPX-535", ContentID: "ipx00535", Source: "dmm",
		}))

		var hits atomic.Int32
		s := &scraper{
			enabled:       true,
			contentIDRepo: repo,
			rateLimiter:   ratelimit.NewLimiter(0),
			client: resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				hits.Add(1)
				return &http.Response{
					StatusCode: http.StatusForbidden,
					Body:       io.NopCloser(strings.NewReader("geo blocked")),
					Request:    r,
				}, nil
			})),
		}

		_, _, err := s.getURLCtxWithResolution(context.Background(), "IPX-535")
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, http.StatusForbidden, se.StatusCode)
		assert.Equal(t, int32(1), hits.Load())
	})

	t.Run("search request returning context.Canceled aborts immediately", func(t *testing.T) {
		repo := newDMMTestRepo(t)
		require.NoError(t, repo.Create(context.Background(), &models.ContentIDMapping{
			SearchID: "IPX-535", ContentID: "ipx00535", Source: "dmm",
		}))

		var hits atomic.Int32
		s := &scraper{
			enabled:       true,
			contentIDRepo: repo,
			rateLimiter:   ratelimit.NewLimiter(0),
			client: resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				hits.Add(1)
				return nil, context.Canceled
			})),
		}

		_, _, err := s.getURLCtxWithResolution(context.Background(), "IPX-535")
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, int32(1), hits.Load())
	})

	t.Run("direct URL probe 403 aborts immediately", func(t *testing.T) {
		repo := newDMMTestRepo(t)
		require.NoError(t, repo.Create(context.Background(), &models.ContentIDMapping{
			SearchID: "IPX-535", ContentID: "ipx00535", Source: "dmm",
		}))

		var directHits atomic.Int32
		s := &scraper{
			enabled:       true,
			contentIDRepo: repo,
			rateLimiter:   ratelimit.NewLimiter(0),
			client: resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if strings.HasPrefix(r.URL.Path, "/search/") {
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader("<html></html>")),
						Request:    r,
					}, nil
				}
				directHits.Add(1)
				return &http.Response{
					StatusCode: http.StatusForbidden,
					Body:       io.NopCloser(strings.NewReader("blocked")),
					Request:    r,
				}, nil
			})),
		}

		_, _, err := s.getURLCtxWithResolution(context.Background(), "IPX-535")
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, http.StatusForbidden, se.StatusCode)
		assert.Equal(t, int32(1), directHits.Load())
	})
}

func TestBatch6_BrowserConfigBinaryPathAndProxyURL(t *testing.T) {
	env := func(k string) string {
		if k == "CHROME_BIN" {
			return "/env/chrome-bin"
		}
		return "/env/chrome-path"
	}
	assert.Equal(t, "/custom/chrome", resolveBrowserBinaryPath(" /custom/chrome ", env))
	assert.Equal(t, "/env/chrome-bin", resolveBrowserBinaryPath("", env))
	assert.Equal(t, "/env/chrome-path", resolveBrowserBinaryPath("", func(k string) string {
		if k == "CHROME_PATH" {
			return "/env/chrome-path"
		}
		return ""
	}))

	emptyURL, err := buildBrowserProxyURL(nil)
	require.NoError(t, err)
	assert.Empty(t, emptyURL)

	encoded, err := buildBrowserProxyURL(&models.ProxyProfile{
		URL:      "proxy.example.com:8080",
		Username: "u@name",
		Password: "p:w/d#1",
	})
	require.NoError(t, err)
	assert.Equal(t, "http://u%40name:p%3Aw%2Fd%231@proxy.example.com:8080", encoded)

	_, err = buildBrowserProxyURL(&models.ProxyProfile{URL: "http://proxy.invalid/%zz"})
	require.Error(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = fetchWithBrowserConfig(
		ctx,
		"https://video.dmm.co.jp/av/content/?id=ipx00535",
		models.BrowserConfig{BinaryPath: "/nonexistent/chrome-bin", Timeout: 1},
		&models.ProxyProfile{URL: "http://proxy.invalid/%zz"},
		func(string) string { return "" },
		afero.NewMemMapFs(),
	)
	require.Error(t, err)
}

func TestGetURLResolvesBlankCachedContentID(t *testing.T) {
	const (
		searchID  = "TST-123"
		contentID = "tst00123"
		related   = "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=tst00123/"
		unrelated = "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=alt00042/"
	)
	for _, tc := range []struct {
		name     string
		value    string
		hasMatch bool
	}{
		{name: "empty mapping", hasMatch: true},
		{name: "whitespace mapping", value: " \t ", hasMatch: true},
		{name: "no matching listing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			repo := newDMMTestRepo(t)
			require.NoError(t, repo.Create(ctx, &models.ContentIDMapping{
				SearchID: searchID, ContentID: tc.value, Source: "dmm",
			}))
			s := newDMMSearchContainmentScraper(t, repo)
			// A different product of the same URL priority comes first.
			body := `<a href="` + unrelated + `">Another product</a>`
			if tc.hasMatch {
				body += `<a href="` + related + `">Requested product</a>`
			}
			s.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
				require.Contains(t, []string{searchURLFor("tst123"), searchURLFor("tst-123"), searchURLFor(contentID)}, u)
				return http.StatusOK, body
			}})

			got, err := s.GetURL(ctx, searchID)
			mapping, lookupErr := repo.FindBySearchID(ctx, searchID)
			require.NoError(t, lookupErr)
			if !tc.hasMatch {
				require.ErrorContains(t, err, "no matching content-id")
				require.Empty(t, got)
				require.Equal(t, tc.value, mapping.ContentID, "a failed lookup must not cache the unrelated ID")
				return
			}
			require.NoError(t, err)
			require.Equal(t, related, got)
			require.Equal(t, contentID, mapping.ContentID)
		})
	}
}

func TestCleanupDirectProbeQueuedCancellationStopsHTTP(t *testing.T) {
	limiter := ratelimit.NewLimiter(time.Hour)
	require.NoError(t, limiter.Wait(context.Background())) // Reserve the immediate slot.
	ctx, cancel := context.WithCancel(context.Background())
	observed := &dmmObservedWaitContext{Context: ctx, waiting: make(chan struct{})}
	var requests atomic.Int32
	s := &scraper{
		rateLimiter: limiter,
		client: resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			requests.Add(1)
			return dmmCancellationResponse(req, http.StatusOK), nil
		})),
	}
	result := make(chan []urlCandidate, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		result <- s.tryDirectURLs(observed, "ssis00200")
	}()
	t.Cleanup(func() {
		cancel()
		<-finished
	})
	select {
	case <-observed.waiting:
		// This caller has not reached HTTP: its real limiter is selecting on
		// the embedded context's Done channel behind the reserved slot.
	case <-time.After(2 * time.Second):
		t.Fatal("direct probe did not queue behind the reserved limiter slot")
	}
	cancel()
	select {
	case got := <-result:
		require.Nil(t, got)
		require.Zero(t, requests.Load())
		require.ErrorIs(t, observed.Err(), context.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("queued limiter cancellation did not terminate the probe")
	}
}

func TestExtractContentIDCandidatesDeep_NilDoc(t *testing.T) {
	candidates := extractContentIDCandidates(nil, []string{"test"})
	assert.Empty(t, candidates)
}

func TestNormalizeIDDeep_AllZeros(t *testing.T) {
	assert.Equal(t, "ABP-000", normalizeID("abp00000"))
}

// The compacted forms of T-28123-HD and T28-123-HD are identical, so display
// verification must compare separator-pinned identities: a candidate page
// whose 品番 collides with the query under compaction is rejected instead of
// accepting and caching metadata for the wrong release.
func TestVerifyCandidateDisplayIDT28SeparatorCollision(t *testing.T) {
	pageDisplay := func(display string) func(u string) (int, string) {
		return func(u string) (int, string) {
			return 200, `<html><body><table><tr><th>品番</th><td>` + display + `</td></tr></table></body></html>`
		}
	}

	for _, tc := range []struct {
		name, query, pageDisplay, cid string
		want                          displayStatus
	}{
		{"t28 query vs T-series page", "T28-123-HD", "T-28123-HD", "1t28123h", displayRejected},
		{"t query vs T28 page", "T-28123-HD", "T28-123-HD", "t28123h", displayRejected},
		{"t28 query matching page", "T28-123-HD", "T28-123-HD", "1t28123h", displayVerified},
		{"t query matching page", "T-28123-HD", "T-28123-HD", "t28123h", displayVerified},
		{"separator variants of one identity", "T28.123.HD", "t28-123-HD", "1t28123h", displayVerified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newRemasterTestScraper(t)
			s.client.SetTransport(&remasterRoundTripper{serve: pageDisplay(tc.pageDisplay)})
			st, err := s.verifyCandidateDisplayID(context.Background(), tc.query, []string{"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=" + tc.cid + "/"})
			require.NoError(t, err)
			assert.Equal(t, tc.want, st)
		})
	}
}

// TestCloseV2 tests Close method
func TestCloseV2(t *testing.T) {
	scraper := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{}, dmmOptions{})
	err := scraper.Close()
	require.NoError(t, err)
}

// TestScrapeURLV2_Disabled tests ScrapeURL when URL is not handled
func TestScrapeURLV2_Disabled(t *testing.T) {
	scraper := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{}, dmmOptions{})

	_, err := scraper.ScrapeURL(context.Background(), "https://example.com/not-handled")
	require.Error(t, err)
}

// Benchmark_ErrorHandling measures performance of error path
func Benchmark_ErrorHandling(b *testing.B) {
	settings := models.ScraperSettings{
		Enabled: true,
	}
	scraper := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{}, createTestDMMOptions(false, false))

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = scraper.ResolveContentID(fmt.Sprintf("TEST-%d", i))
	}
}

// fillMarkerIDFromURL derives a direct URL scrape's canonical display spelling
// from the URL cid when the page publishes no 品番 row — but only for H/HD
// marker cids, whose number matches the display number. AI marker cids do not
// encode the display number, so they never derive. These direct unit tests
// pin every guard of the fill (ScrapeURL-flow coverage lives in
// parse_html_scrapeurl_fill_test.go).
func TestFillMarkerIDFromURL(t *testing.T) {
	t.Run("h marker cid fills the canonical display id", func(t *testing.T) {
		res := &models.ScraperResult{}
		fillMarkerIDFromURL(res, "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1rct00156h/")
		assert.Equal(t, "RCT-00156H", res.ID, "the empty page id is filled from the URL cid's canonical spelling")
	})

	t.Run("ai marker cid leaves the id empty", func(t *testing.T) {
		res := &models.ScraperResult{}
		fillMarkerIDFromURL(res, "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=dv00899ai/")
		assert.Empty(t, res.ID, "AI cid numbers are unrelated to display numbers (dv00899ai maps to DV-818AI), so only the page 品番 may publish the id")
	})

	t.Run("non-marker cid leaves the id empty", func(t *testing.T) {
		res := &models.ScraperResult{}
		fillMarkerIDFromURL(res, "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=abp1234/")
		assert.Empty(t, res.ID, "a cid without a remaster marker must not fabricate a display id")
	})

	t.Run("url without an extractable cid leaves the id empty", func(t *testing.T) {
		res := &models.ScraperResult{}
		fillMarkerIDFromURL(res, "https://www.dmm.co.jp/digital/videoa/-/list/=/sort=rank/")
		assert.Empty(t, res.ID, "no cid in the URL means nothing to derive the id from")
	})

	t.Run("existing id wins over the fill", func(t *testing.T) {
		res := &models.ScraperResult{ID: "DV-818AI"}
		fillMarkerIDFromURL(res, "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1rct00156h/")
		assert.Equal(t, "DV-818AI", res.ID, "a page-parsed id is never overwritten by the URL-derived spelling")
	})

	t.Run("nil result is a no-op", func(t *testing.T) {
		fillMarkerIDFromURL(nil, "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1rct00156h/")
	})
}

type staticSearchTransport struct{}

func (t *staticSearchTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	body := `<a href="https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=abc/">candidate</a>`
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

func TestSearch_RateLimitWaitCanceledReturnsError(t *testing.T) {
	s, repo := newRemasterTestScraper(t)
	s.useBrowser = false
	s.rateLimiter = ratelimit.NewLimiter(time.Hour)
	require.NoError(t, repo.Create(context.Background(), &models.ContentIDMapping{
		SearchID: "ABC", ContentID: "abc", Source: s.Name(),
	}))
	s.client.SetTransport(&staticSearchTransport{})

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	result, err := s.Search(ctx, "abc")
	require.Error(t, err)
	require.Nil(t, result)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Contains(t, err.Error(), "rate limit wait failed")
}

func TestNormalizeContentIDDeep2_Amateur(t *testing.T) {
	// Amateur IDs with 4+ letter prefix don't get zero-padding
	result := normalizeContentID("oreco183")
	assert.Equal(t, "oreco183", result)
}

func TestHiraganaToRomajiDeep2_NonHiragana(t *testing.T) {
	// Non-hiragana characters should pass through
	assert.Equal(t, "abc", hiraganaToRomaji("abc"))
	assert.Equal(t, "", hiraganaToRomaji(""))
}

// Prefix membership alone does not prove whether compact t28 spells T-28N
// or T28-N. Keep the raw CID and require a page identity that agrees with the
// possible number, marker and catalog suffix. AI numbers remain unbound.
func TestScrapeURLUnprovenT28PrefixRequiresVerifiedPage(t *testing.T) {
	type pageCase struct {
		name, display, wantID string
		wantError             bool
	}
	for _, source := range []struct{ prefix, tail, suffix string }{
		{"55", "123", ""},
		{"55", "00123", ""},
		{"874", "123", ""},
		{"1038", "123", ""},
		{"n_1137", "123", ""},
		{"77", "123", ""},
		{"h_999", "123", ""},
		{"n_600", "123", ""},
		{"55", "1234", "e"},
		{"n_1137", "00123", "z"},
		{"77", "00123456789012345678901234567890", ""},
	} {
		for _, marker := range []string{"h", "hd", "ai"} {
			cid := source.prefix + "t28" + source.tail + source.suffix + marker
			assert.Empty(t, t28CidDisplayID(cid), "unproven prefix cannot derive a display ID")
			folded, wrongMarker := "H", "AI"
			tNumber, t28Number := "28"+source.tail, remasterid.TrimNumberZeros(source.tail)
			if marker == "ai" {
				folded, wrongMarker = "AI", "H"
				tNumber, t28Number = "28999", "456"
			}
			suffix := strings.ToUpper(source.suffix)
			wrongSuffix := "Z"
			if suffix == "Z" {
				wrongSuffix = "E"
			}
			tID, t28ID := "T-"+tNumber+suffix+folded, "T28-"+t28Number+suffix+folded
			pages := []pageCase{
				{"missing row", "", "", false},
				{"unparseable row", "unknown", "", false},
				{"verified T boundary", tID, tID, false},
				{"verified T28 boundary", t28ID, t28ID, false},
				{"foreign series", "ABC-" + t28Number + suffix + folded, "", true},
				{"wrong marker", "T-" + tNumber + suffix + wrongMarker, "", true},
				{"wrong suffix", "T28-" + t28Number + wrongSuffix + folded, "", true},
				{"markerless T", "T-" + tNumber + suffix, "", true},
				{"markerless T28", "T28-" + t28Number + suffix, "", true},
			}
			if marker != "ai" {
				pages = append(pages,
					pageCase{"wrong T number", "T-" + tNumber + "1" + suffix + folded, "", true},
					pageCase{"wrong T28 number", "T28-" + t28Number + "1" + suffix + folded, "", true})
			}
			for _, page := range pages {
				t.Run(cid+"/"+page.name, func(t *testing.T) {
					s, _ := newRemasterTestScraper(t)
					s.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
						body := `<html><body><h1 id='title' class='item'>Fixture product</h1><table>`
						if page.display != "" {
							body += `<tr><td>品番：</td><td>` + page.display + `</td></tr>`
						}
						return 200, body + `</table></body></html>`
					}})
					result, err := s.ScrapeURL(context.Background(), "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid="+cid+"/")
					if page.wantError {
						require.Error(t, err)
						assert.Nil(t, result)
						assert.Contains(t, err.Error(), "different release")
						return
					}
					require.NoError(t, err)
					require.NotNil(t, result)
					assert.Equal(t, cid, result.ContentID, "literal CID must remain unchanged")
					assert.Equal(t, page.wantID, result.ID)
				})
			}
		}
	}
}

func TestT28CIDDisplayIDPreservesOtherInputs(t *testing.T) {
	assert.Equal(t, "T-28123H", canonicalRemasterDisplayID("T-28123-HD"))
	for _, tc := range []struct{ cid, wantID string }{
		{"t28123h", "T-28123H"},
		{"t281234hd", "T-281234H"},
		{"dv00899ai", "DV-00899AI"},
		{"unparseable", "UNPARSEABLE"},
	} {
		t.Run(tc.cid, func(t *testing.T) {
			assert.Equal(t, tc.wantID, t28CidDisplayID(tc.cid))
		})
	}
}

func TestResolveContentIDCtx_NoMatchPreservesCacheAndRecovers(t *testing.T) {
	ctx := context.Background()
	repo := newDMMTestRepo(t)
	require.NoError(t, repo.Create(ctx, &models.ContentIDMapping{
		SearchID: "ABP-420", ContentID: "abp00420", Source: "dmm",
	}))
	before, err := repo.GetAll(ctx)
	require.NoError(t, err)
	require.Len(t, before, 1)
	require.Equal(t, "ABP-420", before[0].SearchID)
	require.Equal(t, "abp00420", before[0].ContentID)
	require.Equal(t, "dmm", before[0].Source)
	_, err = repo.FindBySearchID(ctx, "IPX-535")
	require.True(t, database.IsNotFound(err), "target must start uncached: %v", err)

	var settings models.ScraperSettings
	// Decode explicit zeros through the normal configuration path, rather than
	// mutating the prepared client or limiter to suppress retries and delays.
	require.NoError(t, json.Unmarshal([]byte(`{"enabled":true,"rate_limit":0,"timeout":5,"retry_count":0,"use_browser":false,"scrape_actress":false}`), &settings))
	s := newScraper(&settings, nil, models.FlareSolverrConfig{}, dmmOptions{ContentIDRepo: repo})
	require.Zero(t, s.Config().RateLimit)
	require.Zero(t, s.client.RetryCount)
	require.False(t, s.useBrowser)
	require.False(t, s.scrapeActress)

	// Literal URLs keep the expected query order independent of the resolver's
	// query builder. Every accepted request is served by this owned transport.
	queries := []string{
		"https://www.dmm.co.jp/search/=/searchstr=ipx535/",
		"https://www.dmm.co.jp/search/=/searchstr=ipx00535/",
		"https://www.dmm.co.jp/search/=/searchstr=ipx-535/",
	}
	const nonProductAnchors = `
		<a href="/help/">Help</a>
		<a href="/search/=/searchstr=ipx535/">IPX-535</a>
		<a href="/mono/dvd/-/detail/=/cid=abp00420/">Other product</a>`
	responses := map[string]string{
		queries[0]: "<html><body>" + nonProductAnchors + "</body></html>",
		queries[1]: "<html><body>" + nonProductAnchors + "</body></html>",
		queries[2]: "<html><body>" + nonProductAnchors + "</body></html>",
	}
	var requested []string
	s.client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requested = append(requested, req.Method+" "+req.URL.String())
		require.Equal(t, http.MethodGet, req.Method)
		body, ok := responses[req.URL.String()]
		require.True(t, ok, "unexpected offline request: %s", req.URL)
		return dmmFixtureResponse(req, http.StatusOK, body), nil
	}))

	// A successful search response is not evidence of a matching product.
	// Navigation text and an unrelated product must not create any cache row.
	got, err := s.ResolveContentIDCtx(ctx, "IPX-535")
	require.Empty(t, got)
	require.Error(t, err)
	scraperErr, ok := models.AsScraperError(err)
	require.True(t, ok)
	require.Equal(t, "DMM", scraperErr.Scraper)
	require.Equal(t, models.ScraperErrorKindNotFound, scraperErr.Kind)
	require.False(t, scraperErr.Retryable)
	require.False(t, scraperErr.Temporary)
	require.Zero(t, scraperErr.StatusCode)
	require.Contains(t, scraperErr.Message, "no matching content-id")
	wantRequests := []string{"GET " + queries[0], "GET " + queries[1], "GET " + queries[2]}
	require.Equal(t, wantRequests, requested)
	_, err = repo.FindBySearchID(ctx, "IPX-535")
	require.True(t, database.IsNotFound(err), "a miss must remain uncached: %v", err)
	afterMiss, err := repo.GetAll(ctx)
	require.NoError(t, err)
	require.Equal(t, before, afterMiss, "a miss must preserve every persisted field of unrelated mappings")

	// Only the upstream page changes. The same scraper and real repository must
	// recover on the first query, without a cached miss preventing fresh work.
	responses[queries[0]] = "<html><body>" + nonProductAnchors + `
		<a href="/mono/dvd/-/detail/=/cid=ipx00535/">IPX-535 result</a>
		</body></html>`
	got, err = s.ResolveContentIDCtx(ctx, "IPX-535")
	require.NoError(t, err)
	require.Equal(t, "ipx00535", got)
	wantRequests = append(wantRequests, "GET "+queries[0])
	require.Equal(t, wantRequests, requested, "a genuine match must stop query fallback")
	cached, err := repo.FindBySearchID(ctx, "IPX-535")
	require.NoError(t, err)
	require.Equal(t, "IPX-535", cached.SearchID)
	require.Equal(t, "ipx00535", cached.ContentID)
	require.Equal(t, "dmm", cached.Source)
	require.NotZero(t, cached.ID)
	require.False(t, cached.CreatedAt.IsZero())
	afterRecovery, err := repo.GetAll(ctx)
	require.NoError(t, err)
	require.Equal(t, []models.ContentIDMapping{before[0], *cached}, afterRecovery,
		"recovery must add only the verified target, preserving the unrelated row")

	got, err = s.ResolveContentIDCtx(ctx, "IPX-535")
	require.NoError(t, err)
	require.Equal(t, "ipx00535", got)
	require.Equal(t, wantRequests, requested, "a cache hit must perform no HTTP requests")
	afterCacheHit, err := repo.GetAll(ctx)
	require.NoError(t, err)
	require.Equal(t, afterRecovery, afterCacheHit, "a cache hit must not rewrite persisted mappings")
}

// TestNewScraperDisabledConfig verifies that newScraper() respects the enabled configuration.
func TestNewScraperDisabledConfig(t *testing.T) {
	settings := models.ScraperSettings{
		Enabled: false,
		// Note: DMM-specific fields moved to ScraperSettings
	}

	scraper := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{}, createTestDMMOptions(false, false))

	assert.NotNil(t, scraper, "New should return a non-nil scraper")
	assert.False(t, scraper.IsEnabled(), "Scraper should be disabled when config.Enabled=false")
}

func TestScrapeURLStreamingMetadataContract(t *testing.T) {
	const sourceURL = "https://video.dmm.co.jp/av/content/?id=abc00123"
	for _, tc := range []struct {
		name, metadata, title, description, maker string
		structured                                bool
	}{
		{"structured metadata wins", `<script type="application/ld+json">{"@type":"Product","name":"Structured title","description":"Structured description","brand":{"name":"Structured maker"},"image":"https://fixtures.invalid/structured.jpg","subjectOf":{"uploadDate":"2025-02-03","genre":["Drama","Documentary"],"contentUrl":"https://fixtures.invalid/trailer.mp4"},"aggregateRating":{"ratingValue":4.25,"ratingCount":17}}</script>`, "Structured title", "Structured description", "Structured maker", true},
		{"HTML fallback without product metadata", ``, "HTML title", "HTML description", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestDMMScraper(t)
			body := `<html><head><meta property="og:title" content="Meta title"><meta property="og:description" content="HTML description"><meta property="og:image" content="https://fixtures.invalid/html.jpg">` + tc.metadata + `</head><body><h1>HTML title</h1></body></html>`
			var requests []string
			s.client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				requests = append(requests, r.Method+" "+r.URL.String())
				if r.Method != http.MethodGet || r.URL.String() != sourceURL {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					return nil, fmt.Errorf("unexpected request")
				}
				return dmmFixtureResponse(r, http.StatusOK, body), nil
			}))
			result, err := s.ScrapeURL(context.Background(), sourceURL)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, []string{"GET " + sourceURL}, requests)
			require.Equal(t, "ABC-123", result.ID)
			require.Equal(t, "abc00123", result.ContentID)
			require.Equal(t, sourceURL, result.SourceURL)
			require.Equal(t, "dmm", result.Source)
			require.Equal(t, "ja", result.Language)
			require.Equal(t, tc.title, result.Title)
			require.Equal(t, tc.title, result.OriginalTitle)
			require.Equal(t, tc.description, result.Description)
			require.Equal(t, tc.maker, result.Maker)
			require.Empty(t, result.Actresses)
			require.Empty(t, result.ScreenshotURL)
			if tc.structured {
				require.Equal(t, "https://fixtures.invalid/structured.jpg", result.CoverURL)
				require.Equal(t, "https://fixtures.invalid/trailer.mp4", result.TrailerURL)
				require.NotNil(t, result.ReleaseDate)
				require.True(t, result.ReleaseDate.Equal(time.Date(2025, 2, 3, 0, 0, 0, 0, time.UTC)))
				require.Equal(t, []string{"Drama", "Documentary"}, result.Genres)
				require.NotNil(t, result.Rating)
				require.Equal(t, 8.5, result.Rating.Score)
				require.Equal(t, 17, result.Rating.Votes)
			} else {
				require.Equal(t, "https://fixtures.invalid/html.jpg", result.CoverURL)
				require.Empty(t, result.TrailerURL)
				require.Nil(t, result.ReleaseDate)
				require.Empty(t, result.Genres)
				require.Nil(t, result.Rating)
			}
			require.Equal(t, result.CoverURL, result.PosterURL)
			require.True(t, result.ShouldCropPoster)
		})
	}
}

func TestExtractTrailerURLUsesSourceSiteMarkup(t *testing.T) {
	// Both page generations can contain promotional video markup. Select the
	// relevant extractor using the detail page's source, not DOM order.
	doc := boundaryDocument(t, `<a class="fn-sampleVideoBtn" onclick="video_url: 'https://media.example/legacy.mp4'"></a><video><source src="https://media.example/streaming.mp4"></video>`)
	for _, tc := range []struct {
		name, sourceURL, want string
	}{
		{"legacy", "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=abc001/", "https://media.example/legacy.mp4"},
		{"streaming", "https://video.dmm.co.jp/av/content/?id=abc001", "https://media.example/streaming.mp4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, (&scraper{}).extractTrailerURL(doc, tc.sourceURL))
		})
	}

	require.Empty(t, (&scraper{}).extractTrailerURL(boundaryDocument(t, `<p>No trailer</p>`), "https://video.dmm.co.jp/av/content/?id=abc001"))
}
