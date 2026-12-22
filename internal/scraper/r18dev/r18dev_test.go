package r18dev

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/r18devdump"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/remasterid"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// loadTestData reads a JSON fixture file
func loadTestData(t *testing.T, filename string) []byte {
	t.Helper()
	path := filepath.Join("testdata", filename)
	data, err := os.ReadFile(path)
	require.NoError(t, err, "Failed to read test data file: %s", filename)
	return data
}

// createTestSettings creates ScraperSettings for testing
func createTestSettings(enabled bool) models.ScraperSettings {
	return models.ScraperSettings{
		Enabled:  enabled,
		Language: "en",
	}
}

// testGlobalProxy is a non-nil proxy config used to avoid nil pointer dereference in NewHTTPClient
var testGlobalProxy = &models.ProxyConfig{}

// testGlobalFlareSolverr is a zero-value FlareSolverr config for testing
var testGlobalFlareSolverr = models.FlareSolverrConfig{}

func TestScraper_Search_LegacyFormat(t *testing.T) {
	cfg := createTestSettings(true)
	scraper := newScraper(&cfg, testGlobalProxy, testGlobalFlareSolverr, nil)

	var data r18Response
	err := json.Unmarshal(loadTestData(t, "legacy_format_response.json"), &data)
	require.NoError(t, err)

	stubR18MetadataRequests(t, scraper)
	result, err := scraper.parseResponse(context.Background(), &data, "https://r18.dev/test")
	require.NoError(t, err)
	require.NotNil(t, result)

	// Verify it handles legacy nested structure
	assert.Equal(t, "ABW-001", result.ID)
	assert.Equal(t, "118abw00001", result.ContentID)
	assert.Equal(t, "Prestige", result.Maker)
	assert.Equal(t, "Absolutely Beautiful Women", result.Label)
	assert.Equal(t, "Legacy Series", result.Series)

	assert.Contains(t, result.CoverURL, "118abw00001pl2.jpg")

	assert.Contains(t, result.TrailerURL, "118abw00001_mhb_w.mp4")

	require.Len(t, result.Actresses, 1)
	actress := result.Actresses[0]
	assert.Equal(t, "Hanako", actress.FirstName)
	assert.Equal(t, "Tanaka", actress.LastName)
}

func TestInvalidDateParsing(t *testing.T) {
	cfg := createTestSettings(true)
	scraper := newScraper(&cfg, testGlobalProxy, testGlobalFlareSolverr, nil)

	data := &r18Response{
		DVDID:       "TEST-001",
		ContentID:   "test00001",
		TitleJA:     "Test",
		ReleaseDate: "invalid-date-format",
	}

	stubR18MetadataRequests(t, scraper)
	result, err := scraper.parseResponse(context.Background(), data, "https://r18.dev/test")
	require.NoError(t, err)

	// Invalid date should result in nil ReleaseDate, not an error
	assert.Nil(t, result.ReleaseDate)
}

func TestImageURLFallbacks(t *testing.T) {
	cfg := createTestSettings(true)
	scraper := newScraper(&cfg, testGlobalProxy, testGlobalFlareSolverr, nil)

	tests := []struct {
		name        string
		data        *r18Response
		expectCover bool
		description string
	}{
		{
			name: "Top-level jacket URL",
			data: &r18Response{
				DVDID:          "TEST-001",
				ContentID:      "test00001",
				TitleJA:        "Test",
				JacketFullURL:  "https://example.com/jacket_full.jpg",
				JacketThumbURL: "https://example.com/jacket_thumb.jpg",
			},
			expectCover: true,
			description: "Should use top-level jacket_full_url",
		},
		{
			name: "Nested large2 image",
			data: &r18Response{
				DVDID:     "TEST-001",
				ContentID: "test00001",
				TitleJA:   "Test",
				Images: struct {
					JacketImage struct {
						Large  string `json:"large"`
						Large2 string `json:"large2"`
					} `json:"jacket_image"`
					SampleImages []string `json:"sample_images"`
				}{
					JacketImage: struct {
						Large  string `json:"large"`
						Large2 string `json:"large2"`
					}{
						Large2: "https://example.com/large2.jpg",
					},
				},
			},
			expectCover: true,
			description: "Should fall back to Images.JacketImage.Large2",
		},
		{
			name: "Nested large image",
			data: &r18Response{
				DVDID:     "TEST-001",
				ContentID: "test00001",
				TitleJA:   "Test",
				Images: struct {
					JacketImage struct {
						Large  string `json:"large"`
						Large2 string `json:"large2"`
					} `json:"jacket_image"`
					SampleImages []string `json:"sample_images"`
				}{
					JacketImage: struct {
						Large  string `json:"large"`
						Large2 string `json:"large2"`
					}{
						Large: "https://example.com/large.jpg",
					},
				},
			},
			expectCover: true,
			description: "Should fall back to Images.JacketImage.Large",
		},
		{
			name: "No images",
			data: &r18Response{
				DVDID:     "TEST-001",
				ContentID: "test00001",
				TitleJA:   "Test",
			},
			expectCover: false,
			description: "Should handle missing images gracefully",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stubR18MetadataRequests(t, scraper)
			result, err := scraper.parseResponse(context.Background(), tt.data, "https://r18.dev/test")
			require.NoError(t, err, tt.description)

			if tt.expectCover {
				assert.NotEmpty(t, result.CoverURL, tt.description)
				assert.NotEmpty(t, result.PosterURL, tt.description)
				assert.Equal(t, result.CoverURL, result.PosterURL, "Cover and poster should use same URL")
			} else {
				assert.Empty(t, result.CoverURL, tt.description)
				assert.Empty(t, result.PosterURL, tt.description)
			}
		})
	}
}

func TestTrailerURLFallbacks(t *testing.T) {
	cfg := createTestSettings(true)
	scraper := newScraper(&cfg, testGlobalProxy, testGlobalFlareSolverr, nil)

	tests := []struct {
		name        string
		data        *r18Response
		expectURL   bool
		description string
	}{
		{
			name: "Top-level sample URL",
			data: &r18Response{
				DVDID:     "TEST-001",
				ContentID: "test00001",
				TitleJA:   "Test",
				SampleURL: "https://example.com/sample.mp4",
			},
			expectURL:   true,
			description: "Should use top-level sample_url",
		},
		{
			name: "Nested high quality",
			data: &r18Response{
				DVDID:     "TEST-001",
				ContentID: "test00001",
				TitleJA:   "Test",
				Sample: struct {
					High string `json:"high"`
					Low  string `json:"low"`
				}{
					High: "https://example.com/high.mp4",
					Low:  "https://example.com/low.mp4",
				},
			},
			expectURL:   true,
			description: "Should prefer high quality nested sample",
		},
		{
			name: "Nested low quality only",
			data: &r18Response{
				DVDID:     "TEST-001",
				ContentID: "test00001",
				TitleJA:   "Test",
				Sample: struct {
					High string `json:"high"`
					Low  string `json:"low"`
				}{
					Low: "https://example.com/low.mp4",
				},
			},
			expectURL:   true,
			description: "Should fall back to low quality nested sample",
		},
		{
			name: "No trailer",
			data: &r18Response{
				DVDID:     "TEST-001",
				ContentID: "test00001",
				TitleJA:   "Test",
			},
			expectURL:   false,
			description: "Should handle missing trailer gracefully",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stubR18MetadataRequests(t, scraper)
			result, err := scraper.parseResponse(context.Background(), tt.data, "https://r18.dev/test")
			require.NoError(t, err, tt.description)

			if tt.expectURL {
				assert.NotEmpty(t, result.TrailerURL, tt.description)
			} else {
				assert.Empty(t, result.TrailerURL, tt.description)
			}
		})
	}
}

func TestSearch_Success(t *testing.T) {
	// Exercise the actual public Search flow, including DVD-ID resolution,
	// combined-detail parsing, poster dimensions, and screenshot filtering.
	// Every response is local; an unexpected method or URL fails the test.
	data := loadTestData(t, "ipx535_full_response.json")
	var poster bytes.Buffer
	require.NoError(t, png.Encode(&poster, image.NewRGBA(image.Rect(0, 0, 600, 800))))
	dvdURL := "https://r18.dev/videos/vod/movies/detail/-/dvd_id=ipx535/json"
	combinedURL := "https://r18.dev/videos/vod/movies/detail/-/combined=1ipx00535/json"
	posterURL := "https://awsimgsrc.dmm.com/dig/digital/video/ipx00535/ipx00535ps.jpg"
	responses := map[string][]byte{
		dvdURL:      data,
		combinedURL: data,
		posterURL:   poster.Bytes(),
		"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-1.jpg": poster.Bytes(),
		"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-2.jpg": poster.Bytes(),
	}
	var mu sync.Mutex
	calls := make(map[string]int)
	cfg := createTestSettings(true)
	scraper := newScraper(&cfg, testGlobalProxy, testGlobalFlareSolverr, nil)
	scraper.Client.SetTransport(roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		body, ok := responses[r.URL.String()]
		if !ok || (r.Method != http.MethodGet && !(r.Method == http.MethodHead && r.URL.Host == "pics.dmm.co.jp")) {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			return nil, fmt.Errorf("unexpected fixture request: %s %s", r.Method, r.URL)
		}
		calls[r.Method+" "+r.URL.String()]++
		contentType := "application/json"
		if r.URL.Host != "r18.dev" {
			contentType = "image/png"
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
	}))
	scraper.Client.SetRetryCount(0)
	result, err := scraper.Search(context.Background(), "ipx-535")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "IPX-535", result.ID)
	assert.Equal(t, "1ipx00535", result.ContentID)
	assert.Equal(t, "Ultimate Soapland Story Vol.95", result.Title)
	assert.Equal(t, combinedURL, result.SourceURL)
	assert.Equal(t, posterURL, result.PosterURL)
	assert.False(t, result.ShouldCropPoster)
	assert.Len(t, result.Actresses, 1)
	assert.Len(t, result.ScreenshotURL, 2)
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, map[string]int{"GET " + dvdURL: 1, "GET " + combinedURL: 1, "GET " + posterURL: 1,
		"HEAD https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-1.jpg": 1,
		"GET https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-1.jpg":  1,
		"HEAD https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-2.jpg": 1,
		"GET https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-2.jpg":  1}, calls)
}

func TestWaitForRateLimit(t *testing.T) {
	cfg := models.ScraperSettings{
		Enabled:   true,
		Language:  "en",
		RateLimit: 100,
	}

	scraper := newScraper(&cfg, testGlobalProxy, testGlobalFlareSolverr, nil)
	_ = scraper.RateLimiter.Wait(context.Background())

	start := time.Now()
	_ = scraper.RateLimiter.Wait(context.Background())
	elapsed := time.Since(start)

	assert.GreaterOrEqual(t, elapsed.Milliseconds(), int64(90))
}

func TestScraper_Search_ROYD191_Japanese(t *testing.T) {
	cfg := models.ScraperSettings{
		Enabled:  true,
		Language: "ja",
	}
	scraper := newScraper(&cfg, testGlobalProxy, testGlobalFlareSolverr, nil)

	var data r18Response
	err := json.Unmarshal(loadTestData(t, "royd191_response.json"), &data)
	require.NoError(t, err)

	stubR18MetadataRequests(t, scraper)
	result, err := scraper.parseResponse(context.Background(), &data, "https://r18.dev/test")
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Equal(t, "ja", result.Language)
	assert.Contains(t, result.Title, "兄嫁", "Title should be in Japanese")
	assert.Equal(t, "ROYAL", result.Maker, "Maker should use maker_name_ja")
	assert.Contains(t, result.Label, "HHHグループ", "Label should be in Japanese")
	assert.Contains(t, result.Series, "兄嫁", "Series should be in Japanese")
	assert.Contains(t, result.Genres[0], "若妻", "Genres should be in Japanese")
	assert.Equal(t, "川尻", result.Director, "Director should be in Japanese (name_kanji)")
}

func TestBatch6_ResolutionLoopsAbortOn403And5xxAndTransportAndCancel(t *testing.T) {
	t.Run("dvd_id loop aborts immediately on 403", func(t *testing.T) {
		var hits atomic.Int32
		client := resty.New().SetRetryCount(0).SetTransport(roundTripperFunc(func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			return &http.Response{
				StatusCode: http.StatusForbidden,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader("forbidden")),
				Request:    r,
			}, nil
		}))
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Enabled: true, Client: client, RateLimiter: ratelimit.NewLimiter(0)}}
		res := &r18ContentIDResolver{scraper: s}
		_, ok, err := res.resolveURLWithErr(context.Background(), "IPX-535")
		assert.False(t, ok)
		require.Error(t, err)
		se, isSE := models.AsScraperError(err)
		require.True(t, isSE)
		assert.Equal(t, http.StatusForbidden, se.StatusCode)
		assert.Equal(t, int32(1), hits.Load())
	})

	t.Run("dvd_id loop aborts immediately on transport error", func(t *testing.T) {
		var hits atomic.Int32
		client := resty.New().SetRetryCount(0).SetTransport(roundTripperFunc(func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			return nil, errors.New("connection refused")
		}))
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Enabled: true, Client: client, RateLimiter: ratelimit.NewLimiter(0)}}
		res := &r18ContentIDResolver{scraper: s}
		_, ok, err := res.resolveURLWithErr(context.Background(), "IPX-535")
		assert.False(t, ok)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "connection refused")
		assert.Equal(t, int32(1), hits.Load())
	})

	t.Run("dvd_id loop aborts on cancelled ctx", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Enabled: true, Client: resty.New(), RateLimiter: ratelimit.NewLimiter(0)}}
		res := &r18ContentIDResolver{scraper: s}
		_, ok, err := res.resolveURLWithErr(ctx, "IPX-535")
		assert.False(t, ok)
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("content-id variation loop aborts on 500, transport error, and cancel", func(t *testing.T) {
		for _, mode := range []string{"500", "transport", "cancel"} {
			t.Run(mode, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if mode == "cancel" {
					cancel()
				}
				var hits atomic.Int32
				client := resty.New().SetRetryCount(0).SetTransport(roundTripperFunc(func(r *http.Request) (*http.Response, error) {
					hits.Add(1)
					if mode == "transport" {
						return nil, errors.New("dial failed")
					}
					return &http.Response{
						StatusCode: http.StatusInternalServerError,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader("err")),
						Request:    r,
					}, nil
				}))
				s := &scraper{BaseScraper: scraperutil.BaseScraper{Enabled: true, Client: client, RateLimiter: ratelimit.NewLimiter(0)}}
				_, err := s.resolveByContentIDVariations(ctx, "ABF-030")
				require.Error(t, err)
				switch mode {
				case "500":
					se, ok := models.AsScraperError(err)
					require.True(t, ok)
					assert.Equal(t, http.StatusInternalServerError, se.StatusCode)
					assert.Equal(t, int32(1), hits.Load())
				case "transport":
					assert.Contains(t, err.Error(), "dial failed")
					assert.Equal(t, int32(1), hits.Load())
				case "cancel":
					assert.ErrorIs(t, err, context.Canceled)
					assert.Equal(t, int32(0), hits.Load())
				}
			})
		}
	})
}

func TestBatch6_IsAbortableCandidateErr(t *testing.T) {
	ctx := context.Background()
	assert.True(t, isAbortableCandidateErr(ctx, context.Canceled))
	assert.True(t, isAbortableCandidateErr(ctx, models.NewScraperStatusError("R18", http.StatusTooManyRequests, "429")))
	assert.True(t, isAbortableCandidateErr(ctx, models.NewScraperStatusError("R18.dev", http.StatusForbidden, "403")))
	assert.False(t, isAbortableCandidateErr(ctx, models.NewScraperNotFoundError("R18.dev", "not found")))
	assert.True(t, isAbortableCandidateErr(ctx, &url.Error{Op: "Get", URL: "https://r18.dev", Err: errors.New("boom")}))
	assert.True(t, isAbortableCandidateErr(ctx, &batch6NetErr{}))
	assert.False(t, isAbortableCandidateErr(ctx, errors.New("candidate mismatch")))
}

type batch6NetErr struct{}

func (batch6NetErr) Error() string   { return "net err" }
func (batch6NetErr) Timeout() bool   { return true }
func (batch6NetErr) Temporary() bool { return true }

func TestBatch6_MediaClientHonorsDownloadProxy(t *testing.T) {
	reg := scraperutil.NewScraperRegistry()
	Register(reg)
	ctor, ok := reg.GetScraperConstructor("r18dev")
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
	rs := sc.(*scraper)
	require.NotNil(t, rs.mediaClient)
	assert.Same(t, rs.mediaClient, rs.mediaHTTPClient())
	_, _ = rs.mediaHTTPClient().R().SetContext(context.Background()).Head("http://127.0.0.1:1/test.jpg")
	assert.Equal(t, int32(1), dlHits.Load())

	rsSettings := newScraper(&models.ScraperSettings{
		Enabled:       true,
		Proxy:         &models.ProxyConfig{Enabled: false},
		DownloadProxy: &models.ProxyConfig{Enabled: true, Profile: "dl"},
	}, globalProxy, models.FlareSolverrConfig{}, nil)
	require.NotNil(t, rsSettings.mediaClient)
}

// Use an imported Store rather than a lookup stub: Search reaches LookupMovie
// before MatchByDisplayID, so both selection paths must preserve raw identity.
func scraperCasingStore(t *testing.T, rows []string, reverse bool) *r18devdump.Store {
	t.Helper()
	rows = append([]string(nil), rows...)
	if reverse {
		for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
			rows[i], rows[j] = rows[j], rows[i]
		}
	}
	path := filepath.Join(t.TempDir(), "dump.db")
	fixture := "COPY public.derived_video (content_id, dvd_id, title_en) FROM stdin;\n" + strings.Join(rows, "\n") + "\n\\.\n"
	_, err := r18devdump.Import(context.Background(), strings.NewReader(fixture), path, r18devdump.ImportOptions{
		SourceURL: "https://example.invalid/synthetic-casing.sql", RequireAllRows: true,
	})
	require.NoError(t, err)
	store, err := r18devdump.ValidateSidecar(context.Background(), path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	return store
}

func TestDumpCasing_ExactRawMarkerStillSanitizesPublishedIdentity(t *testing.T) {
	for _, tc := range []struct{ dvd, wantID string }{
		{"RCT-156-HD", "RCT-156H"},
		{"RCT-157-HD", ""},
	} {
		t.Run(tc.dvd, func(t *testing.T) {
			const raw = "1RcT00156h"
			store := scraperCasingStore(t, []string{raw + "\t" + tc.dvd + "\tRaw source metadata"}, false)
			s, transport := newScraperWithBlockedHTTP(t, store)
			result, err := s.Search(context.Background(), raw)
			require.NoError(t, err)
			require.NotNil(t, result)
			assert.Equal(t, raw, result.ContentID)
			assert.Equal(t, tc.wantID, result.ID, "exact raw ownership preserves metadata but must not publish an unverified remaster display ID")
			assert.Equal(t, "Raw source metadata", result.Title)
			assert.Contains(t, result.SourceURL, "combined="+raw+"/json")
			assert.Zero(t, transport.count())
		})
	}
}

// stubDumpLookup is a minimal models.R18DevDumpLookup for testing the
// scraper's dump fast-path. LookupMovie returns lookupMovieResult when set,
// otherwise derives a minimal DumpMovie from dvdToContent. A genuine miss
// returns models.ErrDumpMiss; lookupErr (if set) is returned instead to let
// tests exercise the degraded-dump path. MatchByDisplayID returns matches
// when set (candidate-resolution tests), otherwise mirrors dvdToContent or
// reports a miss; matchErr overrides to simulate a degraded candidate lookup.
type stubDumpLookup struct {
	dvdToContent      map[string]string
	lookupMovieResult *models.DumpMovie
	lookupErr         error // when set, every lookup returns this error
	matches           []models.DumpMatch
	matchErr          error
}

func (s *stubDumpLookup) LookupByDVDID(ctx context.Context, dvdID string) (string, error) {
	if s.lookupErr != nil {
		return "", s.lookupErr
	}
	cid, ok := s.dvdToContent[normalizeIDWithoutStripping(dvdID)]
	if !ok {
		return "", models.ErrDumpMiss
	}
	return cid, nil
}

func (s *stubDumpLookup) LookupByContentID(ctx context.Context, contentID string) (string, error) {
	if s.lookupErr != nil {
		return "", s.lookupErr
	}
	for did, cid := range s.dvdToContent {
		if cid == contentID {
			return did, nil
		}
	}
	return "", models.ErrDumpMiss
}

func (s *stubDumpLookup) MatchByDisplayID(ctx context.Context, id string) ([]models.DumpMatch, error) {
	if s.matchErr != nil {
		return nil, s.matchErr
	}
	if s.lookupErr != nil {
		return nil, s.lookupErr
	}
	if s.matches != nil {
		return s.matches, nil
	}
	if cid, ok := s.dvdToContent[normalizeIDWithoutStripping(id)]; ok {
		return []models.DumpMatch{{ContentID: cid, DVDID: id}}, nil
	}
	return nil, models.ErrDumpMiss
}

func (s *stubDumpLookup) Stats(ctx context.Context) (models.DumpStats, error) {
	return models.DumpStats{RowCount: int64(len(s.dvdToContent))}, nil
}

func (s *stubDumpLookup) LookupMovie(ctx context.Context, dvdID string) (*models.DumpMovie, error) {
	if s.lookupErr != nil {
		return nil, s.lookupErr
	}
	if s.lookupMovieResult != nil {
		return s.lookupMovieResult, nil
	}
	cid, ok := s.dvdToContent[normalizeIDWithoutStripping(dvdID)]
	if !ok {
		return nil, models.ErrDumpMiss
	}
	return &models.DumpMovie{ContentID: cid, DVDID: dvdID}, nil
}

// Benchmark_ErrorHandling measures performance of error path
func Benchmark_ErrorHandling(b *testing.B) {
	settings := models.ScraperSettings{Enabled: true}
	scraper := newScraper(&settings, nil, models.FlareSolverrConfig{}, nil)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = scraper.GetURL(context.Background(), fmt.Sprintf("TEST-%d", i))
	}
}

// errHTTPBlocked is returned by recordingTransport to short-circuit any
// outgoing HTTP request in tests. It lets tests assert that HTTP was (or was
// not) attempted without depending on a real network or a local server.
var errHTTPBlocked = errors.New("hermetic test: HTTP blocked")

// recordingTransport is an http.RoundTripper that counts every RoundTrip call
// and returns errHTTPBlocked. Tests inject it onto the scraper's resty client
// to PROVE the zero-HTTP claim: after a dump-hit Search, hits must be 0; after
// a dump-miss Search, hits must be > 0 (HTTP fallback was attempted). This
// replaces the previous real-network fallback tests, which flaked on r18.dev
// 429 rate-limiting and were non-hermetic.
type recordingTransport struct {
	hits int32 // accessed atomically
	err  error // returned on every request; defaults to errHTTPBlocked
}

func (r *recordingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	atomic.AddInt32(&r.hits, 1)
	err := r.err
	if err == nil {
		err = errHTTPBlocked
	}
	return nil, err
}

// hits returns the number of RoundTrip calls observed.
func (r *recordingTransport) count() int {
	return int(atomic.LoadInt32(&r.hits))
}

// Parser fixtures have metadata but no reachable image assets. Return real
// missing-image responses for the expected CDN probes, rather than permitting
// transport errors or silently swallowing an unexpected API request.
func stubR18MetadataRequests(t *testing.T, s *scraper) {
	t.Helper()
	s.Client.SetTransport(roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		allowedHost := r.URL.Host == "pics.dmm.co.jp" || r.URL.Host == "awsimgsrc.dmm.com" || r.URL.Host == "awsimgsrc.dmm.co.jp" || r.URL.Host == "example.com"
		if !allowedHost || (r.Method != http.MethodGet && r.Method != http.MethodHead) || !strings.HasSuffix(r.URL.Path, ".jpg") {
			t.Errorf("unexpected metadata request: %s %s", r.Method, r.URL)
			return nil, fmt.Errorf("unexpected metadata request: %s %s", r.Method, r.URL)
		}
		return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	}))
}

type retryResponseBody struct {
	*strings.Reader
	consumed chan struct{}
	once     sync.Once
}

func (b *retryResponseBody) Close() error { b.once.Do(func() { close(b.consumed) }); return nil }

func TestOfflineRetryBackoffHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	consumed := make(chan struct{})
	calls := 0
	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			RateLimiter: ratelimit.NewLimiter(0),
			Client: resty.New().SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": {"3600"}}, Request: req, Body: &retryResponseBody{Reader: strings.NewReader("busy"), consumed: consumed}}, nil
			})),
		},
		maxRetries:        1,
		respectRetryAfter: true,
	}
	type outcome struct {
		response *resty.Response
		err      error
	}
	done := make(chan outcome, 1)
	returned := false
	t.Cleanup(func() {
		cancel()
		if !returned {
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("retry worker did not stop during cleanup")
			}
		}
	})
	go func() {
		response, err := s.doRequestWithRetryCtx(ctx, "https://r18.dev/fixture")
		done <- outcome{response, err}
	}()
	select {
	case <-consumed:
	case <-time.After(5 * time.Second):
		t.Fatal("rate-limit response was not consumed")
	}
	// Cancel only after the first response is consumed and the call remains
	// blocked on its hour-long retry wait, not during request setup.
	select {
	case got := <-done:
		returned = true
		t.Fatalf("retry returned before cancellation: %v", got.err)
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	var got outcome
	select {
	case got = <-done:
		returned = true
	case <-time.After(5 * time.Second):
		t.Fatal("backoff did not respond to cancellation")
	}
	require.Nil(t, got.response)
	require.Equal(t, context.Canceled, got.err, "backoff must propagate cancellation directly, not wrap a fetch failure")
	require.Equal(t, 1, calls, "cancellation during backoff must prevent a second attempt")
}

// TestResolveAwsimgsrcPoster_RejectsUnsplitableInput covers the early-return
// guards: an ID that cannot be split into series+number, and a number that
// overflows int parsing, both yield no awsimgsrc candidate without any HTTP.
func TestResolveAwsimgsrcPoster_RejectsUnsplitableInput(t *testing.T) {
	cfg := createTestSettings(true)
	s := newScraper(&cfg, testGlobalProxy, testGlobalFlareSolverr, nil)

	assert.Empty(t, s.resolveAwsimgsrcPoster(context.Background(), "no-digits-here", &http.Client{}))
	assert.Empty(t, s.resolveAwsimgsrcPoster(context.Background(), "abc99999999999999999999", &http.Client{}))
	assert.Empty(t, s.resolveAwsimgsrcPoster(context.Background(), "lulu99999999999999999999", &http.Client{}), "series present in table but overflowing number must bail before HTTP")

	// Unknown series (deliberately absent from the prefix table) exercises the
	// common-prefix fallback; the blocked transport proves no HTTP is issued
	// past prefix construction.
	rt := &recordingTransport{err: errHTTPBlocked}
	blocked := &http.Client{Transport: rt}
	assert.Empty(t, s.resolveAwsimgsrcPoster(context.Background(), "zzqq00999", blocked))

}

func TestContentIDPrefixLookup_HasPPVPrefixes(t *testing.T) {
	prefixes, ok := r18devdump.ContentIDPrefixLookup["san"]
	if !ok {
		t.Fatal("san series missing from prefix lookup")
	}
	wantPrefix := "h_796"
	found := false
	for _, p := range prefixes {
		if p == wantPrefix {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("r18devdump.ContentIDPrefixLookup[\"san\"] = %v, missing PPV prefix %q", prefixes, wantPrefix)
	}
}

func TestContentIDToID_PPVUnderscore(t *testing.T) {
	got := contentIDToID("h_796san00457")
	if got != "SAN-457" {
		t.Fatalf("contentIDToID(h_796san00457) = %q, want SAN-457", got)
	}
}

func TestDoRequestWithRetryCtx_SharedCooldownBlocksConcurrentWorkers(t *testing.T) {
	var hits atomic.Int32
	first429 := make(chan struct{})
	var firstOnce sync.Once

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := hits.Add(1)
		if n == 1 {
			firstOnce.Do(func() { close(first429) })
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"dvd_id":"TEST-001"}`))
	}))
	defer server.Close()

	client := resty.New()
	client.SetTransport(&missRoundTripper{server: server})

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			RateLimiter: ratelimit.NewLimiter(0),
		},
		maxRetries:        2,
		respectRetryAfter: false,
		retryBackoffBase:  60 * time.Millisecond,
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		resp, err := s.doRequestWithRetryCtx(context.Background(), "https://r18.dev/worker1")
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode())
	}()

	<-first429
	time.Sleep(10 * time.Millisecond)

	t2Start := time.Now()
	resp2, err2 := s.doRequestWithRetryCtx(context.Background(), "https://r18.dev/worker2")
	worker2Elapsed := time.Since(t2Start)
	require.NoError(t, err2)
	assert.Equal(t, http.StatusOK, resp2.StatusCode())
	wg.Wait()

	assert.GreaterOrEqual(t, worker2Elapsed, 35*time.Millisecond, "concurrent worker must wait for shared 429 cooldown instead of immediately hitting r18.dev")
	assert.Equal(t, int32(3), hits.Load())
}

func TestSearch_Miss2_CancelledContext(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	s := newR18TestScraper(server, true, "en")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := s.Search(ctx, "CANCEL-001")
	require.Error(t, err)
}

func TestValidateScraperSettings_Miss2_InvalidLanguage(t *testing.T) {
	err := validateScraperSettings(&models.ScraperSettings{Enabled: true, Language: "fr"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "language")
}

func TestContentIDMatchesExpected_Miss2_ShortIDs(t *testing.T) {
	assert.False(t, contentIDCoreMatch("ipx", "ipx535"))
}

func TestResolveDownloadProxyForHost_Miss2_UnknownHost(t *testing.T) {
	s := newR18TestScraper(httptest.NewServer(nil), true, "en")
	_, _, ok := s.ResolveDownloadProxyForHost("example.com")
	assert.False(t, ok)
}

// --- doRequestWithRetryCtx: respect Retry-After header ---

// --- parseResponse: actress with single-word romaji name ---

func TestResolveByContentIDVariations_Non404NonAbortableStatusCountsAsFailed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "dvd_id=") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()

	s := newR18TestScraper(server, true, "en")
	cid, err := s.resolveByContentIDVariations(context.Background(), "ZZZ-999")
	require.NoError(t, err)
	assert.Empty(t, cid)
}

// missRoundTripper routes requests to the test server regardless of the URL host.
type missRoundTripper struct {
	server *httptest.Server
}

func (rt *missRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	proxyReq := req.Clone(req.Context())
	proxyReq.URL.Scheme = "http"
	proxyReq.URL.Host = rt.server.Listener.Addr().String()
	proxyReq.Host = rt.server.Listener.Addr().String()
	return http.DefaultTransport.RoundTrip(proxyReq)
}

// newR18TestScraper creates a scraper wired to a httptest.Server
func newR18TestScraper(server *httptest.Server, enabled bool, language string) *scraper {
	client := resty.New()
	client.SetTransport(&missRoundTripper{server: server})
	client.SetTimeout(5 * time.Second)

	return &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     enabled,
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: enabled, Language: language},
		},
		language:          language,
		maxRetries:        0,
		respectRetryAfter: false,
	}
}

func TestScrapeURL_Disabled(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("should not make request when disabled")
	}))
	defer server.Close()

	s := newR18TestScraper(server, false, "en")
	_, err := s.ScrapeURL(context.Background(), "https://r18.dev/videos/vod/movies/detail/-/combined=ipx535/json")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disabled")
}

func TestScrapeURL_WrongHost(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("should not make request for non-R18 URL")
	}))
	defer server.Close()

	s := newR18TestScraper(server, true, "en")
	_, err := s.ScrapeURL(context.Background(), "https://example.com/something")
	require.Error(t, err)
	scraperErr, ok := models.AsScraperError(err)
	require.True(t, ok)
	assert.Equal(t, models.ScraperErrorKindNotFound, scraperErr.Kind)
}

func TestScrapeURL_CannotExtractID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("should not make request")
	}))
	defer server.Close()

	s := newR18TestScraper(server, true, "en")
	_, err := s.ScrapeURL(context.Background(), "https://r18.dev/no-id-here")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "extract ID")
}

// A dvd_id variation whose row is internally inconsistent (content_id
// t28123h with dvd_id T28-123-HD) satisfies both the folded display compare
// and the dash-collapsed normalized compare for a T-28123-HD query, but its
// separator-pinned identity disagrees. Resolution must skip that row and
// continue to the remaining variations until a consistent row wins.
func TestSearch_T28123HD_SkipsConflictingEarlyVariation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Path
		switch {
		case strings.Contains(path, "dvd_id=t28123hd"):
			// Normalized/compacted spelling hits the conflicting T28 row.
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{
				"content_id": "t28123h",
				"dvd_id": "T28-123-HD",
				"title": "Conflicting T28 row"
			}`))
			return
		case strings.Contains(path, "dvd_id=t-28123-hd"):
			// Display-spelling variation hits the consistent T-series row.
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{
				"content_id": "t28123h",
				"dvd_id": "T-28123-HD",
				"title": "Consistent row"
			}`))
			return
		case strings.Contains(path, "combined=t28123h"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{
				"content_id": "t28123h",
				"dvd_id": "T-28123-HD",
				"title_en": "Consistent T series release",
				"release_date": "2024-01-01",
				"runtime_mins": 120,
				"actresses": [],
				"categories": []
			}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	s := newR18TestScraper(server, true, "en")

	res, err := s.Search(context.Background(), "T-28123-HD")
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, "t28123h", res.ContentID)
}

func TestRemasterHelpers(t *testing.T) {
	assert.False(t, cidCarriesMarker("dv00899ai", ""))
	assert.False(t, cidCarriesMarker("", "h"))
	assert.Nil(t, remasterDisplaySpellings("RCT-156"))

	assert.False(t, markerVariationAccept([]byte("not json"), "RCT-156H", "h", "rct"))
	assert.False(t, responseContentIDMatchesVariation([]byte("not json"), "1rct00156h"))
	assert.True(t, responseContentIDMatchesVariation([]byte(`{"content_id":"1rct00156h"}`), "1rct00156h"))
	assert.False(t, responseContentIDMatchesVariation([]byte(`{"content_id":"1rct00157h"}`), "1rct00156h"))
	assert.False(t, markerVariationAccept([]byte(`{"content_id":"1rct00156","dvd_id":"RCT-156-HD"}`), "RCT-156H", "h", "rct"))
	assert.False(t, markerVariationAccept([]byte(`{"content_id":"dv00899ai","dvd_id":null}`), "DV-818AI", "ai", "dv"), "a null-dvd_id AI row must be rejected for an AI display query")
	assert.False(t, markerVariationAccept([]byte(`{"content_id":"1rct00156","dvd_id":"RCT-156"}`), "RCT-156H", "h", "rct"))
	assert.False(t, markerVariationAccept([]byte(`{"content_id":"dv00899h","dvd_id":null}`), "RCT-156H", "h", "rct"), "stale foreign marker cid must be rejected by series")

	assert.True(t, cidMatchesMarker("1rct00156h", "h", "rct"))
	assert.False(t, cidMatchesMarker("1dv00899h", "h", "rct"), "marker alone is not enough: series must match")

	guarded, gerr := guardRemasterResult("RCT-156H", &models.ScraperResult{ContentID: "dv00899h", ID: "DV-899H"})
	assert.Error(t, gerr, "foreign marker identity must fail the result guard")
	assert.Nil(t, guarded)

	guarded, gerr = guardRemasterResult("ABC-123H", &models.ScraperResult{ContentID: "118abc00123h", ID: "ABC-123H"})
	assert.NoError(t, gerr, "three-digit catalog prefixes must pass the guard")
	require.NotNil(t, guarded)

	guarded, gerr = guardRemasterResult("dv00899ai", &models.ScraperResult{ContentID: "dv00899ai", ID: "DV-899AI"})
	assert.NoError(t, gerr)
	require.NotNil(t, guarded)
	assert.Equal(t, "DV-899AI", guarded.ID, "a server-provided display equal to the cid echo is preserved; provenance is decided in resolveIDs, not by value")

	guarded, gerr = guardRemasterResult("dv00899ai", &models.ScraperResult{ContentID: "dv00899ai", ID: "DV-818-AI"})
	assert.NoError(t, gerr)
	require.NotNil(t, guarded)
	assert.Equal(t, "DV-818AI", guarded.ID, "server-provided display ID is canonicalized")

	guarded, gerr = guardRemasterResult("RCT-00156-HD", &models.ScraperResult{ContentID: "1rct00156h", ID: "RCT-156-HD"})
	assert.NoError(t, gerr)
	require.NotNil(t, guarded)
	assert.Equal(t, "RCT-156H", guarded.ID, "display canonicalization must use the verified server ID, not query padding")

	guarded, gerr = guardRemasterResult("1ipx00535zh", &models.ScraperResult{ContentID: "1ipx00535zh", ID: "IPX-535-HD"})
	assert.NoError(t, gerr)
	require.NotNil(t, guarded)
	assert.Equal(t, "", guarded.ID, "an explicit dvd_id conflicting with the cid E/Z identity stays unset")

	guarded, gerr = guardRemasterResult("dv00899ai", &models.ScraperResult{ContentID: "dv00899ai", ID: "DV-899H"})
	assert.NoError(t, gerr)
	assert.Equal(t, "", guarded.ID, "a mismatched marker on the explicit dvd_id stays unset")

	guarded, gerr = guardRemasterResult("dv00899ai", &models.ScraperResult{ContentID: "dv00899ai", ID: "unparseable"})
	assert.NoError(t, gerr)
	assert.Equal(t, "", guarded.ID, "an unparseable explicit display cannot be verified and stays unset")

	guarded, gerr = guardRemasterResult("ABC-123H", &models.ScraperResult{ContentID: "118abc00123", ID: "ABC-123"})

	const hugeNumber = "99999999999999999999999" // exceeds int64: padding normalization must keep it verbatim
	assert.Equal(t, "", resolveIDs(&r18Response{ContentID: "dv00899ai"}), "null dvd_id with an AI cid leaves the ID unset: AI cid numbers are slot numbers that diverge from display numbers")
	assert.Equal(t, "ABC-123H", resolveIDs(&r18Response{ContentID: "1abc00123h"}), "null dvd_id with an H/HD cid derives the display ID: H/HD cids keep the display number")
	assert.Equal(t, "ABC-123H", resolveIDs(&r18Response{ContentID: "h_003abc00123hd"}), "underscore-prefixed HD cids derive the same canonical display ID")
	assert.Equal(t, "IPX-535ZH", resolveIDs(&r18Response{ContentID: "1ipx00535zh"}), "the E/Z catalog suffix survives the derivation")
	assert.Equal(t, "T28-123H", resolveIDs(&r18Response{ContentID: "9t2800123h"}), "a catalog-prefixed t28 cid derives its real series, not the t misreading")
	assert.Equal(t, "ABC-"+hugeNumber+"H", resolveIDs(&r18Response{ContentID: "1abc" + hugeNumber + "h"}), "a number too wide for padding normalization stays verbatim")
	assert.Equal(t, "ABW-013", resolveIDs(&r18Response{ContentID: "118abw00013"}), "marker-free cids keep the derived echo")
	assert.Equal(t, "DV-818AI", resolveIDs(&r18Response{ContentID: "dv00899ai", DVDID: "DV-818AI"}), "an explicit dvd_id always wins")
	assert.Error(t, gerr, "wide-prefix base release must still fail a marker query")
	assert.Nil(t, guarded)
}

func TestRemaster_NullDVDIDSuffixGuard(t *testing.T) {
	if markerVariationAccept([]byte(`{"content_id": "1ipx00535h", "dvd_id": null}`), "IPX-535Z-HD", "h", "ipx") {
		t.Fatal("plain-variant content id must be rejected for a Z-suffixed query when dvd_id is null")
	}
	if markerVariationAccept([]byte(`{"content_id": "1ipx00535zh", "dvd_id": null}`), "IPX-535-HD", "h", "ipx") {
		t.Fatal("Z-variant content id must be rejected for a plain remaster query when dvd_id is null")
	}
	if !markerVariationAccept([]byte(`{"content_id": "1ipx00535zh", "dvd_id": null}`), "IPX-535Z-HD", "h", "ipx") {
		t.Fatal("matching Z-variant content id must be accepted when dvd_id is null")
	}
}

// cidMatchesRemasterFuzzyQuery unit coverage: H/HD binds the core number
// (padding-normalized, T/T28 folding consistent with the marker guard),
// while AI display queries reject null-dvd_id rows and raw cid queries keep
// the literal-echo acceptance.
func TestCidMatchesRemasterFuzzyQuery(t *testing.T) {
	cases := []struct {
		name     string
		cid      string
		query    string
		marker   string
		series   string
		expected bool
	}{
		{"h same number", "1rct00156h", "RCT-156H", "h", "rct", true},
		{"h unpadded cid", "1rct156h", "RCT-156H", "h", "rct", true},
		{"h padded query", "1rct00156h", "RCT-00156-HD", "h", "rct", true},
		{"h raw query echoes itself", "1rct00156h", "1rct00156h", "h", "rct", true},
		{"h t-series folded number", "t28123h", "T-28123-HD", "h", "t", true},
		{"h t28-series padded number", "9t2800123h", "T28-123-HD", "h", "t28", true},
		{"h stale different number", "1rct00157h", "RCT-156H", "h", "rct", false},
		{"h markerless cid rejected", "1rct00156", "RCT-156H", "h", "rct", false},
		{"h foreign series rejected", "dv00899h", "RCT-156H", "h", "rct", false},
		{"h unparseable cid rejected", "1abc0012xh", "ABC-012H", "h", "abc", false},
		{"h unparseable query rejected", "1rct00156h", "nonsense", "h", "rct", false},
		// AI content ids diverge from display numbers (dv00899ai is
		// DV-818AI): a display query has no number binding and series+marker
		// alone are not identity, so null-dvd_id AI rows are rejected; only a
		// raw cid query keeps the literal-echo acceptance.
		{"ai display query unrelated row rejected", "dv00999ai", "DV-818AI", "ai", "dv", false},
		{"ai display query slot-echo row rejected", "dv00899ai", "DV-818AI", "ai", "dv", false},
		{"ai raw query echoes itself", "dv00899ai", "dv00899ai", "ai", "dv", true},
		{"ai wrong marker rejected", "dv00899h", "DV-818AI", "ai", "dv", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected,
				cidMatchesRemasterFuzzyQuery(tc.cid, tc.query, tc.marker, tc.series))
		})
	}
}

func numericContractScraper(lookup models.R18DevDumpLookup, transport *byURLTransport) *scraper {
	cfg := createTestSettings(true)
	cfg.Enabled = true
	cfg.RetryCount = 0
	s := newScraper(&cfg, testGlobalProxy, testGlobalFlareSolverr, lookup)
	s.Client.SetRetryCount(0)
	s.Client.SetTransport(transport)
	return s
}

func TestRemasterNumericFallbackStillUsesOriginalQueryGuard(t *testing.T) {
	for _, tc := range []struct{ cid, dvd string }{
		{"1abc123457h", "ABC-123457-HD"}, {"1abc123456h", "ABC-123457-HD"}, {"1abc123456ai", "ABC-123456-AI"}, {"1abc123456zh", "ABC-123456-Z-HD"},
	} {
		t.Run(tc.cid+tc.dvd, func(t *testing.T) {
			transport := &byURLTransport{responder: func(_ int, path string) (int, string) {
				if strings.Contains(path, "combined=1abc123456h/json") {
					return 200, fmt.Sprintf(`{"content_id":%q,"dvd_id":%q,"title_en":"Wrong identity"}`, tc.cid, tc.dvd)
				}
				return 404, ""
			}}
			result, err := numericContractScraper(nil, transport).Search(context.Background(), "ABC123456HD")
			require.Error(t, err)
			assert.Nil(t, result)
		})
	}
}

func TestSearchRawRemasterRejectsWrongNumber(t *testing.T) {
	for _, finalOnly := range []bool{false, true} {
		t.Run(map[bool]string{false: "lookup_and_probe", true: "final_response"}[finalOnly], func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				cid := "1rct00999h"
				if finalOnly && strings.Contains(r.URL.Path, "dvd_id=") {
					cid = "1rct00156h"
				}
				_, _ = w.Write([]byte(`{"content_id":"` + cid + `","dvd_id":null,"title_en":"Remaster"}`))
			}))
			defer server.Close()
			s := newR18TestScraper(server, true, "en")
			result, err := s.Search(context.Background(), "1rct00156h")
			require.Error(t, err)
			assert.Nil(t, result)
		})
	}
}

func TestRemasterDumpCandidateRejectsBaseCIDWithMatchingDisplay(t *testing.T) {
	dump := &stubDumpLookup{
		matches: []models.DumpMatch{{ContentID: "1rct00156", DVDID: "RCT-156"}},
	}
	transport := &candidateAPITransport{body: `{"content_id":"1rct00156","dvd_id":"RCT-156-HD","title_en":"Mislabeled base release"}`}
	s := newCandidateScraper(dump, transport)

	result, err := s.Search(context.Background(), "RCT-156H")
	require.Error(t, err)
	assert.Nil(t, result)
}

func TestRemasterDumpRejectsConflictingDisplay(t *testing.T) {
	dump := &stubDumpLookup{lookupMovieResult: &models.DumpMovie{ContentID: "1rct00999h", DVDID: "RCT-999-HD"}}
	s, _ := newScraperWithBlockedHTTP(t, dump)
	result, candidates := s.searchFromDump(context.Background(), "RCT-156H")
	assert.Nil(t, result)
	assert.Empty(t, candidates)
}

func TestExplicitRemasterIdentityGuardKeepsSearchHeuristic(t *testing.T) {
	const id = "dv100000ai"
	require.False(t, remasterid.IsRawCIDShape(id), "standalone search text keeps its display interpretation")
	raw := &models.ScraperResult{ContentID: id, ID: "DV-818-AI"}
	result, err := guardRemasterResultWithIdentity(id, raw, true)
	require.NoError(t, err)
	assert.Equal(t, "DV-818AI", result.ID)
	_, err = guardRemasterResult(id, &models.ScraperResult{ContentID: id, ID: "DV-818-AI"})
	require.Error(t, err, "display search must not gain the raw AI number exemption")
	_, err = guardRemasterResultWithIdentity(id, &models.ScraperResult{ContentID: "dv100001ai", ID: "DV-818-AI"}, true)
	require.Error(t, err, "explicit raw provenance binds the catalog slot")
}

// TestSearchV3_Disabled tests Search when disabled - R18dev doesn't check enabled in Search,
// so it will fail trying to make requests
func TestSearchV3_Disabled(t *testing.T) {
	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      resty.New(),
			Enabled:     false,
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: false},
		},
	}

	_, err := scraper.Search(context.Background(), "IPX-123")
	require.Error(t, err)
}
