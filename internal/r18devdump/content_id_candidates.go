package r18devdump

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const t28Series = "t28"

var contentIDFullRegex = regexp.MustCompile(`^(\d*)([a-z]+)(\d+)(.*)$`)

var compoundContentIDRegex = regexp.MustCompile(`^(?:\d+[a-z]+\d+(?:[a-z]+\d+)+|[a-z]+\d+(?:(?:sp|br|b)?tk\d|(?:re|jo)\d{2}|an\d{2}v\d{2}))$`)

// wideNumericCIDRegex recognizes prefixless content IDs with at least five
// number digits. Five-digit raw identities keep their historical meaning;
// wider server numbers must not lose their literal marker or leading zeros.
var wideNumericCIDRegex = regexp.MustCompile(`^(?:t28|[a-z]+)\d{5,}[a-z]{0,3}$`)

// underscoreContentIDRegex recognizes PPV-style content_ids (h_086mesu00103),
// which SplitSeriesAndNumber cannot decompose because of the underscore.
var underscoreContentIDRegex = regexp.MustCompile(`^[a-z]_\d+[a-z]+\d+`)

// ContentIDCandidates constructs possible content_id formats from a dvd_id.
// For "START-575", generates: ["1start00575", "1start575"]
// For "ABF-346", generates: ["118abf00346", "118abf346", "436abf00346", "436abf346"]
// The r18.dev content_id format is: [DMM-prefix][series][zero-padded-number]
// Uses the ContentIDPrefixLookup table built from r18.dev database dumps to find
// known prefixes per series. Falls back to common prefixes if the series is unknown.
func ContentIDCandidates(id string) []string {
	return contentIDCandidates(id, false)
}

func contentIDCandidates(id string, markerAware bool) []string {
	// Identity candidate: the input itself in content-id form. It leads for
	// content-id-shaped input (leading numeric prefix or zero-padded 5-digit
	// number, e.g. "118ipx00535", "lulu00441") so exact content_id queries
	// honor their own row; for display-id-shaped input it is appended last so
	// canonical zero-padded variants keep priority.
	direct := strings.ToLower(normalizeDVDID(id))

	// Normalize before splitting: tolerate surrounding/internal whitespace and
	// display-id formatting so inputs like " LULU-441 " or "LULU 441" expand.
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
				// Known T catalog prefixes pin T; unknown prefixes leave the
				// compact T/T28 boundary ambiguous, so retain only identity.
				knownT := false
				for _, prefix := range ContentIDPrefixLookup["t"] {
					if prefix == m[1] {
						knownT = true
						break
					}
				}
				if !knownT {
					return []string{direct}
				}
			}
		}
	}
	return expandCandidates(direct, series, numStr, markerAware)
}

// expandCandidates renders the zero-padded, prefix-expanded candidate list for
// an already-parsed (direct, series, number) triple. Callers that pinned the
// separator boundary themselves use this directly so parsing never re-derives
// a bound the display spelling already fixed.
func expandCandidates(direct, series, numStr string, markerAware bool) []string {
	series = strings.ToLower(series)
	num, err := strconv.Atoi(numStr)
	if err != nil {
		return nil
	}

	padded3 := fmt.Sprintf("%03d", num)
	padded5 := fmt.Sprintf("%05d", num)

	// Look up known prefixes for this series from the r18.dev database dump
	var prefixes []string
	if markerAware && series == t28Series {
		prefixes = []string{"9", "", "1"}
	} else if lookup, ok := ContentIDPrefixLookup[series]; ok {
		prefixes = lookup
	} else {
		// Fallback: try common prefixes for unknown series
		prefixes = []string{"", "1"}
	}

	var variations []string
	seen := make(map[string]bool)

	add := func(v string) {
		if !seen[v] {
			seen[v] = true
			variations = append(variations, v)
		}
	}

	for _, prefix := range prefixes {
		// 5-digit padded (standard DMM content_id format)
		add(prefix + series + padded5)
		// 3-digit padded (used by many r18.dev content_ids)
		add(prefix + series + padded3)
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
		add(direct)
	}

	return variations
}

// appendUniqueCandidates appends the extra candidates that base does not
// already carry, preserving first-seen order so the leading set keeps its
// priority.
func appendUniqueCandidates(base, extra []string) []string {
	seen := make(map[string]bool, len(base)+len(extra))
	for _, c := range base {
		seen[c] = true
	}
	for _, c := range extra {
		if !seen[c] {
			seen[c] = true
			base = append(base, c)
		}
	}
	return base
}

var prefixedT28RemasterBaseRegex = regexp.MustCompile(`^(\d+)t28(\d+)$`)

var t28RemasterBaseRegex = regexp.MustCompile(`(?i)^t28(\d+)$`)

var remasterMarkerTailRgx = regexp.MustCompile(`(?i)^(.*\d)([ez]?)(hd|ai|h)$`)

// tDisplayRemasterRegex captures a separator-pinned display spelling of the
// form <series><sep><digits>[<sep>E/Z]<marker>: the separator pins the series
// boundary ("t-28123-hd" => series t, number 28123), which the compacted
// candidate shape would otherwise collapse into t28/123. The optional E/Z
// catalog suffix accepts a separator on BOTH sides (the matcher's round-29a
// convention), so "t-28123-z-hd" pins the same t/28123 boundary the glued
// "t-28123z-hd" spelling does. Group 3 captures the suffix together with any
// leading separators, so its length distinguishes the separated ("-z") from
// the glued ("z") spelling.
var tDisplayRemasterRegex = regexp.MustCompile(`^(.*?)[-_.\s](\d+)([-_.\s]*[ez])?[-_.\s]*(?:hd|ai|h)$`)

// ContentIDCandidatesWithMarker is ContentIDCandidates for marker-bearing
// inputs: the trailing H/HD/AI marker is split off, base candidates are built
// from the core id, and the folded marker (hd -> h) is re-appended to every
// candidate after zero-padding and DMM prefixing.
func ContentIDCandidatesWithMarker(id string) []string {
	raw := strings.ToLower(strings.TrimSpace(id))
	if parts := remasterMarkerTailRgx.FindStringSubmatch(raw); parts != nil && underscoreContentIDRegex.FindString(parts[1]) == parts[1] {
		return []string{raw}
	}
	// Normalize display separators first: advertised spellings (RCT-156-HD,
	// DV-818-AI, RCT-156 HD) place a separator between number and marker. The
	// compacted shape collapses separator-pinned boundaries (T-28123-HD and
	// T28-123-HD both compact to t28123hd), so when the input carries
	// separators keep them in the split source and let the display pinning win.
	// Surrounding whitespace does not make a literal raw CID a display ID.
	// Internal Unicode whitespace is a display separator; collapse runs for
	// both compaction and the separator-pinned series/number grammar.
	trimmedLower := strings.Join(strings.Fields(raw), " ")
	hasSeparator := strings.ContainsAny(trimmedLower, "-_. ")
	compacted := strings.NewReplacer("-", "", "_", "", ".", "", " ", "").Replace(trimmedLower)
	m := remasterMarkerTailRgx.FindStringSubmatch(compacted)
	if m == nil {
		return ContentIDCandidates(id)
	}
	marker := strings.ToLower(m[3])
	suffix := strings.ToLower(m[2])
	// Only display spellings fold HD to H; separator evidence in the original
	// input forces display semantics even when the compacted shape looks like
	// a zero-padded content id (RCT-00156-HD vs raw rct00156hd).
	if marker == "hd" && (hasSeparator || (!looksLikeContentID(strings.ToLower(compacted)) && !wideNumericCIDRegex.MatchString(strings.ToLower(compacted)))) {
		marker = "h"
	}
	baseInput := m[1]
	var base []string
	if hasSeparator {
		// A display spelling like T-28123-HD pins its own series boundary
		// ("t"/28123) that compaction erases; re-derive it from the separated
		// tail and expand directly so the T-series prefixes (55t28123h, ...)
		// are generated instead of the t28-series set.
		if ts := tDisplayRemasterRegex.FindStringSubmatch(trimmedLower); ts != nil {
			// A separator pins a real series, never an empty or malformed
			// prefix that could manufacture numeric-only candidates.
			if !isAlpha(ts[1]) && ts[1] != t28Series {
				return nil
			}
			base = expandCandidates(m[1], ts[1], ts[2], true)
			// A separated E/Z suffix (T-28123-Z-HD) is the one spelling the
			// pinned grammar above used to miss, so the compact t28 reading of
			// the same compacted shape (t28123zh -> 9t2800123zh) was the only
			// candidate set the query produced. When the compacted base
			// re-parses as a t28 series the display did not pin, keep that
			// probe set alongside the pinned candidates — dump rows reached
			// through the compact reading still resolve, while the pinned
			// T-series boundary now leads the list.
			if len(ts[3]) > 1 && ts[1] != t28Series && t28RemasterBaseRegex.MatchString(m[1]) {
				base = appendUniqueCandidates(base, contentIDCandidates(m[1], true))
			}
		}
	}
	if base == nil {
		base = contentIDCandidates(baseInput, true)
	}
	out := make([]string, 0, len(base)+1)
	// Keep literal raw identity even if numeric expansion overflows int.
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

// looksLikeContentID reports whether a normalized input already looks like a
// content_id rather than a display dvd_id: the PPV letter_digits underscore
// form (h_086mesu00103), or a leading numeric DMM prefix (118ipx00535,
// 436abf00030). The check is deliberately prefix-based: a zero-padded number
// alone (abf00030, from the display id ABF-00030) must NOT qualify, or display
// ids with padded numbers would reorder ahead of their canonical prefixed
// variants.
func looksLikeContentID(direct string) bool {
	return underscoreContentIDRegex.MatchString(direct) ||
		(direct != "" && direct[0] >= '0' && direct[0] <= '9')
}

// SplitSeriesAndNumber splits a dvd_id like "START-575" into ("START", "575")
func SplitSeriesAndNumber(id string) (string, string) {
	// Try standard format: SERIES-NUMBER
	if parts := strings.SplitN(id, "-", 2); len(parts) == 2 {
		if isAlpha(parts[0]) && isDigit(parts[1]) {
			return parts[0], parts[1]
		}
	}

	// Try already-normalized format: series575 (from normalizeID)
	lowered := strings.ToLower(id)
	if m := contentIDFullRegex.FindStringSubmatch(lowered); m != nil && (m[4] == "" || isAlpha(m[4])) {
		return m[2], m[3]
	}

	return "", ""
}

func isAlpha(s string) bool {
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') {
			return false
		}
	}
	return len(s) > 0
}

func isDigit(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return len(s) > 0
}
