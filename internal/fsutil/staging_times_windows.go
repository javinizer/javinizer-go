//go:build windows

package fsutil

import (
	"time"

	"golang.org/x/sys/windows"
)

var stagedHandleChtimes = func(handle uintptr, atime, mtime time.Time) error {
	at := windows.NsecToFiletime(atime.UnixNano())
	mt := windows.NsecToFiletime(mtime.UnixNano())
	return windows.SetFileTime(windows.Handle(handle), nil, &at, &mt)
}
