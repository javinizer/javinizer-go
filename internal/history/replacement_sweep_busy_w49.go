package history

// In-process ledger for sweep-owned busy markers and destination locks.
// Abandoned sweep goroutines can stay wedged inside uninterruptible fs calls
// after their context expires; this ledger lets the reverter revoke their
// holds safely using once-guarded releases, an in-process revocation flag,
// an admit gate, and on-disk marker-token attestation. Cross-process markers
// keep PID-liveness arbitration unchanged.

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/spf13/afero"
)

// sweepBusyMarkerClaim tracks one sweep's .dlbusy marker and pending dest-lock
// cell. The record is created at marker-acquire time before waiting on the
// dest lock; mu serializes bindDestLock against releaseForReclaim.
type sweepBusyMarkerClaim struct {
	ctx     context.Context
	release func()
	epoch   uint64      // monotonic claim epoch (assigned under ledger mutex)
	revoked atomic.Bool // flipped by reclaimer before releases fire

	mu          sync.Mutex // guards pending dest-lock cell handshake
	destRelease func()     // nil until bindDestLock fills it
	reclaimed   bool       // true once releaseForReclaim ran; late bind keeps ownership

	released atomic.Bool // set once both holds are freed
	wedged   atomic.Bool // admission timeout; holds retained, reverter skips

	// Keep the record in the ledger across the drain and close admitResolved
	// once the admission decision is final (wedged stored before close), so
	// consults await the decision instead of racing a wall-clock timeout.
	reclaimStarted bool          // ledger-mutex-guarded
	admitResolved  chan struct{} // closed once admission decision is final

	dest string // recorded spelling for forgetSettled bucket lookup

	fs    afero.Fs
	token string // busy-marker token written by this claim ("" for markerless tests)

	// Per-claim admission gate held across each attested sweep mutation so
	// reclaim finishes releasing only after an in-flight stage completes.
	// admitHeld is sweep-goroutine-only; reclaim uses admitMu.TryLock.
	admitMu   sync.Mutex
	admitHeld bool
}

// revoke sets the revocation flag under the ledger mutex before releases fire.
func (c *sweepBusyMarkerClaim) revoke() { c.revoked.Store(true) }

// isRevoked reports whether the claim was reclaimed (nil claims are never revoked).
func (c *sweepBusyMarkerClaim) isRevoked() bool { return c != nil && c.revoked.Load() }

// sweepClaimRevokedLogFn logs when a resumed sweep abandons a mutating stage.
var sweepClaimRevokedLogFn = func(phase string, epoch uint64, backup, dest string) {
	logging.Warnf("replacement sweep claim (epoch %d) for destination %s was reclaimed after its sweep was abandoned — abandoning at the %s without further mutation; the journal entry keeps its pre-mutation classification and %s stays as classified", epoch, dest, phase, backup)
}

// abandonIfRevoked checks revocation and on-disk marker-token ownership while
// holding admitMu across the caller's ensuing mutation. Returns true if the
// claim was revoked or lost ownership and the caller must abandon.
func (c *sweepBusyMarkerClaim) abandonIfRevoked(phase, backup, dest string) bool {
	if c == nil {
		return false
	}
	// Hold admitMu from attestation through the caller's ensuing mutation.
	c.releaseAdmit()
	if !c.admitMu.TryLock() {
		// reclaim holds the gate for its release — abandon without mutating.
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

// releaseAdmit releases the admit gate held by the sweep goroutine (nil-safe).
// Reclaim unlocks admitMu directly and never calls this method.
func (c *sweepBusyMarkerClaim) releaseAdmit() {
	if c == nil || !c.admitHeld {
		return
	}
	c.admitHeld = false
	c.admitMu.Unlock()
}

// bindDestLock stores the once-guarded dest-lock release after acquiring the
// lock. Returns false if reclaimed mid-wait, in which case the caller owns the
// release and must abandon immediately.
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

// releaseDestLock fires the bound dest-lock release once (no-op if unbound).
func (c *sweepBusyMarkerClaim) releaseDestLock() {
	c.mu.Lock()
	destRelease := c.destRelease
	c.mu.Unlock()
	if destRelease != nil {
		destRelease()
	}
}

// sweepReclaimReleaseGrace bounds how long reclaim waits for detached releases.
var sweepReclaimReleaseGrace = 250 * time.Millisecond

// sweepReclaimReleasePoll is the released-signal polling interval.
var sweepReclaimReleasePoll = 25 * time.Millisecond

// sweepReclaimAdmitGrace bounds how long reclaim waits for an admitted stage
// to finish before marking the claim wedged.
var sweepReclaimAdmitGrace = 100 * time.Millisecond

// sweepReclaimAdmitPoll is the admit-gate TryLock polling interval.
var sweepReclaimAdmitPoll = 5 * time.Millisecond

// waitReleased polls up to sweepReclaimReleaseGrace for detached releases to complete.
func (c *sweepBusyMarkerClaim) waitReleased() bool {
	deadline := time.Now().Add(sweepReclaimReleaseGrace)
	for {
		if c.released.Load() {
			return true
		}
		if c.wedged.Load() {
			return false // release wedged; holds retained
		}
		if !time.Now().Before(deadline) {
			return c.released.Load()
		}
		time.Sleep(sweepReclaimReleasePoll)
	}
}

// releaseForReclaim drains any in-flight admitted stage, frees the dest lock
// in-process, closes admitResolved, then takes the marker aside directly.
// On admission timeout for a bound claim it retains both holds and marks wedged.
func (c *sweepBusyMarkerClaim) releaseForReclaim() {
	c.mu.Lock()
	c.reclaimed = true
	destRelease := c.destRelease
	c.mu.Unlock()
	admitted := c.waitAdmitted() // bounded TryLock poll; true = reclaim holds the admit gate
	if !admitted && destRelease != nil {
		// Admitted mutation outlasted the grace: keep both holds to prevent
		// concurrent mutation. Set wedged before closing admitResolved.
		c.wedged.Store(true) // store before closing so waiters see final state
		close(c.admitResolved)
		return
	}
	if destRelease != nil {
		destRelease() // free the dest lock (in-process, fast) — while reclaim holds the admit gate
	}
	if admitted {
		c.admitMu.Unlock() // subsequent admits fail TryLock or see revoked
	}
	// Close after in-process frees so consults never block on dest lock, but
	// before marker take-aside so they never wait on wedged fs work.
	close(c.admitResolved)
	c.release()
	c.released.Store(true)
	sweepBusyClaims.forgetSettled(c)
}

// waitAdmitted polls TryLock on admitMu up to sweepReclaimAdmitGrace.
func (c *sweepBusyMarkerClaim) waitAdmitted() bool {
	deadline := time.Now().Add(sweepReclaimAdmitGrace)
	for {
		if c.admitMu.TryLock() {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(sweepReclaimAdmitPoll)
	}
}

// sweepBusyClaimLedger indexes active sweep claims under a single frozen
// DestKeyResolver (protected by mu) so probe drift never splits one claim
// across two keys.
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

// sweepBusyClaims is the process-lifetime ledger shared by the sweeps and the
// reverter's reclaim consult.
var sweepBusyClaims = newSweepBusyClaimLedger()

// recordSweepBusyClaim registers a sweep's busy marker at acquire time (before
// waiting on the dest lock) with its acquisition-returned token. The returned
// untrack deletes by pointer identity only.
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

// reclaimAbandonedSweepBusyMarker revokes a ctx-done sweep claim by setting
// its revocation flag under the ledger mutex and detaching releaseForReclaim.
// Live claims are never reclaimed. Returns true when revocation was detached.
func reclaimAbandonedSweepBusyMarker(dest string) bool {
	return sweepBusyClaims.reclaim(dest)
}

// sweepClaimIsWedged reports whether dest holds a wedged sweep claim whose
// arbitration is retained after an admission timeout.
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
		// No drain in flight; keep ordinary blocking posture.
		l.mu.Unlock()
		return false
	}
	// Wait on the in-process admission decision channel rather than sampling
	// wedged mid-drain (avoids falling into a blocking dest-lock wait).
	l.mu.Unlock()
	<-rec.admitResolved
	// Re-check under mu in case the worker already untracked this record.
	l.mu.Lock()
	settled := l.byDest[key] == rec && rec.wedged.Load()
	l.mu.Unlock()
	return settled
}

// forgetSettled removes a settled non-wedged claim by pointer identity using
// the ledger's frozen resolver.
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
	if rec == nil || rec.ctx.Err() == nil {
		l.mu.Unlock()
		return false
	}
	if rec.wedged.Load() {
		l.mu.Unlock()
		return false
	}
	if rec.reclaimStarted {
		// Drain already detached; consult awaits admitResolved instead of spawning a second drain.
		l.mu.Unlock()
		return false
	}
	// Keep record in ledger across the drain; flip revoked before unlocking.
	rec.reclaimStarted = true
	rec.revoke()
	l.mu.Unlock()
	// Detach releases so a wedged marker take-aside never blocks the reverter;
	// callers check sweepClaimIsWedged (which awaits admitResolved) rather than
	// racing waitReleased against the admission timeout.
	go rec.releaseForReclaim()
	rec.waitReleased()
	return true
}
