package organizer

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/javinizer/javinizer-go/internal/fsutil"
)

// duplicateClaim records one batch file's plan-time claim on a canonical
// destination key.
type duplicateClaim struct {
	source string
	target string
}

// claimEntry tracks one canonical destination key's terminal-gated ownership.
// Observers wait on done until the owner settles (success=true keeps the key;
// failure promotes standby in priming order, then sorted waiters). Stationary
// residents start parked and pending until their own worker terminates;
// residents are scheduled first and ReleaseAbandonedBy prevents deadlocks.
// done closes once; settled and success are guarded by mu.
type claimEntry struct {
	claim   duplicateClaim
	standby []string      // later primed claimants awaiting their turn, in priming (sorted) order
	waiters []string      // sources blocked in observe, sorted on promotion
	done    chan struct{} // closed once, at the terminal transition
	settled bool          // owner reached its terminal outcome
	success bool          // terminal outcome kept the key
	// parked is a provenance marker for a stationary resident primed as pending.
	parked bool
}

// DuplicatePriming is one batch file's plan-time destination claim registered
// in sorted order before worker fan-out. WillMove=false marks a stationary
// resident parked as a pending claim until its own worker terminates.
type DuplicatePriming struct {
	SourcePath string
	TargetPath string
	WillMove   bool
}

// DuplicateTracker performs intra-batch duplicate-destination preflight using
// fsutil.DestKeyResolver canonical keys. PrimeBatch assigns deterministic owners
// (stationary residents first, then sorted movers) with ordered standby queues;
// claims are terminal-gated so partial publishes settle and pre-publish failures
// promote the next claimant. Set nonProbing=true for dry runs to avoid probe writes.
type DuplicateTracker struct {
	mu         sync.Mutex
	resolver   *fsutil.DestKeyResolver
	claims     map[string]*claimEntry
	nonProbing bool
	primed     bool
}

// NewDuplicateTracker returns an empty tracker for one batch run.
// Set nonProbing=true for runs that must not perform probe writes (dry runs).
func NewDuplicateTracker(nonProbing bool) *DuplicateTracker {
	return &DuplicateTracker{
		resolver:   fsutil.NewDestKeyResolver(),
		claims:     make(map[string]*claimEntry),
		nonProbing: nonProbing,
	}
}

// PrimeBatch pre-assigns canonical key owners once before worker fan-out.
// Stationary residents (WillMove=false) park first as pending claims, then
// moving claimants register in sorted order; duplicates queue as standby.
// Empty targets are ignored.
func (t *DuplicateTracker) PrimeBatch(primings []DuplicatePriming) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.primed {
		return
	}
	t.primed = true
	// Pass 1: park stationary residents before any mover can claim the key.
	for _, p := range primings {
		if p.WillMove || p.TargetPath == "" {
			continue
		}
		key := t.keyLocked(p.TargetPath)
		if entry, ok := t.claims[key]; ok {
			// Secondary resident spelling joins standby; re-priming the owner is a no-op.
			if filepath.Clean(p.SourcePath) != filepath.Clean(entry.claim.source) && !containsClaimant(entry.standby, p.SourcePath) {
				entry.standby = append(entry.standby, p.SourcePath)
			}
			continue
		}
		// Born pending so observing movers wait for the resident's own outcome.
		t.claims[key] = &claimEntry{
			claim:  duplicateClaim{source: p.SourcePath, target: p.TargetPath},
			done:   make(chan struct{}),
			parked: true,
		}
	}
	// Pass 2: register moving claimants in sorted order.
	for _, p := range primings {
		if !p.WillMove || p.TargetPath == "" {
			continue
		}
		key := t.keyLocked(p.TargetPath)
		if entry, ok := t.claims[key]; ok {
			// Retain later claimants in sorted standby order; re-priming the owner is a no-op.
			if filepath.Clean(p.SourcePath) != filepath.Clean(entry.claim.source) && !containsClaimant(entry.standby, p.SourcePath) {
				entry.standby = append(entry.standby, p.SourcePath)
			}
			continue
		}
		t.claims[key] = &claimEntry{
			claim: duplicateClaim{source: p.SourcePath, target: p.TargetPath},
			done:  make(chan struct{}),
		}
	}
}

// ObserveClaim reports an existing destination claim for a source.
func (t *DuplicateTracker) ObserveClaim(ctx context.Context, source, target string, willMove bool) (string, bool) {
	if t == nil || strings.TrimSpace(source) == "" || strings.TrimSpace(target) == "" {
		return "", false
	}
	claim, duplicate := t.observe(ctx, &OrganizePlan{SourcePath: source, TargetPath: target, WillMove: willMove})
	if !duplicate {
		return "", false
	}
	return claim.source, true
}

// SettleClaim marks a destination claim as completed.
func (t *DuplicateTracker) SettleClaim(source, target string) {
	t.settle(&OrganizePlan{SourcePath: source, TargetPath: target})
}

// ReleaseClaim relinquishes a destination claim.
func (t *DuplicateTracker) ReleaseClaim(source, target string) {
	t.release(&OrganizePlan{SourcePath: source, TargetPath: target})
}

// containsClaimant reports whether queue already names source.
func containsClaimant(queue []string, source string) bool {
	for _, s := range queue {
		if s == source {
			return true
		}
	}
	return false
}

// removeClaimant drops src while preserving order. Both sides are cleaned
// because queues store raw spellings (e.g. Windows '/' vs '\').
func removeClaimant(queue []string, src string) []string {
	cleaned := filepath.Clean(src)
	kept := queue[:0]
	for _, s := range queue {
		if filepath.Clean(s) != cleaned {
			kept = append(kept, s)
		}
	}
	return kept
}

// keyLocked resolves the canonical destination key; callers must hold t.mu
// because DestKeyResolver has no internal locking.
func (t *DuplicateTracker) keyLocked(target string) string {
	if t.nonProbing {
		return t.resolver.KeyNonProbing(target)
	}
	return t.resolver.Key(target)
}

// observe returns the earlier claimant if another source terminally owns the key.
// Unsettled foreign owners (including pending parked residents) block until done
// or ctx cancellation (which scrubs waiter and standby slots). WillMove=false
// plans never register here; same-source observations are idempotent.
func (t *DuplicateTracker) observe(ctx context.Context, plan *OrganizePlan) (duplicateClaim, bool) {
	if t == nil || plan == nil || !plan.WillMove || plan.TargetPath == "" {
		return duplicateClaim{}, false
	}
	src := filepath.Clean(plan.SourcePath)
	t.mu.Lock()
	key := t.keyLocked(plan.TargetPath)
	for {
		entry, ok := t.claims[key]
		if !ok {
			t.claims[key] = &claimEntry{
				claim: duplicateClaim{source: plan.SourcePath, target: plan.TargetPath},
				done:  make(chan struct{}),
			}
			t.mu.Unlock()
			return duplicateClaim{}, false
		}
		if filepath.Clean(entry.claim.source) == src {
			// Own key (initial claim, idempotent re-observe, or promotion).
			t.mu.Unlock()
			return duplicateClaim{}, false
		}
		if entry.settled {
			claim := entry.claim
			t.mu.Unlock()
			return claim, true
		}
		// Owner still active: queue once and wait for terminal transition.
		registered := false
		for _, w := range entry.waiters {
			if w == plan.SourcePath {
				registered = true
				break
			}
		}
		if !registered {
			entry.waiters = append(entry.waiters, plan.SourcePath)
		}
		done := entry.done
		t.mu.Unlock()
		select {
		case <-done:
			t.mu.Lock()
		case <-ctx.Done():
			t.mu.Lock()
			t.cancelWaiterLocked(key, src)
			t.mu.Unlock()
			return duplicateClaim{}, false
		}
	}
}

// cancelWaiterLocked removes a cancelled claimant from both waiter and standby
// queues so it cannot be promoted after cancellation.
func (t *DuplicateTracker) cancelWaiterLocked(key, src string) {
	entry, ok := t.claims[key]
	if !ok {
		return
	}
	entry.waiters = removeClaimant(entry.waiters, src)
	entry.standby = removeClaimant(entry.standby, src)
}

// settle marks the plan's owned open claim (including a parked resident)
// terminal-success so waiters receive the duplicate verdict. Non-owner,
// unregistered, and already-settled calls are no-ops.
func (t *DuplicateTracker) settle(plan *OrganizePlan) {
	if t == nil || plan == nil || plan.TargetPath == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	key := t.keyLocked(plan.TargetPath)
	entry, ok := t.claims[key]
	if !ok || entry.settled || filepath.Clean(entry.claim.source) != filepath.Clean(plan.SourcePath) {
		return
	}
	entry.settled = true
	entry.success = true
	close(entry.done)
}

// release fails the plan's owned open claim (including a parked resident) and
// promotes the next standby or sorted waiter. Non-owner and settled calls are no-ops.
func (t *DuplicateTracker) release(plan *OrganizePlan) {
	if t == nil || plan == nil || plan.TargetPath == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	key := t.keyLocked(plan.TargetPath)
	entry, ok := t.claims[key]
	if !ok || entry.settled || filepath.Clean(entry.claim.source) != filepath.Clean(plan.SourcePath) {
		return
	}
	t.failEntryLocked(key, entry)
}

// ReleaseAbandonedBy fails every unsettled claim owned by source and scrubs
// source from all open waiter/standby queues so dead workers cannot hold or
// inherit keys. Settled claims are untouched.
func (t *DuplicateTracker) ReleaseAbandonedBy(source string) {
	if t == nil || source == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	src := filepath.Clean(source)
	for key, entry := range t.claims {
		if entry.settled {
			continue
		}
		entry.waiters = removeClaimant(entry.waiters, src)
		entry.standby = removeClaimant(entry.standby, src)
		if filepath.Clean(entry.claim.source) == src {
			t.failEntryLocked(key, entry)
		}
	}
}

// failEntryLocked closes an unsettled entry as failed, promoting ordered standby
// entries first, then sorted waiters, or deleting the key if both are empty.
// Callers must only pass unsettled entries so done closes once.
func (t *DuplicateTracker) failEntryLocked(key string, entry *claimEntry) {
	entry.settled = true
	entry.success = false
	close(entry.done)
	if len(entry.standby) > 0 {
		next := entry.standby[0]
		t.claims[key] = &claimEntry{
			claim:   duplicateClaim{source: next, target: entry.claim.target},
			standby: entry.standby[1:],
			waiters: removeClaimant(entry.waiters, next),
			done:    make(chan struct{}),
		}
		return
	}
	if len(entry.waiters) == 0 {
		delete(t.claims, key)
		return
	}
	sort.Strings(entry.waiters)
	t.claims[key] = &claimEntry{
		claim:   duplicateClaim{source: entry.waiters[0], target: entry.claim.target},
		waiters: entry.waiters[1:],
		done:    make(chan struct{}),
	}
}

// applyDuplicatePreflight registers plan against tracker. Unauthorized
// duplicates append ConflictDuplicate; authorized duplicates return a warning
// and skip=true so only the winner (or parked resident) keeps the destination.
func applyDuplicatePreflight(ctx context.Context, plan *OrganizePlan, tracker *DuplicateTracker, overwriteAuthorized bool) (warnings []string, skip bool) {
	prior, dup := tracker.observe(ctx, plan)
	if !dup {
		return nil, false
	}
	if overwriteAuthorized {
		return []string{fmt.Sprintf(
			"duplicate destination within batch: %s already claimed by %s (overwrite authorized)",
			plan.TargetPath, prior.source)}, true
	}
	plan.Conflicts = append(plan.Conflicts, PlanConflict{Path: plan.TargetPath, Kind: ConflictDuplicate})
	return nil, false
}
