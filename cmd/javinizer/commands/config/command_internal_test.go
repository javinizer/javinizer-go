package config

import (
	"os"
	"path/filepath"
	"testing"

	appconfig "github.com/javinizer/javinizer-go/internal/config"
	_ "github.com/javinizer/javinizer-go/internal/config/migrations"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/stretchr/testify/require"
)

func setupLegacyMigration(t *testing.T, version int, stdin string) (string, []byte) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	cfg := appconfig.DefaultConfig(nil, nil)
	cfg.ConfigVersion = version
	require.NoError(t, appconfig.Save(cfg, path))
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
				require.EqualError(t, cmdErr, tc.wantErr)
				require.Equal(t, before, after)
				require.Empty(t, backups)
				return
			}
			require.NoError(t, cmdErr)
			require.Contains(t, output, tc.message)
			if !tc.migrate {
				require.Equal(t, before, after)
				require.Empty(t, backups)
				return
			}
			require.Len(t, backups, 1)
			backup, err := os.ReadFile(backups[0])
			require.NoError(t, err)
			require.Equal(t, before, backup)
			migrated, err := appconfig.Load(path)
			require.NoError(t, err)
			require.Equal(t, appconfig.CurrentConfigVersion, migrated.ConfigVersion)
			require.NotEqual(t, before, after)
			require.Contains(t, output, "Backup created: "+backups[0])
		})
	}
}
