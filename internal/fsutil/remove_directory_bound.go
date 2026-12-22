package fsutil

import (
	"fmt"
	"os"

	"github.com/spf13/afero"
)

type boundDirectoryRootInterface interface {
	openDirectory() (afero.File, error)
	RemoveAll(string) error
	Close() error
}

type nativeBoundDirectoryRoot struct{ *os.Root }

func (r nativeBoundDirectoryRoot) openDirectory() (afero.File, error) { return r.Open(".") }

var openBoundDirectoryRoot = func(path string) (boundDirectoryRootInterface, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	return nativeBoundDirectoryRoot{Root: root}, nil
}

var removeBoundDirectoryChild = func(root boundDirectoryRootInterface, child string) error {
	return root.RemoveAll(child)
}

func verifyBoundDirHandle(file afero.File, device, inode uint64, errFmt, path string) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	dev, ino, ok := streamedHandleIdentity(file, info)
	if !ok || dev != device || ino != inode || !info.IsDir() {
		return fmt.Errorf(errFmt, path, ErrTakeAsideForeign)
	}
	return nil
}

func verifyBoundDirPath(fs afero.Fs, path string, device, inode uint64, errFmt string) error {
	current, err := asideLstat(fs, path)
	if err != nil {
		return err
	}
	dev, ino, ok := BoundObjectIdentity(fs, path, current)
	if !ok || dev != device || ino != inode || !current.IsDir() || current.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf(errFmt, path, ErrTakeAsideForeign)
	}
	return nil
}

func removeDirectoryContentsBound(fs afero.Fs, path string, device, inode uint64) error {
	root, err := openBoundDirectoryRoot(path)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	directory, err := root.openDirectory()
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	if err := verifyBoundDirHandle(directory, device, inode, "bound directory %s no longer names the admitted object: %w", path); err != nil {
		return err
	}
	named, err := fs.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = named.Close() }()
	if err := verifyBoundDirHandle(named, device, inode, "filesystem directory %s diverged from the pinned root: %w", path); err != nil {
		return err
	}
	if err := verifyBoundDirPath(fs, path, device, inode, "directory namespace %s changed before bound removal: %w"); err != nil {
		return err
	}
	children, err := directory.Readdirnames(-1)
	if err != nil {
		return err
	}
	for _, child := range children {
		if err := removeBoundDirectoryChild(root, child); err != nil {
			return err
		}
	}
	return nil
}
