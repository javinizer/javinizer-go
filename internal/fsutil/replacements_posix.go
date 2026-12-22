//go:build !windows

package fsutil

import (
	"os"
	"syscall"

	"github.com/spf13/afero"
	"golang.org/x/sys/unix"
)

var restoreFchown = unix.Fchown

func restoreStagingMode(fs afero.Fs, staged string, fh afero.File, perm os.FileMode) error {
	if nativeStagingModeMatches(fh, perm) {
		return nil
	}
	if of, ok := osStagingHandle(fs, fh); ok {
		return stagedHandleChmod(of, perm)
	}
	return fs.Chmod(stagedVirtualModePath(staged), perm)
}

// RestoreStagingOwnership re-applies the backup's uid/gid to the staged inode THROUGH ITS OPEN HANDLE (fchown) before the publish replaces the destination.
func RestoreStagingOwnership(fs afero.Fs, staged afero.File, source os.FileInfo) {
	if source == nil {
		return
	}
	of, ok := osStagingHandle(fs, staged)
	if !ok {
		return
	}
	st, ok := source.Sys().(*syscall.Stat_t)
	if !ok {
		return
	}
	_ = restoreFchown(int(of.Fd()), int(st.Uid), int(st.Gid))
}
