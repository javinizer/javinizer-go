package fsutil

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"github.com/spf13/afero"
)

// ErrPublishCollision classifies a no-replace publish whose destination was occupied by a foreign writer between the caller's existence classification and the publish itself (POSTER-WRITE-HARDENING wave-15, codex P2): a plain ReplaceFile/rename would destroy the racer's bytes with no backup and no ledger entry.
var ErrPublishCollision = errors.New("no-replace publish destination already occupied")

// ErrPublishNoReplaceUnsupported means the destination filesystem cannot express an ATOMIC no-replace publish at all — the kernel no-replace primitive (renameat2 RENAME_NOREPLACE) is unimplemented/rejected AND hard links are unsupported (FAT/exFAT-class media volumes answer link(2) with EPERM/ENOSYS/EOPNOTSUPP/ENOTSUP).
var ErrPublishNoReplaceUnsupported = errors.New("filesystem cannot express an atomic no-replace publish")

// ErrPublishCompleted classifies a publish error returned AFTER the staged bytes were installed at the destination name (wave-20, codex P2, PR#215): the POSIX hard-link fallback's staged-source cleanup can fail AFTER link(2) created the destination link, and when the destination rollback ALSO fails the name stays occupied by the staged bytes even though an error returns.
var ErrPublishCompleted = errors.New("publish completed despite the returned error")

// PublishRefusal reports whether err carries one of the typed no-replace REFUSAL classes — ErrPublishCollision (a foreign writer owns the name now) or ErrPublishNoReplaceUnsupported (the volume cannot express an atomic no-replace publish at all).
func PublishRefusal(err error) bool {
	return errors.Is(err, ErrPublishCollision) || errors.Is(err, ErrPublishNoReplaceUnsupported)
}

// PublishCompleted reports whether err carries ErrPublishCompleted — a publish error returned AFTER the staged bytes were installed at the destination name (the POSIX hard-link fallback's staged-source cleanup with a failed destination-rollback leg).
func PublishCompleted(err error) bool {
	return errors.Is(err, ErrPublishCompleted)
}

// ErrPublishNoReplaceLinkFailed classifies a POSIX hard-link fallback failure that is NEITHER an occupied destination (ErrPublishCollision), NOR an unsupported-volume refusal (ErrPublishNoReplaceUnsupported), NOR a completed publish (ErrPublishCompleted) — EMLINK, EACCES, EIO, a missing staged source, and every other unexpected link(2) failure (wave-29, codex P2, PR#215).
var ErrPublishNoReplaceLinkFailed = errors.New("no-replace hard-link publish failed")

// ErrPublishNoReplaceRollbackUnverified classifies the POSIX hard-link fallback's rollback REFUSAL (wave-32, codex local review round 2, PR#215 finding R3): link(2) landed the staged inode at the destination and the staged-source unlink then failed, so the fallback tried to undo the destination link by pathname — but the pathname could NO LONGER be re-proven to name the just-linked inode (a foreign replacement claimed it in the link→unlink window, it vanished, or the reverify answer was indeterminate).
var ErrPublishNoReplaceRollbackUnverified = errors.New("no-replace publish rollback could not re-prove the destination")

// ErrPublishNoReplaceStagedUnverified classifies the POSIX hard-link fallback's staged-cleanup REFUSAL (wave-33, codex local review round 3, PR#215 finding R2): link(2) already landed the staged inode at the destination, but the staged NAME could no longer be re-proven to address the just-linked object before its unlink — a foreign writer swapped the staged name inside the link→unlink window (or mutated/re-stamped the object), or the reverify lookup itself was indeterminate.
var ErrPublishNoReplaceStagedUnverified = errors.New("no-replace publish staged source could not be re-proven after linking")

// ErrPublishSuccessorUnproven classifies a publish error where the destination name's CURRENT occupant is explicitly NOT provably the object this operation installed (codex P1, PR#276, PRRT_kwDORn9KaM6nsX9a).
var ErrPublishSuccessorUnproven = errors.New("publish destination holds an explicitly unproven successor")

// PublishSuccessorUnproven reports whether err carries ErrPublishSuccessorUnproven — the destination name's current occupant is explicitly unproven as this operation's own install (the verified hard-link post-link successor leg), so the entry must be RETAINED byte-intact rather than observed, moved, or unlinked as installed output.
func PublishSuccessorUnproven(err error) bool {
	return errors.Is(err, ErrPublishSuccessorUnproven)
}

func linkUnsupportedClass(err error) bool {
	return errors.Is(err, syscall.EPERM) ||
		errors.Is(err, syscall.ENOSYS) ||
		errors.Is(err, syscall.EOPNOTSUPP) ||
		errors.Is(err, syscall.ENOTSUP)
}

func publishCollision(dst string) error {
	return fmt.Errorf("%w: %s", ErrPublishCollision, dst)
}

func publishNoReplaceVirtual(fs afero.Fs, src, dst string) error {
	var err error
	if ls, ok := fs.(afero.Lstater); ok {
		_, _, err = ls.LstatIfPossible(dst)
	} else {
		_, err = fs.Stat(dst)
	}
	switch {
	case err == nil:
		return publishCollision(dst)
	case !os.IsNotExist(err):
		return fmt.Errorf("classify no-replace publish destination %s: %w", dst, err)
	}
	if err := fs.Rename(src, dst); err != nil {
		if os.IsExist(err) {
			return publishCollision(dst)
		}
		return err
	}
	return nil
}
