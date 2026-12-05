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

func TestFitImage(t *testing.T) {
	src := encodeJPEG(t, noiseImage(400, 200), 100)

	tests := []struct {
		name        string
		limits      FitLimits
		wantChanged bool
		wantW       int
		wantH       int
	}{
		{name: "no limits", limits: FitLimits{Quality: 80}, wantW: 400, wantH: 200},
		{name: "within all limits", limits: FitLimits{MaxWidth: 400, MaxHeight: 400, MaxBytes: int64(len(src)), Quality: 80}, wantW: 400, wantH: 200},
		{name: "resolution limit scales proportionally", limits: FitLimits{MaxWidth: 300, MaxHeight: 300, Quality: 80}, wantChanged: true, wantW: 300, wantH: 150},
		{name: "height-only limit", limits: FitLimits{MaxHeight: 100, Quality: 80}, wantChanged: true, wantW: 200, wantH: 100},
		{name: "tighter side wins", limits: FitLimits{MaxWidth: 300, MaxHeight: 50, Quality: 80}, wantChanged: true, wantW: 100, wantH: 50},
		{name: "size limit re-encodes at full resolution", limits: FitLimits{MaxBytes: int64(len(src)) - 1, Quality: 60}, wantChanged: true, wantW: 400, wantH: 200},
		{name: "both limits in one pass", limits: FitLimits{MaxWidth: 200, MaxHeight: 200, MaxBytes: 1, Quality: 60}, wantChanged: true, wantW: 200, wantH: 100},
	}
	for _, tt := range tests {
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
}

func TestFitImage_QualityControlsSize(t *testing.T) {
	src := encodeJPEG(t, noiseImage(300, 200), 100)
	low, _, err := FitImage(src, FitLimits{MaxBytes: 1, Quality: 30})
	require.NoError(t, err)
	high, _, err := FitImage(src, FitLimits{MaxBytes: 1, Quality: 95})
	require.NoError(t, err)
	assert.Less(t, len(low), len(high))
	assert.Less(t, len(high), len(src), "q95 is still smaller than the q100 source")
}

func TestFitImage_SizeOnlyReencodeNeverGrows(t *testing.T) {
	src := encodeJPEG(t, noiseImage(300, 200), 50)
	out, changed, err := FitImage(src, FitLimits{MaxBytes: 1, Quality: 95})
	require.NoError(t, err)
	assert.False(t, changed)
	assert.Equal(t, src, out)
}

func TestFitImage_PNGBecomesJPEG(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, noiseImage(200, 150)))
	out, changed, err := FitImage(buf.Bytes(), FitLimits{MaxWidth: 100, Quality: 80})
	require.NoError(t, err)
	assert.True(t, changed)
	w, h := jpegSize(t, out)
	assert.Equal(t, 100, w)
	assert.Equal(t, 75, h)
}

func TestFitImage_Errors(t *testing.T) {
	noisy := encodeJPEG(t, noiseImage(200, 100), 100)

	var huge bytes.Buffer
	require.NoError(t, png.Encode(&huge, image.NewGray(image.Rect(0, 0, 6000, 5000))))
	var unencodable bytes.Buffer
	require.NoError(t, png.Encode(&unencodable, image.NewGray(image.Rect(0, 0, 1<<16, 1))))

	tests := []struct {
		name    string
		data    []byte
		wantErr string
	}{
		{name: "undecodable header", data: []byte("not an image at all"), wantErr: "decode image header"},
		{name: "above the pixel limit", data: huge.Bytes(), wantErr: "pixel limit"},
		{name: "header claiming huge dimensions", data: pngHeaderOnly(t, 100000, 100000), wantErr: "pixel limit"},
		{name: "corrupt body after a valid header", data: noisy[:len(noisy)/2], wantErr: "decode image"},
		{name: "too large to encode as JPEG", data: unencodable.Bytes(), wantErr: "encode image"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, changed, err := FitImage(tt.data, FitLimits{MaxBytes: 1, Quality: 80})
			assert.ErrorContains(t, err, tt.wantErr)
			assert.False(t, changed)
			assert.Equal(t, tt.data, out)
		})
	}
}

func TestFitDimensions(t *testing.T) {
	tests := []struct {
		w, h, maxW, maxH int
		wantW, wantH     int
	}{
		{4000, 2000, 3000, 3000, 3000, 1500},
		{2000, 4000, 3000, 3000, 1500, 3000},
		{2000, 1000, 3000, 3000, 2000, 1000}, // never scales up
		{4000, 2000, 0, 0, 4000, 2000},       // unlimited
		{3557, 2521, 2560, 0, 2560, 1814},    // width only, rounded
		{1, 65535, 0, 100, 1, 100},           // collapsed side stays at least 1px
		{65535, 1, 100, 0, 100, 1},
	}
	for _, tt := range tests {
		w, h := fitDimensions(tt.w, tt.h, tt.maxW, tt.maxH)
		assert.Equal(t, tt.wantW, w, "%dx%d in %dx%d", tt.w, tt.h, tt.maxW, tt.maxH)
		assert.Equal(t, tt.wantH, h, "%dx%d in %dx%d", tt.w, tt.h, tt.maxW, tt.maxH)
	}
}

// pngHeaderOnly returns a PNG signature and IHDR chunk declaring w x h, enough
// for image.DecodeConfig but with no pixel data.
func pngHeaderOnly(t *testing.T, w, h uint32) []byte {
	t.Helper()
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], w)
	binary.BigEndian.PutUint32(ihdr[4:], h)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 2 // RGB
	var buf bytes.Buffer
	buf.WriteString("\x89PNG\r\n\x1a\n")
	require.NoError(t, binary.Write(&buf, binary.BigEndian, uint32(len(ihdr))))
	chunk := append([]byte("IHDR"), ihdr...)
	buf.Write(chunk)
	require.NoError(t, binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE(chunk)))
	return buf.Bytes()
}
