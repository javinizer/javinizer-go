//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package fsutil

import (
	"os"
	"syscall"

	"github.com/spf13/afero"
)

// OpenNoFollowFlag is the platform open(2) flag that refuses final-component symlinks.
const OpenNoFollowFlag = syscall.O_NOFOLLOW

// OpenReadOnlyNoFollow opens path read-only without following a final-component symlink.
func OpenReadOnlyNoFollow(fs afero.Fs, path string) (afero.File, error) {
	return fs.OpenFile(path, os.O_RDONLY|OpenNoFollowFlag, 0)
}
