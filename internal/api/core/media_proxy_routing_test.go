package core

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/ssrf"
)

type stubMediaProxyResolver struct {
	domains          []string
	downloadOverride *models.ProxyConfig
	scraperProxy     *models.ProxyConfig
}

func (s stubMediaProxyResolver) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	if scraperutil.MatchesHostSuffix(host, s.domains...) {
		return s.downloadOverride, s.scraperProxy, true
	}
	return nil, nil, false
}

type stubResolverScraper struct {
	name             string
	domains          []string
	downloadOverride *models.ProxyConfig
	scraperProxy     *models.ProxyConfig
}

func (s *stubResolverScraper) Name() string    { return s.name }
func (s *stubResolverScraper) IsEnabled() bool { return true }
func (s *stubResolverScraper) Config() *models.ScraperSettings {
	return &models.ScraperSettings{Enabled: true}
}
func (s *stubResolverScraper) Close() error { return nil }
func (s *stubResolverScraper) Search(context.Context, string) (*models.ScraperResult, error) {
	return nil, nil
}
func (s *stubResolverScraper) GetURL(context.Context, string) (string, error) { return "", nil }
func (s *stubResolverScraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	if scraperutil.MatchesHostSuffix(host, s.domains...) {
		return s.downloadOverride, s.scraperProxy, true
	}
	return nil, nil, false
}

func TestResolveMediaProxyProfileForHost(t *testing.T) {
	globalWithDefault := models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "default",
		Profiles: map[string]models.ProxyProfile{
			"default": {URL: "http://default.example:8080"},
			"jp":      {URL: "http://jp.example:8080"},
			"dl":      {URL: "http://dl.example:8080"},
		},
	}
	globalNoDefault := models.ProxyConfig{
		Enabled: true,
		Profiles: map[string]models.ProxyProfile{
			"jp": {URL: "http://jp.example:8080"},
		},
	}

	dmmProxyOnly := stubMediaProxyResolver{
		domains:      []string{"dmm.co.jp", "dmm.com"},
		scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "jp"},
	}
	dmmDownloadOverride := stubMediaProxyResolver{
		domains:          []string{"dmm.co.jp", "dmm.com"},
		downloadOverride: &models.ProxyConfig{Enabled: true, Profile: "dl"},
		scraperProxy:     &models.ProxyConfig{Enabled: true, Profile: "jp"},
	}
	dmmDirectDownload := stubMediaProxyResolver{
		domains:          []string{"dmm.co.jp", "dmm.com"},
		downloadOverride: &models.ProxyConfig{Enabled: false},
		scraperProxy:     &models.ProxyConfig{Enabled: true, Profile: "jp"},
	}
	dmmDirectScraper := stubMediaProxyResolver{
		domains:      []string{"dmm.co.jp", "dmm.com"},
		scraperProxy: &models.ProxyConfig{Enabled: false},
	}
	dmmInheritBoth := stubMediaProxyResolver{
		domains: []string{"dmm.co.jp", "dmm.com"},
	}
	otherResolver := stubMediaProxyResolver{
		domains:      []string{"javbus.com"},
		scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "dl"},
	}

	t.Run("routes DMM artwork through per-scraper proxy when global default_profile is empty", func(t *testing.T) {
		got := ResolveMediaProxyProfileForHost("awsimgsrc.dmm.com", globalNoDefault, models.ProxyConfig{}, []models.DownloadProxyResolver{otherResolver, dmmProxyOnly})
		require.NotNil(t, got)
		assert.Equal(t, "http://jp.example:8080", got.URL)
	})

	t.Run("prefers per-scraper download_proxy override over scraper proxy", func(t *testing.T) {
		got := ResolveMediaProxyProfileForHost("pics.dmm.co.jp", globalWithDefault, models.ProxyConfig{}, []models.DownloadProxyResolver{dmmDownloadOverride})
		require.NotNil(t, got)
		assert.Equal(t, "http://dl.example:8080", got.URL)
	})

	t.Run("honors explicit direct per-scraper download_proxy and scraper proxy", func(t *testing.T) {
		assert.Nil(t, ResolveMediaProxyProfileForHost("awsimgsrc.dmm.com", globalWithDefault, models.ProxyConfig{}, []models.DownloadProxyResolver{dmmDirectDownload}))
		assert.Nil(t, ResolveMediaProxyProfileForHost("awsimgsrc.dmm.com", globalWithDefault, models.ProxyConfig{}, []models.DownloadProxyResolver{dmmDirectScraper}))
	})

	t.Run("falls back to global default when matching scraper has nil overrides", func(t *testing.T) {
		got := ResolveMediaProxyProfileForHost("awsimgsrc.dmm.com", globalWithDefault, models.ProxyConfig{}, []models.DownloadProxyResolver{dmmInheritBoth})
		require.NotNil(t, got)
		assert.Equal(t, "http://default.example:8080", got.URL)
	})

	t.Run("returns direct when global proxy circuit breaker is disabled", func(t *testing.T) {
		disabledGlobal := globalWithDefault
		disabledGlobal.Enabled = false
		assert.Nil(t, ResolveMediaProxyProfileForHost("awsimgsrc.dmm.com", disabledGlobal, models.ProxyConfig{}, []models.DownloadProxyResolver{dmmProxyOnly}))
	})

	t.Run("global output download_proxy takes precedence over per-scraper resolvers", func(t *testing.T) {
		got := ResolveMediaProxyProfileForHost("awsimgsrc.dmm.com", globalWithDefault, models.ProxyConfig{Enabled: true, Profile: "dl"}, []models.DownloadProxyResolver{dmmProxyOnly})
		require.NotNil(t, got)
		assert.Equal(t, "http://dl.example:8080", got.URL)
	})
}

func TestNewAdaptiveMediaProxyHTTPClient_PerHostRoutingAndCaching(t *testing.T) {
	t.Setenv(ssrf.ProxyTrustedCIDRsEnv, "127.0.0.1/32")

	var proxyHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("via-dmm-proxy"))
	}))
	defer proxySrv.Close()

	t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}))

	globalProxy := models.ProxyConfig{
		Enabled: true,
		Profiles: map[string]models.ProxyProfile{
			"jp":  {URL: proxySrv.URL},
			"bad": {URL: "://bad-proxy"},
		},
	}
	resolvers := []models.DownloadProxyResolver{
		stubMediaProxyResolver{
			domains:      []string{"localhost"},
			scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "jp"},
		},
		stubMediaProxyResolver{
			domains:      []string{"127.0.0.1"},
			scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "bad"},
		},
	}

	client := NewAdaptiveMediaProxyHTTPClient(globalProxy, models.ProxyConfig{}, resolvers, 5*time.Second, 2*time.Second)
	defer client.CloseIdleConnections()

	for i := 0; i < 2; i++ {
		resp, err := client.Get("http://localhost/poster.jpg")
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, http.StatusOK, resp.StatusCode)
	}
	assert.Equal(t, int32(2), proxyHits.Load())

	_, err := client.Get("http://127.0.0.1/blocked")
	require.ErrorContains(t, err, "SSRF blocked")

	rt := client.Transport.(*adaptiveMediaProxyRoundTripper)
	direct1 := rt.roundTripperForProfile(nil, false)
	direct2 := rt.roundTripperForProfile(nil, false)
	assert.Same(t, direct1, direct2)

	applyTransportHeaderTimeout(nil, time.Second)
}

func TestRuntimeSnapshot_DownloadProxyResolversAndPosterManager(t *testing.T) {
	var nilSnap *RuntimeSnapshot
	assert.Nil(t, nilSnap.DownloadProxyResolvers())

	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = t.TempDir()
	cfg.Scrapers.Priority = []string{"dmm"}

	reg := scraperutil.NewScraperRegistry()
	reg.RegisterInstance(&stubResolverScraper{
		name:         "dmm",
		domains:      []string{"dmm.co.jp", "dmm.com"},
		scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "jp"},
	})

	deps := &APIDeps{
		CoreDeps: &commandutil.CoreDeps{ScraperRegistry: reg},
		Fs:       afero.NewMemMapFs(),
	}
	deps.CoreDeps.SetConfig(cfg)
	rt := NewAPIRuntime(deps)
	t.Cleanup(rt.Shutdown)
	rt.InitAPIConfig()

	snap := rt.Snapshot()
	resolvers := snap.DownloadProxyResolvers()
	require.Len(t, resolvers, 1)
	assert.NotNil(t, snap.PosterManager())
	assert.NotNil(t, rt.GetPosterManager())
}

func TestNewAdaptiveMediaProxyHTTPClient_ProxiedScraperDomainRemoteDNSAndRedirects(t *testing.T) {
	t.Setenv(ssrf.ProxyTrustedCIDRsEnv, "127.0.0.1/32")

	t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		return []net.IP{net.ParseIP("10.0.4.41")}, nil
	}))

	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("dmm-ok"))
	}))
	defer proxySrv.Close()

	globalProxy := models.ProxyConfig{
		Enabled: true,
		Profiles: map[string]models.ProxyProfile{
			"jp": {URL: proxySrv.URL},
		},
	}
	resolvers := []models.DownloadProxyResolver{
		stubMediaProxyResolver{
			domains:      []string{"dmm.co.jp", "dmm.com"},
			scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "jp"},
		},
	}

	client := NewAdaptiveMediaProxyHTTPClient(globalProxy, models.ProxyConfig{}, resolvers, 5*time.Second, 2*time.Second)
	defer client.CloseIdleConnections()

	dmmReq, err := http.NewRequest(http.MethodGet, "http://pics.dmm.co.jp/ok.jpg", nil)
	require.NoError(t, err)
	require.NoError(t, client.CheckRedirect(dmmReq, []*http.Request{dmmReq}))

	privateReq, err := http.NewRequest(http.MethodGet, "http://127.0.0.1/secret", nil)
	require.NoError(t, err)
	require.ErrorContains(t, client.CheckRedirect(privateReq, []*http.Request{dmmReq}), "SSRF blocked: redirect to private/internal IP")

	evilReq, err := http.NewRequest(http.MethodGet, "http://evil.example/secret", nil)
	require.NoError(t, err)
	require.ErrorContains(t, client.CheckRedirect(evilReq, []*http.Request{dmmReq}), "SSRF blocked: redirect to private/internal IP")

	tenVia := make([]*http.Request, 10)
	require.ErrorContains(t, client.CheckRedirect(dmmReq, tenVia), "too many redirects")

	rt := client.Transport.(*adaptiveMediaProxyRoundTripper)
	remoteRT := rt.roundTripperForProfile(&models.ProxyProfile{URL: proxySrv.URL}, true)
	tr, ok := remoteRT.(*http.Transport)
	require.True(t, ok, "remote-DNS scraper media proxy must use raw proxy-validated http.Transport")
	assert.Same(t, remoteRT, rt.roundTripperForProfile(&models.ProxyProfile{URL: proxySrv.URL}, true))
	gotProxy, err := tr.Proxy(dmmReq)
	require.NoError(t, err)
	require.NotNil(t, gotProxy)
	assert.Equal(t, proxySrv.URL, gotProxy.String())

	loopReq, err := http.NewRequest(http.MethodGet, "http://localhost/ok.jpg", nil)
	require.NoError(t, err)
	resp, err := remoteRT.RoundTrip(loopReq)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = t.TempDir()
	cfg.Scrapers.Priority = []string{"dmm"}
	cfg.Scrapers.Proxy = globalProxy
	reg := scraperutil.NewScraperRegistry()
	reg.RegisterInstance(&stubResolverScraper{
		name:         "dmm",
		domains:      []string{"dmm.co.jp", "dmm.com"},
		scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "jp"},
	})
	pm := newPosterManagerFromConfigWithTempDir(afero.NewMemMapFs(), cfg, reg, cfg.System.TempDir)
	_, err = pm.DownloadFromURL(context.Background(), "00000000-0000-0000-0000-000000000001", "FSVSS-004", "http://10.0.4.41/blocked.jpg", "ua", "")
	require.ErrorContains(t, err, "SSRF validation failed")
}
