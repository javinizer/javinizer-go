package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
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
	dropTable(t, db, "batch_file_operations")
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

func TestBFOW248_CreateBatch_StatementErrorRollsBack(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	dropTable(t, db, "batch_file_operations")
	require.NoError(t, repo.CreateBatch(context.Background(), nil))
	err := repo.CreateBatch(context.Background(), []*models.BatchFileOperation{
		{BatchJobID: "w248-broken", OriginalPath: "/b/1.mp4", NewPath: "/d/1.mp4"},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "create batch file operation")
	assert.NotErrorIs(t, err, ErrJobPruning, "a statement failure must not masquerade as the prune fence")
}

func TestBatchFileOperationRepository_Create_PermanentFailure(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	dropTable(t, db, "batch_file_operations")
	err := repo.Create(context.Background(), &models.BatchFileOperation{
		BatchJobID:    "job-create-failure",
		OriginalPath:  "/failure/source.mp4",
		NewPath:       "/failure/dest.mp4",
		OperationType: models.OperationTypeMove,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "create batch file operation")
}

func TestFindDestinationCandidates_QueryErrorSurfaces(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	ctx := context.Background()
	require.NoError(t, repo.Create(ctx, &models.BatchFileOperation{
		BatchJobID: "job-err", MovieID: "ERR-001", OriginalPath: "/src/err.mkv", NewPath: "/lib/err.mkv",
		OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied,
	}))
	require.NoError(t, db.DB.Exec("ALTER TABLE batch_file_operations DROP COLUMN new_path").Error)
	_, err := repo.findDestinationCandidates(ctx, "/lib/err.mkv")
	require.Error(t, err)
	_, err = repo.FindOperationsByDestination(ctx, "/lib/err.mkv")
	require.Error(t, err, "fallback failure must surface, not masquerade as absence")
}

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
	dropTable(t, db, "batch_file_operations")
	err := repo.UpdateJournalInTx(context.Background(), 1, func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		return models.GeneratedFilesJSON{}, true, nil
	})
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrNotFound, "a schema failure is not a missing row")
}

func TestUpdateJournalInTx_BeginContentionHonorsBusyHandling(t *testing.T) {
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

var errW15BOracle = errors.New("w15b injected query failure")

type w15bOracle struct {
	fail func(query string) bool
}

func (o *w15bOracle) check(query string) error {
	if o.fail != nil && o.fail(query) {
		return errW15BOracle
	}
	return nil
}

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
		gdb.Statement.ConnPool = pool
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

func TestW15BUpdateNonJournalFields_SQLHandleUnacquirable(t *testing.T) {
	repo, _ := w15bOracleRepoWrap(t, true)
	err := repo.UpdateNonJournalFields(context.Background(), w15bRow(models.RevertStatusApplied))
	require.ErrorContains(t, err, "update non-journal fields")
	require.ErrorIs(t, err, gorm.ErrInvalidDB)
}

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

func TestW15BUpdateNonJournalFields_BeginimmediateWedged(t *testing.T) {
	repo, oracle := w15bOracleRepo(t)
	oracle.fail = func(query string) bool { return strings.HasPrefix(query, "BEGIN IMMEDIATE") }
	err := repo.UpdateNonJournalFields(context.Background(), w15bRow(models.RevertStatusApplied))
	require.ErrorIs(t, err, errW15BOracle)
	require.ErrorContains(t, err, "update non-journal fields")
}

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
	mutated.RevertStatus = models.RevertStatusApplied
	err := repo.UpdateNonJournalFields(ctx, &mutated)
	require.ErrorIs(t, err, errW15BOracle)
	require.ErrorContains(t, err, "update non-journal fields")
	oracle.fail = nil
	row, rerr := repo.FindByID(ctx, op.ID)
	require.NoError(t, rerr)
	require.Equal(t, models.RevertStatusReverted, row.RevertStatus,
		"the wedged re-read rolled the tx back; the row stays reverted")
}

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

func TestW10UpdateNonJournalFields_NilRecordRefused(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	err := repo.UpdateNonJournalFields(context.Background(), nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "must not be nil")
}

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
	stale, err := repo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	require.Equal(t, models.RevertStatusApplied, stale.RevertStatus)
	require.NoError(t, repo.UpdateRevertStatus(ctx, op.ID, models.RevertStatusReverted))
	revertedRow, err := repo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	require.NotNil(t, revertedRow.RevertedAt, "UpdateRevertStatus stamps reverted_at")
	stale.NewPath = "/dst/lib/W15-STALE.mkv"
	stale.OriginalDirPath = "/dst/lib"
	staleYear := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	stale.RevertedAt = &staleYear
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
	revertedRow.RevertedAt = nil
	require.NoError(t, repo.UpdateNonJournalFields(ctx, revertedRow),
		"an idempotent reverted write is not a lost race")
	got, err := repo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	require.Equal(t, models.RevertStatusReverted, got.RevertStatus)
	require.NotNil(t, got.RevertedAt, "the original revert stamp survives the idempotent write")
	require.WithinDuration(t, originalStamp, got.RevertedAt.UTC(), 2*time.Second)
	require.Equal(t, "/dst/lib/W15-IDEM.mkv", got.NewPath, "non-status columns persist")
}

func TestBFOW248_Update_AfterJobDeletedReportsNotFound(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	jobRepo := seedOrganizedJob(t, db, "w248-upd-gone")
	op := &models.BatchFileOperation{BatchJobID: "w248-upd-gone", OriginalPath: "/ug/src.mp4", NewPath: "/ug/dst.mp4", OperationType: models.OperationTypeMove}
	require.NoError(t, repo.Create(context.Background(), op))
	require.NoError(t, jobRepo.DeleteOrganizedOlderThan(context.Background(), time.Now().UTC().Add(-24*time.Hour)))
	_, jerr := jobRepo.FindByID(context.Background(), "w248-upd-gone")
	require.ErrorIs(t, jerr, ErrNotFound, "fixture sanity: the depleted job row is deleted by the sweep")
	stale := *op
	err := repo.Update(context.Background(), &stale)
	require.ErrorIs(t, err, ErrNotFound, "an update for a swept row on a deleted job reports the missing row, not the fence (and never silently resurrects)")
	assert.Zero(t, countOpsForJob(t, db, "w248-upd-gone"), "no orphaned ledger row lands under the deleted job")
	ghost := &models.BatchFileOperation{ID: 424242, BatchJobID: "w248-upd-ghost", OriginalPath: "/gh/src.mp4", NewPath: "/gh/dst.mp4"}
	require.ErrorIs(t, repo.Update(context.Background(), ghost), ErrNotFound)
	assert.Zero(t, countOpsForJob(t, db, "w248-upd-ghost"))
	lone := &models.BatchFileOperation{ID: 434343, OriginalPath: "/ln/src.mp4", NewPath: "/ln/dst.mp4"}
	require.ErrorIs(t, repo.Update(context.Background(), lone), ErrNotFound)
}

func TestBFOW248_Update_StatementErrorSurfaced(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	dropTable(t, db, "batch_file_operations")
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
	accepted := *before
	accepted.NewPath = "/accepted/destination"
	require.NoError(t, repo.UpdateNonJournalFields(t.Context(), &accepted))
	require.Equal(t, int32(2), writes.Load())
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
	count := mustCount(t, db, &models.Job{})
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
