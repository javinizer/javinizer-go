package core

import (
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ssrf"
)

func mediaProxyTrustedCIDRs() []*net.IPNet {
	cidrs, invalid := ssrf.ProxyTrustedCIDRsFromEnv()
	for _, entry := range invalid {
		logging.Warnf("Ignoring invalid CIDR/IP in %s: %s", ssrf.ProxyTrustedCIDRsEnv, entry)
	}
	return cidrs
}

// ResolveMediaProxyProfile returns the effective download or global proxy profile for media fetches, or nil when direct.
func ResolveMediaProxyProfile(globalProxy, downloadProxy models.ProxyConfig) *models.ProxyProfile {
	if downloadProxy.Enabled {
		if resolved := models.ResolveScraperProxy(globalProxy, &downloadProxy); resolved != nil && strings.TrimSpace(resolved.URL) != "" {
			return resolved
		}
		if resolved := models.ResolveGlobalProxy(downloadProxy); resolved != nil && strings.TrimSpace(resolved.URL) != "" {
			return resolved
		}
	}
	if resolved := models.ResolveGlobalProxy(globalProxy); resolved != nil && strings.TrimSpace(resolved.URL) != "" {
		return resolved
	}
	return nil
}

// NewMediaProxyHTTPClient builds an SSRF-hardened HTTP client that honors configured download/global proxy profiles.
func NewMediaProxyHTTPClient(globalProxy, downloadProxy models.ProxyConfig, timeout time.Duration) *http.Client {
	proxyProfile := ResolveMediaProxyProfile(globalProxy, downloadProxy)
	if proxyProfile == nil {
		return ssrf.NewSSRFSafeClient(timeout)
	}
	transport, err := httpclient.NewSSRFSafeTransport(proxyProfile, mediaProxyTrustedCIDRs(), 30*time.Second)
	if err != nil {
		logging.Warnf("Failed to create SSRF-safe media proxy transport (%s): %v; falling back to direct client", httpclient.SanitizeProxyURL(proxyProfile.URL), err)
		return ssrf.NewSSRFSafeClient(timeout)
	}
	return ssrf.NewSSRFSafeClientWithTransport(transport, timeout)
}
