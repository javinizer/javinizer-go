package testkit_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/realtime"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	ws "github.com/javinizer/javinizer-go/internal/websocket"
	"github.com/stretchr/testify/require"
)

func TestCreatedDepsWebSocketAllowsTestOriginAndClosesOwnedResources(t *testing.T) {
	var deps *core.APIDeps
	t.Run("owner", func(t *testing.T) {
		deps = testkit.CreateTestDeps(t, config.DefaultConfig(nil, nil), "")
		rt := testkit.GetTestRuntime(deps)
		serverCtx := rt.ServerCtx()
		r := gin.New()
		realtime.RegisterRoutes(r, rt, func(c *gin.Context) { c.Next() })
		srv := httptest.NewServer(r)
		t.Cleanup(srv.Close)

		dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
		conn, resp, err := dialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ws/progress", http.Header{"Origin": {"https://fixture.example.invalid"}})
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close() })
		require.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)
		deadline := time.Now().Add(5 * time.Second)
		require.NoError(t, conn.SetReadDeadline(deadline))
		pong := make(chan string, 1)
		conn.SetPongHandler(func(p string) error { pong <- p; return nil })
		type received struct {
			msg ws.ProgressMessage
			err error
		}
		result, joined := make(chan received, 1), make(chan struct{})
		go func() {
			defer close(joined)
			var m ws.ProgressMessage
			err := conn.ReadJSON(&m)
			result <- received{m, err}
		}()
		t.Cleanup(func() {
			_ = conn.Close()
			select {
			case <-joined:
			case <-time.After(5 * time.Second):
				t.Error("WebSocket reader did not stop")
			}
		})
		require.NoError(t, conn.WriteControl(websocket.PingMessage, []byte("fixture-ready"), deadline))
		select {
		case p := <-pong:
			require.Equal(t, "fixture-ready", p)
		case <-time.After(5 * time.Second):
			t.Fatal("fixture did not answer readiness ping")
		}
		want := ws.ProgressMessage{JobID: "fixture-job", FilePath: "owned.mp4", Progress: 50, Message: "fixture progress"}
		ticker := time.NewTicker(10 * time.Millisecond)
		timer := time.NewTimer(5 * time.Second)
		t.Cleanup(ticker.Stop)
		t.Cleanup(func() { timer.Stop() })
		for delivered := false; !delivered; {
			select {
			case <-ticker.C:
				require.NoError(t, rt.GetRuntime().WebSocketHub().BroadcastProgress(&want))
			case got := <-result:
				require.NoError(t, got.err)
				require.Equal(t, want, got.msg)
				delivered = true
			case <-timer.C:
				t.Fatal("fixture did not deliver progress")
			}
		}
		ticker.Stop()
		timer.Stop()
		<-joined
		testkit.CleanupTestRuntime(t, deps)
		require.ErrorIs(t, serverCtx.Err(), context.Canceled)
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
		for {
			if _, _, err = conn.ReadMessage(); err != nil {
				break
			}
		}
		var closeErr *websocket.CloseError
		require.ErrorAs(t, err, &closeErr)
	})
	require.NotNil(t, deps)
	_, err := deps.Repos.MovieRepo.FindByID(context.Background(), "fixture-missing")
	require.ErrorContains(t, err, "database is closed")
}
