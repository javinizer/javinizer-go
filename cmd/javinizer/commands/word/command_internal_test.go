package word

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// setupMissTestDB creates a config + migrated DB for miss-coverage tests.
func setupMissTestDB(t *testing.T) string {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "data", "test.db")
	require.NoError(t, os.MkdirAll(filepath.Dir(dbPath), 0755))

	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = dbPath
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, config.Save(cfg, configPath))

	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	require.NoError(t, db.Close())
	return configPath
}

// --- runWordList branches (lines 82-110) ---

// --- runWordAdd error paths (lines 122-139) ---

// --- runWordRemove branches (lines 152-164) ---

// --- runWordExport branches (lines 175-206) ---

// --- runWordImport branches (lines 219-270) ---

func TestRunWordImport_FileReadError(t *testing.T) {
	configPath := setupMissTestDB(t)

	cmd := &cobra.Command{}
	err := runWordImport(cmd, []string{"/nonexistent/file.json"}, configPath)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to read file")
}

func TestRunWordImport_UpsertsChangedReplacement(t *testing.T) {
	configPath := setupMissTestDB(t)

	addCmd := &cobra.Command{}
	err := runWordAdd(addCmd, []string{"UpsertWord", "OldReplacement"}, configPath)
	require.NoError(t, err)

	tmpDir := t.TempDir()
	importPath := filepath.Join(tmpDir, "words.json")
	// Import with different replacement — should upsert
	importData := []byte(`[{"original": "UpsertWord", "replacement": "NewReplacement"}]`)
	require.NoError(t, os.WriteFile(importPath, importData, 0644))

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := NewCommand()
	rootCmd.AddCommand(cmd)
	rootCmd.SetArgs([]string{"word", "import", importPath})

	err = rootCmd.Execute()
	require.NoError(t, err)
}

func TestRunWordRemove_ViaCobra(t *testing.T) {
	configPath := setupMissTestDB(t)

	addCmd := &cobra.Command{}
	err := runWordAdd(addCmd, []string{"CobraRemove", "Replaced"}, configPath)
	require.NoError(t, err)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := NewCommand()
	rootCmd.AddCommand(cmd)
	rootCmd.SetArgs([]string{"word", "remove", "CobraRemove"})

	err = rootCmd.Execute()
	require.NoError(t, err)
}

// --- runWordImport with defaults skipped and include-defaults flag ---

// Suppress json import
var _ = json.Marshal

func TestReplacementDatabaseRejectionAndImportContinuation(t *testing.T) {
	dir := t.TempDir()
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = filepath.Join(dir, "database.sqlite")
	cfg.System.TempDir = filepath.Join(dir, "temp")
	cfg.System.VersionCheckEnabled = false
	cfg.Logging.Output = "stdout"
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, config.Save(cfg, path))
	t.Setenv("JAVINIZER_DB", cfg.Database.DSN)
	deps, err := commandutil.NewDependencies(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, deps.Close()) })
	repo := database.NewWordReplacementRepository(deps.DB)
	require.NoError(t, repo.Upsert(context.Background(), &models.WordReplacement{Original: "protected-fixture", Replacement: "kept"}))
	// SQLite policies reject only the fixture; normal startup seeding is unaffected.
	require.NoError(t, deps.DB.Exec(`CREATE TRIGGER reject_fixture_insert BEFORE INSERT ON word_replacements WHEN NEW.original = 'rejected-fixture' BEGIN SELECT RAISE(ABORT, 'replacement policy'); END`).Error)
	require.NoError(t, deps.DB.Exec(`CREATE TRIGGER reject_fixture_delete BEFORE DELETE ON word_replacements WHEN OLD.original = 'protected-fixture' BEGIN SELECT RAISE(ABORT, 'replacement policy'); END`).Error)
	cmd := &cobra.Command{}
	err = runWordAdd(cmd, []string{"rejected-fixture", "not stored"}, path)
	require.EqualError(t, err, "failed to add word replacement: create word replacement rejected-fixture: replacement policy")
	err = runWordRemove(cmd, []string{"protected-fixture"}, path)
	require.EqualError(t, err, "failed to remove word replacement: delete word replacement protected-fixture: replacement policy")
	kept, err := repo.FindByOriginal(context.Background(), "protected-fixture")
	require.NoError(t, err)
	require.Equal(t, "kept", kept.Replacement)
	input := filepath.Join(dir, "import.json")
	require.NoError(t, os.WriteFile(input, []byte(`[{"original":"rejected-fixture","replacement":"not stored"},{"original":"accepted-fixture","replacement":"stored"}]`), 0600))
	var commandErr error
	output, _ := testutil.CaptureOutput(t, func() { commandErr = runWordImport(cmd, []string{input}, path) })
	require.NoError(t, commandErr)
	require.Contains(t, output, "Imported: 1, Skipped: 0, Errors: 1")
	_, err = repo.FindByOriginal(context.Background(), "rejected-fixture")
	require.True(t, database.IsNotFound(err))
	accepted, err := repo.FindByOriginal(context.Background(), "accepted-fixture")
	require.NoError(t, err)
	require.Equal(t, "stored", accepted.Replacement)
	// Exporting to a directory fails without changing stored mappings.
	err = runWordExport(cmd, []string{dir}, path)
	var pathErr *os.PathError
	require.ErrorAs(t, err, &pathErr)
	require.Equal(t, dir, pathErr.Path)
	require.ErrorContains(t, err, "failed to write file:")
	kept, err = repo.FindByOriginal(context.Background(), "protected-fixture")
	require.NoError(t, err)
	require.Equal(t, "kept", kept.Replacement)
}

// --- runWordImport: with defaults skipped (default word without --include-defaults) ---

// Suppress unused imports
var _ = json.Marshal
var _ = bytes.NewReader
