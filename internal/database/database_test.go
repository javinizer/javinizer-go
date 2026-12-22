package database

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestParseLogLevel(t *testing.T) {
	tests := []struct {
		name          string
		input         string
		expectedLevel logger.LogLevel
	}{
		{"lowercase silent", "silent", logger.Silent},
		{"lowercase info", "info", logger.Info},
		{"lowercase warn", "warn", logger.Warn},
		{"lowercase error", "error", logger.Error},
		{"empty string defaults to silent", "", logger.Silent},
		{"mixed case Info", "Info", logger.Info},
		{"uppercase WARN", "WARN", logger.Warn},
		{"with leading whitespace", "  info", logger.Info},
		{"with trailing whitespace", "warn  ", logger.Warn},
		{"with both whitespace", "  error  ", logger.Error},
		{"invalid value defaults to silent", "invalid", logger.Silent},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parseLogLevel(tt.input)
			if result != tt.expectedLevel {
				t.Errorf("parseLogLevel(%q) = %v, want %v", tt.input, result, tt.expectedLevel)
			}
		})
	}
}

func TestDBAutoMigrate_DMMIDPartialUniqueIndex(t *testing.T) {
	db := newDatabaseTestDB(t)
	var count int
	err := db.DB.Raw(
		"SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND tbl_name='actresses' AND name='idx_actresses_dmm_id_positive' AND sql LIKE '%WHERE dmm_id > 0%'",
	).Scan(&count).Error
	require.NoError(t, err)
	require.Equal(t, 1, count)
	repo := NewActressRepository(db)
	require.NoError(t, repo.Create(context.TODO(), &models.Actress{DMMID: 0, JapaneseName: "零A"}))
	require.NoError(t, repo.Create(context.TODO(), &models.Actress{DMMID: 0, JapaneseName: "零B"}))
	require.NoError(t, repo.Create(context.TODO(), &models.Actress{DMMID: 123456, JapaneseName: "正A"}))
	err = repo.Create(context.TODO(), &models.Actress{DMMID: 123456, JapaneseName: "正B"})
	require.Error(t, err)
}

func TestRunMigrationsOnStartup_FileURIRestoreHintUsesFilesystemPath(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "javinizer.db")
	uriDSN := "file:" + dbPath + "?cache=shared"
	cfg := &Config{Type: "sqlite",
		DSN: uriDSN}
	db, err := New(cfg)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.DB.Exec(`
		CREATE TABLE actresses (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			dmm_id INTEGER,
			first_name TEXT,
			last_name TEXT,
			japanese_name TEXT,
			thumb_url TEXT,
			aliases TEXT,
			created_at DATETIME,
			updated_at DATETIME
		)
	`).Error)
	require.NoError(t, db.DB.Exec(
		"INSERT INTO actresses (dmm_id, japanese_name) VALUES (777, 'A'), (777, 'B')",
	).Error)
	err = db.RunMigrationsOnStartup(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "restore with: cp")
	errNormalized := strings.ReplaceAll(filepath.ToSlash(err.Error()), "//", "/")
	dbPathNormalized := strings.ReplaceAll(filepath.ToSlash(dbPath), "//", "/")
	assert.Contains(t, errNormalized, dbPathNormalized)
	assert.NotContains(t, err.Error(), uriDSN)
}

func TestConfigFromAppConfig_Database(t *testing.T) {
	t.Run("nil config returns nil", func(t *testing.T) {
		assert.Nil(t, ConfigFromAppConfig(nil))
	})
	t.Run("returns database config", func(t *testing.T) {
		cfg := &config.Config{
			Database: config.DatabaseConfig{
				Type:     "sqlite",
				DSN:      ":memory:",
				LogLevel: "error",
			},
		}
		result := ConfigFromAppConfig(cfg)
		require.NotNil(t, result)
		assert.Equal(t, "sqlite", result.Type)
		assert.Equal(t, ":memory:", result.DSN)
	})
}

func TestIsDuplicateKeyAndWrapDuplicateKey(t *testing.T) {
	testCases := []struct {
		name     string
		err      error
		expected bool
	}{
		{"nil error", nil, false},
		{"ErrDuplicateKey sentinel", ErrDuplicateKey, true},
		{"wrapped ErrDuplicateKey", fmt.Errorf("context: %w", ErrDuplicateKey), true},
		{"gorm ErrDuplicatedKey", gorm.ErrDuplicatedKey, true},
		{"wrapped gorm ErrDuplicatedKey", fmt.Errorf("context: %w", gorm.ErrDuplicatedKey), true},
		{"sqlite constraint generic", sqlite3.Error{Code: sqlite3.ErrConstraint}, true},
		{"sqlite constraint unique", sqlite3.Error{Code: sqlite3.ErrConstraint, ExtendedCode: sqlite3.ErrConstraintUnique}, true},
		{"sqlite constraint primary key", sqlite3.Error{Code: sqlite3.ErrConstraint, ExtendedCode: sqlite3.ErrConstraintPrimaryKey}, true},
		{"sqlite non-unique constraint", sqlite3.Error{Code: sqlite3.ErrConstraint, ExtendedCode: sqlite3.ErrConstraintCheck}, false},
		{"sqlite non-constraint error", sqlite3.Error{Code: sqlite3.ErrBusy}, false},
		{"unrelated error", errors.New("connection refused"), false},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, IsDuplicateKey(tc.err))
			wrapped := WrapDuplicateKey(tc.err)
			if tc.expected {
				assert.ErrorIs(t, wrapped, ErrDuplicateKey)
			} else {
				assert.Equal(t, tc.err, wrapped)
			}
		})
	}
}
