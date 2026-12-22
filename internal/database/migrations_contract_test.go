package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"
	dbmigrations "github.com/javinizer/javinizer-go/internal/database/migrations"
	"github.com/mattn/go-sqlite3"
	"github.com/pressly/goose/v3"
	gooselock "github.com/pressly/goose/v3/lock"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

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
		view := &DB{DB: connection, dsn: db.dsn, fs: db.fs}
		return view.RunMigrationsOnStartup(context.Background())
	})
	require.ErrorIs(t, err, gorm.ErrInvalidDB)
	require.EqualError(t, err, "get sql database handle: "+gorm.ErrInvalidDB.Error())
	after, err := GetStoredHash(sqlDB, "000001_baseline.sql")
	require.NoError(t, err)
	require.Equal(t, before, after)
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
			require.NoError(t, fileLock.Flock.Unlock())
			acquired, err = probe.TryLock()
			require.NoError(t, err)
			require.True(t, acquired)
		})
	}
}

func TestRunMigrationsRejectsShortStoredHashWithoutPanic(t *testing.T) {
	db := newDatabaseTestDB(t)
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	originalHash, err := GetStoredHash(sqlDB, "000001_baseline.sql")
	require.NoError(t, err)
	require.Len(t, originalHash, 64)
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

func TestRunMigrationsOnStartup_MigrationLockError(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can create directories anywhere")
	}
	dir := t.TempDir()
	subdir := filepath.Join(dir, "noperm")
	require.NoError(t, os.MkdirAll(subdir, 0o755))
	dbPath := filepath.Join(subdir, "test.db")
	cfg := &Config{Type: "sqlite", DSN: dbPath, LogLevel: "silent"}
	db, err := New(cfg)
	require.NoError(t, err)
	sqlDB, _ := db.DB.DB()
	_ = sqlDB.Close()
	require.NoError(t, os.Chmod(subdir, 0o000))
	defer os.Chmod(subdir, 0o755)
	db2, err := New(cfg)
	if err != nil {
		return
	}
	t.Cleanup(func() { _ = db2.Close() })
	err = db2.RunMigrationsOnStartup(context.Background())
	if err != nil {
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
	require.NoError(t, os.Chmod(dir, 0o500))
	defer os.Chmod(dir, 0o755)
	backupPath, err := createSQLiteBackupSnapshot(context.Background(), sqlDB, dbPath, afero.NewOsFs())
	_ = backupPath
	_ = err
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
