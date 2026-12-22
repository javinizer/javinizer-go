//go:build windows

package fsutil

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

func vacateLinkObjectOsFs(name, terminal string) error {
	srcPtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return fmt.Errorf("symlink vacate MoveFileEx %s: %w", name, err)
	}
	dstPtr, err := windows.UTF16PtrFromString(terminal)
	if err != nil {
		return fmt.Errorf("symlink vacate MoveFileEx %s: %w", terminal, err)
	}
	err = windows.MoveFileEx(srcPtr, dstPtr, 0)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("symlink vacate MoveFileEx %s -> %s: %w", name, terminal, err)
	case errors.Is(err, os.ErrExist):
		return publishCollision(terminal)
	default:
		return fmt.Errorf("symlink vacate MoveFileEx %s -> %s: %w", name, terminal, err)
	}
}
