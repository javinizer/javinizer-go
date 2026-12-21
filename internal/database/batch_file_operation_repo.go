package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/javinizer/javinizer-go/internal/fsutil"

	"golang.org/x/text/unicode/norm"

	"github.com/javinizer/javinizer-go/internal/models"
	"gorm.io/gorm"
)

// BatchFileOperationRepository persists batch file operation records used for revert tracking.
type BatchFileOperationRepository struct {
	*BaseRepository[models.BatchFileOperation, uint]
}

// NewBatchFileOperationRepository returns a repository backed by db for batch file operations.
func NewBatchFileOperationRepository(db *DB) *BatchFileOperationRepository {
	return &BatchFileOperationRepository{
		BaseRepository: NewBaseRepository[models.BatchFileOperation, uint](
			db, "batch file operation",
			func(op models.BatchFileOperation) string { return fmt.Sprintf("%d", op.ID) },
			WithNewEntity[models.BatchFileOperation, uint](func() models.BatchFileOperation { return models.BatchFileOperation{} }),
		),
	}
}

// createInsertSQL atomically fences inserts against an owning job's retention
// claim inside SQLite's statement write lock. RETURNING id reports the new key;
// zero rows means the WHERE NOT EXISTS pruning probe suppressed the insert.
const createInsertSQL = `INSERT INTO batch_file_operations
	(batch_job_id, movie_id, original_path, new_path, operation_type, nfo_snapshot, nfo_path, generated_files, revert_status, reverted_at, in_place_renamed, original_dir_path, created_at, updated_at)
SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?
WHERE NOT EXISTS (SELECT 1 FROM jobs WHERE jobs.id = ? AND jobs.status = ?)
RETURNING id`

// createInsertArgs binds op into createInsertSQL, applying schema defaults
// and zero-timestamp initialization back onto op.
func createInsertArgs(op *models.BatchFileOperation, now time.Time) []any {
	if op.OperationType == "" {
		op.OperationType = models.OperationTypeMove
	}
	if op.RevertStatus == "" {
		op.RevertStatus = models.RevertStatusApplied
	}
	if op.CreatedAt.IsZero() {
		op.CreatedAt = now
	}
	if op.UpdatedAt.IsZero() {
		op.UpdatedAt = now
	}
	return []any{
		op.BatchJobID, op.MovieID, op.OriginalPath, op.NewPath, op.OperationType,
		op.NFOSnapshot, op.NFOPath, op.GeneratedFiles, op.RevertStatus, op.RevertedAt,
		op.InPlaceRenamed, op.OriginalDirPath, op.CreatedAt, op.UpdatedAt,
		op.BatchJobID, pruningJobStatus,
	}
}

// Create inserts a single batch file operation record.
// Uses createInsertSQL directly (no read-then-write WAL upgrade) with retryOnLocked.
func (r *BatchFileOperationRepository) Create(ctx context.Context, op *models.BatchFileOperation) error {
	label := fmt.Sprintf("batch file operation %d", op.ID)
	var ids []uint
	err := retryOnLocked(func() error {
		ids = ids[:0]
		return r.GetDB().WithContext(ctx).Raw(createInsertSQL, createInsertArgs(op, time.Now().UTC())...).Scan(&ids).Error
	})
	if err != nil {
		return wrapDBErr("create", label, err)
	}
	if len(ids) == 0 {
		// Zero returned rows means the pruning probe suppressed the insert.
		return wrapDBErr("create", label, ErrJobPruning)
	}
	op.ID = ids[0]
	return nil
}

// CreateBatch inserts multiple batch file operation records in one write-only
// transaction, rolling back the whole batch if any op is fenced by pruning.
func (r *BatchFileOperationRepository) CreateBatch(ctx context.Context, ops []*models.BatchFileOperation) error {
	if len(ops) == 0 {
		return nil
	}
	return retryOnLocked(func() error {
		return r.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			for _, op := range ops {
				label := fmt.Sprintf("batch file operation %d", op.ID)
				var ids []uint
				if err := tx.Raw(createInsertSQL, createInsertArgs(op, time.Now().UTC())...).Scan(&ids).Error; err != nil {
					return wrapDBErr("create", label, err)
				}
				if len(ids) == 0 {
					// Roll back the whole batch on a mid-batch prune fence.
					return wrapDBErr("create", label, ErrJobPruning)
				}
				op.ID = ids[0]
			}
			return nil
		})
	})
}

// FindByID returns the batch file operation with the given primary key.
func (r *BatchFileOperationRepository) FindByID(ctx context.Context, id uint) (*models.BatchFileOperation, error) {
	return r.BaseRepository.FindByID(ctx, id)
}

// FindByBatchJobID returns all file operations for a batch job, ordered by id.
func (r *BatchFileOperationRepository) FindByBatchJobID(ctx context.Context, batchJobID string) ([]models.BatchFileOperation, error) {
	var ops []models.BatchFileOperation
	err := r.GetDB().WithContext(ctx).Where("batch_job_id = ?", batchJobID).Order("id ASC").Find(&ops).Error
	if err != nil {
		return nil, wrapDBErr("find", fmt.Sprintf("batch file operations for job %s", batchJobID), err)
	}
	return ops, nil
}

// FindByBatchJobIDAndRevertStatus returns a batch job's operations filtered by revert status, ordered by id.
func (r *BatchFileOperationRepository) FindByBatchJobIDAndRevertStatus(ctx context.Context, batchJobID string, revertStatus models.RevertStatusEnum) ([]models.BatchFileOperation, error) {
	var ops []models.BatchFileOperation
	err := r.GetDB().WithContext(ctx).Where("batch_job_id = ? AND revert_status = ?", batchJobID, revertStatus).Order("id ASC").Find(&ops).Error
	if err != nil {
		return nil, wrapDBErr("find", fmt.Sprintf("batch file operations for job %s with status %s", batchJobID, revertStatus), err)
	}
	return ops, nil
}

// UpdateRevertStatus sets the revert status of an operation, stamping reverted_at when the status is reverted.
func (r *BatchFileOperationRepository) UpdateRevertStatus(ctx context.Context, id uint, status models.RevertStatusEnum) error {
	now := time.Now().UTC()
	updates := map[string]any{
		"revert_status": status,
		colUpdatedAt:    now,
	}
	if status == models.RevertStatusReverted {
		updates["reverted_at"] = now
	}
	db := r.GetDB().WithContext(ctx).Model(&models.BatchFileOperation{}).
		Where("id = ? AND NOT EXISTS (SELECT 1 FROM jobs WHERE jobs.id = batch_file_operations.batch_job_id AND jobs.status = ?)", id, pruningJobStatus)
	result := db.Updates(updates)
	if result.Error != nil {
		return wrapDBErr("update", fmt.Sprintf("batch file operation %d revert status", id), result.Error)
	}
	if result.RowsAffected == 0 {
		if err := ensureOperationWritable(r.GetDB().WithContext(ctx), id); err != nil {
			return wrapDBErr("update", fmt.Sprintf("batch file operation %d revert status", id), err)
		}
	}
	return nil
}

// CountByBatchJobID returns the number of file operations for a batch job.
func (r *BatchFileOperationRepository) CountByBatchJobID(ctx context.Context, batchJobID string) (int64, error) {
	var count int64
	err := r.GetDB().WithContext(ctx).Model(&models.BatchFileOperation{}).Where("batch_job_id = ?", batchJobID).Count(&count).Error
	if err != nil {
		return 0, wrapDBErr("count", fmt.Sprintf("batch file operations for job %s", batchJobID), err)
	}
	return count, nil
}

// CountByBatchJobIDAndRevertStatus returns the number of operations for a batch job with the given revert status.
func (r *BatchFileOperationRepository) CountByBatchJobIDAndRevertStatus(ctx context.Context, batchJobID string, status models.RevertStatusEnum) (int64, error) {
	var count int64
	err := r.GetDB().WithContext(ctx).Model(&models.BatchFileOperation{}).Where("batch_job_id = ? AND revert_status = ?", batchJobID, status).Count(&count).Error
	if err != nil {
		return 0, wrapDBErr("count", fmt.Sprintf("batch file operations for job %s with status %s", batchJobID, status), err)
	}
	return count, nil
}

// JournalUpdateFn computes the next generated-files ledger inside UpdateJournalInTx.
// Only ID, GeneratedFiles, and RevertStatus are populated on current. Returning
// persist=false skips the journal write; non-nil errors roll back and propagate.
type JournalUpdateFn func(current *models.BatchFileOperation) (next models.GeneratedFilesJSON, persist bool, err error)

// UpdateJournalInTx durably serializes generated_files read-modify-writes
// across processes via BEGIN IMMEDIATE (avoiding WAL SQLITE_BUSY_SNAPSHOT
// upgrades from deferred transactions). Only generated_files and updated_at are
// written unless WithJournalCompletionColumns opts in. Missing rows return ErrNotFound.
func (r *BatchFileOperationRepository) UpdateJournalInTx(ctx context.Context, id uint, fn JournalUpdateFn) (retErr error) {
	label := fmt.Sprintf("batch file operation %d", id)
	if fn == nil {
		return fmt.Errorf("update journal for %s: merge function must not be nil", label)
	}
	sqlDB, err := r.GetDB().DB.DB()
	if err != nil {
		return wrapDBErr("update journal", label, err)
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return wrapDBErr("update journal", label, err)
	}
	defer func() { _ = conn.Close() }()

	if durable, _ := ctx.Value(durableJournalContextKey{}).(bool); durable {
		restore, err := prepareDurableJournal(ctx, nativeDurableJournalConnection{conn})
		if restore != nil {
			defer func() { retErr = errors.Join(retErr, restore()) }()
		}
		if err != nil {
			return wrapDBErr("prepare durable journal", label, err)
		}
	}

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return wrapDBErr("update journal", label, err)
	}
	committed := false
	defer func() {
		if !committed {
			// Use a fresh context so ROLLBACK releases the write lock even when ctx is cancelled.
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	if err := ensureOperationWritableConn(ctx, conn, id, true); err != nil {
		return err
	}

	var raw sql.NullString
	var status models.RevertStatusEnum
	scanErr := conn.QueryRowContext(ctx,
		"SELECT generated_files, revert_status FROM batch_file_operations WHERE id = ?", id,
	).Scan(&raw, &status)
	if errors.Is(scanErr, sql.ErrNoRows) {
		return fmt.Errorf("update journal for %s: %w", label, ErrNotFound)
	}
	if scanErr != nil {
		return wrapDBErr("update journal", label, scanErr)
	}

	next, persist, fnErr := fn(&models.BatchFileOperation{
		ID:             id,
		GeneratedFiles: raw.String,
		RevertStatus:   status,
	})
	if fnErr != nil {
		return fnErr
	}
	columns, columnsErr := ResolveJournalCompletionColumns(ctx)
	if columnsErr != nil {
		return columnsErr
	}
	if persist {
		if _, err := conn.ExecContext(ctx,
			"UPDATE batch_file_operations SET generated_files = ?, updated_at = ? WHERE id = ?",
			models.MarshalLedgerJSON(next), time.Now().UTC(), id,
		); err != nil {
			return wrapDBErr("update journal", label, err)
		}
	}
	if columns != nil {
		if _, err := conn.ExecContext(ctx, `UPDATE batch_file_operations SET
			new_path = ?, in_place_renamed = ?, original_dir_path = ?,
			revert_status = CASE WHEN ? = '' THEN revert_status ELSE ? END,
			nfo_path = CASE WHEN ? <> '' THEN ? WHEN COALESCE(nfo_path, '') = '' THEN ? ELSE nfo_path END,
			updated_at = ? WHERE id = ?`,
			columns.NewPath, columns.InPlaceRenamed, columns.OriginalDirPath,
			columns.RevertStatus, columns.RevertStatus,
			columns.FoundNFOPath, columns.FoundNFOPath, columns.NFOPath, time.Now().UTC(), id,
		); err != nil {
			return wrapDBErr("update journal completion columns", label, err)
		}
	}
	_, commitErr := conn.ExecContext(ctx, "COMMIT")
	committed = commitErr == nil
	return wrapDBErr("update journal", label, commitErr)
}

// updateSQL atomically fences full-row updates against the owning job's pruning
// status without GORM Save's insert fallback (SQLite FK enforcement is off, so
// an implicit re-insert would resurrect a pruned row).
const updateSQL = `UPDATE batch_file_operations SET
	batch_job_id = ?, movie_id = ?, original_path = ?, new_path = ?, operation_type = ?, nfo_snapshot = ?, nfo_path = ?, generated_files = ?, revert_status = ?, reverted_at = ?, in_place_renamed = ?, original_dir_path = ?, created_at = ?, updated_at = ?
WHERE id = ? AND NOT EXISTS (SELECT 1 FROM jobs WHERE jobs.id = ? AND jobs.status = ?)`

// updateArgs binds all persisted columns of op into updateSQL and stamps UpdatedAt.
func updateArgs(op *models.BatchFileOperation, now time.Time) []any {
	op.UpdatedAt = now
	return []any{
		op.BatchJobID, op.MovieID, op.OriginalPath, op.NewPath, op.OperationType,
		op.NFOSnapshot, op.NFOPath, op.GeneratedFiles, op.RevertStatus, op.RevertedAt,
		op.InPlaceRenamed, op.OriginalDirPath, op.CreatedAt, op.UpdatedAt,
		op.ID, op.BatchJobID, pruningJobStatus,
	}
}

// Update saves all fields of the given batch file operation record.
// Callers carrying a generated_files journal must use UpdateJournalInTx (or
// UpdateNonJournalFields) instead so concurrent journal writes are not clobbered.
// Zero affected rows reports ErrJobPruning when fenced, otherwise ErrNotFound.
func (r *BatchFileOperationRepository) Update(ctx context.Context, op *models.BatchFileOperation) error {
	label := fmt.Sprintf("batch file operation %d", op.ID)
	var rowsAffected int64
	err := retryOnLocked(func() error {
		result := r.GetDB().WithContext(ctx).Exec(updateSQL, updateArgs(op, time.Now().UTC())...)
		if result.Error != nil {
			return result.Error
		}
		rowsAffected = result.RowsAffected
		return nil
	})
	if err != nil {
		return wrapDBErr("update", label, err)
	}
	if rowsAffected == 0 {
		// Classify zero affected rows on committed state: ErrJobPruning beats ErrNotFound.
		if fenceErr := ensureJobWritable(r.GetDB().WithContext(ctx), op.BatchJobID); fenceErr != nil {
			return wrapDBErr("update", label, fenceErr)
		}
		return wrapDBErr("update", label, ErrNotFound)
	}
	return nil
}

// ErrOperationRowReverted reports that UpdateNonJournalFields persisted non-status
// columns while preserving an already-committed reverted status and reverted_at.
var ErrOperationRowReverted = errors.New("batch file operation row already reverted")

// UpdateNonJournalFields persists all non-journal columns (including zero values)
// without touching generated_files, inside one BEGIN IMMEDIATE transaction.
// Revert status columns update only when the stored row is not already reverted;
// a suppressed non-reverted status returns ErrOperationRowReverted after commit.
func (r *BatchFileOperationRepository) UpdateNonJournalFields(ctx context.Context, op *models.BatchFileOperation) error {
	if op == nil {
		return fmt.Errorf("update non-journal fields for batch file operation: record must not be nil")
	}
	label := fmt.Sprintf("batch file operation %d", op.ID)
	sqlDB, err := r.GetDB().DB.DB()
	if err != nil {
		return wrapDBErr("update non-journal fields", label, err)
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return wrapDBErr("update non-journal fields", label, err)
	}
	defer func() { _ = conn.Close() }()

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return wrapDBErr("update non-journal fields", label, err)
	}
	committed := false
	defer func() {
		if !committed {
			// Use a fresh context so ROLLBACK releases the write lock even when ctx is cancelled.
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if err := ensureOperationWritableConn(ctx, conn, op.ID, false); err != nil {
		return wrapDBErr("update non-journal fields", label, err)
	}

	// Optional completion guard shares the writer lock with both UPDATEs.
	if guard, _ := ctx.Value(operationColumnGuardContextKey{}).(func(*models.BatchFileOperation) error); guard != nil {
		var raw, status sql.NullString
		scanErr := conn.QueryRowContext(ctx,
			"SELECT generated_files, revert_status FROM batch_file_operations WHERE id = ?", op.ID,
		).Scan(&raw, &status)
		switch {
		case errors.Is(scanErr, sql.ErrNoRows):
			// Missing row stays a no-op.
		case scanErr != nil:
			return wrapDBErr("update non-journal fields", label, scanErr)
		default:
			if err := guard(&models.BatchFileOperation{ID: op.ID, GeneratedFiles: raw.String, RevertStatus: models.RevertStatusEnum(status.String)}); err != nil {
				return wrapDBErr("update non-journal fields", label, err)
			}
		}
	}

	now := time.Now().UTC()
	if _, err := conn.ExecContext(ctx,
		`UPDATE batch_file_operations SET batch_job_id = ?, movie_id = ?, original_path = ?, new_path = ?, operation_type = ?, nfo_snapshot = ?, nfo_path = ?, in_place_renamed = ?, original_dir_path = ?, created_at = ?, updated_at = ? WHERE id = ?`,
		op.BatchJobID, op.MovieID, op.OriginalPath, op.NewPath, op.OperationType,
		op.NFOSnapshot, op.NFOPath, op.InPlaceRenamed, op.OriginalDirPath,
		op.CreatedAt, now, op.ID,
	); err != nil {
		return wrapDBErr("update non-journal fields", label, err)
	}

	// Only update revert status while stored row is not already reverted.
	res, err := conn.ExecContext(ctx,
		`UPDATE batch_file_operations SET revert_status = ?, reverted_at = ?, updated_at = ? WHERE id = ? AND (revert_status IS NULL OR revert_status <> ?)`,
		op.RevertStatus, op.RevertedAt, now, op.ID, models.RevertStatusReverted,
	)
	if err != nil {
		return wrapDBErr("update non-journal fields", label, err)
	}

	var suppressedErr error
	if affected, affErr := res.RowsAffected(); affErr == nil && affected == 0 {
		// Re-read inside the transaction to distinguish already-reverted from missing.
		var stored models.RevertStatusEnum
		scanErr := conn.QueryRowContext(ctx,
			"SELECT revert_status FROM batch_file_operations WHERE id = ?", op.ID,
		).Scan(&stored)
		switch {
		case errors.Is(scanErr, sql.ErrNoRows):
		case scanErr != nil:
			return wrapDBErr("update non-journal fields", label, scanErr)
		case stored == models.RevertStatusReverted && op.RevertStatus != models.RevertStatusReverted:
			suppressedErr = fmt.Errorf("%w: %s (stale %s completion status suppressed; stored row stays reverted)", ErrOperationRowReverted, label, op.RevertStatus)
		default:
		}
	}

	// Commit non-status updates before surfacing ErrOperationRowReverted.
	_, commitErr := conn.ExecContext(ctx, "COMMIT")
	committed = commitErr == nil
	if commitErr != nil {
		return wrapDBErr("update non-journal fields", label, commitErr)
	}
	return suppressedErr
}

// countByBatchJobIDsResult is a GORM scan target for GROUP BY queries.
type countByBatchJobIDsResult struct {
	BatchJobID string `gorm:"column:batch_job_id"`
	Count      int64  `gorm:"column:cnt"`
}

func (r *BatchFileOperationRepository) countByBatchJobIDs(ctx context.Context, jobIDs []string, revertStatus models.RevertStatusEnum, opName string) (map[string]int64, error) {
	if len(jobIDs) == 0 {
		return map[string]int64{}, nil
	}
	query := r.GetDB().WithContext(ctx).
		Model(&models.BatchFileOperation{}).
		Select("batch_job_id, count(*) as cnt").
		Where("batch_job_id IN ?", jobIDs)
	if revertStatus != "" {
		query = query.Where("revert_status = ?", revertStatus)
	}
	var results []countByBatchJobIDsResult
	if err := query.Group("batch_job_id").Find(&results).Error; err != nil {
		return nil, wrapDBErr(opName, "batch file operations", err)
	}
	m := make(map[string]int64, len(results))
	for _, row := range results {
		m[row.BatchJobID] = row.Count
	}
	return m, nil
}

// CountByBatchJobIDs returns a map of jobID→count for all given job IDs in a single query.
func (r *BatchFileOperationRepository) CountByBatchJobIDs(ctx context.Context, jobIDs []string) (map[string]int64, error) {
	return r.countByBatchJobIDs(ctx, jobIDs, "", "count_by_batch_job_ids")
}

// CountRevertedByBatchJobIDs returns a map of jobID→reverted count for all given job IDs.
func (r *BatchFileOperationRepository) CountRevertedByBatchJobIDs(ctx context.Context, jobIDs []string) (map[string]int64, error) {
	return r.countByBatchJobIDs(ctx, jobIDs, models.RevertStatusReverted, "count_reverted_by_batch_job_ids")
}

// CountNoOpByBatchJobIDs returns a map of jobID→noop count for all given job IDs.
// Terminal noop rows are counted separately so revertible totals exclude them.
func (r *BatchFileOperationRepository) CountNoOpByBatchJobIDs(ctx context.Context, jobIDs []string) (map[string]int64, error) {
	return r.countByBatchJobIDs(ctx, jobIDs, models.RevertStatusNoOp, "count_noop_by_batch_job_ids")
}

// destinationLikePattern builds a LIKE pattern (ESCAPE '\') matching destination
// as JSON-encoded inside text columns, so Windows backslashes are escaped before LIKE.
func destinationLikePattern(destination string) string {
	jsonEsc := destination
	if enc, err := json.Marshal(destination); err == nil && len(enc) >= 2 {
		jsonEsc = string(enc[1 : len(enc)-1])
	}
	escaped := strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_").Replace(jsonEsc)
	return "%" + escaped + "%"
}

// FindOperationsByDestination returns every operation whose generated-files
// ledger journals a replacement for destination. SQL LIKE pre-filters
// candidates; entries are matched exactly in-process so path substrings and
// LIKE metacharacters can neither over- nor under-match.
func (r *BatchFileOperationRepository) FindOperationsByDestination(ctx context.Context, destination string) ([]models.BatchFileOperation, error) {
	likePattern := destinationLikePattern(destination)
	var candidates []models.BatchFileOperation
	err := r.GetDB().WithContext(ctx).
		Where("generated_files LIKE ? ESCAPE '\\'", likePattern).
		Order("id ASC").Find(&candidates).Error
	if err != nil {
		return nil, wrapDBErr("find", "batch file operations by destination", err)
	}
	// Union with bounded cross-form candidate scan because LIKE cannot see through
	// separator/case/normalization differences resolved by fsutil.DestKey.
	norm := fsutil.DestKey
	seam := fallbackSeam{}
	return seam.finish(ctx, candidates, destination, norm, func(ctx2 context.Context) ([]models.BatchFileOperation, error) {
		return r.findDestinationCandidates(ctx2, destination)
	})
}

// hasCaseFoldingNonASCII reports whether s contains a non-ASCII cased letter.
// SQLite's LIKE folds ASCII only, so full Unicode folding (cases.Fold) requires
// bypassing the prefilter and matching in-process.
func hasCaseFoldingNonASCII(s string) bool {
	for _, r := range s {
		if r > unicode.MaxASCII && (unicode.ToLower(r) != r || unicode.ToUpper(r) != r) {
			return true
		}
	}
	return false
}

// hasNormalizationVariants reports whether s differs from NFC or NFD.
// SQLite's LIKE does not normalize canonical decomposition, so unstable strings
// bypass the prefilter and match via DestKey's NFC normalization in-process.
func hasNormalizationVariants(s string) bool {
	return norm.NFC.String(s) != s || norm.NFD.String(s) != s
}

// destinationLikePatterns returns the destination LIKE pattern plus raw '/'↔'\'
// cross-spellings (rewritten before JSON/LIKE escaping). Returns nil for
// non-ASCII case-foldable or NFC/NFD-unstable strings so callers fall back to
// full-ledger hydration instead of missing mixed-case or decomposed rows.
func destinationLikePatterns(destination string) []string {
	if hasCaseFoldingNonASCII(destination) || hasNormalizationVariants(destination) {
		return nil
	}
	patterns := make([]string, 0, 3)
	seen := map[string]bool{}
	spellings := []string{destination}
	if strings.ContainsAny(destination, `/\`) {
		if v := strings.ReplaceAll(destination, "/", `\`); v != destination {
			spellings = append(spellings, v)
		}
		if v := strings.ReplaceAll(destination, `\`, "/"); v != destination {
			spellings = append(spellings, v)
		}
	}
	for _, spelling := range spellings {
		p := destinationLikePattern(spelling)
		if !seen[p] {
			seen[p] = true
			patterns = append(patterns, p)
		}
	}
	return patterns
}

// findDestinationCandidates queries generated_files and new_path using
// destinationLikePatterns, falling back to FindOperationsWithLedger when
// SQLite LIKE cannot safely narrow the destination.
func (r *BatchFileOperationRepository) findDestinationCandidates(ctx context.Context, destination string) ([]models.BatchFileOperation, error) {
	patterns := destinationLikePatterns(destination)
	if patterns == nil {
		return r.FindOperationsWithLedger(ctx)
	}
	conds := make([]string, 0, len(patterns))
	args := make([]any, 0, len(patterns)*2)
	for _, p := range patterns {
		conds = append(conds, "(generated_files LIKE ? ESCAPE '\\' OR new_path LIKE ? ESCAPE '\\')")
		args = append(args, p, p)
	}
	var rows []models.BatchFileOperation
	err := r.GetDB().WithContext(ctx).
		Where(strings.Join(conds, " OR "), args...).
		Order("id ASC").Find(&rows).Error
	if err != nil {
		return nil, wrapDBErr("find", "batch file operations by destination candidates", err)
	}
	return rows, nil
}

// fallbackSeam factors the cross-form fallback union for testing; scan errors propagate.
type fallbackSeam struct{}

func (fallbackSeam) finish(ctx context.Context, candidates []models.BatchFileOperation, destination string, norm func(string) string, ledgerScan func(context.Context) ([]models.BatchFileOperation, error)) ([]models.BatchFileOperation, error) {
	matched := matchOpsByDestination(candidates, destination, norm)
	// Always union the cross-form candidate scan so equivalent spellings cannot
	// hide behind a partial prefilter hit; surface scan errors.
	fallback, ferr := ledgerScan(ctx)
	if ferr != nil {
		return nil, wrapDBErr("find", "batch file operations by destination fallback", ferr)
	}
	seen := map[uint]bool{}
	for i := range matched {
		seen[matched[i].ID] = true
	}
	for _, op := range matchOpsByDestination(fallback, destination, norm) {
		if !seen[op.ID] {
			matched = append(matched, op)
			seen[op.ID] = true
		}
	}
	return matched, nil
}

// matchOpsByDestination keeps rows journaling the destination, compared under
// the caller's normalizer.
func matchOpsByDestination(ops []models.BatchFileOperation, destination string, norm func(string) string) []models.BatchFileOperation {
	want := norm(destination)
	matched := make([]models.BatchFileOperation, 0, len(ops))
	for _, op := range ops {
		gf, perr := models.ParseGeneratedFiles(op.GeneratedFiles)
		if perr != nil {
			continue // unparsable legacy rows never match a destination journal
		}
		for _, rep := range gf.Replacements {
			if norm(rep.Destination) == want {
				matched = append(matched, op)
				break
			}
		}
	}
	return matched
}

// FindOperationsWithReplacements returns operations whose ledger records at
// least one replacement entry, regardless of revert status.
func (r *BatchFileOperationRepository) FindOperationsWithReplacements(ctx context.Context) ([]models.BatchFileOperation, error) {
	var candidates []models.BatchFileOperation
	err := r.GetDB().WithContext(ctx).
		Where("generated_files LIKE ?", "%\"replacements\"%").
		Order("id ASC").Find(&candidates).Error
	if err != nil {
		return nil, wrapDBErr("find", "batch file operations with replacements", err)
	}
	matched := make([]models.BatchFileOperation, 0, len(candidates))
	for _, op := range candidates {
		gf, perr := models.ParseGeneratedFiles(op.GeneratedFiles)
		if perr != nil {
			continue
		}
		if len(gf.Replacements) > 0 {
			matched = append(matched, op)
		}
	}
	return matched, nil
}

// FindOperationsWithLedger returns every operation carrying a non-empty
// generated-files ledger of any shape.
func (r *BatchFileOperationRepository) FindOperationsWithLedger(ctx context.Context) ([]models.BatchFileOperation, error) {
	var rows []models.BatchFileOperation
	err := r.GetDB().WithContext(ctx).
		Where("generated_files IS NOT NULL AND generated_files <> ''").
		Order("id ASC").Find(&rows).Error
	if err != nil {
		return nil, wrapDBErr("find", "batch file operations with ledger", err)
	}
	return rows, nil
}
