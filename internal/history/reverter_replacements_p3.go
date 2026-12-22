package history

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
)

// ErrRestoreSourceRefused identifies a restore refusal caused by an unsafe backup object.
var ErrRestoreSourceRefused = fsutil.ErrRestoreSourceRefused

// RestoreSourceRefusedError is returned when a journaled backup is not a regular, non-symlink file that can safely be used as a restore source.
type RestoreSourceRefusedError = fsutil.RestoreSourceRefusedError

func refuseRestoreSource(backup, reason string) error {
	logging.Warnf("replacement restore refused for backup %s: %s; backup and journal retained", backup, reason)
	return &RestoreSourceRefusedError{Backup: backup, Reason: reason}
}

// NewerAppliedDestError rejects an operation revert whose destinations would climb above a newer journalized replacement owned by an operation that is not part of the current revert run and has not itself been reverted.
type NewerAppliedDestError struct {
	Destination  string
	NewerOpID    uint
	NewerMovieID string
}

func (e *NewerAppliedDestError) Error() string {
	return fmt.Sprintf("destination %s carries a newer journalized replacement from operation %d (movie %s); revert that operation first", e.Destination, e.NewerOpID, e.NewerMovieID)
}

func rejectedRevert(op *models.BatchFileOperation, err error) *RevertFileResult {
	var chainErr *NewerAppliedDestError
	reason := models.RevertReasonUnexpectedPathState
	if errors.As(err, &chainErr) {
		reason = models.RevertReasonDestinationConflict
	}
	return &RevertFileResult{
		OperationID:  op.ID,
		MovieID:      op.MovieID,
		OriginalPath: op.OriginalPath,
		NewPath:      op.NewPath,
		Outcome:      models.RevertOutcomeFailed,
		Reason:       reason,
		Error:        err.Error(),
	}
}

func (r *RevertFileResult) withRetryable(cause error) *RevertFileResult {
	var nerr *NewerAppliedDestError
	if errors.As(cause, &nerr) {
		r.orderRetryable = true
	}
	return r
}

func replacementJournalContainsDestination(op *models.BatchFileOperation, destination string) bool {
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	if err != nil {
		return false
	}
	want := filepath.Clean(destination)
	for _, entry := range gf.Replacements {
		if filepath.Clean(entry.Destination) == want {
			return true
		}
	}
	return false
}

func (r *Reverter) restorePrimaryReplacementJournal(ctx context.Context, op *models.BatchFileOperation, restored map[string]bool) *RevertFileResult {
	primaryRestored, restoreErr := r.restoreReplacementJournalWhere(ctx, op, func(destination string) bool {
		return filepath.Clean(destination) == filepath.Clean(op.NewPath)
	})
	if restoreErr != nil {
		return rejectedRevert(op, restoreErr).withRetryable(restoreErr)
	}
	for path := range primaryRestored {
		restored[path] = true
	}
	return nil
}

//nolint:unused // retained as the direct all-destinations test seam
func (r *Reverter) restoreReplacementJournal(ctx context.Context, op *models.BatchFileOperation) (map[string]bool, error) {
	return r.restoreReplacementJournalWhere(ctx, op, nil)
}

func (r *Reverter) restoreReplacementJournalWhere(ctx context.Context, op *models.BatchFileOperation, include func(string) bool) (map[string]bool, error) {
	restored := map[string]bool{}
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	if err != nil {
		return restored, fmt.Errorf("failed to parse replacement journal for op %d: %w", op.ID, err)
	}
	if len(gf.Replacements) == 0 {
		return restored, nil
	}

	byDest, destSpelling, destOrder := groupReplacementEntries(gf.Replacements)
	if include != nil {
		filtered := destOrder[:0]
		for _, key := range destOrder {
			if include(destSpelling[key]) {
				filtered = append(filtered, key)
			}
		}
		destOrder = filtered
	}

	for _, key := range destOrder {
		dest := destSpelling[key]
		entries := byDest[key]
		minOwn := entries[0].DestSeq
		for _, e := range entries {
			if e.DestSeq < minOwn {
				minOwn = e.DestSeq
			}
		}
		if rjErr := r.checkDestBlocking(ctx, op, dest, minOwn); rjErr != nil {
			return restored, rjErr
		}
	}

	var wedgedDest string
	for _, key := range destOrder {
		dest := destSpelling[key]
		entries := byDest[key]
		restoreErr := func() error {
			reclaimAbandonedSweepBusyMarker(dest)
			if sweepClaimIsWedged(dest) {
				logging.Warnf("replacement restore %s: sweep claim wedged (in-flight mutation, holds retained) — skipping destination for retry", dest)
				wedgedDest = dest
				return nil
			}
			preDestLockConsultHook(dest)
			release := fsutil.SharedDestLocks().Acquire(dest)
			defer release()

			busyRelease, busyErr := fsutil.AcquireReplacementBusy(r.fs, dest)
			if errors.Is(busyErr, fsutil.ErrReplacementBusy) && reclaimAbandonedSweepBusyMarker(dest) {
				busyRelease, busyErr = fsutil.AcquireReplacementBusy(r.fs, dest)
			}
			if errors.Is(busyErr, fsutil.ErrReplacementBusy) {
				return fmt.Errorf("replacement destination %s is busy: %w", dest, busyErr)
			}
			if busyErr != nil {
				return fmt.Errorf("failed to arm replacement busy marker for %s: %w", dest, busyErr)
			}
			defer busyRelease()

			minOwn := entries[0].DestSeq
			for _, e := range entries {
				if e.DestSeq < minOwn {
					minOwn = e.DestSeq
				}
			}
			if rjErr := r.checkDestBlocking(ctx, op, dest, minOwn); rjErr != nil {
				return rjErr
			}
			for _, e := range entries {
				armed, pendingKind, freshErr := r.replacementEntryIsLive(ctx, op, e)
				if freshErr != nil {
					return freshErr
				}
				if !armed {
					continue
				}
				restorePending := pendingKind != ""

				destInfo, destLstatErr := lstatRestoreSource(r.fs, dest)
				destMissingBeforeRestore := errors.Is(destLstatErr, afero.ErrFileNotFound)
				if !restorePending && !destMissingBeforeRestore && e.InstalledSHA256 != "" {
					matches, verifyErr := installedDestinationMatches(r.fs, dest, destInfo, e)
					if verifyErr != nil {
						return fmt.Errorf("verify installed replacement destination %s: %w", dest, verifyErr)
					}
					if !matches {
						return fmt.Errorf("replacement destination %s no longer contains this operation's installed output; foreign bytes preserved", dest)
					}
				}

				if restorePending && pendingKind == models.RestorePendingKindPrune {
					return fmt.Errorf("journaled prune-pending entry for destination %s is owned by retention cleanup", dest)
				}

				if restorePending && pendingKind == models.RestorePendingKindRearmRefused {
					if destLstatErr != nil {
						return fmt.Errorf("journaled rearm-refused pending entry for destination %s cannot be consumed: destination unreadable: %w", dest, destLstatErr)
					}
					restored[dest] = true
					if cErr := r.consumeReplacementEntry(ctx, op, e); cErr != nil {
						absoluteBackup, _ := filepath.Abs(e.Backup)
						logging.Warnf("replacement restore %s: consumption of a rearm-refused pending entry failed: %v — unowned backup name untouched, durable marker retained for retry", absoluteBackup, cErr)
						return cErr
					}
					continue
				}

				backupInfo, statErr := lstatRestoreSource(r.fs, e.Backup)
				if statErr != nil {
					return fmt.Errorf("journaled backup %s for destination %s is unreadable: %w", e.Backup, dest, statErr)
				}
				entryFacts := e
				var restoredID restoredDestIdentity
				if !restorePending {
					var repErr error
					restoredID, repErr = copyRestoreBytesIdentityFacts(r.fs, e.Backup, dest, &entryFacts)
					if repErr != nil {
						return fmt.Errorf("failed to restore %s → %s: %w", e.Backup, dest, repErr)
					}
				}
				restored[dest] = true
				if !restorePending && !restoredDestStillOurs(r.fs, dest, restoredID) {
					return fmt.Errorf("restored %s → %s but the destination no longer names the restored object (foreign swap or deletion in the restore window) — backup retained, journal entry left armed, destination untouched", e.Backup, dest)
				}
				hold, rmErr := quarantineReplacementBackupForRemoval(r.fs, e.Backup, "replacement restore", &entryFacts, backupInfo)
				if rmErr == nil {
					diverged := false
					if restorePending {
						if _, derr := lstatRestoreSource(r.fs, dest); derr != nil {
							diverged = true
						}
					} else if !restoredDestStillOurs(r.fs, dest, restoredID) {
						diverged = true
					}
					if diverged {
						if rerr := hold.Restore(); rerr != nil {
							absoluteBackupPath, _ := filepath.Abs(e.Backup)
							if markErr := markReplacementEntryRestorePendingKind(ctx, r.batchFileOpRepo, op.ID, sweepSlash(e.Backup), models.RestorePendingKindRearmRefused); markErr != nil {
								logging.Warnf("replacement restore %s: destination diverged after the backup was quarantined, the verified move-back failed (%v), AND the rearm-refused marker could not be persisted (%v) — entry left as-is, destination untouched, verified bytes recoverable at the quarantine name %s", absoluteBackupPath, rerr, markErr, hold.QuarantinePath())
							}
							return fmt.Errorf("restored %s → %s but the destination diverged after the backup was quarantined and the verified move-back failed: %v — the journaled name is unowned; entry marked restore-pending (rearm-refused), verified bytes recoverable at the quarantine name %s", e.Backup, dest, rerr, hold.QuarantinePath())
						}
						return fmt.Errorf("restored %s → %s but the destination diverged after the backup was quarantined (foreign swap or deletion inside the check-to-delete window); backup restored to its journaled name, journal entry left live, destination untouched", e.Backup, dest)
					}
					rmErr = hold.RemoveVerified()
				}
				if rmErr != nil {
					if markErr := markReplacementEntryRestorePendingKind(ctx, r.batchFileOpRepo, op.ID, sweepSlash(e.Backup), pendingKindForRemovalError(rmErr)); markErr != nil {
						absoluteBackup, _ := filepath.Abs(e.Backup)
						logging.Warnf("replacement restore failed to retain cleanup marker for backup %s: %v", absoluteBackup, markErr)
						if destMissingBeforeRestore {
							switch {
							case restorePending:
								logging.Warnf("replacement restore %s: cleanup marker persistence failed (%v) — restored destination retained for retry: this pending leg published nothing, so the occupant at a destination classified missing pre-copy is foreign and never deleted", absoluteBackup, markErr)
							case !restoredDestStillOurs(r.fs, dest, restoredID):
								logging.Warnf("replacement restore %s: cleanup marker persistence failed (%v) — restored destination retained for retry: it no longer names the published restore object (foreign swap or creation in the undo window)", absoluteBackup, markErr)
							default:
								if undoErr := removeRestoredDestQuarantined(r.fs, dest, "replacement restore", restoredID); undoErr != nil {
									logging.Warnf("replacement restore %s: cleanup marker persistence failed AND restore-undo failed (%v after %v)", absoluteBackup, undoErr, markErr)
								} else {
									logging.Warnf("replacement restore %s: cleanup marker persistence failed (%v) — restore undone, will retry", absoluteBackup, markErr)
								}
							}
						} else {
							logging.Warnf("replacement restore %s: cleanup marker persistence failed (%v) — restored destination retained for retry", absoluteBackup, markErr)
						}
					}
					return fmt.Errorf("restored %s → %s but backup cleanup failed: %w", e.Backup, dest, rmErr)
				}
				if cErr := r.consumeReplacementEntry(ctx, op, e); cErr != nil {
					if rearmErr := rearmReplacementBackup(r.fs, dest, e.Backup, backupInfo); rearmErr != nil {
						absoluteBackup, _ := filepath.Abs(e.Backup)
						pendingKind := rearmPendingKind(rearmErr)
						if markErr := markReplacementEntryRestorePendingKind(ctx, r.batchFileOpRepo, op.ID, sweepSlash(e.Backup), pendingKind); markErr != nil {
							if rearmOccupiedClass(rearmErr) {
								logging.Warnf("replacement restore %s: consumption failed (%v), re-arm refused (%v), and restore-pending persistence failed (%v) — restored destination retained, backup occupant untouched", absoluteBackup, cErr, rearmErr, markErr)
							} else {
								logging.Warnf("replacement restore %s: consumption failed (%v), re-arm failed (%v), and restore-pending persistence failed (%v) — restored destination retained, entry stays armed (intended pending kind %s)", absoluteBackup, cErr, rearmErr, markErr, pendingKind)
							}
						} else if rearmOccupiedClass(rearmErr) {
							logging.Warnf("replacement restore %s: consumption failed (%v) and re-arm refused (%v) — restored destination retained, entry marked restore-pending", absoluteBackup, cErr, rearmErr)
						} else {
							logging.Warnf("replacement restore %s: consumption failed (%v) and re-arm failed (%v) — restored destination retained, entry marked restore-pending (%s)", absoluteBackup, cErr, rearmErr, pendingKind)
						}
					}
					return cErr
				}
			}
			return nil
		}()
		if restoreErr != nil {
			return restored, restoreErr
		}
	}
	if wedgedDest != "" {
		return restored, fmt.Errorf("replacement destination %s is wedged by an in-flight sweep mutation: %w", wedgedDest, fsutil.ErrReplacementBusy)
	}
	return restored, nil
}

func installedDestinationMatches(fs afero.Fs, path string, info os.FileInfo, entry models.ReplacementEntry) (bool, error) {
	var sum [sha256.Size]byte
	if info != nil && info.Mode()&os.ModeSymlink != 0 {
		lr, ok := fs.(afero.LinkReader)
		if !ok {
			return false, fmt.Errorf("filesystem cannot read symlink")
		}
		target, err := lr.ReadlinkIfPossible(path)
		if err != nil {
			return false, err
		}
		sum = sha256.Sum256([]byte(target))
		return int64(len(target)) == entry.InstalledSize && hex.EncodeToString(sum[:]) == entry.InstalledSHA256, nil
	}
	f, err := fs.Open(path)
	if err != nil {
		return false, err
	}
	h := sha256.New()
	_, copyErr := io.Copy(h, f)
	closeErr := f.Close()
	if copyErr != nil {
		return false, copyErr
	}
	if closeErr != nil {
		return false, closeErr
	}
	return info != nil && info.Size() == entry.InstalledSize && hex.EncodeToString(h.Sum(nil)) == entry.InstalledSHA256, nil
}

func groupReplacementEntries(reps []models.ReplacementEntry) (map[string][]models.ReplacementEntry, map[string]string, []string) {
	resolver := fsutil.NewDestKeyResolver()
	byDest := make(map[string][]models.ReplacementEntry)
	destSpelling := make(map[string]string)
	for _, e := range reps {
		key := resolver.Key(e.Destination)
		byDest[key] = append(byDest[key], e)
		if destSpelling[key] == "" {
			destSpelling[key] = e.Destination
		}
	}
	for key := range byDest {
		sort.SliceStable(byDest[key], func(i, j int) bool { return byDest[key][i].DestSeq > byDest[key][j].DestSeq })
	}
	maxSeq := make(map[string]int64, len(byDest))
	destOrder := make([]string, 0, len(byDest))
	for key, entries := range byDest {
		destOrder = append(destOrder, key)
		for _, e := range entries {
			if e.DestSeq > maxSeq[key] {
				maxSeq[key] = e.DestSeq
			}
		}
	}
	sort.Slice(destOrder, func(i, j int) bool {
		if maxSeq[destOrder[i]] != maxSeq[destOrder[j]] {
			return maxSeq[destOrder[i]] > maxSeq[destOrder[j]]
		}
		return destOrder[i] < destOrder[j]
	})
	return byDest, destSpelling, destOrder
}

func (r *Reverter) replacementEntryIsLive(ctx context.Context, op *models.BatchFileOperation, entry models.ReplacementEntry) (bool, string, error) {
	release := fsutil.SharedJournalLocks().Acquire(fmt.Sprintf("%d", op.ID))
	defer release()

	fresh, frErr := r.batchFileOpRepo.FindByID(ctx, op.ID)
	if frErr != nil {
		return false, "", fmt.Errorf("failed to re-read row before restoring on op %d: %w", op.ID, frErr)
	}
	if fresh == nil {
		return false, "", fmt.Errorf("failed to re-read row before restoring on op %d: row not found", op.ID)
	}
	gf, parseErr := models.ParseGeneratedFiles(fresh.GeneratedFiles)
	if parseErr != nil {
		return false, "", fmt.Errorf("failed to re-parse journal before restoring on op %d: %w", op.ID, parseErr)
	}

	op.GeneratedFiles = fresh.GeneratedFiles
	op.RevertStatus = fresh.RevertStatus
	for _, cur := range gf.Replacements {
		if cur.Destination == entry.Destination && cur.Backup == entry.Backup && cur.DestSeq == entry.DestSeq {
			return true, cur.PendingKind(), nil
		}
	}
	return false, "", nil
}

func (r *Reverter) consumeReplacementEntry(ctx context.Context, op *models.BatchFileOperation, entry models.ReplacementEntry) error {
	release := fsutil.SharedJournalLocks().Acquire(fmt.Sprintf("%d", op.ID))
	defer release()
	var finalBlob string
	var fnErr error
	txErr := r.batchFileOpRepo.UpdateJournalInTx(ctx, op.ID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		gf, err := models.ParseGeneratedFiles(current.GeneratedFiles)
		if err != nil {
			fnErr = fmt.Errorf("failed to re-parse journal for consumption on op %d: %w", op.ID, err)
			return models.GeneratedFilesJSON{}, false, fnErr
		}
		kept := gf.Replacements[:0]
		removed := false
		for _, e := range gf.Replacements {
			if !removed && e.Destination == entry.Destination && e.Backup == entry.Backup && e.DestSeq == entry.DestSeq {
				removed = true
				continue
			}
			kept = append(kept, e)
		}
		if !removed {
			finalBlob = current.GeneratedFiles
			return gf, false, nil
		}
		gf.Replacements = kept
		finalBlob = models.MarshalLedgerJSON(gf)
		return gf, true, nil
	})
	switch {
	case fnErr != nil:
		return fnErr
	case errors.Is(txErr, database.ErrNotFound):
		return fmt.Errorf("failed to re-read row for consumption on op %d: row not found", op.ID)
	case txErr != nil:
		return fmt.Errorf("backup %s restored to %s but journal consumption failed for op %d: %w", entry.Backup, entry.Destination, op.ID, txErr)
	}
	op.GeneratedFiles = finalBlob
	return nil
}

var reverterSweepTimeout = 30 * time.Second

var reverterSweepDestinations = func(ctx context.Context, sweeper *ReplacementSweeper, dests []string) (int, error) {
	return sweeper.SweepDestinations(ctx, dests)
}

var preDestLockConsultHook = func(string) {}

var reverterSweepRoots = func(ctx context.Context, sweeper *ReplacementSweeper, dirs []string) (int, error) {
	return sweeper.SweepDirs(ctx, dirs)
}

func opSweepRoots(op *models.BatchFileOperation) []string {
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var dirs []string
	add := func(d string) {
		if strings.TrimSpace(d) == "" {
			return
		}
		cleaned := filepath.ToSlash(filepath.Clean(d))
		if seen[cleaned] {
			return
		}
		seen[cleaned] = true
		dirs = append(dirs, cleaned)
	}
	for _, root := range gf.Roots {
		add(root)
	}
	for _, rep := range gf.Replacements {
		add(filepath.Dir(rep.Destination))
	}
	return dirs
}

func (r *Reverter) sweepJournaledDestinations(ctx context.Context, ops []models.BatchFileOperation) {
	if r.sweeper == nil {
		return
	}
	dests := make([]string, 0, len(ops))
	var roots []string
	rootsSeen := map[string]bool{}
	for i := range ops {
		gf, err := models.ParseGeneratedFiles(ops[i].GeneratedFiles)
		if err != nil {
			continue
		}
		for _, rep := range gf.Replacements {
			dests = append(dests, rep.Destination)
		}
		for _, dir := range opSweepRoots(&ops[i]) {
			if rootsSeen[dir] {
				continue
			}
			rootsSeen[dir] = true
			roots = append(roots, dir)
		}
	}
	if len(dests) == 0 && len(roots) == 0 {
		return
	}

	sweepCtx, cancel := context.WithTimeout(ctx, reverterSweepTimeout)
	sweepDests := reverterSweepDestinations
	sweepRoots := reverterSweepRoots
	done := make(chan error, 1)
	go func() {
		var firstErr error
		if len(dests) > 0 {
			if _, err := sweepDests(sweepCtx, r.sweeper, dests); err != nil {
				firstErr = err
			}
		}
		if len(roots) > 0 {
			if _, err := sweepRoots(sweepCtx, r.sweeper, roots); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		done <- firstErr
	}()
	select {
	case err := <-done:
		if err != nil {
			logging.Warnf("pre-revert replacement sweep failed: %v (continuing with revert)", err)
		}
	case <-sweepCtx.Done():
		logging.Warnf("pre-revert replacement sweep over %d destination(s) exceeded %s budget; continuing with revert", len(dests), reverterSweepTimeout)
	}
	cancel()
}

func (r *Reverter) checkDestBlocking(ctx context.Context, op *models.BatchFileOperation, dest string, minOwn int64) error {
	rows, qErr := r.batchFileOpRepo.FindOperationsByDestination(ctx, dest)
	if qErr != nil {
		return fmt.Errorf("failed to inspect destination journal for %s: %w", dest, qErr)
	}
	for i := range rows {
		row := &rows[i]
		if row.ID == op.ID || row.RevertStatus == models.RevertStatusReverted {
			continue
		}
		rowGf, pErr := models.ParseGeneratedFiles(row.GeneratedFiles)
		if pErr != nil {
			continue
		}
		for _, e := range rowGf.Replacements {
			if fsutil.DestKey(e.Destination) != fsutil.DestKey(dest) {
				continue
			}
			if e.DestSeq > minOwn {
				return &NewerAppliedDestError{Destination: dest, NewerOpID: row.ID, NewerMovieID: row.MovieID}
			}
		}
	}
	return nil
}

var restoreCopyNonce atomic.Uint64

var rearmNextOrdinal = func() uint64 { return rearmCopyNonce.Add(1) }

var rearmCopyNonce atomic.Uint64

const rearmStagingSuffix = ".dlrarm"

var rearmPublishFn = fsutil.PublishNoReplace

var publishStagedBoundInfoFn = fsutil.PublishStagedBoundInfo

var restoreOpenReplacementSource = openRestoreSourceNoFollow

func openRestoreSourceNoFollow(fsys afero.Fs, backup string) (afero.File, error) {
	return fsutil.OpenRestoreSourceNoFollow(fsys, backup, refuseRestoreSource)
}

var restoreStagingOwnershipFn = fsutil.RestoreStagingOwnership

func lstatRestoreSource(fs afero.Fs, backup string) (info os.FileInfo, err error) {
	return fsutil.LstatIfPossible(fs, backup)
}

func restoreOSPath(p string) string {
	if fsutil.PathBackslashesAreSeparators {
		return strings.ReplaceAll(p, "/", "\\")
	}
	return p
}

//nolint:unused // test-facing error-only seam; production uses the identity variant.
func copyRestoreBytes(fs afero.Fs, backup, dest string) error {
	_, err := copyRestoreBytesIdentityFacts(fs, backup, dest, nil)
	return err
}

func copyRestoreBytesNoReplace(fs afero.Fs, backup, dest string) error {
	_, err := copyRestoreBytesNoReplaceIdentityFacts(fs, backup, dest, nil)
	return err
}

func copyRestoreBytesNoReplaceIdentityFacts(fs afero.Fs, backup, dest string, entry *models.ReplacementEntry) (restoredDestIdentity, error) {
	return copyRestoreBytesPublish(fs, backup, dest, fsutil.PublishNoReplace, true, entry)
}

func copyRestoreBytesIdentityFacts(fs afero.Fs, backup, dest string, entry *models.ReplacementEntry) (restoredDestIdentity, error) {
	return copyRestoreBytesPublish(fs, backup, dest, fsutil.ReplaceFile, false, entry)
}

func copyRestoreBytesPublish(fs afero.Fs, backup, dest string, publish func(afero.Fs, string, string) error, noReplace bool, entry *models.ReplacementEntry) (restoredDestIdentity, error) {
	dest = restoreOSPath(dest)
	src, _, openedInfo, err := fsutil.OpenVerifiedRegularFile(fsutil.OpenVerifiedRegularFileSpec{
		FS:            fs,
		Path:          backup,
		OpenFn:        restoreOpenReplacementSource,
		KindLabel:     "backup",
		OpenErrPrefix: "read backup",
		StatErrPrefix: "stat opened backup",
		Refuse:        refuseRestoreSource,
	})
	if err != nil {
		return restoredDestIdentity{}, err
	}
	defer func() { _ = src.Close() }()

	if entry != nil && entry.BackupFactsStamped() {
		if openedInfo.Size() != entry.BackupSize || openedInfo.ModTime().Unix() != entry.BackupModUnix {
			return restoredDestIdentity{}, refuseRestoreSource(backup, fmt.Sprintf("occupant identity mismatch — journaled %d bytes @ %d, found %d bytes @ %d", entry.BackupSize, entry.BackupModUnix, openedInfo.Size(), openedInfo.ModTime().Unix()))
		}
	}

	var verifySHA func(string) error
	if entry != nil && entry.BackupSHA256 != "" {
		verifySHA = func(streamed string) error {
			if streamed != entry.BackupSHA256 {
				return refuseRestoreSource(backup, fmt.Sprintf("backup sha256 mismatch — journaled %s, streamed %s", entry.BackupSHA256, streamed))
			}
			return nil
		}
	}

	published, publishedSum, err := fsutil.StreamVerifiedStaged(fsutil.StreamVerifiedStagedSpec{
		FS:                      fs,
		Src:                     src,
		Dest:                    dest,
		Suffix:                  ".rstr",
		Mode:                    openedInfo.Mode().Perm(),
		NextOrdinal:             func() uint64 { return restoreCopyNonce.Add(1) },
		BufferSize:              256 * 1024,
		ComputeSHA256:           true,
		VerifySHA256:            verifySHA,
		ApplyMetadataFrom:       openedInfo,
		RestoreOwnershipFn:      restoreStagingOwnershipFn,
		Publish:                 publish,
		NoReplace:               noReplace,
		PublishBoundInfoFn:      publishStagedBoundInfoFn,
		AcceptCompletedWithInfo: true,
		Labels: fsutil.StagedStreamErrorLabels{
			StageOpen: "stage restore open",
			Copy:      "stage restore copy",
			Identity:  "stage restore identity",
			Times:     "stage restore times",
			Close:     "stage restore close",
			Swap:      "swap staged restore",
			LogPrefix: "replacement restore: ",
		},
	})
	if err != nil {
		return restoredDestIdentity{}, err
	}
	return restoredDestIdentityFromContent(published, publishedSum), nil
}

func openRearmSource(fs afero.Fs, dest string) (afero.File, error) {
	src, _, _, err := fsutil.OpenVerifiedRegularFile(fsutil.OpenVerifiedRegularFileSpec{
		FS:            fs,
		Path:          dest,
		OpenFn:        restoreOpenReplacementSource,
		KindLabel:     "destination",
		OpenErrPrefix: fmt.Sprintf("re-arm source %s", dest),
		StatErrPrefix: fmt.Sprintf("stat opened re-arm source %s", dest),
		Refuse:        refuseRestoreSource,
	})
	return src, err
}

func copyRearmSourceBytes(fs afero.Fs, src io.Reader, backup string, info os.FileInfo) error {
	if err := fs.MkdirAll(filepath.Dir(backup), config.DirPerm); err != nil {
		return fmt.Errorf("re-arm create backup directory: %w", err)
	}
	mode := os.FileMode(config.FilePerm)
	if info != nil {
		mode = info.Mode().Perm()
	}
	_, _, err := fsutil.StreamVerifiedStaged(fsutil.StreamVerifiedStagedSpec{
		FS:                 fs,
		Src:                src,
		Dest:               backup,
		Suffix:             rearmStagingSuffix,
		Mode:               mode,
		NextOrdinal:        rearmNextOrdinal,
		ApplyMetadataFrom:  info,
		RestoreOwnershipFn: restoreStagingOwnershipFn,
		Publish:            func(fsys afero.Fs, s, d string) error { return rearmPublishFn(fsys, s, d) },
		NoReplace:          true,
		PublishBoundInfoFn: func(sp fsutil.StagedPublish) (os.FileInfo, error) {
			return nil, fsutil.PublishStagedBound(sp)
		},
		Labels: fsutil.StagedStreamErrorLabels{
			StageOpen: fmt.Sprintf("re-arm staging backup %s", backup),
			Copy:      fmt.Sprintf("re-arm copy bytes for %s", backup),
			Identity:  fmt.Sprintf("re-arm stage backup identity %s", backup),
			Times:     fmt.Sprintf("re-arm stage backup times %s", backup),
			Close:     fmt.Sprintf("re-arm close backup %s", backup),
			Swap:      fmt.Sprintf("re-arm install backup %s", backup),
			LogPrefix: "replacement re-arm: ",
		},
	})
	if err != nil {
		return err
	}
	fsutil.SetHiddenAttribute(fs, backup)
	return nil
}

func maxJournalSeq(op *models.BatchFileOperation) int64 {
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	if err != nil {
		return 0
	}
	var max int64
	for _, e := range gf.Replacements {
		if e.DestSeq > max {
			max = e.DestSeq
		}
	}
	return max
}
