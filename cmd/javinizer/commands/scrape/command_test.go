package scrape_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/scrape"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/scraper"
	_ "github.com/javinizer/javinizer-go/internal/scraper/dmm"
	"github.com/javinizer/javinizer-go/internal/scraper/e2emock"
	_ "github.com/javinizer/javinizer-go/internal/scraper/r18dev"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func init() {
	scraper.RegisterAll(scraperutil.NewScraperRegistry())
}

func runRootScrapeCmd(configPath string, args ...string) (string, error) {
	root := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("config", configPath, "config file")
	root.AddCommand(scrape.NewCommand())
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&bytes.Buffer{})
	root.SetArgs(append([]string{"scrape"}, args...))
	err := root.ExecuteContext(context.Background())
	return out.String(), err
}

func setupScrapeProfileConfig(t *testing.T, serverURL string) (string, *database.DB) {
	t.Helper()
	for k, v := range map[string]string{
		"JAVINIZER_E2E_SCRAPERS": "false", "JAVINIZER_DB": "", "JAVINIZER_TEMP_DIR": "",
		"JAVINIZER_R18DEV_DUMP_PATH": "", "JAVINIZER_HOME": t.TempDir(),
	} {
		t.Setenv(k, v)
	}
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
	return configPath, db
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

	configPath, db := setupScrapeProfileConfig(t, server.URL)
	require.NoError(t, database.NewGenreReplacementRepository(db).Create(context.Background(), &models.GenreReplacement{Original: "RawGenre", Replacement: "MappedGenre"}))
	bTrue, sTitle := true, "[PROF] <TITLE>"
	m, err := profile.EncodeModel(&profile.Profile{
		ID: "scrape-prof-1", Slug: "mapped-scrape", Name: "Mapped Scrape", SelectedScrapers: []string{"libredmm"},
		Overrides: profile.ProfileOverrides{Metadata: &profile.MetadataOverride{
			GenreReplacement: &profile.GenreReplacementOverride{Enabled: &bTrue},
			NFO:              &profile.NFOOverride{DisplayTitle: &sTitle},
		}},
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
	for k, v := range map[string]string{"profile": "mapped-scrape", "no-genre-replacement": "true", "force": "true"} {
		require.NoError(t, cmdOverride.Flags().Set(k, v))
	}
	movieNoMap, _, err := scrape.Run(context.Background(), cmdOverride, []string{"GOOD-901"}, configPath, nil)
	require.NoError(t, err)
	require.Len(t, movieNoMap.Genres, 1)
	assert.Equal(t, "RawGenre", movieNoMap.Genres[0].Name)

	cfgBase, err := config.Load(configPath)
	require.NoError(t, err)
	injectedDeps, err := commandutil.NewDependenciesWithOptions(cfgBase, &commandutil.DependenciesOptions{DB: db})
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

	cmdMissing := scrape.NewCommand()
	require.NoError(t, cmdMissing.Flags().Set("profile", "does-not-exist"))
	_, _, err = scrape.Run(context.Background(), cmdMissing, []string{"GOOD-903"}, configPath, injectedDeps)
	require.ErrorIs(t, err, commandutil.ErrProfileNotFound)

	cmdBadCfg := scrape.NewCommand()
	require.NoError(t, cmdBadCfg.Flags().Set("profile", "mapped-scrape"))
	_, _, err = scrape.Run(context.Background(), cmdBadCfg, []string{"GOOD-903"}, testutil.UnreachableConfigPath(t), injectedDeps)
	require.ErrorContains(t, err, "failed to load config")
	_ = injectedDeps.ScraperRegistry.Close()

	t.Run("JAVINIZER_CONFIG env fallback", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", configPath)
		out, err := runRootScrapeCmd("configs/config.yaml", "GOOD-904")
		require.NoError(t, err)
		assert.Contains(t, out, "GOOD-904")
		assert.Contains(t, out, "Original Title")
	})

	jsonOut, err := runRootScrapeCmd(configPath, "GOOD-902", "--output", "json", "--scrapers", "libredmm", "--profile", "mapped-scrape")
	require.NoError(t, err)
	var sr models.ScraperResult
	require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(jsonOut)), &sr))
	assert.Equal(t, "GOOD-902", sr.ID)
	assert.Equal(t, "Original Title", sr.Title)

	errOut, err := runRootScrapeCmd(configPath, "GOOD-902", "--output", "json", "--scrapers", "libredmm", "--profile", "does-not-exist")
	require.Error(t, err)
	assert.Contains(t, errOut, "profile not found")

	cmdMissing2 := scrape.NewCommand()
	require.NoError(t, cmdMissing2.Flags().Set("profile", "does-not-exist"))
	_, _, err = scrape.Run(context.Background(), cmdMissing2, []string{"GOOD-902"}, configPath, nil)
	require.ErrorIs(t, err, commandutil.ErrProfileNotFound)
}

func setupInMemoryScrapeDB(t *testing.T, configYAML string) (string, *config.Config, *database.DB) {
	t.Helper()
	tmpFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(tmpFile, []byte(configYAML), 0o644))
	cfg, err := config.Load(tmpFile)
	require.NoError(t, err)
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return tmpFile, cfg, db
}

func TestRun_CacheHit(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	tmpFile, cfg, db := setupInMemoryScrapeDB(t, "config_version: 3\ndatabase:\n  dsn: \":memory:\"\nscrapers:\n  priority: [\"mock1\", \"mock2\"]\nmetadata:\n  priority:\n    id: [\"mock1\", \"mock2\"]\n    content_id: [\"mock1\", \"mock2\"]\n    title: [\"mock1\", \"mock2\"]\n    description: [\"mock1\", \"mock2\"]\nmatching:\n  extensions: [\".mp4\"]\n  regex_enabled: false\n")
	releaseDate := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	_, err := database.NewMovieRepository(db).Upsert(context.TODO(), &models.Movie{ID: "IPX-123", Title: "Cached Movie", ReleaseDate: &releaseDate, Runtime: 120})
	require.NoError(t, err)

	deps, err := commandutil.NewDependenciesWithOptions(cfg, &commandutil.DependenciesOptions{DB: db, ScraperRegistry: scraperutil.NewScraperRegistry()})
	require.NoError(t, err)
	defer func() { _ = deps.Close() }()

	movie, results, err := scrape.Run(context.Background(), scrape.NewCommand(), []string{"IPX-123"}, tmpFile, deps)
	assert.NoError(t, err)
	require.NotNil(t, movie)
	assert.Equal(t, "IPX-123", movie.ID)
	assert.Equal(t, "Cached Movie", movie.Title)
	assert.Len(t, results, 1)
	assert.NotEmpty(t, results[0].Source)
}

func TestTextScrapeEmptyIDReturnsValidationErrorAndCloses(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	t.Setenv("JAVINIZER_DB", "")
	t.Setenv("JAVINIZER_DATA_DIR", dir)
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = filepath.Join(dir, "movies.db")
	cfg.Scrapers.Priority = []string{e2emock.Name}
	cfg.Metadata.Priority.Priority = []string{e2emock.Name}
	cfg.Metadata.R18DevDump.Enabled = false
	cfg.Metadata.Translation.Enabled = false
	cfg.System.VersionCheckEnabled = false
	configPath := filepath.Join(dir, "config.yaml")
	require.NoError(t, config.Save(cfg, configPath))

	var out bytes.Buffer
	cmd := scrape.NewCommand()
	cmd.Flags().String("config", configPath, "config file")
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{""})
	require.EqualError(t, cmd.ExecuteContext(t.Context()), "scrape called with empty MovieID")
	assert.Empty(t, out.String())
	require.FileExists(t, cfg.Database.DSN)
	_, statErr := os.Stat(cfg.Database.DSN + "-wal")
	assert.True(t, os.IsNotExist(statErr))
}

func TestRun_CacheHit_TranslationHash(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]any{"content": json.RawMessage(`["New Translation Title"]`)}}}})
	}))
	defer server.Close()

	baseCfg := func(baseURL string) string {
		line := ""
		if baseURL != "" {
			line = "\n      base_url: " + baseURL
		}
		return "config_version: 3\ndatabase:\n  dsn: \":memory:\"\nscrapers:\n  priority: [\"mock\"]\nmetadata:\n  translation:\n    enabled: true\n    provider: openai\n    source_language: ja\n    target_language: en\n    fields:\n      title: true\n    openai:\n      model: gpt-4\n      api_key: test-key" + line + "\n  priority:\n    id: [\"mock\"]\n    content_id: [\"mock\"]\n    title: [\"mock\"]\n    description: [\"mock\"]\nmatching:\n  extensions: [\".mp4\"]\n  regex_enabled: false\n"
	}

	for _, tc := range []struct {
		name, contentID, id, oldTitle, wantTitle, baseURL string
		mismatch                                          bool
	}{
		{"hash mismatch", "test001", "TEST-001", "Old Translation", "New Translation Title", server.URL, true},
		{"hash match", "test002", "TEST-002", "Cached Translation", "Cached Translation", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmpFile, cfg, db := setupInMemoryScrapeDB(t, baseCfg(tc.baseURL))
			hash := cfg.Metadata.Translation.SettingsHash()
			if tc.mismatch {
				hash = (&config.TranslationConfig{Provider: "openai", TargetLanguage: "en", OpenAI: config.OpenAITranslationConfig{Model: "gpt-3.5-turbo"}}).SettingsHash()
			}
			require.NoError(t, database.NewMovieRepository(db).Create(context.TODO(), &models.Movie{
				ContentID: tc.contentID, ID: tc.id, Title: "Cached Title",
				Translations: []models.MovieTranslation{{Language: "en", Title: tc.oldTitle, SettingsHash: hash, SourceName: "translation-service"}},
			}))
			deps, err := commandutil.NewDependenciesWithOptions(cfg, &commandutil.DependenciesOptions{DB: db, ScraperRegistry: scraperutil.NewScraperRegistry()})
			require.NoError(t, err)
			defer func() { _ = deps.Close() }()

			movie, results, err := scrape.Run(context.Background(), scrape.NewCommand(), []string{tc.id}, tmpFile, deps)
			require.NoError(t, err)
			require.NotNil(t, movie)
			assert.Len(t, results, 1)
			assert.NotEmpty(t, results[0].Source)
			assert.Len(t, movie.Translations, 1)
			assert.Equal(t, cfg.Metadata.Translation.SettingsHash(), movie.Translations[0].SettingsHash)
			assert.Equal(t, tc.wantTitle, movie.Translations[0].Title)
		})
	}
}
