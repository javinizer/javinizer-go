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

func newMemDB(t *testing.T) *database.DB {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func r18TestCfg(dsn, lang string, rateLimit int) *config.Config {
	cfg := &config.Config{Database: config.DatabaseConfig{Type: "sqlite", DSN: dsn}}
	cfg.Scrapers.Priority = []string{"r18dev"}
	cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"r18dev": {Enabled: true, Language: lang, RateLimit: rateLimit}}
	return cfg
}

func newRegWithScraper(s models.Scraper) *scraperutil.ScraperRegistry {
	reg := scraperutil.NewScraperRegistry()
	reg.RegisterInstance(s)
	return reg
}

func TestDependencies_GetConfig_PanicsOnNil(t *testing.T) {
	assert.PanicsWithValue(t, "commandutil: GetConfig() called with nil config — this is a construction bug; use NewDependenciesWithOptions to construct CoreDeps with a valid config", func() {
		(&CoreDeps{}).GetConfig()
	})
}

func TestDependencies_GetRegistry_PanicsOnNil(t *testing.T) {
	assert.PanicsWithValue(t, "commandutil: GetRegistry() called with nil ScraperRegistry — this is a construction bug; use NewDependenciesWithOptions to construct CoreDeps properly", func() {
		(&CoreDeps{}).GetRegistry()
	})
}

func TestCoreDeps_NilReceiverAccessors(t *testing.T) {
	var deps *CoreDeps
	t.Run("GetConfig", func(t *testing.T) {
		assert.PanicsWithValue(t, "commandutil: GetConfig() called with nil CoreDeps — this is a construction bug", func() { deps.GetConfig() })
	})
	t.Run("GetRegistry", func(t *testing.T) {
		assert.PanicsWithValue(t, "commandutil: GetRegistry() called with nil CoreDeps — this is a construction bug", func() { deps.GetRegistry() })
	})
}

func TestNewDependencies_AccessorsAndDefaults(t *testing.T) {
	cfg := &config.Config{Database: config.DatabaseConfig{DSN: filepath.Join(t.TempDir(), "test.db")}}
	deps, err := NewDependencies(cfg)
	require.NoError(t, err)
	defer func() { _ = deps.Close() }()
	assert.True(t, deps.GetConfig() == cfg && deps.DB != nil && deps.ScraperRegistry != nil && deps.GetRegistry() == deps.ScraperRegistry && deps.BundleUpdater() == nil)
	deps.SetBundleUpdater(stubBundleUpdater{})
	assert.NotNil(t, deps.BundleUpdater())
	deps.SetBundleUpdater(nil)
	assert.Nil(t, deps.BundleUpdater())
}

func TestNewDependenciesWithOptions(t *testing.T) {
	deps, err := NewDependenciesWithOptions(nil, &DependenciesOptions{})
	require.ErrorContains(t, err, "config cannot be nil")
	assert.Nil(t, deps)
	for _, name := range []string{"nil", "empty", "db", "db+ctx", "db+logger", "reg", "db+reg"} {
		t.Run(name, func(t *testing.T) {
			cfg := &config.Config{Database: config.DatabaseConfig{DSN: filepath.Join(t.TempDir(), "t.db")}}
			var opts *DependenciesOptions
			var wantDB *database.DB
			var wantReg *scraperutil.ScraperRegistry
			var wantLogger logging.Logger
			if name != "nil" {
				opts = &DependenciesOptions{}
				if strings.Contains(name, "db") {
					cfg.Database.DSN, wantDB = ":memory:", newMemDB(t)
					opts.DB = wantDB
				}
				if strings.Contains(name, "ctx") {
					opts.Ctx = context.Background()
				}
				if strings.Contains(name, "logger") {
					wantLogger = logging.GlobalLogger()
					opts.Logger = wantLogger
				}
				if strings.Contains(name, "reg") {
					wantReg = scraperutil.NewScraperRegistry()
					opts.ScraperRegistry = wantReg
				}
			}
			d, err := NewDependenciesWithOptions(cfg, opts)
			require.NoError(t, err)
			defer func() { _ = d.Close() }()
			assert.True(t, d.GetConfig() != nil && d.DB != nil && d.ScraperRegistry != nil)
			assert.True(t, (wantDB == nil || d.DB == wantDB) && (wantReg == nil || d.ScraperRegistry == wantReg))
			assert.True(t, wantLogger == nil || (d.Logger == wantLogger && d.GetLogger() == wantLogger))
		})
	}
}

func TestCoreDeps_StateConcurrencyAndReload(t *testing.T) {
	var nilDeps *CoreDeps
	require.True(t, nilDeps.Close() == nil && nilDeps.Close() == nil && nilDeps.GetRegistryOptional() == nil)
	empty := &CoreDeps{}
	assert.True(t, empty.Close() == nil && !empty.HasConfig() && empty.GetRegistryOptional() == nil && (&CoreDeps{Logger: logging.GlobalLogger()}).GetLogger() != nil)
	assert.Panics(t, func() { empty.SetConfig(nil) })

	deps, cfg1, cfg2 := &CoreDeps{}, &config.Config{ConfigVersion: 1}, &config.Config{ConfigVersion: 2}
	deps.config.Store(cfg1)
	assert.Equal(t, cfg1, deps.GetConfig())
	deps.SetConfig(cfg2)
	assert.Equal(t, cfg2, deps.GetConfig())
	assert.Panics(t, func() { deps.ReplaceReloadable(nil, nil) })
	reg1 := scraperutil.NewScraperRegistry()
	deps.ReplaceReloadable(cfg1, reg1)
	assert.True(t, deps.GetRegistry() == reg1 && deps.GetRegistryOptional() == reg1)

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

	original, origReg := &config.Config{Database: config.DatabaseConfig{DSN: filepath.Join(t.TempDir(), "reload.db")}}, scraperutil.NewScraperRegistry()
	d2, err := NewDependenciesWithOptions(original, &DependenciesOptions{ScraperRegistry: origReg})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, d2.Close()) })
	rep := original.Clone()
	rep.ConfigVersion++
	require.PanicsWithValue(t, "commandutil: ReplaceReloadable() called with nil registry — this is a programming error", func() { d2.ReplaceReloadable(rep, nil) })
	require.True(t, d2.GetConfig() == original && d2.GetRegistry() == origReg)
	repReg := scraperutil.NewScraperRegistry()
	d2.ReplaceReloadable(rep, repReg)
	require.True(t, d2.GetConfig() == rep && d2.GetRegistry() == repReg)
	sqlDB, err := d2.DB.DB.DB()
	require.NoError(t, err)
	require.NoError(t, sqlDB.Ping())
}

func TestNewDependenciesWithOptions_RegistryValidationAndCleanup(t *testing.T) {
	r18Reg := func(validate func(*models.ScraperSettings) error) *scraperutil.ScraperRegistry {
		reg := scraperutil.NewScraperRegistry()
		reg.Register(scraperutil.ScraperRegistration{Name: "r18dev", Defaults: models.ScraperSettings{Enabled: true, Language: "en"}, ValidateFn: validate})
		return reg
	}
	for _, tc := range []struct {
		name string
		reg  *scraperutil.ScraperRegistry
	}{{"injected registry failure", r18Reg(nil)}, {"real registry finalize failure", nil}} {
		t.Run("owned DB closed on "+tc.name, func(t *testing.T) {
			dsn := filepath.Join(t.TempDir(), "owned.db")
			deps, err := NewDependenciesWithOptions(r18TestCfg(dsn, "", -1), &DependenciesOptions{ScraperRegistry: tc.reg})
			require.ErrorContains(t, err, "rate_limit")
			assert.Nil(t, deps)
			assert.FileExists(t, dsn)
			_, walErr := os.Stat(dsn + "-wal")
			assert.True(t, os.IsNotExist(walErr))
		})
	}
	db := newMemDB(t)
	deps, err := NewDependenciesWithOptions(r18TestCfg(":memory:", "", -1), &DependenciesOptions{DB: db, ScraperRegistry: r18Reg(nil)})
	require.ErrorContains(t, err, "rate_limit")
	assert.Nil(t, deps)
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	assert.NoError(t, sqlDB.Ping())

	sentinel := errors.New("r18dev: language must be 'en' or 'ja'")
	deps, err = NewDependenciesWithOptions(r18TestCfg(":memory:", "bad-lang", 0), &DependenciesOptions{DB: db, ScraperRegistry: r18Reg(func(ss *models.ScraperSettings) error {
		if ss.Language != "en" && ss.Language != "ja" {
			return sentinel
		}
		return nil
	})})
	require.ErrorIs(t, err, sentinel)
	assert.Nil(t, deps)
	okReg := r18Reg(nil)
	deps, err = NewDependenciesWithOptions(r18TestCfg(":memory:", "", 500), &DependenciesOptions{DB: db, ScraperRegistry: okReg})
	require.NoError(t, err)
	assert.Same(t, okReg, deps.ScraperRegistry)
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

type stubDumpLookupCloser struct {
	models.R18DevDumpLookup
	closes atomic.Int32
}

func (s *stubDumpLookupCloser) Close() error { s.closes.Add(1); return nil }

func TestCoreDeps_LifecycleAndR18DevDumpRetirement(t *testing.T) {
	closeErr := errors.New("close failed")
	a, b := &lifecycleScraper{name: "old", err: closeErr}, &lifecycleScraper{name: "new"}
	first, second := newRegWithScraper(a), newRegWithScraper(b)
	oldDump, newDump := &lifecycleCloser{}, &lifecycleCloser{}
	deps := &CoreDeps{ScraperRegistry: first, r18DumpCloser: oldDump}
	deps.RetireR18DevDumpCloser(newDump)
	deps.ReplaceReloadable(&config.Config{}, second)
	deps.ReplaceReloadable(&config.Config{}, second)
	require.True(t, a.closes.Load()+oldDump.closes.Load() == 0 && deps.GetRegistry() == second)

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
	require.Equal(t, [4]int32{1, 1, 1, 1}, [4]int32{a.closes.Load(), b.closes.Load(), oldDump.closes.Load(), newDump.closes.Load()})
	require.ErrorIs(t, first.Close(), closeErr)
	require.EqualValues(t, 1, a.closes.Load())

	late, lateDump, legacy := &lifecycleScraper{name: "late"}, &lifecycleCloser{}, &lifecycleCloser{}
	deps.ReplaceReloadable(&config.Config{}, newRegWithScraper(late))
	deps.RetireR18DevDumpCloser(lateDump)
	require.Equal(t, [2]int32{1, 1}, [2]int32{late.closes.Load(), lateDump.closes.Load()})
	ret := deps.ReplaceR18DevDumpCloser(legacy)
	require.True(t, ret == legacy && ret.Close() == nil && legacy.closes.Load() == 1)

	var nilDeps *CoreDeps
	require.Nil(t, nilDeps.GetR18DevDumpLookup())
	nilDeps.RetireRegistry(scraperutil.NewScraperRegistry())

	dumpA, dumpB, retiredScraper := &stubDumpLookupCloser{}, &stubDumpLookupCloser{}, &lifecycleScraper{name: "profile-retired"}
	d2 := &CoreDeps{ScraperRegistry: scraperutil.NewScraperRegistry()}
	d2.RetireRegistry(nil)
	d2.RetireR18DevDump(dumpA, dumpA)
	require.True(t, d2.GetR18DevDumpLookup() == dumpA && d2.ReplaceR18DevDumpCloser(nil) == dumpA && d2.GetR18DevDumpLookup() == nil)
	require.True(t, d2.ReplaceR18DevDumpCloser(dumpB) == nil && d2.GetR18DevDumpLookup() == dumpB)
	d2.RetireRegistry(newRegWithScraper(retiredScraper))
	require.Zero(t, retiredScraper.closes.Load())
	require.True(t, d2.Close() == nil && d2.GetR18DevDumpLookup() == nil && dumpB.closes.Load() == 1 && retiredScraper.closes.Load() == 1)
	ls, ld := &lifecycleScraper{name: "late-retired"}, &stubDumpLookupCloser{}
	d2.RetireRegistry(newRegWithScraper(ls))
	d2.RetireR18DevDump(ld, ld)
	require.Equal(t, [2]int32{1, 1}, [2]int32{ls.closes.Load(), ld.closes.Load()})
}

func scraperOverride(name string, ov *profile.ScraperSettingsOverride) profile.ProfileOverrides {
	return profile.ProfileOverrides{Scrapers: &profile.ScrapersOverride{Overrides: map[string]*profile.ScraperSettingsOverride{name: ov}}}
}

func TestResolveEffectiveConfig_AcceptsAndRejects(t *testing.T) {
	for _, tc := range []struct {
		name      string
		overrides profile.ProfileOverrides
		flags     func(*config.Config)
		wantErr   string
	}{
		{"no overrides", profile.ProfileOverrides{}, nil, ""},
		{"valid scraper override", scraperOverride("r18dev", &profile.ScraperSettingsOverride{Extra: map[string]any{"rate_limit": 250}}), nil, ""},
		{"translation enabled without credentials", badTranslationOverrides(), nil, "metadata.translation.openai.api_key is required"},
		{"enabled scraper fails validator", scraperOverride("javbus", &profile.ScraperSettingsOverride{Enabled: boolPtrTest(true), Language: strPtrTest("fr")}), nil, "javbus: language must be"},
		{"disabled scraper skips validator", scraperOverride("javbus", &profile.ScraperSettingsOverride{Enabled: boolPtrTest(false), Language: strPtrTest("fr")}), nil, ""},
		{"forbidden scraper extra key", scraperOverride("dmm", &profile.ScraperSettingsOverride{Extra: map[string]any{"api_key": "x"}}), nil, "cannot override"},
		{"flag overrides run before validation", profile.ProfileOverrides{}, func(c *config.Config) { c.Scrapers.Priority = nil }, "scrapers.priority must list at least one scraper"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("JAVINIZER_E2E_SCRAPERS", "false")
			cfg, reg, err := ResolveEffectiveConfig(config.DefaultConfig(nil, nil), &profile.Profile{ID: "p", Slug: "p", Name: "P", Overrides: tc.overrides}, tc.flags, "invalid configuration")
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				assert.True(t, cfg == nil && reg == nil)
				return
			}
			require.NoError(t, err)
			assert.True(t, cfg != nil && reg != nil)
		})
	}
}

func TestMemoryContentIDRepository(t *testing.T) {
	repo, ctx := newMemoryContentIDRepository(), context.Background()
	assert.Error(t, repo.Create(ctx, nil))
	require.NoError(t, repo.Create(ctx, &models.ContentIDMapping{SearchID: "MDB-087", ContentID: "61mdb087", Source: "dmm"}))
	found, err := repo.FindBySearchID(ctx, "mdb-087")
	require.NoError(t, err)
	assert.Equal(t, [2]string{"61mdb087", "MDB-087"}, [2]string{found.ContentID, found.SearchID})
	require.NoError(t, repo.Delete(ctx, "mdb-087"))
	_, err = repo.FindBySearchID(ctx, "MDB-087")
	assert.Error(t, err)
	require.NoError(t, repo.Create(ctx, &models.ContentIDMapping{SearchID: "BBB-001", ContentID: "bbb1", Source: "dmm"}))
	require.NoError(t, repo.Create(ctx, &models.ContentIDMapping{SearchID: "AAA-001", ContentID: "aaa1", Source: "dmm"}))
	all, err := repo.GetAll(ctx)
	require.NoError(t, err)
	require.True(t, len(all) == 2 && all[0].SearchID == "AAA-001" && all[1].SearchID == "BBB-001")
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = repo.GetAll(canceled)
	require.ErrorIs(t, err, context.Canceled)
}

func TestNewQueryOnlyDependenciesAndResolveConfigPath(t *testing.T) {
	deps, err := NewQueryOnlyDependencies(nil)
	require.ErrorContains(t, err, "config cannot be nil")
	assert.Nil(t, deps)

	t.Run("finalize error", func(t *testing.T) {
		t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
		orig := finalizeScrapersConfig
		t.Cleanup(func() { finalizeScrapersConfig = orig })
		finalizeScrapersConfig = func(*config.ScrapersConfig, models.ScraperConfigResolverInterface) error {
			return errors.New("finalize boom")
		}
		d, err := NewQueryOnlyDependencies(dumpConfig(t, ""))
		require.True(t, d == nil)
		require.ErrorContains(t, err, "failed to finalize scraper config")
	})
	t.Run("corrupt dump warns and succeeds", func(t *testing.T) {
		t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
		corrupt := filepath.Join(t.TempDir(), "corrupt.db")
		require.NoError(t, os.WriteFile(corrupt, []byte("not a sqlite database"), 0o600))
		cfg := dumpConfig(t, corrupt)
		cfg.Scrapers.Priority = []string{"e2emock"}
		d, err := NewQueryOnlyDependencies(cfg)
		require.NoError(t, err)
		assert.NoError(t, d.Close())
	})
	t.Run("registry init error closes dump", func(t *testing.T) {
		t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
		orig := newScraperRegistryFrom
		t.Cleanup(func() { newScraperRegistryFrom = orig })
		newScraperRegistryFrom = func(*scraperutil.ScraperRegistry, scraper.ScraperRegistryConfig, models.ContentIDMappingRepositoryInterface, models.R18DevDumpLookup, models.ActressDMMIDLookup) (*scraperutil.ScraperRegistry, error) {
			return nil, errors.New("registry boom")
		}
		cfg := dumpConfig(t, seedDumpDB(t))
		cfg.Scrapers.Priority = []string{"e2emock"}
		d, err := NewQueryOnlyDependencies(cfg)
		require.True(t, d == nil)
		require.ErrorContains(t, err, "failed to initialize scraper registry")
	})
	newCmd := func(flagVal string) *cobra.Command {
		cmd := &cobra.Command{Use: "test"}
		cmd.Flags().String("config", "configs/config.yaml", "")
		if flagVal != "" {
			require.NoError(t, cmd.Flags().Set("config", flagVal))
		}
		return cmd
	}
	t.Setenv("JAVINIZER_CONFIG", "/env/config.yaml")
	assert.Equal(t, [4]string{"/env/config.yaml", "/flag/config.yaml", "/env/config.yaml", "/custom/config.yaml"},
		[4]string{ResolveConfigPath(newCmd("")), ResolveConfigPath(newCmd("/flag/config.yaml")), ResolveConfigPath(nil), ResolveConfigFile(nil, "/custom/config.yaml")})
	t.Setenv("JAVINIZER_CONFIG", "")
	assert.Equal(t, "configs/config.yaml", ResolveConfigPath(newCmd("")))
}

func seedDumpDB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "r18dev_dump.db")
	res, err := r18devdump.Import(context.Background(), strings.NewReader("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\nh_086mesu00103\tMESU-103\n\\.\n"), path, r18devdump.ImportOptions{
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
	disabled := dumpConfig(t, seedDumpDB(t))
	disabled.Metadata.R18DevDump.Enabled = false
	for _, tc := range []struct {
		name, wantErr string
		cfg           *config.Config
		chdir         bool
	}{
		{"nil_config", "", nil, false}, {"disabled", "", disabled, false},
		{"absent_enoent", "", dumpConfig(t, filepath.Join(t.TempDir(), "does-not-exist.db")), false},
		{"default_path_absent", "", dumpConfig(t, ""), true}, {"corrupt_file", "failed to open", dumpConfig(t, corrupt), false},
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
		locked := filepath.Join(t.TempDir(), "locked")
		require.NoError(t, os.Mkdir(locked, 0o000))
		t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
		lookup, closer, err := OpenR18DevDumpLookup(dumpConfig(t, filepath.Join(locked, "r18dev_dump.db")))
		assert.True(t, lookup == nil && closer == nil)
		require.ErrorContains(t, err, "cannot stat")
	})
	deps, err := NewDependencies(dumpConfig(t, filepath.Join(t.TempDir(), "does-not-exist.db")))
	require.NoError(t, err)
	assert.True(t, deps.r18DumpCloser == nil && deps.ScraperRegistry != nil && deps.Close() == nil)
	deps2, err := NewDependencies(dumpConfig(t, corrupt))
	require.NoError(t, err)
	defer func() { _ = deps2.Close() }()
	inst, ok := deps2.GetRegistry().GetInstance("r18dev")
	require.True(t, ok && inst != nil)
}
