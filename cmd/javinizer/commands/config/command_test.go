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

func runConfigMigrate(args ...string) error {
	root := &cobra.Command{Use: "root"}
	root.AddCommand(configcmd.NewCommand())
	root.SetArgs(append([]string{"config", "migrate"}, args...))
	return root.Execute()
}

func TestMigrateCommand_Cases(t *testing.T) {
	t.Run("current version no-op", func(t *testing.T) {
		p, _ := testutil.CreateTestConfig(t, nil)
		t.Setenv("JAVINIZER_CONFIG", p)
		require.NoError(t, runConfigMigrate())
	})
	t.Run("dry run", func(t *testing.T) {
		p, _ := testutil.CreateTestConfig(t, func(cfg *config.Config) { cfg.ConfigVersion = 1 })
		t.Setenv("JAVINIZER_CONFIG", p)
		stdout, _ := testutil.CaptureOutput(t, func() { require.NoError(t, runConfigMigrate("--dry-run")) })
		for _, want := range []string{"DRY RUN", "Current config version: 1", "Target version:", "Would migrate config", "WARNING"} {
			assert.Contains(t, stdout, want)
		}
	})
	t.Run("invalid config", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(p, []byte("invalid: yaml: content: ["), 0o644))
		t.Setenv("JAVINIZER_CONFIG", p)
		err := runConfigMigrate()
		assert.ErrorContains(t, err, "failed to load config")
	})
	t.Run("default config path missing", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", "")
		err := runConfigMigrate()
		assert.ErrorContains(t, err, "config file not found")
		assert.ErrorContains(t, err, filepath.Join("configs", "config.yaml"))
	})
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
	require.NoError(t, os.Mkdir(lockPath, 0o700))
	markerPath := filepath.Join(lockPath, "owned-marker")
	require.NoError(t, os.WriteFile(markerPath, []byte("preserve me"), 0o600))
	lockBefore, err := os.Stat(lockPath)
	require.NoError(t, err)

	t.Setenv("JAVINIZER_CONFIG", path)
	oldCtx := config.GetMigrationContext()
	t.Cleanup(func() { config.SetMigrationContext(oldCtx) })
	answerPath := filepath.Join(root, "answer")
	require.NoError(t, os.WriteFile(answerPath, []byte("y\n"), 0o600))
	answer, err := os.Open(answerPath)
	require.NoError(t, err)
	oldStdin := os.Stdin
	os.Stdin = answer
	t.Cleanup(func() { os.Stdin = oldStdin; require.NoError(t, answer.Close()) })

	var cmdErr error
	output, _ := testutil.CaptureOutput(t, func() {
		cmd := configcmd.NewCommand()
		cmd.SetArgs([]string{"migrate"})
		cmdErr = cmd.Execute()
	})
	require.ErrorContains(t, cmdErr, "failed to save migrated config:")
	require.ErrorContains(t, cmdErr, "config lock")
	require.ErrorContains(t, cmdErr, lockPath)
	if runtime.GOOS == "linux" {
		require.EqualError(t, cmdErr, "failed to save migrated config: timed out waiting for config lock: "+lockPath)
	}
	require.NotContains(t, output, "Config migrated to version")
	require.NotContains(t, output, "Migration complete.")
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, before, after)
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
	require.True(t, os.SameFile(lockBefore, lockAfter))
	marker, err := os.ReadFile(markerPath)
	require.NoError(t, err)
	require.Equal(t, "preserve me", string(marker))
	entries, err := os.ReadDir(lockPath)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	staged, err := filepath.Glob(filepath.Join(root, ".config.yaml.tmp-*"))
	require.NoError(t, err)
	require.Empty(t, staged)
}
