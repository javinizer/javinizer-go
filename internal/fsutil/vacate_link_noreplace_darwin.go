//go:build darwin

package fsutil

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

var renameExclLinkKernel = func(src, dst string) error {
	return unix.RenameatxNp(unix.AT_FDCWD, src, unix.AT_FDCWD, dst, unix.RENAME_EXCL)
}

func vacateLinkObjectOsFs(name, terminal string) error {
	err := renameExclLinkKernel(name, terminal)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("symlink vacate renameatx_np %s -> %s: %w", name, terminal, err)
	case errors.Is(err, syscall.EEXIST):
		return publishCollision(terminal)
	case errors.Is(err, syscall.ENOSYS), errors.Is(err, syscall.ENOTSUP), errors.Is(err, syscall.EOPNOTSUPP):
		return fmt.Errorf("%w: filesystem cannot express renameatx_np(RENAME_EXCL) for the link-object vacate %s", ErrPublishNoReplaceUnsupported, name)
	default:
		return fmt.Errorf("symlink vacate renameatx_np %s -> %s: %w", name, terminal, err)
	}
}
