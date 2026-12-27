package httpclient

import (
	"net/url"
	"strings"

	"github.com/javinizer/javinizer-go/internal/config"
)

// ResolveMediaUserAgent returns the User-Agent for a media download. FC2 signs each video URL for the
// User-Agent that requested it, so its lookup and its download both use the default browser value.
func ResolveMediaUserAgent(downloadURL, configured string) string {
	if parsed, err := url.Parse(downloadURL); err == nil && strings.HasSuffix(strings.ToLower(parsed.Hostname()), ".fc2.com") {
		return config.DefaultScraperUserAgent
	}
	return configured
}

// ResolveMediaReferer selects a compatible Referer header for media requests.
func ResolveMediaReferer(downloadURL, configuredReferer string) string {
	parsedURL, err := url.Parse(downloadURL)
	if err != nil {
		return configuredReferer
	}

	host := strings.ToLower(parsedURL.Hostname())
	switch {
	case strings.HasSuffix(host, "jdbstatic.com"), strings.HasSuffix(host, "javdb.com"):
		return "https://javdb.com/"
	case strings.HasSuffix(host, "javbus.com"), strings.HasSuffix(host, "javbus.org"):
		return "https://www.javbus.com/"
	case strings.HasSuffix(host, "aventertainments.com"):
		return "https://www.aventertainments.com/"
	case strings.HasSuffix(host, "caribbeancom.com"):
		return "https://www.caribbeancom.com/"
	case strings.HasSuffix(host, "libredmm.com"):
		return "https://www.libredmm.com/"
	case strings.HasSuffix(host, "dmm.co.jp"), strings.HasSuffix(host, "dmm.com"), strings.Contains(host, ".dmm."):
		return "https://www.dmm.co.jp/"
	}

	if configuredReferer != "" {
		return configuredReferer
	}

	if (parsedURL.Scheme == "http" || parsedURL.Scheme == "https") && parsedURL.Host != "" {
		return parsedURL.Scheme + "://" + parsedURL.Host + "/"
	}

	return ""
}
