package initcmd_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/testutil"

	initcmd "github.com/javinizer/javinizer-go/cmd/javinizer/commands/init"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Test helpers

// Tests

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
