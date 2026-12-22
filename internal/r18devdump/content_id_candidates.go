package r18devdump

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const t28Series = "t28"

var contentIDFullRegex = regexp.MustCompile(`^(\d*)([a-z]+)(\d+)(.*)$`)

var compoundContentIDRegex = regexp.MustCompile(`^(?:\d+[a-z]+\d+(?:[a-z]+\d+)+|[a-z]+\d+(?:(?:sp|br|b)?tk\d|(?:re|jo)\d{2}|an\d{2}v\d{2}))$`)

var wideNumericCIDRegex = regexp.MustCompile(`^(?:t28|[a-z]+)\d{5,}[a-z]{0,3}$`)

var underscoreContentIDRegex = regexp.MustCompile(`^[a-z]_\d+[a-z]+\d+`)

// ContentIDCandidates constructs possible content_id formats from a dvd_id.
func ContentIDCandidates(id string) []string {
	return contentIDCandidates(id, false)
}

func contentIDCandidates(id string, markerAware bool) []string {
	direct := strings.ToLower(normalizeDVDID(id))

	trimmed := strings.TrimSpace(id)
	series, numStr := SplitSeriesAndNumber(trimmed)
	if series == "" || numStr == "" {
		if direct != "" {
			series, numStr = SplitSeriesAndNumber(direct)
		}
	}
	if series == "" || numStr == "" {
		if underscoreContentIDRegex.MatchString(direct) || compoundContentIDRegex.MatchString(direct) {
			return []string{direct}
		}
		return nil
	}

	if markerAware {
		if m := t28RemasterBaseRegex.FindStringSubmatch(direct); m != nil {
			series, numStr = t28Series, m[1]
		} else if m := prefixedT28RemasterBaseRegex.FindStringSubmatch(direct); m != nil {
			switch m[1] {
			case "9", "1":
				series, numStr = t28Series, m[2]
			default:
				if !slices.Contains(ContentIDPrefixLookup["t"], m[1]) {
					return []string{direct}
				}
			}
		}
	}
	return expandCandidates(direct, series, numStr, markerAware)
}

func expandCandidates(direct, series, numStr string, markerAware bool) []string {
	series = strings.ToLower(series)
	num, err := strconv.Atoi(numStr)
	if err != nil {
		return nil
	}

	padded3 := fmt.Sprintf("%03d", num)
	padded5 := fmt.Sprintf("%05d", num)

	var prefixes []string
	if markerAware && series == t28Series {
		prefixes = []string{"9", "", "1"}
	} else if lookup, ok := ContentIDPrefixLookup[series]; ok {
		prefixes = lookup
	} else {
		prefixes = []string{"", "1"}
	}

	variations := make([]string, 0, len(prefixes)*2+1)
	seen := make(map[string]bool, len(prefixes)*2+1)

	for _, prefix := range prefixes {
		variations = appendUniqueBy(variations, seen, nil, prefix+series+padded5, prefix+series+padded3)
	}

	if direct != "" {
		if looksLikeContentID(direct) {
			if seen[direct] {
				out := []string{direct}
				for _, v := range variations {
					if v != direct {
						out = append(out, v)
					}
				}
				return out
			}
			return append([]string{direct}, variations...)
		}
		variations = appendUniqueBy(variations, seen, nil, direct)
	}

	return variations
}

func appendUniqueBy(dst []string, seen map[string]bool, keyFn func(string) string, items ...string) []string {
	for _, item := range items {
		key := item
		if keyFn != nil {
			key = keyFn(item)
		}
		if !seen[key] {
			seen[key] = true
			dst = append(dst, item)
		}
	}
	return dst
}

func appendUniqueCandidates(base, extra []string) []string {
	seen := make(map[string]bool, len(base)+len(extra))
	for _, c := range base {
		seen[c] = true
	}
	return appendUniqueBy(base, seen, nil, extra...)
}

var prefixedT28RemasterBaseRegex = regexp.MustCompile(`^(\d+)t28(\d+)$`)

var t28RemasterBaseRegex = regexp.MustCompile(`(?i)^t28(\d+)$`)

var remasterMarkerTailRgx = regexp.MustCompile(`(?i)^(.*\d)([ez]?)(hd|ai|h)$`)

var tDisplayRemasterRegex = regexp.MustCompile(`^(.*?)[-_.\s](\d+)([-_.\s]*[ez])?[-_.\s]*(?:hd|ai|h)$`)

// ContentIDCandidatesWithMarker is ContentIDCandidates for marker-bearing
func ContentIDCandidatesWithMarker(id string) []string {
	raw := strings.ToLower(strings.TrimSpace(id))
	if parts := remasterMarkerTailRgx.FindStringSubmatch(raw); parts != nil && underscoreContentIDRegex.FindString(parts[1]) == parts[1] {
		return []string{raw}
	}
	trimmedLower := strings.Join(strings.Fields(raw), " ")
	hasSeparator := strings.ContainsAny(trimmedLower, "-_. ")
	compacted := strings.NewReplacer("-", "", "_", "", ".", "", " ", "").Replace(trimmedLower)
	m := remasterMarkerTailRgx.FindStringSubmatch(compacted)
	if m == nil {
		return ContentIDCandidates(id)
	}
	marker := strings.ToLower(m[3])
	suffix := strings.ToLower(m[2])
	if marker == "hd" && (hasSeparator || (!looksLikeContentID(strings.ToLower(compacted)) && !wideNumericCIDRegex.MatchString(strings.ToLower(compacted)))) {
		marker = "h"
	}
	baseInput := m[1]
	var base []string
	if hasSeparator {
		if ts := tDisplayRemasterRegex.FindStringSubmatch(trimmedLower); ts != nil {
			if !isAlpha(ts[1]) && ts[1] != t28Series {
				return nil
			}
			base = expandCandidates(m[1], ts[1], ts[2], true)
			if len(ts[3]) > 1 && ts[1] != t28Series && t28RemasterBaseRegex.MatchString(m[1]) {
				base = appendUniqueCandidates(base, contentIDCandidates(m[1], true))
			}
		}
	}
	if base == nil {
		base = contentIDCandidates(baseInput, true)
	}
	out := make([]string, 0, len(base)+1)
	if !hasSeparator && ((looksLikeContentID(raw) && contentIDFullRegex.MatchString(raw)) || wideNumericCIDRegex.MatchString(raw)) {
		out = append(out, raw)
	}
	for _, c := range base {
		candidate := c + suffix + marker
		if len(out) == 0 || candidate != out[0] {
			out = append(out, candidate)
		}
	}
	return out
}

func looksLikeContentID(direct string) bool {
	return underscoreContentIDRegex.MatchString(direct) ||
		(direct != "" && direct[0] >= '0' && direct[0] <= '9')
}

// SplitSeriesAndNumber splits a dvd_id like "START-575" into ("START", "575")
func SplitSeriesAndNumber(id string) (string, string) {
	if parts := strings.SplitN(id, "-", 2); len(parts) == 2 {
		if isAlpha(parts[0]) && isDigit(parts[1]) {
			return parts[0], parts[1]
		}
	}

	lowered := strings.ToLower(id)
	if m := contentIDFullRegex.FindStringSubmatch(lowered); m != nil && (m[4] == "" || isAlpha(m[4])) {
		return m[2], m[3]
	}

	return "", ""
}

func allMatchASCII(s string, ok func(rune) bool) bool {
	for _, r := range s {
		if !ok(r) {
			return false
		}
	}
	return len(s) > 0
}

func isAlpha(s string) bool {
	return allMatchASCII(s, func(r rune) bool { return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') })
}

func isDigit(s string) bool {
	return allMatchASCII(s, func(r rune) bool { return r >= '0' && r <= '9' })
}
