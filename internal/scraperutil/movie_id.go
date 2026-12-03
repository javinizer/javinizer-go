package scraperutil

import (
	"regexp"
	"strings"
)

// labeledIDRe splits a normalized label-number ID: an optional numeric label
// prefix (the 259 of 259LUXU, the 118 of a DMM content ID 118abf342), the
// label letters, the number without zero padding, and a one-letter suffix.
var labeledIDRe = regexp.MustCompile(`^\d*([a-z]+)0*(\d+)([a-z]?)$`)

// movieIDKey returns the comparison key of id and whether id is a
// label-number ID (letters then digits, like ABF-342).
func movieIDKey(id string) (key string, labeled bool) {
	id = strings.ToLower(strings.TrimSpace(id))
	if m := labeledIDRe.FindStringSubmatch(NormalizeID(id)); m != nil {
		return m[1] + "-" + m[2] + m[3], true
	}
	// Other IDs (dated uncensored IDs, FC2 and the like) compare ignoring
	// case, spaces and hyphens, but keep underscores: studios share dated
	// numbers and tell them apart by separator (Caribbeancom 060317-439,
	// 1Pondo 060317_439).
	var b strings.Builder
	for _, r := range id {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' {
			b.WriteRune(r)
		}
	}
	return b.String(), false
}

// SameMovieID reports whether two movie IDs name the same title. Case,
// separators, zero padding and a numeric label prefix are ignored, so
// ABF-342, abf00342 and 118abf342 agree; unlike a substring test it never
// pairs BF-342 with ABF-342 or LUXU-593 with LUXU-1593.
func SameMovieID(a, b string) bool {
	ka, _ := movieIDKey(a)
	kb, _ := movieIDKey(b)
	return ka != "" && ka == kb
}

// MovieIDsConflict reports whether a and b are both label-number IDs that
// name different titles. IDs of other shapes never conflict, so callers can
// use it to reject clearly wrong results without judging unusual formats.
func MovieIDsConflict(a, b string) bool {
	ka, la := movieIDKey(a)
	kb, lb := movieIDKey(b)
	return la && lb && ka != kb
}
