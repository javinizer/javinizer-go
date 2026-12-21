package downloader

import (
	"os"
	"time"

	"github.com/spf13/afero"
)

type hookFS struct {
	afero.Fs
	open     func(name string) (afero.File, error)
	openFile func(name string, flag int, perm os.FileMode) (afero.File, error)
	stat     func(name string) (os.FileInfo, error)
	rename   func(oldname, newname string) error
	remove   func(name string) error
	chmod    func(name string, mode os.FileMode) error
	chtimes  func(name string, atime, mtime time.Time) error
}

func (h *hookFS) Open(name string) (afero.File, error) {
	if h.open != nil {
		return h.open(name)
	}
	return h.Fs.Open(name)
}

func (h *hookFS) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if h.openFile != nil {
		return h.openFile(name, flag, perm)
	}
	return h.Fs.OpenFile(name, flag, perm)
}

func (h *hookFS) Stat(name string) (os.FileInfo, error) {
	if h.stat != nil {
		return h.stat(name)
	}
	return h.Fs.Stat(name)
}

func (h *hookFS) Rename(oldname, newname string) error {
	if h.rename != nil {
		return h.rename(oldname, newname)
	}
	return h.Fs.Rename(oldname, newname)
}

func (h *hookFS) Remove(name string) error {
	if h.remove != nil {
		return h.remove(name)
	}
	return h.Fs.Remove(name)
}

func (h *hookFS) Chmod(name string, mode os.FileMode) error {
	if h.chmod != nil {
		return h.chmod(name, mode)
	}
	return h.Fs.Chmod(name, mode)
}

func (h *hookFS) Chtimes(name string, atime, mtime time.Time) error {
	if h.chtimes != nil {
		return h.chtimes(name, atime, mtime)
	}
	return h.Fs.Chtimes(name, atime, mtime)
}

type hookLstaterFS struct {
	hookFS
	lstat func(name string) (os.FileInfo, bool, error)
}

func (h *hookLstaterFS) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	if h.lstat != nil {
		return h.lstat(name)
	}
	if ls, ok := h.Fs.(afero.Lstater); ok {
		return ls.LstatIfPossible(name)
	}
	info, err := h.Fs.Stat(name)
	return info, false, err
}

type hookFile struct {
	afero.File
	stat  func() (os.FileInfo, error)
	read  func(p []byte) (int, error)
	write func(p []byte) (int, error)
	close func() error
}

func (f *hookFile) Stat() (os.FileInfo, error) {
	if f.stat != nil {
		return f.stat()
	}
	return f.File.Stat()
}

func (f *hookFile) Read(p []byte) (int, error) {
	if f.read != nil {
		return f.read(p)
	}
	return f.File.Read(p)
}

func (f *hookFile) Write(p []byte) (int, error) {
	if f.write != nil {
		return f.write(p)
	}
	return f.File.Write(p)
}

func (f *hookFile) Close() error {
	if f.close != nil {
		return f.close()
	}
	return f.File.Close()
}
