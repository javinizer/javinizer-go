// Package challengedetect provides utilities for detecting Cloudflare
// anti-bot challenge pages from HTTP response bodies.
//
// Extracted as a leaf package (zero internal dependencies) so that both
// models (for backward-compatible re-export) and scraper packages can
// import it without creating circular dependencies.
package challengedetect

import "strings"

const (
	cloudflareMarker        = "cloudflare"
	challengePlatformPrefix = "/cdn-cgi/challenge-platform/"
)

var (
	highConfidenceMarkers = []string{
		"cf-browser-verification",
		"cf_chl_",
		"cf-challenge",
		"cf-please-wait",
		"cf-captcha-container",
		"cf_captcha_kind",
		"/cdn-cgi/l/chk_jschl",
		"checking your browser before accessing",
		"enable javascript and cookies to continue",
		"ddos protection by cloudflare",
	}

	titleCorroborationMarkers = []string{
		cloudflareMarker,
		"/cdn-cgi/",
		"challenge-platform",
		"ray id",
		"cf-ray",
		"cf-error-details",
		"cf-wrapper",
		"turnstile",
		"captcha",
		"challenge-running",
		"challenge-stage",
		"challenge-error-text",
		"enable javascript",
		"checking if the site connection is secure",
		"verify you are human",
		"sorry, you have been blocked",
		"please complete the security check",
	}
)

// IsCloudflareChallengePage detects Cloudflare anti-bot/interstitial challenge pages
// from HTML content. These pages are often returned with HTTP 200.
func IsCloudflareChallengePage(body string) bool {
	lower := strings.ToLower(strings.TrimSpace(body))
	if lower == "" {
		return false
	}

	if hasChallengeOrchestratePath(lower) || containsAny(lower, highConfidenceMarkers...) {
		return true
	}

	if isChallengeTitle(extractTitle(lower)) && containsAny(lower, titleCorroborationMarkers...) {
		return true
	}

	return hasCloudflareBlockSignature(lower)
}

func hasChallengeOrchestratePath(lower string) bool {
	offset := 0
	for {
		idx := strings.Index(lower[offset:], challengePlatformPrefix)
		if idx == -1 {
			return false
		}
		rest := lower[offset+idx+len(challengePlatformPrefix):]
		if end := strings.IndexAny(rest, "\"'<> \t\r\n)"); end != -1 {
			rest = rest[:end]
		}
		if containsAny(rest, "orchestrate/chl_", "orchestrate/jsch", "orchestrate/managed") {
			return true
		}
		offset += idx + len(challengePlatformPrefix)
	}
}

func extractTitle(lower string) string {
	offset := 0
	for {
		idx := strings.Index(lower[offset:], "<title")
		if idx == -1 {
			return ""
		}
		after := offset + idx + len("<title")
		if after >= len(lower) {
			return ""
		}
		next := lower[after]
		if next != '>' && next != ' ' && next != '\t' && next != '\n' && next != '\r' {
			offset = after
			continue
		}
		gt := strings.IndexByte(lower[after:], '>')
		if gt == -1 {
			return ""
		}
		contentStart := after + gt + 1
		end := strings.Index(lower[contentStart:], "</title>")
		if end == -1 {
			return ""
		}
		return strings.TrimSpace(lower[contentStart : contentStart+end])
	}
}

func isChallengeTitle(title string) bool {
	if title == "" {
		return false
	}
	normalized := strings.Join(strings.Fields(title), " ")
	trimmed := strings.TrimRight(normalized, ".…! ")
	switch trimmed {
	case "just a moment", "attention required", "one more step":
		return true
	}
	if !strings.Contains(normalized, cloudflareMarker) {
		return false
	}
	return strings.HasPrefix(normalized, "attention required") ||
		strings.HasPrefix(normalized, "access denied") ||
		strings.HasPrefix(normalized, "please wait") ||
		strings.HasPrefix(normalized, "one more step")
}

func hasCloudflareBlockSignature(lower string) bool {
	if strings.Contains(lower, "cf-error-details") &&
		containsAny(lower, cloudflareMarker, "ray id", "cf-ray") {
		return true
	}
	if strings.Contains(lower, "cloudflare ray id") &&
		containsAny(lower,
			"sorry, you have been blocked",
			"you are unable to access",
			"you are being rate limited",
			"please complete the security check",
			"why have i been blocked",
			"attention required",
		) {
		return true
	}
	return false
}

func containsAny(s string, markers ...string) bool {
	for _, marker := range markers {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return false
}
