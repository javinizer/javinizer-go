package scraperutil

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-resty/resty/v2"

	"github.com/javinizer/javinizer-go/internal/challengedetect"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
)

// MatchesHostSuffix reports whether host equals any domain in domains or is a
// subdomain of it (case-insensitive, trimmed).
func MatchesHostSuffix(host string, domains ...string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return false
	}
	for _, domain := range domains {
		d := strings.ToLower(strings.TrimSpace(domain))
		if d == "" {
			continue
		}
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

// URLMatchesHost reports whether rawURL parses and its hostname matches any
// domain in domains via MatchesHostSuffix.
func URLMatchesHost(rawURL string, domains ...string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	return MatchesHostSuffix(u.Hostname(), domains...)
}

// ResolveDownloadProxyForHost returns the download and scraper proxy overrides
// from settings when host matches any domain in domains.
func ResolveDownloadProxyForHost(host string, settings *models.ScraperSettings, domains ...string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	if settings == nil || !MatchesHostSuffix(host, domains...) {
		return nil, nil, false
	}
	return settings.DownloadProxy, settings.Proxy, true
}

// ResolveBaseURL returns rawURL trimmed of whitespace and trailing slashes,
// falling back to defaultURL when rawURL is blank.
func ResolveBaseURL(rawURL, defaultURL string) string {
	base := strings.TrimSpace(rawURL)
	if base == "" {
		base = defaultURL
	}
	return strings.TrimRight(base, "/")
}

// CheckHTTPStatus maps non-200 HTTP status codes into structured scraper errors.
func CheckHTTPStatus(displayName string, status int) error {
	switch status {
	case http.StatusOK:
		return nil
	case http.StatusNotFound:
		return models.NewScraperNotFoundError(displayName, "page not found")
	case http.StatusTooManyRequests:
		return models.NewScraperStatusError(displayName, http.StatusTooManyRequests, "rate limited")
	case http.StatusForbidden, http.StatusUnavailableForLegalReasons:
		return models.NewScraperStatusError(displayName, status, "access blocked")
	default:
		return models.NewScraperStatusError(displayName, status, fmt.Sprintf("%s returned status code %d", displayName, status))
	}
}

// FetchHTML waits on limiter (when non-nil), performs a GET via client, decodes
// the HTML response charset, and optionally detects Cloudflare challenge pages.
func FetchHTML(ctx context.Context, limiter *ratelimit.Limiter, client *resty.Client, targetURL, displayName string, checkChallenge bool) (string, int, error) {
	if limiter != nil {
		if err := limiter.Wait(ctx); err != nil {
			return "", 0, err
		}
	}

	resp, err := client.R().SetContext(ctx).Get(targetURL)
	if err != nil {
		return "", 0, err
	}

	decoded := DecodeHTMLResponse(resp)
	if checkChallenge && resp.StatusCode() == http.StatusOK && challengedetect.IsCloudflareChallengePage(decoded) {
		return "", resp.StatusCode(), models.NewScraperChallengeError(
			displayName,
			fmt.Sprintf("%s returned a Cloudflare challenge page (request blocked; adjust proxy/IP)", displayName),
		)
	}
	return decoded, resp.StatusCode(), nil
}
