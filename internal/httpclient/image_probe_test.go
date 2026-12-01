package httpclient

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func probeJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, w, h)), nil))
	return buf.Bytes()
}

func TestProbeImageSize(t *testing.T) {
	img := probeJPEG(t, 1200, 850)
	// A body far beyond the probe window: only the header may be read.
	padded := append(append([]byte{}, img...), make([]byte, 4*imageProbeBytes)...)

	tests := []struct {
		name       string
		handler    http.HandlerFunc
		wantW      int
		wantStatus int
		wantErr    string
	}{
		{
			name: "range honored",
			handler: func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "bytes=0-65535", r.Header.Get("Range"))
				http.ServeContent(w, r, "x.jpg", time.Time{}, bytes.NewReader(padded))
			},
			wantW: 1200, wantStatus: http.StatusPartialContent,
		},
		{
			name:    "range ignored",
			handler: func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(padded) },
			wantW:   1200, wantStatus: http.StatusOK,
		},
		{
			name:       "not found",
			handler:    http.NotFound,
			wantStatus: http.StatusNotFound, wantErr: "status 404",
		},
		{
			name:       "not an image",
			handler:    func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("<html></html>")) },
			wantStatus: http.StatusOK, wantErr: "decode image header",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()

			w, h, status, err := ProbeImageSize(context.Background(), resty.New(), srv.URL+"/x.jpg")

			assert.Equal(t, tc.wantStatus, status)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantW, w)
			assert.Equal(t, 850, h)
		})
	}

	t.Run("transport error", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		srv.Close()
		_, _, status, err := ProbeImageSize(context.Background(), resty.New(), srv.URL+"/x.jpg")
		assert.Error(t, err)
		assert.Zero(t, status)
	})
}

func TestNewImageClientFollowsDownloadRouting(t *testing.T) {
	img := probeJPEG(t, 10, 10)
	var proxied atomic.Int32
	// An HTTP proxy receives absolute-URL requests for plain-http targets.
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		_, _ = w.Write(img)
	}))
	defer proxy.Close()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(img) }))
	defer target.Close()
	global := &models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "main",
		Profiles:       map[string]models.ProxyProfile{"main": {URL: proxy.URL}},
	}

	tests := []struct {
		name        string
		settings    models.ScraperSettings
		wantProxied bool
	}{
		{name: "inherits the scraper proxy", settings: models.ScraperSettings{}, wantProxied: true},
		{name: "download_proxy disabled goes direct", settings: models.ScraperSettings{
			Proxy:         &models.ProxyConfig{Enabled: true},
			DownloadProxy: &models.ProxyConfig{Enabled: false},
		}},
		{name: "scraper proxy disabled goes direct", settings: models.ScraperSettings{Proxy: &models.ProxyConfig{Enabled: false}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			proxied.Store(0)
			client := NewImageClient(&tc.settings, global)

			_, _, _, err := ProbeImageSize(context.Background(), client, target.URL+"/x.jpg")

			require.NoError(t, err)
			assert.Equal(t, tc.wantProxied, proxied.Load() > 0)
		})
	}
}
