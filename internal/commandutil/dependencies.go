package commandutil

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraper"
	"github.com/javinizer/javinizer-go/internal/scraper/e2emock"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/system"
	"github.com/javinizer/javinizer-go/internal/updater"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

// AuthProvider is the minimal auth contract used by API handlers.
type AuthProvider interface {
	SessionTTL() time.Duration
	PersistentSessionTTL() time.Duration
	IsInitialized() bool
	AuthenticateSession(sessionID string) (string, error)
	Setup(username, password string) error
	Login(username, password string, rememberMe bool) (string, error)
	Logout(sessionID string)
	ValidateToken(ctx context.Context, tokenHash string) (string, error)
	UpdateTokenLastUsed(ctx context.Context, tokenID string) error
	GetEnv(key string) string
}

// CoreDepsReader is the read-only interface for CoreDeps. API handlers and
// other consumers that only need to read config, registry, and logger
// should accept this interface instead of *CoreDeps. The concrete *CoreDeps
// satisfies the interface implicitly.
type CoreDepsReader interface {
	GetConfig() *config.Config
	GetRegistry() *scraperutil.ScraperRegistry
	GetLogger() logging.Logger
	HasConfig() bool
	// InstallEnvironment reports how javinizer is running (docker/desktop/cli)
	// so handlers can surface environment-specific upgrade guidance. Set once
	// at bootstrap via SetInstallEnvironment; defaults to CLI.
	InstallEnvironment() system.Environment
	// BundleUpdater returns the desktop bundle self-upgrade engine, or nil on
	// non-desktop builds. Set once at bootstrap (internal/desktop StartServer)
	// via SetBundleUpdater; nil on CLI/docker builds, so the desktop upgrade
	// API handler returns 404.
	BundleUpdater() updater.BundleUpdater
}

// CoreDeps contains shared dependencies that both CLI and API commands need.
type CoreDeps struct {
	DB              *database.DB
	ScraperRegistry *scraperutil.ScraperRegistry

	// Logger is the structured logger seam. Defaults to GlobalLogger() when nil.
	// Inject a mock/spy in tests; production code leaves this nil for the global default.
	Logger logging.Logger

	// r18DumpCloser holds the local r18.dev dump sidecar handle (when opened)
	// so it can be released in Close().
	r18DumpLookup      models.R18DevDumpLookup
	r18DumpCloser      io.Closer
	retiredRegistries  []*scraperutil.ScraperRegistry
	retiredDumpClosers []io.Closer
	closeOnce          sync.Once
	closeErr           error
	closed             bool

	// installEnvironment classifies the running build (docker/desktop/cli) for
	// environment-aware upgrade UX. It is a process-level constant set once at
	// bootstrap (cmd/javinizer) via SetInstallEnvironment, where
	// desktop.IsDesktopBuild() is reachable without the import cycle the API
	// layer would hit. Defaults to CLI until set.
	installEnvironment system.Environment

	// bundleUpdater drives the desktop bundle self-upgrade (download + swap +
	// relaunch). Set once at bootstrap on desktop builds via SetBundleUpdater;
	// nil on CLI/docker builds. Guarded by mu so the API handler can read it
	// concurrently.
	bundleUpdater updater.BundleUpdater

	// config is the single source of truth for the application config.
	// Both CLI (set once at construction) and API (hot-reloaded via
	// SetConfig/ReplaceReloadable) use this atomic pointer — there is
	// no separate Config field fallback.
	mu     sync.RWMutex
	config atomic.Pointer[config.Config]
}

// DependenciesOptions allows optional dependency injection for testing.
// Fields left nil will be initialized with real implementations.
type DependenciesOptions struct {
	DB              *database.DB                 // Optional: injected database (for tests)
	ScraperRegistry *scraperutil.ScraperRegistry // Optional: injected registry (for tests)
	Ctx             context.Context              // Optional: context for startup operations (migrations); nil uses Background
	Logger          logging.Logger               // Optional: injected logger (for tests); nil uses GlobalLogger()
}

// NewDependencies creates a new CoreDeps instance from a config.
// It initializes the database connection and scraper registry.
// This is the production constructor - for testable constructor see NewDependenciesWithOptions.
func NewDependencies(cfg *config.Config) (*CoreDeps, error) {
	return NewDependenciesWithOptions(cfg, nil)
}

var (
	finalizeScrapersConfig = func(c *config.ScrapersConfig, resolver models.ScraperConfigResolverInterface) error {
		return c.Finalize(resolver)
	}
	newScraperRegistryFrom = scraper.NewDefaultScraperRegistryFrom
)

// UseE2EScrapers reports whether offline E2E mock scrapers are enabled via environment.
func UseE2EScrapers() bool {
	return os.Getenv("JAVINIZER_E2E_SCRAPERS") == "true"
}

// ApplyE2EScraperConfigIfEnabled overlays E2E mock scraper settings onto cfg when enabled.
func ApplyE2EScraperConfigIfEnabled(cfg *config.Config) {
	if cfg != nil && UseE2EScrapers() {
		e2emock.ApplyToConfig(cfg)
	}
}

// NewRegisteredScraperRegistry creates a scraper registry populated with either
// the offline E2E mock scrapers or all production scrapers. When cfg is non-nil
// and E2E scrapers are enabled, E2E scraper defaults are applied to cfg.
func NewRegisteredScraperRegistry(cfg *config.Config) *scraperutil.ScraperRegistry {
	reg := scraperutil.NewScraperRegistry()
	if UseE2EScrapers() {
		e2emock.Register(reg)
		if cfg != nil {
			e2emock.ApplyToConfig(cfg)
		}
	} else {
		scraper.RegisterAll(reg)
	}
	return reg
}

// FinalizeAndValidateScrapers binds resolver to cfg.Scrapers, recomputes
// configuration warnings, and validates per-scraper overrides.
func FinalizeAndValidateScrapers(cfg *config.Config, resolver models.ScraperConfigResolverInterface) error {
	if err := finalizeScrapersConfig(&cfg.Scrapers, resolver); err != nil {
		return fmt.Errorf("failed to finalize scraper config: %w", err)
	}
	cfg.RecomputeWarnings()
	if err := config.ValidateScraperOverrides(cfg); err != nil {
		return fmt.Errorf("invalid scraper configuration: %w", err)
	}
	return nil
}

// NewQueryOnlyDependencies initializes scrapers without opening the application database.
func NewQueryOnlyDependencies(cfg *config.Config) (*CoreDeps, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config cannot be nil")
	}

	reg := NewRegisteredScraperRegistry(cfg)

	if err := FinalizeAndValidateScrapers(cfg, reg); err != nil {
		return nil, err
	}

	r18DumpLookup, r18DumpCloser, dumpErr := OpenR18DevDumpLookup(cfg)
	if dumpErr != nil {
		logging.Warnf("%v", dumpErr)
	}

	registry, err := newScraperRegistryFrom(reg, scraper.ScraperRegistryConfigFromApp(cfg, reg.Names(), reg.GetAllDefaults()), newMemoryContentIDRepository(), r18DumpLookup, nil)
	if err != nil {
		_ = reg.Close()
		if r18DumpCloser != nil {
			_ = r18DumpCloser.Close()
		}
		return nil, fmt.Errorf("failed to initialize scraper registry: %w", err)
	}

	deps := &CoreDeps{ScraperRegistry: registry, Logger: logging.GlobalLogger(), r18DumpLookup: r18DumpLookup, r18DumpCloser: r18DumpCloser}
	deps.config.Store(cfg)
	return deps, nil
}

// NewDependenciesWithOptions creates a new CoreDeps instance with optional dependency injection.
// If opts is nil or opts fields are nil, real implementations are created.
// If opts fields are non-nil, injected dependencies are used (for testing).
func NewDependenciesWithOptions(cfg *config.Config, opts *DependenciesOptions) (*CoreDeps, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config cannot be nil")
	}

	deps := &CoreDeps{}
	deps.config.Store(cfg)

	// Use injected DB or create real one
	ownsDB := false
	if opts != nil && opts.DB != nil {
		deps.DB = opts.DB
	} else {
		// Ensure database directory exists before opening database
		// This prevents "unable to open database file" errors on clean installs
		dbDir := filepath.Dir(cfg.Database.DSN)
		if err := os.MkdirAll(dbDir, config.DirPerm); err != nil {
			return nil, fmt.Errorf("failed to create database directory: %w", err)
		}

		// Initialize database
		db, err := database.New(&database.Config{
			Type:     cfg.Database.Type,
			DSN:      cfg.Database.DSN,
			LogLevel: cfg.Database.LogLevel,
		})
		if err != nil {
			return nil, fmt.Errorf("failed to initialize database: %w", err)
		}

		// Run startup migrations before initializing dependent services.
		ctx := context.Background()
		if opts != nil && opts.Ctx != nil {
			ctx = opts.Ctx
		}
		if err := db.RunMigrationsOnStartup(ctx); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("failed to run migrations: %w", err)
		}

		// Seed default word replacements after migrations so both CLI and API
		// paths get them. Previously this was only called in the API path,
		// which was a latent bug in the CLI path.
		database.SeedDefaultWordReplacements(ctx, database.NewWordReplacementRepository(db))

		// Seed built-in actress alias mappings (well-known stage-name changes).
		// Insert-only: user-curated aliases are never overwritten. Populated
		// regardless of actress_database.enabled so the data is ready if the
		// feature is later turned on; the aliasResolver only reads it when enabled.
		database.SeedDefaultActressAliases(ctx, database.NewActressAliasRepository(db))

		deps.DB = db
		ownsDB = true
	}

	// Use injected registry or create real one
	if opts != nil && opts.ScraperRegistry != nil {
		deps.ScraperRegistry = opts.ScraperRegistry
		if err := FinalizeAndValidateScrapers(cfg, opts.ScraperRegistry); err != nil {
			if ownsDB {
				_ = deps.DB.Close()
			}
			return nil, err
		}
	} else {
		reg := NewRegisteredScraperRegistry(cfg)

		if err := FinalizeAndValidateScrapers(cfg, reg); err != nil {
			if ownsDB {
				_ = deps.DB.Close()
			}
			return nil, err
		}

		r18DumpLookup, r18DumpCloser, dumpErr := OpenR18DevDumpLookup(cfg)
		if dumpErr != nil {
			// A broken dump setup (permission denied, corrupt file) is surfaced
			// here rather than silently downgraded to "absent". The app keeps
			// working via HTTP fallback, but the failure is logged so it is
			// diagnosable instead of looking like the dump was never downloaded.
			logging.Warnf("%v", dumpErr)
		}
		// Population is total: individual scraper constructor failures are logged
		// and skipped by InitInstances. Keep validation errors above fallible,
		// and transfer the registry and dump lifetime to CoreDeps on success.
		registry := scraper.PopulateScraperRegistry(reg, scraper.ScraperRegistryConfigFromApp(cfg, reg.Names(), reg.GetAllDefaults()), database.NewContentIDMappingRepository(deps.DB), r18DumpLookup, database.NewActressDMMIDLookup(database.NewActressRepository(deps.DB)))
		deps.ScraperRegistry = registry
		deps.r18DumpLookup = r18DumpLookup
		deps.r18DumpCloser = r18DumpCloser
	}

	// Use injected logger or default to GlobalLogger
	if opts != nil && opts.Logger != nil {
		deps.Logger = opts.Logger
	} else {
		deps.Logger = logging.GlobalLogger()
	}

	return deps, nil
}

// GetLogger returns the Logger seam, falling back to GlobalLogger if none was injected.
func (d *CoreDeps) GetLogger() logging.Logger {
	if d.Logger != nil {
		return d.Logger
	}
	return logging.GlobalLogger()
}

// GetConfig returns the current config (thread-safe).
// Reads from the atomic pointer — the single source of truth for both
// CLI (set once at construction) and API (hot-reloaded) paths.
// Panics if no config has been set — this indicates a construction bug
// (NewDependenciesWithOptions already validates cfg != nil).
func (d *CoreDeps) GetConfig() *config.Config {
	if d == nil {
		panic("commandutil: GetConfig() called with nil CoreDeps — this is a construction bug")
	}
	cfg := d.config.Load()
	if cfg == nil {
		panic("commandutil: GetConfig() called with nil config — this is a construction bug; use NewDependenciesWithOptions to construct CoreDeps with a valid config")
	}
	return cfg
}

// HasConfig reports whether a config has been set.
// Use this for early initialization checks where the absence of config
// is expected (e.g., APIRuntime.InitAPIConfig) rather than a bug.
func (d *CoreDeps) HasConfig() bool {
	return d.config.Load() != nil
}

// InstallEnvironment returns the detected install environment (docker/desktop/cli).
// Defaults to CLI until SetInstallEnvironment is called at bootstrap.
func (d *CoreDeps) InstallEnvironment() system.Environment {
	d.mu.RLock()
	defer d.mu.RUnlock()
	env := d.installEnvironment
	if env == "" {
		return system.EnvironmentCLI
	}
	return env
}

// SetInstallEnvironment records the running build's environment (docker/desktop/cli).
// Called once at process bootstrap (cmd/javinizer) where desktop.IsDesktopBuild()
// is reachable without the import cycle the API layer would otherwise hit.
func (d *CoreDeps) SetInstallEnvironment(env system.Environment) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.installEnvironment = env
}

// BundleUpdater returns the desktop bundle self-upgrade engine, or nil on
// non-desktop builds (CLI/docker). The desktop upgrade API handler checks this
// to return 404 when self-upgrade is unavailable.
func (d *CoreDeps) BundleUpdater() updater.BundleUpdater {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.bundleUpdater
}

// SetBundleUpdater records the desktop bundle self-upgrade engine. Called once
// at bootstrap on desktop builds (internal/desktop StartServer, which can import
// internal/updater without the cycle the API layer would hit). Nil on CLI/docker.
func (d *CoreDeps) SetBundleUpdater(u updater.BundleUpdater) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.bundleUpdater = u
}

// SetConfig atomically sets the configuration (thread-safe).
// Panics if cfg is nil — this indicates a programming error.
func (d *CoreDeps) SetConfig(cfg *config.Config) {
	if cfg == nil {
		panic("commandutil: SetConfig() called with nil config — this is a programming error")
	}
	d.config.Store(cfg)
}

// GetRegistry returns the current scraper registry (thread-safe).
// Panics if ScraperRegistry is nil — this indicates a construction bug
// (NewDependenciesWithOptions always initializes the registry).
func (d *CoreDeps) GetRegistry() *scraperutil.ScraperRegistry {
	if d == nil {
		panic("commandutil: GetRegistry() called with nil CoreDeps — this is a construction bug")
	}
	d.mu.RLock()
	reg := d.ScraperRegistry
	d.mu.RUnlock()

	if reg == nil {
		panic("commandutil: GetRegistry() called with nil ScraperRegistry — this is a construction bug; use NewDependenciesWithOptions to construct CoreDeps properly")
	}
	return reg
}

// ReplaceReloadable swaps config and registry atomically.
// Config is stored via atomic.Pointer INSIDE the write lock so that
// GetConfig (which reads the same atomic pointer) cannot see new config
// while GetRegistry (mutex-protected) still returns old values.
// This prevents a split-brain window during hot-reload.
// Panics if cfg is nil — this indicates a programming error.
func (d *CoreDeps) ReplaceReloadable(cfg *config.Config, registry *scraperutil.ScraperRegistry) {
	if cfg == nil {
		panic("commandutil: ReplaceReloadable() called with nil config — this is a programming error")
	}
	if registry == nil {
		panic("commandutil: ReplaceReloadable() called with nil registry — this is a programming error")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		_ = registry.Close()
		return
	}
	// Existing workflows may still hold the old registry. Retain it until all
	// consumers have joined at shutdown rather than closing active clients.
	if d.ScraperRegistry != nil && d.ScraperRegistry != registry {
		d.retiredRegistries = append(d.retiredRegistries, d.ScraperRegistry)
	}
	d.ScraperRegistry = registry
	d.config.Store(cfg)
}

// GetR18DevDumpLookup returns the active r18.dev dump lookup if not closed.
func (d *CoreDeps) GetR18DevDumpLookup() models.R18DevDumpLookup {
	if d == nil {
		return nil
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed {
		return nil
	}
	return d.r18DumpLookup
}

// RetireRegistry retains a retired scraper registry until Close.
func (d *CoreDeps) RetireRegistry(registry *scraperutil.ScraperRegistry) {
	if d == nil || registry == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		_ = registry.Close()
		return
	}
	if d.ScraperRegistry != registry {
		d.retiredRegistries = append(d.retiredRegistries, registry)
	}
}

// Close closes all resources held by the CoreDeps.
// Call only after all requests and background consumers have stopped.
func (d *CoreDeps) Close() error {
	if d == nil {
		return nil
	}
	d.closeOnce.Do(func() {
		d.mu.Lock()
		d.closed = true
		registries := append(d.retiredRegistries, d.ScraperRegistry)
		closers := append(d.retiredDumpClosers, d.r18DumpCloser)
		d.retiredRegistries = nil
		d.retiredDumpClosers = nil
		d.r18DumpLookup = nil
		d.r18DumpCloser = nil
		d.mu.Unlock()
		for _, reg := range registries {
			d.closeErr = errors.Join(d.closeErr, reg.Close())
		}
		for _, closer := range closers {
			if closer != nil {
				d.closeErr = errors.Join(d.closeErr, closer.Close())
			}
		}
		if d.DB != nil {
			d.closeErr = errors.Join(d.closeErr, d.DB.Close())
		}
		if d.closeErr != nil {
			d.GetLogger().Warnf("Resource cleanup failed: %v", d.closeErr)
		}
	})
	return d.closeErr
}

// RetireR18DevDumpCloser keeps the previous handle alive for workflows holding
// old registry snapshots. It is released by Close after consumers have stopped.
func (d *CoreDeps) RetireR18DevDumpCloser(newCloser io.Closer) {
	lookup, _ := newCloser.(models.R18DevDumpLookup)
	d.RetireR18DevDump(lookup, newCloser)
}

// RetireR18DevDump retains the previous r18.dev dump closer until Close.
func (d *CoreDeps) RetireR18DevDump(lookup models.R18DevDumpLookup, newCloser io.Closer) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		if newCloser != nil {
			_ = newCloser.Close()
		}
		return
	}
	if d.r18DumpCloser != nil {
		d.retiredDumpClosers = append(d.retiredDumpClosers, d.r18DumpCloser)
	}
	d.r18DumpLookup = lookup
	d.r18DumpCloser = newCloser
}

// ReplaceR18DevDumpCloser swaps the local r18.dev dump sidecar handle, returning
// the previous closer (if any) for the caller to close. The caller must ensure
// no consumer retains the old handle; API reload uses RetireR18DevDumpCloser.
func (d *CoreDeps) ReplaceR18DevDumpCloser(newCloser io.Closer) io.Closer {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return newCloser
	}
	old := d.r18DumpCloser
	lookup, _ := newCloser.(models.R18DevDumpLookup)
	d.r18DumpLookup = lookup
	d.r18DumpCloser = newCloser
	return old
}

// bootstrapResult holds the fully initialized dependency stack:
// CoreDeps (DB, registry) plus workflow components (Workflow, Matcher, Scanner).
type bootstrapResult struct {
	*CoreDeps
	*workflow.WorkflowComponents
	// workflowFactory is the cached factory all Workflow accessors mint from.
	// Held so batch commands can build a per-job workflow whose apply-phase
	// revert ledger is bound to a concrete batch job ID (Workflow above is the
	// bootstrap-time "" instance used for scan/match).
	workflowFactory *workflow.WorkflowFactory
}

// NewJobWorkflow constructs a full Workflow whose apply-phase revert ledger is
// bound to jobID, so batch_file_operations rows land under the caller's batch
// job rather than the bootstrap-time "" placeholder. The factory's cached
// sub-graph is shared with Workflow; only the per-job revert log differs.
func (b *bootstrapResult) NewJobWorkflow(jobID string) (workflow.WorkflowInterface, error) {
	if b.workflowFactory == nil {
		return nil, fmt.Errorf("commandutil: workflow factory unavailable — cannot construct per-job workflow for %q", jobID)
	}
	return b.workflowFactory.NewWorkflow(jobID)
}

// bootstrapMode selects which workflow construction path the factory uses.
type bootstrapMode int

const (
	bootstrapModeFull       bootstrapMode = iota // calls factory.NewWorkflow("")
	bootstrapModeScrapeOnly                      // uses the repo-backed scrape-only constructor
)

// bootstrapWorkflow runs the shared dependency bootstrap + factory construction
// preamble used by both Bootstrap (full) and BootstrapScrapeOnly (scrape-only).
// Returns a bootstrapResult with all WorkflowComponents fields populated from
// the factory accessors — the cached sub-graph is identical regardless of mode.
func bootstrapWorkflow(cfg *config.Config, mode bootstrapMode) (*bootstrapResult, error) {
	deps, err := NewDependencies(cfg)
	if err != nil {
		return nil, err
	}
	factory, wf, err := buildBootstrapWorkflow(cfg, deps, mode)
	if err != nil {
		_ = deps.Close()
		return nil, err
	}

	return &bootstrapResult{
		CoreDeps: deps,
		WorkflowComponents: &workflow.WorkflowComponents{
			Workflow:  wf,
			Matcher:   factory.Matcher(),
			Scanner:   factory.Scanner(),
			PosterGen: factory.PosterGen(),
		},
		workflowFactory: factory,
	}, nil
}

// buildBootstrapWorkflow selects the requested mode without taking ownership
// of deps. The caller closes deps if any workflow construction step fails.
func buildBootstrapWorkflow(cfg *config.Config, deps *CoreDeps, mode bootstrapMode) (*workflow.WorkflowFactory, workflow.WorkflowInterface, error) {
	if mode == bootstrapModeScrapeOnly {
		return workflow.NewScrapeOnlyWorkflowFromRepos(cfg, deps.ScraperRegistry, deps.DB.Repositories())
	}
	factory, err := workflow.NewStrictWorkflowFactoryFromRepos(cfg, deps.ScraperRegistry, deps.DB.Repositories())
	if err != nil {
		return nil, nil, err
	}
	wf, err := factory.NewWorkflow("")
	return factory, wf, err
}

// Bootstrap initializes the full dependency stack from a config:
// CoreDeps (database, scraper registry) → WorkflowComponents (workflow, matcher, scanner).
// Callers should defer result.Close() to release resources.
func Bootstrap(cfg *config.Config) (*bootstrapResult, error) {
	return bootstrapWorkflow(cfg, bootstrapModeFull)
}

// BootstrapScrapeOnly initializes the dependency stack with a scrape-only workflow.
// Use this for commands that only need metadata scraping (no organization/downloads).
func BootstrapScrapeOnly(cfg *config.Config) (*bootstrapResult, error) {
	return bootstrapWorkflow(cfg, bootstrapModeScrapeOnly)
}
