//go:build !windows

package desktop

import "os"

//nolint:unused // reached only via saveFileDiskFS, which is //go:build desktop
func replaceFile(src, dst string) error {
	return os.Rename(src, dst)
}
