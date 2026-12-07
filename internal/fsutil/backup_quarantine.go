package fsutil

import (
	cryptorand "crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/logging"
)

// BackupQuarantineSuffix names the one-shot quarantine sibling of a journaled backup.
const BackupQuarantineSuffix = ".dlq."

// BackupQuarantineClaimTries bounds the unpredictable quarantine reservation draw loop.
const BackupQuarantineClaimTries = 64

var backupQuarantineNamePattern = regexp.MustCompile(`\.dlq\.[0-9a-f]{32}$`)

// ErrOpenNoFollowSymlink reports that OpenReadOnlyNoFollow encountered a reparse point or symlink.
var ErrOpenNoFollowSymlink = errors.New("backup became a symlink before open")

// ErrQuarantineVanished reports that a quarantined backup disappeared before verified unlink completed.
var ErrQuarantineVanished = errors.New("quarantined backup vanished before its verified unlink completed")

// ErrQuarantineRestoreFailed reports that a quarantined backup could not be moved back onto its journaled name.
var ErrQuarantineRestoreFailed = errors.New("quarantined backup could not be restored onto its journaled name")

// StatIdentity extracts the platform dev/inode pair from info when exposed.
func StatIdentity(info os.FileInfo) (device, inode uint64, ok bool) {
	return boundObjectIdentity(info)
}

// IsBackupQuarantineName reports whether name carries the backup quarantine suffix grammar.
func IsBackupQuarantineName(name string) bool {
	return backupQuarantineNamePattern.MatchString(name)
}

// OriginalBackupFromQuarantine strips the quarantine suffix from path.
func OriginalBackupFromQuarantine(path string) string {
	suffix := backupQuarantineNamePattern.FindString(path)
	return strings.TrimSuffix(path, suffix)
}

// BackupQuarantinePlaceholderMatches reports whether cur still names the claimed 0-byte reservation placeholder.
func BackupQuarantinePlaceholderMatches(cur, claim os.FileInfo) bool {
	if cur == nil || cur.Mode()&os.ModeSymlink != 0 || !cur.Mode().IsRegular() || cur.Size() != 0 || !cur.ModTime().Equal(claim.ModTime()) {
		return false
	}
	if claimDev, claimIno, claimOK := boundObjectIdentity(claim); claimOK {
		if curDev, curIno, curOK := boundObjectIdentity(cur); curOK && (claimDev != curDev || claimIno != curIno) {
			return false
		}
	}
	return true
}

func isNotExistErr(err error) bool {
	return errors.Is(err, os.ErrNotExist) || os.IsNotExist(err)
}

// ClaimBackupQuarantineName reserves an unpredictable O_EXCL quarantine sibling for backup.
func ClaimBackupQuarantineName(fs afero.Fs, backup string, randReader io.Reader, logPrefix string) (string, os.FileInfo, error) {
	if randReader == nil {
		randReader = cryptorand.Reader
	}
	for attempt := 0; attempt < BackupQuarantineClaimTries; attempt++ {
		var token [16]byte
		if _, err := io.ReadFull(randReader, token[:]); err != nil {
			return "", nil, fmt.Errorf("quarantine token for %s: %w", backup, err)
		}
		candidate := backup + BackupQuarantineSuffix + hex.EncodeToString(token[:])
		if _, err := asideLstat(fs, candidate); err == nil {
			continue
		} else if !isNotExistErr(err) {
			return "", nil, fmt.Errorf("inspect quarantine candidate %s: %w", candidate, err)
		}
		reservation, rerr := fs.OpenFile(candidate, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		switch {
		case rerr == nil:
			info, serr := reservation.Stat()
			if serr != nil {
				_ = reservation.Close()
				logging.Warnf("%squarantine reservation %s left in place — its identity could not be proven (%v); manual cleanup advised", logPrefix, candidate, serr)
				return "", nil, fmt.Errorf("stat quarantine reservation %s: %w", candidate, serr)
			}
			if cerr := reservation.Close(); cerr != nil {
				ReleaseBackupQuarantineReservation(fs, candidate, info, logPrefix)
				return "", nil, fmt.Errorf("close quarantine reservation %s: %w", candidate, cerr)
			}
			SetHiddenAttribute(fs, candidate)
			return candidate, info, nil
		case os.IsExist(rerr):
			continue
		default:
			return "", nil, fmt.Errorf("reserve quarantine candidate %s: %w", candidate, rerr)
		}
	}
	return "", nil, fmt.Errorf("quarantine names exhausted for %s after %d attempts", backup, BackupQuarantineClaimTries)
}

// BackupQuarantineReservationStillOurs verifies that quarantine still addresses the claimed 0-byte placeholder.
func BackupQuarantineReservationStillOurs(fs afero.Fs, quarantine string, claim os.FileInfo) error {
	absoluteQuarantine, _ := filepath.Abs(quarantine)
	cur, err := asideLstat(fs, quarantine)
	switch {
	case err != nil:
		return fmt.Errorf("inspect quarantine reservation %s before the move: %w", absoluteQuarantine, err)
	case cur == nil || cur.Mode()&os.ModeSymlink != 0 || !cur.Mode().IsRegular() || cur.Size() != 0 || !cur.ModTime().Equal(claim.ModTime()):
		return fmt.Errorf("quarantine reservation %s no longer names the claimed empty placeholder (foreign reservation swap) — foreign bytes preserved: %w", absoluteQuarantine, ErrPublishCollision)
	}
	if claimDev, claimIno, claimOK := boundObjectIdentity(claim); claimOK {
		if curDev, curIno, curOK := boundObjectIdentity(cur); curOK && (claimDev != curDev || claimIno != curIno) {
			return fmt.Errorf("quarantine reservation %s no longer names the claimed placeholder (dev/inode mismatch) — foreign bytes preserved: %w", absoluteQuarantine, ErrPublishCollision)
		}
	}
	return nil
}

// ReleaseBackupQuarantineReservation removes a claimed quarantine placeholder only when its identity matches at unlink adjacency.
func ReleaseBackupQuarantineReservation(fs afero.Fs, quarantine string, claim os.FileInfo, logPrefix string) {
	cur, lerr := asideLstat(fs, quarantine)
	switch {
	case isNotExistErr(lerr):
		return
	case lerr != nil:
		logging.Warnf("%sfailed quarantine-reservation cleanup of %s refused — the reservation could not be inspected before its release (%v); the occupant is left byte-intact", logPrefix, quarantine, lerr)
		return
	case !BackupQuarantinePlaceholderMatches(cur, claim):
		logging.Warnf("%sfailed quarantine-reservation cleanup of %s refused — the reservation no longer names our claimed placeholder; the occupant is left byte-intact", logPrefix, quarantine)
		return
	}
	repro, rerr := asideLstat(fs, quarantine)
	if rerr != nil {
		if isNotExistErr(rerr) {
			return
		}
		logging.Warnf("%sfailed quarantine-reservation cleanup of %s refused at the adjacency re-proof (%v); the occupant is left byte-intact", logPrefix, quarantine, rerr)
		return
	}
	if !BackupQuarantinePlaceholderMatches(repro, claim) || !BackupQuarantinePlaceholderMatches(repro, cur) {
		logging.Warnf("%sfailed quarantine-reservation cleanup of %s refused — the reservation changed identity between the proof and the unlink; the occupant is left byte-intact", logPrefix, quarantine)
		return
	}
	_ = fs.Remove(quarantine)
}

// MoveVerifiedBackupToQuarantine moves backup onto the reserved quarantine name via a conditional take-aside and no-replace publish.
func MoveVerifiedBackupToQuarantine(fs afero.Fs, backup, quarantine string, reservation os.FileInfo, handle afero.File, randReader io.Reader, logPrefix string) error {
	taken, takenClaim, cerr := ClaimBackupQuarantineName(fs, backup, randReader, logPrefix)
	if cerr != nil {
		ReleaseBackupQuarantineReservation(fs, quarantine, reservation, logPrefix)
		return fmt.Errorf("reserve the take-aside name for quarantine %s: %w", quarantine, cerr)
	}
	hold, terr := TakeAside(TakeAsideSpec{
		FS:      fs,
		Src:     quarantine,
		Scratch: taken,
		Claim:   takenClaim,
		Prove: func(moved os.FileInfo) error {
			if !BackupQuarantinePlaceholderMatches(moved, reservation) {
				return fmt.Errorf("object taken aside from %s is not the claimed reservation placeholder — foreign bytes preserved: %w", quarantine, ErrPublishCollision)
			}
			return nil
		},
	})
	if terr != nil {
		ReleaseBackupQuarantineReservation(fs, quarantine, reservation, logPrefix)
		return fmt.Errorf("take-aside of the quarantine reservation %s: %w", quarantine, terr)
	}
	if _, lerr := asideLstat(fs, quarantine); lerr == nil {
		rerr := hold.Restore()
		if rerr == nil {
			ReleaseBackupQuarantineReservation(fs, quarantine, reservation, logPrefix)
		}
		return errors.Join(
			fmt.Errorf("quarantine reservation %s re-occupied between the take-aside and the source-freedom proof (plant preserved): %w", quarantine, ErrPublishCollision),
			rerr,
		)
	} else if !isNotExistErr(lerr) {
		rerr := hold.Restore()
		if rerr == nil {
			ReleaseBackupQuarantineReservation(fs, quarantine, reservation, logPrefix)
		}
		return errors.Join(
			fmt.Errorf("quarantine reservation %s indeterminate after the take-aside: %w", quarantine, lerr),
			rerr,
		)
	}
	if handle != nil && PathBackslashesAreSeparators {
		_ = handle.Close()
	}
	if moveErr := PublishNoReplace(fs, backup, quarantine); moveErr != nil && !PublishCompleted(moveErr) {
		rerr := hold.Restore()
		if rerr == nil {
			ReleaseBackupQuarantineReservation(fs, quarantine, reservation, logPrefix)
		}
		return errors.Join(
			fmt.Errorf("quarantine handoff (no-replace move of the verified object onto %s): %w", quarantine, moveErr),
			rerr,
		)
	} else if moveErr != nil {
		logging.Warnf("%squarantine handoff of backup %s onto %s completed with a staged-residue error (%v) — the publish provably landed; treating the quarantine as INSTALLED", logPrefix, backup, quarantine, moveErr)
	}
	if uerr := hold.Unlink(); uerr != nil {
		logging.Warnf("%stake-aside release of the quarantine reservation placeholder at %s failed: %v — inert scratch retained for manual cleanup", logPrefix, hold.Scratch(), uerr)
	}
	return nil
}

// BackupQuarantineSpec configures QuarantineVerifiedBackup.
type BackupQuarantineSpec struct {
	FS             afero.Fs
	Backup         string
	Phase          string
	Handle         afero.File
	Verified       os.FileInfo
	RandReader     io.Reader
	LogPrefix      string
	LogRetainedMsg string
	Refuse         func(backup, phase, reason string) error
}

// BackupQuarantineHold tracks a verified backup moved aside to a quarantine sibling pending final unlink or restore.
type BackupQuarantineHold struct {
	fs             afero.Fs
	backup         string
	phase          string
	quarantine     string
	quar           os.FileInfo
	moved          bool
	unlinked       bool
	logPrefix      string
	logRetainedMsg string
	refuse         func(backup, phase, reason string) error
}

// NewUnlinkedBackupQuarantineHold constructs an already-completed hold for backups absent before quarantine.
func NewUnlinkedBackupQuarantineHold(fs afero.Fs, backup, phase string) *BackupQuarantineHold {
	return &BackupQuarantineHold{fs: fs, backup: backup, phase: phase, unlinked: true}
}

// QuarantinePath returns the quarantine sibling path holding the moved backup.
func (h *BackupQuarantineHold) QuarantinePath() string {
	return h.quarantine
}

// Moved reports whether the verified backup currently resides at the quarantine path.
func (h *BackupQuarantineHold) Moved() bool {
	return h.moved
}

// Unlinked reports whether the verified unlink completed (or the backup was already absent).
func (h *BackupQuarantineHold) Unlinked() bool {
	return h.unlinked
}

// QuarantineVerifiedBackup moves a verified backup onto a reserved quarantine sibling and re-proves its identity there.
func QuarantineVerifiedBackup(spec BackupQuarantineSpec) (*BackupQuarantineHold, error) {
	retainedMsg := spec.LogRetainedMsg
	if retainedMsg == "" {
		retainedMsg = "journal entry retained live"
	}
	absoluteBackup, _ := filepath.Abs(spec.Backup)
	quarantine, reservation, cerr := ClaimBackupQuarantineName(spec.FS, spec.Backup, spec.RandReader, spec.LogPrefix)
	if cerr != nil {
		logging.Warnf("%s%s could not reserve a quarantine name for backup %s: %v — %s", spec.LogPrefix, spec.Phase, absoluteBackup, cerr, retainedMsg)
		return nil, cerr
	}
	if rerr := BackupQuarantineReservationStillOurs(spec.FS, quarantine, reservation); rerr != nil {
		logging.Warnf("%s%s refused the quarantine move for backup %s: %v — %s", spec.LogPrefix, spec.Phase, absoluteBackup, rerr, retainedMsg)
		return nil, rerr
	}
	if renErr := MoveVerifiedBackupToQuarantine(spec.FS, spec.Backup, quarantine, reservation, spec.Handle, spec.RandReader, spec.LogPrefix); renErr != nil {
		logging.Warnf("%s%s failed to quarantine backup %s before removal: %v — %s", spec.LogPrefix, spec.Phase, absoluteBackup, renErr, retainedMsg)
		return nil, renErr
	}
	hold := &BackupQuarantineHold{
		fs:             spec.FS,
		backup:         spec.Backup,
		phase:          spec.Phase,
		quarantine:     quarantine,
		moved:          true,
		logPrefix:      spec.LogPrefix,
		logRetainedMsg: retainedMsg,
		refuse:         spec.Refuse,
	}
	quarInfo, qerr := asideLstat(spec.FS, quarantine)
	switch {
	case isNotExistErr(qerr):
		hold.moved = false
		absoluteQuarantine, _ := filepath.Abs(quarantine)
		return hold, fmt.Errorf("%w: %s (quarantine %s empty at the post-move re-verify)", ErrQuarantineVanished, absoluteBackup, absoluteQuarantine)
	case qerr != nil:
		logging.Warnf("%s%s failed to re-verify quarantined backup %s (quarantine %s) before removal: %v — %s", spec.LogPrefix, spec.Phase, absoluteBackup, quarantine, qerr, retainedMsg)
		return hold, hold.restoreOrJoin(qerr)
	}
	if quarInfo == nil || quarInfo.Mode()&os.ModeSymlink != 0 || !quarInfo.Mode().IsRegular() {
		return hold, hold.restoreOrJoin(spec.Refuse(spec.Backup, spec.Phase, fmt.Sprintf("quarantined object at %s is not the verified regular file", quarantine)))
	}
	if verDev, verIno, verOK := boundObjectIdentity(spec.Verified); verOK {
		if quarDev, quarIno, quarOK := boundObjectIdentity(quarInfo); quarOK && (verDev != quarDev || verIno != quarIno) {
			return hold, hold.restoreOrJoin(spec.Refuse(spec.Backup, spec.Phase, fmt.Sprintf("quarantined object at %s is not the verified object (dev/inode mismatch) — foreign bytes preserved", quarantine)))
		}
	}
	if quarInfo.Size() != spec.Verified.Size() || !quarInfo.ModTime().Equal(spec.Verified.ModTime()) {
		return hold, hold.restoreOrJoin(spec.Refuse(spec.Backup, spec.Phase, fmt.Sprintf("quarantined object at %s metadata differs from the verified object — foreign bytes preserved", quarantine)))
	}
	hold.quar = quarInfo
	return hold, nil
}

// Restore moves the quarantined backup back onto its journaled path without replacing an occupied target.
func (h *BackupQuarantineHold) Restore() error {
	if !h.moved || h.unlinked {
		return nil
	}
	if err := PublishNoReplace(h.fs, h.quarantine, h.backup); err != nil {
		logging.Warnf("%s%s failed to restore quarantined backup %s from %s after the removal wedge: %v — the original bytes stay recoverable at the quarantine name, the journaled name is unowned", h.logPrefix, h.phase, h.backup, h.quarantine, err)
		return fmt.Errorf("%w: %s stays recoverable at quarantine %s: %v", ErrQuarantineRestoreFailed, h.backup, h.quarantine, err)
	}
	h.moved = false
	return nil
}

func (h *BackupQuarantineHold) restoreOrJoin(err error) error {
	if rerr := h.Restore(); rerr != nil {
		return errors.Join(err, rerr)
	}
	return err
}

// RemoveVerified re-verifies the quarantined backup and removes it via identity-bound UnlinkVerified.
func (h *BackupQuarantineHold) RemoveVerified() error {
	if h.unlinked {
		return nil
	}
	absoluteBackup, _ := filepath.Abs(h.backup)
	cur, lerr := asideLstat(h.fs, h.quarantine)
	switch {
	case isNotExistErr(lerr):
		h.moved = false
		absoluteQuarantine, _ := filepath.Abs(h.quarantine)
		return fmt.Errorf("%w: %s (quarantine %s empty at the unlink)", ErrQuarantineVanished, absoluteBackup, absoluteQuarantine)
	case lerr != nil:
		logging.Warnf("%s%s failed to re-verify quarantined backup %s (quarantine %s) at the unlink: %v — %s", h.logPrefix, h.phase, absoluteBackup, h.quarantine, lerr, h.logRetainedMsg)
		return h.restoreOrJoin(lerr)
	}
	if cur == nil || cur.Mode()&os.ModeSymlink != 0 || !cur.Mode().IsRegular() {
		return h.restoreOrJoin(h.refuse(h.backup, h.phase, fmt.Sprintf("quarantine %s no longer names the verified regular file at the unlink", h.quarantine)))
	}
	if quarDev, quarIno, quarOK := boundObjectIdentity(h.quar); quarOK {
		if curDev, curIno, curOK := boundObjectIdentity(cur); curOK && (quarDev != curDev || quarIno != curIno) {
			return h.restoreOrJoin(h.refuse(h.backup, h.phase, fmt.Sprintf("quarantine %s names a different object than the re-verified one at the unlink (dev/inode mismatch) — foreign bytes preserved", h.quarantine)))
		}
	}
	if cur.Size() != h.quar.Size() || !cur.ModTime().Equal(h.quar.ModTime()) {
		return h.restoreOrJoin(h.refuse(h.backup, h.phase, fmt.Sprintf("quarantine %s metadata changed between the re-verify and the unlink — foreign bytes preserved", h.quarantine)))
	}
	if uerr := UnlinkVerified(h.fs, h.quarantine, h.quar); uerr != nil {
		if errors.Is(uerr, ErrTakeAsideVanished) {
			h.moved = false
			absoluteQuarantine, _ := filepath.Abs(h.quarantine)
			return fmt.Errorf("%w: %s (quarantine %s vanished under the unlink)", ErrQuarantineVanished, absoluteBackup, absoluteQuarantine)
		}
		logging.Warnf("%s%s failed to bound-unlink quarantined backup %s (quarantine %s): %v", h.logPrefix, h.phase, absoluteBackup, h.quarantine, uerr)
		return h.restoreOrJoin(uerr)
	}
	h.moved = false
	h.unlinked = true
	return nil
}
