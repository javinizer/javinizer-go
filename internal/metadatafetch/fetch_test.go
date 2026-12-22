package metadatafetch

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/javinizer/javinizer-go/internal/imagevalidate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testOptions() Options {
	return Options{
		Route: Direct,
		Limits: Limits{
			RequestTimeout: 2 * time.Second, ConnectTimeout: time.Second, HeaderTimeout: time.Second,
			TLSHandshakeTimeout: time.Second, MaxHeaderBytes: 4096, MaxBodyBytes: 128, MaxConcurrent: 2,
		},
		Redirects: RedirectPolicy{MaxHops: 3},
	}
}

func testClient(t *testing.T, mutators ...func(*Options)) *Client {
	t.Helper()
	opts := testOptions()
	for _, fn := range mutators {
		fn(&opts)
	}
	c, err := New(opts)
	require.NoError(t, err)
	c.resolve = func(_ context.Context, host string) ([]net.IP, error) {
		if host != "localhost" && host != "proxy.test" {
			t.Errorf("unexpected DNS lookup: %q", host)
			return nil, errors.New("unregistered lookup")
		}
		return []net.IP{net.ParseIP("203.0.113.17")}, nil
	}
	c.dial = func(_ context.Context, _, addr string) (net.Conn, error) {
		t.Errorf("unexpected dial: %q", addr)
		return nil, errors.New("unregistered dial")
	}
	return c
}

func pipeResponse(t *testing.T, serve func(net.Conn)) net.Conn {
	t.Helper()
	client, server := net.Pipe()
	done := make(chan struct{})
	go func() { defer close(done); defer server.Close(); serve(server) }()
	t.Cleanup(func() { _ = client.Close(); _ = server.Close(); <-done })
	return client
}

func dialHTTP(t *testing.T, serve func(*http.Request, net.Conn)) dialer {
	t.Helper()
	return func(context.Context, string, string) (net.Conn, error) {
		return pipeResponse(t, func(conn net.Conn) {
			req, err := http.ReadRequest(bufio.NewReader(conn))
			if err != nil {
				t.Errorf("read request: %v", err)
				return
			}
			defer req.Body.Close()
			serve(req, conn)
		}), nil
	}
}

func zeroResult(t *testing.T, r Result) { t.Helper(); require.Equal(t, Result{}, r) }

type closeObservedConn struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

func (c *closeObservedConn) Close() error {
	var err error
	c.once.Do(func() { err = c.Conn.Close(); close(c.closed) })
	return err
}

func newSelfSignedCert(t *testing.T, dnsName string) (*ecdsa.PrivateKey, []byte, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{dnsName},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return key, der, cert
}

type fixtureState struct {
	mu       sync.Mutex
	lookups  []string
	dials    []string
	requests []*http.Request
}

func fixtureClient(t *testing.T, responses []string, mutators ...func(*Options)) (*Client, *fixtureState) {
	t.Helper()
	c := testClient(t, mutators...)
	st := &fixtureState{}
	c.resolve = func(_ context.Context, host string) ([]net.IP, error) {
		st.mu.Lock()
		st.lookups = append(st.lookups, host)
		st.mu.Unlock()
		if !strings.EqualFold(host, "localhost") && !strings.EqualFold(host, "localhost.") {
			return nil, errors.New("unexpected DNS name")
		}
		return []net.IP{net.ParseIP("203.0.113.7")}, nil
	}
	c.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		st.mu.Lock()
		idx := len(st.dials)
		st.dials = append(st.dials, addr)
		st.mu.Unlock()
		if idx >= len(responses) || addr != "203.0.113.7:80" || network != "tcp" {
			return nil, fmt.Errorf("unexpected fixture dial %s/%s idx %d", network, addr, idx)
		}
		return dialHTTP(t, func(req *http.Request, server net.Conn) {
			st.mu.Lock()
			st.requests = append(st.requests, req)
			st.mu.Unlock()
			_, _ = io.WriteString(server, responses[idx])
		})(ctx, network, addr)
	}
	return c, st
}

func TestConstructorOptionsAndProxyValidation(t *testing.T) {
	for i, mutate := range []func(*Options){
		func(o *Options) { o.Route = "" }, func(o *Options) { o.Route = "http" },
		func(o *Options) { o.Route = "socks5h" }, func(o *Options) { o.ProxyURL = "socks5://proxy.test:1080" },
		func(o *Options) { o.Limits.RequestTimeout = 0 }, func(o *Options) { o.Limits.ConnectTimeout = 0 },
		func(o *Options) { o.Limits.HeaderTimeout = 0 }, func(o *Options) { o.Limits.TLSHandshakeTimeout = 0 },
		func(o *Options) { o.Limits.MaxHeaderBytes = 0 }, func(o *Options) { o.Limits.MaxBodyBytes = 0 },
		func(o *Options) { o.Limits.MaxBodyBytes = math.MaxInt64 }, func(o *Options) { o.Limits.MaxConcurrent = 0 },
		func(o *Options) { o.Limits.MaxConcurrent = 1025 }, func(o *Options) { o.Redirects.MaxHops = -1 },
		func(o *Options) { o.Redirects.MaxHops = 21 },
	} {
		o := testOptions()
		mutate(&o)
		c, err := New(o)
		require.Nil(t, c, i)
		require.ErrorIs(t, err, ErrOptions, i)
	}
	for _, raw := range []string{
		"", "http://user:secret@proxy.test:1080", "socks5h://proxy.test:1080", "socks5://proxy.test",
		"socks5://proxy.test:0", "socks5://proxy.test:65536", "socks5://:1080", "socks5://proxy.test:1080/",
		"socks5://proxy.test:1080?token=secret", "socks5://proxy.test:1080?", "socks5://proxy.test:1080#secret",
		"socks5://:secret@proxy.test:1080", "socks5://" + strings.Repeat("u", 256) + ":s@proxy.test:1080",
		"socks5://u:" + strings.Repeat("p", 256) + "@proxy.test:1080", "socks5://[fe80::1%25eth0]:1080", "socks5:proxy.test:1080", "%",
	} {
		o := testOptions()
		o.Route, o.ProxyURL = SOCKS5, raw
		c, err := New(o)
		require.Nil(t, c, raw)
		require.ErrorIs(t, err, ErrOptions, raw)
		assert.NotContains(t, err.Error(), "secret")
	}
	o := testOptions()
	_, err := New(o)
	require.NoError(t, err)
	o.Route, o.ProxyURL = SOCKS5, "socks5://user:secret@proxy.test:1080"
	_, err = New(o)
	require.NoError(t, err)
}

func TestInvalidURLsAndRejectedDNS(t *testing.T) {
	c := testClient(t)
	c.resolve = func(context.Context, string) ([]net.IP, error) { t.Error("unexpected lookup"); return nil, nil }
	for _, raw := range []string{
		"", "%", "http:", "http://", "//localhost/path", "/relative", "file:///tmp/file", "ftp://localhost/file",
		"http://user:secret@localhost/", "http://localhost/#frag", "http://localhost:0/", "http://localhost:65536/",
		"http://localhost:bad/", "http://localhost:/", "http://:80/", "http://[::1", "http://[fe80::1%25eth0]/",
		"http:opaque", "http://localhost/\nheader", "http://lócálhost/",
	} {
		res, err := c.Fetch(t.Context(), raw)
		zeroResult(t, res)
		require.ErrorIs(t, err, ErrURL, raw)
		assert.NotContains(t, err.Error(), "secret")
	}
	var nilClient *Client
	res, err := nilClient.Fetch(t.Context(), "http://localhost/")
	zeroResult(t, res)
	require.ErrorIs(t, err, ErrOptions)
	res, err = c.Fetch(nil, "http://localhost/") //nolint:staticcheck
	zeroResult(t, res)
	require.ErrorIs(t, err, ErrOptions)

	pub := net.ParseIP("203.0.113.7")
	type dnsCase struct {
		ips []net.IP
		err error
	}
	cases := []dnsCase{{nil, nil}, {[]net.IP{nil}, nil}, {[]net.IP{{1, 2, 3}}, nil}, {nil, errors.New("user:secret@dns")}}
	for _, raw := range []string{
		"127.0.0.1", "::1", "10.1.2.3", "172.16.1.2", "192.168.3.4", "fc00::1", "fe80::1",
		"169.254.1.2", "0.0.0.0", "::", "::ffff:127.0.0.1", "224.0.0.1", "ff02::1", "255.255.255.255", "100.64.1.2", "100.127.255.255",
	} {
		ip := net.ParseIP(raw)
		cases = append(cases, dnsCase{[]net.IP{ip}, nil}, dnsCase{[]net.IP{pub, ip}, nil})
	}
	for _, tc := range cases {
		cl := testClient(t)
		cl.resolve = func(context.Context, string) ([]net.IP, error) { return tc.ips, tc.err }
		res, err := cl.Fetch(t.Context(), "http://localhost/?token=secret")
		zeroResult(t, res)
		require.ErrorIs(t, err, ErrTarget)
		assert.NotContains(t, err.Error(), "secret")
	}
	for _, host := range []string{"127.0.0.1", "[::1]", "[::ffff:127.0.0.1]", "10.0.0.1", "169.254.169.254", "100.64.0.1"} {
		res, err := c.Fetch(t.Context(), "http://"+host+"/")
		zeroResult(t, res)
		require.ErrorIs(t, err, ErrTarget, host)
	}
}

func TestOwnedBytesAuthorityAndResponseFraming(t *testing.T) {
	okResp := "HTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\ndata"
	c, st := fixtureClient(t, []string{okResp, okResp})
	first, err := c.Fetch(t.Context(), "http://LOCALHOST:080/path?token=secret")
	require.NoError(t, err)
	assert.Equal(t, "data", string(first.Bytes))
	assert.Equal(t, sha256.Sum256([]byte("data")), first.SHA256)
	assert.Equal(t, "http://LOCALHOST:080/path?token=secret", first.FinalURL)
	first.Bytes[0] = 'X'
	second, err := c.Fetch(t.Context(), "http://localhost/path")
	require.NoError(t, err)
	assert.Equal(t, "data", string(second.Bytes))
	assert.Equal(t, "LOCALHOST:080", st.requests[0].Host)
	assert.Equal(t, "identity", st.requests[0].Header.Get("Accept-Encoding"))

	for _, tc := range []struct {
		resp, want string
		wantErr    error
	}{
		{okResp, "data", nil},
		{"HTTP/1.1 200 OK\r\nContent-Encoding: Identity\r\nContent-Length: 4\r\n\r\ndata", "data", nil},
		{"HTTP/1.1 204 No Content\r\n\r\n", "", nil},
		{"HTTP/1.0 200 OK\r\n\r\ndata", "data", nil},
		{"HTTP/1.0 200 OK\r\n\r\ndata!", "", ErrBodyLimit},
		{"HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\ndata!", "", ErrBodyLimit},
		{"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n4\r\ndata\r\n0\r\n\r\n", "data", nil},
		{"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n5\r\ndata!\r\n0\r\n\r\n", "", ErrBodyLimit},
		{"HTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\ndat", "", ErrResponse},
		{"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n4\r\ndat", "", ErrResponse},
		{"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\nnope\r\n", "", ErrResponse},
		{"HTTP/1.1 200 OK\r\nContent-Encoding: gzip\r\nContent-Length: 4\r\n\r\ndata", "", ErrResponse},
		{"HTTP/1.1 200 OK\r\nContent-Encoding:\r\nContent-Length: 4\r\n\r\ndata", "", ErrResponse},
		{"HTTP/1.1 200 OK\r\nContent-Encoding: identity\r\nContent-Encoding: gzip\r\nContent-Length: 4\r\n\r\ndata", "", ErrResponse},
		{"HTTP/1.1 500 Err\r\nContent-Length: 4\r\n\r\ndata", "", ErrResponse},
		{"HTTP/1.1 404 Not Found\r\nContent-Length: 4\r\n\r\ndata", "", ErrResponse},
		{"HTTP/1.1 304 Not Modified\r\n\r\n", "", ErrResponse},
		{"HTTP/1.1 206 Partial Content\r\nContent-Range: bytes 0-3/8\r\nContent-Length: 4\r\n\r\ndata", "", ErrResponse},
		{"HTTP/1.1 200 OK\r\nContent-Length: 3\r\nContent-Length: 4\r\n\r\ndata", "", ErrResponse},
		{"HTTP/1.1 200 OK\r\nX-Pad: " + strings.Repeat("x", 5000) + "\r\nContent-Length: 4\r\n\r\ndata", "", ErrResponse},
	} {
		fc, _ := fixtureClient(t, []string{tc.resp}, func(o *Options) { o.Limits.MaxBodyBytes = 4 })
		res, err := fc.Fetch(t.Context(), "http://localhost/")
		if tc.wantErr != nil {
			zeroResult(t, res)
			require.ErrorIs(t, err, tc.wantErr)
			continue
		}
		require.NoError(t, err)
		assert.Equal(t, tc.want, string(res.Bytes))
		assert.Equal(t, sha256.Sum256([]byte(tc.want)), res.SHA256)
	}
}

func TestRedirectsAndDNSRevalidation(t *testing.T) {
	final := "HTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\ndata"
	for _, tc := range []struct {
		loc, wantURL string
		cross        bool
		wantErr      error
		wantDials    int
	}{
		{"/final", "http://localhost/final", false, nil, 2},
		{"http://localhost/final", "http://localhost/final", false, nil, 2},
		{"http://localhost./final", "", false, ErrRedirect, 1},
		{"http://localhost./final", "http://localhost./final", true, nil, 2},
		{"http://127.0.0.1/final", "", true, ErrTarget, 1},
		{"http://127.0.0.1/final", "", false, ErrRedirect, 1},
		{"file:///tmp/file", "", true, ErrRedirect, 1},
		{"http://u:secret@localhost/final", "", true, ErrRedirect, 1},
		{"http://[", "", true, ErrRedirect, 1},
		{"/final#frag", "", false, ErrRedirect, 1},
		{"", "", false, ErrRedirect, 1},
	} {
		redir := "HTTP/1.1 302 Found\r\nLocation: " + tc.loc + "\r\nContent-Length: 0\r\n\r\n"
		c, st := fixtureClient(t, []string{redir, final}, func(o *Options) { o.Redirects.AllowCrossOrigin = tc.cross })
		res, err := c.Fetch(t.Context(), "http://localhost/start")
		if tc.wantErr != nil {
			zeroResult(t, res)
			require.ErrorIs(t, err, tc.wantErr)
			assert.NotContains(t, err.Error(), "secret")
		} else {
			require.NoError(t, err)
			assert.Equal(t, tc.wantURL, res.FinalURL)
			assert.Equal(t, "data", string(res.Bytes))
		}
		assert.Len(t, st.dials, tc.wantDials)
	}

	loop := "HTTP/1.1 302 Found\r\nLocation: /again\r\nContent-Length: 0\r\n\r\n"
	for _, maxHops := range []int{0, 1, 2} {
		c, st := fixtureClient(t, []string{loop, loop, loop}, func(o *Options) { o.Redirects.MaxHops = maxHops })
		res, err := c.Fetch(t.Context(), "http://localhost/")
		zeroResult(t, res)
		require.ErrorIs(t, err, ErrRedirect)
		assert.Len(t, st.dials, maxHops+1)
	}
	for _, hdr := range []string{"", "Location: /a\r\nLocation: /b\r\n", "Location: /a\r\nContent-Encoding: gzip\r\n"} {
		c, _ := fixtureClient(t, []string{"HTTP/1.1 302 Found\r\n" + hdr + "Content-Length: 0\r\n\r\n"})
		res, err := c.Fetch(t.Context(), "http://localhost/")
		zeroResult(t, res)
		require.ErrorIs(t, err, ErrRedirect)
	}

	c, _ := New(testOptions())
	httpsURL, _ := url.Parse("https://localhost/start")
	next, err := c.redirect(httpsURL, &http.Response{Header: http.Header{"Location": []string{"http://localhost/final"}}}, 0)
	require.Nil(t, next)
	require.ErrorIs(t, err, ErrRedirect)

	c2, st2 := fixtureClient(t, []string{"HTTP/1.1 302 Found\r\nLocation: /next\r\nContent-Length: 0\r\n\r\n"})
	lookups := 0
	c2.resolve = func(context.Context, string) ([]net.IP, error) {
		lookups++
		if lookups == 1 {
			return []net.IP{net.ParseIP("203.0.113.7")}, nil
		}
		return []net.IP{net.ParseIP("127.0.0.1")}, nil
	}
	res, err := c2.Fetch(t.Context(), "http://localhost/start")
	zeroResult(t, res)
	require.ErrorIs(t, err, ErrTarget)
	assert.Equal(t, 2, lookups)
	assert.Len(t, st2.dials, 1)
}

func TestFetchImageAndFinalizeCancellation(t *testing.T) {
	im := image.NewRGBA(image.Rect(0, 0, 2, 3))
	im.Set(1, 1, color.RGBA{R: 255, A: 255})
	var pngBuf, jpegBuf bytes.Buffer
	require.NoError(t, png.Encode(&pngBuf, im))
	require.NoError(t, jpeg.Encode(&jpegBuf, im, nil))
	webp, err := os.ReadFile("../imagevalidate/testdata/gopher.webp")
	require.NoError(t, err)

	okL := imagevalidate.Limits{MaxEncodedBytes: 1 << 20, MaxDimension: 1000, MaxPixels: 1 << 20}
	smallL := imagevalidate.Limits{MaxEncodedBytes: 1024, MaxDimension: 10, MaxPixels: 100}
	for _, tc := range []struct {
		body   []byte
		limits imagevalidate.Limits
		want   error
	}{
		{pngBuf.Bytes(), okL, nil}, {jpegBuf.Bytes(), okL, nil}, {webp, okL, nil},
		{[]byte("<html>nope</html>"), smallL, ErrImage}, {pngBuf.Bytes()[:pngBuf.Len()-10], smallL, ErrImage},
		{pngBuf.Bytes(), imagevalidate.Limits{MaxEncodedBytes: 1024, MaxDimension: 2, MaxPixels: 100}, ErrImage},
		{pngBuf.Bytes(), imagevalidate.Limits{MaxEncodedBytes: 1024, MaxDimension: 10, MaxPixels: 5}, ErrImage},
		{pngBuf.Bytes(), imagevalidate.Limits{MaxEncodedBytes: 5, MaxDimension: 10, MaxPixels: 100}, ErrBodyLimit},
	} {
		c := testClient(t, func(o *Options) { o.Limits.MaxBodyBytes, o.Limits.MaxConcurrent = 1<<20, 1 })
		c.dial = dialHTTP(t, func(_ *http.Request, conn net.Conn) {
			_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: "+strconv.Itoa(len(tc.body))+"\r\n\r\n")
			_, _ = conn.Write(tc.body)
		})
		res, err := c.FetchImage(t.Context(), "http://localhost/image", tc.limits)
		require.ErrorIs(t, err, tc.want)
		assert.Empty(t, c.slots)
		if tc.want == nil {
			assert.Equal(t, tc.body, res.Bytes)
		} else {
			zeroResult(t, res)
		}
	}
	_, err = testClient(t).FetchImage(t.Context(), "http://localhost/image", imagevalidate.Limits{})
	require.ErrorIs(t, err, ErrOptions)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	res, err := finalizeResult(ctx, []byte("payload"), &url.URL{Scheme: "https", Host: "example.com"})
	require.ErrorIs(t, err, context.Canceled)
	zeroResult(t, res)

	synctest.Test(t, func(t *testing.T) {
		parent, cancel := context.WithCancel(t.Context())
		defer cancel()
		bctx := &finalizationBarrierCtx{Context: parent, postHash: make(chan struct{}), resume: make(chan struct{})}
		defer close(bctx.resume)
		data := []byte("complete metadata response")
		target, _ := url.Parse("https://example.com/final")
		done := make(chan error, 1)
		go func() { r, e := finalizeResult(bctx, data, target); zeroResult(t, r); done <- e }()
		synctest.Wait()
		<-bctx.postHash
		cancel()
		bctx.resume <- struct{}{}
		require.ErrorIs(t, <-done, context.Canceled)
		ok, err := finalizeResult(t.Context(), data, target)
		require.NoError(t, err)
		assert.Equal(t, sha256.Sum256(data), ok.SHA256)
	})
}

type finalizationBarrierCtx struct {
	context.Context
	calls    atomic.Int32
	postHash chan struct{}
	resume   chan struct{}
}

func (c *finalizationBarrierCtx) Err() error {
	if c.calls.Add(1) == 2 {
		close(c.postHash)
		<-c.resume
	}
	return c.Context.Err()
}
