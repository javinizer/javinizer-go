package downloader

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/timeout"
)

var newHTTPClientFunc = httpclient.NewHTTPClient

// NewHTTPClient creates an HTTP client for the downloader using pre-resolved configuration.
// The bridge function resolves all proxy profiles so this function never imports internal/config.
// Construction always returns a usable client: invalid proxies fall back to direct
// routing, and direct transport construction failures use the fallback client.
func NewHTTPClient(cfg HTTPClientConfig) httpclient.HTTPClient {
	logging.Debugf("Downloader: HTTP client idle/stall timeout=%s (client timeout disabled)", timeout.FromDuration(cfg.Timeout, "config:downloader.timeout"))
	adaptiveClient := &adaptiveDownloaderHTTPClient{
		timeout:        cfg.Timeout,
		httpCfg:        cfg,
		clients:        make(map[string]httpclient.HTTPClient),
		proxyResolvers: cfg.ProxyResolvers,
	}

	// Explicit download proxy override still takes precedence when configured.
	if cfg.DownloadProxy != nil && cfg.DownloadProxy.URL != "" {
		client, err := newHTTPClientFunc(cfg.DownloadProxy, 0)
		if err != nil {
			logging.Errorf("Downloader: Failed to create download proxy client: %v, using adaptive routing", err)
		} else {
			setDownloadResponseHeaderTimeout(client, cfg.Timeout)
			logging.Infof("Downloader: Using download proxy %s", httpclient.SanitizeProxyURL(cfg.DownloadProxy.URL))
			adaptiveClient.forceClient = client
			return adaptiveClient
		}
	}

	// Default direct client — timeout=0 (stall watchdog governs body reads;
	// worker context governs overall budget). ResponseHeaderTimeout catches
	// dead servers at the transport level.
	directClient, err := newHTTPClientFunc(nil, 0)
	if err != nil {
		logging.Errorf("Downloader: Failed to create direct HTTP client: %v, using fallback client", err)
		directClient = newFallbackDownloadClient(cfg.Timeout)
	} else {
		setDownloadResponseHeaderTimeout(directClient, cfg.Timeout)
	}
	adaptiveClient.directClient = directClient

	return adaptiveClient
}

// adaptiveDownloaderHTTPClient routes media downloads through per-scraper proxies when needed.
type adaptiveDownloaderHTTPClient struct {
	timeout        time.Duration
	httpCfg        HTTPClientConfig
	forceClient    httpclient.HTTPClient // forced proxy client for all downloads
	directClient   httpclient.HTTPClient
	proxyResolvers []models.DownloadProxyResolver
	mu             sync.Mutex
	clients        map[string]httpclient.HTTPClient // keyed by proxy fingerprint
}

func (c *adaptiveDownloaderHTTPClient) Do(req *http.Request) (*http.Response, error) {
	// If a force client is configured, always use it.
	if c.forceClient != nil {
		return c.forceClient.Do(req)
	}

	proxyProfile := c.selectProxyForRequest(req)
	if proxyProfile == nil || proxyProfile.URL == "" {
		return c.directClient.Do(req)
	}

	client, err := c.getOrCreateProxyClient(proxyProfile)
	if err != nil {
		logging.Warnf("Downloader: Failed to create proxy client for %s: %v; falling back to direct", req.URL.Host, err)
		return c.directClient.Do(req)
	}

	return client.Do(req)
}

func (c *adaptiveDownloaderHTTPClient) selectProxyForRequest(req *http.Request) *models.ProxyProfile {
	if req == nil || req.URL == nil {
		return nil
	}

	host := strings.ToLower(req.URL.Hostname())
	if host == "" {
		return nil
	}

	for _, resolver := range c.proxyResolvers {
		downloadOverride, scraperProxy, handled := resolver.ResolveDownloadProxyForHost(host)
		if handled {
			return c.resolveScraperDownloadProxy(downloadOverride, scraperProxy)
		}
	}

	// Fallback to global scraper proxy, if enabled.
	if c.httpCfg.GlobalProxy != nil && c.httpCfg.GlobalProxy.URL != "" {
		return c.httpCfg.GlobalProxy
	}
	return nil
}

func (c *adaptiveDownloaderHTTPClient) resolveScraperDownloadProxy(downloadOverride, scraperProxy *models.ProxyConfig) *models.ProxyProfile {
	globalCfg := c.httpCfg.GlobalProxyConfig
	if globalCfg == nil || !globalCfg.Enabled {
		return nil
	}
	effective := *globalCfg
	if c.httpCfg.GlobalProxy != nil && effective.DefaultProfile == "" {
		profiles := make(map[string]models.ProxyProfile, len(globalCfg.Profiles)+1)
		for k, v := range globalCfg.Profiles {
			profiles[k] = v
		}
		profiles["__global__"] = *c.httpCfg.GlobalProxy
		effective.Profiles = profiles
		effective.DefaultProfile = "__global__"
	}
	override := downloadOverride
	if override == nil {
		override = scraperProxy
	}
	var resolved *models.ProxyProfile
	if override != nil {
		resolved = models.ResolveScraperProxy(effective, override)
	} else {
		resolved = models.ResolveGlobalProxy(effective)
	}
	if resolved == nil || strings.TrimSpace(resolved.URL) == "" {
		return nil
	}
	return resolved
}

func (c *adaptiveDownloaderHTTPClient) getOrCreateProxyClient(proxyProfile *models.ProxyProfile) (httpclient.HTTPClient, error) {
	keyBytes := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s", proxyProfile.URL, proxyProfile.Username, proxyProfile.Password)))
	key := fmt.Sprintf("%x", keyBytes)

	c.mu.Lock()
	defer c.mu.Unlock()

	if client, ok := c.clients[key]; ok {
		return client, nil
	}

	client, err := httpclient.NewHTTPClient(proxyProfile, 0)
	if err != nil {
		return nil, err
	}
	setDownloadResponseHeaderTimeout(client, c.timeout)
	c.clients[key] = client
	logging.Infof("Downloader: Using scraper-level proxy for media host via %s", httpclient.SanitizeProxyURL(proxyProfile.URL))
	return client, nil
}

func setDownloadResponseHeaderTimeout(client httpclient.HTTPClient, idleTimeout time.Duration) {
	if dc, ok := unwrapClient(client); ok {
		if t, ok := dc.Transport.(*http.Transport); ok {
			httpclient.ApplyTransportHeaderTimeout(t, idleTimeout)
		}
	}
}

func unwrapClient(client httpclient.HTTPClient) (*http.Client, bool) {
	if dc, ok := client.(*http.Client); ok {
		return dc, true
	}
	return nil, false
}

func newFallbackDownloadClient(idleTimeout time.Duration) *http.Client {
	base := http.DefaultTransport.(*http.Transport).Clone()
	httpclient.ApplyTransportHeaderTimeout(base, idleTimeout)
	base.Proxy = nil
	return &http.Client{
		Transport: base,
	}
}
