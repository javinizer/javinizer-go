package httpclient

import (
	"net"
	"net/url"
	"strings"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ssrf"
)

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
// because host is a public domain claimed by a registered scraper.
func HostUsesScraperMediaProxy(host string, globalProxy, downloadProxy models.ProxyConfig, resolvers []models.DownloadProxyResolver) (*models.ProxyProfile, bool) {
	profile := ResolveMediaProxyProfileForHost(host, globalProxy, downloadProxy, resolvers)
	if profile == nil {
		return nil, false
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
// scraper-owned public domain routed through an explicit proxy, static URL
// validation is used so remote proxy DNS resolution is not blocked by local
// DNS sinkholes or fake-IP pools.
func CheckMediaURL(rawURL string, globalProxy, downloadProxy models.ProxyConfig, resolvers []models.DownloadProxyResolver) error {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ssrf.CheckURL(rawURL)
	}
	if _, remoteDNS := HostUsesScraperMediaProxy(parsed.Hostname(), globalProxy, downloadProxy, resolvers); remoteDNS {
		return ssrf.CheckProxiedURL(rawURL)
	}
	return ssrf.CheckURL(rawURL)
}
