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

	for _, cfg := range []*Config{{MaxImageWidth: 3000}, {MaxImageHeight: 3000}} {
		assert.True(t, (&Downloader{config: cfg}).shouldCompressImage(MediaTypeCover, nil), "a resolution limit alone enables it")
	}
}

// A poster cropped from the cover keeps the downloaded source untouched (crop
// bounds are bound to its fingerprint), but the crop it installs obeys the
// configured limits.
func TestDownloadPoster_AppliesImageLimitsToCrop(t *testing.T) {
	original := noisyJPEG(t, 1200, 800)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(original)
	}))
	defer server.Close()

	fs := newMemFS()
	d := NewDownloader(server.Client(), fs, &Config{
		DownloadPoster:    true,
		MaxImageWidth:     200,
		MaxImageHeight:    200,
		ImageQuality:      80,
		MediaFormatConfig: organizer.MediaFormatConfig{PosterFormat: "<ID>-poster.jpg"},
	}, nil)
	movie := &models.Movie{ID: "STAR-500", Poster: models.PosterState{CoverURL: server.URL + "/pac_a.jpg", ShouldCropPoster: true}}

	result, err := d.downloadPoster(context.Background(), movie, "/out", nil)
	require.NoError(t, err)
	require.True(t, result.Downloaded)

	saved, err := afero.ReadFile(fs, result.LocalPath)
	require.NoError(t, err)
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(saved))
	require.NoError(t, err)
	assert.LessOrEqual(t, cfg.Width, 200)
	assert.LessOrEqual(t, cfg.Height, 200)
	entries, err := afero.ReadDir(fs, "/out")
	require.NoError(t, err)
	for _, e := range entries {
		assert.NotContains(t, e.Name(), ".tmp", "no crop or compression scratch is left behind")
	}
}

func TestDownloadCover_AppliesImageLimits(t *testing.T) {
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
		MaxImageWidth:     320,
		MaxImageHeight:    320,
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
	assert.EqualValues(t, len(saved), result.Size)
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(saved))
	require.NoError(t, err)
	// 640x480 fit into a 320x320 box in the same single encode.
	assert.Equal(t, 320, cfg.Width)
	assert.Equal(t, 240, cfg.Height)
}

// faultyFs injects failures into the compression staging claim: the
// exclusive create itself, or the claimed file's Write or Close.
type faultyFs struct {
	afero.Fs
	fail string // "claim", "write", "close" or "swap"
	swap string // with fail=="swap": path replaced by a foreign file at claim time
}

func (f *faultyFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if flag&os.O_EXCL == 0 {
		return f.Fs.OpenFile(name, flag, perm)
	}
	if f.fail == "claim" {
		return nil, errors.New("read-only filesystem")
	}
	if f.fail == "swap" {
		// Another writer replaces the old stage after it was read.
		if err := f.Fs.Remove(f.swap); err != nil {
			return nil, err
		}
		if err := afero.WriteFile(f.Fs, f.swap, []byte("foreign occupant"), 0o600); err != nil {
			return nil, err
		}
	}
	file, err := f.Fs.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	return &faultyFile{File: file, fail: f.fail}, nil
}

type faultyFile struct {
	afero.File
	fail string
}

func (f *faultyFile) Write(p []byte) (int, error) {
	if f.fail == "write" {
		return 0, errors.New("disk full")
	}
	return f.File.Write(p)
}

func (f *faultyFile) Stat() (os.FileInfo, error) {
	if f.fail == "stat" {
		return nil, errors.New("stat failed")
	}
	return f.File.Stat()
}

func (f *faultyFile) Close() error {
	err := f.File.Close()
	if f.fail == "close" {
		return errors.New("close failed")
	}
	return err
}

func TestCompressDownloadedImage(t *testing.T) {
	big := noisyJPEG(t, 320, 240)
	const maxKB = 10
	const staged = "/out/cover.jpg.staged.tmp"
	require.Greater(t, len(big), maxKB*1024)
	notImage := bytes.Repeat([]byte("x"), maxKB*1024+1)
	small := noisyJPEG(t, 120, 16)
	require.Less(t, len(small), maxKB*1024)

	tests := []struct {
		name     string
		data     []byte
		missing  bool
		fail     string
		dest     string // destination path; default /out/cover.jpg
		written  int64  // reported download size; default len(data)
		maxWidth int    // resolution limit; default none
		wantSame bool   // original staging file is kept and returned untouched
	}{
		{name: "already within budget", data: []byte("small"), wantSame: true},
		{name: "within size and resolution limits", data: small, maxWidth: 320, wantSame: true},
		{name: "resolution limit alone triggers on a small file", data: small, maxWidth: 60},
		{name: "unreadable staged file", data: big, missing: true, wantSame: true},
		{name: "not an image", data: notImage, wantSame: true},
		{name: "non-JPEG destination name", data: big, dest: "/out/cover.png", wantSame: true},
		{name: "input above the in-memory limit", data: big, written: maxCompressInputBytes + 1, wantSame: true},
		{name: "staging claim fails", data: big, fail: "claim", wantSame: true},
		{name: "staging write fails", data: big, fail: "write", wantSame: true},
		{name: "staging close fails", data: big, fail: "close", wantSame: true},
		{name: "staging stat fails", data: big, fail: "stat", wantSame: true},
		{name: "compressed into a new staging file", data: big},
		{name: "substituted old stage is not deleted", data: big, fail: "swap"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := newMemFS()
			if !tt.missing {
				require.NoError(t, afero.WriteFile(base, staged, tt.data, 0o600))
			}
			d := &Downloader{fs: &faultyFs{Fs: base, fail: tt.fail, swap: staged}, config: &Config{MaxImageWidth: tt.maxWidth, MaxImageSizeKB: maxKB, ImageQuality: 80}}

			dest := "/out/cover.jpg"
			if tt.dest != "" {
				dest = tt.dest
			}
			written := int64(len(tt.data))
			if tt.written != 0 {
				written = tt.written
			}
			gotPath, gotSize, gotIdentity := d.compressDownloadedImage(staged, dest, written, "http://example.test/cover.jpg")

			if tt.wantSame {
				assert.Equal(t, staged, gotPath)
				assert.Equal(t, written, gotSize)
				assert.False(t, gotIdentity.known, "no new staging file, no identity")
				if !tt.missing {
					saved, err := afero.ReadFile(base, staged)
					require.NoError(t, err)
					assert.Equal(t, tt.data, saved, "original staging bytes untouched")
				}
				// No stray compression stage is left behind.
				entries, _ := afero.ReadDir(base, "/out")
				for _, e := range entries {
					assert.Equal(t, "cover.jpg.staged.tmp", e.Name())
				}
				return
			}
			assert.NotEqual(t, staged, gotPath)
			assert.True(t, gotIdentity.known, "the new staging file's identity comes from its write handle")
			assert.Equal(t, gotSize, gotIdentity.size)
			if tt.fail == "swap" {
				occupant, err := afero.ReadFile(base, staged)
				require.NoError(t, err)
				assert.Equal(t, "foreign occupant", string(occupant), "a substituted stage is left in place")
			} else {
				exists, err := afero.Exists(base, staged)
				require.NoError(t, err)
				assert.False(t, exists, "original staging file removed after success")
			}
			saved, err := afero.ReadFile(base, gotPath)
			require.NoError(t, err)
			assert.EqualValues(t, len(saved), gotSize)
			_, err = jpeg.DecodeConfig(bytes.NewReader(saved))
			assert.NoError(t, err)
		})
	}
}

// brokenFile fails Stat or Read on an otherwise valid file.
type brokenFile struct {
	afero.File
	fail string // "stat" or "read"
}

func (f *brokenFile) Stat() (os.FileInfo, error) {
	if f.fail == "stat" {
		return nil, errors.New("stat failed")
	}
	return f.File.Stat()
}

func (f *brokenFile) Read(p []byte) (int, error) {
	if f.fail == "read" {
		return 0, errors.New("read failed")
	}
	return f.File.Read(p)
}

type brokenOpenFs struct {
	afero.Fs
	fail string
}

func (f *brokenOpenFs) Open(name string) (afero.File, error) {
	file, err := f.Fs.Open(name)
	if err != nil {
		return nil, err
	}
	return &brokenFile{File: file, fail: f.fail}, nil
}

func TestReadStagedImage(t *testing.T) {
	base := newMemFS()
	require.NoError(t, afero.WriteFile(base, "/staged.tmp", []byte("0123456789"), 0o600))

	data, id, err := readStagedImage(base, "/staged.tmp")
	require.NoError(t, err)
	assert.Equal(t, "0123456789", string(data))
	assert.True(t, destStillHoldsInstalledObject(base, "/staged.tmp", id))

	for _, fail := range []string{"stat", "read"} {
		_, _, err := readStagedImage(&brokenOpenFs{Fs: base, fail: fail}, "/staged.tmp")
		assert.ErrorContains(t, err, fail+" failed")
	}

	_, _, err = readStagedImage(base, "/missing.tmp")
	assert.Error(t, err)

	old := maxCompressInputBytes
	maxCompressInputBytes = 4
	t.Cleanup(func() { maxCompressInputBytes = old })
	_, _, err = readStagedImage(base, "/staged.tmp")
	assert.ErrorContains(t, err, "compression input limit")
}
