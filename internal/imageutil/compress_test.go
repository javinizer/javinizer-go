package imageutil

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func noiseImage(w, h int) *image.RGBA {
	rng := rand.New(rand.NewSource(1))
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(rng.Intn(256)), uint8(rng.Intn(256)), uint8(rng.Intn(256)), 255})
		}
	}
	return img
}

func encodeJPEG(t *testing.T, img image.Image, quality int) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}))
	return buf.Bytes()
}

func TestCompressToSize(t *testing.T) {
	noisy := encodeJPEG(t, noiseImage(400, 300), 100)

	t.Run("within budget is unchanged", func(t *testing.T) {
		out, changed, err := CompressToSize(noisy, len(noisy), 80)
		require.NoError(t, err)
		assert.False(t, changed)
		assert.Equal(t, noisy, out)
	})

	t.Run("disabled budget is unchanged", func(t *testing.T) {
		out, changed, err := CompressToSize(noisy, 0, 80)
		require.NoError(t, err)
		assert.False(t, changed)
		assert.Equal(t, noisy, out)
	})

	t.Run("quality alone meets a loose budget", func(t *testing.T) {
		budget := len(noisy) * 3 / 4
		out, changed, err := CompressToSize(noisy, budget, 60)
		require.NoError(t, err)
		assert.True(t, changed)
		assert.LessOrEqual(t, len(out), budget)
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(out))
		require.NoError(t, err)
		assert.Equal(t, 400, cfg.Width, "no downscale needed")
	})

	t.Run("downscales to meet a tight budget", func(t *testing.T) {
		budget := 8 * 1024
		out, changed, err := CompressToSize(noisy, budget, 90)
		require.NoError(t, err)
		assert.True(t, changed)
		assert.LessOrEqual(t, len(out), budget)
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(out))
		require.NoError(t, err)
		assert.Less(t, cfg.Width, 400)
		assert.InDelta(t, 400.0/300.0, float64(cfg.Width)/float64(cfg.Height), 0.05, "aspect ratio kept")
	})

	t.Run("gives up after bounded passes", func(t *testing.T) {
		out, changed, err := CompressToSize(noisy, 1, 90)
		require.NoError(t, err)
		assert.True(t, changed)
		assert.Less(t, len(out), len(noisy))
	})

	t.Run("PNG is re-encoded as JPEG", func(t *testing.T) {
		var buf bytes.Buffer
		require.NoError(t, png.Encode(&buf, noiseImage(200, 150)))
		out, changed, err := CompressToSize(buf.Bytes(), buf.Len()/2, 80)
		require.NoError(t, err)
		assert.True(t, changed)
		_, err = jpeg.DecodeConfig(bytes.NewReader(out))
		assert.NoError(t, err)
	})

	t.Run("no gain keeps original", func(t *testing.T) {
		// A 1x1 JPEG is all header: re-encoding cannot shrink it and it
		// cannot be downscaled further.
		flat := encodeJPEG(t, image.NewRGBA(image.Rect(0, 0, 1, 1)), 1)
		out, changed, err := CompressToSize(flat, len(flat)-1, 100)
		require.NoError(t, err)
		assert.False(t, changed)
		assert.Equal(t, flat, out)
	})

	t.Run("too large to encode as JPEG is an error", func(t *testing.T) {
		var buf bytes.Buffer
		require.NoError(t, png.Encode(&buf, image.NewGray(image.Rect(0, 0, 1<<16, 1))))
		out, changed, err := CompressToSize(buf.Bytes(), 1, 80)
		assert.Error(t, err)
		assert.False(t, changed)
		assert.Equal(t, buf.Bytes(), out)
	})

	t.Run("image above the pixel limit is kept", func(t *testing.T) {
		var buf bytes.Buffer
		require.NoError(t, png.Encode(&buf, image.NewGray(image.Rect(0, 0, 6000, 5000))))
		out, changed, err := CompressToSize(buf.Bytes(), 1, 80)
		assert.ErrorContains(t, err, "pixel compression limit")
		assert.False(t, changed)
		assert.Equal(t, buf.Bytes(), out)
	})

	t.Run("corrupt body after a valid header is an error", func(t *testing.T) {
		truncated := noisy[:len(noisy)/2]
		out, changed, err := CompressToSize(truncated, 4, 80)
		assert.ErrorContains(t, err, "decode image")
		assert.False(t, changed)
		assert.Equal(t, truncated, out)
	})

	t.Run("undecodable data is an error", func(t *testing.T) {
		data := []byte("not an image at all")
		out, changed, err := CompressToSize(data, 4, 80)
		assert.Error(t, err)
		assert.False(t, changed)
		assert.Equal(t, data, out)
	})
}
