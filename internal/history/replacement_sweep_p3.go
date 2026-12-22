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
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
)

var replacementBackupName = regexp.MustCompile(`\.dlbak\.[0-9a-f]{16}(\.[0-9a-f]{1,16})?$`)

var acquireReplacementBusyExFn = fsutil.AcquireReplacementBusyEx

func findJournalEntry(row *models.BatchFileOperation, backupSlash string) (models.ReplacementEntry, bool) {
	gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	if err != nil {
		return models.ReplacementEntry{}, false
	}
	for _, rep := range gf.Replacements {
		if sweepSlash(rep.Backup) == backupSlash {
			return rep, true
		}
	}
	return models.ReplacementEntry{}, false
}

func journalEntryInstalled(row *models.BatchFileOperation, backupSlash string) bool {
	rep, ok := findJournalEntry(row, backupSlash)
	return ok && rep.Installed
}

func journalEntryRestorePending(row *models.BatchFileOperation, backupSlash string) bool {
	rep, ok := findJournalEntry(row, backupSlash)
	return ok && rep.RestorePending
}

func journalEntryPendingKind(row *models.BatchFileOperation, backupSlash string) string {
	rep, ok := findJournalEntry(row, backupSlash)
	if !ok {
		return ""
	}
	return rep.PendingKind()
}

func sweepSlash(p string) string { return fsutil.DestKey(p) }

// IsReplacementBackupName reports whether name carries the revert-ledger backup marker.
func IsReplacementBackupName(name string) bool {
	return replacementBackupName.MatchString(name)
}

func destinationBaseFromBackupName(baseName string) string {
	stem := strings.TrimSuffix(baseName, replacementBackupName.FindString(baseName))
	return fsutil.StripHiddenBackupPrefix(stem)
}

func resolveBackupDestination(idx *replacementLedgerIndex, dirSlash, baseName, backupKey string) string {
	if recorded := idx.journaledDest[backupKey]; recorded != "" {
		return filepath.FromSlash(dirSlash + "/" + filepath.Base(restoreOSPath(recorded)))
	}
	return filepath.FromSlash(dirSlash + "/" + destinationBaseFromBackupName(baseName))
}

func warnRetainedUnjournaledBackup(backup string) {
	absoluteBackup, _ := filepath.Abs(backup)
	logging.Warnf("replacement sweep retained unjournaled marker-shaped file %s: no journal entry proves ownership; user can delete it manually", absoluteBackup)
}

// BackupRemovalRefusedError reports a backup removal refused due to failed ownership binding.
type BackupRemovalRefusedError struct {
	Backup string
	Reason string
}

func (e *BackupRemovalRefusedError) Error() string {
	return fmt.Sprintf("backup removal %s refused: %s", e.Backup, e.Reason)
}

func refuseReplacementBackupRemoval(backup, phase, reason string) error {
	absoluteBackup, _ := filepath.Abs(backup)
	logging.Warnf("%s refused to remove backup %s: %s; journal entry retained live", phase, absoluteBackup, reason)
	return &BackupRemovalRefusedError{Backup: backup, Reason: reason}
}

func journaledEntryFacts(row *models.BatchFileOperation, backupSlash string) *models.ReplacementEntry {
	rep, ok := findJournalEntry(row, backupSlash)
	if !ok {
		return nil
	}
	return &rep
}

func quarantineReplacementBackupForRemoval(fs afero.Fs, backup, phase string, entry *models.ReplacementEntry, copiedFrom os.FileInfo) (*replacementBackupQuarantine, error) {
	handle, verified, err := openVerifiedReplacementBackup(fs, backup, phase, entry, copiedFrom)
	if err != nil {
		return nil, err
	}
	if handle == nil {
		return fsutil.NewUnlinkedBackupQuarantineHold(fs, backup, phase), nil
	}
	defer func() { _ = handle.Close() }()
	hold, err := quarantineVerifiedBackup(fs, backup, phase, handle, verified)
	if err != nil {
		return nil, err
	}
	return hold, nil
}

func quarantineReplacementBackupForPrune(fs afero.Fs, backup, phase string, entry *models.ReplacementEntry, copiedFrom os.FileInfo) (*replacementBackupQuarantine, error) {
	handle, verified, err := openVerifiedReplacementBackup(fs, backup, phase, entry, copiedFrom)
	if err != nil {
		return nil, err
	}
	if handle == nil {
		return fsutil.NewUnlinkedBackupQuarantineHold(fs, backup, phase), nil
	}
	defer func() { _ = handle.Close() }()
	return quarantineVerifiedBackup(fs, backup, phase, handle, verified)
}

func openVerifiedReplacementBackup(fs afero.Fs, backup, phase string, entry *models.ReplacementEntry, copiedFrom os.FileInfo) (afero.File, os.FileInfo, error) {
	absoluteBackup, _ := filepath.Abs(backup)
	info, lerr := lstatRestoreSource(fs, backup)
	if lerr != nil {
		if errors.Is(lerr, afero.ErrFileNotFound) {
			return nil, nil, nil
		}
		logging.Warnf("%s failed to inspect backup %s before removal: %v — journal entry retained live", phase, absoluteBackup, lerr)
		return nil, nil, lerr
	}
	if info == nil {
		err := fmt.Errorf("filesystem returned no file information for %s", backup)
		logging.Warnf("%s failed to inspect backup %s before removal: %v — journal entry retained live", phase, absoluteBackup, err)
		return nil, nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, nil, refuseReplacementBackupRemoval(backup, phase, "name names a symlink, never the owned set-aside")
	}
	if !info.Mode().IsRegular() {
		return nil, nil, refuseReplacementBackupRemoval(backup, phase, fmt.Sprintf("name names a non-regular object (mode %s)", info.Mode()))
	}
	if entry != nil && entry.BackupFactsStamped() {
		if info.Size() != entry.BackupSize || info.ModTime().Unix() != entry.BackupModUnix {
			return nil, nil, refuseReplacementBackupRemoval(backup, phase, fmt.Sprintf("occupant identity mismatch — journaled %d bytes @ %d, found %d bytes @ %d", entry.BackupSize, entry.BackupModUnix, info.Size(), info.ModTime().Unix()))
		}
	}
	if copiedFrom != nil {
		if srcDev, srcIno, srcOK := restoreSourceIdentity(copiedFrom); srcOK {
			if curDev, curIno, curOK := restoreSourceIdentity(info); curOK && (srcDev != curDev || srcIno != curIno) {
				return nil, nil, refuseReplacementBackupRemoval(backup, phase, "occupant is not the object the restore read (dev/inode mismatch)")
			}
		}
		if info.Size() != copiedFrom.Size() || !info.ModTime().Equal(copiedFrom.ModTime()) {
			return nil, nil, refuseReplacementBackupRemoval(backup, phase, "occupant metadata differs from the object the restore read")
		}
	}
	handle, oerr := restoreOpenReplacementSource(fs, backup)
	if oerr != nil {
		if os.IsNotExist(oerr) {
			return nil, nil, nil
		}
		logging.Warnf("%s failed to reopen backup %s before removal: %v — journal entry retained live", phase, absoluteBackup, oerr)
		return nil, nil, oerr
	}
	openedInfo, serr := handle.Stat()
	if serr != nil {
		_ = handle.Close()
		logging.Warnf("%s failed to stat opened backup %s before removal: %v — journal entry retained live", phase, absoluteBackup, serr)
		return nil, nil, serr
	}
	if openedInfo == nil || openedInfo.Mode()&os.ModeSymlink != 0 || !openedInfo.Mode().IsRegular() {
		_ = handle.Close()
		return nil, nil, refuseReplacementBackupRemoval(backup, phase, "opened object is not the regular file Lstat verified")
	}
	if curDev, curIno, curOK := restoreSourceIdentity(info); curOK {
		if opDev, opIno, opOK := restoreSourceIdentity(openedInfo); opOK && (curDev != opDev || curIno != opIno) {
			_ = handle.Close()
			return nil, nil, refuseReplacementBackupRemoval(backup, phase, "opened object differs from the Lstat object")
		}
	}
	if entry != nil && entry.BackupSHA256 != "" {
		h := sha256.New()
		if _, herr := io.Copy(h, handle); herr != nil {
			_ = handle.Close()
			return nil, nil, fmt.Errorf("hash backup %s before removal: %w", backup, herr)
		}
		if hex.EncodeToString(h.Sum(nil)) != entry.BackupSHA256 {
			_ = handle.Close()
			return nil, nil, refuseReplacementBackupRemoval(backup, phase, fmt.Sprintf("occupant sha256 mismatch — journaled %s, found %s", entry.BackupSHA256, hex.EncodeToString(h.Sum(nil))))
		}
	}
	return handle, openedInfo, nil
}

func markReplacementRestorePendingKind(gf *models.GeneratedFilesJSON, backupSlash, kind string) bool {
	for i := range gf.Replacements {
		if sweepSlash(gf.Replacements[i].Backup) != backupSlash {
			continue
		}
		return gf.Replacements[i].SetRestorePending(kind)
	}
	return false
}

func markReplacementEntryRestorePendingKind(ctx context.Context, repo database.BatchFileOperationRepositoryInterface, rowID uint, backupSlash, kind string) error {
	release := fsutil.SharedJournalLocks().Acquire(strconv.Itoa(int(rowID)))
	defer release()
	txErr := repo.UpdateJournalInTx(ctx, rowID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		gf, err := models.ParseGeneratedFiles(current.GeneratedFiles)
		if err != nil {
			return models.GeneratedFilesJSON{}, false, err
		}
		if !markReplacementRestorePendingKind(&gf, backupSlash, kind) {
			return gf, false, nil
		}
		return gf, true, nil
	})
	if errors.Is(txErr, database.ErrNotFound) {
		return fmt.Errorf("owner row %d not found", rowID)
	}
	return txErr
}

func rearmOccupiedClass(err error) bool {
	return fsutil.PublishRefusal(err)
}

func rearmPendingKind(rearmErr error) string {
	if fsutil.PublishCompleted(rearmErr) {
		return models.RestorePendingKindClean
	}
	return models.RestorePendingKindRearmRefused
}

func pendingKindForRemovalError(rmErr error) string {
	if errors.Is(rmErr, errReplacementBackupQuarantineVanished) || errors.Is(rmErr, errBackupQuarantineRestoreFailed) {
		return models.RestorePendingKindRearmRefused
	}
	return models.RestorePendingKindClean
}

func rearmReplacementBackup(fs afero.Fs, dest, backup string, info os.FileInfo) error {
	if filepath.Clean(dest) == filepath.Clean(backup) {
		return nil
	}
	src, err := openRearmSource(fs, dest)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	osBackup := restoreOSPath(backup)
	return copyRearmSourceBytes(fs, src, osBackup, info)
}

// ReplacementSweeper reaps replacement backups under conservative ownership.
type ReplacementSweeper struct {
	fs              afero.Fs
	repo            database.BatchFileOperationRepositoryInterface
	pendingMu       sync.Mutex
	pendingRemovals map[string]string
}

// NewReplacementSweeper constructs a sweeper whose in-flight arbitration is durable and destination-specific via the `.dlbusy` marker.
func NewReplacementSweeper(fs afero.Fs, repo database.BatchFileOperationRepositoryInterface) *ReplacementSweeper {
	return &ReplacementSweeper{fs: fs, repo: repo, pendingRemovals: map[string]string{}}
}

// PruneOperationBackups removes replacement backups belonging to operation rows that are about to be pruned.
func (s *ReplacementSweeper) PruneOperationBackups(ctx context.Context, ops []models.BatchFileOperation) error {
	if len(ops) == 0 {
		return nil
	}
	if s == nil || s.fs == nil || s.repo == nil {
		return fmt.Errorf("prune operation backups: sweeper is not configured")
	}

	candidateIDs := make(map[uint]struct{}, len(ops))
	for _, op := range ops {
		if models.PrimaryUndoNeedsRetention(op) {
			return fmt.Errorf("operation %d has pending or malformed primary Undo recovery; retain history", op.ID)
		}
		candidateIDs[op.ID] = struct{}{}
	}
	var errs []error
	consumed := make(map[uint]map[string]struct{})
	markConsumed := func(opID uint, backup string) {
		if consumed[opID] == nil {
			consumed[opID] = make(map[string]struct{})
		}
		consumed[opID][backup] = struct{}{}
	}
pruneEntries:
	for _, op := range ops {
		gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
		if err != nil {
			errs = append(errs, fmt.Errorf("operation %d ledger parse: %w", op.ID, err))
			continue
		}
		for j := range gf.Replacements {
			entry := gf.Replacements[j]
			if strings.TrimSpace(entry.Backup) == "" || strings.TrimSpace(entry.Destination) == "" {
				errs = append(errs, fmt.Errorf("operation %d has an incomplete replacement entry", op.ID))
				continue
			}
			if !entry.Installed {
				errs = append(errs, fmt.Errorf("operation %d backup %s: install is unconfirmed", op.ID, entry.Backup))
				continue
			}
			if entry.PendingKind() == models.RestorePendingKindRearmRefused {
				errs = append(errs, fmt.Errorf("operation %d backup %s: ownership is rearm-refused", op.ID, entry.Backup))
				continue
			}
			if err := ctx.Err(); err != nil {
				errs = append(errs, err)
				break pruneEntries
			}

			busyRelease, busyToken, busyErr := acquireReplacementBusyExFn(s.fs, entry.Destination)
			if busyErr != nil {
				errs = append(errs, fmt.Errorf("claim destination %s: %w", entry.Destination, busyErr))
				continue
			}
			if busyRelease == nil || busyToken == "" {
				if busyRelease != nil {
					busyRelease()
				}
				errs = append(errs, fmt.Errorf("claim destination %s: busy-marker provenance unavailable", entry.Destination))
				continue
			}
			claim, untrack := recordSweepBusyClaim(ctx, s.fs, entry.Destination, busyToken, busyRelease)
			rawRelease := fsutil.SharedDestLocks().Acquire(entry.Destination)
			if !claim.bindDestLock(rawRelease) {
				rawRelease()
				untrack()
				claim.releaseAdmit()
				busyRelease()
				errs = append(errs, fmt.Errorf("claim destination %s was revoked before cleanup", entry.Destination))
				continue
			}
			wasConsumed, pruneErr := s.pruneOperationBackup(ctx, op.ID, entry, candidateIDs, claim)
			claim.releaseAdmit()
			claim.releaseDestLock()
			untrack()
			busyRelease()
			if wasConsumed {
				markConsumed(op.ID, entry.Backup)
			}
			if pruneErr != nil {
				errs = append(errs, fmt.Errorf("operation %d backup %s: %w", op.ID, entry.Backup, pruneErr))
			}
		}
	}
	retractCtx := ctx
	if retractCtx.Err() != nil {
		retractCtx = context.WithoutCancel(retractCtx)
	}
	if len(errs) == 0 {
		return s.retractConsumedEntries(retractCtx, consumed, candidateIDs)
	}
	if err := s.retractConsumedEntries(retractCtx, consumed, candidateIDs); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (s *ReplacementSweeper) retractConsumedEntries(parentCtx context.Context, consumed map[uint]map[string]struct{}, candidateIDs map[uint]struct{}) error {
	if len(consumed) == 0 || len(candidateIDs) == 0 {
		return nil
	}
	want := make(map[string]struct{})
	for _, backups := range consumed {
		for backup := range backups {
			want[sweepSlash(backup)] = struct{}{}
		}
	}
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(parentCtx, 5*time.Second)
	defer cancel()
	var errs []error
	for opID := range candidateIDs {
		release, lockErr := acquireJournalLockWithin(ctx, strconv.Itoa(int(opID)))
		if lockErr != nil {
			errs = append(errs, fmt.Errorf("retract consumed entries lock for operation %d: %w", opID, lockErr))
			continue
		}
		err := s.repo.UpdateJournalInTx(ctx, opID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
			gf, err := models.ParseGeneratedFiles(current.GeneratedFiles)
			if err != nil {
				return models.GeneratedFilesJSON{}, false, err
			}
			kept := gf.Replacements[:0]
			for _, entry := range gf.Replacements {
				if _, remove := want[sweepSlash(entry.Backup)]; !remove {
					kept = append(kept, entry)
				}
			}
			if len(kept) == len(gf.Replacements) {
				return gf, false, nil
			}
			gf.Replacements = kept
			return gf, true, nil
		})
		release()
		if errors.Is(err, database.ErrNotFound) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("retract consumed entries for operation %d: %w", opID, err))
		}
	}
	return errors.Join(errs...)
}

func acquireJournalLockWithin(ctx context.Context, key string) (func(), error) {
	result := make(chan func(), 1)
	go func() { result <- fsutil.SharedJournalLocks().Acquire(key) }()
	select {
	case release := <-result:
		return release, nil
	case <-ctx.Done():
		go func() { (<-result)() }()
		return nil, ctx.Err()
	}
}

func (s *ReplacementSweeper) pruneOperationBackup(ctx context.Context, opID uint, entry models.ReplacementEntry, candidateIDs map[uint]struct{}, claim *sweepBusyMarkerClaim) (bool, error) {
	defer func() {
		if claim != nil {
			claim.releaseAdmit()
		}
	}()
	rows, err := s.findReplacementBackupCandidates(ctx, entry.Backup)
	if err != nil {
		return false, fmt.Errorf("read live ledger: %w", err)
	}
	want := sweepSlash(entry.Backup)
	for i := range rows {
		if _, candidate := candidateIDs[rows[i].ID]; candidate {
			continue
		}
		gf, parseErr := models.ParseGeneratedFiles(rows[i].GeneratedFiles)
		if parseErr != nil {
			return false, fmt.Errorf("cannot prove backup %s is unreferenced by operation %d: %w", entry.Backup, rows[i].ID, parseErr)
		}
		for _, live := range gf.Replacements {
			if sweepSlash(live.Backup) == want {
				return false, nil
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return false, err
	}
	if claim != nil && claim.abandonIfRevoked("prune backup quarantine", entry.Backup, entry.Destination) {
		return false, fsutil.ErrReplacementBusy
	}
	if err := s.markPruneCleanupPending(ctx, opID, entry); err != nil {
		return false, err
	}
	phase := "organized-job prune"
	if discard, _ := ctx.Value(successCleanupContextKey{}).(bool); discard {
		phase = "successful operation cleanup"
	}
	hold, err := quarantineReplacementBackupForPrune(s.fs, entry.Backup, phase, &entry, nil)
	if err != nil {
		if hold != nil && hold.Moved() {
			return false, errors.Join(err, s.persistPruneQuarantine(opID, entry, hold.QuarantinePath()))
		}
		return false, err
	}
	if hold == nil || hold.Unlinked() {
		return false, fmt.Errorf("backup %s is absent during prune", entry.Backup)
	}
	if err := ctx.Err(); err != nil {
		return false, s.joinPruneRestoreFailure(opID, entry, hold, err)
	}
	if claim != nil && claim.abandonIfRevoked("prune backup unlink", entry.Backup, entry.Destination) {
		return false, errors.Join(fsutil.ErrReplacementBusy, s.persistPruneQuarantine(opID, entry, hold.QuarantinePath()))
	}
	if err := hold.RemoveVerified(); err != nil {
		if hold.Moved() {
			return false, errors.Join(err, s.persistPruneQuarantine(opID, entry, hold.QuarantinePath()))
		}
		return false, err
	}
	return true, nil
}

func (s *ReplacementSweeper) joinPruneRestoreFailure(opID uint, entry models.ReplacementEntry, hold *replacementBackupQuarantine, cause error) error {
	if restoreErr := hold.Restore(); restoreErr != nil {
		return errors.Join(cause, restoreErr, s.persistPruneQuarantine(opID, entry, hold.QuarantinePath()))
	}
	return cause
}

func (s *ReplacementSweeper) markPruneCleanupPending(parent context.Context, opID uint, entry models.ReplacementEntry) error {
	if discard, _ := parent.Value(successCleanupContextKey{}).(bool); discard {
		return s.markSuccessfulCleanupPending(parent, opID, entry)
	}
	ctx, cancel := context.WithTimeout(database.WithPruneMaintenance(context.Background()), 30*time.Second)
	defer cancel()
	current, err := s.repo.FindByID(ctx, opID)
	if err != nil {
		return err
	}
	if current == nil {
		return fmt.Errorf("operation %d missing during prune admission", opID)
	}
	ledger, err := models.ParseGeneratedFiles(current.GeneratedFiles)
	if err != nil {
		return err
	}
	if ledger.SuccessfulUndoDisabled() {
		return s.markSuccessfulCleanupPending(ctx, opID, entry)
	}
	if err := admitOperationUndo(ctx, s.repo, &models.BatchFileOperation{ID: opID}); err != nil {
		return err
	}
	return markReplacementEntryRestorePendingKind(ctx, s.repo, opID, sweepSlash(entry.Backup), models.RestorePendingKindPrune)
}

func (s *ReplacementSweeper) persistPruneQuarantine(opID uint, original models.ReplacementEntry, quarantine string) error {
	release := fsutil.SharedJournalLocks().Acquire(strconv.Itoa(int(opID)))
	defer release()
	return s.persistPruneQuarantineLocked(opID, original, quarantine)
}

func (s *ReplacementSweeper) persistPruneQuarantineLocked(opID uint, original models.ReplacementEntry, quarantine string) error {
	ctx, cancel := context.WithTimeout(database.WithPruneMaintenance(context.Background()), 30*time.Second)
	defer cancel()
	err := s.repo.UpdateJournalInTx(ctx, opID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		gf, err := models.ParseGeneratedFiles(current.GeneratedFiles)
		if err != nil {
			return models.GeneratedFilesJSON{}, false, err
		}
		for i := range gf.Replacements {
			if sweepSlash(gf.Replacements[i].Backup) != sweepSlash(original.Backup) || sweepSlash(gf.Replacements[i].Destination) != sweepSlash(original.Destination) {
				continue
			}
			gf.Replacements[i].Backup = quarantine
			gf.Replacements[i].SetRestorePending(models.RestorePendingKindPrune)
			return gf, true, nil
		}
		return gf, false, nil
	})
	return err
}

func (s *ReplacementSweeper) rememberPendingRemoval(backupKey string) {
	s.rememberPendingRemovalKind(backupKey, models.RestorePendingKindClean)
}

func (s *ReplacementSweeper) rememberPendingRemovalKind(backupKey, kind string) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if s.pendingRemovals == nil {
		s.pendingRemovals = map[string]string{}
	}
	if s.pendingRemovals[backupKey] == models.RestorePendingKindRearmRefused {
		return
	}
	s.pendingRemovals[backupKey] = kind
}

func (s *ReplacementSweeper) hasPendingRemoval(backupKey string) bool {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	_, ok := s.pendingRemovals[backupKey]
	return ok
}

func (s *ReplacementSweeper) pendingRemovalKind(backupKey string) (string, bool) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	kind, ok := s.pendingRemovals[backupKey]
	return kind, ok
}

func (s *ReplacementSweeper) forgetPendingRemoval(backupKey string) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if s.pendingRemovals != nil {
		delete(s.pendingRemovals, backupKey)
	}
}

func (s *ReplacementSweeper) persistRestorePendingMarkerKind(ctx context.Context, rowID uint, backupSlash, kind string) error {
	return s.repo.UpdateJournalInTx(ctx, rowID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		gf, err := models.ParseGeneratedFiles(current.GeneratedFiles)
		if err != nil {
			return models.GeneratedFilesJSON{}, false, err
		}
		if !markReplacementRestorePendingKind(&gf, backupSlash, kind) {
			return gf, false, nil
		}
		return gf, true, nil
	})
}

type replacementLedgerIndex struct {
	journaled               map[string]*models.BatchFileOperation
	journaledDest           map[string]string
	dirs                    map[string]bool
	refusedPendings         []rearmRefusedLedgerEntry
	prunePendings           []prunePendingLedgerEntry
	pruneQuarantineFailures map[string]bool
}

type rearmRefusedLedgerEntry struct {
	rowID       uint
	backup      string
	dest        string
	backupSlash string
}

type prunePendingLedgerEntry struct {
	rowID         uint
	backup        string
	journalBackup string
	dest          string
	backupSlash   string
}

func (s *ReplacementSweeper) index(ctx context.Context) (*replacementLedgerIndex, error) {
	rows, err := s.repo.FindOperationsWithReplacements(ctx)
	if err != nil {
		return nil, err
	}
	ledgerRows, lerr := s.repo.FindOperationsWithLedger(ctx)
	if lerr != nil {
		return nil, lerr
	}
	rows = append(rows, ledgerRows...)
	idx := &replacementLedgerIndex{
		journaled:               map[string]*models.BatchFileOperation{},
		journaledDest:           map[string]string{},
		dirs:                    map[string]bool{},
		pruneQuarantineFailures: make(map[string]bool),
	}
	seenRefusedPendings := map[string]bool{}
	for i := range rows {
		row := &rows[i]
		gf, perr := models.ParseGeneratedFiles(row.GeneratedFiles)
		if perr != nil {
			continue
		}
		for _, rep := range gf.Replacements {
			backupSlash := sweepSlash(rep.Backup)
			idx.journaled[backupSlash] = row
			idx.journaledDest[backupSlash] = rep.Destination
			if rep.RestorePending && rep.PendingKind() == models.RestorePendingKindPrune {
				idx.prunePendings = append(idx.prunePendings, prunePendingLedgerEntry{
					rowID: row.ID, backup: rep.Backup, journalBackup: rep.Backup, dest: rep.Destination, backupSlash: backupSlash,
				})
			}
			idx.dirs[filepath.ToSlash(filepath.Clean(filepath.Dir(rep.Destination)))] = true
			if rep.RestorePending && rep.PendingKind() == models.RestorePendingKindRearmRefused {
				key := strconv.Itoa(int(row.ID)) + "\x00" + sweepSlash(rep.Backup)
				if seenRefusedPendings[key] {
					continue
				}
				seenRefusedPendings[key] = true
				idx.refusedPendings = append(idx.refusedPendings, rearmRefusedLedgerEntry{
					rowID:       row.ID,
					backup:      rep.Backup,
					dest:        rep.Destination,
					backupSlash: sweepSlash(rep.Backup),
				})
			}
		}
		for _, delPath := range gf.Delete {
			idx.dirs[filepath.ToSlash(filepath.Clean(filepath.Dir(delPath)))] = true
		}
		for _, root := range gf.Roots {
			idx.dirs[filepath.ToSlash(filepath.Clean(root))] = true
		}
	}
	return idx, nil
}

func (s *ReplacementSweeper) consumePrunePending(ctx context.Context, idx *replacementLedgerIndex, entry prunePendingLedgerEntry) int {
	busyRelease, busyToken, busyErr := acquireReplacementBusyExFn(s.fs, entry.dest)
	if errors.Is(busyErr, fsutil.ErrReplacementBusy) {
		return 0
	}
	if busyErr != nil || busyToken == "" {
		if busyErr == nil {
			busyRelease()
		}
		return 0
	}
	defer busyRelease()
	claim, untrack := recordSweepBusyClaim(ctx, s.fs, entry.dest, busyToken, busyRelease)
	defer untrack()
	defer claim.releaseAdmit()
	rawDestRelease := fsutil.SharedDestLocks().Acquire(entry.dest)
	if !claim.bindDestLock(rawDestRelease) {
		rawDestRelease()
		claim.abandonIfRevoked("destination lock acquisition", entry.backup, entry.dest)
		return 0
	}
	defer claim.releaseDestLock()
	if s.retryPendingRemovalClaimed(database.WithPruneMaintenance(ctx), entry.rowID, entry.backup, entry.dest, entry.backupSlash, claim) {
		delete(idx.journaled, entry.backupSlash)
		return 1
	}
	return 0
}

func (s *ReplacementSweeper) sweepPruneQuarantine(ctx context.Context, idx *replacementLedgerIndex, dirSlash string, e os.FileInfo) int {
	quarantine := filepath.FromSlash(dirSlash + "/" + e.Name())
	original := originalReplacementBackupFromQuarantine(quarantine)
	journalBackup := original
	owner, ok := idx.journaled[sweepSlash(journalBackup)]
	if !ok {
		journalBackup = quarantine
		owner, ok = idx.journaled[sweepSlash(journalBackup)]
	}
	if !ok || journalEntryPendingKind(owner, sweepSlash(journalBackup)) != models.RestorePendingKindPrune {
		return 0
	}
	backupSlash := sweepSlash(journalBackup)
	healed := s.consumePrunePending(ctx, idx, prunePendingLedgerEntry{
		rowID: owner.ID, backup: quarantine, journalBackup: journalBackup,
		dest: journalEntryDestination(owner, backupSlash), backupSlash: backupSlash,
	})
	if healed == 0 {
		idx.pruneQuarantineFailures[backupSlash] = true
	}
	return healed
}

func journalEntryDestination(row *models.BatchFileOperation, backupSlash string) string {
	rep, ok := findJournalEntry(row, backupSlash)
	if !ok {
		return ""
	}
	return rep.Destination
}

// Sweep runs a full startup sweep over journaled destination directories and retries ledger-enumerated rearm-refused pending entries journal-only.
func (s *ReplacementSweeper) Sweep(ctx context.Context) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := s.cleanupSuccessfulOperations(ctx); err != nil {
		logging.Warnf("successful-operation backup cleanup pending: %v", err)
	}
	idx, err := s.index(ctx)
	if err != nil {
		return 0, fmt.Errorf("replacement sweep: row scan failed: %w", err)
	}
	healed := 0
	for _, entry := range idx.refusedPendings {
		if err := ctx.Err(); err != nil {
			return healed, err
		}
		healed += s.consumeRearmRefusedPending(ctx, idx, entry)
	}
	for dir := range idx.dirs {
		if err := ctx.Err(); err != nil {
			return healed, err
		}
		entries, rdErr := afero.ReadDir(s.fs, filepath.FromSlash(dir))
		if rdErr != nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			return healed, err
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			switch {
			case IsReplacementBackupName(e.Name()):
				healed += s.sweepOne(ctx, idx, dir, e)
			case isReplacementBackupQuarantineName(e.Name()):
				healed += s.sweepPruneQuarantine(ctx, idx, dir, e)
			}
		}
	}
	for _, entry := range idx.prunePendings {
		if _, ok := idx.journaled[entry.backupSlash]; !ok {
			continue
		}
		if idx.pruneQuarantineFailures[entry.backupSlash] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return healed, err
		}
		healed += s.consumePrunePending(ctx, idx, entry)
	}
	return healed, nil
}

// SweepDirs scans only dirs for backup markers while still consulting the full journal index, preventing unrelated hung roots from blocking targeted CLI reverts.
func (s *ReplacementSweeper) SweepDirs(ctx context.Context, dirs []string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	idx, err := s.index(ctx)
	if err != nil {
		return 0, fmt.Errorf("replacement sweep: row scan failed: %w", err)
	}
	healed := 0
	seen := map[string]bool{}
	for _, dir := range dirs {
		if err := ctx.Err(); err != nil {
			return healed, err
		}
		cleaned := filepath.ToSlash(filepath.Clean(dir))
		if seen[cleaned] {
			continue
		}
		seen[cleaned] = true
		entries, rdErr := afero.ReadDir(s.fs, filepath.FromSlash(cleaned))
		if rdErr != nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			return healed, err
		}
		for _, e := range entries {
			if e.IsDir() || !IsReplacementBackupName(e.Name()) {
				continue
			}
			healed += s.sweepOne(ctx, idx, cleaned, e)
		}
	}
	return healed, nil
}

// SweepDestinations sweeps the requested destinations grouped by probe-aware directory key so shared folders are scanned once and case-folded spellings collapse into one scan.
func (s *ReplacementSweeper) SweepDestinations(ctx context.Context, destinations []string) (int, error) {
	idx, err := s.index(ctx)
	if err != nil {
		return 0, fmt.Errorf("replacement sweep: row scan failed: %w", err)
	}
	type destGroup struct {
		enumDir  string
		destKeys []string
	}
	groups := map[string]*destGroup{}
	var order []string
	for _, dest := range destinations {
		dir := filepath.ToSlash(filepath.Clean(filepath.Dir(dest)))
		groupKey := sweepSlash(dir)
		g, ok := groups[groupKey]
		if !ok {
			g = &destGroup{enumDir: dir}
			groups[groupKey] = g
			order = append(order, groupKey)
		}
		g.destKeys = append(g.destKeys, sweepSlash(dest))
	}
	healed := 0
	for _, groupKey := range order {
		if err := ctx.Err(); err != nil {
			return healed, err
		}
		g := groups[groupKey]
		entries, rdErr := afero.ReadDir(s.fs, filepath.FromSlash(g.enumDir))
		if rdErr != nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			return healed, err
		}
		for _, e := range entries {
			if e.IsDir() || !IsReplacementBackupName(e.Name()) {
				continue
			}
			backupKey := sweepSlash(filepath.FromSlash(g.enumDir + "/" + e.Name()))
			candidateDest := sweepSlash(resolveBackupDestination(idx, g.enumDir, e.Name(), backupKey))
			matched := false
			for _, destKey := range g.destKeys {
				if candidateDest == destKey {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
			healed += s.sweepOne(ctx, idx, g.enumDir, e)
		}
	}
	return healed, nil
}

func (s *ReplacementSweeper) sweepOne(ctx context.Context, idx *replacementLedgerIndex, dirSlash string, e os.FileInfo) int {
	if err := ctx.Err(); err != nil {
		return 0
	}
	backup := filepath.FromSlash(dirSlash + "/" + e.Name())
	backupKey := sweepSlash(backup)

	dest := resolveBackupDestination(idx, dirSlash, e.Name(), backupKey)

	busyRelease, busyToken, busyErr := acquireReplacementBusyExFn(s.fs, dest)
	if errors.Is(busyErr, fsutil.ErrReplacementBusy) {
		return 0
	}
	if busyErr != nil {
		logging.Warnf("replacement sweep %s: busy-marker arbitration failed (%v) — kept", backup, busyErr)
		return 0
	}
	if busyToken == "" {
		busyRelease()
		logging.Warnf("replacement sweep %s: busy-marker token provenance unavailable — kept", backup)
		return 0
	}
	defer busyRelease()
	claim, untrackSweepClaim := recordSweepBusyClaim(ctx, s.fs, dest, busyToken, busyRelease)
	defer untrackSweepClaim()
	defer claim.releaseAdmit()

	rawDestRelease := fsutil.SharedDestLocks().Acquire(dest)
	if !claim.bindDestLock(rawDestRelease) {
		rawDestRelease()
		claim.abandonIfRevoked("destination lock acquisition", backup, dest)
		return 0
	}
	defer claim.releaseDestLock()

	if owner, ok := idx.journaled[backupKey]; ok {
		if s.restoreAndConsume(ctx, owner, backup, dest, backupKey, claim) {
			delete(idx.journaled, backupKey)
			delete(idx.journaledDest, backupKey)
			return 1
		}
		return 0
	}

	fresh, fErr := s.repo.FindOperationsByDestination(ctx, dest)
	if fErr != nil {
		return 0
	}
	for i := range fresh {
		gf, pErr := models.ParseGeneratedFiles(fresh[i].GeneratedFiles)
		if pErr != nil {
			continue
		}
		for _, rep := range gf.Replacements {
			if sweepSlash(rep.Backup) == backupKey {
				return 0
			}
		}
	}
	_, lstatErr := lstatRestoreSource(s.fs, dest)
	if errors.Is(lstatErr, afero.ErrFileNotFound) {
		if claim.abandonIfRevoked("orphan destination publish", backup, dest) {
			return 0
		}
		if rnErr := copyRestoreBytesNoReplace(s.fs, backup, dest); rnErr != nil {
			logging.Warnf("replacement sweep restore %s→%s: %v", backup, dest, rnErr)
			return 0
		}
		warnRetainedUnjournaledBackup(backup)
		return 1
	}
	if lstatErr != nil {
		logging.Warnf("replacement sweep %s: destination indeterminate (%v) — kept", backup, lstatErr)
		return 0
	}
	warnRetainedUnjournaledBackup(backup)
	return 0
}

func (s *ReplacementSweeper) restoreAndConsume(ctx context.Context, row *models.BatchFileOperation, backup, dest, backupSlash string, claim *sweepBusyMarkerClaim) bool {
	if claim == nil {
		release := fsutil.SharedDestLocks().Acquire(dest)
		defer release()
	}
	defer claim.releaseAdmit()
	if journalPublicationPending(row) {
		return false
	}

	if _, lstatErr := lstatRestoreSource(s.fs, dest); lstatErr == nil {
		if !s.hasPendingRemoval(backupSlash) && !journalEntryRestorePending(row, backupSlash) {
			return false
		}
		if !s.hasPendingRemoval(backupSlash) {
			freshOwner, ferErr := s.repo.FindByID(ctx, row.ID)
			switch {
			case ferErr != nil || freshOwner == nil:
				logging.Warnf("replacement sweep %s: owner row unreadable before cleanup authorization (%v) — kept", backup, ferErr)
				return false
			case journalPublicationPending(freshOwner):
				return false
			case !journalEntryRestorePending(freshOwner, backupSlash):
				warnRetainedUnjournaledBackup(backup)
				return false
			}
		}
		retryCtx := ctx
		if journalEntryPendingKind(row, backupSlash) == models.RestorePendingKindPrune {
			retryCtx = database.WithPruneMaintenance(ctx)
		}
		return s.retryPendingRemovalClaimed(retryCtx, row.ID, backup, dest, backupSlash, claim)
	} else if !errors.Is(lstatErr, afero.ErrFileNotFound) {
		logging.Warnf("replacement sweep %s: destination indeterminate (%v) — kept", backup, lstatErr)
		return false
	}

	freshRow, frErr := s.repo.FindByID(ctx, row.ID)
	if frErr != nil || freshRow == nil {
		logging.Warnf("replacement sweep %s: owner row unreadable (%v) — kept", backup, frErr)
		return false
	}
	if journalPublicationPending(freshRow) || freshRow.RevertStatus == models.RevertStatusReverted {
		return false
	}
	if err := admitOperationUndo(ctx, s.repo, freshRow); err != nil {
		logging.Warnf("replacement sweep %s: recovery admission refused (%v) — kept", backup, err)
		return false
	}
	if freshRow.RevertStatus == models.RevertStatusReverted || freshRow.RevertStatus == models.RevertStatusNoOp {
		return false
	}
	if journalEntryInstalled(freshRow, backupSlash) {
		logging.Infof("replacement sweep %s: destination missing but install was confirmed — backup retained, no auto-restore", backup)
		return false
	}
	if journalEntryPendingKind(freshRow, backupSlash) == models.RestorePendingKindRearmRefused {
		logging.Warnf("replacement sweep %s: destination missing but the journal entry is rearm-refused restore-pending — restored bytes are gone and the backup name is unowned; entry and name retained untouched", backup)
		return false
	}
	backupInfoBeforeCopy, _ := lstatRestoreSource(s.fs, backup)
	if claim.abandonIfRevoked("destination publish", backup, dest) {
		return false
	}
	restoredID, rnErr := copyRestoreBytesNoReplaceIdentityFacts(s.fs, backup, dest, journaledEntryFacts(freshRow, backupSlash))
	if rnErr != nil {
		logging.Warnf("replacement sweep restore %s→%s: %v", backup, dest, rnErr)
		return false
	}
	if !restoredDestStillOurs(s.fs, dest, restoredID) {
		logging.Warnf("replacement sweep %s: restored destination %s no longer names the published restore object (foreign swap or deletion in the restore window) — backup retained, journal entry left armed, destination untouched", backup, dest)
		return false
	}

	undoRestore := func() {
		if !restoredDestStillOurs(s.fs, dest, restoredID) {
			logging.Warnf("replacement sweep %s: restore undo REFUSED — restored destination %s no longer names the published restore object (foreign swap or deletion in the undo window); destination and backup retained, journal entry left live", backup, dest)
			return
		}
		if rmErr := removeRestoredDestQuarantined(s.fs, dest, "replacement sweep", restoredID); rmErr != nil {
			logging.Warnf("replacement sweep %s: restore undo failed: %v", backup, rmErr)
		}
	}
	if claim.abandonIfRevoked("backup removal and journal consumption", backup, dest) {
		return false
	}
	jrel := fsutil.SharedJournalLocks().Acquire(strconv.Itoa(int(row.ID)))
	defer jrel()

	entryPresent := false
	pErr := s.repo.UpdateJournalInTx(ctx, row.ID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		gf, err := models.ParseGeneratedFiles(current.GeneratedFiles)
		if err != nil {
			return models.GeneratedFilesJSON{}, false, err
		}
		for _, rep := range gf.Replacements {
			if sweepSlash(rep.Backup) == backupSlash {
				entryPresent = true
				break
			}
		}
		return gf, false, nil
	})
	if pErr != nil {
		if claim.abandonIfRevoked("journal-read failure compensation (restore undo)", backup, dest) {
			return false
		}
		undoRestore()
		return false
	}
	if !entryPresent {
		if claim.abandonIfRevoked("consumed-entry backup quarantine removal", backup, dest) {
			return false
		}
		hold, rmErr := quarantineReplacementBackupForRemoval(s.fs, backup, "replacement sweep", nil, backupInfoBeforeCopy)
		if rmErr == nil && !restoredDestStillOurs(s.fs, dest, restoredID) {
			if rerr := hold.Restore(); rerr != nil {
				logging.Warnf("replacement sweep %s: restored destination %s diverged after the backup was quarantined AND the verified move-back failed (%v) — the unowned backup name keeps its occupant, verified bytes recoverable at the quarantine name %s; nothing consumed, nothing removed", backup, dest, rerr, hold.QuarantinePath())
				return false
			}
			logging.Warnf("replacement sweep %s: restored destination %s diverged after the backup was quarantined (foreign swap or deletion inside the check-to-delete window) — backup restored to its journaled name, destination untouched", backup, dest)
			return false
		}
		if rmErr == nil {
			rmErr = hold.RemoveVerified()
		}
		if rmErr != nil {
			return false
		}
		s.forgetPendingRemoval(backupSlash)
		return true
	}

	backupInfo, _ := lstatRestoreSource(s.fs, backup)
	if claim.abandonIfRevoked("armed-entry backup quarantine removal", backup, dest) {
		return false
	}
	hold, rmErr := quarantineReplacementBackupForRemoval(s.fs, backup, "replacement sweep", journaledEntryFacts(row, backupSlash), backupInfoBeforeCopy)
	if rmErr == nil && !restoredDestStillOurs(s.fs, dest, restoredID) {
		if rerr := hold.Restore(); rerr != nil {
			if claim.abandonIfRevoked("divergence recovery restore-pending persist", backup, dest) {
				return false
			}
			s.rememberPendingRemovalKind(backupSlash, models.RestorePendingKindRearmRefused)
			if markErr := s.persistRestorePendingMarkerKind(ctx, row.ID, backupSlash, models.RestorePendingKindRearmRefused); markErr != nil {
				logging.Warnf("replacement sweep %s: restored destination %s diverged after the backup was quarantined, the verified move-back failed (%v), AND the rearm-refused marker could not be persisted (%v) — entry left armed, foreign name untouched, verified bytes recoverable at %s", backup, dest, rerr, markErr, hold.QuarantinePath())
			} else {
				logging.Warnf("replacement sweep %s: restored destination %s diverged after the backup was quarantined and the verified move-back failed (%v) — entry marked restore-pending (rearm-refused), foreign name untouched, verified bytes recoverable at %s", backup, dest, rerr, hold.QuarantinePath())
			}
			return false
		}
		logging.Warnf("replacement sweep %s: restored destination %s diverged after the backup was quarantined (foreign swap or deletion inside the check-to-delete window) — backup restored to its journaled name, journal entry left armed, destination untouched", backup, dest)
		return false
	}
	if rmErr == nil {
		rmErr = hold.RemoveVerified()
	}
	if rmErr != nil {
		if claim.abandonIfRevoked("removal-failure pending persist", backup, dest) {
			return false
		}
		persistKind := pendingKindForRemovalError(rmErr)
		s.rememberPendingRemovalKind(backupSlash, persistKind)
		markErr := s.persistRestorePendingMarkerKind(ctx, row.ID, backupSlash, persistKind)
		if markErr != nil {
			absoluteBackup, _ := filepath.Abs(backup)
			logging.Warnf("replacement sweep failed to retain cleanup marker for backup %s: %v", absoluteBackup, markErr)
			s.forgetPendingRemoval(backupSlash)
			undoRestore()
		}
		return false
	}

	if claim.abandonIfRevoked("journal consumption", backup, dest) {
		s.rememberPendingRemovalKind(backupSlash, models.RestorePendingKindRearmRefused)
		if markErr := s.persistRestorePendingMarkerKind(ctx, row.ID, backupSlash, models.RestorePendingKindRearmRefused); markErr != nil {
			logging.Warnf("replacement sweep %s: claim reclaimed after the backup removal — the consumption was skipped AND the rearm-refused restore-pending restage could not be persisted (%v) — restored destination retained, absent backup name untouched", backup, markErr)
		}
		return false
	}
	uErr := s.repo.UpdateJournalInTx(ctx, row.ID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		return consumeSweepJournalEntry(current, backupSlash)
	})
	if uErr != nil {
		if claim.abandonIfRevoked("consumption failure compensation (re-arm)", backup, dest) {
			s.rememberPendingRemovalKind(backupSlash, models.RestorePendingKindRearmRefused)
			if markErr := s.persistRestorePendingMarkerKind(ctx, row.ID, backupSlash, models.RestorePendingKindRearmRefused); markErr != nil {
				logging.Warnf("replacement sweep %s: consumption failed (%v) under a reclaimed claim AND the rearm-refused restore-pending restage could not be persisted (%v) — restored destination retained, no re-arm attempted, absent backup name untouched", backup, uErr, markErr)
			}
			return false
		}
		if rearmErr := rearmReplacementBackup(s.fs, dest, backup, backupInfo); rearmErr != nil {
			persistKind := rearmPendingKind(rearmErr)
			s.rememberPendingRemovalKind(backupSlash, persistKind)
			if markErr := s.persistRestorePendingMarkerKind(ctx, row.ID, backupSlash, persistKind); markErr != nil {
				logging.Warnf("replacement sweep %s: consumption failed (%v), re-arm failed (%v), and restore-pending persistence failed (%v) — restored destination retained, backup path untouched (pending kind %s)", backup, uErr, rearmErr, markErr, persistKind)
			} else {
				logging.Warnf("replacement sweep %s: consumption failed (%v) and re-arm failed (%v) — restored destination retained, cleanup marked restore-pending (%s)", backup, uErr, rearmErr, persistKind)
			}
			return false
		}
		if !restoredDestStillOurs(s.fs, dest, restoredID) {
			logging.Warnf("replacement sweep %s: consumption failed (%v) and restore undo REFUSED — restored destination %s no longer names the published restore object (foreign swap or deletion in the re-arm→undo window); destination and re-armed backup retained, journal entry left live", backup, uErr, dest)
			return false
		}
		if claim.abandonIfRevoked("consumption failure compensation (restore undo)", backup, dest) {
			return false
		}
		if rmErr := removeRestoredDestQuarantined(s.fs, dest, "replacement sweep", restoredID); rmErr != nil {
			logging.Warnf("replacement sweep %s: consumption failed AND restore-undo failed (%v after %v)", backup, rmErr, uErr)
		} else {
			logging.Warnf("replacement sweep %s: consumption failed (%v) — restore undone, will retry", backup, uErr)
		}
		return false
	}
	s.forgetPendingRemoval(backupSlash)
	return true
}

func consumeSweepJournalEntry(current *models.BatchFileOperation, backupSlash string) (models.GeneratedFilesJSON, bool, error) {
	gf, err := models.ParseGeneratedFiles(current.GeneratedFiles)
	if err != nil {
		return models.GeneratedFilesJSON{}, false, err
	}
	kept := gf.Replacements[:0]
	for _, rep := range gf.Replacements {
		if sweepSlash(rep.Backup) != backupSlash {
			kept = append(kept, rep)
		}
	}
	gf.Replacements = kept
	return gf, true, nil
}

//nolint:unused // test-facing entry; production pending legs call retryPendingRemovalClaimed.
func (s *ReplacementSweeper) retryPendingRemoval(ctx context.Context, rowID uint, backup, dest, backupSlash string) bool {
	return s.retryPendingRemovalClaimed(ctx, rowID, backup, dest, backupSlash, nil)
}

func (s *ReplacementSweeper) retryPendingRemovalClaimed(ctx context.Context, rowID uint, backup, dest, backupSlash string, claim *sweepBusyMarkerClaim) bool {
	jrel := fsutil.SharedJournalLocks().Acquire(strconv.Itoa(int(rowID)))
	defer jrel()
	defer claim.releaseAdmit()
	var rowReverted, targetFound, authorized bool
	var durableKind string
	var fnErr error
	var durableEntry models.ReplacementEntry
	err := s.repo.UpdateJournalInTx(ctx, rowID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		if current.RevertStatus == models.RevertStatusReverted {
			rowReverted = true
			return models.GeneratedFilesJSON{}, false, nil
		}
		gf, err := models.ParseGeneratedFiles(current.GeneratedFiles)
		if err != nil {
			fnErr = err
			return models.GeneratedFilesJSON{}, false, err
		}
		if gf.PublicationPending {
			return models.GeneratedFilesJSON{}, false, fmt.Errorf("publication reconciliation is pending")
		}
		for i := range gf.Replacements {
			if sweepSlash(gf.Replacements[i].Backup) == backupSlash {
				targetFound = true
				authorized = gf.Replacements[i].RestorePending || s.hasPendingRemoval(backupSlash)
				durableKind = gf.Replacements[i].PendingKind()
				durableEntry = gf.Replacements[i]
				break
			}
		}
		if gf.SuccessfulUndoDisabled() {
			if durableKind != models.RestorePendingKindPrune || !successfulCleanupProof(durableEntry) {
				return gf, false, fmt.Errorf("successful cleanup ownership proof unavailable")
			}
			return gf, false, nil
		}
		persist := !gf.UndoStarted
		gf.UndoStarted = true
		return gf, persist, nil
	})
	if err != nil {
		if fnErr != nil {
			logging.Warnf("replacement sweep %s: cleanup journal unreadable (%v) — kept", backup, err)
		} else {
			logging.Warnf("replacement sweep %s: owner row unreadable during cleanup (%v) — kept", backup, err)
		}
		return false
	}
	if rowReverted {
		return false
	}
	if !targetFound {
		if kind, ok := s.pendingRemovalKind(backupSlash); ok && kind == models.RestorePendingKindRearmRefused {
			s.forgetPendingRemoval(backupSlash)
			return true
		}
		if claim.abandonIfRevoked("unowned pending-entry backup cleanup", backup, dest) {
			return false
		}
		hold, rmErr := quarantineReplacementBackupForRemoval(s.fs, backup, "replacement sweep", nil, nil)
		if rmErr == nil {
			if _, derr := lstatRestoreSource(s.fs, dest); derr != nil {
				if rerr := hold.Restore(); rerr != nil {
					logging.Warnf("replacement sweep %s: pending cleanup kept — destination %s not present after the backup was quarantined (%v) AND the verified move-back failed (%v); the unowned backup name keeps its occupant, verified bytes recoverable at the quarantine name %s", backup, dest, derr, rerr, hold.QuarantinePath())
					return false
				}
				logging.Warnf("replacement sweep %s: pending cleanup kept — destination %s not present after the backup was quarantined (%v); backup restored to its journaled name", backup, dest, derr)
				return false
			}
			rmErr = hold.RemoveVerified()
		}
		if rmErr != nil {
			return false
		}
		s.forgetPendingRemoval(backupSlash)
		return true
	}
	if !authorized {
		return false
	}
	if claim.abandonIfRevoked("pending-entry cleanup and journal consumption", backup, dest) {
		return false
	}

	effectiveKind := durableKind
	if fallbackKind, ok := s.pendingRemovalKind(backupSlash); ok && (fallbackKind == models.RestorePendingKindRearmRefused || fallbackKind == models.RestorePendingKindPrune) {
		effectiveKind = fallbackKind
	}
	if effectiveKind == models.RestorePendingKindPrune {
		if _, backupErr := lstatRestoreSource(s.fs, backup); errors.Is(backupErr, afero.ErrFileNotFound) {
			if claim.abandonIfRevoked("prune pending journal consumption", backup, dest) {
				return false
			}
			consumeCtx := database.WithPruneMaintenance(ctx)
			uErr := s.repo.UpdateJournalInTx(consumeCtx, rowID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
				return consumeSweepJournalEntry(current, backupSlash)
			})
			if uErr == nil {
				s.forgetPendingRemoval(backupSlash)
				return true
			}
			s.rememberPendingRemovalKind(backupSlash, models.RestorePendingKindPrune)
			logging.Warnf("replacement sweep %s: prune-pending journal consumption failed after the backup was already absent: %v", backup, uErr)
			return false
		} else if backupErr != nil {
			return false
		}
	}

	if effectiveKind == models.RestorePendingKindRearmRefused {
		uErr := s.repo.UpdateJournalInTx(ctx, rowID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
			return consumeSweepJournalEntry(current, backupSlash)
		})
		if uErr != nil {
			if claim.abandonIfRevoked("rearm-refused pending re-persist", backup, dest) {
				return false
			}
			s.rememberPendingRemovalKind(backupSlash, models.RestorePendingKindRearmRefused)
			if markErr := s.persistRestorePendingMarkerKind(ctx, rowID, backupSlash, models.RestorePendingKindRearmRefused); markErr != nil {
				logging.Warnf("replacement sweep %s: rearm-refused pending consumption failed (%v) and restore-pending persistence failed (%v) — restored destination retained, unowned backup name untouched", backup, uErr, markErr)
			} else {
				logging.Warnf("replacement sweep %s: rearm-refused pending consumption failed: %v — restored destination retained, unowned backup name untouched", backup, uErr)
			}
			return false
		}
		s.forgetPendingRemoval(backupSlash)
		return true
	}

	backupInfo, _ := lstatRestoreSource(s.fs, backup)
	if claim.abandonIfRevoked("clean pending backup quarantine removal", backup, dest) {
		return false
	}
	var hold *replacementBackupQuarantine
	var rmErr error
	if effectiveKind == models.RestorePendingKindPrune {
		hold, rmErr = quarantineReplacementBackupForPrune(s.fs, backup, "replacement sweep", &durableEntry, backupInfo)
	} else {
		hold, rmErr = quarantineReplacementBackupForRemoval(s.fs, backup, "replacement sweep", &durableEntry, backupInfo)
	}
	if rmErr != nil && effectiveKind == models.RestorePendingKindPrune && hold != nil && hold.Moved() {
		_ = s.persistPruneQuarantineLocked(rowID, durableEntry, hold.QuarantinePath())
	}
	if rmErr == nil && effectiveKind != models.RestorePendingKindPrune {
		if _, derr := lstatRestoreSource(s.fs, dest); derr != nil {
			if rerr := hold.Restore(); rerr != nil {
				if claim.abandonIfRevoked("clean pending divergence marker persist", backup, dest) {
					return false
				}
				s.rememberPendingRemovalKind(backupSlash, models.RestorePendingKindRearmRefused)
				if markErr := s.persistRestorePendingMarkerKind(ctx, rowID, backupSlash, models.RestorePendingKindRearmRefused); markErr != nil {
					logging.Warnf("replacement sweep %s: pending cleanup kept — destination %s not present after the backup was quarantined (%v), the verified move-back failed (%v), AND the rearm-refused marker could not be persisted (%v); verified bytes recoverable at the quarantine name %s", backup, dest, derr, rerr, markErr, hold.QuarantinePath())
				} else {
					logging.Warnf("replacement sweep %s: pending cleanup kept — destination %s not present after the backup was quarantined (%v) and the verified move-back failed (%v); entry upgraded to the rearm-refused pending kind, verified bytes recoverable at the quarantine name %s", backup, dest, derr, rerr, hold.QuarantinePath())
				}
				return false
			}
			logging.Warnf("replacement sweep %s: pending cleanup kept — destination %s not present after the backup was quarantined (%v); backup restored to its journaled name", backup, dest, derr)
			s.rememberPendingRemoval(backupSlash)
			return false
		}
	}
	if rmErr == nil {
		rmErr = hold.RemoveVerified()
	}
	if rmErr != nil {
		if claim.abandonIfRevoked("clean pending removal-failure marker persist", backup, dest) {
			return false
		}
		if errors.Is(rmErr, errReplacementBackupQuarantineVanished) && effectiveKind != models.RestorePendingKindPrune {
			s.rememberPendingRemovalKind(backupSlash, models.RestorePendingKindRearmRefused)
			if markErr := s.persistRestorePendingMarkerKind(ctx, rowID, backupSlash, models.RestorePendingKindRearmRefused); markErr != nil {
				logging.Warnf("replacement sweep %s: vanished-quarantine removal could not persist the rearm-refused upgrade (%v after %v) — entry stays clean-pending for later arbitration", backup, markErr, rmErr)
			}
			return false
		}
		if effectiveKind == models.RestorePendingKindPrune {
			s.rememberPendingRemovalKind(backupSlash, models.RestorePendingKindPrune)
		} else {
			s.rememberPendingRemoval(backupSlash)
		}
		return false
	}
	if claim.abandonIfRevoked("clean pending journal consumption", backup, dest) {
		return false
	}
	consumeCtx := ctx
	if effectiveKind == models.RestorePendingKindPrune {
		consumeCtx = database.WithPruneMaintenance(ctx)
	}
	uErr := s.repo.UpdateJournalInTx(consumeCtx, rowID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		return consumeSweepJournalEntry(current, backupSlash)
	})
	if uErr != nil {
		if claim.abandonIfRevoked("clean pending consumption compensation (re-arm)", backup, dest) {
			return false
		}
		if effectiveKind == models.RestorePendingKindPrune {
			s.rememberPendingRemovalKind(backupSlash, models.RestorePendingKindPrune)
			if markErr := s.persistRestorePendingMarkerKind(database.WithPruneMaintenance(ctx), rowID, backupSlash, models.RestorePendingKindPrune); markErr != nil {
				logging.Warnf("replacement sweep %s: prune-pending consumption failed (%v) and marker persistence failed (%v)", backup, uErr, markErr)
			}
			logging.Warnf("replacement sweep %s: prune-pending consumption failed: %v — backup cleanup will retry without re-arming from organized bytes", backup, uErr)
			return false
		}
		fallbackKind := models.RestorePendingKindClean
		if rearmErr := rearmReplacementBackup(s.fs, dest, backup, backupInfo); rearmErr != nil {
			persistKind := rearmPendingKind(rearmErr)
			fallbackKind = persistKind
			if markErr := s.persistRestorePendingMarkerKind(ctx, rowID, backupSlash, persistKind); markErr != nil {
				absoluteBackup, _ := filepath.Abs(backup)
				logging.Warnf("replacement sweep failed to re-arm backup %s after pending cleanup failure (%v), re-arm failed (%v), and restore-pending persistence failed (%v) — restored destination retained, backup path untouched", absoluteBackup, uErr, rearmErr, markErr)
			} else {
				absoluteBackup, _ := filepath.Abs(backup)
				logging.Warnf("replacement sweep failed to re-arm backup %s after pending cleanup failure: %v — entry marked restore-pending", absoluteBackup, rearmErr)
			}
		}
		s.rememberPendingRemovalKind(backupSlash, fallbackKind)
		logging.Warnf("replacement sweep %s: pending cleanup consumption failed: %v", backup, uErr)
		return false
	}
	s.forgetPendingRemoval(backupSlash)
	return true
}

func (s *ReplacementSweeper) consumeRearmRefusedPending(ctx context.Context, idx *replacementLedgerIndex, entry rearmRefusedLedgerEntry) int {
	busyRelease, busyToken, busyErr := acquireReplacementBusyExFn(s.fs, entry.dest)
	if errors.Is(busyErr, fsutil.ErrReplacementBusy) {
		return 0
	}
	if busyErr != nil {
		logging.Warnf("replacement sweep %s: busy-marker arbitration failed (%v) — rearm-refused pending kept", entry.backup, busyErr)
		return 0
	}
	if busyToken == "" {
		busyRelease()
		logging.Warnf("replacement sweep %s: busy-marker token provenance unavailable — rearm-refused pending kept", entry.backup)
		return 0
	}
	defer busyRelease()
	claim, untrackSweepClaim := recordSweepBusyClaim(ctx, s.fs, entry.dest, busyToken, busyRelease)
	defer untrackSweepClaim()
	defer claim.releaseAdmit()
	rawDestRelease := fsutil.SharedDestLocks().Acquire(entry.dest)
	if !claim.bindDestLock(rawDestRelease) {
		rawDestRelease()
		claim.abandonIfRevoked("destination lock acquisition", entry.backup, entry.dest)
		return 0
	}
	defer claim.releaseDestLock()

	if _, lstatErr := lstatRestoreSource(s.fs, entry.dest); lstatErr != nil {
		logging.Warnf("replacement sweep %s: rearm-refused pending kept — the restore-certified destination is not present (%v); entry retained for later arbitration", entry.backup, lstatErr)
		return 0
	}
	if _, backupErr := lstatRestoreSource(s.fs, entry.backup); backupErr == nil {
		return 0
	} else if !errors.Is(backupErr, afero.ErrFileNotFound) {
		logging.Warnf("replacement sweep %s: rearm-refused pending kept — backup name state indeterminate (%v)", entry.backup, backupErr)
		return 0
	}
	if s.retryPendingRemovalClaimed(ctx, entry.rowID, entry.backup, entry.dest, entry.backupSlash, claim) {
		delete(idx.journaled, entry.backupSlash)
		return 1
	}
	return 0
}

func journalPublicationPending(row *models.BatchFileOperation) bool {
	ledger, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	return err == nil && ledger.PublicationPending
}
