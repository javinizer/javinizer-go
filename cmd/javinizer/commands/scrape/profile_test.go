package scrape_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/scrape"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/scraper"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/testutil"
)

func boolPtrScrape(v bool) *bool    { return &v }
func strPtrScrape(v string) *string { return &v }

func setupScrapeProfileConfig(t *testing.T, serverURL string) (string, *config.Config, *database.DB) {
	t.Helper()
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "false")
	t.Setenv("JAVINIZER_DB", "")
	t.Setenv("JAVINIZER_TEMP_DIR", "")
	t.Setenv("JAVINIZER_R18DEV_DUMP_PATH", "")
	t.Setenv("JAVINIZER_HOME", t.TempDir())

	root := t.TempDir()
	configPath, cfg := testutil.CreateTestConfig(t, func(c *config.Config) {
		c.Database.DSN = filepath.Join(root, "scrape.db")
		c.Database.LogLevel = "silent"
		c.System.TempDir = filepath.Join(root, "temp")
		c.Metadata.R18DevDump.Enabled = false
		c.Metadata.Translation.Enabled = false
		c.Metadata.GenreReplacement.Enabled = false
		reg := scraperutil.NewScraperRegistry()
		scraper.RegisterAll(reg)
		for name := range reg.GetAllDefaults() {
			s := c.Scrapers.Override(name)
			s.Enabled = name == "libredmm"
			s.SetEnabledPresence(true)
		}
		c.Scrapers.Priority = []string{"libredmm"}
		c.Scrapers.Override("libredmm").BaseURL = serverURL
	})

	db, err := commandutil.OpenProfileDB(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return configPath, cfg, db
}

func TestScrapeCommand_ProfileTextAndJSONMode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/v1/movies/") {
			http.NotFound(w, r)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/movies/")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"movie":{"code":"` + id + `","base_code":"` + id + `","title":"Original Title","genres":[{"id":1,"name":"RawGenre"}]}}`))
	}))
	defer server.Close()

	configPath, _, db := setupScrapeProfileConfig(t, server.URL)
	require.NoError(t, database.NewGenreReplacementRepository(db).Create(context.Background(), &models.GenreReplacement{
		Original:    "RawGenre",
		Replacement: "MappedGenre",
	}))
	m, err := profile.EncodeModel(&profile.Profile{
		ID:               "scrape-prof-1",
		Slug:             "mapped-scrape",
		Name:             "Mapped Scrape",
		SelectedScrapers: []string{"libredmm"},
		Overrides: profile.ProfileOverrides{
			Metadata: &profile.MetadataOverride{
				GenreReplacement: &profile.GenreReplacementOverride{
					Enabled: boolPtrScrape(true),
				},
				NFO: &profile.NFOOverride{
					DisplayTitle: strPtrScrape("[PROF] <TITLE>"),
				},
			},
		},
	})
	require.NoError(t, err)
	require.NoError(t, database.NewProfileRepository(db).Create(context.Background(), m))

	cmd := scrape.NewCommand()
	require.NoError(t, cmd.Flags().Set("profile", "mapped-scrape"))
	movie, _, err := scrape.Run(context.Background(), cmd, []string{"GOOD-901"}, configPath, nil)
	require.NoError(t, err)
	require.NotNil(t, movie)
	require.Len(t, movie.Genres, 1)
	assert.Equal(t, "MappedGenre", movie.Genres[0].Name)
	assert.Equal(t, "[PROF] Original Title", movie.DisplayTitle)

	cmdOverride := scrape.NewCommand()
	require.NoError(t, cmdOverride.Flags().Set("profile", "mapped-scrape"))
	require.NoError(t, cmdOverride.Flags().Set("no-genre-replacement", "true"))
	require.NoError(t, cmdOverride.Flags().Set("force", "true"))
	movieNoMap, _, err := scrape.Run(context.Background(), cmdOverride, []string{"GOOD-901"}, configPath, nil)
	require.NoError(t, err)
	require.Len(t, movieNoMap.Genres, 1)
	assert.Equal(t, "RawGenre", movieNoMap.Genres[0].Name)

	cfgBase, err := config.Load(configPath)
	require.NoError(t, err)
	injectedDeps, err := commandutil.NewDependenciesWithOptions(cfgBase, &commandutil.DependenciesOptions{
		DB: db,
	})
	require.NoError(t, err)
	cmdBatch := scrape.NewCommand()
	require.NoError(t, cmdBatch.Flags().Set("profile", "mapped-scrape"))
	require.NoError(t, cmdBatch.Flags().Set("force", "true"))
	batchRes, err := scrape.RunBatch(context.Background(), cmdBatch, []string{"GOOD-903"}, configPath, injectedDeps)
	require.NoError(t, err)
	require.Len(t, batchRes, 1)
	require.NoError(t, batchRes[0].Err)
	require.NotNil(t, batchRes[0].Movie)
	assert.Equal(t, "[PROF] Original Title", batchRes[0].Movie.DisplayTitle)

	cmdInjectedMissing := scrape.NewCommand()
	require.NoError(t, cmdInjectedMissing.Flags().Set("profile", "does-not-exist"))
	_, _, err = scrape.Run(context.Background(), cmdInjectedMissing, []string{"GOOD-903"}, configPath, injectedDeps)
	require.ErrorIs(t, err, commandutil.ErrProfileNotFound)

	cmdInjectedBadCfg := scrape.NewCommand()
	require.NoError(t, cmdInjectedBadCfg.Flags().Set("profile", "mapped-scrape"))
	_, _, err = scrape.Run(context.Background(), cmdInjectedBadCfg, []string{"GOOD-903"}, testutil.UnreachableConfigPath(t), injectedDeps)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to load config")
	_ = injectedDeps.ScraperRegistry.Close()

	t.Run("JAVINIZER_CONFIG env fallback", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", configPath)
		rootEnv := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
		rootEnv.PersistentFlags().String("config", "configs/config.yaml", "config file")
		rootEnv.AddCommand(scrape.NewCommand())
		var envOut bytes.Buffer
		rootEnv.SetOut(&envOut)
		rootEnv.SetErr(&bytes.Buffer{})
		rootEnv.SetArgs([]string{"scrape", "GOOD-904"})
		require.NoError(t, rootEnv.ExecuteContext(context.Background()))
		assert.Contains(t, envOut.String(), "GOOD-904")
		assert.Contains(t, envOut.String(), "Original Title")
	})

	root := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("config", configPath, "config file")
	root.AddCommand(scrape.NewCommand())
	var jsonOut bytes.Buffer
	root.SetOut(&jsonOut)
	root.SetErr(&bytes.Buffer{})
	root.SetArgs([]string{"scrape", "GOOD-902", "--output", "json", "--scrapers", "libredmm", "--profile", "mapped-scrape"})
	require.NoError(t, root.ExecuteContext(context.Background()))
	var sr models.ScraperResult
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(jsonOut.Bytes()), &sr))
	assert.Equal(t, "GOOD-902", sr.ID)
	assert.Equal(t, "Original Title", sr.Title)

	rootMissing := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
	rootMissing.PersistentFlags().String("config", configPath, "config file")
	rootMissing.AddCommand(scrape.NewCommand())
	var errOut bytes.Buffer
	rootMissing.SetOut(&errOut)
	rootMissing.SetErr(&bytes.Buffer{})
	rootMissing.SetArgs([]string{"scrape", "GOOD-902", "--output", "json", "--scrapers", "libredmm", "--profile", "does-not-exist"})
	err = rootMissing.ExecuteContext(context.Background())
	require.Error(t, err)
	assert.Contains(t, errOut.String(), "profile not found")

	cmdMissing := scrape.NewCommand()
	require.NoError(t, cmdMissing.Flags().Set("profile", "does-not-exist"))
	_, _, err = scrape.Run(context.Background(), cmdMissing, []string{"GOOD-902"}, configPath, nil)
	require.ErrorIs(t, err, commandutil.ErrProfileNotFound)
}
