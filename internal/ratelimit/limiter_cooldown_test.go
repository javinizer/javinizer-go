package ratelimit

import (
	"context"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLimiter_CooldownDelaysAndStaggersConcurrentCallers(t *testing.T) {
	var nilLimiter *Limiter
	nilLimiter.Cooldown(10*time.Millisecond, 5*time.Millisecond)

	limiter := NewLimiter(0)
	limiter.Cooldown(0, 5*time.Millisecond)
	require.NoError(t, limiter.Wait(context.Background()))

	wait := 40 * time.Millisecond
	stagger := 20 * time.Millisecond
	start := time.Now()
	limiter.Cooldown(wait, stagger)

	const callers = 3
	completions := make([]time.Duration, callers)
	var wg sync.WaitGroup
	wg.Add(callers)
	for i := range callers {
		go func(idx int) {
			defer wg.Done()
			require.NoError(t, limiter.Wait(context.Background()))
			completions[idx] = time.Since(start)
		}(i)
	}
	wg.Wait()

	sort.Slice(completions, func(i, j int) bool { return completions[i] < completions[j] })
	assert.GreaterOrEqual(t, completions[0], wait-5*time.Millisecond)
	assert.GreaterOrEqual(t, completions[callers-1]-completions[0], time.Duration(callers-1)*stagger-10*time.Millisecond)

	limiter.Cooldown(5*time.Millisecond, 5*time.Millisecond)
	limiter.mu.Lock()
	assert.Equal(t, stagger, limiter.delay)
	limiter.mu.Unlock()
}

func TestLimiter_CooldownPostponesAlreadyQueuedWaiters(t *testing.T) {
	limiter := NewLimiter(40 * time.Millisecond)
	require.NoError(t, limiter.Wait(context.Background()))

	start := time.Now()
	queuedDone := make(chan time.Duration, 1)
	go func() {
		require.NoError(t, limiter.Wait(context.Background()))
		queuedDone <- time.Since(start)
	}()

	time.Sleep(10 * time.Millisecond)
	cooldownStart := time.Now()
	limiter.Cooldown(100*time.Millisecond, 40*time.Millisecond)

	elapsedFromStart := <-queuedDone
	elapsedFromCooldown := time.Since(cooldownStart)
	assert.GreaterOrEqual(t, elapsedFromStart, 100*time.Millisecond, "already queued waiter must not return before cooldown expires")
	assert.GreaterOrEqual(t, elapsedFromCooldown, 90*time.Millisecond)
}

func TestLimiter_CancelAfterCooldownClampsRollbackToCooldownUntil(t *testing.T) {
	limiter := NewLimiter(time.Hour)
	require.NoError(t, limiter.Wait(context.Background()))

	cancel, res := startObservedLimiterWait(t, limiter)
	limiter.Cooldown(90*time.Minute, time.Hour)

	limiter.mu.Lock()
	expectedFloor := limiter.cooldownUntil
	limiter.mu.Unlock()

	cancel()
	require.ErrorIs(t, <-res, context.Canceled)

	limiter.mu.Lock()
	assert.False(t, limiter.nextAllowedTime.Before(expectedFloor), "cancelled waiter must not roll nextAllowedTime before cooldownUntil")
	limiter.mu.Unlock()
}

func TestLimiter_NilWaitAndSlotDelayRollbackSafety(t *testing.T) {
	var nilLimiter *Limiter
	require.NoError(t, nilLimiter.Wait(context.Background()))

	limiter := NewLimiter(20 * time.Millisecond)
	require.NoError(t, limiter.Wait(context.Background()))

	cancel1, res1 := startObservedLimiterWait(t, limiter)
	cancel2, res2 := startObservedLimiterWait(t, limiter)
	defer func() {
		cancel2()
		<-res2
	}()

	limiter.mu.Lock()
	beforeCooldown := limiter.nextAllowedTime
	limiter.mu.Unlock()

	limiter.Cooldown(10*time.Millisecond, 100*time.Millisecond)
	cancel1()
	require.ErrorIs(t, <-res1, context.Canceled)

	limiter.mu.Lock()
	assert.False(t, limiter.nextAllowedTime.Before(beforeCooldown), "canceling an earlier waiter after stagger increase must not erase a later waiter's slot")
	limiter.mu.Unlock()
}
