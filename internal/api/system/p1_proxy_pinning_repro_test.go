package system

import (
	"bufio"
	"context"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ssrf"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDirectProxy_PinsTargetIPOnHTTPProxyAndBlocksSocks5hPrivateTarget(t *testing.T) {
	t.Run("HTTP proxy receives pinned target IP and original Host header", func(t *testing.T) {
		t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.0/8")
		t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
			if ip := net.ParseIP(host); ip != nil {
				return []net.IP{ip}, nil
			}
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		}))

		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer func() { _ = ln.Close() }()

		var mu sync.Mutex
		var gotReqLine string
		var gotHostHeader string
		done := make(chan struct{})
		go func() {
			defer close(done)
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			br := bufio.NewReader(conn)
			reqLine, _ := br.ReadString('\n')
			var hostHdr string
			for {
				line, rdErr := br.ReadString('\n')
				if rdErr != nil || line == "\r\n" || line == "\n" {
					break
				}
				if strings.HasPrefix(strings.ToLower(line), "host:") {
					hostHdr = strings.TrimSpace(line[len("host:"):])
				}
			}
			mu.Lock()
			gotReqLine = strings.TrimSpace(reqLine)
			gotHostHeader = hostHdr
			mu.Unlock()
			_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"))
		}()

		res := TestDirectProxy(context.Background(), "http://localhost:8080/ip", &models.ProxyProfile{URL: "http://" + ln.Addr().String()}, "")
		<-done
		require.True(t, res.Success, res.Message)

		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, "GET http://93.184.216.34:8080/ip HTTP/1.1", gotReqLine, "HTTP proxy must receive pinned IP, not unpinned hostname")
		assert.Equal(t, "localhost:8080", gotHostHeader, "original Host header must be preserved on the wire")
	})

	t.Run("socks5h blocks private target even when proxy CIDR is trusted", func(t *testing.T) {
		t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.0/8")
		res := TestDirectProxy(context.Background(), "http://127.0.0.1:8080/internal", &models.ProxyProfile{URL: "socks5h://127.0.0.1:1080"}, "")
		require.False(t, res.Success)
		assert.Contains(t, res.Message, "SSRF blocked")
	})
}
