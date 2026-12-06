package initcmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
)

func TestInitCommand_HonorsJavinizerDBAndConfigEnv(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "env-init.yaml")
	diskDB := filepath.Join(tmpDir, "disk.db")
	envDB := filepath.Join(tmpDir, "env-dir", "override.db")

	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = diskDB
	require.NoError(t, config.Save(cfg, cfgPath))

	t.Setenv("JAVINIZER_CONFIG", cfgPath)
	t.Setenv("JAVINIZER_DB", envDB)

	root := &cobra.Command{Use: "root"}
	root.PersistentFlags().String("config", "configs/config.yaml", "config")
	root.AddCommand(NewCommand())
	root.SetArgs([]string{"init"})

	require.NoError(t, root.Execute())

	_, err := os.Stat(envDB)
	assert.NoError(t, err)

	reloaded, err := config.Load(cfgPath)
	require.NoError(t, err)
	assert.Equal(t, diskDB, reloaded.Database.DSN)
}
