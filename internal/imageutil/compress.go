package imageutil

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"

	"golang.org/x/image/draw"
)

// MaxCompressPixels bounds the decoded image size accepted for fitting
// (about 100 MB as RGBA); larger images are kept as served. The largest real
// package scans seen (xcity spreads, ~3557x2521) are well under it.
const MaxCompressPixels = 25_000_000

// FitLimits are the output limits for FitImage. A zero field disables that
// limit.
type FitLimits struct {
	MaxWidth  int   // scale down proportionally when wider than this
	MaxHeight int   // scale down proportionally when taller than this
	MaxBytes  int64 // re-encode when the input is larger than this
	Quality   int   // JPEG quality used whenever the image is re-encoded
}

// FitImage applies the resolution and size limits in a single pass. An image
// larger than MaxWidth x MaxHeight is scaled down proportionally to fit;
// an image larger than MaxBytes, or one that was scaled, is encoded once as
// JPEG at Quality. The limits are expected to be chosen so that this single
// encode lands under MaxBytes; the result is not re-checked. Images within
// all limits, and size-only re-encodes that would not shrink the file, are
// returned unchanged (changed=false).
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
	// Compare by division: a header claiming near-4G dimensions would overflow
	// the product and slip past the limit.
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
	// Re-encoding an already well-compressed JPEG at a higher quality can grow
	// it; without a resize there is nothing to gain from that.
	if !resize && buf.Len() >= len(data) {
		return data, false, nil
	}
	return buf.Bytes(), true, nil
}

// fitDimensions scales width x height down proportionally to fit within
// maxWidth x maxHeight (0 = unlimited); it never scales up.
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
