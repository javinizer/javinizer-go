package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
)

// nfoSnapshotResult holds the result of reading an NFO snapshot.
type nfoSnapshotResult struct {
	Content   string
	FoundPath string
}

// OperationID correlates a RevertLog record with an Apply operation.
type OperationID = string

// RevertLog is the seam for revert-history lifecycle.
// Begin writes the pre-mutation DB record before filesystem changes;
// CaptureSnapshot optionally records the existing NFO; Complete records the outcome.
type RevertLog interface {
	// Begin persists a pre-mutation record before any filesystem I/O.
	Begin(ctx context.Context, cmd ApplyCmd) (OperationID, error)

	// CaptureSnapshot reads the existing NFO and updates the revert record.
	// Failures are logged and ignored so Begin's record remains usable.
	CaptureSnapshot(ctx context.Context, opID OperationID, cmd ApplyCmd)

	// Complete records the post-Apply outcome (or marks failed when result is nil).
	Complete(ctx context.Context, opID OperationID, result *ApplyResult) error

	// CompleteFailed records a failed apply while retaining partial filesystem mutations.
	CompleteFailed(ctx context.Context, opID OperationID, result *ApplyResult) error

	// RecordMoveIntent journals a pending move before consuming the source without
	// touching completion columns.
	RecordMoveIntent(ctx context.Context, opID OperationID, originalPath, newPath string) error

	// ReconcileMoveIntents replaces pending MoveBack intents with confirmed outcomes.
	ReconcileMoveIntents(ctx context.Context, opID OperationID, keep []models.FileMove) error

	// ReconcileDeleteIntents replaces pending PlannedDeletes with confirmed installs.
	ReconcileDeleteIntents(ctx context.Context, opID OperationID, keep []string) error

	// RecordDeleteIntent journals hash-pinned delete intents before install without
	// touching completion columns.
	RecordDeleteIntent(ctx context.Context, opID OperationID, entries []models.DeleteEntry) error

	// FinalizeDeleteIntentCopyDigest upgrades an interim partial copy pin to the
	// teed full sha256. Unsealed interim rows are retained on recovery; missing or
	// already-sealed entries are idempotent no-ops.
	FinalizeDeleteIntentCopyDigest(ctx context.Context, opID OperationID, path, sha256 string) error

	// RecordReplacement journals a set-aside backup before new bytes install,
	// optionally stamping backupFacts in the same atomic write for ownership checks.
	RecordReplacement(ctx context.Context, opID OperationID, replacedPath, backupPath string, backupFacts ...models.ReplacementBackupFacts) error

	// ReleaseReplacement retracts a journal entry rolled back by the downloader.
	ReleaseReplacement(ctx context.Context, opID OperationID, replacedPath, backupPath string) error

	// MarkReplacementRestorePending marks an entry restore-pending with
	// models.RestorePendingKindRearmRefused after backup re-arm refusal.
	MarkReplacementRestorePending(ctx context.Context, opID OperationID, replacedPath, backupPath string) error

	// MarkReplacementRestorePendingKind marks an entry restore-pending with an
	// explicit routing kind (rearm-refused or clean); unknown kinds are rejected.
	MarkReplacementRestorePendingKind(ctx context.Context, opID OperationID, replacedPath, backupPath, kind string) error

	// ConfirmReplacement marks a journaled replacement installed.
	ConfirmReplacement(ctx context.Context, opID OperationID, replacedPath, backupPath string) error
}

// RevertLogConfig holds the configuration needed by dbRevertLog.
type RevertLogConfig struct {
	AllowRevert bool
	NFOCfg      *nfo.Config
}

// NewRevertLogConfig constructs a RevertLogConfig from its constituent fields.
func NewRevertLogConfig(allowRevert bool, nfoCfg *nfo.Config) *RevertLogConfig {
	return &RevertLogConfig{
		AllowRevert: allowRevert,
		NFOCfg:      nfoCfg,
	}
}

// ToNFONameConfig converts RevertLogConfig to nfo.NFONameConfig, filling in
// the caller-provided multipart fields.
func (c *RevertLogConfig) ToNFONameConfig(isMultiPart bool, partSuffix string, partNumber int) nfo.NFONameConfig {
	if c.NFOCfg != nil {
		return c.NFOCfg.ToNFONameConfig(isMultiPart, partSuffix, partNumber)
	}
	return nfo.NFONameConfig{
		IsMultiPart: isMultiPart,
		PartSuffix:  partSuffix,
		PartNumber:  partNumber,
	}
}

// noOpRevertLog is used when no repository or config is available.
type noOpRevertLog struct{}

func (noOpRevertLog) Begin(_ context.Context, _ ApplyCmd) (OperationID, error) {
	return "", nil
}

func (noOpRevertLog) CaptureSnapshot(_ context.Context, _ OperationID, _ ApplyCmd) {
}

func (noOpRevertLog) Complete(_ context.Context, _ OperationID, _ *ApplyResult) error {
	return nil
}

func (noOpRevertLog) RecordMoveIntent(context.Context, OperationID, string, string) error { return nil }

func (noOpRevertLog) RecordDeleteIntent(context.Context, OperationID, []models.DeleteEntry) error {
	return nil
}

func (noOpRevertLog) ReconcileMoveIntents(context.Context, OperationID, []models.FileMove) error {
	return nil
}

func (noOpRevertLog) ReconcileDeleteIntents(context.Context, OperationID, []string) error {
	return nil
}

func (noOpRevertLog) FinalizeDeleteIntentCopyDigest(context.Context, OperationID, string, string) error {
	return nil
}

func (noOpRevertLog) CompleteFailed(_ context.Context, _ OperationID, _ *ApplyResult) error {
	return nil
}

func (noOpRevertLog) RecordReplacement(_ context.Context, _ OperationID, _, _ string, _ ...models.ReplacementBackupFacts) error {
	return nil
}

func (noOpRevertLog) ReleaseReplacement(_ context.Context, _ OperationID, _, _ string) error {
	return nil
}

func (noOpRevertLog) MarkReplacementRestorePending(_ context.Context, _ OperationID, _, _ string) error {
	return nil
}

func (noOpRevertLog) MarkReplacementRestorePendingKind(_ context.Context, _ OperationID, _, _, _ string) error {
	return nil
}

func (noOpRevertLog) ConfirmReplacement(_ context.Context, _ OperationID, _, _ string) error {
	return nil
}

// dbRevertLog persists BatchFileOperation records via BatchFileOperationRepository.
type dbRevertLog struct {
	repo           database.BatchFileOperationRepositoryInterface
	cfg            *RevertLogConfig
	jobID          string
	fs             afero.Fs
	templateEngine template.EngineInterface
	resolveNFOPath func(baseDir string, movie *models.Movie, cfg nfo.NFONameConfig, videoFilePath string, engine template.EngineInterface) (string, []string)
	logger         logging.Logger
}

// NewDBRevertLog returns a RevertLog that persists batch file operation records through repo.
func NewDBRevertLog(repo database.BatchFileOperationRepositoryInterface, cfg *RevertLogConfig, jobID string, fs afero.Fs, templateEngine template.EngineInterface, logger logging.Logger) RevertLog {
	logger = resolveLogger(logger)
	return &dbRevertLog{repo: repo, cfg: cfg, jobID: jobID, fs: fs, templateEngine: templateEngine, resolveNFOPath: nfo.ResolveNFOPath, logger: logger}
}

func readNFOSnapshot(logger logging.Logger, fs afero.Fs, candidatePaths ...string) nfoSnapshotResult {
	for _, p := range candidatePaths {
		if p == "" {
			continue
		}
		canonical, err := fsutil.CanonicalizePath(p)
		if err != nil {
			continue
		}
		// Native absolute paths are I/O addresses, not volume-free virtual keys.
		if filepath.IsAbs(p) {
			canonical = filepath.Clean(p)
		}
		data, err := afero.ReadFile(fs, canonical)
		if err == nil {
			return nfoSnapshotResult{Content: string(data), FoundPath: canonical}
		}
		if !os.IsNotExist(err) {
			logger.Warnf("Failed to read NFO snapshot from %q: %v", canonical, err)
		}
	}
	return nfoSnapshotResult{}
}

func determineOperationType(moveFiles bool, linkMode organizer.LinkMode, isUpdateMode bool) models.OperationTypeEnum {
	if isUpdateMode {
		return models.OperationTypeUpdate
	}
	if !moveFiles && linkMode == organizer.LinkModeHard {
		return models.OperationTypeHardlink
	}
	if !moveFiles && linkMode == organizer.LinkModeSoft {
		return models.OperationTypeSymlink
	}
	if !moveFiles {
		return models.OperationTypeCopy
	}
	return models.OperationTypeMove
}

func newPreOrganizeRecord(batchJobID, movieID, originalPath, nfoSnapshot, nfoPath, originalDirPath string, operationType models.OperationTypeEnum, inPlaceRenamed bool) *models.BatchFileOperation {
	return &models.BatchFileOperation{
		BatchJobID:      batchJobID,
		MovieID:         movieID,
		OriginalPath:    originalPath,
		NewPath:         "",
		OperationType:   operationType,
		NFOSnapshot:     nfoSnapshot,
		NFOPath:         nfoPath,
		GeneratedFiles:  "",
		RevertStatus:    models.RevertStatusApplied,
		InPlaceRenamed:  inPlaceRenamed,
		OriginalDirPath: originalDirPath,
	}
}

// appendLedgerRoot adds root to the ledger's seeded discovery roots (dedup).
func appendLedgerRoot(raw, root string) string {
	if raw == "" {
		return models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{root}})
	}
	gf, err := models.ParseGeneratedFiles(raw)
	if err != nil {
		return raw
	}
	for _, r := range gf.Roots {
		if r == root {
			return raw
		}
	}
	gf.Roots = append(gf.Roots, root)
	data := models.MarshalLedgerJSON(gf)
	return data
}

// When promotePinnedDeletes is true (graduated outcomes/reconciles), armed
// MoveBack entries consume pending delete pins at the same path; when false
// (RecordMoveIntent), pins stay as crash-window proof until consumption.
func mergeReplacementLedgerIntents(priorRaw, newRaw string, promotePinnedDeletes bool) string {
	if priorRaw == "" {
		return newRaw
	}
	prior, err := models.ParseGeneratedFiles(priorRaw)
	if err != nil || (prior.UndoRetention == nil && prior.ApplyTerminal == nil && !prior.UndoStarted && !prior.PublicationPending && prior.DirectoryMove == nil && !prior.PrimaryResident && prior.PrimaryUndo == nil && len(prior.Replacements) == 0 && len(prior.Roots) == 0 && len(prior.MoveBack) == 0 && len(prior.Delete) == 0 && len(prior.PlannedDeletes) == 0) {
		return newRaw
	}
	if newRaw == "" {
		retained := prior.PlannedDeletes
		if promotePinnedDeletes && len(prior.MoveBack) > 0 {
			armed := make(map[string]bool, len(prior.MoveBack))
			for _, fm := range prior.MoveBack {
				armed[fm.NewPath] = true
			}
			kept := make([]models.DeleteEntry, 0, len(prior.PlannedDeletes))
			for _, pd := range prior.PlannedDeletes {
				if !armed[pd.Path] {
					kept = append(kept, pd)
				}
			}
			retained = kept
		}
		return models.MarshalLedgerJSON(models.GeneratedFilesJSON{UndoRetention: prior.UndoRetention, ApplyTerminal: prior.ApplyTerminal, UndoStarted: prior.UndoStarted, PublicationPending: prior.PublicationPending, DirectoryMove: prior.DirectoryMove, PrimaryUndo: prior.PrimaryUndo, PrimaryResident: prior.PrimaryResident, Replacements: prior.Replacements, Roots: prior.Roots, MoveBack: prior.MoveBack, Delete: prior.Delete, PlannedDeletes: retained})
	}
	fresh, err := models.ParseGeneratedFiles(newRaw)
	if err != nil {
		return newRaw
	}
	fresh.UndoRetention = prior.UndoRetention
	fresh.ApplyTerminal = prior.ApplyTerminal
	fresh.UndoStarted = fresh.UndoStarted || prior.UndoStarted
	fresh.PublicationPending = fresh.PublicationPending || prior.PublicationPending
	fresh.PrimaryResident = fresh.PrimaryResident || prior.PrimaryResident
	// A replaced NFO only keeps deletion ownership if an earlier create intent
	// existed; otherwise Undo would restore the backup and then delete it.
	keys := fsutil.NewDestKeyResolver()
	preexisting := make(map[string]bool, len(prior.Replacements))
	for _, replacement := range prior.Replacements {
		preexisting[keys.Key(replacement.Destination)] = true
	}
	for _, path := range prior.Delete {
		delete(preexisting, keys.Key(path))
	}
	for _, entry := range prior.PlannedDeletes {
		delete(preexisting, keys.Key(entry.Path))
	}
	deletes := fresh.Delete[:0]
	for _, path := range fresh.Delete {
		if !preexisting[keys.Key(path)] {
			deletes = append(deletes, path)
		}
	}
	fresh.Delete = deletes
	fresh.PrimaryUndo = prior.PrimaryUndo
	if fresh.DirectoryMove == nil {
		fresh.DirectoryMove = prior.DirectoryMove
	} else if prior.DirectoryMove != nil {
		for _, path := range prior.DirectoryMove.Locations {
			if !slices.Contains(fresh.DirectoryMove.Locations, path) {
				fresh.DirectoryMove.Locations = append(fresh.DirectoryMove.Locations, path)
			}
		}
	}
	fresh.Replacements = prior.Replacements
	if len(fresh.Roots) == 0 {
		fresh.Roots = prior.Roots
	}
	// Carry prior pending move intents forward, deduplicated by endpoint pair.
	for _, priorMB := range prior.MoveBack {
		dupe := false
		for _, freshMB := range fresh.MoveBack {
			if freshMB.OriginalPath == priorMB.OriginalPath && freshMB.NewPath == priorMB.NewPath {
				dupe = true
				break
			}
		}
		if !dupe {
			fresh.MoveBack = append(fresh.MoveBack, priorMB)
		}
	}
	for _, priorDel := range prior.Delete {
		dupe := false
		for _, freshDel := range fresh.Delete {
			if freshDel == priorDel {
				dupe = true
				break
			}
		}
		if !dupe {
			fresh.Delete = append(fresh.Delete, priorDel)
		}
	}
	moveBackTargets := make(map[string]bool, len(fresh.MoveBack))
	for _, freshMB := range fresh.MoveBack {
		moveBackTargets[freshMB.NewPath] = true
	}
	if len(moveBackTargets) > 0 {
		keptPinned := fresh.PlannedDeletes[:0]
		for _, freshPD := range fresh.PlannedDeletes {
			if !moveBackTargets[freshPD.Path] {
				keptPinned = append(keptPinned, freshPD)
			}
		}
		fresh.PlannedDeletes = keptPinned
	}
	// Retain hash-pinned PlannedDeletes not yet graduated into Delete or MoveBack.
	for _, priorPD := range prior.PlannedDeletes {
		if promotePinnedDeletes && moveBackTargets[priorPD.Path] {
			continue
		}
		graduated := false
		for _, freshDel := range fresh.Delete {
			if freshDel == priorPD.Path {
				graduated = true
				break
			}
		}
		if graduated {
			continue
		}
		dupe := false
		for _, freshPD := range fresh.PlannedDeletes {
			if freshPD.Path == priorPD.Path {
				dupe = true
				break
			}
		}
		if !dupe {
			fresh.PlannedDeletes = append(fresh.PlannedDeletes, priorPD)
		}
	}
	// Keep restored replacements user-owned across directory undo, except when
	// an earlier create/delete intent already owned that output.
	if fresh.DirectoryMove != nil {
		owned := make(map[string]bool, len(prior.Delete)+len(prior.PlannedDeletes))
		for _, path := range prior.Delete {
			owned[keys.Key(path)] = true
		}
		for _, entry := range prior.PlannedDeletes {
			owned[keys.Key(entry.Path)] = true
		}
		replaced := make(map[string]bool, len(fresh.Replacements))
		for _, entry := range fresh.Replacements {
			path := keys.Key(entry.Destination)
			replaced[path] = !owned[path]
		}
		fresh.Delete = slices.DeleteFunc(fresh.Delete, func(path string) bool { return replaced[keys.Key(path)] })
		fresh.PlannedDeletes = slices.DeleteFunc(fresh.PlannedDeletes, func(entry models.DeleteEntry) bool { return replaced[keys.Key(entry.Path)] })
	}
	return models.MarshalLedgerJSON(fresh)
}

func buildGeneratedFilesJSON(_ logging.Logger, nfoPath string, subtitleMoves []models.SubtitleMove, downloadPaths []string, primaryResident ...bool) string {
	gf := models.GeneratedFilesJSON{PrimaryResident: len(primaryResident) > 0 && primaryResident[0]}

	deleteList := make([]string, 0, 1+len(downloadPaths))
	if nfoPath != "" {
		deleteList = append(deleteList, nfoPath)
	}
	deleteList = append(deleteList, downloadPaths...)
	if len(deleteList) > 0 {
		gf.Delete = deleteList
	}

	if len(subtitleMoves) > 0 {
		moveBackList := make([]models.FileMove, 0, len(subtitleMoves))
		for _, sr := range subtitleMoves {
			switch {
			// Copied subtitles keep their source, so revert deletes the copy; moved subtitles move back.
			case sr.Copied && sr.NewPath != "":
				gf.Delete = append(gf.Delete, sr.NewPath)
			case sr.Moved && sr.OriginalPath != "" && sr.NewPath != "":
				moveBackList = append(moveBackList, models.FileMove{OriginalPath: sr.OriginalPath, NewPath: sr.NewPath})
			}
		}
		if len(moveBackList) > 0 {
			gf.MoveBack = moveBackList
		}
	}

	if !gf.PrimaryResident && len(gf.Delete) == 0 && len(gf.MoveBack) == 0 {
		return ""
	}

	return models.MarshalLedgerJSON(gf)
}

// completionLedgerMergeOpt merges newRaw into currentRaw, appends folderRoot
// as a discovery root, and reconciles recovery state. persist=false marks a no-op.
func completionLedgerMergeOpt(currentRaw, newRaw, folderRoot string, promotePinnedDeletes bool, recovery ...*models.PublicationRecovery) (next models.GeneratedFilesJSON, persist bool, merged string, err error) {
	merged = mergeReplacementLedgerIntents(currentRaw, newRaw, promotePinnedDeletes)
	if folderRoot != "" {
		merged = appendLedgerRoot(merged, folderRoot)
	}
	if len(recovery) > 0 && recovery[0] != nil {
		ledger, parseErr := models.ParseGeneratedFiles(merged)
		if parseErr != nil {
			return models.GeneratedFilesJSON{}, false, "", parseErr
		}
		merged = models.MarshalLedgerJSON(reconcilePublicationRecovery(ledger, recovery[0]))
	}
	if merged == currentRaw {
		return models.GeneratedFilesJSON{}, false, merged, nil
	}
	gf, perr := models.ParseGeneratedFiles(merged)
	if perr != nil {
		return models.GeneratedFilesJSON{}, false, "", perr
	}
	return gf, true, merged, nil
}

// mergeJournalInTx merges against the fresh serialized journal. Completion
// callers also attach their narrow metadata update to this same transaction,
// so Undo cannot observe journal ownership with stale path/status columns.
func (l *dbRevertLog) mergeJournalInTx(ctx context.Context, recordID uint, opID OperationID, caller, newRaw, folderRoot string, recovery ...*models.PublicationRecovery) (string, error) {
	return l.mergeJournalInTxOpt(ctx, recordID, opID, caller, newRaw, folderRoot, true, recovery...)
}

func (l *dbRevertLog) mergeJournalInTxOpt(ctx context.Context, recordID uint, opID OperationID, caller, newRaw, folderRoot string, promotePinnedDeletes bool, recovery ...*models.PublicationRecovery) (string, error) {
	state, err := l.mergePublicationJournalInTx(ctx, recordID, opID, caller, newRaw, folderRoot, promotePinnedDeletes, false, false, applyJournalRequest{}, recovery...)
	return state.raw, err
}

// Publication guard changes commit atomically with the authoritative journal.
func (l *dbRevertLog) mergePublicationJournalInTx(ctx context.Context, recordID uint, opID OperationID, caller, newRaw, folderRoot string, promotePinnedDeletes, pending, finalized bool, request applyJournalRequest, recovery ...*models.PublicationRecovery) (applyJournalState, error) {
	state, txErr := l.updateApplyJournal(ctx, recordID, request, func(current *models.BatchFileOperation, gf models.GeneratedFilesJSON) (models.GeneratedFilesJSON, bool, error) {
		next, persist, m, err := completionLedgerMergeOpt(current.GeneratedFiles, newRaw, folderRoot, promotePinnedDeletes, recovery...)
		if err == nil && (pending || finalized) {
			// An idempotent merge returns a zero next value; parse its bytes.
			next, err = models.ParseGeneratedFiles(m)
			if err == nil {
				next.PublicationPending = pending && !finalized
				m = models.MarshalLedgerJSON(next)
				persist = m != current.GeneratedFiles
			}
		}
		return next, persist, err
	})
	switch {
	case errors.Is(txErr, database.ErrNotFound):
		return applyJournalState{}, fmt.Errorf("revert log %s: record %s not found", caller, opID)
	case txErr != nil:
		return applyJournalState{}, fmt.Errorf("revert log %s: persist journal for record %s: %w", caller, opID, txErr)
	}
	return state, nil
}

// persistNonJournalColumns writes source snapshots only after verifying their
// captured journal/status still authorizes them. Apply completion uses the
// atomic journal-and-completion-columns transaction instead.
func (l *dbRevertLog) persistNonJournalColumns(ctx context.Context, opID OperationID, record *models.BatchFileOperation, expected applyJournalState) error {
	ctx = database.WithOperationColumnGuard(ctx, guardApplyColumns(expected))
	err := l.repo.UpdateNonJournalFields(ctx, record)
	if errors.Is(err, database.ErrOperationRowReverted) {
		resolveLogger(l.logger).Warnf("[revert-log] record %s was reverted concurrently with this completion; completion columns persisted, reverted status preserved", opID)
		record.RevertStatus = models.RevertStatusReverted
		return nil
	}
	return err
}

func (l *dbRevertLog) Begin(ctx context.Context, cmd ApplyCmd) (OperationID, error) {
	if cmd.Movie == nil {
		return "", nil
	}

	isUpdateMode := cmd.Organize.Skip
	opType := determineOperationType(!cmd.Organize.Skip && cmd.Organize.MoveFiles, cmd.Organize.LinkMode, isUpdateMode)

	sourceDir := filepath.Dir(cmd.Match.Path)

	// Seed the discovery root pre-mutation to cover crashes before any journal entry.
	retainUndo := l.cfg == nil || l.cfg.AllowRevert
	seedLedger := models.GeneratedFilesJSON{UndoRetention: &retainUndo}
	if cmd.DestPath != "" {
		seedLedger.Roots = []string{cmd.DestPath}
	}
	seed, _ := json.Marshal(seedLedger)
	preRecord := newPreOrganizeRecord(
		l.jobID, cmd.Movie.ID, cmd.Match.Path,
		"", "", sourceDir,
		opType, false,
	)
	preRecord.GeneratedFiles = string(seed)
	if err := l.repo.Create(ctx, preRecord); err != nil {
		return "", fmt.Errorf("revert log Begin failed: %w", err)
	}

	return fmt.Sprintf("%d", preRecord.ID), nil
}

// ReconcileMoveIntents replaces pending MoveBack intents with confirmed outcomes.
func (l *dbRevertLog) ReconcileMoveIntents(ctx context.Context, opID OperationID, keep []models.FileMove) error {
	if opID == "" {
		return nil
	}
	recordID64, err := strconv.ParseUint(opID, 10, 64)
	if err != nil || recordID64 == 0 {
		return fmt.Errorf("revert log ReconcileMoveIntents: unparsable operation ID %q", opID)
	}
	recordID := uint(recordID64)

	release := replacementLedgerLocks.Acquire(opID)
	defer release()

	_, txErr := l.updateApplyJournal(ctx, recordID, applyJournalRequest{}, func(current *models.BatchFileOperation, gf models.GeneratedFilesJSON) (models.GeneratedFilesJSON, bool, error) {
		gf.MoveBack = append([]models.FileMove(nil), keep...)
		// Drop pending delete pins covered by a confirmed move-back arm.
		if len(gf.PlannedDeletes) > 0 {
			keepTargets := make(map[string]bool, len(keep))
			for _, fm := range keep {
				keepTargets[fm.NewPath] = true
			}
			remaining := gf.PlannedDeletes[:0]
			for _, pd := range gf.PlannedDeletes {
				if !keepTargets[pd.Path] {
					remaining = append(remaining, pd)
				}
			}
			gf.PlannedDeletes = remaining
		}
		next := models.MarshalLedgerJSON(gf)
		if next == current.GeneratedFiles {
			return models.GeneratedFilesJSON{}, false, nil
		}
		return gf, true, nil
	})
	if errors.Is(txErr, database.ErrNotFound) {
		return fmt.Errorf("revert log ReconcileMoveIntents: record %s not found", opID)
	}
	return txErr
}

// ReconcileDeleteIntents retains only confirmed PlannedDeletes entries.
func (l *dbRevertLog) ReconcileDeleteIntents(ctx context.Context, opID OperationID, keep []string) error {
	if opID == "" {
		return nil
	}
	recordID64, err := strconv.ParseUint(opID, 10, 64)
	if err != nil || recordID64 == 0 {
		return fmt.Errorf("revert log ReconcileDeleteIntents: unparsable operation ID %q", opID)
	}
	recordID := uint(recordID64)

	release := replacementLedgerLocks.Acquire(opID)
	defer release()

	_, txErr := l.updateApplyJournal(ctx, recordID, applyJournalRequest{}, func(current *models.BatchFileOperation, gf models.GeneratedFilesJSON) (models.GeneratedFilesJSON, bool, error) {
		if len(gf.PlannedDeletes) == 0 {
			return models.GeneratedFilesJSON{}, false, nil
		}
		keepTargets := make(map[string]bool, len(keep))
		for _, path := range keep {
			keepTargets[path] = true
		}
		remaining := gf.PlannedDeletes[:0]
		for _, pd := range gf.PlannedDeletes {
			if keepTargets[pd.Path] {
				remaining = append(remaining, pd)
			}
		}
		gf.PlannedDeletes = remaining
		next := models.MarshalLedgerJSON(gf)
		if next == current.GeneratedFiles {
			return models.GeneratedFilesJSON{}, false, nil
		}
		return gf, true, nil
	})
	if errors.Is(txErr, database.ErrNotFound) {
		return fmt.Errorf("revert log ReconcileDeleteIntents: record %s not found", opID)
	}
	return txErr
}

// FinalizeDeleteIntentCopyDigest upgrades an interim partial copy pin to its
// full sha256; absent, mismatched, or already-sealed entries are no-ops.
func (l *dbRevertLog) FinalizeDeleteIntentCopyDigest(ctx context.Context, opID OperationID, path, sha256 string) error {
	if opID == "" {
		return nil
	}
	recordID64, err := strconv.ParseUint(opID, 10, 64)
	if err != nil || recordID64 == 0 {
		return fmt.Errorf("revert log FinalizeDeleteIntentCopyDigest: unparsable operation ID %q", opID)
	}
	if path == "" || sha256 == "" {
		return fmt.Errorf("revert log FinalizeDeleteIntentCopyDigest: empty seal endpoint")
	}
	recordID := uint(recordID64)

	release := replacementLedgerLocks.Acquire(opID)
	defer release()

	_, txErr := l.updateApplyJournal(ctx, recordID, applyJournalRequest{}, func(current *models.BatchFileOperation, gf models.GeneratedFilesJSON) (models.GeneratedFilesJSON, bool, error) {
		sealed := false
		for i, pd := range gf.PlannedDeletes {
			if pd.Path != path || pd.CopyPartialSHA256 == "" || pd.SHA256 != "" {
				continue
			}
			gf.PlannedDeletes[i] = models.DeleteEntry{Path: pd.Path, SHA256: strings.ToLower(sha256)}
			sealed = true
		}
		if !sealed {
			return models.GeneratedFilesJSON{}, false, nil
		}
		return gf, true, nil
	})
	if errors.Is(txErr, database.ErrNotFound) {
		return fmt.Errorf("revert log FinalizeDeleteIntentCopyDigest: record %s not found", opID)
	}
	return txErr
}

// RecordMoveIntent appends a pending MoveBack entry under the serialized journal lock.
func (l *dbRevertLog) RecordMoveIntent(ctx context.Context, opID OperationID, originalPath, newPath string) error {
	if opID == "" {
		return nil
	}
	recordID64, err := strconv.ParseUint(opID, 10, 64)
	if err != nil || recordID64 == 0 {
		return fmt.Errorf("revert log RecordMoveIntent: unparsable operation ID %q", opID)
	}
	if originalPath == "" || newPath == "" {
		return fmt.Errorf("revert log RecordMoveIntent: empty move endpoint")
	}
	recordID := uint(recordID64)

	release := replacementLedgerLocks.Acquire(opID)
	defer release()

	intent := models.MarshalLedgerJSON(models.GeneratedFilesJSON{MoveBack: []models.FileMove{{OriginalPath: originalPath, NewPath: newPath}}})
	_, err = l.mergeJournalInTxOpt(ctx, recordID, opID, "RecordMoveIntent", intent, "", false)
	return err
}

func (l *dbRevertLog) RecordDeleteIntent(ctx context.Context, opID OperationID, entries []models.DeleteEntry) error {
	if opID == "" || len(entries) == 0 {
		return nil
	}
	recordID64, err := strconv.ParseUint(opID, 10, 64)
	if err != nil || recordID64 == 0 {
		return fmt.Errorf("revert log RecordDeleteIntent: unparsable operation ID %q", opID)
	}
	recordID := uint(recordID64)

	release := replacementLedgerLocks.Acquire(opID)
	defer release()

	intent := models.MarshalLedgerJSON(models.GeneratedFilesJSON{PlannedDeletes: append([]models.DeleteEntry(nil), entries...)})
	_, err = l.mergeJournalInTx(ctx, recordID, opID, "RecordDeleteIntent", intent, "")
	return err
}

// CaptureSnapshot reads the existing NFO file and stores it on the revert record.
func (l *dbRevertLog) CaptureSnapshot(ctx context.Context, opID OperationID, cmd ApplyCmd) {
	if opID == "" || cmd.Movie == nil {
		return
	}

	recordID64, err := strconv.ParseUint(opID, 10, 64)
	if err != nil || recordID64 == 0 {
		return
	}
	recordID := uint(recordID64)

	preRecord, err := l.repo.FindByID(ctx, recordID)
	if err != nil {
		resolveLogger(l.logger).Warnf("[revert-log] CaptureSnapshot: failed to find record %d (opID: %s): %v", recordID, opID, err)
		return
	}
	if preRecord == nil {
		resolveLogger(l.logger).Warnf("[revert-log] CaptureSnapshot: record %d not found (opID: %s)", recordID, opID)
		return
	}

	expected := applyJournalState{raw: preRecord.GeneratedFiles, status: preRecord.RevertStatus}
	ledger, parseErr := models.ParseGeneratedFiles(expected.raw)
	if parseErr != nil {
		return
	}
	if _, err := admitApplyJournal(preRecord, ledger, applyJournalRequest{}); err != nil {
		return
	}
	sourceDir := filepath.Dir(cmd.Match.Path)
	isMultiPart := cmd.Match.IsMultiPart
	partSuffix := ""
	if isMultiPart {
		partSuffix = cmd.Match.PartSuffix
	}

	var nameCfg nfo.NFONameConfig
	if l.cfg != nil {
		nameCfg = l.cfg.ToNFONameConfig(isMultiPart, partSuffix, cmd.Match.PartNumber)
	} else {
		nameCfg = nfo.NFONameConfig{
			IsMultiPart: isMultiPart,
			PartSuffix:  partSuffix,
			PartNumber:  cmd.Match.PartNumber,
		}
	}

	nfoPath, legacyPaths := l.resolveNFOPath(sourceDir, cmd.Movie, nameCfg, cmd.Match.Path, l.templateEngine)

	snapshotCandidates := []string{nfoPath}
	snapshotCandidates = append(snapshotCandidates, legacyPaths...)

	snapshotResult := readNFOSnapshot(resolveLogger(l.logger), l.fs, snapshotCandidates...)

	effectiveNFOPath := snapshotResult.FoundPath
	if effectiveNFOPath == "" && len(snapshotCandidates) > 0 {
		effectiveNFOPath = snapshotCandidates[0]
	}

	preRecord.NFOSnapshot = snapshotResult.Content
	preRecord.NFOPath = effectiveNFOPath
	if preRecord.OriginalDirPath == "" {
		preRecord.OriginalDirPath = sourceDir
	}

	// Update non-journal columns only so concurrent journal appends and reverts are preserved.
	if updateErr := l.persistNonJournalColumns(ctx, opID, preRecord, expected); updateErr != nil {
		resolveLogger(l.logger).Warnf("[revert-log] CaptureSnapshot: failed to update record %s: %v", opID, updateErr)
	}
}

// noopJournal reports whether result made no filesystem mutations (duplicate
// skip or pre-publication abort), so the row must not journal shared target paths.
func noopJournal(result *ApplyResult) bool {
	if result == nil {
		return false
	}
	if result.PrePublication {
		return true
	}
	org := result.OrganizeResult
	return org != nil && (org.DuplicateSkipped || org.PrePublication)
}

func (l *dbRevertLog) Complete(ctx context.Context, opID OperationID, result *ApplyResult) error {
	if err := l.completeOperation(ctx, opID, result, false); err != nil {
		return err
	}
	// Only the final checkpoint, outside the publication fence, may discard
	// transaction backups. Intermediate Complete calls must remain reversible.
	if result == nil || !result.PublicationFinalized || opID == "" {
		return nil
	}
	id, err := strconv.ParseUint(opID, 10, 64)
	if err != nil || id == 0 {
		//nolint:nilerr // Match complete: non-database operation IDs have no journal backups to clean.
		return nil
	}
	if err := history.NewReplacementSweeper(l.fs, l.repo).CleanupSuccessfulOperation(ctx, uint(id)); err != nil {
		return fmt.Errorf("%w: %w", ErrBackupCleanupPending, err)
	}
	return nil
}

// ErrBackupCleanupPending means publication committed but an owned recovery
// artifact could not yet be removed. The ledger is retained for startup retry.
var ErrBackupCleanupPending = errors.New("operation succeeded; transaction backup cleanup pending")

// CompleteFailed records a failed apply while preserving any filesystem
// mutations already performed. It reuses the success-path persistence logic
// so NewPath and generated files are retained (keeping the record revertable),
// then marks the record RevertStatusFailed.
func (l *dbRevertLog) CompleteFailed(ctx context.Context, opID OperationID, result *ApplyResult) error {
	return l.completeOperation(ctx, opID, result, true)
}

func (l *dbRevertLog) completeOperation(ctx context.Context, opID OperationID, result *ApplyResult, failed bool) error {
	if opID == "" {
		return nil
	}

	recordID64, err := strconv.ParseUint(opID, 10, 64)
	if err != nil || recordID64 == 0 {
		//nolint:nilerr // non-parseable opID is not an error (e.g. noOpRevertLog returns "")
		return nil
	}
	recordID := uint(recordID64)

	release := replacementLedgerLocks.Acquire(opID)
	defer release()

	caller := "Complete"
	if failed {
		caller = "CompleteFailed"
	}

	preRecord, err := l.repo.FindByID(ctx, recordID)
	if err != nil {
		return fmt.Errorf("revert log %s: find record %s: %w", caller, opID, err)
	}
	if preRecord == nil {
		return nil // genuinely not found — no error
	}

	if result == nil {
		request := terminalJournalRequest("failure", "", nil, nil)
		request.columns = &database.JournalCompletionColumns{OriginalDirPath: preRecord.OriginalDirPath, RevertStatus: models.RevertStatusFailed}
		_, closeErr := l.updateApplyJournal(ctx, recordID, request, func(current *models.BatchFileOperation, gf models.GeneratedFilesJSON) (models.GeneratedFilesJSON, bool, error) {
			return models.GeneratedFilesJSON{}, false, nil
		})
		if closeErr != nil {
			return closeErr
		}
		resolveLogger(l.logger).Warnf("[revert-log] Apply failed for %s — pre-record marked as incomplete", opID)
		return nil
	}

	noop := noopJournal(result)
	sourceDir := preRecord.OriginalDirPath
	var newPath string
	var inPlaceRenamed bool
	var subtitles []models.SubtitleMove
	var folderRoot string
	if org := result.OrganizeResult; org != nil && !noop {
		if !org.PrimaryResident {
			newPath = org.NewPath
		}
		inPlaceRenamed = org.InPlaceRenamed
		for _, sr := range org.Subtitles {
			// Skip successor-refused seats so foreign occupants never enter the delete ledger.
			if (sr.Moved || sr.Copied) && !sr.SuccessorRefused {
				subtitles = append(subtitles, sr.SubtitleMove)
			}
		}
		if org.FolderPath != "" && sourceDir == "" {
			sourceDir = org.OldDirectoryPath
		}
		folderRoot = org.FolderPath
	}

	// Never journal shared winner/destination paths onto a noop row.
	nfoPath, foundNFOPath, downloadPaths := result.NFOPath, result.FoundNFOPath, result.DownloadPaths
	if noop {
		nfoPath, foundNFOPath, downloadPaths = "", "", nil
	}

	raw := buildResultGeneratedFilesJSON(resolveLogger(l.logger), nfoPath, subtitles, downloadPaths, result.OrganizeResult)
	var request applyJournalRequest
	var mergeFolderRoot string
	var pending, finalized bool
	var recovery []*models.PublicationRecovery

	if failed {
		request = terminalJournalRequest("failure", raw, []string{newPath, sourceDir, nfoPath, foundNFOPath, strconv.FormatBool(inPlaceRenamed), strconv.FormatBool(noop)}, result.PublicationRecovery)
		request.columns = &database.JournalCompletionColumns{NewPath: newPath, InPlaceRenamed: inPlaceRenamed, OriginalDirPath: sourceDir, FoundNFOPath: foundNFOPath, NFOPath: nfoPath, RevertStatus: models.RevertStatusFailed}
		finalized = result.PublicationRecovery != nil
		recovery = []*models.PublicationRecovery{result.PublicationRecovery}
	} else {
		if result.PublicationFinalized || noop {
			outcome := "success"
			if noop {
				outcome = "noop"
			}
			request = terminalJournalRequest(outcome, raw, []string{newPath, sourceDir, folderRoot, nfoPath, foundNFOPath, strconv.FormatBool(inPlaceRenamed), strconv.FormatBool(noop)}, nil)
		}
		request.columns = &database.JournalCompletionColumns{NewPath: newPath, InPlaceRenamed: inPlaceRenamed, OriginalDirPath: sourceDir, FoundNFOPath: foundNFOPath, NFOPath: nfoPath}
		mergeFolderRoot = folderRoot
		pending = result.PublicationPending
		finalized = result.PublicationFinalized
	}
	if noop {
		request.columns.RevertStatus = models.RevertStatusNoOp
	}

	_, err = l.mergePublicationJournalInTx(ctx, recordID, opID, caller, raw, mergeFolderRoot, true, pending, finalized, request, recovery...)
	if err != nil {
		return err
	}
	if failed && request.columns.RevertStatus == models.RevertStatusFailed {
		resolveLogger(l.logger).Warnf("[revert-log] Apply failed for %s after filesystem mutation — record kept revertable (NewPath=%q)", opID, newPath)
	}

	return nil
}

// replacementLedgerLocks serializes per-operation journal read-modify-writes
// shared with the history sweeper.
var replacementLedgerLocks = fsutil.SharedJournalLocks()

// RecordReplacement journals a replaced backup onto the operation row using a
// monotonic restart-persistent per-destination sequence.
func (l *dbRevertLog) RecordReplacement(ctx context.Context, opID OperationID, replacedPath, backupPath string, backupFacts ...models.ReplacementBackupFacts) error {
	if opID == "" {
		return fmt.Errorf("revert log RecordReplacement: empty operation ID")
	}
	recordID64, err := strconv.ParseUint(opID, 10, 64)
	if err != nil || recordID64 == 0 {
		return fmt.Errorf("revert log RecordReplacement: unparsable operation ID %q", opID)
	}

	release := replacementLedgerLocks.Acquire(opID)
	defer release()

	// Computed outside the row tx: .dlbusy excludes cross-process armers of this destination.
	seq, err := nextDestSequence(ctx, l.repo, replacedPath)
	if err != nil {
		return fmt.Errorf("revert log RecordReplacement: sequence for %s: %w", replacedPath, err)
	}

	// Append against the fresh in-tx row so concurrent cross-process sweeps aren't lost.
	_, txErr := l.updateApplyJournal(ctx, uint(recordID64), applyJournalRequest{}, func(current *models.BatchFileOperation, gf models.GeneratedFilesJSON) (models.GeneratedFilesJSON, bool, error) {
		var facts models.ReplacementBackupFacts
		if len(backupFacts) > 0 {
			facts = backupFacts[0]
		}
		gf.Replacements = append(gf.Replacements, models.ReplacementEntry{
			Destination:   replacedPath,
			Backup:        backupPath,
			DestSeq:       seq,
			BackupSize:    facts.Size,
			BackupModUnix: facts.ModUnix,
			BackupSHA256:  facts.SHA256,
		})
		return gf, true, nil
	})
	switch {
	case errors.Is(txErr, database.ErrNotFound):
		return fmt.Errorf("revert log RecordReplacement: record %s not found", opID)
	case txErr != nil:
		return fmt.Errorf("revert log RecordReplacement: persist record %s: %w", opID, txErr)
	}
	return nil
}

// ReleaseReplacement removes the journaled entry for a backup the downloader
// rolled back onto its destination. Missing entries are tolerated (idempotent
// rollback); a missing row is not.
func (l *dbRevertLog) ReleaseReplacement(ctx context.Context, opID OperationID, replacedPath, backupPath string) error {
	if opID == "" {
		return fmt.Errorf("revert log ReleaseReplacement: empty operation ID")
	}
	recordID64, err := strconv.ParseUint(opID, 10, 64)
	if err != nil || recordID64 == 0 {
		return fmt.Errorf("revert log ReleaseReplacement: unparsable operation ID %q", opID)
	}

	release := replacementLedgerLocks.Acquire(opID)
	defer release()

	_, txErr := l.updateApplyJournal(ctx, uint(recordID64), applyJournalRequest{}, func(current *models.BatchFileOperation, gf models.GeneratedFilesJSON) (models.GeneratedFilesJSON, bool, error) {
		kept := gf.Replacements[:0]
		for _, e := range gf.Replacements {
			if e.Destination == replacedPath && e.Backup == backupPath {
				continue
			}
			kept = append(kept, e)
		}
		if len(kept) == len(gf.Replacements) {
			return gf, false, nil // entry already gone (e.g. sweep consumed it) — idempotent
		}
		gf.Replacements = kept
		return gf, true, nil
	})
	switch {
	case errors.Is(txErr, database.ErrNotFound):
		return fmt.Errorf("revert log ReleaseReplacement: record %s not found", opID)
	case txErr != nil:
		return fmt.Errorf("revert log ReleaseReplacement: persist record %s: %w", opID, txErr)
	}
	return nil
}

// MarkReplacementRestorePending marks an entry restore-pending with
// models.RestorePendingKindRearmRefused.
func (l *dbRevertLog) MarkReplacementRestorePending(ctx context.Context, opID OperationID, replacedPath, backupPath string) error {
	return l.MarkReplacementRestorePendingKind(ctx, opID, replacedPath, backupPath, models.RestorePendingKindRearmRefused)
}

// MarkReplacementRestorePendingKind marks an entry restore-pending with an
// explicit routing kind (clean or rearm-refused). Missing entries are
// idempotent; unknown kinds are rejected.
func (l *dbRevertLog) MarkReplacementRestorePendingKind(ctx context.Context, opID OperationID, replacedPath, backupPath, kind string) error {
	if opID == "" {
		return fmt.Errorf("revert log MarkReplacementRestorePending: empty operation ID")
	}
	recordID64, err := strconv.ParseUint(opID, 10, 64)
	if err != nil || recordID64 == 0 {
		return fmt.Errorf("revert log MarkReplacementRestorePending: unparsable operation ID %q", opID)
	}
	switch kind {
	case models.RestorePendingKindClean, models.RestorePendingKindRearmRefused:
	default:
		return fmt.Errorf("revert log MarkReplacementRestorePending: unknown restore-pending kind %q", kind)
	}

	release := replacementLedgerLocks.Acquire(opID)
	defer release()

	_, txErr := l.updateApplyJournal(ctx, uint(recordID64), applyJournalRequest{}, func(current *models.BatchFileOperation, gf models.GeneratedFilesJSON) (models.GeneratedFilesJSON, bool, error) {
		for i := range gf.Replacements {
			e := &gf.Replacements[i]
			if e.Destination == replacedPath && e.Backup == backupPath {
				if !e.SetRestorePending(kind) {
					return gf, false, nil // already carries the mark at this kind — idempotent
				}
				return gf, true, nil
			}
		}
		return gf, false, nil // entry already gone (e.g. consumed meanwhile) — idempotent
	})
	switch {
	case errors.Is(txErr, database.ErrNotFound):
		return fmt.Errorf("revert log MarkReplacementRestorePending: record %s not found", opID)
	case txErr != nil:
		return fmt.Errorf("revert log MarkReplacementRestorePending: persist record %s: %w", opID, txErr)
	}
	return nil
}

// ConfirmReplacement flips the matching journal entry to installed.
func (l *dbRevertLog) ConfirmReplacement(ctx context.Context, opID OperationID, replacedPath, backupPath string) error {
	return l.confirmReplacement(ctx, opID, replacedPath, backupPath, nil)
}

// ConfirmReplacementInstalled persists the exact installed output identity.
func (l *dbRevertLog) ConfirmReplacementInstalled(ctx context.Context, opID, replacedPath, backupPath string, facts models.ReplacementBackupFacts) error {
	return l.confirmReplacement(ctx, opID, replacedPath, backupPath, &facts)
}

func (l *dbRevertLog) confirmReplacement(ctx context.Context, opID OperationID, replacedPath, backupPath string, facts *models.ReplacementBackupFacts) error {
	if opID == "" {
		return fmt.Errorf("revert log ConfirmReplacement: empty operation ID")
	}
	recordID64, err := strconv.ParseUint(opID, 10, 64)
	if err != nil || recordID64 == 0 {
		return fmt.Errorf("revert log ConfirmReplacement: unparsable operation ID %q", opID)
	}

	release := replacementLedgerLocks.Acquire(opID)
	defer release()

	_, txErr := l.updateApplyJournal(ctx, uint(recordID64), applyJournalRequest{}, func(current *models.BatchFileOperation, gf models.GeneratedFilesJSON) (models.GeneratedFilesJSON, bool, error) {
		changed := false
		for i := range gf.Replacements {
			e := &gf.Replacements[i]
			if e.Destination == replacedPath && e.Backup == backupPath {
				if !e.Installed {
					e.Installed = true
					changed = true
				}
				if facts != nil && (e.InstalledSize != facts.Size || e.InstalledModUnix != facts.ModUnix || e.InstalledSHA256 != facts.SHA256) {
					e.InstalledSize, e.InstalledModUnix, e.InstalledSHA256 = facts.Size, facts.ModUnix, facts.SHA256
					changed = true
				}
			}
		}
		if !changed {
			return gf, false, nil // entry already confirmed or retracted — idempotent
		}
		return gf, true, nil
	})
	switch {
	case errors.Is(txErr, database.ErrNotFound):
		return fmt.Errorf("revert log ConfirmReplacement: record %s not found", opID)
	case txErr != nil:
		return fmt.Errorf("revert log ConfirmReplacement: persist record %s: %w", opID, txErr)
	}
	return nil
}

// seedRoot appends a discovery root to the operation ledger (dedup). Errors
// surface so the startup sweep never misses nested folders beyond its walk bound.
func (l *dbRevertLog) seedRoot(ctx context.Context, opID OperationID, root string) error {
	if opID == "" || root == "" {
		return nil
	}
	recordID64, err := strconv.ParseUint(opID, 10, 64)
	if err != nil || recordID64 == 0 {
		return nil
	}
	release := replacementLedgerLocks.Acquire(opID)
	defer release()
	_, txErr := l.updateApplyJournal(ctx, uint(recordID64), applyJournalRequest{}, func(current *models.BatchFileOperation, gf models.GeneratedFilesJSON) (models.GeneratedFilesJSON, bool, error) {
		for _, r := range gf.Roots {
			if r == root {
				return gf, false, nil
			}
		}
		gf.Roots = append(gf.Roots, root)
		return gf, true, nil
	})
	switch {
	case errors.Is(txErr, database.ErrNotFound):
		return fmt.Errorf("revert log seedRoot: record %s not found", opID)
	case txErr != nil:
		return fmt.Errorf("revert log seedRoot: persist root %s for %s: %w", root, opID, txErr)
	}
	return nil
}

// nextDestSequence returns max DestSeq+1 across all operations for destination,
// grouped via fsutil.DestKey (POSIX keeps backslashes distinct; Windows folds slashes).
func nextDestSequence(ctx context.Context, repo database.BatchFileOperationRepositoryInterface, destination string) (int64, error) {
	rows, err := repo.FindOperationsByDestination(ctx, destination)
	if err != nil {
		return 0, err
	}
	var maxSeq int64
	for i := range rows {
		gf, err := models.ParseGeneratedFiles(rows[i].GeneratedFiles)
		if err != nil {
			continue // unparsable rows contribute no sequence floor
		}
		for _, rep := range gf.Replacements {
			if fsutil.DestKey(rep.Destination) == fsutil.DestKey(destination) && rep.DestSeq > maxSeq {
				maxSeq = rep.DestSeq
			}
		}
	}
	return maxSeq + 1, nil
}

// NewRevertLogFromConfig creates a DB-backed RevertLog when repo and cfg are
// non-nil (otherwise noOpRevertLog). Recording is independent of AllowRevert;
// AllowRevert only gates successful-backup retention and revert HTTP actions.
func NewRevertLogFromConfig(repo database.BatchFileOperationRepositoryInterface, cfg *RevertLogConfig, jobID string, fs afero.Fs, templateEngine template.EngineInterface, logger logging.Logger) RevertLog {
	if cfg == nil || repo == nil {
		return noOpRevertLog{}
	}
	return NewDBRevertLog(repo, cfg, jobID, fs, templateEngine, logger)
}

func buildResultGeneratedFilesJSON(logger logging.Logger, nfoPath string, subtitles []models.SubtitleMove, downloads []string, result *organizer.OrganizeResult) string {
	raw := buildGeneratedFilesJSON(logger, nfoPath, subtitles, downloads, result != nil && result.PrimaryResident)
	if result == nil || result.DirectoryMove == nil {
		return raw
	}
	ledger, _ := models.ParseGeneratedFiles(raw)
	ledger.DirectoryMove = result.DirectoryMove
	return models.MarshalLedgerJSON(ledger)
}
