package r18dev

import (
	"bytes"
	"context"
	"crypto/sha256"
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

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

var (
	testGlobalProxy        = &models.ProxyConfig{}
	testGlobalFlareSolverr = models.FlareSolverrConfig{}
	errHTTPBlocked         = errors.New("hermetic test: HTTP blocked")
)

func loadTestData(t *testing.T, filename string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", filename))
	require.NoError(t, err, "Failed to read test data file: %s", filename)
	return data
}

func createTestSettings(enabled bool) models.ScraperSettings {
	return models.ScraperSettings{Enabled: enabled, Language: "en"}
}

func jsonResp(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

type recordingTransport struct {
	hits int32
	err  error
}

func (r *recordingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	atomic.AddInt32(&r.hits, 1)
	if r.err != nil {
		return nil, r.err
	}
	return nil, errHTTPBlocked
}

func (r *recordingTransport) count() int { return int(atomic.LoadInt32(&r.hits)) }

type missRoundTripper struct{ server *httptest.Server }

func (rt *missRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	proxyReq := req.Clone(req.Context())
	proxyReq.URL.Scheme = "http"
	proxyReq.URL.Host = rt.server.Listener.Addr().String()
	proxyReq.Host = rt.server.Listener.Addr().String()
	return http.DefaultTransport.RoundTrip(proxyReq)
}

func newR18TestScraper(server *httptest.Server, enabled bool, language string) *scraper {
	client := resty.New()
	client.SetTransport(&missRoundTripper{server: server})
	client.SetTimeout(5 * time.Second)
	return &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client: client, Enabled: enabled, RateLimiter: ratelimit.NewLimiter(0),
			Settings: models.ScraperSettings{Enabled: enabled, Language: language},
		},
		language: language,
	}
}

func newScraperWithBlockedHTTP(t *testing.T, dump models.R18DevDumpLookup) (*scraper, *recordingTransport) {
	t.Helper()
	cfg := createTestSettings(true)
	cfg.RetryCount = 0
	s := newScraper(&cfg, testGlobalProxy, testGlobalFlareSolverr, dump)
	s.Client.SetRetryCount(0)
	rt := &recordingTransport{err: errHTTPBlocked}
	s.Client.SetTransport(rt)
	return s, rt
}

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

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func newRouteServer(t *testing.T, handle func(w http.ResponseWriter, r *http.Request)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(handle))
	t.Cleanup(srv.Close)
	return srv
}

func TestScraper_ParseFormatsAndFallbacks(t *testing.T) {
	cfg := createTestSettings(true)
	s := newScraper(&cfg, testGlobalProxy, testGlobalFlareSolverr, nil)

	t.Run("legacy format", func(t *testing.T) {
		var data r18Response
		require.NoError(t, json.Unmarshal(loadTestData(t, "legacy_format_response.json"), &data))
		stubR18MetadataRequests(t, s)
		res, err := s.parseResponse(context.Background(), &data, "https://r18.dev/test")
		require.NoError(t, err)
		assert.Equal(t, "ABW-001", res.ID)
		assert.Equal(t, "118abw00001", res.ContentID)
		assert.Equal(t, "Prestige", res.Maker)
		assert.Equal(t, "Absolutely Beautiful Women", res.Label)
		assert.Equal(t, "Legacy Series", res.Series)
		assert.Contains(t, res.CoverURL, "118abw00001pl2.jpg")
		assert.Contains(t, res.TrailerURL, "118abw00001_mhb_w.mp4")
		require.Len(t, res.Actresses, 1)
		assert.Equal(t, "Hanako", res.Actresses[0].FirstName)
		assert.Equal(t, "Tanaka", res.Actresses[0].LastName)
	})

	t.Run("invalid date", func(t *testing.T) {
		stubR18MetadataRequests(t, s)
		res, err := s.parseResponse(context.Background(), &r18Response{DVDID: "TEST-001", ContentID: "test00001", TitleJA: "Test", ReleaseDate: "invalid-date-format"}, "https://r18.dev/test")
		require.NoError(t, err)
		assert.Nil(t, res.ReleaseDate)
	})

	t.Run("japanese royd191", func(t *testing.T) {
		jaCfg := models.ScraperSettings{Enabled: true, Language: "ja"}
		js := newScraper(&jaCfg, testGlobalProxy, testGlobalFlareSolverr, nil)
		var data r18Response
		require.NoError(t, json.Unmarshal(loadTestData(t, "royd191_response.json"), &data))
		stubR18MetadataRequests(t, js)
		res, err := js.parseResponse(context.Background(), &data, "https://r18.dev/test")
		require.NoError(t, err)
		assert.Equal(t, "ja", res.Language)
		assert.Contains(t, res.Title, "兄嫁")
		assert.Equal(t, "ROYAL", res.Maker)
		assert.Contains(t, res.Label, "HHHグループ")
		assert.Contains(t, res.Series, "兄嫁")
		assert.Contains(t, res.Genres[0], "若妻")
		assert.Equal(t, "川尻", res.Director)
	})

	for _, tc := range []struct {
		name        string
		data        *r18Response
		expectCover bool
	}{
		{"top-level jacket", &r18Response{DVDID: "TEST-001", ContentID: "test00001", TitleJA: "Test", JacketFullURL: "https://example.com/jacket_full.jpg", JacketThumbURL: "https://example.com/jacket_thumb.jpg"}, true},
		{"nested large2", func() *r18Response {
			r := &r18Response{DVDID: "TEST-001", ContentID: "test00001", TitleJA: "Test"}
			r.Images.JacketImage.Large2 = "https://example.com/large2.jpg"
			return r
		}(), true},
		{"nested large", func() *r18Response {
			r := &r18Response{DVDID: "TEST-001", ContentID: "test00001", TitleJA: "Test"}
			r.Images.JacketImage.Large = "https://example.com/large.jpg"
			return r
		}(), true},
		{"no images", &r18Response{DVDID: "TEST-001", ContentID: "test00001", TitleJA: "Test"}, false},
	} {
		t.Run("image/"+tc.name, func(t *testing.T) {
			stubR18MetadataRequests(t, s)
			res, err := s.parseResponse(context.Background(), tc.data, "https://r18.dev/test")
			require.NoError(t, err)
			if tc.expectCover {
				assert.NotEmpty(t, res.CoverURL)
				assert.Equal(t, res.CoverURL, res.PosterURL)
			} else {
				assert.Empty(t, res.CoverURL)
				assert.Empty(t, res.PosterURL)
			}
		})
	}

	for _, tc := range []struct {
		name      string
		data      *r18Response
		expectURL bool
	}{
		{"top-level sample", &r18Response{DVDID: "TEST-001", ContentID: "test00001", TitleJA: "Test", SampleURL: "https://example.com/sample.mp4"}, true},
		{"nested high", func() *r18Response {
			r := &r18Response{DVDID: "TEST-001", ContentID: "test00001", TitleJA: "Test"}
			r.Sample.High, r.Sample.Low = "https://example.com/high.mp4", "https://example.com/low.mp4"
			return r
		}(), true},
		{"nested low", func() *r18Response {
			r := &r18Response{DVDID: "TEST-001", ContentID: "test00001", TitleJA: "Test"}
			r.Sample.Low = "https://example.com/low.mp4"
			return r
		}(), true},
		{"no trailer", &r18Response{DVDID: "TEST-001", ContentID: "test00001", TitleJA: "Test"}, false},
	} {
		t.Run("trailer/"+tc.name, func(t *testing.T) {
			stubR18MetadataRequests(t, s)
			res, err := s.parseResponse(context.Background(), tc.data, "https://r18.dev/test")
			require.NoError(t, err)
			assert.Equal(t, tc.expectURL, res.TrailerURL != "")
		})
	}
}

func TestSearch_Success(t *testing.T) {
	data := loadTestData(t, "ipx535_full_response.json")
	var poster bytes.Buffer
	require.NoError(t, png.Encode(&poster, image.NewRGBA(image.Rect(0, 0, 600, 800))))
	dvdURL := "https://r18.dev/videos/vod/movies/detail/-/dvd_id=ipx535/json"
	combinedURL := "https://r18.dev/videos/vod/movies/detail/-/combined=1ipx00535/json"
	posterURL := "https://awsimgsrc.dmm.com/dig/digital/video/ipx00535/ipx00535ps.jpg"
	responses := map[string][]byte{
		dvdURL: data, combinedURL: data, posterURL: poster.Bytes(),
		"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-1.jpg": poster.Bytes(),
		"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-2.jpg": poster.Bytes(),
	}
	var mu sync.Mutex
	calls := make(map[string]int)
	cfg := createTestSettings(true)
	s := newScraper(&cfg, testGlobalProxy, testGlobalFlareSolverr, nil)
	s.Client.SetTransport(roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		body, ok := responses[r.URL.String()]
		if !ok || (r.Method != http.MethodGet && !(r.Method == http.MethodHead && r.URL.Host == "pics.dmm.co.jp")) {
			return nil, fmt.Errorf("unexpected fixture request: %s %s", r.Method, r.URL)
		}
		calls[r.Method+" "+r.URL.String()]++
		ct := "application/json"
		if r.URL.Host != "r18.dev" {
			ct = "image/png"
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {ct}}, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
	}))
	s.Client.SetRetryCount(0)
	res, err := s.Search(context.Background(), "ipx-535")
	require.NoError(t, err)
	assert.Equal(t, "IPX-535", res.ID)
	assert.Equal(t, "1ipx00535", res.ContentID)
	assert.Equal(t, "Ultimate Soapland Story Vol.95", res.Title)
	assert.Equal(t, combinedURL, res.SourceURL)
	assert.Equal(t, posterURL, res.PosterURL)
	assert.False(t, res.ShouldCropPoster)
	assert.Len(t, res.Actresses, 1)
	assert.Len(t, res.ScreenshotURL, 2)
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, map[string]int{
		"GET " + dvdURL: 1, "GET " + combinedURL: 1, "GET " + posterURL: 1,
		"HEAD https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-1.jpg": 1,
		"GET https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-1.jpg":  1,
		"HEAD https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-2.jpg": 1,
		"GET https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-2.jpg":  1,
	}, calls)
}

func TestWaitForRateLimitAndHelpers(t *testing.T) {
	cfg := models.ScraperSettings{Enabled: true, Language: "en", RateLimit: 100}
	s := newScraper(&cfg, testGlobalProxy, testGlobalFlareSolverr, nil)
	_ = s.RateLimiter.Wait(context.Background())
	start := time.Now()
	_ = s.RateLimiter.Wait(context.Background())
	assert.GreaterOrEqual(t, time.Since(start).Milliseconds(), int64(90))

	assert.Contains(t, r18devdump.ContentIDPrefixLookup["san"], "h_796")
	assert.Equal(t, "SAN-457", contentIDToID("h_796san00457"))
	assert.ErrorContains(t, validateScraperSettings(&models.ScraperSettings{Enabled: true, Language: "fr"}), "language")
	assert.False(t, contentIDCoreMatch("ipx", "ipx535"))
	digits := strings.Repeat("9", 30)
	assert.True(t, contentIDCoreMatch("abc"+digits, "abc"+digits))
	assert.False(t, contentIDCoreMatch("abc"+digits, "abc"+strings.Repeat("8", 30)))

	srv := newRouteServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })
	_, _, ok := newR18TestScraper(srv, true, "en").ResolveDownloadProxyForHost("example.com")
	assert.False(t, ok)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := newR18TestScraper(srv, true, "en").Search(ctx, "CANCEL-001")
	require.Error(t, err)

	_, err = (&scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), RateLimiter: ratelimit.NewLimiter(0)}}).Search(context.Background(), "IPX-123")
	require.Error(t, err)

	rs := newR18TestScraper(newRouteServer(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "dvd_id=") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
	}), true, "en")
	cid, err := rs.resolveByContentIDVariations(context.Background(), "ZZZ-999")
	require.NoError(t, err)
	assert.Empty(t, cid)
}

func TestScrapeURLGuards(t *testing.T) {
	srv := newRouteServer(t, func(w http.ResponseWriter, _ *http.Request) { t.Fatal("unexpected request") })
	for _, tc := range []struct {
		name    string
		enabled bool
		url     string
		wantErr string
		kind    models.ScraperErrorKind
	}{
		{"disabled", false, "https://r18.dev/videos/vod/movies/detail/-/combined=ipx535/json", "disabled", ""},
		{"wrong host", true, "https://example.com/something", "", models.ScraperErrorKindNotFound},
		{"cannot extract id", true, "https://r18.dev/no-id-here", "extract ID", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := newR18TestScraper(srv, tc.enabled, "en").ScrapeURL(context.Background(), tc.url)
			require.Error(t, err)
			if tc.kind != "" {
				se, ok := models.AsScraperError(err)
				require.True(t, ok && se.Kind == tc.kind)
			} else {
				assert.Contains(t, err.Error(), tc.wantErr)
			}
		})
	}
}

func TestBatch6_ResolutionLoopsAbort(t *testing.T) {
	t.Run("dvd_id 403", func(t *testing.T) {
		var hits atomic.Int32
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Enabled: true, RateLimiter: ratelimit.NewLimiter(0), Client: resty.New().SetRetryCount(0).SetTransport(roundTripperFunc(func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			return jsonResp(r, http.StatusForbidden, "forbidden"), nil
		}))}}
		_, ok, err := (&r18ContentIDResolver{scraper: s}).resolveURLWithErr(context.Background(), "IPX-535")
		assert.False(t, ok)
		se, isSE := models.AsScraperError(err)
		require.True(t, isSE && se.StatusCode == http.StatusForbidden)
		assert.Equal(t, int32(1), hits.Load())
	})
	t.Run("dvd_id transport", func(t *testing.T) {
		var hits atomic.Int32
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Enabled: true, RateLimiter: ratelimit.NewLimiter(0), Client: resty.New().SetRetryCount(0).SetTransport(roundTripperFunc(func(*http.Request) (*http.Response, error) {
			hits.Add(1)
			return nil, errors.New("connection refused")
		}))}}
		_, ok, err := (&r18ContentIDResolver{scraper: s}).resolveURLWithErr(context.Background(), "IPX-535")
		assert.False(t, ok)
		require.ErrorContains(t, err, "connection refused")
		assert.Equal(t, int32(1), hits.Load())
	})
	t.Run("dvd_id cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Enabled: true, Client: resty.New(), RateLimiter: ratelimit.NewLimiter(0)}}
		_, ok, err := (&r18ContentIDResolver{scraper: s}).resolveURLWithErr(ctx, "IPX-535")
		assert.False(t, ok)
		require.ErrorIs(t, err, context.Canceled)
	})
	for _, mode := range []string{"500", "transport", "cancel"} {
		t.Run("variation/"+mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "cancel" {
				cancel()
			}
			var hits atomic.Int32
			s := &scraper{BaseScraper: scraperutil.BaseScraper{Enabled: true, RateLimiter: ratelimit.NewLimiter(0), Client: resty.New().SetRetryCount(0).SetTransport(roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				hits.Add(1)
				if mode == "transport" {
					return nil, errors.New("dial failed")
				}
				return jsonResp(r, http.StatusInternalServerError, "err"), nil
			}))}}
			_, err := s.resolveByContentIDVariations(ctx, "ABF-030")
			require.Error(t, err)
			switch mode {
			case "500":
				se, ok := models.AsScraperError(err)
				require.True(t, ok && se.StatusCode == http.StatusInternalServerError)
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
}

type batch6NetErr struct{}

func (batch6NetErr) Error() string   { return "net err" }
func (batch6NetErr) Timeout() bool   { return true }
func (batch6NetErr) Temporary() bool { return true }

func TestBatch6_IsAbortableCandidateErrAndMediaProxy(t *testing.T) {
	ctx := context.Background()
	assert.True(t, isAbortableCandidateErr(ctx, context.Canceled))
	assert.True(t, isAbortableCandidateErr(ctx, models.NewScraperStatusError("R18", http.StatusTooManyRequests, "429")))
	assert.True(t, isAbortableCandidateErr(ctx, models.NewScraperStatusError("R18.dev", http.StatusForbidden, "403")))
	assert.False(t, isAbortableCandidateErr(ctx, models.NewScraperNotFoundError("R18.dev", "not found")))
	assert.True(t, isAbortableCandidateErr(ctx, &url.Error{Op: "Get", URL: "https://r18.dev", Err: errors.New("boom")}))
	assert.True(t, isAbortableCandidateErr(ctx, &batch6NetErr{}))
	assert.False(t, isAbortableCandidateErr(ctx, errors.New("candidate mismatch")))

	reg := scraperutil.NewScraperRegistry()
	Register(reg)
	ctor, ok := reg.GetScraperConstructor("r18dev")
	require.True(t, ok)
	var dlHits atomic.Int32
	dlProxySrv := newRouteServer(t, func(w http.ResponseWriter, _ *http.Request) {
		dlHits.Add(1)
		w.WriteHeader(http.StatusNotFound)
	})
	globalProxy := &models.ProxyConfig{Enabled: true, DefaultProfile: "dl", Profiles: map[string]models.ProxyProfile{"dl": {URL: dlProxySrv.URL}}}
	sc, err := ctor(scraperutil.ScraperDeps{
		Settings:    models.ScraperSettings{Enabled: true, Proxy: &models.ProxyConfig{Enabled: false}},
		GlobalProxy: globalProxy, DownloadProxy: &models.ProxyConfig{Enabled: true, Profile: "dl"},
	})
	require.NoError(t, err)
	rs := sc.(*scraper)
	require.NotNil(t, rs.mediaClient)
	assert.Same(t, rs.mediaClient, rs.mediaHTTPClient())
	_, _ = rs.mediaHTTPClient().R().SetContext(ctx).Head("http://127.0.0.1:1/test.jpg")
	assert.Equal(t, int32(1), dlHits.Load())
	assert.NotNil(t, newScraper(&models.ScraperSettings{Enabled: true, Proxy: &models.ProxyConfig{Enabled: false}, DownloadProxy: &models.ProxyConfig{Enabled: true, Profile: "dl"}}, globalProxy, models.FlareSolverrConfig{}, nil).mediaClient)
}

func TestRateLimitAndRetryHardening(t *testing.T) {
	t.Run("caps retry-after cooldown and avoids poisoning on cancel", func(t *testing.T) {
		s := &scraper{BaseScraper: scraperutil.BaseScraper{RateLimiter: ratelimit.NewLimiter(0)}, maxRetries: 100, respectRetryAfter: true}
		assert.Equal(t, maxRateLimitWait, s.computeRateLimitWait(0, "3600"))
		assert.Equal(t, maxRateLimitWait, s.computeRateLimitWait(70, ""))
		assert.Equal(t, 2*time.Second, s.computeRateLimitWait(1, "1"))
		ctx, cancel := context.WithCancel(context.Background())
		s.Client = resty.New().SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			cancel()
			return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": {"3600"}}, Body: io.NopCloser(strings.NewReader("rate limited")), Request: req}, nil
		}))
		_, err := s.doRequestWithRetryCtx(ctx, "https://r18.dev/test")
		require.ErrorIs(t, err, context.Canceled)
		start := time.Now()
		require.NoError(t, s.RateLimiter.Wait(context.Background()))
		assert.Less(t, time.Since(start), 50*time.Millisecond)
	})

	for _, tc := range []struct {
		name string
		dump models.R18DevDumpLookup
		skip bool
	}{
		{"dvd_id loop", nil, false},
		{"content-id variation loop", nil, true},
		{"dump candidate loop", &stubDumpLookup{matches: []models.DumpMatch{{ContentID: "dasd00026"}, {ContentID: "dasd026"}}}, false},
	} {
		t.Run("aborts 429/"+tc.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := newRouteServer(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.skip && strings.Contains(r.URL.Path, "dvd_id=") {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				hits.Add(1)
				w.WriteHeader(http.StatusTooManyRequests)
			})
			s := &scraper{
				BaseScraper: scraperutil.BaseScraper{Enabled: true, Client: resty.New().SetTransport(&missRoundTripper{server: srv}), RateLimiter: ratelimit.NewLimiter(0)},
				maxRetries:  1, retryBackoffBase: time.Millisecond, dumpLookup: tc.dump,
			}
			_, err := s.Search(context.Background(), "DASD-026")
			require.Error(t, err)
			assert.Equal(t, int32(2), hits.Load())
		})
	}

	t.Run("shared cooldown blocks concurrent workers", func(t *testing.T) {
		var hits atomic.Int32
		first429 := make(chan struct{})
		var once sync.Once
		srv := newRouteServer(t, func(w http.ResponseWriter, _ *http.Request) {
			if hits.Add(1) == 1 {
				once.Do(func() { close(first429) })
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			writeJSON(w, http.StatusOK, `{"dvd_id":"TEST-001"}`)
		})
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New().SetTransport(&missRoundTripper{server: srv}), RateLimiter: ratelimit.NewLimiter(0)}, maxRetries: 2, retryBackoffBase: 60 * time.Millisecond}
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
		elapsed := time.Since(t2Start)
		require.NoError(t, err2)
		assert.Equal(t, http.StatusOK, resp2.StatusCode())
		wg.Wait()
		assert.GreaterOrEqual(t, elapsed, 35*time.Millisecond)
		assert.Equal(t, int32(3), hits.Load())
	})

	t.Run("resolve poster stops on cancelled context and rejects unsplitable", func(t *testing.T) {
		var hits atomic.Int32
		srv := newRouteServer(t, func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); w.WriteHeader(http.StatusNotFound) })
		client := resty.New().SetTransport(&missRoundTripper{server: srv})
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: client, RateLimiter: ratelimit.NewLimiter(0)}}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		assert.Empty(t, s.resolveAwsimgsrcPoster(ctx, "aajb00001", client.GetClient()))
		assert.Equal(t, int32(0), hits.Load())
		assert.Empty(t, s.resolveAwsimgsrcPoster(context.Background(), "no-digits-here", &http.Client{}))
		assert.Empty(t, s.resolveAwsimgsrcPoster(context.Background(), "abc99999999999999999999", &http.Client{}))
		assert.Empty(t, s.resolveAwsimgsrcPoster(context.Background(), "lulu99999999999999999999", &http.Client{}))
		assert.Empty(t, s.resolveAwsimgsrcPoster(context.Background(), "zzqq00999", &http.Client{Transport: &recordingTransport{err: errHTTPBlocked}}))
	})
}

type retryResponseBody struct {
	*strings.Reader
	consumed chan struct{}
	once     sync.Once
}

func (b *retryResponseBody) Close() error { b.once.Do(func() { close(b.consumed) }); return nil }

func TestOfflineRetryBackoffAndMediaBoundaries(t *testing.T) {
	t.Run("backoff honors cancellation", func(t *testing.T) {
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
			maxRetries: 1, respectRetryAfter: true,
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
			resp, err := s.doRequestWithRetryCtx(ctx, "https://r18.dev/fixture")
			done <- outcome{resp, err}
		}()
		select {
		case <-consumed:
		case <-time.After(5 * time.Second):
			t.Fatal("rate-limit response was not consumed")
		}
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
		require.Equal(t, context.Canceled, got.err)
		require.Equal(t, 1, calls)
	})

	for _, direct := range []bool{true, false} {
		t.Run(fmt.Sprintf("preview/%v", direct), func(t *testing.T) {
			body := strings.Repeat("x", 200) + "private-tail-not-in-preview"
			s := &scraper{BaseScraper: scraperutil.BaseScraper{
				Enabled: true, RateLimiter: ratelimit.NewLimiter(0),
				Client: resty.New().SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(body))}, nil
				})),
			}}
			var res *models.ScraperResult
			var err error
			if direct {
				res, err = s.ScrapeURL(context.Background(), "https://r18.dev/videos/vod/movies/detail/-/combined=abc00123/json")
			} else {
				res, err = s.fetchAndParseCombined(context.Background(), "https://r18.dev/fixture", "ABC-123")
			}
			require.Nil(t, res)
			require.ErrorContains(t, err, strings.Repeat("x", 200))
			require.NotContains(t, err.Error(), "private-tail-not-in-preview")
		})
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	resp, err := (&scraper{BaseScraper: scraperutil.BaseScraper{RateLimiter: ratelimit.NewLimiter(time.Hour)}}).doRequestWithRetryCtx(ctx, "https://r18.dev/")
	require.Nil(t, resp)
	require.ErrorIs(t, err, context.Canceled)

	t.Run("poster fallback and screenshot discovery", func(t *testing.T) {
		var img bytes.Buffer
		require.NoError(t, png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 600, 800))))
		placeholderBody := []byte("custom placeholder")
		hash := fmt.Sprintf("%x", sha256.Sum256(placeholderBody))
		calls := map[string]int{}
		s := &scraper{BaseScraper: scraperutil.BaseScraper{
			Settings: models.ScraperSettings{ExtraPlaceholderHashes: []string{hash}},
			Client: resty.New().SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				key := req.Method + " " + req.URL.String()
				calls[key]++
				status, body := http.StatusNotFound, []byte(nil)
				switch key {
				case "GET https://awsimgsrc.dmm.com/dig/digital/video/zzqq001/zzqq001ps.jpg", "HEAD https://pics.dmm.co.jp/digital/video/zzqq001/zzqq001jp-2.jpg":
				case "GET https://awsimgsrc.dmm.com/dig/mono/movie/zzqq001/zzqq001ps.jpg":
					status, body = http.StatusOK, img.Bytes()
				case "GET https://pics.dmm.co.jp/digital/video/zzqq001/zzqq001jp-99.jpg":
					status, body = http.StatusOK, placeholderBody
				case "HEAD https://pics.dmm.co.jp/digital/video/zzqq001/zzqq001jp-99.jpg", "HEAD https://pics.dmm.co.jp/digital/video/zzqq001/zzqq001jp-1.jpg":
					status = http.StatusOK
				default:
					t.Errorf("unexpected offline media request: %s", key)
				}
				return &http.Response{StatusCode: status, Header: make(http.Header), Request: req, Body: io.NopCloser(bytes.NewReader(body))}, nil
			})),
		}}
		data := &r18Response{ContentID: "zzqq001", JacketFullURL: "https://pics.dmm.co.jp/digital/video/zzqq001/zzqq001pl.jpg"}
		data.Images.SampleImages = []string{"https://pics.dmm.co.jp/digital/video/zzqq001/zzqq001jp-99.jpg"}
		res := &models.ScraperResult{ID: "ZZQQ-001"}
		resolveMediaURLs(context.Background(), s, data, res)
		require.Equal(t, "https://awsimgsrc.dmm.com/dig/mono/movie/zzqq001/zzqq001ps.jpg", res.PosterURL)
		require.False(t, res.ShouldCropPoster)
		require.Equal(t, []string{"https://pics.dmm.co.jp/digital/video/zzqq001/zzqq001jp-1.jpg"}, res.ScreenshotURL)
		require.Equal(t, map[string]int{
			"GET https://awsimgsrc.dmm.com/dig/digital/video/zzqq001/zzqq001ps.jpg": 1,
			"GET https://awsimgsrc.dmm.com/dig/mono/movie/zzqq001/zzqq001ps.jpg":    1,
			"GET https://pics.dmm.co.jp/digital/video/zzqq001/zzqq001jp-99.jpg":     1,
			"HEAD https://pics.dmm.co.jp/digital/video/zzqq001/zzqq001jp-99.jpg":    1,
			"HEAD https://pics.dmm.co.jp/digital/video/zzqq001/zzqq001jp-1.jpg":     1,
			"HEAD https://pics.dmm.co.jp/digital/video/zzqq001/zzqq001jp-2.jpg":     1,
		}, calls)
	})

	t.Run("config clone and retry recovery", func(t *testing.T) {
		settings := models.ScraperSettings{Enabled: true, ExtraPlaceholderHashes: []string{"original"}, Proxy: &models.ProxyConfig{Enabled: true, Profile: "fixture", Profiles: map[string]models.ProxyProfile{"fixture": {URL: "http://127.0.0.1:1"}}}}
		s := newScraper(&settings, nil, models.FlareSolverrConfig{}, nil)
		clone := s.Config()
		clone.ExtraPlaceholderHashes[0] = "changed"
		clone.Proxy.Profiles["fixture"] = models.ProxyProfile{URL: "http://127.0.0.1:2"}
		require.Equal(t, "original", s.Config().ExtraPlaceholderHashes[0])
		require.Equal(t, "http://127.0.0.1:1", s.Config().Proxy.Profiles["fixture"].URL)
		attempts := 0
		s.Client = resty.New().SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			attempts++
			status := http.StatusOK
			if attempts == 1 {
				status = http.StatusTooManyRequests
			}
			return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"text/html"}}, Request: req, Body: io.NopCloser(strings.NewReader("<html>Not found</html>"))}, nil
		}))
		s.maxRetries = 1
		res, err := s.fetchAndParseCombined(context.Background(), "https://r18.dev/fixture", "ABC-123")
		require.Nil(t, res)
		require.ErrorContains(t, err, "returned HTML")
		require.Equal(t, 2, attempts)
	})
}

func TestABF030AndPrefixResolution(t *testing.T) {
	require.Equal(t, []string{"118", "436"}, r18devdump.ContentIDPrefixLookup["abf"][:2])
	_, hasZZQQ := r18devdump.ContentIDPrefixLookup["zzqq"]
	require.False(t, hasZZQQ)

	t.Run("prefers canonical prefix over mislabeled dvd_id", func(t *testing.T) {
		var hits []string
		srv := newRouteServer(t, func(w http.ResponseWriter, r *http.Request) {
			p := r.URL.Path
			switch {
			case strings.Contains(p, "dvd_id=abf030"):
				writeJSON(w, 200, `{"content_id":"436abf00030","dvd_id":null,"title":"How Slow Can you Blow?"}`)
			case strings.Contains(p, "combined=118abf00030"):
				hits = append(hits, "118abf00030")
				w.WriteHeader(404)
			case strings.Contains(p, "combined=118abf030"):
				hits = append(hits, "118abf030")
				writeJSON(w, 200, `{"dvd_id":"ABF-030","content_id":"118abf030","title_en":"Naked Housekeeper Staff07","title_ja":"全裸家政婦 Staff07","release_date":"2023-10-06","runtime_mins":120,"maker_name_en":"Prestige","actresses":[],"categories":[]}`)
			case strings.Contains(p, "combined=436abf00030"):
				hits = append(hits, "436abf00030")
				writeJSON(w, 200, `{"dvd_id":"ABF-030","content_id":"436abf00030","title":"How Slow Can you Blow?","release_date":"2012-01-20","runtime_mins":154,"maker_name_en":"Eiten","actresses":[],"categories":[]}`)
			default:
				w.WriteHeader(404)
			}
		})
		res, err := newR18TestScraper(srv, true, "en").Search(context.Background(), "ABF-030")
		require.NoError(t, err)
		assert.Equal(t, "ABF-030", res.ID)
		assert.Equal(t, "118abf030", res.ContentID)
		assert.Equal(t, "Naked Housekeeper Staff07", res.Title)
		assert.Equal(t, "Prestige", res.Maker)
		assert.NotContains(t, hits, "436abf00030")
	})

	t.Run("fuzzy dvd fallback when variations fail", func(t *testing.T) {
		srv := newRouteServer(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.Contains(r.URL.Path, "dvd_id=zzqq042"):
				writeJSON(w, 200, `{"content_id":"7zzqq00042","dvd_id":null}`)
			case strings.Contains(r.URL.Path, "combined=7zzqq00042"):
				writeJSON(w, 200, `{"dvd_id":"ZZQQ-042","content_id":"7zzqq00042","title_en":"Fuzzy Fallback Movie","release_date":"2020-03-15","runtime_mins":90,"actresses":[],"categories":[]}`)
			default:
				w.WriteHeader(404)
			}
		})
		res, err := newR18TestScraper(srv, true, "en").Search(context.Background(), "ZZQQ-042")
		require.NoError(t, err)
		assert.Equal(t, "ZZQQ-042", res.ID)
		assert.Equal(t, "7zzqq00042", res.ContentID)
	})

	for _, tc := range []struct {
		name, body030, wantCID, ct00030 string
		wantHit                         bool
	}{
		{"mismatch skipped", `{"dvd_id":"XYZ-030","content_id":"118xyz00030","title_en":"Wrong Movie"}`, "436abf030", "", true},
		{"invalid json and empty skipped", `{"dvd_id":"","content_id":""}`, "436abf030", "", false},
		{"html 200 skipped", `{"dvd_id":"ABF-030","content_id":"118abf030","title_en":"HTML Skip Test","release_date":"2023-10-06","runtime_mins":120,"maker_name_en":"Prestige","actresses":[],"categories":[]}`, "118abf030", "text/html; charset=utf-8", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hit bool
			srv := newRouteServer(t, func(w http.ResponseWriter, r *http.Request) {
				p := r.URL.Path
				switch {
				case strings.Contains(p, "dvd_id=abf030"):
					writeJSON(w, 200, `{"content_id":"436abf00030","dvd_id":null}`)
				case strings.Contains(p, "combined=118abf00030"):
					if tc.ct00030 != "" {
						hit = true
						w.Header().Set("Content-Type", tc.ct00030)
						_, _ = w.Write([]byte(`<html><body>Not JSON</body></html>`))
					} else if tc.name == "invalid json and empty skipped" {
						writeJSON(w, 200, `{not valid json`)
					} else {
						w.WriteHeader(404)
					}
				case strings.Contains(p, "combined=118abf030"):
					if tc.name == "mismatch skipped" {
						hit = true
					}
					writeJSON(w, 200, tc.body030)
				case strings.Contains(p, "combined=436abf030"):
					writeJSON(w, 200, `{"dvd_id":"ABF-030","content_id":"436abf030","title_en":"Real ABF-030","release_date":"2023-10-06","runtime_mins":120,"maker_name_en":"Prestige","actresses":[],"categories":[]}`)
				default:
					w.WriteHeader(404)
				}
			})
			res, err := newR18TestScraper(srv, true, "en").Search(context.Background(), "ABF-030")
			require.NoError(t, err)
			assert.Equal(t, "ABF-030", res.ID)
			assert.Equal(t, tc.wantCID, res.ContentID)
			if tc.wantHit {
				assert.True(t, hit)
			}
		})
	}

	t.Run("exact dvd_id skips variation probes", func(t *testing.T) {
		var combined []string
		srv := newRouteServer(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "combined=") {
				combined = append(combined, r.URL.Path)
			}
			switch {
			case strings.Contains(r.URL.Path, "dvd_id=ipx535"):
				writeJSON(w, 200, `{"content_id":"1ipx00535","dvd_id":"IPX-535"}`)
			case strings.Contains(r.URL.Path, "combined=1ipx00535"):
				writeJSON(w, 200, `{"dvd_id":"IPX-535","content_id":"1ipx00535","title_en":"Exact Match Movie","release_date":"2020-08-13","runtime_mins":120,"maker_name_en":"Test Maker","actresses":[],"categories":[]}`)
			default:
				w.WriteHeader(404)
			}
		})
		res, err := newR18TestScraper(srv, true, "en").Search(context.Background(), "IPX-535")
		require.NoError(t, err)
		assert.Equal(t, "1ipx00535", res.ContentID)
		require.Len(t, combined, 1)
		assert.Contains(t, combined[0], "combined=1ipx00535")
	})

	t.Run("cancelled context stops probes and fallback", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var combined []string
		srv := newRouteServer(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "dvd_id=abf030") {
				cancel()
				writeJSON(w, 200, `{"content_id":"436abf00030","dvd_id":null}`)
				return
			}
			if strings.Contains(r.URL.Path, "combined=") {
				combined = append(combined, r.URL.Path)
			}
			w.WriteHeader(404)
		})
		_, err := newR18TestScraper(srv, true, "en").Search(ctx, "ABF-030")
		require.ErrorIs(t, err, context.Canceled)
		assert.Empty(t, combined)

		ctx2, cancel2 := context.WithCancel(context.Background())
		defer cancel2()
		srv2 := newRouteServer(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "dvd_id=abf030") {
				cancel2()
				writeJSON(w, 200, `{"content_id":"436abf00030","dvd_id":null}`)
				return
			}
			w.WriteHeader(404)
		})
		u, ok := (&r18ContentIDResolver{scraper: newR18TestScraper(srv2, true, "en")}).ResolveURL(ctx2, "ABF-030")
		assert.False(t, ok)
		assert.Empty(t, u)

		pre, preCancel := context.WithCancel(context.Background())
		preCancel()
		u, ok = (&r18ContentIDResolver{scraper: newR18TestScraper(newRouteServer(t, func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected request") }), true, "en")}).ResolveURL(pre, "ABF-030")
		assert.False(t, ok)
		assert.Empty(t, u)
	})

	t.Run("variationCoreMatches", func(t *testing.T) {
		for _, tc := range []struct {
			body, query string
			want        bool
		}{
			{`{"dvd_id":"ABF-030","content_id":"118abf030"}`, "abf030", true},
			{`{"dvd_id":null,"content_id":"436abf00030"}`, "abf030", true},
			{`{"dvd_id":"XYZ-030","content_id":"118xyz00030"}`, "abf030", false},
			{`{"dvd_id":"ABF-999","content_id":"118abf00999"}`, "abf030", false},
			{`{not json`, "abf030", false},
			{`{"dvd_id":"","content_id":""}`, "abf030", false},
			{`{"dvd_id":"XYZ-030","content_id":"436abf00030"}`, "abf030", true},
		} {
			assert.Equal(t, tc.want, variationCoreMatches([]byte(tc.body), tc.query), tc.body)
		}
	})

	t.Run("t28123hd skips conflicting early variation", func(t *testing.T) {
		srv := newRouteServer(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.Contains(r.URL.Path, "dvd_id=t28123hd"):
				writeJSON(w, 200, `{"content_id":"t28123h","dvd_id":"T28-123-HD","title":"Conflicting T28 row"}`)
			case strings.Contains(r.URL.Path, "dvd_id=t-28123-hd"):
				writeJSON(w, 200, `{"content_id":"t28123h","dvd_id":"T-28123-HD","title":"Consistent row"}`)
			case strings.Contains(r.URL.Path, "combined=t28123h"):
				writeJSON(w, 200, `{"content_id":"t28123h","dvd_id":"T-28123-HD","title_en":"Consistent T series release","release_date":"2024-01-01","runtime_mins":120,"actresses":[],"categories":[]}`)
			default:
				w.WriteHeader(404)
			}
		})
		res, err := newR18TestScraper(srv, true, "en").Search(context.Background(), "T-28123-HD")
		require.NoError(t, err)
		assert.Equal(t, "t28123h", res.ContentID)
	})
}

func TestRemasterHelpersAndGuards(t *testing.T) {
	assert.False(t, cidCarriesMarker("dv00899ai", ""))
	assert.False(t, cidCarriesMarker("", "h"))
	assert.Nil(t, remasterDisplaySpellings("RCT-156"))
	assert.False(t, markerVariationAccept([]byte("not json"), "RCT-156H", "h", "rct"))
	assert.False(t, responseContentIDMatchesVariation([]byte("not json"), "1rct00156h"))
	assert.True(t, responseContentIDMatchesVariation([]byte(`{"content_id":"1rct00156h"}`), "1rct00156h"))
	assert.False(t, responseContentIDMatchesVariation([]byte(`{"content_id":"1rct00157h"}`), "1rct00156h"))
	assert.False(t, markerVariationAccept([]byte(`{"content_id":"1rct00156","dvd_id":"RCT-156-HD"}`), "RCT-156H", "h", "rct"))
	assert.False(t, markerVariationAccept([]byte(`{"content_id":"dv00899ai","dvd_id":null}`), "DV-818AI", "ai", "dv"))
	assert.False(t, markerVariationAccept([]byte(`{"content_id":"1rct00156","dvd_id":"RCT-156"}`), "RCT-156H", "h", "rct"))
	assert.False(t, markerVariationAccept([]byte(`{"content_id":"dv00899h","dvd_id":null}`), "RCT-156H", "h", "rct"))
	assert.False(t, markerVariationAccept([]byte(`{"content_id":"1ipx00535h","dvd_id":null}`), "IPX-535Z-HD", "h", "ipx"))
	assert.False(t, markerVariationAccept([]byte(`{"content_id":"1ipx00535zh","dvd_id":null}`), "IPX-535-HD", "h", "ipx"))
	assert.True(t, markerVariationAccept([]byte(`{"content_id":"1ipx00535zh","dvd_id":null}`), "IPX-535Z-HD", "h", "ipx"))
	assert.True(t, cidMatchesMarker("1rct00156h", "h", "rct"))
	assert.False(t, cidMatchesMarker("1dv00899h", "h", "rct"))

	for _, tc := range []struct {
		query, cid, id, wantID string
		wantErr                bool
	}{
		{"RCT-156H", "dv00899h", "DV-899H", "", true},
		{"ABC-123H", "118abc00123h", "ABC-123H", "ABC-123H", false},
		{"dv00899ai", "dv00899ai", "DV-899AI", "DV-899AI", false},
		{"dv00899ai", "dv00899ai", "DV-818-AI", "DV-818AI", false},
		{"RCT-00156-HD", "1rct00156h", "RCT-156-HD", "RCT-156H", false},
		{"1ipx00535zh", "1ipx00535zh", "IPX-535-HD", "", false},
		{"dv00899ai", "dv00899ai", "DV-899H", "", false},
		{"dv00899ai", "dv00899ai", "unparseable", "", false},
		{"ABC-123H", "118abc00123", "ABC-123", "", true},
	} {
		got, err := guardRemasterResult(tc.query, &models.ScraperResult{ContentID: tc.cid, ID: tc.id})
		if tc.wantErr {
			assert.Error(t, err, tc.query)
			assert.Nil(t, got)
		} else {
			require.NoError(t, err, tc.query)
			assert.Equal(t, tc.wantID, got.ID, tc.query)
		}
	}

	const hugeNumber = "99999999999999999999999"
	for _, tc := range []struct {
		cid, dvd, want string
	}{
		{"dv00899ai", "", ""},
		{"1abc00123h", "", "ABC-123H"},
		{"h_003abc00123hd", "", "ABC-123H"},
		{"1ipx00535zh", "", "IPX-535ZH"},
		{"9t2800123h", "", "T28-123H"},
		{"1abc" + hugeNumber + "h", "", "ABC-" + hugeNumber + "H"},
		{"118abw00013", "", "ABW-013"},
		{"dv00899ai", "DV-818AI", "DV-818AI"},
	} {
		assert.Equal(t, tc.want, resolveIDs(&r18Response{ContentID: tc.cid, DVDID: tc.dvd}), tc.cid)
	}

	for _, tc := range []struct {
		cid, query, marker, series string
		want                       bool
	}{
		{"1rct00156h", "RCT-156H", "h", "rct", true},
		{"1rct156h", "RCT-156H", "h", "rct", true},
		{"1rct00156h", "RCT-00156-HD", "h", "rct", true},
		{"1rct00156h", "1rct00156h", "h", "rct", true},
		{"t28123h", "T-28123-HD", "h", "t", true},
		{"9t2800123h", "T28-123-HD", "h", "t28", true},
		{"1rct00157h", "RCT-156H", "h", "rct", false},
		{"1rct00156", "RCT-156H", "h", "rct", false},
		{"dv00899h", "RCT-156H", "h", "rct", false},
		{"1abc0012xh", "ABC-012H", "h", "abc", false},
		{"1rct00156h", "nonsense", "h", "rct", false},
		{"dv00999ai", "DV-818AI", "ai", "dv", false},
		{"dv00899ai", "DV-818AI", "ai", "dv", false},
		{"dv00899ai", "dv00899ai", "ai", "dv", true},
		{"dv00899h", "DV-818AI", "ai", "dv", false},
	} {
		assert.Equal(t, tc.want, cidMatchesRemasterFuzzyQuery(tc.cid, tc.query, tc.marker, tc.series), tc.cid+"/"+tc.query)
	}

	for _, tc := range []struct{ cid, dvd string }{
		{"1abc123457h", "ABC-123457-HD"}, {"1abc123456h", "ABC-123457-HD"}, {"1abc123456ai", "ABC-123456-AI"}, {"1abc123456zh", "ABC-123456-Z-HD"},
	} {
		cfg := createTestSettings(true)
		cfg.RetryCount = 0
		s := newScraper(&cfg, testGlobalProxy, testGlobalFlareSolverr, nil)
		s.Client.SetRetryCount(0)
		s.Client.SetTransport(&byURLTransport{responder: func(_ int, path string) (int, string) {
			if strings.Contains(path, "combined=1abc123456h/json") {
				return 200, fmt.Sprintf(`{"content_id":%q,"dvd_id":%q,"title_en":"Wrong identity"}`, tc.cid, tc.dvd)
			}
			return 404, ""
		}})
		res, err := s.Search(context.Background(), "ABC123456HD")
		require.Error(t, err)
		assert.Nil(t, res)
	}

	for _, finalOnly := range []bool{false, true} {
		srv := newRouteServer(t, func(w http.ResponseWriter, r *http.Request) {
			cid := "1rct00999h"
			if finalOnly && strings.Contains(r.URL.Path, "dvd_id=") {
				cid = "1rct00156h"
			}
			writeJSON(w, 200, `{"content_id":"`+cid+`","dvd_id":null,"title_en":"Remaster"}`)
		})
		res, err := newR18TestScraper(srv, true, "en").Search(context.Background(), "1rct00156h")
		require.Error(t, err)
		assert.Nil(t, res)
	}

	const id = "dv100000ai"
	require.False(t, remasterid.IsRawCIDShape(id))
	res, err := guardRemasterResultWithIdentity(id, &models.ScraperResult{ContentID: id, ID: "DV-818-AI"}, true)
	require.NoError(t, err)
	assert.Equal(t, "DV-818AI", res.ID)
	_, err = guardRemasterResult(id, &models.ScraperResult{ContentID: id, ID: "DV-818-AI"})
	require.Error(t, err)
	_, err = guardRemasterResultWithIdentity(id, &models.ScraperResult{ContentID: "dv100001ai", ID: "DV-818-AI"}, true)
	require.Error(t, err)
}

func Benchmark_ErrorHandling(b *testing.B) {
	settings := models.ScraperSettings{Enabled: true}
	s := newScraper(&settings, nil, models.FlareSolverrConfig{}, nil)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = s.GetURL(context.Background(), fmt.Sprintf("TEST-%d", i))
	}
}
