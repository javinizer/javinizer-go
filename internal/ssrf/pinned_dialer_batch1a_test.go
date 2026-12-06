package ssrf

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPinnedDialer_AndEnvHelpers(t *testing.T) {
	t.Run("ProxyTrustedCIDRsFromEnv parses valid and invalid entries", func(t *testing.T) {
		t.Setenv(ProxyTrustedCIDRsEnv, "127.0.0.1/32, not-a-cidr, 10.0.0.1")
		cidrs, invalid := ProxyTrustedCIDRsFromEnv()
		require.Len(t, cidrs, 2)
		assert.Equal(t, []string{"not-a-cidr"}, invalid)
	})

	t.Run("NewSSRFSafeClientWithTransport installs redirect protection", func(t *testing.T) {
		tr := &http.Transport{}
		client := NewSSRFSafeClientWithTransport(tr, 5*time.Second)
		require.Equal(t, tr, client.Transport)
		require.Equal(t, 5*time.Second, client.Timeout)
		require.NotNil(t, client.CheckRedirect)
	})

	t.Run("PinnedDialer blocks loopback by default and allows when in CIDR", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer func() { _ = ln.Close() }()

		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				_ = conn.Close()
			}
		}()

		blocked := NewPinnedDialer(nil, 0)
		conn, err := blocked.Dial("tcp", ln.Addr().String())
		require.Error(t, err)
		assert.Nil(t, conn)
		assert.Contains(t, err.Error(), "SSRF blocked")

		_, loopNet, err := net.ParseCIDR("127.0.0.1/32")
		require.NoError(t, err)
		allowed := NewPinnedDialer([]*net.IPNet{nil, loopNet}, 5*time.Second)

		conn, err = allowed.Dial("tcp", ln.Addr().String())
		require.NoError(t, err)
		_ = conn.Close()

		conn, err = allowed.DialContext(context.Background(), "tcp", ln.Addr().String())
		require.NoError(t, err)
		_ = conn.Close()
	})
}
