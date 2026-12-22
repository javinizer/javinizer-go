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
	return cur != nil && cur.Size() == 0 && asideSameObject(cur, claim)
}

func isNotExistErr(err error) bool {
	return errors.Is(err, os.ErrNotExist) || os.IsNotExist(err)
}

// ClaimPlaceholderFile atomically creates an O_EXCL 0-byte reservation at candidate and returns its FileInfo.
func ClaimPlaceholderFile(fs afero.Fs, candidate, kind, openLabel, logPrefix string, hide bool, onCloseFail func(os.FileInfo)) (os.FileInfo, bool, error) {
	reservation, rerr := fs.OpenFile(candidate, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	switch {
	case rerr == nil:
		info, serr := reservation.Stat()
		if serr != nil {
			_ = reservation.Close()
			logging.Warnf("%s%s reservation %s left in place — its identity could not be proven (%v); manual cleanup advised", logPrefix, kind, candidate, serr)
			return nil, false, fmt.Errorf("stat %s reservation %s: %w", kind, candidate, serr)
		}
		if cerr := reservation.Close(); cerr != nil {
			if onCloseFail != nil {
				onCloseFail(info)
			}
			return nil, false, fmt.Errorf("close %s reservation %s: %w", kind, candidate, cerr)
		}
		if hide {
			SetHiddenAttribute(fs, candidate)
		}
		return info, false, nil
	case os.IsExist(rerr):
		return nil, true, nil
	default:
		return nil, false, fmt.Errorf("reserve %s %s: %w", openLabel, candidate, rerr)
	}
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
		info, existed, err := ClaimPlaceholderFile(fs, candidate, "quarantine", "quarantine candidate", logPrefix, true, func(info os.FileInfo) {
			ReleaseBackupQuarantineReservation(fs, candidate, info, logPrefix)
		})
		if existed {
			continue
		}
		if err != nil {
			return "", nil, err
		}
		return candidate, info, nil
	}
	return "", nil, fmt.Errorf("quarantine names exhausted for %s after %d attempts", backup, BackupQuarantineClaimTries)
}

// CheckPlaceholderReservation verifies that path still addresses the claimed 0-byte reservation placeholder.
func CheckPlaceholderReservation(fs afero.Fs, path string, claim os.FileInfo, kind, displayPath string) error {
	cur, err := asideLstat(fs, path)
	switch {
	case err != nil:
		return fmt.Errorf("inspect %s reservation %s before the move: %w", kind, displayPath, err)
	case cur == nil || cur.Mode()&os.ModeSymlink != 0 || !cur.Mode().IsRegular() || cur.Size() != 0 || !cur.ModTime().Equal(claim.ModTime()):
		return fmt.Errorf("%s reservation %s no longer names the claimed empty placeholder (foreign reservation swap) — foreign bytes preserved: %w", kind, displayPath, ErrPublishCollision)
	}
	if claimDev, claimIno, claimOK := boundObjectIdentity(claim); claimOK {
		if curDev, curIno, curOK := boundObjectIdentity(cur); curOK && (claimDev != curDev || claimIno != curIno) {
			return fmt.Errorf("%s reservation %s no longer names the claimed placeholder (dev/inode mismatch) — foreign bytes preserved: %w", kind, displayPath, ErrPublishCollision)
		}
	}
	return nil
}

// BackupQuarantineReservationStillOurs verifies that quarantine still addresses the claimed 0-byte placeholder.
func BackupQuarantineReservationStillOurs(fs afero.Fs, quarantine string, claim os.FileInfo) error {
	absoluteQuarantine, _ := filepath.Abs(quarantine)
	return CheckPlaceholderReservation(fs, quarantine, claim, "quarantine", absoluteQuarantine)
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

// PlaceholderHandoffSpec configures taking aside a reserved placeholder and publishing a verified source onto its freed name.
type PlaceholderHandoffSpec struct {
	FS                   afero.Fs
	Src                  string
	Reserved             string
	Claim                os.FileInfo
	ClaimScratch         func() (string, os.FileInfo, error)
	ReleaseClaim         func()
	CloseHandleOnWindows afero.File
	AcceptCompleted      bool
	LogPrefix            string
	ErrorPrefix          string
	ClaimErrFmt          string
	TakeAsideErrFmt      string
	PublishErrFmt        string
	UnlinkWarnFmt        string
}

// HandoffToReservedPlaceholder takes aside spec.Reserved onto a fresh scratch, verifies spec.Reserved is vacant, publishes spec.Src onto spec.Reserved no-replace, and unlinks the held placeholder.
func HandoffToReservedPlaceholder(spec PlaceholderHandoffSpec) error {
	scratch, scratchClaim, cerr := spec.ClaimScratch()
	if cerr != nil {
		spec.ReleaseClaim()
		return fmt.Errorf(spec.ClaimErrFmt, cerr)
	}
	hold, terr := TakeAside(TakeAsideSpec{
		FS:      spec.FS,
		Src:     spec.Reserved,
		Scratch: scratch,
		Claim:   scratchClaim,
		Prove: func(moved os.FileInfo) error {
			if !BackupQuarantinePlaceholderMatches(moved, spec.Claim) {
				return fmt.Errorf("object taken aside from %s is not the claimed reservation placeholder — foreign bytes preserved: %w", spec.Reserved, ErrPublishCollision)
			}
			return nil
		},
	})
	if terr != nil {
		spec.ReleaseClaim()
		return fmt.Errorf(spec.TakeAsideErrFmt, terr)
	}
	restoreAndJoin := func(cause error) error {
		rerr := hold.Restore()
		if rerr == nil {
			spec.ReleaseClaim()
		}
		return errors.Join(cause, rerr)
	}
	if _, lerr := asideLstat(spec.FS, spec.Reserved); lerr == nil {
		return restoreAndJoin(fmt.Errorf("%s: %s re-occupied between the take-aside and the source-freedom proof (plant preserved): %w", spec.ErrorPrefix, spec.Reserved, ErrPublishCollision))
	} else if !isNotExistErr(lerr) {
		return restoreAndJoin(fmt.Errorf("%s: %s indeterminate after the take-aside: %w", spec.ErrorPrefix, spec.Reserved, lerr))
	}
	if spec.CloseHandleOnWindows != nil && PathBackslashesAreSeparators {
		_ = spec.CloseHandleOnWindows.Close()
	}
	if moveErr := PublishNoReplace(spec.FS, spec.Src, spec.Reserved); moveErr != nil && (!spec.AcceptCompleted || !PublishCompleted(moveErr)) {
		return restoreAndJoin(fmt.Errorf(spec.PublishErrFmt, moveErr))
	} else if moveErr != nil {
		logging.Warnf("%squarantine handoff of backup %s onto %s completed with a staged-residue error (%v) — the publish provably landed; treating the quarantine as INSTALLED", spec.LogPrefix, spec.Src, spec.Reserved, moveErr)
	}
	if uerr := hold.Unlink(); uerr != nil {
		logging.Warnf(spec.UnlinkWarnFmt, hold.Scratch(), uerr)
	}
	return nil
}

// MoveVerifiedBackupToQuarantine moves backup onto the reserved quarantine name via a conditional take-aside and no-replace publish.
func MoveVerifiedBackupToQuarantine(fs afero.Fs, backup, quarantine string, reservation os.FileInfo, handle afero.File, randReader io.Reader, logPrefix string) error {
	return HandoffToReservedPlaceholder(PlaceholderHandoffSpec{
		FS:       fs,
		Src:      backup,
		Reserved: quarantine,
		Claim:    reservation,
		ClaimScratch: func() (string, os.FileInfo, error) {
			return ClaimBackupQuarantineName(fs, backup, randReader, logPrefix)
		},
		ReleaseClaim:         func() { ReleaseBackupQuarantineReservation(fs, quarantine, reservation, logPrefix) },
		CloseHandleOnWindows: handle,
		AcceptCompleted:      true,
		LogPrefix:            logPrefix,
		ErrorPrefix:          fmt.Sprintf("quarantine reservation %s", quarantine),
		ClaimErrFmt:          fmt.Sprintf("reserve the take-aside name for quarantine %s: %%w", quarantine),
		TakeAsideErrFmt:      fmt.Sprintf("take-aside of the quarantine reservation %s: %%w", quarantine),
		PublishErrFmt:        fmt.Sprintf("quarantine handoff (no-replace move of the verified object onto %s): %%w", quarantine),
		UnlinkWarnFmt:        logPrefix + "take-aside release of the quarantine reservation placeholder at %s failed: %v — inert scratch retained for manual cleanup",
	})
}

func verifyQuarantinedObject(cur, expect os.FileInfo, nonRegularMsg, devInoMsg, metaMsg string, refuse func(string, string, string) error, backup, phase string) error {
	if cur == nil || cur.Mode()&os.ModeSymlink != 0 || !cur.Mode().IsRegular() {
		return refuse(backup, phase, nonRegularMsg)
	}
	if verDev, verIno, verOK := boundObjectIdentity(expect); verOK {
		if curDev, curIno, curOK := boundObjectIdentity(cur); curOK && (verDev != curDev || verIno != curIno) {
			return refuse(backup, phase, devInoMsg)
		}
	}
	if cur.Size() != expect.Size() || !cur.ModTime().Equal(expect.ModTime()) {
		return refuse(backup, phase, metaMsg)
	}
	return nil
}

// OpenVerifiedBackupSpec configures opening and verifying a backup candidate before quarantine.
type OpenVerifiedBackupSpec struct {
	FS             afero.Fs
	Backup         string
	Phase          string
	CopiedFrom     os.FileInfo
	CopiedFromNoun string
	OpenFn         func(afero.Fs, string) (afero.File, error)
	LogPrefix      string
	LogRetainedMsg string
	Refuse         func(backup, phase, reason string) error
	VerifyLstat    func(info os.FileInfo) error
	VerifyOpened   func(handle afero.File) error
}

// OpenVerifiedBackupForQuarantine Lstats, verifies, opens no-follow, and re-verifies spec.Backup prior to quarantine.
// A nil handle with nil error indicates the backup was already absent.
func OpenVerifiedBackupForQuarantine(spec OpenVerifiedBackupSpec) (afero.File, os.FileInfo, error) {
	retainedMsg := spec.LogRetainedMsg
	if retainedMsg == "" {
		retainedMsg = "journal entry retained live"
	}
	noun := spec.CopiedFromNoun
	if noun == "" {
		noun = "restore read"
	}
	absoluteBackup, _ := filepath.Abs(spec.Backup)
	info, lerr := asideLstat(spec.FS, spec.Backup)
	if lerr != nil {
		if isNotExistErr(lerr) {
			return nil, nil, nil
		}
		logging.Warnf("%s%s failed to inspect backup %s before removal: %v — %s", spec.LogPrefix, spec.Phase, absoluteBackup, lerr, retainedMsg)
		return nil, nil, lerr
	}
	if info == nil {
		err := fmt.Errorf("filesystem returned no file information for %s", spec.Backup)
		logging.Warnf("%s%s failed to inspect backup %s before removal: %v — %s", spec.LogPrefix, spec.Phase, absoluteBackup, err, retainedMsg)
		return nil, nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, nil, spec.Refuse(spec.Backup, spec.Phase, "name names a symlink, never the owned set-aside")
	}
	if !info.Mode().IsRegular() {
		return nil, nil, spec.Refuse(spec.Backup, spec.Phase, fmt.Sprintf("name names a non-regular object (mode %s)", info.Mode()))
	}
	if spec.VerifyLstat != nil {
		if err := spec.VerifyLstat(info); err != nil {
			return nil, nil, err
		}
	}
	if spec.CopiedFrom != nil {
		if err := verifyQuarantinedObject(
			info, spec.CopiedFrom,
			fmt.Sprintf("name names a non-regular object (mode %s)", info.Mode()),
			fmt.Sprintf("occupant is not the object the %s (dev/inode mismatch) — foreign bytes preserved", noun),
			fmt.Sprintf("occupant metadata differs from the object the %s — foreign bytes preserved", noun),
			spec.Refuse, spec.Backup, spec.Phase,
		); err != nil {
			return nil, nil, err
		}
	}
	handle, oerr := spec.OpenFn(spec.FS, spec.Backup)
	if oerr != nil {
		if isNotExistErr(oerr) {
			return nil, nil, nil
		}
		logging.Warnf("%s%s failed to reopen backup %s before removal: %v — %s", spec.LogPrefix, spec.Phase, absoluteBackup, oerr, retainedMsg)
		return nil, nil, oerr
	}
	openedInfo, serr := handle.Stat()
	if serr != nil {
		_ = handle.Close()
		logging.Warnf("%s%s failed to stat opened backup %s before removal: %v — %s", spec.LogPrefix, spec.Phase, absoluteBackup, serr, retainedMsg)
		return nil, nil, serr
	}
	if openedInfo == nil || openedInfo.Mode()&os.ModeSymlink != 0 || !openedInfo.Mode().IsRegular() {
		_ = handle.Close()
		return nil, nil, spec.Refuse(spec.Backup, spec.Phase, "opened object is not the regular file Lstat verified")
	}
	if curDev, curIno, curOK := boundObjectIdentity(info); curOK {
		if opDev, opIno, opOK := boundObjectIdentity(openedInfo); opOK && (curDev != opDev || curIno != opIno) {
			_ = handle.Close()
			return nil, nil, spec.Refuse(spec.Backup, spec.Phase, "opened object differs from the Lstat object")
		}
	}
	if spec.VerifyOpened != nil {
		if err := spec.VerifyOpened(handle); err != nil {
			_ = handle.Close()
			return nil, nil, err
		}
	}
	return handle, openedInfo, nil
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
	quarInfo, err := hold.reverifyQuarantined(
		spec.Verified, "before removal", "at the post-move re-verify",
		fmt.Sprintf("quarantined object at %s is not the verified regular file", quarantine),
		fmt.Sprintf("quarantined object at %s is not the verified object (dev/inode mismatch) — foreign bytes preserved", quarantine),
		fmt.Sprintf("quarantined object at %s metadata differs from the verified object — foreign bytes preserved", quarantine),
	)
	if err != nil {
		return hold, err
	}
	hold.quar = quarInfo
	return hold, nil
}

func (h *BackupQuarantineHold) reverifyQuarantined(expect os.FileInfo, logPhase, vanishPhase, nonRegMsg, devInoMsg, metaMsg string) (os.FileInfo, error) {
	absoluteBackup, _ := filepath.Abs(h.backup)
	cur, lerr := asideLstat(h.fs, h.quarantine)
	switch {
	case isNotExistErr(lerr):
		h.moved = false
		absoluteQuarantine, _ := filepath.Abs(h.quarantine)
		return nil, fmt.Errorf("%w: %s (quarantine %s empty %s)", ErrQuarantineVanished, absoluteBackup, absoluteQuarantine, vanishPhase)
	case lerr != nil:
		logging.Warnf("%s%s failed to re-verify quarantined backup %s (quarantine %s) %s: %v — %s", h.logPrefix, h.phase, absoluteBackup, h.quarantine, logPhase, lerr, h.logRetainedMsg)
		return nil, h.restoreOrJoin(lerr)
	}
	if verr := verifyQuarantinedObject(cur, expect, nonRegMsg, devInoMsg, metaMsg, h.refuse, h.backup, h.phase); verr != nil {
		return nil, h.restoreOrJoin(verr)
	}
	return cur, nil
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
	if _, err := h.reverifyQuarantined(
		h.quar, "at the unlink", "at the unlink",
		fmt.Sprintf("quarantine %s no longer names the verified regular file at the unlink", h.quarantine),
		fmt.Sprintf("quarantine %s names a different object than the re-verified one at the unlink (dev/inode mismatch) — foreign bytes preserved", h.quarantine),
		fmt.Sprintf("quarantine %s metadata changed between the re-verify and the unlink — foreign bytes preserved", h.quarantine),
	); err != nil {
		return err
	}
	absoluteBackup, _ := filepath.Abs(h.backup)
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
