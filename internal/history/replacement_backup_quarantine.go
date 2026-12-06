package history

import (
	cryptorand "crypto/rand"
	"io"
	"os"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/fsutil"
)

var (
	backupQuarantineRandReader             io.Reader = cryptorand.Reader
	errBackupQuarantineRestoreFailed                 = fsutil.ErrQuarantineRestoreFailed
	errReplacementBackupQuarantineVanished           = fsutil.ErrQuarantineVanished
	restoreSourceIdentity                            = fsutil.StatIdentity
)

type replacementBackupQuarantine = fsutil.BackupQuarantineHold

func isReplacementBackupQuarantineName(name string) bool {
	return fsutil.IsBackupQuarantineName(name)
}

func originalReplacementBackupFromQuarantine(path string) string {
	return fsutil.OriginalBackupFromQuarantine(path)
}

func quarantineVerifiedBackup(fs afero.Fs, backup, phase string, handle afero.File, verified os.FileInfo) (*replacementBackupQuarantine, error) {
	return fsutil.QuarantineVerifiedBackup(fsutil.BackupQuarantineSpec{
		FS:         fs,
		Backup:     backup,
		Phase:      phase,
		Handle:     handle,
		Verified:   verified,
		RandReader: backupQuarantineRandReader,
		Refuse:     refuseReplacementBackupRemoval,
	})
}
