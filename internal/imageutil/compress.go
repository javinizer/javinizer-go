package imageutil

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"math"

	"golang.org/x/image/draw"
)

// maxCompressPasses bounds the encode/downscale loop; each pass shrinks the
// image toward the byte budget, so a few passes suffice in practice.
const maxCompressPasses = 6

// MaxCompressPixels bounds the decoded image size accepted for compression
// (about 100 MB as RGBA); larger images are kept as served. The largest real
// package scans seen (xcity spreads, ~3557x2521) are well under it.
const MaxCompressPixels = 25_000_000

// CompressToSize re-encodes an image as JPEG at the given quality when it is
// larger than maxBytes, downscaling further while the result still exceeds
// the budget. It returns the original data unchanged (changed=false) when it
// already fits, cannot be decoded, or re-encoding would not make it smaller.
func CompressToSize(data []byte, maxBytes, quality int) (out []byte, changed bool, err error) {
	if maxBytes <= 0 || len(data) <= maxBytes {
		return data, false, nil
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return data, false, fmt.Errorf("decode image header: %w", err)
	}
	if int64(cfg.Width)*int64(cfg.Height) > MaxCompressPixels {
		return data, false, fmt.Errorf("image %dx%d exceeds the %d-pixel compression limit", cfg.Width, cfg.Height, MaxCompressPixels)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return data, false, fmt.Errorf("decode image: %w", err)
	}

	for pass := 0; pass < maxCompressPasses; pass++ {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
			return data, false, fmt.Errorf("encode image: %w", err)
		}
		out = buf.Bytes()
		if len(out) <= maxBytes {
			break
		}
		// JPEG size scales roughly with pixel count, so shrink each side by
		// the square root of the overshoot, with a margin to converge fast.
		scale := math.Sqrt(float64(maxBytes)/float64(len(out))) * 0.95
		b := img.Bounds()
		w, h := int(float64(b.Dx())*scale), int(float64(b.Dy())*scale)
		if w < 1 || h < 1 {
			break
		}
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
		img = dst
	}

	if len(out) >= len(data) {
		return data, false, nil
	}
	return out, true, nil
}
