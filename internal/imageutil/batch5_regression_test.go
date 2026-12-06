package imageutil

import (
	"context"
	"image"
	"image/color"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type ctxErrRoundTripper struct{}

func (ctxErrRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, r.Context().Err()
}

func TestGetImageDimensionsWithContext_RespectsCancelAndNoEnvProxy(t *testing.T) {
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

	posterURL, shouldCrop := GetOptimalPosterURLWithContext(ctx, "https://pics.dmm.co.jp/digital/video/abc00123/abc00123pl.jpg", &http.Client{Transport: ctxErrRoundTripper{}})
	assert.Equal(t, "https://pics.dmm.co.jp/digital/video/abc00123/abc00123pl.jpg", posterURL)
	assert.True(t, shouldCrop)

	client := defaultNoProxyClient()
	tr, ok := client.Transport.(*http.Transport)
	require.True(t, ok)
	assert.Nil(t, tr.Proxy)
}

func TestCropPosterFromCover_NeverEmitsZeroDimensions(t *testing.T) {
	t.Run("1x1 square image crops to valid 1x1 JPEG", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		createTestImage(t, fs, "/one.jpg", 1, 1, color.RGBA{R: 100, G: 100, B: 100, A: 255})

		_, err := CropPosterFromCover(fs, "/one.jpg", "/one-poster.jpg", 0)
		require.NoError(t, err)

		f, err := fs.Open("/one-poster.jpg")
		require.NoError(t, err)
		defer func() { _ = f.Close() }()
		cfg, _, err := image.DecodeConfig(f)
		require.NoError(t, err)
		assert.GreaterOrEqual(t, cfg.Width, 1)
		assert.GreaterOrEqual(t, cfg.Height, 1)
	})

	t.Run("1x1000 narrow portrait downscales with minimum 1px width", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		createTestImage(t, fs, "/narrow.jpg", 1, 1000, color.RGBA{R: 100, G: 100, B: 100, A: 255})

		_, err := CropPosterWithBounds(fs, "/narrow.jpg", "/narrow-poster.jpg", 0, 0, 1, 1000, 100)
		require.NoError(t, err)

		f, err := fs.Open("/narrow-poster.jpg")
		require.NoError(t, err)
		defer func() { _ = f.Close() }()
		cfg, _, err := image.DecodeConfig(f)
		require.NoError(t, err)
		assert.Equal(t, 1, cfg.Width)
		assert.Equal(t, 100, cfg.Height)
	})
}
