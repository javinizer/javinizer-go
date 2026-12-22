//go:build windows

package workflow

import (
	"os"
	"syscall"

	"github.com/spf13/afero"
	"golang.org/x/sys/windows"
)

func openSwapPinnedSource(fs afero.Fs, name string) (afero.File, error) {
	if _, ok := fs.(*afero.OsFs); !ok {
		return fs.Open(name)
	}
	p, perr := windows.UTF16PtrFromString(name)
	if perr != nil {
		return nil, &os.PathError{Op: "open", Path: name, Err: perr}
	}
	handle, err := windows.CreateFile(p, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: name, Err: err}
	}
	file := os.NewFile(uintptr(handle), name)
	if file == nil {
		_ = windows.CloseHandle(handle)
		return nil, &os.PathError{Op: "open", Path: name, Err: syscall.EINVAL}
	}
	return file, nil
}
