package tui

import (
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
)

func TestConfigureTUILogging_HonorsJavinizerLogDirFallback(t *testing.T) {
	logDir := t.TempDir()
	t.Setenv("JAVINIZER_LOG_DIR", logDir)

	cfg := &config.Config{}
	cfg.Logging.Output = "stdout"

	logCfg := configureTUILogging(cfg, false)
	assert.Equal(t, filepath.Join(logDir, "javinizer-tui.log"), logCfg.Output)
}

func TestResolveConfigPath_RespectsExplicitFlagOverEnv(t *testing.T) {
	t.Setenv("JAVINIZER_CONFIG", "/env/config.yaml")

	cmd := &cobra.Command{Use: "tui"}
	cmd.Flags().String("config", "configs/config.yaml", "config")
	assert.Equal(t, "/env/config.yaml", commandutil.ResolveConfigPath(cmd))

	require.NoError(t, cmd.Flags().Set("config", "/explicit/config.yaml"))
	assert.Equal(t, "/explicit/config.yaml", commandutil.ResolveConfigPath(cmd))
}
