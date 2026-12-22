package matcher

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func matchOne(t *testing.T, m *Matcher, name string) *MatchResult {
	t.Helper()
	return m.MatchFile(models.FileMatchInfo{Path: "/v/" + name, Name: name, Extension: ".mkv"})
}

func TestMatchFile_RemasterMarkersAndGuards(t *testing.T) {
	m, err := NewMatcher(&Config{})
	require.NoError(t, err)
	for _, tc := range []struct {
		name, id, marker, pat string
		part                  int
	}{
		{"RCT-156H.mkv", "RCT-156H", "H", "", 0}, {"rct-156h.mkv", "RCT-156H", "H", "", 0},
		{"RCT-156-HD.mkv", "RCT-156H", "HD", "", 0}, {"RCT-156_HD.mkv", "RCT-156H", "HD", "", 0},
		{"RCT-156 HD.mkv", "RCT-156H", "HD", "", 0}, {"RCT-156HD.mkv", "RCT-156H", "HD", "", 0},
		{"DV-818AI.mkv", "DV-818AI", "AI", "", 0}, {"DV-818-AI.mkv", "DV-818AI", "AI", "", 0},
		{"IPX-535Z-HD.mkv", "IPX-535ZH", "HD", "", 0}, {"IPX-535-Z-HD.mkv", "IPX-535ZH", "HD", "", 0},
		{"IPX.535.Z.HD.mkv", "IPX-535ZH", "HD", "", 0}, {"IPX-535-H.mkv", "IPX-535H", "H", "", 0},
		{"IPX-535-Z-H.264.mkv", "IPX-535", "", "", 0}, {"IPX-535-Z-HD.265.mkv", "IPX-535", "", "", 0},
		{"IPX-535-Z-AI.264.mkv", "IPX-535ZAI", "AI", "", 0}, {"IPX-535-Z-HD-cd2.mkv", "IPX-535ZH", "HD", PatternExplicit, 2},
		{"IPX-535-Z-HD-60.mkv", "IPX-535ZH", "HD", PatternNone, 0},
	} {
		got := matchOne(t, m, tc.name)
		require.NotNil(t, got, tc.name)
		assert.Equal(t, []any{tc.id, tc.marker, tc.part, tc.pat}, []any{got.ID, got.RemasterMarker, got.PartNumber, got.MultipartPattern}, tc.name)
	}
	assert.Equal(t, "IPX-535", matchOne(t, m, "53dv899 IPX-535.mkv").ID)
	got := matchOne(t, m, "ABC1234-A.mkv")
	assert.Equal(t, []any{"ABC1234", 1}, []any{got.ID, got.PartNumber})
}

func TestValidateMultipart_RemasterDemotion(t *testing.T) {
	mk := func(path, id string, part int, pattern, trailing, marker string, multi bool) MatchResult {
		return MatchResult{File: models.FileMatchInfo{Path: path}, ID: id, PartNumber: part, MultipartPattern: pattern, TrailingPrefix: trailing, RemasterMarker: marker, IsMultiPart: multi}
	}
	out := ValidateMultipartInDirectory([]MatchResult{
		mk("/v/ABC-123A.mkv", "ABC-123", 1, PatternLetter, "", "", false),
		mk("/v/ABC-123B.mkv", "ABC-123", 2, PatternLetter, "", "", false),
		mk("/v/ABC-123H-pt1.mkv", "ABC-123H", 1, PatternExplicit, "", "H", false),
		mk("/v/ABC-123H-badspan.mkv", "ABC-123", 0, "", "", "H", false),
	})
	assert.Equal(t, []any{"ABC-123H", 1, "H"}, []any{out[2].ID, out[2].PartNumber, out[3].RemasterMarker})

	for _, tc := range []struct {
		name, id, marker string
		in               []MatchResult
		idx, part        int
		multi            bool
	}{
		{"ABH->pt8", "ABC-123", "", []MatchResult{mk("/v/ABC-123A.mkv", "ABC-123", 1, PatternLetter, "", "", false), mk("/v/ABC-123B.mkv", "ABC-123", 2, PatternLetter, "", "", false), mk("/v/ABC-123H.mkv", "ABC-123H", 0, "", "", "H", false)}, 2, 8, true},
		{"AH keeps", "ABC-123H", "H", []MatchResult{mk("/v/ABC-123A.mkv", "ABC-123", 1, PatternLetter, "", "", false), mk("/v/ABC-123H.mkv", "ABC-123H", 0, "", "", "H", false)}, 1, 0, false},
		{"pt8 collision", "ABC-123H", "H", []MatchResult{mk("/v/ABC-123A.mkv", "ABC-123", 1, PatternLetter, "", "", false), mk("/v/ABC-123B.mkv", "ABC-123", 2, PatternLetter, "", "", false), mk("/v/ABC-123H.mkv", "ABC-123H", 0, "", "", "H", false), mk("/v/ABC-123-pt8.mkv", "ABC-123", 8, PatternExplicit, "", "", true)}, 2, 0, false},
		{"tagged siblings", "ABC-123H", "H", []MatchResult{mk("/v/ABC-123a-4k.mkv", "ABC-123", 1, PatternLetter, "-4k", "", false), mk("/v/ABC-123b-4k.mkv", "ABC-123", 2, PatternLetter, "-4k", "", false), mk("/v/ABC-123H.mkv", "ABC-123H", 0, "", "", "H", false)}, 2, 0, false},
		{"explicit HD", "ABC-123H", "HD", []MatchResult{mk("/v/ABC-123A.mkv", "ABC-123", 1, PatternLetter, "", "", false), mk("/v/ABC-123B.mkv", "ABC-123", 2, PatternLetter, "", "", false), mk("/v/ABC-123-HD.mkv", "ABC-123H", 0, "", "", "HD", false)}, 2, 0, false},
		{"diff dir", "ABC-123H", "H", []MatchResult{mk("/v/ABC-123A.mkv", "ABC-123", 1, PatternLetter, "", "", false), mk("/v/ABC-123B.mkv", "ABC-123", 2, PatternLetter, "", "", false), mk("/other/ABC-123H.mkv", "ABC-123H", 0, "", "", "H", false)}, 2, 0, false},
		{"ABCH keeps", "ABC-123H", "H", []MatchResult{mk("/v/ABC-123A.mkv", "ABC-123", 1, PatternLetter, "", "", false), mk("/v/ABC-123B.mkv", "ABC-123", 2, PatternLetter, "", "", false), mk("/v/ABC-123C.mkv", "ABC-123", 3, PatternLetter, "", "", false), mk("/v/ABC-123H.mkv", "ABC-123H", 0, "", "", "H", false)}, 3, 0, false},
		{"BCH keeps", "ABC-123H", "H", []MatchResult{mk("/v/ABC-123B.mkv", "ABC-123", 2, PatternLetter, "", "", false), mk("/v/ABC-123C.mkv", "ABC-123", 3, PatternLetter, "", "", false), mk("/v/ABC-123H.mkv", "ABC-123H", 0, "", "", "H", false)}, 2, 0, false},
		{"ACH keeps", "ABC-123H", "H", []MatchResult{mk("/v/ABC-123A.mkv", "ABC-123", 1, PatternLetter, "", "", false), mk("/v/ABC-123C.mkv", "ABC-123", 3, PatternLetter, "", "", false), mk("/v/ABC-123H.mkv", "ABC-123H", 0, "", "", "H", false)}, 2, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := ValidateMultipartInDirectory(tc.in)
			require.Len(t, out, len(tc.in))
			assert.Equal(t, []any{tc.id, tc.part, tc.multi, tc.marker}, []any{out[tc.idx].ID, out[tc.idx].PartNumber, out[tc.idx].IsMultiPart, out[tc.idx].RemasterMarker})
		})
	}
	m, err := NewMatcher(&Config{})
	require.NoError(t, err)
	v := ValidateMultipartInDirectory(m.Match([]models.FileMatchInfo{
		{Path: "/v/RCT-156-A.mkv", Name: "RCT-156-A.mkv", Extension: ".mkv"},
		{Path: "/v/RCT-156-B.mkv", Name: "RCT-156-B.mkv", Extension: ".mkv"},
		{Path: "/v/RCT-156-C.mkv", Name: "RCT-156-C.mkv", Extension: ".mkv"},
		{Path: "/v/RCT-156-H.mkv", Name: "RCT-156-H.mkv", Extension: ".mkv"},
	}))
	require.Len(t, v, 4)
	assert.Equal(t, []any{"RCT-156H", "H", false}, []any{v[3].ID, v[3].RemasterMarker, v[3].IsMultiPart})
}

func TestAuditNormalMarkerBoundaryMatrix(t *testing.T) {
	m, _ := NewMatcher(&Config{})
	for _, suffix := range []string{"", "E", "Z"} {
		for _, marker := range []string{"H", "HD", "AI"} {
			for _, sep := range []string{"", "-", "_", ".", " "} {
				for _, tail := range []string{"", "-cd2", "-part03", "-vol4", "-1080p"} {
					name := "IPX-535" + suffix + sep + marker + tail + ".MKV"
					r := m.MatchFile(models.FileMatchInfo{Name: name, Extension: ".mkv"})
					fold := marker
					if fold == "HD" {
						fold = "H"
					}
					want, part := "IPX-535"+suffix+fold, map[string]int{"-cd2": 2, "-part03": 3, "-vol4": 4}[tail]
					if r == nil || r.ID != want || r.RemasterMarker != marker || r.PartNumber != part || m.MatchString(name) != want {
						t.Fatalf("%s: got %+v want %s marker=%s part=%d", name, r, want, marker, part)
					}
				}
			}
		}
	}
	for _, tail := range []string{"HDA", "HDTV", "HDC", "AIR", "H264", "H.264"} {
		r := m.MatchFile(models.FileMatchInfo{Name: "IPX-535-" + tail + ".mkv", Extension: ".mkv"})
		require.NotNil(t, r, tail)
		assert.Equal(t, []string{"IPX-535", ""}, []string{r.ID, r.RemasterMarker}, tail)
	}
}

func TestAuditNormalSiblingRestoration(t *testing.T) {
	m, _ := NewMatcher(&Config{})
	for _, letters := range []string{"AH", "ABH", "ABCH", "ABCDEFGH", "ABCDEFGHIJKLMNOPQRSTUVWXYZ"} {
		rs := make([]MatchResult, 0, len(letters))
		for _, l := range letters {
			n := fmt.Sprintf("ABC-123-%c.mkv", l)
			rs = append(rs, *m.MatchFile(models.FileMatchInfo{Name: n, Extension: ".mkv", Path: "normal/" + n}))
		}
		before := append([]MatchResult(nil), rs...)
		got := ValidateMultipartInDirectory(rs)
		require.True(t, reflect.DeepEqual(rs, before), "mutates input")
		for i, r := range got {
			keepH := letters[i] == 'H' && (letters == "AH" || letters == "ABCH")
			wantID, part, multi := "ABC-123", int(letters[i]-'A')+1, true
			if keepH {
				wantID, part, multi = "ABC-123H", 0, false
			}
			if letters == "AH" {
				part, multi = 0, false
			}
			assert.Equal(t, []any{wantID, part, multi}, []any{r.ID, r.PartNumber, r.IsMultiPart}, letters)
		}
	}
}

func TestAuditPriorCatalogSuffixVariantsUnchanged(t *testing.T) {
	m, _ := NewMatcher(&Config{})
	for _, s := range []string{"E", "Z"} {
		for _, tail := range []string{"", "-cd2", "-part03", "-1080p"} {
			r := m.MatchFile(models.FileMatchInfo{Name: "IPX-535" + s + tail + ".mkv", Extension: ".mkv"})
			require.NotNil(t, r)
			assert.Equal(t, "IPX-535"+s, ValidateMultipartInDirectory([]MatchResult{*r})[0].ID)
		}
	}
	for _, n := range []string{"1rct00156h.mkv", "1rct00156h.cd2.mkv", "189dts00087.mkv", "h_1472smkcx003.mkv"} {
		r, want := m.MatchFile(models.FileMatchInfo{Name: n, Extension: ".mkv"}), strings.ToUpper(strings.Split(n, ".")[0])
		require.NotNil(t, r, n)
		assert.Equal(t, []string{want, want}, []string{r.ID, m.MatchString(n)})
	}
}

func TestBuiltinQualityShadowsContentID(t *testing.T) {
	assert.True(t, builtinQualityShadowsContentID("x265 1rct00156h", "x265"))
	assert.False(t, builtinQualityShadowsContentID("x265", "x265"))
	assert.True(t, builtinQualityShadowsContentID("PCM192 1rct00156h", "PCM192"))
}

func TestRemasterMarkerResolutionAndQualityLabels(t *testing.T) {
	m, err := NewMatcher(&Config{})
	require.NoError(t, err)
	for _, tc := range [][2]string{
		{"IPX-535-H-720p.mkv", "IPX-535H"}, {"IPX-535-HD-480p.mkv", "IPX-535H"}, {"IPX-535-H-720.mkv", "IPX-535H"},
		{"IPX-535-HD-480.mkv", "IPX-535H"}, {"IPX-535-H-576.mkv", "IPX-535H"}, {"IPX-535-HD-144.mkv", "IPX-535H"},
		{"IPX-535-HD-240.mkv", "IPX-535H"}, {"IPX-535-HD-288.mkv", "IPX-535H"}, {"IPX-535-HD-360.mkv", "IPX-535H"},
		{"IPX-535-HD-432.mkv", "IPX-535H"}, {"IPX-535-HD-540.mkv", "IPX-535H"},
		{"ABC.123.HD HDR10.mkv", "ABC-123H"}, {"ABC.123.HD HEVC10.mkv", "ABC-123H"}, {"ABC.123.HD BT2020.mkv", "ABC-123H"},
		{"ABC.123.HD MP3.mkv", "ABC-123H"}, {"ABC.123.HD MP4.mkv", "ABC-123H"}, {"ABC.123.HD PRORES422.mkv", "ABC-123H"},
		{"ABC.123.HD YUV420.mkv", "ABC-123H"}, {"ABC.123.HD RGB444.mkv", "ABC-123H"}, {"ABC.123.HD P010.mkv", "ABC-123H"},
		{"ABC.123.HD DDP5.1.mkv", "ABC-123H"}, {"ABC.123.HD EAC3.mkv", "ABC-123H"}, {"ABC.123.HD DIVX5.mkv", "ABC-123H"},
		{"ABC.123.HD XVID4.mkv", "ABC-123H"}, {"ABC.123.HD MPEG2.mkv", "ABC-123H"}, {"ABC.123.HD VP9.mkv", "ABC-123H"},
		{"IPX-535-H.264.mkv", "IPX-535"}, {"IPX-535-H264.mkv", "IPX-535"},
		{"FHD 1080 HD ABC.123.HD.mkv", "ABC-123H"}, {"FHD 1080 HD A-123-HD.mkv", "A-123H"},
		{"FHD 1080 HD ABEAUTY-123-HD.mkv", "ABEAUTY-123H"}, {"FHD 1080 HD T28.123.HD.mkv", "T28-123H"},
		{"FHD 1080 HD T28 123 HD.mkv", "T28-123H"}, {"FHD 1080 HD IPX-480.mkv", "IPX-480"},
		{"QUALITY 1080 HD AB123.mkv", "AB123"}, {"QUALITY 1080 HD ABC123.mkv", "ABC123"}, {"QUALITY 1080 HD A123.mkv", "A123"},
		{"IPX535 10bit420.mkv", "IPX535"}, {"IPX535 5point1.mkv", "IPX535"},
		{"ABC.123.HD BT709.mkv", "ABC-123H"}, {"ABC.123.HD REC709.mkv", "ABC-123H"}, {"ABC.123.HD SMPTE2084.mkv", "ABC-123H"},
		{"ABC.123.HD PQ2084.mkv", "ABC-123H"}, {"ABC.123.HD HLG2020.mkv", "ABC-123H"}, {"ABC.123.HD ST2084.mkv", "ABC-123H"},
		{"ABC.123.HD YCbCr420.mkv", "ABC-123H"}, {"ABC.123.HD BT601.mkv", "ABC-123H"}, {"ABC.123.HD REC601.mkv", "ABC-123H"},
		{"ABC.123.HD REC2020.mkv", "ABC-123H"}, {"ABC.123.HD BT1886.mkv", "ABC-123H"}, {"ABC.123.HD REC2100.mkv", "ABC-123H"},
		{"ABC.123.HD ST2086.mkv", "ABC-123H"}, {"ABC.123.HD SMPTE2086.mkv", "ABC-123H"}, {"ABC.123.HD BT.601.mkv", "ABC-123H"},
		{"ABC.123.HD REC.2020.mkv", "ABC-123H"}, {"ABC.123.HD REC12.mkv", "ABC-123H"}, {"ABC.123.HD BT60123.mkv", "BT60123"},
		{"ABC.123.HD BT-601.mkv", "BT-601"}, {"ABC.123.HD ABC987.mkv", "ABC987"}, {"BT601 1rct00156h.mkv", "1RCT00156H"},
		{"ABC.123.HD PCM192.mkv", "ABC-123H"}, {"ABC.123.HD LPCM384.mkv", "ABC-123H"}, {"ABC.123.HD PCM.192.mkv", "ABC-123H"},
		{"ABC.123.HD PCM 192.mkv", "ABC-123H"}, {"ABC.123.HD PCM12.mkv", "ABC-123H"}, {"ABC.123.HD PCM00123.mkv", "PCM00123"},
		{"ABC.123.HD PCM-192.mkv", "PCM-192"}, {"PCM192 1rct00156h.mkv", "1RCT00156H"},
		{"ABC.123.HD DTS768.mkv", "ABC-123H"}, {"ABC.123.HD FLAC192.mkv", "ABC-123H"}, {"ABC.123.HD OPUS192.mkv", "ABC-123H"},
		{"ABC.123.HD DTS.768.mkv", "ABC-123H"}, {"ABC.123.HD FLAC 192.mkv", "ABC-123H"}, {"DTS768 1rct00156h.mkv", "1RCT00156H"},
		{"ABC.123.HD DTS24.mkv", "ABC-123H"}, {"ABC.123.HD DTS00123.mkv", "DTS00123"}, {"ABC.123.HD DTS-768.mkv", "ABC-123H"},
		{"DTS-24.mkv", "DTS-24"}, {"DTS-768.mkv", "DTS-768"}, {"189dts00087.mkv", "189DTS00087"},
		{"ABC.123.HD AC3640.mkv", "ABC-123H"}, {"ABC.123.HD EAC3640.mkv", "ABC-123H"}, {"ABC.123.HD AC3.640.mkv", "ABC-123H"},
		{"ABC.123.HD AC3 640.mkv", "ABC-123H"}, {"ABC.123.HD EAC3.640.mkv", "ABC-123H"}, {"AC3640 1rct00156h.mkv", "1RCT00156H"},
		{"ABC.123.HD AC307.mkv", "AC307"}, {"AC-3640.mkv", "AC-3640"}, {"306ac00123.mkv", "306AC00123"}, {"ac00364.mkv", "AC00364"},
		{"AC3640.mkv", ""}, {"AC3640H.mkv", "AC3640H"}, {"PEAC3640.mkv", "PEAC3640"},
		{"QUALITY 1080 HD ABCDEFGHI.123.HD.mkv", "ABCDEFGHI-123H"},
		{"birthday2024.mkv", ""}, {"birthday2024hdr.mkv", ""}, {"birthday2024raw.mkv", ""}, {"documentary2024.mkv", ""},
		{"birthday.2024.HD.mkv", ""}, {"Vacation 2024 HD.mp4", ""}, {"documentary_2024_AI.mkv", ""},
		{"FHD 1080 HD ABC-123-HD x265.mkv", "ABC-123H"}, {"FHD 1080 HD x265 ABC-123-HD.mkv", "ABC-123H"},
		{"QUALITY 1080 HD 1rct00156h x265.mkv", "1RCT00156H"}, {"prefixABC123 junk ABC123-HD.mkv", "ABC123H"},
		{"1080p IPX-535-H-720p.mkv", "IPX-535H"}, {"ABC.123.HD FHD-1080.mkv", "ABC-123H"}, {"ABC.123.HD scene-2.mkv", "ABC-123H"},
		{"ABC.123.HD AVC1.mkv", "ABC-123H"}, {"ABC.123.HD AAC2.mkv", "ABC-123H"}, {"ABC.123.HD VVC1.mkv", "ABC-123H"},
		{"ABC.123.HD AVS3.mkv", "ABC-123H"}, {"ABC.123.HD VVC266.mkv", "ABC-123H"}, {"ABC.123.HD.VVC266.mkv", "ABC-123H"},
		{"ABC.123.HD VVC00123.mkv", "ABC-123H"}, {"VVC266 1rct00156h.mkv", "1RCT00156H"}, {"189vvc00087.mkv", "189VVC00087"},
		{"ABC.123.HD WEB2160.mkv", "ABC-123H"}, {"ABC.123.HD REMUX2160.mkv", "ABC-123H"}, {"ABC.123.HD BLURAY1080.mkv", "ABC-123H"},
		{"ABC.123.HD WEB24.mkv", "ABC-123H"}, {"ABC.123.HD WEB12345.mkv", "WEB12345"}, {"ABC.123.HD WEB0720.mkv", "ABC-123H"},
		{"WEB2160 1rct00156h.mkv", "1RCT00156H"}, {"189web00087.mkv", "189WEB00087"}, {"fweb0123.mkv", "FWEB0123"},
		{"ABC.123.HD WEB-DL2160.mkv", "ABC-123H"}, {"ABC.123.AI WEB-DL2160.mkv", "ABC-123AI"}, {"ABC.123.HD WEBDL2160.mkv", "ABC-123H"},
		{"ABC.123.HD WEBRIP2160.mkv", "ABC-123H"}, {"ABC.123.HD WEB-RIP2160.mkv", "ABC-123H"}, {"ABC.123.HD WEB.DL2160.mkv", "ABC-123H"},
		{"ABC.123.HD WEB-DLRip2160.mkv", "ABC-123H"}, {"ABC.123.HD WEB-DL 2160.mkv", "ABC-123H"}, {"ABC.123.HD WEB-DL24.mkv", "ABC-123H"},
		{"ABC.123.HD WEB-DL12345.mkv", "DL12345"}, {"ABC.123.HD WEB-DL-24.mkv", "DL-24"}, {"ABC.123.HD WEB-2160.mkv", "WEB-2160"},
		{"ABC.123.HD DL2160.mkv", "DL2160"}, {"ABC.123.HD FWEB-DL2160.mkv", "DL2160"}, {"WEB-DL2160 1rct00156h.mkv", "1RCT00156H"},
		{"WEBRIP2160 1rct00156h.mkv", "1RCT00156H"}, {"ABC.123.HD BDRIP1080.mkv", "ABC-123H"}, {"ABC.123.HD BRRIP1080.mkv", "ABC-123H"},
		{"ABC.123.HD BD-RIP1080.mkv", "ABC-123H"}, {"ABC.123.HD BD.RIP1080.mkv", "ABC-123H"}, {"ABC.123.HD BD RIP1080.mkv", "ABC-123H"},
		{"ABC.123.HD BR-RIP1080.mkv", "ABC-123H"}, {"ABC.123.AI BDRIP1080.mkv", "ABC-123AI"}, {"ABC.123.HD BD1080.mkv", "BD1080"},
		{"ABC.123.HD BDR1080.mkv", "BDR1080"}, {"BD1080.mkv", "BD1080"}, {"BD-1080.mkv", "BD-1080"}, {"BR-616.mkv", "BR-616"},
		{"3bd00108.mkv", "3BD00108"}, {"155bdr00108.mkv", "155BDR00108"}, {"BD12.mkv", ""},
		{"ABC.123.HD BDRIP24.mkv", "ABC-123H"}, {"ABC.123.HD BDRIP12345.mkv", "ABC-123H"}, {"ABC.123.HD BD-RIP12345.mkv", "RIP12345"},
		{"ABC.123.HD XBD-RIP1080.mkv", "RIP1080"}, {"BDRIP1080 1rct00156h.mkv", "1RCT00156H"}, {"BD-RIP1080 1rct00156h.mkv", "1RCT00156H"},
		{"ABC.123.HD.mkv", "ABC-123H"}, {"RCT156H.mkv", "RCT-156H"}, {"RCT156H-720p.mkv", "RCT-156H"},
		{"birthday2024hd 1rct00156h.mkv", "1RCT00156H"}, {"sample2024hd dv00899ai.mkv", "DV00899AI"},
		{"ABC.123.HD DTSHD12345.mkv", "ABC-123H"}, {"ABC.123.HD DTSHD24.mkv", "ABC-123H"}, {"ABC.123.HD XDTSHD192.mkv", "XDTSHD192"},
		{"ABC.123.HD DDEX192.mkv", "DDEX192"}, {"ABC.123.HD DDMA192.mkv", "DDMA192"}, {"ABC.123.HD DD-EX448.mkv", "ABC-123H"}, {"DTSHD192.mkv", ""},
	} {
		assert.Equal(t, tc[1], m.MatchString(tc[0]), tc[0])
		got := matchOne(t, m, tc[0])
		assert.Equal(t, tc[1] == "", got == nil, tc[0])
		if got != nil {
			assert.Equal(t, tc[1], got.ID, tc[0])
		}
	}
}

func TestMatchFile_QualityPhrasePlainHyphenatedCatalogID(t *testing.T) {
	m, err := NewMatcher(&Config{})
	require.NoError(t, err)
	for _, tc := range [][3]string{
		{"FHD 1080 HD ABC-1234.mkv", "ABC-1234H", "HD"}, {"FHD 1080 HD ABC-12345.mkv", "ABC-12345H", "HD"},
		{"FHD 1080 HD ABC-1.mkv", "ABC-1H", "HD"}, {"FHD 1080 HD FHD-1080.mkv", "FHD-1080H", "HD"},
		{"FHD 1080 HD UHD-3840.mkv", "FHD-1080H", "HD"}, {"FHD 1080 HD HD-720.mkv", "FHD-1080H", "HD"},
		{"FHD 1080 HD AVC-1.mkv", "FHD-1080H", "HD"}, {"FHD 1080.mkv", "", ""}, {"FHD 1080 HD.mkv", "FHD-1080H", "HD"},
	} {
		assert.Equal(t, tc[1], m.MatchString(tc[0]), tc[0])
		got := matchOne(t, m, tc[0])
		assert.Equal(t, tc[1] == "", got == nil, tc[0])
		if got != nil {
			assert.Equal(t, []string{tc[1], tc[2]}, []string{got.ID, got.RemasterMarker})
		}
	}
}

func TestFusedRemasterPartLabels(t *testing.T) {
	m, err := NewMatcher(&Config{})
	require.NoError(t, err)
	for _, tc := range []struct {
		name, id, marker, matchedBy string
		part                        int
	}{
		{"RCT156HDCD2.mkv", "RCT-156H", "HD", "builtin", 2}, {"rct156hdcd2.mkv", "RCT-156H", "HD", "builtin", 2},
		{"RCT156HCD2.mkv", "RCT-156H", "H", "builtin", 2}, {"ABC12HDPT2.mkv", "ABC-12H", "HD", "builtin", 2},
		{"RCT156HDPART3.mkv", "RCT-156H", "HD", "builtin", 3}, {"T28123HDCD2.mkv", "T-28123H", "HD", "builtin", 2},
		{"rct-156-hdcd2.mkv", "RCT-156H", "HD", "builtin", 2}, {"1rct00156hcd2.mkv", "1RCT00156H", "", "contentid", 2},
		{"1rct00156hdcd2.mkv", "1RCT00156HD", "", "contentid", 2}, {"abeauty00123hdcd2.mkv", "ABEAUTY00123HD", "", "contentid", 2},
		{"118ipx00535cd2.mkv", "118IPX00535", "", "contentid", 2},
	} {
		got := matchOne(t, m, tc.name)
		require.NotNil(t, got, tc.name)
		assert.Equal(t, []any{tc.id, tc.marker, tc.part, PatternExplicit, true, tc.matchedBy, tc.id}, []any{got.ID, got.RemasterMarker, got.PartNumber, got.MultipartPattern, got.IsMultiPart, got.MatchedBy, m.MatchString(tc.name)}, tc.name)
	}
	assert.Equal(t, "RCT-156H", m.MatchString("rct156hd-cd2.mkv"))
	assert.Equal(t, "1RCT00156H", m.MatchString("1rct00156h-cd2.mkv"))
	assert.Nil(t, matchOne(t, m, "RCT156HD2.mkv"))
	assert.Empty(t, m.MatchString("RCT156HD2.mkv"))
}
