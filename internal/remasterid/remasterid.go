package remasterid

import (
	"regexp"
	"strings"
	"unicode"
)

const (
	// T28Series is the T28 studio series code that requires disambiguation from the T series.
	T28Series = "t28"

	// MaxCatalogPrefixDigits bounds leading DMM catalog/channel digit runs on compact CIDs.
	MaxCatalogPrefixDigits = 4
)

var (
	rawCIDShapeRegex      = regexp.MustCompile(`^(?:\d+(?:t28|[a-z]+)\d+[a-z]{0,3}|(?:t28(?:0\d{4}|\d{3})|[a-z]+0\d{4})[a-z]{0,3})$`)
	underscoreCIDRegex    = regexp.MustCompile(`^[hn]_\d+(?:t28|[a-z]+)\d+[a-z]{0,3}$`)
	remasterTailRegex     = regexp.MustCompile(`^(\d*)((?:t28|[a-z]+))(\d+)([ez]?)(hd|ai|h)$`)
	anchoredMarkerCIDReg  = regexp.MustCompile(`^(\d*)((?:t28|[a-z]+))(\d+)([a-z]{1,3})$`)
	seriesSegmentRegex    = regexp.MustCompile(`^\d*(?:t28|[a-z]+)$`)
	seriesPinnedTailRegex = regexp.MustCompile(`^(\d+)([ez]?)(hd|ai|h)$`)
	nonAlnumRegex         = regexp.MustCompile(`[^a-z0-9]+`)
	underscorePrefixRegex = regexp.MustCompile(`^[hn]_`)
)

// Tail represents the parsed identity components of a remaster ID.
type Tail struct {
	Series string
	Number string
	Suffix string
	Marker string
}

// FoldedMarker returns the lowercase folded marker class ("h" or "ai").
func (t Tail) FoldedMarker() string {
	return FoldMarker(t.Marker)
}

// DisplayMarker returns the uppercase canonical display marker ("H" or "AI").
func (t Tail) DisplayMarker() string {
	if strings.EqualFold(t.Marker, "ai") {
		return "AI"
	}
	return "H"
}

// TrimmedNumber returns Number with leading zeros removed, preserving "0".
func (t Tail) TrimmedNumber() string {
	return TrimNumberZeros(t.Number)
}

// CanonicalDisplayID renders the tail in canonical uppercase form (e.g. RCT-156H, DV-818AI).
func (t Tail) CanonicalDisplayID() string {
	return FormatCanonicalDisplayID(t.Series, t.Number, t.Suffix, t.Marker)
}

// IdentityKey returns a NUL-delimited normalized key suitable for equality checks.
func (t Tail) IdentityKey() string {
	return t.Series + "\x00" + t.TrimmedNumber() + "\x00" + t.Suffix + "\x00" + t.FoldedMarker()
}

// FormatCanonicalDisplayID renders series, number, optional E/Z suffix, and marker canonically.
func FormatCanonicalDisplayID(series, number, suffix, marker string) string {
	display := "H"
	if strings.EqualFold(marker, "ai") {
		display = "AI"
	}
	return strings.ToUpper(series) + "-" + number + strings.ToUpper(suffix) + display
}

// T28TailDecodesTSeries reports whether a prefix-free compact t28 digit tail
// decodes as the T series (3-digit -> T-28NNN, 4-digit -> T-28NNNN) rather than T28.
func T28TailDecodesTSeries(tail string) bool {
	return len(tail) == 3 || len(tail) == 4
}

// IsProvenT28Prefix reports whether a catalog/channel prefix on a t28 CID
// has an established T28 series boundary.
func IsProvenT28Prefix(prefix string) bool {
	switch prefix {
	case "9", "1", "h_003":
		return true
	default:
		return false
	}
}

// TrimNumberZeros strips leading zeros from a numeric release string, returning "0" if all zeros.
func TrimNumberZeros(number string) string {
	trimmed := strings.TrimLeft(number, "0")
	if trimmed == "" {
		return "0"
	}
	return trimmed
}

// FoldMarker folds HD marker spellings into H while preserving case.
func FoldMarker(marker string) string {
	switch marker {
	case "hd":
		return "h"
	case "HD":
		return "H"
	default:
		return marker
	}
}

func isSeparatorRune(r rune) bool {
	return r == '-' || r == '_' || r == '.' || unicode.IsSpace(r)
}

// HasSeparator reports whether s contains a display ID separator character.
func HasSeparator(s string) bool {
	return strings.IndexFunc(s, isSeparatorRune) >= 0
}

// CompactSeparators lowercases s and removes display separators while retaining other runes.
func CompactSeparators(id string) string {
	s := strings.ToLower(strings.TrimSpace(id))
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if !isSeparatorRune(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// CompactAlnum lowercases s and removes all non-alphanumeric characters.
func CompactAlnum(id string) string {
	return nonAlnumRegex.ReplaceAllString(strings.ToLower(strings.TrimSpace(id)), "")
}

// IsUnderscoreCID reports whether a lowercased ID has a raw h_/n_ channel-prefixed CID shape.
func IsUnderscoreCID(lower string) bool {
	return underscoreCIDRegex.MatchString(lower)
}

// IsCompactOrChannelCID reports whether a lowercased marker-bearing ID is either
// a separator-free compact CID or an h_/n_ channel-prefixed CID.
func IsCompactOrChannelCID(lower string) bool {
	return underscoreCIDRegex.MatchString(lower) || anchoredMarkerCIDReg.MatchString(lower)
}

// StripChannelPrefix removes a leading h_/n_ channel prefix when lower is an underscore CID.
func StripChannelPrefix(lower string) string {
	if underscoreCIDRegex.MatchString(lower) {
		return lower[2:]
	}
	return lower
}

// IsRawCIDShape reports whether id spells a raw DMM content ID rather than a display ID.
func IsRawCIDShape(id string) bool {
	lower := strings.ToLower(strings.TrimSpace(id))
	if underscoreCIDRegex.MatchString(lower) {
		return true
	}
	if HasSeparator(lower) {
		return false
	}
	return rawCIDShapeRegex.MatchString(lower)
}

// StripRentalSuffix lowercases id and strips a trailing DMM rental 'r' suffix
// when preceded by a digit or when the remainder is a valid marker-bearing CID.
func StripRentalSuffix(id string) string {
	s := strings.ToLower(strings.TrimSpace(id))
	if len(s) < 2 || !strings.HasSuffix(s, "r") {
		return s
	}
	base := s[:len(s)-1]
	if last := base[len(base)-1]; last >= '0' && last <= '9' {
		return base
	}
	core := StripChannelPrefix(base)
	if remasterTailRegex.MatchString(core) {
		return base
	}
	return s
}

// StripRentalSuffixPreserveCase removes a trailing DMM rental 'r'/'R' suffix
// using StripRentalSuffix while preserving original letter casing.
func StripRentalSuffixPreserveCase(id string) string {
	raw := strings.TrimSpace(id)
	if StripRentalSuffix(raw) != strings.ToLower(raw) {
		return raw[:len(raw)-1]
	}
	return raw
}

// SplitSeparatorSeriesTail splits a separator-bearing lowercased ID into its
// first series segment and the joined remainder.
func SplitSeparatorSeriesTail(lower string) (series, rest string, ok bool) {
	if !HasSeparator(lower) {
		return "", "", false
	}
	parts := strings.FieldsFunc(lower, isSeparatorRune)
	if len(parts) < 2 || !seriesSegmentRegex.MatchString(parts[0]) {
		return "", "", false
	}
	return parts[0], strings.Join(parts[1:], ""), true
}

// Stem lowercases id, strips any rental suffix, and removes an h_/n_ channel prefix
// while keeping display separators intact.
func Stem(id string) string {
	return StripChannelPrefix(StripRentalSuffix(id))
}

// ParseTail parses a remaster display ID or content ID into its Tail components.
func ParseTail(id string) (Tail, bool) {
	stem := Stem(id)
	if seg, rest, ok := SplitSeparatorSeriesTail(stem); ok {
		if m := seriesPinnedTailRegex.FindStringSubmatch(rest); m != nil {
			return Tail{Series: seg, Number: m[1], Suffix: m[2], Marker: m[3]}, true
		}
	}
	compact := CompactSeparators(stem)
	m := remasterTailRegex.FindStringSubmatch(compact)
	if m == nil {
		return Tail{}, false
	}
	series, number := m[2], m[3]
	if !HasSeparator(stem) && m[1] == "" && series == T28Series && T28TailDecodesTSeries(number) {
		series, number = "t", "28"+number
	}
	return Tail{Series: series, Number: number, Suffix: m[4], Marker: m[5]}, true
}

// CanonicalDisplayID renders id in canonical remaster display form when parseable,
// otherwise returns strings.ToUpper(id).
func CanonicalDisplayID(id string) string {
	t, ok := ParseTail(id)
	if !ok {
		return strings.ToUpper(id)
	}
	return t.CanonicalDisplayID()
}

// AnchoredSeriesMatches reports whether an anchored CID split matches wantSeries,
// resolving the T vs T28 disambiguation.
func AnchoredSeriesMatches(prefix, cidSeries, number, wantSeries string) bool {
	switch wantSeries {
	case "t":
		return cidSeries == "t" || (prefix == "" && cidSeries == T28Series && T28TailDecodesTSeries(number))
	case T28Series:
		return cidSeries == T28Series && (prefix != "" || !T28TailDecodesTSeries(number))
	default:
		return cidSeries == wantSeries
	}
}

// AnchoredCIDSeriesMatches parses rawCID and checks whether its marker-bearing
// anchored series matches wantSeries.
func AnchoredCIDSeriesMatches(rawCID, wantSeries string) bool {
	norm := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(rawCID), "-", ""))
	norm = underscorePrefixRegex.ReplaceAllString(norm, "")
	m := anchoredMarkerCIDReg.FindStringSubmatch(norm)
	if m == nil {
		return false
	}
	return AnchoredSeriesMatches(m[1], m[2], m[3], wantSeries)
}

// UnprovenT28CIDNumber identifies prefixed T/T28 CIDs whose prefix is not in the
// proven T28 prefix set, returning the trailing digit run and true when ambiguous.
func UnprovenT28CIDNumber(cid string) (string, bool) {
	lower := StripRentalSuffix(cid)
	m := remasterTailRegex.FindStringSubmatch(underscorePrefixRegex.ReplaceAllString(lower, ""))
	if m == nil || m[2] != T28Series || m[1] == "" {
		return "", false
	}
	prefix := m[1]
	if strings.HasPrefix(lower, "h_") || strings.HasPrefix(lower, "n_") {
		prefix = lower[:2] + prefix
	}
	if IsProvenT28Prefix(prefix) {
		return "", false
	}
	return m[3], true
}

// ParseAnchoredMarkerCID parses a prefix-cleaned content ID into its folded marker
// ("h" or "ai") and optional E/Z catalog suffix.
func ParseAnchoredMarkerCID(clean string) (folded, suffix string, ok bool) {
	m := anchoredMarkerCIDReg.FindStringSubmatch(clean)
	if m == nil {
		return "", "", false
	}
	tail := m[4]
	switch {
	case strings.HasSuffix(tail, "ai"):
		suffix, folded = strings.TrimSuffix(tail, "ai"), "ai"
	case strings.HasSuffix(tail, "hd"):
		suffix, folded = strings.TrimSuffix(tail, "hd"), "h"
	case strings.HasSuffix(tail, "h"):
		suffix, folded = strings.TrimSuffix(tail, "h"), "h"
	default:
		return "", "", false
	}
	if suffix != "" && suffix != "e" && suffix != "z" {
		return "", "", false
	}
	return folded, suffix, true
}

// NormalizeCIDPadding canonicalizes a content ID by stripping leading zeros from
// its number while preserving channel prefix, catalog digits, series, and suffix.
func NormalizeCIDPadding(cid string) string {
	s := strings.ToLower(strings.TrimSpace(cid))
	prefix := ""
	core := s
	if underscoreCIDRegex.MatchString(s) {
		rest := s[2:]
		i := 0
		for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
			i++
		}
		prefix, core = s[:2+i], rest[i:]
	}
	m := anchoredMarkerCIDReg.FindStringSubmatch(core)
	if m == nil {
		return s
	}
	return prefix + m[1] + m[2] + TrimNumberZeros(m[3]) + m[4]
}

// RawCIDEqual reports whether two raw remaster CIDs identify the same release
// verbatim or after padding normalization (rejecting padding collapse on unproven T28 CIDs).
func RawCIDEqual(a, b string) bool {
	na := StripRentalSuffix(a)
	nb := StripRentalSuffix(b)
	if na == nb {
		return true
	}
	if _, unresolved := UnprovenT28CIDNumber(na); unresolved {
		return false
	}
	if _, unresolved := UnprovenT28CIDNumber(nb); unresolved {
		return false
	}
	return NormalizeCIDPadding(na) == NormalizeCIDPadding(nb)
}

// DisplayIDsMatch compares two display spellings by parsed remaster identity tuple,
// falling back to folded compact comparison when either side is unparseable.
func DisplayIDsMatch(a, b string) bool {
	at, aOK := ParseTail(a)
	bt, bOK := ParseTail(b)
	if aOK && bOK {
		return at.Series == bt.Series &&
			at.TrimmedNumber() == bt.TrimmedNumber() &&
			at.Suffix == bt.Suffix &&
			at.FoldedMarker() == bt.FoldedMarker()
	}
	return FoldCompactDisplay(a) == FoldCompactDisplay(b)
}

// FoldCompactDisplay normalizes a display/stored DVD ID to a compact lowercase
// form with leading zeros stripped on prefix-free remaster tails and trailing
// "hd" folded to "h".
func FoldCompactDisplay(s string) string {
	n := CompactAlnum(s)
	if m := remasterTailRegex.FindStringSubmatch(n); m != nil && m[1] == "" {
		n = m[2] + strings.TrimLeft(m[3], "0") + m[4] + m[5]
	}
	if strings.HasSuffix(n, "hd") {
		return n[:len(n)-2] + "h"
	}
	return n
}

// RawDisplayMatchesCID reports whether a display ID agrees with a content ID's
// series, suffix, folded marker, and (for H/HD) padding-normalized release number.
func RawDisplayMatchesCID(cid, display string) bool {
	ct, cOK := ParseTail(cid)
	dt, dOK := ParseTail(display)
	if !cOK || !dOK {
		return false
	}
	if tail, unresolved := UnprovenT28CIDNumber(cid); unresolved {
		if m := remasterTailRegex.FindStringSubmatch(Stem(display)); m != nil && m[1] != "" {
			return false
		}
		if dt.Series == "t" {
			ct.Series, ct.Number = "t", "28"+tail
		}
	}
	if ct.Series != dt.Series || ct.Suffix != dt.Suffix || ct.FoldedMarker() != dt.FoldedMarker() {
		return false
	}
	if ct.FoldedMarker() == "ai" {
		return true
	}
	return ct.TrimmedNumber() == dt.TrimmedNumber()
}

// StripCompactCatalogPrefix removes leading 1..MaxCatalogPrefixDigits catalog
// prefix digits from a compact split; longer digit runs remain attached to series.
func StripCompactCatalogPrefix(digits, series string) string {
	if len(digits) > 0 && len(digits) <= MaxCatalogPrefixDigits {
		return series
	}
	return digits + series
}

// SplitMarkerTailUpper splits an uppercase alphanumeric ID into its base, optional
// E/Z catalog suffix, and leading remaster marker (H, HD, or AI), collapsing repeated
// trailing markers (e.g. IPX535ZHHD -> IPX535, Z, H, true).
func SplitMarkerTailUpper(normalized string) (base, catalogSuffix, marker string, ok bool) {
	runStart := len(normalized)
	for runStart > 0 && normalized[runStart-1] >= 'A' && normalized[runStart-1] <= 'Z' {
		runStart--
	}
	if runStart == len(normalized) || runStart == 0 {
		return "", "", "", false
	}
	rest := normalized[runStart:]
	if rest[0] == 'E' || rest[0] == 'Z' {
		catalogSuffix = rest[:1]
		rest = rest[1:]
	}
	marker, rest, ok = takeMarkerUpper(rest)
	if !ok {
		return "", "", "", false
	}
	for rest != "" {
		if _, rest, ok = takeMarkerUpper(rest); !ok {
			return "", "", "", false
		}
	}
	return normalized[:runStart], catalogSuffix, marker, true
}

func takeMarkerUpper(rest string) (marker, remaining string, ok bool) {
	switch {
	case strings.HasPrefix(rest, "HD"):
		return "HD", rest[2:], true
	case strings.HasPrefix(rest, "AI"):
		return "AI", rest[2:], true
	case strings.HasPrefix(rest, "H"):
		return "H", rest[1:], true
	default:
		return "", rest, false
	}
}
