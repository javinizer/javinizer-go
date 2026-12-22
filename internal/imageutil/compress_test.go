package imageutil

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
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

func jpegSize(t *testing.T, data []byte) (int, int) {
	t.Helper()
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	require.NoError(t, err)
	return cfg.Width, cfg.Height
}

func pngHeaderOnly(t *testing.T, w, h uint32) []byte {
	t.Helper()
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], w)
	binary.BigEndian.PutUint32(ihdr[4:], h)
	ihdr[8], ihdr[9] = 8, 2
	var buf bytes.Buffer
	buf.WriteString("\x89PNG\r\n\x1a\n")
	require.NoError(t, binary.Write(&buf, binary.BigEndian, uint32(len(ihdr))))
	chunk := append([]byte("IHDR"), ihdr...)
	buf.Write(chunk)
	require.NoError(t, binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE(chunk)))
	return buf.Bytes()
}

func TestFitImage(t *testing.T) {
	src := encodeJPEG(t, noiseImage(400, 200), 100)
	for _, tt := range []struct {
		name         string
		limits       FitLimits
		wantChanged  bool
		wantW, wantH int
	}{
		{"no limits", FitLimits{Quality: 80}, false, 400, 200},
		{"within all limits", FitLimits{MaxWidth: 400, MaxHeight: 400, MaxBytes: int64(len(src)), Quality: 80}, false, 400, 200},
		{"resolution limit scales proportionally", FitLimits{MaxWidth: 300, MaxHeight: 300, Quality: 80}, true, 300, 150},
		{"height-only limit", FitLimits{MaxHeight: 100, Quality: 80}, true, 200, 100},
		{"tighter side wins", FitLimits{MaxWidth: 300, MaxHeight: 50, Quality: 80}, true, 100, 50},
		{"size limit re-encodes at full resolution", FitLimits{MaxBytes: int64(len(src)) - 1, Quality: 60}, true, 400, 200},
		{"both limits in one pass", FitLimits{MaxWidth: 200, MaxHeight: 200, MaxBytes: 1, Quality: 60}, true, 200, 100},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out, changed, err := FitImage(src, tt.limits)
			require.NoError(t, err)
			assert.Equal(t, tt.wantChanged, changed)
			if !tt.wantChanged {
				assert.Equal(t, src, out)
			}
			w, h := jpegSize(t, out)
			assert.Equal(t, tt.wantW, w)
			assert.Equal(t, tt.wantH, h)
		})
	}

	q100 := encodeJPEG(t, noiseImage(300, 200), 100)
	low, _, err := FitImage(q100, FitLimits{MaxBytes: 1, Quality: 30})
	require.NoError(t, err)
	high, _, err := FitImage(q100, FitLimits{MaxBytes: 1, Quality: 95})
	require.NoError(t, err)
	assert.Less(t, len(low), len(high))
	assert.Less(t, len(high), len(q100))

	q50 := encodeJPEG(t, noiseImage(300, 200), 50)
	out, changed, err := FitImage(q50, FitLimits{MaxBytes: 1, Quality: 95})
	require.NoError(t, err)
	assert.False(t, changed)
	assert.Equal(t, q50, out)

	var pngBuf bytes.Buffer
	require.NoError(t, png.Encode(&pngBuf, noiseImage(200, 150)))
	out, changed, err = FitImage(pngBuf.Bytes(), FitLimits{MaxWidth: 100, Quality: 80})
	require.NoError(t, err)
	assert.True(t, changed)
	w, h := jpegSize(t, out)
	assert.Equal(t, 100, w)
	assert.Equal(t, 75, h)
}

func TestFitImage_Errors(t *testing.T) {
	noisy := encodeJPEG(t, noiseImage(200, 100), 100)
	var huge, unencodable bytes.Buffer
	require.NoError(t, png.Encode(&huge, image.NewGray(image.Rect(0, 0, 6000, 5000))))
	require.NoError(t, png.Encode(&unencodable, image.NewGray(image.Rect(0, 0, 1<<16, 1))))

	for _, tt := range []struct {
		name    string
		data    []byte
		wantErr string
	}{
		{"undecodable header", []byte("not an image at all"), "decode image header"},
		{"above pixel limit", huge.Bytes(), "pixel limit"},
		{"header claiming huge dimensions", pngHeaderOnly(t, 100000, 100000), "pixel limit"},
		{"corrupt body", noisy[:len(noisy)/2], "decode image"},
		{"too large to encode as JPEG", unencodable.Bytes(), "encode image"},
	} {
		out, changed, err := FitImage(tt.data, FitLimits{MaxBytes: 1, Quality: 80})
		assert.ErrorContains(t, err, tt.wantErr, tt.name)
		assert.False(t, changed, tt.name)
		assert.Equal(t, tt.data, out, tt.name)
	}
}

func TestFitDimensions(t *testing.T) {
	for _, tt := range []struct{ w, h, maxW, maxH, wantW, wantH int }{
		{4000, 2000, 3000, 3000, 3000, 1500},
		{2000, 4000, 3000, 3000, 1500, 3000},
		{2000, 1000, 3000, 3000, 2000, 1000},
		{4000, 2000, 0, 0, 4000, 2000},
		{3557, 2521, 2560, 0, 2560, 1814},
		{1, 65535, 0, 100, 1, 100},
		{65535, 1, 100, 0, 100, 1},
	} {
		w, h := fitDimensions(tt.w, tt.h, tt.maxW, tt.maxH)
		assert.Equal(t, [2]int{tt.wantW, tt.wantH}, [2]int{w, h})
	}
}
