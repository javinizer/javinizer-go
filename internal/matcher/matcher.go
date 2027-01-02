package matcher

import (
	"path/filepath"
	"regexp"
	"strings"

	"github.com/javinizer/javinizer-go/internal/models"
)

type dirIDKey struct {
	dir string
	id  string
}

type demotion struct {
	idx int
	key dirIDKey
}

const matchedByBuiltin = "builtin"

const channelContentIDPattern = `(?:[hn]_\d+[a-z]+\d+(?:an\d{2}v\d{2}|[a-z]\d{2,5}|(?:re|jo)\d{2}|(?:re|so|r|sp|t)?[db]od[r]?|(?:sp|br|b)?tk\d?|[ez](?:hd|ai|h)|(?:hd|ai|sp|ra|re|sr|sra|br|dl|bc|za|zb|ec|ss|dmm|ur|ex)|[a-z])?|[hn]_\d{7,}[a-z]?|a_[a-z]{2,}\d{2,5}[a-z]?)`

const dmmEditionSuffixPattern = `(?:(?:re|so|r|sp|t)?[db]od[r]?|(?:sp|br|b)?tk\d?|-\d(?:dod|bod|tk)|-(?:ec|sptk|brtk|ss)|sra|sr|ss|dmm|dl|te|bd)`

const idTailBoundary = `(?:$|[^A-Za-z0-9]|[A-Za-z](?:$|[^A-Za-z0-9])|(?:hd|ai)(?:$|[^A-Za-z0-9]|(?:cd|disc|disk|pt|part|vol)\d{1,2}(?:$|[^A-Za-z0-9])))`

func suffixedOrPlainAlt(base, suffix string) string {
	const prefix = `(?:^|[^A-Za-z0-9])`
	return prefix + `((?:` + base + `)(?:` + suffix + `))(?:$|[^A-Za-z0-9])|` + prefix + `(` + base + `)` + idTailBoundary
}

const hyphenLabelPattern = `(?:[A-Za-z]{2}\d{2,3}[A-Za-z]{2,}|[A-Za-z]{2}\d[A-Za-z]{2,}|\d{1,4}[A-Za-z]+|[A-Za-z]\d[A-Za-z]+|[A-Za-z]\d{2}|[A-Za-z]+)`

const uncensoredStudioPattern = `(?:1pon(?:do)?|10mu(?:sume)?|carib(?:bean(?:com)?)?(?:pr)?|paco(?:pacomama)?|muramura)`

const releaseSiteTLDPattern = `(?:com|net|org|cc|tv|la|me|xyz|top|vip|info|club|pw|jp|tw|cn|io|co|pro|site|fun|biz|ws|to|gg|su|ru|live)`

var (
	embeddedResolution           = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])([a-z]{2,8})([48]k)-\d{3,5}(?:[ez]?(?:hd|ai|h)?|[ab])(?:$|[^a-z0-9])`)
	leadingDomainAtPrefixRegex   = regexp.MustCompile(`(?i)^(?:[^a-z0-9]*(?:[a-z0-9-]+\.)+` + releaseSiteTLDPattern + `@)+`)
	leadingAtPrefixRegex         = regexp.MustCompile(`^(?:[^a-zA-Z0-9]*[^\s/\\@]+@)+`)
	releaseSiteDomainPrefixRegex = regexp.MustCompile(`(?i)^(?:[^a-z0-9]*(?:[a-z]+\.)*[a-z0-9]+\.` + releaseSiteTLDPattern + `[^a-z0-9]+)+`)
	studioDomainDatedRegex       = regexp.MustCompile(`(?i)(^|[^a-z0-9])(` + uncensoredStudioPattern + `)\.(?:com|tv)[^a-z0-9]+(\d{6}[-_. ]\d{2,3})($|[^a-z0-9])`)
	bareDatedIDRegex             = regexp.MustCompile(`^\d{6}[-_ ]\d{2,3}$`)
	hyphenLabelIDRegex           = regexp.MustCompile(`^\d{0,3}([A-Z]{2,})-\d{3,}`)
	trailingAtSiteTailRegex      = regexp.MustCompile(`^(?:(?i:(?:[a-z0-9-]+\.)+` + releaseSiteTLDPattern + `)(?:$|([-_\s].*))|(?:[a-z0-9-]+\.[a-z]{2,10}|[A-Z0-9-]+\.[A-Z]{2,10})$)`)
)

// Matcher identifies JAV IDs from filenames
type Matcher struct {
	config         *Config
	regexPattern   *regexp.Regexp
	builtinPattern *regexp.Regexp
}

// MatchResult represents a matched file with extracted ID
type MatchResult struct {
	File             models.FileMatchInfo
	ID               string
	PartNumber       int
	PartSuffix       string
	IsMultiPart      bool
	MatchedBy        string
	MultipartPattern string
	TrailingPrefix   string
	strippedSuffix   string
	RemasterMarker   string
}

// NewMatcher creates a new file matcher
func NewMatcher(cfg *Config) (*Matcher, error) {
	m := &Matcher{
		config: cfg,
	}

	builtinPattern := `(?i)(?:^|[^A-Za-z0-9])(` + channelContentIDPattern + `)(?:$|[^A-Za-z0-9]|(?:cd|disc|disk|pt|part|vol)\d{1,2}(?:$|[^A-Za-z0-9]))` +
		`|(?:^|[^A-Za-z0-9])(fc2(?:[-_. ]*ppv)?[-_. ]*\d{5,10})` + idTailBoundary +
		`|(?:^|[^A-Za-z0-9])(heyzo(?:[-_. ]+(?:hd|lt|sd|fhd|uhd|4k))?[-_. ]+\d{4})` + idTailBoundary +
		`|(?:^|[^A-Za-z0-9])(1000[-_. ]?giri[-_. ]\d{6}[-_. ][A-Za-z0-9]+|(?:` + uncensoredStudioPattern + `[-_. ])\d{6}[-_. ]\d{2,3}|\d{6}[-_. ]\d{2,3}[-_. ](?:` + uncensoredStudioPattern + `)|\d{6}[-_ ]\d{2,3})(?:$|[^A-Za-z0-9])` +
		`|` + suffixedOrPlainAlt(`t[-_. ](?:28|38)[-_. ]\d{3,4}`, dmmEditionSuffixPattern+`|[ez]`) +
		`|` + suffixedOrPlainAlt(`\d{3}[-_. ][A-Za-z]{2,6}[-_. ]\d{3,5}|\d{3}[A-Za-z]{2,6}[_. ]\d{3,5}`, dmmEditionSuffixPattern+`|[ezrsxtv]`) +
		`|(?:^|[^A-Za-z0-9])(\d{5,7}-\d{4,7}|\d-\d{6}|\d{2}-\d{3,4}|\d{3}_\d{4,5}|000_\d{3,5}|(?:dmmmg|kiray|scute)_\d{3,5})(?:$|[^A-Za-z0-9])` +
		`|` + suffixedOrPlainAlt(`[A-Za-z]-[A-Za-z]{2,6}\d{3,5}`, dmmEditionSuffixPattern+`|[ezrsxtv]`) +
		`|` + suffixedOrPlainAlt(`(?:`+hyphenLabelPattern+`)-(?:[A-Za-z]{1,2}\d{2,}|[A-Za-z]{3}\d{3,})`, dmmEditionSuffixPattern+`|[ezrsxtv]`) +
		`|(?:^|[^A-Za-z0-9])((?:` + hyphenLabelPattern + `)-(?:\d+(?:` + dmmEditionSuffixPattern + `|[rsxtv])|\d{5,}[abd]|\d{1,2}d))(?:$|[^A-Za-z0-9])` +
		`|(?:^|[^A-Za-z0-9])((?:` + hyphenLabelPattern + `)-\d{1,4}[bd])[-_.\s](?:pt|part|cd|disc|disk|vol)\d{1,2}(?:$|[^A-Za-z0-9])` +
		`|` + suffixedOrPlainAlt(`[A-Za-z]{2,6}\d{1,2}-\d{1,5}`, dmmEditionSuffixPattern+`|[ezrsxtv]`) +
		`|(?:^|[^A-Za-z0-9])((?:` + hyphenLabelPattern + `)-\d+(?:[ZE])?)` +
		`|(?:^|[^A-Za-z0-9])([A-Za-z]\d{3,4}[A-Za-z]{2,}\d{4,6}[A-Za-z]{0,4}|[A-Za-z]\d[A-Za-z]{2,}\d{3,4}|[A-Za-z]{2}\d[A-Za-z]{2,}\d{3,4}|[A-Za-z]{2}\d{2,3}[A-Za-z]{2,}\d{3,6}(?:` + dmmEditionSuffixPattern + `|[A-Za-z])?|\d{1,4}[A-Za-z]{2,}\d{1,3}[A-Za-z]\d{3,5}|\d{0,4}[A-Za-z]{2,8}\d{2,5}(?:(?:re|so|r|sp|t)?[db]od[r]?|(?:sp|br|b)?tk\d?))(?:$|[^A-Za-z0-9])` +
		`|(?:^|[^A-Za-z0-9])([A-Za-z]{3,6}\d{3,4}[rstxz]|[A-Za-z]{2,5}\d{6}|[A-Za-z]\d{3,6}|[A-Za-z]{2}\d{3,5}|[A-Za-z]{3,6}\d{3,4})(?:$|[^A-Za-z0-9])`
	m.builtinPattern = regexp.MustCompile(builtinPattern)

	if cfg.RegexEnabled && cfg.RegexPattern != "" {
		customPattern, err := regexp.Compile(cfg.RegexPattern)
		if err != nil {
			return nil, err
		}
		m.regexPattern = customPattern
	}

	return m, nil
}

// Match extracts JAV IDs from a list of files
func (m *Matcher) Match(files []models.FileMatchInfo) []MatchResult {
	results := make([]MatchResult, 0)

	for _, file := range files {
		if result := m.MatchFile(file); result != nil {
			results = append(results, *result)
		}
	}

	return results
}

// MatchFile attempts to extract a JAV ID from a single file
func (m *Matcher) MatchFile(file models.FileMatchInfo) *MatchResult {
	basename := filepath.Base(file.Name)
	nameWithoutExt := strings.TrimSuffix(basename, file.Extension)

	stem := stripVideoExtension(nameWithoutExt)
	if m.config.RegexEnabled && m.regexPattern != nil {
		input := nameWithoutExt
		id := m.matchStringCustomRegex(input)
		if id == "" && stem != input && isASCII(input) {
			input = stem
			id = m.matchStringCustomRegex(input)
		}
		if id != "" {
			result := &MatchResult{File: file, ID: id, MatchedBy: "regex"}
			result.detectPart(input, id)
			return result
		}
	}
	path := file.Path
	if path == "" {
		path = file.Name
	}
	result := m.matchBuiltin(stem, path)
	if result != nil {
		result.File = file
	}
	return result
}

func (m *Matcher) matchBuiltin(stem, path string) *MatchResult {
	if result := m.matchBuiltinStem(stem, true); result != nil {
		return result
	}
	if parentDir := parentDirName(path); parentDir != "" {
		if result := m.matchBuiltinStem(parentDir, false); result != nil {
			result.detectPart(stem, "")
			return result
		}
	}
	return nil
}

func (r *MatchResult) detectPart(name, id string) {
	r.PartNumber, r.PartSuffix, r.MultipartPattern, r.TrailingPrefix = DetectPartSuffix(name, id)
	r.IsMultiPart = r.MultipartPattern == PatternExplicit
}

func parentDirName(p string) string {
	idx := strings.LastIndexAny(p, `/\`)
	if idx <= 0 {
		return ""
	}
	dirPath := strings.TrimRight(p[:idx], `/\`)
	if dirPath == "" {
		return ""
	}
	prev := strings.LastIndexAny(dirPath, `/\`)
	dir := dirPath[prev+1:]
	if dir == "." || dir == ".." || strings.HasSuffix(dir, ":") {
		return ""
	}
	return dir
}

func peelTrailingAtSite(prefix, afterAt string) (string, bool) {
	if strings.Count(prefix, "@") != 1 {
		return "", false
	}
	trimmed := strings.TrimSpace(afterAt)
	m := trailingAtSiteTailRegex.FindStringSubmatchIndex(trimmed)
	if m == nil {
		return "", false
	}
	tail := ""
	if m[2] >= 0 {
		tail = trimmed[m[2]:m[3]]
	}
	return prefix[:len(prefix)-1] + tail, true
}

func (m *Matcher) matchBuiltinStem(stem string, allowSuffixStrip bool) *MatchResult {
	// Studios reuse the same date IDs for different movies, so keep a studio written as its website.
	stem = studioDomainDatedRegex.ReplaceAllString(stem, "$1$2-$3$4")
	stem = leadingDomainAtPrefixRegex.ReplaceAllString(stem, "")
	if loc := leadingAtPrefixRegex.FindStringIndex(stem); loc != nil {
		prefix, afterAt := stem[:loc[1]], stem[loc[1]:]
		if result := m.matchBuiltinStem(afterAt, allowSuffixStrip); result != nil && !builtinQualitySpanRegex.MatchString(result.ID) {
			return result
		}
		if candidate, ok := peelTrailingAtSite(prefix, afterAt); ok {
			return m.matchBuiltinStem(candidate, allowSuffixStrip)
		}
		return nil
	}
	if stripped := releaseSiteDomainPrefixRegex.ReplaceAllString(stem, ""); stripped != stem {
		if result := m.matchBuiltinStem(stripped, allowSuffixStrip); result != nil && !builtinQualitySpanRegex.MatchString(result.ID) {
			return result
		}
	}
	return m.matchBuiltinOrContentID(stem, allowSuffixStrip)
}

func (m *Matcher) matchBuiltinOrContentID(nameWithoutExt string, allowSuffixStrip bool) *MatchResult {
	if isCameraWholeFilename(nameWithoutExt) {
		return nil
	}
	nameWithoutExt = stripTrailingMediaBracketIDs(nameWithoutExt)
	if loc := embeddedResolution.FindStringSubmatchIndex(nameWithoutExt); loc != nil {
		series := strings.ToLower(nameWithoutExt[loc[2]:loc[3]])
		if !separatedStopwords[series] && isKnownCatalogSeries(series) {
			nameWithoutExt = nameWithoutExt[:loc[4]] + nameWithoutExt[loc[5]:]
		}
	}
	if normalized := normalizeFusedRemasterFilename(nameWithoutExt, m.builtinPattern); normalized != "" {
		nameWithoutExt = normalized
	}
	nameWithoutExt = preferBuiltinAfterQuality(nameWithoutExt, m.builtinPattern)

	if !rawBuiltinQualityShadowsContentID(nameWithoutExt, m.builtinPattern) {
		if result := m.matchBuiltinRegex(nameWithoutExt, allowSuffixStrip); result != nil && !builtinQualityShadowsContentID(nameWithoutExt, result.ID) {
			return result
		}
	}

	id, remainder := contentIDPrefixMatch(nameWithoutExt)
	matchedBy := "contentid"
	if id == "" {
		matchedBy = matchedByBuiltin
		id, remainder = catalogVerifiedFallbackMatch(nameWithoutExt)
	}
	if id == "" {
		id, remainder = separatedLabelFallbackMatch(nameWithoutExt)
	}
	if id == "" {
		return nil
	}
	result := &MatchResult{ID: strings.ToUpper(id), MatchedBy: matchedBy}
	if remainder != "" {
		result.detectPart(remainder, "")
	}
	return result
}

func builtinCaptureRange(loc []int) (int, int) {
	for i := 2; i+1 < len(loc)-2; i += 2 {
		if loc[i] >= 0 {
			return loc[i], loc[i+1]
		}
	}
	return loc[len(loc)-2], loc[len(loc)-1]
}

func findValidBuiltinSubmatch(s string, pattern *regexp.Regexp) ([]int, int, int) {
	offset := 0
	for offset < len(s) {
		loc := pattern.FindStringSubmatchIndex(s[offset:])
		if loc == nil {
			return nil, 0, 0
		}
		for i := range loc {
			if loc[i] >= 0 {
				loc[i] += offset
			}
		}
		start, end := builtinCaptureRange(loc)
		nextOffset, vetoed := vetoBuiltinCandidate(s, start, end)
		if !vetoed {
			return loc, start, end
		}
		offset = nextOffset
	}
	return nil, 0, 0
}

func isCatalogLabelID(id string) bool {
	m := hyphenLabelIDRegex.FindStringSubmatch(id)
	return m != nil && !separatedStopwords[strings.ToLower(m[1])] && isKnownCatalogSeries(m[1])
}

func (m *Matcher) matchBuiltinRegex(filename string, allowSuffixStrip bool) *MatchResult {
	loc, start, end := findValidBuiltinSubmatch(filename, m.builtinPattern)
	if loc == nil || builtinMatchConflictsWithContentID(filename, start, end) {
		return nil
	}
	if bareDatedIDRegex.MatchString(filename[start:end]) {
		if later := m.matchBuiltinRegex(filename[end:], allowSuffixStrip); later != nil && isCatalogLabelID(later.ID) {
			return later
		}
	}
	result := &MatchResult{ID: normalizeBuiltinID(loc, filename[start:end]), MatchedBy: matchedByBuiltin}
	if loc[8] < 0 {
		if spelling, catalogSuffix, suffix := splitRemasterMarker(strings.TrimSpace(filename[end:])); spelling != "" {
			result.ID += catalogSuffix + foldRemasterMarker(spelling)
			result.RemasterMarker = spelling
			num, partSuffix, patternType, trailingPrefix := DetectPartSuffix(suffix, "")
			if isFPSLikeBarePartNumber(num, partSuffix) {
				num, partSuffix, patternType, trailingPrefix = 0, "", PatternNone, ""
			}
			result.PartNumber = num
			result.PartSuffix = partSuffix
			result.MultipartPattern = patternType
			result.TrailingPrefix = trailingPrefix
			result.IsMultiPart = patternType == PatternExplicit
			return result
		}
	}

	if allowSuffixStrip {
		n := len(result.ID)
		if n > 2 && strings.Contains(result.ID, "-") && result.ID[n-2] >= '0' && result.ID[n-2] <= '9' && isStrippableCatalogSuffix(result.ID[n-1]) {
			baseID := result.ID[:n-1]
			num, suffix, patternType, trailingPrefix := DetectPartSuffix(filename[end-1:], "")
			if patternType == PatternLetter && trailingPrefix != "" {
				result.strippedSuffix = string(result.ID[n-1])
				result.ID = baseID
				result.PartNumber = num
				result.PartSuffix = suffix
				result.MultipartPattern = patternType
				result.TrailingPrefix = trailingPrefix
				result.IsMultiPart = false
				return result
			}
		}
	}

	result.detectPart(filename[end:], "")
	return result
}

// MatchString is a helper to extract ID from a string directly
func (m *Matcher) MatchString(s string) string {
	raw := s
	s = stripVideoExtension(filepath.Base(s))
	if m.config.RegexEnabled && m.regexPattern != nil {
		if id := m.matchStringCustomRegex(raw); id != "" {
			return id
		}
		if s != raw && isASCII(raw) {
			if id := m.matchStringCustomRegex(s); id != "" {
				return id
			}
		}
	}

	if result := m.matchBuiltin(s, raw); result != nil {
		return result.ID
	}
	return ""
}

func (m *Matcher) matchStringCustomRegex(s string) string {
	matches := m.regexPattern.FindStringSubmatch(s)
	if len(matches) > 1 {
		id := strings.TrimSpace(matches[1])
		if id != "" {
			return strings.ToUpper(id)
		}
	}
	return ""
}

func isASCII(s string) bool {
	for i := range s {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func stripVideoExtension(s string) string {
	ext := filepath.Ext(s)
	switch strings.ToLower(ext) {
	case ".mp4", ".mkv", ".avi", ".wmv", ".flv", ".mov", ".m4v", ".webm", ".mpg", ".mpeg", ".m2ts", ".ts":
		return strings.TrimSuffix(s, ext)
	}
	return s
}

// ValidateMultipartInDirectory validates ambiguous multipart patterns (letter-based and trailing-number) by checking for sibling files in the same directory with the same ID.
func ValidateMultipartInDirectory(results []MatchResult) []MatchResult {
	if len(results) == 0 {
		return results
	}

	validated := make([]MatchResult, len(results))
	copy(validated, results)

	demoted := applyRemasterDemotions(validated)
	demotedIdx := make(map[int]bool, len(demoted))
	for _, d := range demoted {
		demotedIdx[d.idx] = true
	}
	validateMultipartGroups(validated, demotedIdx)

	if len(demoted) > 0 {
		failedGroups := make(map[dirIDKey]bool)
		for _, d := range demoted {
			if !validated[d.idx].IsMultiPart {
				failedGroups[d.key] = true
			}
		}
		if len(failedGroups) > 0 {
			for i := range validated {
				if failedGroups[dirIDKey{dir: filepath.Dir(validated[i].File.Path), id: validated[i].ID}] {
					validated[i] = results[i]
				}
			}
			validateMultipartGroups(validated, demotedIdx)
		}
		for _, d := range demoted {
			if validated[d.idx].IsMultiPart {
				validated[d.idx].RemasterMarker = ""
			}
		}
	}

	return validated
}

func applyRemasterDemotions(validated []MatchResult) []demotion {
	var demoted []demotion
	for i, r := range validated {
		if r.RemasterMarker != "H" {
			continue
		}
		if r.PartNumber != 0 || r.MultipartPattern != "" {
			continue
		}
		baseID := strings.TrimSuffix(r.ID, "H")
		if baseID == r.ID {
			continue
		}
		dir := filepath.Dir(r.File.Path)
		siblingParts := make(map[int]struct{})
		for j, sib := range validated {
			if j == i {
				continue
			}
			if sib.ID != baseID || sib.MultipartPattern != PatternLetter || sib.TrailingPrefix != "" {
				continue
			}
			if filepath.Dir(sib.File.Path) != dir {
				continue
			}
			siblingParts[sib.PartNumber] = struct{}{}
		}
		if len(siblingParts) < 2 {
			continue
		}
		validated[i].ID = baseID
		validated[i].PartNumber = 8
		validated[i].PartSuffix = "-H"
		validated[i].MultipartPattern = PatternLetter
		demoted = append(demoted, demotion{idx: i, key: dirIDKey{dir: dir, id: baseID}})
	}
	return demoted
}

func coherentDemotedPartSet(countByPart map[int]int) bool {
	if len(countByPart) == 3 {
		_, hasA := countByPart[1]
		_, hasB := countByPart[2]
		_, hasH := countByPart[8]
		return hasA && hasB && hasH
	}
	n := len(countByPart)
	for p := 1; p <= n; p++ {
		if _, ok := countByPart[p]; !ok {
			return false
		}
	}
	return true
}

func validateMultipartGroups(validated []MatchResult, demotedIdx map[int]bool) {
	groups := make(map[dirIDKey][]int)

	for i, r := range validated {
		key := dirIDKey{dir: filepath.Dir(r.File.Path), id: r.ID}
		groups[key] = append(groups[key], i)
	}

	for _, indices := range groups {
		if len(indices) < 2 {
			continue
		}

		prefixGroups := make(map[string][]int)
		for _, idx := range indices {
			if validated[idx].MultipartPattern == PatternTrailing {
				prefix := strings.ToLower(validated[idx].TrailingPrefix)
				prefixGroups[prefix] = append(prefixGroups[prefix], idx)
			}
		}
		for _, trailingIndices := range prefixGroups {
			if len(trailingIndices) >= 2 {
				for _, idx := range trailingIndices {
					validated[idx].IsMultiPart = true
				}
			}
		}

		bareLetterIndices := []int{}
		taggedLetterIndices := []int{}
		for _, idx := range indices {
			if validated[idx].MultipartPattern == PatternLetter {
				if validated[idx].TrailingPrefix == "" {
					bareLetterIndices = append(bareLetterIndices, idx)
				} else {
					taggedLetterIndices = append(taggedLetterIndices, idx)
				}
			}
		}
		confirmedLetterParts := make(map[int]struct{})
		confirmLetterSet := func(set []int) {
			if len(set) < 2 {
				return
			}
			genuineCount := 0
			for _, idx := range set {
				if validated[idx].strippedSuffix == "" {
					genuineCount++
				}
			}
			if genuineCount == 0 {
				return
			}
			countByPart := make(map[int]int)
			for _, idx := range set {
				countByPart[validated[idx].PartNumber]++
			}
			for _, c := range countByPart {
				if c > 1 {
					return
				}
			}
			for _, idx := range indices {
				if validated[idx].MultipartPattern != PatternLetter && validated[idx].IsMultiPart {
					if countByPart[validated[idx].PartNumber] > 0 {
						return
					}
				}
			}
			for pn := range countByPart {
				if _, ok := confirmedLetterParts[pn]; ok {
					return
				}
			}
			for _, idx := range set {
				if !demotedIdx[idx] {
					continue
				}
				if !coherentDemotedPartSet(countByPart) {
					return
				}
				break
			}
			for _, idx := range set {
				validated[idx].IsMultiPart = true
			}
			for pn := range countByPart {
				confirmedLetterParts[pn] = struct{}{}
			}
		}
		confirmLetterSet(bareLetterIndices)
		confirmLetterSet(taggedLetterIndices)

	}

	for i := range validated {
		if validated[i].MultipartPattern == PatternLetter && !validated[i].IsMultiPart {
			if validated[i].strippedSuffix != "" {
				validated[i].ID += validated[i].strippedSuffix
				validated[i].strippedSuffix = ""
			}
			validated[i].PartNumber = 0
			validated[i].PartSuffix = ""
			validated[i].MultipartPattern = ""
			validated[i].TrailingPrefix = ""
		}
	}
}
