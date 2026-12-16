package ssrf

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInterleaveAddressFamilies(t *testing.T) {
	v4a := net.ParseIP("93.184.216.34")
	v4b := net.ParseIP("93.184.216.35")
	v6a := net.ParseIP("2001:db8::1")
	v6b := net.ParseIP("2001:db8::2")
	v6c := net.ParseIP("2001:db8::3")

	assert.Equal(t, []net.IP{v6a}, interleaveAddressFamilies([]net.IP{v6a}))
	assert.Equal(t, []net.IP{v6a, v4a}, interleaveAddressFamilies([]net.IP{v6a, v4a}))
	assert.Equal(t, []net.IP{v4a, v4b, v4a}, interleaveAddressFamilies([]net.IP{v4a, v4b, v4a}))
	assert.Equal(t, []net.IP{v6a, v6b, v6c}, interleaveAddressFamilies([]net.IP{v6a, v6b, v6c}))
	assert.Equal(t, []net.IP{v6a, v4a, v6b, v4b, v6c}, interleaveAddressFamilies([]net.IP{v6a, v6b, v6c, v4a, v4b}))
	assert.Equal(t, []net.IP{v4a, v6a, v4b, v6b}, interleaveAddressFamilies([]net.IP{v4a, v4b, v6a, v6b}))
}

func TestPinnedProxyRoundTripper_HTTPSDualStackFailover(t *testing.T) {
	targetSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("dual-stack-ok"))
	}))
	defer targetSrv.Close()
	targetAddr := targetSrv.Listener.Addr().String()
	_, targetPort, err := net.SplitHostPort(targetAddr)
	require.NoError(t, err)

	var mu sync.Mutex
	var connectTargets []string

	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = proxyLn.Close() }()

	go func() {
		for {
			conn, err := proxyLn.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				br := bufio.NewReader(c)
				req, err := http.ReadRequest(br)
				if err != nil || req.Method != http.MethodConnect {
					return
				}
				mu.Lock()
				connectTargets = append(connectTargets, req.Host)
				mu.Unlock()

				host, _, splitErr := net.SplitHostPort(req.Host)
				if splitErr != nil || net.ParseIP(host).To4() == nil {
					_, _ = c.Write([]byte("HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n"))
					return
				}

				upstream, err := net.Dial("tcp", targetAddr)
				if err != nil {
					_, _ = c.Write([]byte("HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n"))
					return
				}
				defer func() { _ = upstream.Close() }()
				_, _ = c.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
				done := make(chan struct{}, 2)
				go func() {
					_, _ = io.Copy(upstream, br)
					done <- struct{}{}
				}()
				go func() {
					_, _ = io.Copy(c, upstream)
					done <- struct{}{}
				}()
				<-done
			}(conn)
		}
	}()

	t.Cleanup(setLookupIPForTest(func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		return []net.IP{
			net.ParseIP("2001:db8::1"),
			net.ParseIP("2001:db8::2"),
			net.ParseIP("93.184.216.34"),
		}, nil
	}))

	_, loopNet, err := net.ParseCIDR("127.0.0.1/32")
	require.NoError(t, err)
	proxyURL, err := url.Parse("http://" + proxyLn.Addr().String())
	require.NoError(t, err)

	tr := &http.Transport{
		Proxy:           http.ProxyURL(proxyURL),
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}
	WrapTransportWithAllowedCIDRs(tr, []*net.IPNet{loopNet}, 5*time.Second)
	defer tr.CloseIdleConnections()

	client := NewSSRFSafeClientWithRoundTripper(NewPinnedProxyRoundTripper(tr, nil), 5*time.Second)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://awsimgsrc.dmm.com:"+targetPort+"/test.jpg", nil)
	require.NoError(t, err)

	resp, err := client.Do(req)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "dual-stack-ok", string(body))

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []string{
		net.JoinHostPort("2001:db8::1", targetPort),
		net.JoinHostPort("93.184.216.34", targetPort),
	}, connectTargets)
}

func TestDialHTTPSViaProxyAddrs_CanceledAndAllFail(t *testing.T) {
	proxyURL, err := url.Parse("http://127.0.0.1:8080")
	require.NoError(t, err)

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = dialHTTPSViaProxyAddrs(canceledCtx, &http.Transport{}, proxyURL, []net.IP{net.ParseIP("93.184.216.34")}, "443", "example.com")
	require.ErrorIs(t, err, context.Canceled)

	var attempts int
	base := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			attempts++
			return nil, errors.New("proxy unreachable")
		},
	}
	ctx, deadlineCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer deadlineCancel()
	_, err = dialHTTPSViaProxyAddrs(ctx, base, proxyURL, []net.IP{net.ParseIP("2001:db8::1"), net.ParseIP("93.184.216.34")}, "443", "example.com")
	require.ErrorContains(t, err, "proxy unreachable")
	assert.Equal(t, 2, attempts)
}

func TestPinnedDialerWithTimeout_TCPInterleavesDualStack(t *testing.T) {
	t.Cleanup(setLookupIPForTest(func(string) ([]net.IP, error) {
		return []net.IP{
			net.ParseIP("2001:db8::1"),
			net.ParseIP("2001:db8::2"),
			net.ParseIP("93.184.216.34"),
		}, nil
	}))

	clientConn, serverConn := net.Pipe()
	defer func() { _ = clientConn.Close() }()
	defer func() { _ = serverConn.Close() }()

	var dialed []string
	tr := &http.Transport{
		DialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
			dialed = append(dialed, addr)
			if len(dialed) == 1 {
				return nil, errors.New("ipv6 unreachable")
			}
			return clientConn, nil
		},
	}
	WrapTransportWithSSRFCheck(tr, 5*time.Second)
	conn, err := tr.DialContext(context.Background(), "tcp", "dualstack.test:443")
	require.NoError(t, err)
	assert.Equal(t, clientConn, conn)
	assert.True(t, reflect.DeepEqual([]string{"[2001:db8::1]:443", "93.184.216.34:443"}, dialed), "got %v", dialed)
}
