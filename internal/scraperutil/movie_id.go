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
	// to three letters (IPX-535HD, START-276-V, IPX-535ZHD).
	separatedIDRe = regexp.MustCompile(`^(\d*)([a-z]+\d*)[-_ ]+(\d+)[-_ ]?([a-z]{0,3})$`)
	// compactIDRe splits an ID written without a separator, as DMM content
	// IDs are (118abf00342, 55t2800623): numeric prefix, series letters, the
	// digit run and a suffix of up to three letters.
	compactIDRe = regexp.MustCompile(`^(\d*)([a-z]+)(\d+)([a-z]{0,3})$`)
)

// dmmNumberWidth is the zero-padded width of the number in a DMM content ID;
// digits in front of it belong to the series (55t2800623 is T28-623).
const dmmNumberWidth = 5

// MovieIDMatch grades how two movie IDs relate, from a conflict up to an
// exact match; a higher grade is a closer match.
type MovieIDMatch int

const (
	// MovieIDConflict means the IDs name different titles.
	MovieIDConflict MovieIDMatch = iota
	// MovieIDSuffixDiffers means the same series and number with different
	// trailing letters. They may be another release (IPX-535, IPX-535Z) or
	// the same title under a DMM distribution tail (RD-245, 149rd245r), so
	// such a result is neither picked nor rejected.
	MovieIDSuffixDiffers
	// MovieIDUnknown means the IDs cannot be judged against each other: one
	// is empty, or neither is a label-number ID and they differ.
	MovieIDUnknown
	// MovieIDPrefixMissing means the same title with the label prefix on one
	// side only (LUXU-1500 and 259LUXU-1500, ABF-342 and 118abf00342).
	MovieIDPrefixMissing
	// MovieIDExact means the same title, written alike once case,
	// separators, zero padding and the HD/H spelling are ignored.
	MovieIDExact
)

// movieID is a label-number ID split into comparable parts.
type movieID struct {
	prefix string // numeric or DMM channel label prefix, "" when absent
	series string // series letters, with any series digits (t28)
	number string // catalog number without zero padding
	suffix string // trailing letters (h, ai, v, z), HD folded to H
	// run is the series letters and full digit run of a compact ID
	// (t28123), whose split between series digits and number is a guess.
	run string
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
		parsed.run = m[2] + m[3]
		if extra := len(number) - dmmNumberWidth; extra > 0 {
			parsed.series += number[:extra]
			number = number[extra:]
		}
	} else {
		return movieID{}, false
	}
	parsed.number = trimNumber(number)
	// The matcher folds an HD remaster marker to H; sites write either.
	if strings.HasSuffix(parsed.suffix, "hd") {
		parsed.suffix = strings.TrimSuffix(parsed.suffix, "d")
	}
	return parsed, true
}

func trimNumber(number string) string {
	if number = strings.TrimLeft(number, "0"); number == "" {
		return "0"
	}
	return number
}

// readings lists the ways a can be read when compared with b: as parsed,
// and, for a compact ID whose digit run starts with b's series digits, with
// those digits as series (9t28123 is T28-123 as well as T-28123).
func (a movieID) readings(b movieID) []movieID {
	out := []movieID{a}
	if a.run != "" && b.series != strings.TrimRight(b.series, "0123456789") &&
		len(a.run) > len(b.series) && strings.HasPrefix(a.run, b.series) {
		alt := a
		alt.series, alt.number = b.series, trimNumber(a.run[len(b.series):])
		out = append(out, alt)
	}
	return out
}

// match grades two parsed IDs: series and number must agree, and a label
// prefix must agree when both sides carry one; then the suffix decides
// between the same title and a possibly different release.
func (a movieID) match(b movieID) MovieIDMatch {
	prefixMissing := a.prefix != b.prefix
	if a.series != b.series || a.number != b.number || prefixMissing && a.prefix != "" && b.prefix != "" {
		return MovieIDConflict
	}
	switch {
	case a.suffix != b.suffix:
		return MovieIDSuffixDiffers
	case prefixMissing:
		return MovieIDPrefixMissing
	}
	return MovieIDExact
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

// MatchMovieID grades whether two movie IDs name the same title. Case,
// separators and zero padding are ignored, as is a label prefix present on
// only one side, so a display ID matches the DMM content ID. Series digits
// stay part of the series (T28-1 matches 55t2800001, not T-281). Unlike a
// substring test it never pairs BF-342 with ABF-342, LUXU-593 with
// LUXU-1593, or two different explicit prefixes (259LUXU-1500,
// 300LUXU-1500), and a differing suffix is never the same title. A label-number
// ID conflicts with any other non-empty ID (a search for "82" or
// FC2-PPV-123 answered by ABC-823); two IDs of other shapes match only when
// equal and are otherwise unknown, so unusual formats are never rejected
// against each other.
func MatchMovieID(a, b string) MovieIDMatch {
	pa, okA := parseMovieID(a)
	pb, okB := parseMovieID(b)
	switch {
	case okA && okB:
		best := MovieIDConflict
		for _, ra := range pa.readings(pb) {
			for _, rb := range pb.readings(pa) {
				best = max(best, ra.match(rb))
			}
		}
		return best
	case okA:
		return unknownUnlessPresent(b)
	case okB:
		return unknownUnlessPresent(a)
	}
	if ka := unlabeledKey(a); ka != "" && ka == unlabeledKey(b) {
		return MovieIDExact
	}
	return MovieIDUnknown
}

// unknownUnlessPresent grades a label-number ID against an ID of another
// shape: a conflict unless that ID is empty.
func unknownUnlessPresent(id string) MovieIDMatch {
	if unlabeledKey(id) == "" {
		return MovieIDUnknown
	}
	return MovieIDConflict
}

// SameMovieID reports whether two movie IDs name the same title.
func SameMovieID(a, b string) bool {
	return MatchMovieID(a, b) >= MovieIDPrefixMissing
}

// MovieIDsConflict reports whether a and b clearly name different titles.
func MovieIDsConflict(a, b string) bool {
	return MatchMovieID(a, b) == MovieIDConflict
}

// MovieIDPicker picks, among search results, the one that best matches a
// requested ID: the highest grade wins, so an exact match beats one that
// lacks the label prefix. Results below MovieIDPrefixMissing are never
// picked, and two different titles tied at the best grade leave the pick
// ambiguous rather than decided by result order.
type MovieIDPicker struct {
	want      string
	grade     MovieIDMatch
	id, value string
	ambiguous bool
}

// NewMovieIDPicker returns a picker for the requested ID.
func NewMovieIDPicker(want string) *MovieIDPicker {
	return &MovieIDPicker{want: want, grade: MovieIDPrefixMissing - 1}
}

// Offer considers a result with value (such as its URL), named by any of ids
// (a result may carry its ID in its text and its link).
func (p *MovieIDPicker) Offer(value string, ids ...string) {
	for _, id := range ids {
		grade := MatchMovieID(id, p.want)
		switch {
		case grade < MovieIDPrefixMissing || grade < p.grade:
			continue
		case grade > p.grade:
			p.grade, p.id, p.value, p.ambiguous = grade, id, value, false
		case value != p.value && !SameMovieID(id, p.id):
			p.ambiguous = true
		}
	}
}

// Pick returns the best result's value; ok is false when no result names
// the requested title or two different titles tie.
func (p *MovieIDPicker) Pick() (value string, ok bool) {
	if p.value == "" || p.ambiguous {
		return "", false
	}
	return p.value, true
}
