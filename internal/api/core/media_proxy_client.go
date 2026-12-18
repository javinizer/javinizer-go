package core

import (
	"net/http"
	"time"

	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/models"
)

// ResolveMediaProxyProfile returns the effective download or global proxy profile for media fetches, or nil when direct.
func ResolveMediaProxyProfile(globalProxy, downloadProxy models.ProxyConfig) *models.ProxyProfile {
	return httpclient.ResolveMediaProxyProfile(globalProxy, downloadProxy)
}

// ResolveMediaProxyProfileForHost returns the effective proxy profile for media fetches to host,
// honoring explicit download_proxy overrides, per-scraper download/scraper proxy overrides, and global proxy fallback.
func ResolveMediaProxyProfileForHost(host string, globalProxy, downloadProxy models.ProxyConfig, resolvers []models.DownloadProxyResolver) *models.ProxyProfile {
	return httpclient.ResolveMediaProxyProfileForHost(host, globalProxy, downloadProxy, resolvers)
}

// CheckMediaURL validates rawURL for media fetches using proxy-aware SSRF rules.
func CheckMediaURL(rawURL string, globalProxy, downloadProxy models.ProxyConfig, resolvers []models.DownloadProxyResolver) error {
	return httpclient.CheckMediaURL(rawURL, globalProxy, downloadProxy, resolvers)
}

// NewMediaProxyHTTPClient builds an SSRF-hardened HTTP client that honors configured download/global proxy profiles.
func NewMediaProxyHTTPClient(globalProxy, downloadProxy models.ProxyConfig, timeout time.Duration) *http.Client {
	return httpclient.NewMediaProxyHTTPClient(globalProxy, downloadProxy, timeout)
}

// NewAdaptiveMediaProxyHTTPClient builds an SSRF-hardened HTTP client that routes each request host
// using download_proxy, per-scraper DownloadProxyResolver overrides, or global proxy fallback.
func NewAdaptiveMediaProxyHTTPClient(globalProxy, downloadProxy models.ProxyConfig, resolvers []models.DownloadProxyResolver, timeout, idleTimeout time.Duration) *http.Client {
	return httpclient.NewAdaptiveMediaProxyHTTPClient(globalProxy, downloadProxy, resolvers, timeout, idleTimeout)
}
