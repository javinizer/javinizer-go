package remasterid

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTailMethodsAndHelpers(t *testing.T) {
	hd := Tail{Series: "rct", Number: "00156", Suffix: "z", Marker: "hd"}
	assert.Equal(t, []string{"h", "H", "156", "RCT-00156ZH", "rct\x00156\x00z\x00h"}, []string{
		hd.FoldedMarker(), hd.DisplayMarker(), hd.TrimmedNumber(), hd.CanonicalDisplayID(), hd.IdentityKey(),
	})
	ai := Tail{Series: "dv", Number: "818", Marker: "ai"}
	assert.Equal(t, []string{"ai", "AI", "DV-818AI"}, []string{ai.FoldedMarker(), ai.DisplayMarker(), ai.CanonicalDisplayID()})

	checkStr := func(fn func(string) string, pairs [][2]string) {
		for _, p := range pairs {
			assert.Equal(t, p[1], fn(p[0]), p[0])
		}
	}
	checkBool := func(fn func(string) bool, tVals, fVals []string) {
		for _, s := range tVals {
			assert.True(t, fn(s), s)
		}
		for _, s := range fVals {
			assert.False(t, fn(s), s)
		}
	}

	checkStr(CanonicalDisplayID, [][2]string{{"RCT-156-HD", "RCT-156H"}, {"dv-818ai", "DV-818AI"}, {"T-28123-HD", "T-28123H"}, {"T28-123-HD", "T28-123H"}, {"t281234h", "T-281234H"}, {"plain", "PLAIN"}})
	checkStr(TrimNumberZeros, [][2]string{{"00156", "156"}, {"000", "0"}, {"", "0"}})
	checkStr(FoldMarker, [][2]string{{"hd", "h"}, {"HD", "H"}, {"ai", "ai"}, {"AI", "AI"}})
	checkStr(CompactSeparators, [][2]string{{" RCT-156_H! ", "rct156h!"}})
	checkStr(CompactAlnum, [][2]string{{" RCT-156_H! ", "rct156h"}})
	checkStr(StripChannelPrefix, [][2]string{{"h_003abc00123hd", "003abc00123hd"}, {"rct-156-hd", "rct-156-hd"}})
	checkStr(StripRentalSuffix, [][2]string{{"118abp00420r", "118abp00420"}, {"1rct00156hr", "1rct00156h"}, {"1rct00156hdr", "1rct00156hd"}, {"dv00899air", "dv00899ai"}, {"h_003abc00123hdr", "h_003abc00123hd"}, {"ABW-121-HDR", "abw-121-hdr"}, {"dv00899ar", "dv00899ar"}, {"r", "r"}})
	checkStr(StripRentalSuffixPreserveCase, [][2]string{{" 1RCT00156HR ", "1RCT00156H"}, {" DV-818AI ", "DV-818AI"}})
	checkStr(NormalizeCIDPadding, [][2]string{{"1rct00156h", "1rct156h"}, {"h_003abc00123hd", "h_003abc123hd"}, {"1abc00000h", "1abc0h"}, {"1rct00156", "1rct00156"}})
	checkStr(FoldCompactDisplay, [][2]string{{"RCT-00156-HD", "rct156h"}, {"DV-00818-AI", "dv818ai"}})

	checkBool(T28TailDecodesTSeries, []string{"123", "1234"}, []string{"00123", "12"})
	checkBool(IsProvenT28Prefix, []string{"9", "1", "h_003"}, []string{"55"})
	checkBool(HasSeparator, []string{"RCT-156", "RCT\u00a0156"}, []string{"rct156"})
	checkBool(IsUnderscoreCID, []string{"h_003abc00123hd"}, []string{"abc-123"})
	checkBool(IsCompactOrChannelCID, []string{"h_003abc00123hd", "1rct00156h"}, []string{"RCT-156-HD"})
	checkBool(IsRawCIDShape, []string{"h_003abc00123hd", "1rct00156h", "lulu00441ai", "t28123h"}, []string{"RCT-156H", "abc12345h", "t281234h"})
}

func TestSplitParseAndMatching(t *testing.T) {
	series, rest, ok := SplitSeparatorSeriesTail("t-28123-hd")
	require.True(t, ok)
	assert.Equal(t, [2]string{"t", "28123hd"}, [2]string{series, rest})
	for _, bad := range []string{"t28123hd", "???-156h"} {
		_, _, ok = SplitSeparatorSeriesTail(bad)
		assert.False(t, ok, bad)
	}

	for _, tc := range []struct {
		in   string
		want Tail
		ok   bool
	}{
		{"T-28123-HD", Tail{Series: "t", Number: "28123", Marker: "hd"}, true},
		{"T28-123-HD", Tail{Series: "t28", Number: "123", Marker: "hd"}, true},
		{"t28123h", Tail{Series: "t", Number: "28123", Marker: "h"}, true},
		{"h_003t28123h", Tail{Series: "t28", Number: "123", Marker: "h"}, true},
		{"ABW-121-HDR", Tail{}, false},
	} {
		got, ok := ParseTail(tc.in)
		assert.Equal(t, tc.ok, ok, tc.in)
		if tc.ok {
			assert.Equal(t, tc.want, got, tc.in)
		}
	}

	checkPair := func(fn func(string, string) bool, tPairs, fPairs [][2]string) {
		for _, p := range tPairs {
			assert.True(t, fn(p[0], p[1]), p)
		}
		for _, p := range fPairs {
			assert.False(t, fn(p[0], p[1]), p)
		}
	}
	checkPair(AnchoredCIDSeriesMatches,
		[][2]string{{"t28123h", "t"}, {"9t28123h", "t28"}, {"h_003t28123h", "t28"}, {"1rct00156h", "rct"}},
		[][2]string{{"t28123h", "t28"}, {"9t28123h", "t"}, {"t28123", "t"}})
	checkPair(RawCIDEqual,
		[][2]string{{"1rct00156h", "1rct156h"}, {"55t28123h", "55T28123HR"}},
		[][2]string{{"55t28123h", "55t2800123h"}, {"1t2800123h", "55t28123h"}})
	checkPair(DisplayIDsMatch,
		[][2]string{{"RCT-156-HD", "RCT-00156H"}, {"PLAIN-123", "plain123"}},
		[][2]string{{"T-28123-HD", "T28-123-HD"}})
	checkPair(RawDisplayMatchesCID,
		[][2]string{{"1rct00156h", "RCT-156-HD"}, {"dv00899ai", "DV-818-AI"}, {"55t28123h", "T-28123-HD"}, {"55t28123h", "T28-123-HD"}},
		[][2]string{{"1rct00156h", "RCT-157-HD"}, {"dv00899ai", "ABC-818-AI"}, {"plain", "RCT-156-HD"}, {"55t28123h", "55t28123h"}})

	for _, in := range []string{"55t28123h", "h_999t28123hd"} {
		tail, unproven := UnprovenT28CIDNumber(in)
		assert.True(t, unproven, in)
		assert.Equal(t, "123", tail, in)
	}
	for _, in := range []string{"9t28123h", "1t28123h", "h_003t28123h", "1rct00156h"} {
		_, unproven := UnprovenT28CIDNumber(in)
		assert.False(t, unproven, in)
	}

	for _, tc := range [][3]string{{"rct00156zh", "h", "z"}, {"rct00156ehd", "h", "e"}, {"dv00899ai", "ai", ""}} {
		folded, suf, ok := ParseAnchoredMarkerCID(tc[0])
		require.True(t, ok, tc[0])
		assert.Equal(t, [2]string{tc[1], tc[2]}, [2]string{folded, suf})
	}
	for _, bad := range []string{"rct00156", "rct00156v", "rct00156uh"} {
		_, _, ok := ParseAnchoredMarkerCID(bad)
		assert.False(t, ok, bad)
	}

	for _, tc := range [][3]string{{"1", "RCT", "RCT"}, {"1038", "RCT", "RCT"}, {"12345", "RCT", "12345RCT"}, {"", "RCT", "RCT"}} {
		assert.Equal(t, tc[2], StripCompactCatalogPrefix(tc[0], tc[1]))
	}
	for _, tc := range [][4]string{{"IPX535ZHHD", "IPX535", "Z", "H"}, {"DV818EAI", "DV818", "E", "AI"}} {
		base, suf, marker, ok := SplitMarkerTailUpper(tc[0])
		require.True(t, ok, tc[0])
		assert.Equal(t, [3]string{tc[1], tc[2], tc[3]}, [3]string{base, suf, marker})
	}
	for _, bad := range []string{"IPX535", "AI", "IPX535Z", "IPX535HX"} {
		_, _, _, ok := SplitMarkerTailUpper(bad)
		assert.False(t, ok, bad)
	}
}
