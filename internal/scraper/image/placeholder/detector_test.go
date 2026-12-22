package placeholder

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type countingBody struct {
	io.Reader
	closes int
}

func (b *countingBody) Close() error { b.closes++; return nil }

func TestConfigFromSettings(t *testing.T) {
	testHash := "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef"
	defaults := []string{"aaa1111111111111111111111111111111111111111111111111111111111111"}
	for _, tc := range []struct {
		name          string
		settings      *models.ScraperSettings
		wantThreshold int64
		wantHashes    []string
	}{
		{"nil settings", nil, defaultThresholdKB * 1024, defaults},
		{"empty settings", &models.ScraperSettings{}, defaultThresholdKB * 1024, defaults},
		{"user threshold", &models.ScraperSettings{PlaceholderThresholdKB: 20}, 20 * 1024, defaults},
		{"extra hashes merged", &models.ScraperSettings{ExtraPlaceholderHashes: []string{testHash}}, defaultThresholdKB * 1024, []string{defaults[0], testHash}},
		{"zero threshold uses default", &models.ScraperSettings{PlaceholderThresholdKB: 0}, defaultThresholdKB * 1024, defaults},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := ConfigFromSettings(tc.settings, defaults)
			assert.True(t, cfg.Enabled)
			assert.Equal(t, tc.wantThreshold, cfg.Threshold)
			assert.ElementsMatch(t, tc.wantHashes, cfg.Hashes)
		})
	}
}

func TestIsPlaceholder(t *testing.T) {
	phImg := make([]byte, 100)
	nonPhImg := make([]byte, 500)
	for i := range phImg {
		phImg[i] = byte(i)
	}
	for i := range nonPhImg {
		nonPhImg[i] = byte(255 - i)
	}
	sum := sha256.Sum256(phImg)
	phHash := hex.EncodeToString(sum[:])

	for _, tc := range []struct {
		name, contentLen, errContains string
		status                        int
		body                          []byte
		hashes                        []string
		delay                         time.Duration
		want, noGet                   bool
	}{
		{"hash match", "100", "", 200, phImg, []string{phHash}, 0, true, false},
		{"size threshold hash mismatch", "500", "", 200, nonPhImg, []string{phHash}, 0, false, false},
		{"large file bypass", "15360", "", 200, nil, nil, 0, false, true},
		{"404 returns false", "", "", 404, nil, nil, 0, false, false},
		{"missing content-length downloads", "", "", 200, phImg, []string{phHash}, 0, true, false},
		{"empty hashes returns false", "100", "", 200, phImg, nil, 0, false, false},
		{"timeout returns error", "", "context deadline exceeded", 200, phImg, nil, 200 * time.Millisecond, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.delay > 0 {
					time.Sleep(tc.delay)
				}
				if tc.status == http.StatusNotFound {
					w.WriteHeader(tc.status)
					return
				}
				if r.Method == http.MethodHead {
					if tc.contentLen != "" {
						w.Header().Set("Content-Length", tc.contentLen)
					}
					return
				}
				if tc.noGet {
					t.Error("should not download large file")
					return
				}
				_, _ = w.Write(tc.body)
			}))
			defer srv.Close()
			ctx := context.Background()
			if tc.errContains != "" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 50*time.Millisecond)
				defer cancel()
			}
			got, err := isPlaceholder(ctx, resty.New(), srv.URL, Config{Enabled: true, Threshold: 10 * 1024, Hashes: tc.hashes})
			if tc.errContains != "" {
				require.ErrorContains(t, err, tc.errContains)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestFilterURLsSkipAndGzip(t *testing.T) {
	assert.False(t, ShouldSkipFilter(nil))
	assert.False(t, ShouldSkipFilter(context.Background()))
	skipCtx := WithSkipFilter(context.Background())
	assert.True(t, ShouldSkipFilter(skipCtx))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected %s %s", r.Method, r.URL.String())
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	urls := []string{srv.URL + "/1.jpg", srv.URL + "/2.jpg"}
	got, removed := FilterURLs(skipCtx, resty.New(), urls, Config{Enabled: true, Threshold: 10 * 1024, Hashes: []string{"deadbeef"}})
	assert.Equal(t, urls, got)
	assert.Zero(t, removed)

	raw := []byte("placeholder-image-bytes")
	sum := sha256.Sum256(raw)
	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	_, err := gz.Write(raw)
	require.NoError(t, err)
	require.NoError(t, gz.Close())
	gzBytes := gzBuf.Bytes()
	gzSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		assert.Equal(t, "gzip", r.Header.Get("Accept-Encoding"))
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(gzBytes)
	}))
	defer gzSrv.Close()
	c := resty.New().SetHeader("Accept-Encoding", "gzip")
	ok, err := isPlaceholder(context.Background(), c, gzSrv.URL+"/img.jpg", Config{Enabled: true, Threshold: 1024, Hashes: []string{hex.EncodeToString(sum[:])}})
	require.NoError(t, err)
	assert.True(t, ok)
}

func TestPlaceholderTransportAndNetworkFailures(t *testing.T) {
	t.Run("GET transport failure preserves candidates", func(t *testing.T) {
		const base, phBody, okBody = "https://images.example", "owned placeholder fixture", "owned ordinary image fixture"
		downloadErr := errors.New("fixture download transport unavailable")
		sum := sha256.Sum256([]byte(phBody))
		cfg := Config{Enabled: true, Threshold: 1024, Hashes: []string{hex.EncodeToString(sum[:])}}
		urls := []string{base + "/unavailable.jpg", base + "/placeholder.jpg", base + "/ordinary.jpg"}
		var mu sync.Mutex
		var calls []string
		var bodies []*countingBody
		client := resty.New().SetRetryCount(0).SetHeader("X-Fixture", "preserved").SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			calls = append(calls, r.Method+" "+r.URL.String())
			mu.Unlock()
			require.Equal(t, "preserved", r.Header.Get("X-Fixture"))
			if r.Method == http.MethodHead {
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: http.NoBody, Request: r}, nil
			}
			if r.URL.Path == "/unavailable.jpg" {
				return nil, downloadErr
			}
			content := okBody
			if r.URL.Path == "/placeholder.jpg" {
				content = phBody
			}
			b := &countingBody{Reader: strings.NewReader(content)}
			mu.Lock()
			bodies = append(bodies, b)
			mu.Unlock()
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: b, Request: r}, nil
		}))
		found, err := isPlaceholder(context.Background(), client, urls[0], cfg)
		require.False(t, found)
		require.ErrorIs(t, err, downloadErr)
		require.ErrorContains(t, err, "download failed")
		require.Equal(t, []string{"HEAD " + urls[0], "GET " + urls[0]}, calls)
		calls = nil
		kept, count := FilterURLs(context.Background(), client, urls, cfg)
		require.Equal(t, []string{urls[0], urls[2]}, kept)
		require.Equal(t, 1, count)
		require.Len(t, bodies, 2)
		for _, b := range bodies {
			require.Equal(t, 1, b.closes)
		}
	})

	for _, tc := range []struct {
		name, wantErr         string
		head, get, wantStatus int
		truncated             bool
	}{
		{"HEAD blocked", "HEAD request failed", 403, 0, 403, false},
		{"download unavailable", "download failed", 200, 503, 503, false},
		{"download disappeared", "", 200, 404, 0, false},
		{"truncated download", "unexpected EOF", 200, 200, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var methods []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				methods = append(methods, r.Method)
				mu.Unlock()
				if r.Header.Get("X-Fixture") != "preserved" {
					http.Error(w, "missing header", http.StatusBadRequest)
					return
				}
				if r.Method == http.MethodHead {
					w.WriteHeader(tc.head)
					return
				}
				if tc.truncated {
					w.Header().Set("Content-Length", "100")
				}
				w.WriteHeader(tc.get)
				_, _ = fmt.Fprint(w, "short")
			}))
			defer srv.Close()
			client := resty.New().SetTimeout(2*time.Second).SetHeader("X-Fixture", "preserved")
			cfg := Config{Enabled: true, Threshold: 1024}
			ph, err := isPlaceholder(context.Background(), client, srv.URL, cfg)
			require.False(t, ph)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			if tc.wantStatus != 0 {
				var se *models.ScraperError
				require.ErrorAs(t, err, &se)
				require.Equal(t, tc.wantStatus, se.StatusCode)
				if tc.wantStatus == 403 {
					require.Equal(t, models.ScraperErrorKindBlocked, se.Kind)
				} else {
					require.Equal(t, models.ScraperErrorKindUnavailable, se.Kind)
				}
			}
			want := []string{http.MethodHead}
			if tc.head < 400 {
				want = append(want, http.MethodGet)
			}
			mu.Lock()
			require.Equal(t, want, methods)
			mu.Unlock()
			kept, count := FilterURLs(context.Background(), client, []string{srv.URL}, cfg)
			require.Equal(t, []string{srv.URL}, kept)
			require.Zero(t, count)
		})
	}

	t.Run("disabled invalid and request creation failure", func(t *testing.T) {
		calls := 0
		deny := resty.New().SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return nil, fmt.Errorf("unexpected transport invocation")
		}))
		ph, err := isPlaceholder(context.Background(), deny, "", Config{Enabled: true})
		require.ErrorContains(t, err, "empty URL")
		require.False(t, ph)
		ph, err = isPlaceholder(context.Background(), deny, "http://unused.invalid", Config{Enabled: false})
		require.NoError(t, err)
		require.False(t, ph)
		require.Zero(t, calls)

		c := resty.New().SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
		}))
		c.OnBeforeRequest(func(_ *resty.Client, req *resty.Request) error {
			req.URL = "http://example.invalid/image.jpg"
			return nil
		})
		ph, err = isPlaceholder(context.Background(), c, "://invalid-url", Config{Enabled: true, Threshold: 1024})
		require.False(t, ph)
		require.ErrorContains(t, err, "download request creation failed")
	})
}

func TestFilterURLsConcurrencyAndCancel(t *testing.T) {
	t.Run("within limit", func(t *testing.T) {
		var inFlight, peak atomic.Int32
		release := make(chan struct{})
		var once sync.Once
		client := resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			n := inFlight.Add(1)
			defer inFlight.Add(-1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			if n == maxConcurrentChecks {
				once.Do(func() { close(release) })
			}
			<-release
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Length": {"999999"}}, Body: http.NoBody, Request: req}, nil
		}))
		urls := make([]string, 3*maxConcurrentChecks)
		for i := range urls {
			urls[i] = fmt.Sprintf("https://placeholder.invalid/%d.jpg", i)
		}
		kept, count := FilterURLs(t.Context(), client, urls, Config{Enabled: true, Threshold: 1024})
		require.Zero(t, count)
		require.Equal(t, urls, kept)
		require.EqualValues(t, maxConcurrentChecks, peak.Load())
	})

	t.Run("stops queueing on cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var started atomic.Int32
		release := make(chan struct{})
		client := resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if started.Add(1) == maxConcurrentChecks {
				cancel()
				close(release)
			}
			<-release
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Length": {"999999"}}, Body: http.NoBody, Request: req}, nil
		}))
		urls := make([]string, 2*maxConcurrentChecks)
		for i := range urls {
			urls[i] = fmt.Sprintf("https://placeholder.invalid/%d.jpg", i)
		}
		kept, count := FilterURLs(ctx, client, urls, Config{Enabled: true, Threshold: 1024})
		require.Zero(t, count)
		require.Equal(t, urls, kept)
		require.EqualValues(t, maxConcurrentChecks, started.Load())
	})
}
