package scraperutil

import (
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// CleanString collapses whitespace and replaces non-breaking spaces with regular spaces.
func CleanString(v string) string {
	v = strings.ReplaceAll(v, "\u00a0", " ")
	v = strings.TrimSpace(v)
	v = strings.Join(strings.Fields(v), " ")
	return v
}

// NormalizeLanguage maps a language code to one of the supported canonical codes: ja, en, or zh.
func NormalizeLanguage(lang string) string {
	return NormalizeLanguageDefault(lang, "en")
}

// NormalizeLanguageDefault maps a language code to ja, en, or zh, returning fallback for unrecognized values.
func NormalizeLanguageDefault(lang, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ja":
		return "ja"
	case "en":
		return "en"
	case "zh", "cn", "tw":
		return "zh"
	default:
		return fallback
	}
}

var dateFormats = []string{
	"2006-01-02",
	"2006/01/02",
	"2006.01.02",
	"01-02-2006",
	"1-2-2006",
}

// ParseDate parses s against a set of common date formats and returns the first match.
func ParseDate(s string) *time.Time {
	s = CleanString(s)
	for _, f := range dateFormats {
		if t, err := time.Parse(f, s); err == nil {
			return &t
		}
	}
	return nil
}

// IntPtr returns a pointer to the given int value.
func IntPtr(i int) *int { return &i }

// BoolPtr returns a pointer to the given bool value.
func BoolPtr(b bool) *bool { return &b }

var nonAlphaNumRegex = regexp.MustCompile(`[^a-z0-9]+`)

// NormalizeID lowercases v and removes non-alphanumeric characters.
func NormalizeID(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	return nonAlphaNumRegex.ReplaceAllString(v, "")
}

var (
	labelNumberRegex      = regexp.MustCompile(`^([A-Za-z]+)-?(\d+)$`)
	dmmChannelPrefixRegex = regexp.MustCompile(`^(?:\d+|[hn]_\d+)([A-Za-z]+\d+)$`)
)

// ParseLabelNumber splits a display ID ("STAR-835", "star835") or a DMM
// content ID ("1star00835", "118abf194") into a lowercase label and a number
// padded to at least three digits ("star", "835"). The DMM channel prefix is
// only stripped from hyphen-less IDs, so a hyphenated label that starts with
// digits ("300MIUM-123") is rejected instead of misread as another label.
func ParseLabelNumber(id string) (label, number string, ok bool) {
	id = dmmChannelPrefixRegex.ReplaceAllString(strings.TrimSpace(id), "$1")
	m := labelNumberRegex.FindStringSubmatch(id)
	if m == nil {
		return "", "", false
	}
	number = strings.TrimLeft(m[2], "0")
	if len(number) < 3 {
		number = strings.Repeat("0", 3-len(number)) + number
	}
	return strings.ToLower(m[1]), number, true
}

// HasJapanese reports whether v contains any Hiragana, Katakana, or Han characters.
func HasJapanese(v string) bool {
	for _, r := range v {
		if unicode.In(r, unicode.Hiragana, unicode.Katakana, unicode.Han) {
			return true
		}
	}
	return false
}

// IsHTTPURL reports whether v parses as an http or https URL with a host.
func IsHTTPURL(v string) bool {
	return ParseHTTPURL(v) != nil
}

// ParseHTTPURL parses a trimmed HTTP(S) URL with a nonempty Host field.
// It checks URL syntax only; callers must apply their own origin policy.
func ParseHTTPURL(v string) *url.URL {
	u, err := url.Parse(strings.TrimSpace(v))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil
	}
	return u
}

// ResolveURL resolves raw against base into an absolute URL, handling protocol-relative and absolute inputs.
func ResolveURL(base, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "//") {
		return "https:" + raw
	}
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		return raw
	}

	baseURL, err := url.Parse(base)
	if err != nil {
		return raw
	}

	ref, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return baseURL.ResolveReference(ref).String()
}
