package temp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/ssrf"
)

func startMockSOCKS5ImageProxy(t *testing.T, imgData []byte) (string, *atomic.Int32, *sync.Mutex, *[]string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	var hits atomic.Int32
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
				if _, err := io.ReadFull(c, make([]byte, hdr[1])); err != nil {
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
				mu.Lock()
				targets = append(targets, fmt.Sprintf("%s:%d", host, binary.BigEndian.Uint16(portBuf)))
				mu.Unlock()
				if _, err := c.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0}); err != nil {
					return
				}
				if _, err := http.ReadRequest(bufio.NewReader(c)); err != nil {
					return
				}
				hits.Add(1)
				_, _ = fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\nConnection: close\r\n\r\n", len(imgData))
				_, _ = c.Write(imgData)
			}(conn)
		}
	}()
	return "socks5://" + ln.Addr().String(), &hits, &mu, &targets
}

type dmmProxyTestScraper struct{ settings models.ScraperSettings }

func (*dmmProxyTestScraper) Name() string                      { return "dmm" }
func (*dmmProxyTestScraper) IsEnabled() bool                   { return true }
func (s *dmmProxyTestScraper) Config() *models.ScraperSettings { return &s.settings }
func (*dmmProxyTestScraper) Close() error                      { return nil }
func (*dmmProxyTestScraper) Search(context.Context, string) (*models.ScraperResult, error) {
	return nil, nil
}
func (*dmmProxyTestScraper) GetURL(context.Context, string) (string, error) { return "", nil }
func (s *dmmProxyTestScraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	return scraperutil.ResolveDownloadProxyForHost(host, &s.settings, "dmm.co.jp", "dmm.com", "localhost")
}

func TestServeTempImage_ProxyRouting(t *testing.T) {
	t.Setenv(ssrf.ProxyTrustedCIDRsEnv, "127.0.0.1/32")
	t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}))
	imgData := jpegBytes("proxied-image")
	proxyURL, proxyHits, mu, targets := startMockSOCKS5ImageProxy(t, imgData)

	for _, cacheEnabled := range []bool{false, true} {
		name := map[bool]string{false: "uncached", true: "cached"}[cacheEnabled]
		t.Run("configured/"+name, func(t *testing.T) {
			before := proxyHits.Load()
			cfg := config.DefaultConfig(nil, nil)
			cfg.System.TempDir, cfg.System.ImageCacheEnabled, cfg.System.ImageCacheTTLHours = t.TempDir(), cacheEnabled, 24
			cfg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: proxyURL}}}
			deps := &core.APIDeps{CoreDeps: &commandutil.CoreDeps{}, Fs: afero.NewMemMapFs()}
			deps.CoreDeps.SetConfig(cfg)
			rt := core.NewAPIRuntime(deps)
			rt.InitAPIConfig()
			w := doTempReq(http.MethodGet, "/temp/image", "/temp/image?url="+url.QueryEscape("http://localhost/"+name+".jpg"), serveTempImage(rt))
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.Equal(t, imgData, w.Body.Bytes())
			assert.Equal(t, before+1, proxyHits.Load())
		})

		t.Run("per-scraper/"+name, func(t *testing.T) {
			before := proxyHits.Load()
			cfg := config.DefaultConfig(nil, nil)
			cfg.System.TempDir, cfg.System.ImageCacheEnabled, cfg.System.ImageCacheTTLHours = t.TempDir(), cacheEnabled, 24
			cfg.Scrapers.Priority = []string{"dmm"}
			cfg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, Profiles: map[string]models.ProxyProfile{"jp": {URL: proxyURL}}}
			reg := scraperutil.NewScraperRegistry()
			reg.RegisterInstance(&dmmProxyTestScraper{settings: models.ScraperSettings{Enabled: true, Proxy: &models.ProxyConfig{Enabled: true, Profile: "jp"}}})
			deps := &core.APIDeps{CoreDeps: &commandutil.CoreDeps{ScraperRegistry: reg}, Fs: afero.NewMemMapFs()}
			deps.CoreDeps.SetConfig(cfg)
			rt := core.NewAPIRuntime(deps)
			t.Cleanup(rt.Shutdown)
			rt.InitAPIConfig()
			w := doTempReq(http.MethodGet, "/temp/image", "/temp/image?url="+url.QueryEscape("http://localhost/dig/digital/video/juvr00237/juvr00237ps.jpg"), serveTempImage(rt))
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.Equal(t, imgData, w.Body.Bytes())
			assert.Equal(t, before+1, proxyHits.Load())
		})
	}
	mu.Lock()
	assert.Equal(t, []string{"93.184.216.34:80", "93.184.216.34:80", "93.184.216.34:80", "93.184.216.34:80"}, *targets)
	mu.Unlock()
}

func TestServeTempImage_ProxiedScraperDomainBypassesPoisonedLocalDNS(t *testing.T) {
	t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		return []net.IP{net.ParseIP("10.0.4.41")}, nil
	}))
	imgData := jpegBytes("dmm-remote-dns-image")
	var hits atomic.Int32
	var mu sync.Mutex
	var seen []string
	orig := newTempImageHTTPClient
	newTempImageHTTPClient = func(_ models.ProxyConfig, _ models.ProxyConfig, _ []models.DownloadProxyResolver, timeout, _ time.Duration, _ ...string) *http.Client {
		return &http.Client{Timeout: timeout, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			mu.Lock()
			seen = append(seen, r.URL.String())
			mu.Unlock()
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"image/jpeg"}}, Body: io.NopCloser(bytes.NewReader(imgData)), Request: r}, nil
		})}
	}
	t.Cleanup(func() { newTempImageHTTPClient = orig })

	target := "http://awsimgsrc.dmm.co.jp/pics_dig/digital/video/1fsvss00004/1fsvss00004ps.jpg"
	for _, cacheEnabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "uncached", true: "cached"}[cacheEnabled], func(t *testing.T) {
			before := hits.Load()
			cfg := config.DefaultConfig(nil, nil)
			cfg.System.TempDir, cfg.System.ImageCacheEnabled, cfg.System.ImageCacheTTLHours = t.TempDir(), cacheEnabled, 24
			cfg.Scrapers.Priority = []string{"dmm"}
			cfg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "jp", Profiles: map[string]models.ProxyProfile{"jp": {URL: "http://jp-proxy.example:8080"}}}
			reg := scraperutil.NewScraperRegistry()
			reg.RegisterInstance(&dmmProxyTestScraper{settings: models.ScraperSettings{Enabled: true, Proxy: &models.ProxyConfig{Enabled: true, Profile: "jp"}}})
			deps := &core.APIDeps{CoreDeps: &commandutil.CoreDeps{ScraperRegistry: reg}, Fs: afero.NewMemMapFs()}
			deps.CoreDeps.SetConfig(cfg)
			rt := core.NewAPIRuntime(deps)
			t.Cleanup(rt.Shutdown)
			rt.InitAPIConfig()
			h := serveTempImage(rt)
			w := doTempReq(http.MethodGet, "/temp/image", "/temp/image?url="+url.QueryEscape(target), h)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.Equal(t, imgData, w.Body.Bytes())
			assert.Equal(t, before+1, hits.Load())
			assert.Equal(t, http.StatusForbidden, doTempReq(http.MethodGet, "/temp/image", "/temp/image?url="+url.QueryEscape("http://evil.example/secret.jpg"), h).Code)
			assert.Equal(t, http.StatusForbidden, doTempReq(http.MethodGet, "/temp/image", "/temp/image?url="+url.QueryEscape("http://10.0.4.41/secret.jpg"), h).Code)
		})
	}
	mu.Lock()
	require.Equal(t, []string{target, target}, seen)
	mu.Unlock()
}
