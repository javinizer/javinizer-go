//go:build !windows

package r18devdump

import "os"

// ReplaceFile atomically swaps src onto dst.
func ReplaceFile(src, dst string) error {
	return os.Rename(src, dst)
}
