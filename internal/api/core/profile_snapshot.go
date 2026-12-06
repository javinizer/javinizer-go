package core

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/scraper"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/spf13/afero"
)

// ErrProfileNotFound is returned when a requested profile cannot be found.
var ErrProfileNotFound = errors.New("profile not found")

type profileSnapshotEntry struct {
	reloadGen       uint64
	version         uint64
	profileID       string
	profileSlug     string
	profileName     string
	profileDestDir  string
	cfg             *config.Config
	registry        *scraperutil.ScraperRegistry
	apiCfg          APIConfig
	wfFactory       *workflow.WorkflowFactory
	batchJobFactory worker.BatchJobFactoryInterface
	posterManager   poster.PosterManagerInterface
}

// PosterManager returns the poster manager for the snapshot.
func (s *RuntimeSnapshot) PosterManager() poster.PosterManagerInterface {
	if s.profilePosterManager != nil {
		return s.profilePosterManager
	}
	if s.cfg == nil {
		return nil
	}
	r := s.rt
	buildFromSnap := func() poster.PosterManagerInterface {
		return newPosterManagerFromConfig(r.deps.GetFs(), s.cfg)
	}
	if s.profileID != "" {
		return buildFromSnap()
	}
	rs := r.GetRuntime()
	if rs == nil {
		return buildFromSnap()
	}
	r.reloadMu.RLock()
	if r.reloadGen != s.gen {
		r.reloadMu.RUnlock()
		return buildFromSnap()
	}
	defer r.reloadMu.RUnlock()
	return rs.GetPosterManager(buildFromSnap)
}

// PosterManagerForTempDir returns a poster manager targeting tempDir, reusing
// the cached snapshot poster manager when tempDir matches the snapshot config.
func (s *RuntimeSnapshot) PosterManagerForTempDir(tempDir string) poster.PosterManagerInterface {
	if tempDir == "" || filepath.Clean(tempDir) == filepath.Clean(s.apiCfg.TempDir) {
		return s.PosterManager()
	}
	if s.cfg == nil {
		return s.PosterManager()
	}
	return newPosterManagerFromConfigWithTempDir(s.rt.deps.GetFs(), s.cfg, tempDir)
}

func newPosterManagerFromConfig(fs afero.Fs, cfg *config.Config) poster.PosterManagerInterface {
	return newPosterManagerFromConfigWithTempDir(fs, cfg, cfg.System.TempDir)
}

func newPosterManagerFromConfigWithTempDir(fs afero.Fs, cfg *config.Config, tempDir string) poster.PosterManagerInterface {
	httpClient := NewMediaProxyHTTPClient(cfg.Scrapers.Proxy, cfg.Output.Download.DownloadProxy, 0)
	idleTimeout := time.Duration(cfg.Output.Download.DownloadTimeout) * time.Second
	setPosterHeaderTimeout(httpClient, idleTimeout)
	return poster.NewPosterManager(fs, tempDir, httpClient, idleTimeout)
}

func workerBatchConfigFromAPIConfig(apiCfg APIConfig) worker.BatchJobConfig {
	batchCfg := apiCfg.BatchConfig()
	return worker.BatchJobConfig{
		MaxWorkers:      batchCfg.MaxWorkers,
		WorkerTimeout:   batchCfg.WorkerTimeout,
		RequestTimeout:  batchCfg.RequestTimeout,
		ScraperPriority: batchCfg.ScraperPriority,
		NFOEnabled:      batchCfg.NFOEnabled,
		PosterDisabled:  !batchCfg.DownloadPoster,
	}
}

// WorkerBatchConfig returns the worker batch configuration for the snapshot.
func (s *RuntimeSnapshot) WorkerBatchConfig() worker.BatchJobConfig {
	if s == nil {
		return worker.BatchJobConfig{}
	}
	return workerBatchConfigFromAPIConfig(s.apiCfg)
}

// ProfileID returns the profile ID associated with the snapshot.
func (s *RuntimeSnapshot) ProfileID() string {
	if s == nil {
		return ""
	}
	return s.profileID
}

// ProfileName returns the profile name associated with the snapshot.
func (s *RuntimeSnapshot) ProfileName() string {
	if s == nil {
		return ""
	}
	return s.profileName
}

// ProfileDestinationDir returns the profile destination directory associated with the snapshot.
func (s *RuntimeSnapshot) ProfileDestinationDir() string {
	if s == nil {
		return ""
	}
	return s.profileDestDir
}

// EffectiveProfileConfig computes the merged and validated config for a profile.
func (r *APIRuntime) EffectiveProfileConfig(p *profile.Profile) (*config.Config, error) {
	if r == nil || r.deps == nil || r.deps.CoreDeps == nil || !r.deps.CoreDeps.HasConfig() {
		return nil, fmt.Errorf("base config is not initialized")
	}
	r.reloadMu.RLock()
	baseCfg := r.deps.CoreDeps.GetConfig()
	r.reloadMu.RUnlock()

	mergedCfg, _, err := mergeAndValidateProfileConfig(baseCfg, p)
	return mergedCfg, err
}

func mergeAndValidateProfileConfig(baseCfg *config.Config, p *profile.Profile) (*config.Config, *scraperutil.ScraperRegistry, error) {
	mergedCfg, err := profile.ApplyProfile(baseCfg, p)
	if err != nil {
		return nil, nil, err
	}
	reg := commandutil.NewRegisteredScraperRegistry(nil)
	if err := commandutil.FinalizeAndValidateScrapers(mergedCfg, reg); err != nil {
		return nil, nil, err
	}
	return mergedCfg, reg, nil
}

// InvalidateProfileCache clears cached runtime snapshots for a profile or all profiles.
func (r *APIRuntime) InvalidateProfileCache(profileID string) {
	if r == nil {
		return
	}
	r.profileCacheMu.Lock()
	defer r.profileCacheMu.Unlock()
	r.invalidateProfileCacheLocked(profileID)
}

func (r *APIRuntime) invalidateProfileCacheLocked(profileID string) {
	if len(r.profileSnapshots) == 0 {
		return
	}
	if profileID == "" {
		for id, entry := range r.profileSnapshots {
			if entry != nil && entry.registry != nil && r.deps != nil && r.deps.CoreDeps != nil {
				r.deps.CoreDeps.RetireRegistry(entry.registry)
			}
			delete(r.profileSnapshots, id)
		}
		return
	}
	if entry, ok := r.profileSnapshots[profileID]; ok {
		if entry != nil && entry.registry != nil && r.deps != nil && r.deps.CoreDeps != nil {
			r.deps.CoreDeps.RetireRegistry(entry.registry)
		}
		delete(r.profileSnapshots, profileID)
	}
}

// SnapshotForProfile returns a runtime snapshot configured for the given profile.
func (r *APIRuntime) SnapshotForProfile(ctx context.Context, profileID string) (*RuntimeSnapshot, error) {
	key := strings.TrimSpace(profileID)
	if key == "" {
		return r.Snapshot(), nil
	}
	if r == nil || r.deps == nil || r.deps.Repos.ProfileRepo == nil {
		return nil, ErrProfileNotFound
	}
	m, err := r.deps.Repos.ProfileRepo.FindByIDOrSlugOrName(ctx, key)
	if err != nil {
		if database.IsNotFound(err) {
			return nil, ErrProfileNotFound
		}
		return nil, err
	}
	p, err := profile.DecodeModel(m)
	if err != nil {
		return nil, err
	}
	if r.deps.CoreDeps == nil || !r.deps.CoreDeps.HasConfig() {
		return nil, fmt.Errorf("base config is not initialized")
	}

	r.reloadMu.RLock()
	baseCfg := r.deps.CoreDeps.GetConfig()
	baseGen := r.reloadGen
	dumpLookup := r.deps.CoreDeps.GetR18DevDumpLookup()
	r.profileCacheMu.RLock()
	cached := r.profileSnapshots[p.ID]
	if cached != nil && cached.reloadGen == baseGen && cached.version == p.Version {
		snap := r.snapshotFromProfileEntry(cached)
		r.profileCacheMu.RUnlock()
		r.reloadMu.RUnlock()
		return snap, nil
	}
	r.profileCacheMu.RUnlock()
	r.reloadMu.RUnlock()

	mergedCfg, reg, err := mergeAndValidateProfileConfig(baseCfg, p)
	if err != nil {
		return nil, err
	}
	newReg := scraper.PopulateScraperRegistry(
		reg,
		scraper.ScraperRegistryConfigFromApp(mergedCfg, reg.Names(), reg.GetAllDefaults()),
		r.deps.Repos.ContentIDMappingRepo,
		dumpLookup,
		database.NewActressDMMIDLookup(r.deps.Repos.ActressRepo),
	)
	apiCfg := ConfigFromAppConfig(mergedCfg)
	var wfFactory *workflow.WorkflowFactory
	if raw := buildWorkflowFactoryFrom(mergedCfg, newReg, r.deps.Repos); raw != nil {
		wfFactory = raw.(*workflow.WorkflowFactory)
	}
	var batchJobFactory worker.BatchJobFactoryInterface
	if wfFactory != nil && wfFactory.PosterGen() != nil {
		matcherIface := newMatcherFromAPIConfig(apiCfg)
		workerBatchCfg := workerBatchConfigFromAPIConfig(apiCfg)
		batchJobFactory = worker.NewBatchJobFactory(
			r.deps.JobStore,
			nil,
			matcherIface,
			wfFactory.PosterGen(),
			workerBatchCfg,
			r.deps.EventEmitter,
		)
	}
	posterMgr := newPosterManagerFromConfig(r.deps.GetFs(), mergedCfg)

	entry := &profileSnapshotEntry{
		reloadGen:       baseGen,
		version:         p.Version,
		profileID:       p.ID,
		profileSlug:     p.Slug,
		profileName:     p.Name,
		profileDestDir:  p.DestinationDir,
		cfg:             mergedCfg,
		registry:        newReg,
		apiCfg:          apiCfg,
		wfFactory:       wfFactory,
		batchJobFactory: batchJobFactory,
		posterManager:   posterMgr,
	}

	return r.publishProfileSnapshotEntry(p, baseGen, entry), nil
}

func (r *APIRuntime) publishProfileSnapshotEntry(p *profile.Profile, baseGen uint64, entry *profileSnapshotEntry) *RuntimeSnapshot {
	r.reloadMu.RLock()
	if r.reloadGen == baseGen {
		r.profileCacheMu.Lock()
		if existing := r.profileSnapshots[p.ID]; existing != nil && existing.reloadGen == baseGen && existing.version == p.Version {
			r.profileCacheMu.Unlock()
			r.reloadMu.RUnlock()
			_ = entry.registry.Close()
			return r.snapshotFromProfileEntry(existing)
		}
		if r.profileSnapshots == nil {
			r.profileSnapshots = make(map[string]*profileSnapshotEntry)
		}
		if existing := r.profileSnapshots[p.ID]; existing != nil && existing.registry != nil {
			r.deps.CoreDeps.RetireRegistry(existing.registry)
		}
		r.profileSnapshots[p.ID] = entry
		r.profileCacheMu.Unlock()
		r.reloadMu.RUnlock()
		return r.snapshotFromProfileEntry(entry)
	}
	r.reloadMu.RUnlock()
	r.deps.CoreDeps.RetireRegistry(entry.registry)
	return r.snapshotFromProfileEntry(entry)
}

func (r *APIRuntime) snapshotFromProfileEntry(entry *profileSnapshotEntry) *RuntimeSnapshot {
	return &RuntimeSnapshot{
		rt:                     r,
		cfg:                    entry.cfg,
		registry:               entry.registry,
		apiCfg:                 entry.apiCfg,
		gen:                    entry.reloadGen,
		profileID:              entry.profileID,
		profileName:            entry.profileName,
		profileDestDir:         entry.profileDestDir,
		profileWorkflowFactory: entry.wfFactory,
		profileBatchJobFactory: entry.batchJobFactory,
		profilePosterManager:   entry.posterManager,
	}
}
