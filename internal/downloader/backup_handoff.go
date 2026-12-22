package downloader

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
)

func handoffViaVerifiedRename(fsys afero.Fs, destPath, backupPath string, claim os.FileInfo) error {
	if verErr := overwriteBackupReservationStillOurs(fsys, backupPath, claim); verErr != nil {
		return verErr
	}
	scratch, scratchClaim, cerr := claimRollbackQuarantineName(fsys, backupPath)
	if cerr != nil {
		releaseClaimedReservation(fsys, backupPath, claim)
		return fmt.Errorf("reserved backup handoff (take-aside scratch claim): %w", cerr)
	}
	hold, terr := fsutil.TakeAside(fsutil.TakeAsideSpec{
		FS:      fsys,
		Src:     backupPath,
		Scratch: scratch,
		Claim:   scratchClaim,
		Prove: func(moved os.FileInfo) error {
			if !destPlaceholderMatchesClaim(moved, claim) {
				return fmt.Errorf("object taken aside from %s is not the claimed reservation placeholder — foreign bytes preserved: %w", backupPath, fsutil.ErrPublishCollision)
			}
			return nil
		},
	})
	if terr != nil {
		releaseClaimedReservation(fsys, backupPath, claim)
		return fmt.Errorf("reserved backup handoff (take-aside of the reservation): %w", terr)
	}
	if _, lerr := lstatBackupCandidate(fsys, backupPath); lerr == nil {
		rerr := hold.Restore()
		if rerr == nil {
			releaseClaimedReservation(fsys, backupPath, claim)
		}
		return errors.Join(
			fmt.Errorf("reserved backup handoff: %s re-occupied between the take-aside and the source-freedom proof (plant preserved): %w", backupPath, fsutil.ErrPublishCollision),
			rerr,
		)
	} else if !os.IsNotExist(lerr) {
		rerr := hold.Restore()
		if rerr == nil {
			releaseClaimedReservation(fsys, backupPath, claim)
		}
		return errors.Join(
			fmt.Errorf("reserved backup handoff: %s indeterminate after the take-aside: %w", backupPath, lerr),
			rerr,
		)
	}
	if moveErr := fsutil.PublishNoReplace(fsys, destPath, backupPath); moveErr != nil {
		rerr := hold.Restore()
		if rerr == nil {
			releaseClaimedReservation(fsys, backupPath, claim)
		}
		return errors.Join(fmt.Errorf("reserved backup handoff (no-replace move of the destination): %w", moveErr), rerr)
	}
	if uerr := hold.Unlink(); uerr != nil {
		logging.Warnf("downloader: take-aside release of the backup reservation placeholder at %s failed: %v — inert scratch retained for manual cleanup", hold.Scratch(), uerr)
	}
	return nil
}

func releaseClaimedReservation(fsys afero.Fs, backupPath string, claim os.FileInfo) {
	err := overwriteBackupReservationStillOurs(fsys, backupPath, claim)
	if err == nil {
		reproof, rerr := lstatBackupCandidate(fsys, backupPath)
		if rerr != nil || !destPlaceholderMatchesClaim(reproof, claim) {
			logging.Warnf("downloader: failed set-aside cleanup of %s refused — the reservation no longer provably names our claimed placeholder between proof and unlink (%v); the occupant is left byte-intact", backupPath, rerr)
			return
		}
		reproof2, rerr2 := lstatBackupCandidate(fsys, backupPath)
		if rerr2 != nil || !destPlaceholderMatchesClaim(reproof2, claim) || reproof2.ModTime() != reproof.ModTime() || reproof2.Size() != reproof.Size() {
			logging.Warnf("downloader: failed set-aside cleanup of %s refused at the second adjacency proof (%v) — nothing unlinked", backupPath, rerr2)
			return
		}
		_ = fsys.Remove(backupPath)
		return
	}
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	logging.Warnf("downloader: failed set-aside cleanup of %s refused — the reservation no longer provably names our claimed placeholder (%v); the occupant is left byte-intact", backupPath, err)
}

func destPlaceholderMatchesClaim(cur, claim os.FileInfo) bool {
	return fsutil.BackupQuarantinePlaceholderMatches(cur, claim)
}

//nolint:unused // production callers sit on the Linux-tagged exchange leg (backup_handoff_linux.go); host builds exercise this through tests.
func releaseExchangedPlaceholder(fsys afero.Fs, destPath string, claim os.FileInfo) error {
	cur, err := lstatBackupCandidate(fsys, destPath)
	switch {
	case err != nil && os.IsNotExist(err):
		return nil
	case err != nil:
		return fmt.Errorf("inspect exchanged placeholder %s before its removal: %w", destPath, err)
	case !destPlaceholderMatchesClaim(cur, claim):
		logging.Warnf("downloader: exchange-parked placeholder at %s no longer names the claimed reservation — a foreign occupant rode the swap; destination left byte-intact, set-aside backup retained", destPath)
		return fmt.Errorf("placeholder the exchange parked at %s no longer names the claimed reservation (foreign occupant preserved): %w", destPath, fsutil.ErrPublishCollision)
	}
	scratch, scratchClaim, cerr := claimRollbackQuarantineName(fsys, destPath)
	if cerr != nil {
		return fmt.Errorf("reserve take-aside scratch for exchanged placeholder %s: %w", destPath, cerr)
	}
	hold, terr := fsutil.TakeAside(fsutil.TakeAsideSpec{
		FS:      fsys,
		Src:     destPath,
		Scratch: scratch,
		Claim:   scratchClaim,
		Prove: func(moved os.FileInfo) error {
			if !destPlaceholderMatchesClaim(moved, claim) {
				return fmt.Errorf("object taken aside from %s is not the claim's exchange-parked placeholder — foreign bytes preserved: %w", destPath, fsutil.ErrPublishCollision)
			}
			return nil
		},
	})
	if terr != nil {
		return fmt.Errorf("take-aside of exchanged placeholder %s: %w", destPath, terr)
	}
	if uerr := hold.Unlink(); uerr != nil {
		return errors.Join(
			fmt.Errorf("remove take-aside exchanged placeholder %s: %w", hold.Scratch(), uerr),
			hold.Restore(),
		)
	}
	return nil
}
