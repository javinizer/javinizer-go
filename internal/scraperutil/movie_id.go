package scraperutil

import (
	"regexp"
	"strings"
)

var (
	// dmmChannelPrefixRe matches a DMM channel prefix such as h_237 or n_1442.
	dmmChannelPrefixRe = regexp.MustCompile(`^[hn]_\d+`)
	// separatedIDRe splits an ID written with a separator: an optional
	// numeric label prefix (the 259 of 259LUXU-1500), the series (letters,
	// possibly followed by digits as in T28), the number and a suffix of up
	// to two letters (IPX-535HD, START-276-V).
	separatedIDRe = regexp.MustCompile(`^(\d*)([a-z]+\d*)[-_ ]+(\d+)[-_ ]?([a-z]{0,2})$`)
	// compactIDRe splits an ID written without a separator, as DMM content
	// IDs are (118abf00342, 55t2800623): numeric prefix, series letters, the
	// digit run and a suffix of up to two letters.
	compactIDRe = regexp.MustCompile(`^(\d*)([a-z]+)(\d+)([a-z]{0,2})$`)
)

// dmmNumberWidth is the zero-padded width of the number in a DMM content ID;
// digits in front of it belong to the series (55t2800623 is T28-623).
const dmmNumberWidth = 5

// movieID is a label-number ID split into comparable parts.
type movieID struct {
	prefix string // numeric or DMM channel label prefix, "" when absent
	series string // series letters, with any series digits (t28)
	number string // catalog number without zero padding
	suffix string // trailing letters (hd, ai, v)
}

// parseMovieID splits a label-number ID; ok is false for other shapes
// (dated IDs, FC2 and the like).
func parseMovieID(id string) (movieID, bool) {
	id = strings.ToLower(strings.TrimSpace(id))
	var parsed movieID
	if p := dmmChannelPrefixRe.FindString(id); p != "" {
		parsed.prefix = strings.ReplaceAll(p, "_", "")
		id = id[len(p):]
	}
	var number string
	if m := separatedIDRe.FindStringSubmatch(id); m != nil {
		parsed.prefix += m[1]
		parsed.series, number, parsed.suffix = m[2], m[3], m[4]
	} else if m := compactIDRe.FindStringSubmatch(strings.ReplaceAll(id, "_", "")); m != nil {
		parsed.prefix += m[1]
		parsed.series, number, parsed.suffix = m[2], m[3], m[4]
		if extra := len(number) - dmmNumberWidth; extra > 0 {
			parsed.series += number[:extra]
			number = number[extra:]
		}
	} else {
		return movieID{}, false
	}
	parsed.number = strings.TrimLeft(number, "0")
	if parsed.number == "" {
		parsed.number = "0"
	}
	return parsed, true
}

// sameTitle reports whether two parsed IDs name the same title: same series,
// number and suffix, and the same label prefix or none on one side.
func (a movieID) sameTitle(b movieID) bool {
	return a.series == b.series && a.number == b.number && a.suffix == b.suffix &&
		(a.prefix == b.prefix || a.prefix == "" || b.prefix == "")
}

// unlabeledKey compares IDs that are not label-number IDs, ignoring case,
// spaces and hyphens but keeping underscores: studios share dated numbers and
// tell them apart by separator (Caribbeancom 060317-439, 1Pondo 060317_439).
func unlabeledKey(id string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(id) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// SameMovieID reports whether two movie IDs name the same title. Case,
// separators and zero padding are ignored, as is a label prefix present on
// only one side (LUXU-1500 and 259LUXU-1500, ABF-342 and 118abf00342), so a
// display ID matches the DMM content ID; series digits stay part of the
// series (T28-1 matches 55t2800001, not T-281). Unlike a substring test it
// never pairs BF-342 with ABF-342, LUXU-593 with LUXU-1593, or two different
// explicit prefixes (259LUXU-1500, 300LUXU-1500).
func SameMovieID(a, b string) bool {
	pa, okA := parseMovieID(a)
	pb, okB := parseMovieID(b)
	if okA && okB {
		return pa.sameTitle(pb)
	}
	if okA || okB {
		return false
	}
	ka := unlabeledKey(a)
	return ka != "" && ka == unlabeledKey(b)
}

// MovieIDsConflict reports whether a and b clearly name different titles:
// two label-number IDs for different titles, or a label-number ID against
// any other non-empty ID (a search for "82" or FC2-PPV-123 answered by
// ABC-823). Two IDs of other shapes never conflict, so callers can reject
// clearly wrong results without judging unusual formats against each other.
func MovieIDsConflict(a, b string) bool {
	pa, okA := parseMovieID(a)
	pb, okB := parseMovieID(b)
	switch {
	case okA && okB:
		return !pa.sameTitle(pb)
	case okA:
		return unlabeledKey(b) != ""
	case okB:
		return unlabeledKey(a) != ""
	}
	return false
}
