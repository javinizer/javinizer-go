//go:build !windows && !linux && !darwin && !dragonfly && !freebsd && !netbsd && !openbsd

package fsutil

import (
	"time"

	"golang.org/x/sys/unix"
)

var stagedHandleChtimes = func(fd uintptr, atime, mtime time.Time) error {
	return unix.ENOSYS
}
