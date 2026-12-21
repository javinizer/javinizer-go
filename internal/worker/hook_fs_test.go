package worker

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/afero"
)

type hookFS struct {
	afero.Fs
	open     func(base afero.Fs, name string) (afero.File, error)
	openFile func(base afero.Fs, name string, flag int, perm os.FileMode) (afero.File, error)
	create   func(base afero.Fs, name string) (afero.File, error)
	stat     func(base afero.Fs, name string) (os.FileInfo, error)
	mkdirAll func(base afero.Fs, path string, perm os.FileMode) error
	rename   func(base afero.Fs, oldname, newname string) error
	remove   func(base afero.Fs, name string) error
}

func (h *hookFS) Open(name string) (afero.File, error) {
	if h.open != nil {
		return h.open(h.Fs, name)
	}
	return h.Fs.Open(name)
}

func (h *hookFS) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if h.openFile != nil {
		return h.openFile(h.Fs, name, flag, perm)
	}
	return h.Fs.OpenFile(name, flag, perm)
}

func (h *hookFS) Create(name string) (afero.File, error) {
	if h.create != nil {
		return h.create(h.Fs, name)
	}
	return h.Fs.Create(name)
}

func (h *hookFS) Stat(name string) (os.FileInfo, error) {
	if h.stat != nil {
		return h.stat(h.Fs, name)
	}
	return h.Fs.Stat(name)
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

func newOpenFailSuffixFS(base afero.Fs, suffix, msg string) *hookFS {
	err := errors.New(msg)
	want := filepath.ToSlash(suffix)
	return &hookFS{
		Fs: base,
		open: func(b afero.Fs, name string) (afero.File, error) {
			if strings.HasSuffix(filepath.ToSlash(name), want) {
				return nil, err
			}
			return b.Open(name)
		},
	}
}

func newOpenFailAfterNFS(base afero.Fs, suffix string, allow int) *hookFS {
	count := 0
	want := filepath.ToSlash(suffix)
	return &hookFS{
		Fs: base,
		open: func(b afero.Fs, name string) (afero.File, error) {
			if strings.HasSuffix(filepath.ToSlash(name), want) {
				count++
				if count > allow {
					return nil, errors.New("open wedged")
				}
			}
			return b.Open(name)
		},
	}
}

func newOpenFailExactFS(base afero.Fs, target string, err error) *hookFS {
	return &hookFS{
		Fs: base,
		open: func(b afero.Fs, name string) (afero.File, error) {
			if filepath.ToSlash(name) == filepath.ToSlash(target) {
				return nil, err
			}
			return b.Open(name)
		},
	}
}

func newStatFailSuffixFS(base afero.Fs, suffix string, err error) *hookFS {
	return &hookFS{
		Fs: base,
		stat: func(b afero.Fs, name string) (os.FileInfo, error) {
			if strings.HasSuffix(name, suffix) {
				return nil, err
			}
			return b.Stat(name)
		},
	}
}

func newRemoveFailAllFS(base afero.Fs, msg string) *hookFS {
	err := errors.New(msg)
	return &hookFS{
		Fs:     base,
		remove: func(afero.Fs, string) error { return err },
	}
}

func newRemoveFailSuffixFS(base afero.Fs, suffix, msg string) *hookFS {
	err := errors.New(msg)
	return &hookFS{
		Fs: base,
		remove: func(b afero.Fs, name string) error {
			if strings.HasSuffix(name, suffix) {
				return err
			}
			return b.Remove(name)
		},
	}
}

func newRemoveFailExactOrSuffixFS(base afero.Fs, target, msg string) *hookFS {
	err := errors.New(msg)
	want := filepath.ToSlash(target)
	return &hookFS{
		Fs: base,
		remove: func(b afero.Fs, name string) error {
			got := filepath.ToSlash(name)
			if got == want || strings.HasSuffix(got, target) {
				return err
			}
			return b.Remove(name)
		},
	}
}

func newRenameFailAllFS(base afero.Fs, msg string) *hookFS {
	err := errors.New(msg)
	return &hookFS{
		Fs:     base,
		rename: func(afero.Fs, string, string) error { return err },
	}
}

func newSeqRenameFailFS(base afero.Fs, failOn map[int]bool) *hookFS {
	fs, _ := newCountedSeqRenameFailFS(base, failOn)
	return fs
}

func newCountedSeqRenameFailFS(base afero.Fs, failOn map[int]bool) (*hookFS, *int) {
	call := 0
	return &hookFS{
		Fs: base,
		rename: func(b afero.Fs, oldname, newname string) error {
			call++
			if failOn[call] {
				return errors.New("simulated rename failure")
			}
			return b.Rename(oldname, newname)
		},
	}, &call
}

func newWriteOpenFailSuffixFS(base afero.Fs, suffix, msg string) *hookFS {
	err := errors.New(msg)
	return &hookFS{
		Fs: base,
		openFile: func(b afero.Fs, name string, flag int, perm os.FileMode) (afero.File, error) {
			if strings.HasSuffix(name, suffix) && (flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC) != 0) {
				return nil, err
			}
			return b.OpenFile(name, flag, perm)
		},
	}
}

func newCreateWedgeFS(base afero.Fs, contains string) *hookFS {
	return &hookFS{
		Fs: base,
		openFile: func(b afero.Fs, name string, flag int, perm os.FileMode) (afero.File, error) {
			if flag&os.O_CREATE != 0 && strings.Contains(name, contains) {
				return nil, errors.New("create wedged")
			}
			return b.OpenFile(name, flag, perm)
		},
	}
}
