package httpclient

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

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

func mediaTrustedCIDRs(extra ...string) []*net.IPNet {
	cidrs, invalid := ssrf.TrustedMediaCIDRsFromEnv()
	for _, entry := range invalid {
		logging.Warnf("Ignoring invalid CIDR/IP in %s: %s", ssrf.TrustedMediaCIDRsEnv, entry)
	}
	if len(extra) > 0 {
		extraCIDRs, extraInvalid := ssrf.ParseCIDRs(strings.Join(extra, ","))
		for _, entry := range extraInvalid {
			logging.Warnf("Ignoring invalid CIDR/IP in scrapers.trusted_media_cidrs: %s", entry)
		}
		cidrs = append(cidrs, extraCIDRs...)
	}
	return cidrs
}

func hostClaimedByScraper(host string, resolvers []models.DownloadProxyResolver) bool {
	cleanHost := normalizeMediaHost(host)
	if !isRemoteProxyDNSAllowedHost(cleanHost) {
		return false
	}
	for _, resolver := range resolvers {
		if _, _, handled := resolver.ResolveDownloadProxyForHost(cleanHost); handled {
			return true
		}
	}
	return false
}

func nonEmptyProxyProfile(profile *models.ProxyProfile) *models.ProxyProfile {
	if profile == nil || strings.TrimSpace(profile.URL) == "" {
		return nil
	}
	return profile
}

func normalizeMediaHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}

func isRemoteProxyDNSAllowedHost(host string) bool {
	clean := normalizeMediaHost(host)
	if clean == "" || ssrf.IsLocalHostname(clean) {
		return false
	}
	ipHost := clean
	if idx := strings.IndexByte(ipHost, '%'); idx >= 0 {
		ipHost = ipHost[:idx]
	}
	return net.ParseIP(ipHost) == nil
}

func isUsableProxyProfile(profile *models.ProxyProfile) bool {
	if nonEmptyProxyProfile(profile) == nil {
		return false
	}
	_, err := NewTransport(profile)
	return err == nil
}

// ApplyTransportHeaderTimeout configures response header, TLS handshake, and
// dial timeouts on an http.Transport when idleTimeout is positive.
func ApplyTransportHeaderTimeout(t *http.Transport, idleTimeout time.Duration) {
	if t == nil || idleTimeout <= 0 {
		return
	}
	t.ResponseHeaderTimeout = idleTimeout
	t.TLSHandshakeTimeout = idleTimeout
	if t.DialContext == nil {
		t.DialContext = (&net.Dialer{Timeout: idleTimeout}).DialContext
		return
	}
	origDial := t.DialContext
	t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialCtx, cancel := context.WithTimeout(ctx, idleTimeout)
		defer cancel()
		return origDial(dialCtx, network, addr)
	}
}

// ResolveMediaProxyProfile returns the effective download or global proxy profile for media fetches, or nil when direct.
func ResolveMediaProxyProfile(globalProxy, downloadProxy models.ProxyConfig) *models.ProxyProfile {
	return ResolveMediaProxyProfileForHost("", globalProxy, downloadProxy, nil)
}

// ResolveMediaProxyProfileForHost returns the effective proxy profile for media
// fetches to host, honoring explicit download_proxy overrides, per-scraper
// download/scraper proxy overrides, and global proxy fallback.
func ResolveMediaProxyProfileForHost(host string, globalProxy, downloadProxy models.ProxyConfig, resolvers []models.DownloadProxyResolver) *models.ProxyProfile {
	if downloadProxy.Enabled {
		if resolved := nonEmptyProxyProfile(models.ResolveScraperProxy(globalProxy, &downloadProxy)); resolved != nil {
			return resolved
		}
		if resolved := nonEmptyProxyProfile(models.ResolveGlobalProxy(downloadProxy)); resolved != nil {
			return resolved
		}
	}
	host = normalizeMediaHost(host)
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

// HostUsesScraperMediaProxy returns the resolved proxy profile for host and
// reports whether target DNS resolution should be delegated to that proxy
// because host is a public domain claimed by a registered scraper and the
// selected proxy profile can construct a valid transport.
func HostUsesScraperMediaProxy(host string, globalProxy, downloadProxy models.ProxyConfig, resolvers []models.DownloadProxyResolver) (*models.ProxyProfile, bool) {
	profile := ResolveMediaProxyProfileForHost(host, globalProxy, downloadProxy, resolvers)
	if profile == nil {
		return nil, false
	}
	if !isUsableProxyProfile(profile) {
		return profile, false
	}
	cleanHost := normalizeMediaHost(host)
	if !isRemoteProxyDNSAllowedHost(cleanHost) {
		return profile, false
	}
	for _, resolver := range resolvers {
		if _, _, handled := resolver.ResolveDownloadProxyForHost(cleanHost); handled {
			return profile, true
		}
	}
	return profile, false
}

// CheckMediaURL validates rawURL for media fetches. When rawURL targets a
// scraper-owned public domain routed through a usable explicit proxy, static
// URL validation is used so remote proxy DNS resolution is not blocked by
// local DNS sinkholes or fake-IP pools.
func CheckMediaURL(rawURL string, globalProxy, downloadProxy models.ProxyConfig, resolvers []models.DownloadProxyResolver, extraTrustedMediaCIDRs ...string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ssrf.CheckURL(rawURL)
	}
	if _, remoteDNS := HostUsesScraperMediaProxy(parsed.Hostname(), globalProxy, downloadProxy, resolvers); remoteDNS {
		return ssrf.CheckProxiedURL(rawURL)
	}
	if trusted := mediaTrustedCIDRs(extraTrustedMediaCIDRs...); len(trusted) > 0 && hostClaimedByScraper(parsed.Hostname(), resolvers) {
		return ssrf.CheckURLWithAllowedCIDRs(rawURL, trusted)
	}
	return ssrf.CheckURL(rawURL)
}

func newDirectMediaTransport(idleTimeout time.Duration, allowedCIDRs ...*net.IPNet) *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	ssrf.WrapTransportWithAllowedCIDRs(tr, allowedCIDRs, 30*time.Second)
	ApplyTransportHeaderTimeout(tr, idleTimeout)
	return tr
}

func newMediaProxyClientForProfile(proxyProfile *models.ProxyProfile, trustedCIDRs []*net.IPNet, timeout, idleTimeout time.Duration) *http.Client {
	if proxyProfile == nil {
		tr := newDirectMediaTransport(idleTimeout)
		return ssrf.NewSSRFSafeClientWithTransport(tr, timeout)
	}
	transport, err := NewSSRFSafeTransport(proxyProfile, trustedCIDRs, 30*time.Second)
	if err != nil {
		logging.Warnf("Failed to create SSRF-safe media proxy transport (%s): %v; falling back to direct client", SanitizeProxyURL(proxyProfile.URL), err)
		tr := newDirectMediaTransport(idleTimeout)
		return ssrf.NewSSRFSafeClientWithTransport(tr, timeout)
	}
	ApplyTransportHeaderTimeout(transport, idleTimeout)
	return ssrf.NewSSRFSafeClientWithTransport(transport, timeout)
}

// NewMediaProxyHTTPClient builds an SSRF-hardened HTTP client that honors configured download/global proxy profiles.
func NewMediaProxyHTTPClient(globalProxy, downloadProxy models.ProxyConfig, timeout time.Duration) *http.Client {
	return newMediaProxyClientForProfile(ResolveMediaProxyProfile(globalProxy, downloadProxy), mediaProxyTrustedCIDRs(), timeout, 0)
}

// NewAdaptiveMediaProxyHTTPClient builds an SSRF-hardened HTTP client that routes each request host
// using download_proxy, per-scraper DownloadProxyResolver overrides, or global proxy fallback.
func NewAdaptiveMediaProxyHTTPClient(globalProxy, downloadProxy models.ProxyConfig, resolvers []models.DownloadProxyResolver, timeout, idleTimeout time.Duration, extraTrustedMediaCIDRs ...string) *http.Client {
	trustedCIDRs := mediaProxyTrustedCIDRs()
	if len(resolvers) == 0 {
		return newMediaProxyClientForProfile(ResolveMediaProxyProfile(globalProxy, downloadProxy), trustedCIDRs, timeout, idleTimeout)
	}
	rt := &adaptiveMediaProxyRoundTripper{
		globalProxy:       globalProxy,
		downloadProxy:     downloadProxy,
		resolvers:         resolvers,
		idleTimeout:       idleTimeout,
		trustedCIDRs:      trustedCIDRs,
		trustedMediaCIDRs: mediaTrustedCIDRs(extraTrustedMediaCIDRs...),
		clients:           make(map[string]http.RoundTripper),
	}
	return &http.Client{
		Transport: rt,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if err := CheckMediaURL(req.URL.String(), globalProxy, downloadProxy, resolvers, extraTrustedMediaCIDRs...); err != nil {
				return fmt.Errorf("SSRF blocked: redirect to private/internal IP: %w", err)
			}
			if len(via) >= 10 {
				return fmt.Errorf("SSRF blocked: too many redirects (>10)")
			}
			return nil
		},
	}
}

type adaptiveMediaProxyRoundTripper struct {
	globalProxy       models.ProxyConfig
	downloadProxy     models.ProxyConfig
	resolvers         []models.DownloadProxyResolver
	idleTimeout       time.Duration
	trustedCIDRs      []*net.IPNet
	trustedMediaCIDRs []*net.IPNet
	mu                sync.Mutex
	direct            http.RoundTripper
	directTrusted     http.RoundTripper
	clients           map[string]http.RoundTripper
	transports        []*http.Transport
}

func (a *adaptiveMediaProxyRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	host := ""
	if req != nil && req.URL != nil {
		host = req.URL.Hostname()
	}
	profile, remoteDNS := HostUsesScraperMediaProxy(host, a.globalProxy, a.downloadProxy, a.resolvers)
	if profile == nil && len(a.trustedMediaCIDRs) > 0 && hostClaimedByScraper(host, a.resolvers) {
		return a.directTrustedLocked().RoundTrip(req)
	}
	return a.roundTripperForProfile(profile, remoteDNS).RoundTrip(req)
}

func (a *adaptiveMediaProxyRoundTripper) directTrustedLocked() http.RoundTripper {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.directTrusted != nil {
		return a.directTrusted
	}
	tr := newDirectMediaTransport(a.idleTimeout, a.trustedMediaCIDRs...)
	a.transports = append(a.transports, tr)
	a.directTrusted = tr
	return a.directTrusted
}

func (a *adaptiveMediaProxyRoundTripper) roundTripperForProfile(profile *models.ProxyProfile, remoteDNS bool) http.RoundTripper {
	a.mu.Lock()
	defer a.mu.Unlock()
	if profile == nil {
		return a.directLocked()
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%t|%s|%s|%s", remoteDNS, profile.URL, profile.Username, profile.Password)))
	key := fmt.Sprintf("%x", sum)
	if rt, ok := a.clients[key]; ok {
		return rt
	}
	var (
		tr  *http.Transport
		err error
	)
	if remoteDNS {
		tr, err = NewProxyHostSSRFSafeTransport(profile, a.trustedCIDRs, 30*time.Second)
	} else {
		tr, err = NewSSRFSafeTransport(profile, a.trustedCIDRs, 30*time.Second)
	}
	if err != nil {
		logging.Warnf("Failed to create SSRF-safe media proxy transport (%s): %v; falling back to direct client", SanitizeProxyURL(profile.URL), err)
		return a.directLocked()
	}
	ApplyTransportHeaderTimeout(tr, a.idleTimeout)
	a.transports = append(a.transports, tr)
	var rt http.RoundTripper = tr
	if !remoteDNS {
		rt = ssrf.NewPinnedProxyRoundTripper(tr, nil)
	}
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
