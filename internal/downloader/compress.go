package downloader

import (
	"github.com/javinizer/javinizer-go/internal/imageutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/spf13/afero"
)

// skipImageCompression is a download option that keeps the downloaded bytes
// untouched even when output.max_image_size_kb is set.
type skipImageCompression struct{}

// shouldCompressImage reports whether a download of mediaType is subject to
// the configured image size cap.
func (d *Downloader) shouldCompressImage(mediaType MediaType, options []any) bool {
	if d.config.MaxImageSizeKB <= 0 {
		return false
	}
	switch mediaType {
	case MediaTypeCover, MediaTypePoster, MediaTypeExtrafanart:
	default:
		return false
	}
	for _, option := range options {
		if _, ok := option.(skipImageCompression); ok {
			return false
		}
	}
	return true
}

// compressDownloadedImage rewrites the staged download at tempPath when it
// exceeds the configured size cap and returns the resulting size. Any failure
// keeps the original download: the cap is a preference, never a reason to
// lose artwork.
func (d *Downloader) compressDownloadedImage(tempPath string, written int64, url string) int64 {
	maxBytes := int64(d.config.MaxImageSizeKB) * 1024
	if written <= maxBytes {
		return written
	}
	data, err := afero.ReadFile(d.fs, tempPath)
	if err != nil {
		logging.Warnf("downloader: cannot read %s for compression, keeping original: %v", url, err)
		return written
	}
	out, changed, err := imageutil.CompressToSize(data, int(maxBytes), d.config.ImageQuality)
	if err != nil || !changed {
		if err != nil {
			logging.Warnf("downloader: cannot compress %s, keeping original: %v", url, err)
		}
		return written
	}
	if err := afero.WriteFile(d.fs, tempPath, out, 0o600); err != nil {
		// A partial rewrite would corrupt the staged image; restore it.
		logging.Warnf("downloader: cannot write compressed %s, keeping original: %v", url, err)
		if restoreErr := afero.WriteFile(d.fs, tempPath, data, 0o600); restoreErr != nil {
			logging.Warnf("downloader: cannot restore %s after failed compression: %v", url, restoreErr)
		}
		return int64(len(data))
	}
	logging.Debugf("downloader: compressed %s from %d to %d bytes", url, len(data), len(out))
	return int64(len(out))
}
