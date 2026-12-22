package core

import (
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/update"
)

func startUpdateChecker(rt *APIRuntime, cfg *config.Config, opts update.ServiceOptions) {
	if cfg == nil || !cfg.System.VersionCheckEnabled {
		return
	}

	svc := update.NewServiceWithOptions(update.UpdateConfig{
		Enabled:                   cfg.System.VersionCheckEnabled,
		VersionCheckIntervalHours: cfg.System.VersionCheckIntervalHours,
		StableOnly:                cfg.System.VersionCheckStableOnly,
	}, opts)

	ctx := rt.ServerCtx()

	svc.BackgroundCheck(ctx)

	rt.updateCheckerDone = svc.StartBackgroundCheck(ctx, svc.Interval())
	logging.Infof("Background update checker started (interval: %s)", svc.Interval())
}
