package fsutil

import "github.com/spf13/afero"

// TryRemoveEmptyDir removes one directory if it can be read and is empty.
func TryRemoveEmptyDir(fs afero.Fs, path string) bool {
	entries, err := afero.ReadDir(fs, path)
	if err != nil || len(entries) != 0 {
		return false
	}
	return fs.Remove(path) == nil
}
