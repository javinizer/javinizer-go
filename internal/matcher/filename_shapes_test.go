package matcher

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

// Common real-world filename shapes: release-site prefixes, uncensored date
// IDs, labels that contain digits, and title words that look like part
// markers. Each row checks MatchFile and MatchString, which must agree.
// wantPart is checked only on multipart rows: a lone file's letter or
// trailing-number candidate waits for ValidateMultipartInDirectory.
func TestMatcher_CommonFilenameShapes(t *testing.T) {
	m, err := NewMatcher(&Config{})
	require.NoError(t, err)

	tests := []struct {
		filename  string
		wantID    string
		wantPart  int
		wantMulti bool
	}{
		// Release-site prefixes are not IDs.
		{"hhd800.com@IPX-535.mp4", "IPX-535", 0, false},
		{"hjd2048.com@IPX-535.mp4", "IPX-535", 0, false},
		{"big2048.com@IPX-535.mp4", "IPX-535", 0, false},
		{"fun2048.com@IPX-535.mp4", "IPX-535", 0, false},
		{"jav101.com-IPX-535.mp4", "IPX-535", 0, false},
		{"hhd800.com@SSIS-001-C.mp4", "SSIS-001", 0, false},
		{"[hhd800.com]IPX-535.mp4", "IPX-535", 0, false},
		{"hhd800.com@IPX-535-pt2.mp4", "IPX-535", 2, true},
		{"thz.la@IPX-535.mp4", "IPX-535", 0, false},

		// Uncensored date IDs, bare or with a studio prefix.
		{"120419-001.mp4", "120419-001", 0, false},
		{"120419_001.mp4", "120419_001", 0, false},
		{"012345-678.mp4", "012345-678", 0, false},
		{"Carib-120419-001.mp4", "CARIB-120419-001", 0, false},
		{"caribbeancom-120419-001.mp4", "CARIBBEANCOM-120419-001", 0, false},
		{"1pondo-120419_001.mp4", "1PONDO-120419_001", 0, false},
		{"1pon_120419_001.mp4", "1PON_120419_001", 0, false},
		{"10musume-120419_01.mp4", "10MUSUME-120419_01", 0, false},
		{"pacopacomama-120419_001.mp4", "PACOPACOMAMA-120419_001", 0, false},
		{"IMG-120419-001.mp4", "IMG-120419", 0, false}, // not a studio prefix
		{"120419-001-carib-1080p.mp4", "120419-001-CARIB", 0, false},
		// Existing suffix spellings keep their IDs.
		{"020326_001-1PON.mp4", "020326_001-1PON", 0, false},
		{"120419_01-10MU.mp4", "120419_01-10MU", 0, false},
		{"123025-001-CARIB.mp4", "123025-001-CARIB", 0, false},
		{"050419_844-1pon-1080p.mp4", "050419_844-1PON", 0, false},

		// Labels that contain digits keep them.
		{"S2M-012.mp4", "S2M-012", 0, false},
		{"3DSVR-0123.mp4", "3DSVR-0123", 0, false},
		{"MKBD-S123.mp4", "MKBD-S123", 0, false},
		{"300MIUM-123.mp4", "300MIUM-123", 0, false},
		{"259LUXU-1234.mp4", "259LUXU-1234", 0, false},
		{"S2MBD-012.mp4", "S2MBD-012", 0, false},
		{"T28-123.mp4", "T28-123", 0, false},
		// Leading digits glued to a label read as part of it, so a DMM
		// content-id prefix with a hyphen keeps its digits too.
		{"118abp-123.mp4", "118ABP-123", 0, false},

		// Neighbours that must not change.
		{"N1234.mp4", "N1234", 0, false},
		{"h_1472smkcx003.mp4", "H_1472SMKCX003", 0, false},
		{"IPX-535-1080p.mp4", "IPX-535", 0, false},
		{"1080p-IPX-535.mp4", "IPX-535", 0, false},
		{"4K-IPX-535.mp4", "IPX-535", 0, false},
		{"IPX-535-4K.mp4", "IPX-535", 0, false},
		{"x264-IPX-535.mp4", "IPX-535", 0, false},
		{"FC2-PPV-1234567.mp4", "PPV-1234567", 0, false},
		{"FC2PPV-1234567.mp4", "PPV-1234567", 0, false},
		{"HEYZO-1234.mp4", "HEYZO-1234", 0, false},
		{"2019.12.04 IPX-535.mp4", "IPX-535", 0, false},
		{"IPX-535 hhd800.com.mp4", "IPX-535", 0, false},

		// Part words inside a title do not make a lone file multipart. A title
		// ending in ".2" is a trailing-number candidate, which needs a sibling.
		{"OFJE-123 Best Collection Vol.2.mp4", "OFJE-123", 0, false},
		{"MIDE-123 Some Title Part 2 Story.mp4", "MIDE-123", 0, false},
		{"ABC-123 Title pt1.mp4", "ABC-123", 0, false},
		// Part markers right after the ID still count.
		{"RCT-156-HD-vol2.mp4", "RCT-156H", 2, true},
		{"RCT156HDvol2.mp4", "RCT-156H", 2, true},
		{"ABC-123-cd2.mp4", "ABC-123", 2, true},
		{"ABC-123-pt1.mp4", "ABC-123", 1, true},
		{"ABC-123 Part 2.mp4", "ABC-123", 2, true},
		{"IPX-535 vol3.mp4", "IPX-535", 3, true},
		{"IPX-535-pt1 Disc1.mp4", "IPX-535", 1, true},
		{"IPX-535-cd1-4k.mp4", "IPX-535", 1, true},
	}

	for _, tt := range tests {
		t.Run(tt.filename, func(t *testing.T) {
			got := m.MatchFile(models.FileMatchInfo{Path: "/v/" + tt.filename, Name: tt.filename, Extension: ".mp4"})
			require.NotNil(t, got)
			assert.Equal(t, tt.wantID, got.ID, "MatchFile ID")
			assert.Equal(t, tt.wantMulti, got.IsMultiPart, "IsMultiPart")
			if tt.wantMulti {
				assert.Equal(t, tt.wantPart, got.PartNumber, "PartNumber")
			}
			assert.Equal(t, tt.wantID, m.MatchString(tt.filename), "MatchString")
		})
	}
}
