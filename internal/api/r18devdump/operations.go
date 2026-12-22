package r18devdump

func (h *dumpHandler) tryAcquireDumpOp() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.running {
		return false
	}
	h.running = true
	return true
}

func (h *dumpHandler) releaseDumpOp() {
	h.mu.Lock()
	h.running = false
	h.mu.Unlock()
}
