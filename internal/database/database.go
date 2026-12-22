package database

import (
	"database/sql"
	"fmt"
	"log"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/mattn/go-sqlite3"
	"github.com/spf13/afero"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// DB wraps the GORM database connection
type DB struct {
	*gorm.DB
	dsn                       string
	fs                        afero.Fs
	skipTestMigrationSnapshot bool
}

var sqliteMemoryDSNCounter atomic.Uint64

const javinizerSQLiteDriverName = "sqlite3_javinizer"

func init() {
	sql.Register(javinizerSQLiteDriverName, &sqlite3.SQLiteDriver{ConnectHook: func(conn *sqlite3.SQLiteConn) error {
		return conn.RegisterFunc("javinizer_missing_actress_thumbnail", func(raw string) int {
			if strings.TrimSpace(raw) == "" || models.IsKnownInvalidDMMActressThumbnail(raw) {
				return 1
			}
			return 0
		}, true)
	}})
}

func parseLogLevel(level string) logger.LogLevel {
	normalized := strings.ToLower(strings.TrimSpace(level))

	switch normalized {
	case "info":
		return logger.Info
	case "warn":
		return logger.Warn
	case "error":
		return logger.Error
	case "silent", "":
		return logger.Silent
	default:
		log.Printf("Warning: invalid database log_level '%s', defaulting to 'silent'. Valid options: silent, error, warn, info\n", level)
		return logger.Silent
	}
}

// New creates a new database connection
func New(cfg *Config) (*DB, error) {
	var dialector gorm.Dialector

	switch cfg.Type {
	case "sqlite", "":
		dsn := normalizeSQLiteDSN(cfg.DSN)
		if testing.Testing() && !strings.Contains(strings.ToLower(dsn), "_synchronous=") {
			dsn = dsn + string(dsnParamSep(dsn)) + "_synchronous=OFF"
		}
		dialector = sqlite.Dialector{DriverName: javinizerSQLiteDriverName, DSN: dsn}
	default:
		return nil, fmt.Errorf("unsupported database type: %s", cfg.Type)
	}

	logLevel := parseLogLevel(cfg.LogLevel)

	db, err := gorm.Open(dialector, &gorm.Config{
		Logger: logger.Default.LogMode(logLevel),
		NowFunc: func() time.Time {
			return time.Now().UTC()
		},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to connect to database: %w", err)
	}

	return &DB{
		DB:  db,
		dsn: cfg.DSN,
		fs:  afero.NewOsFs(),
	}, nil
}

const sqliteTimeFormat = "2006-01-02 15:04:05"

func normalizeSQLiteDSN(dsn string) string {
	normalized := strings.ToLower(strings.TrimSpace(dsn))
	if normalized != ":memory:" {
		return enhanceFileSQLiteDSN(dsn)
	}
	next := sqliteMemoryDSNCounter.Add(1)
	return fmt.Sprintf("file:javinizer_mem_%d_%d?mode=memory&cache=shared&_busy_timeout=5000", time.Now().UnixNano(), next)
}

func dsnParamSep(dsn string) byte {
	if strings.HasPrefix(strings.ToLower(dsn), "file:") {
		if strings.Contains(dsn, "?") {
			return '&'
		}
		return '?'
	}
	if strings.Contains(dsn, "?") {
		return '&'
	}
	return '?'
}

func enhanceFileSQLiteDSN(dsn string) string {
	lower := strings.ToLower(dsn)
	sep := dsnParamSep(dsn)
	additions := make([]string, 0, 2)
	if !strings.Contains(lower, "_journal_mode=") && !strings.Contains(lower, "_pragma=journal_mode") {
		additions = append(additions, "_journal_mode=WAL")
	}
	if !strings.Contains(lower, "_busy_timeout=") {
		additions = append(additions, "_busy_timeout=5000")
	}
	if len(additions) == 0 {
		return dsn
	}
	return dsn + string(sep) + strings.Join(additions, "&")
}

// Close closes the database connection
func (db *DB) Close() error {
	sqlDB, err := db.DB.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}
