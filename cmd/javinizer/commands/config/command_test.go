package config_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	configcmd "github.com/javinizer/javinizer-go/cmd/javinizer/commands/config"
	"github.com/javinizer/javinizer-go/internal/config"
	_ "github.com/javinizer/javinizer-go/internal/config/migrations"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMigrateCommand_CurrentVersionNoOp(t *testing.T) {
	configPath, _ := testutil.CreateTestConfig(t, nil)

	t.Setenv("JAVINIZER_CONFIG", configPath)

	rootCmd := &cobra.Command{Use: "root"}
	configCmd := configcmd.NewCommand()
	rootCmd.AddCommand(configCmd)
	rootCmd.SetArgs([]string{"config", "migrate"})

	// The "already at current version" message is printed via logging.Infof,
	// which may write to a closed pipe when CaptureOutput is used across
	// multiple test runs. Instead, verify the command succeeds without error
	// (the no-op path is the only success path for current-version configs).
	err := rootCmd.Execute()
	require.NoError(t, err, "Migrate should succeed as a no-op for current-version config")
}

func TestMigrateCommand_DryRun(t *testing.T) {
	configPath, _ := testutil.CreateTestConfig(t, func(cfg *config.Config) {
		cfg.ConfigVersion = 1
	})

	t.Setenv("JAVINIZER_CONFIG", configPath)

	rootCmd := &cobra.Command{Use: "root"}
	configCmd := configcmd.NewCommand()
	rootCmd.AddCommand(configCmd)
	rootCmd.SetArgs([]string{"config", "migrate", "--dry-run"})

	stdout, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, stdout, "DRY RUN")
	assert.Contains(t, stdout, "Current config version: 1")
	assert.Contains(t, stdout, "Target version:")
	assert.Contains(t, stdout, "Would migrate config")
	assert.Contains(t, stdout, "WARNING")
}

func TestMigrateCommand_InvalidConfig(t *testing.T) {
	tmpDir := t.TempDir()
	invalidConfigPath := filepath.Join(tmpDir, "config.yaml")
	err := os.WriteFile(invalidConfigPath, []byte("invalid: yaml: content: ["), 0644)
	require.NoError(t, err)

	t.Setenv("JAVINIZER_CONFIG", invalidConfigPath)

	rootCmd := &cobra.Command{Use: "root"}
	configCmd := configcmd.NewCommand()
	rootCmd.AddCommand(configCmd)
	rootCmd.SetArgs([]string{"config", "migrate"})

	err = rootCmd.Execute()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to load config")
}

func TestMigrateCommand_DefaultConfigPath(t *testing.T) {
	t.Setenv("JAVINIZER_CONFIG", "")

	rootCmd := &cobra.Command{Use: "root"}
	configCmd := configcmd.NewCommand()
	rootCmd.AddCommand(configCmd)
	rootCmd.SetArgs([]string{"config", "migrate"})

	err := rootCmd.Execute()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "config file not found")
	assert.Contains(t, err.Error(), filepath.Join("configs", "config.yaml"))
}

func TestMigrationSaveRefusesOwnedLockObstruction(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "config.yaml")
	cfg := config.DefaultConfig(nil, nil)
	cfg.ConfigVersion = 2
	require.NoError(t, config.Save(cfg, path))
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	loaded, err := config.Load(path)
	require.NoError(t, err)
	require.Equal(t, 2, loaded.ConfigVersion)

	lockPath := path + ".lock"
	require.NoError(t, os.Mkdir(lockPath, 0700))
	markerPath := filepath.Join(lockPath, "owned-marker")
	require.NoError(t, os.WriteFile(markerPath, []byte("preserve me"), 0600))
	lockBefore, err := os.Stat(lockPath)
	require.NoError(t, err)

	t.Setenv("JAVINIZER_CONFIG", path)
	oldContext := config.GetMigrationContext()
	t.Cleanup(func() { config.SetMigrationContext(oldContext) })
	answerPath := filepath.Join(root, "answer")
	require.NoError(t, os.WriteFile(answerPath, []byte("y\n"), 0600))
	answer, err := os.Open(answerPath)
	require.NoError(t, err)
	oldStdin := os.Stdin
	os.Stdin = answer
	t.Cleanup(func() { os.Stdin = oldStdin; require.NoError(t, answer.Close()) })

	var commandErr error
	output, _ := testutil.CaptureOutput(t, func() {
		cmd := configcmd.NewCommand()
		cmd.SetArgs([]string{"migrate"})
		commandErr = cmd.Execute()
	})
	require.ErrorContains(t, commandErr, "failed to save migrated config:")
	require.ErrorContains(t, commandErr, "config lock")
	require.ErrorContains(t, commandErr, lockPath)
	if runtime.GOOS == "linux" {
		require.EqualError(t, commandErr, "failed to save migrated config: timed out waiting for config lock: "+lockPath)
	}
	require.NotContains(t, output, "Config migrated to version")
	require.NotContains(t, output, "Migration complete.")
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, before, after, "failed publication must preserve original config bytes")
	loaded, err = config.Load(path)
	require.NoError(t, err)
	require.Equal(t, 2, loaded.ConfigVersion)
	backups, err := filepath.Glob(path + ".bak-*")
	require.NoError(t, err)
	require.Len(t, backups, 1)
	backup, err := os.ReadFile(backups[0])
	require.NoError(t, err)
	require.Equal(t, before, backup)
	require.Contains(t, output, "Backup created: "+backups[0])
	lockAfter, err := os.Stat(lockPath)
	require.NoError(t, err)
	require.True(t, lockAfter.IsDir())
	require.True(t, os.SameFile(lockBefore, lockAfter), "an obstructing directory must not be reaped/replaced")
	marker, err := os.ReadFile(markerPath)
	require.NoError(t, err)
	require.Equal(t, "preserve me", string(marker))
	entries, err := os.ReadDir(lockPath)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	staged, err := filepath.Glob(filepath.Join(root, ".config.yaml.tmp-*"))
	require.NoError(t, err)
	require.Empty(t, staged, "lock refusal must happen before staging a replacement")
}
