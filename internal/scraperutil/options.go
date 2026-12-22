package scraperutil

import (
	"fmt"
	"slices"
	"strings"

	"github.com/javinizer/javinizer-go/internal/models"
)

// RateLimitOption returns the standard rate_limit option definition (0-5000 ms).
func RateLimitOption() models.ScraperOption {
	return models.ScraperOption{
		Key:         "rate_limit",
		Label:       "Rate Limit",
		Description: "Delay between requests in milliseconds to avoid rate limiting",
		Type:        "number",
		Min:         IntPtr(0),
		Max:         IntPtr(5000),
		Unit:        "ms",
	}
}

// DefaultRateLimitOption returns a rate_limit option definition with explicit default and max values.
func DefaultRateLimitOption(defaultMs, maxMs int) models.ScraperOption {
	return models.ScraperOption{
		Key:         "rate_limit",
		Label:       "Rate Limit",
		Description: "Delay between requests in milliseconds",
		Type:        "number",
		Default:     defaultMs,
		Min:         IntPtr(0),
		Max:         IntPtr(maxMs),
		Unit:        "ms",
	}
}

// BaseURLOption returns a base_url option definition, setting Default only when defaultURL is non-empty.
func BaseURLOption(description, defaultURL string) models.ScraperOption {
	opt := models.ScraperOption{
		Key:         "base_url",
		Label:       "Base URL",
		Description: description,
		Type:        "string",
	}
	if defaultURL != "" {
		opt.Default = defaultURL
	}
	return opt
}

// LanguageOption returns a select option definition for metadata language.
func LanguageOption(defaultLang string, choices ...models.ScraperChoice) models.ScraperOption {
	return models.ScraperOption{
		Key:         "language",
		Label:       "Language",
		Description: "Language for metadata fields",
		Type:        "select",
		Default:     defaultLang,
		Choices:     choices,
	}
}

// FlareSolverrOption returns the standard use_flaresolverr option definition.
func FlareSolverrOption() models.ScraperOption {
	return models.ScraperOption{Key: "use_flaresolverr", Label: "Use FlareSolverr", Description: "Route requests through FlareSolverr to bypass Cloudflare protection", Type: "boolean"}
}

// PlaceholderOptions returns the placeholder_threshold and extra_placeholder_hashes options with the given threshold description.
func PlaceholderOptions(thresholdDesc string) []models.ScraperOption {
	return []models.ScraperOption{
		{Key: "placeholder_threshold", Label: "Placeholder Threshold", Description: thresholdDesc, Type: "number", Default: 10, Min: IntPtr(1), Max: IntPtr(1000), Unit: "KB"},
		{Key: "extra_placeholder_hashes", Label: "Extra Placeholder Hashes", Description: "Additional SHA256 hashes of known placeholder images. Each hash is a 64-character hex string.", Type: "string"},
	}
}

// ValidateLanguage verifies that lang is empty or one of the allowed language codes.
func ValidateLanguage(name, lang string, allowed ...string) error {
	if lang == "" || slices.Contains(allowed, lang) {
		return nil
	}
	quoted := make([]string, len(allowed))
	for i, a := range allowed {
		quoted[i] = "'" + a + "'"
	}
	var expected string
	switch len(quoted) {
	case 2:
		expected = quoted[0] + " or " + quoted[1]
	default:
		expected = strings.Join(quoted[:len(quoted)-1], ", ") + ", or " + quoted[len(quoted)-1]
	}
	return fmt.Errorf("%s: language must be %s, got %q", name, expected, lang)
}
