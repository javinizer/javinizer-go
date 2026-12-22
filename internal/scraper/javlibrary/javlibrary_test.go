package javlibrary

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperconfig"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/html"
)

func TestExtractIDFromURL(t *testing.T) {
	settings := models.ScraperSettings{
		Enabled:  false,
		Language: "en",
		BaseURL:  "http://www.javlibrary.com",
	}
	s := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{})

	tests := []struct {
		name     string
		url      string
		expected string
		wantErr  bool
	}{
		{"query param v", "https://www.javlibrary.com/en/?v=javli123", "javli123", false},
		{"path with v", "https://www.javlibrary.com/?v=javli456", "javli456", false},
		{"empty path", "https://www.javlibrary.com/", "", true},
		{"short segment", "https://www.javlibrary.com/abc", "", true},
		{"html page yields stable derived id", "https://www.javlibrary.com/en/javliay67q.html", "javliay67q", false},
		{"html page with ja yields stable derived id", "https://www.javlibrary.com/ja/javc4dd12.html", "javc4dd12", false},
		{"short html page yields derived id", "https://www.javlibrary.com/ab.html", "ab", false},
		{"non-html extension stripped", "https://www.javlibrary.com/en/abcde.json", "abcde", false},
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

func TestScraper_LanguageNormalization(t *testing.T) {
	tests := []struct {
		name     string
		language string
		wantLang string
	}{
		{"Korean (invalid, normalize to en)", "ko", "en"},
		{"French (invalid, normalize to en)", "fr", "en"},
		{"invalid code (normalize to en)", "xx", "en"},
		{"Chinese Simplified (valid)", "cn", "cn"},
		{"Chinese Traditional (valid)", "tw", "tw"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := models.ScraperSettings{
				Enabled:  false,
				Language: tt.language,
				BaseURL:  "http://www.javlibrary.com",
			}

			scraper := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{})
			assert.Equal(t, tt.wantLang, scraper.language)
		})
	}
}

// TestScraper_SearchDisabled verifies that Search returns an error when disabled
func TestScraper_SearchDisabled(t *testing.T) {
	settings := models.ScraperSettings{
		Enabled:  false,
		Language: "en",
		BaseURL:  "http://www.javlibrary.com",
	}

	scraper := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{})

	_, err := scraper.Search(context.Background(), "IPX-123")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "disabled")
}

func TestExtractVideoID(t *testing.T) {
	s := newScraper(&models.ScraperSettings{
		Enabled:  false,
		Language: "en",
		BaseURL:  "http://www.javlibrary.com",
	}, &models.ProxyConfig{}, models.FlareSolverrConfig{})

	html := `<div id="video_id" class="item"><table><tbody><tr><td class="header">ID:</td><td class="text">ONED-120</td></tr></tbody></table></div>`
	assert.Equal(t, "ONED-120", s.extractVideoID(html))
	assert.Equal(t, "", s.extractVideoID(`<div id="video_info">no video id</div>`))
	// Bounded regex: a later td.text outside video_id must not be captured.
	badHTML := `<div id="video_title"></div><div id="video_release_date"><table><td class="text">2024-01-01</td></table></div>`
	assert.Equal(t, "", s.extractVideoID(badHTML), "must not capture td.text outside video_id element")

	// video_id div exists but has no td.text element inside → return empty
	emptyVidHTML := `<div id="video_id"><table><tr><td class="header">ID:</td></tr></table></div>`
	assert.Equal(t, "", s.extractVideoID(emptyVidHTML), "must return empty when video_id has no td.text")
}

func TestRedactPageURL(t *testing.T) {
	// Strips userinfo and non-v query params
	result := redactPageURL("https://user:pass@www.javlibrary.com/en/?v=javmeABCDE&token=secret")
	assert.NotContains(t, result, "user:pass")
	assert.NotContains(t, result, "token=secret")
	assert.Contains(t, result, "v=javmeABCDE")

	// Invalid URL returns input as-is
	result2 := redactPageURL("://invalid")
	assert.Equal(t, "://invalid", result2)
}

func TestLanguageFromURL(t *testing.T) {
	assert.Equal(t, "en", languageFromURL("https://www.javlibrary.com/en/javliay67q.html", "ja"))
	assert.Equal(t, "ja", languageFromURL("https://www.javlibrary.com/ja/?v=javmeABCDE", "en"))
	assert.Equal(t, "en", languageFromURL("https://www.javlibrary.com/en/?v=javmeABCDE", "ja"))
	// Fallback when no language in path
	assert.Equal(t, "ja", languageFromURL("https://www.javlibrary.com/?v=javmeABCDE", "ja"))
	// Invalid URL returns fallback
	assert.Equal(t, "en", languageFromURL("://invalid", "en"))
}

func TestPageIDFromURL(t *testing.T) {
	// ?v= query parameter
	assert.Equal(t, "javmeABCDE", pageIDFromURL("https://www.javlibrary.com/en/?v=javmeABCDE"))
	// .html path basename
	assert.Equal(t, "javliay67q", pageIDFromURL("https://www.javlibrary.com/en/javliay67q.html"))
	// Path with extension stripped
	assert.Equal(t, "test123", pageIDFromURL("https://www.javlibrary.com/en/test123.html"))
	// Invalid URL returns empty
	assert.Equal(t, "", pageIDFromURL("://invalid"))
	// No path segments
	assert.Equal(t, "", pageIDFromURL("https://www.javlibrary.com/"))
}

func TestIsDirectPageURL_ErrorBranch(t *testing.T) {
	// Invalid URL should return false (covers parse error branch)
	assert.False(t, isDirectPageURL("://invalid-url"))
	assert.False(t, isDirectPageURL(""))
}

func TestBatch6_CookieStoreDedupAndConcurrentSnapshot(t *testing.T) {
	var mu sync.Mutex
	seenHeaders := make([]string, 0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenHeaders = append(seenHeaders, r.Header.Get("Cookie"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<html><title>OK</title></html>"))
	}))
	defer srv.Close()

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      resty.New(),
			RateLimiter: ratelimit.NewLimiter(0),
		},
	}

	s.cookies.Store(nil)
	assert.Nil(t, s.cookies.Snapshot())

	s.cookies.Store([]http.Cookie{
		{Name: "cf_clearance", Value: "v1"},
		{Name: "", Value: "ignored"},
	})
	s.cookies.Store([]http.Cookie{
		{Name: "cf_clearance", Value: "v2"},
		{Name: "over18", Value: "18"},
	})
	snap := s.cookies.Snapshot()
	require.Len(t, snap, 2)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			s.cookies.Store([]http.Cookie{{Name: "cf_clearance", Value: "v3"}})
		}()
		go func() {
			defer wg.Done()
			html, err := s.fetchPageCtx(context.Background(), srv.URL+"/page")
			assert.NoError(t, err)
			assert.Contains(t, html, "OK")
		}()
	}
	wg.Wait()

	assert.Empty(t, s.Client.Cookies)
	assert.Len(t, s.cookies.Snapshot(), 2)
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, seenHeaders, 8)
	for _, h := range seenHeaders {
		assert.Contains(t, h, "cf_clearance=")
		assert.Contains(t, h, "over18=18")
	}
}

func nameOverrideSettings() models.ScraperSettings {
	return models.ScraperSettings{Enabled: true, Language: "en", ActressNameOverrides: scraperconfig.ActressNameOverrides{
		"aa6sc": {SourceName: "Yorimoto Shiori", FirstName: "Shiori", LastName: "Yorimoto"},
	}}
}

func TestCastNameOverrideGuards(t *testing.T) {
	for _, tc := range []struct {
		name, attrs, display string
		applied              bool
	}{
		{"live", ` href="vl_star.php?s=aa6sc" rel="tag"`, "Yorimoto Shiori", true},
		{"duplicate href conflicting", ` href="vl_star.php?s=aa6sc" href="vl_star.php?s=other"`, "Yorimoto Shiori", false},
		{"duplicate href reversed", ` href="vl_star.php?s=other" href="vl_star.php?s=aa6sc"`, "Yorimoto Shiori", false},
		{"duplicate href same", ` href="vl_star.php?s=aa6sc" href="vl_star.php?s=aa6sc"`, "Yorimoto Shiori", false},
		{"duplicate href case", ` href="vl_star.php?s=aa6sc" HREF="vl_star.php?s=other"`, "Yorimoto Shiori", false},
		{"uppercase href", ` HREF="vl_star.php?s=aa6sc"`, "Yorimoto Shiori", true},
		{"not anchor", `bbr href="vl_star.php?s=aa6sc"`, "Yorimoto Shiori", false},
		{"unquoted", ` href=vl_star.php?s=aa6sc rel=tag`, "Yorimoto Shiori", true},
		{"quoted href text is not attribute", ` title='href="vl_star.php?s=other"' href="vl_star.php?s=aa6sc"`, "Yorimoto Shiori", true},
		{"boolean attribute", ` disabled href="vl_star.php?s=aa6sc"`, "Yorimoto Shiori", true},
		{"malformed quote", ` href="vl_star.php?s=aa6sc`, "Yorimoto Shiori", false},
		{"single quote", ` href='vl_star.php?s=aa6sc'`, "Yorimoto Shiori", true},
		{"localized", ` href="/en/vl_star.php?s=aa6sc"`, "Yorimoto Shiori", true},
		{"whitespace", ` href="vl_star.php?s=aa6sc"`, " Yorimoto　 Shiori ", true},
		{"other ID", ` href="vl_star.php?s=other"`, "Yorimoto Shiori", false},
		{"changed name", ` href="vl_star.php?s=aa6sc"`, "Yorimoto New", false},
		{"case", ` href="vl_star.php?s=aa6sc"`, "yorimoto Shiori", false},
		{"native", ` href="vl_star.php?s=aa6sc"`, "依本しおり", false},
		{"stage", ` href="vl_star.php?s=aa6sc"`, "RION", false},
		{"absent href", "", "Yorimoto Shiori", false},
		{"invalid URL", ` href="%zz"`, "Yorimoto Shiori", false},
		{"invalid query", ` href="vl_star.php?s=%zz"`, "Yorimoto Shiori", false},
		{"external", ` href="https://other.invalid/vl_star.php?s=aa6sc"`, "Yorimoto Shiori", false},
		{"protocol relative", ` href="//other.invalid/vl_star.php?s=aa6sc"`, "Yorimoto Shiori", false},
		{"other path", ` href="video.php?s=aa6sc"`, "Yorimoto Shiori", false},
		{"wrong language", ` href="/xx/vl_star.php?s=aa6sc"`, "Yorimoto Shiori", false},
		{"extra path", ` href="/en/other/vl_star.php?s=aa6sc"`, "Yorimoto Shiori", false},
		{"fragment", ` href="vl_star.php?s=aa6sc#other"`, "Yorimoto Shiori", false},
		{"duplicate ID", ` href="vl_star.php?s=aa6sc&amp;s=other"`, "Yorimoto Shiori", false},
		{"wrong query key", ` href="vl_star.php?other=aa6sc"`, "Yorimoto Shiori", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &scraper{BaseScraper: scraperutil.BaseScraper{Settings: nameOverrideSettings()}}
			result, applied := s.castNameOverride(tc.attrs, tc.display)
			require.Equal(t, tc.applied, applied)
			if applied {
				require.Equal(t, models.ActressInfo{FirstName: "Shiori", LastName: "Yorimoto"}, result)
			}
		})
	}
}

func TestCastNameProvenanceStaleGuardReturnsUnknown(t *testing.T) {
	s := &scraper{BaseScraper: scraperutil.BaseScraper{Settings: nameOverrideSettings()}}
	result, err := s.parseDetailPage(`<span class="star"><a href="vl_star.php?s=aa6sc">Yorimoto New</a></span>`, "TEST", "https://example.invalid/", "en")
	require.NoError(t, err)
	require.Equal(t, models.CastNameUnknownOrder, result.CastNameProvenance[0].State)
	require.Equal(t, "Yorimoto New", result.CastNameProvenance[0].DisplayName)
	require.Equal(t, models.ActressInfo{FirstName: "Yorimoto", LastName: "New"}, result.Actresses[0])
	require.Nil(t, castNameProvenance(nil, nil))
	require.Nil(t, castNameProvenance([]models.ActressInfo{{FirstName: "Test"}}, nil))
}

func TestCatalogNameEvidencePreservesRawContract(t *testing.T) {
	html, err := os.ReadFile("testdata/cast_name_overrides.html")
	require.NoError(t, err)
	for _, overridden := range []bool{false, true} {
		s := &scraper{}
		if overridden {
			s.Settings = nameOverrideSettings()
		}
		result, err := s.parseDetailPage(string(html), "HJMO-732", "https://www.javlibrary.com/en/javme3q25q.html", "en")
		require.NoError(t, err)
		require.Len(t, result.CastNameEvidence, len(result.Actresses))
		require.Equal(t, models.CastNameEvidence{SourceID: "aa6sc", DisplayName: "Yorimoto Shiori", ManualOverride: overridden}, result.CastNameEvidence[0])
		require.Equal(t, models.CastNameEvidence{SourceID: "jnka", DisplayName: "Jenna Jameson"}, result.CastNameEvidence[1])
		before, err := json.Marshal(result)
		require.NoError(t, err)
		clone := result.Clone()
		clone.CastNameEvidence[0].SourceID = "changed"
		require.Equal(t, "aa6sc", result.CastNameEvidence[0].SourceID)
		clone.CastNameEvidence = nil
		after, err := json.Marshal(clone)
		require.NoError(t, err)
		require.JSONEq(t, string(before), string(after), "evidence never changes raw JSON")
	}
}

// extractActresses keeps existing parser-focused tests scoped to public cast fields.
func (s *scraper) extractActresses(html string) []models.ActressInfo {
	actresses, _ := s.extractActressesWithEvidence(html)
	return actresses
}

func TestFetchPageCtxPropagatesContextErrorDuringSolve(t *testing.T) {
	challengeHTML := `<html><head><title>Just a moment...</title></head><body>Checking your browser before accessing</body></html>`

	cases := []struct {
		name           string
		directStatus   int
		directBody     string
		cancelOnSolve  bool
		timeout        time.Duration
		wantContextErr error
	}{
		{
			name:           "direct 403 canceled during solve",
			directStatus:   http.StatusForbidden,
			directBody:     "forbidden",
			cancelOnSolve:  true,
			wantContextErr: context.Canceled,
		},
		{
			name:           "direct challenge deadline exceeded during solve",
			directStatus:   http.StatusOK,
			directBody:     challengeHTML,
			timeout:        150 * time.Millisecond,
			wantContextErr: context.DeadlineExceeded,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var solves atomic.Int32
			solveStarted := make(chan struct{}, 1)
			solver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct{ Cmd string }
				require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
				w.Header().Set("Content-Type", "application/json")
				switch req.Cmd {
				case "sessions.create":
					_, _ = io.WriteString(w, `{"status":"ok","session":"s1"}`)
				case "request.get":
					solves.Add(1)
					select {
					case solveStarted <- struct{}{}:
					default:
					}
					<-r.Context().Done()
				default:
					_, _ = io.WriteString(w, `{"status":"ok"}`)
				}
			}))
			t.Cleanup(solver.Close)

			s := newScraper(&models.ScraperSettings{Enabled: true, UseFlareSolverr: true}, nil, models.FlareSolverrConfig{
				Enabled: true, URL: solver.URL, Timeout: 5,
			})
			require.NotNil(t, s.flaresolverr)
			t.Cleanup(func() { require.NoError(t, s.Close()) })
			s.Client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: tc.directStatus,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(tc.directBody)),
					Request:    req,
				}, nil
			}))

			var (
				ctx    context.Context
				cancel context.CancelFunc
			)
			if tc.cancelOnSolve {
				ctx, cancel = context.WithCancel(context.Background())
				done := make(chan struct{})
				defer close(done)
				go func() {
					select {
					case <-solveStarted:
						cancel()
					case <-done:
					}
				}()
			} else {
				ctx, cancel = context.WithTimeout(context.Background(), tc.timeout)
			}
			defer cancel()

			html, err := s.fetchPageCtx(ctx, "https://www.javlibrary.com/en/?v=fixture")

			require.ErrorIs(t, err, tc.wantContextErr)
			_, isScraperErr := models.AsScraperError(err)
			assert.False(t, isScraperErr)
			assert.Empty(t, html)
			assert.Equal(t, int32(1), solves.Load())
		})
	}
}

// TestSearchNeverReturnsAnotherTitle drives Search against a fake JavLibrary
// whose keyword search does not hold the requested ID: the scraper must
// report not found instead of returning the metadata of a neighbouring title.
func TestSearchNeverReturnsAnotherTitle(t *testing.T) {
	detail := func(id string) string {
		return buildJLDetailHTML(id, "Title of "+id, "2024-01-15", "120", "", "", "", "", "", nil, nil)
	}
	cards := func(ids ...string) string {
		var b strings.Builder
		for _, id := range ids {
			fmt.Fprintf(&b, `<div class="video" id="vid_%s"><div class="id">%s</div></div>`, strings.ToLower(strings.ReplaceAll(id, "-", "")), id)
		}
		return "<html><body>" + b.String() + "</body></html>"
	}

	tests := []struct {
		name   string
		query  string
		search string            // keyword search response
		pages  map[string]string // ?v= value -> detail page
		wantID string            // "" means not found
	}{
		{
			name:   "results only hold longer numbers",
			query:  "ABC-12",
			search: cards("ABC-120", "ABC-121"),
			pages:  map[string]string{"abc120": detail("ABC-120"), "abc121": detail("ABC-121")},
		},
		{
			name:   "zero-padded result still matches",
			query:  "ABC-12",
			search: cards("ABC-120", "ABC-012"),
			pages:  map[string]string{"abc120": detail("ABC-120"), "abc012": detail("ABC-012")},
			wantID: "ABC-012",
		},
		{
			name:   "search lands on another title's detail page",
			query:  "ABC-12",
			search: detail("ABC-120"),
		},
		{
			name:   "legacy link leads to another title",
			query:  "ABC-12",
			search: `<html><body><a href="?v=abc120">ABC-120</a></body></html>`,
			pages:  map[string]string{"abc120": detail("ABC-120")},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "vl_searchbyid") {
					fmt.Fprint(w, tt.search)
					return
				}
				page, ok := tt.pages[r.URL.Query().Get("v")]
				if !ok {
					http.NotFound(w, r)
					return
				}
				fmt.Fprint(w, page)
			}))
			defer ts.Close()

			result, err := newJLHTTPTScraper(ts, true).Search(t.Context(), tt.query)
			if tt.wantID != "" {
				require.NoError(t, err)
				require.Equal(t, tt.wantID, result.ID)
				return
			}
			var notFound *models.ScraperError
			require.ErrorAs(t, err, &notFound, "got result %+v", result)
			require.Equal(t, models.ScraperErrorKindNotFound, notFound.Kind)
		})
	}
}

func TestExtractReleaseDateDeep2_Fallback(t *testing.T) {
	html := `Release Date: 2024-06-01`
	s := &scraper{}
	date := s.extractReleaseDate(html)
	assert.NotNil(t, date)
	assert.Equal(t, 2024, date.Year())
}

func TestExtractRuntimeDeep2_Fallback(t *testing.T) {
	html := `Length: 90 min`
	s := &scraper{}
	runtime := s.extractRuntime(html)
	assert.Equal(t, 90, runtime)
}

func TestResolveDownloadProxyForHostDeep2(t *testing.T) {
	s := &scraper{BaseScraper: scraperutil.BaseScraper{Settings: models.ScraperSettings{}}}
	_, _, ok := s.ResolveDownloadProxyForHost("javlibrary.com")
	assert.True(t, ok)
	_, _, ok = s.ResolveDownloadProxyForHost("c.impact.jp")
	assert.True(t, ok)
	_, _, ok = s.ResolveDownloadProxyForHost("example.com")
	assert.False(t, ok)
	_, _, ok = s.ResolveDownloadProxyForHost("")
	assert.False(t, ok)
}

func TestKeywordSearchKeepsURLBytesAndResult(t *testing.T) {
	// The landed page names no catalog ID, so a keyword that is not one still
	// matches it.
	const fixture = `<title>Fixture entry - JAVLibrary</title><div id="video_info"></div>`
	for _, tc := range []struct {
		name, base, lang, input, wantURL, html string
	}{
		{
			name:    "Unicode and reserved query characters",
			base:    "https://www.javlibrary.com:8443/catalog%2Farchive",
			lang:    "ja",
			input:   "日本 + 100% & title",
			wantURL: "https://www.javlibrary.com:8443/catalog%2Farchive/ja/vl_searchbyid.php?keyword=%E6%97%A5%E6%9C%AC+%2B+100%25+%26+title",
			html:    fixture,
		},
		{
			name:    "normal keyword with no matches",
			base:    "https://www.javlibrary.org",
			lang:    "en",
			input:   "FIX-000",
			wantURL: "https://www.javlibrary.org/en/vl_searchbyid.php?keyword=FIX-000",
			html:    `<title>No results</title>`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s := &scraper{
				BaseScraper: scraperutil.BaseScraper{
					Client: resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
						calls++
						require.Equal(t, http.MethodGet, req.Method)
						require.Equal(t, tc.wantURL, req.URL.String())
						require.Equal(t, tc.input, req.URL.Query().Get("keyword"))
						return &http.Response{
							Request:    req,
							StatusCode: http.StatusOK,
							Header:     http.Header{"Content-Type": []string{"text/html"}},
							Body:       io.NopCloser(strings.NewReader(tc.html)),
						}, nil
					})),
					Enabled:     true,
					BaseURL:     tc.base,
					RateLimiter: ratelimit.NewLimiter(0),
				},
				language: tc.lang,
			}
			u, err := s.GetURL(t.Context(), tc.input)
			require.NoError(t, err)
			require.Equal(t, tc.wantURL, u)
			require.Zero(t, calls, "formatting must not dispatch")
			result, err := s.Search(t.Context(), tc.input)
			require.Equal(t, 1, calls)
			if tc.html != fixture {
				var notFound *models.ScraperError
				require.ErrorAs(t, err, &notFound)
				require.EqualError(t, err, models.NewScraperNotFoundError("JavLibrary", "movie FIX-000 not found on JavLibrary").Error())
				require.Nil(t, result)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, tc.wantURL, result.SourceURL)
			require.Equal(t, tc.input, result.ID)
			require.Equal(t, "Fixture entry", result.Title)
			require.Equal(t, tc.lang, result.Language)
		})
	}
}

// posterFixture generates image metadata locally; no CDN content is needed.
func posterFixture(t *testing.T, width, height int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, width, height))); err != nil {
		t.Fatalf("encode poster fixture: %v", err)
	}
	return buf.Bytes()
}

func TestMiss2_ScrapeURL_UnhandledURL(t *testing.T) {
	s := newJLHTTPTScraper(httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})), true)
	_, err := s.ScrapeURL(context.Background(), "https://example.com/test")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not handled")
}

func TestMiss2_ScrapeURL_NoVideoInfo(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<html><body><p>No video here</p></body></html>`))
	}))
	defer server.Close()

	s := newJLHTTPTScraper(server, true)
	_, err := s.ScrapeURL(context.Background(), "http://www.javlibrary.com/en/?v=12345")
	require.Error(t, err)
}

func TestMiss2_Search_CancelledContext(t *testing.T) {
	s := newJLHTTPTScraper(httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})), true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := s.Search(ctx, "ABC-123")
	require.Error(t, err)
}

func TestMiss2_ExtractDescription_MetaDesc(t *testing.T) {
	s := &scraper{}
	html := `<meta name="description" content="A great movie description">`
	desc := s.extractDescription(html)
	assert.Equal(t, "A great movie description", desc)
}

func TestMiss2_ExtractTrailerURL(t *testing.T) {
	s := &scraper{}
	html := `<video src="https://example.com/sample.mp4">test</video>`
	// This should find an mp4 URL
	result := s.extractTrailerURL(html)
	_ = result
}

func TestMiss2_ExtractTrailerURL_HrefMp4(t *testing.T) {
	s := &scraper{}
	html := `<a href="https://example.com/sample_video/sample.mp4">trailer</a>`
	result := s.extractTrailerURL(html)
	assert.Contains(t, result, "sample.mp4")
}

func TestMiss2_ExtractDescription_VideoReviewFallback(t *testing.T) {
	s := &scraper{}
	longText := strings.Repeat("This is a great movie with many scenes. ", 3)
	html := fmt.Sprintf(`<div id="video_review">%s</div>`, longText)
	desc := s.extractDescription(html)
	// Should find the long text in the fallback
	_ = desc
}

func buildJLDetailHTML(id, title, date, runtime, director, maker, label, series, description string, genres, actresses []string) string {
	genreHTML := ""
	for _, g := range genres {
		genreHTML += fmt.Sprintf(`<span class="genre"><a href="/genre/1" rel="tag">%s</a></span>`, g)
	}

	actressHTML := ""
	for _, a := range actresses {
		actressHTML += fmt.Sprintf(`<span class="star"><a href="/star/1" rel="tag">%s</a></span>`, a)
	}

	return fmt.Sprintf(`<html>
<head>
<title>%s %s - JAVLibrary</title>
<meta name="description" content="%s"/>
</head>
<body>
<div id="video_info">
<div id="video_id"><td class="text">%s</td></div>
<div id="video_date"><td class="text">%s</td></div>
<div id="video_length"><td class="text">%d</td></div>
<div id="video_director"><a href="/director/1">%s</a></div>
<div id="video_maker"><a href="/maker/1">%s</a></div>
<div id="video_label"><a href="/label/1">%s</a></div>
<div id="video_series"><a href="/series/1">%s</a></div>
<div id="video_genres">%s</div>
<div id="video_cast">%s</div>
<div id="video_jacket_img" src="https://pics.dmm.co.jp/digital/video/abcd_001/abcd_001pl.jpg"></div>
<div id="video_rating"><span class="num">4.5</span> / 5.0</div>
</div>
</body>
</html>`, id, title, description, id, date, mustAtoi(runtime), director, maker, label, series, genreHTML, actressHTML)
}

func mustAtoi(s string) int {
	if s == "" {
		return 0
	}
	var n int
	fmt.Sscanf(s, "%d", &n)
	return n
}

func TestMiss_ScrapeURL_ExtractIDFails(t *testing.T) {
	s := newJLHTTPTScraper(httptest.NewServer(nil), true)
	_, err := s.ScrapeURL(context.Background(), "https://www.javlibrary.com/en/invalid")
	require.Error(t, err)
}

func TestMiss_ExtractIDFromURL(t *testing.T) {
	s := newJLHTTPTScraper(httptest.NewServer(nil), true)

	tests := []struct {
		name     string
		url      string
		expected string
		wantErr  bool
	}{
		{"v query param", "https://www.javlibrary.com/en/?v=javliat76u", "javliat76u", false},
		{"keyword query param", "https://www.javlibrary.com/en/?keyword=IPX-535", "IPX-535", false},
		{"path-based", "https://www.javlibrary.com/en/javliat76u", "javliat76u", false},
		{"no ID", "https://www.javlibrary.com/en/", "", true},
		{"invalid URL", "://invalid", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, err := s.ExtractIDFromURL(tt.url)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.expected, id)
		})
	}
}

func TestOfflineEdgesSettingsValidation(t *testing.T) {
	for _, lang := range []string{"", "en", "ja", "cn", "tw"} {
		require.NoError(t, validateScraperSettings(&models.ScraperSettings{Language: lang, BaseURL: "https://www.javlibrary.com"}))
	}
	require.ErrorContains(t, validateScraperSettings(&models.ScraperSettings{Language: "fr"}), "language")
	require.Error(t, validateScraperSettings(&models.ScraperSettings{BaseURL: "https://unrelated.invalid"}))
}

func TestOfflineEdgesCancelledFetchDoesNotDispatch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			RateLimiter: ratelimit.NewLimiter(time.Hour),
			Client: resty.New().SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
				t.Error("cancelled fetch dispatched")
				return nil, io.ErrUnexpectedEOF
			})),
		},
	}
	body, err := s.fetchPageCtx(ctx, "https://www.javlibrary.com/en/?v=fixture")
	require.Empty(t, body)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorContains(t, err, "rate limit wait failed")
}

func TestOfflineEdgesSearchDetailTransportFailure(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	s.RateLimiter = ratelimit.NewLimiter(0)
	calls := 0
	s.Client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			require.Equal(t, "/en/vl_searchbyid.php", req.URL.Path)
			require.Equal(t, "ABC-123", req.URL.Query().Get("keyword"))
			return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(`<div class="video" id="vid_fixture"><div class="id">ABC-123</div></div>`))}, nil
		}
		require.Equal(t, "fixture", req.URL.Query().Get("v"))
		return nil, io.ErrUnexpectedEOF
	}))
	result, err := s.Search(context.Background(), "ABC-123")
	require.Nil(t, result)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.ErrorContains(t, err, "failed to fetch detail page")
	require.Equal(t, 2, calls)
}

func TestOfflineEdgesAdapterRejectsUnrenderableDocument(t *testing.T) {
	// ParseHTML is a public document adapter; callers can supply a DOM that
	// cannot be serialized, unlike the parser's own well-formed output.
	root := &html.Node{Type: html.DocumentNode}
	root.AppendChild(&html.Node{Type: html.ErrorNode})
	doc := goquery.NewDocumentFromNode(root)
	result, err := (&scraper{}).ParseHTML(doc, "https://www.javlibrary.com/en/?v=fixture")
	require.Nil(t, result)
	require.ErrorContains(t, err, "javlibrary: failed to render document to HTML")
}

type galleryBody struct {
	io.Reader
	closes int
}

func (b *galleryBody) Close() error { b.closes++; return nil }

func TestSearchGalleryNormalizationExcludesPoster(t *testing.T) {
	const page = "https://www.javlibrary.com/en/javfixture001.html"
	const media = "https://awsimgsrc.dmm.com/dig/digital/amateur/fixture001/fixture001"
	const other = "https://images.example.test/sample-2.jpg"
	html := `<title>Fixture gallery - JAVLibrary</title><div id="video_info"></div>
 <div id="video_id"><td class="text">FIX-001</td></div>
 <img id="video_jacket_img" src="` + media + `pl.jpg">
 <img data-src="` + media + `PS.jpg"><img data-src="` + media + `PL.jpg">
 <img data-src="` + media + `jp-1.jpg"><img data-src="` + media + `ps.jpg">
 <img data-src="` + other + `">`
	s := newScraper(&models.ScraperSettings{Enabled: true, Language: "en"}, nil, models.FlareSolverrConfig{})
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	var requests []string
	var bodies []*galleryBody
	s.Client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests = append(requests, r.Method+" "+r.URL.String())
		status, content := http.StatusOK, html
		switch {
		case r.Method == http.MethodGet && r.URL.String() == page:
		case r.Method == http.MethodGet && r.URL.String() == media+"ps.jpg":
			status, content = http.StatusNotFound, "not found"
		default:
			return nil, fmt.Errorf("unexpected owned fixture request: %s %s", r.Method, r.URL)
		}
		body := &galleryBody{Reader: strings.NewReader(content)}
		bodies = append(bodies, body)
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"text/html"}}, Body: body, Request: r}, nil
	}))
	result, err := s.Search(context.Background(), page)
	require.NoError(t, err)
	require.Equal(t, []string{media + "jp-1.jpg", other}, result.ScreenshotURL)
	require.Equal(t, "FIX-001", result.ID)
	require.Equal(t, "FIX-001", result.ContentID)
	require.Equal(t, "Fixture gallery", result.Title)
	require.Equal(t, "en", result.Language)
	require.Equal(t, page, result.SourceURL)
	require.Equal(t, media+"pl.jpg", result.CoverURL)
	require.Equal(t, result.CoverURL, result.PosterURL)
	require.True(t, result.ShouldCropPoster)
	require.Equal(t, []string{"GET " + page, "GET " + media + "ps.jpg"}, requests)
	for _, body := range bodies {
		require.Equal(t, 1, body.closes)
	}
}

func TestParseHTMLAdapterIdentityContract(t *testing.T) {
	for _, tc := range []struct {
		name   string
		url    string
		pageID string
		wantID string
	}{
		{"page overrides slug", "https://www.javlibrary.com/en/URL-999/?v=opaque", "ABC-123", "ABC-123"},
		{"page survives malformed URL", "https://www.javlibrary.com/%zz", "ABC-123", "ABC-123"},
		{"last nonempty path segment", "https://www.javlibrary.com/en/ABC-123///?v=ignored#fragment", "", "ABC-123"},
		{"relative path", "/en/ABC-123/", "", "ABC-123"},
		{"root has no fallback ID", "https://www.javlibrary.com////?v=opaque", "", ""},
		{"query is not a product ID", "https://www.javlibrary.com?v=ABC-123", "", ""},
		{"malformed URL has no fallback ID", "https://www.javlibrary.com/%zz", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `<html><head><title>Adapter title - JAVLibrary</title></head><body>`
			if tc.pageID != "" {
				body += `<div id="video_id"><table><tr><td class="text">` + tc.pageID + `</td></tr></table></div>`
			}
			body += `</body></html>`
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
			require.NoError(t, err)
			s := &scraper{language: "ja"}
			result, err := s.ParseHTML(doc, tc.url)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, tc.wantID, result.ID)
			require.Equal(t, tc.wantID, result.ContentID)
			require.Equal(t, tc.url, result.SourceURL)
			require.Equal(t, "ja", result.Language)
			require.Equal(t, "javlibrary", result.Source)
			require.Equal(t, "Adapter title", result.Title)
			require.Empty(t, result.CoverURL)
		})
	}
}

// x/net/html's documented 512-node limit includes implied html/body nodes.
// These fixtures are only about 2KB and do not require a failing reader seam.
func TestRejectedDocumentRetainsSafeMetadataFallback(t *testing.T) {
	_, err := goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 510)))
	require.NoError(t, err)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 511)))
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	for _, tc := range []struct {
		name, snippet string
		rating        *models.Rating
	}{
		{"missing rating", `<script>var $rating = "10";</script>`, nil},
		{"malformed rating", `<script>var $rating = "10";</script><div id="video_review"><table><tr><td class="text"><span class="score">(1..2)</span></td></tr></table></div>`, nil},
		{"valid rating", `<script>var $rating = "10";</script><div id="video_review" class="item"><table><tr><td class="text"><div class="star-rating-control"><div class="star-rating"></div></div><span class="score">(8.0)</span></td></tr></table></div>`, &models.Rating{Score: 8}},
	} {
		for _, search := range []bool{false, true} {
			t.Run(tc.name+"/"+map[bool]string{false: "direct detail", true: "search detail"}[search], func(t *testing.T) {
				s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
				calls := 0
				s.Client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
					calls++
					return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(`<title>Known title - JAVLibrary</title><div id="video_info"></div>` + tc.snippet + strings.Repeat("<dl>", 511)))}, nil
				}))
				var result *models.ScraperResult
				if search {
					result, err = s.Search(context.Background(), "https://www.javlibrary.com/en/?v=javliay67q")
				} else {
					result, err = s.ScrapeURL(context.Background(), "https://www.javlibrary.com/en/?v=javliay67q")
				}
				require.NoError(t, err)
				require.NotNil(t, result)
				require.Equal(t, "Known title", result.Title)
				require.Equal(t, "javliay67q", result.ID)
				require.Empty(t, result.Actresses)
				require.Equal(t, tc.rating, result.Rating)
				require.Equal(t, 1, calls)
			})
		}
	}

}

func TestGalleryFallbacksFilterInvalidMediaAndDeduplicate(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	html := `<img data-src="https://example.com/redirect.php?image=01.jpg">
 <img data-src="https://example.com/loading.jpg"><img data-src="https://example.com/moviepl.jpg"><img data-src="https://example.com/movieps.jpg">
 <div id="video_gallery"><a href="https://example.com/gallery.jpg">full image</a></div>
 <a href="https://example.com/sample.jpg">sample</a><a href="https://example.com/sample.jpg">duplicate</a>`
	require.Equal(t, []string{"https://example.com/gallery.jpg", "https://example.com/sample.jpg"}, s.extractScreenshotURLs(html))
	require.Equal(t, "https://example.com/clip.mp4", s.extractTrailerURL(`<video src="https://example.com/clip.mp4">sample</video>`))
	require.Equal(t, "?v=valid123", s.extractMovieURLFromHTML(`<div class="video"><div class="id">ABC-123</div></div><div class="video" id="vid_valid123"><div class="id">ABC-123</div></div>`, "ABC-123"))
}

// Verify a direct-page HTTP failure without contacting the live site.
func TestScrapeURLV3_FetchError(t *testing.T) {
	requests := 0
	client := resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		assert.Equal(t, http.MethodGet, req.Method)
		assert.Equal(t, "http://www.javlibrary.com/en/?v=test", req.URL.String())
		return &http.Response{
			StatusCode: http.StatusForbidden,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("forbidden")),
			Request:    req,
		}, nil
	}))
	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     "http://www.javlibrary.com",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}

	_, err := scraper.ScrapeURL(context.Background(), "http://www.javlibrary.com/en/?v=test")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "403")
	assert.Equal(t, 1, requests)
}
