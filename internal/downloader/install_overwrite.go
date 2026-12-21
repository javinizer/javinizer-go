package downloader

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
)

const (
	backupSuffixForDest  = ".dlbak"
	backupNameClaimTries = 64
	// createPublishMaxAttempts bounds create-path collision reclassification against adversarial churn.
	createPublishMaxAttempts = 8
)

// backupOrdinal disambiguates multiple overwrites of the same destination within one op.
// claimOverwriteBackupPath advances past occupied tails across restarts.
var backupOrdinal atomic.Uint64
var restoreCopyOrdinal atomic.Uint64

// stagedRepublishOrdinal names destination-adjacent ".dlpub.<hex>" scratch copies for bound-publish re-staging.
var stagedRepublishOrdinal atomic.Uint64

// nextStagedRepublishOrdinal centralizes re-stage ordinal minting for coverage.
func nextStagedRepublishOrdinal() uint64 { return stagedRepublishOrdinal.Add(1) }

// publishStagedBoundFn is a test seam over fsutil.PublishStagedBoundInfo.
var publishStagedBoundFn = fsutil.PublishStagedBoundInfo

// restoreStagingOwnershipFn is a test seam over fsutil.RestoreStagingOwnership.
var restoreStagingOwnershipFn = fsutil.RestoreStagingOwnership

// rollbackPublishStagedBoundInfoFn is a test seam over fsutil.PublishStagedBoundInfo for rollback restores.
var rollbackPublishStagedBoundInfoFn = fsutil.PublishStagedBoundInfo

// copyBackupToDest restores backup bytes onto dest via a staged swap without consuming backup.
//
//nolint:unused // test-facing error-only wrapper; production uses copyBackupToDestBoundFacts.
func copyBackupToDest(fsys afero.Fs, backup, dest string) error {
	_, err := copyBackupToDestBound(fsys, backup, dest)
	return err
}

// rollbackCopyFacts binds both objects involved in a confirm-failure restore copy:
// restored is the post-publish verified dest stat; copied is the pre-open Lstat of backup.
type rollbackCopyFacts struct {
	restored installedDestIdentity
	copied   os.FileInfo
}

// copyBackupToDestBoundFacts restores backup onto dest after authenticating it against armedFacts
// (refusing with fsutil.ErrTakeAsideForeign if swapped). Nil armedFacts skips that check.
func copyBackupToDestBoundFacts(fsys afero.Fs, backup, dest string, armedFacts *models.ReplacementBackupFacts) (rollbackCopyFacts, error) {
	return copyBackupToDestPublish(fsys, backup, dest, fsutil.ReplaceFile, false, armedFacts)
}

//nolint:unused // test-facing bound wrapper; production uses copyBackupToDestBoundFacts.
func copyBackupToDestBound(fsys afero.Fs, backup, dest string) (rollbackCopyFacts, error) {
	return copyBackupToDestPublish(fsys, backup, dest, fsutil.ReplaceFile, false, nil)
}

// copyBackupToDestNoReplace copies without replacing an occupied dest; collisions return fsutil.ErrPublishCollision.
func copyBackupToDestNoReplace(fsys afero.Fs, backup, dest string) error {
	_, err := copyBackupToDestPublish(fsys, backup, dest, fsutil.PublishNoReplace, true, nil)
	return err
}

func copyBackupToDestPublish(fsys afero.Fs, backup, dest string, publish func(afero.Fs, string, string) error, noReplace bool, armedFacts *models.ReplacementBackupFacts) (rollbackCopyFacts, error) {
	src, sourceInfo, openedInfo, err := fsutil.OpenVerifiedRegularFile(fsutil.OpenVerifiedRegularFileSpec{
		FS:                  fsys,
		Path:                backup,
		OpenFn:              restoreOpenReplacementSource,
		RecheckSymlinkOnErr: true,
		KindLabel:           "backup",
		OpenErrPrefix:       "open backup",
		StatErrPrefix:       "stat opened backup",
		Refuse:              refuseRestoreSource,
	})
	if err != nil {
		return rollbackCopyFacts{}, err
	}
	defer func() { _ = src.Close() }()

	if armedFacts != nil && armedFacts.ModUnix != 0 {
		if openedInfo.Size() != armedFacts.Size || openedInfo.ModTime().Unix() != armedFacts.ModUnix {
			return rollbackCopyFacts{}, fmt.Errorf("rollback backup %s no longer names the armed set-aside (identity mismatch — armed %d bytes @ %d, found %d bytes @ %d); foreign bytes preserved, dest untouched: %w", backup, armedFacts.Size, armedFacts.ModUnix, openedInfo.Size(), openedInfo.ModTime().Unix(), fsutil.ErrTakeAsideForeign)
		}
	}
	facts := rollbackCopyFacts{copied: sourceInfo}

	var verifySHA func(string) error
	if armedFacts != nil && armedFacts.SHA256 != "" {
		verifySHA = func(streamed string) error {
			if streamed != armedFacts.SHA256 {
				return fmt.Errorf("rollback backup %s sha256 mismatch — armed %s, streamed %s; foreign bytes preserved, dest untouched: %w", backup, armedFacts.SHA256, streamed, fsutil.ErrTakeAsideForeign)
			}
			return nil
		}
	}

	published, _, err := fsutil.StreamVerifiedStaged(fsutil.StreamVerifiedStagedSpec{
		FS:                      fsys,
		Src:                     src,
		Dest:                    dest,
		Suffix:                  ".dlrstr",
		Mode:                    openedInfo.Mode().Perm(),
		NextOrdinal:             func() uint64 { return restoreCopyOrdinal.Add(1) },
		BufferSize:              256 * 1024,
		ComputeSHA256:           true,
		VerifySHA256:            verifySHA,
		ApplyMetadataFrom:       openedInfo,
		RestoreOwnershipFn:      restoreStagingOwnershipFn,
		Publish:                 publish,
		NoReplace:               noReplace,
		PublishBoundInfoFn:      rollbackPublishStagedBoundInfoFn,
		AcceptCompletedWithInfo: true,
		Labels: fsutil.StagedStreamErrorLabels{
			StageOpen: "stage rollback",
			Copy:      "copy rollback",
			Identity:  "stage rollback identity",
			Times:     "stage rollback times",
			Close:     "close rollback",
			Swap:      "swap rollback",
			LogPrefix: "downloader: rollback ",
		},
	})
	if err != nil {
		return rollbackCopyFacts{}, err
	}
	facts.restored = installedIdentityFromFileInfo(published)
	return facts, nil
}

// rearmReplacementBackup recreates a consumed backup using a no-replace reverse copy.
// An occupied backup name is always a foreign object and refuses with fsutil.ErrPublishCollision;
// unsupported no-replace volumes fail conservatively with fsutil.ErrPublishNoReplaceUnsupported.
func rearmReplacementBackup(fsys afero.Fs, dest, backup string) error {
	if _, err := fsys.Stat(backup); err == nil {
		logging.Warnf("downloader: re-arm of rolled-back backup %s refused — backup name occupied by a foreign object; journal entry remains armed/pending, foreign bytes kept", backup)
		return fmt.Errorf("re-arm backup %s refused: name occupied: %w", backup, fsutil.ErrPublishCollision)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat backup for re-arm: %w", err)
	}
	return copyBackupToDestNoReplace(fsys, dest, backup)
}

// restoreAsideBackup moves backupPath back to destPath with no-replace semantics so a foreign
// writer claiming destPath mid-window is never clobbered. Refusals retain the backup and return (false, nil).
func restoreAsideBackup(fsys afero.Fs, destPath, backupPath string) (bool, error) {
	switch err := fsutil.PublishNoReplace(fsys, backupPath, destPath); {
	case err == nil:
		fsutil.ClearHiddenForDestination(fsys, destPath)
		return true, nil
	case rollbackRestoreRefused(err):
		logging.Warnf("downloader: rollback restore of %s refused — %v; backup %s retained in place (foreign/unsupported destination never clobbered, original bytes stay recoverable)", destPath, err, backupPath)
		return false, nil
	default:
		return false, err
	}
}

// rollbackRestoreRefused reports whether err is a no-replace refusal that should retain the backup.
func rollbackRestoreRefused(err error) bool {
	return fsutil.PublishRefusal(err)
}

// rollbackRearmPendingKind maps a failed rollback re-arm to its restore-pending kind:
// PublishCompleted keeps clean (we own the backup name); all other failures use rearm-refused.
func rollbackRearmPendingKind(rearmErr error) string {
	if fsutil.PublishCompleted(rearmErr) {
		return models.RestorePendingKindClean
	}
	return models.RestorePendingKindRearmRefused
}

// pendingKindLabel formats a restore-pending kind for logs.
func pendingKindLabel(kind string) string {
	if kind == models.RestorePendingKindRearmRefused {
		return "rearm-refused"
	}
	return kind
}

// markRollbackQuarantineRestoreFailed marks the entry rearm-refused after a failed quarantine move-back
// so sweeps never act on an unowned backup name while restored bytes remain at quarantine.
func markRollbackQuarantineRestoreFailed(ctx context.Context, ledger downloadLedger, destPath, backupPath, quarantine string, restoreErr error) {
	if markErr := ledger.recorder.MarkReplacementRestorePendingKind(ctx, ledger.opID, destPath, backupPath, models.RestorePendingKindRearmRefused); markErr != nil {
		logging.Warnf("downloader: rollback quarantine move-back of backup %s failed (%v) AND the rearm-refused restore-pending marking failed (%v) — journal entry stays armed against an unowned name; restored bytes recoverable at the quarantine name %s", backupPath, restoreErr, markErr, quarantine)
		return
	}
	logging.Warnf("downloader: rollback quarantine move-back of backup %s failed (%v) — journal entry marked restore-pending (rearm-refused); restored bytes recoverable at the quarantine name %s", backupPath, restoreErr, quarantine)
}

// markRollbackRearmFailed marks the entry restore-pending after any rollback re-arm failure
// so the journal never stays armed against an absent or foreign backup name.
func markRollbackRearmFailed(ctx context.Context, ledger downloadLedger, destPath, backupPath string, rearmErr error) {
	kind := rollbackRearmPendingKind(rearmErr)
	if markErr := ledger.recorder.MarkReplacementRestorePendingKind(ctx, ledger.opID, destPath, backupPath, kind); markErr != nil {
		logging.Warnf("downloader: re-arm of rolled-back backup %s failed (%v) and restore-pending marking failed (%v) — journal entry stays armed, backup name untouched (pending kind %s)", backupPath, rearmErr, markErr, pendingKindLabel(kind))
		return
	}
	logging.Warnf("downloader: re-arm of rolled-back backup %s failed (%v) — journal entry marked restore-pending (%s)", backupPath, rearmErr, pendingKindLabel(kind))
}

// refuseRollbackBackupRemoval warns and errors without deleting a proven-foreign backup occupant.
func refuseRollbackBackupRemoval(backup, phase, reason string) error {
	logging.Warnf("downloader: %s refused to remove backup %s: %s; journal entry remains armed", phase, backup, reason)
	return fmt.Errorf("%s: rollback backup removal %s refused: %s", phase, backup, reason)
}

// captureReplacementBackupFacts records size, Unix-second mtime, and SHA-256 for the journal.
// Dev/inode are omitted because re-arm compensations republish under a fresh inode with identical metadata.
func captureReplacementBackupFacts(fsys afero.Fs, backupPath string) (models.ReplacementBackupFacts, error) {
	info, err := lstatBackupCandidate(fsys, backupPath)
	if err != nil {
		return models.ReplacementBackupFacts{}, err
	}
	if info == nil {
		return models.ReplacementBackupFacts{}, errors.New("filesystem returned no file information")
	}
	// SHA-256 binds restore copies to exact bytes. Restore mtime on close because MemMapFs re-stamps it on read close.
	mtime := info.ModTime()
	f, err := restoreOpenReplacementSource(fsys, backupPath)
	if err != nil {
		return models.ReplacementBackupFacts{}, err
	}
	defer func() {
		_ = f.Close()
		// Only restore mtime if backupPath still names the opened object to avoid chasing a swapped symlink.
		cur, lerr := lstatBackupCandidate(fsys, backupPath)
		if lerr != nil {
			return
		}
		if _, osfsOk := fsys.(*afero.OsFs); osfsOk {
			// Real filesystem: strict kernel identity (MemMapFs has no inode model).
			if !os.SameFile(cur, info) {
				return
			}
		} else if cur.Name() != info.Name() || cur.Size() != info.Size() {
			// MemMapFs has no symlinks and re-stamps ModTime on close; match name and size.
			return
		}
		_ = fsys.Chtimes(backupPath, mtime, mtime)
	}()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return models.ReplacementBackupFacts{}, err
	}
	return models.ReplacementBackupFacts{Size: info.Size(), ModUnix: mtime.Unix(), SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

// installedDestIdentity binds rollback checks to the published destination object.
// known=false forces refusal rather than overwriting an unidentifiable occupant.
type installedDestIdentity struct {
	known     bool
	hasDevIno bool
	dev, ino  uint64
	size      int64
	modTime   time.Time
}

// captureInstalledDestIdentity Lstats path; non-regular objects, symlinks, or errors yield an unknown identity.
func captureInstalledDestIdentity(fsys afero.Fs, destPath string) installedDestIdentity {
	info, err := lstatBackupCandidate(fsys, destPath)
	if err != nil {
		return installedDestIdentity{}
	}
	return installedIdentityFromFileInfo(info)
}

// installedIdentityFromFileInfo converts a FileInfo into installedDestIdentity; nil, symlinks, and non-regular files yield unknown.
func installedIdentityFromFileInfo(info os.FileInfo) installedDestIdentity {
	if info == nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return installedDestIdentity{}
	}
	id := installedDestIdentity{known: true, size: info.Size(), modTime: info.ModTime()}
	if dev, ino, ok := restoreSourceIdentity(info); ok {
		id.hasDevIno = true
		id.dev, id.ino = dev, ino
	}
	return id
}

// rollbackRestoredDestStillOurs rechecks the restored dest identity (test seam).
// Unknown identities only arise on virtual filesystems without publish identity and skip refusal.
var rollbackRestoredDestStillOurs = func(fsys afero.Fs, dest string, id installedDestIdentity) bool {
	if !id.known {
		return true
	}
	return destStillHoldsInstalledObject(fsys, dest, id)
}

// destStillHoldsInstalledObject Lstats destPath and checks it matches id (dev/ino when available, size, mtime).
// Any error, substitution, or unknown id returns false to refuse rollback clobbering.
func destStillHoldsInstalledObject(fsys afero.Fs, destPath string, id installedDestIdentity) bool {
	if !id.known {
		return false
	}
	info, err := lstatBackupCandidate(fsys, destPath)
	if err != nil || info == nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false
	}
	if id.hasDevIno {
		dev, ino, ok := restoreSourceIdentity(info)
		if ok && (dev != id.dev || ino != id.ino) {
			return false
		}
	}
	return info.Size() == id.size && info.ModTime().Equal(id.modTime)
}

// overwriteBackupPath hashes opID (preventing path injection) plus a process-local ordinal.
func overwriteBackupPath(destPath, opID string) string {
	return fsutil.HiddenSiblingPath(destPath, backupSuffixForDest+"."+sha1hex8(opID)+"."+strconv.FormatUint(backupOrdinal.Add(1), 16))
}

// sha1hex8 returns the first 8 bytes of SHA-256(s) as lowercase hex.
func sha1hex8(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

// lstatBackupCandidate treats symlinks, dirs, and older backups as occupied (Lstat on OsFs, Stat on MemMapFs).
func lstatBackupCandidate(fsys afero.Fs, candidate string) (os.FileInfo, error) {
	return fsutil.LstatIfPossible(fsys, candidate)
}

// claimOverwriteBackupPath reserves a free adjacent backup name with O_CREATE|O_EXCL
// and returns its pre-close FileInfo so the handoff can verify the reservation was not swapped.
func claimOverwriteBackupPath(fsys afero.Fs, destPath, opID string) (string, os.FileInfo, error) {
	for attempt := 0; attempt < backupNameClaimTries; attempt++ {
		candidate := overwriteBackupPath(destPath, opID)
		if _, err := lstatBackupCandidate(fsys, candidate); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			return "", nil, fmt.Errorf("inspect backup candidate %s: %w", candidate, err)
		}
		reservation, reserveErr := fsys.OpenFile(candidate, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		switch {
		case reserveErr == nil:
			info, statErr := reservation.Stat()
			if statErr != nil {
				// Unproven reservation identity: leave it in place rather than risking unlinking foreign bytes.
				_ = reservation.Close()
				logging.Warnf("downloader: backup reservation %s left in place — its identity could not be proven (%v); manual cleanup advised", candidate, statErr)
				return "", nil, fmt.Errorf("stat backup reservation %s: %w", candidate, statErr)
			}
			if err := reservation.Close(); err != nil {
				// Close failed but identity was captured; unlink only if it still matches our claim.
				releaseClaimedReservation(fsys, candidate, info)
				return "", nil, fmt.Errorf("close backup reservation %s: %w", candidate, err)
			}
			fsutil.SetHiddenAttribute(fsys, candidate)
			return candidate, info, nil
		case os.IsExist(reserveErr):
			continue
		default:
			return "", nil, fmt.Errorf("reserve backup candidate %s: %w", candidate, reserveErr)
		}
	}
	return "", nil, fmt.Errorf("backup names exhausted for %s after %d attempts", destPath, backupNameClaimTries)
}

// overwriteBackupReservationStillOurs verifies backupPath still names our 0-byte O_EXCL placeholder
// before moving dest onto it, returning fsutil.ErrPublishCollision on any mismatch.
func overwriteBackupReservationStillOurs(fsys afero.Fs, backupPath string, claim os.FileInfo) error {
	cur, err := lstatBackupCandidate(fsys, backupPath)
	switch {
	case err != nil:
		return fmt.Errorf("inspect backup reservation %s before the move: %w", backupPath, err)
	case cur == nil || cur.Mode()&os.ModeSymlink != 0 || !cur.Mode().IsRegular() || cur.Size() != 0 || !cur.ModTime().Equal(claim.ModTime()):
		return fmt.Errorf("backup reservation %s no longer names the claimed empty placeholder (foreign reservation swap) — foreign bytes preserved: %w", backupPath, fsutil.ErrPublishCollision)
	}
	if claimDev, claimIno, claimOK := restoreSourceIdentity(claim); claimOK {
		if curDev, curIno, curOK := restoreSourceIdentity(cur); curOK && (claimDev != curDev || claimIno != curIno) {
			return fmt.Errorf("backup reservation %s no longer names the claimed placeholder (dev/inode mismatch) — foreign bytes preserved: %w", backupPath, fsutil.ErrPublishCollision)
		}
	}
	return nil
}

// stagedInstallProvenance pairs a staged file's validation identity with its retained open handle.
// installOverwriting owns and closes the handle on every exit; a nil handle degrades to path checks.
type stagedInstallProvenance struct {
	identity installedDestIdentity
	handle   afero.File
}

// publishStagedInstall publishes stagedPath through fsutil.PublishStagedBoundInfo using handle.
// NoReplace stays false because collisions reclassify into armed overwrites rather than obstacle displacement.
func publishStagedInstall(fsys afero.Fs, stagedPath, destPath string, handle afero.File, publish func(afero.Fs, string, string) error) (os.FileInfo, error) {
	return publishStagedBoundFn(fsutil.StagedPublish{
		FS:          fsys,
		Publish:     publish,
		NoReplace:   false,
		Staged:      stagedPath,
		Handle:      handle,
		Dest:        destPath,
		Suffix:      ".dlpub",
		NextOrdinal: func() uint64 { return stagedRepublishOrdinal.Add(1) },
	})
}

// installedIdentityRecordsEqual compares two captured identities (dev/ino when both have it, then size and mtime).
func installedIdentityRecordsEqual(a, b installedDestIdentity) bool {
	if a.hasDevIno && b.hasDevIno && (a.dev != b.dev || a.ino != b.ino) {
		return false
	}
	return a.size == b.size && a.modTime.Equal(b.modTime)
}

// identityInfoMatchesRecord verifies a regular non-symlink FileInfo matches rec.
func identityInfoMatchesRecord(info os.FileInfo, rec installedDestIdentity) bool {
	if info == nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false
	}
	if rec.hasDevIno {
		if dev, ino, ok := restoreSourceIdentity(info); ok && (dev != rec.dev || ino != rec.ino) {
			return false
		}
	}
	return info.Size() == rec.size && info.ModTime().Equal(rec.modTime)
}

// bindStagedProvenanceHandle re-opens stagedPath no-follow and verifies its fstat matches rec.
// Missing files return os.ErrNotExist; open/fstat failures or mismatches return errStagedInputSubstituted.
func bindStagedProvenanceHandle(fsys afero.Fs, stagedPath string, rec installedDestIdentity) (afero.File, error) {
	handle, oerr := restoreOpenReplacementSource(fsys, stagedPath)
	if oerr != nil {
		if errors.Is(oerr, os.ErrNotExist) {
			return nil, fmt.Errorf("staged install input %s vanished before the publish bind: %w", stagedPath, oerr)
		}
		return nil, fmt.Errorf("staged install input %s refused the no-follow publish bind open (%v) — the name is unproven (possible substitution); occupant preserved byte-intact: %w", stagedPath, oerr, errStagedInputSubstituted)
	}
	info, serr := handle.Stat()
	if serr != nil {
		_ = handle.Close()
		return nil, fmt.Errorf("staged install input %s failed the publish bind fstat (%v) — the name is unproven; occupant preserved byte-intact: %w", stagedPath, serr, errStagedInputSubstituted)
	}
	if !identityInfoMatchesRecord(info, rec) {
		_ = handle.Close()
		return nil, fmt.Errorf("staged install input %s no longer names the validated object at the publish bind (fd fstat ≠ validation record; foreign substitution mid-window) — substitute preserved byte-intact: %w", stagedPath, errStagedInputSubstituted)
	}
	return handle, nil
}

// stagedPublishVerdict maps bound-publish identity/verify refusals to errStagedInputSubstituted
// so callers preserve the possibly-foreign occupant. Completed errors, collisions, and plain I/O errors return nil.
func stagedPublishVerdict(err error) error {
	if err == nil || fsutil.PublishCompleted(err) {
		return nil
	}
	if errors.Is(err, fsutil.ErrPublishStagedVerify) {
		return fmt.Errorf("staged install input failed the identity proof at publish adjacency — the name is unproven (possible substitution); occupant preserved byte-intact, no byte flow into the destination attempted: %w", errStagedInputSubstituted)
	}
	if errors.Is(err, fsutil.ErrPublishStagedIdentityBreak) ||
		errors.Is(err, fsutil.ErrPublishStagedExhausted) ||
		errors.Is(err, fsutil.ErrPublishStagedForeignOccupant) ||
		errors.Is(err, fsutil.ErrPublishStagedIdentityIndeterminate) {
		return fmt.Errorf("the validated-handle bound publish could not prove the destination names the validated object (%v) — foreign occupants preserved byte-intact, nothing consumed, the caller's compensation runs unchanged: %w", err, errStagedInputSubstituted)
	}
	return nil
}

// errCandidateProvenanceUnprobeable fails closed when both Lstat and no-follow re-open fail on a candidate.
var errCandidateProvenanceUnprobeable = errors.New("candidate provenance unprobeable — path identity capture and no-follow re-open both failed")

// bindCandidateProvenanceFn is a test seam over bindCandidateProvenance.
var bindCandidateProvenanceFn = bindCandidateProvenance

// bindCandidateProvenance binds candidate to a no-follow open handle verified against both Lstat
// and producer (when known). If open/fstat fails but Lstat succeeded, it degrades to identity-only;
// if both fail, it returns errCandidateProvenanceUnprobeable.
func bindCandidateProvenance(fsys afero.Fs, candidate string, producer installedDestIdentity) (stagedInstallProvenance, error) {
	provenance := stagedInstallProvenance{identity: captureInstalledDestIdentity(fsys, candidate)}
	// Reject rotation between producer write and bind before opening.
	if producer.known && provenance.identity.known && !installedIdentityRecordsEqual(provenance.identity, producer) {
		return stagedInstallProvenance{}, fmt.Errorf("candidate %s no longer names the producer-written object at the install-time bind (Lstat ≠ producer record — foreign substitution between the producer write and the bind) — substitute preserved byte-intact, nothing installed: %w", candidate, errStagedInputSubstituted)
	}
	handle, oerr := restoreOpenReplacementSource(fsys, candidate)
	if oerr != nil {
		if !provenance.identity.known {
			// Both Lstat and no-follow open failed; fail closed.
			return stagedInstallProvenance{}, fmt.Errorf("candidate %s could not be proven for publish (path identity capture and no-follow re-open both failed): %w", candidate, errCandidateProvenanceUnprobeable)
		}
		return provenance, nil // degrade: identity known from Lstat, no handle
	}
	info, serr := handle.Stat()
	if serr != nil {
		_ = handle.Close()
		if !provenance.identity.known {
			// Both Lstat and fstat failed; fail closed.
			return stagedInstallProvenance{}, fmt.Errorf("candidate %s could not be proven for publish (path Lstat failed AND no-follow handle fstat failed: %v) — refusing to publish by pathname alone: %w", candidate, serr, errCandidateProvenanceUnprobeable)
		}
		// Lstat succeeded; degrade to identity-only.
		return provenance, nil //nolint:nilerr // identity known from Lstat; no handle available
	}
	// Reject substitution between Lstat and no-follow open.
	if provenance.identity.known && !identityInfoMatchesRecord(info, provenance.identity) {
		_ = handle.Close()
		return stagedInstallProvenance{}, fmt.Errorf("candidate %s no longer names the Lstat-verified object at the no-follow open (fd fstat ≠ 1st snapshot; foreign substitution mid-window) — substitute preserved byte-intact, nothing installed: %w", candidate, errStagedInputSubstituted)
	}
	// Confirm the opened fd also matches the producer's write-time record.
	if producer.known && !identityInfoMatchesRecord(info, producer) {
		_ = handle.Close()
		return stagedInstallProvenance{}, fmt.Errorf("candidate %s no longer names the producer-written object at the install-time bind (fd fstat ≠ producer record — foreign substitution between the producer write and the bind) — substitute preserved byte-intact, nothing installed: %w", candidate, errStagedInputSubstituted)
	}
	provenance.identity = installedIdentityFromFileInfo(info)
	provenance.handle = handle
	return provenance, nil
}

// errStagedInputSubstituted signals the staged input no longer matches the validated object;
// callers must preserve it intact rather than unlinking foreign bytes.
var errStagedInputSubstituted = errors.New("staged install input substituted after validation")

// stagedInputVerdict classifies a staged install input against its validation snapshot.
type stagedInputVerdict int

const (
	// stagedInputUnrecorded: no provenance snapshot supplied.
	stagedInputUnrecorded stagedInputVerdict = iota
	stagedInputMatch
	// stagedInputMismatch: staged name addresses a different object; refuse publish.
	stagedInputMismatch
	// stagedInputIndeterminate: lookup failed; let publish report its own error.
	stagedInputIndeterminate
)

// classifyStagedInput Lstats stagedPath and compares it to the value-copied provenance snapshot.
func classifyStagedInput(fsys afero.Fs, stagedPath string, provenance installedDestIdentity) stagedInputVerdict {
	if !provenance.known {
		return stagedInputUnrecorded
	}
	cur, err := lstatBackupCandidate(fsys, stagedPath)
	if err != nil || cur == nil {
		return stagedInputIndeterminate
	}
	if !identityInfoMatchesRecord(cur, provenance) {
		return stagedInputMismatch
	}
	return stagedInputMatch
}

// installOverwriting installs stagedPath onto destPath under the per-destination lock and .dlbusy marker.
// It Lstats inside the lock (refusing symlinks/dirs/non-regular files), uses no-replace for creates
// (reclassifying collisions as armed overwrites), binds staged provenance when supplied, and rolls back
// on journal or replace failure. Returns (skipped, replaced, err).
func (d *Downloader) installOverwriting(ctx context.Context, stagedPath, destPath string, ledger downloadLedger, provenance ...stagedInstallProvenance) (bool, bool, error) {
	return d.installOverwritingIdentity(ctx, stagedPath, destPath, ledger, nil, provenance...)
}

// installOverwritingIdentity behaves like installOverwriting and writes the post-publish verified
// destination identity to installedOut when non-nil and a publish completes.
func (d *Downloader) installOverwritingIdentity(ctx context.Context, stagedPath, destPath string, ledger downloadLedger, installedOut *installedDestIdentity, provenance ...stagedInstallProvenance) (bool, bool, error) {
	var provenanceID installedDestIdentity
	var boundHandle afero.File
	if len(provenance) > 0 {
		provenanceID = provenance[0].identity
		boundHandle = provenance[0].handle
	}
	// Always close the retained handle on early exits so descriptors do not leak or block Windows cleanup.
	defer func() {
		if boundHandle != nil {
			_ = boundHandle.Close()
		}
	}()
	release := d.destLocks.Acquire(destPath)
	// Do not publish if canceled while waiting on the destination lock.
	if cerr := ctx.Err(); cerr != nil {
		release()
		return false, true, cerr
	}
	defer release()

	// Claim .dlbusy before classifying destPath; an absent dest may be mid-replacement by another owner.
	busyRelease, busyErr := fsutil.AcquireReplacementBusy(d.fs, destPath)
	if errors.Is(busyErr, fsutil.ErrReplacementBusy) {
		logging.Warnf("downloader: overwrite of %s refused — another process owns the replacement", destPath)
		return true, true, nil
	}
	if busyErr != nil {
		return false, true, fmt.Errorf("failed to arm replacement busy marker for %s: %w", destPath, busyErr)
	}
	defer busyRelease()

	// Recheck cancellation after potentially blocking busy-marker acquisition.
	if cerr := ctx.Err(); cerr != nil {
		return false, true, fmt.Errorf("install overwrite of %s canceled while acquiring the busy marker: %w", destPath, cerr)
	}

	// Lstat so dangling symlinks are refused instead of taking the create path.
	// PublishNoReplace turns foreign create races into armed overwrites; unsupported volumes fail closed.
	info, statErr := lstatBackupCandidate(d.fs, destPath)
	for createAttempts := 0; statErr != nil && os.IsNotExist(statErr); createAttempts++ {
		if createAttempts >= createPublishMaxAttempts {
			return false, true, fmt.Errorf("failed to install %s: foreign writers claimed the destination across %d no-replace publishes: %w", destPath, createAttempts, fsutil.ErrPublishCollision)
		}
		// Re-verify staged input before each no-replace attempt.
		if classifyStagedInput(d.fs, stagedPath, provenanceID) == stagedInputMismatch {
			return false, false, fmt.Errorf("create install refused for %s — staged input %s no longer names the validated download object (foreign substitution after validation); substitute preserved, destination untouched: %w", destPath, stagedPath, errStagedInputSubstituted)
		}
		var pubErr error
		if provenanceID.known {
			publishHandle := boundHandle
			if publishHandle == nil {
				// Re-open no-follow after an earlier publish attempt consumed boundHandle.
				var bindErr error
				publishHandle, bindErr = bindStagedProvenanceHandle(d.fs, stagedPath, provenanceID)
				if bindErr != nil {
					return false, false, bindErr
				}
			}
			boundHandle = nil
			var published os.FileInfo
			published, pubErr = publishStagedInstall(d.fs, stagedPath, destPath, publishHandle, fsutil.PublishNoReplace)
			// Map verify/identity breaks to errStagedInputSubstituted; let collisions and completed errors propagate.
			if subErr := stagedPublishVerdict(pubErr); subErr != nil {
				return false, false, subErr
			}
			if installedOut != nil && (pubErr == nil || (fsutil.PublishCompleted(pubErr) && published != nil)) {
				// Record post-publish verified identity (including ENOSYS-times-skipped completed publishes) or virtual fallback.
				if published != nil {
					*installedOut = installedIdentityFromFileInfo(published)
				} else {
					*installedOut = captureInstalledDestIdentity(d.fs, destPath)
				}
			}
		} else {
			pubErr = fsutil.PublishNoReplace(d.fs, stagedPath, destPath)
		}
		if !errors.Is(pubErr, fsutil.ErrPublishCollision) {
			if pubErr == nil {
				fsutil.ClearHiddenForDestination(d.fs, destPath)
			}
			return false, false, pubErr
		}
		logging.Warnf("downloader: create install of %s raced a foreign writer — no-replace publish preserved its bytes; reclassifying destination as present", destPath)
		info, statErr = lstatBackupCandidate(d.fs, destPath)
	}
	switch {
	case statErr != nil:
		return false, false, fmt.Errorf("failed to stat destination: %w", statErr)
	case info == nil:
		return false, false, fmt.Errorf("failed to stat destination %s: filesystem returned no file information", destPath)
	}

	// Ledger only models regular files; refuse symlinks, dirs, and special files before journaling.
	if info.Mode()&os.ModeSymlink != 0 {
		logging.Warnf("downloader: overwrite of %s refused — destination is a symlink; keeping the link intact", destPath)
		return true, true, nil
	}
	if info.IsDir() {
		logging.Warnf("downloader: overwrite of %s refused — destination is a directory; keeping it intact", destPath)
		return true, true, nil
	}
	if !info.Mode().IsRegular() {
		logging.Warnf("downloader: overwrite of %s refused — destination is not a regular file (mode %s); keeping it intact", destPath, info.Mode())
		return true, true, nil
	}

	if !ledger.armed() {
		logging.Warnf("downloader: overwrite of %s refused — no revert-ledger operation recorded; keeping existing bytes", destPath)
		return true, true, nil
	}

	// Re-verify each O_EXCL reservation before handoff; Linux uses atomic RENAME_EXCHANGE,
	// other platforms move the placeholder aside to bound scratch and move dest no-replace.
	var backupPath string
	var backupClaim os.FileInfo
	var claimErr error
	for attempt := 0; attempt < backupNameClaimTries && backupPath == ""; attempt++ {
		candidate, reservation, err := claimOverwriteBackupPath(d.fs, destPath, ledger.opID)
		if err != nil {
			claimErr = err
			break
		}
		if verErr := overwriteBackupReservationStillOurs(d.fs, candidate, reservation); verErr != nil {
			logging.Warnf("downloader: backup reservation for %s was displaced between claim and move (%v) — climbing to a fresh backup name; the foreign occupant is never touched", destPath, verErr)
			claimErr = verErr
			continue
		}
		backupPath = candidate
		backupClaim = reservation
	}
	if backupPath == "" {
		return false, true, fmt.Errorf("failed to claim backup path for %s: %w", destPath, claimErr)
	}
	if err := handoffToReservedBackup(d.fs, destPath, backupPath, backupClaim); err != nil {
		return false, true, fmt.Errorf("failed to set aside existing bytes for %s: %w", destPath, err)
	}
	fsutil.SetHiddenAttribute(d.fs, backupPath)
	// Capture backup identity facts pre-journal so both history removal and confirm-failure rollback
	// can authenticate the occupant against the original set-aside.
	armedBackupFacts := models.ReplacementBackupFacts{}
	var armErr error
	if facts, factsErr := captureReplacementBackupFacts(d.fs, backupPath); factsErr != nil {
		armErr = fmt.Errorf("capture backup identity facts: %w", factsErr)
	} else {
		armedBackupFacts = facts
		armErr = ledger.recorder.RecordReplacement(ctx, ledger.opID, destPath, backupPath, facts)
	}
	if armErr != nil {
		restored, rErr := restoreAsideBackup(d.fs, destPath, backupPath)
		if rErr != nil {
			return false, true, fmt.Errorf("revert-ledger record failed: %w (AND backup restore failed: %v — bytes remain at %s)", armErr, rErr, backupPath)
		}
		if !restored {
			// Restore refused (dest occupied or no-replace unsupported); foreign bytes kept, unjournaled backup left for orphan sweep.
			return false, true, fmt.Errorf("revert-ledger record failed for %s: %w (rollback restore refused — destination occupied or no-replace unsupported; backup retained at %s with no journal entry)", destPath, armErr, backupPath)
		}
		return false, true, fmt.Errorf("revert-ledger record failed for %s: %w", destPath, armErr)
	}
	// Capture the replace baseline from the validated staged object (never a fresh post-publish dest read)
	// and refuse substitution via the same set-aside restore + journal release compensation.
	installedIdentity := installedDestIdentity{}
	var replaceErr error
	switch {
	case classifyStagedInput(d.fs, stagedPath, provenanceID) == stagedInputMismatch:
		replaceErr = fmt.Errorf("staged install input %s no longer names the validated download object before replace of %s (foreign substitution after validation) — substitute preserved: %w", stagedPath, destPath, errStagedInputSubstituted)
	case provenanceID.known:
		// Bound replace verifies the staged fd matches provenance at publish adjacency.
		bindHandle := boundHandle
		if bindHandle == nil {
			var bindErr error
			bindHandle, bindErr = bindStagedProvenanceHandle(d.fs, stagedPath, provenanceID)
			if bindErr != nil {
				replaceErr = bindErr
			}
		}
		if replaceErr == nil {
			boundHandle = nil
			published, pubErr := publishStagedInstall(d.fs, stagedPath, destPath, bindHandle, fsutil.ReplaceFile)
			if pubErr == nil {
				// Baseline is the post-publish verified dest stat returned by fsutil.
				installedIdentity = installedIdentityFromFileInfo(published)
				if published == nil {
					// Virtual filesystems return nil published info and re-stamp ModTime on close; fall back to dest capture.
					installedIdentity = captureInstalledDestIdentity(d.fs, destPath)
				}
			} else if subErr := stagedPublishVerdict(pubErr); subErr != nil {
				replaceErr = subErr
			} else if fsutil.PublishCompleted(pubErr) && published != nil {
				// Completed publish with verified non-nil identity (e.g. ENOSYS-times-skipped) succeeded;
				// retain its identity and continue to confirmation.
				installedIdentity = installedIdentityFromFileInfo(published)
			} else {
				replaceErr = pubErr
			}
		}
	default:
		installedIdentity = captureInstalledDestIdentity(d.fs, stagedPath)
		replaceErr = fsutil.ReplaceFile(d.fs, stagedPath, destPath)
	}
	if replaceErr == nil && installedIdentity.known && !destStillHoldsInstalledObject(d.fs, destPath, installedIdentity) {
		// Dest diverged immediately after publish; roll back with no-replace to preserve any foreign writer.
		replaceErr = fmt.Errorf("post-publish identity break — destination %s does not name the staged install object: %w", destPath, fsutil.ErrPublishStagedIdentityBreak)
	}
	if replaceErr != nil {
		restored, rErr := restoreAsideBackup(d.fs, destPath, backupPath)
		if rErr != nil {
			return false, true, fmt.Errorf("failed to replace %s: %w (AND backup restore failed: %v — bytes remain at %s)", destPath, replaceErr, rErr, backupPath)
		}
		if !restored {
			// Rollback refused; keep foreign dest and leave journal armed against retained backupPath.
			return false, true, fmt.Errorf("failed to replace %s: %w (rollback restore refused — destination occupied or no-replace unsupported; journal entry stays armed against the retained backup %s)", destPath, replaceErr, backupPath)
		}
		// Retract journal entry after consuming backupPath so later reverts never target a missing file.
		if relErr := ledger.recorder.ReleaseReplacement(ctx, ledger.opID, destPath, backupPath); relErr != nil {
			logging.Warnf("downloader: release of rolled-back journal entry failed for %s: %v (destination is correct); re-arming backup", destPath, relErr)
			if rearmErr := rearmReplacementBackup(d.fs, destPath, backupPath); rearmErr != nil {
				markRollbackRearmFailed(ctx, ledger, destPath, backupPath, rearmErr)
			}
		}
		return false, true, fmt.Errorf("failed to replace file: %w", replaceErr)
	}
	// Confirm install so sweepers distinguish uncommitted installs from post-install deletions.
	// Confirm failure rolls back only if destPath still matches installedIdentity, preserving foreign writes
	// and keeping the backup intact until quarantine removal succeeds.
	if installedOut != nil {
		*installedOut = installedIdentity
	}
	if cErr := ledger.recorder.ConfirmReplacement(ctx, ledger.opID, destPath, backupPath); cErr != nil {
		if !destStillHoldsInstalledObject(d.fs, destPath, installedIdentity) {
			logging.Warnf("downloader: rollback restore of %s refused — destination no longer names the just-installed object after confirm failure (%v); foreign bytes kept, backup %s retained in place, journal entry stays armed", destPath, cErr, backupPath)
			return false, true, fmt.Errorf("install-confirm failed: %w (rollback restore refused — destination no longer holds the installed object; foreign bytes preserved, backup retained at %s, journal entry stays armed)", cErr, backupPath)
		}
		copyFacts, rErr := copyBackupToDestBoundFacts(d.fs, backupPath, destPath, &armedBackupFacts)
		if rErr != nil {
			return false, true, fmt.Errorf("install-confirm failed: %w (AND rollback restore failed: %w — bytes remain at %s)", cErr, rErr, backupPath)
		}
		// Verify dest still names the restored object before removing the backup.
		if !rollbackRestoredDestStillOurs(d.fs, destPath, copyFacts.restored) {
			logging.Warnf("downloader: confirm-failure rollback of %s restored the pre-existing bytes but the destination no longer names the restored object — backup %s retained in place, journal entry stays armed, destination untouched", destPath, backupPath)
			return false, true, fmt.Errorf("install-confirm failed: %w (rollback restore of %s landed but the destination no longer names the restored object; backup retained at %s, journal entry stays armed)", cErr, destPath, backupPath)
		}
		// Quarantine the verified backup, re-check dest, and only then unlink the quarantined object.
		hold, rmErr := quarantineRollbackBackupForRemoval(d.fs, backupPath, copyFacts.copied, "install-confirm rollback")
		if rmErr == nil && !rollbackRestoredDestStillOurs(d.fs, destPath, copyFacts.restored) {
			if rerr := hold.Restore(); rerr != nil {
				// Move-back failed: mark rearm-refused so sweeps skip the unowned backup name while bytes remain in quarantine.
				markRollbackQuarantineRestoreFailed(ctx, ledger, destPath, backupPath, hold.QuarantinePath(), rerr)
				return false, true, fmt.Errorf("install-confirm failed: %w (rollback restore of %s landed but the destination diverged after the backup was quarantined and the verified move-back failed: %v — the journaled backup name is unowned; entry marked restore-pending (rearm-refused), restored bytes recoverable at the quarantine name %s)", cErr, destPath, rerr, hold.QuarantinePath())
			}
			logging.Warnf("downloader: confirm-failure rollback of %s restored the pre-existing bytes but the destination diverged after the backup was quarantined — backup %s restored to its journaled name, journal entry stays armed, destination untouched", destPath, backupPath)
			return false, true, fmt.Errorf("install-confirm failed: %w (rollback restore of %s landed but the destination diverged after the backup was quarantined; backup restored to %s, journal entry stays armed, destination untouched)", cErr, destPath, backupPath)
		}
		if rmErr == nil {
			rmErr = hold.RemoveVerified()
		}
		if rmErr != nil {
			if errors.Is(rmErr, errRollbackQuarantineRestoreFailed) {
				// Internal quarantine move-back failed: disarm as rearm-refused pending.
				quarantine := "(unknown)"
				if hold != nil {
					quarantine = hold.QuarantinePath()
				}
				markRollbackQuarantineRestoreFailed(ctx, ledger, destPath, backupPath, quarantine, rmErr)
				return false, true, fmt.Errorf("install-confirm failed, rolled back to pre-existing bytes, but backup cleanup failed and the verified move-back also failed: %w (confirmation error: %v; journaled backup name unowned; entry marked restore-pending (rearm-refused), restored bytes recoverable at the quarantine name)", rmErr, cErr)
			}
			return false, true, fmt.Errorf("install-confirm failed, rolled back to pre-existing bytes, but backup cleanup failed: %w (confirmation error: %v; entry stays armed)", rmErr, cErr)
		}
		if relErr := ledger.recorder.ReleaseReplacement(ctx, ledger.opID, destPath, backupPath); relErr != nil {
			logging.Warnf("downloader: release of install-confirm rollback entry failed for %s: %v; re-arming backup", destPath, relErr)
			if rearmErr := rearmReplacementBackup(d.fs, destPath, backupPath); rearmErr != nil {
				markRollbackRearmFailed(ctx, ledger, destPath, backupPath, rearmErr)
			}
			return false, true, fmt.Errorf("install-confirm retract failed after rollback (%v): %w (backup %s re-arm attempted; entry stays journaled for sweep/revert recovery)", cErr, relErr, backupPath)
		}
		return false, true, fmt.Errorf("install-confirm failed, rolled back to pre-existing bytes: %w", cErr)
	}
	fsutil.ClearHiddenForDestination(d.fs, destPath)
	return false, true, nil
}
