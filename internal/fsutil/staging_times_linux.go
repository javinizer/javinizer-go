//go:build linux

package fsutil

import (
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

var stagedHandleChtimes = func(fd uintptr, atime, mtime time.Time) error {
	return stagedHandleChtimesWithUtimes(fd, atime, mtime, unix.UtimesNanoAt)
}

func stagedHandleChtimesWithUtimes(fd uintptr, atime, mtime time.Time, utimes func(int, string, []unix.Timespec, int) error) error {
	ts := []unix.Timespec{unix.NsecToTimespec(atime.UnixNano()), unix.NsecToTimespec(mtime.UnixNano())}
	if err := utimes(int(fd), "", ts, unix.AT_EMPTY_PATH); err == nil {
		return nil
	} else if err == unix.ENOENT || err == unix.EINVAL {
		return utimes(unix.AT_FDCWD, "/proc/self/fd/"+strconv.Itoa(int(fd)), ts, 0)
	} else {
		return err
	}
}
