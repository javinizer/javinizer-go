package guardcheck

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func blocked(t *testing.T, e error) {
	t.Helper()
	if e == nil || !strings.Contains(e.Error(), "offline279:") {
		t.Fatalf("not guard-blocked: %v", e)
	}
}

func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}

func blockedConn(t *testing.T, c net.Conn, e error) {
	t.Helper()
	if c != nil {
		c.Close()
	}
	blocked(t, e)
}

func TestExternalBeforeDNS(t *testing.T) {
	var calls atomic.Int32
	r := &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		calls.Add(1)
		return nil, errors.New("unexpected resolver call")
	}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, fn := range []func() error{
		func() error { _, e := r.LookupHost(ctx, "synthetic.invalid"); return e },
		func() error { _, e := r.LookupIPAddr(ctx, "synthetic.invalid"); return e },
		func() error { _, e := r.LookupIP(ctx, "ip", "synthetic.invalid"); return e },
		func() error { _, e := r.LookupNetIP(ctx, "ip", "synthetic.invalid"); return e },
		func() error { _, e := r.LookupCNAME(ctx, "synthetic.invalid"); return e },
		func() error { _, _, e := r.LookupSRV(ctx, "x", "tcp", "synthetic.invalid"); return e },
		func() error { _, e := r.LookupMX(ctx, "synthetic.invalid"); return e },
		func() error { _, e := r.LookupNS(ctx, "synthetic.invalid"); return e },
		func() error { _, e := r.LookupTXT(ctx, "synthetic.invalid"); return e },
		func() error { _, e := r.LookupAddr(ctx, "192.0.2.1"); return e },
	} {
		blocked(t, fn())
	}
	d := net.Dialer{Resolver: r, Timeout: time.Second}
	for _, n := range []string{"tcp", "tcp4", "udp", "udp4"} {
		for _, a := range []string{"synthetic.invalid:80", "192.0.2.1:80"} {
			c, e := d.DialContext(ctx, n, a)
			blockedConn(t, c, e)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("DNS resolver called %d times", calls.Load())
	}
}

func TestDirectDialAndUDPWrites(t *testing.T) {
	ip := net.ParseIP("192.0.2.1")
	_, e := net.DialTCP("tcp", nil, &net.TCPAddr{IP: ip, Port: -1})
	blocked(t, e)
	_, e = net.DialUDP("udp", nil, &net.UDPAddr{IP: ip, Port: -1})
	blocked(t, e)
	c, e := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	must(t, e)
	must(t, c.Close())
	a, ap := &net.UDPAddr{IP: ip, Port: 80}, netip.MustParseAddrPort("192.0.2.1:80")
	for _, fn := range []func() error{
		func() error { _, e := c.WriteToUDP([]byte("x"), a); return e },
		func() error { _, e := c.WriteToUDPAddrPort([]byte("x"), ap); return e },
		func() error { _, _, e := c.WriteMsgUDP([]byte("x"), nil, a); return e },
		func() error { _, _, e := c.WriteMsgUDPAddrPort([]byte("x"), nil, ap); return e },
	} {
		blocked(t, fn())
	}
}

func TestLoopbackAllowed(t *testing.T) {
	l, e := net.Listen("tcp4", "127.0.0.1:0")
	must(t, e)
	defer l.Close()
	go func() {
		if c, e := l.Accept(); e == nil {
			c.Close()
		}
	}()
	c, e := net.DialTimeout("tcp", l.Addr().String(), time.Second)
	must(t, e)
	c.Close()
	u, e := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	must(t, e)
	defer u.Close()
	d, e := net.DialUDP("udp4", nil, u.LocalAddr().(*net.UDPAddr))
	must(t, e)
	defer d.Close()
	_, e = d.Write([]byte("ok"))
	must(t, e)
	u.SetReadDeadline(time.Now().Add(time.Second))
	b := make([]byte, 8)
	if n, _, e := u.ReadFromUDP(b); e != nil || string(b[:n]) != "ok" {
		t.Fatal(fmt.Sprint(n, e))
	}
	if a, e := net.LookupHost("localhost"); e != nil || len(a) == 0 {
		t.Fatal(a, e)
	}
}
