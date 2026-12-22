package worker

import (
	"strings"

	"github.com/javinizer/javinizer-go/internal/assetidentity"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func resolvesPosterRecrop(croppedURL string, bounds *models.CropBounds, sourceFull bool) bool {
	if bounds == nil {
		return croppedURL == ""
	}
	return sourceFull && bounds.Valid() && bounds.SourceFingerprint != "" && assetidentity.ValidFingerprint(bounds.SourceFingerprint)
}

func samePosterCropIntent(attempted, live *models.Movie) bool {
	if attempted == nil || live == nil {
		return false
	}
	a, b := attempted.Poster.PosterCropBounds, live.Poster.PosterCropBounds
	if a != nil && b != nil {
		return attempted.Poster.PosterCropSourceFull == live.Poster.PosterCropSourceFull && *a == *b
	}
	if a != nil || b != nil {
		return false
	}
	return attempted.Poster.CroppedPosterURL == live.Poster.CroppedPosterURL
}

// RecropRefusalPrefix is the refusal (direct) error prefix stamped onto the ErrorCode path by InterpretPosterRecropError.
const RecropRefusalPrefix = "poster requires a fresh crop:"

func clearPosterRecrop(result *resultstore.MovieResult) {
	if result.ErrorCode == downloader.PosterRecropRequiredCode {
		result.ErrorCode = ""
		if strings.Contains(result.Error, RecropRefusalPrefix) {
			result.Error = ""
		}
	}
}
