package worker

import (
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestJobEventBroadcasterLifecycleAndOverflow(t *testing.T) {
	b := newJobEventBroadcaster()
	s1, s2 := b.Subscribe(), b.Subscribe()
	unknown := make(chan JobEvent, 1)
	defer close(unknown)
	require.False(t, b.unsubscribe(unknown))
	ev := JobEvent{JobID: "j1", Message: "hello"}
	b.Send(ev)
	assert.True(t, <-s1.Events() == ev && <-s2.Events() == ev)
	removed := s1.(*channelSubscriber).ch
	s1.Close()
	require.False(t, b.unsubscribe(removed))
	_, ok := <-s1.Events()
	assert.False(t, ok)
	b.Send(JobEvent{JobID: "j1", Message: "after"})
	assert.Equal(t, "after", (<-s2.Events()).Message)
	b.Close()
	_, ok = <-s2.Events()
	assert.False(t, ok)
	_, ok = <-b.Subscribe().Events()
	assert.False(t, ok)

	ch := make(chan JobEvent)
	close(ch)
	nilSub := &channelSubscriber{ch: ch}
	assert.NotPanics(t, func() { nilSub.Close() })
	assert.True(t, nilSub.closed)

	bc := newJobEventBroadcaster()
	subs := make([]JobEventSubscriber, 10)
	for i := range subs {
		subs[i] = bc.Subscribe()
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range 100 {
			bc.Send(JobEvent{JobID: "j1", Progress: float64(i)})
		}
	}()
	go func() {
		defer wg.Done()
		for _, s := range subs {
			s.Close()
		}
	}()
	wg.Wait()
	bc.Close()

	for _, drained := range []int{0, 1, 32, 63, 64} {
		synctest.Test(t, func(t *testing.T) {
			bo := newJobEventBroadcaster()
			sub := bo.Subscribe()
			defer sub.Close()
			defer bo.Close()
			c := sub.(*channelSubscriber).ch
			events := make([]JobEvent, cap(c))
			for i := range events {
				events[i] = JobEvent{MovieID: fmt.Sprintf("m-%d", i), Message: fmt.Sprintf("e-%d", i), Progress: float64(i), Timestamp: time.Unix(int64(i), 0)}
				bo.Send(events[i])
			}
			latest := JobEvent{MovieID: "latest", Message: "after", Progress: 100, Timestamp: time.Unix(100, 0)}
			bo.mu.Lock()
			consumed := make(chan []JobEvent)
			go func() {
				got := make([]JobEvent, 0, drained)
				for range drained {
					got = append(got, <-sub.Events())
				}
				consumed <- got
			}()
			require.Equal(t, events[:drained], <-consumed)
			replaceOldestJobEvent(c, latest)
			bo.mu.Unlock()
			bo.Close()
			var rem []JobEvent
			for e := range sub.Events() {
				rem = append(rem, e)
			}
			require.Equal(t, append(append([]JobEvent{}, events[min(drained+1, len(events)):]...), latest), rem)
		})
	}

	for _, stalledFirst := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			bo := newJobEventBroadcaster()
			defer bo.Close()
			fast, stalled := bo.Subscribe(), bo.Subscribe()
			if stalledFirst {
				fast, stalled = stalled, fast
			}
			defer fast.Close()
			defer stalled.Close()
			events := make([]JobEvent, 193)
			for i := range events {
				events[i] = JobEvent{Message: fmt.Sprintf("e-%d", i)}
				bo.Send(events[i])
				got, ok := <-fast.Events()
				require.True(t, ok && got == events[i])
			}
			bo.Close()
			var got []JobEvent
			for e := range stalled.Events() {
				got = append(got, e)
			}
			require.Equal(t, events[len(events)-64:], got)
		})
	}
}
