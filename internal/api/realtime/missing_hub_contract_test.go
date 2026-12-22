package realtime_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/realtime"
	"github.com/stretchr/testify/require"
)

func TestStandaloneRoutesRejectUpgradeBeforeHubInitialization(t *testing.T) {
	rt := core.NewAPIRuntime(&core.APIDeps{})
	t.Cleanup(rt.Shutdown)
	rt.InitAPIConfig()
	runtime := rt.EnsureRuntime()
	require.Nil(t, runtime.WebSocketHub())
	originChecks := 0
	runtime.SetWebSocketUpgrader(websocket.Upgrader{CheckOrigin: func(*http.Request) bool { originChecks++; return true }})

	r := gin.New()
	authCalls := 0
	realtime.RegisterRoutes(r, rt, func(c *gin.Context) { authCalls++; c.Next() })
	req := httptest.NewRequest(http.MethodGet, "/ws/progress", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	require.Equal(t, 1, authCalls)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.JSONEq(t, `{"error":"websocket hub unavailable"}`, rec.Body.String())
	require.Empty(t, rec.Header().Get("Upgrade"))
	require.Empty(t, rec.Header().Get("Sec-WebSocket-Accept"))
	require.Zero(t, originChecks)
	require.Nil(t, runtime.WebSocketHub())
}
