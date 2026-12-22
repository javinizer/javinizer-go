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

func genCert(t *testing.T, dnsName string) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: dnsName}, DNSNames: []string{dnsName},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	parsed, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, parsed
}

type writeFailConn struct{ net.Conn }

func (writeFailConn) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func serveRawOnce(t *testing.T, raw string) (*url.URL, <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	uri := make(chan string, 1)
	go func() {
		if c, e := ln.Accept(); e == nil {
			defer func() { _ = c.Close() }()
			if req, re := http.ReadRequest(bufio.NewReader(c)); re == nil {
				uri <- req.RequestURI
			}
			_, _ = c.Write([]byte(raw))
		}
	}()
	u, _ := url.Parse("http://" + ln.Addr().String())
	return u, uri
}

func TestPinnedProxyRoundTripperAndHTTPSFailover(t *testing.T) {
	assert.Nil(t, NewPinnedProxyRoundTripper(nil, nil))
	direct := &http.Transport{}
	assert.Same(t, direct, NewPinnedProxyRoundTripper(direct, nil))

	useTestLookup(t, map[string][]net.IP{"public.example": {net.ParseIP("93.184.216.34")}, "private.example": {net.ParseIP("127.0.0.1")}, "localhost": {net.ParseIP("93.184.216.34")}})
	var seenURL, seenAuth string
	hp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenURL, seenAuth = r.URL.String(), r.Header.Get("Proxy-Authorization")
		_, _ = w.Write([]byte("ok"))
	}))
	defer hp.Close()
	pu, _ := url.Parse(hp.URL)
	pu.User = url.UserPassword("u", "p")
	var gotReq *http.Request
	var gotDialTLS func(context.Context, string, string) (net.Conn, error)
	var rtErr error
	tr := &http.Transport{Proxy: http.ProxyURL(pu)}
	w := NewPinnedProxyRoundTripper(tr, nil).(*pinnedProxyRoundTripper)
	w.roundTrip = func(used *http.Transport, req *http.Request) (*http.Response, error) {
		gotReq, gotDialTLS = req, used.DialTLSContext
		if rtErr != nil {
			return nil, rtErr
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok"))}, nil
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://public.example/img.jpg", nil)
	req.Host = ""
	resp, err := w.RoundTrip(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.True(t, seenURL == "http://93.184.216.34:80/img.jpg" && seenAuth != "")
	socksU, _ := url.Parse("socks5h://127.0.0.1:1080")
	tr.Proxy = http.ProxyURL(socksU)
	_, err = w.RoundTrip(req)
	require.ErrorContains(t, err, "unsupported proxy scheme")
	tr.Proxy = http.ProxyURL(pu)
	reqS, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://public.example/img.jpg", nil)
	resp, err = w.RoundTrip(reqS)
	require.True(t, err == nil && gotReq.URL.Host == "public.example" && gotDialTLS != nil)
	_ = resp.Body.Close()
	rtErr = errors.New("dial failed")
	_, err = w.RoundTrip(reqS)
	require.Error(t, err)
	rtErr = nil
	for _, tc := range []struct{ u, want string }{{"http://private.example/s", "SSRF blocked"}, {"ftp://public.example/f", "non-http(s)"}, {"http:///nohost", "empty hostname"}} {
		r, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, tc.u, nil)
		_, err := w.RoundTrip(r)
		require.ErrorContains(t, err, tc.want)
	}
	tr.Proxy = func(*http.Request) (*url.URL, error) { return nil, errors.New("proxy err") }
	_, err = w.RoundTrip(req)
	require.Error(t, err)
	tr.Proxy = func(*http.Request) (*url.URL, error) { return nil, nil }
	resp, err = w.RoundTrip(req)
	require.NoError(t, err)
	_ = resp.Body.Close()

	_, loopNet, _ := net.ParseCIDR("127.0.0.1/32")
	u1xx, uri := serveRawOnce(t, "HTTP/1.1 103 Early Hints\r\nLink: </p>\r\n\r\nHTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\ndone")
	trLoop := &http.Transport{Proxy: http.ProxyURL(u1xx)}
	WrapTransportWithAllowedCIDRs(trLoop, []*net.IPNet{loopNet})
	defer trLoop.CloseIdleConnections()
	reqLoop, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://127.0.0.1/img.jpg?a=1", nil)
	resp, err = NewPinnedProxyRoundTripper(trLoop, []*net.IPNet{loopNet}).RoundTrip(reqLoop)
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	assert.True(t, string(body) == "done" && <-uri == "http://127.0.0.1:80/img.jpg?a=1")

	bigHdr, _ := serveRawOnce(t, "HTTP/1.1 200 OK\r\nX-Big: "+strings.Repeat("a", 512)+"\r\nContent-Length: 2\r\n\r\nok")
	_, err = NewPinnedProxyRoundTripper(&http.Transport{Proxy: http.ProxyURL(bigHdr), MaxResponseHeaderBytes: 256}, nil).RoundTrip(req)
	require.ErrorContains(t, err, "response header exceeded 256 bytes")
	bigBody := strings.Repeat("b", 2048)
	bigBodyU, _ := serveRawOnce(t, "HTTP/1.1 200 OK\r\nContent-Length: 2048\r\n\r\n"+bigBody)
	resp, err = NewPinnedProxyRoundTripper(&http.Transport{Proxy: http.ProxyURL(bigBodyU), MaxResponseHeaderBytes: 256}, nil).RoundTrip(req)
	require.NoError(t, err)
	gotBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	assert.Equal(t, bigBody, string(gotBody))

	chunkLn, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	release, chunkDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(chunkDone)
		if c, e := chunkLn.Accept(); e == nil {
			defer func() { _ = c.Close() }()
			_, _ = http.ReadRequest(bufio.NewReader(c))
			_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nhello\r\n"))
			<-release
		}
	}()
	t.Cleanup(func() { close(release); _ = chunkLn.Close(); <-chunkDone })
	chunkU, _ := url.Parse("http://" + chunkLn.Addr().String())
	resp, err = NewPinnedProxyRoundTripper(&http.Transport{Proxy: http.ProxyURL(chunkU)}, nil).RoundTrip(req)
	require.NoError(t, err)
	_, err = io.ReadFull(resp.Body, make([]byte, 5))
	require.NoError(t, err)
	closeDone := make(chan error, 1)
	go func() { closeDone <- resp.Body.Close() }()
	select {
	case <-closeDone:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Body.Close blocked")
	}

	pu80, _ := url.Parse("http://127.0.0.1:8080")
	_, err = NewPinnedProxyRoundTripper(&http.Transport{Proxy: http.ProxyURL(pu80), DialContext: func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("boom") }}, nil).RoundTrip(req)
	require.ErrorContains(t, err, "boom")
	_, err = NewPinnedProxyRoundTripper(&http.Transport{Proxy: http.ProxyURL(pu80), DialContext: func(context.Context, string, string) (net.Conn, error) {
		c1, c2 := net.Pipe()
		_ = c1.Close()
		_ = c2.Close()
		return c1, nil
	}}, nil).RoundTrip(req)
	require.Error(t, err)
	eofU, _ := serveRawOnce(t, "")
	_, err = NewPinnedProxyRoundTripper(&http.Transport{Proxy: http.ProxyURL(eofU)}, nil).RoundTrip(req)
	require.Error(t, err)

	stallLn, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	accepted, accDone := make(chan net.Conn, 4), make(chan struct{})
	go func() {
		defer close(accDone)
		for {
			if c, e := stallLn.Accept(); e == nil {
				accepted <- c
			} else {
				return
			}
		}
	}()
	t.Cleanup(func() {
		_ = stallLn.Close()
		<-accDone
		close(accepted)
		for c := range accepted {
			_ = c.Close()
		}
	})
	hCtx, hCn := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer hCn()
	sReq, _ := http.NewRequestWithContext(hCtx, http.MethodGet, "http://public.example/s", nil)
	sHTTP, _ := url.Parse("http://" + stallLn.Addr().String())
	_, err = NewPinnedProxyRoundTripper(&http.Transport{Proxy: http.ProxyURL(sHTTP)}, nil).RoundTrip(sReq)
	require.Error(t, err)
	tlsCtx, tlsCn := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer tlsCn()
	sHTTPS, _ := url.Parse("https://" + stallLn.Addr().String())
	_, err = dialHTTPSViaProxy(tlsCtx, &http.Transport{TLSHandshakeTimeout: 50 * time.Millisecond}, sHTTPS, "93.184.216.34:443", "public.example")
	require.Error(t, err)

	pCert, pX := genCert(t, "proxy.local")
	tCert, tX := genCert(t, "localhost")
	roots := x509.NewCertPool()
	roots.AddCert(pX)
	roots.AddCert(tX)
	var outSNI, inSNI, connHost, auth string
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{pCert}, GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) { outSNI = h.ServerName; return nil, nil }})
	require.NoError(t, err)
	defer func() { _ = ln.Close() }()
	go func() {
		if c, e := ln.Accept(); e == nil {
			defer func() { _ = c.Close() }()
			if r, re := http.ReadRequest(bufio.NewReader(c)); re == nil {
				connHost, auth = r.Host, r.Header.Get("Proxy-Authorization")
				_, _ = c.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
				in := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{tCert}, GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) { inSNI = h.ServerName; return nil, nil }})
				if in.Handshake() == nil {
					if ir, ire := http.ReadRequest(bufio.NewReader(in)); ire == nil {
						_ = ir.Body.Close()
						_, _ = in.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"))
					}
				}
			}
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	spu, _ := url.Parse("https://alice:secret@proxy.local:" + port)
	trTLS := &http.Transport{Proxy: http.ProxyURL(spu), TLSClientConfig: &tls.Config{RootCAs: roots}, DialContext: func(ctx context.Context, netw, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, netw, ln.Addr().String())
	}}
	defer trTLS.CloseIdleConnections()
	sreq, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://localhost/i.jpg", nil)
	resp, err = NewPinnedProxyRoundTripper(trTLS, nil).RoundTrip(sreq)
	require.NoError(t, err)
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	assert.True(t, string(b) == "ok" && outSNI == "proxy.local" && inSNI == "localhost" && connHost == "93.184.216.34:443" && auth != "")

	cCtx, cn := context.WithCancel(t.Context())
	cn()
	hNoPort, _ := url.Parse("http://127.0.0.1")
	sNoPort, _ := url.Parse("https://127.0.0.1")
	_, err = dialHTTPSViaProxy(cCtx, &http.Transport{}, hNoPort, "93.184.216.34:443", "t.test")
	require.Error(t, err)
	_, err = dialHTTPSViaProxy(cCtx, &http.Transport{}, sNoPort, "93.184.216.34:443", "t.test")
	require.Error(t, err)
	_, err = dialHTTPSViaProxyAddrs(cCtx, &http.Transport{}, hNoPort, []net.IP{net.ParseIP("93.184.216.34")}, "443", "t.test")
	require.ErrorIs(t, err, context.Canceled)
	attempts := 0
	tCtx, tCn := context.WithTimeout(t.Context(), 2*time.Second)
	defer tCn()
	_, err = dialHTTPSViaProxyAddrs(tCtx, &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		attempts++
		return nil, errors.New("unreachable")
	}}, hNoPort, []net.IP{net.ParseIP("2001:db8::1"), net.ParseIP("93.184.216.34")}, "443", "t.test")
	require.True(t, err != nil && attempts == 2)

	pipeTr := func(fn func(net.Conn)) *http.Transport {
		return &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
			c, s := net.Pipe()
			go func() { defer func() { _ = s.Close() }(); fn(s) }()
			return c, nil
		}}
	}
	_, err = dialHTTPSViaProxy(t.Context(), pipeTr(func(s net.Conn) { _, _ = s.Read(make([]byte, 2048)); _, _ = s.Write([]byte("not-tls")) }), sNoPort, "93.184.216.34:443", "t.test")
	require.Error(t, err)
	_, err = dialHTTPSViaProxy(t.Context(), &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		c, s := net.Pipe()
		_ = s.Close()
		return writeFailConn{c}, nil
	}}, hNoPort, "93.184.216.34:443", "t.test")
	require.Error(t, err)
	for _, raw := range []string{"GARBAGE\r\n\r\n", "HTTP/1.1 403 Forbidden\r\n\r\n"} {
		_, err = dialHTTPSViaProxy(t.Context(), pipeTr(func(s net.Conn) { _, _ = http.ReadRequest(bufio.NewReader(s)); _, _ = s.Write([]byte(raw)) }), hNoPort, "93.184.216.34:443", "t.test")
		require.Error(t, err)
	}
	_, err = dialHTTPSViaProxy(t.Context(), pipeTr(func(s net.Conn) {
		_, _ = http.ReadRequest(bufio.NewReader(s))
		_, _ = s.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		_, _ = s.Read(make([]byte, 2048))
		_, _ = s.Write([]byte("not-inner-tls"))
	}), hNoPort, "93.184.216.34:443", "t.test")
	require.Error(t, err)
	stCtx, stCn := context.WithCancel(t.Context())
	gotReqCh := make(chan struct{})
	stTr := pipeTr(func(s net.Conn) {
		_, _ = http.ReadRequest(bufio.NewReader(s))
		close(gotReqCh)
		_, _ = io.Copy(io.Discard, s)
	})
	stTr.TLSHandshakeTimeout = 5 * time.Second
	go func() { <-gotReqCh; stCn() }()
	_, err = dialHTTPSViaProxy(stCtx, stTr, hNoPort, "93.184.216.34:443", "t.test")
	require.Error(t, err)
}
