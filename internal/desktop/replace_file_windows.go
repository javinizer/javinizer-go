//go:build windows

package desktop

import (
	"errors"
	"io/fs"
	"os"
)

//nolint:unused // reached only via saveFileDiskFS, which is //go:build desktop
func replaceFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	if rmErr := os.Remove(dst); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
		return rmErr
	}
	return os.Rename(src, dst)
}
