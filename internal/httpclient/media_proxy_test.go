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
	domains          []string
	downloadOverride *models.ProxyConfig
	scraperProxy     *models.ProxyConfig
}

func (s stubDownloadProxyResolver) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	h := strings.ToLower(strings.TrimSpace(host))
	for _, d := range s.domains {
		d = strings.ToLower(strings.TrimSpace(d))
		if h == d || strings.HasSuffix(h, "."+d) {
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
				hdr := make([]byte, 2)
				if _, err := io.ReadFull(c, hdr); err != nil {
					return
				}
				methods := make([]byte, hdr[1])
				if _, err := io.ReadFull(c, methods); err != nil {
					return
				}
				if _, err := c.Write([]byte{0x05, 0x00}); err != nil {
					return
				}
				reqHdr := make([]byte, 4)
				if _, err := io.ReadFull(c, reqHdr); err != nil {
					return
				}
				var host string
				switch reqHdr[3] {
				case 0x01:
					ip := make([]byte, 4)
					if _, err := io.ReadFull(c, ip); err != nil {
						return
					}
					host = net.IP(ip).String()
				case 0x03:
					l := make([]byte, 1)
					if _, err := io.ReadFull(c, l); err != nil {
						return
					}
					name := make([]byte, l[0])
					if _, err := io.ReadFull(c, name); err != nil {
						return
					}
					host = string(name)
				default:
					return
				}
				portBuf := make([]byte, 2)
				if _, err := io.ReadFull(c, portBuf); err != nil {
					return
				}
				port := binary.BigEndian.Uint16(portBuf)
				mu.Lock()
				targets = append(targets, fmt.Sprintf("%s:%d", host, port))
				mu.Unlock()
				if _, err := c.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0}); err != nil {
					return
				}
				br := bufio.NewReader(c)
				if _, err := http.ReadRequest(br); err != nil {
					return
				}
				resp := fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
				_, _ = c.Write([]byte(resp))
			}(conn)
		}
	}()

	return "socks5://" + ln.Addr().String(), &mu, &targets
}

func TestNewProxyHostSSRFSafeTransport(t *testing.T) {
	t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		return []net.IP{net.ParseIP("10.0.4.41")}, nil
	}))

	_, loopbackNet, err := net.ParseCIDR("127.0.0.1/32")
	require.NoError(t, err)
	trusted := []*net.IPNet{loopbackNet}

	t.Run("nil profile falls back to full SSRF check", func(t *testing.T) {
		tr, err := NewProxyHostSSRFSafeTransport(nil, trusted, 5*time.Second)
		require.NoError(t, err)
		_, err = tr.DialContext(context.Background(), "tcp", "10.0.4.41:80")
		require.ErrorContains(t, err, "SSRF blocked")
	})

	t.Run("invalid proxy URL returns error", func(t *testing.T) {
		_, err := NewProxyHostSSRFSafeTransport(&models.ProxyProfile{URL: "://bad"}, trusted, 5*time.Second)
		require.Error(t, err)
	})

	t.Run("HTTP proxy validates proxy host and delegates target hostname", func(t *testing.T) {
		var seenHost string
		proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seenHost = r.Host
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok-http"))
		}))
		defer proxySrv.Close()

		proxyURL, err := url.Parse(proxySrv.URL)
		require.NoError(t, err)

		blockedTr, err := NewProxyHostSSRFSafeTransport(&models.ProxyProfile{URL: proxySrv.URL}, nil, 5*time.Second)
		require.NoError(t, err)
		_, err = blockedTr.DialContext(context.Background(), "tcp", proxyURL.Host)
		require.ErrorContains(t, err, "SSRF blocked")

		tr, err := NewProxyHostSSRFSafeTransport(&models.ProxyProfile{URL: proxySrv.URL}, trusted, 5*time.Second)
		require.NoError(t, err)
		req, err := http.NewRequest(http.MethodGet, "http://awsimgsrc.dmm.co.jp/poster.jpg", nil)
		require.NoError(t, err)
		gotProxy, err := tr.Proxy(req)
		require.NoError(t, err)
		require.NotNil(t, gotProxy)
		assert.Equal(t, proxySrv.URL, gotProxy.String())

		resp, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Get("http://localhost/poster.jpg")
		require.NoError(t, err)
		body, _ := io.ReadAll(resp.Body)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, "ok-http", string(body))
		assert.Equal(t, "localhost", seenHost)
	})

	t.Run("SOCKS5 proxy sends target hostname remotely", func(t *testing.T) {
		proxyURL, mu, targets := startMockSOCKS5DomainProxy(t, "ok-socks5")
		tr, err := NewProxyHostSSRFSafeTransport(&models.ProxyProfile{URL: proxyURL}, trusted, 5*time.Second)
		require.NoError(t, err)
		assert.Nil(t, tr.Proxy)

		conn, err := tr.DialContext(context.Background(), "tcp", "awsimgsrc.dmm.co.jp:80")
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()
		_, err = io.WriteString(conn, "GET /poster.jpg HTTP/1.1\r\nHost: awsimgsrc.dmm.co.jp\r\nConnection: close\r\n\r\n")
		require.NoError(t, err)
		rawResp, err := io.ReadAll(conn)
		require.NoError(t, err)
		assert.Contains(t, string(rawResp), "ok-socks5")

		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, []string{"awsimgsrc.dmm.co.jp:80"}, *targets)
	})
}

func TestMediaProxyHelpersAndCheckMediaURL(t *testing.T) {
	t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		if host == "public.example" {
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		}
		return []net.IP{net.ParseIP("10.0.4.41")}, nil
	}))

	globalProxy := models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "default",
		Profiles: map[string]models.ProxyProfile{
			"default": {URL: "http://default.example:8080"},
			"jp":      {URL: "http://jp.example:8080"},
		},
	}
	standaloneDownloadProxy := models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "dl",
		Profiles: map[string]models.ProxyProfile{
			"dl": {URL: "http://dl.example:8080"},
		},
	}
	dmmResolver := stubDownloadProxyResolver{
		domains:      []string{"dmm.co.jp", "dmm.com"},
		scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "jp"},
	}

	assert.Nil(t, nonEmptyProxyProfile(nil))
	assert.Nil(t, nonEmptyProxyProfile(&models.ProxyProfile{URL: "  "}))
	assert.False(t, isRemoteProxyDNSAllowedHost(""))
	assert.False(t, isRemoteProxyDNSAllowedHost("localhost"))
	assert.False(t, isRemoteProxyDNSAllowedHost("10.0.4.41"))
	assert.False(t, isRemoteProxyDNSAllowedHost("fe80::1%eth0"))
	assert.True(t, isRemoteProxyDNSAllowedHost("awsimgsrc.dmm.co.jp."))

	got := ResolveMediaProxyProfileForHost("awsimgsrc.dmm.co.jp", models.ProxyConfig{}, standaloneDownloadProxy, []models.DownloadProxyResolver{dmmResolver})
	require.NotNil(t, got)
	assert.Equal(t, "http://dl.example:8080", got.URL)

	got = ResolveMediaProxyProfileForHost("awsimgsrc.dmm.co.jp", globalProxy, models.ProxyConfig{Enabled: true, Profile: "jp"}, []models.DownloadProxyResolver{dmmResolver})
	require.NotNil(t, got)
	assert.Equal(t, "http://jp.example:8080", got.URL)

	otherResolver := stubDownloadProxyResolver{domains: []string{"javbus.com"}}
	dlOverrideResolver := stubDownloadProxyResolver{
		domains:          []string{"dmm.co.jp"},
		downloadOverride: &models.ProxyConfig{Enabled: true, Profile: "jp"},
	}
	inheritResolver := stubDownloadProxyResolver{domains: []string{"dmm.co.jp"}}

	got = ResolveMediaProxyProfileForHost("awsimgsrc.dmm.co.jp", globalProxy, models.ProxyConfig{}, []models.DownloadProxyResolver{otherResolver, dlOverrideResolver})
	require.NotNil(t, got)
	assert.Equal(t, "http://jp.example:8080", got.URL)

	got = ResolveMediaProxyProfileForHost("awsimgsrc.dmm.co.jp", globalProxy, models.ProxyConfig{}, []models.DownloadProxyResolver{inheritResolver})
	require.NotNil(t, got)
	assert.Equal(t, "http://default.example:8080", got.URL)

	assert.Nil(t, ResolveMediaProxyProfileForHost("awsimgsrc.dmm.co.jp", models.ProxyConfig{}, models.ProxyConfig{}, []models.DownloadProxyResolver{dmmResolver}))

	profile, remoteDNS := HostUsesScraperMediaProxy("awsimgsrc.dmm.co.jp.", globalProxy, models.ProxyConfig{}, []models.DownloadProxyResolver{dmmResolver})
	require.NotNil(t, profile)
	assert.True(t, remoteDNS)

	profile, remoteDNS = HostUsesScraperMediaProxy("10.0.4.41", globalProxy, models.ProxyConfig{}, []models.DownloadProxyResolver{dmmResolver})
	require.NotNil(t, profile)
	assert.False(t, remoteDNS)

	profile, remoteDNS = HostUsesScraperMediaProxy("other.example", globalProxy, models.ProxyConfig{}, []models.DownloadProxyResolver{dmmResolver})
	require.NotNil(t, profile)
	assert.False(t, remoteDNS)

	profile, remoteDNS = HostUsesScraperMediaProxy("awsimgsrc.dmm.co.jp", models.ProxyConfig{}, models.ProxyConfig{}, []models.DownloadProxyResolver{dmmResolver})
	assert.Nil(t, profile)
	assert.False(t, remoteDNS)

	require.NoError(t, CheckMediaURL("https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/1fsvss00004/1fsvss00004ps.jpg", globalProxy, models.ProxyConfig{}, []models.DownloadProxyResolver{dmmResolver}))
	require.ErrorContains(t, CheckMediaURL("ftp://awsimgsrc.dmm.co.jp/a.jpg", globalProxy, models.ProxyConfig{}, []models.DownloadProxyResolver{dmmResolver}), "non-http(s) scheme")
	require.ErrorContains(t, CheckMediaURL("://bad", globalProxy, models.ProxyConfig{}, []models.DownloadProxyResolver{dmmResolver}), "invalid URL")
	require.ErrorContains(t, CheckMediaURL("https://awsimgsrc.dmm.co.jp/a.jpg", models.ProxyConfig{}, models.ProxyConfig{}, []models.DownloadProxyResolver{dmmResolver}), "SSRF blocked")
	require.ErrorContains(t, CheckMediaURL("https://evil.example/a.jpg", globalProxy, models.ProxyConfig{}, []models.DownloadProxyResolver{dmmResolver}), "SSRF blocked")
	require.NoError(t, CheckMediaURL("https://public.example/a.jpg", globalProxy, models.ProxyConfig{}, []models.DownloadProxyResolver{dmmResolver}))

	assert.False(t, isUsableProxyProfile(nil))
	assert.False(t, isUsableProxyProfile(&models.ProxyProfile{URL: "  "}))
	assert.False(t, isUsableProxyProfile(&models.ProxyProfile{URL: "://bad"}))
	assert.True(t, isUsableProxyProfile(&models.ProxyProfile{URL: "http://proxy.example:8080"}))

	badGlobalProxy := models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "bad",
		Profiles: map[string]models.ProxyProfile{
			"bad": {URL: "://bad"},
		},
	}
	badDMMResolver := stubDownloadProxyResolver{
		domains:      []string{"dmm.co.jp"},
		scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "bad"},
	}
	profile, remoteDNS = HostUsesScraperMediaProxy("awsimgsrc.dmm.co.jp", badGlobalProxy, models.ProxyConfig{}, []models.DownloadProxyResolver{badDMMResolver})
	require.NotNil(t, profile)
	assert.False(t, remoteDNS)
	require.ErrorContains(t, CheckMediaURL("https://awsimgsrc.dmm.co.jp/a.jpg", badGlobalProxy, models.ProxyConfig{}, []models.DownloadProxyResolver{badDMMResolver}), "SSRF blocked")

	assert.Nil(t, ResolveMediaProxyProfile(models.ProxyConfig{}, models.ProxyConfig{}))
	resolvedDefault := ResolveMediaProxyProfile(globalProxy, models.ProxyConfig{})
	require.NotNil(t, resolvedDefault)
	assert.Equal(t, "http://default.example:8080", resolvedDefault.URL)
}

func TestMediaProxyTrustedCIDRsAndHeaderTimeout(t *testing.T) {
	t.Setenv(ssrf.ProxyTrustedCIDRsEnv, "127.0.0.1/32,not-a-cidr")
	cidrs := mediaProxyTrustedCIDRs()
	require.Len(t, cidrs, 1)
	assert.Equal(t, "127.0.0.1/32", cidrs[0].String())

	ApplyTransportHeaderTimeout(nil, time.Second)

	tr := &http.Transport{}
	ApplyTransportHeaderTimeout(tr, 0)
	assert.Zero(t, tr.ResponseHeaderTimeout)

	var dialCalled bool
	tr = &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialCalled = true
			_, hasDeadline := ctx.Deadline()
			assert.True(t, hasDeadline)
			return nil, fmt.Errorf("dial stopped")
		},
	}
	ApplyTransportHeaderTimeout(tr, 2*time.Second)
	assert.Equal(t, 2*time.Second, tr.ResponseHeaderTimeout)
	assert.Equal(t, 2*time.Second, tr.TLSHandshakeTimeout)
	_, err := tr.DialContext(context.Background(), "tcp", "127.0.0.1:1")
	require.ErrorContains(t, err, "dial stopped")
	assert.True(t, dialCalled)
}

func TestNewMediaProxyAndAdaptiveMediaProxyHTTPClient(t *testing.T) {
	t.Setenv(ssrf.ProxyTrustedCIDRsEnv, "127.0.0.1/32")

	var proxyHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("proxied-ok"))
	}))
	defer proxySrv.Close()

	t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		if host == "localhost" {
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		}
		return []net.IP{net.ParseIP("10.0.4.41")}, nil
	}))

	directClient := NewAdaptiveMediaProxyHTTPClient(models.ProxyConfig{}, models.ProxyConfig{}, nil, 5*time.Second, 0)
	_, err := directClient.Get("http://127.0.0.1/blocked")
	require.ErrorContains(t, err, "SSRF blocked")

	validGlobal := models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "jp",
		Profiles: map[string]models.ProxyProfile{
			"jp":  {URL: proxySrv.URL},
			"bad": {URL: "://bad"},
		},
	}
	proxyClient := NewAdaptiveMediaProxyHTTPClient(validGlobal, models.ProxyConfig{}, nil, 5*time.Second, 0)
	resp, err := proxyClient.Get("http://localhost/poster.jpg")
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	invalidGlobal := models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "bad",
		Profiles: map[string]models.ProxyProfile{
			"bad": {URL: "://bad"},
		},
	}
	fallbackClient := NewAdaptiveMediaProxyHTTPClient(invalidGlobal, models.ProxyConfig{}, nil, 5*time.Second, 0)
	_, err = fallbackClient.Get("http://127.0.0.1/blocked")
	require.ErrorContains(t, err, "SSRF blocked")

	noResolverAdaptive := NewAdaptiveMediaProxyHTTPClient(validGlobal, models.ProxyConfig{}, nil, 5*time.Second, 2*time.Second)
	resp, err = noResolverAdaptive.Get("http://localhost/poster.jpg")
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	resolvers := []models.DownloadProxyResolver{
		stubDownloadProxyResolver{
			domains:      []string{"dmm.co.jp", "dmm.com"},
			scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "jp"},
		},
		stubDownloadProxyResolver{
			domains:      []string{"localhost"},
			scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "jp"},
		},
		stubDownloadProxyResolver{
			domains:      []string{"127.0.0.1"},
			scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "bad"},
		},
	}

	adaptive := NewAdaptiveMediaProxyHTTPClient(validGlobal, models.ProxyConfig{}, resolvers, 5*time.Second, 2*time.Second)
	defer adaptive.CloseIdleConnections()

	beforeHits := proxyHits.Load()
	for i := 0; i < 2; i++ {
		resp, err := adaptive.Get("http://localhost/poster.jpg")
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, http.StatusOK, resp.StatusCode)
	}
	assert.Equal(t, beforeHits+2, proxyHits.Load())

	_, err = adaptive.Get("http://127.0.0.1/blocked")
	require.ErrorContains(t, err, "SSRF blocked")

	dmmReq, err := http.NewRequest(http.MethodGet, "http://pics.dmm.co.jp/ok.jpg", nil)
	require.NoError(t, err)
	require.NoError(t, adaptive.CheckRedirect(dmmReq, []*http.Request{dmmReq}))

	privateReq, err := http.NewRequest(http.MethodGet, "http://127.0.0.1/secret", nil)
	require.NoError(t, err)
	require.ErrorContains(t, adaptive.CheckRedirect(privateReq, []*http.Request{dmmReq}), "SSRF blocked: redirect to private/internal IP")

	evilReq, err := http.NewRequest(http.MethodGet, "http://evil.example/secret", nil)
	require.NoError(t, err)
	require.ErrorContains(t, adaptive.CheckRedirect(evilReq, []*http.Request{dmmReq}), "SSRF blocked: redirect to private/internal IP")

	tenVia := make([]*http.Request, 10)
	require.ErrorContains(t, adaptive.CheckRedirect(dmmReq, tenVia), "too many redirects")

	rt := adaptive.Transport.(*adaptiveMediaProxyRoundTripper)
	direct1 := rt.roundTripperForProfile(nil, false)
	direct2 := rt.roundTripperForProfile(nil, false)
	assert.Same(t, direct1, direct2)

	badFallback := rt.roundTripperForProfile(&models.ProxyProfile{URL: "://bad"}, true)
	assert.Same(t, direct1, badFallback)

	remoteRT := rt.roundTripperForProfile(&models.ProxyProfile{URL: proxySrv.URL}, true)
	tr, ok := remoteRT.(*http.Transport)
	require.True(t, ok)
	assert.Same(t, remoteRT, rt.roundTripperForProfile(&models.ProxyProfile{URL: proxySrv.URL}, true))
	gotProxy, err := tr.Proxy(dmmReq)
	require.NoError(t, err)
	require.NotNil(t, gotProxy)
	assert.Equal(t, proxySrv.URL, gotProxy.String())

	loopReq, err := http.NewRequest(http.MethodGet, "http://localhost/ok.jpg", nil)
	require.NoError(t, err)
	resp, err = remoteRT.RoundTrip(loopReq)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestApplyTransportHeaderTimeoutNilDialContext(t *testing.T) {
	tr := &http.Transport{}
	ApplyTransportHeaderTimeout(tr, 2*time.Second)
	assert.Equal(t, 2*time.Second, tr.ResponseHeaderTimeout)
	assert.Equal(t, 2*time.Second, tr.TLSHandshakeTimeout)
	require.NotNil(t, tr.DialContext)
}

func probeJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, w, h)), nil))
	return buf.Bytes()
}

func TestProbeImageSize(t *testing.T) {
	img := probeJPEG(t, 1200, 850)
	// A body far beyond the probe window: only the header may be read.
	padded := append(append([]byte{}, img...), make([]byte, 4*imageProbeBytes)...)

	tests := []struct {
		name       string
		handler    http.HandlerFunc
		wantW      int
		wantStatus int
		wantErr    string
	}{
		{
			name: "range honored",
			handler: func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "bytes=0-65535", r.Header.Get("Range"))
				http.ServeContent(w, r, "x.jpg", time.Time{}, bytes.NewReader(padded))
			},
			wantW: 1200, wantStatus: http.StatusPartialContent,
		},
		{
			name:    "range ignored",
			handler: func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(padded) },
			wantW:   1200, wantStatus: http.StatusOK,
		},
		{
			name:       "not found",
			handler:    http.NotFound,
			wantStatus: http.StatusNotFound, wantErr: "status 404",
		},
		{
			name:       "not an image",
			handler:    func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("<html></html>")) },
			wantStatus: http.StatusOK, wantErr: "decode image header",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()

			w, h, status, err := ProbeImageSize(context.Background(), resty.New(), srv.URL+"/x.jpg")

			assert.Equal(t, tc.wantStatus, status)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantW, w)
			assert.Equal(t, 850, h)
		})
	}

	t.Run("transport error", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		srv.Close()
		_, _, status, err := ProbeImageSize(context.Background(), resty.New(), srv.URL+"/x.jpg")
		assert.Error(t, err)
		assert.Zero(t, status)
	})
}

func TestNewImageClientFollowsDownloadRouting(t *testing.T) {
	img := probeJPEG(t, 10, 10)
	var proxied atomic.Int32
	// An HTTP proxy receives absolute-URL requests for plain-http targets.
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		_, _ = w.Write(img)
	}))
	defer proxy.Close()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(img) }))
	defer target.Close()
	global := &models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "main",
		Profiles:       map[string]models.ProxyProfile{"main": {URL: proxy.URL}},
	}

	tests := []struct {
		name        string
		settings    models.ScraperSettings
		wantProxied bool
	}{
		{name: "inherits the scraper proxy", settings: models.ScraperSettings{}, wantProxied: true},
		{name: "download_proxy disabled goes direct", settings: models.ScraperSettings{
			Proxy:         &models.ProxyConfig{Enabled: true},
			DownloadProxy: &models.ProxyConfig{Enabled: false},
		}},
		{name: "scraper proxy disabled goes direct", settings: models.ScraperSettings{Proxy: &models.ProxyConfig{Enabled: false}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			proxied.Store(0)
			client := NewImageClient(&tc.settings, global)

			_, _, _, err := ProbeImageSize(context.Background(), client, target.URL+"/x.jpg")

			require.NoError(t, err)
			assert.Equal(t, tc.wantProxied, proxied.Load() > 0)
		})
	}
}
