package imageutil

import (
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"os"

	_ "golang.org/x/image/webp"
	_ "image/png"

	"github.com/spf13/afero"
	"golang.org/x/image/draw"
)

const (
	// DefaultMaxPosterHeight is the maximum height for poster images when no explicit value is provided.
	DefaultMaxPosterHeight = 0

	// LandscapeAspectRatioThreshold determines if an image is landscape-oriented Images with width/height > this value are considered landscape (typical JAV covers are ~1.5)
	LandscapeAspectRatioThreshold = 1.2
)

// ImageDimensions reads pixel dimensions from an image header without decoding the pixel data.
func ImageDimensions(fs afero.Fs, path string) (int, int, error) {
	f, err := fs.Open(path)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = f.Close() }()
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		return 0, 0, err
	}
	return cfg.Width, cfg.Height, nil
}

// CropPosterFromCover intelligently crops a cover image to create a poster.
func CropPosterFromCover(fs afero.Fs, coverPath, posterPath string, maxPosterHeight int) (os.FileInfo, error) {
	img, width, height, err := decodePosterSource(fs, coverPath)
	if err != nil {
		return nil, err
	}
	return cropPosterToBounds(fs, img, width, height, posterPath, maxPosterHeight)
}

// CropPosterFromCoverReader crops from a caller-bound source snapshot (e.g. the bytes whose fingerprint was just verified) rather than reopening a mutable path — a scratch substitution after verification must never feed the crop.
func CropPosterFromCoverReader(fs afero.Fs, source io.Reader, posterPath string, maxPosterHeight int) (os.FileInfo, error) {
	img, _, err := image.Decode(source)
	if err != nil {
		return nil, fmt.Errorf("failed to decode cover image: %w", err)
	}
	width, height := img.Bounds().Dx(), img.Bounds().Dy()
	if width <= 0 || height <= 0 {
		return nil, fmt.Errorf("invalid image dimensions: %dx%d", width, height)
	}
	return cropPosterToBounds(fs, img, width, height, posterPath, maxPosterHeight)
}

func cropPosterToBounds(fs afero.Fs, img image.Image, width, height int, posterPath string, maxPosterHeight int) (os.FileInfo, error) {
	aspectRatio := float64(width) / float64(height)

	var left, top, right, bottom int

	if aspectRatio > LandscapeAspectRatioThreshold {
		left = int(float64(width) / 1.895734597)
		top = 0
		right = width
		bottom = height
	} else {
		targetAspectRatio := 2.0 / 3.0

		var cropWidth, cropHeight int
		if float64(width)/float64(height) > targetAspectRatio {
			cropHeight = height
			cropWidth = int(float64(cropHeight) * targetAspectRatio)
			if cropWidth < 1 {
				cropWidth = 1
			}
		} else {
			cropWidth = width
			cropHeight = int(float64(cropWidth) / targetAspectRatio)
		}

		left = (width - cropWidth) / 2
		top = (height - cropHeight) / 2
		right = left + cropWidth
		bottom = top + cropHeight
	}

	return cropAndWritePoster(fs, img, posterPath, left, top, right, bottom, maxPosterHeight)
}

// CropPosterWithBounds crops a cover image using explicit pixel bounds.
func CropPosterWithBounds(fs afero.Fs, coverPath, posterPath string, left, top, right, bottom, maxPosterHeight int) (os.FileInfo, error) {
	file, err := fs.Open(coverPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open cover image: %w", err)
	}
	defer func() { _ = file.Close() }()
	return CropPosterWithBoundsReader(fs, file, posterPath, left, top, right, bottom, maxPosterHeight)
}

// CropPosterWithBoundsReader consumes a caller-bound snapshot without reopening a mutable source path.
func CropPosterWithBoundsReader(fs afero.Fs, source io.Reader, posterPath string, left, top, right, bottom, maxPosterHeight int) (os.FileInfo, error) {
	img, _, err := image.Decode(source)
	if err != nil {
		return nil, fmt.Errorf("failed to decode cover image: %w", err)
	}
	width, height := img.Bounds().Dx(), img.Bounds().Dy()

	if left < 0 || top < 0 || right > width || bottom > height {
		return nil, fmt.Errorf("crop bounds out of range: left=%d top=%d right=%d bottom=%d image=%dx%d",
			left, top, right, bottom, width, height)
	}
	if left >= right || top >= bottom {
		return nil, fmt.Errorf("invalid crop bounds: left=%d top=%d right=%d bottom=%d",
			left, top, right, bottom)
	}

	return cropAndWritePoster(fs, img, posterPath, left, top, right, bottom, maxPosterHeight)
}

func decodePosterSource(fs afero.Fs, coverPath string) (image.Image, int, int, error) {
	coverFile, err := fs.Open(coverPath)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("failed to open cover image: %w", err)
	}
	defer func() { _ = coverFile.Close() }()

	img, _, err := image.Decode(coverFile)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("failed to decode cover image: %w", err)
	}

	bounds := img.Bounds()
	width := bounds.Dx()
	height := bounds.Dy()
	if width <= 0 || height <= 0 {
		return nil, 0, 0, fmt.Errorf("invalid image dimensions: %dx%d", width, height)
	}

	return img, width, height, nil
}

func cropAndWritePoster(fs afero.Fs, img image.Image, posterPath string, left, top, right, bottom, maxPosterHeight int) (os.FileInfo, error) {
	cropRect := image.Rect(left, top, right, bottom)
	croppedWidth := right - left
	croppedHeight := bottom - top

	var cropped image.Image
	if sub, ok := img.(interface {
		SubImage(r image.Rectangle) image.Image
	}); ok {
		cropped = sub.SubImage(cropRect)
	} else {
		rgba := image.NewRGBA(image.Rect(0, 0, croppedWidth, croppedHeight))
		draw.Draw(rgba, rgba.Bounds(), img, image.Pt(left, top), draw.Src)
		cropped = rgba
	}

	var finalImage = cropped
	if maxPosterHeight > 0 && croppedHeight > maxPosterHeight {
		scale := float64(maxPosterHeight) / float64(croppedHeight)
		newWidth := int(float64(croppedWidth) * scale)
		if newWidth < 1 {
			newWidth = 1
		}
		newHeight := maxPosterHeight

		resizedBounds := image.Rect(0, 0, newWidth, newHeight)
		resized := image.NewRGBA(resizedBounds)
		draw.BiLinear.Scale(resized, resizedBounds, cropped, cropped.Bounds(), draw.Over, nil)
		finalImage = resized
	}

	posterFile, err := fs.Create(posterPath)
	if err != nil {
		return nil, fmt.Errorf("failed to create poster file: %w", err)
	}

	opts := &jpeg.Options{Quality: 95}
	if err := jpeg.Encode(posterFile, finalImage, opts); err != nil {
		_ = posterFile.Close()
		return nil, fmt.Errorf("failed to encode poster image: %w", err)
	}

	preCloseInfo, statErr := posterFile.Stat()
	_ = posterFile.Close()
	if statErr != nil {
		return nil, fmt.Errorf("failed to stat written poster file: %w", statErr)
	}
	return writtenPosterIdentity(fs, posterPath, preCloseInfo)
}

func writtenPosterIdentity(fs afero.Fs, posterPath string, preCloseInfo os.FileInfo) (os.FileInfo, error) {
	if preCloseInfo.Sys() != nil {
		return preCloseInfo, nil
	}
	return lstatWrittenPoster(fs, posterPath)
}

func lstatWrittenPoster(fs afero.Fs, posterPath string) (os.FileInfo, error) {
	var info os.FileInfo
	var err error
	if ls, ok := fs.(afero.Lstater); ok {
		info, _, err = ls.LstatIfPossible(posterPath)
	} else {
		info, err = fs.Stat(posterPath)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to stat written poster file: %w", err)
	}
	return info, nil
}
