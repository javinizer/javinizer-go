package core

import (
	"fmt"
	"sync"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

type lazyValue struct {
	value   any
	gen     uint64
	mu      sync.RWMutex
	build   func() any
	isEmpty func(any) bool
}

func newLazyValue(build func() any, isEmpty func(any) bool) *lazyValue {
	return &lazyValue{build: build, isEmpty: isEmpty}
}

func (lv *lazyValue) Get() any {
	for {
		lv.mu.RLock()
		v, gen := lv.value, lv.gen
		lv.mu.RUnlock()
		if !lv.isEmpty(v) {
			return v
		}

		newVal := lv.build()

		lv.mu.Lock()
		if lv.gen != gen {
			lv.mu.Unlock()
			continue
		}
		if lv.isEmpty(lv.value) {
			lv.value = newVal
		}
		v = lv.value
		lv.mu.Unlock()
		return v
	}
}

func (lv *lazyValue) Invalidate() {
	lv.mu.Lock()
	lv.value = nil
	lv.gen++
	lv.mu.Unlock()
}

// APIRuntime owns hot-reload, cache invalidation, and factory lifecycle for APIDeps.
type APIRuntime struct {
	deps *APIDeps

	apiMu sync.RWMutex

	reloadMu sync.RWMutex

	apiCfg APIConfig

	diskConfigSnapshot *config.Config

	reloadGen uint64

	workflowFactory *lazyValue
	batchJobFactory *lazyValue

	profileCacheMu   sync.RWMutex
	profileSnapshots map[string]*profileSnapshotEntry

	Runtime *RuntimeState

	reloadPauseAfterRegistry func()
	reloadPauseAfterAPICfg   func()

	serverLifecycleState
	offlineNameSyncState
	offlineScrapeEvidenceState

	startupSweepOnce sync.Once
	startupSweep     func()
}

// NewAPIRuntime creates an APIRuntime owning the built-in TokenStore cleanup worker.
func NewAPIRuntime(deps *APIDeps) *APIRuntime {
	r := &APIRuntime{deps: deps}
	r.workflowFactory = newLazyValue(r.buildWorkflowFactoryLocked, func(v any) bool { return v == nil })
	r.batchJobFactory = newLazyValue(r.buildBatchJobFactoryLocked, func(v any) bool { return v == nil })
	return r
}

// Deps returns the underlying APIDeps for DI wiring.
func (r *APIRuntime) Deps() *APIDeps {
	return r.deps
}

// InitAPIConfig initializes apiCfg from CoreDeps before handlers run.
func (r *APIRuntime) InitAPIConfig() {
	r.reloadMu.Lock()
	defer r.reloadMu.Unlock()
	if r.deps.CoreDeps == nil || !r.deps.CoreDeps.HasConfig() {
		return
	}
	r.apiCfg = ConfigFromAppConfig(r.deps.CoreDeps.GetConfig())
}

// EnsureRuntime initializes and returns the runtime state.
func (r *APIRuntime) EnsureRuntime() *RuntimeState {
	r.apiMu.Lock()
	defer r.apiMu.Unlock()
	if r.Runtime == nil {
		r.Runtime = NewRuntimeState()
	}
	return r.Runtime
}

// GetAPIConfig returns the current APIConfig snapshot.
func (r *APIRuntime) GetAPIConfig() APIConfig {
	r.reloadMu.RLock()
	cfg := r.apiCfg
	r.reloadMu.RUnlock()
	return cfg
}

// GetRuntime returns the runtime state (thread-safe).
func (r *APIRuntime) GetRuntime() *RuntimeState {
	r.apiMu.RLock()
	rt := r.Runtime
	r.apiMu.RUnlock()
	return rt
}

// RuntimeSnapshot captures config, registry, and apiCfg from a single reload epoch.
type RuntimeSnapshot struct {
	rt                     *APIRuntime
	cfg                    *config.Config
	registry               *scraperutil.ScraperRegistry
	apiCfg                 APIConfig
	gen                    uint64
	runProfile             *profile.Profile
	profileWorkflowFactory *workflow.WorkflowFactory
	profileBatchJobFactory worker.BatchJobFactoryInterface
	profilePosterManager   poster.PosterManagerInterface
}

// Config returns the application config captured in this snapshot.
func (s *RuntimeSnapshot) Config() *config.Config { return s.cfg }

// APIConfig returns the narrow API-layer config captured in this snapshot.
func (s *RuntimeSnapshot) APIConfig() APIConfig { return s.apiCfg }

// Registry returns the scraper registry captured in this snapshot.
func (s *RuntimeSnapshot) Registry() *scraperutil.ScraperRegistry { return s.registry }

// RT returns the underlying APIRuntime for non-config-coupled DI access only.
func (s *RuntimeSnapshot) RT() *APIRuntime { return s.rt }

// DownloadProxyResolvers returns registered scrapers that resolve per-host media proxies, ordered by scraper priority.
func (s *RuntimeSnapshot) DownloadProxyResolvers() []models.DownloadProxyResolver {
	if s == nil || s.registry == nil {
		return nil
	}
	return s.registry.CollectDownloadProxyResolvers(s.apiCfg.ScraperPriority)
}

// Snapshot captures config, registry, and apiCfg under a single reloadMu.RLock.
func (r *APIRuntime) Snapshot() *RuntimeSnapshot {
	r.reloadMu.RLock()
	defer r.reloadMu.RUnlock()
	var cfg *config.Config
	var registry *scraperutil.ScraperRegistry
	if r.deps != nil && r.deps.CoreDeps != nil {
		if r.deps.CoreDeps.HasConfig() {
			cfg = r.deps.CoreDeps.GetConfig()
		}
		registry = r.deps.CoreDeps.GetRegistryOptional()
	}
	return &RuntimeSnapshot{
		rt:       r,
		cfg:      cfg,
		registry: registry,
		apiCfg:   r.apiCfg,
		gen:      r.reloadGen,
	}
}

// WorkflowFactory returns a factory for this snapshot's reload epoch.
func (s *RuntimeSnapshot) WorkflowFactory() (*workflow.WorkflowFactory, error) {
	if s.ProfileID() != "" {
		if s.profileWorkflowFactory == nil {
			return nil, fmt.Errorf("workflow factory not available — check profile config and registry")
		}
		return s.profileWorkflowFactory, nil
	}
	r := s.rt
	r.reloadMu.RLock()
	sameEpoch := r.reloadGen == s.gen
	var cached any
	if sameEpoch {
		cached = r.workflowFactory.Get()
	}
	r.reloadMu.RUnlock()
	if sameEpoch && cached != nil {
		return cached.(*workflow.WorkflowFactory), nil
	}
	if sameEpoch {
		return nil, fmt.Errorf("workflow factory not available — check config and registry")
	}
	f := buildWorkflowFactoryFrom(s.cfg, s.registry, r.deps.Repos)
	if f == nil {
		return nil, fmt.Errorf("workflow factory not available — check config and registry")
	}
	return f.(*workflow.WorkflowFactory), nil
}

// PosterGen returns the cached PosterGenerator from a factory consistent with this snapshot.
func (s *RuntimeSnapshot) PosterGen() poster.PosterGenerator {
	f, err := s.WorkflowFactory()
	if err != nil || f.PosterGen() == nil {
		return nil
	}
	return f.PosterGen()
}

// BatchWorkflow constructs a batch workflow from a factory consistent with this snapshot, so the workflow's cfg/registry match snap.APIConfig().
func (s *RuntimeSnapshot) BatchWorkflow(jobID string) (workflow.WorkflowInterface, error) {
	factory, err := s.WorkflowFactory()
	if err != nil {
		return nil, err
	}
	return factory.NewWorkflow(jobID)
}

// ScanOnlyWorkflow constructs a scan-only workflow from a factory consistent with this snapshot.
func (s *RuntimeSnapshot) ScanOnlyWorkflow() (workflow.WorkflowInterface, error) {
	factory, err := s.WorkflowFactory()
	if err != nil {
		return nil, err
	}
	return factory.NewScanOnlyWorkflow(), nil
}

// Matcher constructs a matcher from the snapshot's APIConfig.
func (s *RuntimeSnapshot) Matcher() matcher.MatcherInterface {
	return newMatcherFromAPIConfig(s.apiCfg)
}

func newMatcherFromAPIConfig(apiCfg APIConfig) matcher.MatcherInterface {
	matchCfg := apiCfg.MatcherConfig()
	mat, err := matcher.NewMatcher(&matcher.Config{
		RegexEnabled: matchCfg.RegexEnabled,
		RegexPattern: matchCfg.RegexPattern,
	})
	if err != nil {
		logging.Warnf("Failed to create matcher from APIConfig: %v", err)
		return nil
	}
	return mat
}

// BatchJobFactory returns a BatchJobFactory for this snapshot's reload epoch.
func (s *RuntimeSnapshot) BatchJobFactory() worker.BatchJobFactoryInterface {
	if s.ProfileID() != "" {
		return s.profileBatchJobFactory
	}
	r := s.rt
	r.reloadMu.RLock()
	sameEpoch := r.reloadGen == s.gen
	var cached any
	if sameEpoch {
		cached = r.batchJobFactory.Get()
	}
	r.reloadMu.RUnlock()
	if sameEpoch && cached != nil {
		return cached.(worker.BatchJobFactoryInterface)
	}
	if sameEpoch {
		return nil
	}
	posterGen := s.PosterGen()
	if posterGen == nil {
		logging.Error("snapshot.BatchJobFactory: workflow factory PosterGen is nil — cannot construct batch job factory without it")
		return nil
	}
	return r.newBatchJobFactory(s.apiCfg, posterGen, false)
}

// NewSnapshotForTesting builds a RuntimeSnapshot without CoreDeps for unit tests.
func NewSnapshotForTesting(rt *APIRuntime, apiCfg APIConfig) *RuntimeSnapshot {
	return &RuntimeSnapshot{rt: rt, apiCfg: apiCfg}
}

func (r *APIRuntime) newBatchJobFactory(apiCfg APIConfig, posterGen poster.PosterGenerator, updateStore bool) worker.BatchJobFactoryInterface {
	mat := newMatcherFromAPIConfig(apiCfg)
	workerBatchCfg := workerBatchConfigFromAPIConfig(apiCfg)
	if updateStore {
		r.deps.JobStore.SetReconstructionDeps(mat, posterGen, workerBatchCfg)
	}
	return worker.NewBatchJobFactory(r.deps.JobStore, nil, mat, posterGen, workerBatchCfg, r.deps.EventEmitter)
}

func (r *APIRuntime) buildWorkflowFactoryLocked() any {
	return buildWorkflowFactoryFrom(r.deps.CoreDeps.GetConfig(), r.deps.CoreDeps.GetRegistry(), r.deps.Repos)
}

func buildWorkflowFactoryFrom(cfg *config.Config, registry *scraperutil.ScraperRegistry, repos database.Repositories) any {
	factory, err := workflow.NewWorkflowFactoryFromRepos(cfg, registry, repos)
	if err != nil {
		if factory == nil {
			logging.Errorf("Failed to create workflow factory config: %v", err)
			return nil
		}
		logging.Warnf("Workflow factory created with nil scraper — full workflows unavailable: %v", err)
	}
	return factory
}

func (r *APIRuntime) getWorkflowFactory() (*workflow.WorkflowFactory, error) {
	r.reloadMu.RLock()
	defer r.reloadMu.RUnlock()
	f := r.workflowFactory.Get()
	if f == nil {
		return nil, fmt.Errorf("workflow factory not available — check config and registry")
	}
	return f.(*workflow.WorkflowFactory), nil
}

// GetWorkflow constructs a scrape-only Workflow from the cached factory.
func (r *APIRuntime) GetWorkflow() workflow.WorkflowInterface {
	factory, err := r.getWorkflowFactory()
	if err != nil {
		logging.Errorf("Failed to create workflow factory: %v", err)
		return nil
	}
	wf, err := factory.NewScrapeOnlyWorkflow()
	if err != nil {
		logging.Errorf("Failed to create scrape-only workflow: %v", err)
		return nil
	}
	return wf
}

func (r *APIRuntime) buildBatchJobFactoryLocked() any {
	var posterGen poster.PosterGenerator
	if f := r.workflowFactory.Get(); f != nil {
		posterGen = f.(*workflow.WorkflowFactory).PosterGen()
	}
	if posterGen == nil {
		logging.Error("buildBatchJobFactory: workflow factory PosterGen is nil — cannot construct batch job factory without it")
		return nil
	}

	return r.newBatchJobFactory(r.apiCfg, posterGen, true)
}

// NewMatcher constructs a MatcherInterface from the current APIConfig snapshot.
func (r *APIRuntime) NewMatcher() matcher.MatcherInterface {
	return newMatcherFromAPIConfig(r.GetAPIConfig())
}

// GetBatchWorkflow constructs a per-job workflow from the cached factory.
func (r *APIRuntime) GetBatchWorkflow(jobID string) (workflow.WorkflowInterface, error) {
	factory, err := r.getWorkflowFactory()
	if err != nil {
		return nil, err
	}
	return factory.NewWorkflow(jobID)
}

// GetPosterGen returns the cached PosterGenerator, or nil if unavailable.
func (r *APIRuntime) GetPosterGen() poster.PosterGenerator {
	if wf, err := r.getWorkflowFactory(); err == nil && wf.PosterGen() != nil {
		return wf.PosterGen()
	}
	return nil
}

// GetPosterManager returns a cached PosterManager using an SSRF-safe HTTP client.
func (r *APIRuntime) GetPosterManager() poster.PosterManagerInterface {
	rs := r.GetRuntime()
	r.reloadMu.RLock()
	defer r.reloadMu.RUnlock()
	if !r.deps.CoreDeps.HasConfig() {
		return nil
	}
	cfg := r.deps.CoreDeps.GetConfig()
	registry := r.deps.CoreDeps.GetRegistryOptional()

	if rs == nil {
		return newPosterManagerFromConfig(r.deps.GetFs(), cfg, registry)
	}

	return rs.GetPosterManager(func() poster.PosterManagerInterface {
		return newPosterManagerFromConfig(r.deps.GetFs(), cfg, registry)
	})
}

// SetConfig updates cfg and invalidates cached factories atomically under reloadMu.
func (r *APIRuntime) SetConfig(cfg *config.Config) {
	if r.deps.CoreDeps == nil {
		r.deps.CoreDeps = &commandutil.CoreDeps{}
	}
	r.reloadMu.Lock()
	defer r.reloadMu.Unlock()
	r.deps.CoreDeps.SetConfig(cfg)
	r.invalidateFactoriesLocked(cfg)
}
