package history

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
)

// BatchReverter is the narrow interface for batch revert operations.
// The concrete *Reverter satisfies this interface implicitly.
type BatchReverter interface {
	RevertBatch(ctx context.Context, batchJobID string) (*RevertBatchResult, error)
	RevertScrape(ctx context.Context, batchJobID string, movieID string) (*RevertBatchResult, error)
}

// RevertBatchResult summarizes the outcome of a batch-level revert.
type RevertBatchResult struct {
	Total     int                // Total operations processed
	Succeeded int                // Successfully reverted
	Skipped   int                // Skipped (e.g., anchor missing)
	Failed    int                // Failed to revert
	Outcomes  []RevertFileResult // Per-operation outcomes (includes skipped and failed)
}

// RevertFileResult records a per-operation revert outcome with reason tracking.
type RevertFileResult struct {
	OperationID  uint   // BatchFileOperation.ID
	MovieID      string // Movie identifier
	OriginalPath string
	NewPath      string
	Outcome      models.RevertOutcomeEnum // RevertOutcome: reverted, skipped, or failed
	Reason       models.RevertReasonEnum  // RevertReason: why the outcome occurred (empty for success)
	Error        string                   // Error message for failed outcomes

	// orderRetryable marks order rejections retried once blockers consume entries.
	orderRetryable bool
}

var (
	// ErrBatchAlreadyReverted is returned when a batch or operation is already reverted.
	ErrBatchAlreadyReverted = errors.New("batch already reverted")
	// ErrNoOperationsFound is returned when no operations exist for the given batch.
	ErrNoOperationsFound = errors.New("no operations found for batch")

	// canonicalizeNFOPathFunc is a test seam for the soft NFO restore fallback.
	canonicalizeNFOPathFunc = fsutil.CanonicalizePath
)

// fileSystemReverter abstracts filesystem revert operations behind a test seam.
type fileSystemReverter interface {
	// revertPrimaryFile moves the primary file back to its original location.
	revertPrimaryFile(ctx context.Context, op *models.BatchFileOperation) (*RevertFileResult, error)
	cleanupGeneratedFiles(op *models.BatchFileOperation, stopAt string)
	cleanupEmptyDir(dirPath string, stopAt string)
	// restoreNFO returns a warning string (soft failure) or failed result (hard failure).
	restoreNFO(ctx context.Context, op *models.BatchFileOperation, hardFailure bool) (string, *RevertFileResult)
}

// Reverter handles reverting file organization operations.
// It reads BatchFileOperation records from the database, performs inverse file
// operations via afero, and tracks per-operation revert status.
type Reverter struct {
	fs              afero.Fs
	batchFileOpRepo database.BatchFileOperationRepositoryInterface
	fsReverter      fileSystemReverter
	sweeper         *ReplacementSweeper // crash-window sweep before revert
}

// failRevert records a failed revert in the database and returns a RevertFileResult
// with the given reason and error message. The DB status update is best-effort;
// a DB failure is logged but does not override the revert result.
func failRevert(ctx context.Context, batchFileOpRepo database.BatchFileOperationRepositoryInterface, op *models.BatchFileOperation, reason models.RevertReasonEnum, errMsg string) *RevertFileResult {
	if dbErr := batchFileOpRepo.UpdateRevertStatus(ctx, op.ID, models.RevertStatusFailed); dbErr != nil {
		logging.Warnf("Failed to update revert status for op %d: %v", op.ID, dbErr)
	}
	return &RevertFileResult{
		OperationID:  op.ID,
		MovieID:      op.MovieID,
		OriginalPath: op.OriginalPath,
		NewPath:      op.NewPath,
		Outcome:      models.RevertOutcomeFailed,
		Reason:       reason,
		Error:        errMsg,
	}
}

// skipRevert returns a RevertFileResult indicating the revert was skipped with
// the given reason. No DB status update is performed — skipped operations remain
// in their current status so they can be retried if the anchor reappears.
func (r *Reverter) skipRevert(op *models.BatchFileOperation, reason models.RevertReasonEnum) *RevertFileResult {
	return &RevertFileResult{
		OperationID:  op.ID,
		MovieID:      op.MovieID,
		OriginalPath: op.OriginalPath,
		NewPath:      op.NewPath,
		Outcome:      models.RevertOutcomeSkipped,
		Reason:       reason,
	}
}

// NewReverter creates a new Reverter with the given filesystem and repository.
func NewReverter(fs afero.Fs, batchFileOpRepo database.BatchFileOperationRepositoryInterface) *Reverter {
	r := &Reverter{
		fs:              fs,
		batchFileOpRepo: batchFileOpRepo,
	}
	r.fsReverter = &aferoFSReverter{fs: fs, batchFileOpRepo: batchFileOpRepo}
	if fs != nil && batchFileOpRepo != nil {
		r.sweeper = NewReplacementSweeper(fs, batchFileOpRepo)
	}
	return r
}

// aferoFSReverter implements fileSystemReverter using afero.
type aferoFSReverter struct {
	fs              afero.Fs
	batchFileOpRepo database.BatchFileOperationRepositoryInterface
}

func (a *aferoFSReverter) revertPrimaryFile(ctx context.Context, op *models.BatchFileOperation) (*RevertFileResult, error) {
	return revertPrimaryFileFS(ctx, a.fs, a.batchFileOpRepo, op, a.cleanupEmptyDir)
}

func (a *aferoFSReverter) cleanupGeneratedFiles(op *models.BatchFileOperation, stopAt string) {
	cleanupGeneratedFilesFS(a.fs, op, stopAt)
}

func (a *aferoFSReverter) cleanupEmptyDir(dirPath string, stopAt string) {
	cleanupEmptyDirFS(a.fs, dirPath, stopAt)
}

func (a *aferoFSReverter) restoreNFO(ctx context.Context, op *models.BatchFileOperation, hardFailure bool) (string, *RevertFileResult) {
	return restoreNFOFS(ctx, a.fs, a.batchFileOpRepo, op, hardFailure)
}

// operationRevertLockRegistry serializes the complete revert flow for one
// operation, including journal replay and the primary file move. The keyed
// registry keeps unrelated operations parallel; active is only contention
// accounting because it is incremented before the keyed lock is acquired.
type operationRevertLockRegistry struct {
	registry *fsutil.KeyedLockRegistry
	mu       sync.Mutex
	active   map[string]int

	// Optional hooks for deterministic concurrency tests.
	afterActiveIncrement func(key string)
	afterAcquire         func(key string, waited bool)
}

func newOperationRevertLockRegistry() *operationRevertLockRegistry {
	return &operationRevertLockRegistry{
		registry: fsutil.NewKeyedLockRegistry(),
		active:   make(map[string]int),
	}
}

func (r *operationRevertLockRegistry) acquire(key string) (func(), bool) {
	r.mu.Lock()
	waited := r.active[key] > 0
	r.active[key]++
	r.mu.Unlock()

	if r.afterActiveIncrement != nil {
		r.afterActiveIncrement(key)
	}
	releaseKey := r.registry.Acquire(key)
	if r.afterAcquire != nil {
		r.afterAcquire(key, waited)
	}
	return func() {
		releaseKey()
		r.mu.Lock()
		r.active[key]--
		if r.active[key] == 0 {
			delete(r.active, key)
		}
		r.mu.Unlock()
	}, waited
}

// revertOperationLocks is process-wide so separate Reverter instances (for
// example, concurrent API requests) still serialize the same operation.
var revertOperationLocks = newOperationRevertLockRegistry()

func (r *Reverter) revertFile(ctx context.Context, op *models.BatchFileOperation) (*RevertFileResult, error) {
	release, _ := revertOperationLocks.acquire(fmt.Sprintf("rev-op:%d", op.ID))
	defer release()

	// Re-read after acquiring the keyed lock: active is incremented before
	// registry.Acquire, so another caller may have modified the row first.
	fresh, err := r.batchFileOpRepo.FindByID(ctx, op.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to re-read operation %d after acquiring revert lock: %w", op.ID, err)
	}
	if fresh == nil {
		return nil, fmt.Errorf("failed to re-read operation %d after acquiring revert lock: row not found", op.ID)
	}
	*op = *fresh

	logging.Debugf("Reverting operation %d: movie=%s type=%s original=%s new=%s revert_status=%s",
		op.ID, op.MovieID, op.OperationType, op.OriginalPath, op.NewPath, op.RevertStatus)

	if result, err := r.guardDoubleRevert(ctx, op); result != nil || err != nil {
		return result, err
	}

	// Atomically arbitrate with the write-ahead publication checkpoint. A
	// read-only pending check is insufficient: publication could commit after
	// that read while this invocation is already on its way to filesystem I/O.
	if err := r.admitUndo(ctx, op); err != nil {
		return primaryUndoFailure(op, err), nil
	}
	if result, err := r.guardDoubleRevert(ctx, op); result != nil || err != nil {
		return result, err
	}

	residentDirectoryRestored := false
	ledgerBefore, _ := models.ParseGeneratedFiles(op.GeneratedFiles)
	// Directory compensation and resident admission exclude primary ownership.
	// Reject contradictory recovery journals before even inspecting directory
	// locations, without overwriting a concurrent primary Undo terminal status.
	if ledgerBefore.PrimaryUndo != nil && (ledgerBefore.PrimaryResident || ledgerBefore.DirectoryMove != nil) {
		return primaryUndoFailure(op, fmt.Errorf("conflicting resident and primary Undo ownership; manual recovery required")), nil
	}
	if ledgerBefore.DirectoryMove != nil {
		if !ledgerBefore.PrimaryResident {
			return failRevert(ctx, r.batchFileOpRepo, op, models.RevertReasonUnexpectedPathState, "directory inverse requires resident ownership"), nil
		}
		location, err := r.residentDirectoryLocation(ledgerBefore.DirectoryMove)
		if err != nil {
			return failRevert(ctx, r.batchFileOpRepo, op, models.RevertReasonDestinationConflict, err.Error()), nil
		}
		residentDirectoryRestored = location == ledgerBefore.DirectoryMove.Original
	}
	// Hydrate deferred-move endpoints before replay so replacement restore
	// never overwrites the freshly moved destination with its old backup.
	hydratedPendingIntent := false
	if op.NewPath == "" && op.OperationType == models.OperationTypeMove {
		pendingMoveIntentAnchor(op)
		hydratedPendingIntent = op.NewPath != ""
	}

	r.recoverInPlaceMoveAnchor(op)

	primaryUndoComplete := false
	if ledger, err := models.ParseGeneratedFiles(op.GeneratedFiles); err == nil && ledger.PrimaryUndo != nil {
		// A resumed primary can consume the library anchor before reaching
		// the ordinary primary leg. Preserve failed-publication admission
		// checks here as well as the original later pre/post checks.
		if err := checkPublicationRecovery(r.fs, ledger, false); err != nil {
			return primaryUndoFailure(op, err), nil
		}
		if err := resumePrimaryUndo(ctx, r.fs, r.batchFileOpRepo, op, ledger.PrimaryUndo); err != nil {
			return primaryUndoFailure(op, err), nil
		}
		primaryUndoComplete = true
	}

	// Replay the replacement journal before anchor checks so a deleted primary
	// never strands recoverable overwritten media (especially for copy ops).
	primaryReplacement := op.OperationType == models.OperationTypeMove && replacementJournalContainsDestination(op, op.NewPath)
	restored, rejErr := r.restoreReplacementJournalWhere(ctx, op, func(destination string) bool {
		return !primaryReplacement || filepath.Clean(destination) != filepath.Clean(op.NewPath)
	})
	if rejErr != nil {
		logging.Warnf("Replacement journal restore refused/failed for op %d: %v", op.ID, rejErr)
		return rejectedRevert(op, rejErr).withRetryable(rejErr), nil
	}
	if len(restored) > 0 {
		logging.Debugf("Reverted %d journaled replacement(s) for op %d ahead of the %s leg", len(restored), op.ID, op.OperationType)
	}

	// Only after the journal replay may an unexecuted intent settle a no-op,
	// because a crash-severed overwrite has already restored its prior bytes by
	// now — destination-absent + source-present proves the move never ran.
	if !primaryUndoComplete && hydratedPendingIntent && op.OperationType == models.OperationTypeMove {
		_, dstErr := r.fs.Stat(op.NewPath)
		// Use Lstat so a dangling symlink at source counts as present.
		_, srcErr := lstatRestoreSource(r.fs, op.OriginalPath)
		if os.IsNotExist(dstErr) && srcErr == nil {
			// Absent dest + present source proves publish never ran; restore any
			// excluded forced-overwrite backup before settling as no-op.
			if primaryReplacement {
				if res := r.restorePrimaryReplacementJournal(ctx, op, restored); res != nil {
					return res, nil
				}
			}
			if uerr := r.batchFileOpRepo.UpdateRevertStatus(ctx, op.ID, models.RevertStatusNoOp); uerr != nil {
				return failRevert(ctx, r.batchFileOpRepo, op, models.RevertReasonUnexpectedPathState, fmt.Sprintf("settle unexecuted pending intent for op %d: %v", op.ID, uerr)), nil
			}
			op.RevertStatus = models.RevertStatusNoOp
			return &RevertFileResult{OperationID: op.ID, MovieID: op.MovieID, OriginalPath: op.OriginalPath, NewPath: op.NewPath, Outcome: models.RevertOutcomeSkipped, Reason: models.RevertReasonAnchorMissing}, nil
		}
		if dstErr == nil && srcErr == nil {
			// Present dest + any source entry (including dangling symlink) is a
			// conflict; retain both sides rather than letting rename overwrite it.
			return failRevert(ctx, r.batchFileOpRepo, op, models.RevertReasonDestinationConflict, fmt.Sprintf("pending move intent retains both copies: source path %s is occupied (destination conflict)", op.OriginalPath)), nil
		}
	}

	// Journal replay may have refreshed a stale caller snapshot. Re-check the
	// status before touching the primary path so a request that entered just
	// after another request finished cannot run the primary revert twice.
	if result, err := r.guardDoubleRevert(ctx, op); result != nil || err != nil {
		return result, err
	}

	ledger, _ := models.ParseGeneratedFiles(op.GeneratedFiles)
	if residentDirectoryRestored {
		remapResidentDirectoryLedger(&ledger)
	}
	if err := checkPublicationRecovery(r.fs, ledger, false); err != nil {
		return failRevert(ctx, r.batchFileOpRepo, op, models.RevertReasonUnexpectedPathState, err.Error()), nil
	}
	primaryResident := ledger.PrimaryResident
	isUpdate := op.OperationType == models.OperationTypeUpdate

	// Anchor checks apply only to move/update; copy/link ops retained their
	// source, so a deleted installed primary must not block artifact cleanup.
	primaryMissingRestored := false
	if !primaryUndoComplete && !primaryResident && (op.OperationType == models.OperationTypeMove || isUpdate) {
		if primaryReplacement {
			if _, statErr := r.fs.Stat(op.NewPath); os.IsNotExist(statErr) {
				if res := r.restorePrimaryReplacementJournal(ctx, op, restored); res != nil {
					return res, nil
				}
				primaryMissingRestored = true
			}
		}
		if !primaryMissingRestored {
			if result, err := r.checkAnchor(ctx, op); result != nil || err != nil {
				return result, err
			}
		}
	}

	switch op.OperationType {
	case models.OperationTypeUpdate:
		r.fsReverter.cleanupGeneratedFiles(op, filepath.Dir(filepath.Dir(op.OriginalPath)))
	case models.OperationTypeMove:
		if ledger.DirectoryMove != nil {
			if err := r.restoreResidentDirectory(ctx, op, ledger.DirectoryMove); err != nil {
				return failRevert(ctx, r.batchFileOpRepo, op, models.RevertReasonDestinationConflict, err.Error()), nil
			}
			op.NFOPath = remapResidentDirectoryPath(ledger.DirectoryMove, op.NFOPath)
			remapResidentDirectoryLedger(&ledger)
		}
		if !primaryUndoComplete && !primaryResident && !primaryMissingRestored {
			if result, err := r.fsReverter.revertPrimaryFile(ctx, op); result != nil || err != nil {
				return result, err
			}
		}
		if primaryReplacement && !primaryMissingRestored {
			if res := r.restorePrimaryReplacementJournal(ctx, op, restored); res != nil {
				return res, nil
			}
		}
		destRoot := filepath.Dir(filepath.Dir(op.NewPath))
		if primaryResident {
			destRoot = filepath.Dir(op.OriginalPath)
			if ledger.DirectoryMove != nil {
				destRoot = ledger.DirectoryMove.Original
			}
		}
		cleanupOp := op
		if primaryMissingRestored && op.InPlaceRenamed {
			copied := *op
			copied.InPlaceRenamed = false
			cleanupOp = &copied
		}
		r.fsReverter.cleanupGeneratedFiles(cleanupOp, destRoot)
		if !primaryResident && !op.InPlaceRenamed {
			r.fsReverter.cleanupEmptyDir(filepath.Dir(op.NewPath), destRoot)
		}
	case models.OperationTypeCopy, models.OperationTypeHardlink, models.OperationTypeSymlink:
		// Non-destructive ops keep both source and installed primary; delete
		// only their generated artifacts regardless of primary anchor presence.
		r.fsReverter.cleanupGeneratedFiles(op, filepath.Dir(filepath.Dir(op.NewPath)))
	default:
		return failRevert(ctx, r.batchFileOpRepo, op, models.RevertReasonUnexpectedPathState, fmt.Sprintf("unknown operation type %q cannot be reverted", op.OperationType)), nil
	}

	if err := checkPublicationRecovery(r.fs, ledger, true); err != nil {
		return failRevert(ctx, r.batchFileOpRepo, op, models.RevertReasonUnexpectedPathState, err.Error()), nil
	}

	nfoWarning, failedResult := r.fsReverter.restoreNFO(ctx, op, isUpdate)
	if failedResult != nil {
		return failedResult, nil
	}

	if err := r.batchFileOpRepo.UpdateRevertStatus(ctx, op.ID, models.RevertStatusReverted); err != nil {
		return nil, fmt.Errorf("filesystem reverted but failed to persist revert status for op %d: %w", op.ID, err)
	}
	op.RevertStatus = models.RevertStatusReverted

	result := &RevertFileResult{
		OperationID:  op.ID,
		MovieID:      op.MovieID,
		OriginalPath: op.OriginalPath,
		NewPath:      op.NewPath,
		Outcome:      models.RevertOutcomeReverted,
	}
	if primaryMissingRestored {
		result.Error = "installed primary was missing; prior destination restored, source could not be reconstructed"
		if nfoWarning != "" {
			result.Error = result.Error + "; " + nfoWarning
		}
	} else if nfoWarning != "" {
		result.Error = nfoWarning
	}
	switch {
	case isUpdate:
		logging.Infof("Reverted update operation %d: movie=%s at %s", op.ID, op.MovieID, op.OriginalPath)
	case op.OperationType == models.OperationTypeMove:
		logging.Infof("Reverted operation %d: movie=%s moved from %s back to %s", op.ID, op.MovieID, op.NewPath, op.OriginalPath)
	default:
		logging.Infof("Reverted copy-mode operation %d: movie=%s deleted generated artifacts under %s (sources and installed primary retained)", op.ID, op.MovieID, op.NewPath)
	}
	return result, nil
}

func (r *Reverter) guardDoubleRevert(ctx context.Context, op *models.BatchFileOperation) (*RevertFileResult, error) {
	if op.RevertStatus == models.RevertStatusReverted {
		return nil, ErrBatchAlreadyReverted
	}

	// Completed no-op rows are terminal with an empty NewPath; reject like reverted.
	if op.RevertStatus == models.RevertStatusNoOp {
		return nil, ErrBatchAlreadyReverted
	}

	if op.RevertStatus != models.RevertStatusApplied && op.RevertStatus != models.RevertStatusFailed {
		return nil, fmt.Errorf("operation has unexpected revert status: %s", op.RevertStatus)
	}

	return nil, nil
}

// pendingMoveIntentAnchor recovers a move row's primary destination from its
// pending MoveBack intent ledger and stamps the row's column-shaped fields, so
// later revert legs (checkAnchor, revertPrimaryFile, cleanup) see a coherent
// operation. Only the intent whose source matches the row's OriginalPath can
// pose as the primary move.
func pendingMoveIntentAnchor(op *models.BatchFileOperation) string {
	if op.OriginalPath == "" || op.GeneratedFiles == "" {
		return ""
	}
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	if err != nil {
		return ""
	}
	for _, fm := range gf.MoveBack {
		if fm.OriginalPath == op.OriginalPath && fm.NewPath != "" {
			op.NewPath = fm.NewPath
			return fm.NewPath
		}
	}
	return ""
}

func (r *Reverter) recoverInPlaceMoveAnchor(op *models.BatchFileOperation) {
	if !op.InPlaceRenamed || op.OperationType != models.OperationTypeMove || op.NewPath == "" {
		return
	}
	if _, err := lstatRestoreSource(r.fs, op.NewPath); !os.IsNotExist(err) {
		return
	}
	if _, err := lstatRestoreSource(r.fs, op.OriginalPath); !os.IsNotExist(err) {
		return
	}
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	if err != nil {
		return
	}
	for _, fm := range gf.MoveBack {
		if fm.OriginalPath != op.OriginalPath || fm.NewPath == "" {
			continue
		}
		info, err := lstatRestoreSource(r.fs, fm.NewPath)
		if err == nil && info.Mode().IsRegular() {
			op.NewPath = fm.NewPath
			return
		}
	}
}

func (r *Reverter) checkAnchor(ctx context.Context, op *models.BatchFileOperation) (*RevertFileResult, error) {
	anchorPath := op.NewPath
	if op.OperationType == models.OperationTypeUpdate {
		anchorPath = op.OriginalPath
	}

	if _, err := r.fs.Stat(anchorPath); err != nil {
		if os.IsNotExist(err) {
			logging.Warnf("Anchor file missing for op %d at %s: skipping revert (anchor_missing)", op.ID, anchorPath)
			return r.skipRevert(op, models.RevertReasonAnchorMissing), nil
		}
		logging.Errorf("Cannot access anchor file for op %d at %s: %v (access_denied)", op.ID, anchorPath, err)
		return failRevert(ctx, r.batchFileOpRepo, op, models.RevertReasonAccessDenied, fmt.Sprintf("cannot access anchor file: %v", err)), nil
	}

	return nil, nil
}

// revertPrimaryPaths computes the source path and target directory for reverting
// a primary file move, without touching the filesystem. This separation makes the
// path logic testable independently of FS operations.
type revertPrimaryPaths struct {
	SourcePath      string // file to rename/move back
	TargetDir       string // directory that must exist before the rename
	OriginalDirPath string // for InPlaceRenamed: the original directory path to restore
	CurrentDir      string // for InPlaceRenamed: the current directory path being renamed
	DestRoot        string // boundary for empty-dir cleanup
}

// computeRevertPrimaryPaths calculates the paths needed to revert a primary file move.
func computeRevertPrimaryPaths(op *models.BatchFileOperation) revertPrimaryPaths {
	if op.InPlaceRenamed && op.OriginalDirPath != "" {
		currentDir := filepath.Dir(op.NewPath)
		sourcePath := filepath.Join(op.OriginalDirPath, filepath.Base(op.NewPath))
		return revertPrimaryPaths{
			SourcePath:      sourcePath,
			TargetDir:       filepath.Dir(op.OriginalPath),
			OriginalDirPath: op.OriginalDirPath,
			CurrentDir:      currentDir,
			DestRoot:        filepath.Dir(filepath.Dir(op.NewPath)),
		}
	}
	return revertPrimaryPaths{
		SourcePath: op.NewPath,
		TargetDir:  filepath.Dir(op.OriginalPath),
		DestRoot:   filepath.Dir(filepath.Dir(op.NewPath)),
	}
}

// hasBothCaseEntries checks if both case spellings exist simultaneously.
func hasBothCaseEntries(fs afero.Fs, src, dst string) bool {
	for {
		srcBase, dstBase := filepath.Base(src), filepath.Base(dst)
		srcDir, dstDir := filepath.Dir(src), filepath.Dir(dst)
		if srcBase != dstBase {
			entries, err := afero.ReadDir(fs, srcDir)
			if err != nil {
				return true
			}
			var seenSrc, seenDst bool
			for _, e := range entries {
				if e.Name() == srcBase {
					seenSrc = true
				} else if e.Name() == dstBase {
					seenDst = true
				}
			}
			if seenSrc && seenDst {
				return true
			}
		}
		if srcDir == dstDir || srcDir == src || dstDir == dst {
			return false
		}
		src, dst = srcDir, dstDir
	}
}

func isCaseOnlySelfAlias(fs afero.Fs, src, dst string, dstInfo os.FileInfo) bool {
	if dstInfo == nil {
		return false
	}
	cleanSrc := filepath.Clean(src)
	cleanDst := filepath.Clean(dst)
	if cleanSrc == cleanDst || !strings.EqualFold(cleanSrc, cleanDst) {
		return false
	}
	srcInfo, err := lstatRestoreSource(fs, src)
	if err != nil {
		return false
	}
	if !os.SameFile(srcInfo, dstInfo) {
		return false
	}
	return !hasBothCaseEntries(fs, cleanSrc, cleanDst)
}

func revertPrimaryFileFS(ctx context.Context, fs afero.Fs, batchFileOpRepo database.BatchFileOperationRepositoryInterface, op *models.BatchFileOperation, cleanupDirFn func(dirPath, stopAt string)) (*RevertFileResult, error) {
	paths := computeRevertPrimaryPaths(op)

	if op.InPlaceRenamed && op.OriginalDirPath != "" {
		if dstInfo, err := lstatRestoreSource(fs, paths.OriginalDirPath); err == nil && !isCaseOnlySelfAlias(fs, paths.CurrentDir, paths.OriginalDirPath, dstInfo) {
			return failRevert(ctx, batchFileOpRepo, op, models.RevertReasonDestinationConflict, fmt.Sprintf("directory %s already exists (destination conflict)", paths.OriginalDirPath)), nil
		}

		if err := fs.Rename(paths.CurrentDir, paths.OriginalDirPath); err != nil {
			reason := models.RevertReasonUnexpectedPathState
			if os.IsPermission(err) {
				reason = models.RevertReasonAccessDenied
			}
			return failRevert(ctx, batchFileOpRepo, op, reason, fmt.Sprintf("failed to rename directory back: %v", err)), nil
		}

		if filepath.Clean(paths.SourcePath) != filepath.Clean(op.OriginalPath) {
			rollbackDir := func() {
				if rbErr := fs.Rename(paths.OriginalDirPath, paths.CurrentDir); rbErr != nil {
					logging.Warnf("failed to roll back directory rename %s -> %s: %v", paths.OriginalDirPath, paths.CurrentDir, rbErr)
				}
			}
			if dstInfo, err := lstatRestoreSource(fs, op.OriginalPath); err == nil && !isCaseOnlySelfAlias(fs, paths.SourcePath, op.OriginalPath, dstInfo) {
				rollbackDir()
				return failRevert(ctx, batchFileOpRepo, op, models.RevertReasonDestinationConflict, fmt.Sprintf("file %s already exists (destination conflict)", op.OriginalPath)), nil
			}
			if err := fs.MkdirAll(paths.TargetDir, config.DirPerm); err != nil {
				rollbackDir()
				return failRevert(ctx, batchFileOpRepo, op, models.RevertReasonUnexpectedPathState, fmt.Sprintf("failed to create directory for file rename: %v", err)), nil
			}
			if err := fs.Rename(paths.SourcePath, op.OriginalPath); err != nil {
				rollbackDir()
				reason := models.RevertReasonUnexpectedPathState
				if os.IsPermission(err) {
					reason = models.RevertReasonAccessDenied
				}
				return failRevert(ctx, batchFileOpRepo, op, reason, fmt.Sprintf("failed to rename file within directory: %v", err)), nil
			}
		}
	} else {
		if dstInfo, err := lstatRestoreSource(fs, op.OriginalPath); err == nil && !isCaseOnlySelfAlias(fs, paths.SourcePath, op.OriginalPath, dstInfo) {
			return failRevert(ctx, batchFileOpRepo, op, models.RevertReasonDestinationConflict, fmt.Sprintf("file %s already exists (destination conflict)", op.OriginalPath)), nil
		}

		targetDir := paths.TargetDir
		canonicalDir, err := fsutil.CanonicalizePath(targetDir)
		if err != nil {
			return failRevert(ctx, batchFileOpRepo, op, models.RevertReasonUnexpectedPathState, fmt.Sprintf("failed to canonicalize directory path: %v", err)), nil
		}
		// CanonicalizePath deliberately strips drive letters for virtual path
		// keys. A native absolute destination must keep its volume when creating
		// the parent; otherwise Windows can create it on the working drive.
		if filepath.IsAbs(targetDir) {
			canonicalDir = filepath.Clean(targetDir)
		}
		if err := fs.MkdirAll(canonicalDir, config.DirPerm); err != nil {
			return failRevert(ctx, batchFileOpRepo, op, models.RevertReasonAccessDenied, fmt.Sprintf("failed to recreate original directory: %v", err)), nil
		}

		if err := fs.Rename(paths.SourcePath, op.OriginalPath); err != nil {
			if primaryUndoCrossDevice(err) {
				if err := beginPrimaryUndo(ctx, fs, batchFileOpRepo, op); err != nil {
					return primaryUndoFailure(op, err), nil
				}
				cleanupDirFn(filepath.Dir(op.NewPath), paths.DestRoot)
				return nil, nil
			}
			reason := models.RevertReasonUnexpectedPathState
			if os.IsPermission(err) {
				reason = models.RevertReasonAccessDenied
			}
			return failRevert(ctx, batchFileOpRepo, op, reason, fmt.Sprintf("failed to revert move: %v", err)), nil
		}

		cleanupDirFn(filepath.Dir(op.NewPath), paths.DestRoot)
	}

	return nil, nil
}

// restoreNFOFS restores the NFO snapshot for a reverted operation.
func restoreNFOFS(ctx context.Context, fs afero.Fs, batchFileOpRepo database.BatchFileOperationRepositoryInterface, op *models.BatchFileOperation, hardFailure bool) (string, *RevertFileResult) {
	if op.NFOSnapshot == "" {
		return "", nil
	}

	nfoPath := op.NFOPath
	if nfoPath == "" && op.MovieID != "" {
		nfoPath = filepath.Join(filepath.Dir(op.OriginalPath), op.MovieID+".nfo")
	}
	if nfoPath == "" {
		return "", nil
	}

	// Older Windows snapshots could persist a rooted path after discarding its
	// volume. The original video's volume cannot prove the NFO's old volume.
	// Refuse that ambiguous native record before either restore mode writes.
	if filepath.IsAbs(op.OriginalPath) && filepath.VolumeName(op.OriginalPath) != "" &&
		filepath.VolumeName(nfoPath) == "" && os.IsPathSeparator(nfoPath[0]) {
		return "", failRevert(ctx, batchFileOpRepo, op, models.RevertReasonNFORestoreFailed, "NFO snapshot path has no volume; cannot safely restore a legacy native path")
	}

	if hardFailure {
		return restoreNFOHardFailure(ctx, fs, batchFileOpRepo, op, nfoPath)
	}
	return restoreNFOSoftFailure(fs, op, nfoPath)
}

func restoreNFOHardFailure(ctx context.Context, fs afero.Fs, batchFileOpRepo database.BatchFileOperationRepositoryInterface, op *models.BatchFileOperation, nfoPath string) (string, *RevertFileResult) {
	nfoDir := filepath.Dir(nfoPath)
	canonicalNfoDir, err := fsutil.CanonicalizePath(nfoDir)
	if err != nil {
		return "", failRevert(ctx, batchFileOpRepo, op, models.RevertReasonNFORestoreFailed, fmt.Sprintf("failed to canonicalize NFO path: %v", err))
	}
	if filepath.IsAbs(nfoDir) {
		canonicalNfoDir = filepath.Clean(nfoDir)
	}
	if err := fs.MkdirAll(canonicalNfoDir, config.DirPerm); err != nil {
		return "", failRevert(ctx, batchFileOpRepo, op, models.RevertReasonNFORestoreFailed, fmt.Sprintf("failed to create NFO directory: %v", err))
	}
	canonicalNfoPath := filepath.Join(canonicalNfoDir, filepath.Base(nfoPath))
	if !filepath.IsAbs(nfoDir) {
		canonicalNfoPath = fsutil.NormalizePath(canonicalNfoPath)
	}
	if err := afero.WriteFile(fs, canonicalNfoPath, []byte(op.NFOSnapshot), config.FilePerm); err != nil {
		return "", failRevert(ctx, batchFileOpRepo, op, models.RevertReasonNFORestoreFailed, fmt.Sprintf("failed to restore NFO: %v", err))
	}

	return "", nil
}

func restoreNFOSoftFailure(fs afero.Fs, op *models.BatchFileOperation, nfoPath string) (string, *RevertFileResult) {
	nfoDir := filepath.Dir(op.OriginalPath)
	canonicalNfoDir, err := canonicalizeNFOPathFunc(nfoDir)
	if err != nil {
		logging.Warnf("restoreNFOSoftFailure: failed to resolve absolute path for %q: %v", nfoDir, err)
		canonicalNfoDir = filepath.Clean(nfoDir)
	}
	if filepath.IsAbs(nfoDir) {
		canonicalNfoDir = filepath.Clean(nfoDir)
	}
	_ = fs.MkdirAll(canonicalNfoDir, config.DirPerm)
	restorePath := filepath.Join(canonicalNfoDir, filepath.Base(nfoPath))
	if !filepath.IsAbs(nfoDir) {
		restorePath = fsutil.NormalizePath(restorePath)
	}
	if err := afero.WriteFile(fs, restorePath, []byte(op.NFOSnapshot), config.FilePerm); err != nil {
		logging.Warnf("Failed to restore NFO for op %d: %v (move-mode: treating as warning)", op.ID, err)
		return fmt.Sprintf("NFO restore failed: %v", err), nil
	}

	return "", nil
}

// cleanupEmptyDirFS removes dirPath and empty parents up to stopAt (best-effort).
func cleanupEmptyDirFS(fs afero.Fs, dirPath string, stopAt string) {
	current := filepath.Clean(dirPath)
	stop := filepath.Clean(stopAt)

	for current != "" && current != "." && current != "/" && current != filepath.ToSlash(filepath.VolumeName(current)+"/") && current != stop {
		// Stop at a filesystem root using native path semantics before filesystem I/O.
		parent := filepath.Dir(current)
		if parent == current {
			return
		}
		// Stop at the first nonempty, unreadable, or unremovable directory.
		if !fsutil.TryRemoveEmptyDir(fs, current) {
			return
		}
		current = parent
	}
}

// cleanupGeneratedFilesFS executes Delete, PlannedDeletes, and MoveBack entries
// on op (best-effort) and prunes empty parent directories up to stopAt.
// MoveBack rename-back is restricted to move-mode rows; legacy MoveBack entries
// on non-move rows delete NewPath only so retained originals are never overwritten.
func cleanupGeneratedFilesFS(fs afero.Fs, op *models.BatchFileOperation, stopAt string) {
	if op.GeneratedFiles == "" {
		return
	}
	var gf models.GeneratedFilesJSON
	if err := json.Unmarshal([]byte(op.GeneratedFiles), &gf); err != nil {
		return
	}
	remapResidentDirectoryLedger(&gf)
	if op.InPlaceRenamed && op.OriginalDirPath != "" && op.NewPath != "" {
		currentDir := filepath.Dir(op.NewPath)
		remap := func(path string) string {
			if path == "" {
				return path
			}
			rel, err := filepath.Rel(currentDir, path)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return path
			}
			return filepath.Join(op.OriginalDirPath, rel)
		}
		for i := range gf.Delete {
			gf.Delete[i] = remap(gf.Delete[i])
		}
		for i := range gf.PlannedDeletes {
			gf.PlannedDeletes[i].Path = remap(gf.PlannedDeletes[i].Path)
		}
		for i := range gf.MoveBack {
			gf.MoveBack[i].OriginalPath = remap(gf.MoveBack[i].OriginalPath)
			gf.MoveBack[i].NewPath = remap(gf.MoveBack[i].NewPath)
		}
	}
	dirsToCheck := make(map[string]bool)
	// Delete holds only op-created paths; replacements live in Replacements.
	for _, path := range gf.Delete {
		if err := fs.Remove(path); err != nil && !os.IsNotExist(err) {
			logging.Debugf("cleanupGeneratedFiles: failed to remove %s: %v", path, err)
		}
		dirsToCheck[filepath.Dir(path)] = true
	}
	// MoveBack supersedes any pinned PlannedDelete for the same target even when
	// source is present, since we cannot tell unconsumed moves from recreated sources.
	moveBackTargets := make(map[string]bool, len(gf.MoveBack))
	for _, fm := range gf.MoveBack {
		moveBackTargets[fm.NewPath] = true
	}
	// Suppress rename-back if original exists (or state is uncertain) using
	// Lstat so dangling symlinks are treated as occupants and never overwritten.
	moveMode := op.OperationType == models.OperationTypeMove
	renameSuppressed := make(map[string]bool, len(gf.MoveBack))
	if moveMode {
		for _, fm := range gf.MoveBack {
			if fm.OriginalPath == "" || fm.NewPath == "" {
				continue
			}
			if _, statErr := lstatRestoreSource(fs, fm.OriginalPath); statErr == nil || !os.IsNotExist(statErr) {
				renameSuppressed[fm.NewPath] = true
			}
		}
	}
	// PlannedDeletes delete only while dest still matches the pinned payload.
	// Dispatch: LinkTarget (readlink), identity tuple (hard link), interim copy
	// (retain-only without sealed SHA256), then full SHA256. None follows symlinks.
	for _, entry := range gf.PlannedDeletes {
		path := entry.Path
		if moveBackTargets[path] {
			continue
		}
		if entry.LinkTarget != "" {
			// Symlink pin: retain any non-symlink occupant.
			linkInfo, linkLstatErr := lstatRestoreSource(fs, path)
			if os.IsNotExist(linkLstatErr) {
				dirsToCheck[filepath.Dir(path)] = true
				continue
			}
			if linkLstatErr != nil {
				logging.Debugf("cleanupGeneratedFiles: pending symlink delete probe failed for %s: %v", path, linkLstatErr)
				continue
			}
			if linkInfo.Mode()&os.ModeSymlink == 0 {
				logging.Debugf("cleanupGeneratedFiles: pending symlink delete %s is not the pinned link object (mode %v) — retained", path, linkInfo.Mode())
				continue
			}
			// Re-verify link target after vacate so concurrent swaps are restored.
			if err := fsutil.UnlinkSymlinkVerified(fs, path, entry.LinkTarget); err != nil {
				if errors.Is(err, fsutil.ErrTakeAsideVanished) {
					dirsToCheck[filepath.Dir(path)] = true
					continue
				}
				logging.Debugf("cleanupGeneratedFiles: pending symlink delete %s could not be removed link-verified — retained: %v", path, err)
				continue
			}
			dirsToCheck[filepath.Dir(path)] = true
			continue
		}
		if entry.SHA256 == "" && entry.HasIdentityPin() {
			// Hard-link pin: verify regular file, size/mtime, and (for strong pins)
			// dev/inode without degrading if kernel identity is unavailable.
			idInfo, idLstatErr := lstatRestoreSource(fs, path)
			if os.IsNotExist(idLstatErr) {
				dirsToCheck[filepath.Dir(path)] = true
				continue
			}
			if idLstatErr != nil {
				logging.Debugf("cleanupGeneratedFiles: pending identity delete probe failed for %s: %v", path, idLstatErr)
				continue
			}
			if !idInfo.Mode().IsRegular() {
				logging.Debugf("cleanupGeneratedFiles: pending identity delete %s is not a regular file (mode %v) — retained", path, idInfo.Mode())
				continue
			}
			if entry.IdentityStrong {
				dev, ino, identityOK := fsutil.BoundObjectIdentity(fs, path, idInfo)
				if !identityOK {
					logging.Debugf("cleanupGeneratedFiles: pending identity delete %s exposes no kernel identity for a strong pin — retained", path)
					continue
				}
				if dev != entry.IdentityDev || ino != entry.IdentityIno {
					logging.Debugf("cleanupGeneratedFiles: pending identity delete %s names a different object than the admitted source — retained", path)
					continue
				}
			}
			if idInfo.Size() != entry.IdentitySize || idInfo.ModTime().Unix() != entry.IdentityModUnix {
				logging.Debugf("cleanupGeneratedFiles: pending identity delete %s no longer matches the pinned identity tuple — retained", path)
				continue
			}
			// Bound unlink re-checks identity after vacate to protect against swaps.
			if err := fsutil.UnlinkVerified(fs, path, idInfo); err != nil {
				if errors.Is(err, fsutil.ErrTakeAsideVanished) {
					dirsToCheck[filepath.Dir(path)] = true
					continue
				}
				logging.Debugf("cleanupGeneratedFiles: pending identity delete %s could not be removed identity-verified — retained: %v", path, err)
				continue
			}
			dirsToCheck[filepath.Dir(path)] = true
			continue
		}
		if entry.SHA256 == "" && entry.CopyPartialSHA256 != "" {
			// Unsealed copy pin: retain-only because partial head/tail digests
			// cannot detect mid-file edits; only a sealed SHA256 authorizes unlink.
			if _, interimLstatErr := lstatRestoreSource(fs, path); interimLstatErr == nil {
				logging.Debugf("cleanupGeneratedFiles: pending interim copy delete %s carries no sealed full digest — retained (the unsealed size+edge proof is not deletion authorization)", path)
				continue
			} else if !os.IsNotExist(interimLstatErr) {
				logging.Debugf("cleanupGeneratedFiles: pending interim copy delete probe failed for %s — retained: %v", path, interimLstatErr)
				continue
			}
			dirsToCheck[filepath.Dir(path)] = true
			continue
		}
		// Lstat without following symlinks so a symlink targeting matching bytes is retained.
		info, lstatErr := lstatRestoreSource(fs, path)
		if os.IsNotExist(lstatErr) {
			dirsToCheck[filepath.Dir(path)] = true
			continue
		}
		if lstatErr != nil {
			logging.Debugf("cleanupGeneratedFiles: pending delete probe failed for %s: %v", path, lstatErr)
			continue
		}
		if !info.Mode().IsRegular() {
			logging.Debugf("cleanupGeneratedFiles: pending delete %s is not the pinned regular file (mode %v) — retained", path, info.Mode())
			continue
		}
		file, openErr := fs.Open(path)
		if os.IsNotExist(openErr) {
			dirsToCheck[filepath.Dir(path)] = true
			continue
		}
		if openErr != nil {
			logging.Debugf("cleanupGeneratedFiles: pending delete probe failed for %s: %v", path, openErr)
			continue
		}
		// Capture identity from the open handle so unlink binds to the hashed object.
		pinned, pinnedErr := file.Stat()
		h := sha256.New()
		_, copyErr := io.Copy(h, file)
		closeErr := file.Close()
		if pinnedErr != nil {
			logging.Debugf("cleanupGeneratedFiles: pending delete %s identity could not be captured — retained: %v", path, pinnedErr)
			continue
		}
		if copyErr != nil || closeErr != nil {
			logging.Debugf("cleanupGeneratedFiles: pending delete digest failed for %s: %v/%v", path, copyErr, closeErr)
			continue
		}
		if hex.EncodeToString(h.Sum(nil)) != strings.ToLower(entry.SHA256) {
			logging.Debugf("cleanupGeneratedFiles: pending delete %s no longer carries the pinned bytes — retained", path)
			continue
		}
		// Bound unlink vacates and re-verifies identity so concurrent swaps stay intact.
		if err := fsutil.UnlinkVerified(fs, path, pinned); err != nil {
			if errors.Is(err, fsutil.ErrTakeAsideVanished) {
				dirsToCheck[filepath.Dir(path)] = true
				continue
			}
			logging.Debugf("cleanupGeneratedFiles: pending delete %s could not be removed identity-verified — retained: %v", path, err)
			continue
		}
		dirsToCheck[filepath.Dir(path)] = true
	}

	// Execute MoveBack (no-replace for move-mode because PlannedDeletes hashing
	// creates a TOCTOU gap after the vacancy probe; delete-only for non-move modes).
	for _, fm := range gf.MoveBack {
		if fm.NewPath == op.NewPath && fm.OriginalPath == op.OriginalPath {
			continue // already reverted by primary move leg
		}
		if !moveMode {
			if err := fs.Remove(fm.NewPath); err != nil && !os.IsNotExist(err) {
				logging.Debugf("cleanupGeneratedFiles: failed to delete copy-installed artifact %s (original at %s retained): %v", fm.NewPath, fm.OriginalPath, err)
			}
		} else if renameSuppressed[fm.NewPath] {
			logging.Debugf("cleanupGeneratedFiles: move-back %s → %s suppressed — the original still exists (the move intent was never consumed or the source reappeared); the destination, pinned or not, is retained alongside it", fm.NewPath, fm.OriginalPath)
		} else if err := recoverPublicationMove(fs, fm); err != nil {
			if fsutil.PublishRefusal(err) {
				logging.Debugf("cleanupGeneratedFiles: move-back %s → %s suppressed by the atomic no-replace leg — an occupant claimed the original path after the vacancy probe (or the volume cannot express no-replace); both objects retained byte-intact: %v", fm.NewPath, fm.OriginalPath, err)
			} else {
				logging.Debugf("cleanupGeneratedFiles: failed to move back %s → %s: %v", fm.NewPath, fm.OriginalPath, err)
			}
		}
		dirsToCheck[filepath.Dir(fm.NewPath)] = true
	}
	// Clean up empty parent directories left behind after file deletion/move.
	// Validate each directory is inside the batch tree before removing.
	batchRoot := filepath.Clean(stopAt)
	for dir := range dirsToCheck {
		cleanDir := filepath.Clean(dir)
		boundary := batchRoot
		if gf.PrimaryResident && !isDescendant(cleanDir, boundary) {
			boundary = residentCleanupAliasBoundary(fs, cleanDir, boundary)
		}
		if boundary == "" || !isDescendant(cleanDir, boundary) {
			logging.Warnf("Skipping cleanup of directory %q: outside batch root %q", cleanDir, batchRoot)
			continue
		}
		cleanupEmptyDirDownwardFS(fs, cleanDir, boundary)
	}
}

// isDescendant checks if path is inside parentDir (or equal to it).
// Returns true if path has parentDir as a prefix when both are cleaned.
func isDescendant(path string, parentDir string) bool {
	normPath := filepath.ToSlash(filepath.Clean(path))
	normParent := filepath.ToSlash(filepath.Clean(parentDir))
	if normPath == normParent {
		return true
	}
	if len(normPath) > len(normParent) && normPath[:len(normParent)+1] == normParent+"/" {
		return true
	}
	return false
}

// cleanupEmptyDirDownwardFS removes empty directories walking up to stopAt.
func cleanupEmptyDirDownwardFS(fs afero.Fs, dirPath string, stopAt string) {
	current := filepath.Clean(dirPath)
	stop := filepath.Clean(stopAt)

	for {
		entries, err := afero.ReadDir(fs, current)
		if err != nil {
			return
		}
		if len(entries) > 0 {
			return
		}
		if current == stop {
			return
		}
		if err := fs.Remove(current); err != nil {
			return
		}
		parent := filepath.Dir(current)
		if parent == current || parent == "." || parent == "/" || parent == filepath.VolumeName(current)+string(filepath.Separator) {
			return
		}
		current = parent
	}
}

// revertOperations processes a slice of operations using the given revert function,
// tracking per-operation outcomes. Each operation is processed independently
// (best-effort: individual failures don't abort the batch). Returns the ordered
// list of per-operation results.
func (r *Reverter) revertOperations(ctx context.Context, ops []models.BatchFileOperation, revertFn func(ctx context.Context, op *models.BatchFileOperation) (*RevertFileResult, error)) []RevertFileResult {
	// DestSeq is only comparable per destination, so iterate to a fixpoint:
	// order rejections retry as long as a pass reverts or consumes entries.
	remaining := append([]models.BatchFileOperation(nil), ops...)
	var outcomes []RevertFileResult
	for {
		sort.SliceStable(remaining, func(i, j int) bool {
			return maxJournalSeq(&remaining[i]) > maxJournalSeq(&remaining[j])
		})
		progressed := false
		var retryNext []models.BatchFileOperation
		for i := range remaining {
			op := &remaining[i]
			// Count journal consumption as progress so skipped blockers still unwind chains.
			journaledBefore := len(mustJournal(op))
			res, sysErr := revertFn(ctx, op)
			if journaledAfter := len(mustJournal(op)); journaledAfter < journaledBefore {
				progressed = true
			}
			if sysErr != nil {
				outcomes = append(outcomes, RevertFileResult{
					OperationID:  op.ID,
					MovieID:      op.MovieID,
					OriginalPath: op.OriginalPath,
					NewPath:      op.NewPath,
					Outcome:      models.RevertOutcomeFailed,
					Error:        sysErr.Error(),
				})
				continue
			}
			if res.orderRetryable {
				retryNext = append(retryNext, *op)
				continue
			}
			outcomes = append(outcomes, *res)
			if res.Outcome == models.RevertOutcomeReverted {
				progressed = true
			}
		}
		if len(retryNext) == 0 {
			break
		}
		if !progressed {
			// No blocker reverted this pass — re-run once so the standing
			// rejection is reported as a normal (final) outcome.
			for i := range retryNext {
				op := &retryNext[i]
				res, sysErr := revertFn(ctx, op)
				if sysErr != nil {
					outcomes = append(outcomes, RevertFileResult{OperationID: op.ID, MovieID: op.MovieID, OriginalPath: op.OriginalPath, NewPath: op.NewPath, Outcome: models.RevertOutcomeFailed, Error: sysErr.Error()})
					continue
				}
				res.orderRetryable = false
				outcomes = append(outcomes, *res)
			}
			break
		}
		remaining = retryNext
	}
	return outcomes
}

// mustJournal optimistically parses an op's replacement journal (zero on
// malformed/absent).
func mustJournal(op *models.BatchFileOperation) []models.ReplacementEntry {
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	if err != nil {
		return nil
	}
	return gf.Replacements
}

// summarizeOutcomes computes aggregate succeeded/skipped/failed counts from
// per-operation outcomes.
func summarizeOutcomes(outcomes []RevertFileResult) (succeeded, skipped, failed int) {
	for _, o := range outcomes {
		switch o.Outcome {
		case models.RevertOutcomeReverted:
			succeeded++
		case models.RevertOutcomeSkipped:
			skipped++
		case models.RevertOutcomeFailed:
			failed++
		}
	}
	return
}

// collectDestRoots extracts destination root directories from operations for
// batch-level empty-dir cleanup after revert.
func collectDestRoots(ops []models.BatchFileOperation) map[string]bool {
	destRoots := make(map[string]bool)
	for i := range ops {
		if !ops[i].InPlaceRenamed && ops[i].NewPath != "" {
			destRoots[filepath.Dir(filepath.Dir(ops[i].NewPath))] = true
		}
	}
	return destRoots
}

// RevertBatch reverts all operations in a batch using best-effort processing
// and sweeps empty destination directories when all operations succeed.
func (r *Reverter) RevertBatch(ctx context.Context, batchJobID string) (*RevertBatchResult, error) {
	ops, err := r.batchFileOpRepo.FindByBatchJobID(ctx, batchJobID)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch batch operations: %w", err)
	}

	if len(ops) == 0 {
		return nil, ErrNoOperationsFound
	}

	// Skip terminal reverted and no-op rows; an all-noop batch succeeds empty.
	var processable []models.BatchFileOperation
	revertedCount := 0
	noopCount := 0
	for i := range ops {
		switch ops[i].RevertStatus {
		case models.RevertStatusReverted:
			revertedCount++
		case models.RevertStatusNoOp:
			noopCount++
		case models.RevertStatusApplied, models.RevertStatusFailed:
			processable = append(processable, ops[i])
		}
	}

	// If no processable ops, determine which result/error to return
	if len(processable) == 0 {
		if revertedCount > 0 {
			return nil, ErrBatchAlreadyReverted
		}
		if noopCount > 0 {
			return &RevertBatchResult{}, nil
		}
		return nil, ErrNoOperationsFound
	}

	return r.revertSelectedOperations(ctx, processable), nil
}

// RevertScrape reverts only the operations for movieID within a batch.
func (r *Reverter) RevertScrape(ctx context.Context, batchJobID string, movieID string) (*RevertBatchResult, error) {
	ops, err := r.batchFileOpRepo.FindByBatchJobID(ctx, batchJobID)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch batch operations: %w", err)
	}

	if len(ops) == 0 {
		return nil, ErrNoOperationsFound
	}

	// Filter to matching movieID AND processable status
	var matching []models.BatchFileOperation
	var matchedCount, noopMatching, revertedMatching int
	for i := range ops {
		if ops[i].MovieID != movieID {
			continue
		}
		matchedCount++
		// No-op rows are terminal and yield a success-shaped empty result.
		switch ops[i].RevertStatus {
		case models.RevertStatusNoOp:
			noopMatching++
		case models.RevertStatusReverted:
			revertedMatching++
		case models.RevertStatusApplied, models.RevertStatusFailed:
			matching = append(matching, ops[i])
		}
	}

	if len(matching) == 0 {
		if noopMatching > 0 {
			return &RevertBatchResult{}, nil
		}
		// Only report a repeat when every matching row was actually reverted.
		// Unrelated and unknown states retain their existing verdicts.
		if matchedCount > 0 && revertedMatching == matchedCount {
			return nil, ErrBatchAlreadyReverted
		}
		return nil, &movieOperationsNotFoundError{movieID: movieID, batchJobID: batchJobID}
	}

	return r.revertSelectedOperations(ctx, matching), nil
}

type movieOperationsNotFoundError struct {
	movieID    string
	batchJobID string
}

func (e *movieOperationsNotFoundError) Error() string {
	return fmt.Sprintf("no processable operations found for movie %s in batch %s", e.movieID, e.batchJobID)
}

func (e *movieOperationsNotFoundError) Unwrap() error {
	return ErrNoOperationsFound
}

// revertSelectedOperations runs the shared revert pipeline for a nonempty
// selection. Refresh only those IDs after the sweep: returned row order, status,
// and movie changes must not reselect or reorder the caller's work.
func (r *Reverter) revertSelectedOperations(ctx context.Context, selected []models.BatchFileOperation) *RevertBatchResult {
	r.sweepJournaledDestinations(ctx, selected)

	// Re-read rows after the sweep so we don't chase backups it already consumed.
	fresh, freshErr := r.batchFileOpRepo.FindByBatchJobID(ctx, selected[0].BatchJobID)
	if freshErr == nil {
		byID := make(map[uint]models.BatchFileOperation, len(fresh))
		for i := range fresh {
			byID[fresh[i].ID] = fresh[i]
		}
		for i := range selected {
			if freshRow, ok := byID[selected[i].ID]; ok {
				selected[i] = freshRow
			}
		}
	}

	outcomes := r.revertOperations(ctx, selected, r.revertFile)
	succeeded, skipped, failed := summarizeOutcomes(outcomes)

	// Sweep empty ancestors past destRoot; stops automatically at non-empty dirs.
	for dirPath := range successfulDestRoots(selected, outcomes) {
		r.fsReverter.cleanupEmptyDir(filepath.Clean(dirPath), "")
	}

	return &RevertBatchResult{
		Total:     len(selected),
		Succeeded: succeeded,
		Skipped:   skipped,
		Failed:    failed,
		Outcomes:  outcomes,
	}
}

// admitUndo runs inside the existing whole-operation Undo lock. Its durable
// monotonic marker also arbitrates with publication in another process. Retried
// Undo remains admitted; failed/skipped attempts must never reopen publication.
func (r *Reverter) admitUndo(ctx context.Context, op *models.BatchFileOperation) error {
	return admitOperationUndo(ctx, r.batchFileOpRepo, op)
}

func admitOperationUndo(ctx context.Context, repo database.BatchFileOperationRepositoryInterface, op *models.BatchFileOperation) error {
	err := repo.UpdateJournalInTx(ctx, op.ID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		ledger, err := models.ParseGeneratedFiles(current.GeneratedFiles)
		if err != nil {
			return models.GeneratedFilesJSON{}, false, err
		}
		if ledger.SuccessfulUndoDisabled() {
			return models.GeneratedFilesJSON{}, false, fmt.Errorf("undo was disabled when this operation started; successful output cannot be reverted")
		}
		if ledger.PublicationPending {
			return models.GeneratedFilesJSON{}, false, fmt.Errorf("resident publication reconciliation is pending; manual recovery required")
		}
		if current.RevertStatus == models.RevertStatusReverted || current.RevertStatus == models.RevertStatusNoOp {
			return ledger, false, nil
		}
		persist := !ledger.UndoStarted
		ledger.UndoStarted = true
		return ledger, persist, nil
	})
	if err != nil {
		return err
	}
	// Admission excludes every Apply writer before we refresh metadata. A read
	// taken before waiting for the transaction could still contain old paths.
	fresh, err := repo.FindByID(ctx, op.ID)
	if err != nil {
		return fmt.Errorf("reload admitted Undo operation: %w", err)
	}
	if fresh == nil {
		return fmt.Errorf("reload admitted Undo operation: row not found")
	}
	*op = *fresh
	return nil
}

// Failed admission must not escape through batch-level ancestor cleanup. A
// successful sibling can share an ancestor with a held operation, so defer the
// entire optional ancestor sweep whenever any operation remains unresolved.
func successfulDestRoots(ops []models.BatchFileOperation, outcomes []RevertFileResult) map[string]bool {
	for _, outcome := range outcomes {
		if outcome.Outcome != models.RevertOutcomeReverted {
			return nil
		}
	}
	return collectDestRoots(ops)
}
