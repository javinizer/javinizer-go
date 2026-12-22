package matcher

import (
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mr(path, id string, part int, suf, pat, trailing string, multi bool) MatchResult {
	return MatchResult{
		ID: id, PartNumber: part, PartSuffix: suf, MultipartPattern: pat,
		TrailingPrefix: trailing, IsMultiPart: multi, File: models.FileMatchInfo{Path: path},
	}
}

func TestMatcher_InvalidRegex(t *testing.T) {
	_, err := NewMatcher(&Config{RegexEnabled: true, RegexPattern: `[invalid(regex`})
	assert.Error(t, err)
}

func TestValidateMultipartInDirectory(t *testing.T) {
	testCases := []struct {
		name          string
		results       []MatchResult
		expectedMulti []bool
	}{
		{
			name:          "single letter suffix - NOT multipart",
			results:       []MatchResult{mr("/v/ABW-121-C.mp4", "ABW-121", 3, "-C", PatternLetter, "", false)},
			expectedMulti: []bool{false},
		},
		{
			name: "multiple letter files same ID - IS multipart",
			results: []MatchResult{
				mr("/v/ABW-121-A.mp4", "ABW-121", 1, "-A", PatternLetter, "", false),
				mr("/v/ABW-121-B.mp4", "ABW-121", 2, "-B", PatternLetter, "", false),
			},
			expectedMulti: []bool{true, true},
		},
		{
			name: "two letter+quality files same ID - IS multipart",
			results: []MatchResult{
				mr("/v/SVFLA-001a-4k.mp4", "SVFLA-001", 1, "-A", PatternLetter, "", false),
				mr("/v/SVFLA-001b-4k.mp4", "SVFLA-001", 2, "-B", PatternLetter, "", false),
			},
			expectedMulti: []bool{true, true},
		},
		{
			name:          "single letter+quality file - NOT multipart",
			results:       []MatchResult{mr("/v/SVFLA-001a-4k.mp4", "SVFLA-001", 1, "-A", PatternLetter, "", false)},
			expectedMulti: []bool{false},
		},
		{
			name: "same letter different quality tag - NOT multipart",
			results: []MatchResult{
				mr("/v/IPX-535a-4k.mp4", "IPX-535", 1, "-A", PatternLetter, "-4k", false),
				mr("/v/IPX-535a-1080p.mp4", "IPX-535", 1, "-A", PatternLetter, "-1080p", false),
			},
			expectedMulti: []bool{false, false},
		},
		{
			name: "same letter same tag different container - NOT multipart",
			results: []MatchResult{
				mr("/v/IPX-535a-4k.mp4", "IPX-535", 1, "-A", PatternLetter, "-4k", false),
				mr("/v/IPX-535a-4k.mkv", "IPX-535", 1, "-A", PatternLetter, "-4k", false),
			},
			expectedMulti: []bool{false, false},
		},
		{
			name: "letter + non-quality trailing word - NOT multipart",
			results: []MatchResult{
				mr("/v/IPX-535-A-extra.mp4", "IPX-535", 0, "", PatternNone, "", false),
				mr("/v/IPX-535-B-extra.mp4", "IPX-535", 0, "", PatternNone, "", false),
			},
			expectedMulti: []bool{false, false},
		},
		{
			name: "bare A/B and tagged A/B-4k overlap - only bare confirms",
			results: []MatchResult{
				mr("/v/IPX-535-A.mp4", "IPX-535", 1, "-A", PatternLetter, "", false),
				mr("/v/IPX-535-B.mp4", "IPX-535", 2, "-B", PatternLetter, "", false),
				mr("/v/IPX-535a-4k.mp4", "IPX-535", 1, "-A", PatternLetter, "-4k", false),
				mr("/v/IPX-535b-4k.mp4", "IPX-535", 2, "-B", PatternLetter, "-4k", false),
			},
			expectedMulti: []bool{true, true, false, false},
		},
		{
			name: "bare letter and tagged letter do NOT cross-validate",
			results: []MatchResult{
				mr("/v/ABW-121-C.mp4", "ABW-121", 3, "-C", PatternLetter, "", false),
				mr("/v/ABW-121-A-4k.mp4", "ABW-121", 1, "-A", PatternLetter, "-4k", false),
				mr("/v/ABW-121-B-4k.mp4", "ABW-121", 2, "-B", PatternLetter, "-4k", false),
			},
			expectedMulti: []bool{false, true, true},
		},
		{
			name: "different letters different trailing tags - both confirm",
			results: []MatchResult{
				mr("/v/IPX-535a-4k.mp4", "IPX-535", 1, "-A", PatternLetter, "-4k", false),
				mr("/v/IPX-535b-1080p.mp4", "IPX-535", 2, "-B", PatternLetter, "-1080p", false),
			},
			expectedMulti: []bool{true, true},
		},
		{
			name: "transitive overlap via shared part - none confirm",
			results: []MatchResult{
				mr("/v/IPX-535a-4k.mp4", "IPX-535", 1, "-A", PatternLetter, "-4k", false),
				mr("/v/IPX-535b-4k.mp4", "IPX-535", 2, "-B", PatternLetter, "-4k", false),
				mr("/v/IPX-535a-1080p.mp4", "IPX-535", 1, "-A", PatternLetter, "-1080p", false),
				mr("/v/IPX-535b-2160p.mp4", "IPX-535", 2, "-B", PatternLetter, "-2160p", false),
				mr("/v/IPX-535c-2160p.mp4", "IPX-535", 3, "-C", PatternLetter, "-2160p", false),
			},
			expectedMulti: []bool{false, false, false, false, false},
		},
		{
			name: "part number shared across letter groups - none confirm",
			results: []MatchResult{
				mr("/v/IPX-535a-4k.mp4", "IPX-535", 1, "-A", PatternLetter, "-4k", false),
				mr("/v/IPX-535b-4k.mp4", "IPX-535", 2, "-B", PatternLetter, "-4k", false),
				mr("/v/IPX-535a-1080p.mp4", "IPX-535", 1, "-A", PatternLetter, "-1080p", false),
			},
			expectedMulti: []bool{false, false, false},
		},
		{
			name: "letter group overlapping trailing group - trailing confirms",
			results: []MatchResult{
				mr("/v/IPX-535a-4k.mp4", "IPX-535", 1, "-A", PatternLetter, "-4k", false),
				mr("/v/IPX-535b-4k.mp4", "IPX-535", 2, "-B", PatternLetter, "-4k", false),
				mr("/v/IPX-535-HD-1.mp4", "IPX-535", 1, "-1", PatternTrailing, "-HD", false),
				mr("/v/IPX-535-HD-2.mp4", "IPX-535", 2, "-2", PatternTrailing, "-HD", false),
			},
			expectedMulti: []bool{false, false, true, true},
		},
		{
			name: "letter group overlapping explicit part - explicit stays multipart",
			results: []MatchResult{
				mr("/v/IPX-535-pt1.mp4", "IPX-535", 1, "-pt1", PatternExplicit, "", true),
				mr("/v/IPX-535a-4k.mp4", "IPX-535", 1, "-A", PatternLetter, "-4k", false),
				mr("/v/IPX-535b-4k.mp4", "IPX-535", 2, "-B", PatternLetter, "-4k", false),
			},
			expectedMulti: []bool{true, false, false},
		},
		{
			name: "disjoint quality-tag groups - both confirm",
			results: []MatchResult{
				mr("/v/IPX-535a-4k.mp4", "IPX-535", 1, "-A", PatternLetter, "-4k", false),
				mr("/v/IPX-535b-4k.mp4", "IPX-535", 2, "-B", PatternLetter, "-4k", false),
				mr("/v/IPX-535c-1080p.mp4", "IPX-535", 3, "-C", PatternLetter, "-1080p", false),
				mr("/v/IPX-535d-1080p.mp4", "IPX-535", 4, "-D", PatternLetter, "-1080p", false),
			},
			expectedMulti: []bool{true, true, true, true},
		},
		{
			name: "two quality-tag groups same ID - NOT multipart",
			results: []MatchResult{
				mr("/v/IPX-535a-4k.mp4", "IPX-535", 1, "-A", PatternLetter, "-4k", false),
				mr("/v/IPX-535b-4k.mp4", "IPX-535", 2, "-B", PatternLetter, "-4k", false),
				mr("/v/IPX-535a-1080p.mp4", "IPX-535", 1, "-A", PatternLetter, "-1080p", false),
				mr("/v/IPX-535b-1080p.mp4", "IPX-535", 2, "-B", PatternLetter, "-1080p", false),
			},
			expectedMulti: []bool{false, false, false, false},
		},
		{
			name: "A/A/B same tag - NOT multipart",
			results: []MatchResult{
				mr("/v/IPX-535a-4k.mp4", "IPX-535", 1, "-A", PatternLetter, "-4k", false),
				mr("/v/IPX-535a-4k.mkv", "IPX-535", 1, "-A", PatternLetter, "-4k", false),
				mr("/v/IPX-535b-4k.mp4", "IPX-535", 2, "-B", PatternLetter, "-4k", false),
			},
			expectedMulti: []bool{false, false, false},
		},
		{
			name:          "explicit pattern stays multipart",
			results:       []MatchResult{mr("/v/IPX-535-pt1.mp4", "IPX-535", 1, "-pt1", PatternExplicit, "", true)},
			expectedMulti: []bool{true},
		},
		{
			name: "mixed explicit and lone letter",
			results: []MatchResult{
				mr("/v/IPX-535-pt1.mp4", "IPX-535", 1, "-pt1", PatternExplicit, "", true),
				mr("/v/ABW-121-C.mp4", "ABW-121", 3, "-C", PatternLetter, "", false),
			},
			expectedMulti: []bool{true, false},
		},
		{
			name: "different directories - separate validation",
			results: []MatchResult{
				mr("/v/dir1/ABW-121-A.mp4", "ABW-121", 1, "-A", PatternLetter, "", false),
				mr("/v/dir2/ABW-121-B.mp4", "ABW-121", 2, "-B", PatternLetter, "", false),
			},
			expectedMulti: []bool{false, false},
		},
		{
			name: "three parts with letter suffixes",
			results: []MatchResult{
				mr("/v/MDB-087-A.mp4", "MDB-087", 1, "-A", PatternLetter, "", false),
				mr("/v/MDB-087-B.mp4", "MDB-087", 2, "-B", PatternLetter, "", false),
				mr("/v/MDB-087-C.mp4", "MDB-087", 3, "-C", PatternLetter, "", false),
			},
			expectedMulti: []bool{true, true, true},
		},
		{
			name:          "single trailing-number file - NOT multipart",
			results:       []MatchResult{mr("/v/IPX-535-uncen-1.mp4", "IPX-535", 1, "-1", PatternTrailing, "-uncen", false)},
			expectedMulti: []bool{false},
		},
		{
			name: "multiple trailing files same prefix - IS multipart",
			results: []MatchResult{
				mr("/v/SGKI-071-un-javgg.net-1.mp4", "SGKI-071", 1, "-1", PatternTrailing, "-un-javgg.net", false),
				mr("/v/SGKI-071-un-javgg.net-2.mp4", "SGKI-071", 2, "-2", PatternTrailing, "-un-javgg.net", false),
				mr("/v/SGKI-071-un-javgg.net-3.mp4", "SGKI-071", 3, "-3", PatternTrailing, "-un-javgg.net", false),
			},
			expectedMulti: []bool{true, true, true},
		},
		{
			name:          "empty results",
			results:       []MatchResult{},
			expectedMulti: []bool{},
		},
		{
			name: "letter and explicit same ID",
			results: []MatchResult{
				mr("/v/IPX-535-A.mp4", "IPX-535", 1, "-A", PatternLetter, "", false),
				mr("/v/IPX-535-pt2.mp4", "IPX-535", 2, "-pt2", PatternExplicit, "", true),
			},
			expectedMulti: []bool{false, true},
		},
		{
			name:          "no pattern unchanged",
			results:       []MatchResult{mr("/v/IPX-535.mp4", "IPX-535", 0, "", PatternNone, "", false)},
			expectedMulti: []bool{false},
		},
		{
			name: "trailing files in different directories",
			results: []MatchResult{
				mr("/v/dir1/IPX-535-HD-1.mp4", "IPX-535", 1, "-1", PatternTrailing, "-HD", false),
				mr("/v/dir2/IPX-535-uncen-2.mp4", "IPX-535", 2, "-2", PatternTrailing, "-uncen", false),
			},
			expectedMulti: []bool{false, false},
		},
		{
			name: "trailing + letter same ID do NOT cross-validate",
			results: []MatchResult{
				mr("/v/IPX-535-HD-1.mp4", "IPX-535", 1, "-1", PatternTrailing, "-HD", false),
				mr("/v/IPX-535-B.mp4", "IPX-535", 2, "-B", PatternLetter, "", false),
			},
			expectedMulti: []bool{false, false},
		},
		{
			name: "trailing + explicit same ID",
			results: []MatchResult{
				mr("/v/IPX-535-HD-1.mp4", "IPX-535", 1, "-1", PatternTrailing, "-HD", false),
				mr("/v/IPX-535-pt2.mp4", "IPX-535", 2, "-pt2", PatternExplicit, "", true),
			},
			expectedMulti: []bool{false, true},
		},
		{
			name: "trailing alongside no-pattern file",
			results: []MatchResult{
				mr("/v/IPX-535-HD-1.mp4", "IPX-535", 1, "-1", PatternTrailing, "-HD", false),
				mr("/v/IPX-535.mp4", "IPX-535", 0, "", PatternNone, "", false),
			},
			expectedMulti: []bool{false, false},
		},
		{
			name: "multiple IDs in same directory validated independently",
			results: []MatchResult{
				mr("/v/IPX-535-HD-1.mp4", "IPX-535", 1, "-1", PatternTrailing, "-HD", false),
				mr("/v/IPX-535-HD-2.mp4", "IPX-535", 2, "-2", PatternTrailing, "-HD", false),
				mr("/v/ABC-123-C.mp4", "ABC-123", 3, "-C", PatternLetter, "", false),
			},
			expectedMulti: []bool{true, true, false},
		},
		{
			name: "trailing files with different prefixes - NOT multipart",
			results: []MatchResult{
				mr("/v/IPX-535-uncen-1.mp4", "IPX-535", 1, "-1", PatternTrailing, "-uncen", false),
				mr("/v/IPX-535-leak-2.mp4", "IPX-535", 2, "-2", PatternTrailing, "-leak", false),
			},
			expectedMulti: []bool{false, false},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			validated := ValidateMultipartInDirectory(tc.results)
			require.Len(t, validated, len(tc.expectedMulti))
			for i, expected := range tc.expectedMulti {
				assert.Equal(t, expected, validated[i].IsMultiPart, "index %d", i)
			}
		})
	}
}

func TestValidateMultipartInDirectory_EndToEnd(t *testing.T) {
	m, err := NewMatcher(&Config{})
	require.NoError(t, err)

	t.Run("two quality-tag groups do not confirm", func(t *testing.T) {
		files := []models.FileMatchInfo{
			{Name: "IPX-535a-4k.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535a-4k.mp4"},
			{Name: "IPX-535b-4k.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535b-4k.mp4"},
			{Name: "IPX-535a-1080p.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535a-1080p.mp4"},
			{Name: "IPX-535b-1080p.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535b-1080p.mp4"},
		}
		validated := ValidateMultipartInDirectory(m.Match(files))
		require.Len(t, validated, 4)
		for _, r := range validated {
			assert.False(t, r.IsMultiPart, r.File.Name)
		}
	})

	t.Run("stripped E/Z do not confirm each other", func(t *testing.T) {
		files := []models.FileMatchInfo{
			{Name: "IPX-535E-4k.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535E-4k.mp4"},
			{Name: "IPX-535Z-4k.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535Z-4k.mp4"},
		}
		validated := ValidateMultipartInDirectory(m.Match(files))
		require.Len(t, validated, 2)
		assert.False(t, validated[0].IsMultiPart)
		assert.Equal(t, "IPX-535E", validated[0].ID)
		assert.False(t, validated[1].IsMultiPart)
		assert.Equal(t, "IPX-535Z", validated[1].ID)
	})
}

func TestASCIIActivationPreservesUnfoldedBaseline(t *testing.T) {
	m, err := NewMatcher(&Config{})
	require.NoError(t, err)
	for _, tc := range []struct{ name, want string }{
		{"ＲＣＴ-156-ＨＤ.mkv", ""}, {"ＲＣＴ－１５６－ＨＤ.mkv", ""}, {"ＩＰＸ－５３５．ｍｋｖ", ""},
		{"IPX-535．ｍｋｖ", "IPX-535"}, {"RCT-156-ＨＤ.mkv", "RCT-156"}, {"ABC-123-HD｛1080p｝.mkv", "ABC-123"},
	} {
		require.Equal(t, tc.want, m.MatchString(tc.name))
		got := m.MatchFile(models.FileMatchInfo{Name: tc.name, Extension: ".mkv"})
		if tc.want == "" {
			require.Nil(t, got)
		} else {
			require.NotNil(t, got)
			require.Equal(t, tc.want, got.ID)
		}
	}
	for _, tc := range []struct{ pattern, name, want, stemWant string }{
		{`([Ａ-Ｚａ-ｚ]+-\d+)`, "ｒｃｔ-156.mkv", "ＲＣＴ-156", "ＲＣＴ-156"},
		{`(IPX-\d+)`, "ＩＰＸ-535.mkv", "", ""},
		{`^(ＲＣＴ-156)$`, "ＲＣＴ-156.mkv", "", "ＲＣＴ-156"},
	} {
		custom, err := NewMatcher(&Config{RegexEnabled: true, RegexPattern: tc.pattern})
		require.NoError(t, err)
		require.Equal(t, tc.want, custom.MatchString(tc.name))
		withoutExt := custom.MatchFile(models.FileMatchInfo{Name: tc.name})
		if tc.want == "" {
			require.Nil(t, withoutExt)
		} else {
			require.NotNil(t, withoutExt)
			require.Equal(t, tc.want, withoutExt.ID)
		}
		got := custom.MatchFile(models.FileMatchInfo{Name: tc.name, Extension: ".mkv"})
		if tc.stemWant == "" {
			require.Nil(t, got)
		} else {
			require.NotNil(t, got)
			require.Equal(t, tc.stemWant, got.ID)
			require.Equal(t, "regex", got.MatchedBy)
		}
	}
}

func TestConfigFromAppConfig(t *testing.T) {
	assert.Nil(t, ConfigFromAppConfig(nil))

	res := ConfigFromAppConfig(&config.Config{Matching: config.MatchingConfig{RegexEnabled: true, RegexPattern: `([A-Z]+-\d+)`}})
	require.NotNil(t, res)
	assert.True(t, res.RegexEnabled)
	assert.Equal(t, `([A-Z]+-\d+)`, res.RegexPattern)

	def := ConfigFromAppConfig(&config.Config{})
	require.NotNil(t, def)
	assert.False(t, def.RegexEnabled)
	assert.Empty(t, def.RegexPattern)
}

func TestLeadingQualityKeepsPrecedence(t *testing.T) {
	m, err := NewMatcher(&Config{})
	require.NoError(t, err)
	for _, tc := range []struct{ name, id string }{
		{"x265.mkv", ""}, {"WEB2160.mkv", ""}, {"x265 WEB2160.mkv", ""},
		{"x265 N1234 ABC-123-HD.mkv", "N1234"}, {"N1234 x265 ABC-123-HD.mkv", "N1234"},
		{"ABC-122 x265 ABC-123-HD.mkv", "ABC-122"}, {"x265 ABC-122 ABC-123-HD.mkv", "ABC-122"},
		{"ABC-123-HD x265.mkv", "ABC-123H"}, {"x265 ABC-123-HD WEB2160.mkv", "ABC-123H"},
		{"x265 DTS-24 ABC-123-HD.mkv", "DTS-24"}, {"x265 AVC-123 ABC-123-HD.mkv", "AVC-123"},
		{"189web00087 x265 ABC-123-HD.mkv", "189WEB00087"},
		{"x265 1rct00156hd ABC-123-HD.mkv", "1RCT00156HD"},
		{"x265 h_003rct00156hd ABC-123-HD.mkv", "H_003RCT00156HD"},
		{"h_003rct00156hd x265 ABC-123-HD.mkv", "H_003RCT00156HD"},
		{"x265 189web00087 ABC-123-HD.mkv", "189WEB00087"},
		{"x265 189dts00192 ABC-123-HD.mkv", "189DTS00192"},
		{"x265 1x265hd ABC-123-HD.mkv", "1X265HD"},
		{"WEB-DL2160.mkv", ""}, {"DTS-HD192.mkv", ""}, {"x265 ＲＣＴ-156-ＨＤ.mkv", ""},
	} {
		require.Equal(t, tc.id, m.MatchString(tc.name), tc.name)
		got := m.MatchFile(models.FileMatchInfo{Name: tc.name, Extension: ".mkv"})
		if tc.id == "" {
			require.Nil(t, got, tc.name)
		} else {
			require.NotNil(t, got, tc.name)
			require.Equal(t, tc.id, got.ID)
		}
	}
	for _, tc := range []struct{ pattern, name, id string }{
		{`^(x265) ABC-123-HD\.mkv$`, "x265 ABC-123-HD.mkv", "X265"},
		{`^(WEB2160) ABC-123-HD$`, "WEB2160 ABC-123-HD.mkv", "WEB2160"},
		{`(rct\d+)`, "x265 1rct00156hd ABC-123-HD.mkv", "RCT00156"},
	} {
		custom, err := NewMatcher(&Config{RegexEnabled: true, RegexPattern: tc.pattern})
		require.NoError(t, err)
		require.Equal(t, tc.id, custom.MatchString(tc.name))
		got := custom.MatchFile(models.FileMatchInfo{Name: tc.name})
		require.NotNil(t, got)
		require.Equal(t, tc.id, got.ID)
		require.Equal(t, "regex", got.MatchedBy)
	}
}

func TestNumericWidthDisplayAndExplicitCIDContract(t *testing.T) {
	m, err := NewMatcher(&Config{})
	require.NoError(t, err)
	for _, tc := range []struct{ input, id string }{
		{"rct1234hd", "RCT-1234H"}, {"rct12345hd", "RCT-12345H"},
		{"rct100000hd", "RCT-100000H"}, {"rct000123hd", "RCT-000123H"},
		{"rct100000h", "RCT-100000H"}, {"rct100000ai", "RCT-100000AI"},
		{"1rct100000hd", "1RCT100000HD"}, {"118rct100000hd", "118RCT100000HD"},
		{"h_003rct100000hd", "H_003RCT100000HD"},
		{"t281234hd", "T-281234H"}, {"T-281234-HD", "T-281234H"},
		{"T28-1234-HD", "T28-1234H"}, {"RCT-100000-HD", "RCT-100000H"},
		{"RCT-1000000-HD", "RCT-1000000H"},
	} {
		got := m.MatchFile(models.FileMatchInfo{Name: tc.input + ".mkv", Extension: ".mkv"})
		require.NotNil(t, got, tc.input)
		assert.Equal(t, tc.id, got.ID)
		assert.Equal(t, tc.id, m.MatchString(tc.input))
	}
	for _, input := range []string{"rct1000000hd", "rct0000123hd"} {
		assert.Empty(t, m.MatchString(input))
		assert.Nil(t, m.MatchFile(models.FileMatchInfo{Name: input + ".mkv", Extension: ".mkv"}))
	}
}

func TestMatcher_ShapesEmbeddedAndPartSuffixes(t *testing.T) {
	m, err := NewMatcher(&Config{})
	require.NoError(t, err)
	for _, tt := range []struct {
		filename, wantID string
		wantPart         int
		wantMulti        bool
	}{
		{"hhd800.com@IPX-535.mp4", "IPX-535", 0, false}, {"jav101.com-IPX-535.mp4", "IPX-535", 0, false},
		{"hhd800.com@SSIS-001-C.mp4", "SSIS-001", 0, false}, {"[hhd800.com][jav101.com]IPX-535.mp4", "IPX-535", 0, false},
		{"hhd800.com@IPX-535-pt2.mp4", "IPX-535", 2, true}, {"SGKI071.javgg.net-uncensored-1.mp4", "SGKI071", 0, false},
		{"IPX535.hhd800.com-1080p.mp4", "IPX535", 0, false}, {"N1234.site.com-pt1.mp4", "N1234", 0, false},
		{"IPX535.tv-x264.mp4", "IPX535", 0, false}, {"hhd800.com@1rct00156h.mp4", "1RCT00156H", 0, false},
		{"120419-001.mp4", "120419-001", 0, false}, {"120419_001_1080p_pt2.mp4", "120419_001", 2, true},
		{"Carib-120419-001_1080p.mp4", "CARIB-120419-001", 0, false}, {"caribbeancom-120419-001.mp4", "CARIBBEANCOM-120419-001", 0, false},
		{"1pondo-120419_001_1080p.mp4", "1PONDO-120419_001", 0, false}, {"1pon_120419_001_1080p.mp4", "1PON_120419_001", 0, false},
		{"10musume-120419_01_hd_pt1.mp4", "10MUSUME-120419_01", 1, true}, {"pacopacomama-120419_001_uncensored.mp4", "PACOPACOMAMA-120419_001", 0, false},
		{"1080p_120419_001_uncensored.mp4", "120419_001", 0, false}, {"x264-120419-001_1080p.mp4", "120419-001", 0, false},
		{"IMG-120419-001.mp4", "IMG-120419", 0, false}, {"120419-001-carib-1080p.mp4", "120419-001-CARIB", 0, false},
		{"020326_001-1PON_1080p.mp4", "020326_001-1PON", 0, false}, {"120419_01-10MU.mp4", "120419_01-10MU", 0, false},
		{"050419_844-1pon-1080p.mp4", "050419_844-1PON", 0, false}, {"S2M-012.mp4", "S2M-012", 0, false},
		{"3DSVR-0123.mp4", "3DSVR-0123", 0, false}, {"MKBD-S123-pt1.mp4", "MKBD-S123", 1, true},
		{"MKBD-S123-HD.mp4", "MKBD-S123H", 0, false}, {"CWPBD-S01.mp4", "CWPBD-S01", 0, false},
		{"FHD-S1-SSIS-001.mp4", "SSIS-001", 0, false}, {"1080p-S1-SSIS-001.mp4", "SSIS-001", 0, false},
		{"AV-S1-SSIS-001.mp4", "SSIS-001", 0, false}, {"HD-S2M-012.mp4", "S2M-012", 0, false},
		{"UNCENSORED-S2M-012.mp4", "S2M-012", 0, false}, {"HD-S2MBD-012.mp4", "S2MBD-012", 0, false},
		{"118abp-123.mp4", "118ABP-123", 0, false}, {"N1234.mp4", "N1234", 0, false},
		{"h_1472smkcx003.mp4", "H_1472SMKCX003", 0, false}, {"2019.12.04 IPX-535.mp4", "IPX-535", 0, false},
		{"OFJE-123 Best Collection Vol.2.mp4", "OFJE-123", 0, false}, {"MIDE-123 Some Title Part 2 Story.mp4", "MIDE-123", 0, false},
		{"RCT-156-HD-vol2.mp4", "RCT-156H", 2, true}, {"RCT156HDvol2.mp4", "RCT-156H", 2, true},
		{"IPX-535-pt1 Disc1.mp4", "IPX-535", 1, true}, {"IPX-535 [4K] (Uncensored) -C -cd2.mp4", "IPX-535", 2, true},
	} {
		got := m.MatchFile(models.FileMatchInfo{Path: "/v/" + tt.filename, Name: tt.filename, Extension: ".mp4"})
		require.NotNil(t, got, tt.filename)
		assert.Equal(t, tt.wantID, got.ID, tt.filename)
		assert.Equal(t, tt.wantMulti, got.IsMultiPart, tt.filename)
		if tt.wantMulti {
			assert.Equal(t, tt.wantPart, got.PartNumber, tt.filename)
		}
		assert.Equal(t, tt.wantID, m.MatchString(tt.filename), tt.filename)
	}

	for _, tc := range []struct {
		name, id string
		part     int
	}{
		{"-MFYD4K-224.1080p (1).mkv", "MFYD-224", 0}, {"site.com@mfyd8k-002-pt2.mkv", "MFYD-002", 2},
		{"[IPX4k-535]-1080p.mkv", "IPX-535", 0}, {"RCT4K-156-HD-cd2.mkv", "RCT-156H", 2},
		{"T28-123.mkv", "T28-123", 0}, {"S2M-012.mkv", "S2M-012", 0},
		{"259LUXU-1683.mkv", "259LUXU-1683", 0}, {"S4K-123.mkv", "S4K-123", 0}, {"MFYD-224-4K.mkv", "MFYD-224", 0},
	} {
		file := models.FileMatchInfo{Path: "/2/" + tc.name, Name: tc.name, Extension: ".mkv"}
		match := m.MatchFile(file)
		require.NotNil(t, match, tc.name)
		assert.Equal(t, []any{tc.id, tc.id, tc.part, tc.part != 0, file}, []any{match.ID, m.MatchString(tc.name), match.PartNumber, match.IsMultiPart, match.File})
	}
	for _, name := range []string{"VIDEO4K-224.mkv", "SAMPLE8K-896.mkv", "MFYD4K-1080p.mkv", "XMFYD4K-224.mkv"} {
		assert.Empty(t, m.MatchString(name), name)
	}
	custom, err := NewMatcher(&Config{RegexEnabled: true, RegexPattern: `^(MFYD4K-224)`})
	require.NoError(t, err)
	assert.Equal(t, "MFYD4K-224", custom.MatchString("MFYD4K-224.mkv"))

	results := ValidateMultipartInDirectory(m.Match([]models.FileMatchInfo{
		{Path: "/v/SGKI071.javgg.net-1.mp4", Name: "SGKI071.javgg.net-1.mp4", Extension: ".mp4"},
		{Path: "/v/SGKI071.javgg.net-2.mp4", Name: "SGKI071.javgg.net-2.mp4", Extension: ".mp4"},
	}))
	require.Len(t, results, 2)
	for i, r := range results {
		assert.Equal(t, []any{"SGKI071", true, i + 1, PatternTrailing, ".javgg.net"}, []any{r.ID, r.IsMultiPart, r.PartNumber, r.MultipartPattern, r.TrailingPrefix})
	}
	for _, name := range []string{"1234567_001.mp4", "120419_0012.mp4"} {
		assert.Nil(t, m.MatchFile(models.FileMatchInfo{Path: "/v/" + name, Name: name, Extension: ".mp4"}))
		assert.Empty(t, m.MatchString(name))
	}

	for _, tt := range []struct {
		name, id, wantSuf, wantPat string
		wantNum                    int
	}{
		{"IPX-535-pt1", "IPX-535", "-pt1", PatternExplicit, 1}, {"IPX-535PT2", "IPX-535", "-pt2", PatternExplicit, 2},
		{"IPX-535-part1", "IPX-535", "-part1", PatternExplicit, 1}, {"IPX-535part2", "IPX-535", "-part2", PatternExplicit, 2},
		{"IPX-535 pt1", "IPX-535", "-pt1", PatternExplicit, 1}, {"IPX-535_part3", "IPX-535", "-part3", PatternExplicit, 3},
		{"PRED-151-1", "PRED-151", "-1", PatternExplicit, 1}, {"ABC-123-CD1", "ABC-123", "-cd1", PatternExplicit, 1},
		{"IPX-535_CD2", "IPX-535", "-cd2", PatternExplicit, 2}, {"IPX-535.disc2", "IPX-535", "-disc2", PatternExplicit, 2},
		{"IPX-535-disk3", "IPX-535", "-disk3", PatternExplicit, 3}, {"IPX-535 CD1", "IPX-535", "-cd1", PatternExplicit, 1},
		{"IPX-535-cd1-4k", "IPX-535", "-cd1", PatternExplicit, 1}, {"IPX-535-disc-1", "IPX-535", "-disc1", PatternExplicit, 1},
		{"IPX-535-cd12", "IPX-535", "-cd12", PatternExplicit, 12}, {"IPX-535cd1", "IPX-535", "-cd1", PatternExplicit, 1},
		{"ABC-123-vol1", "ABC-123", "-vol1", PatternExplicit, 1}, {"IPX-535.vol2", "IPX-535", "-vol2", PatternExplicit, 2},
		{"IPX-535 vol3", "IPX-535", "-vol3", PatternExplicit, 3}, {"IPX-535-vol-1", "IPX-535", "-vol1", PatternExplicit, 1},
		{"IPX-535vol2", "IPX-535", "-vol2", PatternExplicit, 2}, {"IPX-535-C-pt1", "IPX-535", "-pt1", PatternExplicit, 1},
		{"IPX-535-UC-cd2", "IPX-535", "-cd2", PatternExplicit, 2}, {"IPX-535-1080p-pt1", "IPX-535", "-pt1", PatternExplicit, 1},
		{"IPX-535 (1080p) pt1", "IPX-535", "-pt1", PatternExplicit, 1}, {"IPX-535-8K-VR-HEVC-pt1", "IPX-535", "-pt1", PatternExplicit, 1},
		{"IPX-535【無修正】pt1", "IPX-535", "-pt1", PatternExplicit, 1}, {"IPX-535 {1080p} disc2", "IPX-535", "-disc2", PatternExplicit, 2},
		{"[IPX-535]-pt1", "IPX-535", "-pt1", PatternExplicit, 1}, {"(IPX-535) cd2", "IPX-535", "-cd2", PatternExplicit, 2},
		{"{IPX-535}_part1", "IPX-535", "-part1", PatternExplicit, 1}, {"【IPX-535】-cd1", "IPX-535", "-cd1", PatternExplicit, 1},
		{"[IPX-535-C]-pt1", "IPX-535", "-pt1", PatternExplicit, 1}, {"[IPX-535] [4K] pt2", "IPX-535", "-pt2", PatternExplicit, 2},
		{"[OFJE-123] Best Collection Vol.2", "OFJE-123", "-2", PatternTrailing, 2},
		{"(ABC-123) Title pt1", "ABC-123", "", PatternNone, 0}, {"ABC-123 Some Title Part 2 Story", "ABC-123", "", PatternNone, 0},
		{"MDB-087A", "MDB-087", "-A", PatternLetter, 1}, {"MDB-087-b", "MDB-087", "-B", PatternLetter, 2},
		{"IPX-535-Z", "IPX-535", "-Z", PatternLetter, 26}, {"SVFLA-001a-4k", "SVFLA-001", "-A", PatternLetter, 1},
		{"IPX-535a-4k-60", "IPX-535", "-A", PatternLetter, 1}, {"IPX-535-C-1", "IPX-535", "-1", PatternTrailing, 1},
		{"SVFLA-001a-4k-HDR", "SVFLA-001", "-A", PatternLetter, 1}, {"SVFLA-001a-1080", "SVFLA-001", "-A", PatternLetter, 1},
		{"SVFLA-001a-[4k]", "SVFLA-001", "-A", PatternLetter, 1}, {"ABC-123", "ABC-123", "", PatternNone, 0},
		{"IPX-535-4k", "IPX-535", "", PatternNone, 0}, {"IPX-535-cd", "IPX-535", "", PatternNone, 0},
		{"IPX-535-cd1x", "IPX-535", "", PatternNone, 0}, {"IPX-535-hdcd1", "IPX-535", "", PatternNone, 0},
		{"IPX-535-cd0", "IPX-535", "", PatternNone, 0}, {"IPX-535-cd100", "IPX-535", "", PatternNone, 0},
		{"IPX-535-vol0", "IPX-535", "", PatternNone, 0}, {"IPX-535-vol100", "IPX-535", "", PatternNone, 0},
		{"IPX-535-evol2", "IPX-535", "", PatternNone, 0},
	} {
		num, suf, pat, _ := DetectPartSuffix(tt.name, tt.id)
		assert.Equal(t, []any{tt.wantNum, tt.wantSuf, tt.wantPat}, []any{num, suf, pat}, tt.name)
	}
	assert.Equal(t, []string{"explicit", "letter", ""}, []string{PatternExplicit, PatternLetter, PatternNone})
	for _, tt := range []struct {
		letter string
		ok     bool
	}{{"0", false}, {"9", false}, {"@", false}, {"a", true}, {"z", true}} {
		n, suf, ok := letterPart(tt.letter)
		assert.Equal(t, tt.ok, ok, tt.letter)
		if !ok {
			assert.True(t, n == 0 && suf == "")
		}
	}
}
