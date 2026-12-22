package imageutil

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/image/draw"
)

//go:embed testdata/*
var testdataFS embed.FS

const cropFixtureMagic = "JV-CROP-RGB-V1"

type cropFixtureImage struct{ image.Image }

func cropFixtureConfig(r io.Reader) (image.Config, error) {
	header := make([]byte, len(cropFixtureMagic)+2)
	if _, err := io.ReadFull(r, header); err != nil {
		return image.Config{}, err
	}
	if string(header[:len(cropFixtureMagic)]) != cropFixtureMagic {
		return image.Config{}, fmt.Errorf("invalid crop fixture signature")
	}
	return image.Config{ColorModel: color.RGBAModel, Width: int(header[len(cropFixtureMagic)]), Height: int(header[len(cropFixtureMagic)+1])}, nil
}

func decodeCropFixture(r io.Reader) (image.Image, error) {
	cfg, err := cropFixtureConfig(r)
	if err != nil {
		return nil, err
	}
	pixels := make([]byte, cfg.Width*cfg.Height*3)
	if _, err := io.ReadFull(r, pixels); err != nil {
		return nil, err
	}
	img := image.NewRGBA(image.Rect(0, 0, cfg.Width, cfg.Height))
	for y := 0; y < cfg.Height; y++ {
		for x := 0; x < cfg.Width; x++ {
			i := (y*cfg.Width + x) * 3
			img.SetRGBA(x, y, color.RGBA{R: pixels[i], G: pixels[i+1], B: pixels[i+2], A: 255})
		}
	}
	return cropFixtureImage{Image: img}, nil
}

func init() {
	image.RegisterFormat("javinizer-crop-rgb-v1", cropFixtureMagic, decodeCropFixture, cropFixtureConfig)
}

func cropFixtureBytes(width, height int) []byte {
	data := append([]byte(cropFixtureMagic), byte(width), byte(height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			data = append(data, byte(12*x), byte(18*y), 90)
		}
	}
	return data
}

func solidJPEGBytes(t testing.TB, w, h int, col color.Color, quality int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.NewUniform(col), image.Point{}, draw.Src)
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}))
	return buf.Bytes()
}

func createTestImage(t testing.TB, fs afero.Fs, path string, w, h int, col color.Color) {
	t.Helper()
	require.NoError(t, afero.WriteFile(fs, path, solidJPEGBytes(t, w, h, col, 95), 0o644))
}

func decodeTestImageDimensions(t *testing.T, fs afero.Fs, path string) (int, int) {
	t.Helper()
	f, err := fs.Open(path)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	img, _, err := image.Decode(f)
	require.NoError(t, err)
	return img.Bounds().Dx(), img.Bounds().Dy()
}

type hookFile struct {
	afero.File
	writeErr, statErr error
}

func (f *hookFile) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return f.File.Write(p)
}

func (f *hookFile) Stat() (os.FileInfo, error) {
	if f.statErr != nil {
		return nil, f.statErr
	}
	return f.File.Stat()
}

type hookFs struct {
	afero.Fs
	createErr, writeErr, fileStatErr, fsStatErr error
	fsStatFailPath                              string
}

func (f *hookFs) Create(name string) (afero.File, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	inner, err := f.Fs.Create(name)
	if err != nil {
		return nil, err
	}
	return &hookFile{File: inner, writeErr: f.writeErr, statErr: f.fileStatErr}, nil
}

func (f *hookFs) Stat(name string) (os.FileInfo, error) {
	if f.fsStatErr != nil && name == f.fsStatFailPath {
		return nil, f.fsStatErr
	}
	return f.Fs.Stat(name)
}

func TestConstantsAndImageDimensions(t *testing.T) {
	assert.Equal(t, 0, DefaultMaxPosterHeight)
	assert.Equal(t, 1.2, LandscapeAspectRatioThreshold)

	fs := afero.NewMemMapFs()
	createTestImage(t, fs, "/ok.jpg", 640, 480, color.RGBA{128, 128, 128, 255})
	require.NoError(t, afero.WriteFile(fs, "/garbage.jpg", []byte("not an image"), 0o644))

	w, h, err := ImageDimensions(fs, "/ok.jpg")
	require.NoError(t, err)
	assert.Equal(t, [2]int{640, 480}, [2]int{w, h})

	_, _, err = ImageDimensions(fs, "/nope.jpg")
	assert.Error(t, err)
	_, _, err = ImageDimensions(fs, "/garbage.jpg")
	assert.Error(t, err)
}

func TestCropPosterFromCover(t *testing.T) {
	for _, tt := range []struct {
		name           string
		w, h, maxH     int
		checkAspect    bool
		checkMaxHeight bool
	}{
		{"landscape", 1500, 1000, 500, true, true},
		{"wide landscape", 2000, 1000, 500, true, true},
		{"square", 1000, 1000, 500, true, true},
		{"portrait", 600, 900, 500, true, true},
		{"tall landscape resize", 1800, 1200, 500, true, true},
		{"small landscape", 300, 200, 500, true, false},
		{"minimal 1x1", 1, 1, 0, false, false},
		{"minimal 1x2", 1, 2, 500, false, false},
		{"minimal 2x1", 2, 1, 500, false, false},
		{"threshold 1.2", 1200, 1000, 500, false, true},
		{"below threshold", 1190, 1000, 500, false, true},
		{"above threshold", 1210, 1000, 500, false, true},
		{"tall portrait resize", 400, 800, 500, false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fs := afero.NewMemMapFs()
			createTestImage(t, fs, "/cover.jpg", tt.w, tt.h, color.RGBA{100, 150, 200, 255})
			_, err := CropPosterFromCover(fs, "/cover.jpg", "/poster.jpg", tt.maxH)
			require.NoError(t, err)

			pw, ph := decodeTestImageDimensions(t, fs, "/poster.jpg")
			assert.GreaterOrEqual(t, pw, 1)
			assert.GreaterOrEqual(t, ph, 1)
			if tt.checkMaxHeight {
				assert.LessOrEqual(t, ph, tt.maxH)
			}
			if tt.checkAspect {
				posterAspect := float64(pw) / float64(ph)
				if float64(tt.w)/float64(tt.h) > LandscapeAspectRatioThreshold {
					want := (float64(tt.w) * 0.472) / float64(tt.h)
					assert.InDelta(t, want, posterAspect, want*0.10)
				} else {
					assert.InDelta(t, 2.0/3.0, posterAspect, (2.0/3.0)*0.05)
				}
			}
		})
	}
}

func TestCropPosterFromCover_MaxPosterHeight(t *testing.T) {
	fs := afero.NewMemMapFs()
	createTestImage(t, fs, "/cover.jpg", 2184, 1468, color.RGBA{60, 90, 140, 255})
	for _, tc := range []struct{ maxH, wantW, wantH int }{
		{500, 351, 500}, {0, 1032, 1468}, {1000, 702, 1000},
	} {
		posterPath := fmt.Sprintf("/poster_%d.jpg", tc.maxH)
		_, err := CropPosterFromCover(fs, "/cover.jpg", posterPath, tc.maxH)
		require.NoError(t, err)
		w, h := decodeTestImageDimensions(t, fs, posterPath)
		assert.Equal(t, [2]int{tc.wantW, tc.wantH}, [2]int{w, h})
	}
}

func TestCropPosterFromCover_Errors(t *testing.T) {
	for _, tt := range []struct {
		name, fixture string
		raw           []byte
		wantErr       string
	}{
		{"nonexistent", "", nil, "failed to open cover image"},
		{"invalid bytes", "", []byte("not an image"), "failed to decode cover image"},
		{"corrupt JPEG", "corrupt_header.jpg", nil, "failed to decode cover image"},
		{"text as image", "text_as_image.jpg", nil, "failed to decode cover image"},
		{"empty file", "empty_file.jpg", nil, "failed to decode cover image"},
		{"invalid PNG", "invalid_png.png", nil, "failed to decode cover image"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fs := afero.NewMemMapFs()
			if tt.fixture != "" {
				data, err := testdataFS.ReadFile("testdata/" + tt.fixture)
				require.NoError(t, err)
				require.NoError(t, afero.WriteFile(fs, "/cover.jpg", data, 0o644))
			} else if tt.raw != nil {
				require.NoError(t, afero.WriteFile(fs, "/cover.jpg", tt.raw, 0o644))
			}
			_, err := CropPosterFromCover(fs, "/cover.jpg", "/poster.jpg", 500)
			require.ErrorContains(t, err, tt.wantErr)
			_, statErr := fs.Stat("/poster.jpg")
			assert.True(t, os.IsNotExist(statErr))
		})
	}
	fs := afero.NewMemMapFs()
	for _, data := range [][]byte{[]byte("not an image"), nil, cropFixtureBytes(0, 3)} {
		_, err := CropPosterFromCoverReader(fs, bytes.NewReader(data), "/out.jpg", 0)
		require.Error(t, err)
	}
}

func TestCropPosterWithBounds(t *testing.T) {
	t.Parallel()
	fs := afero.NewMemMapFs()
	img := image.NewRGBA(image.Rect(0, 0, 100, 100))
	draw.Draw(img, image.Rect(0, 0, 50, 50), image.NewUniform(color.RGBA{R: 255, A: 255}), image.Point{}, draw.Src)
	draw.Draw(img, image.Rect(50, 0, 100, 50), image.NewUniform(color.RGBA{G: 255, A: 255}), image.Point{}, draw.Src)
	draw.Draw(img, image.Rect(0, 50, 50, 100), image.NewUniform(color.RGBA{B: 255, A: 255}), image.Point{}, draw.Src)
	draw.Draw(img, image.Rect(50, 50, 100, 100), image.NewUniform(color.RGBA{R: 255, G: 255, A: 255}), image.Point{}, draw.Src)
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}))
	require.NoError(t, afero.WriteFile(fs, "/quad.jpg", buf.Bytes(), 0o644))

	_, err := CropPosterWithBounds(fs, "/quad.jpg", "/top_right.jpg", 50, 0, 100, 50, 500)
	require.NoError(t, err)
	f, err := fs.Open("/top_right.jpg")
	require.NoError(t, err)
	outImg, _, err := image.Decode(f)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	assert.Equal(t, image.Rect(0, 0, 50, 50), outImg.Bounds())
	r, g, b, _ := outImg.At(25, 25).RGBA()
	assert.True(t, r < 15000 && g > 45000 && b < 15000)

	_, err = CropPosterWithBounds(fs, "/quad.jpg", "/bottom_right.jpg", 50, 50, 100, 100, 500)
	require.NoError(t, err)
	w, h := decodeTestImageDimensions(t, fs, "/bottom_right.jpg")
	assert.Equal(t, [2]int{50, 50}, [2]int{w, h})

	createTestImage(t, fs, "/narrow.jpg", 1, 1000, color.RGBA{100, 100, 100, 255})
	_, err = CropPosterWithBounds(fs, "/narrow.jpg", "/narrow-poster.jpg", 0, 0, 1, 1000, 100)
	require.NoError(t, err)
	w, h = decodeTestImageDimensions(t, fs, "/narrow-poster.jpg")
	assert.Equal(t, [2]int{1, 100}, [2]int{w, h})

	createTestImage(t, fs, "/cover.jpg", 200, 100, color.RGBA{R: 200, A: 255})
	_, err = CropPosterWithBounds(fs, "/nonexistent.jpg", "/p.jpg", 0, 0, 100, 100, 500)
	require.ErrorContains(t, err, "failed to open")
	_, err = CropPosterWithBoundsReader(fs, bytes.NewReader([]byte("bad")), "/p.jpg", 0, 0, 10, 10, 0)
	require.ErrorContains(t, err, "failed to decode")

	for _, tt := range []struct {
		left, top, right, bot int
		wantErr               string
	}{
		{-1, 0, 100, 100, "crop bounds out of range"},
		{0, 0, 300, 100, "crop bounds out of range"},
		{50, 0, 50, 100, "invalid crop bounds"},
		{100, 0, 50, 100, "invalid crop bounds"},
		{0, 80, 100, 80, "invalid crop bounds"},
	} {
		_, err := CropPosterWithBounds(fs, "/cover.jpg", "/p.jpg", tt.left, tt.top, tt.right, tt.bot, 500)
		require.ErrorContains(t, err, tt.wantErr)
	}
}

func TestCropRegisteredFormat(t *testing.T) {
	encoded := cropFixtureBytes(16, 12)
	for _, tc := range []struct {
		name      string
		w, h, top int
		crop      func(afero.Fs, string, string) (os.FileInfo, error)
	}{
		{"path automatic", 8, 12, 0, func(fs afero.Fs, src, dst string) (os.FileInfo, error) {
			return CropPosterFromCover(fs, src, dst, 0)
		}},
		{"bound reader resized", 4, 6, 0, func(fs afero.Fs, _, dst string) (os.FileInfo, error) {
			return CropPosterFromCoverReader(fs, bytes.NewReader(encoded), dst, 6)
		}},
		{"bound reader explicit", 8, 8, 2, func(fs afero.Fs, _, dst string) (os.FileInfo, error) {
			return CropPosterWithBoundsReader(fs, bytes.NewReader(encoded), dst, 8, 2, 16, 10, 0)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			src, dst := filepath.Join(root, "source.rgb"), filepath.Join(root, "poster.jpg")
			require.NoError(t, os.WriteFile(src, encoded, 0o600))

			written, err := tc.crop(afero.NewOsFs(), src, dst)
			require.NoError(t, err)
			actual, err := os.Stat(dst)
			require.NoError(t, err)
			require.True(t, os.SameFile(written, actual))

			output, err := os.ReadFile(dst)
			require.NoError(t, err)
			decoded, err := jpeg.Decode(bytes.NewReader(output))
			require.NoError(t, err)
			require.Equal(t, image.Rect(0, 0, tc.w, tc.h), decoded.Bounds())

			refH := 12
			if tc.top != 0 {
				refH = 8
			}
			ref := image.NewRGBA(image.Rect(0, 0, 8, refH))
			for y := 0; y < refH; y++ {
				for x := 0; x < 8; x++ {
					ref.SetRGBA(x, y, color.RGBA{R: uint8((x + 8) * 12), G: uint8((y + tc.top) * 18), B: 90, A: 255})
				}
			}
			if tc.w == 4 {
				resized := image.NewRGBA(image.Rect(0, 0, 4, 6))
				draw.BiLinear.Scale(resized, resized.Bounds(), ref, ref.Bounds(), draw.Over, nil)
				ref = resized
			}
			var expectedJPEG bytes.Buffer
			require.NoError(t, jpeg.Encode(&expectedJPEG, ref, &jpeg.Options{Quality: 95}))
			require.Equal(t, expectedJPEG.Bytes(), output)
			retained, err := os.ReadFile(src)
			require.NoError(t, err)
			require.Equal(t, encoded, retained)
		})
	}

	for _, size := range []image.Point{{X: 0, Y: 3}, {X: 4, Y: 0}} {
		root := t.TempDir()
		src, dst := filepath.Join(root, "empty.rgb"), filepath.Join(root, "existing.jpg")
		sentinel := []byte("preexisting poster must not be truncated")
		require.NoError(t, os.WriteFile(src, cropFixtureBytes(size.X, size.Y), 0o600))
		require.NoError(t, os.WriteFile(dst, sentinel, 0o600))
		before, err := os.Stat(dst)
		require.NoError(t, err)

		written, err := CropPosterFromCover(afero.NewOsFs(), src, dst, 0)
		require.ErrorContains(t, err, fmt.Sprintf("invalid image dimensions: %dx%d", size.X, size.Y))
		require.Nil(t, written)
		after, err := os.Stat(dst)
		require.NoError(t, err)
		require.True(t, os.SameFile(before, after))
		gotDst, err := os.ReadFile(dst)
		require.NoError(t, err)
		require.Equal(t, sentinel, gotDst)
	}
}

func TestCropPosterIdentityAndWriteFailures(t *testing.T) {
	osFs := afero.NewOsFs()
	dir := t.TempDir()
	cover, poster := filepath.Join(dir, "cover.jpg"), filepath.Join(dir, "poster.jpg")
	createTestImage(t, osFs, cover, 1000, 600, color.White)
	info, err := CropPosterFromCover(osFs, cover, poster, 0)
	require.NoError(t, err)
	onDisk, err := os.Lstat(poster)
	require.NoError(t, err)
	require.True(t, os.SameFile(info, onDisk))
	require.Equal(t, onDisk.Size(), info.Size())
	require.True(t, onDisk.ModTime().Equal(info.ModTime()))

	memFs := afero.NewMemMapFs()
	createTestImage(t, memFs, "/cover.jpg", 1000, 600, color.White)
	info, err = CropPosterFromCover(memFs, "/cover.jpg", "/poster.jpg", 0)
	require.NoError(t, err)
	onMem, err := memFs.Stat("/poster.jpg")
	require.NoError(t, err)
	require.Equal(t, onMem.Size(), info.Size())
	require.True(t, onMem.ModTime().Equal(info.ModTime()))

	for _, tc := range []struct {
		name    string
		wrap    func(afero.Fs, error) afero.Fs
		wantErr string
		exists  bool
	}{
		{"create failure", func(b afero.Fs, e error) afero.Fs { return &hookFs{Fs: b, createErr: e} }, "failed to create poster file", false},
		{"encode failure", func(b afero.Fs, e error) afero.Fs { return &hookFs{Fs: b, writeErr: e} }, "failed to encode poster image", true},
		{"pre-close stat failure", func(b afero.Fs, e error) afero.Fs { return &hookFs{Fs: b, fileStatErr: e} }, "failed to stat written poster file", true},
		{"post-write stat fallback failure", func(b afero.Fs, e error) afero.Fs {
			return &hookFs{Fs: b, fsStatErr: e, fsStatFailPath: "/poster.jpg"}
		}, "failed to stat written poster file", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := afero.NewMemMapFs()
			createTestImage(t, base, "/cover.jpg", 200, 100, color.White)
			wedge := errors.New(tc.name)
			info, err := CropPosterFromCover(tc.wrap(base, wedge), "/cover.jpg", "/poster.jpg", 0)
			require.ErrorIs(t, err, wedge)
			require.ErrorContains(t, err, tc.wantErr)
			require.Nil(t, info)
			exists, _ := afero.Exists(base, "/poster.jpg")
			require.Equal(t, tc.exists, exists)
		})
	}
}

func benchmarkCrop(b *testing.B, w, h int) {
	fs := afero.NewOsFs()
	dir := b.TempDir()
	cover, poster := filepath.Join(dir, "cover.jpg"), filepath.Join(dir, "poster.jpg")
	createTestImage(b, fs, cover, w, h, color.RGBA{100, 150, 200, 255})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := CropPosterFromCover(fs, cover, poster, 500); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCropLargeImage(b *testing.B)   { benchmarkCrop(b, 4000, 6000) }
func BenchmarkCropTypicalImage(b *testing.B) { benchmarkCrop(b, 1500, 1000) }
