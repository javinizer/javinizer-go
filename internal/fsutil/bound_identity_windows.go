//go:build windows

package fsutil

import (
	"os"
	"syscall"

	"github.com/spf13/afero"
	"golang.org/x/sys/windows"
)

func boundObjectIdentity(os.FileInfo) (device, inode uint64, ok bool) {
	return 0, 0, false
}

func streamedHandleIdentity(file afero.File, _ os.FileInfo) (device, inode uint64, ok bool) {
	fder, fOK := file.(interface{ Fd() uintptr })
	if !fOK {
		return 0, 0, false
	}
	var byHandle windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(fder.Fd()), &byHandle); err != nil {
		return 0, 0, false
	}
	return uint64(byHandle.VolumeSerialNumber),
		uint64(byHandle.FileIndexHigh)<<32 | uint64(byHandle.FileIndexLow), true
}

func BoundObjectIdentity(_ afero.Fs, path string, info os.FileInfo) (device, inode uint64, ok bool) {
	if info == nil {
		return 0, 0, false
	}
	stat, statOK := info.Sys().(*syscall.Win32FileAttributeData)
	if !statOK || stat == nil {
		return 0, 0, false
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, false
	}
	handle, err := windows.CreateFile(p, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return 0, 0, false
	}
	defer windows.CloseHandle(handle)
	var byHandle windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &byHandle); err != nil {
		return 0, 0, false
	}
	if byHandle.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return 0, 0, false
	}
	if byHandle.FileAttributes != stat.FileAttributes ||
		byHandle.FileSizeHigh != stat.FileSizeHigh ||
		byHandle.FileSizeLow != stat.FileSizeLow ||
		byHandle.LastWriteTime.HighDateTime != stat.LastWriteTime.HighDateTime ||
		byHandle.LastWriteTime.LowDateTime != stat.LastWriteTime.LowDateTime {
		return 0, 0, false
	}
	return uint64(byHandle.VolumeSerialNumber),
		uint64(byHandle.FileIndexHigh)<<32 | uint64(byHandle.FileIndexLow), true
}
