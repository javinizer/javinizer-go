//go:build linux

package downloader

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"github.com/spf13/afero"
	"golang.org/x/sys/unix"
)

var backupExchangeKernel = func(src, dst string) error {
	return unix.Renameat2(unix.AT_FDCWD, src, unix.AT_FDCWD, dst, unix.RENAME_EXCHANGE)
}

func handoffToReservedBackup(fsys afero.Fs, destPath, backupPath string, claim os.FileInfo) error {
	if exchanged, err := exchangeBackupHandoff(fsys, destPath, backupPath, claim); exchanged {
		return err
	}
	return handoffViaVerifiedRename(fsys, destPath, backupPath, claim)
}

func exchangeBackupHandoff(fsys afero.Fs, destPath, backupPath string, claim os.FileInfo) (bool, error) {
	if _, ok := fsys.(*afero.OsFs); !ok {
		return false, nil
	}
	err := backupExchangeKernel(destPath, backupPath)
	switch {
	case err == nil:
		return true, releaseExchangedPlaceholder(fsys, destPath, claim)
	case errors.Is(err, syscall.ENOSYS), errors.Is(err, syscall.EINVAL), errors.Is(err, syscall.EOPNOTSUPP):
		return false, nil
	default:
		releaseClaimedReservation(fsys, backupPath, claim)
		return true, fmt.Errorf("atomic backup exchange %s -> %s: %w", destPath, backupPath, err)
	}
}
