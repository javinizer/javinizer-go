package database

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofrs/flock"
	"github.com/javinizer/javinizer-go/internal/config"
	dbmigrations "github.com/javinizer/javinizer-go/internal/database/migrations"
	"github.com/mattn/go-sqlite3"
	"github.com/pressly/goose/v3"
	gooselock "github.com/pressly/goose/v3/lock"
	"github.com/spf13/afero"
)

const (
	schemaMigrationsTable = "schema_migrations"
	migrationLockRetry    = 250 * time.Millisecond
)

// startupMigrationMu serializes :memory: DB migrations within a single process.
// This is only used for the in-memory DSN path (tests) — production uses fileMigrationLocker.
// Package-level is acceptable because :memory: databases are process-scoped;
// concurrent test processes each get their own in-memory DB.
var startupMigrationMu sync.Mutex

var (
	testMigrationTemplateMu   sync.Mutex
	testMigrationTemplateConn *sql.Conn
)

func (db *DB) applyTestMigrationSnapshot(ctx context.Context, sqlDB *sql.DB) bool {
	if db.skipTestMigrationSnapshot || ctx.Err() != nil {
		return false
	}
	if _, isOSFs := db.fs.(*afero.OsFs); !isOSFs {
		return false
	}
	var tableCount int
	if sqlDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table'`).Scan(&tableCount) != nil || tableCount != 0 {
		return false
	}
	var priorJournalMode string
	if _, isFile := sqliteFilePathFromDSN(db.dsn); isFile {
		_ = sqlDB.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&priorJournalMode)
	}

	testMigrationTemplateMu.Lock()
	defer testMigrationTemplateMu.Unlock()

	if testMigrationTemplateConn == nil {
		if tmpl, err := New(&Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"}); err == nil {
			if tmplSQL, err := tmpl.DB.DB(); err == nil && tmpl.runMigrationsWithLocker(context.Background(), tmplSQL, processMigrationLocker{}, dbmigrations.Filesystem()) == nil {
				if conn, err := tmplSQL.Conn(context.Background()); err == nil {
					testMigrationTemplateConn = conn
				}
			}
		}
	}

	var copied bool
	if testMigrationTemplateConn != nil {
		if dstConn, err := sqlDB.Conn(ctx); err == nil {
			defer func() { _ = dstConn.Close() }()
			_ = dstConn.Raw(func(dstRaw any) error {
				return testMigrationTemplateConn.Raw(func(srcRaw any) error {
					dstSQLite, dstOK := dstRaw.(*sqlite3.SQLiteConn)
					srcSQLite, srcOK := srcRaw.(*sqlite3.SQLiteConn)
					if dstOK && srcOK {
						if bk, err := dstSQLite.Backup("main", srcSQLite, "main"); err == nil {
							_, stepErr := bk.Step(-1)
							finishErr := bk.Finish()
							copied = stepErr == nil && finishErr == nil
						}
					}
					return nil
				})
			})
		}
	}

	if copied && strings.EqualFold(priorJournalMode, "wal") {
		_, _ = sqlDB.ExecContext(ctx, `PRAGMA journal_mode=WAL`)
	}
	return copied
}

// RunMigrationsOnStartup applies all pending versioned database migrations.
//
// The migration flow is fail-fast:
// - acquire startup migration lock
// - check pending migrations
// - create a pre-migration SQLite backup snapshot when pending work exists
// - apply migrations
func (db *DB) RunMigrationsOnStartup(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	sqlDB, err := db.DB.DB()
	if err != nil {
		return fmt.Errorf("get sql database handle: %w", err)
	}

	if testing.Testing() && db.applyTestMigrationSnapshot(ctx, sqlDB) {
		return nil
	}

	migrationLocker, err := newStartupMigrationLocker(db.dsn, db.fs)
	if err != nil {
		return fmt.Errorf("initialize startup migration lock: %w", err)
	}
	return db.runMigrationsWithLocker(ctx, sqlDB, migrationLocker, dbmigrations.Filesystem())
}

func (db *DB) runMigrationsWithLocker(ctx context.Context, sqlDB *sql.DB, migrationLocker gooselock.Locker, catalog fs.FS) (err error) {
	if err := migrationLocker.Lock(ctx, sqlDB); err != nil {
		return fmt.Errorf("acquire startup migration lock: %w", err)
	}
	defer func() {
		unlockErr := migrationLocker.Unlock(context.Background(), sqlDB)
		if err == nil && unlockErr != nil {
			err = fmt.Errorf("release startup migration lock: %w", unlockErr)
		}
	}()

	if err := ensureMigrationHashTable(ctx, sqlDB); err != nil {
		return fmt.Errorf("ensure migration hash table: %w", err)
	}

	provider, err := goose.NewProvider(
		goose.DialectSQLite3,
		sqlDB,
		catalog,
		goose.WithTableName(schemaMigrationsTable),
		goose.WithGoMigrations(dbmigrations.GoMigrations()...),
		goose.WithDisableGlobalRegistry(true),
	)
	if err != nil {
		return fmt.Errorf("initialize migration provider: %w", err)
	}

	pending, err := provider.HasPending(ctx)
	if err != nil {
		return fmt.Errorf("check pending migrations: %w", err)
	}

	backupPath := ""
	if pending {
		backupPath, err = createSQLiteBackupSnapshot(ctx, sqlDB, db.dsn, db.fs)
		if err != nil {
			return fmt.Errorf("create pre-migration backup: %w", err)
		}
	}

	baselineHash := computeMigrationHash([]byte(dbmigrations.BaselineSQL()))

	storedHash, err := GetStoredHash(sqlDB, "000001_baseline.sql")
	if err != nil {
		return fmt.Errorf("get stored baseline hash: %w", err)
	}

	if storedHash != "" && storedHash != baselineHash {
		return fmt.Errorf(
			"baseline migration hash mismatch: stored=%s current=%s. "+
				"Migration file was modified after being applied. "+
				"Manual intervention required",
			storedHash[:min(12, len(storedHash))], baselineHash[:12],
		)
	}

	if _, err := provider.Up(ctx); err != nil {
		if backupPath != "" {
			restoreTarget := db.dsn
			if parsedPath, ok := sqliteFilePathFromDSN(db.dsn); ok {
				restoreTarget = parsedPath
			}
			return fmt.Errorf(
				"database migration failed: %w (backup created at %q; restore with: cp %q %q)",
				err,
				backupPath,
				backupPath,
				restoreTarget,
			)
		}
		return fmt.Errorf("database migration failed: %w", err)
	}
	if err := backfillActressAliasNameKeys(ctx, db.DB); err != nil {
		return fmt.Errorf("backfill normalized actress alias keys: %w", err)
	}
	if err := backfillActressCandidateNameKeys(ctx, db.DB); err != nil {
		return fmt.Errorf("backfill normalized actress candidate keys: %w", err)
	}

	if storedHash == "" {
		if err := StoreMigrationHash(sqlDB, "000001_baseline.sql", baselineHash); err != nil {
			return fmt.Errorf("store baseline hash: %w", err)
		}
	}

	return nil
}

type processMigrationLocker struct{}

func (processMigrationLocker) Lock(_ context.Context, _ *sql.DB) error {
	startupMigrationMu.Lock()
	return nil
}

func (processMigrationLocker) Unlock(_ context.Context, _ *sql.DB) error {
	startupMigrationMu.Unlock()
	return nil
}

type migrationFileLock interface {
	TryLockContext(context.Context, time.Duration) (bool, error)
	Unlock() error
	Close() error
}

type fileMigrationLocker struct {
	fileLock migrationFileLock
}

func (l *fileMigrationLocker) Lock(ctx context.Context, _ *sql.DB) error {
	_, err := l.fileLock.TryLockContext(ctx, migrationLockRetry)
	return err
}

func (l *fileMigrationLocker) Unlock(_ context.Context, _ *sql.DB) error {
	if err := l.fileLock.Unlock(); err != nil {
		return err
	}
	return l.fileLock.Close()
}

func newStartupMigrationLocker(dsn string, fs afero.Fs) (gooselock.Locker, error) {
	dbPath, ok := sqliteFilePathFromDSN(dsn)
	if !ok {
		return processMigrationLocker{}, nil
	}
	lockPath := dbPath + ".migration.lock"
	if err := fs.MkdirAll(filepath.Dir(lockPath), config.DirPerm); err != nil {
		return nil, fmt.Errorf("create migration lock directory: %w", err)
	}
	return &fileMigrationLocker{fileLock: flock.New(lockPath)}, nil
}

func createSQLiteBackupSnapshot(ctx context.Context, db *sql.DB, dsn string, fs afero.Fs) (string, error) {
	dbPath, ok := sqliteFilePathFromDSN(dsn)
	if !ok {
		return "", nil
	}

	backupPath := fmt.Sprintf("%s.%s.backup", dbPath, time.Now().UTC().Format("20060102T150405Z"))
	if err := fs.MkdirAll(filepath.Dir(backupPath), config.DirPerm); err != nil {
		return "", fmt.Errorf("create backup directory: %w", err)
	}

	query := fmt.Sprintf("VACUUM INTO %s", quoteSQLiteStringLiteral(backupPath))
	if _, err := db.ExecContext(ctx, query); err != nil {
		return "", fmt.Errorf("sqlite vacuum into backup file: %w", err)
	}

	return backupPath, nil
}

func sqliteFilePathFromDSN(dsn string) (string, bool) {
	trimmed := strings.TrimSpace(dsn)
	if trimmed == "" {
		return "", false
	}

	lower := strings.ToLower(trimmed)
	if lower == ":memory:" || strings.HasPrefix(lower, "file::memory:") || strings.Contains(lower, "mode=memory") {
		return "", false
	}

	if strings.HasPrefix(lower, "file:") {
		pathPart := trimmed[len("file:"):]
		if idx := strings.Index(pathPart, "?"); idx >= 0 {
			pathPart = pathPart[:idx]
		}
		if pathPart == "" {
			return "", false
		}
		if unescaped, err := url.PathUnescape(pathPart); err == nil {
			pathPart = unescaped
		}
		return pathPart, true
	}

	pathPart := trimmed
	if idx := strings.Index(pathPart, "?"); idx >= 0 {
		pathPart = pathPart[:idx]
	}
	return pathPart, true
}

func quoteSQLiteStringLiteral(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}
