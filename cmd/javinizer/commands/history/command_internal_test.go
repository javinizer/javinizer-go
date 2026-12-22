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

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/internal/cliutil"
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

func setupMissTestDB(t *testing.T) (string, *database.DB) {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "data", "test.db")
	require.NoError(t, os.MkdirAll(filepath.Dir(dbPath), 0o755))
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = dbPath
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, config.Save(cfg, path))
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: dbPath, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	t.Cleanup(func() { _ = db.Close() })
	return path, db
}

func setupQueryBoundaryHistory(t *testing.T) (string, *database.DB) {
	t.Helper()
	path, db := setupMissTestDB(t)
	cfg, err := config.Load(path)
	require.NoError(t, err)
	t.Setenv("JAVINIZER_DB", cfg.Database.DSN)
	return path, db
}

func execHistory(t *testing.T, configPath string, args ...string) (string, error) {
	t.Helper()
	root := &cobra.Command{Use: "root"}
	root.PersistentFlags().String("config", configPath, "config file")
	root.AddCommand(NewCommand())
	root.SetArgs(append([]string{"history"}, args...))
	var err error
	out, _ := testutil.CaptureOutput(t, func() { err = root.Execute() })
	return out, err
}

func createOrganizedJob(t *testing.T, db *database.DB, batchID string) {
	t.Helper()
	require.NoError(t, database.NewJobRepository(db).Create(context.Background(), &models.Job{ID: batchID, Status: models.JobStatusOrganized, TotalFiles: 1, StartedAt: time.Now().UTC()}))
}

func mustHistoryRec(t *testing.T, db *database.DB, rec *models.History) *models.History {
	t.Helper()
	require.NoError(t, database.NewHistoryRepository(db).Create(context.Background(), rec))
	return rec
}

func TestCanceledHistoryCommandsPreserveRecords(t *testing.T) {
	path, db := setupQueryBoundaryHistory(t)
	rec := mustHistoryRec(t, db, &models.History{MovieID: "TEST-001", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess, CreatedAt: time.Now().Add(-365 * 24 * time.Hour)})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name, want string
		run        func(*cobra.Command, []string, string) error
		args       []string
	}{
		{"list", "failed to retrieve history: find history: context canceled", runHistoryList, nil},
		{"stats", "failed to retrieve stats: stats history: context canceled", runHistoryStats, nil},
		{"movie", "failed to retrieve history: find history: context canceled", runHistoryMovie, []string{"TEST-001"}},
		{"clean", "failed to count records: count historys: context canceled", runHistoryClean, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := &cobra.Command{}
			cmd.SetContext(ctx)
			cmd.Flags().Int("days", 30, "")
			err := tc.run(cmd, tc.args, path)
			require.ErrorIs(t, err, context.Canceled)
			require.EqualError(t, err, tc.want)
			got, err := database.NewHistoryRepository(db).FindByID(context.Background(), rec.ID)
			require.NoError(t, err)
			require.Equal(t, rec.MovieID, got.MovieID)
			require.Equal(t, rec.Status, got.Status)
		})
	}
}

func TestHistoryCleanupDatabaseRejectionAndNilContext(t *testing.T) {
	t.Run("db_rejection", func(t *testing.T) {
		path, db := setupQueryBoundaryHistory(t)
		rec := mustHistoryRec(t, db, &models.History{MovieID: "protected", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess, CreatedAt: time.Now().Add(-365 * 24 * time.Hour)})
		require.NoError(t, db.Exec(`CREATE TRIGGER retain_history BEFORE DELETE ON history WHEN OLD.movie_id = 'protected' BEGIN SELECT RAISE(ABORT, 'retention policy'); END`).Error)
		cmd := &cobra.Command{}
		cmd.Flags().Int("days", 30, "")
		require.EqualError(t, runHistoryClean(cmd, nil, path), "failed to clean up history: delete history older than date: retention policy")
		repo := database.NewHistoryRepository(db)
		got, err := repo.FindByID(context.Background(), rec.ID)
		require.NoError(t, err)
		require.Equal(t, rec.MovieID, got.MovieID)
		count, err := repo.Count(context.Background())
		require.NoError(t, err)
		require.EqualValues(t, 1, count)
	})
	t.Run("nil_context", func(t *testing.T) {
		path, db := setupQueryBoundaryHistory(t)
		require.NoError(t, runHistoryList(&cobra.Command{}, nil, path))
		require.EqualError(t, runHistoryRevert(&cobra.Command{}, []string{"missing"}, path), "batch job not found: missing")
		count, err := database.NewHistoryRepository(db).Count(context.Background())
		require.NoError(t, err)
		require.Zero(t, count)
	})
}

func TestHistoryMovieAndListDisplayCases(t *testing.T) {
	longPath, now := strings.Repeat("/segment", 16), time.Now().UTC()
	for _, tc := range []struct {
		name, want string
		rec        *models.History
		args       []string
	}{
		{"movie_reverted", "↩️", &models.History{MovieID: "REVMOV-001", Operation: models.HistoryOpOrganize, Status: models.HistoryStatusReverted, CreatedAt: now}, []string{"movie", "REVMOV-001"}},
		{"movie_missing", "No history found for movie: NONEXISTENT-001", nil, []string{"movie", "NONEXISTENT-001"}},
		{"movie_metadata", "Metadata:", &models.History{MovieID: "META2-001", Operation: models.HistoryOpOrganize, Status: models.HistoryStatusSuccess, Metadata: `{"scraper":"r18dev"}`, CreatedAt: now}, []string{"movie", "META2-001"}},
		{"list_error_msg", "Error: network timeout", &models.History{MovieID: "ERR-001", Operation: models.HistoryOpScrape, Status: models.HistoryStatusFailed, ErrorMessage: "network timeout", CreatedAt: now}, []string{"list"}},
		{"list_long_path", "...", &models.History{MovieID: "LONG-001", Operation: models.HistoryOpOrganize, NewPath: longPath, Status: models.HistoryStatusSuccess, CreatedAt: now}, []string{"list"}},
		{"list_reverted", "↩️", &models.History{MovieID: "REV-001", Operation: models.HistoryOpOrganize, Status: models.HistoryStatusReverted, CreatedAt: now}, []string{"list"}},
		{"clean_zero_days", "Cleaned up", &models.History{MovieID: "DEL-001", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess, CreatedAt: now.Add(-time.Hour)}, []string{"clean", "-d", "0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, db := setupMissTestDB(t)
			if tc.rec != nil {
				mustHistoryRec(t, db, tc.rec)
			}
			out, err := execHistory(t, path, tc.args...)
			require.NoError(t, err)
			assert.Contains(t, out, tc.want)
		})
	}
	assert.InDelta(t, 25.0, cliutil.Percentage(25, 100), 0.01)
}

func TestRunHistoryListBatch_Cases(t *testing.T) {
	now, longPath := time.Now().UTC(), strings.Repeat("/segment", 16)
	org, rev := now.Add(5*time.Minute), now.Add(10*time.Minute)
	for _, tc := range []struct {
		name, id string
		job      *models.Job
		op       *models.BatchFileOperation
		want     []string
		wantErr  bool
	}{
		{"failed", "failed-batch", &models.Job{ID: "failed-batch", Status: models.JobStatusFailed, StartedAt: now}, nil, []string{"❌"}, false},
		{"pending", "pending-batch", &models.Job{ID: "pending-batch", Status: models.JobStatusPending, StartedAt: now}, nil, []string{"⏳"}, false},
		{"organized_reverted", "org-rev-batch", &models.Job{ID: "org-rev-batch", Status: models.JobStatusReverted, TotalFiles: 1, StartedAt: now, OrganizedAt: &org, RevertedAt: &rev}, &models.BatchFileOperation{BatchJobID: "org-rev-batch", MovieID: "REV-001", OriginalPath: "/old/rev.mp4", NewPath: "/new/rev.mp4", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusReverted}, []string{"Organized:", "Reverted:", "1 reverted"}, false},
		{"long_paths", "longpath-batch", &models.Job{ID: "longpath-batch", Status: models.JobStatusOrganized, TotalFiles: 1, StartedAt: now}, &models.BatchFileOperation{BatchJobID: "longpath-batch", MovieID: "LONG-001", OriginalPath: longPath, NewPath: longPath + "/new", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied}, []string{"..."}, false},
		{"not_found", "nonexistent-batch", nil, nil, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, db := setupMissTestDB(t)
			if tc.job != nil {
				require.NoError(t, database.NewJobRepository(db).Create(context.Background(), tc.job))
			}
			if tc.op != nil {
				require.NoError(t, database.NewBatchFileOperationRepository(db).Create(context.Background(), tc.op))
			}
			out, err := execHistory(t, path, "list", "--batch", tc.id)
			if tc.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			for _, w := range tc.want {
				assert.Contains(t, out, w)
			}
		})
	}
}

func TestHistoryCorruptLedgerErrors(t *testing.T) {
	t.Run("unreadable_ops", func(t *testing.T) {
		path, db := setupQueryBoundaryHistory(t)
		const id = "corrupt-operation"
		createOrganizedJob(t, db, id)
		op := &models.BatchFileOperation{BatchJobID: id, MovieID: "TEST-001", OriginalPath: "/original", NewPath: "/organized", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied}
		require.NoError(t, database.NewBatchFileOperationRepository(db).Create(t.Context(), op))
		require.NoError(t, db.Exec("UPDATE batch_file_operations SET in_place_renamed = ? WHERE id = ?", "not-a-boolean", op.ID).Error)
		for _, tc := range []struct {
			name, prefix string
			run          func(*cobra.Command) error
		}{
			{"list", "failed to load operations:", func(c *cobra.Command) error { return runHistoryListBatch(c, id, path) }},
			{"revert", "failed to revert batch:", func(c *cobra.Command) error { return runHistoryRevert(c, []string{id}, path) }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c := &cobra.Command{}
				c.SetContext(t.Context())
				err := tc.run(c)
				require.ErrorContains(t, err, tc.prefix)
				require.ErrorContains(t, err, "not-a-boolean")
				job, err := database.NewJobRepository(db).FindByID(t.Context(), id)
				require.NoError(t, err)
				require.Equal(t, models.JobStatusOrganized, job.Status)
				require.Nil(t, job.RevertedAt)
				var status string
				require.NoError(t, db.Raw("SELECT revert_status FROM batch_file_operations WHERE id = ?", op.ID).Scan(&status).Error)
				require.Equal(t, string(models.RevertStatusApplied), status)
			})
		}
	})
	t.Run("missing_revert_status_col", func(t *testing.T) {
		path, db := setupQueryBoundaryHistory(t)
		const id = "incomplete-ledger"
		createOrganizedJob(t, db, id)
		require.NoError(t, db.Exec("DROP INDEX idx_bfo_batch_job_revert_status").Error)
		require.NoError(t, db.Exec("ALTER TABLE batch_file_operations DROP COLUMN revert_status").Error)
		c := &cobra.Command{}
		c.SetContext(t.Context())
		err := runHistoryListBatch(c, id, path)
		require.ErrorContains(t, err, "failed to count reverted operations:")
		require.ErrorContains(t, err, "no such column: revert_status")
		c.Flags().String("scrape-ids", "TEST-001", "")
		var revErr error
		out, _ := testutil.CaptureOutput(t, func() { revErr = runHistoryRevert(c, []string{id}, path) })
		require.Error(t, revErr)
		require.Contains(t, out, "Failed to verify revert completion:")
		require.Contains(t, out, "no such column: revert_status")
		job, err := database.NewJobRepository(db).FindByID(t.Context(), id)
		require.NoError(t, err)
		require.True(t, job.Status == models.JobStatusOrganized && job.RevertedAt == nil)
	})
}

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
	orig := gormlogger.Default
	gormlogger.Default = queryBoundaryLogger{Interface: orig, after: func(qCtx context.Context, sql string, _ int64, err error) {
		if qCtx == ctx && err == nil && match(sql) {
			hits.Add(1)
			cancel()
		}
	}}
	t.Cleanup(func() { gormlogger.Default = orig })
	return &hits
}

func TestHistoryQueryBoundaryCancellation(t *testing.T) {
	t.Run("cleanup", func(t *testing.T) {
		path, db := setupQueryBoundaryHistory(t)
		mustHistoryRec(t, db, &models.History{MovieID: "OLD-001", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess, CreatedAt: time.Now().Add(-365 * 24 * time.Hour)})
		recent := mustHistoryRec(t, db, &models.History{MovieID: "RECENT-001", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess, CreatedAt: time.Now()})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		hits := cancelAfterHistoryQuery(t, ctx, cancel, func(sql string) bool { return strings.HasPrefix(sql, "DELETE FROM `history`") })
		cmd := &cobra.Command{}
		cmd.SetContext(ctx)
		cmd.Flags().Int("days", 30, "")
		var runErr error
		out, _ := testutil.CaptureOutput(t, func() { runErr = runHistoryClean(cmd, nil, path) })
		require.EqualValues(t, 1, hits.Load())
		require.ErrorIs(t, runErr, context.Canceled)
		require.ErrorContains(t, runErr, "failed to count records")
		for _, bad := range []string{"Cleaned up", "Remaining:", "No records older"} {
			require.NotContains(t, out, bad)
		}
		records, err := database.NewHistoryRepository(db).List(context.Background(), 10, 0)
		require.NoError(t, err)
		require.Len(t, records, 1)
		require.Equal(t, recent.ID, records[0].ID)
	})
	for _, selective := range []bool{false, true} {
		name, status := "list_pending_count", string(models.RevertStatusReverted)
		if selective {
			name, status = "revert_failed_count", string(models.RevertStatusApplied)
		}
		t.Run(name, func(t *testing.T) {
			path, db := setupQueryBoundaryHistory(t)
			jobRepo, opRepo, batchID := database.NewJobRepository(db), database.NewBatchFileOperationRepository(db), "query-boundary-"+name
			createOrganizedJob(t, db, batchID)
			dir := t.TempDir()
			op := &models.BatchFileOperation{BatchJobID: batchID, MovieID: "MOV-001", OriginalPath: filepath.Join(dir, "source.mp4"), NewPath: filepath.Join(dir, "installed.mp4"), OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusReverted, GeneratedFiles: "[]"}
			require.NoError(t, opRepo.Create(context.Background(), op))
			beforeJob, err := jobRepo.FindByID(context.Background(), batchID)
			require.NoError(t, err)
			beforeOps, err := opRepo.FindByBatchJobID(context.Background(), batchID)
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			hits := cancelAfterHistoryQuery(t, ctx, cancel, func(sql string) bool {
				return strings.HasPrefix(sql, "SELECT count(*) FROM `batch_file_operations`") && strings.Contains(sql, `batch_job_id = "`+batchID+`"`) && strings.Contains(sql, `revert_status = "`+status+`"`)
			})
			cmd := &cobra.Command{}
			cmd.SetContext(ctx)
			cmd.Flags().String("scrape-ids", op.MovieID, "")
			var runErr error
			out, _ := testutil.CaptureOutput(t, func() {
				if selective {
					runErr = runHistoryRevert(cmd, []string{batchID}, path)
				} else {
					runErr = runHistoryListBatch(cmd, batchID, path)
				}
			})
			require.EqualValues(t, 1, hits.Load())
			if selective {
				require.NoError(t, runErr)
				require.Contains(t, out, "Failed to verify revert completion:")
				require.Contains(t, out, "with status failed: context canceled")
			} else {
				require.ErrorIs(t, runErr, context.Canceled)
				require.ErrorContains(t, runErr, "failed to count pending operations")
				require.NotContains(t, out, "=== Batch Job:")
			}
			afterJob, err := jobRepo.FindByID(context.Background(), batchID)
			require.NoError(t, err)
			afterOps, err := opRepo.FindByBatchJobID(context.Background(), batchID)
			require.NoError(t, err)
			require.Equal(t, beforeJob, afterJob)
			require.Equal(t, beforeOps, afterOps)
		})
	}
}

func TestRunHistoryRevert_EdgeCases(t *testing.T) {
	t.Run("job_not_organized", func(t *testing.T) {
		path, db := setupMissTestDB(t)
		require.NoError(t, database.NewJobRepository(db).Create(context.Background(), &models.Job{ID: "pending-batch", Status: models.JobStatusPending, TotalFiles: 1, StartedAt: time.Now().UTC()}))
		_, err := execHistory(t, path, "revert", "pending-batch")
		assert.ErrorContains(t, err, "not in organized status")
	})
	t.Run("already_reverted", func(t *testing.T) {
		path, db := setupMissTestDB(t)
		createOrganizedJob(t, db, "already-reverted-batch")
		require.NoError(t, database.NewBatchFileOperationRepository(db).Create(context.Background(), &models.BatchFileOperation{BatchJobID: "already-reverted-batch", MovieID: "REV-001", OriginalPath: "/old/rev.mp4", NewPath: "/new/rev.mp4", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusReverted}))
		out, err := execHistory(t, path, "revert", "already-reverted-batch")
		require.NoError(t, err)
		assert.Contains(t, out, "already reverted")
	})
	t.Run("scrape_ids_whitespace", func(t *testing.T) {
		path, db := setupMissTestDB(t)
		createOrganizedJob(t, db, "scrape-emptyids-batch")
		out, err := execHistory(t, path, "revert", "scrape-emptyids-batch", "--scrape-ids", " , , ")
		require.NoError(t, err)
		assert.Contains(t, out, "No operations found")
	})
	t.Run("mixed_fs_outcomes", func(t *testing.T) {
		path, db := setupQueryBoundaryHistory(t)
		ctx, jobRepo, repo := context.Background(), database.NewJobRepository(db), database.NewBatchFileOperationRepository(db)
		const id = "mixed-filesystem-outcomes"
		createOrganizedJob(t, db, id)
		dir := t.TempDir()
		blockedParent, library := filepath.Join(dir, "blocked-parent"), filepath.Join(dir, "library")
		require.NoError(t, os.WriteFile(blockedParent, []byte("preserved parent"), 0o600))
		require.NoError(t, os.Mkdir(library, 0o700))
		installed := filepath.Join(library, "installed.mp4")
		require.NoError(t, os.WriteFile(installed, []byte("preserved video"), 0o600))
		failed := &models.BatchFileOperation{BatchJobID: id, MovieID: "FAILED-001", OriginalPath: filepath.Join(blockedParent, "source.mp4"), NewPath: installed, OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied}
		skipped := &models.BatchFileOperation{BatchJobID: id, MovieID: "SKIPPED-001", OriginalPath: filepath.Join(dir, "source.mp4"), NewPath: filepath.Join(library, "missing.mp4"), OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied}
		require.NoError(t, repo.Create(ctx, failed))
		require.NoError(t, repo.Create(ctx, skipped))
		mkdirErr := os.MkdirAll(blockedParent, config.DirPerm)
		require.Error(t, mkdirErr)
		var cmdErr error
		out, _ := testutil.CaptureOutput(t, func() { cmdErr = runHistoryRevert(&cobra.Command{}, []string{id}, path) })
		require.NoError(t, cmdErr)
		require.Contains(t, out, "Reverted batch "+id+": 0 succeeded, 1 skipped, 1 failed")
		require.Contains(t, out, fmt.Sprintf("Movie FAILED-001: failed to recreate original directory: %v", mkdirErr))
		require.Contains(t, out, "Movie SKIPPED-001: skipped (anchor_missing)")
		pf, err := repo.FindByID(ctx, failed.ID)
		require.NoError(t, err)
		ps, err := repo.FindByID(ctx, skipped.ID)
		require.NoError(t, err)
		require.Equal(t, models.RevertStatusFailed, pf.RevertStatus)
		require.Equal(t, models.RevertStatusApplied, ps.RevertStatus)
		job, err := jobRepo.FindByID(ctx, id)
		require.NoError(t, err)
		require.True(t, job.Status == models.JobStatusOrganized && job.RevertedAt == nil)
		for p, w := range map[string]string{blockedParent: "preserved parent", installed: "preserved video"} {
			got, err := os.ReadFile(p)
			require.NoError(t, err)
			require.Equal(t, w, string(got))
		}
		require.NoFileExists(t, skipped.OriginalPath)
	})
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"status_persist_batch", []string{"p6-cli-status-batch"}},
		{"status_persist_scrape", []string{"p6-cli-status-scrape", "--scrape-ids", "MOV-001"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, db := setupMissTestDB(t)
			createOrganizedJob(t, db, tc.args[0])
			tmpDir := t.TempDir()
			oldDir, newDir := filepath.Join(tmpDir, "old"), filepath.Join(tmpDir, "new")
			require.NoError(t, os.MkdirAll(oldDir, 0o755))
			require.NoError(t, os.MkdirAll(newDir, 0o755))
			newPath := filepath.Join(newDir, "MOV-001.mp4")
			require.NoError(t, os.WriteFile(newPath, []byte("revert-me"), 0o644))
			require.NoError(t, database.NewBatchFileOperationRepository(db).Create(context.Background(), &models.BatchFileOperation{BatchJobID: tc.args[0], MovieID: "MOV-001", OriginalPath: filepath.Join(oldDir, "MOV-001.mp4"), NewPath: newPath, OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied}))
			require.NoError(t, db.DB.Exec(`CREATE TRIGGER p6_block_job_status BEFORE UPDATE OF status ON jobs BEGIN SELECT RAISE(ABORT, 'status update wedged'); END;`).Error)
			out, err := execHistory(t, path, append([]string{"revert"}, tc.args...)...)
			require.NoError(t, err)
			require.Contains(t, out, "Failed to update job status")
		})
	}
}

func TestRunHistoryRevertW24_WedgedInnerSweepReleasesCommand(t *testing.T) {
	path, db := setupMissTestDB(t)
	const id = "w24-wedged-batch"
	createOrganizedJob(t, db, id)
	tmpDir := t.TempDir()
	dest := filepath.Join(tmpDir, "lib", "W24-001", "poster.jpg")
	raw, err := json.Marshal(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{Destination: dest, Backup: dest + ".dlbak.0123456789abcdef", DestSeq: 1}}})
	require.NoError(t, err)
	require.NoError(t, database.NewBatchFileOperationRepository(db).Create(context.Background(), &models.BatchFileOperation{BatchJobID: id, MovieID: "W24-001", OriginalPath: filepath.Join(tmpDir, "old", "W24-001.mp4"), NewPath: filepath.Join(tmpDir, "lib", "W24-001", "W24-001.mp4"), OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, GeneratedFiles: string(raw)}))
	entered, unblock, unblocked := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var eOnce, uOnce sync.Once
	defer historypkg.SwapReverterSweepForTest(func(context.Context, *historypkg.ReplacementSweeper, []string) (int, error) {
		defer uOnce.Do(func() { close(unblocked) })
		eOnce.Do(func() { close(entered) })
		<-unblock
		return 0, nil
	}, 100*time.Millisecond)()
	start := time.Now()
	out, err := execHistory(t, path, "revert", id)
	require.NoError(t, err)
	elapsed := time.Since(start)
	require.True(t, elapsed >= 100*time.Millisecond && elapsed < 5*time.Second)
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("inner sweep did not engage")
	}
	assert.Contains(t, out, "Reverted batch")
	close(unblock)
	select {
	case <-unblocked:
	case <-time.After(2 * time.Second):
		t.Fatal("abandoned sweep did not drain")
	}
}

type capturedSweep struct {
	mu        sync.Mutex
	scoped    bool
	roots     []string
	sawCtxErr error
	deadline  time.Duration
}

func swapSweepSeams(t *testing.T) *capturedSweep {
	t.Helper()
	cap := &capturedSweep{}
	oldS, oldF, oldO := preRevertScopedSweep, preRevertFullSweep, preRevertFindOps
	t.Cleanup(func() { preRevertScopedSweep, preRevertFullSweep, preRevertFindOps = oldS, oldF, oldO })
	return cap
}

func TestRunPreRevertSweep_Contracts(t *testing.T) {
	t.Run("scoped_exact_roots", func(t *testing.T) {
		cap := swapSweepSeams(t)
		preRevertFindOps = func(_ context.Context, _ database.BatchFileOperationRepositoryInterface, id string) ([]models.BatchFileOperation, error) {
			require.Equal(t, "job-scoped", id)
			return []models.BatchFileOperation{{BatchJobID: "job-scoped", MovieID: "SCP-001", OriginalPath: "/src/scp-001.mkv", NewPath: "/dst/scp-001/scp-001.mkv", GeneratedFiles: `{"delete":["/dst/scp-001/scp-001.nfo"],"roots":["/dst/scp-001/nested"],"replacements":[{"destination":"/dst/scp-001/poster.jpg","backup":"/dst/scp-001/poster.jpg.dlbak.0123456789abcdef","dest_seq":1}]}`, RevertStatus: models.RevertStatusApplied}}, nil
		}
		fullCalled := false
		preRevertFullSweep = func(context.Context, afero.Fs, database.BatchFileOperationRepositoryInterface) { fullCalled = true }
		preRevertScopedSweep = func(ctx context.Context, _ afero.Fs, _ database.BatchFileOperationRepositoryInterface, roots []string) {
			cap.mu.Lock()
			defer cap.mu.Unlock()
			cap.scoped, cap.roots = true, roots
			if dl, ok := ctx.Deadline(); ok {
				cap.deadline = time.Until(dl)
			}
		}
		runPreRevertReplacementSweep(context.Background(), nil, "job-scoped")
		require.True(t, cap.scoped && !fullCalled)
		want := []string{filepath.Dir("/dst/scp-001/scp-001.mkv"), "/dst/scp-001/nested", filepath.Dir("/src/scp-001.mkv")}
		sort.Strings(want)
		require.Equal(t, want, cap.roots)
		require.True(t, cap.deadline > 25*time.Second && cap.deadline <= 30*time.Second)
	})
	t.Run("fallback_all_roots", func(t *testing.T) {
		cap := swapSweepSeams(t)
		preRevertFindOps = func(context.Context, database.BatchFileOperationRepositoryInterface, string) ([]models.BatchFileOperation, error) {
			return nil, errors.New("db wedged mid-revert")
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
		require.True(t, fullCalled && !cap.scoped && cap.deadline > 25*time.Second)
	})
	t.Run("deadline_exceeded", func(t *testing.T) {
		cap := swapSweepSeams(t)
		oldT := preRevertSweepTimeout
		preRevertSweepTimeout = 30 * time.Millisecond
		t.Cleanup(func() { preRevertSweepTimeout = oldT })
		preRevertFindOps = func(context.Context, database.BatchFileOperationRepositoryInterface, string) ([]models.BatchFileOperation, error) {
			return []models.BatchFileOperation{{BatchJobID: "job-hang", OriginalPath: "/src/h.mkv"}}, nil
		}
		preRevertScopedSweep = func(ctx context.Context, _ afero.Fs, _ database.BatchFileOperationRepositoryInterface, _ []string) {
			<-ctx.Done()
			cap.mu.Lock()
			cap.sawCtxErr = ctx.Err()
			cap.mu.Unlock()
		}
		preRevertFullSweep = func(context.Context, afero.Fs, database.BatchFileOperationRepositoryInterface) {
			t.Error("unexpected full sweep")
		}
		start := time.Now()
		runPreRevertReplacementSweep(context.Background(), nil, "job-hang")
		require.Less(t, time.Since(start), 25*time.Second)
		require.Eventually(t, func() bool { cap.mu.Lock(); defer cap.mu.Unlock(); return cap.sawCtxErr != nil }, 2*time.Second, 5*time.Millisecond)
	})
	for _, fb := range []bool{false, true} {
		name, jobID := "stuck_scoped", "job-w8-stuck"
		if fb {
			name, jobID = "stuck_full_fallback", "job-w8-stuck-full"
		}
		t.Run(name, func(t *testing.T) {
			_ = swapSweepSeams(t)
			oldT := preRevertSweepTimeout
			preRevertSweepTimeout = 50 * time.Millisecond
			t.Cleanup(func() { preRevertSweepTimeout = oldT })
			unblock, unblocked := make(chan struct{}), make(chan struct{})
			if fb {
				preRevertFindOps = func(context.Context, database.BatchFileOperationRepositoryInterface, string) ([]models.BatchFileOperation, error) {
					return nil, context.DeadlineExceeded
				}
				preRevertScopedSweep = func(context.Context, afero.Fs, database.BatchFileOperationRepositoryInterface, []string) {
					t.Error("unexpected")
				}
				preRevertFullSweep = func(context.Context, afero.Fs, database.BatchFileOperationRepositoryInterface) {
					<-unblock
					close(unblocked)
				}
			} else {
				preRevertFindOps = func(context.Context, database.BatchFileOperationRepositoryInterface, string) ([]models.BatchFileOperation, error) {
					return []models.BatchFileOperation{{BatchJobID: jobID, OriginalPath: "/src/s.mkv"}}, nil
				}
				preRevertScopedSweep = func(context.Context, afero.Fs, database.BatchFileOperationRepositoryInterface, []string) {
					<-unblock
					close(unblocked)
				}
				preRevertFullSweep = func(context.Context, afero.Fs, database.BatchFileOperationRepositoryInterface) { t.Error("unexpected") }
			}
			var logBuf bytes.Buffer
			defer logging.SetOutput(&logBuf)()
			start := time.Now()
			runPreRevertReplacementSweep(context.Background(), nil, jobID)
			elapsed := time.Since(start)
			require.True(t, (fb || elapsed >= 50*time.Millisecond) && elapsed < 250*time.Millisecond)
			require.Contains(t, logBuf.String(), "sweep exceeded 50ms budget")
			if !fb {
				require.Contains(t, logBuf.String(), "continuing with revert")
				require.Contains(t, logBuf.String(), jobID)
			}
			close(unblock)
			select {
			case <-unblocked:
			case <-time.After(2 * time.Second):
				t.Fatal("abandoned sweep did not unblock")
			}
		})
	}
}

func TestRunHistoryRevert_PreRevertSweepHealsInScopeOnly(t *testing.T) {
	path, db := setupMissTestDB(t)
	ctx, opRepo := context.Background(), database.NewBatchFileOperationRepository(db)
	seed := func(batchID, movieID, hexTag string) (string, string) {
		dir := t.TempDir()
		dest := filepath.Join(dir, "poster.jpg")
		backup := dest + ".dlbak." + hexTag
		require.NoError(t, afero.WriteFile(afero.NewOsFs(), backup, []byte("original-"+movieID), 0o644))
		require.NoError(t, opRepo.Create(ctx, &models.BatchFileOperation{BatchJobID: batchID, MovieID: movieID, OriginalPath: filepath.Join(dir, movieID+".mkv"), NewPath: filepath.Join(dir, movieID+".mkv"), OperationType: models.OperationTypeUpdate, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{Destination: filepath.ToSlash(dest), Backup: filepath.ToSlash(backup), DestSeq: 1}}})}))
		return dest, backup
	}
	createOrganizedJob(t, db, "job-target-sweep")
	createOrganizedJob(t, db, "job-bystander-sweep")
	destTarget, _ := seed("job-target-sweep", "TRG-001", "0123456789abcdef")
	destBystander, backupBystander := seed("job-bystander-sweep", "BYS-001", "fedcba9876543210")
	out, err := execHistory(t, path, "revert", "job-target-sweep")
	require.NoError(t, err)
	assert.Contains(t, out, "Reverted batch")
	data, err := afero.ReadFile(afero.NewOsFs(), destTarget)
	require.NoError(t, err)
	require.Equal(t, "original-TRG-001", string(data))
	tOps, err := opRepo.FindByBatchJobID(ctx, "job-target-sweep")
	require.NoError(t, err)
	tgf, err := models.ParseGeneratedFiles(tOps[0].GeneratedFiles)
	require.NoError(t, err)
	assert.Empty(t, tgf.Replacements)
	exists, err := afero.Exists(afero.NewOsFs(), backupBystander)
	require.NoError(t, err)
	assert.True(t, exists)
	exists, err = afero.Exists(afero.NewOsFs(), destBystander)
	require.NoError(t, err)
	assert.False(t, exists)
	bOps, err := opRepo.FindByBatchJobID(ctx, "job-bystander-sweep")
	require.NoError(t, err)
	bgf, err := models.ParseGeneratedFiles(bOps[0].GeneratedFiles)
	require.NoError(t, err)
	assert.Len(t, bgf.Replacements, 1)
}
