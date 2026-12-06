//go:build windows

package fsutil

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/afero"
	"golang.org/x/sys/windows"
)

// OpenNoFollowFlag is zero on Windows because OpenReadOnlyNoFollow uses FILE_FLAG_OPEN_REPARSE_POINT.
const OpenNoFollowFlag = 0

// OpenReadOnlyNoFollow opens path read-only on Windows without following a final-component reparse point.
func OpenReadOnlyNoFollow(fs afero.Fs, path string) (afero.File, error) {
	if _, ok := fs.(*afero.OsFs); !ok {
		return fs.OpenFile(path, os.O_RDONLY, 0)
	}

	namep, err := windows.UTF16PtrFromString(WindowsLongPath(path))
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(
		namep,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return nil, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		_ = windows.CloseHandle(handle)
		return nil, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		_ = windows.CloseHandle(handle)
		return nil, ErrOpenNoFollowSymlink
	}
	return os.NewFile(uintptr(handle), path), nil
}

// WindowsLongPath converts paths at or beyond MAX_PATH into extended-length \\?\ form for Win32 APIs.
func WindowsLongPath(path string) string {
	if strings.HasPrefix(path, `\\?\`) {
		return path
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	if len(abs) < windows.MAX_PATH {
		return abs
	}
	if strings.HasPrefix(abs, `\\`) {
		return `\\?\UNC\` + abs[2:]
	}
	return `\\?\` + abs
}
