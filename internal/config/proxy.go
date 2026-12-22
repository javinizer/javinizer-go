package config

import "strings"

// ResolveScraperUserAgent resolves the effective User-Agent for a scraper.
func ResolveScraperUserAgent(userAgent string) string {
	if ua := strings.TrimSpace(userAgent); ua != "" {
		return ua
	}
	return DefaultScraperUserAgent
}
