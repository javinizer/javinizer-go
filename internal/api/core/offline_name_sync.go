package core

import (
	"sync"
	"time"

	"github.com/javinizer/javinizer-go/internal/actressnamesync"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
)

var newOfflineNameSyncService = actressnamesync.New

type offlineNameSyncState struct {
	offlineNameSyncInitOnce  sync.Once
	offlineNameSyncStartOnce sync.Once
	offlineNameSyncService   *actressnamesync.Service
}

// OfflineNameSync returns the startup-pinned service.
func (r *APIRuntime) OfflineNameSync() *actressnamesync.Service {
	if r == nil {
		return nil
	}
	r.offlineNameSyncInitOnce.Do(func() {
		ctx := r.ServerCtx()
		if ctx.Err() != nil || r.deps == nil || r.deps.CoreDeps == nil || !r.deps.CoreDeps.HasConfig() {
			return
		}
		repo, ok := r.deps.Repos.ActressRepo.(actressnamesync.Repository)
		if !ok {
			return
		}
		actorCfg := r.deps.CoreDeps.GetConfig().Metadata.ActressDatabase
		if err := config.ValidateOfflineNameSync(actorCfg); err != nil {
			logging.Warn("Offline name sync unavailable: invalid startup settings")
			return
		}
		cfg := actorCfg.OfflineNameSync.Effective()
		svc, err := newOfflineNameSyncService(ctx, repo, actressnamesync.Options{
			Enabled:           cfg.Enabled,
			ArtifactDirectory: cfg.ArtifactDirectory,
			MaxAge:            time.Duration(cfg.MaxAgeHours * float64(time.Hour)),
			QueueLimits: database.ActressSyncQueueLimits{
				MaxQueuedJobs:  cfg.MaxQueuedJobs,
				MaxQueuedTasks: cfg.MaxQueuedTasks,
			},
		})
		if err != nil {
			logging.Warn("Offline name sync unavailable: service initialization failed")
			return
		}
		r.offlineNameSyncService = svc
	})
	return r.offlineNameSyncService
}

// StartOfflineNameSync begins the single server-owned worker after bootstrap.
func (r *APIRuntime) StartOfflineNameSync() {
	if r == nil {
		return
	}
	r.offlineNameSyncStartOnce.Do(func() {
		done := r.TrackServerTask()
		if done == nil {
			return
		}
		svc := r.OfflineNameSync()
		if svc == nil {
			done()
			return
		}
		go func() {
			defer done()
			svc.Run()
		}()
	})
}
