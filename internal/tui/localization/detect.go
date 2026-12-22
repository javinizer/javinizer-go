package localization

import (
	"strings"

	"golang.org/x/text/language"
)

// DetectOSLocale returns the operating system's preferred BCP 47 locale tags, most-preferred first.
func DetectOSLocale() []string {
	tags := normalizeAndValidate(detectPlatformLocale())
	if len(tags) == 0 {
		return []string{"en"}
	}
	return tags
}

func normalizeAndValidate(raw []string) []string {
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, r := range raw {
		r = strings.TrimSpace(r)
		if r == "" || isNeutralLocale(r) {
			continue
		}
		tag := normalizeOne(r)
		if tag == "" {
			continue
		}
		if _, err := language.Parse(tag); err != nil {
			continue
		}
		if !seen[tag] {
			seen[tag] = true
			out = append(out, tag)
		}
	}
	return out
}

func isNeutralLocale(raw string) bool {
	switch raw {
	case "C", "POSIX", "C.UTF-8":
		return true
	}
	return false
}

func normalizeOne(raw string) string {
	if i := strings.IndexByte(raw, '@'); i >= 0 {
		raw = raw[:i]
	}
	if i := strings.IndexByte(raw, '.'); i >= 0 {
		raw = raw[:i]
	}
	return strings.ReplaceAll(raw, "_", "-")
}

func parseLanguageEnv(value string) []string {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	parts := strings.Split(value, ":")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func detectFromEnv(getenv func(string) string) []string {
	var tags []string
	tags = append(tags, parseLanguageEnv(getenv("LANGUAGE"))...)
	for _, name := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if val := strings.TrimSpace(getenv(name)); val != "" {
			tags = append(tags, val)
		}
	}
	return tags
}
