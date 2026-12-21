package organizer

import (
	"os"

	"github.com/spf13/afero"
)

type hookFS struct {
	afero.Fs
	stat     func(base afero.Fs, name string) (os.FileInfo, error)
	open     func(base afero.Fs, name string) (afero.File, error)
	mkdirAll func(base afero.Fs, path string, perm os.FileMode) error
	rename   func(base afero.Fs, oldname, newname string) error
	remove   func(base afero.Fs, name string) error
}

func (h *hookFS) Stat(name string) (os.FileInfo, error) {
	if h.stat != nil {
		return h.stat(h.Fs, name)
	}
	return h.Fs.Stat(name)
}

func (h *hookFS) Open(name string) (afero.File, error) {
	if h.open != nil {
		return h.open(h.Fs, name)
	}
	return h.Fs.Open(name)
}

func (h *hookFS) MkdirAll(path string, perm os.FileMode) error {
	if h.mkdirAll != nil {
		return h.mkdirAll(h.Fs, path, perm)
	}
	return h.Fs.MkdirAll(path, perm)
}

func (h *hookFS) Rename(oldname, newname string) error {
	if h.rename != nil {
		return h.rename(h.Fs, oldname, newname)
	}
	return h.Fs.Rename(oldname, newname)
}

func (h *hookFS) Remove(name string) error {
	if h.remove != nil {
		return h.remove(h.Fs, name)
	}
	return h.Fs.Remove(name)
}

type hookLstaterFS struct {
	*hookFS
	lstat func(base afero.Fs, name string) (os.FileInfo, bool, error)
}

func newHookLstaterFS(base afero.Fs, h *hookLstaterFS) *hookLstaterFS {
	if h == nil {
		h = &hookLstaterFS{}
	}
	if h.hookFS == nil {
		h.hookFS = &hookFS{Fs: base}
	} else if h.Fs == nil {
		h.Fs = base
	}
	return h
}

func (h *hookLstaterFS) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	if h.lstat != nil {
		return h.lstat(h.Fs, name)
	}
	if lst, ok := h.Fs.(afero.Lstater); ok {
		return lst.LstatIfPossible(name)
	}
	info, err := h.Fs.Stat(name)
	return info, false, err
}

type hookLinkReaderFS struct {
	*hookLstaterFS
	readlink func(base afero.Fs, name string) (string, error)
}

func (h *hookLinkReaderFS) ReadlinkIfPossible(name string) (string, error) {
	if h.readlink != nil {
		return h.readlink(h.Fs, name)
	}
	if lr, ok := h.Fs.(afero.LinkReader); ok {
		return lr.ReadlinkIfPossible(name)
	}
	return "", os.ErrNotExist
}
