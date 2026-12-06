package history

import (
	"os"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/fsutil"
)

const (
	backupQuarantineSuffix     = fsutil.BackupQuarantineSuffix
	backupQuarantineClaimTries = fsutil.BackupQuarantineClaimTries
	restoreSourceNoFollow      = fsutil.OpenNoFollowFlag
)

func claimBackupQuarantineName(fs afero.Fs, backup string) (string, os.FileInfo, error) {
	return fsutil.ClaimBackupQuarantineName(fs, backup, backupQuarantineRandReader, "")
}

func releaseBackupQuarantineReservation(fs afero.Fs, quarantine string, claim os.FileInfo) {
	fsutil.ReleaseBackupQuarantineReservation(fs, quarantine, claim, "")
}
