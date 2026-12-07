package commandutil

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/scraper"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewQueryOnlyDependencies_FinalizeError(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	orig := finalizeScrapersConfig
	t.Cleanup(func() { finalizeScrapersConfig = orig })
	finalizeScrapersConfig = func(c *config.ScrapersConfig, resolver models.ScraperConfigResolverInterface) error {
		return errors.New("finalize boom")
	}
	tmpDir := t.TempDir()
	cfg := &config.Config{Database: config.DatabaseConfig{Type: "sqlite", DSN: filepath.Join(tmpDir, "javinizer.db")}}
	deps, err := NewQueryOnlyDependencies(cfg)
	require.Error(t, err)
	assert.Nil(t, deps)
	assert.Contains(t, err.Error(), "failed to finalize scraper config")
}

func TestNewQueryOnlyDependencies_DumpLookupWarning(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	tmpDir := t.TempDir()
	corruptDump := filepath.Join(tmpDir, "corrupt.db")
	require.NoError(t, os.WriteFile(corruptDump, []byte("not a sqlite database"), 0o600))
	cfg := &config.Config{Database: config.DatabaseConfig{Type: "sqlite", DSN: filepath.Join(tmpDir, "javinizer.db")}}
	cfg.Metadata.R18DevDump.Enabled = true
	cfg.Metadata.R18DevDump.Path = corruptDump
	cfg.Scrapers.Priority = []string{"e2emock"}
	deps, err := NewQueryOnlyDependencies(cfg)
	require.NoError(t, err)
	require.NotNil(t, deps)
	assert.NoError(t, deps.Close())
}

func TestNewQueryOnlyDependencies_RegistryInitError(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	orig := newScraperRegistryFrom
	t.Cleanup(func() { newScraperRegistryFrom = orig })
	newScraperRegistryFrom = func(reg *scraperutil.ScraperRegistry, cfg scraper.ScraperRegistryConfig, contentIDRepo models.ContentIDMappingRepositoryInterface, r18DevDump models.R18DevDumpLookup, actressLookup models.ActressDMMIDLookup) (*scraperutil.ScraperRegistry, error) {
		return nil, errors.New("registry boom")
	}
	tmpDir := t.TempDir()
	cfg := &config.Config{Database: config.DatabaseConfig{Type: "sqlite", DSN: filepath.Join(tmpDir, "javinizer.db")}}
	cfg.Scrapers.Priority = []string{"e2emock"}
	deps, err := NewQueryOnlyDependencies(cfg)
	require.Error(t, err)
	assert.Nil(t, deps)
	assert.Contains(t, err.Error(), "failed to initialize scraper registry")
}

func TestNewQueryOnlyDependencies_RegistryInitError_ClosesDump(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	orig := newScraperRegistryFrom
	t.Cleanup(func() { newScraperRegistryFrom = orig })
	newScraperRegistryFrom = func(reg *scraperutil.ScraperRegistry, cfg scraper.ScraperRegistryConfig, contentIDRepo models.ContentIDMappingRepositoryInterface, r18DevDump models.R18DevDumpLookup, actressLookup models.ActressDMMIDLookup) (*scraperutil.ScraperRegistry, error) {
		return nil, errors.New("registry boom")
	}
	dumpPath := seedDumpDB(t)
	tmpDir := t.TempDir()
	cfg := &config.Config{Database: config.DatabaseConfig{Type: "sqlite", DSN: filepath.Join(tmpDir, "javinizer.db")}}
	cfg.Metadata.R18DevDump.Enabled = true
	cfg.Metadata.R18DevDump.Path = dumpPath
	cfg.Scrapers.Priority = []string{"e2emock"}
	deps, err := NewQueryOnlyDependencies(cfg)
	require.Error(t, err)
	assert.Nil(t, deps)
	assert.Contains(t, err.Error(), "failed to initialize scraper registry")
}

func TestMemoryContentIDRepository_GetAllPaginated_CancelledContext(t *testing.T) {
	repo := newMemoryContentIDRepository()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := repo.GetAllPaginated(ctx, 1, 0)
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestLoadCLIConfig_PrepareError(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	_, err := LoadCLIConfig(cfgPath, "bad startup config", func(cfg *config.Config) {
		cfg.Scrapers.Browser.Enabled = true
		cfg.Scrapers.Browser.Timeout = 99999
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bad startup config")
}

func TestRunBatchCommand_OrganizeProfileWorkflowCreationError(t *testing.T) {
	root := t.TempDir()
	srcDir := filepath.Join(root, "src")
	dstDir := filepath.Join(root, "dst")
	require.NoError(t, os.MkdirAll(srcDir, 0o755))
	require.NoError(t, os.MkdirAll(dstDir, 0o755))
	testutil.CreateTestVideoFile(t, srcDir, "IPX-535.mp4")

	configPath, _, db, _ := setupProfileBatchEnv(t, false, nil)
	seedCLIProfile(t, db, &profile.Profile{
		ID:             "prof-org-wf-err",
		Slug:           "org-wf-err",
		Name:           "Org Workflow Err",
		DestinationDir: dstDir,
	})

	orig := newCLIBatchRuntimeFn
	t.Cleanup(func() { newCLIBatchRuntimeFn = orig })
	newCLIBatchRuntimeFn = func(bs *bootstrapResult, cfg *config.Config, opts BatchCommandOptions, batchCfg worker.BatchJobConfig, filePaths []string) (*cliBatchRuntime, error) {
		rt, err := orig(bs, cfg, opts, batchCfg, filePaths)
		bs.ScraperRegistry = nil
		return rt, err
	}

	err := RunBatchCommand(context.Background(), io.Discard, BatchCommandOptions{
		ConfigFile:        configPath,
		OrganizeProfile:   "org-wf-err",
		SourcePath:        srcDir,
		DryRun:            true,
		Resolved:          &workflow.ResolvedSeamStrings{},
		CommandLabel:      "Javinizer Sort",
		ActionVerb:        "Processing files",
		CompletionMessage: "Sort complete!",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to create organize profile workflow")
}
