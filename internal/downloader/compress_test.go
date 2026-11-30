package downloader

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// noisyJPEG returns a high-quality JPEG of random pixels, which compresses
// poorly and so reliably exceeds small byte budgets.
func noisyJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	rng := rand.New(rand.NewSource(1))
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(rng.Intn(256)), uint8(rng.Intn(256)), uint8(rng.Intn(256)), 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: 100}))
	return buf.Bytes()
}

func TestShouldCompressImage(t *testing.T) {
	on := &Downloader{config: &Config{MaxImageSizeKB: 100, ImageQuality: 85}}
	off := &Downloader{config: &Config{}}

	assert.True(t, on.shouldCompressImage(MediaTypeCover, nil))
	assert.True(t, on.shouldCompressImage(MediaTypePoster, []any{true}))
	assert.True(t, on.shouldCompressImage(MediaTypeExtrafanart, nil))
	assert.False(t, on.shouldCompressImage(MediaTypeTrailer, nil))
	assert.False(t, on.shouldCompressImage(MediaTypeActress, nil))
	assert.False(t, on.shouldCompressImage(MediaTypePoster, []any{true, skipImageCompression{}}))
	assert.False(t, off.shouldCompressImage(MediaTypeCover, nil))
}

func TestDownloadCover_CompressesToConfiguredSize(t *testing.T) {
	original := noisyJPEG(t, 640, 480)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(original)
	}))
	defer server.Close()

	const maxKB = 40
	require.Greater(t, len(original), maxKB*1024)
	fs := newMemFS()
	d := NewDownloader(server.Client(), fs, &Config{
		DownloadCover:     true,
		MaxImageSizeKB:    maxKB,
		ImageQuality:      80,
		MediaFormatConfig: organizer.MediaFormatConfig{FanartFormat: "<ID>-fanart.jpg"},
	}, nil)
	movie := &models.Movie{ID: "STAR-835", Poster: models.PosterState{CoverURL: server.URL + "/cover.jpg"}}

	result, err := d.downloadCover(context.Background(), movie, "/out", nil)
	require.NoError(t, err)
	require.True(t, result.Downloaded)

	saved, err := afero.ReadFile(fs, result.LocalPath)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(saved), maxKB*1024)
	assert.EqualValues(t, len(saved), result.Size)
	_, err = jpeg.Decode(bytes.NewReader(saved))
	assert.NoError(t, err)
}

// failingWriteFs fails the first truncating open, simulating a write error
// after the staged image was read.
type failingWriteFs struct {
	afero.Fs
	failures int
}

func (f *failingWriteFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if flag&os.O_TRUNC != 0 && f.failures > 0 {
		f.failures--
		return nil, errors.New("disk full")
	}
	return f.Fs.OpenFile(name, flag, perm)
}

func TestCompressDownloadedImage(t *testing.T) {
	big := noisyJPEG(t, 320, 240)
	const maxKB = 10
	require.Greater(t, len(big), maxKB*1024)

	tests := []struct {
		name      string
		data      []byte
		missing   bool
		failures  int
		wantSize  int64
		wantBytes []byte
	}{
		{name: "already within budget", data: []byte("small"), wantSize: 5, wantBytes: []byte("small")},
		{name: "unreadable staged file", data: big, missing: true, wantSize: int64(len(big))},
		{name: "not an image", data: bytes.Repeat([]byte("x"), maxKB*1024+1), wantSize: maxKB*1024 + 1},
		{name: "write fails then restore succeeds", data: big, failures: 1, wantSize: int64(len(big)), wantBytes: big},
		{name: "write and restore fail", data: big, failures: 2, wantSize: int64(len(big))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := newMemFS()
			if !tt.missing {
				require.NoError(t, afero.WriteFile(base, "/staged.tmp", tt.data, 0o600))
			}
			fs := &failingWriteFs{Fs: base, failures: tt.failures}
			d := &Downloader{fs: fs, config: &Config{MaxImageSizeKB: maxKB, ImageQuality: 80}}

			got := d.compressDownloadedImage("/staged.tmp", int64(len(tt.data)), "http://example.test/cover.jpg")

			assert.Equal(t, tt.wantSize, got)
			if tt.wantBytes != nil {
				saved, err := afero.ReadFile(base, "/staged.tmp")
				require.NoError(t, err)
				assert.Equal(t, tt.wantBytes, saved)
			}
		})
	}
}
