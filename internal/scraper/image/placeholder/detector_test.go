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

func TestConfigFromSettings(t *testing.T) {
	testHash := "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef"
	defaultHashes := []string{"aaa1111111111111111111111111111111111111111111111111111111111111"}

	tests := []struct {
		name          string
		settings      *models.ScraperSettings
		defaultHashes []string
		wantEnabled   bool
		wantThreshold int64
		wantHashCount int
		wantContains  []string
	}{
		{
			name:          "nil settings returns default config",
			settings:      nil,
			defaultHashes: defaultHashes,
			wantEnabled:   true,
			wantThreshold: defaultThresholdKB * 1024,
			wantHashCount: 1,
			wantContains:  defaultHashes,
		},
		{
			name:          "empty settings returns default config",
			settings:      &models.ScraperSettings{},
			defaultHashes: defaultHashes,
			wantEnabled:   true,
			wantThreshold: defaultThresholdKB * 1024,
			wantHashCount: 1,
			wantContains:  defaultHashes,
		},
		{
			name: "user threshold in settings",
			settings: &models.ScraperSettings{
				PlaceholderThresholdKB: 20,
			},
			defaultHashes: defaultHashes,
			wantEnabled:   true,
			wantThreshold: 20 * 1024,
			wantHashCount: 1,
			wantContains:  defaultHashes,
		},
		{
			name: "user hashes in settings merged with defaults",
			settings: &models.ScraperSettings{
				ExtraPlaceholderHashes: []string{testHash},
			},
			defaultHashes: defaultHashes,
			wantEnabled:   true,
			wantThreshold: defaultThresholdKB * 1024,
			wantHashCount: 2,
			wantContains:  []string{defaultHashes[0], testHash},
		},
		{
			name: "zero threshold uses default",
			settings: &models.ScraperSettings{
				PlaceholderThresholdKB: 0,
			},
			defaultHashes: defaultHashes,
			wantEnabled:   true,
			wantThreshold: defaultThresholdKB * 1024,
			wantHashCount: 1,
			wantContains:  defaultHashes,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := ConfigFromSettings(tt.settings, tt.defaultHashes)
			assert.Equal(t, tt.wantEnabled, cfg.Enabled)
			assert.Equal(t, tt.wantThreshold, cfg.Threshold)
			assert.Equal(t, tt.wantHashCount, len(cfg.Hashes))

			hashSet := make(map[string]bool)
			for _, h := range cfg.Hashes {
				hashSet[h] = true
			}
			for _, want := range tt.wantContains {
				assert.True(t, hashSet[want], "expected hash %s in result", want)
			}
		})
	}
}

func TestIsPlaceholder(t *testing.T) {
	placeholderImage := make([]byte, 100)
	for i := range placeholderImage {
		placeholderImage[i] = byte(i)
	}
	hash := sha256.Sum256(placeholderImage)
	placeholderHash := hex.EncodeToString(hash[:])

	largeImage := make([]byte, 20*1024)
	for i := range largeImage {
		largeImage[i] = byte(i % 256)
	}

	nonPlaceholderImage := make([]byte, 500)
	for i := range nonPlaceholderImage {
		nonPlaceholderImage[i] = byte(255 - i)
	}

	tests := []struct {
		name        string
		setupServer func() *httptest.Server
		cfg         Config
		wantResult  bool
		wantErr     bool
		errContains string
	}{
		{
			name: "hash match detection returns true",
			setupServer: func() *httptest.Server {
				return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodHead {
						w.Header().Set("Content-Length", "100")
						return
					}
					w.Write(placeholderImage)
				}))
			},
			cfg:        Config{Enabled: true, Threshold: 10 * 1024, Hashes: []string{placeholderHash}},
			wantResult: true,
			wantErr:    false,
		},
		{
			name: "size threshold detection triggers download and hash check",
			setupServer: func() *httptest.Server {
				return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodHead {
						w.Header().Set("Content-Length", "500")
						return
					}
					w.Write(nonPlaceholderImage)
				}))
			},
			cfg:        Config{Enabled: true, Threshold: 10 * 1024, Hashes: []string{placeholderHash}},
			wantResult: false,
			wantErr:    false,
		},
		{
			name: "large file bypass returns false without download",
			setupServer: func() *httptest.Server {
				return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodHead {
						w.Header().Set("Content-Length", "15360")
						return
					}
					t.Error("should not download large file")
				}))
			},
			cfg:        Config{Enabled: true, Threshold: 10 * 1024, Hashes: []string{}},
			wantResult: false,
			wantErr:    false,
		},
		{
			name: "404 response returns false not error",
			setupServer: func() *httptest.Server {
				return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusNotFound)
				}))
			},
			cfg:        Config{Enabled: true, Threshold: 10 * 1024, Hashes: []string{}},
			wantResult: false,
			wantErr:    false,
		},
		{
			name: "missing content-length falls back to download",
			setupServer: func() *httptest.Server {
				return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodHead {
						return
					}
					w.Write(placeholderImage)
				}))
			},
			cfg:        Config{Enabled: true, Threshold: 10 * 1024, Hashes: []string{placeholderHash}},
			wantResult: true,
			wantErr:    false,
		},
		{
			name: "empty hash list detection works via size only",
			setupServer: func() *httptest.Server {
				return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodHead {
						w.Header().Set("Content-Length", "100")
						return
					}
					w.Write(placeholderImage)
				}))
			},
			cfg:        Config{Enabled: true, Threshold: 10 * 1024, Hashes: []string{}},
			wantResult: false,
			wantErr:    false,
		},
		{
			name: "timeout returns error",
			setupServer: func() *httptest.Server {
				return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					time.Sleep(200 * time.Millisecond)
					w.Write(placeholderImage)
				}))
			},
			cfg:         Config{Enabled: true, Threshold: 10 * 1024, Hashes: []string{}},
			wantResult:  false,
			wantErr:     true,
			errContains: "context deadline exceeded",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := tt.setupServer()
			defer server.Close()

			ctx := context.Background()
			if tt.errContains != "" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 50*time.Millisecond)
				defer cancel()
			}

			client := resty.New()

			result, err := isPlaceholder(ctx, client, server.URL, tt.cfg)

			if tt.wantErr {
				assert.Error(t, err)
				if tt.errContains != "" {
					assert.Contains(t, err.Error(), tt.errContains)
				}
			} else {
				assert.NoError(t, err)
			}
			assert.Equal(t, tt.wantResult, result)
		})
	}
}

func TestFilterURLs_WithSkipFilterBypassesHTTPRequests(t *testing.T) {
	assert.False(t, ShouldSkipFilter(nil))
	assert.False(t, ShouldSkipFilter(context.Background()))

	skipCtx := WithSkipFilter(context.Background())
	assert.True(t, ShouldSkipFilter(skipCtx))

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected HTTP %s request to %s", r.Method, r.URL.String())
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	urls := []string{server.URL + "/1.jpg", server.URL + "/2.jpg"}
	cfg := Config{Enabled: true, Threshold: 10 * 1024, Hashes: []string{"deadbeef"}}

	got, removed := FilterURLs(skipCtx, resty.New(), urls, cfg)
	assert.Equal(t, urls, got)
	assert.Equal(t, 0, removed)
}

func TestBatch6_IsPlaceholderDecompressesGzipWhenClientSetsAcceptEncoding(t *testing.T) {
	rawPayload := []byte("placeholder-image-bytes")
	sum := sha256.Sum256(rawPayload)
	rawHash := hex.EncodeToString(sum[:])

	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	_, err := gz.Write(rawPayload)
	require.NoError(t, err)
	require.NoError(t, gz.Close())
	gzBytes := gzBuf.Bytes()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		assert.Equal(t, "gzip", r.Header.Get("Accept-Encoding"))
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(gzBytes)
	}))
	defer srv.Close()

	client := resty.New()
	client.SetHeader("Accept-Encoding", "gzip")

	cfg := Config{
		Enabled:   true,
		Threshold: 1024,
		Hashes:    []string{rawHash},
	}

	got, err := isPlaceholder(context.Background(), client, srv.URL+"/img.jpg", cfg)
	require.NoError(t, err)
	assert.True(t, got)
}

// The HEAD probe can succeed even when the subsequent GET cannot be transported.
// Such an inconclusive check must not remove an otherwise usable screenshot URL.
func TestPlaceholderDownloadTransportFailurePreservesCandidates(t *testing.T) {
	const base = "https://images.example"
	const placeholderBody = "owned placeholder fixture"
	const ordinaryBody = "owned ordinary image fixture"
	downloadErr := errors.New("fixture download transport unavailable")
	digest := sha256.Sum256([]byte(placeholderBody))
	cfg := Config{Enabled: true, Threshold: 1024, Hashes: []string{hex.EncodeToString(digest[:])}}
	urls := []string{base + "/unavailable.jpg", base + "/placeholder.jpg", base + "/ordinary.jpg"}
	// FilterURLs checks concurrently, so the recorders are guarded.
	var mu sync.Mutex
	var calls []string
	var bodies []*transportContractBody
	client := resty.New().SetRetryCount(0).SetHeader("X-Fixture", "preserved").SetTransport(placeholderRejectTransport(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.String())
		mu.Unlock()
		require.Equal(t, "images.example", r.URL.Host)
		require.Equal(t, "preserved", r.Header.Get("X-Fixture"))
		require.NoError(t, r.Context().Err())
		require.Nil(t, r.Body)
		switch r.Method {
		case http.MethodHead:
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: http.NoBody, Request: r}, nil
		case http.MethodGet:
			if r.URL.Path == "/unavailable.jpg" {
				return nil, downloadErr
			}
			content := ordinaryBody
			if r.URL.Path == "/placeholder.jpg" {
				content = placeholderBody
			} else {
				require.Equal(t, "/ordinary.jpg", r.URL.Path)
			}
			body := &transportContractBody{Reader: strings.NewReader(content)}
			mu.Lock()
			bodies = append(bodies, body)
			mu.Unlock()
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: body, Request: r}, nil
		default:
			t.Fatalf("unexpected method %s", r.Method)
			return nil, errors.New("unexpected fixture request")
		}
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
	require.ElementsMatch(t, []string{
		"HEAD " + urls[0], "GET " + urls[0],
		"HEAD " + urls[1], "GET " + urls[1],
		"HEAD " + urls[2], "GET " + urls[2],
	}, calls)
	require.Equal(t, []string{base + "/unavailable.jpg", base + "/placeholder.jpg", base + "/ordinary.jpg"}, urls)
	require.Len(t, bodies, 2)
	for _, body := range bodies {
		require.Equal(t, 1, body.closes)
	}
}

type transportContractBody struct {
	io.Reader
	closes int
}

func (b *transportContractBody) Close() error { b.closes++; return nil }

func TestFilterURLsChecksConcurrentlyWithinLimit(t *testing.T) {
	var inFlight, peak atomic.Int32
	release := make(chan struct{})
	var releaseOnce sync.Once
	client := resty.New().SetRetryCount(0).SetTransport(placeholderRejectTransport(func(req *http.Request) (*http.Response, error) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		if n == maxConcurrentChecks {
			releaseOnce.Do(func() { close(release) }) // the limit is reached: let every check finish
		}
		<-release
		header := http.Header{"Content-Length": []string{"999999"}}
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: http.NoBody, Request: req}, nil
	}))
	urls := make([]string, 3*maxConcurrentChecks)
	for i := range urls {
		urls[i] = fmt.Sprintf("https://placeholder.invalid/%d.jpg", i)
	}

	kept, count := FilterURLs(t.Context(), client, urls, Config{Enabled: true, Threshold: 1024})

	require.Zero(t, count)
	require.Equal(t, urls, kept, "input order is preserved")
	require.EqualValues(t, maxConcurrentChecks, peak.Load(), "checks overlap up to the limit and never beyond it")
}

func TestFilterURLsStopsQueueingOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var started atomic.Int32
	release := make(chan struct{})
	client := resty.New().SetRetryCount(0).SetTransport(placeholderRejectTransport(func(req *http.Request) (*http.Response, error) {
		if started.Add(1) == maxConcurrentChecks {
			cancel()
			close(release)
		}
		<-release
		header := http.Header{"Content-Length": []string{"999999"}}
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: http.NoBody, Request: req}, nil
	}))
	urls := make([]string, 2*maxConcurrentChecks)
	for i := range urls {
		urls[i] = fmt.Sprintf("https://placeholder.invalid/%d.jpg", i)
	}

	kept, count := FilterURLs(ctx, client, urls, Config{Enabled: true, Threshold: 1024})

	require.Zero(t, count)
	require.Equal(t, urls, kept)
	require.EqualValues(t, maxConcurrentChecks, started.Load(), "no check starts after the cancel")
}
