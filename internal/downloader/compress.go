package downloader

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/javinizer/javinizer-go/internal/imageutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/spf13/afero"
)

// maxCompressInputBytes bounds the staged download read into memory for
// compression; larger files are kept as served.
var maxCompressInputBytes int64 = 64 << 20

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

// compressDownloadedImage shrinks the staged download at tempPath when it
// exceeds the configured size cap. The compressed bytes go to a freshly
// claimed staging file (the same exclusive claim the download used), so the
// original is never truncated or reopened for writing: on any failure the
// original download is kept untouched. It returns the staging path and size
// the rest of the download should use.
func (d *Downloader) compressDownloadedImage(tempPath, destPath string, written int64, url string) (string, int64) {
	maxBytes := int64(d.config.MaxImageSizeKB) * 1024
	if written <= maxBytes {
		return tempPath, written
	}
	// Compression always produces JPEG; never put JPEG bytes behind a
	// configured .png/.webp name.
	if ext := strings.ToLower(filepath.Ext(destPath)); ext != ".jpg" && ext != ".jpeg" {
		logging.Debugf("downloader: not compressing %s: destination %s is not a JPEG name", url, destPath)
		return tempPath, written
	}
	if written > maxCompressInputBytes {
		logging.Warnf("downloader: not compressing %s: %d bytes exceeds the %d-byte compression input limit", url, written, maxCompressInputBytes)
		return tempPath, written
	}
	data, original, err := readStagedImage(d.fs, tempPath)
	if err != nil {
		logging.Warnf("downloader: cannot read %s for compression, keeping original: %v", url, err)
		return tempPath, written
	}
	out, changed, err := imageutil.CompressToSize(data, int(maxBytes), d.config.ImageQuality)
	if err != nil || !changed {
		if err != nil {
			logging.Warnf("downloader: cannot compress %s, keeping original: %v", url, err)
		}
		return tempPath, written
	}

	compressedPath, f, err := createDownloadTempFile(d.fs, destPath)
	if err != nil {
		logging.Warnf("downloader: cannot stage compressed %s, keeping original: %v", url, err)
		return tempPath, written
	}
	_, err = f.Write(out)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = d.fs.Remove(compressedPath)
		logging.Warnf("downloader: cannot write compressed %s, keeping original: %v", url, err)
		return tempPath, written
	}
	// Unlink the old stage only while its name still holds the object we
	// read; a substitute planted there is not ours to delete.
	if destStillHoldsInstalledObject(d.fs, tempPath, original) {
		_ = d.fs.Remove(tempPath)
	} else {
		logging.Warnf("downloader: staged name %s no longer holds the download compressed from it; left in place for manual cleanup", tempPath)
	}
	logging.Debugf("downloader: compressed %s from %d to %d bytes", url, len(data), len(out))
	return compressedPath, int64(len(out))
}

// readStagedImage reads the staged download through a single handle and
// returns its bytes together with that object's identity, so the bytes that
// get compressed and the identity that gates the old stage's cleanup describe
// the same file.
func readStagedImage(fs afero.Fs, path string) ([]byte, installedDestIdentity, error) {
	f, err := fs.Open(path)
	if err != nil {
		return nil, installedDestIdentity{}, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, installedDestIdentity{}, err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxCompressInputBytes+1))
	if err != nil {
		return nil, installedDestIdentity{}, err
	}
	if int64(len(data)) > maxCompressInputBytes {
		return nil, installedDestIdentity{}, fmt.Errorf("staged file exceeds the %d-byte compression input limit", maxCompressInputBytes)
	}
	return data, installedIdentityFromFileInfo(info), nil
}
