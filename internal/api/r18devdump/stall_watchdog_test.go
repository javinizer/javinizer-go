package r18devdump

import (
	"context"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stallReaderFunc func([]byte) (int, error)

func (f stallReaderFunc) Read(p []byte) (int, error) { return f(p) }

func waitWatchdogFired(t *testing.T, fired <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-fired:
	case <-time.After(2 * time.Second):
		t.Fatal(msg)
	}
}

func TestStallWatchdog_Fires(t *testing.T) {
	fired := make(chan struct{})
	w := newStallWatchdog(60 * time.Millisecond)
	go w.run(context.Background(), func() { close(fired) })
	waitWatchdogFired(t, fired, "watchdog should fire when no activity arrives")
	assert.True(t, w.Fired())
}

func TestStallWatchdog_PingKeepsAlive(t *testing.T) {
	w := newStallWatchdog(80 * time.Millisecond)
	fired := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.run(ctx, func() { close(fired) })
	for deadline := time.Now().Add(300 * time.Millisecond); time.Now().Before(deadline); {
		w.Ping()
		time.Sleep(10 * time.Millisecond)
	}
	w.Stop()
	select {
	case <-fired:
		t.Fatal("watchdog fired despite regular pings")
	case <-time.After(200 * time.Millisecond):
	}
	assert.False(t, w.Fired())
}

func TestStallWatchdog_Stop(t *testing.T) {
	w := newStallWatchdog(40 * time.Millisecond)
	fired := make(chan struct{})
	go w.run(context.Background(), func() { close(fired) })
	w.Stop()
	w.Stop()
	select {
	case <-fired:
		t.Fatal("stopped watchdog must never fire")
	case <-time.After(200 * time.Millisecond):
	}
	assert.False(t, w.Fired())
}

func TestStallWatchdog_ContextCancel(t *testing.T) {
	w := newStallWatchdog(5 * time.Second)
	fired, done := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	go func() { w.run(ctx, func() { close(fired) }); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("run should return when ctx is cancelled")
	}
	assert.False(t, w.Fired())
}

func TestStallWatchdog_SubTickTimeoutClamp(t *testing.T) {
	fired := make(chan struct{})
	w := newStallWatchdog(time.Nanosecond)
	go w.run(context.Background(), func() { close(fired) })
	waitWatchdogFired(t, fired, "clamped watchdog should still fire")
	assert.True(t, w.Fired())
}

func TestStallWatchdog_StopWinsOverElapsedTick(t *testing.T) {
	w := newStallWatchdog(time.Millisecond)
	time.Sleep(5 * time.Millisecond)
	w.Stop()
	fired := false
	assert.False(t, w.tryFire(time.Now(), func() { fired = true }))
	assert.False(t, fired)
	assert.False(t, w.Fired())
}

func TestStallWatchdog_FireSucceedsWhenElapsedAndArmed(t *testing.T) {
	w := newStallWatchdog(time.Millisecond)
	time.Sleep(5 * time.Millisecond)
	fired := false
	assert.True(t, w.tryFire(time.Now(), func() { fired = true }))
	assert.True(t, fired)
	assert.True(t, w.Fired())
}

func TestStallWatchdog_StopAndFireAreAtomic(t *testing.T) {
	for range 2000 {
		w := newStallWatchdog(time.Nanosecond)
		time.Sleep(time.Millisecond)
		var wg sync.WaitGroup
		var fires atomic.Int32
		wg.Add(3)
		go func() { defer wg.Done(); w.Stop() }()
		go func() { defer wg.Done(); w.tryFire(time.Now(), func() { fires.Add(1) }) }()
		go func() { defer wg.Done(); w.Ping() }()
		wg.Wait()
		assert.LessOrEqual(t, fires.Load(), int32(1))
		assert.Equal(t, fires.Load() == 1, w.Fired())
		assert.False(t, w.tryFire(time.Now(), func() { fires.Add(1) }))
	}
}

func TestStallWatchdog_CompletedPingSuppressesFire(t *testing.T) {
	w := newStallWatchdog(time.Millisecond)
	time.Sleep(5 * time.Millisecond)
	w.Ping()
	assert.False(t, w.tryFire(time.Now(), func() { t.Error("fire must see completed Ping") }))
}

func TestStallWatchdog_StopDisarmsImmediatelyBeforeDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const timeout = 50 * time.Millisecond
		w := newStallWatchdog(timeout)
		fired, done := make(chan struct{}), make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() { w.run(ctx, func() { close(fired) }); close(done) }()
		synctest.Wait()
		time.Sleep(timeout - time.Nanosecond)
		synctest.Wait()
		require.False(t, w.Fired())
		w.Stop()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("Stop must wake watchdog without waiting for another tick")
		}
		time.Sleep(200 * time.Millisecond)
		synctest.Wait()
		select {
		case <-fired:
			t.Fatal("stop just before deadline must still disarm")
		default:
		}
		require.False(t, w.tryFire(time.Now(), func() { t.Error("Stop must suppress elapsed tick") }))
		require.False(t, w.Fired())
	})
}

func TestStallWatchdog_PausePreservesIdleBudget(t *testing.T) {
	const timeout = time.Hour
	w := newStallWatchdog(timeout)
	w.last = time.Now().Add(-timeout / 2)
	w.Pause()
	idle := w.idle
	w.Pause()
	require.Equal(t, idle, w.idle)
	require.False(t, w.tryFire(time.Now().Add(10*timeout), func() { t.Error("paused must not fire") }))
	w.Resume()
	last := w.last
	w.Resume()
	require.Equal(t, last, w.last)
	require.GreaterOrEqual(t, time.Since(last), timeout/2)
	require.False(t, w.tryFire(last.Add(timeout-time.Nanosecond), func() { t.Error("budget remains") }))
	require.True(t, w.tryFire(last.Add(timeout), func() {}))
}

func TestStallWatchdog_PingDuringPauseResetsBudget(t *testing.T) {
	const timeout = time.Hour
	w := newStallWatchdog(timeout)
	w.last = time.Now().Add(-2 * timeout)
	w.Pause()
	w.Ping()
	require.Zero(t, w.idle)
	require.False(t, w.tryFire(time.Now().Add(10*timeout), func() { t.Error("ping resets budget") }))
	w.Resume()
	require.Less(t, time.Since(w.last), timeout)
}

func TestStallWatchdogReader_LocalWorkAndProgress(t *testing.T) {
	const timeout = time.Hour
	w := newStallWatchdog(timeout)
	reads := 0
	r := w.reader(stallReaderFunc(func(p []byte) (int, error) {
		require.False(t, w.paused)
		w.last = w.last.Add(-timeout / 2)
		require.False(t, w.tryFire(time.Now(), func() { t.Error("healthy read has budget") }))
		w.Ping()
		reads++
		p[0] = byte(reads)
		return 1, nil
	}))
	buf := make([]byte, 1)
	for i := range 4 {
		require.True(t, w.paused)
		require.False(t, w.tryFire(time.Now().Add(10*timeout), func() { t.Error("local work paused") }))
		n, err := r.Read(buf)
		require.NoError(t, err)
		require.Equal(t, 1, n)
		require.Equal(t, byte(i+1), buf[0])
	}
	require.False(t, w.Fired())
}

func TestStallWatchdogReader_EmptyReadsExhaustBudget(t *testing.T) {
	const timeout = time.Hour
	w := newStallWatchdog(timeout)
	r := w.reader(stallReaderFunc(func([]byte) (int, error) { w.last = w.last.Add(-timeout / 3); return 0, nil }))
	buf := make([]byte, 1)
	for i := range 3 {
		n, err := r.Read(buf)
		require.NoError(t, err)
		require.Zero(t, n)
		require.True(t, w.paused)
		require.Equal(t, i == 2, w.tryFire(time.Now(), func() {}))
	}
	require.True(t, w.Fired())
}

func TestStallWatchdogReader_BlockedReadCancels(t *testing.T) {
	const timeout = time.Hour
	w := newStallWatchdog(timeout)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reading, done := make(chan struct{}), make(chan error, 1)
	r := w.reader(stallReaderFunc(func([]byte) (int, error) { close(reading); <-ctx.Done(); return 0, ctx.Err() }))
	go func() { _, err := r.Read(make([]byte, 1)); done <- err }()
	<-reading
	w.mu.Lock()
	deadline := w.last.Add(timeout)
	w.mu.Unlock()
	require.True(t, w.tryFire(deadline, cancel))
	require.ErrorIs(t, <-done, context.Canceled)
	require.True(t, w.Fired())
}

func TestStallWatchdogReader_StoppedCannotRearm(t *testing.T) {
	for _, fire := range []bool{false, true} {
		t.Run(fmt.Sprint("fired=", fire), func(t *testing.T) {
			w := newStallWatchdog(time.Hour)
			if fire {
				require.True(t, w.tryFire(w.last.Add(w.timeout), func() {}))
			} else {
				w.Stop()
			}
			_, err := w.reader(stallReaderFunc(func([]byte) (int, error) { return 0, io.EOF })).Read(make([]byte, 1))
			require.ErrorIs(t, err, io.EOF)
			w.Ping()
			require.False(t, w.tryFire(time.Now().Add(10*time.Hour), func() { t.Error("terminal watchdog rearmed") }))
			require.Equal(t, fire, w.Fired())
		})
	}
}

func TestStallWatchdog_PauseResumeAndFireAreAtomic(t *testing.T) {
	for range 1000 {
		w := newStallWatchdog(time.Hour)
		w.last = time.Now().Add(-2 * time.Hour)
		var wg sync.WaitGroup
		var fires atomic.Int32
		wg.Add(3)
		go func() { defer wg.Done(); w.Pause(); w.Resume() }()
		go func() { defer wg.Done(); w.tryFire(time.Now(), func() { fires.Add(1) }) }()
		go func() { defer wg.Done(); w.Stop() }()
		wg.Wait()
		require.LessOrEqual(t, fires.Load(), int32(1))
		require.Equal(t, fires.Load() == 1, w.Fired())
		require.False(t, w.tryFire(time.Now().Add(10*time.Hour), func() { fires.Add(1) }))
	}
}

func TestStallWatchdogReader_EOFDisarmsLocalTail(t *testing.T) {
	w := newStallWatchdog(time.Hour)
	r := &eofDetectReader{
		r:     w.reader(stallReaderFunc(func(p []byte) (int, error) { w.Ping(); p[0] = 'x'; return 1, io.EOF })),
		onEOF: w.Stop,
	}
	buf := make([]byte, 1)
	n, err := r.Read(buf)
	require.Equal(t, 1, n)
	require.ErrorIs(t, err, io.EOF)
	require.Equal(t, byte('x'), buf[0])
	w.Resume()
	require.False(t, w.tryFire(time.Now().Add(10*time.Hour), func() { t.Error("EOF must disarm") }))
	require.False(t, w.Fired())
}
