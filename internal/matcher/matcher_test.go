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
