package commandutil

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/r18devdump"
	"github.com/javinizer/javinizer-go/internal/scraper"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/updater"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubBundleUpdater struct{}

func (stubBundleUpdater) Upgrade(context.Context, updater.UpgradeOptions) (*updater.UpgradeResult, error) {
	return nil, nil
}
func (stubBundleUpdater) Status() updater.Status         { return updater.Status{} }
func (stubBundleUpdater) Relaunch(context.Context) error { return nil }

func TestDependencies_GetConfig_PanicsOnNil(t *testing.T) {
	deps := &CoreDeps{}
	assert.PanicsWithValue(t, "commandutil: GetConfig() called with nil config — this is a construction bug; use NewDependenciesWithOptions to construct CoreDeps with a valid config", func() {
		deps.GetConfig()
	})
}

func TestDependencies_GetRegistry_PanicsOnNil(t *testing.T) {
	deps := &CoreDeps{}
	assert.PanicsWithValue(t, "commandutil: GetRegistry() called with nil ScraperRegistry — this is a construction bug; use NewDependenciesWithOptions to construct CoreDeps properly", func() {
		deps.GetRegistry()
	})
}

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

func TestNewDependencies_AccessorsAndDefaults(t *testing.T) {
	cfg := &config.Config{Database: config.DatabaseConfig{DSN: filepath.Join(t.TempDir(), "test.db")}}
	deps, err := NewDependencies(cfg)
	require.NoError(t, err)
	defer func() { _ = deps.Close() }()

	assert.Equal(t, cfg, deps.GetConfig())
	assert.NotNil(t, deps.DB)
	assert.NotNil(t, deps.ScraperRegistry)
	assert.Equal(t, deps.ScraperRegistry, deps.GetRegistry())
	assert.Nil(t, deps.BundleUpdater())
	deps.SetBundleUpdater(stubBundleUpdater{})
	assert.NotNil(t, deps.BundleUpdater())
	deps.SetBundleUpdater(nil)
	assert.Nil(t, deps.BundleUpdater())
}

func TestNewDependenciesWithOptions(t *testing.T) {
	deps, err := NewDependenciesWithOptions(nil, &DependenciesOptions{})
	require.ErrorContains(t, err, "config cannot be nil")
	assert.Nil(t, deps)

	newMemDB := func(t *testing.T) *database.DB {
		t.Helper()
		db, err := database.New(&database.Config{DSN: ":memory:"})
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		return db
	}

	tests := []struct {
		name      string
		buildOpts func(*testing.T) (*config.Config, *DependenciesOptions, *database.DB, *scraperutil.ScraperRegistry, logging.Logger)
	}{
		{
			name: "nil options",
			buildOpts: func(t *testing.T) (*config.Config, *DependenciesOptions, *database.DB, *scraperutil.ScraperRegistry, logging.Logger) {
				return &config.Config{Database: config.DatabaseConfig{DSN: filepath.Join(t.TempDir(), "t.db")}}, nil, nil, nil, nil
			},
		},
		{
			name: "empty options",
			buildOpts: func(t *testing.T) (*config.Config, *DependenciesOptions, *database.DB, *scraperutil.ScraperRegistry, logging.Logger) {
				return &config.Config{Database: config.DatabaseConfig{DSN: filepath.Join(t.TempDir(), "t.db")}}, &DependenciesOptions{}, nil, nil, nil
			},
		},
		{
			name: "injected DB and nil ctx",
			buildOpts: func(t *testing.T) (*config.Config, *DependenciesOptions, *database.DB, *scraperutil.ScraperRegistry, logging.Logger) {
				db := newMemDB(t)
				return &config.Config{Database: config.DatabaseConfig{DSN: ":memory:"}}, &DependenciesOptions{DB: db}, db, nil, nil
			},
		},
		{
			name: "injected DB and ctx",
			buildOpts: func(t *testing.T) (*config.Config, *DependenciesOptions, *database.DB, *scraperutil.ScraperRegistry, logging.Logger) {
				db := newMemDB(t)
				return &config.Config{Database: config.DatabaseConfig{DSN: ":memory:"}}, &DependenciesOptions{DB: db, Ctx: context.Background()}, db, nil, nil
			},
		},
		{
			name: "injected DB and logger",
			buildOpts: func(t *testing.T) (*config.Config, *DependenciesOptions, *database.DB, *scraperutil.ScraperRegistry, logging.Logger) {
				db := newMemDB(t)
				l := logging.GlobalLogger()
				return &config.Config{Database: config.DatabaseConfig{DSN: ":memory:"}}, &DependenciesOptions{DB: db, Logger: l}, db, nil, l
			},
		},
		{
			name: "injected registry",
			buildOpts: func(t *testing.T) (*config.Config, *DependenciesOptions, *database.DB, *scraperutil.ScraperRegistry, logging.Logger) {
				reg := scraperutil.NewScraperRegistry()
				return &config.Config{Database: config.DatabaseConfig{DSN: filepath.Join(t.TempDir(), "t.db")}}, &DependenciesOptions{ScraperRegistry: reg}, nil, reg, nil
			},
		},
		{
			name: "both DB and registry injected",
			buildOpts: func(t *testing.T) (*config.Config, *DependenciesOptions, *database.DB, *scraperutil.ScraperRegistry, logging.Logger) {
				db := newMemDB(t)
				reg := scraperutil.NewScraperRegistry()
				return &config.Config{Database: config.DatabaseConfig{DSN: ":memory:"}}, &DependenciesOptions{DB: db, ScraperRegistry: reg}, db, reg, nil
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, opts, wantDB, wantReg, wantLogger := tt.buildOpts(t)
			d, err := NewDependenciesWithOptions(cfg, opts)
			require.NoError(t, err)
			defer func() { _ = d.Close() }()
			assert.NotNil(t, d.GetConfig())
			assert.NotNil(t, d.DB)
			assert.NotNil(t, d.ScraperRegistry)
			if wantDB != nil {
				assert.Equal(t, wantDB, d.DB)
			}
			if wantReg != nil {
				assert.Equal(t, wantReg, d.ScraperRegistry)
			}
			if wantLogger != nil {
				assert.Equal(t, wantLogger, d.Logger)
				assert.Equal(t, wantLogger, d.GetLogger())
			}
		})
	}
}

func TestCoreDeps_StateAndConcurrency(t *testing.T) {
	var nilDeps *CoreDeps
	require.NoError(t, nilDeps.Close())
	require.NoError(t, nilDeps.Close())
	assert.Nil(t, nilDeps.GetRegistryOptional())

	empty := &CoreDeps{}
	assert.NoError(t, empty.Close())
	assert.False(t, empty.HasConfig())
	assert.Nil(t, empty.GetRegistryOptional())
	assert.NotNil(t, (&CoreDeps{Logger: logging.GlobalLogger()}).GetLogger())
	assert.Panics(t, func() { empty.SetConfig(nil) })

	deps := &CoreDeps{}
	cfg1, cfg2 := &config.Config{ConfigVersion: 1}, &config.Config{ConfigVersion: 2}
	deps.config.Store(cfg1)
	assert.Equal(t, cfg1, deps.GetConfig())
	deps.SetConfig(cfg2)
	assert.Equal(t, cfg2, deps.GetConfig())
	assert.Panics(t, func() { deps.ReplaceReloadable(nil, nil) })

	reg1 := scraperutil.NewScraperRegistry()
	deps.ReplaceReloadable(cfg1, reg1)
	assert.Equal(t, cfg1, deps.GetConfig())
	assert.Same(t, reg1, deps.GetRegistry())
	assert.Same(t, reg1, deps.GetRegistryOptional())

	var wg sync.WaitGroup
	for range 4 {
		wg.Add(3)
		go func() {
			defer wg.Done()
			for range 25 {
				deps.ReplaceReloadable(cfg1, scraperutil.NewScraperRegistry())
			}
		}()
		go func() {
			defer wg.Done()
			for range 25 {
				require.NotNil(t, deps.GetRegistryOptional())
				_ = deps.GetConfig()
			}
		}()
		go func() {
			defer wg.Done()
			for range 25 {
				deps.SetConfig(cfg2)
			}
		}()
	}
	wg.Wait()
	assert.Contains(t, []int{1, 2}, deps.GetConfig().ConfigVersion)
	require.NoError(t, deps.Close())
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
	require.Same(t, original, deps.GetConfig())
	require.Same(t, originalRegistry, deps.GetRegistry())

	replacementRegistry := scraperutil.NewScraperRegistry()
	deps.ReplaceReloadable(replacement, replacementRegistry)
	require.Same(t, replacement, deps.GetConfig())
	require.Same(t, replacementRegistry, deps.GetRegistry())
	sqlDB, err := deps.DB.DB.DB()
	require.NoError(t, err)
	require.NoError(t, sqlDB.Ping())
}

func ownedCleanupInvalidCfg(dsn string) *config.Config {
	cfg := &config.Config{Database: config.DatabaseConfig{Type: "sqlite", DSN: dsn}}
	cfg.Scrapers.Priority = []string{"r18dev"}
	cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"r18dev": {Enabled: true, RateLimit: -1}}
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

func TestNewDependenciesWithOptions_RegistryValidationAndCleanup(t *testing.T) {
	t.Run("owned DB closed on injected registry failure", func(t *testing.T) {
		dsn := filepath.Join(t.TempDir(), "owned_injected_reg.db")
		deps, err := NewDependenciesWithOptions(ownedCleanupInvalidCfg(dsn), &DependenciesOptions{ScraperRegistry: ownedCleanupR18devRegistry(t)})
		require.ErrorContains(t, err, "rate_limit")
		assert.Nil(t, deps)
		assert.FileExists(t, dsn)
		_, walErr := os.Stat(dsn + "-wal")
		assert.True(t, os.IsNotExist(walErr))
	})

	t.Run("owned DB closed on real registry finalize failure", func(t *testing.T) {
		dsn := filepath.Join(t.TempDir(), "owned_real_reg.db")
		deps, err := NewDependenciesWithOptions(ownedCleanupInvalidCfg(dsn), nil)
		require.ErrorContains(t, err, "rate_limit")
		assert.Nil(t, deps)
		assert.FileExists(t, dsn)
		_, walErr := os.Stat(dsn + "-wal")
		assert.True(t, os.IsNotExist(walErr))
	})

	t.Run("injected DB preserved on validation failure", func(t *testing.T) {
		db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:"})
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		deps, err := NewDependenciesWithOptions(ownedCleanupInvalidCfg(":memory:"), &DependenciesOptions{DB: db, ScraperRegistry: ownedCleanupR18devRegistry(t)})
		require.ErrorContains(t, err, "rate_limit")
		assert.Nil(t, deps)
		sqlDB, err := db.DB.DB()
		require.NoError(t, err)
		assert.NoError(t, sqlDB.Ping())
	})

	t.Run("injected registry scraper-specific validator fails", func(t *testing.T) {
		db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:"})
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		cfg := &config.Config{Database: config.DatabaseConfig{Type: "sqlite", DSN: ":memory:"}}
		cfg.Scrapers.Priority = []string{"r18dev"}
		cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"r18dev": {Enabled: true, Language: "bad-lang"}}
		sentinel := errors.New("r18dev: language must be 'en' or 'ja'")
		reg := scraperutil.NewScraperRegistry()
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
		require.ErrorIs(t, err, sentinel)
		assert.Nil(t, deps)
	})

	t.Run("injected registry valid passes", func(t *testing.T) {
		db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:"})
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		cfg := &config.Config{Database: config.DatabaseConfig{Type: "sqlite", DSN: ":memory:"}}
		cfg.Scrapers.Priority = []string{"r18dev"}
		cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"r18dev": {Enabled: true, RateLimit: 500}}
		reg := ownedCleanupR18devRegistry(t)
		deps, err := NewDependenciesWithOptions(cfg, &DependenciesOptions{DB: db, ScraperRegistry: reg})
		require.NoError(t, err)
		assert.Same(t, reg, deps.ScraperRegistry)
	})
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
	deps.ReplaceReloadable(&config.Config{}, second)
	require.Zero(t, a.closes.Load())
	require.Zero(t, oldDump.closes.Load())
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
	require.Same(t, legacy, returned)
	require.NoError(t, returned.Close())
	require.EqualValues(t, 1, legacy.closes.Load())
}

type stubDumpLookupCloser struct{ closes atomic.Int32 }

func (*stubDumpLookupCloser) LookupByDVDID(context.Context, string) (string, error) {
	return "", models.ErrDumpMiss
}
func (*stubDumpLookupCloser) LookupByContentID(context.Context, string) (string, error) {
	return "", models.ErrDumpMiss
}
func (*stubDumpLookupCloser) MatchByDisplayID(context.Context, string) ([]models.DumpMatch, error) {
	return nil, models.ErrDumpMiss
}
func (*stubDumpLookupCloser) LookupMovie(context.Context, string) (*models.DumpMovie, error) {
	return nil, models.ErrDumpMiss
}
func (*stubDumpLookupCloser) Stats(context.Context) (models.DumpStats, error) {
	return models.DumpStats{}, nil
}
func (s *stubDumpLookupCloser) Close() error { s.closes.Add(1); return nil }

func TestCoreDeps_R18DevDumpLookupAndRetireRegistry(t *testing.T) {
	var nilDeps *CoreDeps
	require.Nil(t, nilDeps.GetR18DevDumpLookup())
	nilDeps.RetireRegistry(scraperutil.NewScraperRegistry())

	dumpA, dumpB := &stubDumpLookupCloser{}, &stubDumpLookupCloser{}
	deps := &CoreDeps{ScraperRegistry: scraperutil.NewScraperRegistry()}
	deps.RetireRegistry(nil)

	deps.RetireR18DevDump(dumpA, dumpA)
	require.Same(t, dumpA, deps.GetR18DevDumpLookup())
	require.Same(t, dumpA, deps.ReplaceR18DevDumpCloser(nil))
	require.Nil(t, deps.GetR18DevDumpLookup())
	require.Nil(t, deps.ReplaceR18DevDumpCloser(dumpB))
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
		{name: "valid scraper override", overrides: scraperOverride("r18dev", &profile.ScraperSettingsOverride{Extra: map[string]any{"rate_limit": 250}})},
		{
			name: "translation enabled without credentials",
			overrides: profile.ProfileOverrides{Metadata: &profile.MetadataOverride{
				Translation: &profile.TranslationOverride{Enabled: boolPtrTest(true), Provider: strPtrTest("openai")},
			}},
			wantErr: "metadata.translation.openai.api_key is required",
		},
		{name: "enabled scraper fails validator", overrides: scraperOverride("javbus", &profile.ScraperSettingsOverride{Enabled: boolPtrTest(true), Language: strPtrTest("fr")}), wantErr: "javbus: language must be"},
		{name: "disabled scraper skips validator", overrides: scraperOverride("javbus", &profile.ScraperSettingsOverride{Enabled: boolPtrTest(false), Language: strPtrTest("fr")})},
		{name: "forbidden scraper extra key", overrides: scraperOverride("dmm", &profile.ScraperSettingsOverride{Extra: map[string]any{"api_key": "x"}}), wantErr: "cannot override"},
		{name: "flag overrides run before validation", flags: func(c *config.Config) { c.Scrapers.Priority = nil }, wantErr: "scrapers.priority must list at least one scraper"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("JAVINIZER_E2E_SCRAPERS", "false")
			p := &profile.Profile{ID: "p", Slug: "p", Name: "P", Overrides: tc.overrides}
			cfg, reg, err := ResolveEffectiveConfig(config.DefaultConfig(nil, nil), p, tc.flags, "invalid configuration")
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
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

func TestMemoryContentIDRepository(t *testing.T) {
	repo := newMemoryContentIDRepository()
	ctx := context.Background()

	assert.Error(t, repo.Create(ctx, nil))
	require.NoError(t, repo.Create(ctx, &models.ContentIDMapping{SearchID: "MDB-087", ContentID: "61mdb087", Source: "dmm"}))
	found, err := repo.FindBySearchID(ctx, "mdb-087")
	require.NoError(t, err)
	assert.Equal(t, "61mdb087", found.ContentID)
	assert.Equal(t, "MDB-087", found.SearchID)

	require.NoError(t, repo.Delete(ctx, "mdb-087"))
	_, err = repo.FindBySearchID(ctx, "MDB-087")
	assert.Error(t, err)

	require.NoError(t, repo.Create(ctx, &models.ContentIDMapping{SearchID: "BBB-001", ContentID: "bbb1", Source: "dmm"}))
	require.NoError(t, repo.Create(ctx, &models.ContentIDMapping{SearchID: "AAA-001", ContentID: "aaa1", Source: "dmm"}))
	all, err := repo.GetAll(ctx)
	require.NoError(t, err)
	require.Len(t, all, 2)
	assert.Equal(t, "AAA-001", all[0].SearchID)
	assert.Equal(t, "BBB-001", all[1].SearchID)

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = repo.GetAll(canceled)
	require.ErrorIs(t, err, context.Canceled)
}

func TestNewQueryOnlyDependencies(t *testing.T) {
	t.Run("nil config", func(t *testing.T) {
		deps, err := NewQueryOnlyDependencies(nil)
		require.ErrorContains(t, err, "config cannot be nil")
		assert.Nil(t, deps)
	})

	t.Run("finalize error", func(t *testing.T) {
		t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
		orig := finalizeScrapersConfig
		t.Cleanup(func() { finalizeScrapersConfig = orig })
		finalizeScrapersConfig = func(*config.ScrapersConfig, models.ScraperConfigResolverInterface) error {
			return errors.New("finalize boom")
		}
		cfg := &config.Config{Database: config.DatabaseConfig{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "j.db")}}
		deps, err := NewQueryOnlyDependencies(cfg)
		require.ErrorContains(t, err, "failed to finalize scraper config")
		assert.Nil(t, deps)
	})

	t.Run("corrupt dump warns and succeeds", func(t *testing.T) {
		t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
		tmpDir := t.TempDir()
		corrupt := filepath.Join(tmpDir, "corrupt.db")
		require.NoError(t, os.WriteFile(corrupt, []byte("not a sqlite database"), 0o600))
		cfg := &config.Config{Database: config.DatabaseConfig{Type: "sqlite", DSN: filepath.Join(tmpDir, "j.db")}}
		cfg.Metadata.R18DevDump.Enabled = true
		cfg.Metadata.R18DevDump.Path = corrupt
		cfg.Scrapers.Priority = []string{"e2emock"}
		deps, err := NewQueryOnlyDependencies(cfg)
		require.NoError(t, err)
		require.NotNil(t, deps)
		assert.NoError(t, deps.Close())
	})

	t.Run("registry init error closes dump", func(t *testing.T) {
		t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
		orig := newScraperRegistryFrom
		t.Cleanup(func() { newScraperRegistryFrom = orig })
		newScraperRegistryFrom = func(*scraperutil.ScraperRegistry, scraper.ScraperRegistryConfig, models.ContentIDMappingRepositoryInterface, models.R18DevDumpLookup, models.ActressDMMIDLookup) (*scraperutil.ScraperRegistry, error) {
			return nil, errors.New("registry boom")
		}
		cfg := &config.Config{Database: config.DatabaseConfig{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "j.db")}}
		cfg.Metadata.R18DevDump.Enabled = true
		cfg.Metadata.R18DevDump.Path = seedDumpDB(t)
		cfg.Scrapers.Priority = []string{"e2emock"}
		deps, err := NewQueryOnlyDependencies(cfg)
		require.ErrorContains(t, err, "failed to initialize scraper registry")
		assert.Nil(t, deps)
	})
}

func TestResolveConfigPath(t *testing.T) {
	newCmd := func(flagVal string) *cobra.Command {
		cmd := &cobra.Command{Use: "test"}
		cmd.Flags().String("config", "configs/config.yaml", "")
		if flagVal != "" {
			require.NoError(t, cmd.Flags().Set("config", flagVal))
		}
		return cmd
	}

	t.Setenv("JAVINIZER_CONFIG", "/env/config.yaml")
	assert.Equal(t, "/env/config.yaml", ResolveConfigPath(newCmd("")))
	assert.Equal(t, "/flag/config.yaml", ResolveConfigPath(newCmd("/flag/config.yaml")))
	assert.Equal(t, "/env/config.yaml", ResolveConfigPath(nil))
	assert.Equal(t, "/custom/config.yaml", ResolveConfigFile(nil, "/custom/config.yaml"))

	t.Setenv("JAVINIZER_CONFIG", "")
	assert.Equal(t, "configs/config.yaml", ResolveConfigPath(newCmd("")))
}

func seedDumpDB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "r18dev_dump.db")
	dump := "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\nh_086mesu00103\tMESU-103\n\\.\n"
	res, err := r18devdump.Import(context.Background(), strings.NewReader(dump), path, r18devdump.ImportOptions{
		SourceURL: "https://example.com/dumps/r18dotdev_dump_2026-04-28.sql.gz", SourceDate: "2026-04-28",
	})
	require.NoError(t, err)
	require.Equal(t, path, res.Path)
	return path
}

func dumpConfig(t *testing.T, dumpPath string) *config.Config {
	t.Helper()
	cfg := &config.Config{Database: config.DatabaseConfig{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "test.db")}}
	cfg.Metadata.R18DevDump.Enabled, cfg.Metadata.R18DevDump.Path = true, dumpPath
	return cfg
}

func TestOpenR18DevDumpLookup_AndWiring(t *testing.T) {
	corrupt := filepath.Join(t.TempDir(), "r18dev_dump.db")
	require.NoError(t, os.WriteFile(corrupt, []byte("not a sqlite database"), 0o600))
	disabledCfg := dumpConfig(t, seedDumpDB(t))
	disabledCfg.Metadata.R18DevDump.Enabled = false

	for _, tc := range []struct {
		name    string
		cfg     *config.Config
		chdir   bool
		wantErr string
	}{
		{"nil_config", nil, false, ""},
		{"disabled", disabledCfg, false, ""},
		{"absent_enoent", dumpConfig(t, filepath.Join(t.TempDir(), "does-not-exist.db")), false, ""},
		{"default_path_absent", dumpConfig(t, ""), true, ""},
		{"corrupt_file", dumpConfig(t, corrupt), false, "failed to open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.chdir {
				t.Chdir(t.TempDir())
			}
			lookup, closer, err := OpenR18DevDumpLookup(tc.cfg)
			assert.True(t, lookup == nil && closer == nil)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
			} else {
				assert.NoError(t, err)
			}
		})
	}

	t.Run("stat_error_not_enoent", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("POSIX non-root permission check required")
		}
		lockedDir := filepath.Join(t.TempDir(), "locked")
		require.NoError(t, os.Mkdir(lockedDir, 0o000))
		t.Cleanup(func() { _ = os.Chmod(lockedDir, 0o755) })
		lookup, closer, err := OpenR18DevDumpLookup(dumpConfig(t, filepath.Join(lockedDir, "r18dev_dump.db")))
		assert.True(t, lookup == nil && closer == nil)
		require.ErrorContains(t, err, "cannot stat")
	})

	deps, err := NewDependencies(dumpConfig(t, filepath.Join(t.TempDir(), "does-not-exist.db")))
	require.NoError(t, err)
	assert.True(t, deps.r18DumpCloser == nil && deps.ScraperRegistry != nil)
	assert.NoError(t, deps.Close())

	dir := t.TempDir()
	corrupt2 := filepath.Join(dir, "r18dev_dump.db")
	require.NoError(t, os.WriteFile(corrupt2, []byte("not a sqlite database"), 0o600))
	cfg := dumpConfig(t, corrupt2)
	cfg.Database.DSN = filepath.Join(dir, "test.db")
	deps2, err := NewDependencies(cfg)
	require.NoError(t, err)
	defer func() { _ = deps2.Close() }()
	instance, ok := deps2.GetRegistry().GetInstance("r18dev")
	require.True(t, ok && instance != nil)
}
