package ssrf

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func useTestLookup(t *testing.T, hosts map[string][]net.IP) {
	t.Helper()
	t.Cleanup(setLookupIPForTest(func(host string) ([]net.IP, error) {
		if ips, ok := hosts[host]; ok {
			return ips, nil
		}
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		return nil, fmt.Errorf("unexpected lookup: %s", host)
	}))
}

func newClientWithTestDial(t *testing.T, dial func(context.Context, string, string) (net.Conn, error)) *http.Client {
	t.Helper()
	orig := http.DefaultTransport
	tr := orig.(*http.Transport).Clone()
	tr.DialContext = dial
	http.DefaultTransport = tr
	t.Cleanup(func() { http.DefaultTransport = orig; tr.CloseIdleConnections() })
	c := NewSSRFSafeClient(5 * time.Second)
	t.Cleanup(c.CloseIdleConnections)
	return c
}

func TestIPURLCIDRsAndResolver(t *testing.T) {
	for _, tc := range []struct {
		ip   string
		want bool
	}{
		{"", false}, {"10.0.0.1", true}, {"172.16.0.1", true}, {"172.31.255.255", true},
		{"192.168.1.1", true}, {"169.254.169.254", true}, {"127.0.0.1", true}, {"0.0.0.0", true},
		{"224.0.0.1", true}, {"::1", true}, {"fe80::1", true}, {"ff02::1", true},
		{"8.8.8.8", false}, {"172.15.0.1", false}, {"172.32.0.1", false},
	} {
		assert.Equal(t, tc.want, isPrivateIP(net.ParseIP(tc.ip)), tc.ip)
	}

	lookups := 0
	t.Cleanup(setLookupIPForTest(func(string) ([]net.IP, error) { lookups++; return nil, errors.New("x") }))
	require.ErrorContains(t, CheckURL("https://public.test/%zz"), "invalid URL:")
	assert.Zero(t, lookups)

	useTestLookup(t, map[string][]net.IP{
		"pub.test": {net.ParseIP("203.0.113.10")}, "priv.test": {net.ParseIP("10.0.0.1")},
		"mix.test": {net.ParseIP("203.0.113.10"), net.ParseIP("10.0.0.1")},
		"mc4.test": {net.ParseIP("224.0.0.1")}, "mc6.test": {net.ParseIP("ff02::1")},
	})
	for _, tc := range []struct{ raw, want string }{
		{"http://pub.test/", ""}, {"https://pub.test/", ""}, {"http://203.0.113.10/", ""},
		{"http://10.0.0.1/", "private/internal IP"}, {"http://127.0.0.1/", "private/internal IP"},
		{"http://[::1]/", "private/internal IP"}, {"http://priv.test/", "private/internal IP"},
		{"http://mix.test/", "private/internal IP"}, {"https://mc4.test/", "private/internal IP"},
		{"https://mc6.test/", "private/internal IP"}, {"http://unknown.test/", "failed to resolve hostname"},
		{"ftp://pub.test/", "non-http(s) scheme"}, {"", "non-http(s) scheme"}, {"http:///path", "empty hostname"},
	} {
		err := CheckURL(tc.raw)
		if tc.want == "" {
			assert.NoError(t, err, tc.raw)
		} else {
			require.ErrorContains(t, err, tc.want, tc.raw)
		}
	}
	for _, ips := range [][]net.IP{nil, {nil}, {{1, 2, 3}}} {
		restore := setLookupIPForTest(func(string) ([]net.IP, error) { return ips, nil })
		require.Error(t, CheckURL("https://pub.test/"))
		restore()
	}

	dnsCalled := false
	t.Cleanup(setLookupIPForTest(func(string) ([]net.IP, error) { dnsCalled = true; return []net.IP{net.ParseIP("10.0.4.41")}, nil }))
	for _, u := range []string{"https://awsimgsrc.dmm.co.jp/a.jpg", "http://pics.dmm.co.jp./b.jpg", "https://93.184.216.34/c.jpg"} {
		require.NoError(t, CheckProxiedURL(u))
	}
	assert.False(t, dnsCalled)
	for _, tc := range []struct{ raw, want string }{
		{"://bad", "invalid URL"}, {"ftp://a.test/x", "non-http(s) scheme"}, {"https:///p", "empty hostname"},
		{"http://10.0.4.41/a", "private/internal IP"}, {"http://[fe80::1%25eth0]/a", "private/internal IP"},
		{"http://localhost./a", "local/internal hostname"}, {"http://api.localhost/a", "local/internal hostname"},
		{"http://nas.local/a", "local/internal hostname"}, {"http://metadata.google.internal/a", "local/internal hostname"},
	} {
		require.ErrorContains(t, CheckProxiedURL(tc.raw), tc.want)
	}
	assert.True(t, IsLocalHostname("LOCALHOST.") && IsLocalHostname("a.local") && !IsLocalHostname("dmm.co.jp"))

	cidrs, invalid := ParseCIDRs(" 192.168.1.0/24 , , 192.168.1.131 , ::1 , fd00::/8 , 10.0.0.1/99 , bad ")
	require.True(t, len(cidrs) == 4 && len(invalid) == 2)
	emptyC, emptyI := ParseCIDRs("")
	assert.True(t, len(emptyC) == 0 && len(emptyI) == 0)

	t.Setenv(ProxyTrustedCIDRsEnv, "127.0.0.1/32, bad, 10.0.0.1")
	pc, pi := ProxyTrustedCIDRsFromEnv()
	require.True(t, len(pc) == 2 && len(pi) == 1)

	t.Setenv(TrustedMediaCIDRsEnv, "10.0.3.0/24, invalid")
	mc, mi := TrustedMediaCIDRsFromEnv()
	require.True(t, len(mc) == 1 && len(mi) == 1)
	useTestLookup(t, map[string][]net.IP{"m.test": {net.ParseIP("10.0.3.69")}, "o.test": {net.ParseIP("10.0.4.1")}})
	assert.Error(t, CheckURL("https://m.test/a.jpg"))
	assert.NoError(t, CheckURLWithAllowedCIDRs("https://m.test/a.jpg", mc))
	assert.Error(t, CheckURLWithAllowedCIDRs("https://o.test/a.jpg", mc))

	assert.NoError(t, ValidateConfigTrustedMediaCIDRs(nil))
	assert.NoError(t, ValidateConfigTrustedMediaCIDRs([]string{"10.0.3.0/24", "198.18.0.0/15", "10.0.3.64", "fc00::/7"}))
	for _, bad := range [][]string{{""}, {" "}, {"10.0.3.0/24, 198.18.0.0/15"}, {"bad"}, {"127.0.0.1/32"}, {"126.0.0.0/7"}, {"0.0.0.0/0"}, {"169.254.169.254"}, {"::1"}, {"fe80::/10"}, {"::/0"}, {"::ffff:127.0.0.1/128"}, {"::ffff:169.254.1.1/128"}} {
		assert.Error(t, ValidateConfigTrustedMediaCIDRs(bad), bad)
	}

	const addr = "203.0.113.20"
	calls := 0
	t.Cleanup(SetLookupIPForTest(func(string) ([]net.IP, error) { calls++; return []net.IP{net.ParseIP("127.0.0.1")}, nil }))
	_, err := resolvePublicIPs(t.Context(), addr)
	require.ErrorContains(t, err, "private/internal IP")
	t.Run("nil restores default", func(t *testing.T) {
		t.Cleanup(SetLookupIPForTest(nil))
		ips, err := resolvePublicIPs(t.Context(), addr)
		require.True(t, err == nil && len(ips) == 1 && ips[0].Equal(net.ParseIP(addr)))
	})
	_, err = resolvePublicIPs(t.Context(), addr)
	require.True(t, err != nil && calls == 2)
}

func TestRedirectsPinnedDialerAndFailover(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://priv.redirect.test/", http.StatusFound)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	useTestLookup(t, map[string][]net.IP{u.Hostname(): {net.ParseIP("203.0.113.10")}, "priv.redirect.test": {net.ParseIP("192.168.1.1")}, "pub.test": {net.ParseIP("203.0.113.10")}})
	client := newClientWithTestDial(t, func(ctx context.Context, netw, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, netw, u.Host)
	})
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/r", nil)
	if resp, err := client.Do(req); err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected redirect error")
	} else {
		require.ErrorContains(t, err, "redirect to private/internal IP")
	}
	pubReq, _ := http.NewRequest(http.MethodGet, "http://pub.test/p", nil)
	assert.NoError(t, checkRedirect(pubReq, []*http.Request{{}}))
	assert.ErrorContains(t, checkRedirect(pubReq, make([]*http.Request, 10)), "too many redirects")

	tr := &http.Transport{}
	c2 := NewSSRFSafeClientWithTransport(tr, 5*time.Second)
	require.True(t, c2.Transport == tr && c2.CheckRedirect != nil)
	useTestLookup(t, nil)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			if c, e := ln.Accept(); e == nil {
				_ = c.Close()
			} else {
				return
			}
		}
	}()
	_, err = NewPinnedDialer(nil, 0).Dial("tcp", ln.Addr().String())
	require.ErrorContains(t, err, "SSRF blocked")
	_, loopNet, _ := net.ParseCIDR("127.0.0.1/32")
	allowed := NewPinnedDialer([]*net.IPNet{nil, loopNet}, 5*time.Second)
	c, err := allowed.Dial("tcp", ln.Addr().String())
	require.NoError(t, err)
	_ = c.Close()
	c, err = allowed.DialContext(t.Context(), "tcp", ln.Addr().String())
	require.NoError(t, err)
	_ = c.Close()

	v4a, v4b := net.ParseIP("93.184.216.34"), net.ParseIP("93.184.216.35")
	v6a, v6b, v6c := net.ParseIP("2001:db8::1"), net.ParseIP("2001:db8::2"), net.ParseIP("2001:db8::3")
	assert.Equal(t, []net.IP{v6a}, interleaveAddressFamilies([]net.IP{v6a}))
	assert.Equal(t, []net.IP{v4a, v4b, v4a}, interleaveAddressFamilies([]net.IP{v4a, v4b, v4a}))
	assert.Equal(t, []net.IP{v6a, v4a, v6b, v4b, v6c}, interleaveAddressFamilies([]net.IP{v6a, v6b, v6c, v4a, v4b}))
	assert.Equal(t, []net.IP{v4a, v6a, v4b, v6b}, interleaveAddressFamilies([]net.IP{v4a, v4b, v6a, v6b}))

	marker := errors.New("dial refused")
	for _, tc := range []struct {
		netw, addr string
		ips        []net.IP
		want       []string
	}{
		{"tcp", "p.test:443", []net.IP{net.ParseIP("203.0.113.1"), net.ParseIP("203.0.113.2")}, []string{"203.0.113.1:443", "203.0.113.2:443"}},
		{"tcp4", "p.test:443", []net.IP{v6a, net.ParseIP("203.0.113.1")}, []string{"203.0.113.1:443"}},
		{"tcp6", "p.test:443", []net.IP{net.ParseIP("203.0.113.1"), v6a}, []string{"[2001:db8::1]:443"}},
		{"tcp", "p.test:443", []net.IP{net.ParseIP("203.0.113.1"), net.ParseIP("10.0.0.1")}, nil},
		{"tcp", "p.test:443", []net.IP{net.ParseIP("::ffff:127.0.0.1")}, nil},
		{"tcp", "p.test:443", []net.IP{{1, 2, 3}}, nil}, {"tcp", "p.test:443", []net.IP{nil}, nil},
		{"tcp", "p.test:443", nil, nil}, {"tcp6", "p.test:443", []net.IP{net.ParseIP("203.0.113.1")}, nil},
		{"tcp", "p.test", nil, nil}, {"tcp", "p.test:https", nil, nil}, {"tcp", "p.test:0", nil, nil},
		{"tcp", "p.test:65536", nil, nil}, {"tcp", ":443", nil, nil}, {"udp", "p.test:443", nil, nil},
	} {
		useTestLookup(t, map[string][]net.IP{"p.test": tc.ips})
		var got []string
		dial := pinnedDialerWithTimeout(func(_ context.Context, _, a string) (net.Conn, error) { got = append(got, a); return nil, marker }, nil, 30*time.Second)
		_, err := dial(t.Context(), tc.netw, tc.addr)
		require.Error(t, err)
		assert.Equal(t, tc.want, got)
	}

	proxyU, _ := url.Parse("http://proxy.test:3128")
	for _, legacy := range []bool{false, true} {
		pt := &http.Transport{Proxy: http.ProxyURL(proxyU)}
		called := false
		if legacy {
			pt.DialTLS = func(string, string) (net.Conn, error) { called = true; return nil, nil }
		} else {
			pt.DialTLSContext = func(context.Context, string, string) (net.Conn, error) { called = true; return nil, nil }
		}
		require.Same(t, pt, WrapTransportWithSSRFCheck(pt))
		_, err := pt.DialTLSContext(t.Context(), "tcp", "t.test:443")
		require.True(t, err != nil && !called)
	}

	useTestLookup(t, map[string][]net.IP{"p.test": {v6a, v6b, v4a}})
	c1, s1 := net.Pipe()
	defer func() { _ = c1.Close(); _ = s1.Close() }()
	var dialed []string
	dt := &http.Transport{DialContext: func(_ context.Context, _, a string) (net.Conn, error) {
		dialed = append(dialed, a)
		if len(dialed) == 1 {
			return nil, errors.New("v6 fail")
		}
		return c1, nil
	}}
	WrapTransportWithSSRFCheck(dt, 5*time.Second)
	conn, err := dt.DialContext(t.Context(), "tcp", "p.test:443")
	require.True(t, err == nil && conn == c1)
	assert.Equal(t, []string{"[2001:db8::1]:443", "93.184.216.34:443"}, dialed)

	useTestLookup(t, map[string][]net.IP{"p.test": {net.ParseIP("203.0.113.1"), net.ParseIP("203.0.113.2")}})
	ctx, cancel := context.WithCancel(t.Context())
	calls := 0
	d := pinnedDialerWithTimeout(func(_ context.Context, _, _ string) (net.Conn, error) { calls++; cancel(); return nil, errors.New("f") }, nil, 30*time.Second)
	_, err = d(ctx, "tcp", "p.test:443")
	require.ErrorIs(t, err, context.Canceled)
	_, err = d(ctx, "tcp", "p.test:443")
	require.True(t, errors.Is(err, context.Canceled) && calls == 1)

	dlCtx, dlCn := context.WithDeadline(t.Context(), time.Now().Add(time.Minute))
	defer dlCn()
	nCalls := 0
	d2 := pinnedDialerWithTimeout(func(a context.Context, _, _ string) (net.Conn, error) {
		if nCalls++; nCalls == 2 {
			dlCn()
			return nil, a.Err()
		}
		return nil, errors.New("f")
	}, nil, 2*time.Minute)
	_, err = d2(dlCtx, "tcp", "p.test:443")
	require.True(t, errors.Is(err, context.Canceled) && nCalls == 2)

	customCalls := 0
	ct := &http.Transport{DialContext: func(c context.Context, _, _ string) (net.Conn, error) {
		customCalls++
		_, ok := c.Deadline()
		assert.False(t, ok)
		return nil, errors.New("c")
	}}
	WrapTransportWithSSRFCheck(ct)
	_, err = ct.DialContext(t.Context(), "tcp", "p.test:443")
	require.True(t, err != nil && customCalls == 1)

	for _, budget := range []time.Duration{time.Hour, 0} {
		fCtx, fCn := context.WithCancel(t.Context())
		t.Cleanup(setLookupIPContextForTest(func(rc context.Context, _ string) ([]net.IP, error) {
			_, ok := rc.Deadline()
			assert.True(t, ok)
			fCn()
			return []net.IP{net.ParseIP("203.0.113.1")}, nil
		}))
		ft := &http.Transport{}
		if budget > 0 {
			WrapTransportWithSSRFCheck(ft, budget)
		} else {
			WrapTransportWithSSRFCheck(ft)
		}
		_, err := ft.DialContext(fCtx, "tcp", "p.test:443")
		require.ErrorIs(t, err, context.Canceled)
	}

	t.Cleanup(setLookupIPContextForTest(func(context.Context, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("203.0.113.1"), v6a, net.ParseIP("203.0.113.2")}, nil
	}))
	var addrs []string
	bt := &http.Transport{DialContext: func(_ context.Context, _, a string) (net.Conn, error) {
		addrs = append(addrs, a)
		if len(addrs) == 1 {
			return nil, errors.New("f")
		}
		return c1, nil
	}}
	WrapTransportWithSSRFCheck(bt, time.Hour)
	conn, err = bt.DialContext(t.Context(), "tcp4", "p.test:443")
	require.True(t, err == nil && conn == c1)
	assert.Equal(t, []string{"203.0.113.1:443", "203.0.113.2:443"}, addrs)
}
