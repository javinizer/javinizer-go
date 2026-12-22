package organizer

import (
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"

	"github.com/spf13/afero"
)

type hookFS struct {
	afero.Fs
	stat     func(afero.Fs, string) (os.FileInfo, error)
	open     func(afero.Fs, string) (afero.File, error)
	mkdirAll func(afero.Fs, string, os.FileMode) error
	rename   func(afero.Fs, string, string) error
	remove   func(afero.Fs, string) error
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

func lstatFallback(b afero.Fs, name string) (os.FileInfo, bool, error) {
	if lst, ok := b.(afero.Lstater); ok {
		return lst.LstatIfPossible(name)
	}
	info, err := b.Stat(name)
	return info, false, err
}

type hookLstaterFS struct {
	*hookFS
	lstat func(afero.Fs, string) (os.FileInfo, bool, error)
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
	return lstatFallback(h.Fs, name)
}

type hookLinkReaderFS struct {
	*hookLstaterFS
	readlink func(afero.Fs, string) (string, error)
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

type plainStatFs struct{ afero.Fs }

func (f plainStatFs) ReadlinkIfPossible(name string) (string, error) {
	if lr, ok := f.Fs.(afero.LinkReader); ok {
		return lr.ReadlinkIfPossible(name)
	}
	return "", os.ErrNotExist
}

func newForceStatFallbackFS(base afero.Fs) *hookLinkReaderFS {
	return &hookLinkReaderFS{hookLstaterFS: newHookLstaterFS(base, &hookLstaterFS{
		lstat: func(b afero.Fs, name string) (os.FileInfo, bool, error) {
			info, err := b.Stat(name)
			return info, false, err
		},
	})}
}

func newFailStatPathsFS(base afero.Fs, fail, failOpen map[string]error) *hookLinkReaderFS {
	return &hookLinkReaderFS{hookLstaterFS: &hookLstaterFS{
		hookFS: &hookFS{
			Fs: base,
			stat: func(b afero.Fs, name string) (os.FileInfo, error) {
				if err, ok := fail[normKey(name)]; ok {
					return nil, err
				}
				return b.Stat(name)
			},
			open: func(b afero.Fs, name string) (afero.File, error) {
				if err, ok := failOpen[normKey(name)]; ok {
					return nil, err
				}
				return b.Open(name)
			},
		},
		lstat: func(b afero.Fs, name string) (os.FileInfo, bool, error) {
			if err, ok := fail[normKey(name)]; ok {
				return nil, true, err
			}
			return lstatFallback(b, name)
		},
	}}
}

func newStatFailBaseFS(base afero.Fs, targetBase string, retErr error) *hookLstaterFS {
	return newHookLstaterFS(base, &hookLstaterFS{
		hookFS: &hookFS{Fs: base, stat: func(b afero.Fs, name string) (os.FileInfo, error) {
			if filepath.Base(name) == targetBase {
				return nil, retErr
			}
			return b.Stat(name)
		}},
		lstat: func(b afero.Fs, name string) (os.FileInfo, bool, error) {
			if filepath.Base(name) == targetBase {
				return nil, false, retErr
			}
			return lstatFallback(b, name)
		},
	})
}

func newRenamePolicyFS(base afero.Fs, failPair func(oldPath, newPath string) bool) *hookFS {
	return &hookFS{Fs: base, rename: func(b afero.Fs, oldPath, newPath string) error {
		if failPair != nil && failPair(oldPath, newPath) {
			return errors.New("injected rename failure")
		}
		return b.Rename(oldPath, newPath)
	}}
}

func newRollbackRefusedFS(base afero.Fs, oldPath, newPath string) (*hookFS, *atomic.Bool) {
	var fired atomic.Bool
	return &hookFS{Fs: base, rename: func(b afero.Fs, oldname, newname string) error {
		if filepath.Clean(oldname) == filepath.Clean(oldPath) && filepath.Clean(newname) == filepath.Clean(newPath) && fired.CompareAndSwap(false, true) {
			return &os.PathError{Op: "rename", Path: oldname, Err: syscall.EACCES}
		}
		return b.Rename(oldname, newname)
	}}, &fired
}
