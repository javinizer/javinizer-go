package matcher

import (
	"regexp"
	"strings"

	"github.com/javinizer/javinizer-go/internal/r18devdump"
)

// tagDelimiterClass is the closed, non-alphanumeric delimiter set shared by
// every marker-tail boundary (the fused, separated, and long-number
// normalizations plus the splitRemasterMarker remainder) and by the
// content-id shape's remainder introducer: the ASCII separator family —
// hyphen, underscore, dot, whitespace, and the square and round brackets —
// plus the curly braces and CJK bracket pairs (〈〉《》「」『』【】〔〕) that
// scene names ({1080p}) and JP-sourced names (【1080p】) wrap tags in. A tag
// may sit directly against the remaster marker, so a boundary that accepts
// one delimiter must accept the whole family: rejecting the brace forms
// fails the marker-tail boundary, so a remastered release collapses to its
// base id (ABC-123-HD{1080p} matched ABC-123) and the tier-2 content-id
// shape loses the candidate the same way (1rct00156h{1080p} matched
// nothing). The class stays bounded and non-alphanumeric rather than a \W
// catch-all so a marker-bearing letter still fails the boundary and rejects
// the marker (ABC-123-HDA keeps the base id, not a marker A). CJK brackets
// take explicit membership here; no fullwidth ASCII folding is applied.
const tagDelimiterClass = `[-_.\s[\](){}【】「」『』《》〈〉〔〕]`

// codecProfileHeadAlternation and codecProfileWordAlternation are the two
// halves of the codec-profile compound vocabulary: the audio codecs that
// carry separated profile spellings (DTS-HD, DTS-HD MA, AAC-LC,
// TRUEHD-ATMOS) and the profile words that ride behind them. The halves
// are shared by the quality vocabulary's codec-profile alternative and the
// veto-span prefix recognizer (compoundCodecProfileTagPrefixRegex) so the
// two grammars cannot drift apart. The head set stops at the audio codecs
// with profile spellings — flac, opus, and pcm carry none — and the word
// set stops at the profiles those codecs spell: DTS's HD/MA/X/HRA, AAC's
// LC/HE/SBR, and the EX/ATMOS family the Dolby spellings carry. The heads
// dts, aac, and dd are real series in the r18.dev content-id prefix
// lookup, and so are the profile words hd, lc, ma, he, x, and ex; the
// bounds documented at each use keep their id shapes intact.
const (
	codecProfileHeadAlternation = `dts|aac|ac3|eac3|truehd|dd|ddp`
	codecProfileWordAlternation = `hd|ma|x|lc|he|ex|hra|sbr|atmos`
	// fusedCodecProfileHeadAlternation is the codec-profile head subset
	// that carries the fused, separator-free profile spelling
	// (DTSHD192, AACLC192, TRUEHDATMOS768): every head except dd, whose
	// fused compounds collide with real series in the r18.dev content-id
	// prefix lookup (ddex, ddma, ddxx) and so fail the round-21 fused
	// reasoning that clears the rest — see the codec-profile comment at
	// the quality vocabulary.
	fusedCodecProfileHeadAlternation = `dts|aac|ac3|eac3|truehd|ddp`
	// streamingPlatformTagPrefixAlternation enumerates the streaming-platform
	// abbreviations scene names fuse directly onto the WEB-DL head
	// (NFWEB-DL1080P, AMZNWEBRIP2160P): nf (Netflix), amzn (Amazon),
	// atvp (Apple TV+), disney, dsnp and dspn (Disney+), hbo, hmax (HBO Max),
	// hulu, max, and pmax (Paramount+). The list stays enumerated —
	// never a generic letter run — because the platform prefix must be
	// scene vocabulary rather than a series-word fragment: the r18.dev
	// content-id prefix lookup holds no series spelled <platform>web
	// (nfweb, amznweb, dsnpweb, dspnweb, huluweb, hboweb, and maxweb
	// are all absent, so the fused compound never displaces a real
	// series spelling), while the real series that merely end in the platform
	// letters (atnf, binf, and inf for nf; ahbo for hbo; amax, dmax,
	// and imax for max) never start the abbreviation at a leading
	// boundary, so their fused spellings keep the DL fragment in id
	// grammar exactly as fweb does. dspn, max, and pmax are real series
	// keys themselves, but the compound the prefix recognizes —
	// platform plus web plus qualifier plus 3-4 digit resolution — is
	// not an id shape those series carry (their ids are hyphenated
	// display spellings and numerically prefixed content ids), and the
	// veto span only reaches the compound behind a separated remaster
	// id. The platform fuses onto the web head alone; the bd/br/dvd
	// heads keep their unprefixed shapes.
	streamingPlatformTagPrefixAlternation = `nf|amzn|atvp|disney|dsnp|dspn|hbo|hmax|hulu|max|pmax`
)

var (
	// Volume suffixes ride the part-label groups (vol joins
	// cd/disc/disk/pt/part): a fused vol after the remaster marker
	// (RCT156HDvol2, RCT-156HDvol2) flows to the same part detection as
	// cd2 instead of failing the marker boundary (compact form: no
	// match) or parsing as the raw id 156HDVOL2. The round-6 decision
	// excluded vol from these groups because DetectPartSuffix had no vol
	// grammar (reDiscPart covered cd/disc/disk, reNumericPart pt/part);
	// reDiscPart now accepts vol, and no bare vol series exists in the
	// r18.dev content-id prefix lookup (evol/gvol/qvol/zvol/vola/vold
	// keep their leading letters), so the marker-boundary acceptance is
	// safe and the suffix feeds part detection instead of the id.
	fusedRemasterRegex = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(t28|[a-z]+)((?:\d{1,3}|\d{6}))([ez]?)(hd|ai|h)(?:(cd|disc|disk|pt|part|vol)(\d{1,2}))?(?:$|` + tagDelimiterClass + `)`)
	// The separated grammar accepts the E/Z catalog suffix with a separator
	// on BOTH sides of it — the number may separate it from the marker
	// either way (IPX-535Z-HD, IPX-535-ZHD, IPX-535-Z-HD, IPX.535.Z.HD) —
	// matching the scraper-side identity parsers (parseRemasterTail /
	// displayIdentityTuple), which strip a display id's separators before
	// reading series, number, suffix and marker: permitting the separator
	// only after the suffix read the separated spellings as the base id
	// (IPX-535) with no marker, so the matcher and the scraper disagreed
	// about the same filename. The normalization splices the pre-suffix
	// separator out (see normalizeFusedRemasterFilename) so the canonical
	// spelling keeps the suffix fused to the number (IPX-535Z-HD), the
	// shape the built-in tier parses and the scraper search spellings
	// share. The capture layout stays (series, number, E/Z suffix, marker,
	// part label, part digits) so the caller's index handling stays uniform
	// across the three grammars; the suffix group no longer participates
	// when the spelling carries no suffix, which every caller guards with
	// m[6] >= 0.
	separatedRemasterRegex = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(t28|[a-z]+)[._\s]+(\d{1,6})(?:[-._\s]?([ez]))?[-._\s]?(hd|ai|h)(?:(cd|disc|disk|pt|part|vol)(\d{1,2}))?(?:$|` + tagDelimiterClass + `)`)
	// The compact 4-5-digit display number rides its own grammar beside
	// the legacy fused one: the separated spelling (ABC.1234.HD) and the
	// round-11 scraper classifier decision (zero-padding is the raw-cid
	// evidence; a non-padded compact number is a display id) both
	// canonicalize ABC1234HD/ABC12345AI, so the fused tier must too or the
	// content-id fallback returns the raw spelling with no marker. The
	// bounds reconcile the raw surfaces the legacy 1-3/6-digit grammar
	// never reaches: the number must be non-padded (a leading [1-9] —
	// abc01234h and the zero-padded marker-bearing raw ids keep tier-2),
	// and the series word must carry 3+ letters — the 1-2-letter
	// short-prefix family (AC3640H; the real ac series keeps its fused
	// spellings) and the t28 tail (t28123h is a raw cid per the same
	// classifier, and prefix-free t28 numbers keep the T-series special
	// case) stay on their existing paths. Four-plus-letter series pass
	// this regex but bail as word-years in the caller (vacation2024hd)
	// unless the caller's catalog-series discriminator (see
	// catalogSeriesReleaseNumber) recognizes a catalog release number
	// (MIAA1234HD), exactly like the separated spelling.
	fusedLongNumberRemasterRegex = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])([a-z]{3,})((?:[1-9]\d{3,4}))([ez]?)(hd|ai|h)(?:(cd|disc|disk|pt|part|vol)(\d{1,2}))?(?:$|` + tagDelimiterClass + `)`)
	// The marker-tail remainder accepts the E/Z catalog suffix with a
	// separator on BOTH sides of it (IPX-535-Z-HD leaves "-Z-HD" after the
	// built-in tier's id capture; IPX-535-ZH leaves "-ZH"), mirroring the
	// both-sides separator the separated remaster grammar carries and the
	// scraper identity parsers' separator-stripped tail parse: the built-in
	// pattern cannot capture a suffix the separators split from the number,
	// so without this slot the hyphenated spelling resolves to the base id
	// (IPX-535) with no marker. The suffix letter is captured so
	// splitRemasterMarker can hand it to the caller to ride onto the id the
	// same way the folded marker does (IPX-535 + Z + H -> IPX-535ZH); the
	// marker stays the first alternative that can match alone ("-HD",
	// ".HD", " HD" keep their existing parse with no suffix).
	reRemasterRemainder    = regexp.MustCompile(`(?i)^[-._\s]?(?:([ez])[-._\s]?)?(HD|AI|H)(?:(cd|disc|disk|pt|part|vol)\d{1,2})?(?:$|` + tagDelimiterClass + `)`)
	remasterCodecTailRegex = regexp.MustCompile(`(?i)^[-_.\s]?\d{3}(?:\D|$)`)
	contentIDShapeRegex    = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])((?:\d+(?:t28|[A-Za-z]+)\d+(?:(?:re|jo)\d{2}|(?:re|so|r|sp|t)?[db]od[r]?|(?:sp|br|b)?tk\d?|[A-Za-z]{0,3})|(?:t28|[A-Za-z]+)\d{4,5}(?:(?:re|jo)\d{2}|(?:re|so|r|sp|t)?[db]od[r]?|(?:sp|br|b)?tk\d?|[A-Za-z]{0,3})))(?:` + tagDelimiterClass + `(.*)$|(?:cd|disc|disk|pt|part|vol)\d{1,2}$|$)`)
	trailingCatalogIDRegex = regexp.MustCompile(`(?i)(?:fc2(?:[-_. ]*ppv)?[-_. ]*\d{5,10}\b|[a-z]{1,}-(?:\d{2}|[0-3689]\d\d|4[0-79]\d|48[1-9]|5[0-689]\d|57[0-57-9]|7[0-13-9]\d|72[1-9])\b|[a-z]{1,}-\d{6,}\b|[a-z]{1,}-\d{1,6}[-._\s]?(?:hd|ai|h)\b|t28-\d{1,}\b|[hn]_\d+[a-z]+\d+|\b[a-z]+\d{4,5}[a-z]{0,3}\b|\b\d+[a-z]{2,}\d+[a-z]{0,3}\b|\b(?:t28|[a-z]{1,})[-._\s]\d{1,6}[-._\s]?(?:hd|ai|h)\b|\b[a-z]{2,6}\d{1,6}\b|\b[a-z](?:\d{5}|\d{4}|[013-9]\d\d|2(?:[013-9]\d|4\d|6[0-36-9]))\b)`)
	// Standard color/transfer metadata is matched as a class —
	// (bt|rec|st|smpte) plus 3-4 digits with an optional dot or space — so
	// dotless spellings (BT601, REC601, REC2020) and future standards
	// (BT1886, REC2100, ST2086) are vetoed like the bt709/st2084 literals
	// instead of arriving one review round at a time. The class is bounded:
	// two-digit numbers (REC12), five-plus-digit id-shaped tokens (BT60123),
	// and hyphenated spellings (BT-601) stay catalog-id grammar.
	// Lossless-audio sample rates get the same class treatment — (l)pcm
	// plus 3-4 digits with an optional dot or space — so PCM192, LPCM384,
	// and PCM.768 spellings are vetoed like the bt709/st2084 literals
	// instead of matching the builtin amateur pattern. The bound mirrors
	// the color class because it mirrors the collision: two-digit numbers
	// (PCM12, PCM96) and five-plus-digit id-shaped tokens (PCM00123) stay
	// catalog-id grammar, and hyphenated spellings (PCM-192) do too. Real
	// pcm-series ids are prefix-pinned (5pcm013, n_600pcm00103), so the
	// word-boundary anchor leaves them alone.
	// Codec rate suffixes fold into the same class — dts, flac, and opus
	// plus 3-4 digits with an optional dot or space — because their bare
	// literals stop at the word boundary before the digits: DTS768, FLAC192,
	// and OPUS192 sample-rate/bitrate spellings otherwise satisfy the
	// builtin amateur pattern as replacement catalog ids. The identical
	// bound keeps the same collisions live: two-digit numerals (DTS24) and
	// five-plus-digit id-shaped tokens (DTS00123) stay catalog-id grammar,
	// and hyphenated spellings (DTS-768) keep the bare literals' veto. Real
	// dts-series ids are hyphenated display spellings (DTS-24) or
	// numerically prefixed content ids (189dts00087), so the separator and
	// word-boundary anchors leave them alone.
	// The Dolby Digital family folds into the rate class with both of its
	// spellings in one alternative — e?ac3 plus 3-4 digits with an optional
	// dot or space — because the bare ac3/eac3 literals stop at the word
	// boundary before the digits: AC3640, AC3448, and EAC3640 bitrate
	// spellings otherwise satisfy the builtin amateur pattern and the
	// trailing catalog grammar as replacement ids behind a separated
	// remaster id. The bound stays at the family's 3-4 digits — bitrates
	// are three digits (640, 448) and eac3's higher rates run to four —
	// and since the codec name itself ends in a digit, the id-shaped
	// tokens it covers are the ac series' fused spellings with four or
	// five digits starting with 3. No ac3 or eac3 series exists in the
	// r18.dev content-id prefix lookup, and the real ac series keeps its
	// spellings: zero-padded content ids start with 0 (ac00364 — the
	// digit after ac cannot be the class's 3), numerically prefixed
	// content ids (306ac00123) never offer the leading word boundary, and
	// hyphenated display ids (AC-3640) keep the separator's protection.
	// Shorter remainders (AC307, AC364) leave only two digits after the
	// ac3 head and stay catalog-id grammar, so the residual fused
	// spelling (AC3640) rides the same tradeoff as DTS768.
	// TrueHD joins the rate class with the same fold — the codec name
	// is letters-only like the dts/flac/opus members, and its bare
	// literal stops at the word boundary before the digits, so the
	// numbered sample-rate spelling (TRUEHD192) otherwise satisfies the
	// builtin amateur pattern and the trailing catalog grammar as a
	// replacement catalog id behind a separated remaster id, on both
	// entry points. No truehd series exists in the r18.dev content-id
	// prefix lookup, and the class keeps the rate members' 3-4 digit
	// bound: two-digit numerals (TRUEHD24) stay catalog-id grammar,
	// five-digit zero-padded tokens (TRUEHD00123) keep the raw-id path,
	// and hyphenated spellings (TRUEHD-768) keep the bare literals' veto.
	// The VVC codec-name spelling — H.266's name, as AVC is H.264's and
	// HEVC is H.265's — joins the avc/hevc free-digit codec-name aliases:
	// VVC266, VVC1080, and other numbered spellings otherwise satisfy the
	// trailing catalog and builtin amateur grammars as replacement ids
	// (the numeric h.26x spellings H266/x266 are already covered by the
	// [hx]26 class). No vvc series exists in the r18.dev content-id
	// prefix lookup (only lvvc, whose leading letter blocks the word
	// boundary), so unlike the dts/flac/opus rate class no digit bound is
	// needed: numerically prefixed content ids (189vvc00087) and lvvc
	// series spellings (n_600lvvc123) keep matching as ids.
	// Fused bit-depth spellings extend the video-codec class — the
	// [hx]26x head directly followed by a bit-depth suffix (H26510BIT,
	// X26510BIT, H2648BIT, H2658BIT) — because the bare [hx]26[3-9]
	// literal stops at the word boundary before the depth: the fused
	// compound is a letter plus 4-5 digits plus a 3-letter tail, exactly
	// the content-id shape, so it satisfies the content-id tier and the
	// trailing catalog grammar as a replacement id behind a separated
	// remaster id, on both entry points. The suffix stays enumerated to
	// the bit depths video releases spell (8, 10, 12) and the bit word is
	// required, so the residual spellings keep id grammar: bare depth
	// digits (H26510, H26510b) are indistinguishable from the real h
	// series' fused ids, junk depths (H26599BIT) fail the enumeration,
	// and longer digit runs (H2651080, H26510BITS) fail the bare
	// literal's word boundary exactly as before. The compound carries
	// the class's word-boundary protections — a leading letter
	// (XH26510BIT) or a numeric prefix (1h26510bit) never offers the
	// boundary — and no digit-bearing h2/x2 series can exist in the
	// r18.dev content-id prefix lookup because content-id series are
	// letter-runs, so unlike the codec-profile family's dd head no
	// exception is needed. The x264 hi-profile spellings join the same
	// alternative (hi10, hi10p, hi444, hi444pp) because the bare HI444
	// satisfies the builtin amateur pattern's 1-2-letter alternative as
	// a replacement id; no hi series exists in the lookup, and the
	// sibling spellings (HI10, HI10P, HI444PP) are two-digit or
	// tail-bearing shapes no id tier claims, so their membership is
	// declarative. The separated spellings (H265 10BIT, H265-10BIT,
	// H.26510BIT) already classify as metadata: the split tokens carry
	// fewer than the 4-5 digits the content-id shape and the trailing
	// catalog grammar require, so no tier claims them and the fused
	// compound needs no separated sibling.
	// Compact source tags join the vocabulary as a class — web, remux,
	// and bluray plus a 3-4 digit resolution number — because the compact
	// spellings WEB2160, REMUX1080, and BLURAY2160 otherwise satisfy the
	// builtin amateur pattern and the trailing catalog grammar as
	// replacement catalog ids behind a separated remaster id. The bound
	// mirrors the color/audio/codec classes because it mirrors the
	// collision: resolution numbers are 3-4 digits (720, 1080, 2160), so
	// two-digit numerals (WEB24) and five-plus-digit id-shaped tokens
	// (WEB12345) stay catalog-id grammar. No web, remux, or bluray series
	// exists in the r18.dev content-id prefix lookup (only fweb and ziweb,
	// whose leading letters block the word boundary, exactly as lvvc does
	// for the vvc codec-name alias), so the word-boundary anchor leaves
	// numerically prefixed content ids (189web00087) alone and hyphenated
	// display spellings (WEB-24) keep the separator's protection. The
	// remaining probed source spellings stay id grammar on purpose: bd,
	// dvd, blu, and ray are real series in the lookup table, so BD1080
	// and DVD1080 tokens and the BLU-RAY1080 fragment (RAY1080) keep
	// matching as ids, and the hyphenated WEB-2160 rides the trailing
	// resolution grammar — a separate window this class does not touch.
	// Compound source spellings extend the source class — web plus an
	// optional single separator and the dl/rip qualifier, directly
	// followed by the 3-4 digit resolution number — because the standard
	// WEB-DL2160 spelling and its WEBRIP2160, WEB.RIP2160, and WEB
	// DL2160 siblings otherwise satisfy the builtin amateur pattern and
	// the trailing catalog grammar as replacement ids behind a separated
	// remaster id: the catalog scan splits the compound at its separator,
	// so the DL2160 fragment arrives alone while the WEB- prefix belongs
	// to it (see compoundSourceTagPrefixRegex). The compound carries the
	// class's bounds — the digit bound keeps five-digit id-shaped tokens
	// (WEB-DL12345) and two-digit numerals (WEB-DL24) out, and the
	// qualifier must directly precede the digits, so the spaced
	// resolution (WEB-DL 2160), the double-hyphen WEB-DL-2160 (which
	// rides the trailing resolution grammar like WEB-2160), and real
	// dl-series display ids (WEB-DL-24) stay id grammar. No webdl,
	// webrip, or rip series exists in the r18.dev content-id prefix
	// lookup, and the real dl series (h_952, n_600) keeps its bare
	// DL2160 spellings: the veto span extends only over a web prefix
	// with a leading word boundary, so fweb (FWEB-DL2160) and
	// numerically prefixed (189WEB-DL1) spellings keep the leading-letter
	// protection, and a DL fragment without the web prefix stays id
	// grammar.
	// The Blu-ray/DVD rip spellings extend the source class with a
	// required qualifier — bd, br, or dvd plus an optional single
	// separator and rip, directly followed by the 3-4 digit resolution
	// number — because the compact BDRIP1080, BRRIP1080, and DVDRIP480
	// spellings and their BD-RIP1080, BD.RIP1080, and BD RIP1080
	// siblings otherwise satisfy the builtin amateur pattern and the
	// trailing catalog grammar as replacement ids behind a separated
	// remaster id. The qualifier is required where web's is optional
	// because the heads are real series: bd, bdr, br, and dvd all exist
	// in the r18.dev content-id prefix lookup, and the round-12
	// decision keeps their bare resolution spellings (BD1080, BDR1080,
	// DVD480) in catalog-id grammar. The rip compound is a longer token
	// than every real head it extends — bdrip, brrip, dvdrip, and rip
	// are not series in the lookup, and no real bd, bdr, br, or dvd id
	// carries a rip fragment (the real dvd family tops out at heads
	// like dvdes and dvdzm, all shorter than dvdrip) — so the
	// word-boundary shapes differ: bare BD1080, BDR1080, and DVD480
	// tokens, hyphenated display ids (BR-616, DVD-480), and numerically
	// prefixed content ids (3bd00108, 155bdr00108, 150dvd00123) keep
	// matching as ids while the compound BDRIP1080 and DVDRIP480
	// spellings become metadata. The digit bound rides the class —
	// five-plus-digit fragments stay id grammar (BD-RIP12345 leaves
	// RIP12345 standing, like WEB-DL12345 leaves DL12345), and
	// two-digit numerals (BD-RIP24) already fail the amateur pattern's
	// own digit bound — and the hyphenated, dotted, and spaced siblings
	// ride the compound span (see compoundSourceTagPrefixRegex) exactly
	// like the web compounds.
	// The source classes accept the progressive/interlaced suffix — an
	// optional P or I directly behind the 3-4 digit resolution number
	// (WEB-DL1080P, WEB1080P, BDRIP1080P, REMUX2160P, BR-RIP1080I) —
	// the same extension round 44 gave the fhd/uhd heads: the bare
	// alternatives stop at the word boundary before the suffix letter,
	// and the suffixed spelling — the DL1080P/RIP1080P fragment the
	// catalog scan splits off, or the whole WEB1080P token — is a
	// letter-run plus 4 digits plus a single letter, exactly the
	// content-id shape, so it rode the content-id tier and the trailing
	// catalog grammar as the replacement id on both entry points. The
	// 4+-letter heads (bdrip, remux) only survived that miss through
	// the weak word-year bail — an incidental protection, not the
	// vocabulary's decision — so the suffix joins the class rather than
	// leaning on the guard. The bounds mirror round 44's: the suffix
	// stays the single letter the scan spellings carry, so the
	// fps-bearing (WEB-DL1080P60) and longer (WEB-DL1080PQ) tails fail
	// the trailing word boundary and keep id grammar, and the heads are
	// unchanged, so the hd head stays excluded (hd is a real series in
	// the r18.dev content-id prefix lookup — HD1080P keeps id grammar,
	// the round-12/44 decision), the rip qualifier stays required
	// (BD1080P keeps id grammar), the five-plus-digit fragments
	// (WEB-DL12345P) stay id grammar, and the word-boundary protections
	// (fweb, 189web, XBD-RIP1080P) ride the class as before. No real id
	// shape is displaced: no content id ends in P or I behind digits
	// behind a source head, exactly as no content id ends in P or I
	// behind the fhd/uhd heads' digits.
	// Streaming-platform prefixes extend the web source head — one of
	// the enumerated platform abbreviations (see
	// streamingPlatformTagPrefixAlternation) fused directly onto the web
	// head with no separator (NFWEB-DL1080P, AMZNWEBRIP2160P) —
	// because the platform-fused compound defeats the bare web head's
	// leading word boundary: the boundary sits immediately before web,
	// and inside NFWEB the f blocks it, so the prefix recognizer never
	// extended the veto span and the split-off DL1080P fragment rode
	// the catalog grammar as the replacement id on both entry points
	// (round 47). The platform abbreviation carries the boundary
	// instead and must directly abut the web head, and the enumeration
	// keeps it scene vocabulary rather than a series-word run: no
	// nfweb, amznweb, dsnpweb, dspnweb, huluweb, hboweb, or maxweb
	// series exists in the r18.dev content-id prefix lookup, so the fused compound
	// never displaces a real series spelling, while series that merely
	// end in the platform letters (atnf, binf, inf; ahbo; amax, dmax,
	// imax) never start the abbreviation at the boundary, so
	// FWEB-DL1080P, XNFWEB-DL1080P, and IMAXWEB-DL1080P keep their DL
	// fragments in id grammar exactly as XBD-RIP1080P does. The web
	// head stays required behind the platform, so the abbreviation
	// alone (NF1080P) keeps id grammar, the platform fuses onto the web
	// head alone (bd/br/dvd keep their unprefixed shapes), and the
	// spaced sibling (NF WEB-DL1080P) was already metadata through the
	// bare web head's own boundary.
	// Codec-profile compounds join the vocabulary as a class — an audio
	// codec head (dts, aac, ac3, eac3, truehd, dd, or ddp) plus one
	// separator and one or more profile words (DTS-HD, DTS-HD MA,
	// AAC-LC, TRUEHD-ATMOS), directly followed by the 3-4 digit rate —
	// because the profile-bearing spellings split at their separator in
	// the catalog scan: DTS-HD192 and AAC-LC192 leave the HD192/LC192
	// fragments standing alone as id-shaped candidates while the
	// codec-profile prefix belongs to them, so the veto span extends
	// back over the prefix (see compoundCodecProfileTagPrefixRegex) and
	// the vocabulary decides the compound as a whole, exactly as it
	// does for the web source compounds. The bounds mirror the class:
	// the profile word must be letters directly behind the head's one
	// separator, so hyphenated display ids (AAC-1086) and zero-padded
	// fused ids (DTS00123) of the real dts/aac/dd series keep their id
	// grammar, and the rate rides the class's 3-4 digit bound, so
	// five-plus-digit id-shaped fragments (DTS-HD12345) stay outside the
	// compound. The profile words hd, lc, ma, he, x, and ex are real
	// series too, and their bare id shapes (HD1080, LC1234, X192) keep
	// matching as ids: without a codec head the veto span never extends,
	// exactly as a DL2160 fragment without the web prefix stays id
	// grammar. The dts/aac/ac3/eac3/truehd/ddp heads are already bare
	// literals in this vocabulary, so an extended span over them vetoes
	// by those literals as well — the same veto DTS-24 rides today —
	// while the dd head (no bare literal of its own) leans on the
	// compound's own bounds.
	// Fused codec-profile spellings join the same family — the profile
	// words ride directly behind the head with no separator
	// (DTSHD192, AACLC192, TRUEHDATMOS768), so the token never splits in
	// the catalog scan and arrives whole as an id-shaped candidate that
	// satisfies both the trailing catalog grammar and the builtin amateur
	// pattern: the vocabulary must decide it directly, exactly as it
	// decides the separated compound as a span. The bounds mirror the
	// family's — the words are the shared profile vocabulary (one or
	// more, like the separated compound's word iterations) and the rate
	// rides the 3-4 digit bound — so five-plus-digit id-shaped tokens
	// (DTSHD12345) and two-digit numerals (DTSHD24) stay id grammar. The
	// dd head carries no fused variant: its compounds collide with real
	// series in the r18.dev content-id prefix lookup — ddex (n_726),
	// ddma (111, h_175), and ddxx (111) — so the round-21 fused
	// reasoning that clears the other heads (the compound is a longer
	// letter-run than every real head it extends, and dtshd, dtsma,
	// dtsx, dtshdma, dtshra, aaclc, aache, aacsbr, truehdatmos,
	// ddpatmos, and ddatmos are all absent from the lookup) fails for
	// it: the bare DDEX192 keeps id grammar while its separated sibling
	// DD-EX448 — a spelling no real ddex id uses, since display ids
	// hyphenate between series and number and raw ids ride the n_726
	// prefix — stays vetoed. The word-boundary anchors keep the class's
	// protections: xdts (XDTSHD192) and numerically prefixed
	// (189dts00087) spellings never match, and the digit-bearing
	// ac3/eac3 compounds cannot collide with a lookup series at all
	// because content-id series are letter-runs.
	// The fhd/uhd resolution heads accept the progressive/interlaced
	// suffix — an optional P or I directly behind the 2-4 digit
	// resolution number (FHD1080P, UHD2160P, FHD1080I) — because the
	// bare alternatives stop at the word boundary before the suffix
	// letter: the suffixed token is a letter-run plus 4-5 digits plus a
	// single letter, exactly the content-id shape, so it satisfies the
	// content-id tier and the trailing catalog grammar as a replacement
	// catalog id behind a separated remaster id, on both entry points.
	// The suffix stays the single letter the scan spellings carry, so
	// the fps-bearing (FHD1080P60) and longer (FHD1080PQ) tails fail
	// the trailing word boundary and keep id grammar, and the bare
	// 720P/1080P forms stay with the resolution-tail and framerate
	// token families — this covers the fused head+number+suffix
	// spelling only. The hd head is deliberately absent: hd is a real
	// series in the r18.dev content-id prefix lookup and the round-12
	// decision keeps its bare resolution spellings (HD1080, HD1080P)
	// in catalog-id grammar, so only the fhd/uhd heads — already
	// metadata vocabulary per prior rounds — extend. No real id shape
	// is displaced: the lookup's series keys are letter-runs (no
	// fhd1080p or uhd2160p series exists), the fhd series' raw ids are
	// numerically prefixed (15fhd00119) or five-digit zero-padded
	// (fhd00119) spellings that never offer the fused 2-4-digit-plus-
	// suffix shape — its three-digit-padded sibling (fhd015) already
	// rides the bare vocabulary's prior-round decision — and no
	// content id ends in P or I behind digits, since the marker tails
	// real ids carry are hd/ai/h.
	trailingQualityTagRegex = regexp.MustCompile(`(?i)\b(?:[hx]26[3-9](?:(?:8|10|12)bit)?|hi(?:10p?|444(?:pp)?)|ma(?:8|10|12)p|avc\d*|aac\d*|hevc\d*|vvc\d*|ac3|dts|flac|opus|truehd|vc1|av1|mp[34]|ddp\d*|eac3|divx\d*|xvid\d*|prores\d*|yuv\d*|rgb\d*|p0(?:10|16)|mpeg\d*|vp\d+|fhd\d{3,4}[pi]?|uhd\d{3,4}[pi]?|hdtv|hdr\d*|bt2020|bt709|rec709|smpte\d+|pq\d+|st2084|hlg\d*|ycbcr\d*|(?:bt|rec|st|smpte)[. ]?[1-9]\d{2,3}|(?:l?pcm|dts|flac|opus|e?ac3|truehd)[. ]?\d{3,4}|\d+(?:bit|point)\d+|(?:(?:` + streamingPlatformTagPrefixAlternation + `)?web(?:[-_. ]?(?:dl(?:rip)?|rip))?|remux|bluray|(?:bd|br|dvd)[-_. ]?rip)\d{3,4}[pi]?|` + `(?:` + codecProfileHeadAlternation + `)[-_. ](?:` + codecProfileWordAlternation + `)(?:[-_. ]?(?:` + codecProfileWordAlternation + `))*\d{3,4}|(?:` + fusedCodecProfileHeadAlternation + `)(?:` + codecProfileWordAlternation + `)+\d{3,4})\b`)
	// compoundSourceTagPrefixRegex recognizes the source-tag prefix —
	// web, bd, br, or dvd plus exactly one separator — ending where a
	// trailing-catalog candidate begins, so the candidate's quality veto
	// can span the compound spelling (WEB-DL2160, BD-RIP1080,
	// DVD-RIP1080) that the catalog scan split apart. The web head may
	// carry one of the enumerated streaming-platform abbreviations fused
	// directly onto it (NFWEB-, AMZNWEB-), with the abbreviation itself
	// starting at the leading boundary, so the platform-fused compound
	// extends the span exactly as the bare web head does while a leading
	// letter before the platform run (FWEB-, XNFWEB-) never does. The
	// bd, br, and dvd heads are real series, but the span extension
	// stays inert for them: the extended span must still match the
	// quality vocabulary, and no real bd, bdr, br, or dvd id carries a
	// rip fragment. The leading boundary requirement (start of text or a
	// non-alphanumeric character before the head) keeps the
	// word-boundary protections of the source class: fweb, xbd, and
	// 189web spellings never extend the span, and the near-miss heads
	// with leading letters stay protected too — dvdp and dvdes are real
	// series, so DVDP-RIP1080 keeps its RIP1080 fragment in id grammar
	// the way XBD-RIP1080 does.
	compoundSourceTagPrefixRegex = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])((?:` + streamingPlatformTagPrefixAlternation + `)?web|bd|br|dvd)[-_. ]$`)
	// compoundCodecProfileTagPrefixRegex recognizes the codec-profile
	// prefix — an audio codec head plus zero or more separated profile
	// words and exactly one trailing separator — ending where a
	// trailing-catalog candidate begins, so the candidate's quality
	// veto can span the profile-bearing compound spelling (DTS-HD192,
	// AAC-LC192, TRUEHD-ATMOS768) that the catalog scan split apart:
	// the fragment after the separator (HD192, LC192) arrives alone as
	// an id-shaped candidate while the DTS-HD/AAC-LC prefix belongs to
	// it, exactly as the DL2160 fragment belongs to its WEB- prefix.
	// The profile words may ride inside the prefix instead — DTS-HD
	// MA768 leaves the MA768 fragment standing — so the iterations cover
	// both layouts. The leading boundary before the head keeps the
	// class's word-boundary protections: xdts (XDTS-HD192) and
	// numerically prefixed (189dts1) spellings never extend the span,
	// and a profile-word fragment without a codec head (HD1080, LC1234
	// — the hd and lc series are real) stays id grammar.
	compoundCodecProfileTagPrefixRegex = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(` + codecProfileHeadAlternation + `)(?:[-_. ](?:` + codecProfileWordAlternation + `))*[-_. ]$`)
	trailingResolutionCatalogIDRegex   = regexp.MustCompile(`(?i)\b[a-z]+-(?:144|240|288|360|432|480|540|576|720|1080|2160)\b`)
	trailingResolutionQualityTagRegex  = regexp.MustCompile(`(?i)^(?:fhd|uhd|hd)-(?:144|240|288|360|432|480|540|576|720|1080|2160)$`)
	// qualitySeriesNumberRegex recognizes a consumed remaster phrase that is
	// display-quality vocabulary rather than a catalog id: a quality series
	// word (FHD/UHD/HD/SD) with a 3-4 digit resolution number. The plain
	// hyphenated trailing-id bounds (two digits, selected three digits,
	// six-plus digits) double as the quality-token veto — HD-720, FHD-1080,
	// and UHD-3840 are exactly the excluded shapes — so they cannot be
	// widened wholesale. But once the leading phrase is itself recognized
	// vocabulary, the boundary is already decided by the phrase: a trailing
	// hyphenated candidate with a plain series word is the real catalog id
	// at the reserved digit counts (one, four, five), and the phrase's
	// remaster marker moves onto it.
	qualitySeriesNumberRegex = regexp.MustCompile(`(?i)^(?:fhd|uhd|hd|sd)-\d{3,4}$`)
	// trailingQualitySeriesRegex vetoes hyphenated candidates whose series
	// word is itself quality vocabulary: a trailing FHD-1080 or UHD-3840
	// behind a quality phrase is more display metadata, not a catalog id.
	trailingQualitySeriesRegex = regexp.MustCompile(`(?i)^(?:fhd|uhd|hd|sd)-`)
	// trailingPlainHyphenatedIDRegex recognizes hyphenated candidates at
	// the digit counts the conservative trailing grammar reserves for the
	// quality veto: one, four, or five digits (ABC-1, ABC-1234, ABC-12345).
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
	// weakWordYearSeriesRegex captures the leading series word of a weak
	// word-year id — weakWordYearRegex guarantees a word-first shape — so
	// the raw-cid surfaces can apply the round-24 display-case axis to the
	// same token the fused normalization's word-year guard rejected.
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

// builtinQualityShadowsContentID reports whether the builtin-captured id is
// itself nothing but a quality tag (x265, FHD720): such tags must never win
// when a stronger raw content id appears elsewhere in the name.
func builtinQualityShadowsContentID(name, id string) bool {
	lower := strings.ToLower(id)
	if trailingQualityTagRegex.FindString(lower) != lower {
		return false
	}
	idText, _ := contentIDPrefixMatch(name)
	return idText != ""
}

// Anchor the existing vocabulary so real hyphenated ids such as DTS-24 do
// not become quality tags merely because their series word names a codec.
var builtinQualitySpanRegex = regexp.MustCompile(`^(?:` + trailingQualityTagRegex.String() + `)$`)

// preferBuiltinAfterQuality advances only a leading quality match to the
// first later non-quality built-in candidate. Standalone tags retain their
// legacy fallback, and a non-quality raw content-id candidate keeps its
// existing tier precedence. A DL2160 fragment inside WEB-DL2160 is still
// quality metadata. Returning the selected suffix preserves marker/part offsets.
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

// trailingCandidateVetoSpan returns the span a trailing-catalog candidate is
// vetted against as a quality tag: the candidate itself, or the candidate
// extended back over a compound source-tag prefix (web — optionally
// fused behind an enumerated streaming-platform abbreviation — bd, br,
// or dvd, plus one separator) or a codec-profile prefix (an audio codec head plus its
// profile words and one separator) that directly precedes it. The catalog
// scan splits
// compound source spellings at their separator — WEB-DL2160 leaves the
// DL2160 fragment standing alone as an id-shaped candidate while the
// WEB- prefix belongs to it — so the veto must see the compound
// spelling for the vocabulary's digit bound to decide it as a whole.
// The leading boundary before the prefix keeps the class's
// word-boundary protections: fweb (FWEB-DL2160), xnfweb
// (XNFWEB-DL2160), xbd (XBD-RIP1080), and numerically prefixed
// (189WEB-DL1, 189dts1) spellings never extend.
// The two prefix recognizers are checked independently against the
// candidate's own start: a codec head never sits inside a web compound's
// head, so at most one of them matches the same text ending, and the
// codec-profile span covers the profile word riding on either side of
// the split — DTS-HD192 leaves HD192 standing, and DTS-HD MA768 leaves
// MA768 standing the same way.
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

// fusedRemasterSubmatchIndex returns the submatch index of the leftmost
// compact remaster spelling in name: the legacy grammar (1-3- and 6-digit
// numbers on any series word or the t28 tail) or the long-number display
// grammar (non-padded 4-5 digits on a 3+-letter series). Both grammars
// share the capture layout (series, number, E/Z suffix, marker, part
// label, part digits), so the caller's index handling is uniform. The
// leftmost match wins so an earlier display-number spelling is not
// displaced by a later legacy spelling.
func fusedRemasterSubmatchIndex(name string) []int {
	m := fusedRemasterRegex.FindStringSubmatchIndex(name)
	long := fusedLongNumberRemasterRegex.FindStringSubmatchIndex(name)
	if long != nil && (m == nil || long[0] < m[0]) {
		return long
	}
	return m
}

// catalogSeriesReleaseNumber reports whether a 4-5-digit number riding a
// 4+-letter series word is a catalog release number rather than a prose
// year phrase, on two axes a word-year never satisfies jointly. The series
// must be a real catalog series — present in the r18.dev content-id prefix
// lookup — and the built-in matcher itself must support the series+number
// spelling as a catalog id, which bounds the series to the amateur
// alternative's 3-6 letters and the number to its 3-4 digits (MIAA1234,
// ABCD1234; five-digit numbers and 7+-letter words like BIRTHDAY2024 have
// no builtin series shape). Both axes are case-insensitive — the lookup
// key lowercases the series word and the builtin pattern carries (?i) —
// so a lowercase spelling of a real catalog series (miaa1234hd,
// miaa.1234.hd) bypasses the word-year bail exactly as its uppercase
// sibling does: the round-24 case axis was meant to separate prose words
// from catalog series, but a real catalog series spelled lowercase is
// still a catalog series, so the discriminator is series-hood, not case.
// Prose year phrases fail at least one axis: non-series words (birthday,
// sample, vacation — none is a series in the lookup) fail the catalog axis
// in every casing, even when the builtin pattern would match the spelling
// (sample is six letters and sample2024 already matches the amateur
// alternative), and words or numbers beyond the builtin series shapes
// (BIRTHDAY2024, MIAA12345) fail the builtin-support axis and keep the raw
// tier-2 path. The builtin match must span the whole series+number so a
// partial hit inside a longer word cannot masquerade as catalog support.
func catalogSeriesReleaseNumber(series, number string, builtinPattern *regexp.Regexp) bool {
	seriesNumber := series + number
	loc := builtinPattern.FindStringIndex(seriesNumber)
	if loc == nil || loc[0] != 0 || loc[1] != len(seriesNumber) {
		return false
	}
	_, ok := r18devdump.ContentIDPrefixLookup[strings.ToLower(series)]
	return ok
}

// proseWordYearID reports whether a compact marker-tail id — the shape the
// raw-cid surfaces would accept as a marker-bearing token — is a lowercase
// prose word-year phrase (vacation2024hd, birthday2024ai) rather than a raw
// content id. The predicate is the one the fused normalization's word-year
// guard uses (weakWordYearRegex), bounded for the raw-cid surfaces: a
// zero-padded number is raw-cid evidence (the round-11 classifier —
// mide00968h and abeauty00123hd keep their raw ids), and a display-cased
// series word — the round-24 display-case axis, retired from the bypass by
// the round-36a series-hood fix but kept for the raw tier — marks a
// catalog spelling rather than prose (BIRTHDAY2024HD and MIAA12345HD keep
// the raw tier-2 id, and catalog-supported spellings — MIAA1234HD and its
// lowercase sibling miaa1234hd — canonicalize in the fused normalization
// before this tier ever runs).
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
	// Word-year guard: a 4-5-digit number on a 4+-letter word is a year,
	// not a catalog number, on both separator-bearing surfaces (Vacation
	// 2024 HD) and the compact long-number grammar (vacation2024hd). The
	// legacy compact numbers (1-3, 6 digits) never collide with a year and
	// keep their guard-free path. The exception is a real catalog series
	// the built-in matcher itself supports: MIAA1234HD is a display release
	// number, not a word plus a year, so the guard bypasses only the
	// shapes catalogSeriesReleaseNumber accepts — in any casing, since the
	// discriminator is series-hood rather than display case (miaa1234hd and
	// miaa.1234.hd canonicalize too) — and every other word-year spelling
	// keeps the bail.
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
	// Part labels (part-2, pt 3) are not catalog ids and must not suppress
	// the fused normalization.
	remainder := remasterPartLabelRegex.ReplaceAllString(name[m[1]:], "")
	// Compact codec/resolution tags (x265, FHD720) also match the trailing id
	// alternatives; they are tags, not replacement ids, so veto the suppression.
	for _, candidateIndex := range trailingCatalogIDRegex.FindAllStringIndex(remainder, -1) {
		candidate := remainder[candidateIndex[0]:candidateIndex[1]]
		// A compound source tag or codec-profile spelling splits at its
		// separator in the catalog scan, so the fragment arrives as a
		// standalone candidate while the prefix belongs to it: the veto
		// spans the compound spelling and the vocabulary decides it as a
		// whole.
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
	// A quality-phrased remaster (FHD 1080 HD ABC-1234) leaves the real
	// catalog id in the remainder at the digit counts the grammars above
	// reserve for the quality veto; with the phrase itself recognized
	// vocabulary, those counts are safe for a plain series word, and the
	// phrase's marker belongs to the trailing id.
	if qualitySeriesNumberRegex.MatchString(name[m[2]:m[3]] + "-" + name[m[4]:m[5]]) {
		for _, candidateIndex := range trailingPlainHyphenatedIDRegex.FindAllStringIndex(remainder, -1) {
			candidate := remainder[candidateIndex[0]:candidateIndex[1]]
			if trailingQualityTagRegex.MatchString(candidate) || trailingQualitySeriesRegex.MatchString(candidate) {
				continue
			}
			return candidate + "-" + name[m[8]:m[9]] + remainder[candidateIndex[1]:]
		}
	}
	// A separator between the number and the E/Z catalog suffix
	// (IPX-535-Z-HD, IPX.535.Z.HD) is spliced out of the remainder so the
	// suffix stays fused to the number in the canonical spelling
	// (IPX-535Z-HD) the built-in tier parses — the same separator-stripped
	// tail the scraper identity parsers read from a display id. The suffix
	// group participates with at most one separator in front (see
	// separatedRemasterRegex), so the splice removes that one character —
	// the separator sitting immediately before the captured suffix letter —
	// and the part-label offset below shifts with it; the fused grammars
	// never carry the separator, so their spellings are untouched.
	rest := name[m[4]:]
	suffixSep := 0
	if m[6] > m[5] {
		sepAt := m[6] - m[4] - 1
		rest = rest[:sepAt] + rest[sepAt+1:]
		suffixSep = 1
	}
	// A fused part label directly after the marker (rct156hdcd2) is split
	// off with a separator so the builtin marker and part detection see the
	// canonical hyphenated spelling (rct-156hd-cd2).
	if m[10] >= 0 {
		labelStart := m[10] - m[4] - suffixSep
		rest = rest[:labelStart] + "-" + rest[labelStart:]
	}
	// A prefix-free compact t28 tail with a three-digit number reads as the
	// T-series release T-28123H (catalog-prefixed or separator-pinned forms
	// stay T28-123).
	if fused && strings.EqualFold(name[m[2]:m[3]], "t28") && m[5]-m[4] == 3 {
		return name[:m[2]] + "t-28" + rest
	}
	return name[:m[3]] + "-" + rest
}

// splitRemasterMarker splits a marker-bearing remainder into the folded
// marker spelling, the E/Z catalog suffix letter riding in front of the
// marker, and the post-marker remainder. The separated catalog-suffix
// spelling on the hyphenated family (IPX-535-Z-HD leaves "-Z-HD" after
// the built-in tier's id) is parsed here — the hyphenated series-number
// form never enters the separated remaster grammar, and the built-in
// pattern cannot capture a suffix the separator splits from the number,
// so the suffix letter rides onto the caller's id the same way the folded
// marker does (IPX-535 + Z + H -> IPX-535ZH). A remainder with no marker
// keeps its empty spelling, empty suffix, and the remainder verbatim.
func splitRemasterMarker(remainder string) (string, string, string) {
	remainder = strings.TrimSpace(remainder)
	m := reRemasterRemainder.FindStringSubmatchIndex(remainder)
	if m == nil {
		return "", "", remainder
	}
	marker := strings.ToUpper(remainder[m[4]:m[5]])
	// H/HD before codec digits stays ambiguous (H.264-class), but AI is an
	// explicit release marker and must survive a following codec tag, and a
	// resolution tag (720p, 1080i) is not a codec spelling.
	if marker != "AI" && remasterCodecTailRegex.MatchString(remainder[m[5]:]) && !resolutionTailRegex.MatchString(remainder[m[5]:]) {
		return "", "", remainder
	}
	catalogSuffix := ""
	if m[2] >= 0 {
		catalogSuffix = strings.ToUpper(remainder[m[2]:m[3]])
	}
	return marker, catalogSuffix, remainder[m[5]:]
}

func remasterMarkerSpelling(remainder string) (string, string) {
	spelling, catalogSuffix, _ := splitRemasterMarker(remainder)
	return spelling, catalogSuffix
}

func foldRemasterMarker(spelling string) string {
	if spelling == "HD" {
		return "H"
	}
	return spelling
}

// remasterBarePartCeiling bounds the plain part numbers accepted directly
// after a consumed remaster marker: 24 and above are fps shorthands
// (24/25/30/50/60), not plausible part counts.
const remasterBarePartCeiling = 23

var bareNumericPartSuffixRegex = regexp.MustCompile(`^-\d{1,2}$`)

// isFPSLikeBarePartNumber reports whether a part detected right after a
// consumed remaster marker is a bare numeric in fps-shorthand range
// ("IPX-535-HD-60"): such numbers are quality metadata, not part numbers.
// Labeled parts (cd2, pt2) and small plain numbers stay parts.
func isFPSLikeBarePartNumber(num int, partSuffix string) bool {
	return num > remasterBarePartCeiling && bareNumericPartSuffixRegex.MatchString(partSuffix)
}

// rawTokenCandidateEnd returns the candidate end offset relative to the
// token start, or isCandidate=false when the token cannot back a content-id
// candidate. A token carrying a fused part-label tail (1rct00156hcd2) is a
// candidate only up to the label when the trimmed spelling is itself strong
// or zero-padded, so the label feeds part detection instead of malforming
// the id; the full token stays a candidate when only the whole spelling is
// strong (118cd2). A trimmed spelling that ends in an explicit remaster
// marker (156HDvol2) is display-id debris — the number, marker, and part
// label tail of a hyphenated release name — and backs no candidate at any
// length: the builtin tier's marker handling owns it, so it never displaces
// the display id as a raw content id. A lowercase prose word-year — the
// same token the fused normalization's word-year guard rejected — is not a
// candidate at any length either (see proseWordYearID), so the marker-tail
// fallback and the token scan cannot disagree about the phrase.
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

// remasterPartLabelDebris reports whether a raw token or content-id shape
// match is display-id debris rather than a raw content id: a number and
// explicit remaster marker directly followed by a fused part label
// (156HDvol2 — the tail of "RCT-156-HD-vol2"). The marker is restricted to
// the explicit HD/AI spellings because bare H ends real series spellings in
// the r18.dev content-id prefix lookup (hcd, hhcd, hpt, lhpt, qhcd), so
// ids like 300hcd12 keep their id grammar; no series ends in hd or ai
// directly before a part label, and the label's 1-2 digit bound keeps the
// zero-padded numbers of real numerically prefixed ids out.
func remasterPartLabelDebris(token string) bool {
	loc := fusedPartLabelTailRegex.FindStringIndex(token)
	if loc == nil {
		return false
	}
	return explicitMarkerTailRegex.MatchString(token[:loc[0]])
}

// contentIDPrefixMatch extracts a content-id prefix from a stem, returning the
// captured id text and the post-id remainder (which may carry part suffixes).
// contentIDCandidate locates the raw content id the name should resolve to.
// The leftmost shape match wins unless it is a weak prefixless form without a
// marker tail (a word plus a year, e.g. birthday2024) or a lowercase prose
// word-year whose marker tail is a quality phrase rather than release
// metadata (vacation2024hd). Weak forms are only accepted when a
// numeric-prefixed or marker-bearing raw id later in the name corroborates
// them.
func contentIDCandidate(s string) (start, end int, ok bool) {
	m := contentIDShapeRegex.FindStringSubmatchIndex(s)
	if m == nil {
		return 0, 0, false
	}
	id := s[m[2]:m[3]]
	// A marker tail does not corroborate a prose word-year: the compact
	// word/year/quality phrase (vacation2024hd) is rejected by the fused
	// normalization's word-year guard, and this raw-marker fallback must not
	// re-accept the same token as a content id. The token flows on like the
	// weak prefixless form below: a genuine raw id later in the name still
	// wins, and without one there is no candidate.
	if remasterMarkerTailRegex.MatchString(id) && !proseWordYearID(id) {
		return m[2], m[3], true
	}
	if isResolutionToken(id) || trailingQualityTagRegex.MatchString(trailingCandidateVetoSpan(s, []int{m[2], m[3]})) || remasterPartLabelDebris(id) {
		// The leftmost shape hit is a resolution token, quality tag, or
		// marker+part-label debris (156HDvol2); it never becomes the
		// candidate, but a strong raw id later in the name still wins, as
		// with the weak standalone-token case. Without one, there is no
		// candidate.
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
	// The raw candidate scan starts after the underscore. Restore only the
	// adjacent, already-supported channel spelling of this selected span;
	// neither an earlier duplicate nor a partial/malformed CID can extend it.
	if channel := channelContentIDPrefixRegex.FindStringSubmatchIndex(s[:end]); channel != nil && channel[2]+2 == start {
		start = channel[2]
	}
	return s[start:end], strings.TrimSpace(s[end:])
}

func matchContentIDShape(s string) string {
	idText, _ := contentIDPrefixMatch(s)
	if idText == "" {
		return ""
	}
	return strings.ToUpper(idText)
}

func isResolutionToken(idText string) bool {
	return resolutionTokenRegex.MatchString(idText) || framerateTokenRegex.MatchString(idText)
}
