package libredmm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestParseActresses tests actress parsing
func TestParseActresses(t *testing.T) {
	tests := []struct {
		name    string
		entries []actressPayload
		base    string
		wantLen int
	}{
		{
			name: "single Western actress",
			entries: []actressPayload{
				{Name: "Alice Johnson", ImageURL: "https://example.com/alice.jpg"},
			},
			base:    "https://www.libredmm.com",
			wantLen: 1,
		},
		{
			name: "single Japanese actress",
			entries: []actressPayload{
				{Name: "山田花子", ImageURL: "https://example.com/hanako.jpg"},
			},
			base:    "https://www.libredmm.com",
			wantLen: 1,
		},
		{
			name: "multiple actresses",
			entries: []actressPayload{
				{Name: "Alice", ImageURL: "https://example.com/alice.jpg"},
				{Name: "Bob", ImageURL: "https://example.com/bob.jpg"},
			},
			base:    "https://www.libredmm.com",
			wantLen: 2,
		},
		{
			name: "duplicate actresses deduplicated",
			entries: []actressPayload{
				{Name: "Alice", ImageURL: "https://example.com/alice.jpg"},
				{Name: "Alice", ImageURL: "https://example.com/alice2.jpg"},
			},
			base:    "https://www.libredmm.com",
			wantLen: 1,
		},
		{
			name:    "empty entries",
			entries: []actressPayload{},
			base:    "https://www.libredmm.com",
			wantLen: 0,
		},
		{
			name: "empty name skipped",
			entries: []actressPayload{
				{Name: "", ImageURL: "https://example.com/empty.jpg"},
				{Name: "Valid", ImageURL: "https://example.com/valid.jpg"},
			},
			base:    "https://www.libredmm.com",
			wantLen: 1,
		},
		{
			name: "empty image URL",
			entries: []actressPayload{
				{Name: "Alice", ImageURL: ""},
			},
			base:    "https://www.libredmm.com",
			wantLen: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parseActresses(tt.entries, tt.base)
			assert.Len(t, result, tt.wantLen)
		})
	}
}

// TestWaitForRateLimit tests rate limiting
// TestPayloadToResult tests result conversion from payload
func TestPayloadToResult(t *testing.T) {
	tests := []struct {
		name       string
		payload    *moviePayload
		sourceURL  string
		fallbackID string
		wantErr    bool
	}{
		{
			name: "full payload",
			payload: &moviePayload{
				Code:        "IPX-535",
				BaseCode:    "IPX-535",
				Title:       "Test Movie",
				Description: "Test description",
				ReleaseDate: "2024-01-15",
				Directors:   []namedEntity{{ID: 1, Name: "Director A"}},
				Makers:      []namedEntity{{ID: 2, Name: "Maker A"}},
				Labels:      []namedEntity{{ID: 3, Name: "Label A"}},
				Genres:      []namedEntity{{ID: 4, Name: "Genre A"}},
				Actresses:   []actressPayload{{ID: 10, Name: "Actress A", ImageURL: "https://example.com/a.jpg"}},
				Cover: &coverPayload{
					URL:      "https://example.com/cover.jpg",
					ThumbURL: "https://example.com/thumb.jpg",
				},
				SampleImages: []string{"https://example.com/s1.jpg"},
				Review:       &reviewPayload{Average: 4.5, Count: 10},
				Products:     []productPayload{{ContentID: "ipx00535", Preferred: true}},
			},
			sourceURL:  "https://www.libredmm.com/api/v1/movies/IPX-535",
			fallbackID: "IPX535",
			wantErr:    false,
		},
		{
			name:       "nil payload",
			payload:    nil,
			sourceURL:  "https://www.libredmm.com/search?q=IPX535",
			fallbackID: "IPX535",
			wantErr:    false,
		},
		{
			name:       "empty payload uses fallback",
			payload:    &moviePayload{},
			sourceURL:  "https://www.libredmm.com/movies/EMPTY",
			fallbackID: "FALLBACK-ID",
			wantErr:    false,
		},
		{
			name: "review zero not set",
			payload: &moviePayload{
				Code:     "IPX-535",
				BaseCode: "IPX-535",
				Title:    "Test",
				Review:   &reviewPayload{Average: 0, Count: 0},
			},
			sourceURL:  "https://www.libredmm.com/api/v1/movies/IPX-535",
			fallbackID: "IPX535",
			wantErr:    false,
		},
		{
			name: "runtime zero not set",
			payload: &moviePayload{
				Code:           "IPX-535",
				BaseCode:       "IPX-535",
				Title:          "Test",
				RuntimeMinutes: 0,
			},
			sourceURL:  "https://www.libredmm.com/api/v1/movies/IPX-535",
			fallbackID: "IPX535",
			wantErr:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := payloadToResult(tt.payload, tt.sourceURL, tt.fallbackID, nil)

			if tt.wantErr {
				assert.Nil(t, result)
			} else {
				assert.NotNil(t, result)
				assert.Equal(t, "libredmm", result.Source)

				if tt.payload != nil {
					if tt.payload.BaseCode != "" {
						assert.Equal(t, tt.payload.BaseCode, result.ID)
					}
					if tt.payload.Title != "" {
						assert.Equal(t, tt.payload.Title, result.Title)
					}
					if tt.payload.Description != "" {
						assert.Equal(t, tt.payload.Description, result.Description)
					}
				}
			}
		})
	}
}

// TestResolveSearchQuery tests search query resolution
func TestResolveSearchQuery(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
		ok    bool
	}{
		{
			name:  "libredmm movie URL",
			input: "https://www.libredmm.com/movies/IPX-535",
			want:  "https://www.libredmm.com/api/v1/movies/IPX-535",
			ok:    true,
		},
		{
			name:  "libredmm search URL",
			input: "https://www.libredmm.com/search?q=IPX535",
			want:  "https://www.libredmm.com/api/v1/movies/IPX535",
			ok:    true,
		},
		{
			name:  "non-libredmm URL",
			input: "https://www.mgstage.com/product/MIDE-123",
			want:  "",
			ok:    false,
		},
		{
			name:  "plain ID",
			input: "IPX535",
			want:  "",
			ok:    false,
		},
		{
			name:  "empty input",
			input: "",
			want:  "",
			ok:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := testSettings("https://www.libredmm.com")
			scraper := newScraper(&settings, nil, models.FlareSolverrConfig{})

			result, ok := scraper.ResolveSearchQuery(tt.input)
			assert.Equal(t, tt.ok, ok)
			assert.Equal(t, tt.want, result)
		})
	}
}

// testSettings creates test scraper settings for LibreDMM
func testSettings(baseURL string) models.ScraperSettings {
	return models.ScraperSettings{
		Enabled:   true,
		RateLimit: 0,
		BaseURL:   baseURL,
	}
}

func TestBatch6_MediaClientHonorsGlobalAndSettingsDownloadProxy(t *testing.T) {
	t.Run("global DownloadProxy via Register constructor", func(t *testing.T) {
		reg := scraperutil.NewScraperRegistry()
		Register(reg)
		ctor, ok := reg.GetScraperConstructor("libredmm")
		require.True(t, ok)

		var dlHits atomic.Int32
		dlProxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			dlHits.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}))
		defer dlProxySrv.Close()

		globalProxy := &models.ProxyConfig{
			Enabled:        true,
			DefaultProfile: "dl",
			Profiles:       map[string]models.ProxyProfile{"dl": {URL: dlProxySrv.URL}},
		}
		sc, err := ctor(scraperutil.ScraperDeps{
			Settings:      models.ScraperSettings{Enabled: true, Proxy: &models.ProxyConfig{Enabled: false}},
			GlobalProxy:   globalProxy,
			DownloadProxy: &models.ProxyConfig{Enabled: true, Profile: "dl"},
		})
		require.NoError(t, err)
		ls := sc.(*scraper)
		require.NotNil(t, ls.mediaClient)
		assert.Same(t, ls.mediaClient, ls.mediaHTTPClient())
		_, _ = ls.mediaHTTPClient().R().SetContext(context.Background()).Head("http://127.0.0.1:1/ss.jpg")
		assert.Equal(t, int32(1), dlHits.Load())
	})

	t.Run("settings.DownloadProxy creates dedicated mediaClient", func(t *testing.T) {
		var dlHits atomic.Int32
		dlProxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			dlHits.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}))
		defer dlProxySrv.Close()

		globalProxy := &models.ProxyConfig{
			Enabled:        true,
			DefaultProfile: "dl",
			Profiles:       map[string]models.ProxyProfile{"dl": {URL: dlProxySrv.URL}},
		}
		ls := newScraper(&models.ScraperSettings{
			Enabled:       true,
			Proxy:         &models.ProxyConfig{Enabled: false},
			DownloadProxy: &models.ProxyConfig{Enabled: true, Profile: "dl"},
		}, globalProxy, models.FlareSolverrConfig{})
		require.NotNil(t, ls.mediaClient)
		_, _ = ls.mediaHTTPClient().R().SetContext(context.Background()).Head("http://127.0.0.1:1/ss.jpg")
		assert.Equal(t, int32(1), dlHits.Load())
	})
}

func TestScrapeURLRejectsEmptyNormalizedMovieBeforeTransport(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	calls := 0
	s.Client.SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		t.Errorf("empty movie identifier dispatched %s %s", req.Method, req.URL)
		return nil, fmt.Errorf("unexpected request for empty movie identifier")
	}))

	result, err := s.ScrapeURL(context.Background(), "https://www.libredmm.com/movies/.json")
	require.Nil(t, result)
	require.EqualError(t, err, "failed to normalize URL: movie ID cannot be empty")
	require.Zero(t, calls, "invalid input must be rejected before fetching movie JSON")
}

func TestStripANSICodesFinal(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"\x1b[31mHello\x1b[0m", "Hello"},
		{"normal text", "normal text"},
		{"\x1bGarbage{\"key\":\"val\"}", "{\"key\":\"val\"}"},
		{"prefix\x1b[0m{\"key\":\"val\"}", "{\"key\":\"val\"}"},
	}
	for _, tt := range tests {
		got := stripANSICodes(tt.input)
		if got != tt.want {
			t.Errorf("stripANSICodes() = %q, want %q", got, tt.want)
		}
	}
}

func TestParseReleaseDateDeep2_InvalidFormat(t *testing.T) {
	assert.Nil(t, parseReleaseDate("not-a-date"))
}

func TestDedupeResolvedURLsDeep2(t *testing.T) {
	urls := []string{
		"https://example.com/pic1.jpg",
		"https://example.com/pic1.jpg", // duplicate
		"https://example.com/pic2.jpg",
		"", // empty
	}
	result := dedupeResolvedURLs(urls, "https://base.com")
	assert.Len(t, result, 2)
}

func TestDedupeStringsDeep2(t *testing.T) {
	values := []string{"  hello  ", "hello", "world", "", "  "}
	result := dedupeStrings(values)
	assert.Equal(t, []string{"hello", "world"}, result)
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

// fixtureTransport routes only the named media URLs and this test server's own
// origin to local fixtures. An unexpected URL fails before DNS or dialing.
func fixtureTransport(t *testing.T, server *httptest.Server, mediaURLs ...string) http.RoundTripper {
	t.Helper()
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	allowed := make(map[string]bool, len(mediaURLs))
	for _, mediaURL := range mediaURLs {
		allowed[mediaURL] = true
	}
	base := server.Client().Transport
	return roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Scheme == target.Scheme && req.URL.Host == target.Host {
			return base.RoundTrip(req)
		}
		if !allowed[req.URL.String()] {
			t.Errorf("unexpected fixture request: %s %s", req.Method, req.URL)
			return nil, fmt.Errorf("unconfigured fixture URL: %s", req.URL)
		}
		local := req.Clone(req.Context())
		local.URL.Scheme = target.Scheme
		local.URL.Host = target.Host
		local.Host = target.Host
		return base.RoundTrip(local)
	})
}

func TestMiss2_ExtractIDFromURL(t *testing.T) {
	assert.Equal(t, "IPX-535", extractIDFromURL("https://libredmm.com/movies/IPX-535"))
	assert.Equal(t, "IPX-535", extractIDFromURL("https://libredmm.com/movies/IPX-535.json"))
	assert.Equal(t, "", extractIDFromURL(""))
	assert.Equal(t, "", extractIDFromURL("https://example.com/"))
}

func TestMiss2_ToHTTPS(t *testing.T) {
	assert.Equal(t, "https://example.com", toHTTPS("http://example.com"))
	assert.Equal(t, "https://example.com", toHTTPS("https://example.com"))
}

func TestScrapeURL_UnhandledURL(t *testing.T) {
	settings := testSettings("https://libredmm.com")
	s := newScraper(&settings, nil, models.FlareSolverrConfig{})
	_, err := s.ScrapeURL(context.Background(), "https://example.com/movies/IPX-535")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not handled")
}

func TestScrapeURL_Disabled(t *testing.T) {
	settings := testSettings("https://libredmm.com")
	settings.Enabled = false
	s := newScraper(&settings, nil, models.FlareSolverrConfig{})
	_, err := s.ScrapeURL(context.Background(), "https://libredmm.com/movies/IPX-535")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disabled")
}

func TestSearch_MissTest_Disabled(t *testing.T) {
	settings := testSettings("https://libredmm.com")
	settings.Enabled = false
	s := newScraper(&settings, nil, models.FlareSolverrConfig{})
	_, err := s.Search(context.Background(), "IPX-535")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disabled")
}

func TestSearch_MissTest_JSONParseError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `this is not valid json`)
	}))
	defer server.Close()

	settings := testSettings(server.URL)
	s := newScraper(&settings, nil, models.FlareSolverrConfig{})
	_, err := s.Search(context.Background(), "IPX-535")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to parse JSON")
}

func TestGetURL_MissTest_HTTPURLInput(t *testing.T) {
	settings := testSettings("https://libredmm.com")
	s := newScraper(&settings, nil, models.FlareSolverrConfig{})

	url, err := s.GetURL(context.Background(), "https://libredmm.com/movies/IPX-535")
	require.NoError(t, err)
	assert.Contains(t, url, "libredmm.com")
}

func TestGetURL_MissTest_ExtractIDFromURL(t *testing.T) {
	settings := testSettings("https://libredmm.com")
	s := newScraper(&settings, nil, models.FlareSolverrConfig{})

	// URL that is not libredmm but contains cid/id query param
	url, err := s.GetURL(context.Background(), "https://example.com/search?cid=IPX-535")
	require.NoError(t, err)
	assert.Contains(t, url, "IPX-535")
}

func TestFilterPlaceholderScreenshotsCtx_WithScreenshots(t *testing.T) {
	placeholder := posterFixture(t, 1, 1)
	hash := sha256.Sum256(placeholder)
	var headRequests, getRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodHead:
			headRequests.Add(1)
			switch r.URL.Path {
			case "/placeholder.png":
				w.Header().Set("Content-Length", fmt.Sprint(len(placeholder)))
			case "/large-z.png", "/large-a.png":
				w.Header().Set("Content-Length", "16384")
			default:
				t.Errorf("unexpected HEAD fixture: %s", r.URL.Path)
				http.NotFound(w, r)
			}
		case http.MethodGet:
			getRequests.Add(1)
			assert.Equal(t, "/placeholder.png", r.URL.Path)
			_, _ = w.Write(placeholder)
		default:
			t.Errorf("unexpected method: %s", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()

	settings := testSettings(server.URL)
	settings.PlaceholderThresholdKB = 10
	settings.ExtraPlaceholderHashes = []string{fmt.Sprintf("%x", hash)}
	s := newScraper(&settings, nil, models.FlareSolverrConfig{})
	s.Client.SetTransport(fixtureTransport(t, server))
	result := &models.ScraperResult{
		ScreenshotURL: []string{
			server.URL + "/large-z.png",
			server.URL + "/placeholder.png",
			server.URL + "/large-a.png",
			server.URL + "/large-z.png",
		},
	}
	s.filterPlaceholderScreenshotsCtx(context.Background(), result)
	assert.Equal(t, []string{
		server.URL + "/large-z.png",
		server.URL + "/large-a.png",
		server.URL + "/large-z.png",
	}, result.ScreenshotURL)
	assert.Equal(t, int32(4), headRequests.Load())
	assert.Equal(t, int32(1), getRequests.Load())
}

func TestNonpositivePollBudgetStillMakesOneBoundedAttempt(t *testing.T) {
	for _, budget := range []int{0, -1} {
		for _, method := range []string{"Search", "ScrapeURL"} {
			t.Run(fmt.Sprintf("%s/%d", method, budget), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					// Exercise the defensive budget normalization directly. The
					// normal constructor supplies a positive default budget.
					var requests atomic.Int32
					var requestURL string
					s := &scraper{
						BaseScraper: scraperutil.BaseScraper{
							Enabled:     true,
							BaseURL:     defaultBaseURL,
							RateLimiter: ratelimit.NewLimiter(0),
							Client: resty.New().SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
								requests.Add(1)
								requestURL = req.URL.String()
								return &http.Response{
									StatusCode: http.StatusAccepted,
									Header:     http.Header{"Content-Type": {"application/json"}},
									Request:    req,
									Body:       io.NopCloser(strings.NewReader(`{"err":"queued"}`)),
								}, nil
							})),
						},
						maxPollAttempts: budget,
						pollInterval:    time.Hour,
					}
					var call func(context.Context, string) (*models.ScraperResult, error)
					input := "abc00123"
					wantURL := defaultBaseURL + "/api/v1/movies/abc00123"
					call = s.Search
					if method == "ScrapeURL" {
						input = defaultBaseURL + "/movies/abc00123"
						call = s.ScrapeURL
					}
					started := time.Now()
					result, err := call(t.Context(), input)
					require.Nil(t, result)
					require.EqualError(t, err, "LibreDMM is still queued for abc00123")
					require.Equal(t, int32(1), requests.Load())
					require.Equal(t, wantURL, requestURL)
					require.Equal(t, started, time.Now(), "exhausted budget must not enter the hour-long poll wait")
					require.Equal(t, budget, s.maxPollAttempts, "normalization must not mutate scraper configuration")
					require.NoError(t, t.Context().Err())
				})
			})
		}
	}
}

// PayloadToResult is the documented parser seam; malformed provenance is not
// asserted to pass the network scraper's URL validation.
func TestPayloadIdentityFallbackForMalformedProvenance(t *testing.T) {
	for _, tc := range []struct{ name, source, normalized, want string }{
		{"malformed provenance", "https://www.libredmm.com/movies/%zz", "", "FIX-001"},
		{"URL before fallback", "https://www.libredmm.com/movies/url-id.json", "", "url-id"},
		{"payload before provenance", "https://www.libredmm.com/movies/%zz", "PAY-002", "PAY-002"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := &moviePayload{Title: "Fixture title", Description: "Fixture description", RuntimeMinutes: 90, BaseCode: tc.normalized}
			before := *payload
			calls := 0
			client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				return nil, fmt.Errorf("unexpected parser HTTP request: %s", r.URL)
			})}
			result := PayloadToResult(payload, tc.source, "FIX-001", client)
			require.Equal(t, tc.want, result.ID)
			require.Equal(t, tc.want, result.ContentID)
			require.Equal(t, "Fixture title", result.Title)
			require.Equal(t, "Fixture description", result.Description)
			require.Equal(t, 90, result.Runtime)
			require.Equal(t, "libredmm", result.Source)
			require.Equal(t, "ja", result.Language)
			require.Equal(t, before, *payload)
			require.Zero(t, calls)
		})
	}
}

func TestScrapeURLCancellationDuringPendingPoll(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	responseRead := make(chan struct{})
	calls := 0
	requestedPath := ""
	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Enabled:     true,
			BaseURL:     "https://www.libredmm.com",
			RateLimiter: ratelimit.NewLimiter(0),
			Client: resty.New().SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				requestedPath = req.URL.Path
				return &http.Response{StatusCode: 202, Header: make(http.Header), Request: req, Body: &pollingResponseBody{Reader: strings.NewReader(`{"err":"queued"}`), closed: responseRead}}, nil
			})),
		},
		maxPollAttempts: 2,
		pollInterval:    time.Hour,
	}
	type outcome struct {
		result *models.ScraperResult
		err    error
	}
	done := make(chan outcome, 1)
	returned := false
	t.Cleanup(func() {
		cancel()
		if !returned {
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("poll worker did not finish during cleanup")
			}
		}
	})
	go func() {
		result, err := s.ScrapeURL(ctx, "https://www.libredmm.com/movies/abc00123")
		done <- outcome{result, err}
	}()
	select {
	case <-responseRead:
	case <-time.After(5 * time.Second):
		t.Fatal("response was not consumed")
	}
	// The synchronous transport and body have finished. The only remaining
	// blocking operation is the hour-long pending-poll wait; ensure the call
	// remains blocked before cancellation arrives from this goroutine.
	select {
	case got := <-done:
		returned = true
		t.Fatalf("poll returned before cancellation: %v", got.err)
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	var got outcome
	select {
	case got = <-done:
		returned = true
	case <-time.After(5 * time.Second):
		t.Fatal("pending poll did not respond to cancellation")
	}
	require.Nil(t, got.result)
	require.Equal(t, context.Canceled, got.err, "poll cancellation is returned directly, not wrapped as a fetch error")
	require.Equal(t, 1, calls)
	require.Equal(t, "/api/v1/movies/abc00123", requestedPath)
}

func TestNormalizationRejectsEmptyMovieIdentifiers(t *testing.T) {
	for _, raw := range []string{"https://www.libredmm.com/movies/.json", "https://www.libredmm.com/cid/.json"} {
		got, ok := normalizeMovieURL(raw, defaultBaseURL)
		require.False(t, ok)
		require.Empty(t, got)
	}
	require.Equal(t, "%zz", extractIDFromURL("https://www.libredmm.com/?cid=%zz"))
	require.Equal(t, "http://%", stripJSONSuffix("http://%.json"))
}

type pollingResponseBody struct {
	*strings.Reader
	closed chan struct{}
	once   sync.Once
}

func (b *pollingResponseBody) Close() error { b.once.Do(func() { close(b.closed) }); return nil }

func TestDirectPollExhaustionAndTransportFailure(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(map[bool]string{false: "processing exhausted", true: "second request fails"}[failed], func(t *testing.T) {
			s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
			s.pollInterval = 0
			s.Client.SetRetryCount(0)
			calls := 0
			unavailable := errors.New("fixture transport unavailable")
			s.Client.SetTransport(roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if failed && calls == 2 {
					return nil, unavailable
				}
				return &http.Response{StatusCode: http.StatusAccepted, Header: http.Header{"Content-Type": []string{"application/json"}}, Request: r, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
			}))
			result, err := s.ScrapeURL(context.Background(), "https://libredmm.com/movies/ABC-123")
			require.Nil(t, result)
			if failed {
				require.ErrorIs(t, err, unavailable)
				require.ErrorContains(t, err, "failed to query LibreDMM")
				require.Equal(t, 2, calls)
			} else {
				require.EqualError(t, err, "LibreDMM is still processing for ABC-123")
				require.Equal(t, defaultPollAttempts, calls)
			}
		})
	}
}

func TestInvalidPublicInputsFailBeforeTransport(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	calls := 0
	s.Client.SetTransport(roundTripperFunc(func(*http.Request) (*http.Response, error) { calls++; return nil, errors.New("unexpected request") }))
	result, err := s.ScrapeURL(context.Background(), "https://libredmm.com/")
	require.Nil(t, result)
	require.ErrorContains(t, err, "failed to extract ID from URL")
	result, err = s.Search(context.Background(), "")
	require.Nil(t, result)
	require.Error(t, err)
	require.Zero(t, calls)
}

// Both public entry points must keep the same polling and error contract.
func TestSharedPollingEntryPoints(t *testing.T) {
	for _, method := range []string{"Search", "ScrapeURL"} {
		for _, tc := range []struct {
			name     string
			statuses []int
			body     string
			wantErr  error
		}{
			{"pending then success", []int{202, 200}, `{"movie":{"code":"abc00123","base_code":"abc00123","title":"Resolved"}}`, nil},
			{"exhausted", []int{202, 202, 202}, `{}`, fmt.Errorf("LibreDMM is still processing for abc00123")},
			{"exhausted message", []int{202, 202, 202}, `{"err":" queued "}`, fmt.Errorf("LibreDMM is still queued for abc00123")},
			{"payload error", []int{200}, `{"err":" broken "}`, fmt.Errorf("LibreDMM returned error: broken")},
			{"not found", []int{404}, `{}`, models.NewScraperNotFoundError("LibreDMM", "movie abc00123 not found on LibreDMM")},
			{"bad gateway", []int{502}, `{}`, models.NewScraperStatusError("LibreDMM", 502, "LibreDMM is temporarily unavailable (HTTP 502 Bad Gateway; host may be down)")},
			{"bad gateway message", []int{502}, `{"err":" down "}`, models.NewScraperStatusError("LibreDMM", 502, "LibreDMM is temporarily unavailable (HTTP 502 Bad Gateway; host may be down): down")},
			{"other status", []int{418}, `{}`, models.NewScraperStatusError("LibreDMM", 418, "LibreDMM returned status code 418")},
			{"other status message", []int{418}, `{"err":" teapot "}`, models.NewScraperStatusError("LibreDMM", 418, "LibreDMM returned status code 418: teapot")},
		} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					requests := 0
					s := &scraper{BaseScraper: scraperutil.BaseScraper{Enabled: true, BaseURL: defaultBaseURL, RateLimiter: ratelimit.NewLimiter(0)}, maxPollAttempts: 3, pollInterval: time.Hour}
					s.Client = resty.New().SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
						require.Less(t, requests, len(tc.statuses), "unexpected extra request")
						status := tc.statuses[requests]
						requests++
						return &http.Response{StatusCode: status, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
					}))
					call, input := pollingEntryPoint(s, method)
					start := time.Now()
					result, err := call(t.Context(), input)
					require.Equal(t, len(tc.statuses), requests)
					require.Equal(t, time.Duration(requests-1)*time.Hour, time.Since(start), "no wait after the final request")
					if tc.wantErr == nil {
						require.NoError(t, err)
						require.NotNil(t, result)
					} else {
						require.Nil(t, result)
						require.EqualError(t, err, tc.wantErr.Error())
						require.Equal(t, reflect.TypeOf(tc.wantErr), reflect.TypeOf(err))
					}
				})
			})
		}
		t.Run(method+"/cancellation", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				calls := 0
				s := &scraper{BaseScraper: scraperutil.BaseScraper{Enabled: true, BaseURL: defaultBaseURL, RateLimiter: ratelimit.NewLimiter(0)}, maxPollAttempts: 3, pollInterval: time.Hour}
				s.Client = resty.New().SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
					calls++
					return &http.Response{StatusCode: 202, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
				}))
				call, input := pollingEntryPoint(s, method)
				done := make(chan error, 1)
				go func() { _, err := call(ctx, input); done <- err }()
				synctest.Wait()
				require.Equal(t, 1, calls)
				cancel()
				require.Equal(t, context.Canceled, <-done)
				// Fetch cancellation retains its query wrapper, unlike poll-wait cancellation.
				s.RateLimiter = ratelimit.NewLimiter(time.Hour)
				_, err := call(ctx, input)
				require.ErrorIs(t, err, context.Canceled)
				require.EqualError(t, err, "failed to query LibreDMM: context canceled")
				require.Equal(t, 1, calls)
			})
		})
	}
}

func pollingEntryPoint(s *scraper, method string) (func(context.Context, string) (*models.ScraperResult, error), string) {
	if method == "ScrapeURL" {
		return s.ScrapeURL, defaultBaseURL + "/movies/abc00123"
	}
	return s.Search, "abc00123"
}

func TestScraper_Name(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	assert.Equal(t, "libredmm", s.Name())
}

func TestScraper_ExtractIDFromURL(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})

	tests := []struct {
		name        string
		url         string
		expectedID  string
		expectError bool
	}{
		{"movies path", "https://libredmm.com/movies/ABC-123", "ABC-123", false},
		{"movies path with json", "https://libredmm.com/movies/ABC-123.json", "ABC-123", false},
		{"cid path", "https://libredmm.com/cid/ABC-123", "ABC-123", false},
		{"search query", "https://libredmm.com/search?q=ABC-123", "ABC-123", false},
		{"invalid URL", "://not-a-url", "", true},
		{"no extractable ID", "https://libredmm.com/", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, err := s.ExtractIDFromURL(tt.url)
			if tt.expectError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tt.expectedID, id)
			}
		})
	}
}

func TestScraper_ResolveDownloadProxyForHost(t *testing.T) {
	dlProxy := &models.ProxyConfig{Enabled: true, Profile: "dl"}
	s := newScraper(&models.ScraperSettings{Enabled: true, DownloadProxy: dlProxy}, nil, models.FlareSolverrConfig{})

	t.Run("libredmm host returns proxy", func(t *testing.T) {
		dl, _, ok := s.ResolveDownloadProxyForHost("libredmm.com")
		assert.True(t, ok)
		assert.Equal(t, dlProxy, dl)
	})
	t.Run("subdomain returns proxy", func(t *testing.T) {
		_, _, ok := s.ResolveDownloadProxyForHost("www.libredmm.com")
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
