//go:build !windows

package fsutil

import "github.com/spf13/afero"

func openVerifiedSource(fs afero.Fs, path string) (afero.File, error) {
	return fs.Open(path)
}
