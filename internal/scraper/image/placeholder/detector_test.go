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
		settings   *models.ScraperSettings
		wantThresh int64
		wantHashes []string
	}{
		{nil, defaultThresholdKB * 1024, defaults}, {&models.ScraperSettings{}, defaultThresholdKB * 1024, defaults},
		{&models.ScraperSettings{PlaceholderThresholdKB: 20}, 20 * 1024, defaults},
		{&models.ScraperSettings{ExtraPlaceholderHashes: []string{testHash}}, defaultThresholdKB * 1024, []string{defaults[0], testHash}},
		{&models.ScraperSettings{PlaceholderThresholdKB: 0}, defaultThresholdKB * 1024, defaults},
	} {
		cfg := ConfigFromSettings(tc.settings, defaults)
		assert.True(t, cfg.Enabled)
		assert.Equal(t, tc.wantThresh, cfg.Threshold)
		assert.ElementsMatch(t, tc.wantHashes, cfg.Hashes)
	}
}

func TestIsPlaceholderAndGzip(t *testing.T) {
	phImg, nonPhImg := make([]byte, 100), make([]byte, 500)
	for i := range phImg {
		phImg[i] = byte(i)
	}
	for i := range nonPhImg {
		nonPhImg[i] = byte(255 - i)
	}
	sum := sha256.Sum256(phImg)
	phHash := hex.EncodeToString(sum[:])
	for _, tc := range []struct {
		cl, errSub  string
		status      int
		body        []byte
		hashes      []string
		delay       time.Duration
		want, noGet bool
	}{
		{"100", "", 200, phImg, []string{phHash}, 0, true, false},
		{"500", "", 200, nonPhImg, []string{phHash}, 0, false, false},
		{"15360", "", 200, nil, nil, 0, false, true}, {"", "", 404, nil, nil, 0, false, false},
		{"", "", 200, phImg, []string{phHash}, 0, true, false}, {"100", "", 200, phImg, nil, 0, false, false},
		{"", "context deadline exceeded", 200, phImg, nil, 200 * time.Millisecond, false, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if tc.delay > 0 {
				time.Sleep(tc.delay)
			}
			if tc.status == 404 {
				w.WriteHeader(404)
				return
			}
			if r.Method == http.MethodHead {
				if tc.cl != "" {
					w.Header().Set("Content-Length", tc.cl)
				}
				return
			}
			if tc.noGet {
				t.Error("should not GET large file")
				return
			}
			_, _ = w.Write(tc.body)
		}))
		ctx := context.Background()
		if tc.errSub != "" {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, 50*time.Millisecond)
			defer cancel()
		}
		got, err := isPlaceholder(ctx, resty.New(), srv.URL, Config{Enabled: true, Threshold: 10 * 1024, Hashes: tc.hashes})
		srv.Close()
		if tc.errSub != "" {
			require.ErrorContains(t, err, tc.errSub)
		} else {
			require.NoError(t, err)
		}
		assert.Equal(t, tc.want, got)
	}

	assert.False(t, ShouldSkipFilter(nil) || ShouldSkipFilter(context.Background()))
	skipCtx := WithSkipFilter(context.Background())
	assert.True(t, ShouldSkipFilter(skipCtx))
	skipSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Errorf("unexpected %s", r.Method) }))
	defer skipSrv.Close()
	urls := []string{skipSrv.URL + "/1.jpg", skipSrv.URL + "/2.jpg"}
	kept, removed := FilterURLs(skipCtx, resty.New(), urls, Config{Enabled: true, Threshold: 10 * 1024, Hashes: []string{"deadbeef"}})
	assert.Equal(t, urls, kept)
	assert.Zero(t, removed)

	raw := []byte("placeholder-image-bytes")
	gzSum := sha256.Sum256(raw)
	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	_, err := gz.Write(raw)
	require.NoError(t, err)
	require.NoError(t, gz.Close())
	gzSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		if r.Method == http.MethodHead {
			return
		}
		assert.Equal(t, "gzip", r.Header.Get("Accept-Encoding"))
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(gzBuf.Bytes())
	}))
	defer gzSrv.Close()
	ok, err := isPlaceholder(context.Background(), resty.New().SetHeader("Accept-Encoding", "gzip"), gzSrv.URL+"/img.jpg", Config{Enabled: true, Threshold: 1024, Hashes: []string{hex.EncodeToString(gzSum[:])}})
	require.NoError(t, err)
	assert.True(t, ok)
}

func TestTransportAndNetworkFailures(t *testing.T) {
	const base, phBody, okBody = "https://images.example", "owned placeholder fixture", "owned ordinary image fixture"
	dlErr := errors.New("fixture download transport unavailable")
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
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: http.NoBody, Request: r}, nil
		}
		if r.URL.Path == "/unavailable.jpg" {
			return nil, dlErr
		}
		content := okBody
		if r.URL.Path == "/placeholder.jpg" {
			content = phBody
		}
		b := &countingBody{Reader: strings.NewReader(content)}
		mu.Lock()
		bodies = append(bodies, b)
		mu.Unlock()
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: b, Request: r}, nil
	}))
	found, err := isPlaceholder(context.Background(), client, urls[0], cfg)
	require.False(t, found)
	require.ErrorIs(t, err, dlErr)
	require.ErrorContains(t, err, "download failed")
	require.Equal(t, []string{"HEAD " + urls[0], "GET " + urls[0]}, calls)
	kept, count := FilterURLs(context.Background(), client, urls, cfg)
	require.Equal(t, []string{urls[0], urls[2]}, kept)
	require.Equal(t, 1, count)
	require.Len(t, bodies, 2)
	for _, b := range bodies {
		require.Equal(t, 1, b.closes)
	}

	for _, tc := range []struct {
		wantErr               string
		head, get, wantStatus int
		truncated             bool
	}{
		{"HEAD request failed", 403, 0, 403, false}, {"download failed", 200, 503, 503, false},
		{"", 200, 404, 0, false}, {"unexpected EOF", 200, 200, 0, true},
	} {
		var methods []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			methods = append(methods, r.Method)
			mu.Unlock()
			if r.Header.Get("X-Fixture") != "preserved" {
				http.Error(w, "missing header", 400)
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
		c := resty.New().SetTimeout(2*time.Second).SetHeader("X-Fixture", "preserved")
		ph, err := isPlaceholder(context.Background(), c, srv.URL, Config{Enabled: true, Threshold: 1024})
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
			wantKind := models.ScraperErrorKindUnavailable
			if tc.wantStatus == 403 {
				wantKind = models.ScraperErrorKindBlocked
			}
			require.Equal(t, wantKind, se.Kind)
		}
		want := []string{http.MethodHead}
		if tc.head < 400 {
			want = append(want, http.MethodGet)
		}
		mu.Lock()
		require.Equal(t, want, methods)
		mu.Unlock()
		k, n := FilterURLs(context.Background(), c, []string{srv.URL}, Config{Enabled: true, Threshold: 1024})
		srv.Close()
		require.Equal(t, []string{srv.URL}, k)
		require.Zero(t, n)
	}

	nCalls := 0
	deny := resty.New().SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) { nCalls++; return nil, errors.New("unexpected") }))
	ph, err := isPlaceholder(context.Background(), deny, "", Config{Enabled: true})
	require.ErrorContains(t, err, "empty URL")
	require.False(t, ph)
	ph, err = isPlaceholder(context.Background(), deny, "http://unused.invalid", Config{Enabled: false})
	require.NoError(t, err)
	require.False(t, ph)
	require.Zero(t, nCalls)

	badReq := resty.New().SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
	}))
	badReq.OnBeforeRequest(func(_ *resty.Client, req *resty.Request) error {
		req.URL = "http://example.invalid/image.jpg"
		return nil
	})
	ph, err = isPlaceholder(context.Background(), badReq, "://invalid-url", Config{Enabled: true, Threshold: 1024})
	require.False(t, ph)
	require.ErrorContains(t, err, "download request creation failed")
}

func TestFilterURLsConcurrencyAndCancel(t *testing.T) {
	makeURLs := func(mult int) []string {
		out := make([]string, mult*maxConcurrentChecks)
		for i := range out {
			out[i] = fmt.Sprintf("https://placeholder.invalid/%d.jpg", i)
		}
		return out
	}
	var inFlight, peak atomic.Int32
	release := make(chan struct{})
	var once sync.Once
	c1 := resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		if n == maxConcurrentChecks {
			once.Do(func() { close(release) })
		}
		<-release
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Length": {"999999"}}, Body: http.NoBody, Request: req}, nil
	}))
	urls := makeURLs(3)
	kept, count := FilterURLs(t.Context(), c1, urls, Config{Enabled: true, Threshold: 1024})
	require.Zero(t, count)
	require.Equal(t, urls, kept)
	require.EqualValues(t, maxConcurrentChecks, peak.Load())

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var started atomic.Int32
	rel2 := make(chan struct{})
	c2 := resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if started.Add(1) == maxConcurrentChecks {
			cancel()
			close(rel2)
		}
		<-rel2
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Length": {"999999"}}, Body: http.NoBody, Request: req}, nil
	}))
	urls2 := makeURLs(2)
	kept, count = FilterURLs(ctx, c2, urls2, Config{Enabled: true, Threshold: 1024})
	require.Zero(t, count)
	require.Equal(t, urls2, kept)
	require.EqualValues(t, maxConcurrentChecks, started.Load())
}
