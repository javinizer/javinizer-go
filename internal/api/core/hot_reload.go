package core

import (
	"context"
	"fmt"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraper"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

// ReplaceReloadable swaps config-coupled runtime components atomically.
func (r *APIRuntime) ReplaceReloadable(cfg *config.Config, registry *scraperutil.ScraperRegistry) {
	if cfg == nil {
		panic("core: APIRuntime.ReplaceReloadable() called with nil config — this is a programming error")
	}
	if r.deps.CoreDeps == nil {
		r.deps.CoreDeps = &commandutil.CoreDeps{}
	}
	r.reloadMu.Lock()
	r.deps.CoreDeps.ReplaceReloadable(cfg, registry)
	r.invalidateFactoriesLocked(cfg)
	r.reloadMu.Unlock()

	if r.reloadPauseAfterRegistry != nil {
		r.reloadPauseAfterRegistry()
	}
}

// ReloadConfig rebuilds the scraper registry from the given config and atomically swaps the config and registry.
func (r *APIRuntime) ReloadConfig(cfg *config.Config) error {
	reg := commandutil.NewRegisteredScraperRegistry(nil)
	if err := r.prepareReload(cfg, reg); err != nil {
		return err
	}
	r.reloadMu.Lock()
	err := r.reloadConfigLocked(cfg, reg)
	r.reloadMu.Unlock()
	if err == nil {
		if r.reloadPauseAfterRegistry != nil {
			r.reloadPauseAfterRegistry()
		}
		if r.reloadPauseAfterAPICfg != nil {
			r.reloadPauseAfterAPICfg()
		}
	}
	return err
}

// ReloadConfigLocked reloads config while the caller holds reloadMu.
func (r *APIRuntime) ReloadConfigLocked(cfg *config.Config) error {
	reg := commandutil.NewRegisteredScraperRegistry(nil)
	if err := r.prepareReload(cfg, reg); err != nil {
		return err
	}
	return r.reloadConfigLocked(cfg, reg)
}

func (r *APIRuntime) prepareReload(cfg *config.Config, resolver models.ScraperConfigResolverInterface) error {
	if cfg == nil {
		return fmt.Errorf("ReloadConfig: config is nil")
	}
	if r.deps.CoreDeps == nil {
		return fmt.Errorf("ReloadConfig: CoreDeps is not initialized")
	}

	return commandutil.FinalizeAndValidateScrapers(cfg, resolver)
}

func (r *APIRuntime) reloadConfigLocked(cfg *config.Config, reg *scraperutil.ScraperRegistry) error {
	r18DumpLookup, r18DumpCloser, dumpErr := commandutil.OpenR18DevDumpLookup(cfg)
	if dumpErr != nil {
		logging.Warnf("%v", dumpErr)
	}
	newRegistry := scraper.PopulateScraperRegistry(reg, scraper.ScraperRegistryConfigFromApp(cfg, reg.Names(), reg.GetAllDefaults()), r.deps.Repos.ContentIDMappingRepo, r18DumpLookup, database.NewActressDMMIDLookup(r.deps.Repos.ActressRepo))
	r.deps.CoreDeps.RetireR18DevDump(r18DumpLookup, r18DumpCloser)
	r.deps.CoreDeps.ReplaceReloadable(cfg, newRegistry)
	r.invalidateFactoriesLocked(cfg)

	return nil
}

// InvalidateWorkflowCaches refreshes the aggregator's replacement caches in-place so the next operation sees fresh genre/word/alias data.
func (r *APIRuntime) InvalidateWorkflowCaches() {
	r.workflowFactory.mu.RLock()
	cached := r.workflowFactory.value
	r.workflowFactory.mu.RUnlock()
	if cached != nil {
		factory := cached.(*workflow.WorkflowFactory)

		factory.ReloadReplacementCaches(context.Background())
	}

	r.profileCacheMu.RLock()
	profileFactories := make([]*workflow.WorkflowFactory, 0, len(r.profileSnapshots))
	for _, entry := range r.profileSnapshots {
		if entry != nil && entry.wfFactory != nil {
			profileFactories = append(profileFactories, entry.wfFactory)
		}
	}
	r.profileCacheMu.RUnlock()
	for _, pf := range profileFactories {
		pf.ReloadReplacementCaches(context.Background())
	}
}

// InvalidateWorkflowCachesOnRuntime returns a function that calls InvalidateWorkflowCaches on the given APIRuntime.
func InvalidateWorkflowCachesOnRuntime(rt *APIRuntime) func() {
	return func() {
		rt.InvalidateWorkflowCaches()
	}
}

func (r *APIRuntime) invalidateFactoriesLocked(cfg *config.Config) {
	r.apiCfg = ConfigFromAppConfig(cfg)
	r.reloadGen++

	r.workflowFactory.Invalidate()
	r.batchJobFactory.Invalidate()
	r.InvalidateProfileCache("")

	if rs := r.GetRuntime(); rs != nil {
		rs.InvalidatePosterManager()
	}
}
