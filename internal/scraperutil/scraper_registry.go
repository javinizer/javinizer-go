// Package scraperutil provides the scraper registry infrastructure and module system used by both individual scraper plugin implementations and the scrape engine.
package scraperutil

import (
	"errors"
	"fmt"
	"sort"
	"sync"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
)

// ScraperOptionsProvider groups display metadata with scraper-specific option entries.
type ScraperOptionsProvider struct {
	DisplayTitle string
	Options      []models.ScraperOption
}

// DefaultSettings holds a scraper's default settings along with its priority.
type DefaultSettings struct {
	Settings models.ScraperSettings
	Priority int
}

var (
	_ models.ScraperConfigResolverInterface = (*ScraperRegistry)(nil)
	_ ScraperRegistrar                      = (*ScraperRegistry)(nil)
	_ ScraperListerInterface                = (*ScraperRegistry)(nil)
)

// ScraperDeps holds typed dependencies for scraper construction.
type ScraperDeps struct {
	Settings             models.ScraperSettings
	GlobalProxy          *models.ProxyConfig
	DownloadProxy        *models.ProxyConfig
	FlareSolverr         models.FlareSolverrConfig
	ContentIDRepo        models.ContentIDMappingRepositoryInterface
	R18DevDump           models.R18DevDumpLookup
	R18DevDumpStrategy   string
	R18DevDumpMaxAgeDays int
	RequiredFields       []string
	ActressLookup        models.ActressDMMIDLookup

	ScrapeActress bool
	Browser       models.BrowserConfig
}

// ScraperConstructor creates a Scraper from typed dependencies.
type ScraperConstructor func(deps ScraperDeps) (models.Scraper, error)

// ScraperRegistration holds the metadata for one scraper in the registry.
type ScraperRegistration struct {
	Name        string
	Description string
	Constructor ScraperConstructor
	Defaults    models.ScraperSettings
	Priority    int
	Options     []models.ScraperOption

	ValidateFn func(*models.ScraperSettings) error
}

// ScraperRegistry is the central registry for scraper registration metadata and runtime instances.
type ScraperRegistry struct {
	catalog   *registrationCatalog
	store     *instanceStore
	closeOnce sync.Once
	closeErr  error
}

// NewScraperRegistry creates a new ScraperRegistry with both sub-structs initialized.
func NewScraperRegistry() *ScraperRegistry {
	catalog := newregistrationCatalog()
	return &ScraperRegistry{
		catalog: catalog,
		store:   newInstanceStore(),
	}
}

// Register adds a scraper registration to the registry.
func (r *ScraperRegistry) Register(reg ScraperRegistration) {
	r.catalog.Register(reg)
}

// Get returns the registration metadata for the named scraper.
func (r *ScraperRegistry) Get(name string) (ScraperRegistration, bool) {
	return r.catalog.Get(name)
}

// GetAll returns a copy of the registry map.
func (r *ScraperRegistry) GetAll() map[string]ScraperRegistration {
	return r.catalog.GetAll()
}

// Names returns the names of all registered scrapers.
func (r *ScraperRegistry) Names() []string {
	return r.catalog.Names()
}

// Priorities returns the names of all registered scrapers ordered by descending priority, with ties broken alphabetically.
func (r *ScraperRegistry) Priorities() []string {
	return r.catalog.Priorities()
}

// IsRegistered reports whether a scraper with the given name is registered.
func (r *ScraperRegistry) IsRegistered(name string) bool {
	return r.catalog.IsRegistered(name)
}

// GetOptions returns scraper options for the named scraper from this registry.
func (r *ScraperRegistry) GetOptions(name string) (ScraperOptionsProvider, bool) {
	return r.catalog.GetOptions(name)
}

// GetScraperConstructors returns a map of scraper constructors from this registry.
func (r *ScraperRegistry) GetScraperConstructors() map[string]ScraperConstructor {
	return r.catalog.GetScraperConstructors()
}

// GetScraperConstructor returns the constructor for the named scraper from this registry.
func (r *ScraperRegistry) GetScraperConstructor(name string) (ScraperConstructor, bool) {
	return r.catalog.GetScraperConstructor(name)
}

// RegisterInstance adds a scraper instance to the registry.
func (r *ScraperRegistry) RegisterInstance(scraper models.Scraper) {
	r.store.RegisterInstance(scraper)
}

// GetInstance retrieves a scraper instance by name.
func (r *ScraperRegistry) GetInstance(name string) (models.Scraper, bool) {
	return r.store.GetInstance(name)
}

// GetAllInstances returns all registered scraper instances in sorted key order for deterministic iteration.
func (r *ScraperRegistry) GetAllInstances() []models.Scraper {
	return r.store.GetAllInstances()
}

// GetEnabledInstances returns all enabled scraper instances in sorted key order for deterministic iteration.
func (r *ScraperRegistry) GetEnabledInstances() []models.Scraper {
	return r.store.GetEnabledInstances()
}

// GetInstancesByPriority returns enabled scraper instances in the specified priority order.
func (r *ScraperRegistry) GetInstancesByPriority(priority []string) []models.Scraper {
	return r.store.GetInstancesByPriority(priority)
}

// GetInstancesByPriorityForInput returns enabled instances in priority order, but moves instances with matching query resolvers to the front for the provided input.
func (r *ScraperRegistry) GetInstancesByPriorityForInput(priority []string, input string) []models.Scraper {
	return r.store.GetInstancesByPriorityForInput(priority, input)
}

// GetAllDefaults returns a map of default scraper settings from this registry.
func (r *ScraperRegistry) GetAllDefaults() map[string]models.ScraperSettings {
	result := make(map[string]models.ScraperSettings)
	for name, reg := range r.catalog.GetAll() {
		result[name] = reg.Defaults
	}
	return result
}

// GetValidateFn returns a scraper-specific validation function for the named scraper.
func (r *ScraperRegistry) GetValidateFn(name string) func(*models.ScraperSettings) error {
	reg, ok := r.catalog.Get(name)
	if !ok {
		return nil
	}
	return reg.ValidateFn
}

// GetDefaults returns a map of default settings from this registry.
func (r *ScraperRegistry) GetDefaults() map[string]DefaultSettings {
	result := make(map[string]DefaultSettings)
	for name, reg := range r.catalog.GetAll() {
		result[name] = DefaultSettings{
			Settings: reg.Defaults,
			Priority: reg.Priority,
		}
	}
	return result
}

// InitInstances populates the instances map from the registration metadata.
func (r *ScraperRegistry) InitInstances(depsMap map[string]ScraperDeps) error {
	if depsMap == nil {
		return fmt.Errorf("depsMap cannot be nil")
	}

	for name, registration := range r.catalog.GetAll() {
		if registration.Constructor == nil {
			logging.Warnf("Nil constructor for %s, skipping", name)
			continue
		}
		deps, ok := depsMap[name]
		if !ok {
			logging.Warnf("No configuration found for %s scraper, skipping", name)
			continue
		}
		scraper, err := registration.Constructor(deps)
		if err != nil {
			logging.Warnf("Failed to initialize %s scraper: %v", name, err)
			continue
		}
		if scraper == nil {
			logging.Warnf("Constructor for %s returned nil, skipping", name)
			continue
		}
		r.store.RegisterInstance(scraper)
	}

	logging.Infof("Registered %d scrapers", len(r.store.GetAllInstances()))
	return nil
}

// CollectDownloadProxyResolvers collects scrapers from the registry that implement the DownloadProxyResolver interface, ordered by scraper priority.
func (r *ScraperRegistry) CollectDownloadProxyResolvers(priority []string) []models.DownloadProxyResolver {
	if r == nil {
		return nil
	}

	resolvers := make([]models.DownloadProxyResolver, 0)
	seen := make(map[string]struct{})
	add := func(scraper models.Scraper) {
		name := scraper.Name()
		if _, ok := seen[name]; ok {
			return
		}
		resolver, ok := scraper.(models.DownloadProxyResolver)
		if ok {
			resolvers = append(resolvers, resolver)
		}
		seen[name] = struct{}{}
	}

	for _, name := range priority {
		scraper, exists := r.GetInstance(name)
		if exists {
			add(scraper)
		}
	}

	remaining := make([]string, 0)
	for _, scraper := range r.GetAllInstances() {
		if _, ok := seen[scraper.Name()]; ok {
			continue
		}
		remaining = append(remaining, scraper.Name())
	}
	sort.Strings(remaining)
	for _, name := range remaining {
		scraper, exists := r.GetInstance(name)
		if exists {
			add(scraper)
		}
	}

	return resolvers
}

// Close releases all scraper resources exactly once.
func (r *ScraperRegistry) Close() error {
	if r == nil {
		return nil
	}
	r.closeOnce.Do(func() {
		for _, scraper := range r.GetAllInstances() {
			if err := scraper.Close(); err != nil {
				r.closeErr = errors.Join(r.closeErr, fmt.Errorf("close %s scraper: %w", scraper.Name(), err))
			}
		}
	})
	return r.closeErr
}
