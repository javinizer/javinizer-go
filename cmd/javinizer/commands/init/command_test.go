package initcmd_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/testutil"

	initcmd "github.com/javinizer/javinizer-go/cmd/javinizer/commands/init"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Test helpers

func assertFileExists(t *testing.T, path string) {
	t.Helper()
	_, err := os.Stat(path)
	assert.NoError(t, err, "File should exist: %s", path)
}

// Tests

// TestRunInit_Success verifies that init creates config and database successfully
func TestRunInit_Success(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	dbPath := filepath.Join(tmpDir, "data", "javinizer.db")

	testCfg := config.DefaultConfig(nil, nil)
	testCfg.Database.DSN = dbPath
	err := config.Save(testCfg, configPath)
	require.NoError(t, err)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")

	cmd := initcmd.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"init"})

	stdout, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assertFileExists(t, configPath)

	assertFileExists(t, dbPath)

	assert.Contains(t, stdout, "Initializing Javinizer")
	assert.Contains(t, stdout, "Created data directory")
	assert.Contains(t, stdout, "Initialized database")
	assert.Contains(t, stdout, "Saved configuration")
	assert.Contains(t, stdout, "Initialization complete")
}

// TestRunInit_DatabaseMigrations verifies that all tables are created during initialization
func TestRunInit_DatabaseMigrations(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	dbPath := filepath.Join(tmpDir, "data", "javinizer.db")

	testCfg := config.DefaultConfig(nil, nil)
	testCfg.Database.DSN = dbPath
	err := config.Save(testCfg, configPath)
	require.NoError(t, err)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")

	cmd := initcmd.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"init"})

	testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assertFileExists(t, dbPath)

	cfgLoaded, err := config.Load(configPath)
	require.NoError(t, err)

	// Connect to the created database
	db, err := database.New(&database.Config{Type: cfgLoaded.Database.Type, DSN: cfgLoaded.Database.DSN, LogLevel: cfgLoaded.Database.LogLevel})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	// Verify critical tables exist by attempting to query them
	// If migrations failed, these queries would fail
	var count int64

	err = db.Model(&struct{ ID string }{}).Table("movies").Count(&count).Error
	assert.NoError(t, err, "movies table should exist")

	err = db.Model(&struct{ ID uint }{}).Table("actresses").Count(&count).Error
	assert.NoError(t, err, "actresses table should exist")

	err = db.Model(&struct{ ID uint }{}).Table("genres").Count(&count).Error
	assert.NoError(t, err, "genres table should exist")

	err = db.Model(&struct{ ID uint }{}).Table("genre_replacements").Count(&count).Error
	assert.NoError(t, err, "genre_replacements table should exist")

	err = db.Model(&struct{ ID uint }{}).Table("movie_tags").Count(&count).Error
	assert.NoError(t, err, "movie_tags table should exist")
}

// TestRunInit_DirectoryCreation verifies that necessary directories are created
func TestRunInit_DirectoryCreation(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	dataDir := filepath.Join(tmpDir, "data")
	dbPath := filepath.Join(dataDir, "javinizer.db")

	testCfg := config.DefaultConfig(nil, nil)
	testCfg.Database.DSN = dbPath
	err := config.Save(testCfg, configPath)
	require.NoError(t, err)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")

	cmd := initcmd.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"init"})

	stdout, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	info, err := os.Stat(dataDir)
	require.NoError(t, err, "data directory should exist")
	assert.True(t, info.IsDir(), "data should be a directory")

	assert.Contains(t, stdout, "Created data directory")
	assert.Contains(t, stdout, dataDir)
}

// TestRunInit_ConfigFileContent verifies the created config has valid content
func TestRunInit_ConfigFileContent(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	dbPath := filepath.Join(tmpDir, "data", "javinizer.db")

	testCfg := config.DefaultConfig(nil, nil)
	testCfg.Database.DSN = dbPath
	err := config.Save(testCfg, configPath)
	require.NoError(t, err)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")

	cmd := initcmd.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"init"})

	testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	cfgLoaded, err := config.Load(configPath)
	require.NoError(t, err)

	assert.NotEmpty(t, cfgLoaded.Database.DSN, "database DSN should be set")
	assert.Equal(t, "sqlite", cfgLoaded.Database.Type, "default database type should be sqlite")
	assert.NotEmpty(t, cfgLoaded.Scrapers.Priority, "scraper priority should be set")
	assert.NotEmpty(t, cfgLoaded.Output.Template.FolderFormat, "folder format should be set")
	assert.NotEmpty(t, cfgLoaded.Output.Template.FileFormat, "file format should be set")

	assert.True(t, len(cfgLoaded.Scrapers.Priority) > 0, "should have at least one scraper in priority")
}

// TestRunInit_RepeatedInitialization verifies running init multiple times
func TestRunInit_RepeatedInitialization(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	dbPath := filepath.Join(tmpDir, "data", "javinizer.db")

	testCfg := config.DefaultConfig(nil, nil)
	testCfg.Database.DSN = dbPath
	err := config.Save(testCfg, configPath)
	require.NoError(t, err)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")

	cmd := initcmd.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"init"})

	stdout1, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})
	assert.Contains(t, stdout1, "Initialization complete")

	assertFileExists(t, configPath)

	initialContent, err := os.ReadFile(configPath)
	require.NoError(t, err)

	// Create new command instance for second run
	rootCmd2 := &cobra.Command{Use: "root"}
	rootCmd2.PersistentFlags().String("config", configPath, "config file")

	cmd2 := initcmd.NewCommand()
	rootCmd2.AddCommand(cmd2)

	rootCmd2.SetArgs([]string{"init"})

	stdout2, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd2.Execute()
		require.NoError(t, err)
	})
	assert.Contains(t, stdout2, "Initialization complete")

	assertFileExists(t, configPath)

	// Verify both configs are valid (content should be idempotent)
	assert.NotEmpty(t, initialContent)

	// Both initializations should have created valid configs
	_, err = config.Load(configPath)
	assert.NoError(t, err, "config should be valid after repeated initialization")
}
