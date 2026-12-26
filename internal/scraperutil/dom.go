package scraperutil

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/javinizer/javinizer-go/internal/imageutil"
	"github.com/javinizer/javinizer-go/internal/models"
)

var (
	performerProfileRe = regexp.MustCompile(`(?s)\s*[0-9０-９]{2}\s*歳.*$`)
	stripTagsRe        = regexp.MustCompile(`(?s)<[^>]*>`)
	idHyphenRe         = regexp.MustCompile(`(?i)\b([A-Za-z0-9]*[A-Za-z][A-Za-z0-9]*-\d+[A-Za-z]*)\b`)
	idCompactRe        = regexp.MustCompile(`(?i)\b([A-Za-z]+\d+[A-Za-z]*)\b`)
	clockRuntimeRe     = regexp.MustCompile(`(\d{1,2}):(\d{2})(?::(\d{2}))?`)
)

// AttrSelector pairs a CSS selector with an HTML attribute name (empty reads element text).
type AttrSelector struct {
	Selector string
	Attr     string
}

// FirstValue returns the first non-empty cleaned text or attribute value matching specs.
func FirstValue(doc *goquery.Document, specs ...AttrSelector) string {
	for _, spec := range specs {
		node := doc.Find(spec.Selector).First()
		if node.Length() == 0 {
			continue
		}
		var raw string
		if spec.Attr == "" {
			raw = node.Text()
		} else {
			raw = node.AttrOr(spec.Attr, "")
		}
		if v := CleanString(raw); v != "" {
			return v
		}
	}
	return ""
}

// FirstText returns the first non-empty cleaned element text matching any selector.
func FirstText(doc *goquery.Document, selectors ...string) string {
	for _, sel := range selectors {
		if v := CleanString(doc.Find(sel).First().Text()); v != "" {
			return v
		}
	}
	return ""
}

// EnsureTitle populates empty Title and OriginalTitle from ID.
func EnsureTitle(r *models.ScraperResult) {
	if r.Title == "" {
		r.Title, r.OriginalTitle = r.ID, r.ID
	}
}

// FirstAttrResolvedURL resolves the first non-empty attribute URL across selectors and attrs.
func FirstAttrResolvedURL(doc *goquery.Document, baseURL string, selectors []string, attrs ...string) string {
	for _, selector := range selectors {
		if node := doc.Find(selector).First(); node.Length() > 0 {
			if val := FirstAttr(node, attrs...); val != "" {
				return ResolveURL(baseURL, val)
			}
		}
	}
	return ""
}

// FirstResolvedURL resolves the first non-empty URL matched by specs against baseURL.
func FirstResolvedURL(doc *goquery.Document, baseURL string, specs ...AttrSelector) string {
	if raw := FirstValue(doc, specs...); raw != "" {
		return ResolveURL(baseURL, raw)
	}
	return ""
}

// FirstAttr returns the first non-empty trimmed attribute value from attrs on sel.
func FirstAttr(sel *goquery.Selection, attrs ...string) string {
	for _, attr := range attrs {
		if v := strings.TrimSpace(sel.AttrOr(attr, "")); v != "" {
			return v
		}
	}
	return ""
}

// CollectTexts returns deduplicated non-empty cleaned texts matching selector within scope.
func CollectTexts(scope *goquery.Selection, selector string) []string {
	if scope == nil {
		return nil
	}
	seen := make(map[string]bool)
	out := make([]string, 0)
	scope.Find(selector).Each(func(_ int, sel *goquery.Selection) {
		v := CleanString(sel.Text())
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		out = append(out, v)
	})
	return out
}

// CollectResolvedURLs collects deduplicated resolved attribute URLs matching selector within scope.
func CollectResolvedURLs(scope *goquery.Selection, baseURL, selector, attr string, filter func(raw, resolved string) bool) []string {
	seen := make(map[string]bool)
	out := make([]string, 0)
	scope.Find(selector).Each(func(_ int, sel *goquery.Selection) {
		raw := CleanString(sel.AttrOr(attr, ""))
		if raw == "" {
			return
		}
		resolved := ResolveURL(baseURL, raw)
		if resolved == "" || seen[resolved] {
			return
		}
		if filter != nil && !filter(raw, resolved) {
			return
		}
		seen[resolved] = true
		out = append(out, resolved)
	})
	return out
}

// CollectRegexGroups collects deduplicated non-empty first capture group matches transformed by fn (defaults to CleanString).
func CollectRegexGroups(re *regexp.Regexp, input string, fn func(string) string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0)
	for _, m := range re.FindAllStringSubmatch(input, -1) {
		if len(m) <= 1 {
			continue
		}
		val := m[1]
		if fn != nil {
			val = fn(val)
		} else {
			val = CleanString(val)
		}
		if val == "" || seen[val] {
			continue
		}
		seen[val] = true
		out = append(out, val)
	}
	return out
}

// FirstRegexGroup returns the first capture group from the first matching pattern.
func FirstRegexGroup(input string, patterns ...*regexp.Regexp) string {
	for _, re := range patterns {
		if m := re.FindStringSubmatch(input); len(m) > 1 {
			return m[1]
		}
	}
	return ""
}

// FirstRegexMatch returns capture group 1 when present, or the full match, from the first matching pattern.
func FirstRegexMatch(input string, patterns ...*regexp.Regexp) string {
	for _, re := range patterns {
		if m := re.FindStringSubmatch(input); len(m) > 0 {
			if len(m) > 1 {
				return m[1]
			}
			return m[0]
		}
	}
	return ""
}

// DedupeStrings trims whitespace and returns unique non-empty strings preserving order.
func DedupeStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// DedupeCleanStrings cleans whitespace and returns unique non-empty strings preserving order.
func DedupeCleanStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, v := range values {
		v = CleanString(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// SplitDelimited splits raw using isDelim and returns cleaned non-empty tokens.
func SplitDelimited(raw string, isDelim func(rune) bool) []string {
	parts := strings.FieldsFunc(raw, isDelim)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = CleanString(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// LabelContainsAny reports whether a normalized label contains any of keys (case-insensitive).
func LabelContainsAny(label string, keys ...string) bool {
	norm := strings.ToLower(strings.TrimRight(CleanString(label), ":："))
	for _, key := range keys {
		if strings.Contains(norm, strings.ToLower(key)) {
			return true
		}
	}
	return false
}

// ContainsAny reports whether s contains any of needles.
func ContainsAny(s string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

// StripTags removes HTML tags from v.
func StripTags(v string) string {
	return stripTagsRe.ReplaceAllString(v, "")
}

// StripSiteSuffixes removes matching case-insensitive suffixes from a cleaned title string.
func StripSiteSuffixes(v string, suffixes ...string) string {
	v = CleanString(v)
	for _, suffix := range suffixes {
		if len(v) >= len(suffix) && strings.EqualFold(v[len(v)-len(suffix):], suffix) {
			v = strings.TrimSpace(v[:len(v)-len(suffix)])
		}
	}
	return CleanString(v)
}

// ExtractHyphenOrCompactID extracts an uppercase hyphenated or compact movie ID from text or a URL path.
func ExtractHyphenOrCompactID(v string) string {
	v = strings.TrimSpace(v)
	if u := ParseHTTPURL(v); u != nil {
		v = u.Path
	}
	if m := idHyphenRe.FindStringSubmatch(v); len(m) > 1 {
		return strings.ToUpper(m[1])
	}
	if m := idCompactRe.FindStringSubmatch(v); len(m) > 1 {
		return strings.ToUpper(m[1])
	}
	return ""
}

// StripPerformerProfile drops the age and occupation that amateur credits append to a name, as in "みら 22歳 アパレル関係".
func StripPerformerProfile(name string) string {
	return CleanString(performerProfileRe.ReplaceAllString(name, ""))
}

// ActressFromName builds an ActressInfo from a single display name, splitting non-Japanese names into FirstName and trailing LastName.
func ActressFromName(name string) models.ActressInfo {
	return ActressFromNameParts(name, true, false)
}

// ActressFromNameParts builds an ActressInfo with configurable western name splitting.
func ActressFromNameParts(name string, joinRest, lastFirst bool) models.ActressInfo {
	if HasJapanese(name) {
		return models.ActressInfo{JapaneseName: name}
	}
	parts := strings.Fields(name)
	if len(parts) == 0 {
		return models.ActressInfo{}
	}
	if len(parts) == 1 {
		return models.ActressInfo{FirstName: parts[0]}
	}
	if lastFirst {
		return models.ActressInfo{LastName: parts[0], FirstName: parts[1]}
	}
	if joinRest {
		return models.ActressInfo{FirstName: parts[0], LastName: strings.Join(parts[1:], " ")}
	}
	return models.ActressInfo{FirstName: parts[0], LastName: parts[1]}
}

// ParseClockMinutes extracts runtime minutes from an H:MM, H:MM:SS, or MM:SS clock string.
func ParseClockMinutes(raw string, twoPartIsMinSec, roundSeconds bool) (int, bool) {
	m := clockRuntimeRe.FindStringSubmatch(raw)
	if len(m) < 4 {
		return 0, false
	}
	a, _ := strconv.Atoi(m[1])
	b, _ := strconv.Atoi(m[2])
	if m[3] == "" && twoPartIsMinSec {
		if roundSeconds && b >= 30 {
			a++
		}
		return a, true
	}
	total := a*60 + b
	if roundSeconds && m[3] != "" {
		if sec, _ := strconv.Atoi(m[3]); sec >= 30 {
			total++
		}
	}
	return total, true
}

// AnyToFloat64 coerces common numeric and string JSON values to float64.
func AnyToFloat64(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case json.Number:
		if f, err := n.Float64(); err == nil {
			return f
		}
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(n), 64); err == nil {
			return f
		}
	}
	return 0
}

// AnyToInt coerces common numeric and string JSON values to int.
func AnyToInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case float32:
		return int(n)
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i)
		}
		if f, err := n.Float64(); err == nil {
			return int(f)
		}
	case string:
		if i, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
			return i
		}
	}
	return 0
}

// NormalizeDMMCoverURL normalizes and upgrades a DMM cover URL across CDN and resolution tiers.
func NormalizeDMMCoverURL(rawURL string) string {
	if rawURL == "" {
		return ""
	}
	u := imageutil.NormalizeDMMScreenshotURL(rawURL)
	u = imageutil.UpgradeCoverResolution(u)
	return imageutil.UpgradeDMMCoverCDN(u)
}

// ResolveOptimalPoster populates PosterURL and ShouldCropPoster on result from CoverURL.
func ResolveOptimalPoster(result *models.ScraperResult, client *http.Client) {
	if result.CoverURL == "" {
		return
	}
	posterURL, shouldCrop := imageutil.GetOptimalPosterURL(result.CoverURL, client)
	result.ShouldCropPoster = shouldCrop
	if shouldCrop || posterURL == "" {
		result.PosterURL = result.CoverURL
	} else {
		result.PosterURL = posterURL
	}
}
