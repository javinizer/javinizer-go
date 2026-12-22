package metadatafetch

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net"
	"net/http"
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

const ok2Resp = "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"

func TestBudgetsCancelEachBlockingPhase(t *testing.T) {
	for _, phase := range []string{"dns", "connect", "socks", "tls", "headers", "body"} {
		t.Run(phase, func(t *testing.T) {
			c := testClient(t, func(o *Options) {
				o.Limits.RequestTimeout = 150 * time.Millisecond
				o.Limits.ConnectTimeout, o.Limits.HeaderTimeout, o.Limits.TLSHandshakeTimeout = 50*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond
				if phase == "socks" {
					o.Route, o.ProxyURL = SOCKS5, "socks5://proxy.test:1080"
				}
			})
			closed := make(chan struct{})
			switch phase {
			case "dns":
				c.resolve = func(ctx context.Context, _ string) ([]net.IP, error) { <-ctx.Done(); return nil, ctx.Err() }
			case "connect":
				c.dial = func(ctx context.Context, _, _ string) (net.Conn, error) { <-ctx.Done(); return nil, ctx.Err() }
			default:
				c.dial = func(context.Context, string, string) (net.Conn, error) {
					return pipeResponse(t, func(conn net.Conn) {
						defer close(closed)
						if phase != "socks" && phase != "tls" {
							if _, err := http.ReadRequest(bufio.NewReader(conn)); err != nil {
								return
							}
							if phase == "body" {
								_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\na")
							}
						}
						_, _ = io.Copy(io.Discard, conn)
					}), nil
				}
			}
			rawURL := "http://localhost/"
			if phase == "tls" {
				rawURL = "https://localhost/"
			}
			res, err := c.Fetch(t.Context(), rawURL)
			require.ErrorIs(t, err, context.DeadlineExceeded)
			zeroResult(t, res)
			assert.Empty(t, c.slots)
			if phase != "dns" && phase != "connect" {
				<-closed
			}
		})
	}
}

func TestDeadlinesFailoverRedirectBudgetAndConcurrency(t *testing.T) {
	c := testClient(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	wantDL, _ := ctx.Deadline()
	c.resolve = func(ctx context.Context, _ string) ([]net.IP, error) {
		got, ok := ctx.Deadline()
		assert.True(t, ok && !got.After(wantDL))
		return []net.IP{net.ParseIP("203.0.113.17")}, nil
	}
	c.dial = func(ctx context.Context, _, _ string) (net.Conn, error) { <-ctx.Done(); return nil, ctx.Err() }
	_, err := c.Fetch(ctx, "http://localhost/")
	require.ErrorIs(t, err, context.DeadlineExceeded)

	preCanceled, cancelNow := context.WithCancel(t.Context())
	cancelNow()
	c.resolve = func(context.Context, string) ([]net.IP, error) { t.Error("pre-canceled DNS"); return nil, nil }
	_, err = c.Fetch(preCanceled, "http://localhost/")
	require.ErrorIs(t, err, context.Canceled)

	cf := testClient(t, func(o *Options) { o.Limits.ConnectTimeout = 120 * time.Millisecond })
	cf.resolve = func(context.Context, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("203.0.113.17"), net.ParseIP("203.0.113.18")}, nil
	}
	var calls atomic.Int32
	var firstDL time.Time
	cf.dial = func(ctx context.Context, netw, addr string) (net.Conn, error) {
		if calls.Add(1) == 1 {
			firstDL, _ = ctx.Deadline()
			<-ctx.Done()
			return nil, ctx.Err()
		}
		dl, _ := ctx.Deadline()
		assert.True(t, addr == "203.0.113.18:80" && dl.After(firstDL))
		return dialHTTP(t, func(_ *http.Request, conn net.Conn) { _, _ = io.WriteString(conn, ok2Resp) })(ctx, netw, addr)
	}
	res, err := cf.Fetch(t.Context(), "http://localhost/")
	require.NoError(t, err)
	assert.Equal(t, "ok", string(res.Bytes))

	cb := testClient(t, func(o *Options) { o.Limits.ConnectTimeout = 10 * time.Millisecond })
	cb.dial = dialHTTP(t, func(_ *http.Request, conn net.Conn) {
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\n")
		time.Sleep(40 * time.Millisecond)
		_, _ = io.WriteString(conn, "ok")
	})
	res, err = cb.Fetch(t.Context(), "http://localhost/")
	require.NoError(t, err)
	assert.Equal(t, "ok", string(res.Bytes))

	cr := testClient(t, func(o *Options) { o.Limits.RequestTimeout, o.Redirects.MaxHops = 60*time.Millisecond, 20 })
	cr.dial = dialHTTP(t, func(_ *http.Request, conn net.Conn) {
		time.Sleep(20 * time.Millisecond)
		_, _ = io.WriteString(conn, "HTTP/1.1 302 Found\r\nLocation: /again\r\nContent-Length: 0\r\n\r\n")
	})
	res, err = cr.Fetch(t.Context(), "http://localhost/")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	zeroResult(t, res)

	cc := testClient(t, func(o *Options) { o.Limits.MaxConcurrent = 1 })
	started := make(chan struct{})
	var cCalls atomic.Int32
	cc.dial = dialHTTP(t, func(_ *http.Request, conn net.Conn) {
		if cCalls.Add(1) == 1 {
			close(started)
			_, _ = io.Copy(io.Discard, conn)
			return
		}
		_, _ = io.WriteString(conn, ok2Resp)
	})
	cctx, ccancel := context.WithCancel(t.Context())
	defer ccancel()
	firstErr := make(chan error, 1)
	go func() { _, e := cc.Fetch(cctx, "http://localhost/"); firstErr <- e }()
	<-started
	res, err = cc.Fetch(t.Context(), "http://localhost/")
	require.ErrorIs(t, err, ErrBusy)
	zeroResult(t, res)
	ccancel()
	require.ErrorIs(t, <-firstErr, context.Canceled)
	res, err = cc.Fetch(t.Context(), "http://localhost/")
	require.NoError(t, err)
	assert.Equal(t, "ok", string(res.Bytes))
}

func TestNoDrainCloseContracts(t *testing.T) {
	for _, tc := range []struct {
		status, extra string
		maxHops       int
		want          error
	}{
		{"500 Err", "", 0, ErrResponse}, {"302 Found", "Location: /next\r\n", 0, ErrRedirect},
		{"302 Found", "Location: file:///private\r\n", 1, ErrRedirect}, {"200 OK", "", 0, ErrBodyLimit},
		{"200 OK", "Content-Encoding: gzip\r\n", 0, ErrResponse}, {"206 Partial Content", "", 0, ErrResponse},
	} {
		c := testClient(t, func(o *Options) {
			o.Limits.MaxBodyBytes, o.Limits.MaxConcurrent, o.Redirects.MaxHops = 4, 1, tc.maxHops
		})
		consumed := make(chan int, 1)
		c.dial = dialHTTP(t, func(req *http.Request, conn net.Conn) {
			assert.True(t, req.Close)
			_, _ = io.WriteString(conn, "HTTP/1.1 "+tc.status+"\r\nConnection: keep-alive\r\nContent-Length: 200000\r\n"+tc.extra+"\r\n")
			n, _ := io.WriteString(conn, strings.Repeat("x", 200000))
			consumed <- n
		})
		res, err := c.Fetch(t.Context(), "http://localhost/")
		require.ErrorIs(t, err, tc.want)
		zeroResult(t, res)
		assert.Zero(t, <-consumed)
		assert.Empty(t, c.slots)
	}

	limitOpt := func(o *Options) { o.Limits.MaxBodyBytes, o.Limits.MaxConcurrent = 4, 1 }
	c := testClient(t, limitOpt)
	consumed, firstClosed := make(chan int, 1), make(chan struct{})
	var calls atomic.Int32
	c.dial = func(ctx context.Context, netw, addr string) (net.Conn, error) {
		call := calls.Add(1)
		if call > 1 {
			<-firstClosed
		}
		raw, _ := dialHTTP(t, func(_ *http.Request, conn net.Conn) {
			if call == 1 {
				_, _ = io.WriteString(conn, "HTTP/1.1 302 Found\r\nConnection: keep-alive\r\nLocation: /final\r\nContent-Length: 200000\r\n\r\n")
				n, _ := io.WriteString(conn, strings.Repeat("x", 200000))
				consumed <- n
				return
			}
			_, _ = io.WriteString(conn, ok2Resp)
		})(ctx, netw, addr)
		if call == 1 {
			return &closeObservedConn{Conn: raw, closed: firstClosed}, nil
		}
		return raw, nil
	}
	res, err := c.Fetch(t.Context(), "http://localhost/")
	require.NoError(t, err)
	assert.Equal(t, "ok", string(res.Bytes))
	assert.Zero(t, <-consumed)

	c2 := testClient(t, limitOpt)
	rem := make(chan int, 1)
	c2.dial = dialHTTP(t, func(_ *http.Request, conn net.Conn) {
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nConnection: keep-alive\r\nTransfer-Encoding: chunked\r\n\r\n"+strconv.FormatInt(200000, 16)+"\r\n12345")
		n, _ := io.WriteString(conn, strings.Repeat("x", 199995))
		rem <- n
	})
	res, err = c2.Fetch(t.Context(), "http://localhost/")
	require.ErrorIs(t, err, ErrBodyLimit)
	zeroResult(t, res)
	assert.Zero(t, <-rem)
}

type cancelOnCloseConn struct {
	net.Conn
	once   sync.Once
	cancel context.CancelFunc
}

func (c *cancelOnCloseConn) Close() error { c.once.Do(c.cancel); return c.Conn.Close() }

type cleanupCancelConn struct {
	net.Conn
	calls       atomic.Int32
	bothClosing chan struct{}
	cancel      context.CancelFunc
}

func (c *cleanupCancelConn) Close() error {
	if c.calls.Add(1) == 2 {
		c.cancel()
		close(c.bothClosing)
	}
	<-c.bothClosing
	return c.Conn.Close()
}

func TestCancellationContracts(t *testing.T) {
	ctx1, cancel1 := context.WithCancel(t.Context())
	defer cancel1()
	c1 := testClient(t)
	c1.resolve = func(context.Context, string) ([]net.IP, error) {
		cancel1()
		return []net.IP{net.ParseIP("203.0.113.17")}, nil
	}
	res, err := c1.Fetch(ctx1, "http://localhost/")
	require.ErrorIs(t, err, context.Canceled)
	zeroResult(t, res)

	ctx2, cancel2 := context.WithCancel(t.Context())
	defer cancel2()
	c2 := testClient(t)
	c2.resolve = func(context.Context, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("203.0.113.17"), net.ParseIP("203.0.113.18")}, nil
	}
	var d2 atomic.Int32
	c2.dial = func(context.Context, string, string) (net.Conn, error) {
		d2.Add(1)
		cancel2()
		return nil, errors.New("fail")
	}
	res, err = c2.Fetch(ctx2, "http://localhost/")
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, int32(1), d2.Load())
	zeroResult(t, res)

	c3 := testClient(t)
	c3.dial = func(context.Context, string, string) (net.Conn, error) {
		cli, srv := net.Pipe()
		defer cli.Close()
		defer srv.Close()
		_ = cli.SetReadDeadline(time.Unix(1, 0))
		var b [1]byte
		_, err := cli.Read(b[:])
		require.ErrorIs(t, err, os.ErrDeadlineExceeded)
		return nil, err
	}
	res, err = c3.Fetch(t.Context(), "http://localhost/")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	zeroResult(t, res)

	ctx4, cancel4 := context.WithCancel(t.Context())
	defer cancel4()
	c4 := testClient(t)
	var d4 atomic.Int32
	c4.dial = func(ctx context.Context, netw, addr string) (net.Conn, error) {
		d4.Add(1)
		raw, _ := dialHTTP(t, func(_ *http.Request, conn net.Conn) {
			_, _ = io.WriteString(conn, "HTTP/1.1 302 Found\r\nLocation: /next\r\nContent-Length: 4\r\n\r\n")
			_, _ = io.WriteString(conn, "body")
		})(ctx, netw, addr)
		return &cancelOnCloseConn{Conn: raw, cancel: cancel4}, nil
	}
	res, err = c4.Fetch(ctx4, "http://localhost/")
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, int32(1), d4.Load())
	zeroResult(t, res)

	for _, imageFetch := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			c := testClient(t, func(o *Options) { o.Limits.MaxConcurrent = 1 })
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var dials atomic.Int32
			c.dial = func(ctx context.Context, netw, addr string) (net.Conn, error) {
				raw, _ := dialHTTP(t, func(_ *http.Request, peer net.Conn) {
					_, _ = io.WriteString(peer, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
				})(ctx, netw, addr)
				if dials.Add(1) == 1 {
					return &cleanupCancelConn{Conn: raw, bothClosing: make(chan struct{}), cancel: cancel}, nil
				}
				return raw, nil
			}
			var r Result
			var e error
			if imageFetch {
				r, e = c.FetchImage(ctx, "http://localhost/img", imagevalidate.Limits{MaxEncodedBytes: 128, MaxDimension: 16, MaxPixels: 256})
			} else {
				r, e = c.Fetch(ctx, "http://localhost/meta")
			}
			require.ErrorIs(t, e, context.Canceled)
			zeroResult(t, r)
			ok, e := c.Fetch(t.Context(), "http://localhost/recovered")
			require.NoError(t, e)
			assert.Equal(t, sha256.Sum256(nil), ok.SHA256)
		})
	}
}
