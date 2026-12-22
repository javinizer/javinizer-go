package metadatafetch

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/proxy"
)

func TestDirectPinningAndDefaultResolverRejectsLoopback(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://secret:password@localhost:3128")
	t.Setenv("HTTPS_PROXY", "http://secret:password@localhost:3128")
	t.Setenv("ALL_PROXY", "socks5://secret:password@localhost:1080")
	c := testClient(t)
	c.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		assert.Equal(t, "tcp", network)
		assert.Equal(t, "203.0.113.17:80", addr)
		_, ok := ctx.Deadline()
		assert.True(t, ok)
		return dialHTTP(t, func(req *http.Request, conn net.Conn) {
			assert.Equal(t, "localhost", req.Host)
			assert.Empty(t, req.Header.Get("Proxy-Authorization"))
			_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
		})(ctx, network, addr)
	}
	res, err := c.Fetch(t.Context(), "http://localhost/metadata?token=secret")
	require.NoError(t, err)
	assert.Equal(t, "ok", string(res.Bytes))

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("blocked"))
	}))
	defer srv.Close()
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	require.NoError(t, err)
	realClient, err := New(testOptions())
	require.NoError(t, err)
	res, err = realClient.Fetch(t.Context(), "http://"+net.JoinHostPort("localhost", port)+"/")
	require.ErrorIs(t, err, ErrTarget)
	zeroResult(t, res)
	assert.Zero(t, hits.Load())
}

func TestTLSVerificationAndRawConnectionClose(t *testing.T) {
	for _, mode := range []string{"trusted", "wrong-host", "untrusted"} {
		name := "localhost"
		if mode == "wrong-host" {
			name = "different.test"
		}
		key, der, _ := newSelfSignedCert(t, name)
		var reqs atomic.Int32
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqs.Add(1)
			assert.Equal(t, "localhost", r.TLS.ServerName)
			_, _ = io.WriteString(w, "tls")
		}))
		srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
		srv.StartTLS()
		c := testClient(t)
		if mode != "untrusted" {
			c.rootCAs = x509.NewCertPool()
			c.rootCAs.AddCert(srv.Certificate())
		}
		c.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			assert.Equal(t, "203.0.113.17:443", addr)
			return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
		}
		res, err := c.Fetch(t.Context(), "https://localhost/")
		srv.Close()
		if mode == "trusted" {
			require.NoError(t, err)
			assert.Equal(t, "tls", string(res.Bytes))
			assert.Equal(t, int32(1), reqs.Load())
		} else {
			require.Error(t, err)
			zeroResult(t, res)
			assert.Zero(t, reqs.Load())
		}
	}

	for _, status := range []string{"200 OK", "500 Error"} {
		key, der, cert := newSelfSignedCert(t, "localhost")
		c := testClient(t, func(o *Options) { o.Limits.RequestTimeout, o.Limits.MaxConcurrent = 100*time.Millisecond, 1 })
		c.rootCAs = x509.NewCertPool()
		c.rootCAs.AddCert(cert)
		closed, written := make(chan struct{}), make(chan struct{})
		c.dial = func(context.Context, string, string) (net.Conn, error) {
			raw := pipeResponse(t, func(raw net.Conn) {
				srv := tls.Server(raw, &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12})
				if srv.HandshakeContext(t.Context()) != nil {
					return
				}
				if _, err := http.ReadRequest(bufio.NewReader(srv)); err != nil {
					return
				}
				<-written
				body := "HTTP/1.1 500 Error\r\nConnection: keep-alive\r\nContent-Length: 200000\r\n\r\n"
				if status == "200 OK" {
					body = "HTTP/1.1 200 OK\r\nConnection: keep-alive\r\nContent-Length: 2\r\n\r\nok"
				}
				_, _ = io.WriteString(srv, body+strings.Repeat("x", 200000))
			})
			return &closeObservedConn{Conn: raw, closed: closed}, nil
		}
		ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{WroteRequest: func(httptrace.WroteRequestInfo) { close(written) }})
		res, err := c.Fetch(ctx, "https://localhost/")
		if status == "200 OK" {
			require.NoError(t, err)
			assert.Equal(t, "ok", string(res.Bytes))
		} else {
			require.ErrorIs(t, err, ErrResponse)
			zeroResult(t, res)
		}
		<-closed
		assert.Empty(t, c.slots)
	}
}

type nonContextDialer struct{}

func (nonContextDialer) Dial(string, string) (net.Conn, error) { return nil, errors.New("unused") }

func TestSOCKS5PinningPolicyAndFailClosed(t *testing.T) {
	socksOpt := func(o *Options) { o.Route, o.ProxyURL = SOCKS5, "socks5://user:password@proxy.test:1080" }
	readN := func(r io.Reader, n int) []byte { b := make([]byte, n); _, _ = io.ReadFull(r, b); return b }

	for _, ip := range []string{"203.0.113.17", "2001:db8::17"} {
		c := testClient(t, socksOpt)
		var mu sync.Mutex
		var lookups []string
		c.resolve = func(_ context.Context, host string) ([]net.IP, error) {
			mu.Lock()
			lookups = append(lookups, host)
			mu.Unlock()
			if host == "localhost" {
				return []net.IP{net.ParseIP(ip)}, nil
			}
			return []net.IP{net.ParseIP("203.0.113.99")}, nil
		}
		c.dial = func(_ context.Context, network, addr string) (net.Conn, error) {
			assert.Equal(t, "tcp/203.0.113.99:1080", network+"/"+addr)
			return pipeResponse(t, func(conn net.Conn) {
				readN(conn, int(readN(conn, 2)[1]))
				_, _ = conn.Write([]byte{5, 2})
				u := readN(conn, int(readN(conn, 2)[1]))
				p := readN(conn, int(readN(conn, 1)[0]))
				assert.Equal(t, "user:password", string(u)+":"+string(p))
				_, _ = conn.Write([]byte{1, 0})
				hdr := readN(conn, 4)
				ipLen, atyp := 4, byte(1)
				if net.ParseIP(ip).To4() == nil {
					ipLen, atyp = 16, 4
				}
				assert.Equal(t, []byte{5, 1, 0, atyp}, hdr)
				tgt := readN(conn, ipLen+2)
				assert.True(t, net.IP(tgt[:ipLen]).Equal(net.ParseIP(ip)))
				assert.Equal(t, uint16(80), binary.BigEndian.Uint16(tgt[ipLen:]))
				_, _ = conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
				req, err := http.ReadRequest(bufio.NewReader(conn))
				require.NoError(t, err)
				assert.Equal(t, "localhost", req.Host)
				assert.Empty(t, req.Header.Get("Proxy-Authorization"))
				_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nsocks")
			}), nil
		}
		res, err := c.Fetch(t.Context(), "http://localhost/")
		require.NoError(t, err)
		assert.Equal(t, "socks", string(res.Bytes))
		assert.Equal(t, []string{"localhost", "proxy.test"}, lookups)
	}

	for _, tc := range []struct {
		targetIP, proxyIP string
		wantErr           error
		wantDials         int
	}{
		{"10.0.0.1", "203.0.113.8", ErrTarget, 0},
		{"203.0.113.7", "127.0.0.1", ErrTarget, 0},
		{"203.0.113.7", "203.0.113.8", ErrConnect, 1},
	} {
		c := testClient(t, socksOpt)
		dials := 0
		c.resolve = func(_ context.Context, host string) ([]net.IP, error) {
			if host == "localhost" {
				return []net.IP{net.ParseIP(tc.targetIP)}, nil
			}
			return []net.IP{net.ParseIP(tc.proxyIP)}, nil
		}
		c.dial = func(context.Context, string, string) (net.Conn, error) {
			dials++
			return nil, errors.New("password token=private proxy.test refused")
		}
		res, err := c.Fetch(t.Context(), "http://localhost/?token=private")
		zeroResult(t, res)
		require.ErrorIs(t, err, tc.wantErr)
		assert.Equal(t, tc.wantDials, dials)
		for _, s := range []string{"password", "private", "user", "localhost", "proxy.test"} {
			assert.NotContains(t, fmt.Sprint(err), s)
		}
	}

	orig := socks5Dialer
	t.Cleanup(func() { socks5Dialer = orig })
	for _, tc := range []struct {
		d   proxy.Dialer
		err error
	}{{nil, errors.New("boom")}, {nonContextDialer{}, nil}} {
		socks5Dialer = func(string, string, *proxy.Auth, proxy.Dialer) (proxy.Dialer, error) { return tc.d, tc.err }
		c := testClient(t, func(o *Options) { o.Route, o.ProxyURL = SOCKS5, "socks5://proxy.test:1080" })
		res, err := c.Fetch(t.Context(), "http://localhost/")
		zeroResult(t, res)
		require.ErrorIs(t, err, ErrConnect)
	}
}

func TestTransportFailClosedAndConnectionOwner(t *testing.T) {
	c, err := New(testOptions())
	require.NoError(t, err)
	for _, raw := range []string{"https:///missing-host", "https://example.invalid:", "https://example.invalid:65536"} {
		u, _ := url.Parse(raw)
		resp, cleanup, err := c.roundTrip(t.Context(), u)
		require.ErrorIs(t, err, ErrURL)
		require.Nil(t, resp)
		require.Nil(t, cleanup)
	}
	for _, tc := range []struct {
		target url.URL
		want   error
	}{
		{url.URL{Scheme: "http", Host: "203.0.113.7", Opaque: "//127.0.0.1/private?token=secret"}, ErrTarget},
		{url.URL{Scheme: "http", Host: "203.0.113.7", RawQuery: "token=secret\r\n"}, ErrURL},
	} {
		resp, cleanup, err := testClient(t).roundTrip(t.Context(), &tc.target)
		require.ErrorIs(t, err, tc.want)
		require.Nil(t, resp)
		require.Nil(t, cleanup)
		assert.NotContains(t, err.Error(), "secret")
	}

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	ips, err := c.publicIPs(cancelled, "must-not-resolve.invalid")
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, ips)
	ips, err = c.publicIPs(t.Context(), "8.8.8.8")
	require.NoError(t, err)
	require.Len(t, ips, 1)

	conn, err := (contextDialer{dial: (&net.Dialer{Timeout: time.Second}).DialContext}).Dial("tcp", "example.invalid:443")
	require.ErrorIs(t, err, ErrConnect)
	require.Nil(t, conn)

	pub := []net.IP{net.ParseIP("203.0.113.17")}
	newObserved := func() (net.Conn, chan struct{}) {
		cli, srv := net.Pipe()
		t.Cleanup(func() { _ = srv.Close(); _ = cli.Close() })
		closed := make(chan struct{})
		return &closeObservedConn{Conn: cli, closed: closed}, closed
	}
	ctx, cancelOwner := context.WithCancel(t.Context())
	owner := &connectionOwner{cancel: cancelOwner}
	entered, release := make(chan struct{}), make(chan struct{})
	obs, rawClosed := newObserved()
	connected := make(chan error, 1)
	go func() {
		_, e := owner.connect(ctx, "tcp", "80", pub, func(context.Context, string, string) (net.Conn, error) {
			close(entered)
			<-release
			return obs, nil
		})
		connected <- e
	}()
	<-entered
	cleanupDone := make(chan struct{})
	go func() { owner.close(); close(cleanupDone) }()
	<-ctx.Done()
	select {
	case <-cleanupDone:
		t.Fatal("cleanup returned while in-flight dial was still running")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	require.ErrorIs(t, <-connected, ErrConnect)
	<-cleanupDone
	<-rawClosed
	_, err = owner.connect(t.Context(), "tcp", "80", pub, nil)
	require.ErrorIs(t, err, ErrConnect)

	ctx2, cancelOwner2 := context.WithCancel(t.Context())
	owner2 := &connectionOwner{cancel: cancelOwner2}
	defer owner2.close()
	obs1, cl1 := newObserved()
	obs2, cl2 := newObserved()
	_, err = owner2.connect(ctx2, "tcp", "80", pub, func(context.Context, string, string) (net.Conn, error) { return obs1, nil })
	require.NoError(t, err)
	_, err = owner2.connect(ctx2, "tcp", "80", pub, func(context.Context, string, string) (net.Conn, error) { return obs2, nil })
	require.ErrorIs(t, err, ErrConnect)
	<-cl2
	owner2.close()
	<-cl1
}
