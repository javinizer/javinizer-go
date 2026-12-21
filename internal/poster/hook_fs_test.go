package poster

import (
	"os"

	"github.com/spf13/afero"
)

type hookFS struct {
	afero.Fs
	onCreate   func(name string) (afero.File, error)
	onOpen     func(name string) (afero.File, error)
	onOpenFile func(name string, flag int, perm os.FileMode) (afero.File, error)
	onStat     func(name string) (os.FileInfo, error)
	onRemove   func(name string) error
	onRename   func(oldname, newname string) error
	onMkdirAll func(path string, perm os.FileMode) error
}

func (f *hookFS) Create(name string) (afero.File, error) {
	if f.onCreate != nil {
		return f.onCreate(name)
	}
	return f.Fs.Create(name)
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

type hookFile struct {
	afero.File
	onRead  func(p []byte) (int, error)
	onWrite func(p []byte) (int, error)
	onClose func() error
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
