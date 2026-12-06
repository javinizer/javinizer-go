package core

import (
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

// SetInitialConfigs publishes the runtime config and disk-origin snapshot as a
// single atomic unit under reloadMu.
func (r *APIRuntime) SetInitialConfigs(runtimeCfg, diskCfg *config.Config) {
	r.reloadMu.Lock()
	defer r.reloadMu.Unlock()
	if runtimeCfg != nil && r.deps != nil && r.deps.CoreDeps != nil {
		r.deps.CoreDeps.SetConfig(runtimeCfg)
	}
	if diskCfg != nil {
		r.diskConfigSnapshot = diskCfg.Clone()
	} else {
		r.diskConfigSnapshot = nil
	}
}

func (r *APIRuntime) activeRegistryLocked() *scraperutil.ScraperRegistry {
	if r.deps == nil || r.deps.CoreDeps == nil || r.deps.CoreDeps.ScraperRegistry == nil {
		return nil
	}
	return r.deps.CoreDeps.GetRegistry()
}

// PublishPersistedConfig atomically finalizes and publishes runtimeCfg,
// invalidates cached factories, and records diskCfg as the latest pre-env disk
// snapshot.
func (r *APIRuntime) PublishPersistedConfig(runtimeCfg, diskCfg *config.Config) {
	r.reloadMu.Lock()
	defer r.reloadMu.Unlock()
	if reg := r.activeRegistryLocked(); reg != nil {
		_ = runtimeCfg.Scrapers.Finalize(reg)
	}
	runtimeCfg.RecomputeWarnings()
	r.deps.CoreDeps.SetConfig(runtimeCfg)
	r.invalidateFactoriesLocked(runtimeCfg)
	r.diskConfigSnapshot = diskCfg.Clone()
}

// SparseSaveContext builds a sparse YAML save context populated with the active
// registry's known scraper names and default settings.
func (r *APIRuntime) SparseSaveContext() (config.SparseSaveContext, error) {
	var names []string
	var defaults map[string]models.ScraperSettings
	r.reloadMu.RLock()
	reg := r.activeRegistryLocked()
	r.reloadMu.RUnlock()
	if reg != nil {
		names = reg.Names()
		defaults = reg.GetAllDefaults()
	}
	return config.BuildSparseSaveContextWithScrapers(names, defaults)
}

// DiskConfigSnapshot returns the cached pre-env disk config, or nil if no
// snapshot has been published yet.
func (r *APIRuntime) DiskConfigSnapshot() *config.Config {
	r.reloadMu.RLock()
	cfg := r.diskConfigSnapshot
	r.reloadMu.RUnlock()
	if cfg == nil {
		return nil
	}
	return cfg.Clone()
}
