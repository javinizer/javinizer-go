package core

import (
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/spf13/afero"
)

func (r *APIRuntime) configureStartupSweep(fs afero.Fs, repo database.BatchFileOperationRepositoryInterface) {
	r.startupSweep = func() {
		startStartupSweep(r, fs, repo)
	}
}

// StartStartupSweep starts the server-owned, one-shot replacement sweep.
func (r *APIRuntime) StartStartupSweep() {
	if r == nil {
		return
	}
	r.startupSweepOnce.Do(func() {
		if r.startupSweep != nil {
			r.startupSweep()
		}
	})
}

func startStartupSweep(rt *APIRuntime, fs afero.Fs, repo database.BatchFileOperationRepositoryInterface) {
	if rt == nil || fs == nil || repo == nil {
		return
	}

	done := rt.TrackServerTask()
	if done == nil {
		return
	}
	ctx := rt.ServerCtx()
	go func() {
		defer done()
		history.SweepOnStartupWithContext(ctx, fs, repo)
	}()
}
