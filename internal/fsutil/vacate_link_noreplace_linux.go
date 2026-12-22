//go:build linux

package fsutil

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

func vacateLinkObjectOsFs(name, terminal string) error {
	err := renameNoReplaceKernel(name, terminal)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("symlink vacate renameat2 %s -> %s: %w", name, terminal, err)
	case errors.Is(err, syscall.EEXIST):
		return publishCollision(terminal)
	case errors.Is(err, syscall.ENOSYS), errors.Is(err, syscall.EINVAL), errors.Is(err, syscall.EOPNOTSUPP):
		return fmt.Errorf("%w: kernel/filesystem cannot express renameat2(RENAME_NOREPLACE) for the link-object vacate %s", ErrPublishNoReplaceUnsupported, name)
	default:
		return fmt.Errorf("symlink vacate renameat2 %s -> %s: %w", name, terminal, err)
	}
}
