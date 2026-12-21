package matcher

import (
	"regexp"
	"strings"

	"github.com/javinizer/javinizer-go/internal/r18devdump"
)

// tagDelimiterClass is the bounded non-alphanumeric delimiter set for marker-tail boundaries
// and content-id remainders (ASCII separators, braces, and explicit CJK brackets).
// Kept tighter than \W so trailing letters like ABC-123-HDA do not split off a marker.
const tagDelimiterClass = `[-_.\s[\](){}【】「」『』《》〈〉〔〕]`

// codecProfileHeadAlternation and codecProfileWordAlternation define separated audio codec-profile
// compounds shared by trailingQualityTagRegex and compoundCodecProfileTagPrefixRegex.
const (
	codecProfileHeadAlternation = `dts|aac|ac3|eac3|truehd|dd|ddp`
	codecProfileWordAlternation = `hd|ma|x|lc|he|ex|hra|sbr|atmos`
	// fusedCodecProfileHeadAlternation omits dd because fused compounds (ddex, ddma, ddxx)
	// collide with real r18.dev content-id series prefixes.
	fusedCodecProfileHeadAlternation = `dts|aac|ac3|eac3|truehd|ddp`
	// streamingPlatformTagPrefixAlternation enumerates streaming platforms scene names fuse onto WEB-DL
	// (e.g. NFWEB-DL1080P); kept explicit so unrelated series-word prefixes are never stripped.
	streamingPlatformTagPrefixAlternation = `nf|amzn|atvp|disney|dsnp|dspn|hbo|hmax|hulu|max|pmax`
)

var (
	// fusedRemasterRegex matches compact remaster markers with optional fused part labels (including vol).
	fusedRemasterRegex = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(t28|[a-z]+)((?:\d{1,3}|\d{6}))([ez]?)(hd|ai|h)(?:(cd|disc|disk|pt|part|vol)(\d{1,2}))?(?:$|` + tagDelimiterClass + `)`)
	// separatedRemasterRegex allows a separator on either side of an E/Z catalog suffix
	// (e.g. IPX-535-Z-HD) to match scraper-side separator-stripped identity parsing.
	separatedRemasterRegex = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(t28|[a-z]+)[._\s]+(\d{1,6})(?:[-._\s]?([ez]))?[-._\s]?(hd|ai|h)(?:(cd|disc|disk|pt|part|vol)(\d{1,2}))?(?:$|` + tagDelimiterClass + `)`)
	// fusedLongNumberRemasterRegex matches compact non-zero-padded 4–5 digit display numbers on 3+-letter
	// series (e.g. ABC1234HD), leaving zero-padded raw CIDs, 1–2 letter prefixes, and t28 on legacy paths.
	fusedLongNumberRemasterRegex = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])([a-z]{3,})((?:[1-9]\d{3,4}))([ez]?)(hd|ai|h)(?:(cd|disc|disk|pt|part|vol)(\d{1,2}))?(?:$|` + tagDelimiterClass + `)`)
	// reRemasterRemainder accepts an optional E/Z catalog suffix with separators on either side
	// so hyphenated forms like IPX-535-Z-HD fold cleanly onto the captured base ID.
	reRemasterRemainder    = regexp.MustCompile(`(?i)^[-._\s]?(?:([ez])[-._\s]?)?(HD|AI|H)(?:(cd|disc|disk|pt|part|vol)\d{1,2})?(?:$|` + tagDelimiterClass + `)`)
	remasterCodecTailRegex = regexp.MustCompile(`(?i)^[-_.\s]?\d{3}(?:\D|$)`)
	contentIDShapeRegex    = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])((?:\d+(?:t28|[A-Za-z]+)\d+(?:(?:re|jo)\d{2}|(?:re|so|r|sp|t)?[db]od[r]?|(?:sp|br|b)?tk\d?|[A-Za-z]{0,3})|(?:t28|[A-Za-z]+)\d{4,5}(?:(?:re|jo)\d{2}|(?:re|so|r|sp|t)?[db]od[r]?|(?:sp|br|b)?tk\d?|[A-Za-z]{0,3})))(?:` + tagDelimiterClass + `(.*)$|(?:cd|disc|disk|pt|part|vol)\d{1,2}$|$)`)
	trailingCatalogIDRegex = regexp.MustCompile(`(?i)(?:fc2(?:[-_. ]*ppv)?[-_. ]*\d{5,10}\b|[a-z]{1,}-(?:\d{2}|[0-3689]\d\d|4[0-79]\d|48[1-9]|5[0-689]\d|57[0-57-9]|7[0-13-9]\d|72[1-9])\b|[a-z]{1,}-\d{6,}\b|[a-z]{1,}-\d{1,6}[-._\s]?(?:hd|ai|h)\b|t28-\d{1,}\b|[hn]_\d+[a-z]+\d+|\b[a-z]+\d{4,5}[a-z]{0,3}\b|\b\d+[a-z]{2,}\d+[a-z]{0,3}\b|\b(?:t28|[a-z]{1,})[-._\s]\d{1,6}[-._\s]?(?:hd|ai|h)\b|\b[a-z]{2,6}\d{1,6}\b|\b[a-z](?:\d{5}|\d{4}|[013-9]\d\d|2(?:[013-9]\d|4\d|6[0-36-9]))\b)`)
	// trailingQualityTagRegex matches codec, color/transfer, audio-rate, source, streaming-platform,
	// codec-profile, and resolution quality tags that would otherwise match catalog-ID patterns.
	// Bounds keep real r18.dev series distinct: 3–4 digits for color/audio/source/profile rates,
	// required rip qualifier on bd/br/dvd (bare BD1080/DVD480 stay IDs), no bare hd head,
	// no fused dd* codec-profile head (ddex/ddma/ddxx are real series), and leading word boundaries.
	trailingQualityTagRegex = regexp.MustCompile(`(?i)\b(?:[hx]26[3-9](?:(?:8|10|12)bit)?|hi(?:10p?|444(?:pp)?)|ma(?:8|10|12)p|avc\d*|aac\d*|hevc\d*|vvc\d*|ac3|dts|flac|opus|truehd|vc1|av1|mp[34]|ddp\d*|eac3|divx\d*|xvid\d*|prores\d*|yuv\d*|rgb\d*|p0(?:10|16)|mpeg\d*|vp\d+|fhd\d{3,4}[pi]?|uhd\d{3,4}[pi]?|hdtv|hdr\d*|bt2020|bt709|rec709|smpte\d+|pq\d+|st2084|hlg\d*|ycbcr\d*|(?:bt|rec|st|smpte)[. ]?[1-9]\d{2,3}|(?:l?pcm|dts|flac|opus|e?ac3|truehd)[. ]?\d{3,4}|\d+(?:bit|point)\d+|(?:(?:` + streamingPlatformTagPrefixAlternation + `)?web(?:[-_. ]?(?:dl(?:rip)?|rip))?|remux|bluray|(?:bd|br|dvd)[-_. ]?rip)\d{3,4}[pi]?|` + `(?:` + codecProfileHeadAlternation + `)[-_. ](?:` + codecProfileWordAlternation + `)(?:[-_. ]?(?:` + codecProfileWordAlternation + `))*\d{3,4}|(?:` + fusedCodecProfileHeadAlternation + `)(?:` + codecProfileWordAlternation + `)+\d{3,4})\b`)
	// compoundSourceTagPrefixRegex matches a leading source-tag prefix (optionally platform-prefixed web,
	// bd, br, or dvd plus one separator) so quality vetoing spans split tokens like WEB-DL2160.
	compoundSourceTagPrefixRegex = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])((?:` + streamingPlatformTagPrefixAlternation + `)?web|bd|br|dvd)[-_. ]$`)
	// compoundCodecProfileTagPrefixRegex matches a leading audio codec-profile prefix plus one separator
	// so quality vetoing spans split tokens like DTS-HD192 or DTS-HD MA768.
	compoundCodecProfileTagPrefixRegex = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(` + codecProfileHeadAlternation + `)(?:[-_. ](?:` + codecProfileWordAlternation + `))*[-_. ]$`)
	trailingResolutionCatalogIDRegex   = regexp.MustCompile(`(?i)\b[a-z]+-(?:144|240|288|360|432|480|540|576|720|1080|2160)\b`)
	trailingResolutionQualityTagRegex  = regexp.MustCompile(`(?i)^(?:fhd|uhd|hd)-(?:144|240|288|360|432|480|540|576|720|1080|2160)$`)
	// qualitySeriesNumberRegex identifies quality-word phrases (FHD-1080, UHD-3840) whose remaster
	// marker should transfer to a trailing plain hyphenated catalog ID.
	qualitySeriesNumberRegex = regexp.MustCompile(`(?i)^(?:fhd|uhd|hd|sd)-\d{3,4}$`)
	// trailingQualitySeriesRegex vetoes trailing quality-word tokens behind a quality phrase.
	trailingQualitySeriesRegex = regexp.MustCompile(`(?i)^(?:fhd|uhd|hd|sd)-`)
	// trailingPlainHyphenatedIDRegex matches 1-, 4-, or 5-digit hyphenated IDs excluded from the main trailing grammar.
	trailingPlainHyphenatedIDRegex = regexp.MustCompile(`(?i)[a-z]{1,}-(?:\d|\d{4,5})\b`)
	remasterPartLabelRegex         = regexp.MustCompile(`(?i)\b(?:part|pt|disc|vol|cd)-?\d{1,2}\b`)
	resolutionTokenRegex           = regexp.MustCompile(`(?i)^\d{3,4}x\d{3,4}$`)
	resolutionTailRegex            = regexp.MustCompile(`(?i)^[-_.\s]?(?:\d{3,4}[pi]|\d{3,4}x\d{3,4}|(?:144|240|288|360|432|480|540|576|720))(?:\D|$)`)
	framerateTokenRegex            = regexp.MustCompile(`(?i)^(?:\d{3,4}[pi](?:\d{2,3})?|[248]k\d{2,3})$`)
	remasterMarkerTailRegex        = regexp.MustCompile(`(?i)(?:ez)?(?:hd|ai|h)$`)
	explicitMarkerTailRegex        = regexp.MustCompile(`(?i)(?:ez)?(?:hd|ai)$`)
	rawTokenRegex                  = regexp.MustCompile(`[A-Za-z0-9]+`)
	fusedPartLabelTailRegex        = regexp.MustCompile(`(?i)(?:cd|disc|disk|pt|part|vol)\d{1,2}$`)
	strongRawTokenRegex            = regexp.MustCompile(`(?i)^(?:\d+(?:t28|[A-Za-z]+)\d+(?:(?:re|jo)\d{2}|(?:re|so|r|sp|t)?[db]od[r]?|(?:sp|br|b)?tk\d?|[A-Za-z]{0,3})|(?:t28|[A-Za-z]+)\d{4,5}[ez]?(?:hd|ai|h))$`)
	zeroPaddedRawTokenRegex        = regexp.MustCompile(`(?i)^(?:t28|[a-z]+)0\d{3,4}[a-z]{0,3}$`)
	weakWordYearRegex              = regexp.MustCompile(`(?i)^[a-z]{4,}\d{4,5}[a-z]{0,3}$`)
	weakContentIDWordYearRegex     = regexp.MustCompile(`(?i)^(?:[a-z]{4,}(?:199\d|20[0-3]\d)[a-z]{0,3}|(?:bdrip|brrip|dvdrip|dtshd|webdl|webrip|bluray|remux)\d{4,5}[a-z]{0,3})$`)
	bareWordYearRegex              = regexp.MustCompile(`(?i)^([a-z]{4,})(?:199\d|20[0-3]\d)$`)
	cameraFilenameTokenRegex       = regexp.MustCompile(`(?i)^(?:gopr\d{4}|g[hpvx]\d{6}|mah\d{5}|m2u\d{5}|dsc[0nf]\d{4}|movi\d{4}|pana\d{4}|clip\d{4}|file\d{4}|cam\d{5}|insta360|c0\d{3}|ep\d{2,4}|\d{1,2}x\d{2}|(?:vid|img|mov|pxl)-(?:19|20)\d{6})$`)
	whatsappFilenameRegex          = regexp.MustCompile(`(?i)^(?:vid|img)-\d{8}-wa\d{4}(?:$|[^a-z0-9])`)
	trailingBracketCRC32Regex      = regexp.MustCompile(`^(.+?[\s._\])])(?:\[[0-9A-F]{8}\]|\([0-9A-F]{8}\))\s*$`)
	trailingBracketYouTubeRegex    = regexp.MustCompile(`^(.+?[\s._\])])\[([A-Za-z0-9_-]{11})\]\s*$`)
	domainTLDParentPrefixRegex     = regexp.MustCompile(`(?i)[a-z0-9-]+\.$`)
	domainTLDPartRegex             = regexp.MustCompile(`(?i)^(?:com|net|org|cc|tv|la|me|xyz|top|vip|info|club)-\d{1,2}$`)
	shortDateHyphenRegex           = regexp.MustCompile(`^\d{2}-(?:19|20)\d{2}$`)
	shortDateLeadPrefixRegex       = regexp.MustCompile(`(?:\d{2,4}-)$`)
	subPrefixHyphenSplitRegex      = regexp.MustCompile(`(?i)^([a-z0-9]+)-([a-z]{1,3})(\d{2,}[a-z0-9-]*)$`)
	digitEndCodecLabelRegex        = regexp.MustCompile(`(?i)^(?:mp4|ac3|av1|vp9|vc1)-`)
	tokyoHotSubPrefixRegex         = regexp.MustCompile(`(?i)^(?:tokyohot|hot)-[a-z]\d{3,5}$`)
	fc2DigitsRegex                 = regexp.MustCompile(`\d{5,10}$`)
	heyzoDigitsRegex               = regexp.MustCompile(`\d{4}$`)
	t2838SeparatedRegex            = regexp.MustCompile(`(?i)^t[-_. ](28|38)[-_. ](\d{3,4}.*)$`)
	numPrefixSeparatedRegex        = regexp.MustCompile(`(?i)^(\d{3})[-_. ]?([a-z]{2,6})[-_. ](\d{3,5}.*)$`)
	giriDatedRegex                 = regexp.MustCompile(`(?i)^1000[-_. ]?giri[-_. ](\d{6})[-_. ]([a-z0-9]+)$`)
	studioPrefixDatedRegex         = regexp.MustCompile(`(?i)^(` + uncensoredStudioPattern + `)[-_. ](\d{6})[-_. ](\d{2,3})$`)
	studioSuffixDatedRegex         = regexp.MustCompile(`(?i)^(\d{6})[-_. ](\d{2,3})[-_. ](` + uncensoredStudioPattern + `)$`)
	bareSpaceDatedRegex            = regexp.MustCompile(`^(\d{6}) (\d{2,3})$`)
	separatedLabelCandidateRegex   = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(([a-z]{2,6})[ ._](\d{2,5}))(?:$|[^a-z0-9])`)
	yearFourDigitRegex             = regexp.MustCompile(`^(?:19\d{2}|20[0-3]\d)$`)
	separatedResolutionPrefixes    = map[string]bool{
		"144": true, "240": true, "288": true, "360": true, "432": true,
		"480": true, "540": true, "576": true, "720": true,
	}
	separatedStopwords = map[string]bool{
		"fhd": true, "uhd": true, "hd": true, "sd": true, "hdr": true, "sdr": true,
		"web": true, "dl": true, "rip": true, "bdrip": true, "dvdrip": true,
		"webrip": true, "remux": true, "bluray": true, "hdtv": true, "x264": true,
		"x265": true, "h264": true, "h265": true, "hevc": true, "avc": true,
		"vvc": true, "av1": true, "vp9": true, "aac": true, "ac3": true,
		"eac3": true, "dts": true, "flac": true, "opus": true, "pcm": true,
		"lpcm": true, "truehd": true, "ddp": true, "xvid": true, "divx": true,
		"prores": true, "bt": true, "rec": true, "st": true, "smpte": true,
		"img": true, "vid": true, "mov": true, "dsc": true, "pxl": true,
		"dji": true, "mvi": true, "obs": true, "gopr": true, "cam": true,
		"sam": true, "dcim": true, "shot": true,
		"part": true, "pt": true, "cd": true, "disc": true, "disk": true,
		"vol": true, "ep": true, "episode": true, "season": true, "ch": true,
		"scene": true, "take": true, "roll": true, "clip": true, "track": true,
		"no": true, "num": true, "issue": true, "bug": true, "ver": true,
		"rev": true, "day": true, "week": true, "month": true, "year": true,
		"hour": true, "min": true, "sec": true, "fps": true, "bit": true,
		"hero": true, "pro": true, "max": true, "plus": true, "ultra": true,
		"mini": true, "air": true, "live": true, "demo": true, "test": true,
		"sample": true, "trail": true, "bonus": true, "final": true, "movie": true,
		"video": true, "audio": true, "film": true, "show": true, "series": true,
		"backup": true, "export": true, "render": true, "replay": true,
		"screen": true, "zoom": true, "teams": true, "phone": true, "iphone": true,
		"sony": true, "gopro": true, "canon": true, "nikon": true, "fuji": true,
		"pixel": true, "ufc": true, "nba": true, "nfl": true, "nhl": true,
		"mlb": true, "fifa": true, "uefa": true, "gp": true, "wwdc": true,
		"gdc": true, "ted": true, "matrix": true, "dune": true, "avatar": true,
		"tokyo": true, "kyoto": true, "osaka": true, "paris": true, "london": true,
		"summer": true, "winter": true, "spring": true, "autumn": true, "fall": true,
		"best": true, "title": true, "story": true, "intro": true, "recap": true,
		"raw": true, "full": true, "cut": true, "edit": true, "mix": true,
		"dub": true, "sub": true, "subs": true, "eng": true, "jpn": true,
		"kor": true, "chn": true, "the": true, "and": true, "for": true,
		"with": true, "from": true, "this": true, "that": true, "into": true,
		"over": true, "page": true, "line": true, "item": true, "unit": true,
		"step": true, "code": true, "pass": true, "play": true, "game": true,
		"mode": true, "type": true, "kind": true, "form": true, "size": true,
		"rate": true, "time": true, "date": true, "home": true, "work": true,
		"life": true, "love": true, "club": true, "room": true, "city": true,
		"park": true, "lake": true, "star": true, "wars": true, "trek": true,
		"one": true, "two": true, "six": true, "ten": true, "piece": true,
		"dvd": true, "bd": true, "br": true, "mp": true, "av": true, "tv": true,
		"at": true, "in": true, "on": true, "to": true, "of": true, "by": true,
		"as": true, "is": true, "it": true, "or": true, "an": true, "up": true,
		"go": true, "do": true, "my": true, "we": true, "he": true, "me": true,
		"us": true, "be": true, "so": true, "if": true,
		"rfc": true, "iso": true, "ieee": true, "http": true, "https": true,
		"sha": true, "aes": true, "rsa": true, "cuda": true, "rtx": true,
		"gtx": true, "rx": true, "cpu": true, "gpu": true, "ddr": true,
		"usb": true, "hdmi": true, "wifi": true, "pcie": true, "utf": true,
		"pr": true, "mr": true, "api": true, "sdk": true, "cli": true,
		"sql": true, "thx": true, "area": true, "class": true,
	}
	catalogFallbackCandidateRegex = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(([a-z]{2,6})\d{2}[a-z]?|([a-z]{2,6})\d{3,5}[bdegrstxz]|([a-z]{7,12})\d{3,4}[a-z]?|([a-z]{4,8})_0\d{3,4})(?:$|[^a-z0-9])`)
	subPrefixStopwords            = map[string]bool{
		"dl": true, "hd": true, "lc": true, "pt": true, "cd": true, "ep": true,
		"rip": true, "sub": true, "raw": true, "vol": true, "dvd": true,
		"fhd": true, "uhd": true, "hdr": true, "sdr": true, "web": true,
		"aac": true, "dts": true, "pcm": true, "avc": true, "bit": true, "fps": true,
	}
	catalogTwoDigitStopwords = map[string]bool{
		"pt": true, "cd": true, "ep": true, "no": true, "ch": true, "vol": true,
		"mp": true, "av": true, "vp": true, "ac": true, "dd": true, "hi": true,
		"hd": true, "sd": true, "id": true, "tv": true, "hr": true, "vr": true,
		"bd": true, "br": true, "dvd": true,
		"day": true, "roll": true, "take": true, "hero": true, "part": true,
		"disc": true, "disk": true, "clip": true, "file": true, "test": true,
		"live": true, "demo": true, "cam": true, "bit": true, "fps": true,
		"crf": true, "aac": true, "dts": true, "hdr": true, "sdr": true,
		"ddp": true, "hevc": true, "xvid": true, "divx": true, "opus": true,
		"flac": true, "lpcm": true, "pcm": true, "rgb": true, "yuv": true,
		"season": true, "scene": true, "track": true, "chapter": true,
		"series": true, "movie": true, "video": true, "audio": true,
		"sample": true, "trail": true, "bonus": true, "final": true,
		"ver": true, "rev": true, "img": true, "vid": true, "mov": true,
		"dsc": true, "pxl": true, "dji": true, "mvi": true, "gopr": true,
	}
	// weakWordYearSeriesRegex captures the leading series letters of a weak word-year ID.
	weakWordYearSeriesRegex = regexp.MustCompile(`(?i)^[a-z]+`)
)

func builtinMatchConflictsWithContentID(s string, matchStart, matchEnd int) bool {
	start, end, ok := contentIDCandidate(s)
	if !ok {
		return false
	}
	if matchStart <= start && matchEnd >= end {
		return false
	}
	if matchStart < end && matchEnd > start {
		return true
	}
	return !strings.ContainsAny(s[matchStart:matchEnd], "-_")
}

func isStrippableCatalogSuffix(b byte) bool {
	switch b {
	case 'E', 'Z', 'R', 'S', 'T', 'V', 'X':
		return true
	}
	return false
}

func isCameraWholeFilename(s string) bool {
	return whatsappFilenameRegex.MatchString(strings.TrimSpace(s))
}

func isMixedCaseToken(s string) bool {
	hasUpper, hasLower := false, false
	for i := range s {
		if s[i] >= 'A' && s[i] <= 'Z' {
			hasUpper = true
		} else if s[i] >= 'a' && s[i] <= 'z' {
			hasLower = true
		}
	}
	return hasUpper && hasLower
}

func stripTrailingMediaBracketIDs(s string) string {
	if loc := trailingBracketCRC32Regex.FindStringSubmatchIndex(s); loc != nil {
		return strings.TrimSpace(s[:loc[3]])
	}
	if loc := trailingBracketYouTubeRegex.FindStringSubmatchIndex(s); loc != nil && isMixedCaseToken(s[loc[4]:loc[5]]) {
		return strings.TrimSpace(s[:loc[3]])
	}
	return s
}

func rawBuiltinQualityShadowsContentID(s string, pattern *regexp.Regexp) bool {
	first := pattern.FindStringSubmatchIndex(s)
	if first == nil {
		return false
	}
	firstStart, firstEnd := builtinCaptureRange(first)
	if !builtinQualitySpanRegex.MatchString(trailingCandidateVetoSpan(s, []int{firstStart, firstEnd})) {
		return false
	}
	idText, _ := contentIDPrefixMatch(s)
	return idText != ""
}

func isKnownCatalogSeries(id string) bool {
	_, ok := r18devdump.ContentIDPrefixLookup[strings.ToLower(weakWordYearSeriesRegex.FindString(id))]
	return ok
}

func vetoBuiltinCandidate(s string, start, end int) (int, bool) {
	cand := s[start:end]
	if builtinQualitySpanRegex.MatchString(trailingCandidateVetoSpan(s, []int{start, end})) {
		return end, true
	}
	if trailingResolutionQualityTagRegex.MatchString(cand) && end < len(s) && (s[end] == 'p' || s[end] == 'P' || s[end] == 'i' || s[end] == 'I') {
		return end + 1, true
	}
	if cameraFilenameTokenRegex.MatchString(cand) {
		return end, true
	}
	if digitEndCodecLabelRegex.MatchString(cand) {
		return end, true
	}
	if tokyoHotSubPrefixRegex.MatchString(cand) {
		dash := strings.IndexByte(cand, '-')
		return start + dash + 1, true
	}
	if m := bareSpaceDatedRegex.FindStringSubmatch(cand); m != nil {
		if !isValidMMDDYY(m[1]) {
			return end, true
		}
	}
	if m := numPrefixSeparatedRegex.FindStringSubmatch(cand); m != nil {
		if cand[3] == '-' || cand[3] == '_' || cand[3] == '.' || cand[3] == ' ' {
			if separatedStopwords[strings.ToLower(m[2])] && !isKnownNumericPrefixSeries(m[1], m[2]) {
				return end, true
			}
			if separatedResolutionPrefixes[m[1]] {
				return start + 4, true
			}
		}
	}
	if domainTLDPartRegex.MatchString(cand) && domainTLDParentPrefixRegex.MatchString(s[:start]) {
		return end, true
	}
	if shortDateHyphenRegex.MatchString(cand) || (len(cand) >= 6 && cand[2] == '-' && cand[0] >= '0' && cand[0] <= '9' && cand[1] >= '0' && cand[1] <= '9' && shortDateLeadPrefixRegex.MatchString(s[:start])) {
		return end, true
	}
	if m := bareWordYearRegex.FindStringSubmatch(cand); m != nil {
		if m[1] != strings.ToUpper(m[1]) {
			if _, ok := r18devdump.ContentIDPrefixLookup[strings.ToLower(m[1])]; !ok {
				return end, true
			}
		}
	}
	if m := subPrefixHyphenSplitRegex.FindStringSubmatch(cand); m != nil {
		sub := strings.ToLower(m[2])
		right := m[2] + m[3]
		if subPrefixStopwords[sub] || builtinQualitySpanRegex.MatchString(right) || isResolutionToken(right) {
			dash := strings.IndexByte(cand, '-')
			return start + dash + 1, true
		}
	}
	return 0, false
}

func isKnownNumericPrefixSeries(prefix, series string) bool {
	for _, p := range r18devdump.ContentIDPrefixLookup[strings.ToLower(series)] {
		if p == prefix {
			return true
		}
	}
	return false
}

func isValidMMDDYY(s string) bool {
	mm := int(s[0]-'0')*10 + int(s[1]-'0')
	dd := int(s[2]-'0')*10 + int(s[3]-'0')
	return mm >= 1 && mm <= 12 && dd >= 1 && dd <= 31
}

func studioUsesUnderscoreDateSep(studio string) bool {
	low := strings.ToLower(studio)
	return strings.HasPrefix(low, "1pon") || strings.HasPrefix(low, "10mu") ||
		strings.HasPrefix(low, "paco") || strings.HasPrefix(low, "mura")
}

func normalizeBuiltinID(loc []int, raw string) string {
	upper := strings.ToUpper(raw)
	switch {
	case loc[4] >= 0:
		return "FC2-PPV-" + fc2DigitsRegex.FindString(upper)
	case loc[6] >= 0:
		return "HEYZO-" + heyzoDigitsRegex.FindString(upper)
	case loc[8] >= 0:
		if m := giriDatedRegex.FindStringSubmatch(upper); m != nil {
			return "1000GIRI-" + m[1] + "-" + m[2]
		}
		if strings.ContainsAny(raw, " .") {
			if m := studioPrefixDatedRegex.FindStringSubmatch(upper); m != nil {
				sep := "-"
				if studioUsesUnderscoreDateSep(m[1]) {
					sep = "_"
				}
				return m[1] + "-" + m[2] + sep + m[3]
			}
			if m := studioSuffixDatedRegex.FindStringSubmatch(upper); m != nil {
				sep := "-"
				if studioUsesUnderscoreDateSep(m[3]) {
					sep = "_"
				}
				return m[1] + sep + m[2] + "-" + m[3]
			}
			if m := bareSpaceDatedRegex.FindStringSubmatch(upper); m != nil {
				return m[1] + "-" + m[2]
			}
		}
		if m := studioSuffixDatedRegex.FindStringSubmatch(upper); m != nil {
			if raw[len(m[1])+1+len(m[2])] == '_' {
				sep := string(raw[len(m[1])])
				return m[1] + sep + m[2] + "-" + m[3]
			}
		}
		return upper
	case loc[10] >= 0 || loc[12] >= 0:
		m := t2838SeparatedRegex.FindStringSubmatch(upper)
		return "T" + m[1] + "-" + m[2]
	case loc[14] >= 0 || loc[16] >= 0:
		m := numPrefixSeparatedRegex.FindStringSubmatch(upper)
		return m[1] + m[2] + "-" + m[3]
	default:
		return upper
	}
}

func separatedLabelFallbackMatch(s string) (string, string) {
	for _, loc := range separatedLabelCandidateRegex.FindAllStringSubmatchIndex(s, -1) {
		start, end := loc[2], loc[3]
		cand := s[start:end]
		if builtinQualitySpanRegex.MatchString(trailingCandidateVetoSpan(s, []int{start, end})) ||
			isResolutionToken(cand) || cameraFilenameTokenRegex.MatchString(cand) {
			continue
		}
		rawSeries := s[loc[4]:loc[5]]
		lowSeries := strings.ToLower(rawSeries)
		num := s[loc[6]:loc[7]]
		if separatedStopwords[lowSeries] || yearFourDigitRegex.MatchString(num) {
			continue
		}
		_, inLookup := r18devdump.ContentIDPrefixLookup[lowSeries]
		isAllUpper := rawSeries == strings.ToUpper(rawSeries)
		if !inLookup && !isAllUpper {
			continue
		}
		if len(num) == 2 && len(rawSeries) > 4 {
			continue
		}
		return strings.ToUpper(rawSeries) + "-" + num, strings.TrimSpace(s[end:])
	}
	return "", ""
}

func catalogVerifiedFallbackMatch(s string) (string, string) {
	for _, loc := range catalogFallbackCandidateRegex.FindAllStringSubmatchIndex(s, -1) {
		start, end := loc[2], loc[3]
		cand := s[start:end]
		if builtinQualitySpanRegex.MatchString(trailingCandidateVetoSpan(s, []int{start, end})) ||
			isResolutionToken(cand) || cameraFilenameTokenRegex.MatchString(cand) {
			continue
		}
		var series string
		isTwoDigit := false
		switch {
		case loc[4] >= 0:
			series = strings.ToLower(s[loc[4]:loc[5]])
			isTwoDigit = true
		case loc[6] >= 0:
			series = strings.ToLower(s[loc[6]:loc[7]])
		case loc[8] >= 0:
			series = strings.ToLower(s[loc[8]:loc[9]])
		default:
			series = strings.ToLower(s[loc[10]:loc[11]])
			if separatedStopwords[series] {
				continue
			}
		}
		if isTwoDigit && catalogTwoDigitStopwords[series] {
			continue
		}
		if _, ok := r18devdump.ContentIDPrefixLookup[series]; !ok {
			continue
		}
		return cand, strings.TrimSpace(s[end:])
	}
	return "", ""
}

// builtinQualityShadowsContentID reports whether id is only a quality tag when a raw content ID exists in name.
func builtinQualityShadowsContentID(name, id string) bool {
	lower := strings.ToLower(id)
	if trailingQualityTagRegex.FindString(lower) != lower {
		return false
	}
	idText, _ := contentIDPrefixMatch(name)
	return idText != ""
}

// Anchored so hyphenated IDs like DTS-24 are not vetoed merely for starting with a codec name.
var builtinQualitySpanRegex = regexp.MustCompile(`^(?:` + trailingQualityTagRegex.String() + `)$`)

// preferBuiltinAfterQuality skips a leading quality-tag match to the next non-quality built-in candidate,
// leaving standalone tags and non-quality raw content IDs untouched.
func preferBuiltinAfterQuality(name string, pattern *regexp.Regexp) string {
	first := pattern.FindStringSubmatchIndex(name)
	if first == nil {
		return name
	}
	firstStart, firstEnd := builtinCaptureRange(first)
	if !builtinQualitySpanRegex.MatchString(trailingCandidateVetoSpan(name, []int{firstStart, firstEnd})) {
		return name
	}
	if start, end, ok := contentIDCandidate(name); ok &&
		!builtinQualitySpanRegex.MatchString(trailingCandidateVetoSpan(name, []int{start, end})) {
		return name
	}
	for offset := firstEnd; offset < len(name); {
		candidate := pattern.FindStringSubmatchIndex(name[offset:])
		if candidate == nil {
			break
		}
		candStart, candEnd := builtinCaptureRange(candidate)
		candStart += offset
		candEnd += offset
		if !builtinQualitySpanRegex.MatchString(trailingCandidateVetoSpan(name, []int{candStart, candEnd})) {
			return name[candStart:]
		}
		offset = candEnd
	}
	return name
}

// trailingCandidateVetoSpan extends a candidate backward over an adjacent source-tag or codec-profile
// prefix (preserving leading word boundaries) so split compounds like WEB-DL2160 veto as a whole.
func trailingCandidateVetoSpan(remainder string, candidateIndex []int) string {
	cand := remainder[candidateIndex[0]:candidateIndex[1]]
	if builtinQualitySpanRegex.MatchString(cand) {
		return cand
	}
	spanStart := candidateIndex[0]
	if prefix := compoundSourceTagPrefixRegex.FindStringSubmatchIndex(remainder[:spanStart]); prefix != nil {
		spanStart = prefix[2]
	}
	if prefix := compoundCodecProfileTagPrefixRegex.FindStringSubmatchIndex(remainder[:candidateIndex[0]]); prefix != nil {
		spanStart = prefix[2]
	}
	return remainder[spanStart:candidateIndex[1]]
}

// fusedRemasterSubmatchIndex returns the leftmost match from the legacy or long-number fused remaster regexes.
func fusedRemasterSubmatchIndex(name string) []int {
	m := fusedRemasterRegex.FindStringSubmatchIndex(name)
	long := fusedLongNumberRemasterRegex.FindStringSubmatchIndex(name)
	if long != nil && (m == nil || long[0] < m[0]) {
		return long
	}
	return m
}

// catalogSeriesReleaseNumber reports whether series+number is a real r18.dev series fully matched
// by builtinPattern (case-insensitive), distinguishing catalog releases (MIAA1234HD) from word-years.
func catalogSeriesReleaseNumber(series, number string, builtinPattern *regexp.Regexp) bool {
	seriesNumber := series + number
	loc := builtinPattern.FindStringIndex(seriesNumber)
	if loc == nil || loc[0] != 0 || loc[1] != len(seriesNumber) {
		return false
	}
	_, ok := r18devdump.ContentIDPrefixLookup[strings.ToLower(series)]
	return ok
}

// proseWordYearID reports whether id is a lowercase non-zero-padded word-year phrase (e.g. vacation2024hd)
// rather than a raw content ID or uppercase/zero-padded catalog spelling.
func proseWordYearID(id string) bool {
	if !weakWordYearRegex.MatchString(id) || zeroPaddedRawTokenRegex.MatchString(id) {
		return false
	}
	series := weakWordYearSeriesRegex.FindString(id)
	return series != strings.ToUpper(series)
}

func normalizeFusedRemasterFilename(name string, builtinPattern *regexp.Regexp) string {
	m := fusedRemasterSubmatchIndex(name)
	fused := m != nil
	if m == nil {
		m = separatedRemasterRegex.FindStringSubmatchIndex(name)
	}
	if m == nil {
		return ""
	}
	// Skip 4–5 digit word-years on 4+-letter words unless recognized as a real catalog series release.
	if n := m[5] - m[4]; n >= 4 && n <= 5 {
		series := name[m[2]:m[3]]
		matchedID := series + name[m[4]:m[5]]
		if m[6] >= 0 {
			matchedID += name[m[6]:m[7]]
		}
		if weakWordYearRegex.MatchString(matchedID) && !catalogSeriesReleaseNumber(series, name[m[4]:m[5]], builtinPattern) {
			return normalizeFusedRemasterFilename(name[m[1]:], builtinPattern)
		}
	}
	// Strip part labels so they do not suppress fused normalization.
	remainder := remasterPartLabelRegex.ReplaceAllString(name[m[1]:], "")
	// Ignore quality tags that also match trailing catalog-ID alternatives.
	for _, candidateIndex := range trailingCatalogIDRegex.FindAllStringIndex(remainder, -1) {
		candidate := remainder[candidateIndex[0]:candidateIndex[1]]
		if trailingQualityTagRegex.MatchString(trailingCandidateVetoSpan(remainder, candidateIndex)) {
			continue
		}
		candidateRemainder := remainder[candidateIndex[0]:]
		if normalized := normalizeFusedRemasterFilename(candidateRemainder, builtinPattern); normalized != "" {
			return normalized
		}
		if builtinPattern.FindStringIndex(candidate) != nil {
			return candidateRemainder
		}
		if idText, _ := contentIDPrefixMatch(candidate); idText != "" {
			return candidateRemainder
		}
	}
	for _, candidateIndex := range trailingResolutionCatalogIDRegex.FindAllStringIndex(remainder, -1) {
		candidate := remainder[candidateIndex[0]:candidateIndex[1]]
		if trailingResolutionQualityTagRegex.MatchString(candidate) {
			continue
		}
		if builtinPattern.FindStringIndex(candidate) != nil {
			return remainder[candidateIndex[0]:]
		}
	}
	// For quality-phrased remasters (e.g. FHD 1080 HD ABC-1234), move the marker to the trailing ID.
	if qualitySeriesNumberRegex.MatchString(name[m[2]:m[3]] + "-" + name[m[4]:m[5]]) {
		for _, candidateIndex := range trailingPlainHyphenatedIDRegex.FindAllStringIndex(remainder, -1) {
			candidate := remainder[candidateIndex[0]:candidateIndex[1]]
			if trailingQualityTagRegex.MatchString(candidate) || trailingQualitySeriesRegex.MatchString(candidate) {
				continue
			}
			return candidate + "-" + name[m[8]:m[9]] + remainder[candidateIndex[1]:]
		}
	}
	// Splice out a separator before an E/Z suffix (IPX-535-Z-HD -> IPX-535Z-HD) and shift partOffset.
	rest := name[m[4]:]
	suffixSep := 0
	if m[6] > m[5] {
		sepAt := m[6] - m[4] - 1
		rest = rest[:sepAt] + rest[sepAt+1:]
		suffixSep = 1
	}
	// Insert a separator before a fused part label after the marker (rct156hdcd2 -> rct-156hd-cd2).
	if m[10] >= 0 {
		labelStart := m[10] - m[4] - suffixSep
		rest = rest[:labelStart] + "-" + rest[labelStart:]
	}
	// Prefix-free compact t28 with 3 digits normalizes to T-28xxx.
	if fused && strings.EqualFold(name[m[2]:m[3]], "t28") && m[5]-m[4] == 3 {
		return name[:m[2]] + "t-28" + rest
	}
	return name[:m[3]] + "-" + rest
}

// splitRemasterMarker extracts the marker, optional E/Z catalog suffix, and trailing remainder.
func splitRemasterMarker(remainder string) (string, string, string) {
	remainder = strings.TrimSpace(remainder)
	m := reRemasterRemainder.FindStringSubmatchIndex(remainder)
	if m == nil {
		return "", "", remainder
	}
	marker := strings.ToUpper(remainder[m[4]:m[5]])
	// Keep H/HD before codec digits (e.g. H.264) ambiguous; AI and resolution tails stay markers.
	if marker != "AI" && remasterCodecTailRegex.MatchString(remainder[m[5]:]) && !resolutionTailRegex.MatchString(remainder[m[5]:]) {
		return "", "", remainder
	}
	catalogSuffix := ""
	if m[2] >= 0 {
		catalogSuffix = strings.ToUpper(remainder[m[2]:m[3]])
	}
	return marker, catalogSuffix, remainder[m[5]:]
}

func foldRemasterMarker(spelling string) string {
	if spelling == "HD" {
		return "H"
	}
	return spelling
}

// remasterBarePartCeiling excludes fps shorthands (24+) as bare numeric parts after a marker.
const remasterBarePartCeiling = 23

var bareNumericPartSuffixRegex = regexp.MustCompile(`^-\d{1,2}$`)

// isFPSLikeBarePartNumber reports whether a bare numeric part suffix after a marker falls in fps range.
func isFPSLikeBarePartNumber(num int, partSuffix string) bool {
	return num > remasterBarePartCeiling && bareNumericPartSuffixRegex.MatchString(partSuffix)
}

// rawTokenCandidateEnd trims fused part-label tails from strong/zero-padded tokens and rejects
// explicit-marker display debris (e.g. 156HDvol2) and lowercase prose word-years.
func rawTokenCandidateEnd(token string) (int, bool) {
	if isResolutionToken(token) || trailingQualityTagRegex.MatchString(token) || cameraFilenameTokenRegex.MatchString(token) {
		return 0, false
	}
	if loc := fusedPartLabelTailRegex.FindStringIndex(token); loc != nil {
		trimmed := token[:loc[0]]
		if (strongRawTokenRegex.MatchString(trimmed) && !proseWordYearID(trimmed)) || zeroPaddedRawTokenRegex.MatchString(trimmed) {
			return loc[0], true
		}
		if explicitMarkerTailRegex.MatchString(trimmed) {
			return 0, false
		}
	}
	if (strongRawTokenRegex.MatchString(token) && !proseWordYearID(token)) || zeroPaddedRawTokenRegex.MatchString(token) {
		return len(token), true
	}
	return 0, false
}

// remasterPartLabelDebris reports whether token is a number + explicit HD/AI marker + fused part label.
// Bare H is excluded because real r18.dev series end in h before part-like letters (e.g. hcd, hpt).
func remasterPartLabelDebris(token string) bool {
	loc := fusedPartLabelTailRegex.FindStringIndex(token)
	if loc == nil {
		return false
	}
	return explicitMarkerTailRegex.MatchString(token[:loc[0]])
}

// contentIDCandidate locates the raw content ID, preferring the leftmost match unless it is a weak
// word-year without a corroborating raw ID later in the name.
func contentIDCandidate(s string) (start, end int, ok bool) {
	m := contentIDShapeRegex.FindStringSubmatchIndex(s)
	if m == nil {
		return 0, 0, false
	}
	id := s[m[2]:m[3]]
	// Do not let a marker tail corroborate a prose word-year; fall through to look for a real raw ID.
	if remasterMarkerTailRegex.MatchString(id) && !proseWordYearID(id) {
		return m[2], m[3], true
	}
	if isResolutionToken(id) || trailingQualityTagRegex.MatchString(trailingCandidateVetoSpan(s, []int{m[2], m[3]})) || remasterPartLabelDebris(id) {
		// Skip non-ID leftmost hit, but still accept a strong raw token later in the name.
		for _, loc := range rawTokenRegex.FindAllStringIndex(s, -1) {
			tokEnd, isCandidate := rawTokenCandidateEnd(s[loc[0]:loc[1]])
			if !isCandidate {
				continue
			}
			return loc[0], loc[0] + tokEnd, true
		}
		return 0, 0, false
	}
	for _, loc := range rawTokenRegex.FindAllStringIndex(s, -1) {
		tokEnd, isCandidate := rawTokenCandidateEnd(s[loc[0]:loc[1]])
		if !isCandidate {
			continue
		}
		return loc[0], loc[0] + tokEnd, true
	}
	if weakContentIDWordYearRegex.MatchString(id) && !isKnownCatalogSeries(id) {
		return 0, 0, false
	}
	if cameraFilenameTokenRegex.MatchString(id) {
		return 0, 0, false
	}
	return m[2], m[3], true
}

var channelContentIDPrefixRegex = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(` + channelContentIDPattern + `)$`)

func contentIDPrefixMatch(s string) (idText string, remainder string) {
	start, end, ok := contentIDCandidate(s)
	if !ok {
		return "", ""
	}
	// Re-attach an immediately preceding channel prefix (e.g. n_, h_) to the selected span.
	if channel := channelContentIDPrefixRegex.FindStringSubmatchIndex(s[:end]); channel != nil && channel[2]+2 == start {
		start = channel[2]
	}
	return s[start:end], strings.TrimSpace(s[end:])
}

func isResolutionToken(idText string) bool {
	return resolutionTokenRegex.MatchString(idText) || framerateTokenRegex.MatchString(idText)
}
