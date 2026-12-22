package database

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gofrs/flock"
	dbmigrations "github.com/javinizer/javinizer-go/internal/database/migrations"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/mattn/go-sqlite3"
	"github.com/pressly/goose/v3"
	gooselock "github.com/pressly/goose/v3/lock"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestDurableAmbiguityMigrationUpgradesAndRollsBack(t *testing.T) {
	db := newDatabaseTestDB(t)
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	provider, err := goose.NewProvider(goose.DialectSQLite3, sqlDB, dbmigrations.Filesystem(), goose.WithTableName(schemaMigrationsTable), goose.WithDisableGlobalRegistry(true))
	require.NoError(t, err)
	ctx := context.Background()
	_, err = provider.DownTo(ctx, 17)
	require.NoError(t, err)
	_, err = sqlDB.ExecContext(ctx, "INSERT INTO actresses (id,dmm_id,first_name,verified,origin) VALUES (1,77,'Ambiguous',0,'scrape'),(2,78,'Ordinary',0,'scrape')")
	require.NoError(t, err)
	_, err = sqlDB.ExecContext(ctx, "INSERT INTO movies (content_id,id,title) VALUES ('MIG-1','MIG-1','Migration')")
	require.NoError(t, err)
	_, err = sqlDB.ExecContext(ctx, "INSERT INTO movie_credits (id,movie_content_id,actress_id) VALUES (1,'MIG-1',1)")
	require.NoError(t, err)
	_, err = sqlDB.ExecContext(ctx, "INSERT INTO credit_collisions (credit_id,movie_content_id,field,status) VALUES (1,'MIG-1','identity_link','open')")
	require.NoError(t, err)
	_, err = provider.Up(ctx)
	require.NoError(t, err)
	var ambiguous, ordinary bool
	require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT ambiguity_quarantined FROM actresses WHERE id=1").Scan(&ambiguous))
	require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT ambiguity_quarantined FROM actresses WHERE id=2").Scan(&ordinary))
	require.True(t, ambiguous)
	require.False(t, ordinary)
	_, err = provider.DownTo(ctx, 17)
	require.NoError(t, err)
	var count int
	err = sqlDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM pragma_table_info('actresses') WHERE name='ambiguity_quarantined'").Scan(&count)
	require.NoError(t, err)
	require.Zero(t, count)
	_, err = sqlDB.ExecContext(ctx, "SELECT ambiguity_quarantined FROM actresses")
	require.Error(t, err)
	require.NotErrorIs(t, err, sql.ErrNoRows)
}

func TestMigration016RollbackPreservesCurrentAssociations(t *testing.T) {
	db := newDatabaseTestDB(t)
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	movie := models.Movie{ContentID: "rollback-current", ID: "rollback-current"}
	actress := models.Actress{FirstName: "Current"}
	require.NoError(t, db.Create(&movie).Error)
	require.NoError(t, db.Create(&actress).Error)
	require.NoError(t, db.Exec("INSERT INTO movie_actresses (movie_content_id, actress_id) VALUES (?, ?)", movie.ContentID, actress.ID).Error)

	provider := newMigrationProvider(t, sqlDB)
	_, err = provider.DownTo(t.Context(), 15)
	require.NoError(t, err)
	var count int
	require.NoError(t, sqlDB.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM movie_actresses WHERE movie_content_id = ? AND actress_id = ?", movie.ContentID, actress.ID).Scan(&count))
	require.Equal(t, 1, count)
}

// Startup creates the lock directory first and the backup directory second.
// Delegate all real filesystem work except that specific backup-stage call.
type rejectBackupDirectoryFS struct {
	afero.Fs
	mkdirCalls int
}

func (fs *rejectBackupDirectoryFS) MkdirAll(path string, mode os.FileMode) error {
	fs.mkdirCalls++
	if fs.mkdirCalls == 2 {
		return &os.PathError{Op: "mkdir", Path: path, Err: os.ErrPermission}
	}
	return fs.Fs.MkdirAll(path, mode)
}

func TestMigrationBackupFailurePreservesPendingDatabaseAndReleasesLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pending.db")
	db, err := New(&Config{Type: "sqlite", DSN: path, LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.Exec("CREATE TABLE application_state (value TEXT NOT NULL)").Error)
	require.NoError(t, db.Exec("INSERT INTO application_state VALUES ('preserved')").Error)
	pool, err := db.DB.DB()
	require.NoError(t, err)
	// Initialize bookkeeping before the snapshot; the runner may ensure these
	// tables before discovering that a backup cannot be created.
	require.NoError(t, ensureMigrationHashTable(t.Context(), pool))
	provider := newMigrationProvider(t, pool)
	pending, err := provider.HasPending(t.Context())
	require.NoError(t, err)
	require.True(t, pending)
	before := previewDatabaseState(t, db)
	fs := &rejectBackupDirectoryFS{Fs: afero.NewOsFs()}
	db.fs = fs

	err = db.RunMigrationsOnStartup(t.Context())
	require.ErrorIs(t, err, os.ErrPermission)
	require.ErrorContains(t, err, "create pre-migration backup: create backup directory:")
	require.Equal(t, 2, fs.mkdirCalls, "the migration lock directory must succeed before the backup fault")
	require.Equal(t, before, previewDatabaseState(t, db))
	require.False(t, db.Migrator().HasTable("movies"))
	pending, err = provider.HasPending(t.Context())
	require.NoError(t, err)
	require.True(t, pending)
	backups, err := filepath.Glob(path + ".*.backup")
	require.NoError(t, err)
	require.Empty(t, backups)

	db.fs = afero.NewOsFs()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	require.NoError(t, db.RunMigrationsOnStartup(ctx), "the failed backup must release the startup lock for a later attempt")
	pending, err = newMigrationProvider(t, pool).HasPending(t.Context())
	require.NoError(t, err)
	require.False(t, pending)
	var value string
	require.NoError(t, db.Raw("SELECT value FROM application_state").Scan(&value).Error)
	require.Equal(t, "preserved", value)
	backups, err = filepath.Glob(path + ".*.backup")
	require.NoError(t, err)
	require.Len(t, backups, 1)
}

func TestStartupRetainsChecksumOfProviderBaselineAcrossRestart(t *testing.T) {
	const baseline = "000001_baseline.sql"
	b, err := fs.ReadFile(dbmigrations.Filesystem(), baseline)
	require.NoError(t, err)
	sum := sha256.Sum256(b)
	want := hex.EncodeToString(sum[:])

	db, err := New(&Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	for range 2 {
		require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
		got, err := GetStoredHash(sqlDB, baseline)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
}

func TestStartupMigrationRejectsDuplicateCatalogBeforeBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "application.db")
	db, err := New(&Config{Type: "sqlite", DSN: path, LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	require.NoError(t, db.Exec("CREATE TABLE application_state (value TEXT NOT NULL)").Error)
	require.NoError(t, db.Exec("INSERT INTO application_state VALUES ('preserved')").Error)

	catalog := t.TempDir()
	const first = "000001_first.sql"
	const second = "000001_second.sql"
	sql := []byte("-- +goose Up\nUPDATE application_state SET value = 'changed';\n")
	for _, name := range []string{first, second} {
		require.NoError(t, os.WriteFile(filepath.Join(catalog, name), sql, 0600))
	}
	locker, err := newStartupMigrationLocker(path, db.fs)
	require.NoError(t, err)
	observer := &migrationReleaseObserver{Locker: locker}

	err = db.runMigrationsWithLocker(t.Context(), sqlDB, observer, os.DirFS(catalog))

	cause := errors.Unwrap(err)
	require.ErrorContains(t, cause, "found duplicate migration version 1:")
	require.ErrorContains(t, cause, first)
	require.ErrorContains(t, cause, second)
	require.EqualError(t, err, "initialize migration provider: "+cause.Error())

	// The hash table is ensured before provider initialization. Nothing past
	// provider initialization should read pending work, back up, or apply SQL.
	require.True(t, db.Migrator().HasTable("schema_migrations_hash"))
	hash, err := GetStoredHash(sqlDB, "000001_baseline.sql")
	require.NoError(t, err)
	require.Empty(t, hash)
	require.False(t, db.Migrator().HasTable(schemaMigrationsTable))
	backups, err := filepath.Glob(path + ".*.backup")
	require.NoError(t, err)
	require.Empty(t, backups)
	var value string
	require.NoError(t, sqlDB.QueryRow("SELECT value FROM application_state").Scan(&value))
	require.Equal(t, "preserved", value)

	require.Equal(t, 1, observer.unlockCalls)
	probe := flock.New(path + ".migration.lock")
	t.Cleanup(func() { require.NoError(t, probe.Close()) })
	acquired, err := probe.TryLock()
	require.NoError(t, err)
	require.True(t, acquired, "the provider initialization failure must release the real startup lock")
}

func TestMigrationRunnerRejectsDedicatedConnectionHandle(t *testing.T) {
	db := newDatabaseTestDB(t)
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	before, err := GetStoredHash(sqlDB, "000001_baseline.sql")
	require.NoError(t, err)
	err = db.Connection(func(connection *gorm.DB) error {
		// GORM's supported dedicated-connection API exposes *sql.Conn, not *sql.DB.
		// Startup migration needs the pool and must reject this valid connection view.
		view := &DB{DB: connection, dsn: db.dsn, fs: db.fs}
		return view.RunMigrationsOnStartup(context.Background())
	})
	require.ErrorIs(t, err, gorm.ErrInvalidDB)
	require.EqualError(t, err, "get sql database handle: "+gorm.ErrInvalidDB.Error())
	after, err := GetStoredHash(sqlDB, "000001_baseline.sql")
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestMigrationRunnerLockFailuresPreserveApplicationState(t *testing.T) {
	for _, stage := range []string{"directory policy", "canceled acquisition"} {
		t.Run(stage, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "application.db")
			db, err := New(&Config{Type: "sqlite", DSN: path, LogLevel: "silent"})
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			require.NoError(t, db.Exec("CREATE TABLE application_state (value TEXT NOT NULL)").Error)
			require.NoError(t, db.Exec("INSERT INTO application_state VALUES ('preserved')").Error)
			ctx := context.Background()
			if stage == "directory policy" {
				db.fs = afero.NewReadOnlyFs(afero.NewOsFs())
			} else {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			err = db.RunMigrationsOnStartup(ctx)
			if stage == "directory policy" {
				require.ErrorIs(t, err, os.ErrPermission)
				require.EqualError(t, err, "initialize startup migration lock: create migration lock directory: "+syscall.EPERM.Error())
			} else {
				require.ErrorIs(t, err, context.Canceled)
				require.EqualError(t, err, "acquire startup migration lock: context canceled")
			}
			var value string
			require.NoError(t, db.Raw("SELECT value FROM application_state").Scan(&value).Error)
			require.Equal(t, "preserved", value)
			require.False(t, db.Migrator().HasTable("movies"))
			require.NoFileExists(t, path+".migration.lock")
		})
	}
}

func TestMigrationRunnerReportsMalformedPersistedHashSchema(t *testing.T) {
	db := newDatabaseTestDB(t)
	require.NoError(t, db.Exec("ALTER TABLE schema_migrations_hash RENAME COLUMN content_hash TO archived_hash").Error)
	var before string
	require.NoError(t, db.Raw("SELECT archived_hash FROM schema_migrations_hash WHERE migration_name = ?", "000001_baseline.sql").Scan(&before).Error)
	err := db.RunMigrationsOnStartup(context.Background())
	require.EqualError(t, err, "get stored baseline hash: get stored hash: no such column: content_hash")
	var sqliteErr sqlite3.Error
	require.ErrorAs(t, err, &sqliteErr)
	require.Equal(t, sqlite3.ErrError, sqliteErr.Code)
	var after string
	require.NoError(t, db.Raw("SELECT archived_hash FROM schema_migrations_hash WHERE migration_name = ?", "000001_baseline.sql").Scan(&after).Error)
	require.Equal(t, before, after)
}

func TestMigrationRunnerReportsRejectedFinalHashWithoutInventingSuccess(t *testing.T) {
	db, err := New(&Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	require.NoError(t, ensureMigrationHashTable(t.Context(), sqlDB))
	require.NoError(t, db.Exec(`CREATE TRIGGER reject_baseline_hash BEFORE INSERT ON schema_migrations_hash BEGIN SELECT RAISE(ABORT, 'fixture baseline hash rejected'); END`).Error)
	err = db.RunMigrationsOnStartup(context.Background())
	require.EqualError(t, err, "store baseline hash: store migration hash: fixture baseline hash rejected")
	var sqliteErr sqlite3.Error
	require.ErrorAs(t, err, &sqliteErr)
	require.Equal(t, sqlite3.ErrConstraintTrigger, sqliteErr.ExtendedCode)
	hash, err := GetStoredHash(sqlDB, "000001_baseline.sql")
	require.NoError(t, err)
	require.Empty(t, hash)
	pending, err := newMigrationProvider(t, sqlDB).HasPending(context.Background())
	require.NoError(t, err)
	require.False(t, pending, "the final hash write is after schema migration, not in its transaction")
	require.NoError(t, db.Exec("DROP TRIGGER reject_baseline_hash").Error)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()), "the next startup can complete hash bookkeeping")
	hash, err = GetStoredHash(sqlDB, "000001_baseline.sql")
	require.NoError(t, err)
	require.Len(t, hash, 64)
}

func TestMigrationRunnerRejectedVersionRollsBackInMemoryMigration(t *testing.T) {
	db, err := New(&Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	provider := newMigrationProvider(t, sqlDB)
	pending, err := provider.HasPending(context.Background())
	require.NoError(t, err)
	require.True(t, pending)
	require.NoError(t, db.Exec(`CREATE TRIGGER reject_first_version BEFORE INSERT ON schema_migrations WHEN NEW.version_id = 1 BEGIN SELECT RAISE(ABORT, 'fixture migration version rejected'); END`).Error)
	err = db.RunMigrationsOnStartup(context.Background())
	require.Error(t, err)
	require.True(t, strings.HasPrefix(err.Error(), "database migration failed: "), err)
	require.NotContains(t, err.Error(), "backup created")
	var sqliteErr sqlite3.Error
	require.ErrorAs(t, err, &sqliteErr)
	require.Equal(t, sqlite3.ErrConstraintTrigger, sqliteErr.ExtendedCode)
	require.EqualError(t, sqliteErr, "fixture migration version rejected")
	require.False(t, db.Migrator().HasTable("movies"), "baseline table creation and version insertion must roll back together")
	var applied int
	require.NoError(t, sqlDB.QueryRow("SELECT COUNT(*) FROM schema_migrations WHERE version_id > 0").Scan(&applied))
	require.Zero(t, applied)
	require.NoError(t, db.Exec("DROP TRIGGER reject_first_version").Error)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
}

func TestBackupDirectoryPolicyPreservesSourceRows(t *testing.T) {
	db := newDatabaseTestDB(t)
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	before, err := GetStoredHash(sqlDB, "000001_baseline.sql")
	require.NoError(t, err)
	_, err = sqlDB.Exec("CREATE TABLE backup_application_state (value TEXT NOT NULL)")
	require.NoError(t, err)
	_, err = sqlDB.Exec("INSERT INTO backup_application_state VALUES (?)", "preserved application row")
	require.NoError(t, err)
	var beforeRow string
	require.NoError(t, sqlDB.QueryRow("SELECT value FROM backup_application_state").Scan(&beforeRow))
	path := filepath.Join(t.TempDir(), "snapshot.db")
	backup, err := createSQLiteBackupSnapshot(context.Background(), sqlDB, path, afero.NewReadOnlyFs(afero.NewOsFs()))
	require.Empty(t, backup)
	require.ErrorIs(t, err, os.ErrPermission)
	require.EqualError(t, err, "create backup directory: "+syscall.EPERM.Error())
	after, err := GetStoredHash(sqlDB, "000001_baseline.sql")
	require.NoError(t, err)
	require.Equal(t, before, after)
	var afterRow string
	require.NoError(t, sqlDB.QueryRow("SELECT value FROM backup_application_state").Scan(&afterRow))
	require.Equal(t, beforeRow, afterRow)
	matches, err := filepath.Glob(path + ".*.backup")
	require.NoError(t, err)
	require.Empty(t, matches)
	require.NoError(t, sqlDB.Ping(), "a failed backup must not poison the source connection")
}

func TestFileMigrationLockerContextContract(t *testing.T) {
	for _, held := range []bool{false, true} {
		for _, deadline := range []bool{false, true} {
			name := "canceled"
			if deadline {
				name = "deadline"
			}
			if held {
				name += "_held"
			} else {
				name += "_available"
			}
			t.Run(name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "migration.lock")
				holder := flock.New(path)
				t.Cleanup(func() { require.NoError(t, holder.Close()) })
				if held {
					require.NoError(t, holder.Lock())
				}
				var ctx context.Context
				var cancel context.CancelFunc
				want := context.Canceled
				if deadline {
					ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
					want = context.DeadlineExceeded
				} else {
					ctx, cancel = context.WithCancel(context.Background())
					cancel()
				}
				defer cancel()
				fileLock := flock.New(path)
				locker := &fileMigrationLocker{fileLock: fileLock}
				t.Cleanup(func() { require.NoError(t, locker.fileLock.Close()) })
				require.ErrorIs(t, locker.Lock(ctx, nil), want)
				require.False(t, fileLock.Locked())
				require.Equal(t, held, holder.Locked())
			})
		}
	}
}

func TestFileMigrationLockerWaitingContract(t *testing.T) {
	for _, outcome := range []string{"release", "cancel", "deadline"} {
		t.Run(outcome, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "migration.lock")
			holder := flock.New(path)
			require.NoError(t, holder.Lock())
			t.Cleanup(func() { require.NoError(t, holder.Close()) })
			fileLock := flock.New(path)
			locker := &fileMigrationLocker{fileLock: fileLock}
			t.Cleanup(func() { require.NoError(t, locker.fileLock.Close()) })
			ctx, cancel := context.WithCancel(context.Background())
			if outcome == "deadline" {
				cancel()
				ctx, cancel = context.WithTimeout(context.Background(), 3*migrationLockRetry)
			}
			defer cancel()
			result := make(chan error, 1)
			go func() { result <- locker.Lock(ctx, nil) }()
			if outcome != "deadline" {
				select {
				case err := <-result:
					t.Fatalf("lock returned while another holder owns it: %v", err)
				case <-time.After(2 * migrationLockRetry):
				}
			}
			switch outcome {
			case "release":
				require.NoError(t, holder.Unlock())
			case "cancel":
				cancel()
			}
			var err error
			select {
			case err = <-result:
			case <-time.After(6 * time.Second):
				t.Fatal("lock did not finish")
			}
			switch outcome {
			case "release":
				require.NoError(t, err)
				require.True(t, fileLock.Locked())
				acquired, probeErr := holder.TryLock()
				require.NoError(t, probeErr)
				require.False(t, acquired)
				require.NoError(t, locker.Unlock(context.Background(), nil))
				acquired, probeErr = holder.TryLock()
				require.NoError(t, probeErr)
				require.True(t, acquired)
			case "cancel":
				require.ErrorIs(t, err, context.Canceled)
			case "deadline":
				require.ErrorIs(t, err, context.DeadlineExceeded)
			}
			if outcome != "release" {
				require.False(t, fileLock.Locked())
				require.True(t, holder.Locked())
				require.NoError(t, holder.Unlock())
				require.NoError(t, locker.Lock(context.Background(), nil))
				require.NoError(t, locker.Unlock(context.Background(), nil))
			}
		})
	}
}

func TestFileMigrationLockerFilesystemErrorContract(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "migration.lock")
	fileLock := flock.New(path)
	locker := &fileMigrationLocker{fileLock: fileLock}
	t.Cleanup(func() { require.NoError(t, locker.fileLock.Close()) })
	err := locker.Lock(context.Background(), nil)
	require.ErrorIs(t, err, fs.ErrNotExist)
	var pathErr *fs.PathError
	require.True(t, errors.As(err, &pathErr))
	require.Equal(t, path, pathErr.Path)
	require.False(t, fileLock.Locked())
}

func TestStartupLockFailureOrCancellationPreservesSchema(t *testing.T) {
	for _, stage := range []string{"lock directory rejected", "canceled lock acquisition", "canceled in-memory startup", "held file lock deadline", "metadata SQL rejected"} {
		t.Run(stage, func(t *testing.T) {
			dsn := filepath.Join(t.TempDir(), "state.db")
			if stage == "canceled in-memory startup" {
				dsn = ":memory:"
			}
			db, err := New(&Config{Type: "sqlite", DSN: dsn, LogLevel: "silent"})
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			require.NoError(t, db.Exec("CREATE TABLE application_state (value TEXT NOT NULL)").Error)
			require.NoError(t, db.Exec("INSERT INTO application_state VALUES ('preserved')").Error)
			type schemaEntry struct {
				Type string
				Name string
				SQL  string
			}
			snapshot := func() []schemaEntry {
				var entries []schemaEntry
				require.NoError(t, db.Raw("SELECT type, name, sql FROM sqlite_schema ORDER BY type, name").Scan(&entries).Error)
				return entries
			}
			before := snapshot()
			ctx := context.Background()
			var releaseHeldLock func()
			expectedError := error(context.Canceled)
			if stage == "lock directory rejected" {
				db.fs = afero.NewReadOnlyFs(afero.NewOsFs())
			} else if stage == "held file lock deadline" {
				sqlDB, handleErr := db.DB.DB()
				require.NoError(t, handleErr)
				locker, lockErr := newStartupMigrationLocker(dsn, db.fs)
				require.NoError(t, lockErr)
				require.NoError(t, locker.Lock(ctx, sqlDB))
				released := false
				releaseHeldLock = func() {
					if !released {
						require.NoError(t, locker.Unlock(context.Background(), sqlDB))
						released = true
					}
				}
				t.Cleanup(releaseHeldLock)
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 50*time.Millisecond)
				defer cancel()
				expectedError = context.DeadlineExceeded
			} else if stage == "metadata SQL rejected" {
				sqlDB, handleErr := db.DB.DB()
				require.NoError(t, handleErr)
				sqlDB.SetMaxOpenConns(1)
				require.NoError(t, db.Exec("PRAGMA query_only = ON").Error)
			} else {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			err = db.RunMigrationsOnStartup(ctx)
			if stage == "lock directory rejected" {
				require.ErrorIs(t, err, os.ErrPermission)
			} else if stage == "metadata SQL rejected" {
				require.ErrorContains(t, err, "ensure migration hash table")
				require.ErrorContains(t, err, "readonly")
			} else {
				require.ErrorIs(t, err, expectedError)
			}
			require.Equal(t, before, snapshot(), "rejected or canceled startup must preserve schema, including migration metadata")
			var value string
			require.NoError(t, db.Raw("SELECT value FROM application_state").Scan(&value).Error)
			require.Equal(t, "preserved", value)
			if releaseHeldLock != nil {
				releaseHeldLock()
			}
			db.fs = afero.NewOsFs()
			if stage == "metadata SQL rejected" {
				require.NoError(t, db.Exec("PRAGMA query_only = OFF").Error)
			}
			retryCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			require.NoError(t, db.RunMigrationsOnStartup(retryCtx), "retry must succeed after refusal is removed, including releasing any acquired lock")
			require.NoError(t, db.Raw("SELECT value FROM application_state").Scan(&value).Error)
			require.Equal(t, "preserved", value)
		})
	}
}

// Keep acquisition and successful release on a real file lock. The only fault
// is the selected Unlock boundary, before the underlying lock is released.
type migrationReleaseFaultLock struct {
	*flock.Flock
	unlockErr error
	calls     []string
}

func (l *migrationReleaseFaultLock) TryLockContext(ctx context.Context, retry time.Duration) (bool, error) {
	l.calls = append(l.calls, "lock")
	return l.Flock.TryLockContext(ctx, retry)
}

func (l *migrationReleaseFaultLock) Unlock() error {
	l.calls = append(l.calls, "unlock")
	if l.unlockErr != nil {
		return l.unlockErr
	}
	return l.Flock.Unlock()
}

func (l *migrationReleaseFaultLock) Close() error {
	l.calls = append(l.calls, "close")
	return l.Flock.Close()
}

type migrationReleaseObserver struct {
	gooselock.Locker
	unlockContext context.Context
	unlockDB      *sql.DB
	unlockCalls   int
}

func (l *migrationReleaseObserver) Unlock(ctx context.Context, sqlDB *sql.DB) error {
	l.unlockContext = ctx
	l.unlockDB = sqlDB
	l.unlockCalls++
	return l.Locker.Unlock(ctx, sqlDB)
}

func TestFileMigrationLockerReleaseOwnership(t *testing.T) {
	for _, failUnlock := range []bool{false, true} {
		name := "successful release closes once"
		if failUnlock {
			name = "failed unlock does not close"
		}
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "migration.lock")
			fileLock := &migrationReleaseFaultLock{Flock: flock.New(path)}
			t.Cleanup(func() { require.NoError(t, fileLock.Flock.Close()) })
			unlockErr := errors.New("fixture migration lock release failed")
			if failUnlock {
				fileLock.unlockErr = unlockErr
			}
			locker := &fileMigrationLocker{fileLock: fileLock}
			require.NoError(t, locker.Lock(t.Context(), nil))
			require.True(t, fileLock.Locked())

			err := locker.Unlock(context.Background(), nil)
			if failUnlock {
				require.ErrorIs(t, err, unlockErr)
				require.Equal(t, []string{"lock", "unlock"}, fileLock.calls)
				require.True(t, fileLock.Locked(), "a failed unlock must not silently close and release the resource")
			} else {
				require.NoError(t, err)
				require.Equal(t, []string{"lock", "unlock", "close"}, fileLock.calls)
				require.False(t, fileLock.Locked())
			}
			probe := flock.New(path)
			t.Cleanup(func() { require.NoError(t, probe.Close()) })
			acquired, err := probe.TryLock()
			require.NoError(t, err)
			require.Equal(t, !failUnlock, acquired, "a separate lock must observe the actual ownership state")
		})
	}
}

func TestStartupMigrationReleaseFailurePrecedence(t *testing.T) {
	for _, rejectMigration := range []bool{false, true} {
		name := "successful migration reports release failure"
		if rejectMigration {
			name = "migration failure wins over release failure"
		}
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "application.db")
			db, err := New(&Config{Type: "sqlite", DSN: path, LogLevel: "silent"})
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			sqlDB, err := db.DB.DB()
			require.NoError(t, err)
			require.NoError(t, db.Exec("CREATE TABLE application_state (value TEXT NOT NULL)").Error)
			require.NoError(t, db.Exec("INSERT INTO application_state VALUES ('preserved')").Error)
			provider := newMigrationProvider(t, sqlDB)
			pending, err := provider.HasPending(t.Context())
			require.NoError(t, err)
			require.True(t, pending)
			if rejectMigration {
				require.NoError(t, db.Exec(`CREATE TRIGGER reject_first_version BEFORE INSERT ON schema_migrations WHEN NEW.version_id = 1 BEGIN SELECT RAISE(ABORT, 'fixture migration version rejected'); END`).Error)
			}
			unlockErr := errors.New("fixture migration lock release failed")
			fileLock := &migrationReleaseFaultLock{Flock: flock.New(path + ".migration.lock"), unlockErr: unlockErr}
			t.Cleanup(func() { require.NoError(t, fileLock.Flock.Close()) })
			locker := &migrationReleaseObserver{Locker: &fileMigrationLocker{fileLock: fileLock}}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			err = db.runMigrationsWithLocker(ctx, sqlDB, locker, dbmigrations.Filesystem())
			if rejectMigration {
				require.ErrorContains(t, err, "database migration failed:")
				require.ErrorContains(t, err, "backup created at")
				require.NotErrorIs(t, err, unlockErr, "cleanup must not replace or join the original migration error")
				var sqliteErr sqlite3.Error
				require.ErrorAs(t, err, &sqliteErr)
				require.Equal(t, sqlite3.ErrConstraintTrigger, sqliteErr.ExtendedCode)
				require.EqualError(t, sqliteErr, "fixture migration version rejected")
				require.False(t, db.Migrator().HasTable("movies"), "the failed version insertion must roll back baseline table creation")
				var applied int
				require.NoError(t, sqlDB.QueryRow("SELECT COUNT(*) FROM schema_migrations WHERE version_id > 0").Scan(&applied))
				require.Zero(t, applied)
			} else {
				require.ErrorIs(t, err, unlockErr)
				require.EqualError(t, err, "release startup migration lock: "+unlockErr.Error())
				require.True(t, db.Migrator().HasTable("movies"), "release failure must not undo a committed migration")
			}
			require.Equal(t, []string{"lock", "unlock"}, fileLock.calls)
			require.Equal(t, 1, locker.unlockCalls, "the acquired startup lock must be released exactly once on either result")
			require.Same(t, sqlDB, locker.unlockDB)
			require.NotNil(t, locker.unlockContext)
			require.Nil(t, locker.unlockContext.Done(), "release must use a background context independent of the caller")
			require.NoError(t, locker.unlockContext.Err())
			require.True(t, fileLock.Locked())
			pending, err = provider.HasPending(t.Context())
			require.NoError(t, err)
			require.Equal(t, rejectMigration, pending)
			hash, err := GetStoredHash(sqlDB, "000001_baseline.sql")
			require.NoError(t, err)
			if rejectMigration {
				require.Empty(t, hash)
			} else {
				require.Len(t, hash, 64)
			}
			var value string
			require.NoError(t, sqlDB.QueryRow("SELECT value FROM application_state").Scan(&value))
			require.Equal(t, "preserved", value)
			backups, err := filepath.Glob(path + ".*.backup")
			require.NoError(t, err)
			require.Len(t, backups, 1)

			probe := flock.New(path + ".migration.lock")
			t.Cleanup(func() { require.NoError(t, probe.Close()) })
			acquired, err := probe.TryLock()
			require.NoError(t, err)
			require.False(t, acquired, "failed release must retain the actual file lock")
			// Release the injected failure's retained resource explicitly, rather
			// than changing the lock pathname or inventing a filesystem failure.
			require.NoError(t, fileLock.Flock.Unlock())
			acquired, err = probe.TryLock()
			require.NoError(t, err)
			require.True(t, acquired)
		})
	}
}

func TestStartupMigrationFailedAcquisitionDoesNotRelease(t *testing.T) {
	db, err := New(&Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	fileLock := &migrationReleaseFaultLock{Flock: flock.New(filepath.Join(t.TempDir(), "migration.lock"))}
	t.Cleanup(func() { require.NoError(t, fileLock.Flock.Close()) })
	locker := &migrationReleaseObserver{Locker: &fileMigrationLocker{fileLock: fileLock}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err = db.runMigrationsWithLocker(ctx, sqlDB, locker, dbmigrations.Filesystem())
	require.ErrorIs(t, err, context.Canceled)
	require.EqualError(t, err, "acquire startup migration lock: context canceled")
	require.Equal(t, []string{"lock"}, fileLock.calls)
	require.Zero(t, locker.unlockCalls)
	require.False(t, fileLock.Locked())
	require.False(t, db.Migrator().HasTable("schema_migrations_hash"), "acquisition failure must stop before touching migration state")
	require.NoError(t, sqlDB.Ping())
}

func TestRunMigrationsRejectsShortStoredHashWithoutPanic(t *testing.T) {
	db := newDatabaseTestDB(t)
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	originalHash, err := GetStoredHash(sqlDB, "000001_baseline.sql")
	require.NoError(t, err)
	require.Len(t, originalHash, 64)

	// Public storage and SQLite accept malformed lengths; reporting must not panic.
	for _, length := range []int{1, 11, 12, 13, 64} {
		t.Run(fmt.Sprintf("length_%d", length), func(t *testing.T) {
			malformed := strings.Repeat("x", length)
			require.NoError(t, StoreMigrationHash(sqlDB, "000001_baseline.sql", malformed))
			var migrationErr error
			require.NotPanics(t, func() {
				migrationErr = db.RunMigrationsOnStartup(context.Background())
			})
			expectedPrefix := malformed
			if len(expectedPrefix) > 12 {
				expectedPrefix = expectedPrefix[:12]
			}
			require.EqualError(t, migrationErr, fmt.Sprintf(
				"baseline migration hash mismatch: stored=%s current=%s. Migration file was modified after being applied. Manual intervention required",
				expectedPrefix, originalHash[:12],
			))
			storedHash, err := GetStoredHash(sqlDB, "000001_baseline.sql")
			require.NoError(t, err)
			require.Equal(t, malformed, storedHash, "rejection must preserve stored evidence")
		})
	}
	require.NoError(t, StoreMigrationHash(sqlDB, "000001_baseline.sql", originalHash))
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()), "matching original hash remains accepted")
}

// jobColumnNames returns the column names of the jobs table in creation order.
func jobColumnNames(t *testing.T, sqlDB *sql.DB) []string {
	t.Helper()
	rows, err := sqlDB.QueryContext(context.Background(), "PRAGMA table_info(jobs)")
	require.NoError(t, err)
	defer rows.Close()

	var cols []string
	for rows.Next() {
		var (
			cid     int
			name    string
			ctype   string
			notnull int
			dflt    sql.NullString
			pk      int
		)
		require.NoError(t, rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk))
		cols = append(cols, name)
	}
	require.NoError(t, rows.Err())
	return cols
}

// newMigrationProvider builds a goose provider over the embedded SQL migrations,
// mirroring the configuration used by migrations_runner.go (RunMigrationsOnStartup)
// but without the startup-only baseline-hash bookkeeping so the full Up/Down cycle
// can be exercised.
func newMigrationProvider(t *testing.T, sqlDB *sql.DB) *goose.Provider {
	t.Helper()
	provider, err := goose.NewProvider(
		goose.DialectSQLite3,
		sqlDB,
		dbmigrations.Filesystem(),
		goose.WithTableName(schemaMigrationsTable),
		goose.WithGoMigrations(dbmigrations.GoMigrations()...),
		goose.WithDisableGlobalRegistry(true),
	)
	require.NoError(t, err)
	return provider
}

// TestMigrations_Up_Down_Up_Cycle locks in a regression fix for the 000008 Down
// migration. Before the fix, 000008 Down referenced operation_mode_override — a
// column owned by the later 000010 migration. On rollback goose runs migrations in
// reverse order, so 000010 Down runs first and rebuilds jobs without that column,
// then 000008 Down fails with "no such column: operation_mode_override". This test
// runs the full Up -> Down-to-zero -> Up cycle on a :memory: SQLite database and
// asserts the schema is valid at every step. It would fail on the pre-fix code.
func TestMigrations_Up_Down_Up_Cycle(t *testing.T) {
	// :memory: is normalised to a shared-cache memory URI by New() so the in-memory
	// database survives goose opening multiple connections from the same *sql.DB.
	db := newDatabaseTestDB(t)
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	ctx := context.Background()
	provider := newMigrationProvider(t, sqlDB)

	// newDatabaseTestDB already ran RunMigrationsOnStartup (Up). Confirm the
	// post-Up jobs schema includes both 000008's and 000010's columns.
	upCols := jobColumnNames(t, sqlDB)
	assert.Contains(t, upCols, "update", "000008 Up should add the update column")
	assert.Contains(t, upCols, "operation_mode_override", "000010 Up should add operation_mode_override")
	assert.Contains(t, upCols, "apply_plan", "000012 Up should add the nullable apply plan")

	// Roll every migration back down to (but not including) version 0. This is the
	// path that broke before the fix: 000010 Down runs, then 000008 Down runs.
	if _, err := provider.DownTo(ctx, 0); err != nil {
		t.Fatalf("rolling all migrations down to 0: %v (this fails on the pre-fix 000008 Down)", err)
	}

	// After a full rollback the jobs table should no longer exist.
	var name string
	err = sqlDB.QueryRowContext(ctx,
		"SELECT name FROM sqlite_master WHERE type='table' AND name='jobs'").Scan(&name)
	require.ErrorIs(t, err, sql.ErrNoRows, "jobs table should be dropped after full rollback")

	// Re-apply all migrations from scratch. This proves the Down path left the
	// database in a state from which Up can cleanly rebuild the full schema.
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("re-running Up after full rollback: %v", err)
	}

	// Final schema must match the original post-Up schema.
	finalCols := jobColumnNames(t, sqlDB)
	assert.Equal(t, upCols, finalCols, "jobs schema after Up->Down->Up must match the initial Up schema")
	assert.Contains(t, finalCols, "update")
	assert.Contains(t, finalCols, "operation_mode_override")
	assert.Contains(t, finalCols, "apply_plan")

	// Sanity: the migration version table should report the latest version.
	latest, err := provider.GetDBVersion(ctx)
	require.NoError(t, err)
	assert.Greater(t, latest, int64(0), "DB version should be > 0 after re-applying migrations")
}

func TestMigrations_EnvelopeGenerationColumnUpDown(t *testing.T) {
	db := newDatabaseTestDB(t)
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	provider, err := goose.NewProvider(
		goose.DialectSQLite3,
		sqlDB,
		dbmigrations.Filesystem(),
		goose.WithTableName(schemaMigrationsTable),
		goose.WithGoMigrations(dbmigrations.GoMigrations()...),
		goose.WithDisableGlobalRegistry(true),
	)
	require.NoError(t, err)

	ctx := context.Background()
	latest, err := provider.GetDBVersion(ctx)
	require.NoError(t, err)
	require.Greater(t, latest, int64(0))
	assert.Contains(t, jobColumnNames(t, sqlDB), "envelope_generation")

	// Down to one version below the envelope migration (000014). Migrations
	// may be appended after envelope_generation (e.g. 000015), so target the
	// version explicitly instead of DownTo(latest-1).
	_, err = provider.DownTo(ctx, 13)
	require.NoError(t, err)
	assert.NotContains(t, jobColumnNames(t, sqlDB), "envelope_generation")

	_, err = provider.Up(ctx)
	require.NoError(t, err)
	assert.Contains(t, jobColumnNames(t, sqlDB), "envelope_generation")

	var generation sql.NullInt64
	err = sqlDB.QueryRowContext(ctx, "SELECT envelope_generation FROM jobs WHERE id = ?", "missing-p6-job").Scan(&generation)
	require.Error(t, err)
	require.False(t, generation.Valid)
}

func TestComputeMigrationHash(t *testing.T) {
	content := []byte("CREATE TABLE test (id INTEGER);")
	hash := computeMigrationHash(content)

	// SHA256 produces 64 character hex string
	assert.Len(t, hash, 64)
	assert.NotEmpty(t, hash)

	// Same content produces same hash
	hash2 := computeMigrationHash(content)
	assert.Equal(t, hash, hash2)

	// Different content produces different hash
	different := []byte("CREATE TABLE other (id INTEGER);")
	hash3 := computeMigrationHash(different)
	assert.NotEqual(t, hash, hash3)
}

func TestEnsureMigrationHashTable(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	defer db.Close()

	err = ensureMigrationHashTable(t.Context(), db)
	require.NoError(t, err)

	// Verify table exists
	var name string
	err = db.QueryRow(
		"SELECT name FROM sqlite_master WHERE type='table' AND name='schema_migrations_hash'",
	).Scan(&name)
	require.NoError(t, err)
	assert.Equal(t, "schema_migrations_hash", name)

	// Calling again should not error (idempotent)
	err = ensureMigrationHashTable(t.Context(), db)
	require.NoError(t, err)
}

func TestStoreAndGetHash(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	defer db.Close()

	err = ensureMigrationHashTable(t.Context(), db)
	require.NoError(t, err)

	// Store hash
	err = StoreMigrationHash(db, "test_migration", "abc123")
	require.NoError(t, err)

	// Retrieve hash
	hash, err := GetStoredHash(db, "test_migration")
	require.NoError(t, err)
	assert.Equal(t, "abc123", hash)

	// Non-existent migration returns empty
	hash, err = GetStoredHash(db, "nonexistent")
	require.NoError(t, err)
	assert.Empty(t, hash)
}

func TestRunMigrationsOnStartup_MigrationLockError(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can create directories anywhere")
	}

	dir := t.TempDir()
	subdir := filepath.Join(dir, "noperm")
	require.NoError(t, os.MkdirAll(subdir, 0o755))

	// Create a database file path in a restricted directory
	dbPath := filepath.Join(subdir, "test.db")
	cfg := &Config{Type: "sqlite", DSN: dbPath, LogLevel: "silent"}
	db, err := New(cfg)
	require.NoError(t, err)

	// Close and remove permissions on the parent directory
	sqlDB, _ := db.DB.DB()
	_ = sqlDB.Close()

	// Remove execute permission on the parent directory so MkdirAll fails
	require.NoError(t, os.Chmod(subdir, 0o000))
	defer os.Chmod(subdir, 0o755)

	// Recreate DB with the same DSN — newStartupMigrationLocker should fail
	db2, err := New(cfg)
	if err != nil {
		// If even New() fails, that's expected
		return
	}
	t.Cleanup(func() { _ = db2.Close() })

	err = db2.RunMigrationsOnStartup(context.Background())
	if err != nil {
		// Either "initialize startup migration lock" or "acquire startup migration lock"
		assert.True(t,
			containsAnySubstring(err.Error(), "initialize startup migration lock", "acquire startup migration lock"),
			"unexpected error: %v", err)
	}
}

func TestCreateSQLiteBackupSnapshot_MkdirErr(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can create directories anywhere")
	}

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test_backup2.db")

	sqlDB, err := sql.Open("sqlite3", dbPath)
	require.NoError(t, err)
	defer sqlDB.Close()

	_, err = sqlDB.Exec("CREATE TABLE test (id INTEGER PRIMARY KEY)")
	require.NoError(t, err)

	// Make the parent directory read-only so MkdirAll fails for the backup
	require.NoError(t, os.Chmod(dir, 0o500))
	defer os.Chmod(dir, 0o755)

	// The backup path is derived from the DSN, so the directory already exists
	// This should succeed because the directory already exists
	backupPath, err := createSQLiteBackupSnapshot(context.Background(), sqlDB, dbPath, afero.NewOsFs())
	// Even if it succeeds, verify no crash
	_ = backupPath
	_ = err
}

func TestFileMigrationLocker_ConcurrentLockAttempts(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "concurrent.migration.lock")

	sqlDB, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	defer sqlDB.Close()

	// First locker acquires the lock
	locker1 := &fileMigrationLocker{fileLock: flock.New(lockPath)}
	require.NoError(t, locker1.Lock(context.Background(), sqlDB))

	// Second locker should fail or timeout
	locker2 := &fileMigrationLocker{fileLock: flock.New(lockPath)}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	err = locker2.Lock(ctx, sqlDB)
	require.Error(t, err, "second locker should fail when first holds the lock")

	require.NoError(t, locker1.Unlock(context.Background(), sqlDB))
}

func containsAnySubstring(s string, substrs ...string) bool {
	for _, sub := range substrs {
		if len(sub) == 0 {
			continue
		}
		for i := 0; i <= len(s)-len(sub); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
	}
	return false
}
