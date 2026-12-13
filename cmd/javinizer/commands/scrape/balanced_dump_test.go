package scrape_test

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/scrape"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/r18devdump"
	"github.com/javinizer/javinizer-go/internal/testutil"
)

func TestScrapeJSONBalancedDumpWithoutDVDID(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("JAVINIZER_HOME", dir)
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "false")
	t.Setenv("JAVINIZER_DB", "")
	t.Setenv("JAVINIZER_R18DEV_DUMP_PATH", "")
	dumpPath := filepath.Join(dir, "r18dev.db")
	rows := "COPY public.derived_video (content_id, dvd_id, title_ja, runtime_mins) FROM stdin;\nLuLu00441\t\\N\t日本語タイトル\t144\n\\.\n"
	_, err := r18devdump.Import(t.Context(), strings.NewReader(rows), dumpPath, r18devdump.ImportOptions{RequireAllRows: true})
	require.NoError(t, err)
	cfgPath, _ := testutil.CreateTestConfig(t, func(cfg *config.Config) {
		cfg.Logging.Output = "stderr"
		cfg.Metadata.R18DevDump.Path = dumpPath
		cfg.Metadata.RequiredFields = []string{"title", "runtime"}
		settings := cfg.Scrapers.Override("r18dev")
		settings.Enabled = true
		settings.SetEnabledPresence(true)
		settings.Language = "ja"
	})

	root := &cobra.Command{Use: "javinizer"}
	root.PersistentFlags().String("config", "", "config file")
	root.AddCommand(scrape.NewCommand())
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&bytes.Buffer{})
	root.SetArgs([]string{"--config", cfgPath, "scrape", "LULU-441", "--output", "json", "--scrapers", "r18dev", "--no-scrape-actress"})
	require.NoError(t, root.ExecuteContext(t.Context()), out.String())
	var movie models.ScraperResult
	require.NoError(t, json.Unmarshal(out.Bytes(), &movie))
	require.Equal(t, "LULU-441", movie.ID)
	require.Equal(t, "LuLu00441", movie.ContentID)
	require.Equal(t, "日本語タイトル", movie.Title)
	require.Equal(t, 144, movie.Runtime)
}
