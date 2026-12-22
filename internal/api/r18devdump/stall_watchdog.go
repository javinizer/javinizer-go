package r18devdump

import (
	"context"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

const dumpStallTimeout = 5 * time.Minute

type stallWatchdog struct {
	timeout time.Duration
	mu      sync.Mutex
	last    time.Time
	paused  bool
	idle    time.Duration
	stopped bool
	stop    chan struct{}
	fired   atomic.Bool
}

func newStallWatchdog(timeout time.Duration) *stallWatchdog {
	return &stallWatchdog{timeout: timeout, last: time.Now(), stop: make(chan struct{})}
}

func (w *stallWatchdog) Ping() {
	w.mu.Lock()
	w.last = time.Now()
	w.idle = 0
	w.mu.Unlock()
}

func (w *stallWatchdog) Pause() {
	w.mu.Lock()
	if !w.stopped && !w.paused {
		w.idle = time.Since(w.last)
		w.paused = true
	}
	w.mu.Unlock()
}

func (w *stallWatchdog) Resume() {
	w.mu.Lock()
	if !w.stopped && w.paused {
		w.last = time.Now().Add(-w.idle)
		w.paused = false
	}
	w.mu.Unlock()
}

func (w *stallWatchdog) reader(r io.Reader) io.Reader {
	w.Pause()
	return &stallWatchdogReader{r: r, watchdog: w}
}

type stallWatchdogReader struct {
	r        io.Reader
	watchdog *stallWatchdog
}

func (r *stallWatchdogReader) Read(p []byte) (int, error) {
	r.watchdog.Resume()
	defer r.watchdog.Pause()
	return r.r.Read(p)
}

func (w *stallWatchdog) Stop() {
	w.mu.Lock()
	if !w.stopped {
		w.stopped = true
		close(w.stop)
	}
	w.mu.Unlock()
}

func (w *stallWatchdog) Fired() bool { return w.fired.Load() }

func (w *stallWatchdog) tryFire(now time.Time, onTimeout func()) bool {
	w.mu.Lock()
	idle := now.Sub(w.last)
	if w.paused {
		idle = w.idle
	}
	if w.stopped || idle < w.timeout {
		w.mu.Unlock()
		return false
	}
	w.stopped = true
	close(w.stop)
	w.mu.Unlock()
	w.fired.Store(true)
	onTimeout()
	return true
}

func (w *stallWatchdog) run(ctx context.Context, onTimeout func()) {
	interval := w.timeout / 4
	if interval <= 0 {
		interval = time.Millisecond
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-w.stop:
			return
		case <-ctx.Done():
			return
		case now := <-t.C:
			if w.tryFire(now, onTimeout) {
				return
			}
		}
	}
}
