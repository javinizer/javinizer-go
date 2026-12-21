package config

import (
	"errors"
	"os"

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
	onWrite func(p []byte) (int, error)
	onSync  func() error
	onClose func() error
}

func (f *hookFile) Write(p []byte) (int, error) {
	if f.onWrite != nil {
		return f.onWrite(p)
	}
	return f.File.Write(p)
}

func (f *hookFile) Sync() error {
	if f.onSync != nil {
		return f.onSync()
	}
	return f.File.Sync()
}

func (f *hookFile) Close() error {
	if f.onClose != nil {
		return f.onClose()
	}
	return f.File.Close()
}

func newCountingFS(base afero.Fs, openFailAfter, renameFailAfter int) (*hookFS, *int) {
	openCount := 0
	renameCount := 0
	return &hookFS{
		Fs: base,
		onOpen: func(name string) (afero.File, error) {
			openCount++
			if openFailAfter >= 0 && openCount > openFailAfter {
				return nil, errors.New("open boom")
			}
			return base.Open(name)
		},
		onRename: func(oldname, newname string) error {
			renameCount++
			if renameFailAfter >= 0 && renameCount > renameFailAfter {
				return errors.New("rename boom")
			}
			return base.Rename(oldname, newname)
		},
	}, &renameCount
}

func newCountingOpenRenameFS(base afero.Fs, openFailAfter, renameFailAfter int) afero.Fs {
	fs, _ := newCountingFS(base, openFailAfter, renameFailAfter)
	return fs
}

func newFailFileFS(base afero.Fs, writeErr, syncErr, closeErr error) afero.Fs {
	return &hookFS{
		Fs: base,
		onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			file, err := base.OpenFile(name, flag, perm)
			if err != nil {
				return nil, err
			}
			return &hookFile{
				File: file,
				onWrite: func(p []byte) (int, error) {
					if writeErr != nil {
						return 0, writeErr
					}
					return file.Write(p)
				},
				onSync: func() error {
					if syncErr != nil {
						return syncErr
					}
					return file.Sync()
				},
				onClose: func() error {
					if closeErr != nil {
						return closeErr
					}
					return file.Close()
				},
			}, nil
		},
	}
}

func newStatErrFS(base afero.Fs, err error) afero.Fs {
	return &hookFS{
		Fs:     base,
		onStat: func(string) (os.FileInfo, error) { return nil, err },
	}
}
