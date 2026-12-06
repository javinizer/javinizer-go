package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/desktop"
	"github.com/javinizer/javinizer-go/internal/logging"
)

func TestInitConfig_ExplicitConfigFlagBeatsJAVINIZER_CONFIG(t *testing.T) {
	tmpDir := t.TempDir()
	envPath := filepath.Join(tmpDir, "env.yaml")
	flagPath := filepath.Join(tmpDir, "flag.yaml")

	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = filepath.Join(tmpDir, "flag.db")
	cfg.Logging.Output = "stdout"
	require.NoError(t, config.Save(cfg, envPath))
	require.NoError(t, config.Save(cfg, flagPath))

	t.Setenv("JAVINIZER_CONFIG", envPath)

	origCfgFile := cfgFile
	origCmd := currentCmd
	t.Cleanup(func() {
		cfgFile = origCfgFile
		currentCmd = origCmd
		_ = logging.InitLogger(&logging.Config{Level: "info", Format: "text", Output: "stdout"})
	})

	cmd := &cobra.Command{Use: "info"}
	cmd.Flags().String("config", "configs/config.yaml", "config")
	require.NoError(t, cmd.Flags().Set("config", flagPath))

	cfgFile = flagPath
	currentCmd = cmd
	initConfig()

	assert.Equal(t, flagPath, cfgFile)
}

func TestInitConfig_ConfigMigrateDoesNotAutoMigrateLegacyOrCreateMissing(t *testing.T) {
	tmpDir := t.TempDir()
	legacyPath := filepath.Join(tmpDir, "legacy.yaml")
	legacyContent := "config_version: 2\nserver:\n  port: 8765\nscrapers:\n  r18:\n    enabled: true\n"
	require.NoError(t, os.WriteFile(legacyPath, []byte(legacyContent), 0o600))

	parent := &cobra.Command{Use: "config"}
	migrateCmd := &cobra.Command{Use: "migrate"}
	parent.AddCommand(migrateCmd)
	migrateCmd.Flags().String("config", "configs/config.yaml", "config")

	origCfgFile := cfgFile
	origCmd := currentCmd
	t.Cleanup(func() {
		cfgFile = origCfgFile
		currentCmd = origCmd
	})

	t.Run("legacy v2 config is untouched", func(t *testing.T) {
		require.NoError(t, migrateCmd.Flags().Set("config", legacyPath))
		cfgFile = legacyPath
		currentCmd = migrateCmd
		initConfig()

		after, err := os.ReadFile(legacyPath)
		require.NoError(t, err)
		assert.Equal(t, legacyContent, string(after))
		backups, err := filepath.Glob(legacyPath + ".bak-*")
		require.NoError(t, err)
		assert.Empty(t, backups)
	})

	t.Run("missing config is not auto-created", func(t *testing.T) {
		missingPath := filepath.Join(tmpDir, "missing.yaml")
		require.NoError(t, migrateCmd.Flags().Set("config", missingPath))
		cfgFile = missingPath
		currentCmd = migrateCmd
		initConfig()

		_, err := os.Stat(missingPath)
		assert.ErrorIs(t, err, os.ErrNotExist)
	})
}

func TestPersistentPreRun_DesktopHonorsJAVINIZER_CONFIGAndExplicitDefaultFlag(t *testing.T) {
	origBuild := desktop.BuildDesktop
	origCfgFile := cfgFile
	t.Cleanup(func() {
		desktop.BuildDesktop = origBuild
		cfgFile = origCfgFile
	})
	desktop.BuildDesktop = "1"

	t.Run("JAVINIZER_CONFIG skips SetupPortableEnv", func(t *testing.T) {
		envPath := filepath.Join(t.TempDir(), "env-desktop.yaml")
		t.Setenv("JAVINIZER_CONFIG", envPath)
		t.Setenv("JAVINIZER_DB", "")
		t.Setenv("JAVINIZER_LOG_DIR", "")
		cfgFile = "configs/config.yaml"

		cmd := &cobra.Command{Use: "version"}
		cmd.Flags().String("config", "configs/config.yaml", "config")

		rootCmd.PersistentPreRun(cmd, nil)

		got, _ := cmd.Flags().GetString("config")
		assert.Equal(t, envPath, got)
		assert.Empty(t, os.Getenv("JAVINIZER_DB"))
		assert.Empty(t, os.Getenv("JAVINIZER_LOG_DIR"))
	})

	t.Run("explicit default --config flag skips SetupPortableEnv", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", "")
		t.Setenv("JAVINIZER_DB", "")
		t.Setenv("JAVINIZER_LOG_DIR", "")
		cfgFile = "configs/config.yaml"

		cmd := &cobra.Command{Use: "version"}
		cmd.Flags().String("config", "configs/config.yaml", "config")
		require.NoError(t, cmd.Flags().Set("config", "configs/config.yaml"))

		rootCmd.PersistentPreRun(cmd, nil)

		got, _ := cmd.Flags().GetString("config")
		assert.Equal(t, "configs/config.yaml", got)
		assert.Empty(t, os.Getenv("JAVINIZER_DB"))
		assert.Empty(t, os.Getenv("JAVINIZER_LOG_DIR"))
	})
}
