package history

import (
	"os"
	"time"

	"github.com/spf13/afero"
)

type hookFS struct {
	afero.Fs
	onOpen     func(name string) (afero.File, error)
	onOpenFile func(name string, flag int, perm os.FileMode) (afero.File, error)
	onStat     func(name string) (os.FileInfo, error)
	onRemove   func(name string) error
	onRename   func(oldname, newname string) error
	onMkdirAll func(path string, perm os.FileMode) error
	onChmod    func(name string, mode os.FileMode) error
	onChtimes  func(name string, atime, mtime time.Time) error
}

func (f *hookFS) Open(name string) (afero.File, error) {
	if f.onOpen != nil {
		return f.onOpen(name)
	}
	return f.Fs.Open(name)
}

func (f *hookFS) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if f.onOpenFile != nil {
		return f.onOpenFile(name, flag, perm)
	}
	return f.Fs.OpenFile(name, flag, perm)
}

func (f *hookFS) Stat(name string) (os.FileInfo, error) {
	if f.onStat != nil {
		return f.onStat(name)
	}
	return f.Fs.Stat(name)
}

func (f *hookFS) Remove(name string) error {
	if f.onRemove != nil {
		return f.onRemove(name)
	}
	return f.Fs.Remove(name)
}

func (f *hookFS) Rename(oldname, newname string) error {
	if f.onRename != nil {
		return f.onRename(oldname, newname)
	}
	return f.Fs.Rename(oldname, newname)
}

func (f *hookFS) MkdirAll(path string, perm os.FileMode) error {
	if f.onMkdirAll != nil {
		return f.onMkdirAll(path, perm)
	}
	return f.Fs.MkdirAll(path, perm)
}

func (f *hookFS) Chmod(name string, mode os.FileMode) error {
	if f.onChmod != nil {
		return f.onChmod(name, mode)
	}
	return f.Fs.Chmod(name, mode)
}

func (f *hookFS) Chtimes(name string, atime, mtime time.Time) error {
	if f.onChtimes != nil {
		return f.onChtimes(name, atime, mtime)
	}
	return f.Fs.Chtimes(name, atime, mtime)
}

type hookLstaterFS struct {
	hookFS
	onLstat func(name string) (os.FileInfo, bool, error)
}

func (f *hookLstaterFS) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	if f.onLstat != nil {
		return f.onLstat(name)
	}
	if ls, ok := f.Fs.(afero.Lstater); ok {
		return ls.LstatIfPossible(name)
	}
	info, err := f.Fs.Stat(name)
	return info, false, err
}

type hookLinkReaderFS struct {
	hookLstaterFS
	onReadlink func(name string) (string, error)
}

func (f *hookLinkReaderFS) ReadlinkIfPossible(name string) (string, error) {
	if f.onReadlink != nil {
		return f.onReadlink(name)
	}
	return f.Fs.(afero.LinkReader).ReadlinkIfPossible(name)
}

type hookFile struct {
	afero.File
	onStat  func() (os.FileInfo, error)
	onRead  func(p []byte) (int, error)
	onWrite func(p []byte) (int, error)
	onClose func() error
}

func (f *hookFile) Stat() (os.FileInfo, error) {
	if f.onStat != nil {
		return f.onStat()
	}
	return f.File.Stat()
}

func (f *hookFile) Read(p []byte) (int, error) {
	if f.onRead != nil {
		return f.onRead(p)
	}
	return f.File.Read(p)
}

func (f *hookFile) Write(p []byte) (int, error) {
	if f.onWrite != nil {
		return f.onWrite(p)
	}
	return f.File.Write(p)
}

func (f *hookFile) Close() error {
	if f.onClose != nil {
		return f.onClose()
	}
	return f.File.Close()
}
