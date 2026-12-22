package imageutil

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/spf13/afero"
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

func fallbackSource(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.Color(color.White)
			if x < w/3 {
				c = color.RGBA{255, 0, 0, 255}
			} else if x >= 2*w/3 {
				c = color.RGBA{0, 0, 255, 255}
			}
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	require.NoError(t, png.Encode(&b, img))
	return b.Bytes()
}

func TestPosterFallbackDimensionsPixelsAndErrors(t *testing.T) {
	sizes := []struct {
		name string
		w, h int
	}{
		{"landscape", 192, 108}, {"square", 100, 100}, {"portrait", 60, 90}, {"tall", 20, 100},
		{"odd", 101, 55}, {"tiny", 1, 1}, {"narrow", 1, 99}, {"short", 99, 1},
	}
	for _, mode := range []string{"center", "fit"} {
		for _, size := range sizes {
			for _, cap := range []int{0, 3, 31, 1000} {
				t.Run(mode+"/"+size.name+"/"+strconv.Itoa(cap), func(t *testing.T) {
					fs := afero.NewMemMapFs()
					raw := fallbackSource(t, size.w, size.h)
					require.NoError(t, afero.WriteFile(fs, "/source.png", raw, 0o600))
					info, err := RenderPosterFromCover(fs, "/source.png", "/path.jpg", cap, mode)
					require.NoError(t, err)
					require.NotNil(t, info)
					info, err = RenderPosterFromCoverReader(fs, bytes.NewReader(raw), "/reader.jpg", cap, mode)
					require.NoError(t, err)
					require.NotNil(t, info)
					w, h := decodeTestImageDimensions(t, fs, "/path.jpg")
					require.True(t, 3*w == 2*h && w >= 2 && (cap == 0 || h <= cap))
					a, err := afero.ReadFile(fs, "/path.jpg")
					require.NoError(t, err)
					b, err := afero.ReadFile(fs, "/reader.jpg")
					require.NoError(t, err)
					require.Equal(t, a, b)
				})
			}
		}
	}

	fs := afero.NewMemMapFs()
	raw := fallbackSource(t, 300, 150)
	require.NoError(t, afero.WriteFile(fs, "/source.png", raw, 0o600))
	rgb := func(img image.Image, x, y int) (int, int, int) {
		r, g, b, _ := img.At(x, y).RGBA()
		return int(r >> 8), int(g >> 8), int(b >> 8)
	}
	for _, mode := range []string{"center", "fit"} {
		_, err := RenderPosterFromCoverReader(fs, bytes.NewReader(raw), "/out.jpg", 0, mode)
		require.NoError(t, err)
		f, err := fs.Open("/out.jpg")
		require.NoError(t, err)
		img, _, err := image.Decode(f)
		require.NoError(t, err)
		require.NoError(t, f.Close())
		w, h := img.Bounds().Dx(), img.Bounds().Dy()
		r, g, b := rgb(img, w/2, h/2)
		require.True(t, r > 240 && g > 240 && b > 240)
		if mode == "fit" {
			require.Equal(t, [2]int{300, 450}, [2]int{w, h})
			r, g, b = rgb(img, w/2, 10)
			assert.InDelta(t, 32, r, 2)
			assert.InDelta(t, 32, g, 2)
			assert.InDelta(t, 32, b, 2)
			r, g, b = rgb(img, 10, h/2)
			require.True(t, r > 230 && g < 20 && b < 20)
			r, g, b = rgb(img, w-10, h/2)
			require.True(t, r < 20 && g < 20 && b > 230)
		} else {
			require.Equal(t, [2]int{100, 150}, [2]int{w, h})
		}
	}

	_, err := CropPosterFromCover(fs, "/source.png", "/expected.jpg", 0)
	require.NoError(t, err)
	expected, err := afero.ReadFile(fs, "/expected.jpg")
	require.NoError(t, err)
	for _, mode := range []string{"", "legacy"} {
		for _, fn := range []func() (any, error){
			func() (any, error) { return RenderPosterFromCover(fs, "/source.png", "/actual.jpg", 0, mode) },
			func() (any, error) {
				return RenderPosterFromCoverReader(fs, bytes.NewReader(raw), "/actual.jpg", 0, mode)
			},
		} {
			_, err = fn()
			require.NoError(t, err)
			actual, err := afero.ReadFile(fs, "/actual.jpg")
			require.NoError(t, err)
			require.Equal(t, expected, actual)
		}
	}

	efs := afero.NewMemMapFs()
	_, err = RenderPosterFromCover(efs, "/missing", "/out.jpg", 0, "fit")
	require.Error(t, err)
	_, err = RenderPosterFromCoverReader(efs, bytes.NewReader([]byte("bad")), "/out.jpg", 0, "fit")
	require.Error(t, err)
	small := fallbackSource(t, 10, 10)
	for _, tc := range []struct {
		mode string
		cap  int
	}{{"invalid", 0}, {"center", -1}, {"center", 1}, {"fit", 2}} {
		_, err = RenderPosterFromCoverReader(efs, bytes.NewReader(small), "/out.jpg", tc.cap, tc.mode)
		require.Error(t, err)
	}
	_, err = renderPosterFallback(efs, image.NewRGBA(image.Rect(0, 0, 0, 0)), "/out.jpg", 0, "fit")
	require.Error(t, err)
	_, err = RenderPosterFromCoverReader(afero.NewReadOnlyFs(efs), bytes.NewReader(small), "/out.jpg", 0, "fit")
	require.Error(t, err)
	exists, _ := afero.Exists(efs, "/out.jpg")
	require.False(t, exists)

	origin := image.NewRGBA(image.Rect(10, 20, 110, 170))
	for _, mode := range []string{"center", "fit"} {
		_, err := renderPosterFallback(efs, origin, "/origin.jpg", 0, mode)
		require.NoError(t, err)
		w, h := decodeTestImageDimensions(t, efs, "/origin.jpg")
		require.Equal(t, [2]int{100, 150}, [2]int{w, h})
	}
	wide := fallbackSource(t, 20000, 1)
	_, err = RenderPosterFromCoverReader(efs, bytes.NewReader(wide), "/alloc.jpg", 0, "fit")
	require.ErrorContains(t, err, "exceeds 16 Mi pixels")
	exists, _ = afero.Exists(efs, "/alloc.jpg")
	require.False(t, exists)
	_, err = RenderPosterFromCoverReader(efs, bytes.NewReader(wide), "/alloc.jpg", 300, "fit")
	require.NoError(t, err)
	w, h := decodeTestImageDimensions(t, efs, "/alloc.jpg")
	require.Equal(t, [2]int{200, 300}, [2]int{w, h})
}
