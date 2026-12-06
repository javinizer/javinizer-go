package remasterid

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTailMethodsAndCanonicalFormatting(t *testing.T) {
	hd := Tail{Series: "rct", Number: "00156", Suffix: "z", Marker: "hd"}
	assert.Equal(t, "h", hd.FoldedMarker())
	assert.Equal(t, "H", hd.DisplayMarker())
	assert.Equal(t, "156", hd.TrimmedNumber())
	assert.Equal(t, "RCT-00156ZH", hd.CanonicalDisplayID())
	assert.Equal(t, "rct\x00156\x00z\x00h", hd.IdentityKey())

	ai := Tail{Series: "dv", Number: "818", Suffix: "", Marker: "ai"}
	assert.Equal(t, "ai", ai.FoldedMarker())
	assert.Equal(t, "AI", ai.DisplayMarker())
	assert.Equal(t, "DV-818AI", ai.CanonicalDisplayID())

	assert.Equal(t, "RCT-156H", CanonicalDisplayID("RCT-156-HD"))
	assert.Equal(t, "DV-818AI", CanonicalDisplayID("dv-818ai"))
	assert.Equal(t, "T-28123H", CanonicalDisplayID("T-28123-HD"))
	assert.Equal(t, "T28-123H", CanonicalDisplayID("T28-123-HD"))
	assert.Equal(t, "T-281234H", CanonicalDisplayID("t281234h"))
	assert.Equal(t, "PLAIN", CanonicalDisplayID("plain"))
}

func TestHelpers(t *testing.T) {
	assert.True(t, T28TailDecodesTSeries("123"))
	assert.True(t, T28TailDecodesTSeries("1234"))
	assert.False(t, T28TailDecodesTSeries("00123"))
	assert.False(t, T28TailDecodesTSeries("12"))

	assert.True(t, IsProvenT28Prefix("9"))
	assert.True(t, IsProvenT28Prefix("1"))
	assert.True(t, IsProvenT28Prefix("h_003"))
	assert.False(t, IsProvenT28Prefix("55"))

	assert.Equal(t, "156", TrimNumberZeros("00156"))
	assert.Equal(t, "0", TrimNumberZeros("000"))
	assert.Equal(t, "0", TrimNumberZeros(""))

	assert.Equal(t, "h", FoldMarker("hd"))
	assert.Equal(t, "H", FoldMarker("HD"))
	assert.Equal(t, "ai", FoldMarker("ai"))
	assert.Equal(t, "AI", FoldMarker("AI"))

	assert.True(t, HasSeparator("RCT-156"))
	assert.True(t, HasSeparator("RCT\u00a0156"))
	assert.False(t, HasSeparator("rct156"))

	assert.Equal(t, "rct156h!", CompactSeparators(" RCT-156_H! "))
	assert.Equal(t, "rct156h", CompactAlnum(" RCT-156_H! "))

	assert.True(t, IsUnderscoreCID("h_003abc00123hd"))
	assert.False(t, IsUnderscoreCID("abc-123"))
	assert.True(t, IsCompactOrChannelCID("h_003abc00123hd"))
	assert.True(t, IsCompactOrChannelCID("1rct00156h"))
	assert.False(t, IsCompactOrChannelCID("RCT-156-HD"))

	assert.Equal(t, "003abc00123hd", StripChannelPrefix("h_003abc00123hd"))
	assert.Equal(t, "rct-156-hd", StripChannelPrefix("rct-156-hd"))

	assert.True(t, IsRawCIDShape("h_003abc00123hd"))
	assert.True(t, IsRawCIDShape("1rct00156h"))
	assert.True(t, IsRawCIDShape("lulu00441ai"))
	assert.True(t, IsRawCIDShape("t28123h"))
	assert.False(t, IsRawCIDShape("RCT-156H"))
	assert.False(t, IsRawCIDShape("abc12345h"))
	assert.False(t, IsRawCIDShape("t281234h"))
}

func TestStripRentalSuffix(t *testing.T) {
	assert.Equal(t, "118abp00420", StripRentalSuffix("118abp00420r"))
	assert.Equal(t, "1rct00156h", StripRentalSuffix("1rct00156hr"))
	assert.Equal(t, "1rct00156hd", StripRentalSuffix("1rct00156hdr"))
	assert.Equal(t, "dv00899ai", StripRentalSuffix("dv00899air"))
	assert.Equal(t, "h_003abc00123hd", StripRentalSuffix("h_003abc00123hdr"))
	assert.Equal(t, "abw-121-hdr", StripRentalSuffix("ABW-121-HDR"))
	assert.Equal(t, "dv00899ar", StripRentalSuffix("dv00899ar"))
	assert.Equal(t, "r", StripRentalSuffix("r"))

	assert.Equal(t, "1RCT00156H", StripRentalSuffixPreserveCase(" 1RCT00156HR "))
	assert.Equal(t, "DV-818AI", StripRentalSuffixPreserveCase(" DV-818AI "))
}

func TestSplitAndParseTail(t *testing.T) {
	series, rest, ok := SplitSeparatorSeriesTail("t-28123-hd")
	require.True(t, ok)
	assert.Equal(t, "t", series)
	assert.Equal(t, "28123hd", rest)

	_, _, ok = SplitSeparatorSeriesTail("t28123hd")
	assert.False(t, ok)
	_, _, ok = SplitSeparatorSeriesTail("???-156h")
	assert.False(t, ok)

	tail, ok := ParseTail("T-28123-HD")
	require.True(t, ok)
	assert.Equal(t, Tail{Series: "t", Number: "28123", Suffix: "", Marker: "hd"}, tail)

	tail, ok = ParseTail("T28-123-HD")
	require.True(t, ok)
	assert.Equal(t, Tail{Series: "t28", Number: "123", Suffix: "", Marker: "hd"}, tail)

	tail, ok = ParseTail("t28123h")
	require.True(t, ok)
	assert.Equal(t, Tail{Series: "t", Number: "28123", Suffix: "", Marker: "h"}, tail)

	tail, ok = ParseTail("h_003t28123h")
	require.True(t, ok)
	assert.Equal(t, Tail{Series: "t28", Number: "123", Suffix: "", Marker: "h"}, tail)

	_, ok = ParseTail("ABW-121-HDR")
	assert.False(t, ok)
}

func TestAnchoredSeriesAndUnprovenT28(t *testing.T) {
	assert.True(t, AnchoredCIDSeriesMatches("t28123h", "t"))
	assert.False(t, AnchoredCIDSeriesMatches("t28123h", "t28"))
	assert.True(t, AnchoredCIDSeriesMatches("9t28123h", "t28"))
	assert.False(t, AnchoredCIDSeriesMatches("9t28123h", "t"))
	assert.True(t, AnchoredCIDSeriesMatches("h_003t28123h", "t28"))
	assert.True(t, AnchoredCIDSeriesMatches("1rct00156h", "rct"))
	assert.False(t, AnchoredCIDSeriesMatches("t28123", "t"))

	tail, unproven := UnprovenT28CIDNumber("55t28123h")
	assert.True(t, unproven)
	assert.Equal(t, "123", tail)

	tail, unproven = UnprovenT28CIDNumber("h_999t28123hd")
	assert.True(t, unproven)
	assert.Equal(t, "123", tail)

	_, unproven = UnprovenT28CIDNumber("9t28123h")
	assert.False(t, unproven)
	_, unproven = UnprovenT28CIDNumber("1t28123h")
	assert.False(t, unproven)
	_, unproven = UnprovenT28CIDNumber("h_003t28123h")
	assert.False(t, unproven)
	_, unproven = UnprovenT28CIDNumber("1rct00156h")
	assert.False(t, unproven)
}

func TestParseAnchoredMarkerCIDAndPadding(t *testing.T) {
	folded, suffix, ok := ParseAnchoredMarkerCID("rct00156zh")
	require.True(t, ok)
	assert.Equal(t, "h", folded)
	assert.Equal(t, "z", suffix)

	folded, suffix, ok = ParseAnchoredMarkerCID("rct00156ehd")
	require.True(t, ok)
	assert.Equal(t, "h", folded)
	assert.Equal(t, "e", suffix)

	folded, suffix, ok = ParseAnchoredMarkerCID("dv00899ai")
	require.True(t, ok)
	assert.Equal(t, "ai", folded)
	assert.Equal(t, "", suffix)

	_, _, ok = ParseAnchoredMarkerCID("rct00156")
	assert.False(t, ok)
	_, _, ok = ParseAnchoredMarkerCID("rct00156v")
	assert.False(t, ok)
	_, _, ok = ParseAnchoredMarkerCID("rct00156uh")
	assert.False(t, ok)

	assert.Equal(t, "1rct156h", NormalizeCIDPadding("1rct00156h"))
	assert.Equal(t, "h_003abc123hd", NormalizeCIDPadding("h_003abc00123hd"))
	assert.Equal(t, "1abc0h", NormalizeCIDPadding("1abc00000h"))
	assert.Equal(t, "1rct00156", NormalizeCIDPadding("1rct00156"))

	assert.True(t, RawCIDEqual("1rct00156h", "1rct156h"))
	assert.True(t, RawCIDEqual("55t28123h", "55T28123HR"))
	assert.False(t, RawCIDEqual("55t28123h", "55t2800123h"))
	assert.False(t, RawCIDEqual("1t2800123h", "55t28123h"))
}

func TestDisplayAndRawMatching(t *testing.T) {
	assert.True(t, DisplayIDsMatch("RCT-156-HD", "RCT-00156H"))
	assert.False(t, DisplayIDsMatch("T-28123-HD", "T28-123-HD"))
	assert.True(t, DisplayIDsMatch("PLAIN-123", "plain123"))
	assert.Equal(t, "rct156h", FoldCompactDisplay("RCT-00156-HD"))
	assert.Equal(t, "dv818ai", FoldCompactDisplay("DV-00818-AI"))

	assert.True(t, RawDisplayMatchesCID("1rct00156h", "RCT-156-HD"))
	assert.False(t, RawDisplayMatchesCID("1rct00156h", "RCT-157-HD"))
	assert.True(t, RawDisplayMatchesCID("dv00899ai", "DV-818-AI"))
	assert.False(t, RawDisplayMatchesCID("dv00899ai", "ABC-818-AI"))
	assert.False(t, RawDisplayMatchesCID("plain", "RCT-156-HD"))
	assert.True(t, RawDisplayMatchesCID("55t28123h", "T-28123-HD"))
	assert.True(t, RawDisplayMatchesCID("55t28123h", "T28-123-HD"))
	assert.False(t, RawDisplayMatchesCID("55t28123h", "55t28123h"))
}

func TestCatalogPrefixAndSplitMarkerTailUpper(t *testing.T) {
	assert.Equal(t, "RCT", StripCompactCatalogPrefix("1", "RCT"))
	assert.Equal(t, "RCT", StripCompactCatalogPrefix("1038", "RCT"))
	assert.Equal(t, "12345RCT", StripCompactCatalogPrefix("12345", "RCT"))
	assert.Equal(t, "RCT", StripCompactCatalogPrefix("", "RCT"))

	base, suf, marker, ok := SplitMarkerTailUpper("IPX535ZHHD")
	require.True(t, ok)
	assert.Equal(t, "IPX535", base)
	assert.Equal(t, "Z", suf)
	assert.Equal(t, "H", marker)

	base, suf, marker, ok = SplitMarkerTailUpper("DV818EAI")
	require.True(t, ok)
	assert.Equal(t, "DV818", base)
	assert.Equal(t, "E", suf)
	assert.Equal(t, "AI", marker)

	_, _, _, ok = SplitMarkerTailUpper("IPX535")
	assert.False(t, ok)
	_, _, _, ok = SplitMarkerTailUpper("AI")
	assert.False(t, ok)
	_, _, _, ok = SplitMarkerTailUpper("IPX535Z")
	assert.False(t, ok)
	_, _, _, ok = SplitMarkerTailUpper("IPX535HX")
	assert.False(t, ok)
}
