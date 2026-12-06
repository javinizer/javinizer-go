// Package actresssync defines admission limits and validation for offline actress sync.
package actresssync

import (
	"fmt"
	"time"
)

// MaxSelection bounds SQL parameters and result size independently of caller limits.
const MaxSelection = 500

// Options requires an explicit clock and finite freshness and selection budgets.
type Options struct {
	Now       time.Time
	MaxAge    time.Duration
	MaxActors int
}

// ValidateSelection checks admission before database reads or allocations.
func (o Options) ValidateSelection(ids []uint) error {
	if o.Now.IsZero() || o.MaxAge <= 0 || o.MaxActors <= 0 || o.MaxActors > MaxSelection || len(ids) == 0 || len(ids) > o.MaxActors {
		return fmt.Errorf("invalid offline sync clock, freshness budget or selection size")
	}
	seen := make(map[uint]bool, len(ids))
	for _, id := range ids {
		if id == 0 || seen[id] {
			return fmt.Errorf("offline sync selection contains a zero or duplicate actor ID")
		}
		seen[id] = true
	}
	return nil
}
