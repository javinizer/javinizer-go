package models

import (
	"encoding/hex"
	"math"
)

// PosterState groups the seven poster/cropping fields extracted from Movie.
type PosterState struct {
	PosterCropBounds         *CropBounds `json:"poster_crop_bounds,omitempty" gorm:"-"`
	PosterCropSourceFull     bool        `json:"poster_crop_source_full,omitempty" gorm:"-"`
	PosterURL                string      `json:"poster_url"`
	CoverURL                 string      `json:"cover_url"`
	CroppedPosterURL         string      `json:"cropped_poster_url"`
	ShouldCropPoster         bool        `json:"should_crop_poster"`
	OriginalPosterURL        string      `json:"original_poster_url"`
	OriginalCroppedPosterURL string      `json:"original_cropped_poster_url"`
	OriginalShouldCropPoster *bool       `json:"original_should_crop_poster"`
	OriginalCoverURL         string      `json:"original_cover_url"`
}

// Clone returns a deep copy of the PosterState.
func (p PosterState) Clone() PosterState {
	cp := p
	if p.PosterCropBounds != nil {
		b := *p.PosterCropBounds
		cp.PosterCropBounds = &b
	}
	if p.OriginalShouldCropPoster != nil {
		b := *p.OriginalShouldCropPoster
		cp.OriginalShouldCropPoster = &b
	}
	return cp
}

// CropBounds is a normalized poster crop rectangle.
type CropBounds struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
	// SourceAspect is the width/height ratio of the source image the crop was
	// measured against. The apply phase refuses geometry whose aspect no
	// longer matches the downloaded image, so same-URL source swaps fall back
	// to pre-change behavior instead of cropping the wrong image.
	SourceAspect float64 `json:"source_aspect,omitempty"`
	// SourceFingerprint binds the normalized geometry to the exact full-size
	// bytes measured in the review UI. Empty is retained for legacy envelopes;
	// non-empty values must be a canonical SHA-256 hex digest.
	SourceFingerprint string `json:"source_fingerprint,omitempty"`
}

// Valid reports whether the normalized crop geometry is applyable: every component finite and within [0,1], strictly positive size, and the rectangle contained in the unit square.
func (b CropBounds) Valid() bool {
	for _, v := range []float64{b.X, b.Y, b.Width, b.Height} {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1 {
			return false
		}
	}
	if b.SourceAspect < 0 || math.IsNaN(b.SourceAspect) || math.IsInf(b.SourceAspect, 0) {
		return false
	}
	if b.SourceFingerprint != "" {
		if len(b.SourceFingerprint) != 64 {
			return false
		}
		if _, err := hex.DecodeString(b.SourceFingerprint); err != nil {
			return false
		}
	}
	const tol = 1e-9
	return b.Width > 0 && b.Height > 0 && b.X+b.Width <= 1+tol && b.Y+b.Height <= 1+tol
}
