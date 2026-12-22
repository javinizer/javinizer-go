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

const (
	// testConnTimeout is the maximum time to wait for WebSocket connections in tests
	// Slightly longer timeout for CI environments where connections may be slower
	testConnTimeout = 2 * time.Second
)

func TestRegisterAndUnregister_ChannelOperations(t *testing.T) {
	hub := NewHub()
	client := NewClient(nil)

	// Test that Register sends to register channel (non-blocking test)
	done := make(chan bool, 1)
	go func() {
		hub.Register(client)
		done <- true
	}()

	select {
	case <-hub.register:
		// Successfully received client registration
	case <-done:
		// Registration completed (sent to channel)
	}

	go func() {
		hub.Unregister(client)
		done <- true
	}()

	select {
	case <-hub.unregister:
		// Successfully received client unregistration
	case <-done:
		// Unregistration completed (sent to channel)
	}
}

// TestClient_WritePump tests the client write pump
func TestClient_WritePump(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	t.Run("write message successfully", func(t *testing.T) {
		serverConn, clientConn, httpServer := createTestConnections(t)
		defer httpServer.Close()
		defer func() { _ = serverConn.Close() }()
		defer func() { _ = clientConn.Close() }()

		wsClient := NewClient(clientConn)

		// Start WritePump in goroutine
		done := make(chan bool)
		go func() {
			wsClient.WritePump()
			done <- true
		}()

		testMsg := []byte("test message")
		wsClient.send <- testMsg

		messageType, message, err := serverConn.ReadMessage()
		if err != nil {
			t.Fatalf("Failed to read message: %v", err)
		}

		if messageType != websocket.TextMessage {
			t.Errorf("Expected TextMessage type, got %d", messageType)
		}

		if string(message) != string(testMsg) {
			t.Errorf("Expected '%s', got '%s'", string(testMsg), string(message))
		}

		// Close to exit WritePump
		close(wsClient.send)
		<-done
	})

	t.Run("handle closed channel", func(t *testing.T) {
		serverConn, clientConn, httpServer := createTestConnections(t)
		defer httpServer.Close()
		defer func() { _ = serverConn.Close() }()

		wsClient := NewClient(clientConn)

		// Close channel immediately
		close(wsClient.send)

		// Run WritePump (should handle closed channel gracefully)
		done := make(chan bool)
		go func() {
			wsClient.WritePump()
			done <- true
		}()

		// Should complete without hanging
		<-done
	})
}

// TestClient_ReadPump tests the client read pump
func TestClient_ReadPump(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	t.Run("read messages and unregister on close", func(t *testing.T) {
		hub := NewHub()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go hub.Run(ctx)

		serverConn, clientConn, httpServer := createTestConnections(t)
		defer httpServer.Close()
		defer func() { _ = serverConn.Close() }()

		wsClient := NewClient(clientConn)
		hub.Register(wsClient)

		done := make(chan bool)
		go func() {
			wsClient.ReadPump(hub)
			done <- true
		}()

		err := serverConn.WriteMessage(websocket.TextMessage, []byte("test"))
		if err != nil {
			t.Fatalf("Failed to write message: %v", err)
		}

		// Close the connection from server side
		_ = serverConn.Close()

		// ReadPump should exit and unregister
		<-done
	})

	t.Run("handle connection errors gracefully", func(t *testing.T) {
		hub := NewHub()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go hub.Run(ctx)

		serverConn, clientConn, httpServer := createTestConnections(t)
		defer httpServer.Close()

		wsClient := NewClient(clientConn)
		hub.Register(wsClient)

		// Close server immediately to trigger error
		_ = serverConn.Close()

		// Run ReadPump - should exit gracefully
		done := make(chan bool)
		go func() {
			wsClient.ReadPump(hub)
			done <- true
		}()

		<-done
	})
}

// createTestConnections creates a websocket server and client connection for testing
func createTestConnections(t *testing.T) (*websocket.Conn, *websocket.Conn, *httptest.Server) {
	var upgrader = websocket.Upgrader{
		ReadBufferSize:  1024,
		WriteBufferSize: 1024,
	}

	// Use channel to safely communicate server connection from handler goroutine
	serverConnChan := make(chan *websocket.Conn, 1)

	// Create test HTTP server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("Failed to upgrade connection: %v", err)
			return
		}
		serverConnChan <- conn
	}))

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
	clientConn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("Failed to dial websocket: %v", err)
	}

	// Wait for server connection to be established (with timeout)
	var serverConn *websocket.Conn
	select {
	case serverConn = <-serverConnChan:
		// Connection established successfully
	case <-time.After(testConnTimeout):
		t.Fatal("Timeout waiting for server connection")
	}

	return serverConn, clientConn, server
}

func TestRegister_NilHub(t *testing.T) {
	var hub *Hub
	hub.Register(nil)
}

func TestUnregister_NilHub(t *testing.T) {
	var hub *Hub
	hub.Unregister(nil)
}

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

func startFailureContainmentHub(t *testing.T, hub *Hub) (context.CancelFunc, <-chan struct{}) {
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

func receiveFailureContainmentFrame(t *testing.T, client *Client) ([]byte, bool) {
	t.Helper()
	select {
	case frame, open := <-client.send:
		return frame, open
	case <-time.After(testConnTimeout):
		t.Fatal("client did not receive a frame or channel closure")
		return nil, false
	}
}

func TestHubFailureContainment_SaturatedClientDoesNotBlockHealthyClient(t *testing.T) {
	hub := NewHub()
	// Unbuffered control channels acknowledge that Run has selected each
	// operation. A later control operation is a barrier for the previous case.
	hub.register = make(chan *Client)
	hub.unregister = make(chan *Client)
	slow, healthy := NewClient(nil), NewClient(nil)
	queued := []byte("already queued for slow client")
	for i := 0; i < cap(slow.send); i++ {
		slow.send <- queued
	}
	startFailureContainmentHub(t, hub)
	hub.Register(slow)
	hub.Register(healthy)

	require.NoError(t, hub.Broadcast(map[string]int{"sequence": 1}))
	frame, open := receiveFailureContainmentFrame(t, healthy)
	require.True(t, open)
	require.JSONEq(t, `{"sequence":1}`, string(frame))

	// This send cannot be selected until Run completes the whole broadcast,
	// including eviction, regardless of map iteration order. Use an unrelated
	// client so this barrier cannot repair a missing slow-client eviction.
	hub.Unregister(NewClient(nil))
	hub.mu.RLock()
	_, slowRegistered := hub.clients[slow]
	_, healthyRegistered := hub.clients[healthy]
	hub.mu.RUnlock()
	require.False(t, slowRegistered, "a saturated client must be evicted")
	require.True(t, healthyRegistered, "backpressure must not evict healthy clients")

	for i := 0; i < cap(slow.send); i++ {
		frame, open := receiveFailureContainmentFrame(t, slow)
		require.True(t, open, "previously queued frames remain readable after eviction")
		require.Equal(t, queued, frame)
	}
	_, open = receiveFailureContainmentFrame(t, slow)
	require.False(t, open, "the evicted client's channel must be closed without enqueueing the new frame")

	require.NoError(t, hub.Broadcast(map[string]int{"sequence": 2}))
	frame, open = receiveFailureContainmentFrame(t, healthy)
	require.True(t, open)
	require.JSONEq(t, `{"sequence":2}`, string(frame), "broadcasting continues after eviction")
	hub.Unregister(healthy)
	_, open = receiveFailureContainmentFrame(t, healthy)
	require.False(t, open)
}

func TestHubFailureContainment_RegisterAndUnregisterReturnAfterShutdown(t *testing.T) {
	hub := NewHub()
	hub.register = make(chan *Client)
	// No buffering means this queue cannot accept a send after Run exits;
	// Unregister must observe shutdown rather than win a select lottery.
	hub.unregister = make(chan *Client)
	client := NewClient(nil)
	cancel, stopped := startFailureContainmentHub(t, hub)
	hub.Register(client)
	cancel()
	select {
	case <-stopped:
	case <-time.After(testConnTimeout):
		t.Fatal("hub did not finish shutdown")
	}
	_, open := receiveFailureContainmentFrame(t, client)
	require.False(t, open, "shutdown closes registered clients")

	returned := make(chan struct{})
	go func() {
		hub.Register(client)
		hub.Unregister(client)
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(testConnTimeout):
		t.Fatal("Register or Unregister blocked after the hub stopped")
	}
	require.Empty(t, hub.clients, "shutdown removes all registrations")
}

func TestHubFailureContainment_InvalidProgressArgsNeverEnqueue(t *testing.T) {
	hub := NewHub()
	// Structured message arguments are intentionally open-ended. A channel is
	// a genuine unsupported JSON value, not a substituted serializer failure.
	message := &ProgressMessage{
		JobID:       "job-with-invalid-args",
		Status:      ProgressStatusPending,
		MessageCode: "PROCESSING",
		MessageArgs: map[string]any{"unsupported": make(chan struct{})},
	}
	err := hub.BroadcastProgress(message)
	var unsupported *json.UnsupportedTypeError
	require.ErrorAs(t, err, &unsupported)
	select {
	case frame := <-hub.broadcast:
		t.Fatalf("invalid progress message was enqueued: %q", frame)
	default:
	}

	message.MessageArgs = map[string]any{"filename": "fixture.mp4"}
	require.NoError(t, hub.BroadcastProgress(message), "a bad message must not poison later broadcasts")
	select {
	case frame := <-hub.broadcast:
		var received ProgressMessage
		require.NoError(t, json.Unmarshal(frame, &received))
		require.Equal(t, message.JobID, received.JobID)
		require.Equal(t, message.MessageArgs, received.MessageArgs)
	default:
		t.Fatal("valid progress message was not enqueued")
	}
}

func TestProgressStatus_String(t *testing.T) {
	assert.Equal(t, "success", ProgressStatusSuccess.String())
	assert.Equal(t, "error", ProgressStatusError.String())
	assert.Equal(t, "pending", ProgressStatusPending.String())
}

func TestProgressStatus_UnmarshalJSON_Invalid(t *testing.T) {
	var s ProgressStatus
	err := json.Unmarshal([]byte(`123`), &s)
	assert.Error(t, err)
}

func TestHub_Run_ContextCancelUncovered(t *testing.T) {
	hub := NewHub()
	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan struct{})
	go func() {
		hub.Run(ctx)
		close(done)
	}()

	cancel()

	select {
	case <-done:
		// Hub exited successfully
	case <-time.After(2 * time.Second):
		t.Fatal("Hub.Run should exit when context is cancelled")
	}
}

func TestHub_Broadcast_NilHubUncovered(t *testing.T) {
	var hub *Hub
	err := hub.Broadcast("test")
	assert.NoError(t, err, "nil hub should not panic")
}

func TestHub_Broadcast_FullBufferUncovered(t *testing.T) {
	hub := NewHub()
	for i := 0; i < 300; i++ {
		err := hub.Broadcast(map[string]string{"msg": "fill"})
		if err != nil {
			break
		}
	}
	// Broadcast should not panic even when buffer is full
	err := hub.Broadcast("overflow test")
	assert.NoError(t, err)
}
