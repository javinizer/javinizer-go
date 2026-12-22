package realtime

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/logging"
	ws "github.com/javinizer/javinizer-go/internal/websocket"
)

// @Router /ws/progress [get]
// @Summary WebSocket progress updates
// @Description WebSocket endpoint for real-time progress updates during batch operations. Connect to receive streaming updates for batch scrape jobs, file organization, and downloads. Message format: JSON with job_id, type (progress/complete/error/cancelled), file, progress (0.0-1.0), message, and bytes_processed fields.
// @Tags realtime
// @Success 101
// @Failure 400 {object} map[string]string
// @Failure 500 {object} map[string]string
func handleWebSocket(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		var runtime *core.RuntimeState
		var wsHub *ws.Hub
		if rt != nil {
			if runtime = rt.GetRuntime(); runtime != nil {
				wsHub = runtime.WebSocketHub()
			}
		}
		if wsHub == nil {
			core.WriteError(c, http.StatusServiceUnavailable, "websocket hub unavailable")
			return
		}

		upgrader := runtime.WebSocketUpgrader()
		if upgrader.Error == nil {
			const upgradeHeader = "Upgrade"
			previousUpgrade, hadUpgrade := c.Writer.Header()[upgradeHeader]
			upgrader.Error = func(w http.ResponseWriter, _ *http.Request, status int, _ error) {
				if status == http.StatusUpgradeRequired {
					if hadUpgrade {
						w.Header()[upgradeHeader] = previousUpgrade
					} else {
						w.Header().Del(upgradeHeader)
					}
					status = http.StatusBadRequest
				}
				w.Header().Set("Sec-WebSocket-Version", "13")
				http.Error(w, http.StatusText(status), status)
			}
		}
		conn, err := upgrader.Upgrade(c.Writer, c.Request, nil)
		if err != nil {
			logging.Errorf("Failed to upgrade to websocket: %v", err)
			return
		}

		client := ws.NewClient(conn)
		if !wsHub.Register(client) {
			_ = conn.Close()
			return
		}

		go client.WritePump()
		go client.ReadPump(wsHub)
	}
}
