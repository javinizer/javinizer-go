package realtime

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"

	"github.com/javinizer/javinizer-go/internal/api/core"
	ws "github.com/javinizer/javinizer-go/internal/websocket"
)

func TestHandleWebSocket_RejectedByStoppedHubClosesConnWithoutGoroutineLeak(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

	gin.SetMode(gin.TestMode)
	hub := ws.NewHub()
	ctx, cancel := context.WithCancel(context.Background())
	hubDone := make(chan struct{})
	go func() {
		hub.Run(ctx)
		close(hubDone)
	}()
	cancel()
	<-hubDone

	rs := core.NewRuntimeState()
	rs.SetWebSocketHubForTesting(hub)
	rs.SetWebSocketUpgraderForTesting(websocket.Upgrader{
		CheckOrigin: func(_ *http.Request) bool { return true },
	})
	rt := core.NewAPIRuntime(&core.APIDeps{})
	rt.Runtime = rs

	router := gin.New()
	router.GET("/ws/progress", handleWebSocket(rt))

	server := httptest.NewServer(router)
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/progress"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	require.NoError(t, conn.SetReadDeadline(time.Now().Add(2*time.Second)))
	_, _, readErr := conn.ReadMessage()
	require.Error(t, readErr)
}
