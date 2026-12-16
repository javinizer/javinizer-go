package core

import (
	"context"
	"net"
	"net/http"
	"time"
)

func applyTransportHeaderTimeout(t *http.Transport, idleTimeout time.Duration) {
	if t == nil || idleTimeout <= 0 {
		return
	}
	t.ResponseHeaderTimeout = idleTimeout
	t.TLSHandshakeTimeout = idleTimeout
	origDial := t.DialContext
	t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialCtx, cancel := context.WithTimeout(ctx, idleTimeout)
		defer cancel()
		return origDial(dialCtx, network, addr)
	}
}
