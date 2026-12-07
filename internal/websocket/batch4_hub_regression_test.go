package websocket

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHub_RegisterShutdownDrainsBufferedClientsAndClosesRejected(t *testing.T) {
	t.Run("stopped hub rejects register and closes client send", func(t *testing.T) {
		hub := NewHub()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			hub.Run(ctx)
			close(done)
		}()
		cancel()
		<-done

		client := NewClient(nil)
		assert.False(t, hub.Register(client))
		_, open := <-client.send
		assert.False(t, open)
	})

	t.Run("buffered register entries drained on shutdown", func(t *testing.T) {
		hub := NewHub()
		ctx, cancel := context.WithCancel(context.Background())
		buffered := NewClient(nil)
		require.True(t, hub.Register(buffered))

		cancel()
		hub.Run(ctx)

		_, open := <-buffered.send
		assert.False(t, open)
	})

	t.Run("concurrent register while shutting down never leaves open send channel", func(t *testing.T) {
		for iter := 0; iter < 50; iter++ {
			hub := NewHub()
			ctx, cancel := context.WithCancel(context.Background())
			runDone := make(chan struct{})
			go func() {
				hub.Run(ctx)
				close(runDone)
			}()

			clients := make([]*Client, 12)
			var wg sync.WaitGroup
			for i := range clients {
				clients[i] = NewClient(nil)
				c := clients[i]
				wg.Add(1)
				go func() {
					defer wg.Done()
					if hub.Register(c) {
						hub.Unregister(c)
					}
				}()
			}
			cancel()
			wg.Wait()
			<-runDone

			for _, c := range clients {
				select {
				case _, open := <-c.send:
					assert.False(t, open)
				case <-time.After(time.Second):
					t.Fatal("client send channel remained open after hub shutdown")
				}
			}
		}
	})

	t.Run("register when done closes mid-wait returns false and closes send", func(t *testing.T) {
		hub := NewHub()
		hub.register = make(chan *Client)
		client := NewClient(nil)
		resCh := make(chan bool, 1)
		go func() {
			resCh <- hub.Register(client)
		}()
		time.Sleep(5 * time.Millisecond)
		hub.closeDone()
		assert.False(t, <-resCh)
		_, open := <-client.send
		assert.False(t, open)
	})

	t.Run("register post-send done check closes client when hub stopped after send", func(t *testing.T) {
		hub := NewHub()
		hub.register = make(chan *Client, 1)
		client := NewClient(nil)
		hub.closeDone()
		assert.False(t, hub.Register(client))
		_, open := <-client.send
		assert.False(t, open)

		hub2 := NewHub()
		hub2.unregister = make(chan *Client)
		unregDone := make(chan struct{})
		go func() {
			hub2.Unregister(NewClient(nil))
			close(unregDone)
		}()
		time.Sleep(5 * time.Millisecond)
		hub2.closeDone()
		<-unregDone
	})

	t.Run("register closes send channel when done closes immediately after handoff", func(t *testing.T) {
		for range 500 {
			hub := NewHub()
			hub.register = make(chan *Client)
			client := NewClient(nil)
			recvDone := make(chan struct{})
			go func() {
				<-hub.register
				hub.closeDone()
				close(recvDone)
			}()
			accepted := hub.Register(client)
			<-recvDone
			if !accepted {
				_, open := <-client.send
				assert.False(t, open)
				return
			}
		}
		t.Fatal("expected post-handoff done check to trigger")
	})
}
