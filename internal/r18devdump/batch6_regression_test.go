package r18devdump

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type cancelOnNthErrCheckContext struct {
	context.Context
	cancelAt int32
	checks   atomic.Int32
	err      error
	done     chan struct{}
}

func (c *cancelOnNthErrCheckContext) Done() <-chan struct{} {
	if c.checks.Add(1) >= c.cancelAt {
		select {
		case <-c.done:
		default:
			close(c.done)
		}
	}
	return c.done
}

func (c *cancelOnNthErrCheckContext) Err() error {
	if c.checks.Load() >= c.cancelAt {
		return c.err
	}
	return nil
}

func (c *cancelOnNthErrCheckContext) Deadline() (time.Time, bool) { return time.Time{}, false }

func TestBatch6_LookupMoviePropagatesContextErrorsOnJoinQueries(t *testing.T) {
	path := importFullDump(t)
	store, err := Open(path)
	require.NoError(t, err)
	defer func() { _ = store.Close() }()

	for _, tc := range []struct {
		name string
		err  error
	}{
		{"context.Canceled", context.Canceled},
		{"context.DeadlineExceeded", context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			propagated := false
			for n := int32(2); n <= 20; n++ {
				ctx := &cancelOnNthErrCheckContext{
					Context:  context.Background(),
					cancelAt: n,
					err:      tc.err,
					done:     make(chan struct{}),
				}
				m, lookupErr := store.LookupMovie(ctx, "ABW-013")
				if lookupErr != nil {
					assert.Nil(t, m)
					assert.ErrorIs(t, lookupErr, tc.err)
					propagated = true
					break
				}
			}
			require.True(t, propagated)
		})
	}
}
