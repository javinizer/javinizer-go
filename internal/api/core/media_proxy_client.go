package core

import (
	"crypto/sha256"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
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

func nonEmptyProxyProfile(profile *models.ProxyProfile) *models.ProxyProfile {
	if profile == nil || strings.TrimSpace(profile.URL) == "" {
		return nil
	}
	return profile
}

// ResolveMediaProxyProfile returns the effective download or global proxy profile for media fetches, or nil when direct.
func ResolveMediaProxyProfile(globalProxy, downloadProxy models.ProxyConfig) *models.ProxyProfile {
	return ResolveMediaProxyProfileForHost("", globalProxy, downloadProxy, nil)
}

// ResolveMediaProxyProfileForHost returns the effective proxy profile for media fetches to host,
// honoring explicit download_proxy overrides, per-scraper download/scraper proxy overrides, and global proxy fallback.
func ResolveMediaProxyProfileForHost(host string, globalProxy, downloadProxy models.ProxyConfig, resolvers []models.DownloadProxyResolver) *models.ProxyProfile {
	if downloadProxy.Enabled {
		if resolved := nonEmptyProxyProfile(models.ResolveScraperProxy(globalProxy, &downloadProxy)); resolved != nil {
			return resolved
		}
		if resolved := nonEmptyProxyProfile(models.ResolveGlobalProxy(downloadProxy)); resolved != nil {
			return resolved
		}
	}
	host = strings.ToLower(strings.TrimSpace(host))
	if host != "" {
		for _, resolver := range resolvers {
			downloadOverride, scraperProxy, handled := resolver.ResolveDownloadProxyForHost(host)
			if !handled {
				continue
			}
			if !globalProxy.Enabled {
				return nil
			}
			if downloadOverride != nil {
				return nonEmptyProxyProfile(models.ResolveScraperProxy(globalProxy, downloadOverride))
			}
			if scraperProxy != nil {
				return nonEmptyProxyProfile(models.ResolveScraperProxy(globalProxy, scraperProxy))
			}
			break
		}
	}
	return nonEmptyProxyProfile(models.ResolveGlobalProxy(globalProxy))
}

func newDirectMediaTransport(idleTimeout time.Duration) *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	ssrf.WrapTransportWithSSRFCheck(tr, 30*time.Second)
	applyTransportHeaderTimeout(tr, idleTimeout)
	return tr
}

func newMediaProxyClientForProfile(proxyProfile *models.ProxyProfile, trustedCIDRs []*net.IPNet, timeout, idleTimeout time.Duration) *http.Client {
	if proxyProfile == nil {
		tr := newDirectMediaTransport(idleTimeout)
		return ssrf.NewSSRFSafeClientWithTransport(tr, timeout)
	}
	transport, err := httpclient.NewSSRFSafeTransport(proxyProfile, trustedCIDRs, 30*time.Second)
	if err != nil {
		logging.Warnf("Failed to create SSRF-safe media proxy transport (%s): %v; falling back to direct client", httpclient.SanitizeProxyURL(proxyProfile.URL), err)
		tr := newDirectMediaTransport(idleTimeout)
		return ssrf.NewSSRFSafeClientWithTransport(tr, timeout)
	}
	applyTransportHeaderTimeout(transport, idleTimeout)
	return ssrf.NewSSRFSafeClientWithTransport(transport, timeout)
}

// NewMediaProxyHTTPClient builds an SSRF-hardened HTTP client that honors configured download/global proxy profiles.
func NewMediaProxyHTTPClient(globalProxy, downloadProxy models.ProxyConfig, timeout time.Duration) *http.Client {
	return newMediaProxyClientForProfile(ResolveMediaProxyProfile(globalProxy, downloadProxy), mediaProxyTrustedCIDRs(), timeout, 0)
}

// NewAdaptiveMediaProxyHTTPClient builds an SSRF-hardened HTTP client that routes each request host
// using download_proxy, per-scraper DownloadProxyResolver overrides, or global proxy fallback.
func NewAdaptiveMediaProxyHTTPClient(globalProxy, downloadProxy models.ProxyConfig, resolvers []models.DownloadProxyResolver, timeout, idleTimeout time.Duration) *http.Client {
	trustedCIDRs := mediaProxyTrustedCIDRs()
	if len(resolvers) == 0 {
		return newMediaProxyClientForProfile(ResolveMediaProxyProfile(globalProxy, downloadProxy), trustedCIDRs, timeout, idleTimeout)
	}
	rt := &adaptiveMediaProxyRoundTripper{
		globalProxy:   globalProxy,
		downloadProxy: downloadProxy,
		resolvers:     resolvers,
		idleTimeout:   idleTimeout,
		trustedCIDRs:  trustedCIDRs,
		clients:       make(map[string]http.RoundTripper),
	}
	return ssrf.NewSSRFSafeClientWithRoundTripper(rt, timeout)
}

type adaptiveMediaProxyRoundTripper struct {
	globalProxy   models.ProxyConfig
	downloadProxy models.ProxyConfig
	resolvers     []models.DownloadProxyResolver
	idleTimeout   time.Duration
	trustedCIDRs  []*net.IPNet
	mu            sync.Mutex
	direct        http.RoundTripper
	clients       map[string]http.RoundTripper
	transports    []*http.Transport
}

func (a *adaptiveMediaProxyRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	host := ""
	if req != nil && req.URL != nil {
		host = req.URL.Hostname()
	}
	profile := ResolveMediaProxyProfileForHost(host, a.globalProxy, a.downloadProxy, a.resolvers)
	return a.roundTripperForProfile(profile).RoundTrip(req)
}

func (a *adaptiveMediaProxyRoundTripper) roundTripperForProfile(profile *models.ProxyProfile) http.RoundTripper {
	a.mu.Lock()
	defer a.mu.Unlock()
	if profile == nil {
		return a.directLocked()
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s", profile.URL, profile.Username, profile.Password)))
	key := fmt.Sprintf("%x", sum)
	if rt, ok := a.clients[key]; ok {
		return rt
	}
	tr, err := httpclient.NewSSRFSafeTransport(profile, a.trustedCIDRs, 30*time.Second)
	if err != nil {
		logging.Warnf("Failed to create SSRF-safe media proxy transport (%s): %v; falling back to direct client", httpclient.SanitizeProxyURL(profile.URL), err)
		return a.directLocked()
	}
	applyTransportHeaderTimeout(tr, a.idleTimeout)
	a.transports = append(a.transports, tr)
	rt := ssrf.NewPinnedProxyRoundTripper(tr, nil)
	a.clients[key] = rt
	return rt
}

func (a *adaptiveMediaProxyRoundTripper) directLocked() http.RoundTripper {
	if a.direct != nil {
		return a.direct
	}
	tr := newDirectMediaTransport(a.idleTimeout)
	a.transports = append(a.transports, tr)
	a.direct = tr
	return a.direct
}

func (a *adaptiveMediaProxyRoundTripper) CloseIdleConnections() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, tr := range a.transports {
		tr.CloseIdleConnections()
	}
}
