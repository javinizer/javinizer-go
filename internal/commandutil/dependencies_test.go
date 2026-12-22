package commandutil

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/updater"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestClose_NilDB tests graceful handling when DB is nil
func TestClose_NilDB(t *testing.T) {
	deps := &CoreDeps{
		DB: nil,
	}

	// Should not panic or error
	err := deps.Close()
	assert.NoError(t, err)
}

func TestCoreDeps_GetRegistryOptional(t *testing.T) {
	var nilDeps *CoreDeps
	assert.Nil(t, nilDeps.GetRegistryOptional())

	empty := &CoreDeps{}
	assert.Nil(t, empty.GetRegistryOptional())

	cfg := config.DefaultConfig(nil, nil)
	reg1 := scraperutil.NewScraperRegistry()
	empty.ReplaceReloadable(cfg, reg1)
	assert.Same(t, reg1, empty.GetRegistryOptional())

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				empty.ReplaceReloadable(cfg, scraperutil.NewScraperRegistry())
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				got := empty.GetRegistryOptional()
				require.NotNil(t, got)
			}
		}()
	}
	wg.Wait()
	require.NoError(t, empty.Close())
}

// TestNewDependenciesWithOptions_NilOptions verifies backward compatibility.
// When opts is nil, behavior is identical to NewDependencies().
func TestNewDependenciesWithOptions_NilOptions(t *testing.T) {
	cfg := &config.Config{
		Database: config.DatabaseConfig{
			DSN: filepath.Join(t.TempDir(), "test.db"),
		},
	}

	deps, err := NewDependenciesWithOptions(cfg, nil)
	require.NoError(t, err)
	defer func() { _ = deps.Close() }()

	assert.NotNil(t, deps.GetConfig())
	assert.NotNil(t, deps.DB, "DB should be initialized when opts is nil")
	assert.NotNil(t, deps.ScraperRegistry, "ScraperRegistry should be initialized when opts is nil")
}

// TestNewDependenciesWithOptions_InjectedDB tests injecting a mock database.
func TestNewDependenciesWithOptions_InjectedDB(t *testing.T) {
	cfg := &config.Config{
		Database: config.DatabaseConfig{
			DSN: ":memory:",
		},
	}

	// Create a real DB to inject (simulating a test mock)
	mockDB, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	defer func() { _ = mockDB.Close() }()

	opts := &DependenciesOptions{
		DB: mockDB,
	}

	deps, err := NewDependenciesWithOptions(cfg, opts)
	require.NoError(t, err)
	defer func() { _ = deps.Close() }()

	assert.NotNil(t, deps.GetConfig())
	assert.Equal(t, mockDB, deps.DB, "Injected DB should be used")
	assert.NotNil(t, deps.ScraperRegistry, "ScraperRegistry should still be initialized")
}

// TestNewDependenciesWithOptions_InjectedRegistry tests injecting a mock registry.
func TestNewDependenciesWithOptions_InjectedRegistry(t *testing.T) {
	cfg := &config.Config{
		Database: config.DatabaseConfig{
			DSN: filepath.Join(t.TempDir(), "test.db"),
		},
	}

	mockRegistry := scraperutil.NewScraperRegistry()

	opts := &DependenciesOptions{
		ScraperRegistry: mockRegistry,
	}

	deps, err := NewDependenciesWithOptions(cfg, opts)
	require.NoError(t, err)
	defer func() { _ = deps.Close() }()

	assert.NotNil(t, deps.GetConfig())
	assert.NotNil(t, deps.DB, "DB should still be initialized")
	assert.Equal(t, mockRegistry, deps.ScraperRegistry, "Injected registry should be used")
}

// TestNewDependenciesWithOptions_BothInjected tests injecting both DB and registry.
func TestNewDependenciesWithOptions_BothInjected(t *testing.T) {
	cfg := &config.Config{
		Database: config.DatabaseConfig{
			DSN: ":memory:",
		},
	}

	mockDB, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	defer func() { _ = mockDB.Close() }()

	mockRegistry := scraperutil.NewScraperRegistry()

	opts := &DependenciesOptions{
		DB:              mockDB,
		ScraperRegistry: mockRegistry,
	}

	deps, err := NewDependenciesWithOptions(cfg, opts)
	require.NoError(t, err)
	defer func() { _ = deps.Close() }()

	assert.NotNil(t, deps.GetConfig())
	assert.Equal(t, mockDB, deps.DB, "Injected DB should be used")
	assert.Equal(t, mockRegistry, deps.ScraperRegistry, "Injected registry should be used")
}

// TestNewDependenciesWithOptions_NilConfig verifies error handling.
func TestNewDependenciesWithOptions_NilConfig(t *testing.T) {
	opts := &DependenciesOptions{}

	deps, err := NewDependenciesWithOptions(nil, opts)
	assert.Error(t, err)
	assert.Nil(t, deps)
	assert.Contains(t, err.Error(), "config cannot be nil")
}

// TestGetConfig verifies GetConfig returns the correct config.
func TestGetConfig(t *testing.T) {
	cfg := &config.Config{
		Database: config.DatabaseConfig{
			DSN: filepath.Join(t.TempDir(), "test.db"),
		},
	}

	deps, err := NewDependencies(cfg)
	require.NoError(t, err)
	defer func() { _ = deps.Close() }()

	assert.Equal(t, cfg, deps.GetConfig())
}

// TestGetDB verifies GetDB returns the correct database.
func TestGetDB(t *testing.T) {
	cfg := &config.Config{
		Database: config.DatabaseConfig{
			DSN: filepath.Join(t.TempDir(), "test.db"),
		},
	}

	deps, err := NewDependencies(cfg)
	require.NoError(t, err)
	defer func() { _ = deps.Close() }()

	db := deps.DB
	assert.NotNil(t, db)
}

// TestGetRegistry verifies GetRegistry returns the correct registry.
func TestGetRegistry(t *testing.T) {
	cfg := &config.Config{
		Database: config.DatabaseConfig{
			DSN: filepath.Join(t.TempDir(), "test.db"),
		},
	}

	deps, err := NewDependencies(cfg)
	require.NoError(t, err)
	defer func() { _ = deps.Close() }()

	registry := deps.GetRegistry()
	assert.NotNil(t, registry)
	assert.Equal(t, deps.ScraperRegistry, registry)
}

// TestNewDependencies_BackwardCompatibility verifies NewDependencies still works unchanged.
func TestNewDependencies_BackwardCompatibility(t *testing.T) {
	cfg := &config.Config{
		Database: config.DatabaseConfig{
			DSN: filepath.Join(t.TempDir(), "test.db"),
		},
	}

	// This should behave exactly as before Epic 6 refactoring
	deps, err := NewDependencies(cfg)
	require.NoError(t, err)
	defer func() { _ = deps.Close() }()

	assert.NotNil(t, deps.GetConfig())
	assert.NotNil(t, deps.DB)
	assert.NotNil(t, deps.ScraperRegistry)
}

// TestNewDependenciesWithOptions_EmptyOptions tests behavior with empty (but non-nil) options.
func TestNewDependenciesWithOptions_EmptyOptions(t *testing.T) {
	cfg := &config.Config{
		Database: config.DatabaseConfig{
			DSN: filepath.Join(t.TempDir(), "test.db"),
		},
	}

	// Empty options should initialize real dependencies
	opts := &DependenciesOptions{}

	deps, err := NewDependenciesWithOptions(cfg, opts)
	require.NoError(t, err)
	defer func() { _ = deps.Close() }()

	assert.NotNil(t, deps.GetConfig())
	assert.NotNil(t, deps.DB, "DB should be initialized when opts fields are nil")
	assert.NotNil(t, deps.ScraperRegistry, "ScraperRegistry should be initialized when opts fields are nil")
}

// TestDependencies_GetConfig_AtomicPointer tests that GetConfig returns the stored config.
func TestDependencies_GetConfig_AtomicPointer(t *testing.T) {
	cfg := &config.Config{ConfigVersion: 1}
	deps := &CoreDeps{}
	deps.config.Store(cfg)

	// GetConfig returns the stored config
	assert.Equal(t, cfg, deps.GetConfig())

	// After SetConfig, GetConfig returns the new config
	cfg2 := &config.Config{ConfigVersion: 2}
	deps.SetConfig(cfg2)
	assert.Equal(t, cfg2, deps.GetConfig())
}

func TestDependencies_GetConfig_PanicsOnNil(t *testing.T) {
	deps := &CoreDeps{}
	assert.PanicsWithValue(t, "commandutil: GetConfig() called with nil config — this is a construction bug; use NewDependenciesWithOptions to construct CoreDeps with a valid config", func() {
		deps.GetConfig()
	}, "GetConfig should panic when no config has been set")
}

func TestDependencies_SetConfig_PanicsOnNil(t *testing.T) {
	deps := &CoreDeps{}
	assert.Panics(t, func() {
		deps.SetConfig(nil)
	}, "SetConfig should panic when called with nil config")
}

// TestDependencies_GetRegistry_PanicsOnNil tests that GetRegistry panics when ScraperRegistry is nil.
// This indicates a construction bug — NewDependenciesWithOptions always initializes the registry.
func TestDependencies_GetRegistry_PanicsOnNil(t *testing.T) {
	deps := &CoreDeps{}
	assert.PanicsWithValue(t, "commandutil: GetRegistry() called with nil ScraperRegistry — this is a construction bug; use NewDependenciesWithOptions to construct CoreDeps properly", func() {
		deps.GetRegistry()
	}, "GetRegistry should panic when ScraperRegistry is nil")
}

// TestDependencies_ReplaceReloadable tests atomic swap of reloadable components.
func TestDependencies_ReplaceReloadable(t *testing.T) {
	cfg := &config.Config{ConfigVersion: 1}
	registry := scraperutil.NewScraperRegistry()

	deps := &CoreDeps{}
	deps.ReplaceReloadable(cfg, registry)

	assert.Equal(t, cfg, deps.GetConfig(), "Config should be replaced")
	assert.Equal(t, registry, deps.GetRegistry(), "Registry should be replaced")
}

// TestDependencies_ConcurrentAccess tests thread-safe config access.
func TestDependencies_ConcurrentAccess(t *testing.T) {
	deps := &CoreDeps{}
	cfg1 := &config.Config{ConfigVersion: 1}
	cfg2 := &config.Config{ConfigVersion: 2}

	deps.SetConfig(cfg1)

	done := make(chan bool)

	go func() {
		for i := 0; i < 100; i++ {
			_ = deps.GetConfig()
		}
		done <- true
	}()

	go func() {
		for i := 0; i < 100; i++ {
			deps.SetConfig(cfg2)
		}
		done <- true
	}()

	for i := 0; i < 2; i++ {
		<-done
	}

	finalCfg := deps.GetConfig()
	assert.Contains(t, []int{1, 2}, finalCfg.ConfigVersion, "Final config should be one of the set values")
}

// TestDependencies_APISpecificFields tests that API fields default to nil for CLI usage.
func TestDependencies_APISpecificFields(t *testing.T) {
	cfg := &config.Config{
		Database: config.DatabaseConfig{
			DSN: filepath.Join(t.TempDir(), "test.db"),
		},
	}

	deps, err := NewDependencies(cfg)
	require.NoError(t, err)
	defer func() { _ = deps.Close() }()

	// CoreDeps should only have the 3 core fields populated
	assert.NotNil(t, deps.GetConfig())
	assert.NotNil(t, deps.DB)
	assert.NotNil(t, deps.ScraperRegistry)
}

// stubBundleUpdater is a no-op BundleUpdater for accessor tests.
type stubBundleUpdater struct{}

func (stubBundleUpdater) Upgrade(ctx context.Context, opts updater.UpgradeOptions) (*updater.UpgradeResult, error) {
	return nil, nil
}
func (stubBundleUpdater) Status() updater.Status             { return updater.Status{} }
func (stubBundleUpdater) Relaunch(ctx context.Context) error { return nil }

func TestCoreDeps_BundleUpdater_DefaultNil(t *testing.T) {
	cfg := &config.Config{Database: config.DatabaseConfig{DSN: filepath.Join(t.TempDir(), "test.db")}}
	deps, err := NewDependencies(cfg)
	require.NoError(t, err)
	defer func() { _ = deps.Close() }()

	assert.Nil(t, deps.BundleUpdater(), "BundleUpdater should be nil by default")
}

func TestCoreDeps_SetBundleUpdater(t *testing.T) {
	cfg := &config.Config{Database: config.DatabaseConfig{DSN: filepath.Join(t.TempDir(), "test.db")}}
	deps, err := NewDependencies(cfg)
	require.NoError(t, err)
	defer func() { _ = deps.Close() }()

	u := stubBundleUpdater{}
	deps.SetBundleUpdater(u)
	assert.NotNil(t, deps.BundleUpdater(), "BundleUpdater should be set")
	deps.SetBundleUpdater(nil)
	assert.Nil(t, deps.BundleUpdater(), "BundleUpdater should be nil after reset")
}

// Nil receivers are construction errors, just like missing config or registry.
// Require deliberate validation panics rather than incidental memory faults.
func TestCoreDeps_NilReceiverAccessors(t *testing.T) {
	var deps *CoreDeps
	t.Run("GetConfig", func(t *testing.T) {
		assert.PanicsWithValue(t, "commandutil: GetConfig() called with nil CoreDeps — this is a construction bug", func() {
			deps.GetConfig()
		})
	})
	t.Run("GetRegistry", func(t *testing.T) {
		assert.PanicsWithValue(t, "commandutil: GetRegistry() called with nil CoreDeps — this is a construction bug", func() {
			deps.GetRegistry()
		})
	})
}

func ownedCleanupInvalidCfg(dsn string) *config.Config {
	cfg := &config.Config{Database: config.DatabaseConfig{Type: "sqlite", DSN: dsn}}
	cfg.Scrapers.Priority = []string{"r18dev"}
	cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
		"r18dev": {Enabled: true, RateLimit: -1},
	}
	return cfg
}

func ownedCleanupR18devRegistry(t *testing.T) *scraperutil.ScraperRegistry {
	t.Helper()
	reg := scraperutil.NewScraperRegistry()
	reg.Register(scraperutil.ScraperRegistration{
		Name:     "r18dev",
		Defaults: models.ScraperSettings{Enabled: true, Language: "en"},
	})
	return reg
}

func TestNewDependenciesWithOptions_OwnedDBInjectedRegistryValidationFails_ClosesDB(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "owned_injected_reg.db")
	cfg := ownedCleanupInvalidCfg(dsn)
	reg := ownedCleanupR18devRegistry(t)

	deps, err := NewDependenciesWithOptions(cfg, &DependenciesOptions{ScraperRegistry: reg})
	require.Error(t, err)
	assert.Nil(t, deps)
	assert.Contains(t, err.Error(), "rate_limit")

	assert.FileExists(t, dsn, "owned DB file should be created before injected registry validation")
	_, walErr := os.Stat(dsn + "-wal")
	assert.True(t, os.IsNotExist(walErr), "owned DB must be closed on failure (WAL sidecar removed)")
}

func TestNewDependenciesWithOptions_OwnedDBRealRegistryFinalizeFails_ClosesDB(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "owned_real_reg.db")
	cfg := ownedCleanupInvalidCfg(dsn)

	deps, err := NewDependenciesWithOptions(cfg, nil)
	require.Error(t, err)
	assert.Nil(t, deps)
	assert.Contains(t, err.Error(), "rate_limit")

	assert.FileExists(t, dsn, "owned DB file should be created before real registry finalize")
	_, walErr := os.Stat(dsn + "-wal")
	assert.True(t, os.IsNotExist(walErr), "owned DB must be closed on failure (WAL sidecar removed)")
}

func TestNewDependenciesWithOptions_InjectedDBInjectedRegistryValidationFails_PreservesDB(t *testing.T) {
	cfg := ownedCleanupInvalidCfg(":memory:")
	reg := ownedCleanupR18devRegistry(t)
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	deps, err := NewDependenciesWithOptions(cfg, &DependenciesOptions{DB: db, ScraperRegistry: reg})
	require.Error(t, err)
	assert.Nil(t, deps)
	assert.Contains(t, err.Error(), "rate_limit")

	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	assert.NoError(t, sqlDB.Ping(), "injected DB must not be closed by the constructor")
}

type lifecycleScraper struct {
	models.Scraper
	name   string
	closes atomic.Int32
	err    error
}

func (s *lifecycleScraper) Name() string { return s.name }
func (s *lifecycleScraper) Close() error { s.closes.Add(1); return s.err }

type lifecycleCloser struct{ closes atomic.Int32 }

func (c *lifecycleCloser) Close() error { c.closes.Add(1); return nil }

func TestCoreDepsRetainsReloadedScrapersUntilClose(t *testing.T) {
	first, second := scraperutil.NewScraperRegistry(), scraperutil.NewScraperRegistry()
	closeErr := errors.New("close failed")
	a, b := &lifecycleScraper{name: "old", err: closeErr}, &lifecycleScraper{name: "new"}
	first.RegisterInstance(a)
	second.RegisterInstance(b)
	oldDump, newDump := &lifecycleCloser{}, &lifecycleCloser{}
	deps := &CoreDeps{ScraperRegistry: first, r18DumpCloser: oldDump}
	deps.RetireR18DevDumpCloser(newDump)
	deps.ReplaceReloadable(&config.Config{}, second)
	deps.ReplaceReloadable(&config.Config{}, second) // same instance must not double-close
	require.Zero(t, a.closes.Load(), "an in-flight workflow may still use the old registry")
	require.Zero(t, oldDump.closes.Load(), "old workflows may still read the dump")
	require.Same(t, second, deps.GetRegistry())
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !errors.Is(deps.Close(), closeErr) {
				t.Error("lost cleanup error")
			}
		}()
	}
	wg.Wait()
	require.EqualValues(t, 1, a.closes.Load())
	require.EqualValues(t, 1, b.closes.Load())
	require.EqualValues(t, 1, oldDump.closes.Load())
	require.EqualValues(t, 1, newDump.closes.Load())
	// Registry shutdown remains independently idempotent.
	require.ErrorIs(t, first.Close(), closeErr)
	require.EqualValues(t, 1, a.closes.Load())
}

func TestCoreDepsRejectsResourcesAfterClose(t *testing.T) {
	deps := &CoreDeps{}
	require.NoError(t, deps.Close())
	reg := scraperutil.NewScraperRegistry()
	s := &lifecycleScraper{name: "late"}
	reg.RegisterInstance(s)
	deps.ReplaceReloadable(&config.Config{}, reg)
	dump := &lifecycleCloser{}
	deps.RetireR18DevDumpCloser(dump)
	require.EqualValues(t, 1, s.closes.Load())
	require.EqualValues(t, 1, dump.closes.Load())
	legacy := &lifecycleCloser{}
	returned := deps.ReplaceR18DevDumpCloser(legacy)
	require.Same(t, legacy, returned, "closed dependencies must not adopt another handle")
	require.NoError(t, returned.Close())
	require.EqualValues(t, 1, legacy.closes.Load())
}

type stubDumpLookupCloser struct {
	closes atomic.Int32
}

func (s *stubDumpLookupCloser) LookupByDVDID(context.Context, string) (string, error) {
	return "", models.ErrDumpMiss
}
func (s *stubDumpLookupCloser) LookupByContentID(context.Context, string) (string, error) {
	return "", models.ErrDumpMiss
}
func (s *stubDumpLookupCloser) MatchByDisplayID(context.Context, string) ([]models.DumpMatch, error) {
	return nil, models.ErrDumpMiss
}
func (s *stubDumpLookupCloser) LookupMovie(context.Context, string) (*models.DumpMovie, error) {
	return nil, models.ErrDumpMiss
}
func (s *stubDumpLookupCloser) Stats(context.Context) (models.DumpStats, error) {
	return models.DumpStats{}, nil
}
func (s *stubDumpLookupCloser) Close() error {
	s.closes.Add(1)
	return nil
}

func TestCoreDeps_R18DevDumpLookupAndRetireRegistry(t *testing.T) {
	var nilDeps *CoreDeps
	require.Nil(t, nilDeps.GetR18DevDumpLookup())
	nilDeps.RetireRegistry(scraperutil.NewScraperRegistry())

	dumpA := &stubDumpLookupCloser{}
	dumpB := &stubDumpLookupCloser{}
	deps := &CoreDeps{ScraperRegistry: scraperutil.NewScraperRegistry()}
	deps.RetireRegistry(nil)

	deps.RetireR18DevDump(dumpA, dumpA)
	require.Same(t, dumpA, deps.GetR18DevDumpLookup())

	old := deps.ReplaceR18DevDumpCloser(nil)
	require.Same(t, dumpA, old)
	require.Nil(t, deps.GetR18DevDumpLookup())

	old = deps.ReplaceR18DevDumpCloser(dumpB)
	require.Nil(t, old)
	require.Same(t, dumpB, deps.GetR18DevDumpLookup())

	retiredReg := scraperutil.NewScraperRegistry()
	retiredScraper := &lifecycleScraper{name: "profile-retired"}
	retiredReg.RegisterInstance(retiredScraper)
	deps.RetireRegistry(retiredReg)
	require.Zero(t, retiredScraper.closes.Load())

	require.NoError(t, deps.Close())
	require.Nil(t, deps.GetR18DevDumpLookup())
	require.EqualValues(t, 1, dumpB.closes.Load())
	require.EqualValues(t, 1, retiredScraper.closes.Load())

	lateReg := scraperutil.NewScraperRegistry()
	lateScraper := &lifecycleScraper{name: "late-retired"}
	lateReg.RegisterInstance(lateScraper)
	deps.RetireRegistry(lateReg)
	require.EqualValues(t, 1, lateScraper.closes.Load())

	lateDump := &stubDumpLookupCloser{}
	deps.RetireR18DevDump(lateDump, lateDump)
	require.EqualValues(t, 1, lateDump.closes.Load())
}

func newInjectedRegistryDB(t *testing.T) (*database.DB, *scraperutil.ScraperRegistry) {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db, scraperutil.NewScraperRegistry()
}

func TestNewDependenciesWithOptions_InjectedRegistry_InvalidBaseFails(t *testing.T) {
	cfg := &config.Config{Database: config.DatabaseConfig{Type: "sqlite", DSN: ":memory:"}}
	cfg.Scrapers.Priority = []string{"r18dev"}
	cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
		"r18dev": {Enabled: true, RateLimit: -1},
	}
	db, reg := newInjectedRegistryDB(t)
	reg.Register(scraperutil.ScraperRegistration{
		Name:     "r18dev",
		Defaults: models.ScraperSettings{Enabled: true, Language: "en"},
	})

	deps, err := NewDependenciesWithOptions(cfg, &DependenciesOptions{DB: db, ScraperRegistry: reg})
	require.Error(t, err)
	assert.Nil(t, deps)
	assert.Contains(t, err.Error(), "rate_limit")
}

func TestNewDependenciesWithOptions_InjectedRegistry_ScraperSpecificValidatorFails(t *testing.T) {
	cfg := &config.Config{Database: config.DatabaseConfig{Type: "sqlite", DSN: ":memory:"}}
	cfg.Scrapers.Priority = []string{"r18dev"}
	cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
		"r18dev": {Enabled: true, Language: "bad-lang"},
	}
	db, reg := newInjectedRegistryDB(t)
	sentinel := errors.New("r18dev: language must be 'en' or 'ja'")
	reg.Register(scraperutil.ScraperRegistration{
		Name:     "r18dev",
		Defaults: models.ScraperSettings{Enabled: true, Language: "en"},
		ValidateFn: func(ss *models.ScraperSettings) error {
			if ss.Language != "en" && ss.Language != "ja" {
				return sentinel
			}
			return nil
		},
	})

	deps, err := NewDependenciesWithOptions(cfg, &DependenciesOptions{DB: db, ScraperRegistry: reg})
	require.Error(t, err)
	assert.Nil(t, deps)
	assert.ErrorIs(t, err, sentinel)
}

func TestNewDependenciesWithOptions_InjectedRegistry_ValidPasses(t *testing.T) {
	cfg := &config.Config{Database: config.DatabaseConfig{Type: "sqlite", DSN: ":memory:"}}
	cfg.Scrapers.Priority = []string{"r18dev"}
	cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
		"r18dev": {Enabled: true, RateLimit: 500},
	}
	db, reg := newInjectedRegistryDB(t)
	reg.Register(scraperutil.ScraperRegistration{
		Name:     "r18dev",
		Defaults: models.ScraperSettings{Enabled: true, Language: "en"},
	})

	deps, err := NewDependenciesWithOptions(cfg, &DependenciesOptions{DB: db, ScraperRegistry: reg})
	require.NoError(t, err)
	require.NotNil(t, deps)
	assert.Same(t, reg, deps.ScraperRegistry)
}

func effectiveConfigBase(t *testing.T) *config.Config {
	t.Helper()
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "false")
	return config.DefaultConfig(nil, nil)
}

func scraperOverride(name string, ov *profile.ScraperSettingsOverride) profile.ProfileOverrides {
	return profile.ProfileOverrides{Scrapers: &profile.ScrapersOverride{
		Overrides: map[string]*profile.ScraperSettingsOverride{name: ov},
	}}
}

func TestResolveEffectiveConfig_AcceptsAndRejects(t *testing.T) {
	cases := []struct {
		name      string
		overrides profile.ProfileOverrides
		flags     func(*config.Config)
		wantErr   string
	}{
		{name: "no overrides"},
		{
			name:      "valid scraper override",
			overrides: scraperOverride("r18dev", &profile.ScraperSettingsOverride{Extra: map[string]any{"rate_limit": 250}}),
		},
		{
			name: "translation enabled without credentials",
			overrides: profile.ProfileOverrides{Metadata: &profile.MetadataOverride{
				Translation: &profile.TranslationOverride{Enabled: boolPtrTest(true), Provider: strPtrTest("openai")},
			}},
			wantErr: "metadata.translation.openai.api_key is required",
		},
		{
			name:      "enabled scraper fails its own validator",
			overrides: scraperOverride("javbus", &profile.ScraperSettingsOverride{Enabled: boolPtrTest(true), Language: strPtrTest("fr")}),
			wantErr:   "javbus: language must be",
		},
		{
			name:      "disabled scraper skips its own validator",
			overrides: scraperOverride("javbus", &profile.ScraperSettingsOverride{Enabled: boolPtrTest(false), Language: strPtrTest("fr")}),
		},
		{
			name:      "forbidden scraper extra key",
			overrides: scraperOverride("dmm", &profile.ScraperSettingsOverride{Extra: map[string]any{"api_key": "x"}}),
			wantErr:   "cannot override",
		},
		{
			name:    "flag overrides run before validation",
			flags:   func(c *config.Config) { c.Scrapers.Priority = nil },
			wantErr: "scrapers.priority must list at least one scraper",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := effectiveConfigBase(t)
			p := &profile.Profile{ID: "p", Slug: "p", Name: "P", Overrides: tc.overrides}
			cfg, reg, err := ResolveEffectiveConfig(base, p, tc.flags, "invalid configuration")
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
				assert.Nil(t, cfg)
				assert.Nil(t, reg)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, cfg)
			require.NotNil(t, reg)
		})
	}
}

func TestCoreDepsNilCloseSupportsFailedBootstrapCleanup(t *testing.T) {
	// Callers may defer cleanup before construction succeeds. The absent
	// dependency graph owns no resources, so repeated cleanup is harmless.
	var deps *CoreDeps
	require.NoError(t, deps.Close())
	require.NoError(t, deps.Close())
}

func TestMemoryContentIDRepository_CreateAndFind(t *testing.T) {
	repo := newMemoryContentIDRepository()
	ctx := context.Background()

	err := repo.Create(ctx, &models.ContentIDMapping{SearchID: "MDB-087", ContentID: "61mdb087", Source: "dmm"})
	require.NoError(t, err)

	found, err := repo.FindBySearchID(ctx, "mdb-087")
	require.NoError(t, err)
	assert.Equal(t, "61mdb087", found.ContentID)
	assert.Equal(t, "MDB-087", found.SearchID)
}

func TestMemoryContentIDRepository_CreateNil(t *testing.T) {
	repo := newMemoryContentIDRepository()
	err := repo.Create(context.Background(), nil)
	assert.Error(t, err)
}

func TestMemoryContentIDRepository_Delete(t *testing.T) {
	repo := newMemoryContentIDRepository()
	ctx := context.Background()
	require.NoError(t, repo.Create(ctx, &models.ContentIDMapping{SearchID: "ABC-123", ContentID: "abc123", Source: "dmm"}))
	require.NoError(t, repo.Delete(ctx, "abc-123"))
	_, err := repo.FindBySearchID(ctx, "ABC-123")
	assert.Error(t, err)
}

func TestMemoryContentIDRepository_GetAll(t *testing.T) {
	repo := newMemoryContentIDRepository()
	ctx := context.Background()
	require.NoError(t, repo.Create(ctx, &models.ContentIDMapping{SearchID: "BBB-001", ContentID: "bbb1", Source: "dmm"}))
	require.NoError(t, repo.Create(ctx, &models.ContentIDMapping{SearchID: "AAA-001", ContentID: "aaa1", Source: "dmm"}))
	all, err := repo.GetAll(ctx)
	require.NoError(t, err)
	assert.Len(t, all, 2)
	assert.Equal(t, "AAA-001", all[0].SearchID)
	assert.Equal(t, "BBB-001", all[1].SearchID)
}

func TestNewQueryOnlyDependencies_NilConfig(t *testing.T) {
	deps, err := NewQueryOnlyDependencies(nil)
	require.Error(t, err)
	assert.Nil(t, deps)
	assert.Contains(t, err.Error(), "config cannot be nil")
}

func TestReplaceReloadableRejectsNilRegistryWithoutChangingState(t *testing.T) {
	original := &config.Config{Database: config.DatabaseConfig{DSN: filepath.Join(t.TempDir(), "reload.db")}}
	originalRegistry := scraperutil.NewScraperRegistry()
	deps, err := NewDependenciesWithOptions(original, &DependenciesOptions{ScraperRegistry: originalRegistry})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, deps.Close()) })

	replacement := original.Clone()
	replacement.ConfigVersion++
	require.PanicsWithValue(t, "commandutil: ReplaceReloadable() called with nil registry — this is a programming error", func() {
		deps.ReplaceReloadable(replacement, nil)
	})
	require.Same(t, original, deps.GetConfig(), "rejected reload must not publish the replacement config")
	require.Same(t, originalRegistry, deps.GetRegistry(), "rejected reload must retain the working registry")

	replacementRegistry := scraperutil.NewScraperRegistry()
	deps.ReplaceReloadable(replacement, replacementRegistry)
	require.Same(t, replacement, deps.GetConfig(), "valid reload must still work after rejection")
	require.Same(t, replacementRegistry, deps.GetRegistry())
	sqlDB, err := deps.DB.DB.DB()
	require.NoError(t, err)
	require.NoError(t, sqlDB.Ping(), "reload rejection must not close the existing database")
}

func TestResolveConfigPath(t *testing.T) {
	t.Run("uses JAVINIZER_CONFIG when flag not explicitly set", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", "/env/config.yaml")
		cmd := &cobra.Command{Use: "test"}
		cmd.Flags().String("config", "configs/config.yaml", "")
		assert.Equal(t, "/env/config.yaml", ResolveConfigPath(cmd))
	})

	t.Run("explicit --config flag wins over JAVINIZER_CONFIG", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", "/env/config.yaml")
		cmd := &cobra.Command{Use: "test"}
		cmd.Flags().String("config", "configs/config.yaml", "")
		require.NoError(t, cmd.Flags().Set("config", "/flag/config.yaml"))
		assert.Equal(t, "/flag/config.yaml", ResolveConfigPath(cmd))
	})

	t.Run("nil cmd uses JAVINIZER_CONFIG when set", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", "/env/config.yaml")
		assert.Equal(t, "/env/config.yaml", ResolveConfigPath(nil))
	})

	t.Run("explicit non-default fallback wins when env set", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", "/env/config.yaml")
		assert.Equal(t, "/custom/config.yaml", ResolveConfigFile(nil, "/custom/config.yaml"))
	})

	t.Run("returns default when JAVINIZER_CONFIG unset", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", "")
		cmd := &cobra.Command{Use: "test"}
		cmd.Flags().String("config", "configs/config.yaml", "")
		assert.Equal(t, "configs/config.yaml", ResolveConfigPath(cmd))
	})
}
