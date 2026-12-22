package system

import (
	"errors"
	"fmt"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
)

// ConfigUpdateService encapsulates the business logic for validating, persisting, and applying a configuration update.
type ConfigUpdateService struct {
	rt         *core.APIRuntime
	deps       *core.APIDeps
	configFile string
	saveSparse func(cfg *config.Config, path string, ctx config.SparseSaveContext) error
	reload     func(rt *core.APIRuntime, deps *core.APIDeps, cfg *config.Config) error
	finalize   func(cfg *config.ScrapersConfig, reg models.ScraperConfigResolverInterface) error
}

// NewConfigUpdateService creates a service bound to the given runtime and config file path.
func NewConfigUpdateService(rt *core.APIRuntime, configFile string) *ConfigUpdateService {
	svc := &ConfigUpdateService{rt: rt, deps: rt.Deps(), configFile: configFile}
	svc.saveSparse = func(cfg *config.Config, path string, ctx config.SparseSaveContext) error {
		return config.NewConfigStorage(nil, nil).SaveSparse(cfg, path, ctx)
	}
	svc.reload = reloadComponents
	svc.finalize = func(cfg *config.ScrapersConfig, reg models.ScraperConfigResolverInterface) error {
		return cfg.Finalize(reg)
	}
	return svc
}

func (s *ConfigUpdateService) scraperResolver() models.ScraperConfigResolverInterface {
	if s.deps == nil || s.deps.CoreDeps == nil {
		return nil
	}
	reg := s.deps.CoreDeps.GetRegistryOptional()
	if reg == nil {
		return nil
	}
	return reg
}

func (s *ConfigUpdateService) loadDiskSnapshot() (*config.Config, error) {
	if diskCfg := s.rt.DiskConfigSnapshot(); diskCfg != nil {
		return diskCfg, nil
	}
	loaded, err := config.Load(s.configFile)
	if err != nil {
		return nil, &persistError{message: "Failed to load disk config for secret preservation"}
	}
	return loaded, nil
}

// UpdateFromDiskSnapshot clones the pre-env disk config snapshot when present (falling back to the live config otherwise), applies mutate, and runs ValidateAndApply.
func (s *ConfigUpdateService) UpdateFromDiskSnapshot(mutate func(*config.Config)) error {
	oldCfg := s.deps.CoreDeps.GetConfig()
	baseCfg := s.rt.DiskConfigSnapshot()
	if baseCfg == nil {
		baseCfg = oldCfg
	}
	newCfg := baseCfg.Clone()
	mutate(newCfg)
	return s.ValidateAndApply(oldCfg, newCfg, nil)
}

// ValidateAndApply runs the full config update pipeline.
func (s *ConfigUpdateService) ValidateAndApply(oldCfg *config.Config, newCfg *config.Config, proxyTokens map[string]string) error {
	diskCfg, err := s.loadDiskSnapshot()
	if err != nil {
		return err
	}
	preserveRedactedSecrets(diskCfg, newCfg)

	if reg := s.scraperResolver(); reg != nil {
		if err := s.finalize(&newCfg.Scrapers, reg); err != nil {
			return &validationError{message: err.Error()}
		}
	}

	if _, err := config.PrepareForPersistence(newCfg); err != nil {
		return &validationError{message: err.Error()}
	}

	runtimeCfg := newCfg.Clone()
	config.ApplyEnvironmentOverrides(runtimeCfg)
	if _, err := config.PrepareRuntime(runtimeCfg); err != nil {
		return &validationError{message: err.Error()}
	}

	if err := validateProxySaveConfig(s.deps, runtimeCfg, proxyTokens); err != nil {
		return &validationError{message: "Invalid configuration: " + err.Error()}
	}

	ctx, err := s.rt.SparseSaveContext()
	if err != nil {
		return &validationError{message: err.Error()}
	}
	if err := s.saveSparse(newCfg, s.configFile, ctx); err != nil {
		logging.Errorf("Failed to save config: %v", err)
		return &persistError{message: "Failed to save configuration"}
	}

	if err := s.reload(s.rt, s.deps, runtimeCfg); err != nil {
		logging.Errorf("Failed to reload components: %v", err)
		if saveErr := s.saveSparse(diskCfg, s.configFile, ctx); saveErr != nil {
			logging.Errorf("CRITICAL: Failed to restore old config: %v", saveErr)
			return &rollbackError{
				rollbackErr: saveErr,
				originalErr: err,
				message:     fmt.Sprintf("Configuration reload failed AND rollback save failed: %v (original: %v)", saveErr, err),
			}
		}
		return &reloadError{
			originalErr: err,
			message:     "Configuration reload failed, reverted: " + err.Error(),
		}
	}

	logging.Info("Configuration updated and reloaded successfully")
	s.rt.SetInitialConfigs(runtimeCfg, newCfg)
	return nil
}

type validationError struct {
	message string
}

func (e *validationError) Error() string { return e.message }

type persistError struct {
	message string
}

func (e *persistError) Error() string { return e.message }

type reloadError struct {
	originalErr error
	message     string
}

func (e *reloadError) Error() string { return e.message }

type rollbackError struct {
	rollbackErr error
	originalErr error
	message     string
}

func (e *rollbackError) Error() string { return e.message }

func mapConfigErrorToHTTP(err error) (int, string) {
	if err == nil {
		return 0, ""
	}
	var valErr *validationError
	if errors.As(err, &valErr) {
		return 400, err.Error()
	}
	var persistErr *persistError
	if errors.As(err, &persistErr) {
		return 500, err.Error()
	}
	var reloadErr *reloadError
	if errors.As(err, &reloadErr) {
		return 500, err.Error()
	}
	var rollbackErr *rollbackError
	if errors.As(err, &rollbackErr) {
		return 500, err.Error()
	}
	return 500, err.Error()
}
