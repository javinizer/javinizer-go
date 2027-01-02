package scraperutil

import (
	"regexp"
	"strings"
)

var (
	dmmChannelPrefixRe = regexp.MustCompile(`^[hn]_\d+`)
	separatedIDRe      = regexp.MustCompile(`^(\d*)([a-z]+\d*)[-_ ]+(\d+)[-_ ]?([a-z]{0,3})$`)
	compactIDRe        = regexp.MustCompile(`^(\d*)([a-z]+)(\d+)([a-z]{0,3})$`)
	fc2PPVRe           = regexp.MustCompile(`^(?:fc2[-_ ]*)?ppv[-_ ]*(\d{5,10})$`)
)

const dmmNumberWidth = 5

// MovieIDMatch grades how two movie IDs relate, from a conflict up to an exact match; a higher grade is a closer match.
type MovieIDMatch int

const (
	// MovieIDConflict means the IDs name different titles.
	MovieIDConflict MovieIDMatch = iota
	// MovieIDSuffixDiffers means the same series and number with different trailing letters.
	MovieIDSuffixDiffers
	// MovieIDUnknown means the IDs cannot be judged against each other: one is empty, or neither is a label-number ID and they differ.
	MovieIDUnknown
	// MovieIDPrefixMissing means the same title with the label prefix on one side only (LUXU-1500 and 259LUXU-1500, ABF-342 and 118abf00342).
	MovieIDPrefixMissing
	// MovieIDExact means the same title, written alike once case, separators, zero padding and the HD/H spelling are ignored.
	MovieIDExact
)

type movieID struct {
	prefix string
	series string
	number string
	suffix string
	run    string
}

func parseMovieID(id string) (movieID, bool) {
	id = strings.ToLower(strings.TrimSpace(id))
	// FC2-PPV-1234567, PPV-1234567 and FC2-1234567 name the same FC2 article.
	if m := fc2PPVRe.FindStringSubmatch(id); m != nil {
		return movieID{series: "fc2", number: trimNumber(m[1])}, true
	}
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

func unlabeledKey(id string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(id) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// MatchMovieID grades whether two movie IDs name the same title.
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

// MovieIDPicker picks, among search results, the one that best matches a requested ID: the highest grade wins, so an exact match beats one that lacks the label prefix.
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

// Offer considers a result with value (such as its URL), named by any of ids (a result may carry its ID in its text and its link).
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

// Pick returns the best result's value; ok is false when no result names the requested title or two different titles tie.
func (p *MovieIDPicker) Pick() (value string, ok bool) {
	if p.value == "" || p.ambiguous {
		return "", false
	}
	return p.value, true
}
