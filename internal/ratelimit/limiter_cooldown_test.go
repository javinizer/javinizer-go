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
