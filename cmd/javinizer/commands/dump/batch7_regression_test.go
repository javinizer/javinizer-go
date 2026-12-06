package dump

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
)

func TestDumpStatus_HonorsDumpPathAndConfigEnvOverrides(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "env-config.yaml")
	cfg := config.DefaultConfig(nil, nil)
	cfg.Metadata.R18DevDump.Path = filepath.Join(tmpDir, "config-dump.db")
	require.NoError(t, config.Save(cfg, cfgPath))

	overrideDump := filepath.Join(tmpDir, "override-dump.db")
	t.Setenv("JAVINIZER_CONFIG", cfgPath)
	t.Setenv("JAVINIZER_R18DEV_DUMP_PATH", overrideDump)

	var out bytes.Buffer
	root := &cobra.Command{Use: "root"}
	root.PersistentFlags().String("config", "configs/config.yaml", "config")
	root.AddCommand(NewCommand())
	root.SetOut(&out)
	root.SetArgs([]string{"dump", "status"})

	require.NoError(t, root.Execute())
	assert.Contains(t, out.String(), overrideDump)
}
