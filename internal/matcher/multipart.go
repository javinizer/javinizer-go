package matcher

import (
	"regexp"
	"strconv"
	"strings"
)

const (
	partPrefixSep        = `[-_.\s\]})】]+`
	partPrefixBracketTag = `(?:\[[^\]]*\]|\([^)]*\)|\{[^}]*\}|【[^】]*】)`
	partPrefixReleaseTag = `(?:` +
		`c|uc|u|ch|chs|cht|sub|subs|subbed|nosub|engsub|chsub|cnsub|jpsub|hardsub|softsub|` +
		`un|uncen|uncensored|leaked|leak|decensored|hack|hacked|` +
		`\d{3,4}[pi]|480|720|1080|1440|2160|[248]k|sd|hd|fhd|uhd|qhd|hdr\d*|sdr|vr|3d|sbs|\d{2,3}fps|hq|lq|` +
		`[hx]\.?26[456]|hevc|avc|av1|vp9|xvid|divx|aac|ac3|eac3|dts|flac|mp4|mkv|avi|wmv|mov|` +
		`web(?:[-_.]?(?:dl|rip))?|(?:bd|br|dvd)rip|bluray|remux|hdtv|(?:8|10|12)bit` +
		`)`
	partPrefixPattern = `(?:` + partPrefixSep + `|` + partPrefixBracketTag + `|` + partPrefixReleaseTag + `(?:` + partPrefixSep + `|` + partPrefixBracketTag + `))*`
)

var (
	reNumericPart         = regexp.MustCompile(`(?i)^` + partPrefixPattern + `(pt|part)[-_.\s]?(\d{1,2})(?:$|[-_.\s[\]({【])`)
	rePlainNumber         = regexp.MustCompile(`^[-_.\s]?(\d{1,2})$`)
	reDiscPart            = regexp.MustCompile(`(?i)^` + partPrefixPattern + `(cd|disc|disk|vol)[-_.\s]?(\d{1,2})(?:$|[-_.\s[\]({【])`)
	reLetterOnlyRemainder = regexp.MustCompile(`(?i)^\s*[-_.\s]?([a-z])\s*$`)
	reLetterWithTrailing  = regexp.MustCompile(`(?i)^\s*[-_.\s]?([a-z])[-_.\s]+\[?(?:\d{3,}|\d[a-z0-9]*[a-z][a-z0-9]*)\]?[a-z0-9]*(?:[-_.\s]+\[?[a-z0-9]+\]?)*\s*$`)
	reTrailingPartNumber  = regexp.MustCompile(`[-_.](\d{1,2})$`)
)

// Pattern type constants for multipart detection
const (
	PatternExplicit = "explicit"
	PatternLetter   = "letter"
	PatternTrailing = "trailing"
	PatternNone     = ""
)

// DetectPartSuffix parses the portion of filename after the first occurrence of id and returns (number, suffix, patternType, trailingPrefix) where.
func DetectPartSuffix(nameWithoutExt, id string) (int, string, string, string) {
	lowerName := strings.ToLower(nameWithoutExt)
	lowerID := strings.ToLower(id)
	idx := strings.Index(lowerName, lowerID)

	remainder := nameWithoutExt
	if idx >= 0 {
		remainder = nameWithoutExt[idx+len(id):]
	}

	trimmed := strings.TrimSpace(remainder)

	if m := reNumericPart.FindStringSubmatch(trimmed); len(m) == 3 {
		token := strings.ToLower(m[1])
		numStr := m[2]
		if n, err := strconv.Atoi(numStr); err == nil && n > 0 {
			return n, "-" + token + numStr, PatternExplicit, ""
		}
	}

	if m := rePlainNumber.FindStringSubmatch(trimmed); len(m) == 2 {
		numStr := m[1]
		if n, err := strconv.Atoi(numStr); err == nil && n > 0 {
			return n, "-" + numStr, PatternExplicit, ""
		}
	}

	if m := reDiscPart.FindStringSubmatch(trimmed); len(m) == 3 {
		token := strings.ToLower(m[1])
		numStr := m[2]
		if n, err := strconv.Atoi(numStr); err == nil && n > 0 {
			return n, "-" + token + numStr, PatternExplicit, ""
		}
	}

	if m := reLetterOnlyRemainder.FindStringSubmatch(trimmed); len(m) == 2 {
		if n, suf, ok := letterPart(m[1]); ok {
			return n, suf, PatternLetter, ""
		}
	}

	if idx := reLetterWithTrailing.FindStringSubmatchIndex(trimmed); idx != nil {
		if n, suf, ok := letterPart(trimmed[idx[2]:idx[3]]); ok {
			return n, suf, PatternLetter, trimmed[idx[3]:]
		}
	}

	if m := reTrailingPartNumber.FindStringSubmatch(trimmed); len(m) == 2 {
		numStr := m[1]
		if n, err := strconv.Atoi(numStr); err == nil && n > 0 {
			prefix := trimmed[:len(trimmed)-len(m[0])]
			return n, "-" + numStr, PatternTrailing, prefix
		}
	}

	return 0, "", PatternNone, ""
}

func letterPart(letter string) (int, string, bool) {
	upper := strings.ToUpper(letter)
	n := int(upper[0]-'A') + 1
	if n < 1 || n > 26 {
		return 0, "", false
	}
	return n, "-" + upper, true
}
