package matcher

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDetectPartSuffix(t *testing.T) {
	tests := []struct {
		name, id string
		wantNum  int
		wantSuf  string
		wantPat  string
	}{
		{"IPX-535-pt1", "IPX-535", 1, "-pt1", PatternExplicit},
		{"IPX-535PT2", "IPX-535", 2, "-pt2", PatternExplicit},
		{"IPX-535-part1", "IPX-535", 1, "-part1", PatternExplicit},
		{"IPX-535part2", "IPX-535", 2, "-part2", PatternExplicit},
		{"IPX-535 pt1", "IPX-535", 1, "-pt1", PatternExplicit},
		{"IPX-535_part3", "IPX-535", 3, "-part3", PatternExplicit},
		{"PRED-151-1", "PRED-151", 1, "-1", PatternExplicit},
		{"ABC-123-CD1", "ABC-123", 1, "-cd1", PatternExplicit},
		{"IPX-535_CD2", "IPX-535", 2, "-cd2", PatternExplicit},
		{"IPX-535.disc2", "IPX-535", 2, "-disc2", PatternExplicit},
		{"IPX-535-disk3", "IPX-535", 3, "-disk3", PatternExplicit},
		{"IPX-535 CD1", "IPX-535", 1, "-cd1", PatternExplicit},
		{"IPX-535-cd1-4k", "IPX-535", 1, "-cd1", PatternExplicit},
		{"IPX-535-disc-1", "IPX-535", 1, "-disc1", PatternExplicit},
		{"IPX-535-cd12", "IPX-535", 12, "-cd12", PatternExplicit},
		{"IPX-535cd1", "IPX-535", 1, "-cd1", PatternExplicit},
		{"ABC-123-vol1", "ABC-123", 1, "-vol1", PatternExplicit},
		{"IPX-535.vol2", "IPX-535", 2, "-vol2", PatternExplicit},
		{"IPX-535 vol3", "IPX-535", 3, "-vol3", PatternExplicit},
		{"IPX-535-vol-1", "IPX-535", 1, "-vol1", PatternExplicit},
		{"IPX-535vol2", "IPX-535", 2, "-vol2", PatternExplicit},
		{"IPX-535-C-pt1", "IPX-535", 1, "-pt1", PatternExplicit},
		{"IPX-535-UC-cd2", "IPX-535", 2, "-cd2", PatternExplicit},
		{"IPX-535-1080p-pt1", "IPX-535", 1, "-pt1", PatternExplicit},
		{"IPX-535 (1080p) pt1", "IPX-535", 1, "-pt1", PatternExplicit},
		{"IPX-535-8K-VR-HEVC-pt1", "IPX-535", 1, "-pt1", PatternExplicit},
		{"IPX-535【無修正】pt1", "IPX-535", 1, "-pt1", PatternExplicit},
		{"IPX-535 {1080p} disc2", "IPX-535", 2, "-disc2", PatternExplicit},
		{"[IPX-535]-pt1", "IPX-535", 1, "-pt1", PatternExplicit},
		{"(IPX-535) cd2", "IPX-535", 2, "-cd2", PatternExplicit},
		{"{IPX-535}_part1", "IPX-535", 1, "-part1", PatternExplicit},
		{"【IPX-535】-cd1", "IPX-535", 1, "-cd1", PatternExplicit},
		{"[IPX-535-C]-pt1", "IPX-535", 1, "-pt1", PatternExplicit},
		{"[IPX-535] [4K] pt2", "IPX-535", 2, "-pt2", PatternExplicit},
		{"[OFJE-123] Best Collection Vol.2", "OFJE-123", 2, "-2", PatternTrailing},
		{"(ABC-123) Title pt1", "ABC-123", 0, "", PatternNone},
		{"ABC-123 Some Title Part 2 Story", "ABC-123", 0, "", PatternNone},
		{"MDB-087A", "MDB-087", 1, "-A", PatternLetter},
		{"MDB-087-b", "MDB-087", 2, "-B", PatternLetter},
		{"IPX-535-Z", "IPX-535", 26, "-Z", PatternLetter},
		{"SVFLA-001a-4k", "SVFLA-001", 1, "-A", PatternLetter},
		{"IPX-535a-4k-60", "IPX-535", 1, "-A", PatternLetter},
		{"IPX-535-C-1", "IPX-535", 1, "-1", PatternTrailing},
		{"SVFLA-001a-4k-HDR", "SVFLA-001", 1, "-A", PatternLetter},
		{"SVFLA-001a-1080", "SVFLA-001", 1, "-A", PatternLetter},
		{"SVFLA-001a-[4k]", "SVFLA-001", 1, "-A", PatternLetter},
		{"ABC-123", "ABC-123", 0, "", PatternNone},
		{"IPX-535-4k", "IPX-535", 0, "", PatternNone},
		{"IPX-535-cd", "IPX-535", 0, "", PatternNone},
		{"IPX-535-cd1x", "IPX-535", 0, "", PatternNone},
		{"IPX-535-hdcd1", "IPX-535", 0, "", PatternNone},
		{"IPX-535-cd0", "IPX-535", 0, "", PatternNone},
		{"IPX-535-cd100", "IPX-535", 0, "", PatternNone},
		{"IPX-535-vol0", "IPX-535", 0, "", PatternNone},
		{"IPX-535-vol100", "IPX-535", 0, "", PatternNone},
		{"IPX-535-evol2", "IPX-535", 0, "", PatternNone},
	}
	for _, tt := range tests {
		num, suf, pat, _ := DetectPartSuffix(tt.name, tt.id)
		assert.Equal(t, tt.wantNum, num, tt.name)
		assert.Equal(t, tt.wantSuf, suf, tt.name)
		assert.Equal(t, tt.wantPat, pat, tt.name)
	}
	assert.Equal(t, "explicit", PatternExplicit)
	assert.Equal(t, "letter", PatternLetter)
	assert.Equal(t, "", PatternNone)
}

func TestLetterPart_OutOfRange(t *testing.T) {
	for _, tt := range []struct {
		letter string
		ok     bool
	}{{"0", false}, {"9", false}, {"@", false}, {"a", true}, {"z", true}} {
		n, suf, ok := letterPart(tt.letter)
		assert.Equal(t, tt.ok, ok, tt.letter)
		if !ok {
			assert.Equal(t, 0, n)
			assert.Empty(t, suf)
		}
	}
}
