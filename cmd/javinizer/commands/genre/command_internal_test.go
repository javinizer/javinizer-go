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

func setupGenreFixture(t *testing.T) (string, *config.Config) {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "data", "test.db")
	require.NoError(t, os.MkdirAll(filepath.Dir(dbPath), 0o755))
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = dbPath
	cfg.System.TempDir = filepath.Join(dir, "temp")
	cfg.System.VersionCheckEnabled = false
	cfg.Logging.Output = "stdout"
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, config.Save(cfg, path))
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	require.NoError(t, db.Close())
	return path, cfg
}

func execGenre(configPath string, args ...string) error {
	root := &cobra.Command{Use: "root"}
	root.PersistentFlags().String("config", configPath, "config file")
	root.AddCommand(NewCommand())
	root.SetArgs(append([]string{"genre"}, args...))
	return root.Execute()
}

func TestGenreCommands_BasicErrorsAndSkip(t *testing.T) {
	path, _ := setupGenreFixture(t)
	require.ErrorContains(t, execGenre(path, "import", "/nonexistent/file.json"), "failed to read file")

	require.NoError(t, execGenre(path, "add", "Existing", "ExistingValue"))
	importPath := filepath.Join(t.TempDir(), "same.json")
	require.NoError(t, os.WriteFile(importPath, []byte(`[{"original":"Existing","replacement":"ExistingValue"}]`), 0o644))
	out, _ := testutil.CaptureOutput(t, func() { require.NoError(t, execGenre(path, "import", importPath)) })
	assert.Contains(t, out, "Skipped: 1")
	assert.Contains(t, out, "Imported: 0")

	assert.Error(t, execGenre(testutil.UnreachableConfigPath(t), "remove", "A"))
}

func TestReplacementDatabaseRejectionAndImportContinuation(t *testing.T) {
	path, cfg := setupGenreFixture(t)
	dir := filepath.Dir(path)
	t.Setenv("JAVINIZER_DB", cfg.Database.DSN)
	deps, err := commandutil.NewDependencies(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, deps.Close()) })
	repo := database.NewGenreReplacementRepository(deps.DB)
	require.NoError(t, repo.Upsert(context.Background(), &models.GenreReplacement{Original: "protected-fixture", Replacement: "kept"}))
	require.NoError(t, deps.DB.Exec(`CREATE TRIGGER reject_fixture_insert BEFORE INSERT ON genre_replacements WHEN NEW.original = 'rejected-fixture' BEGIN SELECT RAISE(ABORT, 'replacement policy'); END`).Error)
	require.NoError(t, deps.DB.Exec(`CREATE TRIGGER reject_fixture_delete BEFORE DELETE ON genre_replacements WHEN OLD.original = 'protected-fixture' BEGIN SELECT RAISE(ABORT, 'replacement policy'); END`).Error)

	cmd := &cobra.Command{}
	require.EqualError(t, runAdd(cmd, []string{"rejected-fixture", "not stored"}, path), "failed to add genre replacement: create genre replacement rejected-fixture: replacement policy")
	require.EqualError(t, runRemove(cmd, []string{"protected-fixture"}, path), "failed to remove genre replacement: delete genre replacement protected-fixture: replacement policy")
	kept, err := repo.FindByOriginal(context.Background(), "protected-fixture")
	require.NoError(t, err)
	require.Equal(t, "kept", kept.Replacement)

	input := filepath.Join(dir, "import.json")
	require.NoError(t, os.WriteFile(input, []byte(`[{"original":"rejected-fixture","replacement":"not stored"},{"original":"accepted-fixture","replacement":"stored"}]`), 0o600))
	var cmdErr error
	output, _ := testutil.CaptureOutput(t, func() { cmdErr = runGenreImport(cmd, []string{input}, path) })
	require.NoError(t, cmdErr)
	require.Contains(t, output, "Imported: 1, Skipped: 0, Errors: 1")
	_, err = repo.FindByOriginal(context.Background(), "rejected-fixture")
	require.True(t, database.IsNotFound(err))
	accepted, err := repo.FindByOriginal(context.Background(), "accepted-fixture")
	require.NoError(t, err)
	require.Equal(t, "stored", accepted.Replacement)

	err = runGenreExport(cmd, []string{dir}, path)
	var pathErr *os.PathError
	require.ErrorAs(t, err, &pathErr)
	require.Equal(t, dir, pathErr.Path)
	require.ErrorContains(t, err, "failed to write file:")
	kept, err = repo.FindByOriginal(context.Background(), "protected-fixture")
	require.NoError(t, err)
	require.Equal(t, "kept", kept.Replacement)
}
