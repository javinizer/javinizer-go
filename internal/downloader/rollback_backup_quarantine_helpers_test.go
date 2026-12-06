package downloader

import (
	"os"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/fsutil"
)

const (
	rollbackQuarantineSuffix     = fsutil.BackupQuarantineSuffix
	rollbackQuarantineClaimTries = fsutil.BackupQuarantineClaimTries
	restoreSourceNoFollow        = fsutil.OpenNoFollowFlag
)

var errRollbackQuarantineVanished = fsutil.ErrQuarantineVanished

func moveVerifiedRollbackBackupToQuarantine(fsys afero.Fs, backup, quarantine string, reservation os.FileInfo, handle afero.File) error {
	return fsutil.MoveVerifiedBackupToQuarantine(fsys, backup, quarantine, reservation, handle, rollbackQuarantineRandReader, "downloader: ")
}
