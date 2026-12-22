package initcmd_test

import (
	"os"
	"path/filepath"
	"testing"

	initcmd "github.com/javinizer/javinizer-go/cmd/javinizer/commands/init"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunInit_DirectoryCreation(t *testing.T) {
	dir := t.TempDir()
	cfgPath, dataDir := filepath.Join(dir, "config.yaml"), filepath.Join(dir, "data")
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = filepath.Join(dataDir, "javinizer.db")
	require.NoError(t, config.Save(cfg, cfgPath))
	root := &cobra.Command{Use: "root"}
	root.PersistentFlags().String("config", cfgPath, "config file")
	root.AddCommand(initcmd.NewCommand())
	root.SetArgs([]string{"init"})
	stdout, _ := testutil.CaptureOutput(t, func() { require.NoError(t, root.Execute()) })
	info, err := os.Stat(dataDir)
	require.NoError(t, err)
	assert.True(t, info.IsDir())
	assert.Contains(t, stdout, "Created data directory")
	assert.Contains(t, stdout, dataDir)
}
