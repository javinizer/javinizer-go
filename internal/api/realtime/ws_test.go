package realtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	ws "github.com/javinizer/javinizer-go/internal/websocket"
)

func TestMain(m *testing.M) { gin.SetMode(gin.TestMode); os.Exit(m.Run()) }

func validWSHeaders() map[string]string {
	return map[string]string{"Upgrade": "websocket", "Connection": "Upgrade", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ==", "Sec-WebSocket-Version": "13"}
}

func runHubWithCleanup(t *testing.T, hub *ws.Hub) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { hub.Run(ctx); close(done) }()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(500 * time.Millisecond):
			t.Error("Timeout waiting for hub to shut down")
		}
	}
}

func newTestRuntimeDeps(hub *ws.Hub) *core.APIDeps {
	rs := core.NewRuntimeState()
	rs.SetWebSocketHubForTesting(hub)
	rs.SetWebSocketUpgraderForTesting(websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }})
	deps := &core.APIDeps{}
	rt := core.NewAPIRuntime(deps)
	rt.Runtime = rs
	testkit.SetTestRuntime(deps, rt)
	return deps
}

func newWSRouter(rt *core.APIRuntime, path string) *gin.Engine {
	r := gin.New()
	r.GET(path, handleWebSocket(rt))
	return r
}

func createTestServer(hub *ws.Hub) *httptest.Server {
	return httptest.NewServer(newWSRouter(testkit.GetTestRuntime(newTestRuntimeDeps(hub)), "/ws"))
}

func connectWS(t *testing.T, serverURL string) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(serverURL, "http")+"/ws", nil)
	require.NoError(t, err)
	return conn
}

func readWS(t *testing.T, conn *websocket.Conn, timeout time.Duration) *ws.ProgressMessage {
	t.Helper()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(timeout)))
	_, data, err := conn.ReadMessage()
	if err != nil {
		return nil
	}
	var msg ws.ProgressMessage
	require.NoError(t, json.Unmarshal(data, &msg))
	return &msg
}

func sendClose(conn *websocket.Conn) error {
	return conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
}

func wsUpgradeReq(headers map[string]string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/ws", nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req
}

func TestWebSocketHandler(t *testing.T) {
	rs := core.NewRuntimeState()
	testkit.InitTestWebSocket(t, rs)
	deps := &core.APIDeps{}
	rt := core.NewAPIRuntime(deps)
	rt.Runtime = rs
	testkit.SetTestRuntime(deps, rt)
	valid := validWSHeaders()
	missingUpgrade := map[string]string{"Connection": "Upgrade", "Sec-WebSocket-Key": valid["Sec-WebSocket-Key"], "Sec-WebSocket-Version": "13"}
	wrongUpgrade := map[string]string{"Upgrade": "h2c", "Connection": "Upgrade", "Sec-WebSocket-Key": valid["Sec-WebSocket-Key"], "Sec-WebSocket-Version": "13"}
	missingConn := map[string]string{"Upgrade": "websocket", "Sec-WebSocket-Key": valid["Sec-WebSocket-Key"], "Sec-WebSocket-Version": "13"}
	for _, tc := range []struct {
		name            string
		headers         map[string]string
		code            int
		isErr           bool
		responseUpgrade []string
	}{
		{"valid upgrade", valid, 200, false, nil},
		{"no ws headers", map[string]string{"Accept": "application/json"}, 400, true, nil},
		{"missing Upgrade", missingUpgrade, 400, true, nil},
		{"wrong Upgrade token", wrongUpgrade, 400, true, nil},
		{"missing Upgrade keeps headers", map[string]string{"Connection": "Upgrade"}, 400, true, []string{"existing", "alternate"}},
		{"missing Connection", missingConn, 400, true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := gin.New()
			r.Use(gin.Recovery(), func(c *gin.Context) {
				for _, v := range tc.responseUpgrade {
					c.Writer.Header().Add("Upgrade", v)
				}
				c.Next()
			})
			r.GET("/ws", handleWebSocket(rt))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, wsUpgradeReq(tc.headers))
			assert.Equal(t, tc.code, w.Code)
			if tc.isErr {
				assert.Equal(t, "Bad Request\n", w.Body.String())
				want := http.Header{"Content-Type": {"text/plain; charset=utf-8"}, "Sec-Websocket-Version": {"13"}, "X-Content-Type-Options": {"nosniff"}}
				if tc.responseUpgrade != nil {
					want["Upgrade"] = tc.responseUpgrade
				}
				assert.Equal(t, want, w.Result().Header)
			}
		})
	}
}

func TestWebSocketHandlerPreservesConfiguredUpgradeError(t *testing.T) {
	newReq := func() *http.Request { return wsUpgradeReq(map[string]string{"Connection": "Upgrade"}) }
	rt := testkit.GetTestRuntime(newTestRuntimeDeps(ws.NewHub()))
	var statuses []int
	upgrader := websocket.Upgrader{Error: func(w http.ResponseWriter, _ *http.Request, status int, err error) {
		statuses = append(statuses, status)
		assert.Error(t, err)
		w.WriteHeader(http.StatusUnprocessableEntity)
	}}
	raw := httptest.NewRecorder()
	_, err := upgrader.Upgrade(raw, newReq(), nil)
	require.Error(t, err)
	rt.GetRuntime().SetWebSocketUpgraderForTesting(upgrader)
	rec := httptest.NewRecorder()
	newWSRouter(rt, "/ws").ServeHTTP(rec, newReq())
	require.Len(t, statuses, 2)
	require.Equal(t, statuses[0], statuses[1])
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	require.Equal(t, raw.Result().Header, rec.Result().Header)
}

func TestWebSocketHubAndBroadcasts(t *testing.T) {
	hub := ws.NewHub()
	defer runHubWithCleanup(t, hub)()
	time.Sleep(10 * time.Millisecond)
	for _, msg := range []*ws.ProgressMessage{
		{JobID: "job-001", Status: "started", Message: "Job started"},
		{JobID: "job-001", FilePath: "/video/IPX-535.mp4", Status: "processing", Progress: 50.5, Message: "Processing"},
		{JobID: "job-001", Status: "completed", Progress: 100, Message: "Done"},
		{JobID: "job-002", FilePath: "/video/ERROR.mp4", Status: "failed", Message: "Failed", Error: "Movie not found"},
	} {
		require.NoError(t, hub.BroadcastProgress(msg))
	}
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := range 10 {
				_ = hub.BroadcastProgress(&ws.ProgressMessage{JobID: string(rune('a' + id)), Status: "processing", Progress: float64(j * 10)})
				time.Sleep(time.Millisecond)
			}
		}(i)
	}
	wg.Wait()
	r := newWSRouter(testkit.GetTestRuntime(newTestRuntimeDeps(hub)), "/ws")
	for _, origin := range []string{"http://localhost:8080", "http://example.com", "http://different-origin.com", ""} {
		req := httptest.NewRequest(http.MethodGet, "/ws", nil)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, 400, w.Code)
	}
}

func TestWebSocketHandlerNilStates(t *testing.T) {
	r := gin.New()
	r.Use(gin.Recovery())
	assert.NotPanics(t, func() { r.GET("/ws", handleWebSocket(nil)) })
	assert.NotPanics(t, func() { r.ServeHTTP(httptest.NewRecorder(), wsUpgradeReq(validWSHeaders())) })
	rt := core.NewAPIRuntime(&core.APIDeps{})
	t.Cleanup(rt.Shutdown)
	w := httptest.NewRecorder()
	newWSRouter(rt, "/ws/progress").ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ws/progress", nil))
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func BenchmarkWebSocketBroadcast(b *testing.B) {
	hub := ws.NewHub()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go hub.Run(ctx)
	msg := &ws.ProgressMessage{JobID: "benchmark-job", FilePath: "/benchmark/file.mp4", Status: "processing", Progress: 50, Message: "Benchmark"}
	b.ResetTimer()
	for range b.N {
		_ = hub.BroadcastProgress(msg)
	}
}

func BenchmarkWebSocketHandler(b *testing.B) {
	hub := ws.NewHub()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go hub.Run(ctx)
	r := newWSRouter(testkit.GetTestRuntime(newTestRuntimeDeps(hub)), "/ws")
	req := httptest.NewRequest(http.MethodGet, "/ws", nil)
	b.ResetTimer()
	for range b.N {
		r.ServeHTTP(httptest.NewRecorder(), req)
	}
}

func TestWebSocketIntegration_ClientsOrderingAndLifecycle(t *testing.T) {
	ignoreDB := goleak.IgnoreTopFunction("database/sql.(*DB).connectionOpener")
	t.Run("schema validation", func(t *testing.T) {
		defer goleak.VerifyNone(t, ignoreDB)
		hub := ws.NewHub()
		defer runHubWithCleanup(t, hub)()
		srv := createTestServer(hub)
		defer srv.Close()
		client := connectWS(t, srv.URL)
		defer func() { _ = client.Close() }()
		time.Sleep(50 * time.Millisecond)
		for _, want := range []*ws.ProgressMessage{
			{JobID: "schema-test-001", FileIndex: 5, FilePath: "/path/to/video.mp4", Status: "completed", Progress: 100, Message: "All fields present"},
			{JobID: "schema-test-002", Status: "failed", Message: "Processing failed", Error: "File not found"},
		} {
			require.NoError(t, hub.BroadcastProgress(want))
			assert.Equal(t, want, readWS(t, client, 2*time.Second))
		}
		assert.NoError(t, sendClose(client))
		time.Sleep(100 * time.Millisecond)
	})
	if testing.Short() {
		return
	}
	t.Run("multiple clients ordering and abrupt disconnect", func(t *testing.T) {
		defer goleak.VerifyNone(t, ignoreDB)
		hub := ws.NewHub()
		cleanup := runHubWithCleanup(t, hub)
		srv := createTestServer(hub)
		defer srv.Close()
		defer cleanup()
		clients := make([]*websocket.Conn, 5)
		var wg sync.WaitGroup
		for i := range clients {
			wg.Add(1)
			go func(idx int) { defer wg.Done(); clients[idx] = connectWS(t, srv.URL) }(i)
		}
		wg.Wait()
		time.Sleep(100 * time.Millisecond)
		msg := &ws.ProgressMessage{JobID: "multi-client-test", Status: "started", Message: "Broadcasting"}
		require.NoError(t, hub.BroadcastProgress(msg))
		for i, c := range clients {
			got := readWS(t, c, 2*time.Second)
			require.NotNil(t, got, "client %d", i)
			assert.Equal(t, msg.JobID, got.JobID)
		}
		for i := range 10 {
			require.NoError(t, hub.BroadcastProgress(&ws.ProgressMessage{JobID: "ordering-test", FileIndex: i, Status: "processing", Progress: float64(i * 10)}))
			time.Sleep(10 * time.Millisecond)
		}
		for i := range 10 {
			got := readWS(t, clients[0], 2*time.Second)
			require.NotNil(t, got)
			assert.Equal(t, []any{i, float64(i * 10)}, []any{got.FileIndex, got.Progress})
		}
		require.NoError(t, clients[0].Close())
		for _, c := range clients[1:] {
			require.NoError(t, sendClose(c))
			_ = c.Close()
		}
		time.Sleep(150 * time.Millisecond)
		assert.NoError(t, hub.BroadcastProgress(&ws.ProgressMessage{JobID: "post-disconnect", Status: "testing"}))
	})
	t.Run("concurrent connections and thread safety", func(t *testing.T) {
		defer goleak.VerifyNone(t, ignoreDB)
		hub := ws.NewHub()
		defer runHubWithCleanup(t, hub)()
		srv := createTestServer(hub)
		defer srv.Close()
		var wg sync.WaitGroup
		for i := range 15 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				c := connectWS(t, srv.URL)
				time.Sleep(10 * time.Millisecond)
				for j := range 5 {
					assert.NoError(t, hub.BroadcastProgress(&ws.ProgressMessage{JobID: "thread-safety", Status: "testing", Progress: float64(id*5 + j)}))
				}
				_ = c.Close()
			}(i)
		}
		wg.Wait()
		time.Sleep(200 * time.Millisecond)
	})
}

func TestHandleWebSocket_RejectedByStoppedHubClosesConnWithoutGoroutineLeak(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	hub := ws.NewHub()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { hub.Run(ctx); close(done) }()
	cancel()
	<-done
	srv := createTestServer(hub)
	defer srv.Close()
	conn := connectWS(t, srv.URL)
	defer func() { _ = conn.Close() }()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(2*time.Second)))
	_, _, err := conn.ReadMessage()
	require.Error(t, err)
}
