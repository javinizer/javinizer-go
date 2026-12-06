package scrape

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
)

func TestScrapeJSON_ExplicitConfigOverridesJavinizerConfigEnv(t *testing.T) {
	tmpDir := t.TempDir()
	envPath := filepath.Join(tmpDir, "broken-env.yaml")
	flagPath := filepath.Join(tmpDir, "valid-flag.yaml")

	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = filepath.Join(tmpDir, "test.db")
	cfg.Logging.Output = "stderr"
	require.NoError(t, config.Save(cfg, flagPath))
	t.Setenv("JAVINIZER_CONFIG", envPath)

	var out bytes.Buffer
	root := &cobra.Command{Use: "root"}
	root.PersistentFlags().String("config", "configs/config.yaml", "config")
	root.AddCommand(NewCommand())
	root.SetOut(&out)
	root.SetArgs([]string{"--config", flagPath, "scrape", "--output", "json", "--scrapers", "nonexistent", "IPX-123"})

	err := root.Execute()
	require.Error(t, err)

	var env map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &env))
	errObj, _ := env["error"].(map[string]any)
	msg, _ := errObj["message"].(string)
	assert.NotContains(t, msg, envPath)
}
