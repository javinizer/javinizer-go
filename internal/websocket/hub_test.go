package websocket

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testConnTimeout = 2 * time.Second

func startTestHub(t *testing.T, hub *Hub) (context.CancelFunc, <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		hub.Run(ctx)
		close(stopped)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-stopped:
		case <-time.After(testConnTimeout):
			t.Error("hub did not stop after cancellation")
		}
	})
	return cancel, stopped
}

func recvFrame(t *testing.T, client *Client) ([]byte, bool) {
	t.Helper()
	select {
	case frame, open := <-client.send:
		return frame, open
	case <-time.After(testConnTimeout):
		t.Fatal("timeout waiting for client frame or closure")
		return nil, false
	}
}

func createTestConnections(t *testing.T) (*websocket.Conn, *websocket.Conn, *httptest.Server) {
	t.Helper()
	upgrader := websocket.Upgrader{ReadBufferSize: 1024, WriteBufferSize: 1024}
	serverConnChan := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade failed: %v", err)
			return
		}
		serverConnChan <- conn
	}))
	clientConn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	require.NoError(t, err)
	select {
	case sc := <-serverConnChan:
		return sc, clientConn, srv
	case <-time.After(testConnTimeout):
		t.Fatal("timeout waiting for server connection")
		return nil, nil, nil
	}
}

func TestClient_WriteAndReadPump(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	t.Run("write pump message and close", func(t *testing.T) {
		sc, cc, srv := createTestConnections(t)
		defer srv.Close()
		defer func() { _ = sc.Close() }()
		defer func() { _ = cc.Close() }()

		c := NewClient(cc)
		done := make(chan struct{})
		go func() { c.WritePump(); close(done) }()
		c.send <- []byte("test message")
		mt, msg, err := sc.ReadMessage()
		require.NoError(t, err)
		assert.Equal(t, websocket.TextMessage, mt)
		assert.Equal(t, "test message", string(msg))
		close(c.send)
		<-done

		sc2, cc2, srv2 := createTestConnections(t)
		defer srv2.Close()
		defer func() { _ = sc2.Close() }()
		c2 := NewClient(cc2)
		close(c2.send)
		done2 := make(chan struct{})
		go func() { c2.WritePump(); close(done2) }()
		<-done2
	})

	t.Run("read pump message and close errors", func(t *testing.T) {
		hub := NewHub()
		startTestHub(t, hub)
		for _, sendFirst := range []bool{true, false} {
			sc, cc, srv := createTestConnections(t)
			c := NewClient(cc)
			hub.Register(c)
			done := make(chan struct{})
			if sendFirst {
				go func() { c.ReadPump(hub); close(done) }()
				require.NoError(t, sc.WriteMessage(websocket.TextMessage, []byte("test")))
				_ = sc.Close()
			} else {
				_ = sc.Close()
				go func() { c.ReadPump(hub); close(done) }()
			}
			<-done
			srv.Close()
		}
	})
}

func TestHub_NilAndChannelOperations(t *testing.T) {
	var nilHub *Hub
	nilHub.Register(nil)
	nilHub.Unregister(nil)
	assert.NoError(t, nilHub.Broadcast("test"))

	hub := NewHub()
	c := NewClient(nil)
	done := make(chan bool, 1)
	go func() { hub.Register(c); done <- true }()
	select {
	case <-hub.register:
	case <-done:
	}
	go func() { hub.Unregister(c); done <- true }()
	select {
	case <-hub.unregister:
	case <-done:
	}

	assert.Equal(t, "success", ProgressStatusSuccess.String())
	assert.Equal(t, "error", ProgressStatusError.String())
	assert.Equal(t, "pending", ProgressStatusPending.String())
	var ps ProgressStatus
	assert.Error(t, json.Unmarshal([]byte(`123`), &ps))

	for range 300 {
		if err := hub.Broadcast(map[string]string{"msg": "fill"}); err != nil {
			break
		}
	}
	assert.NoError(t, hub.Broadcast("overflow"))
}

func TestHub_RegisterShutdownDrainsAndCloses(t *testing.T) {
	t.Run("stopped and buffered", func(t *testing.T) {
		hub := NewHub()
		cancel, stopped := startTestHub(t, hub)
		cancel()
		<-stopped
		c := NewClient(nil)
		assert.False(t, hub.Register(c))
		_, open := <-c.send
		assert.False(t, open)

		hub2 := NewHub()
		ctx, cancel2 := context.WithCancel(context.Background())
		buf := NewClient(nil)
		require.True(t, hub2.Register(buf))
		cancel2()
		hub2.Run(ctx)
		_, open = <-buf.send
		assert.False(t, open)
	})

	t.Run("concurrent register during shutdown", func(t *testing.T) {
		for range 50 {
			hub := NewHub()
			cancel, stopped := startTestHub(t, hub)
			clients := make([]*Client, 12)
			var wg sync.WaitGroup
			for i := range clients {
				clients[i] = NewClient(nil)
				c := clients[i]
				wg.Go(func() {
					if hub.Register(c) {
						hub.Unregister(c)
					}
				})
			}
			cancel()
			wg.Wait()
			<-stopped
			for _, c := range clients {
				_, open := recvFrame(t, c)
				assert.False(t, open)
			}
		}
	})

	t.Run("mid-wait and post-handoff done races", func(t *testing.T) {
		hub := NewHub()
		hub.register = make(chan *Client)
		c := NewClient(nil)
		resCh := make(chan bool, 1)
		go func() { resCh <- hub.Register(c) }()
		time.Sleep(5 * time.Millisecond)
		hub.closeDone()
		assert.False(t, <-resCh)
		_, open := <-c.send
		assert.False(t, open)

		hub2 := NewHub()
		hub2.register = make(chan *Client, 1)
		c2 := NewClient(nil)
		hub2.closeDone()
		assert.False(t, hub2.Register(c2))
		_, open = <-c2.send
		assert.False(t, open)

		hub3 := NewHub()
		hub3.unregister = make(chan *Client)
		uDone := make(chan struct{})
		go func() { hub3.Unregister(NewClient(nil)); close(uDone) }()
		time.Sleep(5 * time.Millisecond)
		hub3.closeDone()
		<-uDone

		for range 500 {
			h := NewHub()
			h.register = make(chan *Client)
			cl := NewClient(nil)
			recvDone := make(chan struct{})
			go func() { <-h.register; h.closeDone(); close(recvDone) }()
			accepted := h.Register(cl)
			<-recvDone
			if !accepted {
				_, open := <-cl.send
				assert.False(t, open)
				return
			}
		}
		t.Fatal("expected post-handoff done check to trigger")
	})
}

func TestHubFailureContainment(t *testing.T) {
	t.Run("saturated client evicted without blocking healthy", func(t *testing.T) {
		hub := NewHub()
		hub.register = make(chan *Client)
		hub.unregister = make(chan *Client)
		slow, healthy := NewClient(nil), NewClient(nil)
		queued := []byte("queued")
		for range cap(slow.send) {
			slow.send <- queued
		}
		startTestHub(t, hub)
		hub.Register(slow)
		hub.Register(healthy)

		require.NoError(t, hub.Broadcast(map[string]int{"sequence": 1}))
		frame, open := recvFrame(t, healthy)
		require.True(t, open)
		require.JSONEq(t, `{"sequence":1}`, string(frame))

		hub.Unregister(NewClient(nil))
		hub.mu.RLock()
		_, slowReg := hub.clients[slow]
		_, healthyReg := hub.clients[healthy]
		hub.mu.RUnlock()
		assert.False(t, slowReg)
		assert.True(t, healthyReg)

		for range cap(slow.send) {
			f, ok := recvFrame(t, slow)
			require.True(t, ok)
			assert.Equal(t, queued, f)
		}
		_, open = recvFrame(t, slow)
		assert.False(t, open)

		require.NoError(t, hub.Broadcast(map[string]int{"sequence": 2}))
		frame, open = recvFrame(t, healthy)
		require.True(t, open)
		require.JSONEq(t, `{"sequence":2}`, string(frame))
		hub.Unregister(healthy)
		_, open = recvFrame(t, healthy)
		assert.False(t, open)
	})

	t.Run("register and unregister return after shutdown", func(t *testing.T) {
		hub := NewHub()
		hub.register = make(chan *Client)
		hub.unregister = make(chan *Client)
		c := NewClient(nil)
		cancel, stopped := startTestHub(t, hub)
		hub.Register(c)
		cancel()
		<-stopped
		_, open := recvFrame(t, c)
		assert.False(t, open)

		returned := make(chan struct{})
		go func() { hub.Register(c); hub.Unregister(c); close(returned) }()
		select {
		case <-returned:
		case <-time.After(testConnTimeout):
			t.Fatal("blocked after hub stopped")
		}
		assert.Empty(t, hub.clients)
	})

	t.Run("invalid progress args never enqueue", func(t *testing.T) {
		hub := NewHub()
		msg := &ProgressMessage{
			JobID: "j1", Status: ProgressStatusPending, MessageCode: "PROCESSING",
			MessageArgs: map[string]any{"unsupported": make(chan struct{})},
		}
		var unsupported *json.UnsupportedTypeError
		require.ErrorAs(t, hub.BroadcastProgress(msg), &unsupported)
		select {
		case frame := <-hub.broadcast:
			t.Fatalf("unexpected frame: %q", frame)
		default:
		}
		msg.MessageArgs = map[string]any{"filename": "fixture.mp4"}
		require.NoError(t, hub.BroadcastProgress(msg))
		var received ProgressMessage
		require.NoError(t, json.Unmarshal(<-hub.broadcast, &received))
		assert.Equal(t, msg.JobID, received.JobID)
		assert.Equal(t, msg.MessageArgs, received.MessageArgs)
	})
}
