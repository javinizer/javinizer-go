package ratelimit

import (
	"context"
	"sync"
	"time"
)

// Limiter enforces a minimum delay between successive Wait calls using a sliding-slot queue.
type Limiter struct {
	mu              sync.Mutex
	nextAllowedTime time.Time
	cooldownUntil   time.Time
	delay           time.Duration
}

// NewLimiter returns a Limiter that enforces the given delay between calls.
func NewLimiter(delay time.Duration) *Limiter {
	return &Limiter{delay: delay}
}

// Cooldown pushes the next allowed slot forward by at least wait and raises
// the spacing floor to at least stagger so concurrent callers resume in
// staggered slots instead of stampeding after a rate limit.
func (l *Limiter) Cooldown(wait, stagger time.Duration) {
	if l == nil || wait <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if stagger > l.delay {
		l.delay = stagger
	}
	target := time.Now().Add(wait)
	if target.After(l.cooldownUntil) {
		l.cooldownUntil = target
	}
	if target.After(l.nextAllowedTime) {
		l.nextAllowedTime = target
	}
}

// Wait blocks until the next allowed slot, respecting ctx cancellation.
// Cancellation observed before reservation leaves the schedule unchanged. A
// cancelled pending waiter releases only a tail reservation, preserving later
// callers' slots. Cancellation racing a successful grant may consume that slot.
func (l *Limiter) Wait(ctx context.Context) error {
	if l == nil {
		return nil
	}
	for {
		l.mu.Lock()
		now := time.Now()
		if l.delay <= 0 && (l.nextAllowedTime.IsZero() || !now.Before(l.nextAllowedTime)) {
			l.mu.Unlock()
			return nil
		}
		if err := ctx.Err(); err != nil {
			l.mu.Unlock()
			return err
		}

		if l.nextAllowedTime.IsZero() || !now.Before(l.nextAllowedTime) {
			l.nextAllowedTime = now.Add(l.delay)
			l.mu.Unlock()
			return nil
		}

		waitDuration := l.nextAllowedTime.Sub(now)
		mySlot := l.nextAllowedTime // Save the slot we reserved (our wake-up time)
		slotDelay := l.delay
		l.nextAllowedTime = l.nextAllowedTime.Add(slotDelay)
		l.mu.Unlock()

		if err := l.waitForReservedSlot(ctx, mySlot, slotDelay, waitDuration); err != nil {
			return err
		}

		l.mu.Lock()
		inCooldown := time.Now().Before(l.cooldownUntil)
		l.mu.Unlock()
		if !inCooldown {
			return nil
		}
	}
}

// waitForReservedSlot waits using the duration captured at reservation time.
// Scheduling can delay entry until after mySlot; cancellation must still avoid
// rolling the schedule back into the past.
func (l *Limiter) waitForReservedSlot(ctx context.Context, mySlot time.Time, slotDelay, waitDuration time.Duration) error {
	select {
	case <-time.After(waitDuration):
		return nil
	case <-ctx.Done():
		l.mu.Lock()
		// Only rollback if nextAllowedTime hasn't been advanced past our slot's end.
		// This prevents erasing slots reserved by other waiters who came after us.
		if !l.nextAllowedTime.After(mySlot.Add(slotDelay)) {
			newTime := l.nextAllowedTime.Add(-slotDelay)
			// Clamp to not go before now - we can't give away slots in the past
			if now := time.Now(); newTime.Before(now) {
				newTime = now
			}
			if newTime.Before(l.cooldownUntil) {
				newTime = l.cooldownUntil
			}
			l.nextAllowedTime = newTime
		}
		l.mu.Unlock()
		return ctx.Err()
	}
}
