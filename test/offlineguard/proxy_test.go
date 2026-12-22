package guardcheck

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"
)

func blockedGet(t *testing.T, c *http.Client, target string) {
	t.Helper()
	resp, err := c.Get(target)
	if resp != nil {
		resp.Body.Close()
	}
	blocked(t, err)
}

func TestHTTPExternalTargetBlockedBeforeProxy(t *testing.T) {
	var hits, selectors atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); w.WriteHeader(http.StatusBadGateway) }))
	defer proxy.Close()
	u, err := url.Parse(proxy.URL)
	must(t, err)
	tr := &http.Transport{Proxy: func(*http.Request) (*url.URL, error) { selectors.Add(1); return u, nil }}
	defer tr.CloseIdleConnections()
	c := &http.Client{Transport: tr, Timeout: time.Second}
	for _, target := range []string{"http://synthetic.invalid/fixture", "https://synthetic.invalid/fixture", "http://192.0.2.1/fixture"} {
		blockedGet(t, c, target)
	}
	if hits.Load() != 0 || selectors.Load() != 0 {
		t.Fatalf("proxy calls: hits=%d selectors=%d", hits.Load(), selectors.Load())
	}
}

func TestHTTPExternalTargetBlockedBeforeSOCKS(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	must(t, err)
	defer l.Close()
	var hits atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, e := l.Accept()
			if e != nil {
				return
			}
			hits.Add(1)
			c.Close()
		}
	}()
	tr := &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "socks5", Host: l.Addr().String()})}
	defer tr.CloseIdleConnections()
	blockedGet(t, &http.Client{Transport: tr, Timeout: time.Second}, "https://synthetic.invalid/fixture")
	l.Close()
	<-done
	if hits.Load() != 0 {
		t.Fatalf("SOCKS connection attempts: %d", hits.Load())
	}
}

func TestInfrastructureProxyEndpointBlocked(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	must(t, err)
	defer l.Close()
	t.Setenv("OFFLINE279_BLOCKED_PROXY_URLS", "http://"+l.Addr().String())
	c, err := net.DialTimeout("tcp", l.Addr().String(), time.Second)
	blockedConn(t, c, err)
	c2, err := net.DialTCP("tcp", nil, l.Addr().(*net.TCPAddr))
	blockedConn(t, c2, err)
}

func TestHTTPLoopbackAllowed(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "local fixture") }))
	defer s.Close()
	resp, err := s.Client().Get(s.URL)
	must(t, err)
	defer resp.Body.Close()
	if b, err := io.ReadAll(resp.Body); err != nil || string(b) != "local fixture" {
		t.Fatalf("body=%q err=%v", b, err)
	}
}
