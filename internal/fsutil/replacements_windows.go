//go:build windows

package fsutil

import (
	"os"

	"github.com/spf13/afero"
)

func restoreStagingMode(fs afero.Fs, staged string, fh afero.File, perm os.FileMode) error {
	if of, ok := osStagingHandle(fs, fh); ok {
		_ = stagedHandleChmod(of, perm)
		return nil
	}
	return fs.Chmod(stagedVirtualModePath(staged), perm)
}

// RestoreStagingOwnership is a no-op on Windows: ownership is modeled by ACL entries, not uid/gid, and the fd-scoped chown has no Windows implementation.
func RestoreStagingOwnership(fs afero.Fs, staged afero.File, source os.FileInfo) {}
