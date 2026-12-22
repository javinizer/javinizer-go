package history

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/spf13/afero"
)

type sweepBusyMarkerClaim struct {
	ctx     context.Context
	release func()
	epoch   uint64
	revoked atomic.Bool

	mu          sync.Mutex
	destRelease func()
	reclaimed   bool

	released atomic.Bool
	wedged   atomic.Bool

	reclaimStarted bool
	admitResolved  chan struct{}

	dest string

	fs    afero.Fs
	token string

	admitMu   sync.Mutex
	admitHeld bool
}

func (c *sweepBusyMarkerClaim) revoke() { c.revoked.Store(true) }

func (c *sweepBusyMarkerClaim) isRevoked() bool { return c != nil && c.revoked.Load() }

var sweepClaimRevokedLogFn = func(phase string, epoch uint64, backup, dest string) {
	logging.Warnf("replacement sweep claim (epoch %d) for destination %s was reclaimed after its sweep was abandoned — abandoning at the %s without further mutation; the journal entry keeps its pre-mutation classification and %s stays as classified", epoch, dest, phase, backup)
}

func (c *sweepBusyMarkerClaim) abandonIfRevoked(phase, backup, dest string) bool {
	if c == nil {
		return false
	}
	c.releaseAdmit()
	if !c.admitMu.TryLock() {
		sweepClaimRevokedLogFn(phase, c.epoch, backup, dest)
		return true
	}
	if c.isRevoked() || (c.token != "" && c.fs != nil && !fsutil.ReplacementBusyMarkerIsOurs(c.fs, dest, c.token)) {
		c.admitMu.Unlock()
		sweepClaimRevokedLogFn(phase, c.epoch, backup, dest)
		return true
	}
	c.admitHeld = true
	return false
}

func (c *sweepBusyMarkerClaim) releaseAdmit() {
	if c == nil || !c.admitHeld {
		return
	}
	c.admitHeld = false
	c.admitMu.Unlock()
}

func (c *sweepBusyMarkerClaim) bindDestLock(release func()) bool {
	var once sync.Once
	guarded := func() { once.Do(release) }
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reclaimed {
		return false
	}
	c.destRelease = guarded
	return true
}

func (c *sweepBusyMarkerClaim) releaseDestLock() {
	c.mu.Lock()
	destRelease := c.destRelease
	c.mu.Unlock()
	if destRelease != nil {
		destRelease()
	}
}

var sweepReclaimReleaseGrace = 250 * time.Millisecond

var sweepReclaimReleasePoll = 25 * time.Millisecond

var sweepReclaimAdmitGrace = 100 * time.Millisecond

var sweepReclaimAdmitPoll = 5 * time.Millisecond

func pollUntil(grace, poll time.Duration, check func() (done, res bool)) bool {
	deadline := time.Now().Add(grace)
	for {
		if done, res := check(); done {
			return res
		}
		if !time.Now().Before(deadline) {
			_, res := check()
			return res
		}
		time.Sleep(poll)
	}
}

func (c *sweepBusyMarkerClaim) waitReleased() bool {
	return pollUntil(sweepReclaimReleaseGrace, sweepReclaimReleasePoll, func() (bool, bool) {
		if c.released.Load() {
			return true, true
		}
		if c.wedged.Load() {
			return true, false
		}
		return false, false
	})
}

func (c *sweepBusyMarkerClaim) releaseForReclaim() {
	c.mu.Lock()
	c.reclaimed = true
	destRelease := c.destRelease
	c.mu.Unlock()
	admitted := c.waitAdmitted()
	if !admitted && destRelease != nil {
		c.wedged.Store(true)
		close(c.admitResolved)
		return
	}
	if destRelease != nil {
		destRelease()
	}
	if admitted {
		c.admitMu.Unlock()
	}
	close(c.admitResolved)
	c.release()
	c.released.Store(true)
	sweepBusyClaims.forgetSettled(c)
}

func (c *sweepBusyMarkerClaim) waitAdmitted() bool {
	return pollUntil(sweepReclaimAdmitGrace, sweepReclaimAdmitPoll, func() (bool, bool) {
		locked := c.admitMu.TryLock()
		return locked, locked
	})
}

type sweepBusyClaimLedger struct {
	mu       sync.Mutex
	resolver *fsutil.DestKeyResolver
	byDest   map[string]*sweepBusyMarkerClaim

	epoch uint64
}

func newSweepBusyClaimLedger() *sweepBusyClaimLedger {
	return &sweepBusyClaimLedger{
		resolver: fsutil.NewDestKeyResolver(),
		byDest:   make(map[string]*sweepBusyMarkerClaim),
	}
}

var sweepBusyClaims = newSweepBusyClaimLedger()

func recordSweepBusyClaim(ctx context.Context, fs afero.Fs, dest, token string, release func()) (*sweepBusyMarkerClaim, func()) {
	return sweepBusyClaims.record(ctx, fs, dest, token, release)
}

func (l *sweepBusyClaimLedger) record(ctx context.Context, fs afero.Fs, dest, token string, release func()) (*sweepBusyMarkerClaim, func()) {
	rec := &sweepBusyMarkerClaim{ctx: ctx, dest: dest, fs: fs, token: token, release: release, admitResolved: make(chan struct{})}
	l.mu.Lock()
	l.epoch++
	rec.epoch = l.epoch
	key := l.resolver.Key(dest)
	l.byDest[key] = rec
	l.mu.Unlock()
	return rec, func() {
		l.mu.Lock()
		if l.byDest[key] == rec {
			delete(l.byDest, key)
		}
		l.mu.Unlock()
	}
}

func reclaimAbandonedSweepBusyMarker(dest string) bool {
	return sweepBusyClaims.reclaim(dest)
}

func sweepClaimIsWedged(dest string) bool {
	return sweepBusyClaims.isWedged(dest)
}

func (l *sweepBusyClaimLedger) isWedged(dest string) bool {
	l.mu.Lock()
	key := l.resolver.Key(dest)
	rec := l.byDest[key]
	if rec == nil {
		l.mu.Unlock()
		return false
	}
	if rec.wedged.Load() {
		l.mu.Unlock()
		return true
	}
	if !rec.reclaimStarted {
		l.mu.Unlock()
		return false
	}
	l.mu.Unlock()
	<-rec.admitResolved
	l.mu.Lock()
	settled := l.byDest[key] == rec && rec.wedged.Load()
	l.mu.Unlock()
	return settled
}

func (l *sweepBusyClaimLedger) forgetSettled(rec *sweepBusyMarkerClaim) {
	l.mu.Lock()
	key := l.resolver.Key(rec.dest)
	if l.byDest[key] == rec {
		delete(l.byDest, key)
	}
	l.mu.Unlock()
}

func (l *sweepBusyClaimLedger) reclaim(dest string) bool {
	l.mu.Lock()
	key := l.resolver.Key(dest)
	rec := l.byDest[key]
	if rec == nil || rec.ctx.Err() == nil || rec.wedged.Load() || rec.reclaimStarted {
		l.mu.Unlock()
		return false
	}
	rec.reclaimStarted = true
	rec.revoke()
	l.mu.Unlock()
	go rec.releaseForReclaim()
	rec.waitReleased()
	return true
}
