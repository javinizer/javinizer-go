package core

import (
	"context"
	"fmt"
	"sync"
	"time"
)

type serverLifecycleState struct {
	serverTasksMu sync.Mutex
	serverTasksWg sync.WaitGroup
	serverCtxOnce sync.Once
	serverCtx     context.Context
	serverCancel  context.CancelFunc

	updateCheckerDone <-chan struct{}
}

// ServerCtx returns the server-lifetime context.
func (r *APIRuntime) ServerCtx() context.Context {
	r.serverCtxOnce.Do(func() {
		r.serverCtx, r.serverCancel = context.WithCancel(context.Background())
	})
	return r.serverCtx
}

// Shutdown stops background goroutines and releases resources.
func (r *APIRuntime) Shutdown() {
	r.serverTasksMu.Lock()
	r.ServerCtx()
	if r.serverCancel != nil {
		r.serverCancel()
	}
	r.serverTasksMu.Unlock()
	r.serverTasksWg.Wait()
	if r.deps != nil {
		CloseTokenStore(r.deps.TokenStore)
	}
	if r.updateCheckerDone != nil {
		<-r.updateCheckerDone
	}
}

// TrackBackgroundTask delegates to the runtime state — implemented there to keep runtime_manager.go within the API file-size budget.
func (r *APIRuntime) TrackBackgroundTask() (done func()) {
	return r.EnsureRuntime().TrackBackgroundTask()
}

// WaitBackgroundTasks delegates to the runtime state.
func (r *APIRuntime) WaitBackgroundTasks(timeout time.Duration) bool {
	state := r.GetRuntime()
	if state == nil {
		return true
	}
	return state.WaitBackgroundTasks(timeout)
}

// TrackServerDaemon registers a server-lifetime background loop that runs until ServerCtx is cancelled and must be joined by Shutdown without blocking WaitBackgroundTasks before Shutdown.
func (r *APIRuntime) TrackServerDaemon() (done func()) {
	r.serverTasksMu.Lock()
	defer r.serverTasksMu.Unlock()
	if r.ServerCtx().Err() != nil {
		return nil
	}
	r.serverTasksWg.Add(1)
	return r.serverTasksWg.Done
}

// TrackServerTask registers work that Shutdown must cancel and join before dependencies close.
func (r *APIRuntime) TrackServerTask() (done func()) {
	r.serverTasksMu.Lock()
	defer r.serverTasksMu.Unlock()
	if r.ServerCtx().Err() != nil {
		return nil
	}
	r.serverTasksWg.Add(1)
	backgroundDone := r.EnsureRuntime().TrackBackgroundTask()
	return func() {
		backgroundDone()
		r.serverTasksWg.Done()
	}
}

// CloseAfterHTTPDrain cancels and joins runtime work before releasing scraper registries and other dependencies.
func (r *APIRuntime) CloseAfterHTTPDrain(timeout time.Duration) error {
	r.Shutdown()
	if state := r.GetRuntime(); state != nil && !state.WaitBackgroundTasks(timeout) {
		return fmt.Errorf("background tasks did not drain; dependencies remain open")
	}
	r.InvalidateProfileCache("")
	if r.deps != nil && r.deps.CoreDeps != nil {
		return r.deps.CoreDeps.Close()
	}
	return nil
}
