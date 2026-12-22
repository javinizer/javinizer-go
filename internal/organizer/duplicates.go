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

type duplicateClaim struct {
	source string
	target string
}

type claimEntry struct {
	claim   duplicateClaim
	standby []string
	waiters []string
	done    chan struct{}
	settled bool
	success bool
	parked  bool
}

// DuplicatePriming is one batch file's plan-time destination claim registered in sorted order before worker fan-out.
type DuplicatePriming struct {
	SourcePath string
	TargetPath string
	WillMove   bool
}

// DuplicateTracker performs intra-batch duplicate-destination preflight using fsutil.DestKeyResolver canonical keys.
type DuplicateTracker struct {
	mu         sync.Mutex
	resolver   *fsutil.DestKeyResolver
	claims     map[string]*claimEntry
	nonProbing bool
	primed     bool
}

// NewDuplicateTracker returns an empty tracker for one batch run.
func NewDuplicateTracker(nonProbing bool) *DuplicateTracker {
	return &DuplicateTracker{
		resolver:   fsutil.NewDestKeyResolver(),
		claims:     make(map[string]*claimEntry),
		nonProbing: nonProbing,
	}
}

// PrimeBatch pre-assigns canonical key owners once before worker fan-out.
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
	for _, p := range primings {
		if p.WillMove || p.TargetPath == "" {
			continue
		}
		key := t.keyLocked(p.TargetPath)
		if entry, ok := t.claims[key]; ok {
			if filepath.Clean(p.SourcePath) != filepath.Clean(entry.claim.source) && !containsClaimant(entry.standby, p.SourcePath) {
				entry.standby = append(entry.standby, p.SourcePath)
			}
			continue
		}
		t.claims[key] = &claimEntry{
			claim:  duplicateClaim{source: p.SourcePath, target: p.TargetPath},
			done:   make(chan struct{}),
			parked: true,
		}
	}
	for _, p := range primings {
		if !p.WillMove || p.TargetPath == "" {
			continue
		}
		key := t.keyLocked(p.TargetPath)
		if entry, ok := t.claims[key]; ok {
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

func containsClaimant(queue []string, source string) bool {
	for _, s := range queue {
		if s == source {
			return true
		}
	}
	return false
}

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

func (t *DuplicateTracker) keyLocked(target string) string {
	if t.nonProbing {
		return t.resolver.KeyNonProbing(target)
	}
	return t.resolver.Key(target)
}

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
			t.mu.Unlock()
			return duplicateClaim{}, false
		}
		if entry.settled {
			claim := entry.claim
			t.mu.Unlock()
			return claim, true
		}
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

func (t *DuplicateTracker) cancelWaiterLocked(key, src string) {
	entry, ok := t.claims[key]
	if !ok {
		return
	}
	entry.waiters = removeClaimant(entry.waiters, src)
	entry.standby = removeClaimant(entry.standby, src)
}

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

// ReleaseAbandonedBy fails every unsettled claim owned by source and scrubs source from all open waiter/standby queues so dead workers cannot hold or inherit keys.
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
