package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
)

func TestMigrateCommand_HonorsExplicitConfigFlagOverEnv(t *testing.T) {
	tmpDir := t.TempDir()
	envPath := filepath.Join(tmpDir, "env-missing.yaml")
	flagPath := filepath.Join(tmpDir, "explicit.yaml")

	cfg := config.DefaultConfig(nil, nil)
	cfg.ConfigVersion = config.CurrentConfigVersion
	require.NoError(t, config.Save(cfg, flagPath))
	t.Setenv("JAVINIZER_CONFIG", envPath)

	root := &cobra.Command{Use: "root"}
	root.PersistentFlags().String("config", "configs/config.yaml", "config")
	root.AddCommand(NewCommand())
	root.SetArgs([]string{"--config", flagPath, "config", "migrate", "--dry-run"})

	require.NoError(t, root.Execute())

	_, err := os.Stat(envPath)
	assert.ErrorIs(t, err, os.ErrNotExist)
}
