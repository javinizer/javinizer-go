package genre_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/genre"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Test helpers

func captureOutput(t *testing.T, fn func()) (string, string) {
	t.Helper()

	oldStdout := os.Stdout
	oldStderr := os.Stderr
	defer func() {
		os.Stdout = oldStdout
		os.Stderr = oldStderr
	}()

	rOut, wOut, _ := os.Pipe()
	rErr, wErr, _ := os.Pipe()
	os.Stdout = wOut
	os.Stderr = wErr

	outC := make(chan string)
	errC := make(chan string)

	go func() {
		var buf bytes.Buffer
		_, _ = io.Copy(&buf, rOut)
		outC <- buf.String()
	}()

	go func() {
		var buf bytes.Buffer
		_, _ = io.Copy(&buf, rErr)
		errC <- buf.String()
	}()

	fn()

	require.NoError(t, wOut.Close())
	require.NoError(t, wErr.Close())

	return <-outC, <-errC
}

func setupGenreTestDB(t *testing.T) (configPath string, dbPath string) {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath = filepath.Join(tmpDir, "data", "test.db")

	// Ensure database directory exists
	err := os.MkdirAll(filepath.Dir(dbPath), 0755)
	require.NoError(t, err)

	// Create test config
	testCfg := config.DefaultConfig(nil, nil)
	testCfg.Database.DSN = dbPath
	configPath = filepath.Join(tmpDir, "config.yaml")
	err = config.Save(testCfg, configPath)
	require.NoError(t, err)

	// Initialize database with migrations to ensure it exists
	db, err := database.New(&database.Config{Type: testCfg.Database.Type, DSN: testCfg.Database.DSN, LogLevel: testCfg.Database.LogLevel})
	require.NoError(t, err)
	err = db.RunMigrationsOnStartup(context.Background())
	require.NoError(t, err)
	require.NoError(t, db.Close())

	return configPath, dbPath
}

// Tests

// TestRunGenreAdd_Success verifies adding a genre replacement
func TestRunGenreAdd_Success(t *testing.T) {
	configPath, _ := setupGenreTestDB(t)

	// Set up root command with persistent flag
	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")

	cmd := genre.NewCommand()
	rootCmd.AddCommand(cmd)

	// Execute the genre add subcommand
	rootCmd.SetArgs([]string{"genre", "add", "ドラマ", "Drama"})

	stdout, _ := captureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	// Verify success message
	assert.Contains(t, stdout, "Genre replacement added")
	assert.Contains(t, stdout, "ドラマ")
	assert.Contains(t, stdout, "Drama")

	// Verify in database
	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	defer func() {
		_ = db.Close()
	}()

	var replacement models.GenreReplacement
	err = db.DB.Where("original = ?", "ドラマ").First(&replacement).Error
	require.NoError(t, err)
	assert.Equal(t, "Drama", replacement.Replacement)
}

// TestRunGenreAdd_MultipleReplacements verifies adding multiple genre replacements
func TestRunGenreAdd_MultipleReplacements(t *testing.T) {
	configPath, _ := setupGenreTestDB(t)

	// Set up root command with persistent flag
	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")

	cmd := genre.NewCommand()
	rootCmd.AddCommand(cmd)

	// Add first replacement
	rootCmd.SetArgs([]string{"genre", "add", "ドラマ", "Drama"})
	stdout1, _ := captureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})
	assert.Contains(t, stdout1, "Genre replacement added")

	// Reset command for second execution
	rootCmd2 := &cobra.Command{Use: "root"}
	rootCmd2.PersistentFlags().String("config", configPath, "config file")
	cmd2 := genre.NewCommand()
	rootCmd2.AddCommand(cmd2)

	// Add second replacement
	rootCmd2.SetArgs([]string{"genre", "add", "アクション", "Action"})
	stdout2, _ := captureOutput(t, func() {
		err := rootCmd2.Execute()
		require.NoError(t, err)
	})
	assert.Contains(t, stdout2, "Genre replacement added")

	// Reset command for third execution
	rootCmd3 := &cobra.Command{Use: "root"}
	rootCmd3.PersistentFlags().String("config", configPath, "config file")
	cmd3 := genre.NewCommand()
	rootCmd3.AddCommand(cmd3)

	// Add third replacement
	rootCmd3.SetArgs([]string{"genre", "add", "コメディ", "Comedy"})
	stdout3, _ := captureOutput(t, func() {
		err := rootCmd3.Execute()
		require.NoError(t, err)
	})
	assert.Contains(t, stdout3, "Genre replacement added")

	// Verify all in database
	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	defer func() {
		_ = db.Close()
	}()

	repo := database.NewGenreReplacementRepository(db)
	replacements, err := repo.List(context.TODO())
	require.NoError(t, err)
	assert.Equal(t, 3, len(replacements))

	// Verify specific entries
	originalToReplacement := make(map[string]string)
	for _, r := range replacements {
		originalToReplacement[r.Original] = r.Replacement
	}

	assert.Equal(t, "Drama", originalToReplacement["ドラマ"])
	assert.Equal(t, "Action", originalToReplacement["アクション"])
	assert.Equal(t, "Comedy", originalToReplacement["コメディ"])
}

// TestRunGenreAdd_Duplicate verifies that duplicate entries are handled (upsert behavior)
func TestRunGenreAdd_Duplicate(t *testing.T) {
	configPath, _ := setupGenreTestDB(t)

	// Set up root command with persistent flag
	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")

	cmd := genre.NewCommand()
	rootCmd.AddCommand(cmd)

	// Add first time
	rootCmd.SetArgs([]string{"genre", "add", "ドラマ", "Drama"})
	stdout1, _ := captureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})
	assert.Contains(t, stdout1, "Genre replacement added")

	// Reset command for second execution
	rootCmd2 := &cobra.Command{Use: "root"}
	rootCmd2.PersistentFlags().String("config", configPath, "config file")
	cmd2 := genre.NewCommand()
	rootCmd2.AddCommand(cmd2)

	// Add again with different replacement (should update)
	rootCmd2.SetArgs([]string{"genre", "add", "ドラマ", "Story"})
	stdout2, _ := captureOutput(t, func() {
		err := rootCmd2.Execute()
		require.NoError(t, err)
	})
	assert.Contains(t, stdout2, "Genre replacement added")

	// Verify updated in database
	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	var replacement models.GenreReplacement
	err = db.DB.Where("original = ?", "ドラマ").First(&replacement).Error
	require.NoError(t, err)
	assert.Equal(t, "Story", replacement.Replacement, "replacement should be updated")

	// Verify only one entry exists (not duplicated)
	repo := database.NewGenreReplacementRepository(db)
	replacements, err := repo.List(context.TODO())
	require.NoError(t, err)
	assert.Equal(t, 1, len(replacements), "should have exactly one entry")
}

// TestRunGenreList_Success verifies listing genre replacements
func TestRunGenreList_Success(t *testing.T) {
	configPath, _ := setupGenreTestDB(t)

	// Add some test data first
	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := genre.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"genre", "add", "ドラマ", "Drama"})
	captureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	rootCmd2 := &cobra.Command{Use: "root"}
	rootCmd2.PersistentFlags().String("config", configPath, "config file")
	cmd2 := genre.NewCommand()
	rootCmd2.AddCommand(cmd2)

	rootCmd2.SetArgs([]string{"genre", "add", "アクション", "Action"})
	captureOutput(t, func() {
		err := rootCmd2.Execute()
		require.NoError(t, err)
	})

	// List all replacements
	rootCmd3 := &cobra.Command{Use: "root"}
	rootCmd3.PersistentFlags().String("config", configPath, "config file")
	cmd3 := genre.NewCommand()
	rootCmd3.AddCommand(cmd3)

	rootCmd3.SetArgs([]string{"genre", "list"})
	stdout, _ := captureOutput(t, func() {
		err := rootCmd3.Execute()
		require.NoError(t, err)
	})

	// Verify output format
	assert.Contains(t, stdout, "=== Genre Replacements ===")
	assert.Contains(t, stdout, "Original")
	assert.Contains(t, stdout, "Replacement")
	assert.Contains(t, stdout, "ドラマ")
	assert.Contains(t, stdout, "Drama")
	assert.Contains(t, stdout, "アクション")
	assert.Contains(t, stdout, "Action")
	assert.Contains(t, stdout, "Total: 2 replacements")
}

// TestRunGenreList_Empty verifies listing with no genre replacements
func TestRunGenreList_Empty(t *testing.T) {
	configPath, _ := setupGenreTestDB(t)

	// Set up root command with persistent flag
	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")

	cmd := genre.NewCommand()
	rootCmd.AddCommand(cmd)

	// Execute the genre list subcommand
	rootCmd.SetArgs([]string{"genre", "list"})

	stdout, _ := captureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	// Verify empty message
	assert.Contains(t, stdout, "No genre replacements configured")
	assert.NotContains(t, stdout, "===")
	assert.NotContains(t, stdout, "Total:")
}

// TestRunGenreRemove_Success verifies removing a genre replacement
func TestRunGenreRemove_Success(t *testing.T) {
	configPath, _ := setupGenreTestDB(t)

	// Add a replacement first
	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := genre.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"genre", "add", "ドラマ", "Drama"})
	captureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	// Verify it exists
	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	var replacement models.GenreReplacement
	err = db.DB.Where("original = ?", "ドラマ").First(&replacement).Error
	require.NoError(t, err)

	// Remove it
	rootCmd2 := &cobra.Command{Use: "root"}
	rootCmd2.PersistentFlags().String("config", configPath, "config file")
	cmd2 := genre.NewCommand()
	rootCmd2.AddCommand(cmd2)

	rootCmd2.SetArgs([]string{"genre", "remove", "ドラマ"})
	stdout, _ := captureOutput(t, func() {
		err := rootCmd2.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, stdout, "Genre replacement removed")
	assert.Contains(t, stdout, "ドラマ")

	// Verify it's gone from database
	err = db.DB.Where("original = ?", "ドラマ").First(&replacement).Error
	assert.Error(t, err, "should not find removed replacement")
}

func TestRunGenreExport_WithData(t *testing.T) {
	configPath, _ := setupGenreTestDB(t)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := genre.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"genre", "add", "ドラマ", "Drama"})
	captureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	rootCmd2 := &cobra.Command{Use: "root"}
	rootCmd2.PersistentFlags().String("config", configPath, "config file")
	cmd2 := genre.NewCommand()
	rootCmd2.AddCommand(cmd2)

	rootCmd2.SetArgs([]string{"genre", "add", "アクション", "Action"})
	captureOutput(t, func() {
		err := rootCmd2.Execute()
		require.NoError(t, err)
	})

	rootCmd3 := &cobra.Command{Use: "root"}
	rootCmd3.PersistentFlags().String("config", configPath, "config file")
	cmd3 := genre.NewCommand()
	rootCmd3.AddCommand(cmd3)

	rootCmd3.SetArgs([]string{"genre", "export"})
	stdout, stderr := captureOutput(t, func() {
		err := rootCmd3.Execute()
		require.NoError(t, err)
	})

	assert.True(t, json.Valid([]byte(stdout)), "stdout must be valid JSON")
	assert.Contains(t, stdout, `"original": "アクション"`)
	assert.Contains(t, stdout, `"replacement": "Action"`)
	assert.Contains(t, stdout, `"original": "ドラマ"`)
	assert.Contains(t, stdout, `"replacement": "Drama"`)
	assert.NotContains(t, stdout, "Exported 2 genre replacement(s)")
	assert.Contains(t, stderr, "Exported 2 genre replacement(s)")
}

func TestRunGenreExport_Empty(t *testing.T) {
	configPath, _ := setupGenreTestDB(t)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := genre.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"genre", "export"})
	stdout, stderr := captureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.True(t, json.Valid([]byte(stdout)), "stdout must be valid JSON")
	assert.Contains(t, stdout, "[]")
	assert.NotContains(t, stdout, "Exported 0 genre replacement(s)")
	assert.Contains(t, stderr, "Exported 0 genre replacement(s)")
}

func TestRunGenreExport_ToFile(t *testing.T) {
	configPath, _ := setupGenreTestDB(t)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := genre.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"genre", "add", "ドラマ", "Drama"})
	captureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	tmpDir := t.TempDir()
	exportPath := filepath.Join(tmpDir, "genres.json")

	rootCmd2 := &cobra.Command{Use: "root"}
	rootCmd2.PersistentFlags().String("config", configPath, "config file")
	cmd2 := genre.NewCommand()
	rootCmd2.AddCommand(cmd2)

	rootCmd2.SetArgs([]string{"genre", "export", exportPath})
	stdout, _ := captureOutput(t, func() {
		err := rootCmd2.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, stdout, "Exported 1 genre replacement(s) to")
	assert.Contains(t, stdout, exportPath)

	fileData, err := os.ReadFile(exportPath)
	require.NoError(t, err)
	assert.Contains(t, string(fileData), `"original": "ドラマ"`)
	assert.Contains(t, string(fileData), `"replacement": "Drama"`)
}

func TestRunGenreImport_Valid(t *testing.T) {
	configPath, _ := setupGenreTestDB(t)

	tmpDir := t.TempDir()
	importPath := filepath.Join(tmpDir, "genres.json")
	importData := []byte(`[
		{"original": "アニメ", "replacement": "Anime"},
		{"original": "ホラー", "replacement": "Horror"}
	]`)
	require.NoError(t, os.WriteFile(importPath, importData, 0644))

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := genre.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"genre", "import", importPath})
	stdout, _ := captureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, stdout, "Imported: 2")
	assert.Contains(t, stdout, "Skipped: 0")
	assert.Contains(t, stdout, "Errors: 0")

	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	repo := database.NewGenreReplacementRepository(db)
	replacements, err := repo.List(context.TODO())
	require.NoError(t, err)
	assert.Equal(t, 2, len(replacements))
}

func TestRunGenreImport_InvalidJSON(t *testing.T) {
	configPath, _ := setupGenreTestDB(t)

	tmpDir := t.TempDir()
	importPath := filepath.Join(tmpDir, "invalid.json")
	require.NoError(t, os.WriteFile(importPath, []byte(`{bad json}`), 0644))

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := genre.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"genre", "import", importPath})

	captureOutput(t, func() {
		err := rootCmd.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to parse JSON")
	})
}

func TestRunGenreImport_EmptyArray(t *testing.T) {
	configPath, _ := setupGenreTestDB(t)

	tmpDir := t.TempDir()
	importPath := filepath.Join(tmpDir, "empty.json")
	require.NoError(t, os.WriteFile(importPath, []byte(`[]`), 0644))

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := genre.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"genre", "import", importPath})

	captureOutput(t, func() {
		err := rootCmd.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no genre replacements found")
	})
}

func TestRunGenreImport_UpsertsExisting(t *testing.T) {
	configPath, _ := setupGenreTestDB(t)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := genre.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"genre", "add", "Drama", "Drama"})
	captureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	tmpDir := t.TempDir()
	importPath := filepath.Join(tmpDir, "update.json")
	importData := []byte(`[
		{"original": "Drama", "replacement": "Drama Updated"},
		{"original": "New", "replacement": "New Genre"}
	]`)
	require.NoError(t, os.WriteFile(importPath, importData, 0644))

	rootCmd2 := &cobra.Command{Use: "root"}
	rootCmd2.PersistentFlags().String("config", configPath, "config file")
	cmd2 := genre.NewCommand()
	rootCmd2.AddCommand(cmd2)

	rootCmd2.SetArgs([]string{"genre", "import", importPath})
	stdout, _ := captureOutput(t, func() {
		err := rootCmd2.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, stdout, "Imported: 2")
	assert.Contains(t, stdout, "Skipped: 0")

	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	updated, err := database.NewGenreReplacementRepository(db).FindByOriginal(context.TODO(), "Drama")
	require.NoError(t, err)
	assert.Equal(t, "Drama Updated", updated.Replacement)
}

func TestRunGenreImport_SkipsIdentical(t *testing.T) {
	configPath, _ := setupGenreTestDB(t)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := genre.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"genre", "add", "Drama", "Drama"})
	captureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	tmpDir := t.TempDir()
	importPath := filepath.Join(tmpDir, "same.json")
	importData := []byte(`[
		{"original": "Drama", "replacement": "Drama"}
	]`)
	require.NoError(t, os.WriteFile(importPath, importData, 0644))

	rootCmd2 := &cobra.Command{Use: "root"}
	rootCmd2.PersistentFlags().String("config", configPath, "config file")
	cmd2 := genre.NewCommand()
	rootCmd2.AddCommand(cmd2)

	rootCmd2.SetArgs([]string{"genre", "import", importPath})
	stdout, _ := captureOutput(t, func() {
		err := rootCmd2.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, stdout, "Imported: 0")
	assert.Contains(t, stdout, "Skipped: 1")
}

func TestGenreExportImport_Roundtrip(t *testing.T) {
	configPath, _ := setupGenreTestDB(t)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := genre.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"genre", "add", "アクション", "Action"})
	captureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	tmpDir := t.TempDir()
	exportPath := filepath.Join(tmpDir, "export.json")

	rootCmd2 := &cobra.Command{Use: "root"}
	rootCmd2.PersistentFlags().String("config", configPath, "config file")
	cmd2 := genre.NewCommand()
	rootCmd2.AddCommand(cmd2)

	rootCmd2.SetArgs([]string{"genre", "export", exportPath})
	captureOutput(t, func() {
		err := rootCmd2.Execute()
		require.NoError(t, err)
	})

	importData, err := os.ReadFile(exportPath)
	require.NoError(t, err)
	assert.Contains(t, string(importData), `"original": "アクション"`)
	assert.Contains(t, string(importData), `"replacement": "Action"`)
}
