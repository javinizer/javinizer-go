package r18devdump

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/javinizer/javinizer-go/internal/api/core"
)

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

func (h *dumpHandler) beginDumpOp(c *gin.Context) (func(), bool) {
	if !h.tryAcquireDumpOp() {
		core.WriteError(c, http.StatusConflict, "another dump operation is already in progress")
		return nil, false
	}
	taskDone := h.rt.TrackServerTask()
	if taskDone == nil {
		h.releaseDumpOp()
		core.WriteError(c, http.StatusServiceUnavailable, "server is shutting down")
		return nil, false
	}
	return taskDone, true
}

func newThrottledProgress(interval time.Duration, fn func(bytes, total int64)) func(bytes, total int64) {
	var (
		mu   sync.Mutex
		last time.Time
		seen bool
	)
	return func(bytes, total int64) {
		mu.Lock()
		now := time.Now()
		if seen && now.Sub(last) < interval {
			mu.Unlock()
			return
		}
		seen = true
		last = now
		mu.Unlock()
		fn(bytes, total)
	}
}

func (h *dumpHandler) detachActiveDumpLocked() func() {
	unlockReload := h.rt.LockReload()
	if old := h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(nil); old != nil {
		_ = old.Close()
	}
	return unlockReload
}

func (h *dumpHandler) acquireDumpSwapLock(ctx context.Context) (func(), error) {
	h.dumpMu.Lock()
	unlockReload := h.rt.LockReload()
	if err := ctx.Err(); err != nil {
		unlockReload()
		h.dumpMu.Unlock()
		return nil, err
	}
	if old := h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(nil); old != nil {
		_ = old.Close()
	}
	return func() {
		unlockReload()
		h.dumpMu.Unlock()
	}, nil
}
