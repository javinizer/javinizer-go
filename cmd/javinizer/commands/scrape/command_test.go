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
	reg := scraperutil.NewScraperRegistry()
	scraper.RegisterAll(reg)
}

// Tests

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

// MockScraper is a mock scraper for testing
type MockScraper struct {
	name string
	fail bool
}

func NewMockScraper(name string) *MockScraper {
	return &MockScraper{name: name, fail: false}
}

func (m *MockScraper) Name() string {
	return m.name
}

func (m *MockScraper) Search(_ context.Context, id string) (*models.ScraperResult, error) {
	if m.fail {
		return nil, assert.AnError
	}

	releaseDate := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	return &models.ScraperResult{
		ID:          id,
		ContentID:   id,
		Title:       "Test Movie " + id,
		ReleaseDate: &releaseDate,
		Runtime:     120,
		Director:    "Test Director",
		Maker:       "Test Maker",
		Label:       "Test Label",
		Series:      "Test Series",
		Description: "Test description for " + id,
		CoverURL:    "http://test.com/cover.jpg",
		Source:      m.name,
		SourceURL:   "http://test.com/" + id,
	}, nil
}

func (m *MockScraper) GetURL(_ context.Context, id string) (string, error) {
	return "http://test.com/" + id, nil
}

func (m *MockScraper) IsEnabled() bool {
	return true
}

func (m *MockScraper) Close() error {
	return nil
}

func (m *MockScraper) Config() *models.ScraperSettings {
	return &models.ScraperSettings{Enabled: true}
}

// setupTestDB creates a temporary database and config for testing
func setupTestDB(t *testing.T) (string, *database.DB) {
	t.Helper()

	// Create temp config file with in-memory database
	configContent := `
config_version: 3
database:
  dsn: ":memory:"
scrapers:
  priority: ["mock1", "mock2"]
metadata:
  priority:
    id: ["mock1", "mock2"]
    content_id: ["mock1", "mock2"]
    title: ["mock1", "mock2"]
    description: ["mock1", "mock2"]
matching:
  extensions: [".mp4"]
  regex_enabled: false
`
	tmpFile := t.TempDir() + "/config.yaml"
	require.NoError(t, os.WriteFile(tmpFile, []byte(configContent), 0644))

	cfg, err := config.Load(tmpFile)
	require.NoError(t, err)

	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	err = db.RunMigrationsOnStartup(context.Background())
	require.NoError(t, err)

	return tmpFile, db
}

// createTestMovie creates a test movie for database operations
func createTestMovie(id, title string) *models.Movie {
	releaseDate := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	return &models.Movie{
		ID:          id,
		Title:       title,
		ReleaseDate: &releaseDate,
		Runtime:     120,
	}
}

// TestRun_CacheHit tests that Run() returns cached movie without scraping
func TestRun_CacheHit(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}

	configPath, db := setupTestDB(t)
	defer func() { _ = db.Close() }()

	// Pre-populate database with test movie
	movieRepo := database.NewMovieRepository(db)
	cachedMovie := createTestMovie("IPX-123", "Cached Movie")
	_, err := movieRepo.Upsert(context.TODO(), cachedMovie)
	require.NoError(t, err)

	cmd := scrape.NewCommand()

	cfg, err := config.Load(configPath)
	require.NoError(t, err)

	// Create dependencies using Epic 6/8 dependency injection pattern
	// Use NewDependenciesWithOptions() to inject test database and empty registry
	registry := scraperutil.NewScraperRegistry() // Empty registry - no scrapers should be called
	deps, err := commandutil.NewDependenciesWithOptions(cfg, &commandutil.DependenciesOptions{
		DB:              db,
		ScraperRegistry: registry,
	})
	require.NoError(t, err)
	defer func() { _ = deps.Close() }()

	// Run without force refresh - should hit cache
	movie, results, err := scrape.Run(context.Background(), cmd, []string{"IPX-123"}, configPath, deps)

	assert.NoError(t, err)
	assert.NotNil(t, movie)
	assert.Equal(t, "IPX-123", movie.ID)
	assert.Equal(t, "Cached Movie", movie.Title)
	assert.Len(t, results, 1, "Cache hit should return one synthesized scraper result for the source-merge modal")
	assert.NotEmpty(t, results[0].Source, "synthesized result must carry a source label")
}

func textLifecycleConfig(t *testing.T) (string, *config.Config) {
	t.Helper()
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
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, config.Save(cfg, path))
	return path, cfg
}

func TestTextScrapeEmptyIDReturnsValidationErrorAndCloses(t *testing.T) {
	configPath, cfg := textLifecycleConfig(t)
	var out bytes.Buffer
	cmd := scrape.NewCommand()
	cmd.Flags().String("config", configPath, "config file")
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	// Cobra accepts one empty positional argument; the real workflow must
	// reject it as an empty MovieID instead of returning a formatted success.
	cmd.SetArgs([]string{""})
	err := cmd.ExecuteContext(t.Context())
	require.EqualError(t, err, "scrape called with empty MovieID")
	assert.Empty(t, out.String())
	require.FileExists(t, cfg.Database.DSN, "validation runs after real dependency bootstrap")
	_, statErr := os.Stat(cfg.Database.DSN + "-wal")
	assert.True(t, os.IsNotExist(statErr), "owned database must close on validation failure")
}

func TestRun_CacheHit_HashMismatch(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response := map[string]interface{}{
			"choices": []map[string]interface{}{
				{
					"message": map[string]interface{}{
						"content": json.RawMessage(`["New Translation Title"]`),
					},
				},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()

	configContent := `
config_version: 3
database:
  dsn: ":memory:"
scrapers:
  priority: ["mock"]
metadata:
  translation:
    enabled: true
    provider: openai
    source_language: ja
    target_language: en
    fields:
      title: true
    openai:
      model: gpt-4
      api_key: test-key
      base_url: ` + server.URL + `
  priority:
    id: ["mock"]
    content_id: ["mock"]
    title: ["mock"]
    description: ["mock"]
matching:
  extensions: [".mp4"]
  regex_enabled: false
`
	tmpFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(tmpFile, []byte(configContent), 0644))

	cfg, err := config.Load(tmpFile)
	require.NoError(t, err)
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))

	oldConfig := config.TranslationConfig{
		Provider:       "openai",
		TargetLanguage: "en",
		OpenAI:         config.OpenAITranslationConfig{Model: "gpt-3.5-turbo"},
	}
	cachedMovie := &models.Movie{
		ContentID: "test001",
		ID:        "TEST-001",
		Title:     "Cached Title",
		Translations: []models.MovieTranslation{
			{
				Language:     "en",
				Title:        "Old Translation",
				SettingsHash: oldConfig.SettingsHash(),
				SourceName:   "translation-service",
			},
		},
	}
	require.NoError(t, database.NewMovieRepository(db).Create(context.TODO(), cachedMovie))

	cmd := scrape.NewCommand()
	deps, err := commandutil.NewDependenciesWithOptions(cfg, &commandutil.DependenciesOptions{
		DB:              db,
		ScraperRegistry: scraperutil.NewScraperRegistry(),
	})
	require.NoError(t, err)
	defer func() { _ = deps.Close() }()

	movie, results, err := scrape.Run(context.Background(), cmd, []string{"TEST-001"}, tmpFile, deps)
	require.NoError(t, err)
	assert.NotNil(t, movie)
	assert.Len(t, results, 1)
	assert.NotEmpty(t, results[0].Source)
	assert.Len(t, movie.Translations, 1)
	assert.Equal(t, cfg.Metadata.Translation.SettingsHash(), movie.Translations[0].SettingsHash)
	assert.Equal(t, "en", movie.Translations[0].Language)
	assert.Equal(t, "New Translation Title", movie.Translations[0].Title)
}

func TestRun_CacheHit_HashMatch(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}

	configContent := `
config_version: 3
database:
  dsn: ":memory:"
scrapers:
  priority: ["mock"]
metadata:
  translation:
    enabled: true
    provider: openai
    source_language: ja
    target_language: en
    fields:
      title: true
    openai:
      model: gpt-4
      api_key: test-key
  priority:
    id: ["mock"]
    content_id: ["mock"]
    title: ["mock"]
    description: ["mock"]
matching:
  extensions: [".mp4"]
  regex_enabled: false
`
	tmpFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(tmpFile, []byte(configContent), 0644))

	cfg, err := config.Load(tmpFile)
	require.NoError(t, err)
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))

	matchingHash := cfg.Metadata.Translation.SettingsHash()
	cachedMovie := &models.Movie{
		ContentID: "test002",
		ID:        "TEST-002",
		Title:     "Cached Title",
		Translations: []models.MovieTranslation{
			{
				Language:     "en",
				Title:        "Cached Translation",
				SettingsHash: matchingHash,
				SourceName:   "translation-service",
			},
		},
	}
	require.NoError(t, database.NewMovieRepository(db).Create(context.TODO(), cachedMovie))

	cmd := scrape.NewCommand()
	deps, err := commandutil.NewDependenciesWithOptions(cfg, &commandutil.DependenciesOptions{
		DB:              db,
		ScraperRegistry: scraperutil.NewScraperRegistry(),
	})
	require.NoError(t, err)
	defer func() { _ = deps.Close() }()

	movie, results, err := scrape.Run(context.Background(), cmd, []string{"TEST-002"}, tmpFile, deps)
	require.NoError(t, err)
	assert.NotNil(t, movie)
	assert.Len(t, results, 1)
	assert.NotEmpty(t, results[0].Source)
	assert.Len(t, movie.Translations, 1)
	assert.Equal(t, matchingHash, movie.Translations[0].SettingsHash)
}
