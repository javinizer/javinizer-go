package desktop

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/gorilla/websocket"
)

func desktopWSUpgrader() websocket.Upgrader {
	return websocket.Upgrader{
		CheckOrigin: checkDesktopWSOrigin,
	}
}

func checkDesktopWSOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if strings.EqualFold(u.Scheme, "wails") {
		return true
	}
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1", "wails.localhost":
		return true
	}
	return false
}
