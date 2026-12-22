package core

import (
	"context"
	"fmt"
	"time"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/eventlog"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/javinizer/javinizer-go/internal/update"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/spf13/afero"
)

// BootstrapAPI initializes the full API dependency stack from a config: CoreDeps (database, scraper registry, seeded word replacements) → API-specific services.
func BootstrapAPI(cfg *config.Config, configFile string, auth commandutil.AuthProvider) (*APIDeps, *APIRuntime, error) {
	if cfg == nil {
		return nil, nil, fmt.Errorf("config cannot be nil")
	}

	coreDeps, err := commandutil.NewDependencies(cfg)
	if err != nil {
		return nil, nil, err
	}

	return bootstrapAPIDeps(cfg, configFile, auth, coreDeps)
}

func bootstrapAPIDeps(cfg *config.Config, configFile string, auth commandutil.AuthProvider, coreDeps *commandutil.CoreDeps) (*APIDeps, *APIRuntime, error) {
	logging.Infof("Registered %d scrapers", len(coreDeps.ScraperRegistry.GetAllInstances()))

	repos := coreDeps.DB.Repositories()

	if retention := cfg.Metadata.ActressDatabase.CandidateRetentionDays; retention > 0 {
		if pruned, err := repos.ActressRepo.DeleteStaleCandidates(context.Background(), time.Now().AddDate(0, 0, -retention)); err != nil {
			logging.Warnf("candidate GC failed: %v", err)
		} else if pruned > 0 {
			logging.Infof("candidate GC pruned %d stale candidate identities", pruned)
		}
	}

	sharedEngine := template.NewEngine()
	fs := afero.NewOsFs()
	eventEmitter := eventlog.NewEmitter(repos.EventRepo)
	jobStore := worker.NewJobStore(repos.JobRepo, repos.BatchFileOpRepo, repos.MovieRepo, cfg.System.TempDir, sharedEngine, fs, worker.WithActressRepo(repos.ActressRepo), worker.WithHistoryRepo(repos.HistoryRepo), worker.WithEventEmitter(eventEmitter), worker.WithEditTransactor(coreDeps.DB), worker.WithCollisionRepo(repos.CreditCollisionRepo))
	pruneSweeper := history.NewReplacementSweeper(fs, repos.BatchFileOpRepo)
	if setter, ok := repos.JobRepo.(interface {
		SetOrganizedJobPruneHook(func(context.Context, []models.BatchFileOperation) error)
	}); ok {
		setter.SetOrganizedJobPruneHook(pruneSweeper.PruneOperationBackups)
	}
	reverter := history.NewReverter(fs, repos.BatchFileOpRepo)

	apiDeps := &APIDeps{
		CoreDeps:     coreDeps,
		ConfigFile:   configFile,
		Repos:        repos,
		EventEmitter: eventEmitter,
		Reverter:     reverter,
		JobStore:     jobStore,
		Auth:         auth,
		TokenStore:   NewTokenStore(),
		Fs:           fs,
	}

	rt := NewAPIRuntime(apiDeps)

	rt.SetConfig(cfg)
	rt.EnsureRuntime()
	rt.OfflineNameSync()
	rt.OfflineScrapeEvidence()

	rt.configureStartupSweep(fs, repos.BatchFileOpRepo)

	if configFile != "" {
		if diskCfg, err := config.Load(configFile); err == nil {
			rt.SetInitialConfigs(cfg, diskCfg)
		}
	}

	startUpdateChecker(rt, cfg, update.ServiceOptions{})

	startImageCacheCleanup(rt, imageCacheCleanupOptions{})

	if err := eventEmitter.EmitSystemEvent(context.Background(), "server", "Javinizer API server initialized", models.SeverityInfo, map[string]any{
		"host": cfg.Server.Host,
		"port": cfg.Server.Port,
	}); err != nil {
		logging.Warnf("Failed to emit server startup event: %v", err)
	}

	return apiDeps, rt, nil
}
