package api_test

import (
	"os"
	"path/filepath"
	"testing"

	api "github.com/javinizer/javinizer-go/cmd/javinizer/commands/api"
	"github.com/javinizer/javinizer-go/internal/scraper"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/require"
)

func init() { scraper.RegisterAll(scraperutil.NewScraperRegistry()) }

func TestRun_E2EAuthRateLimitDisabled(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.yaml")
	content := "config_version: 3\ndatabase:\n  dsn: \":memory:\"\n  type: sqlite\nserver:\n  host: localhost\n  port: 8080\nsystem:\n  temp_dir: " + tmpDir + "\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(content), 0o644))
	t.Setenv("JAVINIZER_E2E_AUTH", "true")
	deps, _, err := api.Run(api.NewCommand(), cfgPath, "", 0)
	require.NoError(t, err)
	require.NotNil(t, deps)
	defer func() { _ = deps.CoreDeps.DB.Close() }()
}
