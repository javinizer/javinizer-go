package matcher

import (
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMatcher_InvalidRegex(t *testing.T) {
	cfg := &Config{
		RegexEnabled: true,
		RegexPattern: `[invalid(regex`,
	}

	_, err := NewMatcher(cfg)
	if err == nil {
		t.Error("Expected error for invalid regex, got nil")
	}
}

// TestValidateMultipartInDirectory tests the directory context validation for letter-based multipart patterns
func TestValidateMultipartInDirectory(t *testing.T) {
	testCases := []struct {
		name          string
		results       []MatchResult
		expectedMulti []bool // Expected IsMultiPart after validation for each result
		desc          string
	}{
		{
			name: "single file with letter suffix - NOT multipart",
			results: []MatchResult{
				{
					ID:               "ABW-121",
					PartNumber:       3,
					PartSuffix:       "-C",
					MultipartPattern: PatternLetter,
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/ABW-121-C.mp4"},
				},
			},
			expectedMulti: []bool{false},
			desc:          "Single file with -C suffix (Chinese subtitles) should NOT be treated as multipart",
		},
		{
			name: "multiple letter-pattern files same ID - IS multipart",
			results: []MatchResult{
				{
					ID:               "ABW-121",
					PartNumber:       1,
					PartSuffix:       "-A",
					MultipartPattern: PatternLetter,
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/ABW-121-A.mp4"},
				},
				{
					ID:               "ABW-121",
					PartNumber:       2,
					PartSuffix:       "-B",
					MultipartPattern: PatternLetter,
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/ABW-121-B.mp4"},
				},
			},
			expectedMulti: []bool{true, true},
			desc:          "Two files with same ID and letter suffixes should be detected as multipart",
		},
		{
			name: "two letter+quality-tag files same ID - IS multipart",
			results: []MatchResult{
				{
					ID:               "SVFLA-001",
					PartNumber:       1,
					PartSuffix:       "-A",
					MultipartPattern: PatternLetter,
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/SVFLA-001a-4k.mp4"},
				},
				{
					ID:               "SVFLA-001",
					PartNumber:       2,
					PartSuffix:       "-B",
					MultipartPattern: PatternLetter,
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/SVFLA-001b-4k.mp4"},
				},
			},
			expectedMulti: []bool{true, true},
			desc:          "Two letter+quality-tag files with same ID should be detected as multipart",
		},
		{
			name: "single letter+quality-tag file - NOT multipart",
			results: []MatchResult{
				{
					ID:               "SVFLA-001",
					PartNumber:       1,
					PartSuffix:       "-A",
					MultipartPattern: PatternLetter,
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/SVFLA-001a-4k.mp4"},
				},
			},
			expectedMulti: []bool{false},
			desc:          "Single letter+quality-tag file should NOT be treated as multipart",
		},
		{
			name: "same letter, different quality tag - NOT multipart (same part, different encode)",
			results: []MatchResult{
				{
					ID:               "IPX-535",
					PartNumber:       1,
					PartSuffix:       "-A",
					MultipartPattern: PatternLetter,
					IsMultiPart:      false,
					TrailingPrefix:   "-4k",
					File:             models.FileMatchInfo{Path: "/videos/IPX-535a-4k.mp4"},
				},
				{
					ID:               "IPX-535",
					PartNumber:       1,
					PartSuffix:       "-A",
					MultipartPattern: PatternLetter,
					IsMultiPart:      false,
					TrailingPrefix:   "-1080p",
					File:             models.FileMatchInfo{Path: "/videos/IPX-535a-1080p.mp4"},
				},
			},
			expectedMulti: []bool{false, false},
			desc:          "Two files with same part letter but different quality tags are the same part (duplicate encodes), not two parts",
		},
		{
			name: "same letter, same trailing tag, different container - NOT multipart (same part)",
			results: []MatchResult{
				{
					ID:               "IPX-535",
					PartNumber:       1,
					PartSuffix:       "-A",
					MultipartPattern: PatternLetter,
					IsMultiPart:      false,
					TrailingPrefix:   "-4k",
					File:             models.FileMatchInfo{Path: "/videos/IPX-535a-4k.mp4"},
				},
				{
					ID:               "IPX-535",
					PartNumber:       1,
					PartSuffix:       "-A",
					MultipartPattern: PatternLetter,
					IsMultiPart:      false,
					TrailingPrefix:   "-4k",
					File:             models.FileMatchInfo{Path: "/videos/IPX-535a-4k.mkv"},
				},
			},
			expectedMulti: []bool{false, false},
			desc:          "Two files with the same part letter and same trailing tag (e.g. mp4 + mkv encodes) are the same part, not two parts",
		},
		{
			name: "letter + non-quality trailing word - NOT multipart (edition variant)",
			results: []MatchResult{
				{
					ID: "IPX-535", PartNumber: 0, PartSuffix: "", MultipartPattern: PatternNone, IsMultiPart: false,
					File: models.FileMatchInfo{Path: "/videos/IPX-535-A-extra.mp4"},
				},
				{
					ID: "IPX-535", PartNumber: 0, PartSuffix: "", MultipartPattern: PatternNone, IsMultiPart: false,
					File: models.FileMatchInfo{Path: "/videos/IPX-535-B-extra.mp4"},
				},
			},
			expectedMulti: []bool{false, false},
			desc:          "Letter + a non-quality trailing word (e.g. -extra) is an edition/variant, not a part; the regex only accepts digit-first resolution tags as trailing content",
		},
		{
			name: "bare A/B and tagged A/B-4k overlap - only one set confirms",
			results: []MatchResult{
				{
					ID: "IPX-535", PartNumber: 1, PartSuffix: "-A", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "", File: models.FileMatchInfo{Path: "/videos/IPX-535-A.mp4"},
				},
				{
					ID: "IPX-535", PartNumber: 2, PartSuffix: "-B", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "", File: models.FileMatchInfo{Path: "/videos/IPX-535-B.mp4"},
				},
				{
					ID: "IPX-535", PartNumber: 1, PartSuffix: "-A", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-4k", File: models.FileMatchInfo{Path: "/videos/IPX-535a-4k.mp4"},
				},
				{
					ID: "IPX-535", PartNumber: 2, PartSuffix: "-B", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-4k", File: models.FileMatchInfo{Path: "/videos/IPX-535b-4k.mp4"},
				},
			},
			expectedMulti: []bool{true, true, false, false},
			desc:          "Bare A/B and tagged A/B-4k both render -pt1/-pt2; the bare set confirms first and the tagged set is rejected to avoid the collision (duplicate targets left to the organize layer)",
		},
		{
			name: "bare letter and tagged letter do NOT cross-validate",
			results: []MatchResult{
				{
					ID: "ABW-121", PartNumber: 3, PartSuffix: "-C", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "", File: models.FileMatchInfo{Path: "/videos/ABW-121-C.mp4"},
				},
				{
					ID: "ABW-121", PartNumber: 1, PartSuffix: "-A", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-4k", File: models.FileMatchInfo{Path: "/videos/ABW-121-A-4k.mp4"},
				},
				{
					ID: "ABW-121", PartNumber: 2, PartSuffix: "-B", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-4k", File: models.FileMatchInfo{Path: "/videos/ABW-121-B-4k.mp4"},
				},
			},
			expectedMulti: []bool{false, true, true},
			desc:          "Bare letter C (subtitle variant) does not cross-validate with tagged letters A/B-4k; the tagged pair confirms among themselves, the bare C stays single-part",
		},
		{
			name: "different letters, different trailing tags - both confirm (distinct parts)",
			results: []MatchResult{
				{
					ID: "IPX-535", PartNumber: 1, PartSuffix: "-A", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-4k", File: models.FileMatchInfo{Path: "/videos/IPX-535a-4k.mp4"},
				},
				{
					ID: "IPX-535", PartNumber: 2, PartSuffix: "-B", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-1080p", File: models.FileMatchInfo{Path: "/videos/IPX-535b-1080p.mp4"},
				},
			},
			expectedMulti: []bool{true, true},
			desc:          "a-4k and b-1080p are distinct parts (letters A and B); differing trailing tags do not change the part identity, so both confirm as parts 1 and 2",
		},
		{
			name: "transitive overlap via shared part - later candidate NOT confirmed (order-independent)",
			results: []MatchResult{
				{
					ID: "IPX-535", PartNumber: 1, PartSuffix: "-A", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-4k", File: models.FileMatchInfo{Path: "/videos/IPX-535a-4k.mp4"},
				},
				{
					ID: "IPX-535", PartNumber: 2, PartSuffix: "-B", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-4k", File: models.FileMatchInfo{Path: "/videos/IPX-535b-4k.mp4"},
				},
				{
					ID: "IPX-535", PartNumber: 1, PartSuffix: "-A", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-1080p", File: models.FileMatchInfo{Path: "/videos/IPX-535a-1080p.mp4"},
				},
				{
					ID: "IPX-535", PartNumber: 2, PartSuffix: "-B", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-2160p", File: models.FileMatchInfo{Path: "/videos/IPX-535b-2160p.mp4"},
				},
				{
					ID: "IPX-535", PartNumber: 3, PartSuffix: "-C", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-2160p", File: models.FileMatchInfo{Path: "/videos/IPX-535c-2160p.mp4"},
				},
			},
			expectedMulti: []bool{false, false, false, false, false},
			desc:          "X={1,2}-4k, Y={1}-1080p, Z={2,3}-2160p: Z shares part 2 with the invalidated X, so Z must NOT confirm regardless of map iteration order (part 2 would collide)",
		},
		{
			name: "part number shared across letter groups - candidate NOT confirmed",
			results: []MatchResult{
				{
					ID: "IPX-535", PartNumber: 1, PartSuffix: "-A", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-4k", File: models.FileMatchInfo{Path: "/videos/IPX-535a-4k.mp4"},
				},
				{
					ID: "IPX-535", PartNumber: 2, PartSuffix: "-B", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-4k", File: models.FileMatchInfo{Path: "/videos/IPX-535b-4k.mp4"},
				},
				{
					ID: "IPX-535", PartNumber: 1, PartSuffix: "-A", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-1080p", File: models.FileMatchInfo{Path: "/videos/IPX-535a-1080p.mp4"},
				},
			},
			expectedMulti: []bool{false, false, false},
			desc:          "Part number 1 appears in both the -4k and -1080p letter groups, so the -4k candidate is not confirmed (a-1080p would otherwise be misclassified as the single-part ID.mp4); duplicate targets left to the organize layer",
		},
		{
			name: "letter group overlapping trailing group - letter group NOT confirmed",
			results: []MatchResult{
				{
					ID: "IPX-535", PartNumber: 1, PartSuffix: "-A", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-4k", File: models.FileMatchInfo{Path: "/videos/IPX-535a-4k.mp4"},
				},
				{
					ID: "IPX-535", PartNumber: 2, PartSuffix: "-B", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-4k", File: models.FileMatchInfo{Path: "/videos/IPX-535b-4k.mp4"},
				},
				{
					ID: "IPX-535", PartNumber: 1, PartSuffix: "-1", MultipartPattern: PatternTrailing, IsMultiPart: false,
					TrailingPrefix: "-HD", File: models.FileMatchInfo{Path: "/videos/IPX-535-HD-1.mp4"},
				},
				{
					ID: "IPX-535", PartNumber: 2, PartSuffix: "-2", MultipartPattern: PatternTrailing, IsMultiPart: false,
					TrailingPrefix: "-HD", File: models.FileMatchInfo{Path: "/videos/IPX-535-HD-2.mp4"},
				},
			},
			expectedMulti: []bool{false, false, true, true},
			desc:          "Letter group parts 1/2 overlap a trailing group parts 1/2, so the letter group is not confirmed (would collide on -pt1/-pt2); trailing group still confirms",
		},
		{
			name: "letter group overlapping explicit part - letter group NOT confirmed",
			results: []MatchResult{
				{
					ID: "IPX-535", PartNumber: 1, PartSuffix: "-pt1", MultipartPattern: PatternExplicit, IsMultiPart: true,
					File: models.FileMatchInfo{Path: "/videos/IPX-535-pt1.mp4"},
				},
				{
					ID: "IPX-535", PartNumber: 1, PartSuffix: "-A", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-4k", File: models.FileMatchInfo{Path: "/videos/IPX-535a-4k.mp4"},
				},
				{
					ID: "IPX-535", PartNumber: 2, PartSuffix: "-B", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-4k", File: models.FileMatchInfo{Path: "/videos/IPX-535b-4k.mp4"},
				},
			},
			expectedMulti: []bool{true, false, false},
			desc:          "Letter group parts 1/2 overlap explicit pt1 on part 1, so the letter group is not confirmed (would collide on -pt1); explicit stays multipart",
		},
		{
			name: "disjoint quality-tag groups - both confirm (no part-number overlap)",
			results: []MatchResult{
				{
					ID: "IPX-535", PartNumber: 1, PartSuffix: "-A", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-4k", File: models.FileMatchInfo{Path: "/videos/IPX-535a-4k.mp4"},
				},
				{
					ID: "IPX-535", PartNumber: 2, PartSuffix: "-B", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-4k", File: models.FileMatchInfo{Path: "/videos/IPX-535b-4k.mp4"},
				},
				{
					ID: "IPX-535", PartNumber: 3, PartSuffix: "-C", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-1080p", File: models.FileMatchInfo{Path: "/videos/IPX-535c-1080p.mp4"},
				},
				{
					ID: "IPX-535", PartNumber: 4, PartSuffix: "-D", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-1080p", File: models.FileMatchInfo{Path: "/videos/IPX-535d-1080p.mp4"},
				},
			},
			expectedMulti: []bool{true, true, true, true},
			desc:          "Two quality-tag groups with disjoint part numbers (1-2 and 3-4) produce distinct -pt1/-pt2/-pt3/-pt4 targets, so both confirm",
		},
		{
			name: "two quality-tag groups same ID - NOT multipart (would collide on -pt1/-pt2)",
			results: []MatchResult{
				{
					ID: "IPX-535", PartNumber: 1, PartSuffix: "-A", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-4k", File: models.FileMatchInfo{Path: "/videos/IPX-535a-4k.mp4"},
				},
				{
					ID: "IPX-535", PartNumber: 2, PartSuffix: "-B", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-4k", File: models.FileMatchInfo{Path: "/videos/IPX-535b-4k.mp4"},
				},
				{
					ID: "IPX-535", PartNumber: 1, PartSuffix: "-A", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-1080p", File: models.FileMatchInfo{Path: "/videos/IPX-535a-1080p.mp4"},
				},
				{
					ID: "IPX-535", PartNumber: 2, PartSuffix: "-B", MultipartPattern: PatternLetter, IsMultiPart: false,
					TrailingPrefix: "-1080p", File: models.FileMatchInfo{Path: "/videos/IPX-535b-1080p.mp4"},
				},
			},
			expectedMulti: []bool{false, false, false, false},
			desc:          "Two distinct quality-tag groups (4k and 1080p) for the same ID would both render ID-pt1/pt2 targets and collide under concurrent apply, so neither group confirms; duplicate single-part targets are left to the organize layer's conflict detection",
		},
		{
			name: "A/A/B same tag - NOT multipart (duplicate part number A)",
			results: []MatchResult{
				{
					ID:               "IPX-535",
					PartNumber:       1,
					PartSuffix:       "-A",
					MultipartPattern: PatternLetter,
					IsMultiPart:      false,
					TrailingPrefix:   "-4k",
					File:             models.FileMatchInfo{Path: "/videos/IPX-535a-4k.mp4"},
				},
				{
					ID:               "IPX-535",
					PartNumber:       1,
					PartSuffix:       "-A",
					MultipartPattern: PatternLetter,
					IsMultiPart:      false,
					TrailingPrefix:   "-4k",
					File:             models.FileMatchInfo{Path: "/videos/IPX-535a-4k.mkv"},
				},
				{
					ID:               "IPX-535",
					PartNumber:       2,
					PartSuffix:       "-B",
					MultipartPattern: PatternLetter,
					IsMultiPart:      false,
					TrailingPrefix:   "-4k",
					File:             models.FileMatchInfo{Path: "/videos/IPX-535b-4k.mp4"},
				},
			},
			expectedMulti: []bool{false, false, false},
			desc:          "A/A/B with a shared tag has a duplicate part number (A), so none are confirmed multipart — no colliding -pt1 names",
		},
		{
			name: "explicit pattern stays multipart regardless of sibling count",
			results: []MatchResult{
				{
					ID:               "IPX-535",
					PartNumber:       1,
					PartSuffix:       "-pt1",
					MultipartPattern: PatternExplicit,
					IsMultiPart:      true,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-pt1.mp4"},
				},
			},
			expectedMulti: []bool{true},
			desc:          "Explicit patterns (pt1, part2, etc.) are always multipart",
		},
		{
			name: "mixed patterns - only letter patterns validated",
			results: []MatchResult{
				{
					ID:               "IPX-535",
					PartNumber:       1,
					PartSuffix:       "-pt1",
					MultipartPattern: PatternExplicit,
					IsMultiPart:      true,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-pt1.mp4"},
				},
				{
					ID:               "ABW-121",
					PartNumber:       3,
					PartSuffix:       "-C",
					MultipartPattern: PatternLetter,
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/ABW-121-C.mp4"},
				},
			},
			expectedMulti: []bool{true, false},
			desc:          "Explicit multipart stays multipart, lone letter pattern stays single",
		},
		{
			name: "different directories - separate validation",
			results: []MatchResult{
				{
					ID:               "ABW-121",
					PartNumber:       1,
					PartSuffix:       "-A",
					MultipartPattern: PatternLetter,
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/dir1/ABW-121-A.mp4"},
				},
				{
					ID:               "ABW-121",
					PartNumber:       2,
					PartSuffix:       "-B",
					MultipartPattern: PatternLetter,
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/dir2/ABW-121-B.mp4"},
				},
			},
			expectedMulti: []bool{false, false},
			desc:          "Same ID but different directories should NOT be grouped as multipart",
		},
		{
			name: "three parts with letter suffixes",
			results: []MatchResult{
				{
					ID:               "MDB-087",
					PartNumber:       1,
					PartSuffix:       "-A",
					MultipartPattern: PatternLetter,
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/MDB-087-A.mp4"},
				},
				{
					ID:               "MDB-087",
					PartNumber:       2,
					PartSuffix:       "-B",
					MultipartPattern: PatternLetter,
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/MDB-087-B.mp4"},
				},
				{
					ID:               "MDB-087",
					PartNumber:       3,
					PartSuffix:       "-C",
					MultipartPattern: PatternLetter,
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/MDB-087-C.mp4"},
				},
			},
			expectedMulti: []bool{true, true, true},
			desc:          "Three letter-pattern files with same ID should all be multipart",
		},
		{
			name: "single trailing-number file - NOT multipart",
			results: []MatchResult{
				{
					ID:               "IPX-535",
					PartNumber:       1,
					PartSuffix:       "-1",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-uncen",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-uncen-1.mp4"},
				},
			},
			expectedMulti: []bool{false},
			desc:          "Single file with trailing -1 (e.g. uncen-1) should NOT be treated as multipart",
		},
		{
			name: "multiple trailing-pattern files same ID - IS multipart",
			results: []MatchResult{
				{
					ID:               "SGKI-071",
					PartNumber:       1,
					PartSuffix:       "-1",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-un-javgg.net",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/SGKI-071-un-javgg.net-1.mp4"},
				},
				{
					ID:               "SGKI-071",
					PartNumber:       2,
					PartSuffix:       "-2",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-un-javgg.net",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/SGKI-071-un-javgg.net-2.mp4"},
				},
			},
			expectedMulti: []bool{true, true},
			desc:          "Two trailing-pattern files with same ID should be detected as multipart",
		},
		{
			name: "two trailing files same prefix validate each other",
			results: []MatchResult{
				{
					ID:               "IPX-535",
					PartNumber:       1,
					PartSuffix:       "-1",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-HD",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-HD-1.mp4"},
				},
				{
					ID:               "IPX-535",
					PartNumber:       2,
					PartSuffix:       "-2",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-HD",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-HD-2.mp4"},
				},
			},
			expectedMulti: []bool{true, true},
			desc:          "Two trailing-pattern files validate each other as multipart",
		},
		{
			name:          "empty results",
			results:       []MatchResult{},
			expectedMulti: []bool{},
			desc:          "Empty input should return empty output",
		},
		{
			name: "letter and explicit patterns mixed for same ID",
			results: []MatchResult{
				{
					ID:               "IPX-535",
					PartNumber:       1,
					PartSuffix:       "-A",
					MultipartPattern: PatternLetter,
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-A.mp4"},
				},
				{
					ID:               "IPX-535",
					PartNumber:       2,
					PartSuffix:       "-pt2",
					MultipartPattern: PatternExplicit,
					IsMultiPart:      true,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-pt2.mp4"},
				},
			},
			expectedMulti: []bool{false, true},
			desc:          "Mixed: explicit stays true, single letter stays false (needs 2+ letter files)",
		},
		{
			name: "no pattern files unchanged",
			results: []MatchResult{
				{
					ID:               "IPX-535",
					PartNumber:       0,
					PartSuffix:       "",
					MultipartPattern: PatternNone,
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535.mp4"},
				},
			},
			expectedMulti: []bool{false},
			desc:          "Files with no pattern should remain single-part",
		},

		// ── Trailing-pattern edge cases ────────────────────────────────────────
		{
			name: "three trailing-pattern files same ID",
			results: []MatchResult{
				{
					ID:               "IPX-535",
					PartNumber:       1,
					PartSuffix:       "-1",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-HD",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-HD-1.mp4"},
				},
				{
					ID:               "IPX-535",
					PartNumber:       2,
					PartSuffix:       "-2",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-HD",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-HD-2.mp4"},
				},
				{
					ID:               "IPX-535",
					PartNumber:       3,
					PartSuffix:       "-3",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-HD",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-HD-3.mp4"},
				},
			},
			expectedMulti: []bool{true, true, true},
			desc:          "Three trailing-pattern files with same ID should all be multipart",
		},
		{
			name: "single trailing file alone stays single",
			results: []MatchResult{
				{
					ID:               "IPX-535",
					PartNumber:       1,
					PartSuffix:       "-1",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-uncen",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-uncen-1.mp4"},
				},
			},
			expectedMulti: []bool{false},
			desc:          "Lone trailing-pattern file (e.g. uncen-1) should NOT be multipart",
		},
		{
			name: "trailing files in different directories - separate validation",
			results: []MatchResult{
				{
					ID:               "IPX-535",
					PartNumber:       1,
					PartSuffix:       "-1",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-HD",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/dir1/IPX-535-HD-1.mp4"},
				},
				{
					ID:               "IPX-535",
					PartNumber:       2,
					PartSuffix:       "-2",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-uncen",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/dir2/IPX-535-uncen-2.mp4"},
				},
			},
			expectedMulti: []bool{false, false},
			desc:          "Trailing-pattern files in different directories should NOT be grouped",
		},
		{
			name: "trailing + letter patterns for same ID - do NOT cross-validate",
			results: []MatchResult{
				{
					ID:               "IPX-535",
					PartNumber:       1,
					PartSuffix:       "-1",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-HD",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-HD-1.mp4"},
				},
				{
					ID:               "IPX-535",
					PartNumber:       2,
					PartSuffix:       "-B",
					MultipartPattern: PatternLetter,
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-B.mp4"},
				},
			},
			expectedMulti: []bool{false, false},
			desc:          "Trailing and letter patterns are separate conventions and should NOT cross-validate",
		},
		{
			name: "trailing + explicit patterns for same ID",
			results: []MatchResult{
				{
					ID:               "IPX-535",
					PartNumber:       1,
					PartSuffix:       "-1",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-HD",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-HD-1.mp4"},
				},
				{
					ID:               "IPX-535",
					PartNumber:       2,
					PartSuffix:       "-pt2",
					MultipartPattern: PatternExplicit,
					IsMultiPart:      true,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-pt2.mp4"},
				},
			},
			expectedMulti: []bool{false, true},
			desc:          "Trailing stays false (only 1 ambiguous), explicit stays true",
		},
		{
			name: "trailing file alongside no-pattern file - NOT validated",
			results: []MatchResult{
				{
					ID:               "IPX-535",
					PartNumber:       1,
					PartSuffix:       "-1",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-HD",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-HD-1.mp4"},
				},
				{
					ID:               "IPX-535",
					PartNumber:       0,
					PartSuffix:       "",
					MultipartPattern: PatternNone,
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535.mp4"},
				},
			},
			expectedMulti: []bool{false, false},
			desc:          "No-pattern sibling doesn't count for trailing validation",
		},
		{
			name: "multiple IDs in same directory - validated independently",
			results: []MatchResult{
				{
					ID:               "IPX-535",
					PartNumber:       1,
					PartSuffix:       "-1",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-HD",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-HD-1.mp4"},
				},
				{
					ID:               "IPX-535",
					PartNumber:       2,
					PartSuffix:       "-2",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-HD",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-HD-2.mp4"},
				},
				{
					ID:               "ABC-123",
					PartNumber:       3,
					PartSuffix:       "-C",
					MultipartPattern: PatternLetter,
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/ABC-123-C.mp4"},
				},
			},
			expectedMulti: []bool{true, true, false},
			desc:          "IPX-535 trailing pair validates; ABC-123 lone letter does not",
		},
		{
			name: "trailing files with different prefixes - NOT multipart",
			results: []MatchResult{
				{
					ID:               "IPX-535",
					PartNumber:       1,
					PartSuffix:       "-1",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-uncen",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-uncen-1.mp4"},
				},
				{
					ID:               "IPX-535",
					PartNumber:       2,
					PartSuffix:       "-2",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-leak",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-leak-2.mp4"},
				},
			},
			expectedMulti: []bool{false, false},
			desc:          "Trailing files with different prefixes (e.g. uncen vs leak) are different variants, not parts",
		},
		{
			name: "trailing file + letter file same ID - NOT cross-validated",
			results: []MatchResult{
				{
					ID:               "IPX-535",
					PartNumber:       1,
					PartSuffix:       "-1",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-uncen",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-uncen-1.mp4"},
				},
				{
					ID:               "IPX-535",
					PartNumber:       3,
					PartSuffix:       "-C",
					MultipartPattern: PatternLetter,
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-C.mp4"},
				},
			},
			expectedMulti: []bool{false, false},
			desc:          "Trailing (uncen-1) + Letter (-C subtitles) are different conventions, NOT parts",
		},
		{
			name: "trailing files with same prefix validate correctly",
			results: []MatchResult{
				{
					ID:               "IPX-535",
					PartNumber:       1,
					PartSuffix:       "-1",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-HD",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-HD-1.mp4"},
				},
				{
					ID:               "IPX-535",
					PartNumber:       2,
					PartSuffix:       "-2",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-HD",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/IPX-535-HD-2.mp4"},
				},
			},
			expectedMulti: []bool{true, true},
			desc:          "Trailing files with same prefix (-HD) should validate as multipart",
		},
		{
			name: "three trailing files same prefix validates",
			results: []MatchResult{
				{
					ID:               "SGKI-071",
					PartNumber:       1,
					PartSuffix:       "-1",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-un-javgg.net",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/SGKI-071-un-javgg.net-1.mp4"},
				},
				{
					ID:               "SGKI-071",
					PartNumber:       2,
					PartSuffix:       "-2",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-un-javgg.net",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/SGKI-071-un-javgg.net-2.mp4"},
				},
				{
					ID:               "SGKI-071",
					PartNumber:       3,
					PartSuffix:       "-3",
					MultipartPattern: PatternTrailing,
					TrailingPrefix:   "-un-javgg.net",
					IsMultiPart:      false,
					File:             models.FileMatchInfo{Path: "/videos/SGKI-071-un-javgg.net-3.mp4"},
				},
			},
			expectedMulti: []bool{true, true, true},
			desc:          "Three trailing files with same prefix should all be multipart",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			validated := ValidateMultipartInDirectory(tc.results)

			if len(validated) != len(tc.expectedMulti) {
				t.Fatalf("Expected %d results, got %d", len(tc.expectedMulti), len(validated))
			}

			for i, expected := range tc.expectedMulti {
				if validated[i].IsMultiPart != expected {
					t.Errorf("Result %d: expected IsMultiPart=%v, got %v (%s)",
						i, expected, validated[i].IsMultiPart, tc.desc)
				}
			}
		})
	}
}

// TestValidateMultipartInDirectory_TwoQualityTagGroupsEndToEnd verifies that two
// distinct quality-tag groups (a/b-4k + a/b-1080p) for the same ID are NOT confirmed
// multipart through the real Match -> Validate pipeline, so neither renders the
// colliding -pt1/-pt2 names that concurrent apply could overwrite.
func TestValidateMultipartInDirectory_TwoQualityTagGroupsEndToEnd(t *testing.T) {
	cfg := &Config{RegexEnabled: false}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	files := []models.FileMatchInfo{
		{Name: "IPX-535a-4k.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535a-4k.mp4"},
		{Name: "IPX-535b-4k.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535b-4k.mp4"},
		{Name: "IPX-535a-1080p.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535a-1080p.mp4"},
		{Name: "IPX-535b-1080p.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535b-1080p.mp4"},
	}

	results := matcher.Match(files)
	if len(results) != 4 {
		t.Fatalf("Expected 4 results, got %d", len(results))
	}

	validated := ValidateMultipartInDirectory(results)
	for _, r := range validated {
		if r.IsMultiPart {
			t.Errorf("%s: two quality-tag groups must not both confirm multipart (would collide on -pt1/-pt2), got IsMultiPart=true", r.File.Name)
		}
	}
}

// TestValidateMultipartInDirectory_StrippedEZDoNotConfirmEachOther verifies that two
// E/Z-stripped catalog IDs (e.g. IPX-535E-4k + IPX-535Z-4k) do NOT confirm each other as
// multipart: E and Z are catalog suffixes, not part letters, so both restore their original IDs.
func TestValidateMultipartInDirectory_StrippedEZDoNotConfirmEachOther(t *testing.T) {
	cfg := &Config{RegexEnabled: false}
	m, err := NewMatcher(cfg)
	require.NoError(t, err)

	files := []models.FileMatchInfo{
		{Name: "IPX-535E-4k.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535E-4k.mp4"},
		{Name: "IPX-535Z-4k.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535Z-4k.mp4"},
	}
	results := m.Match(files)
	require.Len(t, results, 2)

	validated := ValidateMultipartInDirectory(results)
	for i, r := range validated {
		if r.IsMultiPart {
			t.Errorf("result %d: stripped E/Z catalog IDs must not confirm as multipart", i)
		}
		wantID := "IPX-535" + map[int]string{0: "E", 1: "Z"}[i]
		if r.ID != wantID {
			t.Errorf("result %d: expected ID %q, got %q", i, wantID, r.ID)
		}
	}
}

// This identical pure-string fixture also runs against the untouched main
// baseline. It does not invoke scanners, organizers, or filesystem operations.
func TestASCIIActivationPreservesUnfoldedBaseline(t *testing.T) {
	m, err := NewMatcher(&Config{})
	require.NoError(t, err)
	for _, tc := range []struct {
		name string
		want string
	}{
		{"ＲＣＴ-156-ＨＤ.mkv", ""},
		{"ＲＣＴ－１５６－ＨＤ.mkv", ""},
		{"ＩＰＸ－５３５．ｍｋｖ", ""},
		{"IPX-535．ｍｋｖ", "IPX-535"},
		{"RCT-156-ＨＤ.mkv", "RCT-156"},
		{"ABC-123-HD｛1080p｝.mkv", "ABC-123"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, m.MatchString(tc.name))
			got := m.MatchFile(models.FileMatchInfo{Name: tc.name, Extension: ".mkv"})
			if tc.want == "" {
				require.Nil(t, got)
			} else {
				require.NotNil(t, got)
				require.Equal(t, tc.want, got.ID)
			}
		})
	}
	for _, tc := range []struct {
		pattern  string
		name     string
		want     string
		stemWant string
	}{
		{`([Ａ-Ｚａ-ｚ]+-\d+)`, "ｒｃｔ-156.mkv", "ＲＣＴ-156", "ＲＣＴ-156"},
		{`(IPX-\d+)`, "ＩＰＸ-535.mkv", "", ""},
		{`^(ＲＣＴ-156)$`, "ＲＣＴ-156.mkv", "", "ＲＣＴ-156"},
	} {
		custom, err := NewMatcher(&Config{RegexEnabled: true, RegexPattern: tc.pattern})
		require.NoError(t, err)
		require.Equal(t, tc.want, custom.MatchString(tc.name))
		withoutExtension := custom.MatchFile(models.FileMatchInfo{Name: tc.name})
		if tc.want == "" {
			require.Nil(t, withoutExtension)
		} else {
			require.NotNil(t, withoutExtension)
			require.Equal(t, tc.want, withoutExtension.ID)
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
	t.Run("nil config returns nil", func(t *testing.T) {
		assert.Nil(t, ConfigFromAppConfig(nil))
	})

	t.Run("extracts regex settings", func(t *testing.T) {
		cfg := &config.Config{
			Matching: config.MatchingConfig{
				RegexEnabled: true,
				RegexPattern: "([A-Z]+-\\d+)",
			},
		}
		result := ConfigFromAppConfig(cfg)
		require.NotNil(t, result)
		assert.True(t, result.RegexEnabled)
		assert.Equal(t, "([A-Z]+-\\d+)", result.RegexPattern)
	})

	t.Run("defaults when not set", func(t *testing.T) {
		cfg := &config.Config{}
		result := ConfigFromAppConfig(cfg)
		require.NotNil(t, result)
		assert.False(t, result.RegexEnabled)
		assert.Equal(t, "", result.RegexPattern)
	})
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
		{"WEB-DL2160.mkv", ""}, {"DTS-HD192.mkv", ""},
		{"x265 ＲＣＴ-156-ＨＤ.mkv", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.id, m.MatchString(tc.name))
			got := m.MatchFile(models.FileMatchInfo{Name: tc.name, Extension: ".mkv"})
			if tc.id == "" {
				require.Nil(t, got)
			} else {
				require.NotNil(t, got)
				require.Equal(t, tc.id, got.ID)
			}
		})
	}
	for _, tc := range []struct{ pattern, name, id string }{
		{`^(x265) ABC-123-HD\.mkv$`, "x265 ABC-123-HD.mkv", "X265"},
		{`^(WEB2160) ABC-123-HD$`, "WEB2160 ABC-123-HD.mkv", "WEB2160"},
		{`(rct\d+)`, "x265 1rct00156hd ABC-123-HD.mkv", "RCT00156"},
	} {
		custom, err := NewMatcher(&Config{RegexEnabled: true, RegexPattern: tc.pattern})
		require.NoError(t, err)
		require.Equal(t, tc.id, custom.MatchString(tc.name))
		// Empty Extension preserves the raw argument for the first custom attempt.
		got := custom.MatchFile(models.FileMatchInfo{Name: tc.name})
		require.NotNil(t, got)
		require.Equal(t, tc.id, got.ID)
		require.Equal(t, "regex", got.MatchedBy)
	}
}

// Candidate generation is not authority to reinterpret an ambiguous filename
// as a literal raw CID. Keep existing display tiers and explicit CID evidence.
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
		t.Run(tc.input, func(t *testing.T) {
			got := m.MatchFile(models.FileMatchInfo{Name: tc.input + ".mkv", Extension: ".mkv"})
			require.NotNil(t, got)
			assert.Equal(t, tc.id, got.ID)
			assert.Equal(t, tc.id, m.MatchString(tc.input))
		})
	}
	// Unsupported compact widths do not gain raw identity from a wide helper.
	for _, input := range []string{"rct1000000hd", "rct0000123hd"} {
		assert.Empty(t, m.MatchString(input))
		assert.Nil(t, m.MatchFile(models.FileMatchInfo{Name: input + ".mkv", Extension: ".mkv"}))
	}
}
