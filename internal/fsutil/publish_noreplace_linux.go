//go:build linux

package fsutil

import (
	"errors"
	"fmt"
	"syscall"

	"golang.org/x/sys/unix"
)

var renameNoReplaceKernel = func(src, dst string) error {
	return unix.Renameat2(unix.AT_FDCWD, src, unix.AT_FDCWD, dst, unix.RENAME_NOREPLACE)
}

func publishNoReplaceOSFS(src, dst string) error {
	err := renameNoReplaceKernel(src, dst)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, syscall.EEXIST):
		return publishCollision(dst)
	case errors.Is(err, syscall.ENOSYS), errors.Is(err, syscall.EINVAL), errors.Is(err, syscall.EOPNOTSUPP):
		fallbackErr := publishNoReplaceFallback(src, dst)
		if fallbackErr != nil {
			return fmt.Errorf("renameat2(RENAME_NOREPLACE): %v; %w", err, fallbackErr)
		}
		return nil
	default:
		return fmt.Errorf("no-replace renameat2 %s -> %s: %w", src, dst, err)
	}
}
