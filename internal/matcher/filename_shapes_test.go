package matcher

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

func TestMatcher_CommonFilenameShapes(t *testing.T) {
	m, err := NewMatcher(&Config{})
	require.NoError(t, err)

	tests := []struct {
		filename  string
		wantID    string
		wantPart  int
		wantMulti bool
	}{
		{"hhd800.com@IPX-535.mp4", "IPX-535", 0, false},
		{"jav101.com-IPX-535.mp4", "IPX-535", 0, false},
		{"hhd800.com@SSIS-001-C.mp4", "SSIS-001", 0, false},
		{"[hhd800.com][jav101.com]IPX-535.mp4", "IPX-535", 0, false},
		{"hhd800.com@IPX-535-pt2.mp4", "IPX-535", 2, true},
		{"SGKI071.javgg.net-uncensored-1.mp4", "SGKI071", 0, false},
		{"IPX535.hhd800.com-1080p.mp4", "IPX535", 0, false},
		{"N1234.site.com-pt1.mp4", "N1234", 0, false},
		{"IPX535.tv-x264.mp4", "IPX535", 0, false},
		{"hhd800.com@1rct00156h.mp4", "1RCT00156H", 0, false},
		{"120419-001.mp4", "120419-001", 0, false},
		{"120419_001_1080p_pt2.mp4", "120419_001", 2, true},
		{"Carib-120419-001_1080p.mp4", "CARIB-120419-001", 0, false},
		{"caribbeancom-120419-001.mp4", "CARIBBEANCOM-120419-001", 0, false},
		{"1pondo-120419_001_1080p.mp4", "1PONDO-120419_001", 0, false},
		{"1pon_120419_001_1080p.mp4", "1PON_120419_001", 0, false},
		{"10musume-120419_01_hd_pt1.mp4", "10MUSUME-120419_01", 1, true},
		{"pacopacomama-120419_001_uncensored.mp4", "PACOPACOMAMA-120419_001", 0, false},
		{"1080p_120419_001_uncensored.mp4", "120419_001", 0, false},
		{"x264-120419-001_1080p.mp4", "120419-001", 0, false},
		{"IMG-120419-001.mp4", "IMG-120419", 0, false},
		{"120419-001-carib-1080p.mp4", "120419-001-CARIB", 0, false},
		{"020326_001-1PON_1080p.mp4", "020326_001-1PON", 0, false},
		{"120419_01-10MU.mp4", "120419_01-10MU", 0, false},
		{"050419_844-1pon-1080p.mp4", "050419_844-1PON", 0, false},
		{"S2M-012.mp4", "S2M-012", 0, false},
		{"3DSVR-0123.mp4", "3DSVR-0123", 0, false},
		{"MKBD-S123-pt1.mp4", "MKBD-S123", 1, true},
		{"MKBD-S123-HD.mp4", "MKBD-S123H", 0, false},
		{"CWPBD-S01.mp4", "CWPBD-S01", 0, false},
		{"FHD-S1-SSIS-001.mp4", "SSIS-001", 0, false},
		{"1080p-S1-SSIS-001.mp4", "SSIS-001", 0, false},
		{"AV-S1-SSIS-001.mp4", "SSIS-001", 0, false},
		{"HD-S2M-012.mp4", "S2M-012", 0, false},
		{"UNCENSORED-S2M-012.mp4", "S2M-012", 0, false},
		{"HD-S2MBD-012.mp4", "S2MBD-012", 0, false},
		{"118abp-123.mp4", "118ABP-123", 0, false},
		{"N1234.mp4", "N1234", 0, false},
		{"h_1472smkcx003.mp4", "H_1472SMKCX003", 0, false},
		{"2019.12.04 IPX-535.mp4", "IPX-535", 0, false},
		{"OFJE-123 Best Collection Vol.2.mp4", "OFJE-123", 0, false},
		{"MIDE-123 Some Title Part 2 Story.mp4", "MIDE-123", 0, false},
		{"RCT-156-HD-vol2.mp4", "RCT-156H", 2, true},
		{"RCT156HDvol2.mp4", "RCT-156H", 2, true},
		{"IPX-535-pt1 Disc1.mp4", "IPX-535", 1, true},
		{"IPX-535 [4K] (Uncensored) -C -cd2.mp4", "IPX-535", 2, true},
	}

	for _, tt := range tests {
		got := m.MatchFile(models.FileMatchInfo{Path: "/v/" + tt.filename, Name: tt.filename, Extension: ".mp4"})
		require.NotNil(t, got, tt.filename)
		assert.Equal(t, tt.wantID, got.ID, tt.filename)
		assert.Equal(t, tt.wantMulti, got.IsMultiPart, tt.filename)
		if tt.wantMulti {
			assert.Equal(t, tt.wantPart, got.PartNumber, tt.filename)
		}
		assert.Equal(t, tt.wantID, m.MatchString(tt.filename), tt.filename)
	}
}

func TestEmbeddedResolutionInCatalogID(t *testing.T) {
	m, err := NewMatcher(&Config{})
	require.NoError(t, err)
	for _, tc := range []struct {
		name, id string
		part     int
	}{
		{"-MFYD4K-224.1080p (1).mkv", "MFYD-224", 0},
		{"site.com@mfyd8k-002-pt2.mkv", "MFYD-002", 2},
		{"[IPX4k-535]-1080p.mkv", "IPX-535", 0},
		{"RCT4K-156-HD-cd2.mkv", "RCT-156H", 2},
		{"T28-123.mkv", "T28-123", 0},
		{"S2M-012.mkv", "S2M-012", 0},
		{"259LUXU-1683.mkv", "259LUXU-1683", 0},
		{"S4K-123.mkv", "S4K-123", 0},
		{"MFYD-224-4K.mkv", "MFYD-224", 0},
	} {
		file := models.FileMatchInfo{Path: "/2/" + tc.name, Name: tc.name, Extension: ".mkv"}
		match := m.MatchFile(file)
		require.NotNil(t, match, tc.name)
		assert.Equal(t, tc.id, match.ID)
		assert.Equal(t, tc.id, m.MatchString(tc.name))
		assert.Equal(t, tc.part, match.PartNumber)
		assert.Equal(t, tc.part != 0, match.IsMultiPart)
		assert.Equal(t, file, match.File)
	}
	for _, name := range []string{"VIDEO4K-224.mkv", "SAMPLE8K-896.mkv", "MFYD4K-1080p.mkv", "XMFYD4K-224.mkv"} {
		assert.Empty(t, m.MatchString(name), name)
	}
	custom, err := NewMatcher(&Config{RegexEnabled: true, RegexPattern: `^(MFYD4K-224)`})
	require.NoError(t, err)
	assert.Equal(t, "MFYD4K-224", custom.MatchString("MFYD4K-224.mkv"))
}

func TestMatcher_DotSeparatedTrailingSiteMultipart(t *testing.T) {
	m, err := NewMatcher(&Config{})
	require.NoError(t, err)
	files := []models.FileMatchInfo{
		{Path: "/v/SGKI071.javgg.net-1.mp4", Name: "SGKI071.javgg.net-1.mp4", Extension: ".mp4"},
		{Path: "/v/SGKI071.javgg.net-2.mp4", Name: "SGKI071.javgg.net-2.mp4", Extension: ".mp4"},
	}
	results := ValidateMultipartInDirectory(m.Match(files))
	require.Len(t, results, 2)
	for i, r := range results {
		assert.Equal(t, "SGKI071", r.ID)
		assert.True(t, r.IsMultiPart)
		assert.Equal(t, i+1, r.PartNumber)
		assert.Equal(t, PatternTrailing, r.MultipartPattern)
		assert.Equal(t, ".javgg.net", r.TrailingPrefix)
	}
}

func TestMatcher_DateIDNoFalseBoundaryMatches(t *testing.T) {
	m, err := NewMatcher(&Config{})
	require.NoError(t, err)
	for _, name := range []string{"1234567_001.mp4", "120419_0012.mp4"} {
		assert.Nil(t, m.MatchFile(models.FileMatchInfo{Path: "/v/" + name, Name: name, Extension: ".mp4"}))
		assert.Empty(t, m.MatchString(name))
	}
}
