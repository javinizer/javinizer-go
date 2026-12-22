package downloader

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/javinizer/javinizer-go/internal/imageutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/spf13/afero"
)

var maxCompressInputBytes int64 = 64 << 20

type skipImageCompression struct{}

func (c *Config) imageLimitsEnabled() bool {
	return c.MaxImageWidth > 0 || c.MaxImageHeight > 0 || c.MaxImageSizeKB > 0
}

func (d *Downloader) shouldCompressImage(mediaType MediaType, options []any) bool {
	if !d.config.imageLimitsEnabled() {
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

func (d *Downloader) compressDownloadedImage(tempPath, destPath string, written int64, url string) (string, int64, installedDestIdentity) {
	maxBytes := int64(d.config.MaxImageSizeKB) * 1024
	if d.config.MaxImageWidth <= 0 && d.config.MaxImageHeight <= 0 && written <= maxBytes {
		return tempPath, written, installedDestIdentity{}
	}
	if ext := strings.ToLower(filepath.Ext(destPath)); ext != ".jpg" && ext != ".jpeg" {
		logging.Debugf("downloader: not compressing %s: destination %s is not a JPEG name", url, destPath)
		return tempPath, written, installedDestIdentity{}
	}
	if written > maxCompressInputBytes {
		logging.Warnf("downloader: not compressing %s: %d bytes exceeds the %d-byte compression input limit", url, written, maxCompressInputBytes)
		return tempPath, written, installedDestIdentity{}
	}
	data, original, err := readStagedImage(d.fs, tempPath)
	if err != nil {
		logging.Warnf("downloader: cannot read %s for compression, keeping original: %v", url, err)
		return tempPath, written, installedDestIdentity{}
	}
	out, changed, err := imageutil.FitImage(data, imageutil.FitLimits{
		MaxWidth:  d.config.MaxImageWidth,
		MaxHeight: d.config.MaxImageHeight,
		MaxBytes:  maxBytes,
		Quality:   d.config.ImageQuality,
	})
	if err != nil || !changed {
		if err != nil {
			logging.Warnf("downloader: cannot compress %s, keeping original: %v", url, err)
		}
		return tempPath, written, installedDestIdentity{}
	}

	compressedPath, f, err := createDownloadTempFile(d.fs, destPath)
	if err != nil {
		logging.Warnf("downloader: cannot stage compressed %s, keeping original: %v", url, err)
		return tempPath, written, installedDestIdentity{}
	}
	_, err = f.Write(out)
	var info os.FileInfo
	if err == nil {
		info, err = f.Stat()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = d.fs.Remove(compressedPath)
		logging.Warnf("downloader: cannot write compressed %s, keeping original: %v", url, err)
		return tempPath, written, installedDestIdentity{}
	}
	if destStillHoldsInstalledObject(d.fs, tempPath, original) {
		_ = d.fs.Remove(tempPath)
	} else {
		logging.Warnf("downloader: staged name %s no longer holds the download compressed from it; left in place for manual cleanup", tempPath)
	}
	logging.Debugf("downloader: re-encoded %s from %d to %d bytes", url, len(data), len(out))
	return compressedPath, int64(len(out)), installedIdentityFromFileInfo(info)
}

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
