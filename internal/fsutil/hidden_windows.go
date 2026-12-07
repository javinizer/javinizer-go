//go:build windows

package fsutil

import (
	"github.com/spf13/afero"
	"golang.org/x/sys/windows"
)

// SetHiddenAttribute sets FILE_ATTRIBUTE_HIDDEN on OS-backed paths on Windows.
func SetHiddenAttribute(fs afero.Fs, path string) {
	if _, ok := fs.(*afero.OsFs); !ok || path == "" {
		return
	}
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return
	}
	attrs, err := windows.GetFileAttributes(ptr)
	if err != nil || attrs&windows.FILE_ATTRIBUTE_HIDDEN != 0 {
		return
	}
	_ = windows.SetFileAttributes(ptr, attrs|windows.FILE_ATTRIBUTE_HIDDEN)
}

// ClearHiddenAttribute clears FILE_ATTRIBUTE_HIDDEN on OS-backed paths on Windows.
func ClearHiddenAttribute(fs afero.Fs, path string) {
	if _, ok := fs.(*afero.OsFs); !ok || path == "" {
		return
	}
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return
	}
	attrs, err := windows.GetFileAttributes(ptr)
	if err != nil || attrs&windows.FILE_ATTRIBUTE_HIDDEN == 0 {
		return
	}
	_ = windows.SetFileAttributes(ptr, attrs&^windows.FILE_ATTRIBUTE_HIDDEN)
}
