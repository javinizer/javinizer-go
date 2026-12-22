package core

// WithReloadLock executes fn while holding reloadMu for writing.
func (r *APIRuntime) WithReloadLock(fn func() error) error {
	r.reloadMu.Lock()
	defer r.reloadMu.Unlock()
	return fn()
}

// LockReload holds the reload lock until the returned function is called.
func (r *APIRuntime) LockReload() func() {
	r.reloadMu.Lock()
	return r.reloadMu.Unlock
}
