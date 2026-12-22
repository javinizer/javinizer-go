package imageutil

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"

	"golang.org/x/image/draw"
)

// MaxCompressPixels bounds the decoded image size accepted for fitting (about 100 MB as RGBA); larger images are kept as served.
const MaxCompressPixels = 25_000_000

// FitLimits are the output limits for FitImage.
type FitLimits struct {
	MaxWidth  int
	MaxHeight int
	MaxBytes  int64
	Quality   int
}

// FitImage applies the resolution and size limits in a single pass.
func FitImage(data []byte, limits FitLimits) (out []byte, changed bool, err error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return data, false, fmt.Errorf("decode image header: %w", err)
	}
	width, height := fitDimensions(cfg.Width, cfg.Height, limits.MaxWidth, limits.MaxHeight)
	resize := width != cfg.Width || height != cfg.Height
	if !resize && (limits.MaxBytes <= 0 || int64(len(data)) <= limits.MaxBytes) {
		return data, false, nil
	}
	if cfg.Width > 0 && cfg.Height > MaxCompressPixels/cfg.Width {
		return data, false, fmt.Errorf("image %dx%d exceeds the %d-pixel limit", cfg.Width, cfg.Height, MaxCompressPixels)
	}

	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return data, false, fmt.Errorf("decode image: %w", err)
	}
	if resize {
		dst := image.NewRGBA(image.Rect(0, 0, width, height))
		draw.CatmullRom.Scale(dst, dst.Bounds(), img, img.Bounds(), draw.Src, nil)
		img = dst
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: limits.Quality}); err != nil {
		return data, false, fmt.Errorf("encode image: %w", err)
	}
	if !resize && buf.Len() >= len(data) {
		return data, false, nil
	}
	return buf.Bytes(), true, nil
}

func fitDimensions(width, height, maxWidth, maxHeight int) (int, int) {
	scale := 1.0
	if maxWidth > 0 && width > maxWidth {
		scale = float64(maxWidth) / float64(width)
	}
	if maxHeight > 0 && height > maxHeight {
		scale = min(scale, float64(maxHeight)/float64(height))
	}
	if scale == 1.0 {
		return width, height
	}
	return max(1, int(float64(width)*scale+0.5)), max(1, int(float64(height)*scale+0.5))
}
