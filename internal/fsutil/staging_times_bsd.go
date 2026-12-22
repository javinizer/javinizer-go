//go:build darwin || dragonfly || freebsd || netbsd || openbsd

package fsutil

import (
	"time"

	"golang.org/x/sys/unix"
)

var stagedHandleChtimes = func(fd uintptr, atime, mtime time.Time) error {
	tv := []unix.Timeval{unix.NsecToTimeval(atime.UnixNano()), unix.NsecToTimeval(mtime.UnixNano())}
	return unix.Futimes(int(fd), tv)
}
