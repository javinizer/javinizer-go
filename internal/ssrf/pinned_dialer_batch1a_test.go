package ssrf

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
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

func TestPinnedProxyRoundTripper_PinsHTTPAndHTTPSTargets(t *testing.T) {
	t.Run("returns nil or direct transport unchanged", func(t *testing.T) {
		assert.Nil(t, NewPinnedProxyRoundTripper(nil, nil))
		direct := &http.Transport{}
		assert.Same(t, direct, NewPinnedProxyRoundTripper(direct, nil))
	})

	t.Run("pins HTTP and HTTPS target IPs, preserves Host and TLS ServerName", func(t *testing.T) {
		t.Cleanup(SetLookupIPForTest(func(host string) ([]net.IP, error) {
			switch host {
			case "public.example":
				return []net.IP{net.ParseIP("93.184.216.34")}, nil
			case "private.example":
				return []net.IP{net.ParseIP("127.0.0.1")}, nil
			default:
				return nil, errors.New("unexpected lookup")
			}
		}))

		proxyURL, err := url.Parse("http://127.0.0.1:8080")
		require.NoError(t, err)

		var gotReq *http.Request
		var gotServerName string
		var rtErr error
		tr := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
		wrapped := NewPinnedProxyRoundTripper(tr, nil).(*pinnedProxyRoundTripper)
		wrapped.roundTrip = func(used *http.Transport, req *http.Request) (*http.Response, error) {
			gotReq = req
			if used.TLSClientConfig != nil {
				gotServerName = used.TLSClientConfig.ServerName
			} else {
				gotServerName = ""
			}
			if rtErr != nil {
				return nil, rtErr
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("ok")),
			}, nil
		}

		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://public.example/img.jpg", nil)
		require.NoError(t, err)
		req.Host = ""
		resp, err := wrapped.RoundTrip(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, "93.184.216.34:80", gotReq.URL.Host)
		assert.Equal(t, "public.example", gotReq.Host)

		reqHTTPS, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://public.example/img.jpg", nil)
		require.NoError(t, err)
		resp, err = wrapped.RoundTrip(reqHTTPS)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, "93.184.216.34:443", gotReq.URL.Host)
		assert.Equal(t, "public.example", gotReq.Host)
		assert.Equal(t, "public.example", gotServerName)

		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS13}
		rtErr = errors.New("dial failed")
		resp, err = wrapped.RoundTrip(reqHTTPS)
		require.Error(t, err)
		assert.Nil(t, resp)
		assert.Equal(t, "public.example", gotServerName)
		rtErr = nil

		reqPriv, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://private.example/secret", nil)
		require.NoError(t, err)
		resp, err = wrapped.RoundTrip(reqPriv)
		require.Error(t, err)
		assert.Nil(t, resp)
		assert.Contains(t, err.Error(), "SSRF blocked")

		reqBadScheme, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "ftp://public.example/file", nil)
		require.NoError(t, err)
		_, err = wrapped.RoundTrip(reqBadScheme)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "non-http(s)")

		reqEmptyHost, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http:///nohost", nil)
		require.NoError(t, err)
		_, err = wrapped.RoundTrip(reqEmptyHost)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "empty hostname")

		tr.Proxy = func(*http.Request) (*url.URL, error) { return nil, errors.New("proxy err") }
		_, err = wrapped.RoundTrip(req)
		require.Error(t, err)

		tr.Proxy = func(*http.Request) (*url.URL, error) { return nil, nil }
		resp, err = wrapped.RoundTrip(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, "public.example", gotReq.URL.Host)
	})

	t.Run("default roundTrip forwards through real HTTP proxy with pinned IP", func(t *testing.T) {
		var seenURL string
		proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seenURL = r.URL.String()
			w.WriteHeader(http.StatusOK)
		}))
		defer proxySrv.Close()

		proxyURL, err := url.Parse(proxySrv.URL)
		require.NoError(t, err)
		_, loopNet, err := net.ParseCIDR("127.0.0.1/32")
		require.NoError(t, err)

		tr := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
		WrapTransportWithAllowedCIDRs(tr, []*net.IPNet{loopNet})
		defer tr.CloseIdleConnections()

		rt := NewPinnedProxyRoundTripper(tr, []*net.IPNet{loopNet})
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://127.0.0.1/pinned", nil)
		require.NoError(t, err)
		resp, err := rt.RoundTrip(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, "http://127.0.0.1/pinned", seenURL)
	})
}
