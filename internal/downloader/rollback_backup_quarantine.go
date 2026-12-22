package downloader

import (
	cryptorand "crypto/rand"
	"io"
	"os"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/fsutil"
)

var (
	rollbackQuarantineRandReader       io.Reader = cryptorand.Reader
	errRollbackQuarantineRestoreFailed           = fsutil.ErrQuarantineRestoreFailed
	restoreSourceIdentity                        = fsutil.StatIdentity
)

type rollbackBackupQuarantine = fsutil.BackupQuarantineHold

func claimRollbackQuarantineName(fsys afero.Fs, backup string) (string, os.FileInfo, error) {
	return fsutil.ClaimBackupQuarantineName(fsys, backup, rollbackQuarantineRandReader, "downloader: ")
}

func quarantineRollbackBackupForRemoval(fsys afero.Fs, backup string, copiedFrom os.FileInfo, phase string) (*rollbackBackupQuarantine, error) {
	handle, openedInfo, err := fsutil.OpenVerifiedBackupForQuarantine(fsutil.OpenVerifiedBackupSpec{
		FS:             fsys,
		Backup:         backup,
		Phase:          phase,
		CopiedFrom:     copiedFrom,
		CopiedFromNoun: "rollback copied",
		OpenFn:         restoreOpenReplacementSource,
		LogPrefix:      "downloader: ",
		LogRetainedMsg: "journal entry remains armed",
		Refuse:         refuseRollbackBackupRemoval,
	})
	if err != nil {
		return nil, err
	}
	if handle == nil {
		return fsutil.NewUnlinkedBackupQuarantineHold(fsys, backup, phase), nil
	}
	defer func() { _ = handle.Close() }()
	hold, err := fsutil.QuarantineVerifiedBackup(fsutil.BackupQuarantineSpec{
		FS:             fsys,
		Backup:         backup,
		Phase:          phase,
		Handle:         handle,
		Verified:       openedInfo,
		RandReader:     rollbackQuarantineRandReader,
		LogPrefix:      "downloader: ",
		LogRetainedMsg: "journal entry remains armed",
		Refuse:         refuseRollbackBackupRemoval,
	})
	if err != nil {
		return nil, err
	}
	return hold, nil
}
