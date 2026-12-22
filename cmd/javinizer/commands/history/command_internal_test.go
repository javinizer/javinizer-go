package history

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	historypkg "github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/spf13/afero"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gormlogger "gorm.io/gorm/logger"
)

func TestCanceledHistoryCommandsPreserveRecords(t *testing.T) {
	path, db := setupMissTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	cfg, err := config.Load(path)
	require.NoError(t, err)
	t.Setenv("JAVINIZER_DB", cfg.Database.DSN)
	repo := database.NewHistoryRepository(db)
	record := &models.History{MovieID: "TEST-001", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess, CreatedAt: time.Now().Add(-365 * 24 * time.Hour)}
	require.NoError(t, repo.Create(context.Background(), record))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name string
		run  func(*cobra.Command, []string, string) error
		args []string
		want string
	}{
		{"list", runHistoryList, nil, "failed to retrieve history: find history: context canceled"},
		{"stats", runHistoryStats, nil, "failed to retrieve stats: stats history: context canceled"},
		{"movie", runHistoryMovie, []string{"TEST-001"}, "failed to retrieve history: find history: context canceled"},
		{"clean", runHistoryClean, nil, "failed to count records: count historys: context canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := &cobra.Command{}
			cmd.SetContext(ctx)
			cmd.Flags().Int("days", 30, "")
			err := tc.run(cmd, tc.args, path)
			require.ErrorIs(t, err, context.Canceled)
			require.EqualError(t, err, tc.want)
			got, err := repo.FindByID(context.Background(), record.ID)
			require.NoError(t, err)
			require.Equal(t, record.MovieID, got.MovieID)
			require.Equal(t, record.Status, got.Status)
		})
	}
}

func TestHistoryCleanupDatabaseRejectionPreservesRecord(t *testing.T) {
	path, db := setupMissTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	cfg, err := config.Load(path)
	require.NoError(t, err)
	t.Setenv("JAVINIZER_DB", cfg.Database.DSN)
	repo := database.NewHistoryRepository(db)
	record := &models.History{MovieID: "protected", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess, CreatedAt: time.Now().Add(-365 * 24 * time.Hour)}
	require.NoError(t, repo.Create(context.Background(), record))
	// A database-enforced retention policy rejects deletion of this record.
	require.NoError(t, db.Exec(`CREATE TRIGGER retain_history BEFORE DELETE ON history WHEN OLD.movie_id = 'protected' BEGIN SELECT RAISE(ABORT, 'retention policy'); END`).Error)
	cmd := &cobra.Command{}
	cmd.Flags().Int("days", 30, "")
	err = runHistoryClean(cmd, nil, path)
	require.EqualError(t, err, "failed to clean up history: delete history older than date: retention policy")
	got, err := repo.FindByID(context.Background(), record.ID)
	require.NoError(t, err)
	require.Equal(t, record.MovieID, got.MovieID)
	count, err := repo.Count(context.Background())
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
}

func TestHistoryReadCommandsWithoutExplicitContext(t *testing.T) {
	path, db := setupMissTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	cfg, err := config.Load(path)
	require.NoError(t, err)
	t.Setenv("JAVINIZER_DB", cfg.Database.DSN)
	// Direct command callers may omit a context; these read-only paths must
	// use background context rather than passing nil into the database.
	require.NoError(t, runHistoryList(&cobra.Command{}, nil, path))
	require.EqualError(t, runHistoryRevert(&cobra.Command{}, []string{"missing"}, path), "batch job not found: missing")
	count, err := database.NewHistoryRepository(db).Count(context.Background())
	require.NoError(t, err)
	require.Zero(t, count)
}

// --- runHistoryList with dry-run=false record (line 139 dry-run display) ---

// --- runHistoryStats with actual data (lines 171-200) ---

// --- runHistoryMovie with various record types (lines 209-248) ---

func TestRunHistoryMovie_RevertedRecord(t *testing.T) {
	configPath, db := setupMissTestDB(t)
	defer db.Close()

	repo := database.NewHistoryRepository(db)
	ctx := context.Background()
	require.NoError(t, repo.Create(ctx, &models.History{
		MovieID:   "REVMOV-001",
		Operation: models.HistoryOpOrganize,
		Status:    models.HistoryStatusReverted,
		CreatedAt: time.Now().UTC(),
	}))

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := NewCommand()
	rootCmd.AddCommand(cmd)
	rootCmd.SetArgs([]string{"history", "movie", "REVMOV-001"})

	output, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, output, "↩️")
}

func TestRunHistoryMovie_NoHistoryFound(t *testing.T) {
	configPath, db := setupMissTestDB(t)
	defer db.Close()

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := NewCommand()
	rootCmd.AddCommand(cmd)
	rootCmd.SetArgs([]string{"history", "movie", "NONEXISTENT-001"})

	output, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, output, "No history found for movie: NONEXISTENT-001")
}

func TestRunHistoryMovie_WithMetadataNonEmpty(t *testing.T) {
	configPath, db := setupMissTestDB(t)
	defer db.Close()

	repo := database.NewHistoryRepository(db)
	ctx := context.Background()
	require.NoError(t, repo.Create(ctx, &models.History{
		MovieID:   "META2-001",
		Operation: models.HistoryOpOrganize,
		Status:    models.HistoryStatusSuccess,
		Metadata:  `{"scraper": "r18dev"}`,
		CreatedAt: time.Now().UTC(),
	}))

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := NewCommand()
	rootCmd.AddCommand(cmd)
	rootCmd.SetArgs([]string{"history", "movie", "META2-001"})

	output, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, output, "Metadata:")
}

func TestPercentage_NonZeroTotal(t *testing.T) {
	result := percentage(25, 100)
	assert.InDelta(t, 25.0, result, 0.01)
}

// setupMissTestDB creates a config + migrated DB for miss-coverage tests.
func setupMissTestDB(t *testing.T) (configPath string, db *database.DB) {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "data", "test.db")
	require.NoError(t, os.MkdirAll(filepath.Dir(dbPath), 0755))

	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = dbPath
	configPath = filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, config.Save(cfg, configPath))

	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return configPath, db
}

// --- runHistoryClean branches (lines 274-312) ---

// --- runHistoryListBatch additional branches (lines 320-370) ---

func TestRunHistoryListBatch_FailedJob(t *testing.T) {
	configPath, db := setupMissTestDB(t)
	defer db.Close()

	jobRepo := database.NewJobRepository(db)
	ctx := context.Background()
	job := &models.Job{
		ID:         "failed-batch",
		Status:     models.JobStatusFailed,
		TotalFiles: 0,
		StartedAt:  time.Now().UTC(),
	}
	require.NoError(t, jobRepo.Create(ctx, job))

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := NewCommand()
	rootCmd.AddCommand(cmd)
	rootCmd.SetArgs([]string{"history", "list", "--batch", "failed-batch"})

	output, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, output, "❌")
}

func TestRunHistoryListBatch_PendingJob(t *testing.T) {
	configPath, db := setupMissTestDB(t)
	defer db.Close()

	jobRepo := database.NewJobRepository(db)
	ctx := context.Background()
	job := &models.Job{
		ID:         "pending-batch",
		Status:     models.JobStatusPending,
		TotalFiles: 0,
		StartedAt:  time.Now().UTC(),
	}
	require.NoError(t, jobRepo.Create(ctx, job))

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := NewCommand()
	rootCmd.AddCommand(cmd)
	rootCmd.SetArgs([]string{"history", "list", "--batch", "pending-batch"})

	output, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, output, "⏳")
}

func TestRunHistoryListBatch_OrganizedJobWithRevertedAt(t *testing.T) {
	configPath, db := setupMissTestDB(t)
	defer db.Close()

	jobRepo := database.NewJobRepository(db)
	ctx := context.Background()
	now := time.Now().UTC()
	organized := now.Add(5 * time.Minute)
	reverted := now.Add(10 * time.Minute)
	job := &models.Job{
		ID:          "org-rev-batch",
		Status:      models.JobStatusReverted,
		TotalFiles:  1,
		StartedAt:   now,
		OrganizedAt: &organized,
		RevertedAt:  &reverted,
	}
	require.NoError(t, jobRepo.Create(ctx, job))

	batchRepo := database.NewBatchFileOperationRepository(db)
	require.NoError(t, batchRepo.Create(ctx, &models.BatchFileOperation{
		BatchJobID:    "org-rev-batch",
		MovieID:       "REV-001",
		OriginalPath:  "/old/rev.mp4",
		NewPath:       "/new/rev.mp4",
		OperationType: models.OperationTypeMove,
		RevertStatus:  models.RevertStatusReverted,
	}))

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := NewCommand()
	rootCmd.AddCommand(cmd)
	rootCmd.SetArgs([]string{"history", "list", "--batch", "org-rev-batch"})

	output, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, output, "Organized:")
	assert.Contains(t, output, "Reverted:")
	assert.Contains(t, output, "1 reverted")
}

func TestRunHistoryListBatch_LongPaths(t *testing.T) {
	configPath, db := setupMissTestDB(t)
	defer db.Close()

	jobRepo := database.NewJobRepository(db)
	ctx := context.Background()
	job := &models.Job{
		ID:         "longpath-batch",
		Status:     models.JobStatusOrganized,
		TotalFiles: 1,
		StartedAt:  time.Now().UTC(),
	}
	require.NoError(t, jobRepo.Create(ctx, job))

	longPath := "/very/long/path/that/exceeds/the/maximum/display/length/allowed/for/readability/in/terminal/output/more/text/here"
	batchRepo := database.NewBatchFileOperationRepository(db)
	require.NoError(t, batchRepo.Create(ctx, &models.BatchFileOperation{
		BatchJobID:    "longpath-batch",
		MovieID:       "LONG-001",
		OriginalPath:  longPath,
		NewPath:       longPath + "/new",
		OperationType: models.OperationTypeMove,
		RevertStatus:  models.RevertStatusApplied,
	}))

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := NewCommand()
	rootCmd.AddCommand(cmd)
	rootCmd.SetArgs([]string{"history", "list", "--batch", "longpath-batch"})

	output, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, output, "...")
}

// --- runHistoryList error paths (lines 80-110) ---

func TestRunHistoryList_WithErrorMessage(t *testing.T) {
	configPath, db := setupMissTestDB(t)
	defer db.Close()

	repo := database.NewHistoryRepository(db)
	ctx := context.Background()
	require.NoError(t, repo.Create(ctx, &models.History{
		MovieID:      "ERR-001",
		Operation:    models.HistoryOpScrape,
		Status:       models.HistoryStatusFailed,
		ErrorMessage: "network timeout",
		CreatedAt:    time.Now().UTC(),
	}))

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := NewCommand()
	rootCmd.AddCommand(cmd)
	rootCmd.SetArgs([]string{"history", "list"})

	output, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, output, "Error: network timeout")
}

func TestRunHistoryList_LongPathTruncation(t *testing.T) {
	configPath, db := setupMissTestDB(t)
	defer db.Close()

	repo := database.NewHistoryRepository(db)
	ctx := context.Background()
	longPath := "/very/long/path/that/exceeds/the/maximum/display/length/allowed/in/terminal/output/with/more/text"
	require.NoError(t, repo.Create(ctx, &models.History{
		MovieID:   "LONG-001",
		Operation: models.HistoryOpOrganize,
		NewPath:   longPath,
		Status:    models.HistoryStatusSuccess,
		CreatedAt: time.Now().UTC(),
	}))

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := NewCommand()
	rootCmd.AddCommand(cmd)
	rootCmd.SetArgs([]string{"history", "list"})

	output, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, output, "...")
}

// --- runHistoryStats error paths (lines 171-178) ---

// --- runHistoryMovie error paths (lines 209-222) ---

func TestRunHistoryClean_ZeroDays(t *testing.T) {
	configPath, db := setupMissTestDB(t)
	defer db.Close()

	repo := database.NewHistoryRepository(db)
	ctx := context.Background()
	require.NoError(t, repo.Create(ctx, &models.History{
		MovieID:   "DEL-001",
		Operation: models.HistoryOpScrape,
		Status:    models.HistoryStatusSuccess,
		CreatedAt: time.Now().UTC().Add(-1 * time.Hour),
	}))

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := NewCommand()
	rootCmd.AddCommand(cmd)
	rootCmd.SetArgs([]string{"history", "clean", "-d", "0"})

	output, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, output, "Cleaned up")
}

func TestRunHistoryList_RevertedStatusIcon(t *testing.T) {
	configPath, db := setupMissTestDB(t)
	defer db.Close()

	repo := database.NewHistoryRepository(db)
	ctx := context.Background()
	require.NoError(t, repo.Create(ctx, &models.History{
		MovieID:   "REV-001",
		Operation: models.HistoryOpOrganize,
		Status:    models.HistoryStatusReverted,
		CreatedAt: time.Now().UTC(),
	}))

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := NewCommand()
	rootCmd.AddCommand(cmd)
	rootCmd.SetArgs([]string{"history", "list"})

	output, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, output, "↩️")
}

// --- runHistoryList with dry-run record ---

func TestHistoryCommandsRejectUnreadableBatchOperations(t *testing.T) {
	path, db := setupMissTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	cfg, err := config.Load(path)
	require.NoError(t, err)
	t.Setenv("JAVINIZER_DB", cfg.Database.DSN)
	const batchID = "corrupt-operation"
	createOrganizedJob(t, db, batchID)
	operation := &models.BatchFileOperation{BatchJobID: batchID, MovieID: "TEST-001", OriginalPath: "/original", NewPath: "/organized", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied}
	require.NoError(t, database.NewBatchFileOperationRepository(db).Create(t.Context(), operation))
	// SQLite permits text in a BOOLEAN column. A damaged or externally edited
	// ledger must be reported rather than displayed as empty or marked reverted.
	require.NoError(t, db.Exec("UPDATE batch_file_operations SET in_place_renamed = ? WHERE id = ?", "not-a-boolean", operation.ID).Error)
	for _, tc := range []struct {
		name, prefix string
		run          func(*cobra.Command) error
	}{
		{"list", "failed to load operations:", func(cmd *cobra.Command) error { return runHistoryListBatch(cmd, batchID, path) }},
		{"revert", "failed to revert batch:", func(cmd *cobra.Command) error { return runHistoryRevert(cmd, []string{batchID}, path) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := &cobra.Command{}
			cmd.SetContext(t.Context())
			err := tc.run(cmd)
			require.ErrorContains(t, err, tc.prefix)
			require.ErrorContains(t, err, "not-a-boolean")
			job, err := database.NewJobRepository(db).FindByID(t.Context(), batchID)
			require.NoError(t, err)
			require.Equal(t, models.JobStatusOrganized, job.Status)
			require.Nil(t, job.RevertedAt)
			var status string
			require.NoError(t, db.Raw("SELECT revert_status FROM batch_file_operations WHERE id = ?", operation.ID).Scan(&status).Error)
			require.Equal(t, string(models.RevertStatusApplied), status)
		})
	}
}

func TestHistoryCommandsReportMissingRevertStatusColumn(t *testing.T) {
	path, db := setupMissTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	cfg, err := config.Load(path)
	require.NoError(t, err)
	t.Setenv("JAVINIZER_DB", cfg.Database.DSN)
	const batchID = "incomplete-ledger"
	createOrganizedJob(t, db, batchID)
	// Simulate an externally damaged ledger schema. SELECT * can still read the
	// empty ledger, but status-filtered counts must not turn query failures into
	// zero counts and falsely report a completed revert.
	require.NoError(t, db.Exec("DROP INDEX idx_bfo_batch_job_revert_status").Error)
	require.NoError(t, db.Exec("ALTER TABLE batch_file_operations DROP COLUMN revert_status").Error)
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	err = runHistoryListBatch(cmd, batchID, path)
	require.ErrorContains(t, err, "failed to count reverted operations:")
	require.ErrorContains(t, err, "no such column: revert_status")
	cmd.Flags().String("scrape-ids", "TEST-001", "")
	var revertErr error
	output, _ := testutil.CaptureOutput(t, func() {
		revertErr = runHistoryRevert(cmd, []string{batchID}, path)
	})
	require.Error(t, revertErr)
	require.Contains(t, output, "Failed to verify revert completion:")
	require.Contains(t, output, "no such column: revert_status")
	job, err := database.NewJobRepository(db).FindByID(t.Context(), batchID)
	require.NoError(t, err)
	require.Equal(t, models.JobStatusOrganized, job.Status)
	require.Nil(t, job.RevertedAt)
}

func TestRunHistoryRevert_JobNotOrganized(t *testing.T) {
	configPath, db := setupMissTestDB(t)
	defer db.Close()

	jobRepo := database.NewJobRepository(db)
	ctx := context.Background()
	job := &models.Job{
		ID:         "pending-batch",
		Status:     models.JobStatusPending,
		TotalFiles: 1,
		StartedAt:  time.Now().UTC(),
	}
	require.NoError(t, jobRepo.Create(ctx, job))

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"history", "revert", "pending-batch"})
	err := rootCmd.Execute()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "not in organized status")
}

func TestRunHistoryListBatch_Miss3_NotFound(t *testing.T) {
	configPath, db := setupMissTestDB(t)
	defer db.Close()

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := NewCommand()
	rootCmd.AddCommand(cmd)
	rootCmd.SetArgs([]string{"history", "list", "--batch", "nonexistent-batch"})

	err := rootCmd.Execute()
	assert.Error(t, err)
}

// Observe completed real SQL rather than returning synthetic database errors.
// LogMode must retain the observer when database.New configures its own logger.
type queryBoundaryLogger struct {
	gormlogger.Interface
	after func(context.Context, string, int64, error)
}

func (l queryBoundaryLogger) LogMode(level gormlogger.LogLevel) gormlogger.Interface {
	return queryBoundaryLogger{Interface: l.Interface.LogMode(level), after: l.after}
}

func (l queryBoundaryLogger) Trace(ctx context.Context, begin time.Time, fc func() (string, int64), err error) {
	sql, rows := fc()
	l.Interface.Trace(ctx, begin, func() (string, int64) { return sql, rows }, err)
	l.after(ctx, sql, rows, err)
}

func cancelAfterHistoryQuery(t *testing.T, ctx context.Context, cancel context.CancelFunc, match func(string) bool) *atomic.Int32 {
	t.Helper()
	var hits atomic.Int32
	original := gormlogger.Default
	// These tests deliberately remain serial: GORM's default logger is global.
	gormlogger.Default = queryBoundaryLogger{Interface: original, after: func(queryCtx context.Context, sql string, _ int64, err error) {
		if queryCtx == ctx && err == nil && match(sql) {
			hits.Add(1)
			cancel()
		}
	}}
	t.Cleanup(func() { gormlogger.Default = original })
	return &hits
}

func setupQueryBoundaryHistory(t *testing.T) (string, *database.DB) {
	t.Helper()
	path, db := setupMissTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	cfg, err := config.Load(path)
	require.NoError(t, err)
	t.Setenv("JAVINIZER_DB", cfg.Database.DSN)
	return path, db
}

func TestHistoryQueryBoundaryCleanupCancellation(t *testing.T) {
	path, db := setupQueryBoundaryHistory(t)
	repo := database.NewHistoryRepository(db)
	old := &models.History{MovieID: "OLD-001", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess, CreatedAt: time.Now().Add(-365 * 24 * time.Hour)}
	recent := &models.History{MovieID: "RECENT-001", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess, CreatedAt: time.Now()}
	require.NoError(t, repo.Create(context.Background(), old))
	require.NoError(t, repo.Create(context.Background(), recent))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hits := cancelAfterHistoryQuery(t, ctx, cancel, func(sql string) bool {
		return strings.HasPrefix(sql, "DELETE FROM `history`")
	})
	cmd := &cobra.Command{}
	cmd.SetContext(ctx)
	cmd.Flags().Int("days", 30, "")
	var runErr error
	output, _ := testutil.CaptureOutput(t, func() { runErr = runHistoryClean(cmd, nil, path) })
	require.EqualValues(t, 1, hits.Load(), "cancel only after the real cleanup DELETE succeeds")
	require.ErrorIs(t, runErr, context.Canceled)
	require.ErrorContains(t, runErr, "failed to count records")
	require.NotContains(t, output, "Cleaned up")
	require.NotContains(t, output, "Remaining:")
	require.NotContains(t, output, "No records older")
	// Cleanup committed before cancellation; only the following count failed.
	records, err := repo.List(context.Background(), 10, 0)
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Equal(t, recent.ID, records[0].ID)
}

func TestHistoryQueryBoundaryBatchStatusCancellation(t *testing.T) {
	for _, selectiveRevert := range []bool{false, true} {
		name := "list_pending_count"
		if selectiveRevert {
			name = "revert_failed_count"
		}
		t.Run(name, func(t *testing.T) {
			path, db := setupQueryBoundaryHistory(t)
			jobRepo := database.NewJobRepository(db)
			opRepo := database.NewBatchFileOperationRepository(db)
			batchID := "query-boundary-" + name
			job := &models.Job{ID: batchID, Status: models.JobStatusOrganized, TotalFiles: 1, StartedAt: time.Now().UTC()}
			require.NoError(t, jobRepo.Create(context.Background(), job))
			dir := t.TempDir()
			op := &models.BatchFileOperation{BatchJobID: batchID, MovieID: "MOV-001", OriginalPath: filepath.Join(dir, "source.mp4"), NewPath: filepath.Join(dir, "installed.mp4"), OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusReverted, GeneratedFiles: "[]"}
			require.NoError(t, opRepo.Create(context.Background(), op))
			beforeJob, err := jobRepo.FindByID(context.Background(), batchID)
			require.NoError(t, err)
			beforeOps, err := opRepo.FindByBatchJobID(context.Background(), batchID)
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			status := string(models.RevertStatusReverted)
			if selectiveRevert {
				status = string(models.RevertStatusApplied)
			}
			hits := cancelAfterHistoryQuery(t, ctx, cancel, func(sql string) bool {
				return strings.HasPrefix(sql, "SELECT count(*) FROM `batch_file_operations`") && strings.Contains(sql, `batch_job_id = "`+batchID+`"`) && strings.Contains(sql, `revert_status = "`+status+`"`)
			})
			cmd := &cobra.Command{}
			cmd.SetContext(ctx)
			cmd.Flags().String("scrape-ids", op.MovieID, "")
			var runErr error
			output, _ := testutil.CaptureOutput(t, func() {
				if selectiveRevert {
					runErr = runHistoryRevert(cmd, []string{batchID}, path)
				} else {
					runErr = runHistoryListBatch(cmd, batchID, path)
				}
			})
			require.EqualValues(t, 1, hits.Load(), "cancel after the preceding status count completes successfully")
			if selectiveRevert {
				// The command reports count failures as warnings, without marking the job reverted.
				require.NoError(t, runErr)
				require.Contains(t, output, "Failed to verify revert completion:")
				require.Contains(t, output, "with status failed: context canceled")
			} else {
				require.ErrorIs(t, runErr, context.Canceled)
				require.ErrorContains(t, runErr, "failed to count pending operations")
				require.NotContains(t, output, "=== Batch Job:")
			}
			afterJob, err := jobRepo.FindByID(context.Background(), batchID)
			require.NoError(t, err)
			require.Equal(t, beforeJob, afterJob)
			afterOps, err := opRepo.FindByBatchJobID(context.Background(), batchID)
			require.NoError(t, err)
			require.Equal(t, beforeOps, afterOps, "status checks must not change the operation ledger")
		})
	}
}

// createOrganizedJob creates a job with "organized" status in the database.
func createOrganizedJob(t *testing.T, db *database.DB, batchID string) {
	t.Helper()
	jobRepo := database.NewJobRepository(db)
	ctx := context.Background()
	now := time.Now().UTC()
	job := &models.Job{
		ID:         batchID,
		Status:     models.JobStatusOrganized,
		TotalFiles: 1,
		StartedAt:  now,
	}
	require.NoError(t, jobRepo.Create(ctx, job))
}

// --- runHistoryRevert: batch revert with already-reverted batch ---

func TestRunHistoryRevert_BatchAlreadyReverted(t *testing.T) {
	configPath, db := setupMissTestDB(t)
	defer db.Close()

	createOrganizedJob(t, db, "already-reverted-batch")

	batchRepo := database.NewBatchFileOperationRepository(db)
	ctx := context.Background()
	require.NoError(t, batchRepo.Create(ctx, &models.BatchFileOperation{
		BatchJobID:    "already-reverted-batch",
		MovieID:       "REV-001",
		OriginalPath:  "/old/rev.mp4",
		NewPath:       "/new/rev.mp4",
		OperationType: models.OperationTypeMove,
		RevertStatus:  models.RevertStatusReverted,
	}))

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := NewCommand()
	rootCmd.AddCommand(cmd)
	rootCmd.SetArgs([]string{"history", "revert", "already-reverted-batch"})

	output, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, output, "already reverted")
}

// --- runHistoryRevert: scrape-ids with already-reverted movie ---

// --- runHistoryRevert: scrape-ids with non-existent movie ---

// --- runHistoryRevert: scrape-ids with multiple IDs ---

// --- runHistoryRevert: scrape-ids where revert succeeds and job status updates ---

// --- runHistoryRevert: scrape-ids with whitespace in IDs (trimmed) ---

// --- runHistoryRevert: scrape-ids empty string after trim (no IDs added) ---

func TestRunHistoryRevert_ScrapeIDsAllWhitespace(t *testing.T) {
	configPath, db := setupMissTestDB(t)
	defer db.Close()

	batchID := "scrape-emptyids-batch"
	createOrganizedJob(t, db, batchID)

	// Don't create operations — empty batch triggers "No operations found"
	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := NewCommand()
	rootCmd.AddCommand(cmd)
	rootCmd.SetArgs([]string{"history", "revert", batchID, "--scrape-ids", " , , "})

	// With all-whitespace IDs, scrapeIDs will be empty, so it falls through to batch revert
	output, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, output, "No operations found")
}

func TestHistoryRevertReportsMixedFilesystemOutcomes(t *testing.T) {
	path, db := setupMissTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	cfg, err := config.Load(path)
	require.NoError(t, err)
	t.Setenv("JAVINIZER_DB", cfg.Database.DSN)
	ctx := context.Background()
	jobRepo := database.NewJobRepository(db)
	const batchID = "mixed-filesystem-outcomes"
	require.NoError(t, jobRepo.Create(ctx, &models.Job{ID: batchID, Status: models.JobStatusOrganized, TotalFiles: 2, StartedAt: time.Now().UTC()}))
	dir := t.TempDir()
	blockedParent := filepath.Join(dir, "blocked-parent")
	require.NoError(t, os.WriteFile(blockedParent, []byte("preserved parent"), 0600))
	library := filepath.Join(dir, "library")
	require.NoError(t, os.Mkdir(library, 0700))
	installed := filepath.Join(library, "installed.mp4")
	require.NoError(t, os.WriteFile(installed, []byte("preserved video"), 0600))
	failed := &models.BatchFileOperation{BatchJobID: batchID, MovieID: "FAILED-001", OriginalPath: filepath.Join(blockedParent, "source.mp4"), NewPath: installed, OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied}
	skipped := &models.BatchFileOperation{BatchJobID: batchID, MovieID: "SKIPPED-001", OriginalPath: filepath.Join(dir, "source.mp4"), NewPath: filepath.Join(library, "missing.mp4"), OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied}
	repo := database.NewBatchFileOperationRepository(db)
	require.NoError(t, repo.Create(ctx, failed))
	require.NoError(t, repo.Create(ctx, skipped))
	// The real filesystem produces this portable error without requiring chmod
	// restrictions (which would be ineffective when tests run as root).
	mkdirErr := os.MkdirAll(blockedParent, config.DirPerm)
	require.Error(t, mkdirErr)
	var commandErr error
	output, _ := testutil.CaptureOutput(t, func() { commandErr = runHistoryRevert(&cobra.Command{}, []string{batchID}, path) })
	require.NoError(t, commandErr)
	require.Contains(t, output, "Reverted batch "+batchID+": 0 succeeded, 1 skipped, 1 failed")
	require.Contains(t, output, fmt.Sprintf("Movie FAILED-001: failed to recreate original directory: %v", mkdirErr))
	require.Contains(t, output, "Movie SKIPPED-001: skipped (anchor_missing)")
	persistedFailed, err := repo.FindByID(ctx, failed.ID)
	require.NoError(t, err)
	require.Equal(t, models.RevertStatusFailed, persistedFailed.RevertStatus)
	persistedSkipped, err := repo.FindByID(ctx, skipped.ID)
	require.NoError(t, err)
	require.Equal(t, models.RevertStatusApplied, persistedSkipped.RevertStatus)
	job, err := jobRepo.FindByID(ctx, batchID)
	require.NoError(t, err)
	require.Equal(t, models.JobStatusOrganized, job.Status)
	require.Nil(t, job.RevertedAt)
	for name, want := range map[string]string{blockedParent: "preserved parent", installed: "preserved video"} {
		got, err := os.ReadFile(name)
		require.NoError(t, err)
		require.Equal(t, want, string(got))
	}
	require.NoFileExists(t, skipped.OriginalPath)
}

func installStatusFailureTriggerP6(t *testing.T, db *database.DB) {
	t.Helper()
	require.NoError(t, db.DB.Exec(`CREATE TRIGGER p6_block_job_status BEFORE UPDATE OF status ON jobs BEGIN SELECT RAISE(ABORT, 'status update wedged'); END;`).Error)
}

func seedStatusFailureOperationP6(t *testing.T, db *database.DB, batchID, movieID string) {
	t.Helper()
	tmpDir := t.TempDir()
	oldDir := filepath.Join(tmpDir, "old")
	newDir := filepath.Join(tmpDir, "new")
	require.NoError(t, os.MkdirAll(oldDir, 0o755))
	require.NoError(t, os.MkdirAll(newDir, 0o755))
	newPath := filepath.Join(newDir, movieID+".mp4")
	require.NoError(t, os.WriteFile(newPath, []byte("revert-me"), 0o644))
	batchRepo := database.NewBatchFileOperationRepository(db)
	require.NoError(t, batchRepo.Create(context.Background(), &models.BatchFileOperation{
		BatchJobID: batchID, MovieID: movieID,
		OriginalPath: filepath.Join(oldDir, movieID+".mp4"), NewPath: newPath,
		OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied,
	}))
}

func TestRunHistoryRevert_StatusPersistFailureBranches(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "batch", args: []string{"p6-cli-status-batch"}},
		{name: "scrape", args: []string{"p6-cli-status-scrape", "--scrape-ids", "MOV-001"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configPath, db := setupMissTestDB(t)
			defer db.Close()
			createOrganizedJob(t, db, tc.args[0])
			seedStatusFailureOperationP6(t, db, tc.args[0], "MOV-001")
			installStatusFailureTriggerP6(t, db)

			rootCmd := &cobra.Command{Use: "root"}
			rootCmd.PersistentFlags().String("config", configPath, "config file")
			cmd := NewCommand()
			rootCmd.AddCommand(cmd)
			rootCmd.SetArgs(append([]string{"history", "revert"}, tc.args...))
			output, _ := testutil.CaptureOutput(t, func() { require.NoError(t, rootCmd.Execute()) })
			require.Contains(t, output, "Failed to update job status")
		})
	}
}

func TestRunHistoryRevertW24_WedgedInnerSweepReleasesCommand(t *testing.T) {
	configPath, db := setupMissTestDB(t)
	defer db.Close()

	batchID := "w24-wedged-batch"
	createOrganizedJob(t, db, batchID)

	tmpDir := t.TempDir()
	dest := filepath.Join(tmpDir, "lib", "W24-001", "poster.jpg")
	rawJournal, err := json.Marshal(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{
		Destination: dest,
		Backup:      dest + ".dlbak.0123456789abcdef",
		DestSeq:     1,
	}}})
	require.NoError(t, err)

	ctx := context.Background()
	batchRepo := database.NewBatchFileOperationRepository(db)
	require.NoError(t, batchRepo.Create(ctx, &models.BatchFileOperation{
		BatchJobID:     batchID,
		MovieID:        "W24-001",
		OriginalPath:   filepath.Join(tmpDir, "old", "W24-001.mp4"),
		NewPath:        filepath.Join(tmpDir, "lib", "W24-001", "W24-001.mp4"),
		OperationType:  models.OperationTypeMove,
		RevertStatus:   models.RevertStatusApplied,
		GeneratedFiles: string(rawJournal),
	}))

	entered := make(chan struct{})
	unblock := make(chan struct{})
	unblocked := make(chan struct{})
	// Wave-34 (finding F4): the substituted seam answers BOTH pre-sweep
	// invocations (destinations, then roots) — the closes must stay
	// idempotent for the second call once the first one drained.
	var enteredOnce, unblockedOnce sync.Once
	restore := historypkg.SwapReverterSweepForTest(
		func(sweepCtx context.Context, _ *historypkg.ReplacementSweeper, dests []string) (int, error) {
			// Wedged-network-filesystem stand-in: deliberately never observes
			// sweepCtx, exactly like afero.ReadDir cannot.
			defer unblockedOnce.Do(func() { close(unblocked) })
			enteredOnce.Do(func() { close(entered) })
			<-unblock
			return 0, nil
		}, 100*time.Millisecond)
	defer restore()

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := NewCommand()
	rootCmd.AddCommand(cmd)
	rootCmd.SetArgs([]string{"history", "revert", batchID})

	start := time.Now()
	output, _ := testutil.CaptureOutput(t, func() {
		execErr := rootCmd.Execute()
		require.NoError(t, execErr)
	})
	elapsed := time.Since(start)

	// Without the derived deadline the command would park here forever (the
	// seam never returns until unblocked below): completing at all within a
	// few seconds IS the regression pin.
	require.GreaterOrEqual(t, elapsed, 100*time.Millisecond,
		"the inner sweep observes its budget before the revert proceeds")
	require.Less(t, elapsed, 5*time.Second,
		"the command proceeds past the wedged sweep instead of hanging")
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the inner sweep must have engaged before the deadline released the command")
	}
	assert.Contains(t, output, "Reverted batch")

	// Drain the abandoned sweep goroutine (the accepted leak tradeoff): once
	// the "filesystem" answers it must finish cleanly.
	close(unblock)
	select {
	case <-unblocked:
	case <-time.After(2 * time.Second):
		t.Fatal("the abandoned sweep goroutine must drain once the filesystem answers")
	}
}

// POSTER-WRITE-HARDENING P2 review — the CLI's pre-revert replacement sweep is
// bounded: scoped to the target batch's roots, time-capped, deadline-tolerant.
// The sweep seams are swapped for capture/blocking doubles; t.Cleanup always
// restores the production wiring.

type capturedSweep struct {
	mu        sync.Mutex
	scoped    bool
	roots     []string
	sawCtxErr error
	deadline  time.Duration
}

func (c *capturedSweep) record(ctx context.Context, roots []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.scoped = true
	c.roots = roots
	if dl, ok := ctx.Deadline(); ok {
		c.deadline = time.Until(dl)
	}
}

func swapSweepSeams(t *testing.T) *capturedSweep {
	t.Helper()
	cap := &capturedSweep{}
	oldScoped, oldFull, oldFind := preRevertScopedSweep, preRevertFullSweep, preRevertFindOps
	t.Cleanup(func() {
		preRevertScopedSweep, preRevertFullSweep, preRevertFindOps = oldScoped, oldFull, oldFind
	})
	return cap
}

// TestRunPreRevertSweep_ScopedSweepReceivesExactlyOpRoots: the target batch's
// operations are resolved FIRST and the scoped sweep receives exactly their
// unique root set (media columns + generated-files ledger).
func TestRunPreRevertSweep_ScopedSweepReceivesExactlyOpRoots(t *testing.T) {
	cap := swapSweepSeams(t)
	ops := []models.BatchFileOperation{
		{
			BatchJobID:   "job-scoped",
			MovieID:      "SCP-001",
			OriginalPath: "/src/scp-001.mkv",
			NewPath:      "/dst/scp-001/scp-001.mkv",
			GeneratedFiles: `{"delete":["/dst/scp-001/scp-001.nfo"],"roots":["/dst/scp-001/nested"],` +
				`"replacements":[{"destination":"/dst/scp-001/poster.jpg","backup":"/dst/scp-001/poster.jpg.dlbak.0123456789abcdef","dest_seq":1}]}`,
			RevertStatus: models.RevertStatusApplied,
		},
	}
	preRevertFindOps = func(_ context.Context, _ database.BatchFileOperationRepositoryInterface, batchID string) ([]models.BatchFileOperation, error) {
		require.Equal(t, "job-scoped", batchID)
		return ops, nil
	}
	fullCalled := false
	preRevertFullSweep = func(context.Context, afero.Fs, database.BatchFileOperationRepositoryInterface) {
		fullCalled = true
	}
	preRevertScopedSweep = func(ctx context.Context, _ afero.Fs, _ database.BatchFileOperationRepositoryInterface, roots []string) {
		cap.record(ctx, roots)
	}

	runPreRevertReplacementSweep(context.Background(), nil, "job-scoped")

	require.True(t, cap.scoped, "scoped sweep ran")
	require.False(t, fullCalled, "full sweep must not run when op resolution succeeds")

	expected := []string{
		filepath.Dir("/dst/scp-001/scp-001.mkv"), // media + delete + replacement dest + backup all share it
		"/dst/scp-001/nested",
		filepath.Dir("/src/scp-001.mkv"),
	}
	sort.Strings(expected)
	require.Equal(t, expected, cap.roots, "exactly the op's unique root set, no unrelated journaled roots")

	require.Greater(t, cap.deadline, 25*time.Second, "the sweep ctx carries (nearly) the full 30s timeout")
	require.LessOrEqual(t, cap.deadline, 30*time.Second)
}

// TestRunPreRevertSweep_OpResolutionFailureFallsBackToAllRoots: when the
// target batch's operations cannot be resolved, the sweep falls back to the
// previous all-journaled-roots behavior rather than skipping the heal.
func TestRunPreRevertSweep_OpResolutionFailureFallsBackToAllRoots(t *testing.T) {
	cap := swapSweepSeams(t)
	sentinel := errors.New("db wedged mid-revert")
	preRevertFindOps = func(context.Context, database.BatchFileOperationRepositoryInterface, string) ([]models.BatchFileOperation, error) {
		return nil, sentinel
	}
	fullCalled := false
	preRevertFullSweep = func(ctx context.Context, _ afero.Fs, _ database.BatchFileOperationRepositoryInterface) {
		fullCalled = true
		if dl, ok := ctx.Deadline(); ok {
			cap.mu.Lock()
			cap.deadline = time.Until(dl)
			cap.mu.Unlock()
		}
	}
	preRevertScopedSweep = func(context.Context, afero.Fs, database.BatchFileOperationRepositoryInterface, []string) {
		cap.mu.Lock()
		cap.scoped = true
		cap.mu.Unlock()
	}

	runPreRevertReplacementSweep(context.Background(), nil, "job-broken")

	require.True(t, fullCalled, "all-roots fallback sweep ran")
	require.False(t, cap.scoped, "scoped swept must not run without a resolved op set")
	require.Greater(t, cap.deadline, 25*time.Second, "the fallback sweep is time-capped too")
}

// TestRunPreRevertSweep_DeadlineExceededLogsAndProceeds: a sweep that hangs
// past its cap is cut by the sweep context — the revert is never aborted.
func TestRunPreRevertSweep_DeadlineExceededLogsAndProceeds(t *testing.T) {
	cap := swapSweepSeams(t)
	oldTimeout := preRevertSweepTimeout
	preRevertSweepTimeout = 30 * time.Millisecond
	t.Cleanup(func() { preRevertSweepTimeout = oldTimeout })

	preRevertFindOps = func(context.Context, database.BatchFileOperationRepositoryInterface, string) ([]models.BatchFileOperation, error) {
		return []models.BatchFileOperation{{BatchJobID: "job-hang", OriginalPath: "/src/h.mkv"}}, nil
	}
	preRevertScopedSweep = func(ctx context.Context, _ afero.Fs, _ database.BatchFileOperationRepositoryInterface, _ []string) {
		<-ctx.Done() // hang until the sweep deadline kills us (a stuck FS stand-in)
		cap.mu.Lock()
		cap.sawCtxErr = ctx.Err()
		cap.mu.Unlock()
	}
	preRevertFullSweep = func(context.Context, afero.Fs, database.BatchFileOperationRepositoryInterface) {
		t.Error("full sweep must not run")
	}

	start := time.Now()
	runPreRevertReplacementSweep(context.Background(), nil, "job-hang")
	elapsed := time.Since(start)

	require.Less(t, elapsed, 25*time.Second, "the caller proceeds at the deadline instead of hanging on the sweep")
	// Since wave-8 the caller stops waiting at the deadline and then cancels
	// the sweep context; the stub records the teardown error from its own
	// goroutine, so wait for that record rather than sampling synchronously.
	require.Eventually(t, func() bool {
		cap.mu.Lock()
		defer cap.mu.Unlock()
		return cap.sawCtxErr != nil
	}, 2*time.Second, 5*time.Millisecond, "the sweep context is torn down after the deadline")
	cap.mu.Lock()
	defer cap.mu.Unlock()
	require.Error(t, cap.sawCtxErr, "the sweep observes the deadline teardown")
}

// TestRunHistoryRevert_PreRevertSweepHealsInScopeOnly drives the full command
// against a real DB + real filesystem: the crash window of the TARGET batch
// is healed before revert, while another job's journaled crash window in an
// unrelated directory is NOT scanned (pre-fix, the all-roots startup sweep
// would have healed it).
func TestRunHistoryRevert_PreRevertSweepHealsInScopeOnly(t *testing.T) {
	configPath, db := setupMissTestDB(t)
	defer db.Close()

	ctx := context.Background()
	opRepo := database.NewBatchFileOperationRepository(db)

	seedCrashWindowOp := func(batchID, movieID, hexTag string) (dir string, dest, backup string) {
		dir = t.TempDir()
		dest = filepath.Join(dir, "poster.jpg")
		backup = dest + ".dlbak." + hexTag
		require.NoError(t, afero.WriteFile(afero.NewOsFs(), backup, []byte("original-"+movieID), 0o644))
		require.NoError(t, opRepo.Create(ctx, &models.BatchFileOperation{
			BatchJobID:    batchID,
			MovieID:       movieID,
			OriginalPath:  filepath.Join(dir, movieID+".mkv"),
			NewPath:       filepath.Join(dir, movieID+".mkv"), // in-place update shape: anchor present iff file exists
			OperationType: models.OperationTypeUpdate,
			GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
				Replacements: []models.ReplacementEntry{{Destination: filepath.ToSlash(dest), Backup: filepath.ToSlash(backup), DestSeq: 1}},
			}),
			RevertStatus: models.RevertStatusApplied,
		}))
		return dir, dest, backup
	}

	createOrganizedJob(t, db, "job-target-sweep")
	createOrganizedJob(t, db, "job-bystander-sweep")
	_, destTarget, _ := seedCrashWindowOp("job-target-sweep", "TRG-001", "0123456789abcdef")
	_, destBystander, backupBystander := seedCrashWindowOp("job-bystander-sweep", "BYS-001", "fedcba9876543210")

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := NewCommand()
	rootCmd.AddCommand(cmd)
	rootCmd.SetArgs([]string{"history", "revert", "job-target-sweep"})

	output, _ := testutil.CaptureOutput(t, func() {
		require.NoError(t, rootCmd.Execute())
	})
	assert.Contains(t, output, "Reverted batch")

	// Target crash window: healed — the destination is its pre-replace bytes
	// again and the journal entry was consumed.
	require.Equal(t, "original-TRG-001", string(readOSFile(t, destTarget)), "in-scope crash window healed before the revert")
	targetRow := findOpByMovie(t, ctx, opRepo, "job-target-sweep")
	targetGf, err := models.ParseGeneratedFiles(targetRow.GeneratedFiles)
	require.NoError(t, err)
	assert.Empty(t, targetGf.Replacements, "in-scope journal entry consumed")

	// Bystander crash window: completely untouched — scope pin.
	exists, err := afero.Exists(afero.NewOsFs(), backupBystander)
	require.NoError(t, err)
	assert.True(t, exists, "out-of-scope backup must not be consumed by a scoped sweep")
	destByExists, err := afero.Exists(afero.NewOsFs(), destBystander)
	require.NoError(t, err)
	assert.False(t, destByExists, "out-of-scope destination must not be restored by a scoped sweep")
	bystanderRow := findOpByMovie(t, ctx, opRepo, "job-bystander-sweep")
	bystanderGf, err := models.ParseGeneratedFiles(bystanderRow.GeneratedFiles)
	require.NoError(t, err)
	assert.Len(t, bystanderGf.Replacements, 1, "out-of-scope journal entry untouched")
}

func readOSFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := afero.ReadFile(afero.NewOsFs(), path)
	require.NoError(t, err)
	return data
}

func findOpByMovie(t *testing.T, ctx context.Context, repo *database.BatchFileOperationRepository, batchID string) models.BatchFileOperation {
	t.Helper()
	ops, err := repo.FindByBatchJobID(ctx, batchID)
	require.NoError(t, err)
	require.Len(t, ops, 1)
	return ops[0]
}

// POSTER-WRITE-HARDENING wave-8 (codex P2 follow-up on wave-7's bounded
// sweep): the 30s budget is enforced OUTSIDE the sweep call — a sweep stuck
// INSIDE afero.ReadDir (dead network filesystem) never observes its context,
// so the caller must stop waiting at the deadline, log the overrun, and
// proceed with the revert.

// TestRunPreRevertSweepW8_StuckSweepReleasesCallerAtBudget: the sweep stub
// deliberately never reads its context (a wedged ReadDir stand-in). The
// caller returns at the (shortened, restored-in-cleanup) budget, logs the
// overrun through the logger seam, and the abandoned goroutine unblocks
// cleanly once the "filesystem" finally answers.
func TestRunPreRevertSweepW8_StuckSweepReleasesCallerAtBudget(t *testing.T) {
	_ = swapSweepSeams(t) // restores the production seams in cleanup

	oldTimeout := preRevertSweepTimeout
	preRevertSweepTimeout = 50 * time.Millisecond
	t.Cleanup(func() { preRevertSweepTimeout = oldTimeout })

	unblock := make(chan struct{})
	unblocked := make(chan struct{})
	preRevertFindOps = func(context.Context, database.BatchFileOperationRepositoryInterface, string) ([]models.BatchFileOperation, error) {
		return []models.BatchFileOperation{{BatchJobID: "job-w8-stuck", OriginalPath: "/src/s.mkv"}}, nil
	}
	preRevertScopedSweep = func(ctx context.Context, _ afero.Fs, _ database.BatchFileOperationRepositoryInterface, _ []string) {
		<-unblock // wedged afero.ReadDir stand-in: deliberately never observes ctx
		close(unblocked)
	}
	preRevertFullSweep = func(context.Context, afero.Fs, database.BatchFileOperationRepositoryInterface) {
		t.Error("full sweep must not run when op resolution succeeds")
	}

	var logBuf bytes.Buffer
	restoreLog := logging.SetOutput(&logBuf)
	defer restoreLog()

	start := time.Now()
	runPreRevertReplacementSweep(context.Background(), nil, "job-w8-stuck")
	elapsed := time.Since(start)

	require.GreaterOrEqual(t, elapsed, 50*time.Millisecond,
		"the caller waits out the (shortened) budget before giving up on the sweep")
	require.Less(t, elapsed, 250*time.Millisecond,
		"the caller stops waiting at the deadline (budget + ~200ms) instead of parking on the wedged sweep")

	logText := logBuf.String()
	require.Contains(t, logText, "sweep exceeded 50ms budget", "the deadline overrun is logged via the logger seam")
	require.Contains(t, logText, "continuing with revert")
	require.Contains(t, logText, "job-w8-stuck")

	// The abandoned goroutine is parked on the wedged sweep (the accepted leak
	// tradeoff) — unstick the "filesystem" and prove it drains cleanly rather
	// than deadlocking on the (buffered) done channel.
	close(unblock)
	select {
	case <-unblocked:
	case <-time.After(2 * time.Second):
		t.Fatal("the abandoned sweep goroutine must unblock once the filesystem answers")
	}
}

// TestRunPreRevertSweepW8_HungFullSweepFallbackAlsoReleases: the deadline is
// enforced identically when op resolution failed and the all-roots fallback
// sweep is the one that wedges.
func TestRunPreRevertSweepW8_HungFullSweepFallbackAlsoReleases(t *testing.T) {
	_ = swapSweepSeams(t)

	oldTimeout := preRevertSweepTimeout
	preRevertSweepTimeout = 50 * time.Millisecond
	t.Cleanup(func() { preRevertSweepTimeout = oldTimeout })

	unblock := make(chan struct{})
	unblocked := make(chan struct{})
	sentinel := context.DeadlineExceeded // any resolution error routes to the full sweep
	preRevertFindOps = func(context.Context, database.BatchFileOperationRepositoryInterface, string) ([]models.BatchFileOperation, error) {
		return nil, sentinel
	}
	preRevertScopedSweep = func(context.Context, afero.Fs, database.BatchFileOperationRepositoryInterface, []string) {
		t.Error("scoped sweep must not run without a resolved op set")
	}
	preRevertFullSweep = func(ctx context.Context, _ afero.Fs, _ database.BatchFileOperationRepositoryInterface) {
		<-unblock
		close(unblocked)
	}

	var logBuf bytes.Buffer
	restoreLog := logging.SetOutput(&logBuf)
	defer restoreLog()

	start := time.Now()
	runPreRevertReplacementSweep(context.Background(), nil, "job-w8-stuck-full")
	elapsed := time.Since(start)

	require.Less(t, elapsed, 250*time.Millisecond, "the fallback sweep is deadline-bounded the same way")
	require.Contains(t, logBuf.String(), "sweep exceeded 50ms budget")

	close(unblock)
	select {
	case <-unblocked:
	case <-time.After(2 * time.Second):
		t.Fatal("the abandoned fallback sweep goroutine must unblock once the filesystem answers")
	}
}
