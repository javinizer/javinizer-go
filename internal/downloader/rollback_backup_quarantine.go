package downloader

import (
	cryptorand "crypto/rand"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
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
	absoluteBackup, _ := filepath.Abs(backup)
	info, lerr := lstatBackupCandidate(fsys, backup)
	switch {
	case lerr == nil:
	case os.IsNotExist(lerr):
		return fsutil.NewUnlinkedBackupQuarantineHold(fsys, backup, phase), nil
	default:
		logging.Warnf("downloader: %s failed to inspect backup %s before removal: %v; journal entry remains armed", phase, backup, lerr)
		return nil, lerr
	}
	if info == nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, refuseRollbackBackupRemoval(backup, phase, "name no longer names the copied object (foreign occupant preserved)")
	}
	if copiedFrom != nil {
		if srcDev, srcIno, srcOK := restoreSourceIdentity(copiedFrom); srcOK {
			if curDev, curIno, curOK := restoreSourceIdentity(info); curOK && (srcDev != curDev || srcIno != curIno) {
				return nil, refuseRollbackBackupRemoval(backup, phase, "occupant is not the object the rollback copied (dev/inode mismatch) — foreign bytes preserved")
			}
		}
		if info.Size() != copiedFrom.Size() || !info.ModTime().Equal(copiedFrom.ModTime()) {
			return nil, refuseRollbackBackupRemoval(backup, phase, "occupant metadata differs from the object the rollback copied — foreign bytes preserved")
		}
	}
	handle, oerr := restoreOpenReplacementSource(fsys, backup)
	if oerr != nil {
		if os.IsNotExist(oerr) {
			return fsutil.NewUnlinkedBackupQuarantineHold(fsys, backup, phase), nil
		}
		logging.Warnf("downloader: %s failed to reopen backup %s before removal: %v; journal entry remains armed", phase, absoluteBackup, oerr)
		return nil, oerr
	}
	defer func() { _ = handle.Close() }()
	openedInfo, serr := handle.Stat()
	if serr != nil {
		logging.Warnf("downloader: %s failed to stat opened backup %s before removal: %v; journal entry remains armed", phase, absoluteBackup, serr)
		return nil, serr
	}
	if openedInfo == nil || openedInfo.Mode()&os.ModeSymlink != 0 || !openedInfo.Mode().IsRegular() {
		return nil, refuseRollbackBackupRemoval(backup, phase, "opened object is not the regular file Lstat verified")
	}
	if curDev, curIno, curOK := restoreSourceIdentity(info); curOK {
		if opDev, opIno, opOK := restoreSourceIdentity(openedInfo); opOK && (curDev != opDev || curIno != opIno) {
			return nil, refuseRollbackBackupRemoval(backup, phase, "opened object differs from the Lstat object")
		}
	}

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
