package fanout

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBoundedFanOut(t *testing.T) {
	t.Run("dispatches all and returns values", func(t *testing.T) {
		res := BoundedFanOut(context.Background(), 3, []int{1, 2, 3, 4, 5}, func(_ context.Context, v int) int { return v * 2 })
		require.Len(t, res, 5)
		sum := 0
		for _, r := range res {
			sum += r
		}
		assert.Equal(t, 30, sum)
	})
	t.Run("respects maxWorkers", func(t *testing.T) {
		var cur, maxC int32
		BoundedFanOut(context.Background(), 3, make([]int, 20), func(_ context.Context, _ int) int {
			c := atomic.AddInt32(&cur, 1)
			for {
				old := atomic.LoadInt32(&maxC)
				if c <= old || atomic.CompareAndSwapInt32(&maxC, old, c) {
					break
				}
			}
			for range 1000 {
			}
			atomic.AddInt32(&cur, -1)
			return 0
		})
		assert.LessOrEqual(t, atomic.LoadInt32(&maxC), int32(3))
	})
	t.Run("pre-cancelled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		res := BoundedFanOut(ctx, 2, []int{1, 2, 3, 4, 5}, func(_ context.Context, v int) int { return v })
		assert.Len(t, res, 5)
	})
	t.Run("empty", func(t *testing.T) {
		assert.Empty(t, BoundedFanOut(context.Background(), 3, []int{}, func(_ context.Context, v int) int { return v }))
	})
}
