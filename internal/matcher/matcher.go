package matcher

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/javinizer/javinizer-go/internal/matcher/canine"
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

func suffixedOrPlainAlt(prefix, base, suffix string) string {
	return prefix + `((?:` + base + `)(?:` + suffix + `))(?:$|[^A-Za-z0-9])|` + prefix + `(` + base + `)` + idTailBoundary
}

const hyphenLabelPattern = `(?:\b[A-Za-z]{2}\d{2,3}[A-Za-z]{2,}|\b[A-Za-z]{2}\d[A-Za-z]{2,}|\b\d{1,4}[A-Za-z]+|\b[A-Za-z]\d[A-Za-z]+|\b[A-Za-z]\d{2}|[A-Za-z]+)`

const uncensoredStudioPattern = `(?:1pon(?:do)?|10mu(?:sume)?|carib(?:bean(?:com)?)?(?:pr)?|paco(?:pacomama)?|muramura)`

var releaseSitePrefixRegex = regexp.MustCompile(`(?i)^(?:[^a-z0-9]*(?:(?:[a-z0-9-]+\.)+[a-z]{2,6}@|(?:[a-z]+\.)*[a-z0-9]+\.(?:com|net|org|cc|tv|la|me|xyz|top|vip|info|club|pw|jp|tw|cn|io|co|pro|site|fun|biz|ws|to|gg|su|ru)[^a-z0-9]+))+`)

// Matcher identifies JAV IDs from filenames
type Matcher struct {
	config         *Config
	regexPattern   *regexp.Regexp
	builtinPattern *regexp.Regexp
	canineModel    *canine.Model
}

// MatchResult represents a matched file with extracted ID
type MatchResult struct {
	File             models.FileMatchInfo
	ID               string // Extracted JAV ID (e.g., "IPX-535")
	PartNumber       int    // 0 = single-part, 1..N = part index
	PartSuffix       string // "-A", "-pt1", "-part2" (always with leading dash)
	IsMultiPart      bool   // Whether this is a multi-part file
	MatchedBy        string // "regex", "builtin", "contentid", or "canine"
	MultipartPattern string // Pattern type: "explicit", "letter", "trailing", or "" (see PatternExplicit, PatternLetter, PatternTrailing, PatternNone)
	TrailingPrefix   string // For PatternTrailing: noise portion before the part number (e.g., "-un-javgg.net")
	strippedSuffix   string // E/Z catalog suffix stripped from the ID at match time; restored by ValidateMultipartInDirectory if the part does not confirm
	RemasterMarker   string // "H", "HD", or "AI" when the extracted ID carries a remaster marker; "" otherwise
}

// NewMatcher creates a new file matcher
func NewMatcher(cfg *Config) (*Matcher, error) {
	m := &Matcher{
		config: cfg,
	}

	// Compile built-in pattern (covers most JAV IDs)
	// Matches:
	//   - DMM h_<digits> prefix format: h_1472smkcx003 (DMM content-ID format)
	//   - Date-based uncensored IDs: 120419-001, 020326_001-1PON, 020326_01-10MU,
	//     123025-001-CARIB, Carib-120419-001, 1pondo-120419_001
	//   - Standard JAV: ABC-123, ABC-123Z, ABC-123E, T28-123, S2M-012,
	//     3DSVR-0123, 300MIUM-123, MKBD-S123, etc.
	//   - Short-prefix no-hyphen: N1234, AB567 (TokyoHot-style IDs)
	//   - Potential amateur: 3-6 letters + 3-4 digits (no hyphen, word boundary)
	//
	// Strategy: Be lenient in the matcher - catch potential matches generically.
	// Amateur detection happens later during DMM search via heuristics and caching.
	// False positives (like "video1080") will fail gracefully during search (no results).
	// This allows new amateur series to work automatically without code changes.
	//
	// Pattern combines formats with OR (|) operator:
	//   1. h_ prefix format: h_<digits><letters><digits> (e.g., h_1472smkcx003)
	//   2. Date-based uncensored: word boundary + optional studio prefix + 6 digits +
	//      separator + 2-3 digits + optional studio suffix. The prefix is part of
	//      the alternative so "Carib-120419-001" is not read as label "CARIB",
	//      and it stays in the ID so scrapers can tell the studios apart.
	//   3. Short-prefix no-hyphen: word boundary + 1-2 letters + 3-5 digits (e.g., N1234, AB567)
	//   4. No-hyphen format: word boundary + 3-6 letters + 3-4 digits + word boundary
	//      (prevents partial matches like "PPV1234" from "FC2PPV123456")
	//   5. Hyphen format: label + hyphen + digits (standard JAV). Labels may carry
	//      leading digits (3DSVR, 300MIUM) or one inner digit (S2M) when they start
	//      on a word boundary; the number may carry an S prefix (MKBD-S123).
	builtinPattern := `(?i)(?:^|[^A-Za-z0-9])(` + channelContentIDPattern + `)(?:$|[^A-Za-z0-9]|(?:cd|disc|disk|pt|part|vol)\d{1,2}(?:$|[^A-Za-z0-9]))` +
		`|(?:^|[^A-Za-z0-9])(fc2(?:[-_. ]*ppv)?[-_. ]*\d{5,10})` + idTailBoundary +
		`|(?:^|[^A-Za-z0-9])(heyzo(?:[-_. ]+(?:hd|lt|sd|fhd|uhd|4k))?[-_. ]+\d{4})` + idTailBoundary +
		`|(?:^|[^A-Za-z0-9])(1000[-_. ]?giri[-_. ]\d{6}[-_. ][A-Za-z0-9]+|(?:` + uncensoredStudioPattern + `[-_. ])\d{6}[-_. ]\d{2,3}|\d{6}[-_. ]\d{2,3}[-_. ](?:` + uncensoredStudioPattern + `)|\d{6}[-_ ]\d{2,3})(?:$|[^A-Za-z0-9])` +
		`|` + suffixedOrPlainAlt(`(?:^|[^A-Za-z0-9])`, `t[-_. ](?:28|38)[-_. ]\d{3,4}`, dmmEditionSuffixPattern+`|[ez]`) +
		`|` + suffixedOrPlainAlt(`(?:^|[^A-Za-z0-9])`, `\d{3}[-_. ][A-Za-z]{2,6}[-_. ]\d{3,5}|\d{3}[A-Za-z]{2,6}[_. ]\d{3,5}`, dmmEditionSuffixPattern+`|[ezrsxtv]`) +
		`|(?:^|[^A-Za-z0-9])(\d{5,7}-\d{4,7}|\d-\d{6}|\d{2}-\d{3,4}|\d{3}_\d{4,5}|000_\d{3,5}|(?:dmmmg|kiray|scute)_\d{3,5})(?:$|[^A-Za-z0-9])` +
		`|` + suffixedOrPlainAlt(`(?:^|[^A-Za-z0-9])`, `[A-Za-z]-[A-Za-z]{2,6}\d{3,5}`, dmmEditionSuffixPattern+`|[ezrsxtv]`) +
		`|` + suffixedOrPlainAlt(``, `(?:`+hyphenLabelPattern+`)-(?:[A-Za-z]{1,2}\d{2,}|[A-Za-z]{3}\d{3,})`, dmmEditionSuffixPattern+`|[ezrsxtv]`) +
		`|((?:` + hyphenLabelPattern + `)-(?:\d+(?:` + dmmEditionSuffixPattern + `|[rsxtv])|\d{5,}[abd]|\d{1,2}d))(?:$|[^A-Za-z0-9])` +
		`|((?:` + hyphenLabelPattern + `)-\d{1,4}[bd])[-_.\s](?:pt|part|cd|disc|disk|vol)\d{1,2}(?:$|[^A-Za-z0-9])` +
		`|` + suffixedOrPlainAlt(`(?:^|[^A-Za-z0-9])`, `[A-Za-z]{2,6}\d{1,2}-\d{1,5}`, dmmEditionSuffixPattern+`|[ezrsxtv]`) +
		`|((?:` + hyphenLabelPattern + `)-\d+(?:[ZE])?)` +
		`|(?:^|[^A-Za-z0-9])([A-Za-z]\d{3,4}[A-Za-z]{2,}\d{4,6}[A-Za-z]{0,4}|[A-Za-z]\d[A-Za-z]{2,}\d{3,4}|[A-Za-z]{2}\d[A-Za-z]{2,}\d{3,4}|[A-Za-z]{2}\d{2,3}[A-Za-z]{2,}\d{3,6}(?:` + dmmEditionSuffixPattern + `|[A-Za-z])?|\d{1,4}[A-Za-z]{2,}\d{1,3}[A-Za-z]\d{3,5}|\d{0,4}[A-Za-z]{2,8}\d{2,5}(?:(?:re|so|r|sp|t)?[db]od[r]?|(?:sp|br|b)?tk\d?))(?:$|[^A-Za-z0-9])` +
		`|(?:^|[^A-Za-z0-9])([A-Za-z]{3,6}\d{3,4}[rstxz]|[A-Za-z]{2,5}\d{6}|[A-Za-z]\d{3,6}|[A-Za-z]{2}\d{3,5}|[A-Za-z]{3,6}\d{3,4})(?:$|[^A-Za-z0-9])`
	m.builtinPattern = regexp.MustCompile(builtinPattern)

	// Compile custom regex if enabled
	if cfg != nil && cfg.RegexEnabled && cfg.RegexPattern != "" {
		customPattern, err := regexp.Compile(cfg.RegexPattern)
		if err != nil {
			return nil, err
		}
		m.regexPattern = customPattern
	}

	// Load pure-Go CANINE-C INT8 model only when strategy explicitly selects "canine".
	if cfg != nil {
		switch strings.ToLower(strings.TrimSpace(cfg.Strategy)) {
		case "", StrategyRegex:
		case StrategyCanine:
			if strings.TrimSpace(cfg.CanineModelPath) == "" {
				return nil, fmt.Errorf("canine_model_path is required when strategy=%q", StrategyCanine)
			}
			cm, err := canine.LoadCached(cfg.CanineModelPath)
			if err != nil {
				return nil, fmt.Errorf("load canine model failed, %w", err)
			}
			m.canineModel = cm
		default:
			return nil, fmt.Errorf("unsupported matching strategy %q", cfg.Strategy)
		}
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
	// Get filename without extension
	basename := filepath.Base(file.Name)
	nameWithoutExt := strings.TrimSuffix(basename, file.Extension)

	// Custom regexes see the original stem first and outrank every
	// automated tier. If Extension was absent, retry the ASCII video stem
	// before normalization; neither attempt folds filename characters.
	stem := stripVideoExtension(nameWithoutExt)
	if m.config != nil && m.config.RegexEnabled && m.regexPattern != nil {
		if result := m.matchWithRegex(file, nameWithoutExt, m.regexPattern, "regex", true); result != nil {
			return result
		}
		if stem != nameWithoutExt && isASCII(nameWithoutExt) {
			if result := m.matchWithRegex(file, stem, m.regexPattern, "regex", true); result != nil {
				return result
			}
		}
	}
	// Use CANINE-C INT8 model when configured; model abstention is authoritative and skips regex fallback.
	if m.canineModel != nil {
		return m.matchFileCanine(file, basename, stem)
	}

	if result := m.matchBuiltinStem(file, stem, true); result != nil {
		return result
	}
	pathForDir := file.Path
	if pathForDir == "" {
		pathForDir = file.Name
	}
	if parentDir := parentDirName(pathForDir); parentDir != "" {
		if result := m.matchBuiltinStem(file, parentDir, false); result != nil {
			num, suffix, patternType, trailingPrefix := DetectPartSuffix(stem, "")
			result.PartNumber = num
			result.PartSuffix = suffix
			result.MultipartPattern = patternType
			result.TrailingPrefix = trailingPrefix
			result.IsMultiPart = patternType == PatternExplicit
			return result
		}
	}
	return nil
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

func (m *Matcher) matchBuiltinStem(file models.FileMatchInfo, stem string, allowSuffixStrip bool) *MatchResult {
	if stripped := releaseSitePrefixRegex.ReplaceAllString(stem, ""); stripped != stem {
		if result := m.matchBuiltinOrContentID(file, stripped, allowSuffixStrip); result != nil && !builtinQualitySpanRegex.MatchString(result.ID) {
			return result
		}
	}
	return m.matchBuiltinOrContentID(file, stem, allowSuffixStrip)
}

func (m *Matcher) matchBuiltinOrContentID(file models.FileMatchInfo, nameWithoutExt string, allowSuffixStrip bool) *MatchResult {
	if isCameraWholeFilename(nameWithoutExt) {
		return nil
	}
	nameWithoutExt = stripTrailingMediaBracketIDs(nameWithoutExt)
	if normalized := normalizeFusedRemasterFilename(nameWithoutExt, m.builtinPattern); normalized != "" {
		nameWithoutExt = normalized
	}
	nameWithoutExt = preferBuiltinAfterQuality(nameWithoutExt, m.builtinPattern)

	if !rawBuiltinQualityShadowsContentID(nameWithoutExt, m.builtinPattern) {
		if result := m.matchWithRegex(file, nameWithoutExt, m.builtinPattern, matchedByBuiltin, allowSuffixStrip); result != nil && !builtinQualityShadowsContentID(nameWithoutExt, result.ID) {
			return result
		}
	}

	if idText, remainder := contentIDPrefixMatch(nameWithoutExt); idText != "" {
		result := &MatchResult{File: file, ID: strings.ToUpper(idText), MatchedBy: "contentid"}
		if remainder != "" {
			num, suffix, patternType, trailingPrefix := DetectPartSuffix(remainder, "")
			result.PartNumber = num
			result.PartSuffix = suffix
			result.MultipartPattern = patternType
			result.TrailingPrefix = trailingPrefix
			result.IsMultiPart = patternType == PatternExplicit
		}
		return result
	}

	if idText, remainder := catalogVerifiedFallbackMatch(nameWithoutExt); idText != "" {
		result := &MatchResult{File: file, ID: strings.ToUpper(idText), MatchedBy: matchedByBuiltin}
		if remainder != "" {
			num, suffix, patternType, trailingPrefix := DetectPartSuffix(remainder, "")
			result.PartNumber = num
			result.PartSuffix = suffix
			result.MultipartPattern = patternType
			result.TrailingPrefix = trailingPrefix
			result.IsMultiPart = patternType == PatternExplicit
		}
		return result
	}

	if idText, remainder := separatedLabelFallbackMatch(nameWithoutExt); idText != "" {
		result := &MatchResult{File: file, ID: idText, MatchedBy: matchedByBuiltin}
		if remainder != "" {
			num, suffix, patternType, trailingPrefix := DetectPartSuffix(remainder, "")
			result.PartNumber = num
			result.PartSuffix = suffix
			result.MultipartPattern = patternType
			result.TrailingPrefix = trailingPrefix
			result.IsMultiPart = patternType == PatternExplicit
		}
		return result
	}
	return nil
}

func builtinCaptureRange(loc []int) (int, int) {
	for i := 2; i+1 < len(loc)-2; i += 2 {
		if loc[i] >= 0 {
			return loc[i], loc[i+1]
		}
	}
	return loc[len(loc)-2], loc[len(loc)-1]
}

func (m *Matcher) matchFileCanine(file models.FileMatchInfo, basename, stem string) *MatchResult {
	// Use basename (preserving extension) as primary input; retry with immediate parent dir on abstain.
	input := basename
	stemOffset := 0
	pred := m.canineModel.Predict(input)
	if pred.Code == "" && file.Path != "" {
		dir := filepath.Base(filepath.Dir(file.Path))
		if dir != "" && dir != "." && dir != string(filepath.Separator) {
			dirInput := dir + "/" + basename
			if retry := m.canineModel.Predict(dirInput); retry.Code != "" {
				pred = retry
				input = dirInput
				stemOffset = len([]rune(dir)) + 1
			}
		}
	}
	if pred.Code == "" {
		return nil
	}

	id, remainder, remasterMarker := resolveCanineIDAndRemainder(input, stem, stemOffset, pred)
	num, suffix, patternType, trailingPrefix := DetectPartSuffix(remainder, "")
	if remasterMarker != "" && isFPSLikeBarePartNumber(num, suffix) {
		num, suffix, patternType, trailingPrefix = 0, "", PatternNone, ""
	}
	return &MatchResult{
		File:             file,
		ID:               id,
		PartNumber:       num,
		PartSuffix:       suffix,
		IsMultiPart:      patternType == PatternExplicit,
		MatchedBy:        StrategyCanine,
		MultipartPattern: patternType,
		TrailingPrefix:   trailingPrefix,
		RemasterMarker:   remasterMarker,
	}
}

func resolveCanineIDAndRemainder(input, stem string, stemOffset int, pred canine.Prediction) (string, string, string) {
	id := formatCanineIDForScraper(pred)
	inRunes := []rune(input)
	stemEnd := min(stemOffset+len([]rune(stem)), len(inRunes))

	remainder := stem
	if pred.SpanEnd > stemOffset && pred.SpanEnd <= stemEnd {
		remainder = string(inRunes[pred.SpanEnd:stemEnd])
	}

	remasterMarker := canineRemasterMarker(id)
	if remasterMarker == "" && pred.SpanEnd > stemOffset && remainder != "" && !reDatedUncensoredTail.MatchString(id) {
		if spelling, catalogSuffix, postMarker := splitRemasterMarker(strings.TrimSpace(remainder)); spelling != "" {
			if catalogSuffix != "" && !strings.HasSuffix(id, catalogSuffix) {
				id += catalogSuffix
			}
			id += foldRemasterMarker(spelling)
			remasterMarker = spelling
			remainder = postMarker
		}
	}

	return id, remainder, remasterMarker
}

var (
	reGluedStudioID            = regexp.MustCompile(`^([A-Z]{3,6})(\d{2,5}[A-Z]?)$`)
	reGluedHybridStudioID      = regexp.MustCompile(`^([A-Z]\d[A-Z]|\d{1,3}[A-Z]{2,6})(\d{3,5}[A-Z]?)$`)
	reGluedTSeries             = regexp.MustCompile(`^T(28|38)(\d{2,})$`)
	reGluedFC2PPV              = regexp.MustCompile(`^FC2PPV(\d{5,10})$`)
	reGluedDatedStudio         = regexp.MustCompile(`^(1PONDO|10MUSUME|CARIBPR|CARIB|PACO|MURAMURA|1000GIRI)(\d{6}[-_](?:\d{2,3}|[A-Z]{2,6}))$`)
	reDatedUncensoredTail      = regexp.MustCompile(`\d{6}[-_]\d{2,3}$`)
	reCanineNativeUnderscoreID = regexp.MustCompile(`^(?:(?:DMMMG|KIRAY|SCUTE)_\d{3,5}|[HN]_\d+[A-Z0-9]*|A_[A-Z]{2,}\d{2,5}[A-Z]?)$`)
	reCanineTrailingRemaster   = regexp.MustCompile(`\d[EZ]?(HD|AI|H)$`)
)

func canineRemasterMarker(id string) string {
	if m := reCanineTrailingRemaster.FindStringSubmatch(id); len(m) == 2 {
		return m[1]
	}
	return ""
}

func foldScraperStudioToken(s string) string {
	switch s {
	case "FC-2":
		return "FC2"
	case "1-PONDO":
		return "1PONDO"
	case "10-MUSUME":
		return "10MUSUME"
	case "1000-GIRI":
		return "1000GIRI"
	case "T-28":
		return "T28"
	case "T-38":
		return "T38"
	}
	return s
}

func cleanCanineRawSpan(raw string) string {
	s := strings.ToUpper(strings.Trim(strings.TrimSpace(raw), " \t-_.[]()【】（）/@"))
	if s == "" {
		return ""
	}
	if reCanineNativeUnderscoreID.MatchString(s) {
		return s
	}

	// Preserve digit_digit separators (e.g. 120419_001) while converting letter/noise separators to '-'.
	rs := []rune(s)
	var b strings.Builder
	b.Grow(len(rs) + 2)
	prevDash := false
	for i, r := range rs {
		switch {
		case ('A' <= r && r <= 'Z') || ('0' <= r && r <= '9'):
			b.WriteRune(r)
			prevDash = false
		case r == '_':
			isDigitLeft := i > 0 && '0' <= rs[i-1] && rs[i-1] <= '9'
			isDigitRight := i+1 < len(rs) && '0' <= rs[i+1] && rs[i+1] <= '9'
			if isDigitLeft && isDigitRight {
				b.WriteRune('_')
				prevDash = false
			} else if !prevDash && b.Len() > 0 {
				b.WriteByte('-')
				prevDash = true
			}
		case r == '-' || r == ' ' || r == '.' || r == '/':
			if !prevDash && b.Len() > 0 {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-_")
	if out == "" {
		return ""
	}

	// Fold benchmark studio separators when already hyphenated (FC-2-, FC2PPV-, 1-PONDO-, T-28-, 259-LUXU-).
	for _, pair := range [][2]string{
		{"FC-2-", "FC2-"},
		{"FC2PPV-", "FC2-PPV-"},
		{"1-PONDO-", "1PONDO-"},
		{"10-MUSUME-", "10MUSUME-"},
		{"1000-GIRI-", "1000GIRI-"},
		{"T-28-", "T28-"},
		{"T-38-", "T38-"},
	} {
		if strings.HasPrefix(out, pair[0]) {
			out = pair[1] + out[len(pair[0]):]
			break
		}
	}
	if parts := strings.SplitN(out, "-", 3); len(parts) == 3 &&
		len(parts[0]) == 3 && isASCIIAllDigits(parts[0]) && isASCIIAllUpper(parts[1]) {
		out = parts[0] + parts[1] + "-" + parts[2]
	}

	if m := reGluedDatedStudio.FindStringSubmatch(out); len(m) == 3 {
		return m[1] + "-" + m[2]
	}

	// Insert missing '-' only for unambiguous unhyphenated forms like IPX535 / S2M012 / T28631,
	// preserving 1-2 letter short prefixes (N1234, AB567) and 5-digit zero-padded content-ID shapes (IPX00535).
	if !strings.ContainsAny(out, "-_") {
		if m := reGluedTSeries.FindStringSubmatch(out); len(m) == 3 {
			return "T" + m[1] + "-" + m[2]
		}
		if m := reGluedFC2PPV.FindStringSubmatch(out); len(m) == 2 {
			return "FC2-PPV-" + m[1]
		}
		if m := reGluedHybridStudioID.FindStringSubmatch(out); len(m) == 3 {
			return m[1] + "-" + m[2]
		}
		if m := reGluedStudioID.FindStringSubmatch(out); len(m) == 3 {
			if len(m[2]) == 5 && m[2][0] == '0' && isASCIIAllDigits(m[2]) {
				return out
			}
			return m[1] + "-" + m[2]
		}
	}
	return out
}

func compactAlphaNum(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := range len(s) {
		c := s[i]
		if ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9') {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func formatCanineIDForScraper(pred canine.Prediction) string {
	out := cleanCanineRawSpan(pred.RawSpan)
	if out == "" {
		out = cleanCanineRawSpan(pred.Code)
	}
	if out == "" {
		return ""
	}

	if prefix := foldScraperStudioToken(strings.ToUpper(strings.TrimSpace(pred.Prefix))); prefix != "" {
		preKey := compactAlphaNum(prefix)
		outKey := compactAlphaNum(out)
		if preKey != "" && !strings.HasPrefix(outKey, preKey) && !strings.HasSuffix(outKey, preKey) {
			// Avoid duplicating abbreviated aliases like trailing "-1PON" for 1PONDO.
			if prefix != "1PONDO" || !strings.Contains(outKey, "1PON") {
				out = prefix + "-" + out
			}
		}
	}
	return out
}

func isASCIIAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range s {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isASCIIAllUpper(s string) bool {
	if s == "" {
		return false
	}
	for i := range s {
		if s[i] < 'A' || s[i] > 'Z' {
			return false
		}
	}
	return true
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

// matchWithRegex attempts to match a filename with a specific regex pattern
func (m *Matcher) matchWithRegex(file models.FileMatchInfo, filename string, pattern *regexp.Regexp, matchType string, allowSuffixStrip bool) *MatchResult {
	var loc []int
	var start, end int
	if matchType == matchedByBuiltin {
		loc, start, end = findValidBuiltinSubmatch(filename, pattern)
		if len(loc) == 0 || builtinMatchConflictsWithContentID(filename, start, end) {
			return nil
		}
	} else {
		loc = pattern.FindStringSubmatchIndex(filename)
		if len(loc) <= 2 || loc[2] < 0 || loc[3] < 0 {
			return nil
		}
		start, end = loc[2], loc[3]
	}
	id := strings.TrimSpace(filename[start:end])
	if id == "" {
		return nil
	}

	result := &MatchResult{
		File:      file,
		MatchedBy: matchType,
	}

	result.ID = strings.ToUpper(id)
	normalizedBuiltin := false
	if matchType == matchedByBuiltin {
		if norm := normalizeBuiltinID(loc, id); norm != result.ID {
			result.ID = norm
			normalizedBuiltin = true
		}
	}

	if matchType == matchedByBuiltin && loc[8] < 0 {
		if spelling, catalogSuffix, suffix := splitRemasterMarker(strings.TrimSpace(filename[end:])); spelling != "" {
			result.ID += catalogSuffix + foldRemasterMarker(spelling)
			result.RemasterMarker = spelling
			num, partSuffix, patternType, trailingPrefix := DetectPartSuffix(suffix, "")
			// A bare numeric right after a consumed marker is a part only
			// within realistic part counts; fps shorthands ("-HD-60") are
			// quality metadata, not part 60.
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

	// The built-in ID pattern optionally consumes a trailing E or Z as a catalog
	// suffix (e.g. IPX-535Z). When that letter immediately precedes a digit-first
	// quality tag (the letter+trailing part form, e.g. "SVFLA-001e-4k" where 'e' is
	// part E, not a catalog suffix), strip it from the ID so the part letter is
	// detected. A bare E/Z without a trailing tag is a legitimate catalog suffix
	// (e.g. IPX-535Z) and is preserved. Only the built-in pattern applies this
	// heuristic; a custom regex that explicitly captures an E/Z-suffixed ID is
	// authoritative and must not be overridden.
	if matchType == matchedByBuiltin && allowSuffixStrip {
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

	// Detect part suffix from the rest of the filename
	var num int
	var suffix, patternType, trailingPrefix string
	if normalizedBuiltin {
		num, suffix, patternType, trailingPrefix = DetectPartSuffix(filename[end:], "")
	} else {
		num, suffix, patternType, trailingPrefix = DetectPartSuffix(filename, result.ID)
	}
	result.PartNumber = num
	result.PartSuffix = suffix
	result.MultipartPattern = patternType
	result.TrailingPrefix = trailingPrefix
	// Only mark explicit patterns as multipart immediately.
	// Letter and trailing patterns need directory context validation via ValidateMultipartInDirectory().
	result.IsMultiPart = patternType == PatternExplicit

	return result
}

// MatchString is a helper to extract ID from a string directly
func (m *Matcher) MatchString(s string) string {
	// Custom regexes first see the argument exactly as supplied, preserving
	// extension- and path-anchored configurations. A miss gets one retry
	// against the ASCII video stem before the automated tiers. Filename
	// characters remain unchanged; fullwidth folding is a separate feature.
	raw := s
	s = stripVideoExtension(filepath.Base(s))
	if m.config != nil && m.config.RegexEnabled && m.regexPattern != nil {
		if id := m.matchStringCustomRegex(raw); id != "" {
			return id
		}
		if s != raw && isASCII(raw) {
			if id := m.matchStringCustomRegex(s); id != "" {
				return id
			}
		}
	}

	if m.canineModel != nil {
		return m.matchStringCanine(raw, s)
	}

	if id := m.matchStringBuiltinStem(s, true); id != "" {
		return id
	}
	if parentDir := parentDirName(raw); parentDir != "" {
		return m.matchStringBuiltinStem(parentDir, false)
	}
	return ""
}

func (m *Matcher) matchStringBuiltinStem(s string, allowSuffixStrip bool) string {
	if stripped := releaseSitePrefixRegex.ReplaceAllString(s, ""); stripped != s {
		if id := m.matchStringBuiltinOrContentID(stripped, allowSuffixStrip); id != "" && !builtinQualitySpanRegex.MatchString(id) {
			return id
		}
	}
	return m.matchStringBuiltinOrContentID(s, allowSuffixStrip)
}

func (m *Matcher) matchStringBuiltinOrContentID(s string, allowSuffixStrip bool) string {
	if isCameraWholeFilename(s) {
		return ""
	}
	s = stripTrailingMediaBracketIDs(s)
	if normalized := normalizeFusedRemasterFilename(s, m.builtinPattern); normalized != "" {
		s = normalized
	}
	s = preferBuiltinAfterQuality(s, m.builtinPattern)

	if !rawBuiltinQualityShadowsContentID(s, m.builtinPattern) {
		loc, start, end := findValidBuiltinSubmatch(s, m.builtinPattern)
		if loc != nil {
			id := normalizeBuiltinID(loc, s[start:end])
			if !builtinMatchConflictsWithContentID(s, start, end) && !builtinQualityShadowsContentID(s, id) {
				if loc[8] < 0 {
					if spelling, catalogSuffix := remasterMarkerSpelling(strings.TrimSpace(s[end:])); spelling != "" {
						return id + catalogSuffix + foldRemasterMarker(spelling)
					}
				}
				if allowSuffixStrip {
					if n := len(id); n > 2 && strings.Contains(id, "-") && id[n-2] >= '0' && id[n-2] <= '9' && isStrippableCatalogSuffix(id[n-1]) {
						baseID := id[:n-1]
						_, _, patternType, trailingPrefix := DetectPartSuffix(s[end-1:], "")
						if patternType == PatternLetter && trailingPrefix != "" {
							return baseID
						}
					}
				}
				return id
			}
		}
	}

	if id := matchContentIDShape(s); id != "" {
		return id
	}
	if idText, _ := catalogVerifiedFallbackMatch(s); idText != "" {
		return strings.ToUpper(idText)
	}
	if idText, _ := separatedLabelFallbackMatch(s); idText != "" {
		return idText
	}
	return ""
}

func (m *Matcher) matchStringCanine(raw, stem string) string {
	base := filepath.Base(raw)
	input := base
	stemOffset := 0
	pred := m.canineModel.Predict(input)
	if pred.Code == "" && strings.ContainsAny(raw, `/\`) {
		dir := filepath.Base(filepath.Dir(raw))
		if dir != "" && dir != "." && dir != string(filepath.Separator) {
			dirInput := dir + "/" + base
			if retry := m.canineModel.Predict(dirInput); retry.Code != "" {
				pred = retry
				input = dirInput
				stemOffset = len([]rune(dir)) + 1
			}
		}
	}
	if pred.Code == "" {
		return ""
	}
	id, _, _ := resolveCanineIDAndRemainder(input, stem, stemOffset, pred)
	return id
}

// matchStringCustomRegex applies the user-specified custom regex to s and
// returns the uppercased first capture group, or "" when the regex does not
// produce a usable capture (missing group, non-participating group, or empty
// capture). Raw and ASCII-stem attempts share this contract.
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

// isASCII bounds the added custom-regex stem retry to ASCII inputs.
// Non-ASCII custom expressions retain the baseline raw-input semantics.
func isASCII(s string) bool {
	for i := range s {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// stripVideoExtension returns s with a trailing video extension removed.
func stripVideoExtension(s string) string {
	ext := filepath.Ext(s)
	switch strings.ToLower(ext) {
	case ".mp4", ".mkv", ".avi", ".wmv", ".flv", ".mov", ".m4v", ".webm", ".mpg", ".mpeg", ".m2ts", ".ts":
		return strings.TrimSuffix(s, ext)
	}
	return s
}

// ValidateMultipartInDirectory validates ambiguous multipart patterns
// (letter-based and trailing-number) by checking for sibling files in the same
// directory with the same ID.
//
// Validation rules:
//   - PatternLetter (bare, e.g. "ABW-121-C"): 2+ bare-letter files with the same ID in
//     the same directory, all with distinct part numbers (no duplicate encodes).
//   - PatternLetter (tagged, e.g. "a-4k"): 2+ tagged-letter files with the same ID, all
//     with distinct part numbers; the trailing content must be a digit-first resolution
//     tag (e.g. -4k, -1080p) and is irrelevant to part identity (the letter is the part).
//   - Bare and tagged letter conventions do NOT cross-validate for sibling confirmation,
//     but a confirmed set's part numbers block the other convention to avoid colliding
//     -pt1/-pt2 targets.
//   - PatternTrailing: 2+ trailing-pattern files with the same ID, same directory,
//     AND same TrailingPrefix.
//   - Any letter file not confirmed has PartNumber/PartSuffix cleared.
//   - Letter part numbers must not collide with explicit/trailing-confirmed parts.
//   - A bare-H remaster match demoted to part 8 (see applyRemasterDemotions)
//     survives only when the augmented part set is coherent — the pinned
//     A,B,H shape (parts 1, 2, 8) or a contiguous run 1..N completed by
//     part 8; any other shape fails validation and restores the remaster
//     spelling.
//
// This prevents false positives for:
//   - "ABW-121-C.mp4" where -C means Chinese subtitles, not part 3
//   - "a-4k.mp4" + "a-4k.mkv" (duplicate encodes of the same part)
//   - "a-4k" + "a-1080p" (same part, different quality)
//   - "IPX-535-uncen-1.mp4" alone where -1 is not a part number
//   - "IPX-535-uncen-1.mp4" + "IPX-535-C.mp4" which are different variants, not parts
func ValidateMultipartInDirectory(results []MatchResult) []MatchResult {
	if len(results) == 0 {
		return results
	}

	// Create a copy to avoid modifying input slice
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

// applyRemasterDemotions tentatively rewrites bare-H remaster matches as
// multipart part 8 of the base ID when at least two same-directory
// bare-letter siblings with distinct part numbers corroborate the multipart
// reading. Corroboration is deliberately permissive — any distinct letter
// set qualifies, not only the classic A,B pair — because the bet stays
// provisional: validateMultipartGroups keeps the demotion only when the
// augmented part set is coherent (the pinned A,B,H shape, or a contiguous
// run that part 8 completes), and any other shape rolls back to the
// remaster spelling. Returns the indices that were demoted; callers must
// treat demotion as provisional and roll everything back if a demoted
// result fails validation.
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
		// A single distinct bare-letter sibling (or none) does not
		// corroborate the multipart reading; any distinct set of two or
		// more does, and the group validation layer settles coherence.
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

// coherentDemotedPartSet reports whether an augmented bare-letter part set —
// the corroborating siblings plus the demoted part 8 — is a shape the
// directory can explain. Exactly two shapes qualify: the pinned A,B,H bet
// (parts 1, 2 and 8 — the classic two-part original whose remaster files as
// part 8 of the group), and a contiguous run 1..N that part 8 completes
// (N >= 8; the H file is the genuine eighth part of an eight-or-more-part
// original). Every other shape — a three-or-more-part original whose part 8
// cannot exist, a gapped or offset run — is incoherent: the group must not
// confirm, the demotion rolls back, and the remaster spelling survives.
func coherentDemotedPartSet(countByPart map[int]int) bool {
	if len(countByPart) == 3 {
		_, hasA := countByPart[1]
		_, hasB := countByPart[2]
		_, hasH := countByPart[8]
		return hasA && hasB && hasH
	}
	// A contiguous run 1..N with N == len(countByPart): every part from 1
	// through N is present. Part 8 is always in the set (the demotion put
	// it there), so a passing run always includes part 8.
	n := len(countByPart)
	for p := 1; p <= n; p++ {
		if _, ok := countByPart[p]; !ok {
			return false
		}
	}
	return true
}

// demotedIdx carries the indices applyRemasterDemotions tentatively
// rewrote; a letter set containing one of them confirms only when the
// augmented part set is coherent (see coherentDemotedPartSet).
func validateMultipartGroups(validated []MatchResult, demotedIdx map[int]bool) {
	// Group by (directory, movieID)
	groups := make(map[dirIDKey][]int)

	for i, r := range validated {
		key := dirIDKey{dir: filepath.Dir(r.File.Path), id: r.ID}
		groups[key] = append(groups[key], i)
	}

	for _, indices := range groups {
		if len(indices) < 2 {
			continue
		}

		// Validate trailing patterns first: group by prefix, 2+ with the same prefix
		// confirm as multipart. Doing this before the letter check lets the letter
		// overlap guard see already-confirmed trailing part numbers.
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

		// Validate letter patterns. The part identity is the LETTER (A/B/C...), not any
		// trailing quality tag: two files are the same part iff they share the same letter;
		// different letters are different parts. Bare letters (no trailing content, e.g.
		// "ABW-121-C") and tagged letters (trailing content, e.g. "a-4k") are separate
		// conventions and do NOT cross-validate for sibling confirmation — a bare subtitle
		// marker like -C must not be pulled into multipart by a tagged sibling. Within a
		// convention, confirm the set as multipart only when every letter occurs exactly once
		// (no duplicate encodes, e.g. a-4k.mp4 + a-4k.mkv or A/A/B) AND no part number
		// collides with a part already confirmed by explicit or trailing patterns or by the
		// OTHER letter convention (both would render the same -pt1/-pt2 targets). Trailing
		// content (e.g. -4k vs -1080p) is irrelevant to part identity, so a-4k + b-1080p
		// confirm as parts 1 and 2. Files not confirmed have their letter-part fields cleared
		// so a lone unconfirmed file does not render part metadata.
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
			// A stripped E/Z catalog suffix is a genuine part letter only when it has a
			// non-stripped sibling to confirm with (e.g. d-4k + e-4k). When ALL candidates
			// are stripped (e.g. E-4k + Z-4k, distinct catalog IDs), none are genuine parts;
			// exclude the whole group so they restore their original catalog IDs.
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
			// Reject if any part number was already confirmed by the other letter convention
			// (bare vs tagged), since both would render the same -pt1/-pt2 targets.
			for pn := range countByPart {
				if _, ok := confirmedLetterParts[pn]; ok {
					return
				}
			}
			// A set carrying a demoted part-8 entry confirms only when the
			// augmented part set is coherent; an incoherent set does not
			// confirm, so the demotion rolls back to the remaster spelling
			// (the caller restores the original results and revalidates).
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
