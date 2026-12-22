//go:build !linux

package downloader

import (
	"os"

	"github.com/spf13/afero"
)

func handoffToReservedBackup(fsys afero.Fs, destPath, backupPath string, claim os.FileInfo) error {
	return handoffViaVerifiedRename(fsys, destPath, backupPath, claim)
}
