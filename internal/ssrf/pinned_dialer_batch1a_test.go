package ssrf

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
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

func generateTestCert(t *testing.T, dnsName string) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: dnsName},
		DNSNames:     []string{dnsName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	parsed, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, parsed
}

type writeFailConn struct {
	net.Conn
}

func (writeFailConn) Write([]byte) (int, error) {
	return 0, errors.New("write failed")
}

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

	t.Run("pins HTTP targets and separates HTTPS proxy vs destination TLS server names", func(t *testing.T) {
		t.Cleanup(SetLookupIPForTest(func(host string) ([]net.IP, error) {
			switch host {
			case "public.example", "localhost":
				return []net.IP{net.ParseIP("93.184.216.34")}, nil
			case "private.example":
				return []net.IP{net.ParseIP("127.0.0.1")}, nil
			default:
				return nil, errors.New("unexpected lookup")
			}
		}))

		var seenHTTPURL string
		var seenHTTPAuth string
		httpProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seenHTTPURL = r.URL.String()
			seenHTTPAuth = r.Header.Get("Proxy-Authorization")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}))
		defer httpProxy.Close()

		proxyURL, err := url.Parse(httpProxy.URL)
		require.NoError(t, err)
		proxyURL.User = url.UserPassword("puser", "ppass")

		var gotReq *http.Request
		var gotDialTLS func(context.Context, string, string) (net.Conn, error)
		var rtErr error
		tr := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
		wrapped := NewPinnedProxyRoundTripper(tr, nil).(*pinnedProxyRoundTripper)
		wrapped.roundTrip = func(used *http.Transport, req *http.Request) (*http.Response, error) {
			gotReq = req
			gotDialTLS = used.DialTLSContext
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
		assert.Equal(t, "http://93.184.216.34:80/img.jpg", seenHTTPURL)
		assert.NotEmpty(t, seenHTTPAuth)

		socksProxyURL, err := url.Parse("socks5h://127.0.0.1:1080")
		require.NoError(t, err)
		tr.Proxy = http.ProxyURL(socksProxyURL)
		_, err = wrapped.RoundTrip(req)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unsupported proxy scheme")
		tr.Proxy = http.ProxyURL(proxyURL)

		reqHTTPS, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://public.example/img.jpg", nil)
		require.NoError(t, err)
		resp, err = wrapped.RoundTrip(reqHTTPS)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, "public.example", gotReq.URL.Host)
		require.NotNil(t, gotDialTLS)

		rtErr = errors.New("dial failed")
		resp, err = wrapped.RoundTrip(reqHTTPS)
		require.Error(t, err)
		assert.Nil(t, resp)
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
		assert.Equal(t, "http://127.0.0.1:80/pinned", seenURL)
	})

	t.Run("HTTP proxy round-trip handles dial, write, read, and cancellation failures", func(t *testing.T) {
		t.Cleanup(SetLookupIPForTest(func(string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		}))

		proxyURL, err := url.Parse("http://127.0.0.1:8080")
		require.NoError(t, err)
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://public.example/img.jpg", nil)
		require.NoError(t, err)

		trDialFail := &http.Transport{
			Proxy: http.ProxyURL(proxyURL),
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				return nil, errors.New("dial boom")
			},
		}
		_, err = NewPinnedProxyRoundTripper(trDialFail, nil).RoundTrip(req)
		require.ErrorContains(t, err, "dial boom")

		trWriteFail := &http.Transport{
			Proxy: http.ProxyURL(proxyURL),
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				c1, c2 := net.Pipe()
				_ = c1.Close()
				_ = c2.Close()
				return c1, nil
			},
		}
		_, err = NewPinnedProxyRoundTripper(trWriteFail, nil).RoundTrip(req)
		require.Error(t, err)

		eofLn, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer func() { _ = eofLn.Close() }()
		go func() {
			if c, aerr := eofLn.Accept(); aerr == nil {
				_ = c.Close()
			}
		}()
		eofProxyURL, err := url.Parse("http://" + eofLn.Addr().String())
		require.NoError(t, err)
		_, err = NewPinnedProxyRoundTripper(&http.Transport{Proxy: http.ProxyURL(eofProxyURL)}, nil).RoundTrip(req)
		require.Error(t, err)

		stallLn, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		acceptDone := make(chan struct{})
		accepted := make(chan net.Conn, 4)
		go func() {
			defer close(acceptDone)
			for {
				c, aerr := stallLn.Accept()
				if aerr != nil {
					return
				}
				accepted <- c
			}
		}()
		t.Cleanup(func() {
			_ = stallLn.Close()
			<-acceptDone
			close(accepted)
			for c := range accepted {
				_ = c.Close()
			}
		})

		stallHTTPProxyURL, err := url.Parse("http://" + stallLn.Addr().String())
		require.NoError(t, err)
		cancelCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer cancel()
		cancelReq, err := http.NewRequestWithContext(cancelCtx, http.MethodGet, "http://public.example/stall", nil)
		require.NoError(t, err)
		_, err = NewPinnedProxyRoundTripper(&http.Transport{Proxy: http.ProxyURL(stallHTTPProxyURL)}, nil).RoundTrip(cancelReq)
		require.Error(t, err)

		stallHTTPSProxyURL, err := url.Parse("https://" + stallLn.Addr().String())
		require.NoError(t, err)
		tlsCancelCtx, tlsCancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer tlsCancel()
		_, err = dialHTTPSViaProxy(tlsCancelCtx, &http.Transport{TLSHandshakeTimeout: 50 * time.Millisecond}, stallHTTPSProxyURL, "93.184.216.34:443", "public.example")
		require.Error(t, err)
	})

	t.Run("HTTPS proxy and HTTPS destination verify separate TLS server names end-to-end", func(t *testing.T) {
		proxyCert, proxyX509 := generateTestCert(t, "proxy.local")
		targetCert, targetX509 := generateTestCert(t, "localhost")
		roots := x509.NewCertPool()
		roots.AddCert(proxyX509)
		roots.AddCert(targetX509)

		var seenConnectHost, seenProxyAuth, seenOuterSNI, seenInnerSNI string
		ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
			Certificates: []tls.Certificate{proxyCert},
			GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
				seenOuterSNI = hello.ServerName
				return nil, nil
			},
		})
		require.NoError(t, err)
		defer func() { _ = ln.Close() }()

		go func() {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			br := bufio.NewReader(conn)
			req, err := http.ReadRequest(br)
			if err != nil {
				return
			}
			seenConnectHost = req.Host
			seenProxyAuth = req.Header.Get("Proxy-Authorization")
			_, _ = conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))

			innerSrv := tls.Server(conn, &tls.Config{
				Certificates: []tls.Certificate{targetCert},
				GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
					seenInnerSNI = hello.ServerName
					return nil, nil
				},
			})
			if err := innerSrv.Handshake(); err != nil {
				return
			}
			innerReq, err := http.ReadRequest(bufio.NewReader(innerSrv))
			if err != nil {
				return
			}
			_ = innerReq.Body.Close()
			_, _ = innerSrv.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"))
		}()

		t.Cleanup(SetLookupIPForTest(func(host string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		}))

		_, port, err := net.SplitHostPort(ln.Addr().String())
		require.NoError(t, err)
		proxyURL, err := url.Parse("https://alice:secret@proxy.local:" + port)
		require.NoError(t, err)

		tr := &http.Transport{
			Proxy:           http.ProxyURL(proxyURL),
			TLSClientConfig: &tls.Config{RootCAs: roots},
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, ln.Addr().String())
			},
		}
		defer tr.CloseIdleConnections()

		rt := NewPinnedProxyRoundTripper(tr, nil)
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://localhost/image.jpg", nil)
		require.NoError(t, err)
		resp, err := rt.RoundTrip(req)
		require.NoError(t, err)
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())

		assert.Equal(t, "ok", string(body))
		assert.Equal(t, "proxy.local", seenOuterSNI)
		assert.Equal(t, "localhost", seenInnerSNI)
		assert.Equal(t, "93.184.216.34:443", seenConnectHost)
		assert.NotEmpty(t, seenProxyAuth)
	})

	t.Run("dialHTTPSViaProxy error paths and default ports", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		httpProxyNoPort, _ := url.Parse("http://127.0.0.1")
		_, err := dialHTTPSViaProxy(ctx, &http.Transport{}, httpProxyNoPort, "93.184.216.34:443", "target.test")
		require.Error(t, err)

		httpsProxyNoPort, _ := url.Parse("https://127.0.0.1")
		_, err = dialHTTPSViaProxy(ctx, &http.Transport{}, httpsProxyNoPort, "93.184.216.34:443", "target.test")
		require.Error(t, err)

		baseWithPipe := func(serverFn func(net.Conn)) *http.Transport {
			return &http.Transport{
				DialContext: func(context.Context, string, string) (net.Conn, error) {
					c, s := net.Pipe()
					go func() {
						defer func() { _ = s.Close() }()
						serverFn(s)
					}()
					return c, nil
				},
			}
		}

		_, err = dialHTTPSViaProxy(context.Background(), baseWithPipe(func(s net.Conn) {
			buf := make([]byte, 2048)
			_, _ = s.Read(buf)
			_, _ = s.Write([]byte("not-tls"))
		}), httpsProxyNoPort, "93.184.216.34:443", "target.test")
		require.Error(t, err)

		writeFailBase := &http.Transport{
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				c, s := net.Pipe()
				_ = s.Close()
				return writeFailConn{Conn: c}, nil
			},
		}
		_, err = dialHTTPSViaProxy(context.Background(), writeFailBase, httpProxyNoPort, "93.184.216.34:443", "target.test")
		require.Error(t, err)

		_, err = dialHTTPSViaProxy(context.Background(), baseWithPipe(func(s net.Conn) {
			_, _ = http.ReadRequest(bufio.NewReader(s))
			_, _ = s.Write([]byte("GARBAGE\r\n\r\n"))
		}), httpProxyNoPort, "93.184.216.34:443", "target.test")
		require.Error(t, err)

		_, err = dialHTTPSViaProxy(context.Background(), baseWithPipe(func(s net.Conn) {
			_, _ = http.ReadRequest(bufio.NewReader(s))
			_, _ = s.Write([]byte("HTTP/1.1 403 Forbidden\r\n\r\n"))
		}), httpProxyNoPort, "93.184.216.34:443", "target.test")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "403 Forbidden")

		_, err = dialHTTPSViaProxy(context.Background(), baseWithPipe(func(s net.Conn) {
			_, _ = http.ReadRequest(bufio.NewReader(s))
			_, _ = s.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
			buf := make([]byte, 2048)
			_, _ = s.Read(buf)
			_, _ = s.Write([]byte("not-inner-tls"))
		}), httpProxyNoPort, "93.184.216.34:443", "target.test")
		require.Error(t, err)

		stalledCtx, stalledCancel := context.WithCancel(context.Background())
		reqReceived := make(chan struct{})
		stalledBase := baseWithPipe(func(s net.Conn) {
			_, _ = http.ReadRequest(bufio.NewReader(s))
			close(reqReceived)
			_, _ = io.Copy(io.Discard, s)
		})
		stalledBase.TLSHandshakeTimeout = 5 * time.Second
		go func() {
			<-reqReceived
			stalledCancel()
		}()
		_, err = dialHTTPSViaProxy(stalledCtx, stalledBase, httpProxyNoPort, "93.184.216.34:443", "target.test")
		require.Error(t, err)
	})

	t.Run("early close of stalled chunked HTTP proxy response does not block", func(t *testing.T) {
		t.Cleanup(SetLookupIPForTest(func(string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		}))

		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer func() { _ = ln.Close() }()

		releaseServer := make(chan struct{})
		serverDone := make(chan struct{})
		go func() {
			defer close(serverDone)
			conn, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			_, _ = http.ReadRequest(bufio.NewReader(conn))
			_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nhello\r\n"))
			<-releaseServer
		}()
		defer func() {
			close(releaseServer)
			<-serverDone
		}()

		proxyURL, err := url.Parse("http://" + ln.Addr().String())
		require.NoError(t, err)
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://public.example/stream", nil)
		require.NoError(t, err)

		resp, err := NewPinnedProxyRoundTripper(&http.Transport{Proxy: http.ProxyURL(proxyURL)}, nil).RoundTrip(req)
		require.NoError(t, err)

		buf := make([]byte, 5)
		_, err = io.ReadFull(resp.Body, buf)
		require.NoError(t, err)
		assert.Equal(t, "hello", string(buf))

		closeDone := make(chan error, 1)
		go func() {
			closeDone <- resp.Body.Close()
		}()

		select {
		case <-closeDone:
		case <-time.After(500 * time.Millisecond):
			t.Fatal("resp.Body.Close blocked waiting to drain stalled chunked HTTP proxy response")
		}
	})

	t.Run("HTTP proxy preserves query string once and skips 1xx informational responses", func(t *testing.T) {
		t.Cleanup(SetLookupIPForTest(func(string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		}))

		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer func() { _ = ln.Close() }()

		seenURI := make(chan string, 1)
		go func() {
			conn, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			req, rerr := http.ReadRequest(bufio.NewReader(conn))
			if rerr == nil {
				seenURI <- req.RequestURI
			}
			_, _ = conn.Write([]byte("HTTP/1.1 103 Early Hints\r\nLink: </preload.jpg>; rel=preload\r\n\r\nHTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\ndone"))
		}()

		proxyURL, err := url.Parse("http://" + ln.Addr().String())
		require.NoError(t, err)
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://public.example/img.jpg?token=abc&sig=1", nil)
		require.NoError(t, err)

		resp, err := NewPinnedProxyRoundTripper(&http.Transport{Proxy: http.ProxyURL(proxyURL)}, nil).RoundTrip(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "done", string(body))
		assert.Equal(t, "http://93.184.216.34:80/img.jpg?token=abc&sig=1", <-seenURI)
	})

	t.Run("HTTP proxy enforces MaxResponseHeaderBytes without limiting response body", func(t *testing.T) {
		t.Cleanup(SetLookupIPForTest(func(string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		}))

		serveRaw := func(raw string) *url.URL {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			t.Cleanup(func() { _ = ln.Close() })
			go func() {
				conn, aerr := ln.Accept()
				if aerr != nil {
					return
				}
				defer func() { _ = conn.Close() }()
				_, _ = http.ReadRequest(bufio.NewReader(conn))
				_, _ = conn.Write([]byte(raw))
			}()
			u, err := url.Parse("http://" + ln.Addr().String())
			require.NoError(t, err)
			return u
		}

		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://public.example/img.jpg", nil)
		require.NoError(t, err)

		oversizedHeaderProxy := serveRaw("HTTP/1.1 200 OK\r\nX-Big: " + strings.Repeat("a", 512) + "\r\nContent-Length: 2\r\n\r\nok")
		_, err = NewPinnedProxyRoundTripper(&http.Transport{
			Proxy:                  http.ProxyURL(oversizedHeaderProxy),
			MaxResponseHeaderBytes: 256,
		}, nil).RoundTrip(req)
		require.ErrorContains(t, err, "response header exceeded 256 bytes")

		largeBody := strings.Repeat("b", 2048)
		largeBodyProxy := serveRaw("HTTP/1.1 200 OK\r\nContent-Length: 2048\r\n\r\n" + largeBody)
		resp, err := NewPinnedProxyRoundTripper(&http.Transport{
			Proxy:                  http.ProxyURL(largeBodyProxy),
			MaxResponseHeaderBytes: 256,
		}, nil).RoundTrip(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		gotBody, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assert.Equal(t, largeBody, string(gotBody))
	})
}
