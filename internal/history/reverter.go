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
type BatchReverter interface {
	RevertBatch(ctx context.Context, batchJobID string) (*RevertBatchResult, error)
	RevertScrape(ctx context.Context, batchJobID string, movieID string) (*RevertBatchResult, error)
}

// RevertBatchResult summarizes the outcome of a batch-level revert.
type RevertBatchResult struct {
	Total     int
	Succeeded int
	Skipped   int
	Failed    int
	Outcomes  []RevertFileResult
}

// RevertFileResult records a per-operation revert outcome with reason tracking.
type RevertFileResult struct {
	OperationID  uint
	MovieID      string
	OriginalPath string
	NewPath      string
	Outcome      models.RevertOutcomeEnum
	Reason       models.RevertReasonEnum
	Error        string

	orderRetryable bool
}

var (
	// ErrBatchAlreadyReverted is returned when a batch or operation is already reverted.
	ErrBatchAlreadyReverted = errors.New("batch already reverted")
	// ErrNoOperationsFound is returned when no operations exist for the given batch.
	ErrNoOperationsFound = errors.New("no operations found for batch")

	canonicalizeNFOPathFunc = fsutil.CanonicalizePath
)

type fileSystemReverter interface {
	revertPrimaryFile(ctx context.Context, op *models.BatchFileOperation) (*RevertFileResult, error)
	cleanupGeneratedFiles(op *models.BatchFileOperation, stopAt string)
	cleanupEmptyDir(dirPath string, stopAt string)
	restoreNFO(ctx context.Context, op *models.BatchFileOperation, hardFailure bool) (string, *RevertFileResult)
}

// Reverter handles reverting file organization operations.
type Reverter struct {
	fs              afero.Fs
	batchFileOpRepo database.BatchFileOperationRepositoryInterface
	fsReverter      fileSystemReverter
	sweeper         *ReplacementSweeper
}

func newRevertFileResult(op *models.BatchFileOperation, outcome models.RevertOutcomeEnum, reason models.RevertReasonEnum, errMsg string) *RevertFileResult {
	return &RevertFileResult{
		OperationID:  op.ID,
		MovieID:      op.MovieID,
		OriginalPath: op.OriginalPath,
		NewPath:      op.NewPath,
		Outcome:      outcome,
		Reason:       reason,
		Error:        errMsg,
	}
}

func failRevert(ctx context.Context, batchFileOpRepo database.BatchFileOperationRepositoryInterface, op *models.BatchFileOperation, reason models.RevertReasonEnum, errMsg string) *RevertFileResult {
	if dbErr := batchFileOpRepo.UpdateRevertStatus(ctx, op.ID, models.RevertStatusFailed); dbErr != nil {
		logging.Warnf("Failed to update revert status for op %d: %v", op.ID, dbErr)
	}
	return newRevertFileResult(op, models.RevertOutcomeFailed, reason, errMsg)
}

func (r *Reverter) skipRevert(op *models.BatchFileOperation, reason models.RevertReasonEnum) *RevertFileResult {
	return newRevertFileResult(op, models.RevertOutcomeSkipped, reason, "")
}

// NewReverter creates a new Reverter with the given filesystem and repository.
func NewReverter(fs afero.Fs, batchFileOpRepo database.BatchFileOperationRepositoryInterface) *Reverter {
	r := &Reverter{fs: fs, batchFileOpRepo: batchFileOpRepo, fsReverter: &aferoFSReverter{fs: fs, batchFileOpRepo: batchFileOpRepo}}
	if fs != nil && batchFileOpRepo != nil {
		r.sweeper = NewReplacementSweeper(fs, batchFileOpRepo)
	}
	return r
}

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

type operationRevertLockRegistry struct {
	registry *fsutil.KeyedLockRegistry
	mu       sync.Mutex
	active   map[string]int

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

var revertOperationLocks = newOperationRevertLockRegistry()

func (r *Reverter) revertFile(ctx context.Context, op *models.BatchFileOperation) (*RevertFileResult, error) {
	release, _ := revertOperationLocks.acquire(fmt.Sprintf("rev-op:%d", op.ID))
	defer release()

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

	if err := r.admitUndo(ctx, op); err != nil {
		return primaryUndoFailure(op, err), nil
	}
	if result, err := r.guardDoubleRevert(ctx, op); result != nil || err != nil {
		return result, err
	}

	residentDirectoryRestored := false
	ledgerBefore, _ := models.ParseGeneratedFiles(op.GeneratedFiles)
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
	hydratedPendingIntent := false
	if op.NewPath == "" && op.OperationType == models.OperationTypeMove {
		pendingMoveIntentAnchor(op)
		hydratedPendingIntent = op.NewPath != ""
	}

	r.recoverInPlaceMoveAnchor(op)

	primaryUndoComplete := false
	if ledger, err := models.ParseGeneratedFiles(op.GeneratedFiles); err == nil && ledger.PrimaryUndo != nil {
		if err := checkPublicationRecovery(r.fs, ledger, false); err != nil {
			return primaryUndoFailure(op, err), nil
		}
		if err := resumePrimaryUndo(ctx, r.fs, r.batchFileOpRepo, op, ledger.PrimaryUndo); err != nil {
			return primaryUndoFailure(op, err), nil
		}
		primaryUndoComplete = true
	}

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

	if !primaryUndoComplete && hydratedPendingIntent && op.OperationType == models.OperationTypeMove {
		_, dstErr := r.fs.Stat(op.NewPath)
		_, srcErr := lstatRestoreSource(r.fs, op.OriginalPath)
		if os.IsNotExist(dstErr) && srcErr == nil {
			if primaryReplacement {
				if res := r.restorePrimaryReplacementJournal(ctx, op, restored); res != nil {
					return res, nil
				}
			}
			if uerr := r.batchFileOpRepo.UpdateRevertStatus(ctx, op.ID, models.RevertStatusNoOp); uerr != nil {
				return failRevert(ctx, r.batchFileOpRepo, op, models.RevertReasonUnexpectedPathState, fmt.Sprintf("settle unexecuted pending intent for op %d: %v", op.ID, uerr)), nil
			}
			op.RevertStatus = models.RevertStatusNoOp
			return r.skipRevert(op, models.RevertReasonAnchorMissing), nil
		}
		if dstErr == nil && srcErr == nil {
			return failRevert(ctx, r.batchFileOpRepo, op, models.RevertReasonDestinationConflict, fmt.Sprintf("pending move intent retains both copies: source path %s is occupied (destination conflict)", op.OriginalPath)), nil
		}
	}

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

	result := newRevertFileResult(op, models.RevertOutcomeReverted, "", "")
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
	switch op.RevertStatus {
	case models.RevertStatusReverted, models.RevertStatusNoOp:
		return nil, ErrBatchAlreadyReverted
	case models.RevertStatusApplied, models.RevertStatusFailed:
		return nil, nil
	default:
		return nil, fmt.Errorf("operation has unexpected revert status: %s", op.RevertStatus)
	}
}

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

type revertPrimaryPaths struct {
	SourcePath      string
	TargetDir       string
	OriginalDirPath string
	CurrentDir      string
	DestRoot        string
}

func computeRevertPrimaryPaths(op *models.BatchFileOperation) revertPrimaryPaths {
	paths := revertPrimaryPaths{
		SourcePath: op.NewPath,
		TargetDir:  filepath.Dir(op.OriginalPath),
		DestRoot:   filepath.Dir(filepath.Dir(op.NewPath)),
	}
	if op.InPlaceRenamed && op.OriginalDirPath != "" {
		paths.SourcePath = filepath.Join(op.OriginalDirPath, filepath.Base(op.NewPath))
		paths.OriginalDirPath = op.OriginalDirPath
		paths.CurrentDir = filepath.Dir(op.NewPath)
	}
	return paths
}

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

func revertRenameFailureReason(err error) models.RevertReasonEnum {
	if os.IsPermission(err) {
		return models.RevertReasonAccessDenied
	}
	return models.RevertReasonUnexpectedPathState
}

func hasRevertDestConflict(fs afero.Fs, src, dst string) bool {
	dstInfo, err := lstatRestoreSource(fs, dst)
	return err == nil && !isCaseOnlySelfAlias(fs, src, dst, dstInfo)
}

func revertPrimaryFileFS(ctx context.Context, fs afero.Fs, batchFileOpRepo database.BatchFileOperationRepositoryInterface, op *models.BatchFileOperation, cleanupDirFn func(dirPath, stopAt string)) (*RevertFileResult, error) {
	paths := computeRevertPrimaryPaths(op)

	if op.InPlaceRenamed && op.OriginalDirPath != "" {
		if hasRevertDestConflict(fs, paths.CurrentDir, paths.OriginalDirPath) {
			return failRevert(ctx, batchFileOpRepo, op, models.RevertReasonDestinationConflict, fmt.Sprintf("directory %s already exists (destination conflict)", paths.OriginalDirPath)), nil
		}

		if err := fs.Rename(paths.CurrentDir, paths.OriginalDirPath); err != nil {
			return failRevert(ctx, batchFileOpRepo, op, revertRenameFailureReason(err), fmt.Sprintf("failed to rename directory back: %v", err)), nil
		}

		if filepath.Clean(paths.SourcePath) != filepath.Clean(op.OriginalPath) {
			rollbackDir := func() {
				if rbErr := fs.Rename(paths.OriginalDirPath, paths.CurrentDir); rbErr != nil {
					logging.Warnf("failed to roll back directory rename %s -> %s: %v", paths.OriginalDirPath, paths.CurrentDir, rbErr)
				}
			}
			if hasRevertDestConflict(fs, paths.SourcePath, op.OriginalPath) {
				rollbackDir()
				return failRevert(ctx, batchFileOpRepo, op, models.RevertReasonDestinationConflict, fmt.Sprintf("file %s already exists (destination conflict)", op.OriginalPath)), nil
			}
			if err := fs.MkdirAll(paths.TargetDir, config.DirPerm); err != nil {
				rollbackDir()
				return failRevert(ctx, batchFileOpRepo, op, models.RevertReasonUnexpectedPathState, fmt.Sprintf("failed to create directory for file rename: %v", err)), nil
			}
			if err := fs.Rename(paths.SourcePath, op.OriginalPath); err != nil {
				rollbackDir()
				return failRevert(ctx, batchFileOpRepo, op, revertRenameFailureReason(err), fmt.Sprintf("failed to rename file within directory: %v", err)), nil
			}
		}
	} else {
		if hasRevertDestConflict(fs, paths.SourcePath, op.OriginalPath) {
			return failRevert(ctx, batchFileOpRepo, op, models.RevertReasonDestinationConflict, fmt.Sprintf("file %s already exists (destination conflict)", op.OriginalPath)), nil
		}

		targetDir := paths.TargetDir
		canonicalDir, err := fsutil.CanonicalizePath(targetDir)
		if err != nil {
			return failRevert(ctx, batchFileOpRepo, op, models.RevertReasonUnexpectedPathState, fmt.Sprintf("failed to canonicalize directory path: %v", err)), nil
		}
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
			return failRevert(ctx, batchFileOpRepo, op, revertRenameFailureReason(err), fmt.Sprintf("failed to revert move: %v", err)), nil
		}

		cleanupDirFn(filepath.Dir(op.NewPath), paths.DestRoot)
	}

	return nil, nil
}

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

	if filepath.IsAbs(op.OriginalPath) && filepath.VolumeName(op.OriginalPath) != "" &&
		filepath.VolumeName(nfoPath) == "" && os.IsPathSeparator(nfoPath[0]) {
		return "", failRevert(ctx, batchFileOpRepo, op, models.RevertReasonNFORestoreFailed, "NFO snapshot path has no volume; cannot safely restore a legacy native path")
	}

	if hardFailure {
		return restoreNFOHardFailure(ctx, fs, batchFileOpRepo, op, nfoPath)
	}
	return restoreNFOSoftFailure(fs, op, nfoPath)
}

func resolveNFOTargetPath(nfoDir, nfoPath string, canonicalize func(string) (string, error)) (string, string, error) {
	canonicalDir, err := canonicalize(nfoDir)
	if err != nil {
		return "", "", err
	}
	if filepath.IsAbs(nfoDir) {
		canonicalDir = filepath.Clean(nfoDir)
	}
	target := filepath.Join(canonicalDir, filepath.Base(nfoPath))
	if !filepath.IsAbs(nfoDir) {
		target = fsutil.NormalizePath(target)
	}
	return canonicalDir, target, nil
}

func writeNFOSnapshot(fs afero.Fs, dir, path, content string, ignoreMkdirErr bool) (mkdirErr, writeErr error) {
	if err := fs.MkdirAll(dir, config.DirPerm); err != nil && !ignoreMkdirErr {
		return err, nil
	}
	return nil, afero.WriteFile(fs, path, []byte(content), config.FilePerm)
}

func restoreNFOHardFailure(ctx context.Context, fs afero.Fs, batchFileOpRepo database.BatchFileOperationRepositoryInterface, op *models.BatchFileOperation, nfoPath string) (string, *RevertFileResult) {
	canonicalNfoDir, canonicalNfoPath, err := resolveNFOTargetPath(filepath.Dir(nfoPath), nfoPath, canonicalizeNFOPathFunc)
	if err != nil {
		return "", failRevert(ctx, batchFileOpRepo, op, models.RevertReasonNFORestoreFailed, fmt.Sprintf("failed to canonicalize NFO path: %v", err))
	}
	mkdirErr, writeErr := writeNFOSnapshot(fs, canonicalNfoDir, canonicalNfoPath, op.NFOSnapshot, false)
	if mkdirErr != nil {
		return "", failRevert(ctx, batchFileOpRepo, op, models.RevertReasonNFORestoreFailed, fmt.Sprintf("failed to create NFO directory: %v", mkdirErr))
	}
	if writeErr != nil {
		return "", failRevert(ctx, batchFileOpRepo, op, models.RevertReasonNFORestoreFailed, fmt.Sprintf("failed to restore NFO: %v", writeErr))
	}
	return "", nil
}

func restoreNFOSoftFailure(fs afero.Fs, op *models.BatchFileOperation, nfoPath string) (string, *RevertFileResult) {
	nfoDir := filepath.Dir(op.OriginalPath)
	canonicalNfoDir, restorePath, err := resolveNFOTargetPath(nfoDir, nfoPath, canonicalizeNFOPathFunc)
	if err != nil {
		logging.Warnf("restoreNFOSoftFailure: failed to resolve absolute path for %q: %v", nfoDir, err)
		canonicalNfoDir = filepath.Clean(nfoDir)
		restorePath = filepath.Join(canonicalNfoDir, filepath.Base(nfoPath))
		if !filepath.IsAbs(nfoDir) {
			restorePath = fsutil.NormalizePath(restorePath)
		}
	}
	if _, writeErr := writeNFOSnapshot(fs, canonicalNfoDir, restorePath, op.NFOSnapshot, true); writeErr != nil {
		logging.Warnf("Failed to restore NFO for op %d: %v (move-mode: treating as warning)", op.ID, writeErr)
		return fmt.Sprintf("NFO restore failed: %v", writeErr), nil
	}
	return "", nil
}

func cleanupEmptyDirFS(fs afero.Fs, dirPath string, stopAt string) {
	current := filepath.Clean(dirPath)
	stop := filepath.Clean(stopAt)

	for current != "" && current != "." && current != "/" && current != filepath.ToSlash(filepath.VolumeName(current)+"/") && current != stop {
		parent := filepath.Dir(current)
		if parent == current {
			return
		}
		if !fsutil.TryRemoveEmptyDir(fs, current) {
			return
		}
		current = parent
	}
}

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
		remapLedgerPaths(&gf, func(path string) string {
			if path == "" {
				return path
			}
			rel, err := filepath.Rel(currentDir, path)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return path
			}
			return filepath.Join(op.OriginalDirPath, rel)
		}, false)
	}
	dirsToCheck := make(map[string]bool)
	for _, path := range gf.Delete {
		if err := fs.Remove(path); err != nil && !os.IsNotExist(err) {
			logging.Debugf("cleanupGeneratedFiles: failed to remove %s: %v", path, err)
		}
		dirsToCheck[filepath.Dir(path)] = true
	}
	moveBackTargets := make(map[string]bool, len(gf.MoveBack))
	for _, fm := range gf.MoveBack {
		moveBackTargets[fm.NewPath] = true
	}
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
	for _, entry := range gf.PlannedDeletes {
		if !moveBackTargets[entry.Path] && cleanPlannedDeleteEntry(fs, entry) {
			dirsToCheck[filepath.Dir(entry.Path)] = true
		}
	}

	for _, fm := range gf.MoveBack {
		if fm.NewPath == op.NewPath && fm.OriginalPath == op.OriginalPath {
			continue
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

func cleanPlannedDeleteEntry(fs afero.Fs, entry models.DeleteEntry) bool {
	path := entry.Path
	info, lstatErr := lstatRestoreSource(fs, path)
	if os.IsNotExist(lstatErr) {
		return true
	}
	if lstatErr != nil {
		logging.Debugf("cleanupGeneratedFiles: pending delete probe failed for %s: %v", path, lstatErr)
		return false
	}
	unlinkAndCheck := func(err error, label string) bool {
		if err == nil || errors.Is(err, fsutil.ErrTakeAsideVanished) {
			return true
		}
		logging.Debugf("cleanupGeneratedFiles: pending %s delete %s could not be removed verified — retained: %v", label, path, err)
		return false
	}
	switch {
	case entry.LinkTarget != "":
		if info.Mode()&os.ModeSymlink == 0 {
			logging.Debugf("cleanupGeneratedFiles: pending symlink delete %s is not the pinned link object (mode %v) — retained", path, info.Mode())
			return false
		}
		return unlinkAndCheck(fsutil.UnlinkSymlinkVerified(fs, path, entry.LinkTarget), "symlink")
	case entry.SHA256 == "" && entry.HasIdentityPin():
		if !info.Mode().IsRegular() {
			logging.Debugf("cleanupGeneratedFiles: pending identity delete %s is not a regular file (mode %v) — retained", path, info.Mode())
			return false
		}
		if entry.IdentityStrong {
			dev, ino, ok := fsutil.BoundObjectIdentity(fs, path, info)
			if !ok || dev != entry.IdentityDev || ino != entry.IdentityIno {
				logging.Debugf("cleanupGeneratedFiles: pending identity delete %s failed strong identity check — retained", path)
				return false
			}
		}
		if info.Size() != entry.IdentitySize || info.ModTime().Unix() != entry.IdentityModUnix {
			logging.Debugf("cleanupGeneratedFiles: pending identity delete %s no longer matches the pinned identity tuple — retained", path)
			return false
		}
		return unlinkAndCheck(fsutil.UnlinkVerified(fs, path, info), "identity")
	case entry.SHA256 == "" && entry.CopyPartialSHA256 != "":
		logging.Debugf("cleanupGeneratedFiles: pending interim copy delete %s carries no sealed full digest — retained", path)
		return false
	default:
		if !info.Mode().IsRegular() {
			logging.Debugf("cleanupGeneratedFiles: pending delete %s is not the pinned regular file (mode %v) — retained", path, info.Mode())
			return false
		}
		file, openErr := fs.Open(path)
		if os.IsNotExist(openErr) {
			return true
		}
		if openErr != nil {
			logging.Debugf("cleanupGeneratedFiles: pending delete probe failed for %s: %v", path, openErr)
			return false
		}
		pinned, pinnedErr := file.Stat()
		h := sha256.New()
		_, copyErr := io.Copy(h, file)
		closeErr := file.Close()
		if pinnedErr != nil || copyErr != nil || closeErr != nil {
			logging.Debugf("cleanupGeneratedFiles: pending delete digest failed for %s: %v/%v/%v", path, pinnedErr, copyErr, closeErr)
			return false
		}
		if hex.EncodeToString(h.Sum(nil)) != strings.ToLower(entry.SHA256) {
			logging.Debugf("cleanupGeneratedFiles: pending delete %s no longer carries the pinned bytes — retained", path)
			return false
		}
		return unlinkAndCheck(fsutil.UnlinkVerified(fs, path, pinned), "digest")
	}
}

func isDescendant(path string, parentDir string) bool {
	normPath := filepath.ToSlash(filepath.Clean(path))
	normParent := filepath.ToSlash(filepath.Clean(parentDir))
	return normPath == normParent || strings.HasPrefix(normPath, normParent+"/")
}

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

func (r *Reverter) revertOperations(ctx context.Context, ops []models.BatchFileOperation, revertFn func(ctx context.Context, op *models.BatchFileOperation) (*RevertFileResult, error)) []RevertFileResult {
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
			journaledBefore := len(mustJournal(op))
			res, sysErr := revertFn(ctx, op)
			if journaledAfter := len(mustJournal(op)); journaledAfter < journaledBefore {
				progressed = true
			}
			if sysErr != nil {
				outcomes = append(outcomes, *newRevertFileResult(op, models.RevertOutcomeFailed, "", sysErr.Error()))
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
			for i := range retryNext {
				op := &retryNext[i]
				res, sysErr := revertFn(ctx, op)
				if sysErr != nil {
					outcomes = append(outcomes, *newRevertFileResult(op, models.RevertOutcomeFailed, "", sysErr.Error()))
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

func mustJournal(op *models.BatchFileOperation) []models.ReplacementEntry {
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	if err != nil {
		return nil
	}
	return gf.Replacements
}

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

func collectDestRoots(ops []models.BatchFileOperation) map[string]bool {
	destRoots := make(map[string]bool)
	for i := range ops {
		if !ops[i].InPlaceRenamed && ops[i].NewPath != "" {
			destRoots[filepath.Dir(filepath.Dir(ops[i].NewPath))] = true
		}
	}
	return destRoots
}

func partitionRevertableOps(ops []models.BatchFileOperation, movieID string) (processable []models.BatchFileOperation, matched, reverted, noop int) {
	for i := range ops {
		if movieID != "" && ops[i].MovieID != movieID {
			continue
		}
		matched++
		switch ops[i].RevertStatus {
		case models.RevertStatusReverted:
			reverted++
		case models.RevertStatusNoOp:
			noop++
		case models.RevertStatusApplied, models.RevertStatusFailed:
			processable = append(processable, ops[i])
		}
	}
	return processable, matched, reverted, noop
}

func (r *Reverter) fetchBatchOps(ctx context.Context, batchJobID string) ([]models.BatchFileOperation, error) {
	ops, err := r.batchFileOpRepo.FindByBatchJobID(ctx, batchJobID)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch batch operations: %w", err)
	}
	if len(ops) == 0 {
		return nil, ErrNoOperationsFound
	}
	return ops, nil
}

// RevertBatch reverts all operations in a batch using best-effort processing and sweeps empty destination directories when all operations succeed.
func (r *Reverter) RevertBatch(ctx context.Context, batchJobID string) (*RevertBatchResult, error) {
	ops, err := r.fetchBatchOps(ctx, batchJobID)
	if err != nil {
		return nil, err
	}
	processable, _, revertedCount, noopCount := partitionRevertableOps(ops, "")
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
	ops, err := r.fetchBatchOps(ctx, batchJobID)
	if err != nil {
		return nil, err
	}
	matching, matchedCount, revertedMatching, noopMatching := partitionRevertableOps(ops, movieID)
	if len(matching) == 0 {
		if noopMatching > 0 {
			return &RevertBatchResult{}, nil
		}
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

func (r *Reverter) revertSelectedOperations(ctx context.Context, selected []models.BatchFileOperation) *RevertBatchResult {
	r.sweepJournaledDestinations(ctx, selected)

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

func (r *Reverter) admitUndo(ctx context.Context, op *models.BatchFileOperation) error {
	return admitOperationUndo(ctx, r.batchFileOpRepo, op)
}

func admitOperationUndo(ctx context.Context, repo database.BatchFileOperationRepositoryInterface, op *models.BatchFileOperation) error {
	err := updateParsedJournal(ctx, repo, op.ID, func(current *models.BatchFileOperation, ledger models.GeneratedFilesJSON) (models.GeneratedFilesJSON, bool, error) {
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

func successfulDestRoots(ops []models.BatchFileOperation, outcomes []RevertFileResult) map[string]bool {
	for _, outcome := range outcomes {
		if outcome.Outcome != models.RevertOutcomeReverted {
			return nil
		}
	}
	return collectDestRoots(ops)
}
