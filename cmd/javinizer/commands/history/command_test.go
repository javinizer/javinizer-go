package history_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/testutil"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/history"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupHistoryTestDB(t *testing.T) (configPath string, dbPath string) {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath = filepath.Join(tmpDir, "data", "test.db")

	err := os.MkdirAll(filepath.Dir(dbPath), 0755)
	require.NoError(t, err)

	testCfg := config.DefaultConfig(nil, nil)
	testCfg.Database.DSN = dbPath
	configPath = filepath.Join(tmpDir, "config.yaml")
	err = config.Save(testCfg, configPath)
	require.NoError(t, err)

	db, err := database.New(&database.Config{Type: testCfg.Database.Type, DSN: testCfg.Database.DSN, LogLevel: testCfg.Database.LogLevel})
	require.NoError(t, err)
	err = db.RunMigrationsOnStartup(context.Background())
	require.NoError(t, err)
	_ = db.Close()

	return configPath, dbPath
}

func createHistory(movieID string, op models.HistoryOperation, origPath, newPath string, status models.HistoryStatus, errMsg string, dryRun bool) *models.History {
	return &models.History{
		MovieID:      movieID,
		Operation:    op,
		OriginalPath: origPath,
		NewPath:      newPath,
		Status:       status,
		ErrorMessage: errMsg,
		DryRun:       dryRun,
		CreatedAt:    time.Now().UTC(),
	}
}

func TestRunHistoryList_DryRunFlag(t *testing.T) {
	configPath, _ := setupHistoryTestDB(t)

	cfg, err := config.Load(configPath)
	require.NoError(t, err)

	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	defer func() {
		_ = db.Close()
	}()

	repo := database.NewHistoryRepository(db)
	ctx := context.Background()
	require.NoError(t, repo.Create(ctx, createHistory("IPX-001", models.HistoryOpOrganize, "/src", "/dest", models.HistoryStatusSuccess, "", true)))

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")

	cmd := history.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"history", "list"})

	stdout, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, stdout, "IPX-001")
	assert.Contains(t, stdout, "✓")
}

func TestRunHistoryClean_NoRecords(t *testing.T) {
	configPath, _ := setupHistoryTestDB(t)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")

	cmd := history.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"history", "clean"})

	stdout, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, stdout, "No records older than 30 days found")
}

func TestRunHistoryMovie_AllFields(t *testing.T) {
	configPath, _ := setupHistoryTestDB(t)

	cfg, err := config.Load(configPath)
	require.NoError(t, err)

	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	defer func() {
		_ = db.Close()
	}()

	repo := database.NewHistoryRepository(db)
	ctx := context.Background()
	err = repo.Create(ctx, createHistory("IPX-123", models.HistoryOpOrganize, "/old/path/file.mp4", "/new/path/file.mp4", models.HistoryStatusSuccess, "", true))
	require.NoError(t, err)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")

	cmd := history.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"history", "movie", "IPX-123"})

	stdout, _ := testutil.CaptureOutput(t, func() {
		err = rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, stdout, "=== History for IPX-123 ===")
	assert.Contains(t, stdout, "organize")
	assert.Contains(t, stdout, "From: /old/path/file.mp4")
	assert.Contains(t, stdout, "To:   /new/path/file.mp4")
	assert.Contains(t, stdout, "(Dry Run)")
}

func TestRunHistoryMovie_FailedStatus(t *testing.T) {
	configPath, _ := setupHistoryTestDB(t)

	cfg, err := config.Load(configPath)
	require.NoError(t, err)

	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	defer func() {
		_ = db.Close()
	}()

	repo := database.NewHistoryRepository(db)
	ctx := context.Background()
	err = repo.Create(ctx, createHistory("IPX-123", models.HistoryOpOrganize, "/old/path", "/new/path", models.HistoryStatusFailed, "Test error", false))
	require.NoError(t, err)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")

	cmd := history.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"history", "movie", "IPX-123"})

	stdout, _ := testutil.CaptureOutput(t, func() {
		err = rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, stdout, "❌")
	assert.Contains(t, stdout, "Error: Test error")
}

func TestRunHistoryStats_EmptyDatabase(t *testing.T) {
	configPath, _ := setupHistoryTestDB(t)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")

	cmd := history.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"history", "stats"})

	stdout, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, stdout, "Total Operations: 0")
}
