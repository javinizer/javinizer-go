package ratelimit

import (
	"context"
	"sort"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type observedWaitCtx struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (c *observedWaitCtx) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func startObservedWait(t *testing.T, l *Limiter) (context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	obs := &observedWaitCtx{Context: ctx, waiting: make(chan struct{})}
	res, done := make(chan error, 1), make(chan struct{})
	go func() { defer close(done); res <- l.Wait(obs) }()
	t.Cleanup(func() { cancel(); <-done })
	<-obs.waiting
	return cancel, res
}

func scheduleOf(l *Limiter) time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.nextAllowedTime
}

func TestLimiter_TimingAndConcurrency(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var nilLimiter *Limiter
		require.NoError(t, nilLimiter.Wait(context.Background()))
		nilLimiter.Cooldown(10*time.Millisecond, 5*time.Millisecond)

		zero, start := NewLimiter(0), time.Now()
		require.NoError(t, zero.Wait(context.Background()))
		assert.Zero(t, time.Since(start))

		delay := 50 * time.Millisecond
		l, t0 := NewLimiter(delay), time.Now()
		require.NoError(t, l.Wait(context.Background()))
		assert.Zero(t, time.Since(t0))
		require.NoError(t, l.Wait(context.Background()))
		assert.Equal(t, delay, time.Since(t0))

		t1 := time.Now()
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() { require.NoError(t, l.Wait(context.Background())) })
		}
		wg.Wait()
		assert.Equal(t, 4*delay, time.Since(t1))
	})
}

func TestLimiter_CancellationAndRollback(t *testing.T) {
	for _, state := range []string{"unused", "available", "queued"} {
		for _, expired := range []bool{false, true} {
			l := NewLimiter(time.Hour)
			if state == "available" {
				l.nextAllowedTime = time.Now().Add(-time.Hour)
			} else if state == "queued" {
				l.nextAllowedTime = time.Now().Add(time.Hour)
			}
			before := l.nextAllowedTime
			ctx, cancel := context.WithCancel(context.Background())
			wantErr := context.Canceled
			if expired {
				cancel()
				ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Hour))
				wantErr = context.DeadlineExceeded
			}
			cancel()
			require.ErrorIs(t, l.Wait(ctx), wantErr)
			require.Equal(t, before, l.nextAllowedTime)
			if state != "queued" {
				require.NoError(t, l.Wait(context.Background()))
			}
		}
	}

	l := NewLimiter(time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started, res := make(chan struct{}), make(chan error, 1)
	l.mu.Lock()
	go func() { close(started); res <- l.Wait(ctx) }()
	<-started
	cancel()
	l.mu.Unlock()
	require.ErrorIs(t, <-res, context.Canceled)
	require.True(t, l.nextAllowedTime.IsZero())

	require.NoError(t, l.Wait(context.Background()))
	granted := scheduleOf(l)
	cTail, rTail := startObservedWait(t, l)
	cTail()
	require.ErrorIs(t, <-rTail, context.Canceled)
	require.Equal(t, granted, scheduleOf(l))

	c1, r1 := startObservedWait(t, l)
	c2, r2 := startObservedWait(t, l)
	c1()
	require.ErrorIs(t, <-r1, context.Canceled)
	require.Equal(t, granted.Add(2*time.Hour), scheduleOf(l))
	c2()
	require.ErrorIs(t, <-r2, context.Canceled)
	require.Equal(t, granted.Add(time.Hour), scheduleOf(l))

	for _, later := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			now, delay := time.Now(), time.Minute
			slot := now.Add(-time.Second)
			l := NewLimiter(delay)
			l.nextAllowedTime = slot.Add(delay)
			if later {
				l.nextAllowedTime = l.nextAllowedTime.Add(delay)
			}
			before := l.nextAllowedTime
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			require.ErrorIs(t, l.waitForReservedSlot(ctx, slot, delay, delay), context.Canceled)
			if later {
				require.Equal(t, before, scheduleOf(l))
			} else {
				require.Equal(t, now, scheduleOf(l))
				require.NoError(t, l.Wait(context.Background()))
				require.Equal(t, now.Add(delay), scheduleOf(l))
			}
		})
	}
}

func TestLimiter_CooldownAndRollbackSafety(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := NewLimiter(0)
		l.Cooldown(0, 5*time.Millisecond)
		require.NoError(t, l.Wait(context.Background()))

		wait, stagger, start := 40*time.Millisecond, 20*time.Millisecond, time.Now()
		l.Cooldown(wait, stagger)
		completions := make([]time.Duration, 3)
		var wg sync.WaitGroup
		for i := range completions {
			wg.Go(func() { require.NoError(t, l.Wait(context.Background())); completions[i] = time.Since(start) })
		}
		wg.Wait()
		sort.Slice(completions, func(i, j int) bool { return completions[i] < completions[j] })
		assert.Equal(t, []time.Duration{wait, wait + stagger, wait + 2*stagger}, completions)

		l.Cooldown(5*time.Millisecond, 5*time.Millisecond)
		l.mu.Lock()
		assert.Equal(t, stagger, l.delay)
		l.mu.Unlock()
	})

	synctest.Test(t, func(t *testing.T) {
		l := NewLimiter(40 * time.Millisecond)
		require.NoError(t, l.Wait(context.Background()))
		start, done := time.Now(), make(chan time.Duration, 1)
		go func() { require.NoError(t, l.Wait(context.Background())); done <- time.Since(start) }()
		time.Sleep(10 * time.Millisecond)
		l.Cooldown(100*time.Millisecond, 40*time.Millisecond)
		assert.GreaterOrEqual(t, <-done, 110*time.Millisecond)
	})

	l := NewLimiter(time.Hour)
	require.NoError(t, l.Wait(context.Background()))
	cancel, res := startObservedWait(t, l)
	l.Cooldown(90*time.Minute, time.Hour)
	l.mu.Lock()
	floor := l.cooldownUntil
	l.mu.Unlock()
	cancel()
	require.ErrorIs(t, <-res, context.Canceled)
	assert.False(t, scheduleOf(l).Before(floor))

	l2 := NewLimiter(20 * time.Millisecond)
	require.NoError(t, l2.Wait(context.Background()))
	c1, r1 := startObservedWait(t, l2)
	c2, r2 := startObservedWait(t, l2)
	defer func() { c2(); <-r2 }()
	before := scheduleOf(l2)
	l2.Cooldown(10*time.Millisecond, 100*time.Millisecond)
	c1()
	require.ErrorIs(t, <-r1, context.Canceled)
	assert.False(t, scheduleOf(l2).Before(before))
}
