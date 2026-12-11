package matcher

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

func TestMatcher_R18CatalogShapesAndSuffixes(t *testing.T) {
	m, err := NewMatcher(&Config{})
	require.NoError(t, err)

	tests := []struct {
		filename  string
		wantID    string
		wantPart  int
		wantMulti bool
	}{
		{"OREC-473DOD.mp4", "OREC-473DOD", 0, false},
		{"OREC-473BOD.mkv", "OREC-473BOD", 0, false},
		{"AEDVD-0039RDOD.mp4", "AEDVD-0039RDOD", 0, false},
		{"SGM-06DOD.mp4", "SGM-06DOD", 0, false},
		{"XV-992DOD.mp4", "XV-992DOD", 0, false},
		{"PARAT-00373DOD.mp4", "PARAT-00373DOD", 0, false},
		{"ZIZD-004TK.mp4", "ZIZD-004TK", 0, false},
		{"LCBD-00904TK.mp4", "LCBD-00904TK", 0, false},
		{"DOTM-006TK1.mp4", "DOTM-006TK1", 0, false},
		{"BAGBD-118TK2.mp4", "BAGBD-118TK2", 0, false},
		{"FUKA-001BTK.mp4", "FUKA-001BTK", 0, false},
		{"MOGI-137-EC.mp4", "MOGI-137-EC", 0, false},
		{"GRCH-303-1DOD.mp4", "GRCH-303-1DOD", 0, false},
		{"MXGS-1295DL.mp4", "MXGS-1295DL", 0, false},
		{"DHLD-020Te.mp4", "DHLD-020TE", 0, false},
		{"OA-1146BD.mp4", "OA-1146BD", 0, false},
		{"TBR-23121D.mp4", "TBR-23121D", 0, false},
		{"HODV-21695B.mp4", "HODV-21695B", 0, false},
		{"HRDV-00734A.mp4", "HRDV-00734A", 0, false},
		{"SHIC-258S.mp4", "SHIC-258S", 0, false},
		{"MKDV-002R.mp4", "MKDV-002R", 0, false},
		{"YSN-576X.mp4", "YSN-576X", 0, false},
		{"BIW-2D.mp4", "BIW-2D", 0, false},
		{"www.hjd2048.com@SLRO-001B-pt1.mov", "SLRO-001B", 1, true},
		{"SIDO-D013.mp4", "SIDO-D013", 0, false},
		{"RSTA-M168.mp4", "RSTA-M168", 0, false},
		{"DLV-Y11024.mp4", "DLV-Y11024", 0, false},
		{"HHP-DR078.mp4", "HHP-DR078", 0, false},
		{"Booyah-VR0001.mp4", "BOOYAH-VR0001", 0, false},
		{"AMH-AA005TK.mp4", "AMH-AA005TK", 0, false},
		{"ADV-R0325DOD.mp4", "ADV-R0325DOD", 0, false},
		{"ADV-VSR0466.mp4", "ADV-VSR0466", 0, false},
		{"E-TAMM013.mp4", "E-TAMM013", 0, false},
		{"TD030DVAJ-00222.mp4", "TD030DVAJ-00222", 0, false},
		{"TD012SERO-348.mp4", "TD012SERO-348", 0, false},
		{"GK7SMA-688.mp4", "GK7SMA-688", 0, false},
		{"U18-001.mp4", "U18-001", 0, false},
		{"R18-068.mp4", "R18-068", 0, false},
		{"RUNG1-001.mp4", "RUNG1-001", 0, false},
		{"XV1-002.mp4", "XV1-002", 0, false},
		{"CAV39-94.mp4", "CAV39-94", 0, false},
		{"FANY1-1.mp4", "FANY1-1", 0, false},
		{"10005-94957.mp4", "10005-94957", 0, false},
		{"978486-1915499.mp4", "978486-1915499", 0, false},
		{"2-103005.mp4", "2-103005", 0, false},
		{"10-9224.mp4", "10-9224", 0, false},
		{"000_1211.mp4", "000_1211", 0, false},
		{"180_1879.mp4", "180_1879", 0, false},
		{"dmmmg_0571.mp4", "DMMMG_0571", 0, false},
		{"kiray_039_ema2.mp4", "KIRAY_039", 0, false},
		{"scute_705_miyuki2.mp4", "SCUTE_705", 0, false},
		{"sakd391_uncensored.mp4", "SAKD391", 0, false},
		{"ibw487z_4K_uncensored.wmv", "IBW487Z", 0, false},
		{"PCBP73177.mp4", "PCBP73177", 0, false},
		{"kabr11084_uncensored.mp4", "KABR11084", 0, false},
		{"PJBR1936-C.mov", "PJBR1936", 0, false},
		{"FHD05.mp4", "FHD05", 0, false},
		{"REC078.mp4", "REC078", 0, false},
		{"TMGZ001R.mp4", "TMGZ001R", 0, false},
		{"PARM164BOD.mp4", "PARM164BOD", 0, false},
		{"RZDD01.mp4", "RZDD01", 0, false},
		{"RZDD01-pt2.mp4", "RZDD01", 2, true},
		{"EHM01.javgg.net-1.mov", "EHM01", 0, false},
		{"TBT001D.mp4", "TBT001D", 0, false},
		{"MACB034G.javgg.net-1.avi", "MACB034G", 0, false},
		{"hamedori016.mp4", "HAMEDORI016", 0, false},
		{"ssis_00001.mp4", "SSIS_00001", 0, false},
		{"b536atma00021.mp4", "B536ATMA00021", 0, false},
		{"c9fway055.mp4", "C9FWAY055", 0, false},
		{"ka9oae225.mp4", "KA9OAE225", 0, false},
		{"td045nkjdv01388.mp4", "TD045NKJDV01388", 0, false},
		{"5235gp11m00029.mp4", "5235GP11M00029", 0, false},
		{"m372726.mp4", "M372726", 0, false},
		{"card000001.mp4", "CARD000001", 0, false},
		{"h_244rsama340r.mp4", "H_244RSAMA340R", 0, false},
		{"n_1422ftbd018sp.mp4", "N_1422FTBD018SP", 0, false},
		{"h_1724a008b00009.mp4", "H_1724A008B00009", 0, false},
		{"n_10170551661.mp4", "N_10170551661", 0, false},
		{"h_1326ig00056an02v02.mp4", "H_1326IG00056AN02V02", 0, false},
		{"h_067rnatr031ur.mp4", "H_067RNATR031UR", 0, false},
		{"a_hrkd02.mp4", "A_HRKD02", 0, false},
		{"1nhdtb943tk1.mp4", "1NHDTB943TK1", 0, false},
		{"118docp00159re01.mp4", "118DOCP00159RE01", 0, false},
		{"12hei001tdod.mp4", "12HEI001TDOD", 0, false},
		{"Title-x264 IPX-535.mkv", "IPX-535", 0, false},
		{"FC2-PPV-1178700.mp4", "FC2-PPV-1178700", 0, false},
		{"FC2PPV-1178700.mp4", "FC2-PPV-1178700", 0, false},
		{"FC2PPV1178700-pt1.mp4", "FC2-PPV-1178700", 1, true},
		{"FC2-1178700.mp4", "FC2-PPV-1178700", 0, false},
		{"FC2_PPV_1178700.mp4", "FC2-PPV-1178700", 0, false},
		{"FC2 PPV 1178700.mp4", "FC2-PPV-1178700", 0, false},
		{"HEYZO 1140.mp4", "HEYZO-1140", 0, false},
		{"HEYZO_1140.mp4", "HEYZO-1140", 0, false},
		{"HEYZO.1140.mp4", "HEYZO-1140", 0, false},
		{"heyzo_hd_1140_full.mp4", "HEYZO-1140", 0, false},
		{"heyzo_lt_1140_full.mp4", "HEYZO-1140", 0, false},
		{"HEYZO-HD-1140.mp4", "HEYZO-1140", 0, false},
		{"carib 050317 423.mp4", "CARIB-050317-423", 0, false},
		{"carib.050317.423.mp4", "CARIB-050317-423", 0, false},
		{"1pondo 120419 001.mp4", "1PONDO-120419_001", 0, false},
		{"1pondo.120419.001.mp4", "1PONDO-120419_001", 0, false},
		{"10musume 103117 01.mp4", "10MUSUME-103117_01", 0, false},
		{"10musume.103117.01.mp4", "10MUSUME-103117_01", 0, false},
		{"pacopacomama 120419 001.mp4", "PACOPACOMAMA-120419_001", 0, false},
		{"1000giri-130225-SAYA.mp4", "1000GIRI-130225-SAYA", 0, false},
		{"1000-GIRI-130225-SAYA.mp4", "1000GIRI-130225-SAYA", 0, false},
		{"050317 423.mp4", "050317-423", 0, false},
		{"050317_001_1pondo.mp4", "050317_001-1PONDO", 0, false},
		{"050317 001 1pondo.mp4", "050317_001-1PONDO", 0, false},
		{"050317 001 carib.mp4", "050317-001-CARIB", 0, false},
		{"050317-001-caribpr.mp4", "050317-001-CARIBPR", 0, false},
		{"T-28-567.mp4", "T28-567", 0, false},
		{"T-38-065.mp4", "T38-065", 0, false},
		{"259-LUXU-1683.mp4", "259LUXU-1683", 0, false},
		{"300-MIUM-1387.mp4", "300MIUM-1387", 0, false},
		{"259 LUXU 1683.mp4", "259LUXU-1683", 0, false},
		{"259LUXU_1683.mp4", "259LUXU-1683", 0, false},
		{"259LUXU 1683-pt2.mp4", "259LUXU-1683", 2, true},
		{"999-ZXQV-412.mp4", "999ZXQV-412", 0, false},
		{"Tokyo-Hot-n1234.mp4", "N1234", 0, false},
		{"tokyohot-k1234.mp4", "K1234", 0, false},
		{"sis001.pw@SSIS-001.mp4", "SSIS-001", 0, false},
		{"IPX 535.mp4", "IPX-535", 0, false},
		{"IPX 535-cd2.mp4", "IPX-535", 2, true},
		{"IPX.535.mp4", "IPX-535", 0, false},
		{"IPX_535.mp4", "IPX-535", 0, false},
		{"SSIS 001 [1080p].mkv", "SSIS-001", 0, false},
		{"MIDE.123.1080p.mp4", "MIDE-123", 0, false},
		{"ABW_121_4K.mp4", "ABW-121", 0, false},
		{"HM 09.mp4", "HM-09", 0, false},
		{"ZXQV 412 1080p.mp4", "ZXQV-412", 0, false},
		{"ZXQV_412_uncensored.mp4", "ZXQV-412", 0, false},
		{"ZXQV.412.mkv", "ZXQV-412", 0, false},
		{"480-web-1080 IPX-535.mp4", "IPX-535", 0, false},
		{"720 IPX-535.mp4", "IPX-535", 0, false},
		{"720-IPX-535.mp4", "IPX-535", 0, false},
		{"480_SSIS-001.mp4", "SSIS-001", 0, false},
		{"576.MIDE-123.mp4", "MIDE-123", 0, false},
		{"720 IPX 535.mp4", "IPX-535", 0, false},
		{"100TV-641.avi", "100TV-641", 0, false},
		{"FHD-1080p-60fps-MIDE-123.mp4", "MIDE-123", 0, false},
		{"IPX-535 [AB123456].mkv", "IPX-535", 0, false},
		{"[AB123456].mkv", "AB123456", 0, false},
	}

	for _, tt := range tests {
		t.Run(tt.filename, func(t *testing.T) {
			got := m.MatchFile(models.FileMatchInfo{Path: "/v/" + tt.filename, Name: tt.filename, Extension: ".mp4"})
			require.NotNil(t, got)
			assert.Equal(t, tt.wantID, got.ID)
			assert.Equal(t, tt.wantMulti, got.IsMultiPart)
			if tt.wantMulti {
				assert.Equal(t, tt.wantPart, got.PartNumber)
			}
			assert.Equal(t, tt.wantID, m.MatchString(tt.filename))
		})
	}
}

func TestMatcher_HardNegativesNoFalsePositives(t *testing.T) {
	m, err := NewMatcher(&Config{})
	require.NoError(t, err)

	negatives := []string{
		"The.Matrix.1999.1080p.BluRay.x264-GROUP.mkv",
		"Dune.Part.Two.2024.2160p.WEB-DL.DDP5.1.H265.mkv",
		"Breaking.Bad.S01E01.1080p.BluRay.x264.mkv",
		"[Judas] Attack on Titan - S04E28 [1080p][HEVC x265 10bit].mkv",
		"GOPR1234.MP4",
		"GH010234.MP4",
		"MAH00123.MP4",
		"C0042.MP4",
		"VID-20240315-WA0001.mp4",
		"IMG-20240315.mp4",
		"IMG_20240512_183045.mp4",
		"DSC_0421.MOV",
		"ffmpeg_test_pattern_1080p24.mp4",
		"vlog_kyoto_day3_4k60.mp4",
		"vacation_tokyo_2024_4k.mp4",
		"Replay_2025.02.14-18.00.00.01.mp4",
		"01-01-2025_family.mp4",
		"12-25-2024_christmas.mp4",
		"2026-04-15_demo_recording.mp4",
		"podcast_ep125_audio_video.mp4",
		"sample2024.mp4",
		"holiday2023.mkv",
		"mp4-123.mkv",
		"av1-123.mkv",
		"CamA_Roll02_Take01.mov",
		"GoPro_Hero12_Mountain_Bike.mp4",
		"foo.net-1.mp4",
		"Title-pt12.mkv",
		"999999 123.mp4",
		"The Matrix 1999 1080p.mkv",
		"Dune 2024 2160p.mkv",
		"Episode 123 Finale.mkv",
		"Part 02 Story.mp4",
		"Chapter_01_Intro.mp4",
		"Clip_0042_Raw.mov",
		"Scene_08_Take_03.mov",
		"Issue 4521 Repro.mov",
		"Track 005 Live.mkv",
		"One Piece - 1089.mp4",
		"Frieren - 28 (1080p).mkv",
		"F1 Monaco GP 2024.mkv",
		"UFC 300 Main Event.mp4",
		"GoPro Hero 12 Bike.mp4",
		"Sony A7IV 2024.mp4",
		"Symphony No 9.mkv",
		"Wibble 12345.mp4",
		"WhatsApp Video 2024-03-15 at 14.22.05.mp4",
		"Screen Recording 2024-05-12 at 10.30.00.mov",
		"ZZZXY 12.mp4",
		"DTS.768.mkv",
		"BT.709.mkv",
		"[Erai-raws] One Piece - 1122 [1080p][AB123456].mkv",
		"[SubsPlease] Frieren - 03 (1080p) [9FF72464].mkv",
		"[VCB-Studio] Violet Evergarden [01][Ma10p_1080p][x265_flac].mkv",
		"Rick Astley - Never Gonna Give You Up [dQw4w9WgXcQ].mp4",
		"Tutorial Video Part 42 [0tqQkAt8KMR].mp4",
		"Friends.1x05.1080p.BluRay.mkv",
		"12.Angry.Men.1957.1080p.BluRay.mkv",
		"DSC01234.MP4",
		"DSCN1234.MOV",
		"MOVI0123.AVI",
		"DCIM_0042.MP4",
		"SHOT_0123.MOV",
		"TAKE_0042.MOV",
		"RFC 9110 HTTP Semantics Explained.mp4",
		"RTX 4090 vs RX 7900 Benchmark.mp4",
	}

	for _, fn := range negatives {
		t.Run(fn, func(t *testing.T) {
			assert.Nil(t, m.MatchFile(models.FileMatchInfo{Path: "/v/" + fn, Name: fn, Extension: ".mp4"}))
			assert.Empty(t, m.MatchString(fn))
		})
	}
}

func TestMatcher_DirectoryConfirmedMultipartSuffixes(t *testing.T) {
	m, err := NewMatcher(&Config{})
	require.NoError(t, err)

	t.Run("tagged F and G siblings confirm as multipart", func(t *testing.T) {
		files := []models.FileMatchInfo{
			{Path: "/v/IPX-535F-4k.mp4", Name: "IPX-535F-4k.mp4", Extension: ".mp4"},
			{Path: "/v/IPX-535G-4k.mp4", Name: "IPX-535G-4k.mp4", Extension: ".mp4"},
		}
		got := ValidateMultipartInDirectory(m.Match(files))
		require.Len(t, got, 2)
		assert.Equal(t, "IPX-535", got[0].ID)
		assert.Equal(t, 6, got[0].PartNumber)
		assert.True(t, got[0].IsMultiPart)
		assert.Equal(t, "IPX-535", got[1].ID)
		assert.Equal(t, 7, got[1].PartNumber)
		assert.True(t, got[1].IsMultiPart)
		assert.Equal(t, "IPX-535", m.MatchString("IPX-535F-4k.mp4"))
		assert.Equal(t, "IPX-535", m.MatchString("IPX-535G-4k.mp4"))
	})

	t.Run("bare F and G siblings confirm as multipart", func(t *testing.T) {
		files := []models.FileMatchInfo{
			{Path: "/v/IPX-535F.mp4", Name: "IPX-535F.mp4", Extension: ".mp4"},
			{Path: "/v/IPX-535G.mp4", Name: "IPX-535G.mp4", Extension: ".mp4"},
		}
		got := ValidateMultipartInDirectory(m.Match(files))
		require.Len(t, got, 2)
		assert.Equal(t, "IPX-535", got[0].ID)
		assert.Equal(t, 6, got[0].PartNumber)
		assert.True(t, got[0].IsMultiPart)
		assert.Equal(t, "IPX-535", got[1].ID)
		assert.Equal(t, 7, got[1].PartNumber)
		assert.True(t, got[1].IsMultiPart)
	})

	t.Run("tagged R suffix confirms with non-stripped sibling and restores when lone", func(t *testing.T) {
		paired := ValidateMultipartInDirectory(m.Match([]models.FileMatchInfo{
			{Path: "/v/IPX-535Q-4k.mp4", Name: "IPX-535Q-4k.mp4", Extension: ".mp4"},
			{Path: "/v/IPX-535R-4k.mp4", Name: "IPX-535R-4k.mp4", Extension: ".mp4"},
		}))
		require.Len(t, paired, 2)
		assert.Equal(t, "IPX-535", paired[1].ID)
		assert.Equal(t, 18, paired[1].PartNumber)
		assert.True(t, paired[1].IsMultiPart)
		assert.Equal(t, "IPX-535", m.MatchString("IPX-535R-4k.mp4"))

		lone := ValidateMultipartInDirectory(m.Match([]models.FileMatchInfo{
			{Path: "/v/IPX-535R-4k.mp4", Name: "IPX-535R-4k.mp4", Extension: ".mp4"},
		}))
		require.Len(t, lone, 1)
		assert.Equal(t, "IPX-535R", lone[0].ID)
		assert.False(t, lone[0].IsMultiPart)
	})

	t.Run("bounded catalog alternatives preserve full base ID before multipart F and G tails", func(t *testing.T) {
		cases := []struct {
			name   string
			first  string
			second string
			wantID string
		}{
			{"separated numeric prefix bare", "259-LUXU-1683F.mp4", "259-LUXU-1683G.mp4", "259LUXU-1683"},
			{"separated numeric prefix tagged", "259-LUXU-1683F-4k.mp4", "259-LUXU-1683G-4k.mp4", "259LUXU-1683"},
			{"separated numeric prefix space", "259LUXU 1683F.mp4", "259LUXU 1683G.mp4", "259LUXU-1683"},
			{"single-letter hyphen series bare", "E-TAMM013F.mp4", "E-TAMM013G.mp4", "E-TAMM013"},
			{"single-letter hyphen series tagged", "E-TAMM013F-4k.mp4", "E-TAMM013G-4k.mp4", "E-TAMM013"},
			{"sub-prefix hyphen bare", "SIDO-D013F.mp4", "SIDO-D013G.mp4", "SIDO-D013"},
			{"sub-prefix hyphen tagged", "SIDO-D013F-4k.mp4", "SIDO-D013G-4k.mp4", "SIDO-D013"},
			{"digit-ending label bare", "RUNG1-001F.mp4", "RUNG1-001G.mp4", "RUNG1-001"},
			{"digit-ending label tagged", "RUNG1-001F-4k.mp4", "RUNG1-001G-4k.mp4", "RUNG1-001"},
			{"separated T-28 bare", "T-28-567F.mp4", "T-28-567G.mp4", "T28-567"},
			{"separated T-28 tagged", "T-28-567F-4k.mp4", "T-28-567G-4k.mp4", "T28-567"},
			{"FC2 bare", "FC2-PPV-1234567F.mp4", "FC2-PPV-1234567G.mp4", "FC2-PPV-1234567"},
			{"HEYZO underscore bare", "HEYZO_1234F.mp4", "HEYZO_1234G.mp4", "HEYZO-1234"},
			{"leading resolution prefix ignored before F", "720-IPX-535F-4k.mp4", "720-IPX-535G-4k.mp4", "IPX-535"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				files := []models.FileMatchInfo{
					{Path: "/v/" + tc.first, Name: tc.first, Extension: ".mp4"},
					{Path: "/v/" + tc.second, Name: tc.second, Extension: ".mp4"},
				}
				got := ValidateMultipartInDirectory(m.Match(files))
				require.Len(t, got, 2)
				assert.Equal(t, tc.wantID, got[0].ID)
				assert.Equal(t, 6, got[0].PartNumber)
				assert.True(t, got[0].IsMultiPart)
				assert.Equal(t, tc.wantID, got[1].ID)
				assert.Equal(t, 7, got[1].PartNumber)
				assert.True(t, got[1].IsMultiPart)
				assert.Equal(t, tc.wantID, m.MatchString(tc.first))
				assert.Equal(t, tc.wantID, m.MatchString(tc.second))
			})
		}
	})

	t.Run("normalized IDs strip and restore catalog suffixes with tagged multipart siblings", func(t *testing.T) {
		pairedNumPrefix := ValidateMultipartInDirectory(m.Match([]models.FileMatchInfo{
			{Path: "/v/259-LUXU-1683Q-4k.mp4", Name: "259-LUXU-1683Q-4k.mp4", Extension: ".mp4"},
			{Path: "/v/259-LUXU-1683R-4k.mp4", Name: "259-LUXU-1683R-4k.mp4", Extension: ".mp4"},
		}))
		require.Len(t, pairedNumPrefix, 2)
		assert.Equal(t, "259LUXU-1683", pairedNumPrefix[0].ID)
		assert.Equal(t, 17, pairedNumPrefix[0].PartNumber)
		assert.True(t, pairedNumPrefix[0].IsMultiPart)
		assert.Equal(t, "259LUXU-1683", pairedNumPrefix[1].ID)
		assert.Equal(t, 18, pairedNumPrefix[1].PartNumber)
		assert.True(t, pairedNumPrefix[1].IsMultiPart)
		assert.Equal(t, "259LUXU-1683", m.MatchString("259-LUXU-1683R-4k.mp4"))

		loneNumPrefix := ValidateMultipartInDirectory(m.Match([]models.FileMatchInfo{
			{Path: "/v/259-LUXU-1683R-4k.mp4", Name: "259-LUXU-1683R-4k.mp4", Extension: ".mp4"},
		}))
		require.Len(t, loneNumPrefix, 1)
		assert.Equal(t, "259LUXU-1683R", loneNumPrefix[0].ID)
		assert.False(t, loneNumPrefix[0].IsMultiPart)

		pairedT28 := ValidateMultipartInDirectory(m.Match([]models.FileMatchInfo{
			{Path: "/v/T-28-567D-4k.mp4", Name: "T-28-567D-4k.mp4", Extension: ".mp4"},
			{Path: "/v/T-28-567E-4k.mp4", Name: "T-28-567E-4k.mp4", Extension: ".mp4"},
		}))
		require.Len(t, pairedT28, 2)
		assert.Equal(t, "T28-567", pairedT28[1].ID)
		assert.Equal(t, 5, pairedT28[1].PartNumber)
		assert.True(t, pairedT28[1].IsMultiPart)

		loneT28 := ValidateMultipartInDirectory(m.Match([]models.FileMatchInfo{
			{Path: "/v/T-28-567E-4k.mp4", Name: "T-28-567E-4k.mp4", Extension: ".mp4"},
		}))
		require.Len(t, loneT28, 1)
		assert.Equal(t, "T28-567E", loneT28[0].ID)
		assert.False(t, loneT28[0].IsMultiPart)

		assert.Equal(t, "259LUXU-1683SRA", m.MatchString("259-LUXU-1683sra.mp4"))
		assert.Equal(t, "259LUXU-1683H", m.MatchString("259-LUXU-1683HD.mp4"))
		fusedPart := m.MatchFile(models.FileMatchInfo{Path: "/v/259-LUXU-1683HDcd2.mp4", Name: "259-LUXU-1683HDcd2.mp4", Extension: ".mp4"})
		require.NotNil(t, fusedPart)
		assert.Equal(t, "259LUXU-1683H", fusedPart.ID)
		assert.Equal(t, "HD", fusedPart.RemasterMarker)
		assert.Equal(t, 2, fusedPart.PartNumber)
		assert.True(t, fusedPart.IsMultiPart)
	})
}

func TestMatcher_ParentDirectoryFallback(t *testing.T) {
	m, err := NewMatcher(&Config{})
	require.NoError(t, err)

	t.Run("matches parent directory when basename has no ID", func(t *testing.T) {
		cases := []struct {
			name     string
			path     string
			fileName string
			wantID   string
			wantPart int
			wantMul  bool
		}{
			{"unix standard", "/nas/library/IPX-535/movie.mp4", "movie.mp4", "IPX-535", 0, false},
			{"windows path", `C:\nas\library\259-LUXU-1683\video.mkv`, "video.mkv", "259LUXU-1683", 0, false},
			{"relative parent", "FC2-PPV-1178700/main.mp4", "main.mp4", "FC2-PPV-1178700", 0, false},
			{"path empty falls back to Name", "", "HEYZO_1140/stream.mp4", "HEYZO-1140", 0, false},
			{"site prefix in parent dir", "/nas/hhd800.com@SSIS-001 [1080p]/full.mp4", "full.mp4", "SSIS-001", 0, false},
			{"preserves catalog suffix on parent dir", "/nas/library/IPX-535E-4k/movie.mp4", "movie.mp4", "IPX-535E", 0, false},
			{"explicit part from filename stem", "/nas/library/IPX-535/cd1.mp4", "cd1.mp4", "IPX-535", 1, true},
			{"basename ID beats parent dir ID", "/nas/library/IPX-535/SSIS-001.mp4", "SSIS-001.mp4", "SSIS-001", 0, false},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := m.MatchFile(models.FileMatchInfo{
					Path:      tc.path,
					Name:      tc.fileName,
					Extension: ".mp4",
				})
				require.NotNil(t, got)
				assert.Equal(t, tc.wantID, got.ID)
				assert.Equal(t, tc.wantPart, got.PartNumber)
				assert.Equal(t, tc.wantMul, got.IsMultiPart)
				if tc.path != "" {
					assert.Equal(t, tc.wantID, m.MatchString(tc.path))
				}
			})
		}
	})

	t.Run("confirms directory letter multipart via filename stem", func(t *testing.T) {
		files := []models.FileMatchInfo{
			{Path: "/nas/library/IPX-535/A.mp4", Name: "A.mp4", Extension: ".mp4"},
			{Path: "/nas/library/IPX-535/B.mp4", Name: "B.mp4", Extension: ".mp4"},
		}
		got := ValidateMultipartInDirectory(m.Match(files))
		require.Len(t, got, 2)
		assert.Equal(t, "IPX-535", got[0].ID)
		assert.Equal(t, 1, got[0].PartNumber)
		assert.True(t, got[0].IsMultiPart)
		assert.Equal(t, "IPX-535", got[1].ID)
		assert.Equal(t, 2, got[1].PartNumber)
		assert.True(t, got[1].IsMultiPart)
	})

	t.Run("non-JAV parent directories and root paths do not match", func(t *testing.T) {
		negatives := []struct {
			path string
			name string
		}{
			{"/nas/downloads/movie.mp4", "movie.mp4"},
			{"/nas/The.Matrix.1999.1080p.BluRay.x264/movie.mp4", "movie.mp4"},
			{"/movie.mp4", "movie.mp4"},
			{"///movie.mp4", "movie.mp4"},
			{"./movie.mp4", "movie.mp4"},
			{"../movie.mp4", "movie.mp4"},
			{`C:\movie.mp4`, "movie.mp4"},
			{"movie.mp4", "movie.mp4"},
		}
		for _, tc := range negatives {
			assert.Nil(t, m.MatchFile(models.FileMatchInfo{Path: tc.path, Name: tc.name, Extension: ".mp4"}), tc.path)
			assert.Empty(t, m.MatchString(tc.path), tc.path)
		}
	})
}

func TestMatcher_RegexPrecisionAndPrefixFixes(t *testing.T) {
	m, err := NewMatcher(&Config{})
	require.NoError(t, err)

	positives := []struct {
		filename string
		wantID   string
	}{
		{"AV1_UHD_531XWUNT-575.mp4", "531XWUNT-575"},
		{"4k_259LUXU-1683.mp4", "259LUXU-1683"},
		{"hd_300MIUM-1387.mp4", "300MIUM-1387"},
		{"uncensored_3DSVR-0123.mp4", "3DSVR-0123"},
		{"1080p_S2M-012.mp4", "S2M-012"},
		{"...@SIS001@IPX-535.mp4", "IPX-535"},
		{"sis001@IPX-535.mp4", "IPX-535"},
		{"8842@novelgrp-77@XJPT-420.mp4", "XJPT-420"},
		{"[site]@SIS001@050317-423.mp4", "050317-423"},
		{"IPX-535@site.com.mp4", "IPX-535"},
		{"IPX-535@site.live.mp4", "IPX-535"},
		{"IPX-535@site.network.mp4", "IPX-535"},
		{"IPX-535.HD@site.com.mp4", "IPX-535H"},
		{"IPX535.tv-1080p@site.com.mp4", "IPX535"},
		{"N1234.site.com-pt1@site.com.mp4", "N1234"},
		{"hhd800.com@IPX-535@site.com.mp4", "IPX-535"},
		{"hhd800.com@IPX-535@site.live.mp4", "IPX-535"},
		{"hhd800.com@IPX-535@site.com-pt1.mp4", "IPX-535"},
		{"100-TV-088.mp4", "100TV-088"},
		{"100 TV 288_uncensored.mp4", "100TV-288"},
		{"tag-118abp00123.mp4", "118ABP00123"},
		{"x265_300MIUM-1387.mp4", "300MIUM-1387"},
	}

	for _, tc := range positives {
		t.Run("pos/"+tc.filename, func(t *testing.T) {
			got := m.MatchFile(models.FileMatchInfo{Path: "/v/" + tc.filename, Name: tc.filename, Extension: ".mp4"})
			require.NotNil(t, got)
			assert.Equal(t, tc.wantID, got.ID)
			assert.Equal(t, tc.wantID, m.MatchString(tc.filename))
		})
	}

	partGot := m.MatchFile(models.FileMatchInfo{
		Path:      "/v/hhd800.com@IPX-535@site.com-pt1.mp4",
		Name:      "hhd800.com@IPX-535@site.com-pt1.mp4",
		Extension: ".mp4",
	})
	require.NotNil(t, partGot)
	assert.Equal(t, "IPX-535", partGot.ID)
	assert.Equal(t, 1, partGot.PartNumber)
	assert.True(t, partGot.IsMultiPart)

	negatives := []string{
		"Movie.2024.1080p-WEB-X266.mkv",
		"Movie.2024.1080p-WEB-X265.mkv",
		"Show.S01E01.BD-H264.mkv",
		"Film.DVD-X264.mkv",
		"8842@novelgrp-77@Breaking.Bad.S01E01.mkv",
		"8842@novelgrp-77@The.Dark.Knight.mkv",
		"8842@novelgrp-77@the.dark.knight.mkv",
		"...@SIS001@site.network.mkv",
		"sis001@the.dark.knight.mkv",
		"hhd800.com@Breaking.Bad.S01E01.mkv",
		"hhd800.com@site.live.mkv",
		"200-TV-088.mkv",
	}

	for _, fn := range negatives {
		t.Run("neg/"+fn, func(t *testing.T) {
			assert.Nil(t, m.MatchFile(models.FileMatchInfo{Path: "/v/" + fn, Name: fn, Extension: ".mkv"}))
			assert.Empty(t, m.MatchString(fn))
		})
	}
}
