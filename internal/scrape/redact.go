package scrape

import (
	"net/url"
	"regexp"

	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

var (
	embeddedURLCredsRe = regexp.MustCompile(`(?i)https?://[^\s/]+@`)
	embeddedURLQueryRe = regexp.MustCompile(`(?i)(https?://[^\s?#]+)[?#][^\s]+`)
)

// RedactEmbeddedURLs scrubs embedded credentials and query/fragment strings
// from any HTTP(S) URLs appearing inside free-form text such as error messages.
func RedactEmbeddedURLs(s string) string {
	s = embeddedURLCredsRe.ReplaceAllString(s, "https://redacted:redacted@")
	s = embeddedURLQueryRe.ReplaceAllString(s, "$1")
	return s
}

// RedactSourceURL strips credentials and secret query parameters from a
// provenance URL while retaining non-secret query identifiers (v=, id=, sn=,
// …) and the path, so the source link stays usable but never leaks secrets.
func RedactSourceURL(input string) string {
	return scraperutil.RedactSourceURL(input)
}

// RedactURLQuery strips the query (and fragment) from a URL-shaped raw input
// before it reaches logs, failure JobEvents, or persisted provenance. Query
// strings may carry tokens; the redacted value keeps only scheme+host+path so
// a row is still identifiable without leaking secrets.
func RedactURLQuery(input string) string {
	if input == "" {
		return ""
	}
	u, err := url.Parse(input)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return input
	}
	if u.RawQuery == "" && u.Fragment == "" && u.User == nil {
		return input
	}
	// Clear userinfo (user:pass@) as well as query/fragment — a URL carrying
	// credentials must not leak them into logs or persisted identifiers.
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}
