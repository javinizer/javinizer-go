package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/mattn/go-sqlite3"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

func TestBFOCountNoOpByBatchJobIDs_W241_ErrorBranch(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	require.NoError(t, db.DB.Exec("DROP TABLE batch_file_operations").Error)
	_, err := repo.CountNoOpByBatchJobIDs(context.TODO(), []string{"batch-1"})
	assert.Error(t, err)
}

func TestW1CBatchFileOperationRepositoryDestinationSkipsMalformedLedger(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	ctx := context.Background()
	destination := "/cov-w1c/poster.jpg"

	require.NoError(t, repo.Create(ctx, &models.BatchFileOperation{
		BatchJobID:     "cov-w1c-destination",
		MovieID:        "MALFORMED",
		OriginalPath:   "/source/movie.mkv",
		OperationType:  models.OperationTypeCopy,
		GeneratedFiles: `{"replacements":[{"destination":"/cov-w1c/poster.jpg","backup":`,
		RevertStatus:   models.RevertStatusApplied,
	}))

	// The SQL prefilter selects this row because the destination is present,
	// then the exact matcher must skip its malformed legacy JSON.
	rows, err := repo.FindOperationsByDestination(ctx, destination)
	require.NoError(t, err)
	require.Empty(t, rows)
}

func TestW1CBatchFileOperationRepositoryFindOperationsWithReplacementsBranches(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	ctx := context.Background()

	require.NoError(t, repo.Create(ctx, &models.BatchFileOperation{
		BatchJobID:     "cov-w1c-replacements",
		MovieID:        "MALFORMED",
		OriginalPath:   "/source/malformed.mkv",
		OperationType:  models.OperationTypeCopy,
		GeneratedFiles: `{"replacements":broken`,
		RevertStatus:   models.RevertStatusApplied,
	}))
	require.NoError(t, repo.Create(ctx, &models.BatchFileOperation{
		BatchJobID:     "cov-w1c-replacements",
		MovieID:        "EMPTY",
		OriginalPath:   "/source/empty.mkv",
		OperationType:  models.OperationTypeCopy,
		GeneratedFiles: `{"replacements":[]}`,
		RevertStatus:   models.RevertStatusApplied,
	}))
	require.NoError(t, repo.Create(ctx, &models.BatchFileOperation{
		BatchJobID:    "cov-w1c-replacements",
		MovieID:       "VALID",
		OriginalPath:  "/source/valid.mkv",
		OperationType: models.OperationTypeCopy,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Replacements: []models.ReplacementEntry{{
				Destination: "/cov-w1c/valid.jpg",
				Backup:      "/cov-w1c/valid.jpg.bak",
				DestSeq:     1,
			}},
		}),
		RevertStatus: models.RevertStatusApplied,
	}))

	rows, err := repo.FindOperationsWithReplacements(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "VALID", rows[0].MovieID)
}

func TestW1CBatchFileOperationRepositoryFindOperationsWithReplacementsQueryError(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	require.NoError(t, db.Close())

	_, err := repo.FindOperationsWithReplacements(context.Background())
	require.Error(t, err)
}

// seedOrganizedJob inserts an organized jobs row old enough for retention and
// returns its repository handle.
func seedOrganizedJob(t *testing.T, db *DB, jobID string) *JobRepository {
	t.Helper()
	jobRepo := NewJobRepository(db)
	organizedAt := time.Now().UTC().Add(-48 * time.Hour)
	require.NoError(t, jobRepo.Create(context.Background(), &models.Job{
		ID:          jobID,
		Status:      models.JobStatusOrganized,
		Files:       "[]",
		StartedAt:   organizedAt,
		OrganizedAt: &organizedAt,
	}))
	return jobRepo
}

// countOpsForJob returns the number of COMMITTED operation rows for jobID.
//
// Busy-timeout conformance: the fixture connection already carries prod's
// busy handling — newDatabaseTestDB goes through New, and normalizeSQLiteDSN
// appends the same _busy_timeout=5000 to the shared-cache memory DSN that
// file DSNs get. Shared-cache TABLE locks are the one conflict class SQLite
// never routes through the busy handler: a reader/writer racing a held table
// write lock gets SQLITE_LOCKED ("database table is locked") INSTANTLY, so
// busy_timeout has nothing to wait on (Windows scheduling surfaces this
// readily; Linux rarely). Every prod writer absorbs exactly this class via
// retryOnLocked/isLocked; this helper, whose polling callers race the race
// hammer's creators, mirrors that seam with a deadline-bounded retry instead
// of treating a legal blocked observation as fatal. Any non-lock failure
// (schema bugs, real corruption) still aborts the test immediately.
func countOpsForJob(t *testing.T, db *DB, jobID string) int64 {
	t.Helper()
	const lockRetryDeadline = 15 * time.Second
	deadline := time.Now().Add(lockRetryDeadline)
	var lastErr error
	for attempts := 0; ; attempts++ {
		var count int64
		err := db.DB.Model(&models.BatchFileOperation{}).Where("batch_job_id = ?", jobID).Count(&count).Error
		if err == nil {
			return count
		}
		require.True(t, isLocked(err), "count batch_file_operations for %s: %v", jobID, err)
		lastErr = err
		if time.Now().After(deadline) {
			t.Fatalf("batch_file_operations count stayed table-locked past %s (%d attempts): %v", lockRetryDeadline, attempts+1, lastErr)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// TestBFOW248_Create_PruningJobRejectedStatically pins the base fence: with
// the claim already committed, Create is refused with ErrJobPruning and no
// row lands; a live job's create is untouched.
func TestBFOW248_Create_PruningJobRejectedStatically(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	seedOrganizedJob(t, db, "w248-pruned")
	require.NoError(t, db.DB.Exec("UPDATE jobs SET status = ? WHERE id = ?", pruningJobStatus, "w248-pruned").Error)

	op := &models.BatchFileOperation{BatchJobID: "w248-pruned", OriginalPath: "/prune/src.mp4", NewPath: "/prune/dst.mp4"}
	err := repo.Create(context.Background(), op)
	require.ErrorIs(t, err, ErrJobPruning)
	assert.Zero(t, op.ID, "a fenced create must never mint a row id")
	assert.Zero(t, countOpsForJob(t, db, "w248-pruned"))

	// A live job (and a never-persisted job id, the pre-existing allow
	// semantics) still insert.
	live := &models.BatchFileOperation{BatchJobID: "w248-live", OriginalPath: "/live/src.mp4", NewPath: "/live/dst.mp4"}
	require.NoError(t, repo.Create(context.Background(), live))
	assert.NotZero(t, live.ID)
}

// TestBFOW248_Create_ProbeRunsUnderWriteLock is the force-ordered zero-window
// probe: hold the SQLite write lock on a second connection, start Create for
// a LIVE job (its single statement needs the writer lock, so it cannot insert
// early), then commit the retention claim from the lock holder. The blocked
// competitor is observed portably: on Linux/macOS the statement waits on the
// busy timeout, while Windows shared-cache table locks bypass the busy
// handler and fail it fast with the SQLITE_BUSY/SQLITE_LOCKED class (the
// retryOnLocked budget then expires before release) — both legal blocked
// observations, since nothing was committed. The released (or re-issued)
// Create statement evaluates its WHERE NOT EXISTS probe against the
// now-committed pruning status — under the old pre-check shape the check had
// already read "live" and the insert would have landed on the pruned job.
func TestBFOW248_Create_ProbeRunsUnderWriteLock(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	seedOrganizedJob(t, db, "w248-race")

	ctx := context.Background()
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	holder, err := sqlDB.Conn(ctx)
	require.NoError(t, err)
	defer func() { _ = holder.Close() }()

	_, err = holder.ExecContext(ctx, "BEGIN IMMEDIATE")
	require.NoError(t, err)
	committed := false
	defer func() {
		if !committed {
			_, _ = holder.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	done := make(chan error, 1)
	go func() {
		done <- repo.Create(ctx, &models.BatchFileOperation{BatchJobID: "w248-race", OriginalPath: "/race/src.mp4", NewPath: "/race/dst.mp4"})
	}()

	// The create must NOT insert while the writer lock is held: it is gated on
	// the lock from its first (only) statement — including the probe. A legal
	// blocked observation is either "still waiting after 250ms" or an
	// SQLITE_BUSY/SQLITE_LOCKED-class error (a write that committed nothing);
	// illegal is any non-lock outcome during the held window — success would
	// be the both-committed interleave this probe exists to kill.
	blockedEarly := false
	select {
	case earlyErr := <-done:
		require.True(t, isLocked(earlyErr), "Create returned a non-lock outcome while the writer lock was held — the probe is not inside the write path: %v", earlyErr)
		blockedEarly = true
	case <-time.After(250 * time.Millisecond):
	}

	// Commit the sweep claim from the lock holder (mirrors
	// DeleteOrganizedOlderThan's status flip) and release the lock.
	_, err = holder.ExecContext(ctx, "UPDATE jobs SET status = ? WHERE id = ?", pruningJobStatus, "w248-race")
	require.NoError(t, err)
	_, err = holder.ExecContext(ctx, "COMMIT")
	require.NoError(t, err)
	committed = true

	if blockedEarly {
		// The fast-failed competitor committed nothing; pin the same fence
		// directly: a create issued now evaluates its probe against the
		// committed claim and must be rejected.
		err = repo.Create(ctx, &models.BatchFileOperation{BatchJobID: "w248-race", OriginalPath: "/race/after.mp4", NewPath: "/race/dst.mp4"})
		require.ErrorIs(t, err, ErrJobPruning, "a create evaluated after the committed claim must be fenced")
	} else {
		createErr := <-done
		require.ErrorIs(t, createErr, ErrJobPruning, "the probe must observe the claim committed while it waited for the lock")
	}
	assert.Zero(t, countOpsForJob(t, db, "w248-race"))
}

// TestBFOW248_Create_CommittedRowIncludedInSweepSnapshot pins the OTHER
// ordering: a create committed before the claim is necessarily part of the
// sweep's op snapshot (it commits before the claim can land), so the cleanup
// hook sees it and the follow-up delete removes it — never an orphaned live
// ledger row.
func TestBFOW248_Create_CommittedRowIncludedInSweepSnapshot(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	jobRepo := seedOrganizedJob(t, db, "w248-snap")

	op := &models.BatchFileOperation{BatchJobID: "w248-snap", OriginalPath: "/snap/src.mp4", NewPath: "/snap/dst.mp4", OperationType: models.OperationTypeMove}
	require.NoError(t, repo.Create(context.Background(), op))
	require.NotZero(t, op.ID)

	snapshotted := map[uint]bool{}
	jobRepo.SetOrganizedJobPruneHook(func(_ context.Context, ops []models.BatchFileOperation) error {
		for _, o := range ops {
			snapshotted[o.ID] = true
		}
		return nil
	})

	require.NoError(t, jobRepo.DeleteOrganizedOlderThan(context.Background(), time.Now().UTC().Add(-24*time.Hour)))
	assert.True(t, snapshotted[op.ID], "a row committed before the claim must ride the sweep snapshot")
	assert.Zero(t, countOpsForJob(t, db, "w248-snap"), "the sweep deletes the snapshotted row")
}

// TestBFOW248_CreateBatch_PruneFenceRollsBackWholeBatch pins per-statement
// fencing inside the batch transaction: a claim committed against ANY target
// job rejects the batch atomically — no partially journaled batch (a split
// batch would corrupt revert bookkeeping).
func TestBFOW248_CreateBatch_PruneFenceRollsBackWholeBatch(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	seedOrganizedJob(t, db, "w248-batch-live")
	seedOrganizedJob(t, db, "w248-batch-pruned")
	require.NoError(t, db.DB.Exec("UPDATE jobs SET status = ? WHERE id = ?", pruningJobStatus, "w248-batch-pruned").Error)

	ops := []*models.BatchFileOperation{
		{BatchJobID: "w248-batch-live", OriginalPath: "/b/1.mp4", NewPath: "/d/1.mp4"},
		{BatchJobID: "w248-batch-pruned", OriginalPath: "/b/2.mp4", NewPath: "/d/2.mp4"},
	}
	err := repo.CreateBatch(context.Background(), ops)
	require.ErrorIs(t, err, ErrJobPruning)
	// ops[0].ID may carry its in-memory RETURNING id from before the
	// rollback (same as the old GORM path); only COMMITTED state matters.
	assert.Zero(t, countOpsForJob(t, db, "w248-batch-live"), "the unfenced sibling row must roll back too")
	assert.Zero(t, countOpsForJob(t, db, "w248-batch-pruned"))
}

// TestBFOW248_CreateBatch_StatementErrorRollsBack pins the non-fence failure
// arm of the batch write path (and the empty-batch no-DB-touch early return).
func TestBFOW248_CreateBatch_StatementErrorRollsBack(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	require.NoError(t, db.DB.Exec("DROP TABLE batch_file_operations").Error)

	// Empty batch: a no-op contract that must not touch the (broken) schema.
	require.NoError(t, repo.CreateBatch(context.Background(), nil))

	err := repo.CreateBatch(context.Background(), []*models.BatchFileOperation{
		{BatchJobID: "w248-broken", OriginalPath: "/b/1.mp4", NewPath: "/d/1.mp4"},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "create batch file operation")
	assert.NotErrorIs(t, err, ErrJobPruning, "a statement failure must not masquerade as the prune fence")
}

// TestBFOW248_CreateBatch_DefaultsParity pins the schema-default parity of
// the hand-bound insert: zero-valued enum/status fields land as the schema
// defaults exactly like the GORM Create they replace, stamped timestamps bind
// and report back, and caller-preset values persist verbatim.
func TestBFOW248_CreateBatch_DefaultsParity(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)

	presetCreated := time.Date(2023, 3, 4, 5, 6, 7, 0, time.UTC)
	presetUpdated := presetCreated.Add(time.Hour)
	bare := &models.BatchFileOperation{BatchJobID: "w248-parity", OriginalPath: "/p/bare.mp4", NewPath: "/q/bare.mp4"}
	full := &models.BatchFileOperation{
		BatchJobID:     "w248-parity",
		MovieID:        "PAR-001",
		OriginalPath:   "/p/full.mp4",
		NewPath:        "/q/full.mp4",
		OperationType:  models.OperationTypeCopy,
		RevertStatus:   models.RevertStatusNoOp,
		InPlaceRenamed: true,
		CreatedAt:      presetCreated,
		UpdatedAt:      presetUpdated,
	}
	require.NoError(t, repo.CreateBatch(context.Background(), []*models.BatchFileOperation{bare, full}))
	require.NotZero(t, bare.ID)
	require.NotZero(t, full.ID)

	// Assign-back parity with the old GORM create callbacks.
	assert.Equal(t, models.OperationTypeMove, bare.OperationType)
	assert.Equal(t, models.RevertStatusApplied, bare.RevertStatus)
	assert.False(t, bare.CreatedAt.IsZero(), "create stamps created_at on the record")
	assert.False(t, bare.UpdatedAt.IsZero())

	gotBare, err := repo.FindByID(context.Background(), bare.ID)
	require.NoError(t, err)
	assert.Equal(t, models.OperationTypeMove, gotBare.OperationType)
	assert.Equal(t, models.RevertStatusApplied, gotBare.RevertStatus)
	assert.False(t, gotBare.CreatedAt.IsZero())

	gotFull, err := repo.FindByID(context.Background(), full.ID)
	require.NoError(t, err)
	assert.Equal(t, models.OperationTypeCopy, gotFull.OperationType)
	assert.Equal(t, models.RevertStatusNoOp, gotFull.RevertStatus)
	assert.True(t, gotFull.InPlaceRenamed)
	assert.WithinDuration(t, presetCreated, gotFull.CreatedAt, time.Microsecond)
	assert.WithinDuration(t, presetUpdated, gotFull.UpdatedAt, time.Microsecond)
}

// TestBFOW248_Create_RaceSweepClosesWindow is the race-gate hammer: creators
// loop against a job while the retention sweep claims it. Invariants:
//
//   - no create reports anything but success, ErrJobPruning, or an exhausted
//     transient-lock retry (a legal blocked observation on the Windows
//     fail-fast table-lock path — nothing was committed, so it can never
//     orphan a row; anything else is the illegal class);
//   - once the claim is committed (observable inside the cleanup hook), EVERY
//     subsequent create/batch is refused — proven deterministically by direct
//     main-thread probes rather than worker timing, so no late-but-successful
//     insert can orphan a ledger row;
//   - every row created successfully pre-claim appears in the sweep snapshot
//     and is deleted by the sweep (zero rows survive).
func TestBFOW248_Create_RaceSweepClosesWindow(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	jobRepo := seedOrganizedJob(t, db, "w248-hammer")

	var mu sync.Mutex
	successIDs := map[uint]bool{}
	snapshotIDs := map[uint]bool{}
	rejections := 0
	lockBlocked := 0
	var unexpectedErrs []error

	claimCommitted := make(chan struct{})
	releaseHook := make(chan struct{})
	jobRepo.SetOrganizedJobPruneHook(func(_ context.Context, ops []models.BatchFileOperation) error {
		mu.Lock()
		for _, o := range ops {
			snapshotIDs[o.ID] = true
		}
		mu.Unlock()
		close(claimCommitted)
		<-releaseHook
		return nil
	})

	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; ; i++ {
				op := &models.BatchFileOperation{
					BatchJobID:   "w248-hammer",
					OriginalPath: fmt.Sprintf("/hammer/%d/%d.mp4", worker, i),
					NewPath:      "/hammer/dst.mp4",
				}
				err := repo.Create(context.Background(), op)
				if err != nil {
					// The first terminal error ends this worker's loop; assertions
					// run on the main goroutine after wg.Wait. Legal terminal
					// outcomes: the prune fence, or an exhausted transient-lock
					// retry (Windows shared-cache table locks fail fast with no
					// busy-handler cover, so a contended create can burn its
					// retryOnLocked budget — a blocked write that committed
					// nothing). Any other error is the illegal class.
					mu.Lock()
					switch {
					case errors.Is(err, ErrJobPruning):
						rejections++
					case isLocked(err):
						lockBlocked++
					default:
						unexpectedErrs = append(unexpectedErrs, err)
					}
					mu.Unlock()
					return
				}
				mu.Lock()
				successIDs[op.ID] = true
				mu.Unlock()
				// Yield between inserts so the sweep claim can interleave: shared
				// cache + memory journal surfaces table-lock conflicts immediately
				// (no busy-handler cover), and a back-to-back write loop would
				// starve the claim forever under -race.
				time.Sleep(time.Millisecond)
			}
		}(w)
	}

	// Wait until at least one creator row is committed, THEN claim+snapshot:
	// the cleanup hook fires only for a non-empty op snapshot, so a fixed
	// sleep cannot gate this deterministically under -race slowdowns. The hook
	// blocks inside the sweep so the committed-claim window can be probed.
	waitDeadline := time.Now().Add(10 * time.Second)
	for countOpsForJob(t, db, "w248-hammer") == 0 {
		if time.Now().After(waitDeadline) {
			t.Fatal("creators never journaled a row before the claim")
		}
		time.Sleep(2 * time.Millisecond)
	}
	// Claim+snapshot may need several attempts under writer pressure: the
	// retention claim rides NO retryOnLocked seam of its own, and transient
	// table-lock conflicts surface immediately on this shared-cache fixture —
	// retry the sweep (the same retryOnLocked seam the write paths use) until
	// its hook fires. A nil-error finish without the hook would mean the claim
	// landed on an empty snapshot, contradicting the ≥1-row gate above.
	sweepDone := make(chan error, 1)
	claimed := false
	for attempt := 0; attempt < 30 && !claimed; attempt++ {
		go func() {
			sweepDone <- jobRepo.DeleteOrganizedOlderThan(context.Background(), time.Now().UTC().Add(-24*time.Hour))
		}()
		select {
		case <-claimCommitted:
			claimed = true
		case sweepErr := <-sweepDone:
			if sweepErr == nil {
				t.Fatal("sweep claim landed but the cleanup hook never fired (empty snapshot despite committed rows)")
			}
			time.Sleep(10 * time.Millisecond)
		case <-time.After(30 * time.Second):
			t.Fatal("sweep cleanup hook never fired — the claim must eventually interleave with creator writes")
		}
	}
	if !claimed {
		t.Fatal("sweep claim could not land within the attempt budget")
	}

	// Once the claim is committed, the window is closed: every late create is
	// refused. Between each probe, creators above hit their first rejection
	// and stop, so wg converges while the hook still holds the sweep.
	for i := 0; i < 4; i++ {
		err := repo.Create(context.Background(), &models.BatchFileOperation{BatchJobID: "w248-hammer", OriginalPath: fmt.Sprintf("/hammer/late/%d.mp4", i), NewPath: "/hammer/dst.mp4"})
		require.ErrorIs(t, err, ErrJobPruning, "create after the committed claim must be fenced")
	}
	err := repo.CreateBatch(context.Background(), []*models.BatchFileOperation{
		{BatchJobID: "w248-hammer", OriginalPath: "/hammer/late-batch/1.mp4", NewPath: "/hammer/dst.mp4"},
		{BatchJobID: "w248-hammer", OriginalPath: "/hammer/late-batch/2.mp4", NewPath: "/hammer/dst.mp4"},
	})
	require.ErrorIs(t, err, ErrJobPruning, "create-batch after the committed claim must be fenced")

	wg.Wait()
	mu.Lock()
	assert.Empty(t, unexpectedErrs, "only the prune fence or an exhausted transient-table-lock retry may refuse a create: %v", unexpectedErrs)
	fenceHits := rejections
	blockedWrites := lockBlocked
	mu.Unlock()
	// Seat-level breadth is calibrated, not loose: every creator exits on
	// exactly one legal terminal observation, and the fence is proved
	// deterministically by the five direct probes above — the both-committed
	// interleave this test exists to kill cannot hide behind a blocked write,
	// because a blocked write committed nothing while snapshot disjointness
	// and the zero-survivor assert below run over only COMMITTED state.
	assert.Equal(t, 4, fenceHits+blockedWrites, "every creator exits on exactly one terminal observation")
	assert.Greater(t, fenceHits, 0, "at least one creator observed the fence directly")

	close(releaseHook)
	require.NoError(t, <-sweepDone)

	mu.Lock()
	defer mu.Unlock()
	for id := range successIDs {
		assert.True(t, snapshotIDs[id], "a successful pre-claim create MUST ride the sweep snapshot (orphan ledger → silent revert loss)")
	}
	assert.Equal(t, len(successIDs), len(snapshotIDs))
	assert.Greater(t, len(successIDs), 0, "the hammer must have journaled rows before the claim (fixture sanity)")
	assert.Zero(t, countOpsForJob(t, db, "w248-hammer"), "the sweep deletes exactly the snapshotted rows; no op row survives")
	_, findErr := jobRepo.FindByID(context.Background(), "w248-hammer")
	assert.ErrorIs(t, findErr, ErrNotFound, "the depleted job row is deleted by the sweep")
}

// TestBatchFileOperationRepository_Create_PermanentFailure pins the
// retryOnLocked-wrapped error arm of Create (#244): a non-transient failure
// (missing table) is not classified "locked", so it propagates immediately
// with the wrapped "create" label.
func TestBatchFileOperationRepository_Create_PermanentFailure(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	require.NoError(t, db.DB.Exec("DROP TABLE batch_file_operations").Error)

	err := repo.Create(context.Background(), &models.BatchFileOperation{
		BatchJobID:    "job-create-failure",
		OriginalPath:  "/failure/source.mp4",
		NewPath:       "/failure/dest.mp4",
		OperationType: models.OperationTypeMove,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "create batch file operation")
}

// TestFindDestinationCandidates_QueryErrorSurfaces: a fallback scan failure
// must propagate (R7-2), never masquerade as absence — destructive callers
// treat unknown ownership as keep-and-retry.
func TestFindDestinationCandidates_QueryErrorSurfaces(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	ctx := context.Background()
	require.NoError(t, repo.Create(ctx, &models.BatchFileOperation{
		BatchJobID: "job-err", MovieID: "ERR-001", OriginalPath: "/src/err.mkv", NewPath: "/lib/err.mkv",
		OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied,
	}))

	// Removing the new_path column breaks ONLY the fallback OR leg — the
	// generated_files prefilter still answers.
	require.NoError(t, db.DB.Exec("ALTER TABLE batch_file_operations DROP COLUMN new_path").Error)

	_, err := repo.findDestinationCandidates(ctx, "/lib/err.mkv")
	require.Error(t, err)

	_, err = repo.FindOperationsByDestination(ctx, "/lib/err.mkv")
	require.Error(t, err, "fallback failure must surface, not masquerade as absence")
}

// forceCaseFoldEnvironmentW9 pins BOTH destination-key seams for deterministic
// cross-platform runs: Windows separator policy (both spellings fold to one
// key) and a case-insensitive root probe (case folds without a host probe).
func forceCaseFoldEnvironmentW9(t *testing.T) {
	t.Helper()
	prevSep := fsutil.PathBackslashesAreSeparators
	fsutil.PathBackslashesAreSeparators = true
	prevProbe := fsutil.CaseSensitiveProbe
	fsutil.CaseSensitiveProbe = func(string) (bool, error) { return false, nil }
	fsutil.ResetCaseSensitivityCache()
	t.Cleanup(func() {
		fsutil.PathBackslashesAreSeparators = prevSep
		fsutil.CaseSensitiveProbe = prevProbe
		fsutil.ResetCaseSensitivityCache()
	})
}

// TestFindOperationsByDestinationW9_UnicodeCaseCrossSpelling: a row journaled
// with the uppercase backslash spelling is found by a lowercase slash query.
// Wave-16: this rides the FULL-LEDGER fallback now — the behavioral probe
// proving it is the decoy ledger row, which shows up in the UN-prefiltered
// candidate fetch but is rejected by the caller's exact matcher.
func TestFindOperationsByDestinationW9_UnicodeCaseCrossSpelling(t *testing.T) {
	forceCaseFoldEnvironmentW9(t)
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	ctx := context.Background()

	id := seedDestJournalRowW8(t, repo, "W9-UAUT", `D:\Media\Ä.jpg`, 11)
	decoyID := seedDestJournalRowW8(t, repo, "W9-UDECOY", `D:\Media\Poster.jpg`, 99)

	require.Nil(t, destinationLikePatterns("D:/Media/ä.jpg"), "foldable non-ASCII → fallback, not a variant set")
	candidates, err := repo.findDestinationCandidates(ctx, "D:/Media/ä.jpg")
	require.NoError(t, err)
	ids := make([]uint, 0, len(candidates))
	for _, c := range candidates {
		ids = append(ids, c.ID)
	}
	require.Contains(t, ids, decoyID,
		"behavioral probe: the un-prefiltered scan hydrates even nonmatching ledger rows")
	require.Contains(t, ids, id)

	rows, err := repo.FindOperationsByDestination(ctx, "D:/Media/ä.jpg")
	require.NoError(t, err)
	require.Len(t, rows, 1, "the in-process exact matcher keeps only the live chain")
	require.Equal(t, id, rows[0].ID)
	require.Equal(t, int64(11), maxJournaledSeqW8(t, rows), "sequence allocation rides the rescued row")
}

// seedDestJournalRowW8 inserts one operation journaling a replacement for
// dest (spelling kept verbatim) and returns its row id.
func seedDestJournalRowW8(t *testing.T, repo *BatchFileOperationRepository, movieID, dest string, seq int64) uint {
	t.Helper()
	op := &models.BatchFileOperation{
		BatchJobID: "job-w8-sep", MovieID: movieID,
		OriginalPath: "/src/" + movieID + ".mkv", NewPath: "/lib/" + movieID + ".mkv",
		OperationType: models.OperationTypeMove,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Replacements: []models.ReplacementEntry{{
				Destination: dest,
				Backup:      dest + ".dlbak.0123456789abcdef",
				DestSeq:     seq,
			}},
		}),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(context.Background(), op))
	return op.ID
}

// maxJournaledSeqW8 mirrors the caller-side nextDestSequence computation:
// max journaled DestSeq across matching rows (the next sequence is max+1).
func maxJournaledSeqW8(t *testing.T, rows []models.BatchFileOperation) int64 {
	t.Helper()
	var max int64
	for _, row := range rows {
		gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
		require.NoError(t, err)
		for _, rep := range gf.Replacements {
			if rep.DestSeq > max {
				max = rep.DestSeq
			}
		}
	}
	return max
}

func seedJournalTxRow(t *testing.T, repo *BatchFileOperationRepository, gf models.GeneratedFilesJSON) *models.BatchFileOperation {
	t.Helper()
	op := &models.BatchFileOperation{
		BatchJobID:     "job-journal-tx",
		MovieID:        "TX-001",
		OriginalPath:   "/src/tx.mkv",
		OperationType:  models.OperationTypeMove,
		RevertStatus:   models.RevertStatusApplied,
		GeneratedFiles: models.MarshalLedgerJSON(gf),
	}
	require.NoError(t, repo.Create(context.Background(), op))
	return op
}

func TestUpdateJournalInTx_MergePersists(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	ctx := context.Background()
	op := seedJournalTxRow(t, repo, models.GeneratedFilesJSON{
		Replacements: []models.ReplacementEntry{{Destination: "/dst/a.jpg", Backup: "/dst/a.jpg.dlbak.1", DestSeq: 1}},
	})

	var sawCurrent models.BatchFileOperation
	err := repo.UpdateJournalInTx(ctx, op.ID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		sawCurrent = *current
		gf, perr := models.ParseGeneratedFiles(current.GeneratedFiles)
		require.NoError(t, perr)
		gf.Replacements = append(gf.Replacements, models.ReplacementEntry{Destination: "/dst/b.jpg", Backup: "/dst/b.jpg.dlbak.1", DestSeq: 1, Installed: true})
		return gf, true, nil
	})
	require.NoError(t, err)
	require.Equal(t, op.ID, sawCurrent.ID, "fn sees the requested row id")
	require.Equal(t, models.RevertStatusApplied, sawCurrent.RevertStatus, "fn sees the committed revert status")

	row, err := repo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	require.Len(t, gf.Replacements, 2, "merge result committed")
	require.Equal(t, "/dst/b.jpg", gf.Replacements[1].Destination)
	require.True(t, gf.Replacements[1].Installed)
	require.Equal(t, models.RevertStatusApplied, row.RevertStatus, "non-journal columns untouched")
	require.Equal(t, op.MovieID, row.MovieID)
	require.False(t, row.UpdatedAt.Before(op.UpdatedAt), "updated_at stamped forward like Save")
}

func TestUpdateJournalInTx_PersistFalseLeavesRowUntouched(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	ctx := context.Background()
	op := seedJournalTxRow(t, repo, models.GeneratedFilesJSON{Roots: []string{"/dst/root"}})
	before, err := repo.FindByID(ctx, op.ID)
	require.NoError(t, err)

	var sawRaw string
	err = repo.UpdateJournalInTx(ctx, op.ID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		sawRaw = current.GeneratedFiles
		return models.GeneratedFilesJSON{Roots: []string{"/elsewhere"}}, false, nil
	})
	require.NoError(t, err)
	require.Equal(t, before.GeneratedFiles, sawRaw, "fn observes the persisted ledger")
	after, err := repo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	require.Equal(t, before.GeneratedFiles, after.GeneratedFiles, "persist=false commits untouched")
	require.Equal(t, before.UpdatedAt, after.UpdatedAt, "no write means no timestamp bump")
}

func TestUpdateJournalInTx_MissingRowReportsErrNotFound(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	called := false
	err := repo.UpdateJournalInTx(context.Background(), 424242, func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		called = true
		return models.GeneratedFilesJSON{}, true, nil
	})
	require.Error(t, err)
	require.ErrorIs(t, err, ErrNotFound)
	require.False(t, called, "fn never runs when the row is absent")
}

func TestUpdateJournalInTx_NilMergeFunctionRefused(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	require.Error(t, repo.UpdateJournalInTx(context.Background(), 1, nil))
}

func TestUpdateJournalInTx_FnErrorRollsBack(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	ctx := context.Background()
	op := seedJournalTxRow(t, repo, models.GeneratedFilesJSON{Roots: []string{"/dst/root"}})
	sentinel := errors.New("merge conflict detected")

	err := repo.UpdateJournalInTx(ctx, op.ID, func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		return models.GeneratedFilesJSON{}, true, sentinel
	})
	require.ErrorIs(t, err, sentinel, "fn errors propagate verbatim")

	row, ferr := repo.FindByID(ctx, op.ID)
	require.NoError(t, ferr)
	require.Equal(t, op.GeneratedFiles, row.GeneratedFiles, "rolled back — nothing persisted")
}

// stubConnPool makes gorm's DB() return ErrInvalidDB — the *sql.DB
// acquisition leg of UpdateJournalInTx.
type stubConnPool struct{}

func (stubConnPool) PrepareContext(context.Context, string) (*sql.Stmt, error) {
	return nil, errors.New("stub conn pool")
}

func (stubConnPool) ExecContext(context.Context, string, ...interface{}) (sql.Result, error) {
	return nil, errors.New("stub conn pool")
}

func (stubConnPool) QueryContext(context.Context, string, ...interface{}) (*sql.Rows, error) {
	return nil, errors.New("stub conn pool")
}

func (stubConnPool) QueryRowContext(context.Context, string, ...interface{}) *sql.Row {
	return &sql.Row{}
}

func TestUpdateJournalInTx_InvalidSQLDB(t *testing.T) {
	repo := NewBatchFileOperationRepository(&DB{DB: &gorm.DB{Config: &gorm.Config{ConnPool: stubConnPool{}}}})
	err := repo.UpdateJournalInTx(context.Background(), 1, func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		return models.GeneratedFilesJSON{}, true, nil
	})
	require.Error(t, err)
}

func TestUpdateJournalInTx_ClosedDBConnFails(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	closed, err := db.DB.DB()
	require.NoError(t, err)
	require.NoError(t, closed.Close())
	err = repo.UpdateJournalInTx(context.Background(), 1, func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		return models.GeneratedFilesJSON{}, true, nil
	})
	require.Error(t, err)
}

func TestUpdateJournalInTx_MissingTableFailsReRead(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	require.NoError(t, db.DB.Exec("DROP TABLE batch_file_operations").Error)
	err := repo.UpdateJournalInTx(context.Background(), 1, func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		return models.GeneratedFilesJSON{}, true, nil
	})
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrNotFound, "a schema failure is not a missing row")
}

func TestUpdateJournalInTx_RejectedPersistRollsBack(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	ctx := context.Background()
	op := seedJournalTxRow(t, repo, models.GeneratedFilesJSON{Roots: []string{"/dst/root"}})

	// A failing trigger turns the UPDATE leg down deterministically after fn
	// has merged; the row must keep its pre-transaction bytes.
	require.NoError(t, db.DB.Exec("CREATE TRIGGER reject_journal_update BEFORE UPDATE ON batch_file_operations BEGIN SELECT RAISE(FAIL, 'journal update rejected'); END").Error)
	err := repo.UpdateJournalInTx(ctx, op.ID, func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		return models.GeneratedFilesJSON{Roots: []string{"/elsewhere"}}, true, nil
	})
	require.Error(t, err)
	require.NoError(t, db.DB.Exec("DROP TRIGGER reject_journal_update").Error)

	row, ferr := repo.FindByID(ctx, op.ID)
	require.NoError(t, ferr)
	require.Equal(t, op.GeneratedFiles, row.GeneratedFiles, "the rejected write rolled back")
}

func TestUpdateJournalInTx_BeginContentionHonorsBusyHandling(t *testing.T) {
	// A competing writer holding BEGIN IMMEDIATE with a zero busy timeout on
	// the repo's pool makes the BEGIN leg fail fast instead of hanging.
	dir := t.TempDir()
	dsn := filepath.Join(dir, "busy.db")
	seed, err := New(&Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
	require.NoError(t, err)
	require.NoError(t, seed.RunMigrationsOnStartup(context.Background()))
	seedJournalTxRow(t, NewBatchFileOperationRepository(seed), models.GeneratedFilesJSON{Roots: []string{"/dst/root"}})
	require.NoError(t, seed.Close())

	holder, err := sql.Open("sqlite3", dsn)
	require.NoError(t, err)
	defer func() { _ = holder.Close() }()
	holderConn, err := holder.Conn(context.Background())
	require.NoError(t, err)
	_, err = holderConn.ExecContext(context.Background(), "BEGIN IMMEDIATE")
	require.NoError(t, err)
	defer func() {
		_, _ = holderConn.ExecContext(context.Background(), "ROLLBACK")
		_ = holderConn.Close()
	}()

	raw, err := sql.Open("sqlite3", dsn+"?_busy_timeout=0")
	require.NoError(t, err)
	defer func() { _ = raw.Close() }()
	gdb, err := gorm.Open(sqlite.Dialector{Conn: raw}, &gorm.Config{})
	require.NoError(t, err)
	repo := NewBatchFileOperationRepository(&DB{DB: gdb})

	err = repo.UpdateJournalInTx(context.Background(), 1, func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		return models.GeneratedFilesJSON{}, true, nil
	})
	require.Error(t, err)
	var sqliteErr sqlite3.Error
	require.True(t, errors.As(err, &sqliteErr), "the BEGIN contention surfaces as a sqlite busy/locked error, got %v", err)
}

// TestUpdateJournalInTx_CrossProcessJournalRace is the durable regression for
// review 4960250562: an apply-arm (record + confirm on destination A) racing a
// revert-consume (destination B) of the SAME operation row through two
// independent connection pools over one file database. A gate between the
// in-transaction re-read and the commit makes the stale-snapshot window
// deterministic: before the transaction, B would have read the same snapshot
// as A and A's late-commit would have resurrected B's consumed entry
// (last-write-wins). With BEGIN IMMEDIATE, B's re-read strictly follows A's
// commit, so the final ledger carries A's armed+installed entry and NOT B's
// consumed one.
func TestUpdateJournalInTx_CrossProcessJournalRace(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dsn := filepath.Join(dir, "race.db")

	dbA, err := New(&Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
	require.NoError(t, err)
	require.NoError(t, dbA.RunMigrationsOnStartup(ctx))
	defer func() { _ = dbA.Close() }()
	repoA := NewBatchFileOperationRepository(dbA)

	destB := "/dst/race/poster.jpg"
	entryB := models.ReplacementEntry{Destination: destB, Backup: destB + ".dlbak.b", DestSeq: 3, Installed: true}
	op := seedJournalTxRow(t, repoA, models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{entryB}})

	// Second pool over the SAME file: the cross-process analogue — no shared
	// process lock, no shared destination marker.
	dbB, err := New(&Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
	require.NoError(t, err)
	defer func() { _ = dbB.Close() }()
	repoB := NewBatchFileOperationRepository(dbB)

	destA := "/dst/race/fanart.jpg"
	aReRead := make(chan struct{})
	aProceed := make(chan struct{})
	aErr := make(chan error, 1)

	// Apply side: arm destination A. The fn gate holds the write transaction
	// open between the row re-read and the commit.
	go func() {
		aErr <- repoA.UpdateJournalInTx(ctx, op.ID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
			close(aReRead)
			<-aProceed
			gf, perr := models.ParseGeneratedFiles(current.GeneratedFiles)
			if perr != nil {
				return models.GeneratedFilesJSON{}, false, perr
			}
			gf.Replacements = append(gf.Replacements, models.ReplacementEntry{
				Destination: destA, Backup: destA + ".dlbak.a", DestSeq: 1,
			})
			return gf, true, nil
		})
	}()

	<-aReRead
	bErr := make(chan error, 1)
	var bSawA bool
	// Revert side: consume destination B. BEGIN IMMEDIATE blocks until A
	// commits, so B's in-transaction re-read MUST observe A's entry.
	go func() {
		bErr <- repoB.UpdateJournalInTx(ctx, op.ID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
			gf, perr := models.ParseGeneratedFiles(current.GeneratedFiles)
			if perr != nil {
				return models.GeneratedFilesJSON{}, false, perr
			}
			kept := gf.Replacements[:0]
			for _, e := range gf.Replacements {
				if e.Destination == destA {
					bSawA = true
					kept = append(kept, e)
					continue
				}
				if e.Destination == destB {
					continue // consumed
				}
				kept = append(kept, e)
			}
			if !bSawA {
				return models.GeneratedFilesJSON{}, false, errors.New("stale snapshot: apply-arm not visible inside revert-consume transaction")
			}
			gf.Replacements = kept
			return gf, true, nil
		})
	}()
	close(aProceed) // release A so B can proceed after A's commit

	require.NoError(t, <-aErr, "apply-arm transaction")
	require.NoError(t, <-bErr, "revert-consume transaction")
	require.True(t, bSawA, "B re-read the ledger strictly after A's commit")

	// Apply side completes the flow: confirm the armed entry installed.
	require.NoError(t, repoA.UpdateJournalInTx(ctx, op.ID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		gf, perr := models.ParseGeneratedFiles(current.GeneratedFiles)
		if perr != nil {
			return models.GeneratedFilesJSON{}, false, perr
		}
		for i := range gf.Replacements {
			if gf.Replacements[i].Destination == destA {
				gf.Replacements[i].Installed = true
			}
		}
		return gf, true, nil
	}))

	row, err := repoB.FindByID(ctx, op.ID)
	require.NoError(t, err)
	gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	require.Len(t, gf.Replacements, 1, "one entry survives: no resurrection, no clobber")
	survivor := gf.Replacements[0]
	require.Equal(t, destA, survivor.Destination, "the apply's entry is armed on the row")
	require.True(t, survivor.Installed, "the apply's entry is confirmed installed")
	require.Equal(t, destA+".dlbak.a", survivor.Backup)
}

// TestUpdateJournalInTx_ConcurrentAppendsPreserveAllEntries hammers one
// operation row with two goroutines × 50 journal appends through TWO
// independent connection pools over one file database (the cross-process
// analogue of an apply and a revert racing on the same row). The final
// journal must contain exactly all 100 entries — no lost appends, no
// resurrected snapshots.
func TestUpdateJournalInTx_ConcurrentAppendsPreserveAllEntries(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dsn := filepath.Join(dir, "append-race.db")

	dbA, err := New(&Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
	require.NoError(t, err)
	require.NoError(t, dbA.RunMigrationsOnStartup(ctx))
	defer func() { _ = dbA.Close() }()
	repoA := NewBatchFileOperationRepository(dbA)

	op := &models.BatchFileOperation{
		BatchJobID: "job-append-race", MovieID: "APR-001", OriginalPath: "/src/apr.mkv",
		OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{}),
	}
	require.NoError(t, repoA.Create(ctx, op))

	dbB, err := New(&Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
	require.NoError(t, err)
	defer func() { _ = dbB.Close() }()
	repoB := NewBatchFileOperationRepository(dbB)

	appendEntries := func(repo *BatchFileOperationRepository, side string) error {
		for i := 0; i < 50; i++ {
			dest := fmt.Sprintf("/dst/%s/%02d/poster.jpg", side, i)
			backup := fmt.Sprintf("/dst/%s/%02d/poster.jpg.dlbak.%016x", side, i, i+1)
			seq := int64(i + 1)
			if err := repo.UpdateJournalInTx(ctx, op.ID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
				gf, perr := models.ParseGeneratedFiles(current.GeneratedFiles)
				if perr != nil {
					return models.GeneratedFilesJSON{}, false, perr
				}
				gf.Replacements = append(gf.Replacements, models.ReplacementEntry{Destination: dest, Backup: backup, DestSeq: seq})
				return gf, true, nil
			}); err != nil {
				return fmt.Errorf("%s append %d: %w", side, i, err)
			}
		}
		return nil
	}

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	go func() { defer wg.Done(); errs <- appendEntries(repoA, "apply") }()
	go func() { defer wg.Done(); errs <- appendEntries(repoB, "revert") }()
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	row, err := repoA.FindByID(ctx, op.ID)
	require.NoError(t, err)
	gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	require.Len(t, gf.Replacements, 100, "every concurrent append committed exactly once")

	seen := map[string]bool{}
	for _, e := range gf.Replacements {
		require.False(t, seen[e.Backup], "duplicate entry %s — an append was double-committed", e.Backup)
		seen[e.Backup] = true
	}
	for i := 0; i < 50; i++ {
		require.True(t, seen[fmt.Sprintf("/dst/apply/%02d/poster.jpg.dlbak.%016x", i, i+1)], "apply-side append %d survived", i)
		require.True(t, seen[fmt.Sprintf("/dst/revert/%02d/poster.jpg.dlbak.%016x", i, i+1)], "revert-side append %d survived", i)
	}
}

var errW15BOracle = errors.New("w15b injected query failure")

// w15bOracle fails queries matching its predicate with errW15BOracle.
type w15bOracle struct {
	fail func(query string) bool
}

func (o *w15bOracle) check(query string) error {
	if o.fail != nil && o.fail(query) {
		return errW15BOracle
	}
	return nil
}

// w15bFailConn embeds the live sqlite conn (Prepare/Close/Begin promote) and
// overrides only the context exec/query entry points database/sql dispatches
// directly to the driver.
type w15bFailConn struct {
	driver.Conn
	oracle *w15bOracle
}

func (c *w15bFailConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if err := c.oracle.check(query); err != nil {
		return nil, err
	}
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func (c *w15bFailConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if err := c.oracle.check(query); err != nil {
		return nil, err
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

// w15bFailConnector hands every pooled conn the shared oracle.
type w15bFailConnector struct {
	dsn    string
	oracle *w15bOracle
}

func (c *w15bFailConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := (&sqlite3.SQLiteDriver{}).Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &w15bFailConn{Conn: conn, oracle: c.oracle}, nil
}

func (c *w15bFailConnector) Driver() driver.Driver { return &sqlite3.SQLiteDriver{} }

// w15bConnPoolWrapper makes a *sql.DB invisible to gorm's DB() (no *sql.DB
// type match, no GetDBConnector) while fully functional through the
// gorm.ConnPool surface — the UpdateNonJournalFields pool-acquisition leg's
// refusal trigger.
type w15bConnPoolWrapper struct{ real *sql.DB }

func (w w15bConnPoolWrapper) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	return w.real.PrepareContext(ctx, query)
}

func (w w15bConnPoolWrapper) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return w.real.ExecContext(ctx, query, args...)
}

func (w w15bConnPoolWrapper) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return w.real.QueryContext(ctx, query, args...)
}

func (w w15bConnPoolWrapper) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return w.real.QueryRowContext(ctx, query, args...)
}

// w15bOracleRepo builds a repo over shared-cache in-memory sqlite whose every
// driver query passes through the oracle; install the predicate AFTER setup
// (migrations and seed rows run clean). wrapPool hides the *sql.DB type from
// gorm's DB() for the pool-acquisition refusal leg.
func w15bOracleRepo(t *testing.T) (*BatchFileOperationRepository, *w15bOracle) {
	return w15bOracleRepoWrap(t, false)
}

func w15bOracleRepoWrap(t *testing.T, wrapPool bool) (*BatchFileOperationRepository, *w15bOracle) {
	t.Helper()
	oracle := &w15bOracle{}
	dsn := fmt.Sprintf("file:w15b_oracle_%d?mode=memory&cache=shared&_busy_timeout=5000", time.Now().UnixNano())
	sqlDB := sql.OpenDB(&w15bFailConnector{dsn: dsn, oracle: oracle})
	t.Cleanup(func() { _ = sqlDB.Close() })

	gdb, err := gorm.Open(&sqlite.Dialector{Conn: sqlDB}, &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
		NowFunc: func() time.Time {
			return time.Now().UTC()
		},
	})
	require.NoError(t, err)
	d := &DB{DB: gdb, dsn: dsn, fs: afero.NewOsFs()}
	require.NoError(t, d.RunMigrationsOnStartup(context.Background()))
	if wrapPool {
		pool := w15bConnPoolWrapper{real: sqlDB}
		gdb.ConnPool = pool
		gdb.Statement.ConnPool = pool // gorm.DB() prefers the statement's pool
	}
	return NewBatchFileOperationRepository(d), oracle
}

func w15bRow(revertStatus models.RevertStatusEnum) *models.BatchFileOperation {
	return &models.BatchFileOperation{
		BatchJobID:   "job-w15b",
		MovieID:      "W15B-001",
		NewPath:      "/dst/lib/W15B-001.mkv",
		RevertStatus: revertStatus,
	}
}

// (a) the sql.DB acquisition leg: a ConnPool that no longer type-matches
// *sql.DB makes gorm's DB() refuse before any driver call — the live pool
// behind it proves nothing else about the repository changed.
func TestW15BUpdateNonJournalFields_SQLHandleUnacquirable(t *testing.T) {
	repo, _ := w15bOracleRepoWrap(t, true)

	err := repo.UpdateNonJournalFields(context.Background(), w15bRow(models.RevertStatusApplied))
	require.ErrorContains(t, err, "update non-journal fields")
	require.ErrorIs(t, err, gorm.ErrInvalidDB)
}

// (b) the Conn(ctx) leg: a closed pool hands out no connection.
func TestW15BUpdateNonJournalFields_ClosedPoolConnRefused(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	require.NoError(t, sqlDB.Close())

	err = repo.UpdateNonJournalFields(context.Background(), w15bRow(models.RevertStatusApplied))
	require.ErrorContains(t, err, "update non-journal fields")
	require.ErrorContains(t, err, "database is closed", "database/sql refuses to hand out a conn from a closed pool")
}

// (c) BEGIN IMMEDIATE fails: the rollback defer also runs clean through the
// same conn, and the wrapped error names the update.
func TestW15BUpdateNonJournalFields_BeginimmediateWedged(t *testing.T) {
	repo, oracle := w15bOracleRepo(t)
	oracle.fail = func(query string) bool { return strings.HasPrefix(query, "BEGIN IMMEDIATE") }

	err := repo.UpdateNonJournalFields(context.Background(), w15bRow(models.RevertStatusApplied))
	require.ErrorIs(t, err, errW15BOracle)
	require.ErrorContains(t, err, "update non-journal fields")
}

// (d) the guarded status UPDATE fails: the tx rolls back — the column write
// from statement (a) never commits either.
func TestW15BUpdateNonJournalFields_StatusUpdateWedgedRollsBackColumns(t *testing.T) {
	repo, oracle := w15bOracleRepo(t)
	ctx := context.Background()
	op := w15bRow(models.RevertStatusApplied)
	require.NoError(t, repo.Create(ctx, op))

	oracle.fail = func(query string) bool {
		return strings.Contains(query, "SET revert_status")
	}
	mutated := *op
	mutated.NewPath = "/dst/never-committed.mkv"
	err := repo.UpdateNonJournalFields(ctx, &mutated)
	require.ErrorIs(t, err, errW15BOracle)
	require.ErrorContains(t, err, "update non-journal fields")

	oracle.fail = nil
	row, rerr := repo.FindByID(ctx, op.ID)
	require.NoError(t, rerr)
	require.Equal(t, "/dst/lib/W15B-001.mkv", row.NewPath, "the column write rolled back with the tx")
}

// (e) the suppressed-row re-read fails: 0-affected rows re-reads the STORED
// status inside the tx, and that scan failing surfaces as the update error.
func TestW15BUpdateNonJournalFields_SuppressedRereadWedged(t *testing.T) {
	repo, oracle := w15bOracleRepo(t)
	ctx := context.Background()
	op := w15bRow(models.RevertStatusApplied)
	require.NoError(t, repo.Create(ctx, op))
	require.NoError(t, repo.UpdateRevertStatus(ctx, op.ID, models.RevertStatusReverted))

	oracle.fail = func(query string) bool {
		return strings.HasPrefix(query, "SELECT revert_status FROM")
	}
	mutated := *op
	mutated.RevertStatus = models.RevertStatusApplied // suppressed by the reverted guard
	err := repo.UpdateNonJournalFields(ctx, &mutated)
	require.ErrorIs(t, err, errW15BOracle)
	require.ErrorContains(t, err, "update non-journal fields")

	oracle.fail = nil
	row, rerr := repo.FindByID(ctx, op.ID)
	require.NoError(t, rerr)
	require.Equal(t, models.RevertStatusReverted, row.RevertStatus,
		"the wedged re-read rolled the tx back; the row stays reverted")
}

// (f) COMMIT fails: committed flips back false, the deferred ROLLBACK
// releases the write lock, and the caller sees the wrapped commit error.
func TestW15BUpdateNonJournalFields_CommitWedged(t *testing.T) {
	repo, oracle := w15bOracleRepo(t)
	ctx := context.Background()
	op := w15bRow(models.RevertStatusApplied)
	require.NoError(t, repo.Create(ctx, op))

	oracle.fail = func(query string) bool { return query == "COMMIT" }
	err := repo.UpdateNonJournalFields(ctx, op)
	require.ErrorIs(t, err, errW15BOracle)
	require.ErrorContains(t, err, "update non-journal fields")
}

// TestW10UpdateNonJournalFields_NilRecordRefused pins the defensive leg.
func TestW10UpdateNonJournalFields_NilRecordRefused(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	err := repo.UpdateNonJournalFields(context.Background(), nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "must not be nil")
}

// TestW15UpdateNonJournalFields_ConcurrentRevertSurvivesStaleCompletion is
// the finding's race, replayed deterministically: the caller's snapshot is
// hydrated while the row is Applied, another writer commits Reverted, and the
// completion's column update lands carrying the stale Applied status. The
// stored status STAYS reverted (and keeps its original reverted_at stamp)
// while the non-status columns still persist.
func TestW15UpdateNonJournalFields_ConcurrentRevertSurvivesStaleCompletion(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	ctx := context.Background()

	op := &models.BatchFileOperation{
		BatchJobID:    "job-w15-stale",
		MovieID:       "W15-STALE",
		OriginalPath:  "/src/W15-STALE.mkv",
		OperationType: models.OperationTypeMove,
		RevertStatus:  models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, op))

	// The completion's hydrated snapshot — read while the row is still
	// Applied, BEFORE the concurrent revert commits.
	stale, err := repo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	require.Equal(t, models.RevertStatusApplied, stale.RevertStatus)

	// The concurrent writer reverts the operation first.
	require.NoError(t, repo.UpdateRevertStatus(ctx, op.ID, models.RevertStatusReverted))
	revertedRow, err := repo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	require.NotNil(t, revertedRow.RevertedAt, "UpdateRevertStatus stamps reverted_at")

	// The stale completion publishes: Applied status, mutated non-status
	// columns, and a junk journal snapshot that must never land either.
	stale.NewPath = "/dst/lib/W15-STALE.mkv"
	stale.OriginalDirPath = "/dst/lib"
	staleYear := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	stale.RevertedAt = &staleYear // a visible marker that must never persist
	stale.GeneratedFiles = models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{"/dst/stale-junk"}})

	err = repo.UpdateNonJournalFields(ctx, stale)
	require.ErrorIs(t, err, ErrOperationRowReverted,
		"a completion whose status columns were suppressed loses the race loudly")

	row, err := repo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	require.NotNil(t, row)
	require.Equal(t, models.RevertStatusReverted, row.RevertStatus,
		"the concurrent revert is never clobbered back to a live status")
	require.NotNil(t, row.RevertedAt)
	require.Equal(t, revertedRow.RevertedAt.UTC().Year(), row.RevertedAt.UTC().Year())
	require.NotEqual(t, 2001, row.RevertedAt.UTC().Year(), "the stale reverted_at stamp never lands")
	require.WithinDuration(t, revertedRow.RevertedAt.UTC(), row.RevertedAt.UTC(), 2*time.Second,
		"the original revert stamp is preserved")
	require.Equal(t, "/dst/lib/W15-STALE.mkv", row.NewPath, "non-status columns still persist on a lost race")
	require.Equal(t, "/dst/lib", row.OriginalDirPath)
	require.Equal(t, "", row.GeneratedFiles, "the stale journal snapshot never lands (journal stays with UpdateJournalInTx)")
}

// TestW15UpdateNonJournalFields_RevertedCallerAgainstRevertedRowIsIdempotent:
// a caller CARRYING Reverted against an already-reverted row is an idempotent
// no-op — no race error, the earlier revert stamp is preserved.
func TestW15UpdateNonJournalFields_RevertedCallerAgainstRevertedRowIsIdempotent(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	ctx := context.Background()

	op := &models.BatchFileOperation{
		BatchJobID:    "job-w15-idem",
		MovieID:       "W15-IDEM",
		OriginalPath:  "/src/W15-IDEM.mkv",
		OperationType: models.OperationTypeMove,
		RevertStatus:  models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, op))
	require.NoError(t, repo.UpdateRevertStatus(ctx, op.ID, models.RevertStatusReverted))
	revertedRow, err := repo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	require.NotNil(t, revertedRow.RevertedAt)
	originalStamp := revertedRow.RevertedAt.UTC()

	revertedRow.NewPath = "/dst/lib/W15-IDEM.mkv"
	revertedRow.RevertedAt = nil // even a nulled stamp must not erase the original
	require.NoError(t, repo.UpdateNonJournalFields(ctx, revertedRow),
		"an idempotent reverted write is not a lost race")

	got, err := repo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	require.Equal(t, models.RevertStatusReverted, got.RevertStatus)
	require.NotNil(t, got.RevertedAt, "the original revert stamp survives the idempotent write")
	require.WithinDuration(t, originalStamp, got.RevertedAt.UTC(), 2*time.Second)
	require.Equal(t, "/dst/lib/W15-IDEM.mkv", got.NewPath, "non-status columns persist")
}

// TestBFOW248_Update_SaveParityOnLiveJob pins the happy path against a live
// job: every non-key column persists verbatim (Save-parity full-column bind),
// updated_at stamps forward and assigns back onto the caller's struct exactly
// like GORM Save's AutoUpdateTime callback did, and created_at is untouched.
func TestBFOW248_Update_SaveParityOnLiveJob(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)

	require.NoError(t, NewJobRepository(db).Create(context.Background(), &models.Job{
		ID: "w248-upd-live", Status: models.JobStatusRunning, Files: "[]", StartedAt: time.Now().UTC(),
	}))
	op := &models.BatchFileOperation{BatchJobID: "w248-upd-live", OriginalPath: "/upd/src.mp4", NewPath: "/upd/dst.mp4"}
	require.NoError(t, repo.Create(context.Background(), op))
	require.NotZero(t, op.ID)
	createdAt := op.CreatedAt

	revertedAt := time.Now().UTC().Add(-time.Minute)
	op.NewPath = "/upd/dst-renamed.mp4"
	op.RevertStatus = models.RevertStatusReverted
	op.RevertedAt = &revertedAt
	op.NFOSnapshot = "<movie/>"
	op.GeneratedFiles = `{"replacements":[]}`
	before := time.Now().UTC()
	require.NoError(t, repo.Update(context.Background(), op))
	assert.WithinDuration(t, before, op.UpdatedAt, 5*time.Second, "Save-parity: updated_at assigns back onto the caller struct")

	got, err := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, err)
	assert.Equal(t, "/upd/dst-renamed.mp4", got.NewPath)
	assert.Equal(t, models.RevertStatusReverted, got.RevertStatus)
	require.NotNil(t, got.RevertedAt)
	assert.WithinDuration(t, revertedAt, *got.RevertedAt, time.Microsecond)
	assert.Equal(t, "<movie/>", got.NFOSnapshot)
	assert.Equal(t, `{"replacements":[]}`, got.GeneratedFiles)
	assert.WithinDuration(t, createdAt, got.CreatedAt, time.Microsecond, "update must not restamp created_at")
	assert.WithinDuration(t, before, got.UpdatedAt, 5*time.Second, "update stamps updated_at like Save")
}

// TestBFOW248_Update_PruningJobRejectedStatically pins the base fence: with
// the retention claim already committed, Update is refused with ErrJobPruning
// and the row is left untouched; a live job's update is unaffected.
func TestBFOW248_Update_PruningJobRejectedStatically(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	seedOrganizedJob(t, db, "w248-upd-pruned")
	op := &models.BatchFileOperation{BatchJobID: "w248-upd-pruned", OriginalPath: "/u/src.mp4", NewPath: "/u/dst.mp4"}
	require.NoError(t, repo.Create(context.Background(), op))
	require.NoError(t, db.DB.Exec("UPDATE jobs SET status = ? WHERE id = ?", pruningJobStatus, "w248-upd-pruned").Error)

	op.NewPath = "/u/dst-late.mp4"
	err := repo.Update(context.Background(), op)
	require.ErrorIs(t, err, ErrJobPruning)

	got, findErr := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, findErr)
	assert.Equal(t, "/u/dst.mp4", got.NewPath, "a fenced update must never touch the row")
	assert.Equal(t, int64(1), countOpsForJob(t, db, "w248-upd-pruned"))
}

// TestBFOW248_Update_ProbeRunsUnderWriteLock is the force-ordered zero-window
// probe for Update, mirroring TestBFOW248_Create_ProbeRunsUnderWriteLock:
// hold the SQLite write lock on a second connection, start Update against a
// LIVE job (its single statement needs the writer lock, so it cannot land
// early), then commit the retention claim from the lock holder. The blocked
// competitor is observed portably: on Linux/macOS the statement waits on the
// busy timeout, while Windows shared-cache table locks bypass the busy
// handler and fail it fast with the SQLITE_BUSY/SQLITE_LOCKED class (the
// retryOnLocked budget then expires before release) — both legal blocked
// observations, since nothing was committed. The released (or re-issued)
// Update statement evaluates its WHERE NOT EXISTS probe against the
// now-committed pruning status — under the pre-fix probe-then-Save shape the
// pre-check had already read "live" and the write would have landed on the
// pruning job.
func TestBFOW248_Update_ProbeRunsUnderWriteLock(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	seedOrganizedJob(t, db, "w248-upd-race")

	ctx := context.Background()
	op := &models.BatchFileOperation{BatchJobID: "w248-upd-race", OriginalPath: "/ur/src.mp4", NewPath: "/ur/dst.mp4"}
	require.NoError(t, repo.Create(ctx, op))

	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	holder, err := sqlDB.Conn(ctx)
	require.NoError(t, err)
	defer func() { _ = holder.Close() }()

	_, err = holder.ExecContext(ctx, "BEGIN IMMEDIATE")
	require.NoError(t, err)
	committed := false
	defer func() {
		if !committed {
			_, _ = holder.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	done := make(chan error, 1)
	go func() {
		raced := *op
		raced.NewPath = "/ur/dst-late.mp4"
		done <- repo.Update(ctx, &raced)
	}()

	// The update must NOT land while the writer lock is held: it is gated on
	// the lock from its first (only) statement — including the probe. A legal
	// blocked observation is either "still waiting after 250ms" or an
	// SQLITE_BUSY/SQLITE_LOCKED-class error (a write that committed nothing);
	// illegal is any non-lock outcome during the held window — success would
	// be the both-committed interleave this probe exists to kill.
	blockedEarly := false
	select {
	case earlyErr := <-done:
		require.True(t, isLocked(earlyErr), "Update returned a non-lock outcome while the writer lock was held — the probe is not inside the write path: %v", earlyErr)
		blockedEarly = true
	case <-time.After(250 * time.Millisecond):
	}

	// Commit the sweep claim from the lock holder (mirrors
	// DeleteOrganizedOlderThan's status flip) and release the lock.
	_, err = holder.ExecContext(ctx, "UPDATE jobs SET status = ? WHERE id = ?", pruningJobStatus, "w248-upd-race")
	require.NoError(t, err)
	_, err = holder.ExecContext(ctx, "COMMIT")
	require.NoError(t, err)
	committed = true

	if blockedEarly {
		// The fast-failed competitor committed nothing; pin the same fence
		// directly: an update issued now evaluates its probe against the
		// committed claim and must be rejected.
		raced := *op
		raced.NewPath = "/ur/dst-late.mp4"
		err = repo.Update(ctx, &raced)
		require.ErrorIs(t, err, ErrJobPruning, "an update evaluated after the committed claim must be fenced")
	} else {
		updateErr := <-done
		require.ErrorIs(t, updateErr, ErrJobPruning, "the probe must observe the claim committed while it waited for the lock")
	}

	got, err := repo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	assert.Equal(t, "/ur/dst.mp4", got.NewPath, "the fenced update must never land")
	assert.Equal(t, int64(1), countOpsForJob(t, db, "w248-upd-race"))
}

// TestBFOW248_Update_SweptRowNeverResurrects is the P2 orphan-kill pin,
// force-ordered: the lock holder commits the retention claim AND the
// follow-up row delete while Update is gated on the writer lock
// (DeleteOrganizedOlderThan's claim-then-delete sequence compressed into one
// hold). The pre-fix shape reported the probe as clean and GORM Save's INSERT
// fallback re-created the swept row under a pruning job — an orphaned ledger
// row no sweep snapshot ever saw. The atomic shape reports ErrJobPruning and
// writes nothing.
func TestBFOW248_Update_SweptRowNeverResurrects(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	seedOrganizedJob(t, db, "w248-upd-swept")

	ctx := context.Background()
	op := &models.BatchFileOperation{BatchJobID: "w248-upd-swept", OriginalPath: "/us/src.mp4", NewPath: "/us/dst.mp4"}
	require.NoError(t, repo.Create(ctx, op))

	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	holder, err := sqlDB.Conn(ctx)
	require.NoError(t, err)
	defer func() { _ = holder.Close() }()

	_, err = holder.ExecContext(ctx, "BEGIN IMMEDIATE")
	require.NoError(t, err)
	committed := false
	defer func() {
		if !committed {
			_, _ = holder.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	done := make(chan error, 1)
	go func() {
		stale := *op
		done <- repo.Update(ctx, &stale)
	}()

	blockedEarly := false
	select {
	case earlyErr := <-done:
		require.True(t, isLocked(earlyErr), "Update returned a non-lock outcome while the writer lock was held: %v", earlyErr)
		blockedEarly = true
	case <-time.After(250 * time.Millisecond):
	}

	// Claim + delete commit atomically from the holder's perspective (the
	// test observes both only after COMMIT — the fix's classification probes
	// the committed pruning status; the pre-fix insert fallback would land
	// here).
	_, err = holder.ExecContext(ctx, "UPDATE jobs SET status = ? WHERE id = ?", pruningJobStatus, "w248-upd-swept")
	require.NoError(t, err)
	_, err = holder.ExecContext(ctx, "DELETE FROM batch_file_operations WHERE id = ?", op.ID)
	require.NoError(t, err)
	_, err = holder.ExecContext(ctx, "COMMIT")
	require.NoError(t, err)
	committed = true

	if blockedEarly {
		stale := *op
		err = repo.Update(ctx, &stale)
		require.ErrorIs(t, err, ErrJobPruning, "swept row under a claimed job: fence dominates the missing-row report")
	} else {
		updateErr := <-done
		require.ErrorIs(t, updateErr, ErrJobPruning, "the statement-time probe must fence the resurrecting write")
	}
	assert.Zero(t, countOpsForJob(t, db, "w248-upd-swept"), "the swept row must never be resurrected by an insert fallback")
	_, findErr := repo.FindByID(ctx, op.ID)
	require.ErrorIs(t, findErr, ErrNotFound)
}

// TestBFOW248_Update_CommittedStateRidesSweepSnapshot pins the OTHER ordering
// with the REAL sweep: an update committed before the retention claim is
// necessarily observed by the claim's op snapshot (status flip + snapshot
// commit inside one transaction), so the cleanup hook sees the UPDATED row
// and the follow-up delete removes it — never a stale-snapshot cleanup
// against a row whose real state moved.
func TestBFOW248_Update_CommittedStateRidesSweepSnapshot(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	jobRepo := seedOrganizedJob(t, db, "w248-upd-snap")

	op := &models.BatchFileOperation{BatchJobID: "w248-upd-snap", OriginalPath: "/usp/src.mp4", NewPath: "/usp/dst.mp4", OperationType: models.OperationTypeMove}
	require.NoError(t, repo.Create(context.Background(), op))
	op.NewPath = "/usp/dst-final.mp4"
	require.NoError(t, repo.Update(context.Background(), op))

	snapshotted := map[uint]string{}
	jobRepo.SetOrganizedJobPruneHook(func(_ context.Context, ops []models.BatchFileOperation) error {
		for _, o := range ops {
			snapshotted[o.ID] = o.NewPath
		}
		return nil
	})

	require.NoError(t, jobRepo.DeleteOrganizedOlderThan(context.Background(), time.Now().UTC().Add(-24*time.Hour)))
	assert.Equal(t, "/usp/dst-final.mp4", snapshotted[op.ID], "a committed pre-claim update MUST ride the sweep snapshot")
	assert.Zero(t, countOpsForJob(t, db, "w248-upd-snap"), "the sweep deletes the snapshotted row")
}

// TestBFOW248_Update_AfterJobDeletedReportsNotFound pins the decided contract
// for a genuinely missing operation row (the Save insert fallback is out of
// the racy path): once the sweep deleted job AND rows, a caller holding a
// stale snapshot gets ErrNotFound — never a resurrection insert under a
// job id nothing owns. The empty/never-persisted job id keeps the
// pre-existing allow semantics at the fence and still reports ErrNotFound.
func TestBFOW248_Update_AfterJobDeletedReportsNotFound(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	jobRepo := seedOrganizedJob(t, db, "w248-upd-gone")

	op := &models.BatchFileOperation{BatchJobID: "w248-upd-gone", OriginalPath: "/ug/src.mp4", NewPath: "/ug/dst.mp4", OperationType: models.OperationTypeMove}
	require.NoError(t, repo.Create(context.Background(), op))
	require.NoError(t, jobRepo.DeleteOrganizedOlderThan(context.Background(), time.Now().UTC().Add(-24*time.Hour)))
	_, jerr := jobRepo.FindByID(context.Background(), "w248-upd-gone")
	require.ErrorIs(t, jerr, ErrNotFound, "fixture sanity: the depleted job row is deleted by the sweep")

	stale := *op // the caller's pre-sweep snapshot
	err := repo.Update(context.Background(), &stale)
	require.ErrorIs(t, err, ErrNotFound, "an update for a swept row on a deleted job reports the missing row, not the fence (and never silently resurrects)")
	assert.Zero(t, countOpsForJob(t, db, "w248-upd-gone"), "no orphaned ledger row lands under the deleted job")

	// Never-existed row on a never-persisted job id: same missing-row report
	// (the fence's missing-job allow semantics are unchanged).
	ghost := &models.BatchFileOperation{ID: 424242, BatchJobID: "w248-upd-ghost", OriginalPath: "/gh/src.mp4", NewPath: "/gh/dst.mp4"}
	require.ErrorIs(t, repo.Update(context.Background(), ghost), ErrNotFound)
	assert.Zero(t, countOpsForJob(t, db, "w248-upd-ghost"))

	// Empty job id (pre-existing allow semantics) with a missing row.
	lone := &models.BatchFileOperation{ID: 434343, OriginalPath: "/ln/src.mp4", NewPath: "/ln/dst.mp4"}
	require.ErrorIs(t, repo.Update(context.Background(), lone), ErrNotFound)
}

// TestBFOW248_Update_StatementErrorSurfaced pins the non-fence failure arm: a
// schema breakage surfaces as an update error and never masquerades as the
// prune fence or a missing row.
func TestBFOW248_Update_StatementErrorSurfaced(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	require.NoError(t, db.DB.Exec("DROP TABLE batch_file_operations").Error)

	err := repo.Update(context.Background(), &models.BatchFileOperation{ID: 1, BatchJobID: "w248-upd-broken", OriginalPath: "/b/src.mp4", NewPath: "/b/dst.mp4"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "update batch file operation")
	assert.NotErrorIs(t, err, ErrJobPruning, "a statement failure must not masquerade as the prune fence")
	assert.NotErrorIs(t, err, ErrNotFound, "a statement failure must not masquerade as a missing row")
}

func TestDurableJournalRepositoryRejectsUnmetBoundaryBeforeMerge(t *testing.T) {
	db, err := New(&Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "synthetic.sqlite"), LogLevel: "silent"})
	require.NoError(t, err)
	defer db.Close()
	require.NoError(t, db.AutoMigrate(&models.Job{}, &models.BatchFileOperation{}))
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	repo := NewBatchFileOperationRepository(db)
	op := &models.BatchFileOperation{BatchJobID: "durability-refusal", RevertStatus: models.RevertStatusApplied, GeneratedFiles: `{"roots":["untouched"]}`}
	require.NoError(t, repo.Create(context.Background(), op))
	require.NoError(t, db.Exec("PRAGMA journal_mode=DELETE").Error)
	var before int
	require.NoError(t, db.Raw("PRAGMA synchronous").Scan(&before).Error)
	called := false
	err = repo.UpdateJournalInTx(WithDurableJournal(context.Background()), op.ID, func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		called = true
		return models.GeneratedFilesJSON{}, true, nil
	})
	require.ErrorContains(t, err, "requires SQLite WAL")
	require.False(t, called)
	current, err := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, err)
	require.Equal(t, op.GeneratedFiles, current.GeneratedFiles)
	var after int
	require.NoError(t, db.Raw("PRAGMA synchronous").Scan(&after).Error)
	require.Equal(t, before, after)
}

func journalCompletionNative(t *testing.T, db *DB, install func(*sqlite3.SQLiteConn)) func() {
	t.Helper()
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	configure := func(fn func(*sqlite3.SQLiteConn)) {
		conn, err := sqlDB.Conn(context.Background())
		require.NoError(t, err)
		require.NoError(t, conn.Raw(func(raw any) error {
			fn(raw.(*sqlite3.SQLiteConn))
			return nil
		}))
		require.NoError(t, conn.Close())
	}
	configure(install)
	clear := func() {
		configure(func(native *sqlite3.SQLiteConn) {
			native.RegisterUpdateHook(nil)
			native.RegisterCommitHook(nil)
		})
	}
	t.Cleanup(clear)
	return clear
}

func seedJournalCompletionRow(t *testing.T, repo *BatchFileOperationRepository) *models.BatchFileOperation {
	t.Helper()
	op := seedJournalTxRow(t, repo, models.GeneratedFilesJSON{Roots: []string{"/old-root"}})
	op.NewPath = "/old-primary"
	op.InPlaceRenamed = true
	op.OriginalDirPath = "/old-directory"
	op.NFOPath = "/fresh-existing.nfo"
	op.NFOSnapshot = "fresh snapshot"
	op.MovieID = "FRESH-MOVIE"
	op.CreatedAt = time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	op.RevertedAt = &op.CreatedAt
	require.NoError(t, repo.Update(t.Context(), op))
	stored, err := repo.FindByID(t.Context(), op.ID)
	require.NoError(t, err)
	return stored
}

func completionJournal(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
	return models.GeneratedFilesJSON{Roots: []string{"/committed-root"}}, true, nil
}

func TestJournalCompletionColumnsBecomeVisibleWithJournal(t *testing.T) {
	db, repo, other := columnGuardDBs(t)
	before := seedJournalCompletionRow(t, other)
	journalWritten, releaseJournal := make(chan struct{}), make(chan struct{})
	commitReached, releaseCommit := make(chan struct{}), make(chan struct{})
	var releaseJournalOnce, releaseCommitOnce sync.Once
	var writes, commits atomic.Int32
	journalCompletionNative(t, db, func(native *sqlite3.SQLiteConn) {
		native.RegisterUpdateHook(func(_ int, _ string, table string, _ int64) {
			if table == "batch_file_operations" && writes.Add(1) == 1 {
				close(journalWritten)
				<-releaseJournal
			}
		})
		native.RegisterCommitHook(func() int {
			commits.Add(1)
			close(commitReached)
			<-releaseCommit
			return 0
		})
	})
	columns := &JournalCompletionColumns{NewPath: "/new-primary", OriginalDirPath: "/new-directory", RevertStatus: models.RevertStatusFailed, FoundNFOPath: "/found.nfo", NFOPath: "/fallback.nfo"}
	ctx := WithJournalCompletionColumns(t.Context(), func() (*JournalCompletionColumns, error) { return columns, nil })
	done := make(chan error, 1)
	finished := false
	defer func() {
		releaseJournalOnce.Do(func() { close(releaseJournal) })
		releaseCommitOnce.Do(func() { close(releaseCommit) })
		if !finished {
			<-done
		}
	}()
	go func() { done <- repo.UpdateJournalInTx(ctx, before.ID, completionJournal) }()
	// Both probes use an independent SQLite connection pool. The first runs
	// after journal SQL and the second after BOTH updates, before COMMIT.
	<-journalWritten
	between, err := other.FindByID(t.Context(), before.ID)
	require.NoError(t, err)
	require.Equal(t, before, between, "journal must not become visible before its completion columns")
	require.Equal(t, int32(1), writes.Load())
	releaseJournalOnce.Do(func() { close(releaseJournal) })
	<-commitReached
	between, err = other.FindByID(t.Context(), before.ID)
	require.NoError(t, err)
	require.Equal(t, before, between, "neither update is visible before the shared commit")
	require.Equal(t, int32(2), writes.Load())
	require.Equal(t, int32(1), commits.Load())
	releaseCommitOnce.Do(func() { close(releaseCommit) })
	err = <-done
	finished = true
	require.NoError(t, err)
	after, err := other.FindByID(t.Context(), before.ID)
	require.NoError(t, err)
	expected := *before
	expected.GeneratedFiles = models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{"/committed-root"}})
	expected.NewPath = columns.NewPath
	expected.InPlaceRenamed = false
	expected.OriginalDirPath = columns.OriginalDirPath
	expected.RevertStatus = columns.RevertStatus
	expected.NFOPath = columns.FoundNFOPath
	expected.UpdatedAt = after.UpdatedAt
	require.Equal(t, &expected, after, "fresh snapshot, identity, original path, and revert timestamps survive the narrow write")
	require.False(t, after.UpdatedAt.Before(before.UpdatedAt))
}

func TestJournalCompletionColumnsNilReplayAndIndependentPersist(t *testing.T) {
	for _, mode := range []string{"absent", "nil-callback", "nil-payload", "columns-without-journal", "journal-without-columns"} {
		t.Run(mode, func(t *testing.T) {
			db, repo, other := columnGuardDBs(t)
			before := seedJournalCompletionRow(t, other)
			writes := columnGuardHooks(t, db, false)
			ctx := t.Context()
			calls, journalDone := 0, false
			if mode == "nil-callback" {
				ctx = WithJournalCompletionColumns(ctx, nil)
			} else if mode != "absent" {
				ctx = WithJournalCompletionColumns(ctx, func() (*JournalCompletionColumns, error) {
					calls++
					require.True(t, journalDone, "completion resolution follows journal admission")
					if mode == "columns-without-journal" {
						return &JournalCompletionColumns{NewPath: "/column-only"}, nil
					}
					return nil, nil
				})
			}
			require.NoError(t, repo.UpdateJournalInTx(ctx, before.ID, func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
				journalDone = true
				return models.GeneratedFilesJSON{Roots: []string{"/new"}}, mode == "journal-without-columns", nil
			}))
			after, err := other.FindByID(t.Context(), before.ID)
			require.NoError(t, err)
			expected := *before
			switch mode {
			case "columns-without-journal":
				expected.NewPath, expected.OriginalDirPath, expected.InPlaceRenamed = "/column-only", "", false
				expected.UpdatedAt = after.UpdatedAt
			case "journal-without-columns":
				expected.GeneratedFiles = models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{"/new"}})
				expected.UpdatedAt = after.UpdatedAt
			}
			require.Equal(t, &expected, after)
			if mode == "columns-without-journal" || mode == "journal-without-columns" {
				require.Equal(t, int32(1), writes.Load())
			} else {
				require.Zero(t, writes.Load(), "exact replay must not change timestamps or fields")
			}
			if mode == "absent" || mode == "nil-callback" {
				require.Zero(t, calls)
			} else {
				require.Equal(t, 1, calls)
			}
		})
	}
}

func TestJournalCompletionColumnsFailuresRollBackBoth(t *testing.T) {
	for _, failure := range []string{"journal-callback", "completion-callback", "journal-sql", "completion-sql", "commit"} {
		t.Run(failure, func(t *testing.T) {
			db, repo, other := columnGuardDBs(t)
			before := seedJournalCompletionRow(t, other)
			if failure == "journal-sql" || failure == "completion-sql" {
				column := "generated_files"
				if failure == "completion-sql" {
					column = "new_path"
				}
				require.NoError(t, db.Exec("CREATE TRIGGER reject_completion BEFORE UPDATE OF "+column+" ON batch_file_operations BEGIN SELECT RAISE(ABORT, 'injected completion SQL failure'); END").Error)
			}
			var writes, commits atomic.Int32
			clear := journalCompletionNative(t, db, func(native *sqlite3.SQLiteConn) {
				native.RegisterUpdateHook(func(_ int, _ string, table string, _ int64) {
					if table == "batch_file_operations" {
						writes.Add(1)
					}
				})
				native.RegisterCommitHook(func() int {
					commits.Add(1)
					if failure == "commit" {
						return 1
					}
					return 0
				})
			})
			sentinel := errors.New("injected callback failure")
			calls := 0
			ctx := WithJournalCompletionColumns(t.Context(), func() (*JournalCompletionColumns, error) {
				calls++
				if failure == "completion-callback" {
					return nil, sentinel
				}
				return &JournalCompletionColumns{NewPath: "/must-rollback", RevertStatus: models.RevertStatusNoOp, FoundNFOPath: "/must-rollback.nfo"}, nil
			})
			err := repo.UpdateJournalInTx(ctx, before.ID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
				if failure == "journal-callback" {
					return models.GeneratedFilesJSON{}, true, sentinel
				}
				return completionJournal(current)
			})
			require.Error(t, err)
			if failure == "journal-callback" || failure == "completion-callback" {
				require.ErrorIs(t, err, sentinel)
			}
			if failure == "journal-callback" {
				require.Zero(t, calls)
			} else {
				require.Equal(t, 1, calls)
			}
			wantWrites := map[string]int32{"completion-sql": 1, "commit": 2}[failure]
			require.Equal(t, wantWrites, writes.Load(), "proves which SQL actually executed before rollback")
			if failure == "commit" {
				require.Equal(t, int32(1), commits.Load(), "the native SQLite COMMIT itself was rejected")
			} else {
				require.Zero(t, commits.Load())
			}
			after, err := other.FindByID(t.Context(), before.ID)
			require.NoError(t, err)
			require.Equal(t, before, after, "journal, metadata, status, and timestamps roll back together")
			clear()
			require.NoError(t, db.Exec("DROP TRIGGER IF EXISTS reject_completion").Error)
			retryCtx := WithJournalCompletionColumns(t.Context(), func() (*JournalCompletionColumns, error) {
				return &JournalCompletionColumns{NewPath: "/retried"}, nil
			})
			require.NoError(t, repo.UpdateJournalInTx(retryCtx, before.ID, completionJournal), "rollback released the transaction and connection for retry")
			retried, err := other.FindByID(t.Context(), before.ID)
			require.NoError(t, err)
			require.Equal(t, "/retried", retried.NewPath)
			require.NotEqual(t, before.GeneratedFiles, retried.GeneratedFiles)
		})
	}
}

func TestJournalCompletionColumnsMissingRowSkipsCallbacks(t *testing.T) {
	db, repo, _ := columnGuardDBs(t)
	calls := 0
	ctx := WithJournalCompletionColumns(t.Context(), func() (*JournalCompletionColumns, error) {
		calls++
		return &JournalCompletionColumns{}, nil
	})
	writes := columnGuardHooks(t, db, false)
	err := repo.UpdateJournalInTx(ctx, 999999, func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		calls++
		return models.GeneratedFilesJSON{}, true, nil
	})
	require.ErrorIs(t, err, ErrNotFound)
	require.Zero(t, calls)
	require.Zero(t, writes.Load())
}

// This tests configured SQLite resource exhaustion, not the application's default limit.
func TestJournalResourceLimitPreservesLedgerAndRecovers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db := newDatabaseTestDB(t)
	pool, err := db.DB.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	pool.SetMaxIdleConns(1)
	pool.SetConnMaxLifetime(0)
	pool.SetConnMaxIdleTime(0)
	repo := NewBatchFileOperationRepository(db)
	jobs := NewJobRepository(db)
	require.NoError(t, jobs.Create(ctx, &models.Job{ID: "job-limit", Status: models.JobStatusCompleted}))
	ledger := models.GeneratedFilesJSON{}
	for i := 0; i < 256; i++ {
		path := fmt.Sprintf("/owned/%s/art-%03d.jpg", strings.Repeat("a", 128), i)
		ledger.Replacements = append(ledger.Replacements, models.ReplacementEntry{Destination: path, Backup: path + ".dlbak.1", DestSeq: 1, Installed: true})
	}
	row := &models.BatchFileOperation{BatchJobID: "job-limit", MovieID: "LIMIT-001", OriginalPath: "/owned/source.mkv", NewPath: "/owned/dest.mkv", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(ledger)}
	require.NoError(t, repo.Create(ctx, row))
	before, err := repo.FindByID(ctx, row.ID)
	require.NoError(t, err)
	const limit = 32768
	require.Greater(t, len(before.GeneratedFiles), limit)
	var driverConn *sqlite3.SQLiteConn
	original := 0
	setLimit := func(value int, initial bool) {
		t.Helper()
		connectionCtx, connectionCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer connectionCancel()
		conn, err := pool.Conn(connectionCtx)
		require.NoError(t, err)
		defer conn.Close()
		require.NoError(t, conn.Raw(func(raw any) error {
			native, ok := raw.(*sqlite3.SQLiteConn)
			require.True(t, ok)
			if initial {
				driverConn = native
				original = native.GetLimit(sqlite3.SQLITE_LIMIT_LENGTH)
			} else {
				require.Same(t, driverConn, native, "the configured connection must survive the failure")
			}
			native.SetLimit(sqlite3.SQLITE_LIMIT_LENGTH, value)
			require.Equal(t, value, native.GetLimit(sqlite3.SQLITE_LIMIT_LENGTH))
			return nil
		}))
	}
	// Register restoration before changing the owned connection limit; the cleanup
	// runs before the database cleanup even if any following assertion aborts.
	t.Cleanup(func() {
		if driverConn != nil {
			setLimit(original, false)
		}
	})
	setLimit(limit, true)
	called := false
	err = repo.UpdateJournalInTx(ctx, row.ID, func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		called = true
		return models.GeneratedFilesJSON{}, true, nil
	})
	require.Error(t, err)
	require.False(t, called)
	var sqliteErr sqlite3.Error
	require.ErrorAs(t, err, &sqliteErr)
	require.Equal(t, sqlite3.ErrTooBig, sqliteErr.Code)
	require.Contains(t, err.Error(), fmt.Sprintf("update journal batch file operation %d", row.ID))
	t.Logf("configured projection failure: %v (SQLite code %d); original ledger bytes=%d", err, sqliteErr.Code, len(before.GeneratedFiles))
	setLimit(original, false)
	after, err := repo.FindByID(ctx, row.ID)
	require.NoError(t, err)
	require.Equal(t, before, after, "failed read must preserve exact ledger bytes and every operation field")
	err = repo.UpdateJournalInTx(ctx, row.ID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		called = true
		require.Equal(t, before.GeneratedFiles, current.GeneratedFiles)
		require.Equal(t, before.RevertStatus, current.RevertStatus)
		next, parseErr := models.ParseGeneratedFiles(current.GeneratedFiles)
		require.NoError(t, parseErr)
		next.Replacements = append(next.Replacements, models.ReplacementEntry{Destination: "/owned/new.jpg", Backup: "/owned/new.jpg.dlbak.1", DestSeq: 1})
		return next, true, nil
	})
	require.NoError(t, err)
	require.True(t, called)
	recovered, err := repo.FindByID(ctx, row.ID)
	require.NoError(t, err)
	got, err := models.ParseGeneratedFiles(recovered.GeneratedFiles)
	require.NoError(t, err)
	require.Len(t, got.Replacements, len(ledger.Replacements)+1)
	require.Equal(t, ledger.Replacements, got.Replacements[:len(ledger.Replacements)])
	require.Equal(t, "/owned/new.jpg", got.Replacements[len(ledger.Replacements)].Destination)
	// Only the ledger and its update timestamp are allowed to change.
	recovered.GeneratedFiles = before.GeneratedFiles
	recovered.UpdatedAt = before.UpdatedAt
	require.Equal(t, before, recovered)
}

func columnGuardDBs(t *testing.T) (*DB, *BatchFileOperationRepository, *BatchFileOperationRepository) {
	t.Helper()
	cfg := &Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "column-guard.sqlite"), LogLevel: "error"}
	db, err := New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	other, err := New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = other.Close() })
	return db, NewBatchFileOperationRepository(db), NewBatchFileOperationRepository(other)
}

// Pin native SQLite hooks to the pool's one connection. Update hooks count
// actual row writes even if the transaction later rolls back, so a zero count
// proves refusal happens before metadata or status SQL executes.
func columnGuardHooks(t *testing.T, db *DB, denyJournalRead bool) *atomic.Int32 {
	t.Helper()
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	var writes atomic.Int32
	configure := func(install bool) {
		conn, err := sqlDB.Conn(context.Background())
		require.NoError(t, err)
		require.NoError(t, conn.Raw(func(raw any) error {
			native := raw.(*sqlite3.SQLiteConn)
			if !install {
				native.RegisterUpdateHook(nil)
				native.RegisterAuthorizer(nil)
				return nil
			}
			native.RegisterUpdateHook(func(_ int, _ string, table string, _ int64) {
				if table == "batch_file_operations" {
					writes.Add(1)
				}
			})
			if denyJournalRead {
				native.RegisterAuthorizer(func(action int, table, column, _ string) int {
					if action == sqlite3.SQLITE_READ && table == "batch_file_operations" && column == "generated_files" {
						return sqlite3.SQLITE_DENY
					}
					return sqlite3.SQLITE_OK
				})
			}
			return nil
		}))
		require.NoError(t, conn.Close())
	}
	configure(true)
	t.Cleanup(func() { configure(false) })
	return &writes
}

func TestOperationColumnGuardFreshRefusalPrecedesAllWrites(t *testing.T) {
	db, repo, other := columnGuardDBs(t)
	op := seedJournalTxRow(t, repo, models.GeneratedFilesJSON{Roots: []string{"/old"}})
	stale, err := repo.FindByID(t.Context(), op.ID)
	require.NoError(t, err)
	// Another connection commits both state dimensions after the caller read.
	require.NoError(t, other.UpdateJournalInTx(t.Context(), op.ID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		ledger, err := models.ParseGeneratedFiles(current.GeneratedFiles)
		ledger.UndoStarted = true
		return ledger, true, err
	}))
	require.NoError(t, other.UpdateRevertStatus(t.Context(), op.ID, models.RevertStatusFailed))
	before, err := other.FindByID(t.Context(), op.ID)
	require.NoError(t, err)
	stale.BatchJobID = "stale-job"
	stale.MovieID = "STALE-MOVIE"
	stale.OriginalPath = "/stale/source"
	stale.NewPath = "/stale/destination"
	stale.OperationType = models.OperationTypeCopy
	stale.NFOSnapshot = "stale nfo snapshot"
	stale.NFOPath = "/stale/nfo"
	stale.InPlaceRenamed = true
	stale.OriginalDirPath = "/stale/directory"
	stale.CreatedAt = time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	stale.RevertedAt = &stale.CreatedAt
	refused := errors.New("column completion refused after Undo admission")
	var saw *models.BatchFileOperation
	ctx := WithOperationColumnGuard(t.Context(), func(current *models.BatchFileOperation) error {
		snapshot := *current
		saw = &snapshot
		return refused
	})
	writes := columnGuardHooks(t, db, false)
	err = repo.UpdateNonJournalFields(ctx, stale)
	require.ErrorIs(t, err, refused)
	require.Equal(t, &models.BatchFileOperation{ID: op.ID, GeneratedFiles: before.GeneratedFiles, RevertStatus: models.RevertStatusFailed}, saw)
	require.Zero(t, writes.Load(), "refusal must precede even a rolled-back metadata/status write")
	after, err := other.FindByID(t.Context(), op.ID)
	require.NoError(t, err)
	require.Equal(t, before, after, "every persisted field and timestamp remains unchanged")
	// The failed transaction released its lock and the guard is context-local.
	accepted := *before
	accepted.NewPath = "/accepted/destination"
	require.NoError(t, repo.UpdateNonJournalFields(t.Context(), &accepted))
	require.Equal(t, int32(2), writes.Load())
}

func TestOperationColumnGuardSuccessPreservesJournal(t *testing.T) {
	db, repo, other := columnGuardDBs(t)
	op := seedJournalTxRow(t, repo, models.GeneratedFilesJSON{Roots: []string{"/committed"}})
	before, err := other.FindByID(t.Context(), op.ID)
	require.NoError(t, err)
	caller := *before
	caller.GeneratedFiles = "stale caller journal must not persist"
	caller.NewPath = "/accepted/output"
	caller.NFOPath = "/accepted/output.nfo"
	caller.RevertStatus = models.RevertStatusFailed
	calls := 0
	ctx := WithOperationColumnGuard(t.Context(), func(current *models.BatchFileOperation) error {
		calls++
		require.Equal(t, &models.BatchFileOperation{ID: op.ID, GeneratedFiles: before.GeneratedFiles, RevertStatus: before.RevertStatus}, current)
		return nil
	})
	writes := columnGuardHooks(t, db, false)
	require.NoError(t, repo.UpdateNonJournalFields(ctx, &caller))
	require.Equal(t, 1, calls)
	require.Equal(t, int32(2), writes.Load())
	after, err := other.FindByID(t.Context(), op.ID)
	require.NoError(t, err)
	require.Equal(t, caller.NewPath, after.NewPath)
	require.Equal(t, caller.NFOPath, after.NFOPath)
	require.Equal(t, models.RevertStatusFailed, after.RevertStatus)
	require.Equal(t, before.GeneratedFiles, after.GeneratedFiles)
}

func TestOperationColumnGuardMissingRowRemainsNoOp(t *testing.T) {
	db, repo, other := columnGuardDBs(t)
	called := false
	ctx := WithOperationColumnGuard(t.Context(), func(*models.BatchFileOperation) error {
		called = true
		return errors.New("must not validate a nonexistent row")
	})
	writes := columnGuardHooks(t, db, false)
	require.NoError(t, repo.UpdateNonJournalFields(ctx, &models.BatchFileOperation{ID: 999999, NewPath: "/never-created", RevertStatus: models.RevertStatusApplied}))
	require.False(t, called)
	require.Zero(t, writes.Load())
	_, err := other.FindByID(t.Context(), 999999)
	require.ErrorIs(t, err, ErrNotFound)
}

func TestOperationColumnGuardReadFailurePrecedesAllWrites(t *testing.T) {
	db, repo, other := columnGuardDBs(t)
	op := seedJournalTxRow(t, repo, models.GeneratedFilesJSON{Roots: []string{"/committed"}})
	before, err := other.FindByID(t.Context(), op.ID)
	require.NoError(t, err)
	caller := *before
	caller.NewPath = "/must-not-persist"
	caller.RevertStatus = models.RevertStatusFailed
	called := false
	ctx := WithOperationColumnGuard(t.Context(), func(*models.BatchFileOperation) error {
		called = true
		return nil
	})
	writes := columnGuardHooks(t, db, true)
	err = repo.UpdateNonJournalFields(ctx, &caller)
	require.Error(t, err)
	require.ErrorContains(t, err, "generated_files")
	require.ErrorContains(t, err, "update non-journal fields")
	require.False(t, called)
	require.Zero(t, writes.Load())
	after, err := other.FindByID(t.Context(), op.ID)
	require.NoError(t, err)
	require.Equal(t, before, after)
	// A nil guard introduces no fresh-journal read and keeps old behavior.
	require.NoError(t, repo.UpdateNonJournalFields(WithOperationColumnGuard(t.Context(), nil), &caller))
	require.Equal(t, int32(2), writes.Load())
}

func TestPrimaryUndoRetentionSkipsWholeJobsAndMalformedRecovery(t *testing.T) {
	db := newDatabaseTestDB(t)
	jobs := NewJobRepository(db)
	ops := NewBatchFileOperationRepository(db)
	old := time.Now().Add(-48 * time.Hour)
	for i := 0; i < 202; i++ {
		id := fmt.Sprintf("retention-%d", i)
		require.NoError(t, jobs.Create(context.Background(), &models.Job{ID: id, Status: models.JobStatusOrganized, StartedAt: old, OrganizedAt: &old}))
		raw := models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryUndo: &models.PrimaryUndo{State: "copying"}})
		if i == 0 {
			raw = `{"primary_undo":`
		}
		if i == 201 {
			raw = ""
		}
		require.NoError(t, ops.Create(context.Background(), &models.BatchFileOperation{BatchJobID: id, OperationType: models.OperationTypeMove, GeneratedFiles: raw, RevertStatus: models.RevertStatusApplied}))
		require.NoError(t, ops.Create(context.Background(), &models.BatchFileOperation{BatchJobID: id, OperationType: models.OperationTypeCopy, RevertStatus: models.RevertStatusApplied}))
	}
	require.NoError(t, jobs.DeleteOrganizedOlderThan(context.Background(), time.Now().Add(-24*time.Hour)))
	var count int64
	require.NoError(t, db.Model(&models.Job{}).Count(&count).Error)
	require.Equal(t, int64(201), count)
	require.NoError(t, db.Model(&models.BatchFileOperation{}).Count(&count).Error)
	require.Equal(t, int64(402), count)
	require.NoError(t, db.Model(&models.Job{}).Where("status != ?", models.JobStatusOrganized).Count(&count).Error)
	require.Zero(t, count)
}

func TestPrimaryUndoRetentionReleaseFailureRollsBackClaim(t *testing.T) {
	db := newDatabaseTestDB(t)
	jobs := NewJobRepository(db)
	ops := NewBatchFileOperationRepository(db)
	old := time.Now().Add(-48 * time.Hour)
	job := &models.Job{ID: "release-fault", Status: models.JobStatusOrganized, StartedAt: old, OrganizedAt: &old}
	require.NoError(t, jobs.Create(context.Background(), job))
	op := &models.BatchFileOperation{BatchJobID: job.ID, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryUndo: &models.PrimaryUndo{State: "copying"}})}
	require.NoError(t, ops.Create(context.Background(), op))
	require.NoError(t, db.Exec(`CREATE TRIGGER undo_release_fault BEFORE UPDATE OF status ON jobs WHEN NEW.status = 'organized' BEGIN SELECT RAISE(ABORT, 'synthetic release failure'); END`).Error)
	require.ErrorContains(t, jobs.DeleteOrganizedOlderThan(context.Background(), time.Now().Add(-24*time.Hour)), "synthetic release failure")
	found, err := jobs.FindByID(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, models.JobStatusOrganized, found.Status)
	_, err = ops.FindByID(context.Background(), op.ID)
	require.NoError(t, err)
}
