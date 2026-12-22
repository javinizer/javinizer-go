package imageutil

import (
	"bytes"
	"context"
	"fmt"
	"image/color"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func posterResponseTransport(t *testing.T, wantURL string, status int, body []byte) http.RoundTripper {
	t.Helper()
	calls := 0
	t.Cleanup(func() { assert.Equal(t, 1, calls) })
	return roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method != http.MethodGet || req.URL.String() != wantURL {
			t.Errorf("unexpected poster request: %s %s", req.Method, req.URL)
			return nil, fmt.Errorf("unexpected poster request")
		}
		return &http.Response{
			StatusCode: status,
			Header:     http.Header{"Content-Type": []string{"image/jpeg"}},
			Body:       io.NopCloser(bytes.NewReader(body)),
			Request:    req,
		}, nil
	})
}

func TestConstructAwsimgsrcURL(t *testing.T) {
	for _, tt := range []struct{ coverURL, suffix, want string }{
		{"https://pics.dmm.co.jp/digital/video/sone00860/sone00860pl.jpg", "ps.jpg", "https://awsimgsrc.dmm.com/dig/digital/video/sone00860/sone00860ps.jpg"},
		{"https://pics.dmm.co.jp/mono/movie/adult/118abw001/118abw001pl.jpg", "ps.jpg", "https://awsimgsrc.dmm.com/dig/mono/movie/118abw001/118abw001ps.jpg"},
		{"https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183pl.jpg", "ps.jpg", "https://awsimgsrc.dmm.com/dig/digital/amateur/oreco183/oreco183ps.jpg"},
		{"https://pics.dmm.co.jp/digital/video/sone00860/differentidpl.jpg", "ps.jpg", "https://awsimgsrc.dmm.com/dig/digital/video/differentid/differentidps.jpg"},
		{"https://awsimgsrc.dmm.com/dig/digital/video/ipx00535/ipx00535pl.jpg", "ps.jpg", "https://awsimgsrc.dmm.com/dig/digital/video/ipx00535/ipx00535ps.jpg"},
		{"https://awsimgsrc.dmm.com/dig/digital/video/ipx00535/ipx00535ps.jpg", "pl.jpg", "https://awsimgsrc.dmm.com/dig/digital/video/ipx00535/ipx00535pl.jpg"},
		{"https://awsimgsrc.dmm.com/dig/mono/movie/mdb087/mdb087pl.jpg", "ps.jpg", "https://awsimgsrc.dmm.com/dig/mono/movie/mdb087/mdb087ps.jpg"},
		{"https://awsimgsrc.dmm.co.jp/pics_dig/video/sone00860/sone00860pl.jpg", "ps.jpg", "https://awsimgsrc.dmm.co.jp/pics_dig/video/sone00860/sone00860ps.jpg"},
		{"https://awsimgsrc.dmm.com/dig/digital/video/sone00560/sone00560jp.jpg", "pl.jpg", "https://awsimgsrc.dmm.com/dig/digital/video/sone00560/sone00560jp.jpg"},
		{"", "ps.jpg", ""},
		{"https://exa\x7fmple.com/image.jpg", "pl.jpg", ""},
		{"https://example.com/digital/video/foo/foopl.jpg", "pl.jpg", ""},
		{"https://evil.com/awsimgsrc.dmm.com/dig/video/foo/foopl.jpg", "ps.jpg", ""},
		{"https://pics.dmm.co.jp/unknown/segment/foo/foopl.jpg", "ps.jpg", ""},
		{"https://pics.dmm.co.jp/digital/video/foo/foops.jpg", "pl.jpg", ""},
		{"https://pics.dmm.co.jp/digital/video/sone00860/sone00860.png", "ps.jpg", ""},
	} {
		if tt.suffix == "ps.jpg" {
			assert.Equal(t, tt.want, constructAwsimgsrcPosterURL(tt.coverURL), tt.coverURL)
		} else {
			assert.Equal(t, tt.want, constructAwsimgsrcURL(tt.coverURL, tt.suffix), tt.coverURL)
		}
	}

	for _, tc := range []struct{ raw, want string }{
		{"https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/sone00860/sone00860pl.jpg", "https://awsimgsrc.dmm.com/dig/digital/video/sone00860/sone00860ps.jpg"},
		{"https://pics.dmm.co.jp/digital/video/sone00860/sone00860pl.jpg", "https://awsimgsrc.dmm.com/dig/digital/video/sone00860/sone00860ps.jpg"},
		{"https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183pl.jpg", "https://awsimgsrc.dmm.com/dig/digital/amateur/oreco183/oreco183ps.jpg"},
	} {
		assert.Equal(t, tc.want, constructAwsimgsrcPosterURL(NormalizeDMMScreenshotURL(tc.raw)))
	}
}

func TestGetOptimalPosterURL(t *testing.T) {
	c := color.RGBA{100, 150, 200, 255}
	hi := solidJPEGBytes(t, 1000, 1500, c, 85)
	mihd := solidJPEGBytes(t, 714, 972, c, 85)
	lo := solidJPEGBytes(t, 500, 700, c, 85)

	u, crop := GetOptimalPosterURL("", nil)
	assert.Equal(t, "", u)
	assert.False(t, crop)
	u, crop = GetOptimalPosterURL("https://example.com/image.jpg", nil)
	assert.Equal(t, "https://example.com/image.jpg", u)
	assert.True(t, crop)

	const soneCover = "https://pics.dmm.co.jp/digital/video/sone00860/sone00860pl.jpg"
	const sonePS = "https://awsimgsrc.dmm.com/dig/digital/video/sone00860/sone00860ps.jpg"
	for _, tt := range []struct {
		name, cover, reqURL, wantURL string
		status                       int
		body                         []byte
		wantCrop                     bool
	}{
		{"awsimgsrc hi-res", "https://awsimgsrc.dmm.com/dig/digital/video/ipx00535/ipx00535pl.jpg", "https://awsimgsrc.dmm.com/dig/digital/video/ipx00535/ipx00535ps.jpg", "https://awsimgsrc.dmm.com/dig/digital/video/ipx00535/ipx00535ps.jpg", http.StatusOK, hi, false},
		{"digital video mihd", soneCover, sonePS, sonePS, http.StatusOK, mihd, false},
		{"low quality fallback", soneCover, sonePS, soneCover, http.StatusOK, lo, true},
		{"404 fallback", soneCover, sonePS, soneCover, http.StatusNotFound, nil, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := &http.Client{Transport: posterResponseTransport(t, tt.reqURL, tt.status, tt.body)}
			gotURL, gotCrop := GetOptimalPosterURL(tt.cover, client)
			assert.Equal(t, tt.wantURL, gotURL)
			assert.Equal(t, tt.wantCrop, gotCrop)
		})
	}
}

func TestGetOptimalPosterURL_NilClient(t *testing.T) {
	coverURL := "https://pics.dmm.co.jp/digital/video/test001/test001pl.jpg"
	wantURL := "https://awsimgsrc.dmm.com/dig/digital/video/test001/test001ps.jpg"
	orig := http.DefaultTransport
	http.DefaultTransport = posterResponseTransport(t, wantURL, http.StatusNotFound, nil)
	t.Cleanup(func() { http.DefaultTransport = orig })

	posterURL, shouldCrop := GetOptimalPosterURL(coverURL, nil)
	assert.True(t, shouldCrop)
	assert.Equal(t, coverURL, posterURL)
}

func TestGetImageDimensions(t *testing.T) {
	c := color.RGBA{100, 150, 200, 255}
	for _, tt := range []struct {
		name           string
		status, w, h   int
		rawBody        []byte
		nilClient      bool
		wantErrContain string
	}{
		{"valid 800x600", http.StatusOK, 800, 600, nil, false, ""},
		{"valid 1920x1080", http.StatusOK, 1920, 1080, nil, false, ""},
		{"nil client 640x480", http.StatusOK, 640, 480, nil, true, ""},
		{"404", http.StatusNotFound, 0, 0, nil, false, "not found"},
		{"500", http.StatusInternalServerError, 0, 0, nil, false, "status 500"},
		{"invalid body", http.StatusOK, 0, 0, []byte("<html>not an image</html>"), false, "failed to decode"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.NotEmpty(t, r.Header.Get("User-Agent"))
				assert.NotEmpty(t, r.Header.Get("Referer"))
				if tt.status != http.StatusOK {
					w.WriteHeader(tt.status)
					return
				}
				w.Header().Set("Content-Type", "image/jpeg")
				if tt.rawBody != nil {
					_, _ = w.Write(tt.rawBody)
					return
				}
				_, _ = w.Write(solidJPEGBytes(t, tt.w, tt.h, c, 85))
			}))
			defer srv.Close()

			var client *http.Client
			if !tt.nilClient {
				client = &http.Client{Timeout: 5 * time.Second}
			}
			w, h, err := GetImageDimensions(srv.URL, client)
			if tt.wantErrContain != "" {
				require.ErrorContains(t, err, tt.wantErrContain)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, [2]int{tt.w, tt.h}, [2]int{w, h})
		})
	}

	client := &http.Client{Timeout: 5 * time.Second}
	_, _, err := GetImageDimensions("not-a-valid-url://invalid", client)
	require.Error(t, err)
	_, _, err = GetImageDimensions("https://exa mple.com/image.jpg", client)
	require.ErrorContains(t, err, "failed to create request")
}

func TestGetImageDimensionsWithContext_CancelAndNoEnvProxy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := GetImageDimensionsWithContext(ctx, srv.URL+"/img.jpg", srv.Client())
	require.ErrorIs(t, err, context.Canceled)

	cover := "https://pics.dmm.co.jp/digital/video/abc00123/abc00123pl.jpg"
	ctxClient := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		return nil, r.Context().Err()
	})}
	posterURL, shouldCrop := GetOptimalPosterURLWithContext(ctx, cover, ctxClient)
	assert.Equal(t, cover, posterURL)
	assert.True(t, shouldCrop)

	tr, ok := defaultNoProxyClient().Transport.(*http.Transport)
	require.True(t, ok)
	assert.Nil(t, tr.Proxy)
}
