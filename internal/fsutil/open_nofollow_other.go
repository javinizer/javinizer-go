//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !solaris && !windows

package fsutil

import (
	"os"

	"github.com/spf13/afero"
)

// OpenNoFollowFlag is zero on platforms without a portable O_NOFOLLOW flag.
const OpenNoFollowFlag = 0

// OpenReadOnlyNoFollow opens path read-only on platforms without a portable O_NOFOLLOW flag.
func OpenReadOnlyNoFollow(fs afero.Fs, path string) (afero.File, error) {
	return fs.OpenFile(path, os.O_RDONLY, 0)
}
