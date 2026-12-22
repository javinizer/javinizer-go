package worker

import (
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

func TestJobEventBroadcaster_SubscribeAndSend(t *testing.T) {
	b := newJobEventBroadcaster()
	defer b.Close()

	sub := b.Subscribe()
	defer sub.Close()

	b.Send(JobEvent{JobID: models.JobID("j1"), Message: "hello"})

	select {
	case evt := <-sub.Events():
		assert.Equal(t, models.JobID("j1"), evt.JobID)
		assert.Equal(t, "hello", evt.Message)
	default:
		t.Fatal("expected to receive event")
	}
}

func TestJobEventBroadcaster_UnsubscribeRemovesFromList(t *testing.T) {
	b := newJobEventBroadcaster()

	sub1 := b.Subscribe()
	sub2 := b.Subscribe()

	require.Len(t, b.subscribers, 2)

	sub1.Close()

	require.Len(t, b.subscribers, 1)

	b.Send(JobEvent{JobID: models.JobID("j1"), Message: "after-close"})

	evt := <-sub2.Events()
	assert.Equal(t, "after-close", evt.Message)

	b.Close()
}

func TestJobEventBroadcaster_UnsubscribeClosesChannel(t *testing.T) {
	b := newJobEventBroadcaster()

	sub := b.Subscribe()
	sub.Close()

	_, ok := <-sub.Events()
	assert.False(t, ok, "unsubscribed channel should be closed")
}

func TestJobEventBroadcaster_CloseClosesAllSubscribers(t *testing.T) {
	b := newJobEventBroadcaster()

	sub1 := b.Subscribe()
	sub2 := b.Subscribe()

	b.Close()

	_, ok1 := <-sub1.Events()
	assert.False(t, ok1)

	_, ok2 := <-sub2.Events()
	assert.False(t, ok2)
}

func TestJobEventBroadcaster_ConcurrentSendAndUnsubscribe(t *testing.T) {
	b := newJobEventBroadcaster()

	const numSubscribers = 10
	const numEvents = 100

	subs := make([]JobEventSubscriber, numSubscribers)
	for i := range subs {
		subs[i] = b.Subscribe()
	}

	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		for i := 0; i < numEvents; i++ {
			b.Send(JobEvent{JobID: models.JobID("j1"), Progress: float64(i)})
		}
	}()

	go func() {
		defer wg.Done()
		for i := 0; i < numSubscribers; i++ {
			subs[i].Close()
		}
	}()

	wg.Wait()

	b.Close()
}

func TestJobEventBroadcaster_SubscribeAfterClose(t *testing.T) {
	b := newJobEventBroadcaster()
	b.Close()

	sub := b.Subscribe()

	_, ok := <-sub.Events()
	assert.False(t, ok, "subscriber from closed broadcaster should have closed channel")
}

func TestJobEventBroadcaster_UnsubscribeThenBroadcasterClose(t *testing.T) {
	b := newJobEventBroadcaster()

	sub1 := b.Subscribe()
	sub2 := b.Subscribe()

	sub1.Close()

	_, ok := <-sub1.Events()
	assert.False(t, ok, "unsubscribed channel should be closed")

	b.Close()

	_, ok = <-sub2.Events()
	assert.False(t, ok, "remaining subscriber channel should be closed by broadcaster")
}

func TestChannelSubscriber_NilBroadcasterClose(t *testing.T) {
	ch := make(chan JobEvent)
	close(ch)

	sub := &channelSubscriber{ch: ch}

	assert.NotPanics(t, func() {
		sub.Close()
	})

	assert.True(t, sub.closed)
}

func TestReplaceOldestJobEventAfterSubscriberDrain(t *testing.T) {
	for _, drained := range []int{0, 1, 32, 63, 64} {
		t.Run(fmt.Sprintf("drained_%d", drained), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newJobEventBroadcaster()
				sub := b.Subscribe()
				defer sub.Close()
				defer b.Close()
				ch := sub.(*channelSubscriber).ch
				events := make([]JobEvent, cap(ch))
				for i := range events {
					events[i] = JobEvent{MovieID: fmt.Sprintf("movie-%d", i), Message: fmt.Sprintf("event-%d", i), Progress: float64(i), Timestamp: time.Unix(int64(i), 0)}
					b.Send(events[i])
				}
				latest := JobEvent{MovieID: "latest", Message: "after full buffer", Progress: 100, Timestamp: time.Unix(100, 0)}

				// Pause the producer at the real failed-send boundary. Consumers
				// do not hold b.mu and can drain the channel before overflow recovery.
				b.mu.Lock()
				select {
				case ch <- latest:
					b.mu.Unlock()
					t.Fatal("subscriber buffer was not full")
				default:
				}
				consumed := make(chan []JobEvent)
				go func() {
					got := make([]JobEvent, 0, drained)
					for i := 0; i < drained; i++ {
						got = append(got, <-sub.Events())
					}
					consumed <- got
				}()
				gotConsumed := <-consumed
				replaceOldestJobEvent(ch, latest)
				b.mu.Unlock()

				// No consumer remains to rescue a blocking receive/send. synctest
				// detects a deadlock if overflow recovery stops making progress.
				require.Equal(t, events[:drained], gotConsumed)
				b.Close()
				var remaining []JobEvent
				for event := range sub.Events() {
					remaining = append(remaining, event)
				}
				want := append([]JobEvent{}, events[min(drained+1, len(events)):]...)
				want = append(want, latest)
				require.Equal(t, want, remaining, "drop at most one remaining event, keep order, and always deliver the newest event")
			})
		})
	}
}

func TestJobEventBroadcasterOverflowIsolatesSlowSubscribers(t *testing.T) {
	for _, stalledFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("stalled_first_%t", stalledFirst), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newJobEventBroadcaster()
				defer b.Close()
				fast, stalled := b.Subscribe(), b.Subscribe()
				if stalledFirst {
					fast, stalled = stalled, fast
				}
				defer fast.Close()
				defer stalled.Close()
				events := make([]JobEvent, 193)
				for i := range events {
					events[i] = JobEvent{Message: fmt.Sprintf("event-%d", i)}
					b.Send(events[i])
					select {
					case got, ok := <-fast.Events():
						require.True(t, ok)
						require.Equal(t, events[i], got)
					default:
						t.Fatal("stalled subscriber prevented delivery to fast subscriber")
					}
				}
				b.Close()
				got := make([]JobEvent, 0, 64)
				for event := range stalled.Events() {
					got = append(got, event)
				}
				require.Equal(t, events[len(events)-64:], got)
				_, ok := <-fast.Events()
				require.False(t, ok)
			})
		})
	}
}

// unsubscribe promises false for an absent channel independently of the public
// subscriber Close method's idempotence guard. Exercise that private contract
// without changing the broadcaster's internal subscriber list.
func TestJobEventBroadcasterUnsubscribeUnknownChannelPreservesSubscribers(t *testing.T) {
	b := newJobEventBroadcaster()
	defer b.Close()
	first := b.Subscribe()
	second := b.Subscribe()
	defer first.Close()
	defer second.Close()

	unknown := make(chan JobEvent, 1)
	defer close(unknown)
	require.False(t, b.unsubscribe(unknown))
	require.Len(t, b.subscribers, 2)

	assertReceives := func(sub JobEventSubscriber, want JobEvent) {
		t.Helper()
		select {
		case got, ok := <-sub.Events():
			require.True(t, ok, "an unrelated removal must not close a live subscription")
			require.Equal(t, want, got)
		default:
			t.Fatal("live subscriber did not receive the synchronously broadcast event")
		}
	}
	event := JobEvent{Message: "after unknown removal"}
	b.Send(event)
	assertReceives(first, event)
	assertReceives(second, event)

	// Public Close removes and closes its own channel. The private removal
	// operation must then report absence without disturbing the other owner.
	removed := first.(*channelSubscriber).ch
	first.Close()
	require.False(t, b.unsubscribe(removed))
	require.Len(t, b.subscribers, 1)
	select {
	case _, ok := <-first.Events():
		require.False(t, ok)
	default:
		t.Fatal("Close did not close the removed subscriber's channel")
	}
	event = JobEvent{Message: "after repeated removal"}
	b.Send(event)
	assertReceives(second, event)
}
