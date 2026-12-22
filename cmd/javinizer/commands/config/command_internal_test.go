package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	appconfig "github.com/javinizer/javinizer-go/internal/config"
	_ "github.com/javinizer/javinizer-go/internal/config/migrations"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupLegacyMigration(t *testing.T, version int, stdin string) (string, []byte) {
	t.Helper()
	dir := t.TempDir()
	path, _ := testutil.CreateTestConfig(t, func(cfg *appconfig.Config) { cfg.ConfigVersion = version })
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	t.Setenv("JAVINIZER_CONFIG", path)
	oldCtx := appconfig.GetMigrationContext()
	t.Cleanup(func() { appconfig.SetMigrationContext(oldCtx) })
	inputPath := filepath.Join(dir, "answer")
	require.NoError(t, os.WriteFile(inputPath, []byte(stdin), 0o600))
	input, err := os.Open(inputPath)
	require.NoError(t, err)
	oldStdin := os.Stdin
	os.Stdin = input
	t.Cleanup(func() { os.Stdin = oldStdin; require.NoError(t, input.Close()) })
	return path, before
}

func runConfigMigrate(args ...string) error {
	root := &cobra.Command{Use: "root"}
	root.AddCommand(NewCommand())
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
		p, _ := testutil.CreateTestConfig(t, func(cfg *appconfig.Config) { cfg.ConfigVersion = 1 })
		t.Setenv("JAVINIZER_CONFIG", p)
		stdout, _ := testutil.CaptureOutput(t, func() { require.NoError(t, runConfigMigrate("--dry-run")) })
		for _, want := range []string{"DRY RUN", "Current config version: 1", "Target version:", "Would migrate config", "WARNING"} {
			assert.Contains(t, stdout, want)
		}
	})
	t.Run("invalid config", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", testutil.InvalidConfigPath(t))
		assert.ErrorContains(t, runConfigMigrate(), "failed to load config")
	})
	t.Run("default config path missing", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", "")
		err := runConfigMigrate()
		assert.ErrorContains(t, err, "config file not found")
		assert.ErrorContains(t, err, filepath.Join("configs", "config.yaml"))
	})
}

func TestLegacyMigrationConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name, input, message, wantErr string
		version                       int
		migrate                       bool
	}{
		{"EOF", "", "Migration cancelled (invalid input).", "", 2, false},
		{"declined", "no\n", "Migration cancelled.", "", 2, false},
		{"confirmed", "Y\n", "Migration complete. Please review your settings.", "", 2, true},
		{"unsupported", "y\n", "", "migration failed: no migration from version -1. This version is not supported", -1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, before := setupLegacyMigration(t, tc.version, tc.input)
			var cmdErr error
			output, _ := testutil.CaptureOutput(t, func() { cmdErr = newMigrateCommand().Execute() })
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			backups, err := filepath.Glob(path + ".bak-*")
			require.NoError(t, err)
			if tc.wantErr != "" {
				require.True(t, cmdErr != nil && cmdErr.Error() == tc.wantErr && string(before) == string(after) && len(backups) == 0)
				return
			}
			require.True(t, cmdErr == nil)
			require.Contains(t, output, tc.message)
			if !tc.migrate {
				require.True(t, string(before) == string(after) && len(backups) == 0)
				return
			}
			require.Len(t, backups, 1)
			backup, err := os.ReadFile(backups[0])
			require.True(t, err == nil && string(before) == string(backup))
			migrated, err := appconfig.Load(path)
			require.True(t, err == nil && migrated.ConfigVersion == appconfig.CurrentConfigVersion && string(before) != string(after))
			require.Contains(t, output, "Backup created: "+backups[0])
		})
	}
}

func TestMigrationSaveRefusesOwnedLockObstruction(t *testing.T) {
	path, before := setupLegacyMigration(t, 2, "y\n")
	root := filepath.Dir(path)
	lockPath := path + ".lock"
	require.NoError(t, os.Mkdir(lockPath, 0o700))
	markerPath := filepath.Join(lockPath, "owned-marker")
	require.NoError(t, os.WriteFile(markerPath, []byte("preserve me"), 0o600))
	lockBefore, err := os.Stat(lockPath)
	require.NoError(t, err)
	var cmdErr error
	output, _ := testutil.CaptureOutput(t, func() {
		cmd := NewCommand()
		cmd.SetArgs([]string{"migrate"})
		cmdErr = cmd.Execute()
	})
	for _, want := range []string{"failed to save migrated config:", "config lock", lockPath} {
		require.ErrorContains(t, cmdErr, want)
	}
	if runtime.GOOS == "linux" {
		require.EqualError(t, cmdErr, "failed to save migrated config: timed out waiting for config lock: "+lockPath)
	}
	assert.NotContains(t, output, "Config migrated to version")
	assert.NotContains(t, output, "Migration complete.")
	after, err := os.ReadFile(path)
	require.True(t, err == nil && string(before) == string(after))
	loaded, err := appconfig.Load(path)
	require.True(t, err == nil && loaded.ConfigVersion == 2)
	backups, err := filepath.Glob(path + ".bak-*")
	require.True(t, err == nil && len(backups) == 1)
	backup, err := os.ReadFile(backups[0])
	require.True(t, err == nil && string(before) == string(backup))
	require.Contains(t, output, "Backup created: "+backups[0])
	lockAfter, err := os.Stat(lockPath)
	require.True(t, err == nil && lockAfter.IsDir() && os.SameFile(lockBefore, lockAfter))
	marker, err := os.ReadFile(markerPath)
	require.True(t, err == nil && string(marker) == "preserve me")
	entries, err := os.ReadDir(lockPath)
	require.True(t, err == nil && len(entries) == 1)
	staged, err := filepath.Glob(filepath.Join(root, ".config.yaml.tmp-*"))
	require.True(t, err == nil && len(staged) == 0)
}
