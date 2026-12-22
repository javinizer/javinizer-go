package api_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	api "github.com/javinizer/javinizer-go/cmd/javinizer/commands/api"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraper"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/require"
)

func init() {
	reg := scraperutil.NewScraperRegistry()
	scraper.RegisterAll(reg)
}

// MockScraper implements models.Scraper for testing
type MockScraper struct {
	name string
}

func (m *MockScraper) Name() string { return m.name }
func (m *MockScraper) Search(_ context.Context, _ string) (*models.ScraperResult, error) {
	return nil, nil
}
func (m *MockScraper) GetURL(_ context.Context, id string) (string, error) { return "", nil }
func (m *MockScraper) IsEnabled() bool                                     { return true }
func (m *MockScraper) Config() *models.ScraperSettings                     { return nil }
func (m *MockScraper) Close() error                                        { return nil }

func NewMockScraper(name string) *MockScraper {
	return &MockScraper{name: name}
}

func setupTagTestDB(t *testing.T) (string, *database.DB) {
	t.Helper()

	tmpDir := t.TempDir()
	tmpFile := filepath.Join(tmpDir, "config.yaml")

	configContent := `config_version: 3
database:
  dsn: ":memory:"
  type: sqlite
server:
  host: localhost
  port: 8080
system:
  temp_dir: ` + tmpDir + `
`
	require.NoError(t, os.WriteFile(tmpFile, []byte(configContent), 0644))

	cfg, err := config.Load(tmpFile)
	require.NoError(t, err)

	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)

	err = db.RunMigrationsOnStartup(context.Background())
	require.NoError(t, err)

	t.Cleanup(func() {
		_ = db.Close()
	})

	return tmpFile, db
}

// Note: Additional API endpoint tests can be added here as needed
// Currently focusing on core endpoints that demonstrate router setup testing

// TestRun_E2EAuthRateLimitDisabled hits the JAVINIZER_E2E_AUTH=true branch in Run().
func TestRun_E2EAuthRateLimitDisabled(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	configPath, _ := setupTagTestDB(t)

	t.Setenv("JAVINIZER_E2E_AUTH", "true")

	cmd := api.NewCommand()
	deps, _, err := api.Run(cmd, configPath, "", 0)
	require.NoError(t, err)
	require.NotNil(t, deps)
	defer func() { _ = deps.CoreDeps.DB.Close() }()
}
