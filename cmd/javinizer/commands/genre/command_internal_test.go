package genre

import (
	"context"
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

// setupBoostDB creates a test config + migrated DB for genre coverage boost tests.
func setupBoostDB(t *testing.T) string {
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

// buildGenreRoot creates a cobra root command wired with the genre subcommand.
func buildGenreRoot(configPath string) *cobra.Command {
	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	rootCmd.AddCommand(NewCommand())
	return rootCmd
}

func TestBoost_RunImport_NonexistentFile(t *testing.T) {
	configPath := setupBoostDB(t)

	rootCmd := buildGenreRoot(configPath)
	rootCmd.SetArgs([]string{"genre", "import", "/nonexistent/file.json"})

	err := rootCmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to read file")
}

func TestBoost_RunImport_SkipsIdentical(t *testing.T) {
	configPath := setupBoostDB(t)

	rootCmd := buildGenreRoot(configPath)
	rootCmd.SetArgs([]string{"genre", "add", "Existing", "ExistingValue"})
	err := rootCmd.Execute()
	require.NoError(t, err)

	// Import same entry
	importData := []byte(`[{"original": "Existing", "replacement": "ExistingValue"}]`)
	importPath := filepath.Join(t.TempDir(), "same.json")
	require.NoError(t, os.WriteFile(importPath, importData, 0644))

	rootCmd2 := buildGenreRoot(configPath)
	rootCmd2.SetArgs([]string{"genre", "import", importPath})

	output, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd2.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, output, "Skipped: 1")
	assert.Contains(t, output, "Imported: 0")
}

func TestBoost_RunRemove_InvalidConfig(t *testing.T) {
	rootCmd := &cobra.Command{Use: "root"}
	configPath := testutil.UnreachableConfigPath(t)
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	rootCmd.AddCommand(NewCommand())
	rootCmd.SetArgs([]string{"genre", "remove", "A"})

	err := rootCmd.Execute()
	assert.Error(t, err)
}

// --- JSON round-trip verification for export/import ---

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
	repo := database.NewGenreReplacementRepository(deps.DB)
	require.NoError(t, repo.Upsert(context.Background(), &models.GenreReplacement{Original: "protected-fixture", Replacement: "kept"}))
	// SQLite policies reject only the fixture; normal startup seeding is unaffected.
	require.NoError(t, deps.DB.Exec(`CREATE TRIGGER reject_fixture_insert BEFORE INSERT ON genre_replacements WHEN NEW.original = 'rejected-fixture' BEGIN SELECT RAISE(ABORT, 'replacement policy'); END`).Error)
	require.NoError(t, deps.DB.Exec(`CREATE TRIGGER reject_fixture_delete BEFORE DELETE ON genre_replacements WHEN OLD.original = 'protected-fixture' BEGIN SELECT RAISE(ABORT, 'replacement policy'); END`).Error)
	cmd := &cobra.Command{}
	err = runAdd(cmd, []string{"rejected-fixture", "not stored"}, path)
	require.EqualError(t, err, "failed to add genre replacement: create genre replacement rejected-fixture: replacement policy")
	err = runRemove(cmd, []string{"protected-fixture"}, path)
	require.EqualError(t, err, "failed to remove genre replacement: delete genre replacement protected-fixture: replacement policy")
	kept, err := repo.FindByOriginal(context.Background(), "protected-fixture")
	require.NoError(t, err)
	require.Equal(t, "kept", kept.Replacement)
	input := filepath.Join(dir, "import.json")
	require.NoError(t, os.WriteFile(input, []byte(`[{"original":"rejected-fixture","replacement":"not stored"},{"original":"accepted-fixture","replacement":"stored"}]`), 0600))
	var commandErr error
	output, _ := testutil.CaptureOutput(t, func() { commandErr = runGenreImport(cmd, []string{input}, path) })
	require.NoError(t, commandErr)
	require.Contains(t, output, "Imported: 1, Skipped: 0, Errors: 1")
	_, err = repo.FindByOriginal(context.Background(), "rejected-fixture")
	require.True(t, database.IsNotFound(err))
	accepted, err := repo.FindByOriginal(context.Background(), "accepted-fixture")
	require.NoError(t, err)
	require.Equal(t, "stored", accepted.Replacement)
	// Exporting to a directory fails without changing stored mappings.
	err = runGenreExport(cmd, []string{dir}, path)
	var pathErr *os.PathError
	require.ErrorAs(t, err, &pathErr)
	require.Equal(t, dir, pathErr.Path)
	require.ErrorContains(t, err, "failed to write file:")
	kept, err = repo.FindByOriginal(context.Background(), "protected-fixture")
	require.NoError(t, err)
	require.Equal(t, "kept", kept.Replacement)
}
