package httpclient

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ssrf"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubDownloadProxyResolver struct {
	domains                        []string
	downloadOverride, scraperProxy *models.ProxyConfig
}

func (s stubDownloadProxyResolver) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	h := normalizeMediaHost(host)
	for _, d := range s.domains {
		if d = strings.ToLower(strings.TrimSpace(d)); h == d || strings.HasSuffix(h, "."+d) {
			return s.downloadOverride, s.scraperProxy, true
		}
	}
	return nil, nil, false
}

func startMockSOCKS5DomainProxy(t *testing.T, body string) (string, *sync.Mutex, *[]string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	var mu sync.Mutex
	var targets []string
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				readN := func(n int) ([]byte, bool) {
					b := make([]byte, n)
					_, err := io.ReadFull(c, b)
					return b, err == nil
				}
				hdr, ok := readN(2)
				if !ok {
					return
				}
				if _, ok = readN(int(hdr[1])); !ok {
					return
				}
				if _, err := c.Write([]byte{0x05, 0x00}); err != nil {
					return
				}
				reqHdr, ok := readN(4)
				if !ok {
					return
				}
				var host string
				switch reqHdr[3] {
				case 0x01:
					ip, ok := readN(4)
					if !ok {
						return
					}
					host = net.IP(ip).String()
				case 0x03:
					l, ok := readN(1)
					if !ok {
						return
					}
					name, ok := readN(int(l[0]))
					if !ok {
						return
					}
					host = string(name)
				default:
					return
				}
				portBuf, ok := readN(2)
				if !ok {
					return
				}
				mu.Lock()
				targets = append(targets, fmt.Sprintf("%s:%d", host, binary.BigEndian.Uint16(portBuf)))
				mu.Unlock()
				if _, err := c.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0}); err != nil {
					return
				}
				if _, err := http.ReadRequest(bufio.NewReader(c)); err != nil {
					return
				}
				_, _ = fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
			}(conn)
		}
	}()
	return "socks5://" + ln.Addr().String(), &mu, &targets
}

func TestNewProxyHostSSRFSafeTransport(t *testing.T) {
	stubLookupIP(t, "10.0.4.41", nil)
	_, loopNet, err := net.ParseCIDR("127.0.0.1/32")
	require.NoError(t, err)
	trusted := []*net.IPNet{loopNet}

	tr, err := NewProxyHostSSRFSafeTransport(nil, trusted, 5*time.Second)
	require.NoError(t, err)
	_, err = tr.DialContext(context.Background(), "tcp", "10.0.4.41:80")
	require.ErrorContains(t, err, "SSRF blocked")
	_, err = NewProxyHostSSRFSafeTransport(&models.ProxyProfile{URL: "://bad"}, trusted, 5*time.Second)
	require.Error(t, err)

	var seenHost string
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seenHost = r.Host; _, _ = w.Write([]byte("ok-http")) }))
	defer proxySrv.Close()
	proxyURL, err := url.Parse(proxySrv.URL)
	require.NoError(t, err)
	blockedTr, err := NewProxyHostSSRFSafeTransport(&models.ProxyProfile{URL: proxySrv.URL}, nil, 5*time.Second)
	require.NoError(t, err)
	_, err = blockedTr.DialContext(context.Background(), "tcp", proxyURL.Host)
	require.ErrorContains(t, err, "SSRF blocked")

	httpTr, err := NewProxyHostSSRFSafeTransport(&models.ProxyProfile{URL: proxySrv.URL}, trusted, 5*time.Second)
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodGet, "http://awsimgsrc.dmm.co.jp/poster.jpg", nil)
	require.NoError(t, err)
	gotProxy, err := httpTr.Proxy(req)
	require.True(t, err == nil && gotProxy.String() == proxySrv.URL)

	resp, err := (&http.Client{Transport: httpTr, Timeout: 5 * time.Second}).Get("http://localhost/poster.jpg")
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, []string{"ok-http", "localhost"}, []string{string(body), seenHost})

	s5URL, mu, targets := startMockSOCKS5DomainProxy(t, "ok-socks5")
	s5Tr, err := NewProxyHostSSRFSafeTransport(&models.ProxyProfile{URL: s5URL}, trusted, 5*time.Second)
	require.True(t, err == nil && s5Tr.Proxy == nil)
	conn, err := s5Tr.DialContext(context.Background(), "tcp", "awsimgsrc.dmm.co.jp:80")
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	_, err = io.WriteString(conn, "GET /poster.jpg HTTP/1.1\r\nHost: awsimgsrc.dmm.co.jp\r\nConnection: close\r\n\r\n")
	require.NoError(t, err)
	rawResp, err := io.ReadAll(conn)
	require.NoError(t, err)
	assert.Contains(t, string(rawResp), "ok-socks5")
	mu.Lock()
	require.Equal(t, []string{"awsimgsrc.dmm.co.jp:80"}, *targets)
	mu.Unlock()
}

func TestMediaProxyHelpersAndTrustedCIDRs(t *testing.T) {
	stubLookupIP(t, "10.0.4.41", map[string]string{"public.example": "93.184.216.34", "img.example.test": "127.0.0.1", "other.example.test": "127.0.0.1"})
	globalProxy := models.ProxyConfig{Enabled: true, DefaultProfile: "default", Profiles: map[string]models.ProxyProfile{"default": {URL: "http://default.example:8080"}, "jp": {URL: "http://jp.example:8080"}}}
	standaloneDL := models.ProxyConfig{Enabled: true, DefaultProfile: "dl", Profiles: map[string]models.ProxyProfile{"dl": {URL: "http://dl.example:8080"}}}
	dmmRes := stubDownloadProxyResolver{domains: []string{"dmm.co.jp", "dmm.com"}, scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "jp"}}
	otherRes := stubDownloadProxyResolver{domains: []string{"javbus.com"}}
	dlOvRes := stubDownloadProxyResolver{domains: []string{"dmm.co.jp"}, downloadOverride: &models.ProxyConfig{Enabled: true, Profile: "jp"}}
	inhRes := stubDownloadProxyResolver{domains: []string{"dmm.co.jp"}}

	assert.True(t, nonEmptyProxyProfile(nil) == nil && nonEmptyProxyProfile(&models.ProxyProfile{URL: "  "}) == nil)
	for _, tc := range []struct {
		host string
		want bool
	}{{"", false}, {"localhost", false}, {"10.0.4.41", false}, {"fe80::1%eth0", false}, {"awsimgsrc.dmm.co.jp.", true}} {
		assert.Equal(t, tc.want, isRemoteProxyDNSAllowedHost(tc.host), tc.host)
	}
	for _, tc := range []struct {
		p    *models.ProxyProfile
		want bool
	}{{nil, false}, {&models.ProxyProfile{URL: "  "}, false}, {&models.ProxyProfile{URL: "://bad"}, false}, {&models.ProxyProfile{URL: "http://proxy.example:8080"}, true}} {
		assert.Equal(t, tc.want, isUsableProxyProfile(tc.p))
	}

	assert.Equal(t, "http://dl.example:8080", ResolveMediaProxyProfileForHost("awsimgsrc.dmm.co.jp", models.ProxyConfig{}, standaloneDL, []models.DownloadProxyResolver{dmmRes}).URL)
	assert.Equal(t, "http://jp.example:8080", ResolveMediaProxyProfileForHost("awsimgsrc.dmm.co.jp", globalProxy, models.ProxyConfig{Enabled: true, Profile: "jp"}, []models.DownloadProxyResolver{dmmRes}).URL)
	assert.Equal(t, "http://jp.example:8080", ResolveMediaProxyProfileForHost("awsimgsrc.dmm.co.jp", globalProxy, models.ProxyConfig{}, []models.DownloadProxyResolver{otherRes, dlOvRes}).URL)
	assert.Equal(t, "http://default.example:8080", ResolveMediaProxyProfileForHost("awsimgsrc.dmm.co.jp", globalProxy, models.ProxyConfig{}, []models.DownloadProxyResolver{inhRes}).URL)
	assert.True(t, ResolveMediaProxyProfileForHost("awsimgsrc.dmm.co.jp", models.ProxyConfig{}, models.ProxyConfig{}, []models.DownloadProxyResolver{dmmRes}) == nil && ResolveMediaProxyProfile(models.ProxyConfig{}, models.ProxyConfig{}) == nil)
	assert.Equal(t, "http://default.example:8080", ResolveMediaProxyProfile(globalProxy, models.ProxyConfig{}).URL)

	p, remote := HostUsesScraperMediaProxy("awsimgsrc.dmm.co.jp.", globalProxy, models.ProxyConfig{}, []models.DownloadProxyResolver{dmmRes})
	assert.True(t, p != nil && remote)
	for _, host := range []string{"10.0.4.41", "other.example"} {
		p, remote = HostUsesScraperMediaProxy(host, globalProxy, models.ProxyConfig{}, []models.DownloadProxyResolver{dmmRes})
		assert.True(t, p != nil && !remote)
	}
	p, remote = HostUsesScraperMediaProxy("awsimgsrc.dmm.co.jp", models.ProxyConfig{}, models.ProxyConfig{}, []models.DownloadProxyResolver{dmmRes})
	assert.True(t, p == nil && !remote)

	badGlobal := models.ProxyConfig{Enabled: true, DefaultProfile: "bad", Profiles: map[string]models.ProxyProfile{"bad": {URL: "://bad"}}}
	badRes := stubDownloadProxyResolver{domains: []string{"dmm.co.jp"}, scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "bad"}}
	p, remote = HostUsesScraperMediaProxy("awsimgsrc.dmm.co.jp", badGlobal, models.ProxyConfig{}, []models.DownloadProxyResolver{badRes})
	assert.True(t, p != nil && !remote)

	for _, tc := range []struct {
		u       string
		gp      models.ProxyConfig
		res     []models.DownloadProxyResolver
		wantErr string
	}{
		{"https://awsimgsrc.dmm.co.jp/a.jpg", globalProxy, []models.DownloadProxyResolver{dmmRes}, ""},
		{"https://public.example/a.jpg", globalProxy, []models.DownloadProxyResolver{dmmRes}, ""},
		{"ftp://awsimgsrc.dmm.co.jp/a.jpg", globalProxy, []models.DownloadProxyResolver{dmmRes}, "non-http(s) scheme"},
		{"://bad", globalProxy, []models.DownloadProxyResolver{dmmRes}, "invalid URL"},
		{"https://awsimgsrc.dmm.co.jp/a.jpg", models.ProxyConfig{}, []models.DownloadProxyResolver{dmmRes}, "SSRF blocked"},
		{"https://evil.example/a.jpg", globalProxy, []models.DownloadProxyResolver{dmmRes}, "SSRF blocked"},
		{"https://awsimgsrc.dmm.co.jp/a.jpg", badGlobal, []models.DownloadProxyResolver{badRes}, "SSRF blocked"},
	} {
		err := CheckMediaURL(tc.u, tc.gp, models.ProxyConfig{}, tc.res)
		if tc.wantErr == "" {
			require.NoError(t, err, tc.u)
		} else {
			require.ErrorContains(t, err, tc.wantErr, tc.u)
		}
	}

	t.Setenv(ssrf.TrustedMediaCIDRsEnv, "not-a-cidr, 127.0.0.1/32")
	cidrs := mediaTrustedCIDRs("bad-config-cidr", "10.0.3.0/24")
	require.Len(t, cidrs, 2)
	assert.Equal(t, []string{"127.0.0.1/32", "10.0.3.0/24"}, []string{cidrs[0].String(), cidrs[1].String()})

	claimed := []models.DownloadProxyResolver{stubDownloadProxyResolver{domains: []string{"img.example.test"}}}
	assert.Equal(t, []bool{false, false, false, true}, []bool{hostClaimedByScraper("localhost", claimed), hostClaimedByScraper("127.0.0.1", claimed), hostClaimedByScraper("other.example.test", claimed), hostClaimedByScraper("img.example.test", claimed)})
	assert.Error(t, CheckMediaURL("http://127.0.0.1:8080/a.jpg", models.ProxyConfig{}, models.ProxyConfig{}, claimed))
	assert.Error(t, CheckMediaURL("http://other.example.test/a.jpg", models.ProxyConfig{}, models.ProxyConfig{}, claimed))
	assert.NoError(t, CheckMediaURL("http://img.example.test/a.jpg", models.ProxyConfig{}, models.ProxyConfig{}, claimed))

	t.Setenv(ssrf.ProxyTrustedCIDRsEnv, "127.0.0.1/32,not-a-cidr")
	pCidrs := mediaProxyTrustedCIDRs()
	require.True(t, len(pCidrs) == 1 && pCidrs[0].String() == "127.0.0.1/32")

	ApplyTransportHeaderTimeout(nil, time.Second)
	trZero := &http.Transport{}
	ApplyTransportHeaderTimeout(trZero, 0)
	assert.Zero(t, trZero.ResponseHeaderTimeout)
	ApplyTransportHeaderTimeout(trZero, 2*time.Second)
	assert.NotNil(t, trZero.DialContext)
	var dialCalled bool
	trCustom := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		dialCalled = true
		_, ok := ctx.Deadline()
		assert.True(t, ok)
		return nil, fmt.Errorf("dial stopped")
	}}
	ApplyTransportHeaderTimeout(trCustom, 2*time.Second)
	_, err := trCustom.DialContext(context.Background(), "tcp", "127.0.0.1:1")
	require.True(t, err != nil && dialCalled)
}

func TestAdaptiveMediaProxyHTTPClient(t *testing.T) {
	t.Setenv(ssrf.ProxyTrustedCIDRsEnv, "127.0.0.1/32")
	var proxyHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { proxyHits.Add(1); _, _ = w.Write([]byte("proxied-ok")) }))
	defer proxySrv.Close()
	stubLookupIP(t, "10.0.4.41", map[string]string{"localhost": "93.184.216.34"})

	_, err := NewAdaptiveMediaProxyHTTPClient(models.ProxyConfig{}, models.ProxyConfig{}, nil, 5*time.Second, 0).Get("http://127.0.0.1/blocked")
	require.ErrorContains(t, err, "SSRF blocked")
	validGlobal := models.ProxyConfig{Enabled: true, DefaultProfile: "jp", Profiles: map[string]models.ProxyProfile{"jp": {URL: proxySrv.URL}, "bad": {URL: "://bad"}}}
	invalidGlobal := models.ProxyConfig{Enabled: true, DefaultProfile: "bad", Profiles: map[string]models.ProxyProfile{"bad": {URL: "://bad"}}}
	for _, ht := range []time.Duration{0, 2 * time.Second} {
		resp, err := NewAdaptiveMediaProxyHTTPClient(validGlobal, models.ProxyConfig{}, nil, 5*time.Second, ht).Get("http://localhost/poster.jpg")
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
	}
	_, err = NewAdaptiveMediaProxyHTTPClient(invalidGlobal, models.ProxyConfig{}, nil, 5*time.Second, 0).Get("http://127.0.0.1/blocked")
	require.ErrorContains(t, err, "SSRF blocked")

	resolvers := []models.DownloadProxyResolver{
		stubDownloadProxyResolver{domains: []string{"dmm.co.jp", "dmm.com"}, scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "jp"}},
		stubDownloadProxyResolver{domains: []string{"localhost"}, scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "jp"}},
		stubDownloadProxyResolver{domains: []string{"127.0.0.1"}, scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "bad"}},
	}
	adaptive := NewAdaptiveMediaProxyHTTPClient(validGlobal, models.ProxyConfig{}, resolvers, 5*time.Second, 2*time.Second)
	defer adaptive.CloseIdleConnections()
	before := proxyHits.Load()
	for range 2 {
		resp, err := adaptive.Get("http://localhost/poster.jpg")
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
	}
	assert.Equal(t, before+2, proxyHits.Load())
	_, err = adaptive.Get("http://127.0.0.1/blocked")
	require.ErrorContains(t, err, "SSRF blocked")

	dmmReq, _ := http.NewRequest(http.MethodGet, "http://pics.dmm.co.jp/ok.jpg", nil)
	require.NoError(t, adaptive.CheckRedirect(dmmReq, []*http.Request{dmmReq}))
	for _, u := range []string{"http://127.0.0.1/secret", "http://evil.example/secret"} {
		r, _ := http.NewRequest(http.MethodGet, u, nil)
		require.ErrorContains(t, adaptive.CheckRedirect(r, []*http.Request{dmmReq}), "SSRF blocked: redirect to private/internal IP")
	}
	require.ErrorContains(t, adaptive.CheckRedirect(dmmReq, make([]*http.Request, 10)), "too many redirects")

	rt := adaptive.Transport.(*adaptiveMediaProxyRoundTripper)
	d1 := rt.roundTripperForProfile(nil, false)
	assert.True(t, d1 == rt.roundTripperForProfile(nil, false) && d1 == rt.roundTripperForProfile(&models.ProxyProfile{URL: "://bad"}, true))
	remoteRT := rt.roundTripperForProfile(&models.ProxyProfile{URL: proxySrv.URL}, true)
	assert.Same(t, remoteRT, rt.roundTripperForProfile(&models.ProxyProfile{URL: proxySrv.URL}, true))
	loopReq, _ := http.NewRequest(http.MethodGet, "http://localhost/ok.jpg", nil)
	resp, err := remoteRT.RoundTrip(loopReq)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	t.Setenv(ssrf.TrustedMediaCIDRsEnv, "10.0.3.0/24")
	trt := NewAdaptiveMediaProxyHTTPClient(models.ProxyConfig{}, models.ProxyConfig{}, []models.DownloadProxyResolver{stubDownloadProxyResolver{domains: []string{"awsimgsrc.dmm.co.jp"}}}, 0, 0).Transport.(*adaptiveMediaProxyRoundTripper)
	assert.Same(t, trt.directTrustedLocked(), trt.directTrustedLocked())
	trt.directTrusted = recoveryRoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://awsimgsrc.dmm.co.jp/a.jpg", nil)
	resp, err = trt.RoundTrip(req)
	require.True(t, err == nil && resp.StatusCode == 200)
}

func probeJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, w, h)), nil))
	return buf.Bytes()
}

func TestProbeImageSizeAndImageClientRouting(t *testing.T) {
	padded := append(append([]byte{}, probeJPEG(t, 1200, 850)...), make([]byte, 4*imageProbeBytes)...)
	for _, tc := range []struct {
		handler   http.HandlerFunc
		wantW, st int
		wantErr   string
	}{
		{func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "bytes=0-65535", r.Header.Get("Range"))
			http.ServeContent(w, r, "x.jpg", time.Time{}, bytes.NewReader(padded))
		}, 1200, 206, ""},
		{func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(padded) }, 1200, 200, ""},
		{http.NotFound, 0, 404, "status 404"},
		{func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html></html>")) }, 0, 200, "decode image header"},
	} {
		srv := httptest.NewServer(tc.handler)
		w, h, status, err := ProbeImageSize(context.Background(), resty.New(), srv.URL+"/x.jpg")
		srv.Close()
		assert.Equal(t, tc.st, status)
		if tc.wantErr != "" {
			require.ErrorContains(t, err, tc.wantErr)
		} else {
			require.True(t, err == nil && w == tc.wantW && h == 850)
		}
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	_, _, st, err := ProbeImageSize(context.Background(), resty.New(), closed.URL+"/x.jpg")
	assert.True(t, err != nil && st == 0)

	small := probeJPEG(t, 12, 12)
	var scraperHits, dlHits atomic.Int32
	scraperSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { scraperHits.Add(1); _, _ = w.Write(small) }))
	defer scraperSrv.Close()
	dlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { dlHits.Add(1); _, _ = w.Write(small) }))
	defer dlSrv.Close()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(small) }))
	defer target.Close()
	global := &models.ProxyConfig{Enabled: true, DefaultProfile: "scraper", Profiles: map[string]models.ProxyProfile{"scraper": {URL: scraperSrv.URL}, "download": {URL: dlSrv.URL}}}
	for _, tc := range []struct {
		settings       models.ScraperSettings
		globalDL       *models.ProxyConfig
		wantScr, wantD int32
	}{
		{models.ScraperSettings{}, nil, 1, 0},
		{models.ScraperSettings{Proxy: &models.ProxyConfig{Enabled: true}, DownloadProxy: &models.ProxyConfig{Enabled: false}}, nil, 0, 0},
		{models.ScraperSettings{Proxy: &models.ProxyConfig{Enabled: false}}, nil, 0, 0},
		{models.ScraperSettings{Proxy: &models.ProxyConfig{Enabled: true, Profile: "scraper"}, DownloadProxy: &models.ProxyConfig{Enabled: false}}, &models.ProxyConfig{Enabled: true, Profile: "download"}, 0, 1},
	} {
		scraperHits.Store(0)
		dlHits.Store(0)
		var client *resty.Client
		if tc.globalDL != nil {
			client = NewImageClient(&tc.settings, global, tc.globalDL)
		} else {
			client = NewImageClient(&tc.settings, global)
		}
		w, h, st, err := ProbeImageSize(context.Background(), client, target.URL+"/x.jpg")
		require.True(t, err == nil && w == 12 && h == 12 && st == 200)
		assert.Equal(t, []int32{tc.wantScr, tc.wantD}, []int32{scraperHits.Load(), dlHits.Load()})
	}
}
