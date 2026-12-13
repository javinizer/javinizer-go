// Package matcher tests demonstrate the canonical table-driven test pattern for javinizer-go.
//
// This file serves as the reference implementation with 76 test cases showing best practices.
// Matcher test utilities.
//
// Key patterns demonstrated:
//   - Multiple test functions, each testing a specific aspect
//   - Table-driven structure with name/input/want/wantErr fields
//   - Comprehensive edge case coverage (real-world filenames, unicode, etc.)
//   - Clear subtest naming for easy debugging
//   - Proper use of t.Run() for parallel execution support
package matcher

import (
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMatcher_BuiltinPathParity(t *testing.T) {
	m, err := NewMatcher(&Config{})
	require.NoError(t, err)

	for _, tc := range []struct {
		dir, name, id, matchedBy, marker string
	}{
		{"other", "hhd800.com@IPX-535-HD-pt2.mp4", "IPX-535H", "builtin", "HD"},
		{"other", "x265 1rct00156h-pt2.mp4", "1RCT00156H", "contentid", ""},
		{"other", "Ⱥ IPX-535-pt2.mp4", "IPX-535", "builtin", ""},
		{"IPX-535E-4k", "pt2.mp4", "IPX-535E", "builtin", ""},
		{"IPX-535-pt1", "pt2.mp4", "IPX-535", "builtin", ""},
	} {
		path := tc.dir + "/" + tc.name
		t.Run(path, func(t *testing.T) {
			file := models.FileMatchInfo{Name: tc.name, Path: path, Extension: ".mp4"}
			assert.Equal(t, tc.id, m.MatchString(path))
			assert.Equal(t, &MatchResult{
				File: file, ID: tc.id, MatchedBy: tc.matchedBy, RemasterMarker: tc.marker,
				PartNumber: 2, PartSuffix: "-pt2", MultipartPattern: PatternExplicit, IsMultiPart: true,
			}, m.MatchFile(file))
		})
	}
}

func TestMatcher_UnicodePrefixExpandsWhenLowercased(t *testing.T) {
	m, err := NewMatcher(&Config{})
	require.NoError(t, err)
	assert.Equal(t, "IPX-535", m.MatchString("Ⱥ IPX-535.mp4"))
}

func TestMatcher_CustomRegexInputDifference(t *testing.T) {
	m, err := NewMatcher(&Config{RegexEnabled: true, RegexPattern: `^(special)/IPX-535\.mp4$`})
	require.NoError(t, err)
	file := models.FileMatchInfo{Name: "IPX-535.mp4", Path: "special/IPX-535.mp4", Extension: ".mp4"}
	assert.Equal(t, "SPECIAL", m.MatchString(file.Path))
	assert.Equal(t, &MatchResult{File: file, ID: "IPX-535", MatchedBy: "builtin"}, m.MatchFile(file))
}

func TestMatcher_MatchFile(t *testing.T) {
	cfg := &Config{
		RegexEnabled: false,
		RegexPattern: "",
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	testCases := []struct {
		name          string
		filename      string
		expectedID    string
		expectedPart  int
		expectedMulti bool
		shouldMatch   bool
	}{
		// Standard formats
		{"Standard ID", "IPX-535.mp4", "IPX-535", 0, false, true},
		{"With hyphen", "ABC-123.mkv", "ABC-123", 0, false, true},
		{"With Z suffix", "IPX-535Z.mp4", "IPX-535Z", 0, false, true},
		{"With E suffix", "IPX-535E.mp4", "IPX-535E", 0, false, true},
		{"T28 format", "T28-123.mp4", "T28-123", 0, false, true},
		{"1PON date-based format", "020326_001-1PON.mp4", "020326_001-1PON", 0, false, true},
		{"10MU date-based format", "020326_01-10MU.mp4", "020326_01-10MU", 0, false, true},
		{"CARIB date-based format", "123025-001-CARIB.mp4", "123025-001-CARIB", 0, false, true},

		// Multi-part files
		{"Multi-part CD1", "IPX-535-pt1.mp4", "IPX-535", 1, true, true},
		{"Multi-part CD2", "IPX-535-pt2.mp4", "IPX-535", 2, true, true},
		{"Multi-part CD10", "IPX-535-pt10.mp4", "IPX-535", 10, true, true},

		// With extra text
		{"With title", "IPX-535 Beautiful Day.mp4", "IPX-535", 0, false, true},
		{"With brackets", "[ThZu.Cc]IPX-535.mp4", "IPX-535", 0, false, true},
		{"With metadata", "IPX-535 [1080p].mp4", "IPX-535", 0, false, true},

		// Case variations
		{"Lowercase", "ipx-535.mp4", "IPX-535", 0, false, true},
		{"Mixed case", "IpX-535.mp4", "IPX-535", 0, false, true},

		// Amateur IDs (no hyphen, 4-6 letter prefixes via conservative heuristic)
		{"Amateur oreco", "oreco183.mp4", "ORECO183", 0, false, true},
		{"Amateur luxu", "luxu456.mp4", "LUXU456", 0, false, true},
		{"Amateur siro", "siro789.mp4", "SIRO789", 0, false, true},
		{"Amateur with title", "oreco183 Beautiful Girl.mp4", "ORECO183", 0, false, true},
		{"Amateur maan", "maan321.mp4", "MAAN321", 0, false, true},
		// Note: 3-letter IDs (cap, ntk, ara) are now treated as standard by conservative heuristic
		{"Cap 3 letters matches", "cap123.mp4", "CAP123", 0, false, true}, // Matches but normalizes with padding
		{"Ntk 3 letters matches", "ntk456.mp4", "NTK456", 0, false, true}, // Matches but normalizes with padding
		{"Ara 3 letters matches", "ara789.mp4", "ARA789", 0, false, true}, // Matches but normalizes with padding

		// TokyoHot-style IDs (short prefix, no hyphen)
		{"TokyoHot N prefix no hyphen", "N1234.mp4", "N1234", 0, false, true},
		{"TokyoHot N prefix hyphen", "N-1234.mp4", "N-1234", 0, false, true},
		{"TokyoHot 2-letter no hyphen", "AB567.mp4", "AB567", 0, false, true},
		{"TokyoHot KEED hyphen", "KEED-528.mp4", "KEED-528", 0, false, true},

		// DMM h_<digits> prefix format
		{"DMM h_ prefix", "h_1472smkcx003.mp4", "H_1472SMKCX003", 0, false, true},
		{"DMM h_ prefix san", "h_796san167.mp4", "H_796SAN167", 0, false, true},
		{"DMM h_ prefix with title", "[Test] h_1472smkcx003 [720p].mkv", "H_1472SMKCX003", 0, false, true},
		{"DMM h_ prefix uppercase", "H_1472SMKCX003.mp4", "H_1472SMKCX003", 0, false, true},

		// Edge cases
		{"No match", "random_movie.mp4", "", 0, false, false},
		{"Only numbers", "12345.mp4", "", 0, false, false},
		{"Bare cd suffix no ID", "-cd1.mp4", "", 0, false, false},
		{"Underscore separated format", "ABC_123.mp4", "ABC-123", 0, false, true},
		// Note: Generic patterns may match, but will fail during DMM search (acceptable behavior)
		{"Generic scene001 matched", "scene001.mp4", "SCENE001", 0, false, true}, // Matcher is lenient, DMM search will filter
		{"video1080 matched", "video1080.mp4", "VIDEO1080", 0, false, true},      // Matcher is lenient, DMM search will filter
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			file := models.FileMatchInfo{
				Name:      tc.filename,
				Extension: ".mp4",
			}

			result := matcher.MatchFile(file)

			if tc.shouldMatch {
				if result == nil {
					t.Fatalf("Expected match for %s, got nil", tc.filename)
				}

				if result.ID != tc.expectedID {
					t.Errorf("Expected ID %s, got %s", tc.expectedID, result.ID)
				}

				if result.PartNumber != tc.expectedPart {
					t.Errorf("Expected part %d, got %d", tc.expectedPart, result.PartNumber)
				}

				if result.IsMultiPart != tc.expectedMulti {
					t.Errorf("Expected IsMultiPart %v, got %v", tc.expectedMulti, result.IsMultiPart)
				}

				if result.MatchedBy != "builtin" {
					t.Errorf("Expected MatchedBy 'builtin', got %s", result.MatchedBy)
				}
			} else {
				if result != nil {
					t.Errorf("Expected no match for %s, got ID %s", tc.filename, result.ID)
				}
			}
		})
	}
}

func TestMatcher_CustomRegex(t *testing.T) {
	// Custom regex that only matches 3-letter prefixes
	// Note: If custom regex doesn't match, it falls back to builtin pattern
	cfg := &Config{
		RegexEnabled: true,
		RegexPattern: `([A-Z]{3}-\d+)`,
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	testCases := []struct {
		filename       string
		expectedID     string
		expectedSource string // "regex" or "builtin"
	}{
		{"IPX-535.mp4", "IPX-535", "regex"},   // Matches custom regex
		{"ABC-123.mp4", "ABC-123", "regex"},   // Matches custom regex
		{"T28-123.mp4", "T28-123", "builtin"}, // Falls back to builtin (T28 not 3 letters)
		{"ABCD-123.mp4", "BCD-123", "regex"},  // Custom regex matches BCD-123 from ABCD-123
	}

	for _, tc := range testCases {
		t.Run(tc.filename, func(t *testing.T) {
			file := models.FileMatchInfo{
				Name:      tc.filename,
				Extension: ".mp4",
			}

			result := matcher.MatchFile(file)

			if result == nil {
				t.Fatalf("Expected match for %s, got nil", tc.filename)
			}

			if result.ID != tc.expectedID {
				t.Errorf("Expected ID %s, got %s", tc.expectedID, result.ID)
			}

			if result.MatchedBy != tc.expectedSource {
				t.Errorf("Expected MatchedBy '%s', got '%s'", tc.expectedSource, result.MatchedBy)
			}
		})
	}
}

func TestMatcher_Match(t *testing.T) {
	cfg := &Config{
		RegexEnabled: false,
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	files := []models.FileMatchInfo{
		{Name: "IPX-535.mp4", Extension: ".mp4"},
		{Name: "ABC-123.mkv", Extension: ".mkv"},
		{Name: "random_file.mp4", Extension: ".mp4"},
		{Name: "DEF-456-pt1.mp4", Extension: ".mp4"},
		{Name: "DEF-456-pt2.mp4", Extension: ".mp4"},
	}

	results := matcher.Match(files)

	// Should match 4 files (all except random_file.mp4)
	expectedCount := 4
	if len(results) != expectedCount {
		t.Errorf("Expected %d matches, got %d", expectedCount, len(results))
	}

	// Verify IDs
	expectedIDs := map[string]int{
		"IPX-535": 1,
		"ABC-123": 1,
		"DEF-456": 2, // Two parts
	}

	for id, expectedCount := range expectedIDs {
		count := 0
		for _, result := range results {
			if result.ID == id {
				count++
			}
		}

		if count != expectedCount {
			t.Errorf("Expected %d files with ID %s, got %d", expectedCount, id, count)
		}
	}
}

func TestMatcher_MatchString(t *testing.T) {
	cfg := &Config{
		RegexEnabled: false,
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	testCases := []struct {
		input    string
		expected string
	}{
		{"IPX-535", "IPX-535"},
		{"IPX-535 Beautiful Day", "IPX-535"},
		{"[ThZu.Cc]IPX-535", "IPX-535"},
		{"020326_001-1PON", "020326_001-1PON"},
		{"020326_01-10MU", "020326_01-10MU"},
		{"123025-001-CARIB", "123025-001-CARIB"},
		{"abc-123", "ABC-123"}, // Uppercase conversion
		{"no match here", ""},
		{"", ""},
	}

	for _, tc := range testCases {
		t.Run(tc.input, func(t *testing.T) {
			result := matcher.MatchString(tc.input)
			if result != tc.expected {
				t.Errorf("Expected %s, got %s", tc.expected, result)
			}
		})
	}
}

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

func TestMatcher_RealWorldFilenames(t *testing.T) {
	cfg := &Config{
		RegexEnabled: false,
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	testCases := []struct {
		filename   string
		expectedID string
	}{
		// Real-world examples
		{"[ThZu.Cc]ipx-535.mp4", "IPX-535"},
		{"IPX-535 Sakura Momo 1080p.mp4", "IPX-535"},
		{"[HD]ABC-123[720p].mkv", "ABC-123"},
		{"xyz-999-C.mp4", "XYZ-999"},
		{"PRED-123E Exclusive Beauty.mp4", "PRED-123E"},
		{"SSIS-001Z Special Edition.mp4", "SSIS-001Z"},
		{"T28-567 Student Edition.mp4", "T28-567"},

		// TokyoHot real-world filenames
		{"N-1234.mp4", "N-1234"},
		{"N1234.mp4", "N1234"},
		{"KEED-528.mp4", "KEED-528"},

		// With additional metadata
		{"IPX-535 [FHD][MP4]", "IPX-535"},
		{"ABC-123 (2020) [1080p]", "ABC-123"},

		// Multi-disc
		{"IPX-535-pt1 Disc1.mp4", "IPX-535"},
		{"IPX-535-pt2 Disc2.mp4", "IPX-535"},
	}

	for _, tc := range testCases {
		t.Run(tc.filename, func(t *testing.T) {
			file := models.FileMatchInfo{
				Name:      tc.filename,
				Extension: ".mp4",
			}

			result := matcher.MatchFile(file)

			if result == nil {
				t.Fatalf("Expected match for %s, got nil", tc.filename)
			}

			if result.ID != tc.expectedID {
				t.Errorf("Expected ID %s, got %s", tc.expectedID, result.ID)
			}
		})
	}
}

// TestMatcher_MatchString_EdgeCases tests additional edge cases for MatchString
func TestMatcher_MatchString_EdgeCases(t *testing.T) {
	testCases := []struct {
		name         string
		regexEnabled bool
		regexPattern string
		input        string
		expected     string
		shouldError  bool
	}{
		{
			name:         "Empty string",
			regexEnabled: false,
			input:        "",
			expected:     "",
		},
		{
			name:         "Only whitespace",
			regexEnabled: false,
			input:        "   ",
			expected:     "",
		},
		{
			name:         "No match pattern",
			regexEnabled: false,
			input:        "just some text",
			expected:     "",
		},
		{
			name:         "Multiple IDs - returns first",
			regexEnabled: false,
			input:        "IPX-535 and ABC-123",
			expected:     "IPX-535",
		},
		{
			name:         "ID at end",
			regexEnabled: false,
			input:        "The movie is IPX-535",
			expected:     "IPX-535",
		},
		{
			name:         "Custom regex enabled - matches",
			regexEnabled: true,
			regexPattern: `([A-Z]{3}-\d+)`,
			input:        "IPX-535",
			expected:     "IPX-535",
		},
		{
			name:         "Custom regex enabled - no match, fallback to builtin",
			regexEnabled: true,
			regexPattern: `([A-Z]{3}-\d+)`,
			input:        "T28-567", // T28 not 3 letters
			expected:     "T28-567",
		},
		{
			name:         "Custom regex with no capture group",
			regexEnabled: true,
			regexPattern: `[A-Z]{3}-\d+`, // No capture group
			input:        "IPX-535",
			expected:     "IPX-535", // Falls back to builtin
		},
		{
			name:         "Case insensitive matching",
			regexEnabled: false,
			input:        "ipx-535",
			expected:     "IPX-535",
		},
		{
			name:         "With special characters",
			regexEnabled: false,
			input:        "[ThZu.Cc]IPX-535(1080p)",
			expected:     "IPX-535",
		},
		{
			name:         "Very long string",
			regexEnabled: false,
			input:        strings.Repeat("text ", 1000) + "IPX-535" + strings.Repeat(" more", 1000),
			expected:     "IPX-535",
		},
		{
			name:         "Unicode characters around ID",
			regexEnabled: false,
			input:        "映画 IPX-535 美しい",
			expected:     "IPX-535",
		},
		{
			name:         "Numbers only",
			regexEnabled: false,
			input:        "123456",
			expected:     "",
		},
		{
			name:         "Letters only",
			regexEnabled: false,
			input:        "ABCDEF",
			expected:     "",
		},
		{
			name:         "Almost valid - missing number",
			regexEnabled: false,
			input:        "IPX-",
			expected:     "",
		},
		{
			name:         "Almost valid - missing studio",
			regexEnabled: false,
			input:        "-535",
			expected:     "",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{
				RegexEnabled: tc.regexEnabled,
				RegexPattern: tc.regexPattern,
			}

			matcher, err := NewMatcher(cfg)
			if tc.shouldError {
				if err == nil {
					t.Error("Expected error creating matcher, got nil")
				}
				return
			}

			if err != nil {
				t.Fatalf("Failed to create matcher: %v", err)
			}

			result := matcher.MatchString(tc.input)
			if result != tc.expected {
				t.Errorf("Expected %q, got %q for input %q", tc.expected, result, tc.input)
			}
		})
	}
}

// TestMatcher_EmptyResults tests handling of empty file lists
func TestMatcher_EmptyResults(t *testing.T) {
	cfg := &Config{
		RegexEnabled: false,
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	// Empty file list
	results := matcher.Match([]models.FileMatchInfo{})
	if len(results) != 0 {
		t.Errorf("Expected 0 results for empty file list, got %d", len(results))
	}

	// Nil file list
	results = matcher.Match(nil)
	if len(results) != 0 {
		t.Errorf("Expected 0 results for nil file list, got %d", len(results))
	}
}

// TestgroupByID_EdgeCases tests edge cases for groupByID
// TestfilterMultiPart_EdgeCases tests edge cases for filterMultiPart
// TestfilterSinglePart_EdgeCases tests edge cases for filterSinglePart
// TestMatcher_VariousExtensions tests matching with different file extensions
func TestMatcher_VariousExtensions(t *testing.T) {
	cfg := &Config{
		RegexEnabled: false,
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	extensions := []string{".mp4", ".mkv", ".avi", ".mov", ".wmv", ".flv", ".m4v"}

	for _, ext := range extensions {
		t.Run(ext, func(t *testing.T) {
			file := models.FileMatchInfo{
				Name:      "IPX-535" + ext,
				Extension: ext,
			}

			result := matcher.MatchFile(file)
			if result == nil {
				t.Fatalf("Expected match for extension %s, got nil", ext)
			}

			if result.ID != "IPX-535" {
				t.Errorf("Expected ID IPX-535, got %s", result.ID)
			}
		})
	}
}

// TestMatcher_PathSeparators tests that path separators don't break matching
func TestMatcher_PathSeparators(t *testing.T) {
	cfg := &Config{
		RegexEnabled: false,
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	testCases := []struct {
		name       string
		filename   string
		expectedID string
	}{
		{"With path", "/path/to/IPX-535.mp4", "IPX-535"},
		{"Windows path", "C:\\Videos\\IPX-535.mp4", "IPX-535"},
		{"Relative path", "./videos/IPX-535.mp4", "IPX-535"},
		{"Deep path", "/a/b/c/d/e/IPX-535.mp4", "IPX-535"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			file := models.FileMatchInfo{
				Name:      tc.filename,
				Extension: ".mp4",
			}

			result := matcher.MatchFile(file)
			if result == nil {
				t.Fatalf("Expected match for %s, got nil", tc.filename)
			}

			if result.ID != tc.expectedID {
				t.Errorf("Expected ID %s, got %s", tc.expectedID, result.ID)
			}
		})
	}
}

// TestMatcher_LongStudioCodes tests studio codes of varying lengths
func TestMatcher_LongStudioCodes(t *testing.T) {
	cfg := &Config{
		RegexEnabled: false,
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	testCases := []struct {
		filename   string
		expectedID string
	}{
		// 2 letters
		{"AB-123.mp4", "AB-123"},
		// 3 letters
		{"IPX-535.mp4", "IPX-535"},
		// 4 letters
		{"SSIS-001.mp4", "SSIS-001"},
		// 5 letters
		{"STARS-123.mp4", "STARS-123"},
		// Special case: T28
		{"T28-567.mp4", "T28-567"},
	}

	for _, tc := range testCases {
		t.Run(tc.filename, func(t *testing.T) {
			file := models.FileMatchInfo{
				Name:      tc.filename,
				Extension: ".mp4",
			}

			result := matcher.MatchFile(file)
			if result == nil {
				t.Fatalf("Expected match for %s, got nil", tc.filename)
			}

			if result.ID != tc.expectedID {
				t.Errorf("Expected ID %s, got %s", tc.expectedID, result.ID)
			}
		})
	}
}

// TestMatcher_PartSuffixVariations tests various multi-part suffix formats
func TestMatcher_MatchFile_CustomRegexEmptyCapture(t *testing.T) {
	cfg := &Config{RegexEnabled: true, RegexPattern: "([A-Z]*)"}
	m, err := NewMatcher(cfg)
	require.NoError(t, err)

	file := models.FileMatchInfo{Name: "123.mp4", Extension: ".mp4"}
	result := m.MatchFile(file)
	assert.Nil(t, result, "custom regex with empty capture group must yield no match (falls back to builtin, which also misses '123')")
}

func TestMatcher_MatchFile_CustomRegexNonParticipatingCapture(t *testing.T) {
	cfg := &Config{RegexEnabled: true, RegexPattern: `(?:foo|(ABC-\d+))`}
	m, err := NewMatcher(cfg)
	require.NoError(t, err)

	result := m.MatchFile(models.FileMatchInfo{Name: "foo.mp4", Extension: ".mp4"})
	assert.Nil(t, result)
}

func TestMatcher_EZ_CatalogSuffix_MatchStringConsistent(t *testing.T) {
	// MatchString must apply the same E/Z stripping as MatchFile for built-in matches
	// so downstream re-match (e.g. scrape_phase buildScrapeCmd) stays consistent.
	cfg := &Config{RegexEnabled: false}
	m, err := NewMatcher(cfg)
	require.NoError(t, err)

	tests := []struct {
		name string
		in   string
		want string
	}{
		{"part e + 4k tag", "SVFLA-001e-4k.mp4", "SVFLA-001"},
		{"part d + 4k tag", "SVFLA-001d-4k.mp4", "SVFLA-001"},
		{"catalog suffix E (no tag)", "IPX-535E.mp4", "IPX-535E"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := m.MatchString(tt.in)
			assert.Equal(t, tt.want, got, "MatchString must match MatchFile's E/Z stripping")
		})
	}
}

func TestMatcher_EZ_CatalogSuffix_CustomRegexNotStripped(t *testing.T) {
	// A custom regex that explicitly captures an E-suffixed catalog ID must not have
	// the E/Z stripping heuristic override it (only built-in matches strip).
	cfg := &Config{RegexEnabled: true, RegexPattern: "([A-Z]+-\\d+E)"}
	m, err := NewMatcher(cfg)
	require.NoError(t, err)

	result := m.MatchFile(models.FileMatchInfo{Name: "IPX-535E-4k.mp4", Extension: ".mp4"})
	require.NotNil(t, result)
	assert.Equal(t, "IPX-535E", result.ID, "custom-regex E-suffixed capture must be preserved")
	assert.Equal(t, "regex", result.MatchedBy)
}

func TestMatcher_EZ_CatalogSuffix_StrippedForLetterQuality(t *testing.T) {
	cfg := &Config{RegexEnabled: false}
	m, err := NewMatcher(cfg)
	require.NoError(t, err)

	tests := []struct {
		name     string
		filename string
		wantID   string
	}{
		{"part e + 4k tag", "SVFLA-001e-4k.mp4", "SVFLA-001"},
		{"part d + 4k tag", "SVFLA-001d-4k.mp4", "SVFLA-001"},
		{"part z + 1080p tag", "ABC-123z-1080p.mp4", "ABC-123"},
		{"catalog suffix Z (no tag)", "IPX-535Z.mp4", "IPX-535Z"},
		{"catalog suffix E (no tag)", "IPX-535E.mp4", "IPX-535E"},
		{"catalog suffix E + 4k tag (lone)", "IPX-535E-4k.mp4", "IPX-535"},
		{"catalog suffix Z + 1080p tag (lone)", "ABC-123Z-1080p.mp4", "ABC-123"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := m.MatchFile(models.FileMatchInfo{Name: tt.filename, Extension: ".mp4"})
			require.NotNil(t, result)
			assert.Equal(t, tt.wantID, result.ID)
		})
	}
}

func TestMatcher_PartSuffixVariations(t *testing.T) {
	cfg := &Config{
		RegexEnabled: false,
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	testCases := []struct {
		name            string
		filename        string
		expectedID      string
		expectedPart    int
		isMultiPart     bool
		expectedPattern string
	}{
		// Letter suffixes - ambiguous, require directory validation
		// IsMultiPart starts as false, becomes true after ValidateMultipartInDirectory
		{"Letter A", "IPX-535-A.mp4", "IPX-535", 1, false, PatternLetter},
		{"Letter B", "IPX-535-B.mp4", "IPX-535", 2, false, PatternLetter},
		{"Letter C", "IPX-535-C.mp4", "IPX-535", 3, false, PatternLetter},
		{"Lowercase letter", "IPX-535-a.mp4", "IPX-535", 1, false, PatternLetter},

		// Letter + trailing content (quality/resolution tag) - ambiguous, require directory validation
		{"Letter a + 4k tag (no sep)", "IPX-535a-4k.mp4", "IPX-535", 1, false, PatternLetter},
		{"Letter b + 1080p tag (dash sep)", "IPX-535-b-1080p.mp4", "IPX-535", 2, false, PatternLetter},

		// Numeric suffixes - explicit, always multipart
		{"pt1", "IPX-535-pt1.mp4", "IPX-535", 1, true, PatternExplicit},
		{"pt2", "IPX-535-pt2.mp4", "IPX-535", 2, true, PatternExplicit},
		{"part1", "IPX-535-part1.mp4", "IPX-535", 1, true, PatternExplicit},
		{"part2", "IPX-535-part2.mp4", "IPX-535", 2, true, PatternExplicit},
		{"Double digit", "IPX-535-pt10.mp4", "IPX-535", 10, true, PatternExplicit},

		// No suffix - single part
		{"No suffix", "IPX-535.mp4", "IPX-535", 0, false, PatternNone},

		// Dot-separated explicit patterns
		{"Dot pt1", "IPX-535.pt1.mp4", "IPX-535", 1, true, PatternExplicit},
		{"Dot part1", "IPX-535.part1.mp4", "IPX-535", 1, true, PatternExplicit},
		{"Dot plain number", "IPX-535.1.mp4", "IPX-535", 1, true, PatternExplicit},

		// Dot-separated letter suffixes - ambiguous, require directory validation
		{"Dot letter A", "IPX-535.A.mp4", "IPX-535", 1, false, PatternLetter},

		// Trailing-number patterns - ambiguous, require directory validation
		{"Remaster HD-1", "IPX-535-HD-1.mp4", "IPX-535H", 1, true, PatternExplicit},
		{"Trailing site tag", "SGKI-071-un-javgg.net-1.mp4", "SGKI-071", 1, false, PatternTrailing},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			file := models.FileMatchInfo{
				Name:      tc.filename,
				Extension: ".mp4",
			}

			result := matcher.MatchFile(file)
			if result == nil {
				t.Fatalf("Expected match for %s, got nil", tc.filename)
			}

			if result.ID != tc.expectedID {
				t.Errorf("Expected ID %s, got %s", tc.expectedID, result.ID)
			}

			if result.PartNumber != tc.expectedPart {
				t.Errorf("Expected part number %d, got %d", tc.expectedPart, result.PartNumber)
			}

			if result.IsMultiPart != tc.isMultiPart {
				t.Errorf("Expected IsMultiPart %v, got %v", tc.isMultiPart, result.IsMultiPart)
			}

			if result.MultipartPattern != tc.expectedPattern {
				t.Errorf("Expected MultipartPattern %s, got %s", tc.expectedPattern, result.MultipartPattern)
			}
		})
	}
}

// TestMatcher_FC2Formats tests FC2-PPV format matching
func TestMatcher_FC2Formats(t *testing.T) {
	cfg := &Config{
		RegexEnabled: false,
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	testCases := []struct {
		name        string
		filename    string
		shouldMatch bool
		expectedID  string
	}{
		// FC2 format - FC2 has a number so doesn't match [A-Za-z]+ pattern
		// But PPV-123456 does match (all letters)
		{"FC2-PPV standard", "FC2-PPV-123456.mp4", true, "FC2-PPV-123456"},
		{"FC2 without PPV matches", "FC2-123456.mp4", true, "FC2-PPV-123456"},
		{"FC2 no hyphen matches", "FC2PPV123456.mp4", true, "FC2-PPV-123456"},
		{"FC2 with standard ID", "FC2-IPX-535.mp4", true, "IPX-535"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			file := models.FileMatchInfo{
				Name:      tc.filename,
				Extension: ".mp4",
			}

			result := matcher.MatchFile(file)

			if tc.shouldMatch {
				if result == nil {
					t.Fatalf("Expected match for %s, got nil", tc.filename)
				}
				if result.ID != tc.expectedID {
					t.Errorf("Expected ID %s, got %s", tc.expectedID, result.ID)
				}
			} else {
				if result != nil {
					t.Errorf("Expected no match for %s, got ID %s", tc.filename, result.ID)
				}
			}
		})
	}
}

// TestMatcher_ComplexFilenames tests filenames with complex metadata
func TestMatcher_ComplexFilenames(t *testing.T) {
	cfg := &Config{
		RegexEnabled: false,
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	testCases := []struct {
		name       string
		filename   string
		expectedID string
	}{
		// Multiple brackets and metadata
		{"Resolution and codec", "IPX-535 [1080p] [H264] [AAC].mp4", "IPX-535"},
		{"Studio and resolution", "[Studio Name] IPX-535 [1080p].mp4", "IPX-535"},
		{"Year and metadata", "IPX-535 - Title Name (2024) [1080p].mp4", "IPX-535"},
		{"Multiple tags", "[Tag1][Tag2]IPX-535[Tag3][Tag4].mp4", "IPX-535"},

		// Special characters (periods don't work as separators - need hyphens)
		{"With underscores around ID", "IPX-535_Title_Name.mp4", "IPX-535"},
		{"Mixed separators", "IPX-535_Title.Name [1080p].mp4", "IPX-535"},
		{"Parentheses", "(IPX-535) Title Name.mp4", "IPX-535"},

		// Unicode and international characters
		{"Japanese title", "IPX-535 日本語タイトル.mp4", "IPX-535"},
		{"Chinese title", "IPX-535 中文标题.mp4", "IPX-535"},
		{"Korean title", "IPX-535 한국어 제목.mp4", "IPX-535"},
		{"Mixed unicode", "IPX-535 タイトル Title 标题.mp4", "IPX-535"},

		// Very long filenames
		{"Long title", "IPX-535 " + strings.Repeat("Very Long Title ", 20) + ".mp4", "IPX-535"},
		{"Long metadata prefix", strings.Repeat("[Tag]", 50) + "IPX-535.mp4", "IPX-535"},
		{"Long metadata suffix", "IPX-535" + strings.Repeat(" [Tag]", 50) + ".mp4", "IPX-535"},

		// Scene numbers and versions
		{"Scene number", "IPX-535-Scene-1.mp4", "IPX-535"},
		{"Version number", "IPX-535-v2.mp4", "IPX-535"},
		{"Uncensored tag", "IPX-535-uncensored.mp4", "IPX-535"},
		{"Leak tag", "IPX-535-leak.mp4", "IPX-535"},

		// Multiple potential IDs (should match first)
		{"Two IDs", "IPX-535 and ABC-123.mp4", "IPX-535"},
		{"ID in title", "IPX-535 Title with ABC-123 mentioned.mp4", "IPX-535"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			file := models.FileMatchInfo{
				Name:      tc.filename,
				Extension: ".mp4",
			}

			result := matcher.MatchFile(file)
			if result == nil {
				t.Fatalf("Expected match for %s, got nil", tc.filename)
			}

			if result.ID != tc.expectedID {
				t.Errorf("Expected ID %s, got %s", tc.expectedID, result.ID)
			}
		})
	}
}

// TestMatcher_EdgeCaseIDs tests edge cases in ID patterns
func TestMatcher_EdgeCaseIDs(t *testing.T) {
	cfg := &Config{
		RegexEnabled: false,
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	testCases := []struct {
		name        string
		filename    string
		shouldMatch bool
		expectedID  string
	}{
		// Valid variations
		{"Short studio code", "AB-123.mp4", true, "AB-123"},
		{"Long studio code", "STARS-123.mp4", true, "STARS-123"},
		{"With Z suffix", "IPX-535Z.mp4", true, "IPX-535Z"},
		{"With E suffix", "IPX-535E.mp4", true, "IPX-535E"},

		// The builtin pattern is quite lenient and accepts these
		{"Studio single letter accepted", "A-123.mp4", true, "A-123"},
		{"Number single digit accepted", "IPX-1.mp4", true, "IPX-1"},
		{"Number two digits accepted", "IPX-12.mp4", true, "IPX-12"},
		{"Short number but valid", "TEST-99.mp4", true, "TEST-99"},

		// These truly don't match
		{"Only letters", "ABCDEF.mp4", false, ""},
		{"Only numbers", "123456.mp4", false, ""},
		{"Missing number", "IPX-.mp4", false, ""},
		{"Missing studio", "-535.mp4", false, ""},

		// Ambiguous cases
		{"Looks like year", "2024-01.mp4", false, ""}, // Studio is numbers
		{"Version number", "v1-234.mp4", false, ""},   // v1 is not valid (lowercase letter + number)

		// Lenient pattern now matches these (will fail during DMM search, which is acceptable)
		{"IPX535 no hyphen now matches", "IPX535.mp4", true, "IPX535"}, // Generic pattern catches it
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			file := models.FileMatchInfo{
				Name:      tc.filename,
				Extension: ".mp4",
			}

			result := matcher.MatchFile(file)

			if tc.shouldMatch {
				if result == nil {
					t.Fatalf("Expected match for %s, got nil", tc.filename)
				}
				if result.ID != tc.expectedID {
					t.Errorf("Expected ID %s, got %s", tc.expectedID, result.ID)
				}
			} else {
				if result != nil {
					t.Errorf("Expected no match for %s, got ID %s", tc.filename, result.ID)
				}
			}
		})
	}
}

// TestMatcher_CustomRegexPriority tests that custom regex takes priority over builtin
func TestMatcher_CustomRegexPriority(t *testing.T) {
	testCases := []struct {
		name           string
		regexPattern   string
		filename       string
		expectedID     string
		expectedSource string
		shouldError    bool
	}{
		{
			name:           "Custom matches, use custom",
			regexPattern:   `(?i)([A-Z]{3}-\d{3})`,
			filename:       "IPX-535.mp4",
			expectedID:     "IPX-535",
			expectedSource: "regex",
		},
		{
			name:           "Custom doesn't match, fallback to builtin",
			regexPattern:   `(?i)([A-Z]{3}-\d{3})`,
			filename:       "AB-123.mp4", // Only 2 letters
			expectedID:     "AB-123",
			expectedSource: "builtin",
		},
		{
			name:           "Custom match without capture group falls back to builtin",
			regexPattern:   `(?i)[A-Z]{3}-\d{3}`,
			filename:       "IPX-535.mp4",
			expectedID:     "IPX-535",
			expectedSource: "builtin",
		},
		{
			name:         "Invalid regex pattern",
			regexPattern: `[invalid(`,
			shouldError:  true,
		},
		{
			name:           "Custom pattern matches different format",
			regexPattern:   `(?i)(FC2-PPV-\d+)`,
			filename:       "FC2-PPV-123456.mp4",
			expectedID:     "FC2-PPV-123456",
			expectedSource: "regex",
		},
		{
			name:           "Empty custom pattern uses builtin",
			regexPattern:   "",
			filename:       "IPX-535.mp4",
			expectedID:     "IPX-535",
			expectedSource: "builtin",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{
				RegexEnabled: true,
				RegexPattern: tc.regexPattern,
			}

			matcher, err := NewMatcher(cfg)

			if tc.shouldError {
				if err == nil {
					t.Error("Expected error creating matcher, got nil")
				}
				return
			}

			if err != nil {
				t.Fatalf("Failed to create matcher: %v", err)
			}

			file := models.FileMatchInfo{
				Name:      tc.filename,
				Extension: ".mp4",
			}

			result := matcher.MatchFile(file)
			if result == nil {
				t.Fatalf("Expected match for %s, got nil", tc.filename)
			}

			if result.ID != tc.expectedID {
				t.Errorf("Expected ID %s, got %s", tc.expectedID, result.ID)
			}

			if result.MatchedBy != tc.expectedSource {
				t.Errorf("Expected MatchedBy %s, got %s", tc.expectedSource, result.MatchedBy)
			}
		})
	}
}

// TestMatcher_NilAndEmptyInputs tests handling of nil and empty inputs
func TestMatcher_NilAndEmptyInputs(t *testing.T) {
	cfg := &Config{
		RegexEnabled: false,
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	t.Run("Empty filename", func(t *testing.T) {
		file := models.FileMatchInfo{
			Name:      "",
			Extension: "",
		}
		result := matcher.MatchFile(file)
		if result != nil {
			t.Errorf("Expected no match for empty filename, got ID %s", result.ID)
		}
	})

	t.Run("Filename with only extension", func(t *testing.T) {
		file := models.FileMatchInfo{
			Name:      ".mp4",
			Extension: ".mp4",
		}
		result := matcher.MatchFile(file)
		if result != nil {
			t.Errorf("Expected no match for extension-only filename, got ID %s", result.ID)
		}
	})

	t.Run("Match with empty slice", func(t *testing.T) {
		results := matcher.Match([]models.FileMatchInfo{})
		if len(results) != 0 {
			t.Errorf("Expected 0 results for empty slice, got %d", len(results))
		}
	})

	t.Run("Match with nil slice", func(t *testing.T) {
		results := matcher.Match(nil)
		if len(results) != 0 {
			t.Errorf("Expected 0 results for nil slice, got %d", len(results))
		}
	})

	t.Run("MatchString with empty string", func(t *testing.T) {
		result := matcher.MatchString("")
		if result != "" {
			t.Errorf("Expected empty result for empty string, got %s", result)
		}
	})

	t.Run("MatchString with whitespace only", func(t *testing.T) {
		result := matcher.MatchString("   \t\n   ")
		if result != "" {
			t.Errorf("Expected empty result for whitespace-only string, got %s", result)
		}
	})
}

// TestMatcher_CaseNormalization tests that IDs are normalized to uppercase
func TestMatcher_CaseNormalization(t *testing.T) {
	cfg := &Config{
		RegexEnabled: false,
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	testCases := []struct {
		input    string
		expected string
	}{
		{"ipx-535.mp4", "IPX-535"},
		{"IPX-535.mp4", "IPX-535"},
		{"IpX-535.mp4", "IPX-535"},
		{"iPx-535.mp4", "IPX-535"},
		{"ipX-535.mp4", "IPX-535"},
		{"abc-123.mp4", "ABC-123"},
		{"AbC-123.mp4", "ABC-123"},
		{"SSIS-001z.mp4", "SSIS-001Z"}, // Suffix also uppercase
		{"t28-567.mp4", "T28-567"},
	}

	for _, tc := range testCases {
		t.Run(tc.input, func(t *testing.T) {
			file := models.FileMatchInfo{
				Name:      tc.input,
				Extension: ".mp4",
			}

			result := matcher.MatchFile(file)
			if result == nil {
				t.Fatalf("Expected match for %s, got nil", tc.input)
			}

			if result.ID != tc.expected {
				t.Errorf("Expected ID %s, got %s", tc.expected, result.ID)
			}
		})
	}
}

// TestMatcher_SpecialStudioCodes tests special studio code patterns
func TestMatcher_SpecialStudioCodes(t *testing.T) {
	cfg := &Config{
		RegexEnabled: false,
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	testCases := []struct {
		name       string
		filename   string
		expectedID string
	}{
		// T28 format (special case with number in studio code)
		{"T28 standard", "T28-567.mp4", "T28-567"},
		{"T28 lowercase", "t28-567.mp4", "T28-567"},
		{"T28 with title", "T28-567 Title.mp4", "T28-567"},

		// Standard studio codes of various lengths
		{"2 letter studio", "AB-1234.mp4", "AB-1234"},
		{"3 letter studio", "IPX-535.mp4", "IPX-535"},
		{"4 letter studio", "SSIS-123.mp4", "SSIS-123"},
		{"5 letter studio", "STARS-123.mp4", "STARS-123"},

		// With suffix variations
		{"PRED with E", "PRED-123E.mp4", "PRED-123E"},
		{"SSIS with Z", "SSIS-001Z.mp4", "SSIS-001Z"},
		{"STARS with E", "STARS-123E.mp4", "STARS-123E"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			file := models.FileMatchInfo{
				Name:      tc.filename,
				Extension: ".mp4",
			}

			result := matcher.MatchFile(file)
			if result == nil {
				t.Fatalf("Expected match for %s, got nil", tc.filename)
			}

			if result.ID != tc.expectedID {
				t.Errorf("Expected ID %s, got %s", tc.expectedID, result.ID)
			}
		})
	}
}

// TestMatcher_PartSuffixEdgeCases tests edge cases in part suffix detection
func TestMatcher_PartSuffixEdgeCases(t *testing.T) {
	cfg := &Config{
		RegexEnabled: false,
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	testCases := []struct {
		name            string
		filename        string
		expectedID      string
		expectedPart    int
		expectedSuffix  string
		expectedMulti   bool
		expectedPattern string
	}{
		// Uppercase PT/PART - explicit patterns, always multipart
		{"Uppercase PT", "IPX-535-PT1.mp4", "IPX-535", 1, "-pt1", true, PatternExplicit},
		{"Uppercase PART", "IPX-535-PART1.mp4", "IPX-535", 1, "-part1", true, PatternExplicit},

		// Mixed case - explicit patterns
		{"Mixed case pt", "IPX-535-Pt1.mp4", "IPX-535", 1, "-pt1", true, PatternExplicit},
		{"Mixed case part", "IPX-535-Part1.mp4", "IPX-535", 1, "-part1", true, PatternExplicit},

		// Letter suffixes - ambiguous, require directory validation
		// Note: IsMultiPart is false until ValidateMultipartInDirectory is called
		{"Letter D", "IPX-535-D.mp4", "IPX-535", 4, "-D", false, PatternLetter},
		{"Letter Z", "IPX-535-Z.mp4", "IPX-535", 26, "-Z", false, PatternLetter},
		{"Lowercase z", "IPX-535-z.mp4", "IPX-535", 26, "-Z", false, PatternLetter},

		// Part 0 doesn't exist (returns 0 for invalid)
		{"Part 0 not valid", "IPX-535-pt0.mp4", "IPX-535", 0, "", false, PatternNone},

		// Double digit parts - explicit patterns
		{"Part 11", "IPX-535-pt11.mp4", "IPX-535", 11, "-pt11", true, PatternExplicit},
		{"Part 99", "IPX-535-pt99.mp4", "IPX-535", 99, "-pt99", true, PatternExplicit},

		// Parts with extra text (the regex is flexible and still detects these)
		{"Part with text after", "IPX-535-part1-extra.mp4", "IPX-535", 1, "-part1", true, PatternExplicit},
		{"Letter with text after", "IPX-535-A-extra.mp4", "IPX-535", 0, "", false, PatternNone}, // -extra is not a resolution tag, so not a letter+trailing part

		// ID ending in letter ABC-123A (letter pattern - needs validation)
		{"ID ending in letter ABC-123A (letter pattern - needs validation)", "ABC-123A.mp4", "ABC-123", 1, "-A", false, PatternLetter},
		{"ID with E suffix IPX-535E (correct: E is part of ID)", "IPX-535E.mp4", "IPX-535E", 0, "", false, PatternNone},

		// ── Trailing-number pattern edge cases ────────────────────────────
		{"Trailing with noise", "IPX-535-WEB-1.mp4", "IPX-535", 1, "-1", false, PatternTrailing},
		{"Trailing with site tag", "SGKI-071-un-javgg.net-1.mp4", "SGKI-071", 1, "-1", false, PatternTrailing},
		{"Trailing with dot separator", "IPX-535.javdb.1.mp4", "IPX-535", 1, "-1", false, PatternTrailing},
		{"Trailing single digit", "IPX-535-uncen-1.mp4", "IPX-535", 1, "-1", false, PatternTrailing},
		{"Trailing double digit", "IPX-535-WEB-12.mp4", "IPX-535", 12, "-12", false, PatternTrailing},

		// ── Dot separator edge cases ──────────────────────────────────────
		{"Dot pt1", "IPX-535.pt1.mp4", "IPX-535", 1, "-pt1", true, PatternExplicit},
		{"Dot part2", "IPX-535.part2.mp4", "IPX-535", 2, "-part2", true, PatternExplicit},
		{"Dot plain number", "IPX-535.1.mp4", "IPX-535", 1, "-1", true, PatternExplicit},
		{"Dot letter", "IPX-535.A.mp4", "IPX-535", 1, "-A", false, PatternLetter},

		// Disc patterns: cd/disc/disk + digits - explicit, multipart immediately
		{"Disc cd1", "IPX-535-cd1.mp4", "IPX-535", 1, "-cd1", true, PatternExplicit},
		{"Disc CD2 uppercase", "IPX-535-CD2.mp4", "IPX-535", 2, "-cd2", true, PatternExplicit},
		{"Disc underscore cd2", "IPX-535_cd2.mp4", "IPX-535", 2, "-cd2", true, PatternExplicit},
		{"Disc dot disc2", "IPX-535.disc2.mp4", "IPX-535", 2, "-disc2", true, PatternExplicit},
		{"Disc disk3", "IPX-535-disk3.mp4", "IPX-535", 3, "-disk3", true, PatternExplicit},
		{"Disc cd1 quality tag", "IPX-535-cd1-4k.mp4", "IPX-535", 1, "-cd1", true, PatternExplicit},

		// ── False negatives: should NOT be detected as multipart ──────────
		{"Resolution 1080p", "IPX-535-1080p.mp4", "IPX-535", 0, "", false, PatternNone},
		{"Resolution 720p", "IPX-535-720p.mp4", "IPX-535", 0, "", false, PatternNone},
		{"Dot resolution 1080p", "IPX-535.1080p.mp4", "IPX-535", 0, "", false, PatternNone},
		{"Version v2", "IPX-535-v2.mp4", "IPX-535", 0, "", false, PatternNone},
		{"cd no digits", "IPX-535-cd.mp4", "IPX-535", 0, "", false, PatternNone},
		{"cdx not a disc", "IPX-535-cdx.mp4", "IPX-535", 0, "", false, PatternNone},
		{"disc no digits", "IPX-535-disc.mp4", "IPX-535", 0, "", false, PatternNone},
		{"cdk1 not a disc", "IPX-535-cdk1.mp4", "IPX-535", 0, "", false, PatternNone},
		{"discz not a disc", "IPX-535-discz.mp4", "IPX-535", 0, "", false, PatternNone},
		{"cd1x digit embedded in longer token", "IPX-535-cd1x.mp4", "IPX-535", 0, "", false, PatternNone},
		{"cd100 exceeds 2-digit limit", "IPX-535-cd100.mp4", "IPX-535", 0, "", false, PatternNone},
		{"cd0 not valid", "IPX-535-cd0.mp4", "IPX-535", 0, "", false, PatternNone},
		{"Year 2020 (4 digits)", "IPX-535-2020.mp4", "IPX-535", 0, "", false, PatternNone},
		{"Dot year 2024 (4 digits)", "IPX-535.2024.mp4", "IPX-535", 0, "", false, PatternNone},
		{"pt0 not valid", "IPX-535-pt0.mp4", "IPX-535", 0, "", false, PatternNone},
		{"pt100 exceeds 2-digit limit", "IPX-535-pt100.mp4", "IPX-535", 0, "", false, PatternNone},
		{"Multi-letter not a part", "IPX-535-AB.mp4", "IPX-535", 0, "", false, PatternNone},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			file := models.FileMatchInfo{
				Name:      tc.filename,
				Extension: ".mp4",
			}

			result := matcher.MatchFile(file)
			if result == nil {
				t.Fatalf("Expected match for %s, got nil", tc.filename)
			}

			if result.ID != tc.expectedID {
				t.Errorf("Expected ID %s, got %s", tc.expectedID, result.ID)
			}

			if result.PartNumber != tc.expectedPart {
				t.Errorf("Expected part number %d, got %d", tc.expectedPart, result.PartNumber)
			}

			if result.PartSuffix != tc.expectedSuffix {
				t.Errorf("Expected part suffix %q, got %q", tc.expectedSuffix, result.PartSuffix)
			}

			if result.IsMultiPart != tc.expectedMulti {
				t.Errorf("Expected IsMultiPart %v, got %v", tc.expectedMulti, result.IsMultiPart)
			}

			if result.MultipartPattern != tc.expectedPattern {
				t.Errorf("Expected MultipartPattern %s, got %s", tc.expectedPattern, result.MultipartPattern)
			}
		})
	}
}

// TestMatcher_RegressionCases tests specific regression cases from real-world usage
func TestMatcher_RegressionCases(t *testing.T) {
	cfg := &Config{
		RegexEnabled: false,
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	testCases := []struct {
		name       string
		filename   string
		expectedID string
	}{
		// Real filenames from issue reports (if any)
		{"Complex real filename 1", "[ThZu.Cc]ipx-535-C.mp4", "IPX-535"},
		{"Complex real filename 2", "IPX-535 Sakura Momo Beautiful Day 1080p.mp4", "IPX-535"},
		{"Complex real filename 3", "[HD][JAV]IPX-535[720p][H264].mkv", "IPX-535"},

		// Edge cases that might have caused bugs
		{"Hyphen in title", "IPX-535 Title-With-Hyphens.mp4", "IPX-535"},
		{"Numbers in title", "IPX-535 Title 123 456.mp4", "IPX-535"},
		{"Similar ID pattern in title", "IPX-535 featuring ABC-999.mp4", "IPX-535"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			file := models.FileMatchInfo{
				Name:      tc.filename,
				Extension: ".mp4",
			}

			result := matcher.MatchFile(file)
			if result == nil {
				t.Fatalf("Expected match for %s, got nil", tc.filename)
			}

			if result.ID != tc.expectedID {
				t.Errorf("Expected ID %s, got %s", tc.expectedID, result.ID)
			}
		})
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

// TestValidateMultipartInDirectory_DoesNotModifyInput verifies that the function doesn't modify the input slice
func TestValidateMultipartInDirectory_DoesNotModifyInput(t *testing.T) {
	input := []MatchResult{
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
	}

	// Store original values
	originalMulti0 := input[0].IsMultiPart
	originalMulti1 := input[1].IsMultiPart

	_ = ValidateMultipartInDirectory(input)

	// Verify input wasn't modified
	if input[0].IsMultiPart != originalMulti0 {
		t.Errorf("Input[0].IsMultiPart was modified: expected %v, got %v", originalMulti0, input[0].IsMultiPart)
	}
	if input[1].IsMultiPart != originalMulti1 {
		t.Errorf("Input[1].IsMultiPart was modified: expected %v, got %v", originalMulti1, input[1].IsMultiPart)
	}
}

// TestValidateMultipartInDirectory_RealWorldScenario tests the main use case: Chinese subtitle files
func TestValidateMultipartInDirectory_RealWorldScenario(t *testing.T) {
	cfg := &Config{
		RegexEnabled: false,
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	// Scenario: User has ABW-121-C.mp4 where -C means Chinese subtitles, NOT part 3
	files := []models.FileMatchInfo{
		{Name: "ABW-121-C.mp4", Extension: ".mp4", Path: "/videos/ABW-121-C.mp4"},
	}

	// Match files
	results := matcher.Match(files)
	if len(results) != 1 {
		t.Fatalf("Expected 1 result, got %d", len(results))
	}

	// Before validation: should have letter pattern detected but NOT be multipart
	if results[0].MultipartPattern != PatternLetter {
		t.Errorf("Expected MultipartPattern %s, got %s", PatternLetter, results[0].MultipartPattern)
	}
	if results[0].IsMultiPart != false {
		t.Errorf("Expected IsMultiPart=false before validation, got true")
	}

	// After validation: should still NOT be multipart (single file)
	validated := ValidateMultipartInDirectory(results)
	if validated[0].IsMultiPart != false {
		t.Errorf("Expected IsMultiPart=false after validation, got true")
	}
}

// TestValidateMultipartInDirectory_ActualMultipart tests genuine multipart detection
func TestValidateMultipartInDirectory_ActualMultipart(t *testing.T) {
	cfg := &Config{
		RegexEnabled: false,
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	// Scenario: User has ABW-121-A.mp4 and ABW-121-B.mp4 - these are genuine multipart
	files := []models.FileMatchInfo{
		{Name: "ABW-121-A.mp4", Extension: ".mp4", Path: "/videos/ABW-121-A.mp4"},
		{Name: "ABW-121-B.mp4", Extension: ".mp4", Path: "/videos/ABW-121-B.mp4"},
	}

	// Match files
	results := matcher.Match(files)
	if len(results) != 2 {
		t.Fatalf("Expected 2 results, got %d", len(results))
	}

	// Before validation: should have letter pattern detected but NOT be multipart
	for i, r := range results {
		if r.MultipartPattern != PatternLetter {
			t.Errorf("Result %d: expected MultipartPattern %s, got %s", i, PatternLetter, r.MultipartPattern)
		}
		if r.IsMultiPart != false {
			t.Errorf("Result %d: expected IsMultiPart=false before validation, got true", i)
		}
	}

	// After validation: should be multipart (multiple files with same ID)
	validated := ValidateMultipartInDirectory(results)
	for i, r := range validated {
		if r.IsMultiPart != true {
			t.Errorf("Result %d: expected IsMultiPart=true after validation, got false", i)
		}
	}
}

// TestValidateMultipartInDirectory_LetterQualityTagEndToEnd tests the regression case
// where a single-letter part marker is followed by a quality/resolution tag
// (e.g. SVFLA-001a-4k.mp4 + SVFLA-001b-4k.mp4), which previously fell through to
// PatternNone and produced identical <ID> filenames that collided on disk.
func TestValidateMultipartInDirectory_LetterQualityTagEndToEnd(t *testing.T) {
	cfg := &Config{RegexEnabled: false}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	files := []models.FileMatchInfo{
		{Name: "SVFLA-001a-4k.mp4", Extension: ".mp4", Path: "/media/JAV/SVFLA-001a-4k.mp4"},
		{Name: "SVFLA-001b-4k.mp4", Extension: ".mp4", Path: "/media/JAV/SVFLA-001b-4k.mp4"},
	}

	results := matcher.Match(files)
	if len(results) != 2 {
		t.Fatalf("Expected 2 results, got %d", len(results))
	}

	wantParts := map[string]int{"SVFLA-001a-4k.mp4": 1, "SVFLA-001b-4k.mp4": 2}
	wantSuffix := map[string]string{"SVFLA-001a-4k.mp4": "-A", "SVFLA-001b-4k.mp4": "-B"}
	for _, r := range results {
		if r.MultipartPattern != PatternLetter {
			t.Errorf("%s: expected MultipartPattern %s, got %s", r.File.Name, PatternLetter, r.MultipartPattern)
		}
		if r.IsMultiPart != false {
			t.Errorf("%s: expected IsMultiPart=false before validation, got true", r.File.Name)
		}
		if r.PartNumber != wantParts[r.File.Name] {
			t.Errorf("%s: expected PartNumber %d, got %d", r.File.Name, wantParts[r.File.Name], r.PartNumber)
		}
		if r.PartSuffix != wantSuffix[r.File.Name] {
			t.Errorf("%s: expected PartSuffix %s, got %s", r.File.Name, wantSuffix[r.File.Name], r.PartSuffix)
		}
	}

	validated := ValidateMultipartInDirectory(results)
	for _, r := range validated {
		if r.IsMultiPart != true {
			t.Errorf("%s: expected IsMultiPart=true after validation, got false", r.File.Name)
		}
		if r.PartNumber != wantParts[r.File.Name] {
			t.Errorf("%s: expected PartNumber %d after validation, got %d", r.File.Name, wantParts[r.File.Name], r.PartNumber)
		}
	}
}

// TestValidateMultipartInDirectory_LetterSamePartDifferentQualityEndToEnd verifies that
// two encodes of the SAME part (same letter, different quality tag) are NOT confirmed as
// multipart through the real Match -> Validate pipeline, so they do not both render -pt1.
func TestValidateMultipartInDirectory_LetterSamePartDifferentQualityEndToEnd(t *testing.T) {
	cfg := &Config{RegexEnabled: false}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	files := []models.FileMatchInfo{
		{Name: "IPX-535a-4k.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535a-4k.mp4"},
		{Name: "IPX-535a-1080p.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535a-1080p.mp4"},
	}

	results := matcher.Match(files)
	if len(results) != 2 {
		t.Fatalf("Expected 2 results, got %d", len(results))
	}
	for _, r := range results {
		if r.MultipartPattern != PatternLetter {
			t.Errorf("%s: expected MultipartPattern %s, got %s", r.File.Name, PatternLetter, r.MultipartPattern)
		}
		if r.TrailingPrefix == "" {
			t.Errorf("%s: expected non-empty TrailingPrefix for letter+trailing match", r.File.Name)
		}
	}

	validated := ValidateMultipartInDirectory(results)
	for _, r := range validated {
		if r.IsMultiPart {
			t.Errorf("%s: same-part-different-quality must NOT be confirmed multipart, got IsMultiPart=true", r.File.Name)
		}
	}
}

// TestValidateMultipartInDirectory_LetterSamePartSameTrailingEndToEnd verifies that
// two encodes of the SAME part in different containers (e.g. .mp4 + .mkv, both "a-4k")
// are NOT confirmed as multipart through the real Match -> Validate pipeline: they share
// both the part letter and the trailing tag, so they must not render a colliding -pt1.
func TestValidateMultipartInDirectory_LetterSamePartSameTrailingEndToEnd(t *testing.T) {
	cfg := &Config{RegexEnabled: false}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	files := []models.FileMatchInfo{
		{Name: "IPX-535a-4k.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535a-4k.mp4"},
		{Name: "IPX-535a-4k.mkv", Extension: ".mkv", Path: "/media/JAV/IPX-535a-4k.mkv"},
	}

	results := matcher.Match(files)
	if len(results) != 2 {
		t.Fatalf("Expected 2 results, got %d", len(results))
	}

	validated := ValidateMultipartInDirectory(results)
	for _, r := range validated {
		if r.IsMultiPart {
			t.Errorf("%s: same-part-same-trailing must NOT be confirmed multipart, got IsMultiPart=true", r.File.Name)
		}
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

// TestValidateMultipartInDirectory_DisjointQualityTagGroupsEndToEnd verifies that
// two quality-tag groups with disjoint part numbers (a/b-4k parts 1-2 + c/d-1080p parts 3-4)
// both confirm multipart through the real Match -> Validate pipeline, producing distinct
// -pt1/-pt2/-pt3/-pt4 targets with no collision.
func TestValidateMultipartInDirectory_DisjointQualityTagGroupsEndToEnd(t *testing.T) {
	cfg := &Config{RegexEnabled: false}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	files := []models.FileMatchInfo{
		{Name: "IPX-535a-4k.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535a-4k.mp4"},
		{Name: "IPX-535b-4k.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535b-4k.mp4"},
		{Name: "IPX-535c-1080p.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535c-1080p.mp4"},
		{Name: "IPX-535d-1080p.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535d-1080p.mp4"},
	}

	results := matcher.Match(files)
	if len(results) != 4 {
		t.Fatalf("Expected 4 results, got %d", len(results))
	}

	validated := ValidateMultipartInDirectory(results)
	confirmed := 0
	for _, r := range validated {
		if r.IsMultiPart {
			confirmed++
		}
	}
	if confirmed != 4 {
		t.Errorf("expected all 4 disjoint-group files to confirm multipart, got %d", confirmed)
	}
}

// TestValidateMultipartInDirectory_LetterGroupOverlappingExplicitEndToEnd verifies that
// a letter quality-tag group whose part numbers overlap an existing explicit -pt1 part is
// NOT confirmed through the real Match -> Validate pipeline, preventing a colliding -pt1
// target (explicit pt1 vs letter part A both render ID-pt1).
func TestValidateMultipartInDirectory_LetterGroupOverlappingExplicitEndToEnd(t *testing.T) {
	cfg := &Config{RegexEnabled: false}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	files := []models.FileMatchInfo{
		{Name: "IPX-535-pt1.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535-pt1.mp4"},
		{Name: "IPX-535a-4k.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535a-4k.mp4"},
		{Name: "IPX-535b-4k.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535b-4k.mp4"},
	}

	results := matcher.Match(files)
	if len(results) != 3 {
		t.Fatalf("Expected 3 results, got %d", len(results))
	}

	validated := ValidateMultipartInDirectory(results)
	explicitConfirmed := 0
	letterConfirmed := 0
	for _, r := range validated {
		if r.MultipartPattern == PatternExplicit && r.IsMultiPart {
			explicitConfirmed++
		}
		if r.MultipartPattern == PatternLetter && r.IsMultiPart {
			letterConfirmed++
			t.Errorf("%s: letter group overlapping an explicit part must not be confirmed multipart", r.File.Name)
		}
	}
	if explicitConfirmed != 1 {
		t.Errorf("expected the explicit pt1 to stay multipart, got %d confirmed", explicitConfirmed)
	}
	if letterConfirmed != 0 {
		t.Errorf("expected no letter-group file confirmed, got %d", letterConfirmed)
	}
}

// TestValidateMultipartInDirectory_LetterGroupOverlappingTrailingEndToEnd verifies
// that a letter quality-tag group whose part numbers overlap a trailing-number group
// (PatternTrailing) is NOT confirmed through the real Match -> Validate pipeline, even
// though trailing parts start with IsMultiPart=false, because trailing confirmation runs
// before the letter overlap check.
func TestValidateMultipartInDirectory_LetterGroupOverlappingTrailingEndToEnd(t *testing.T) {
	cfg := &Config{RegexEnabled: false}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	files := []models.FileMatchInfo{
		{Name: "IPX-535a-4k.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535a-4k.mp4"},
		{Name: "IPX-535b-4k.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535b-4k.mp4"},
		{Name: "IPX-535-WEB-1.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535-WEB-1.mp4"},
		{Name: "IPX-535-WEB-2.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535-WEB-2.mp4"},
	}

	results := matcher.Match(files)
	if len(results) != 4 {
		t.Fatalf("Expected 4 results, got %d", len(results))
	}

	validated := ValidateMultipartInDirectory(results)
	letterConfirmed := 0
	trailingConfirmed := 0
	for _, r := range validated {
		if r.MultipartPattern == PatternLetter && r.IsMultiPart {
			letterConfirmed++
			t.Errorf("%s: letter group overlapping a trailing group must not be confirmed multipart", r.File.Name)
		}
		if r.MultipartPattern == PatternTrailing && r.IsMultiPart {
			trailingConfirmed++
		}
	}
	if letterConfirmed != 0 {
		t.Errorf("expected no letter-group file confirmed, got %d", letterConfirmed)
	}
	if trailingConfirmed != 2 {
		t.Errorf("expected both trailing files confirmed, got %d", trailingConfirmed)
	}
}

// TestValidateMultipartInDirectory_PartSharedAcrossLetterGroupsEndToEnd verifies that
// a candidate letter group sharing a part number with any other letter group (candidate or
// not) is NOT confirmed through the real Match -> Validate pipeline. With a/b-4k (parts 1-2)
// plus a lone a-1080p (part 1), the -4k group would misclassify a-1080p as the single-part
// <ID>.mp4, so neither confirms.
func TestValidateMultipartInDirectory_PartSharedAcrossLetterGroupsEndToEnd(t *testing.T) {
	cfg := &Config{RegexEnabled: false}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	files := []models.FileMatchInfo{
		{Name: "IPX-535a-4k.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535a-4k.mp4"},
		{Name: "IPX-535b-4k.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535b-4k.mp4"},
		{Name: "IPX-535a-1080p.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535a-1080p.mp4"},
	}

	results := matcher.Match(files)
	if len(results) != 3 {
		t.Fatalf("Expected 3 results, got %d", len(results))
	}

	validated := ValidateMultipartInDirectory(results)
	for _, r := range validated {
		if r.IsMultiPart {
			t.Errorf("%s: part shared across letter groups must not confirm multipart, got IsMultiPart=true", r.File.Name)
		}
	}
}

// TestValidateMultipartInDirectory_LoneLetterTagCleared verifies that a lone
// letter+trailing file (no siblings) has PartNumber/PartSuffix cleared after validation so
// it does not render part metadata as a single-part file.
func TestValidateMultipartInDirectory_LoneLetterTagCleared(t *testing.T) {
	cfg := &Config{RegexEnabled: false}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	files := []models.FileMatchInfo{
		{Name: "SVFLA-001a-4k.mp4", Extension: ".mp4", Path: "/media/JAV/SVFLA-001a-4k.mp4"},
	}

	results := matcher.Match(files)
	if len(results) != 1 {
		t.Fatalf("Expected 1 result, got %d", len(results))
	}
	if results[0].MultipartPattern != PatternLetter {
		t.Fatalf("expected PatternLetter pre-validation, got %q", results[0].MultipartPattern)
	}

	validated := ValidateMultipartInDirectory(results)
	if validated[0].IsMultiPart {
		t.Error("lone file must not be multipart")
	}
	if validated[0].PartNumber != 0 {
		t.Errorf("lone unconfirmed letter file must have PartNumber cleared, got %d", validated[0].PartNumber)
	}
	if validated[0].PartSuffix != "" {
		t.Errorf("lone unconfirmed letter file must have PartSuffix cleared, got %q", validated[0].PartSuffix)
	}
}

// TestValidateMultipartInDirectory_NonQualityTrailingEndToEnd verifies that letter +
// non-resolution trailing content (e.g. -extra) is NOT detected as a letter+trailing part
// through the real Match -> Validate pipeline, so edition variants are not misclassified.
func TestValidateMultipartInDirectory_NonQualityTrailingEndToEnd(t *testing.T) {
	cfg := &Config{RegexEnabled: false}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	files := []models.FileMatchInfo{
		{Name: "IPX-535-A-extra.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535-A-extra.mp4"},
		{Name: "IPX-535-B-extra.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535-B-extra.mp4"},
	}

	results := matcher.Match(files)
	for _, r := range results {
		if r.MultipartPattern != PatternNone {
			t.Errorf("%s: expected PatternNone for non-resolution trailing content, got %q", r.File.Name, r.MultipartPattern)
		}
		if r.IsMultiPart {
			t.Errorf("%s: edition variant must not be multipart, got IsMultiPart=true", r.File.Name)
		}
	}
}

// TestValidateMultipartInDirectory_LetterQualityTagFpsShorthandEndToEnd verifies that
// a numeric quality component (e.g. -60 fps shorthand in "a-4k-60") does not get consumed as
// a trailing part number, so two letter+quality+fps siblings confirm as multipart.
func TestValidateMultipartInDirectory_LetterQualityTagFpsShorthandEndToEnd(t *testing.T) {
	cfg := &Config{RegexEnabled: false}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	files := []models.FileMatchInfo{
		{Name: "IPX-535a-4k-60.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535a-4k-60.mp4"},
		{Name: "IPX-535b-4k-60.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535b-4k-60.mp4"},
	}

	results := matcher.Match(files)
	if len(results) != 2 {
		t.Fatalf("Expected 2 results, got %d", len(results))
	}
	for _, r := range results {
		if r.MultipartPattern != PatternLetter {
			t.Errorf("%s: expected PatternLetter, got %q", r.File.Name, r.MultipartPattern)
		}
	}

	validated := ValidateMultipartInDirectory(results)
	confirmed := 0
	for _, r := range validated {
		if r.IsMultiPart {
			confirmed++
		}
	}
	if confirmed != 2 {
		t.Errorf("expected both fps-shorthand siblings to confirm multipart, got %d", confirmed)
	}
}

// TestValidateMultipartInDirectory_LetterPrefixTrailingNumberEndToEnd verifies that
// a one-letter noise prefix followed by a trailing part number (e.g. IPX-535-C-1 + -C-2) is
// detected as PatternTrailing parts 1 and 2, NOT misclassified as letter part C (which would
// collapse both to a duplicate and clear their multipart metadata).
func TestValidateMultipartInDirectory_LetterPrefixTrailingNumberEndToEnd(t *testing.T) {
	cfg := &Config{RegexEnabled: false}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	files := []models.FileMatchInfo{
		{Name: "IPX-535-C-1.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535-C-1.mp4"},
		{Name: "IPX-535-C-2.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535-C-2.mp4"},
	}

	results := matcher.Match(files)
	if len(results) != 2 {
		t.Fatalf("Expected 2 results, got %d", len(results))
	}
	for _, r := range results {
		if r.MultipartPattern != PatternTrailing {
			t.Errorf("%s: expected PatternTrailing, got %q", r.File.Name, r.MultipartPattern)
		}
	}

	validated := ValidateMultipartInDirectory(results)
	confirmed := 0
	for _, r := range validated {
		if r.IsMultiPart {
			confirmed++
		}
	}
	if confirmed != 2 {
		t.Errorf("expected both trailing-number siblings to confirm multipart, got %d", confirmed)
	}
}

// TestValidateMultipartInDirectory_BracketedQualityTagEndToEnd verifies that a
// bracket-wrapped quality tag (e.g. [4k]) after the letter part marker is detected as
// letter+trailing, so two such siblings confirm as multipart.
func TestValidateMultipartInDirectory_BracketedQualityTagEndToEnd(t *testing.T) {
	cfg := &Config{RegexEnabled: false}
	m, err := NewMatcher(cfg)
	require.NoError(t, err)

	files := []models.FileMatchInfo{
		{Name: "SVFLA-001a-[4k].mp4", Extension: ".mp4", Path: "/media/JAV/SVFLA-001a-[4k].mp4"},
		{Name: "SVFLA-001b-[4k].mp4", Extension: ".mp4", Path: "/media/JAV/SVFLA-001b-[4k].mp4"},
	}
	results := m.Match(files)
	require.Len(t, results, 2)
	for _, r := range results {
		require.Equal(t, PatternLetter, r.MultipartPattern)
	}

	validated := ValidateMultipartInDirectory(results)
	confirmed := 0
	for _, r := range validated {
		if r.IsMultiPart {
			confirmed++
		}
	}
	require.Equal(t, 2, confirmed)
}

// TestValidateMultipartInDirectory_NumericOnlyResolutionEndToEnd verifies that a
// numeric-only resolution tag (e.g. -1080, -2160, -720) is detected as letter+trailing,
// so two such siblings confirm as multipart.
func TestValidateMultipartInDirectory_NumericOnlyResolutionEndToEnd(t *testing.T) {
	cfg := &Config{RegexEnabled: false}
	m, err := NewMatcher(cfg)
	require.NoError(t, err)

	files := []models.FileMatchInfo{
		{Name: "SVFLA-001a-1080.mp4", Extension: ".mp4", Path: "/media/JAV/SVFLA-001a-1080.mp4"},
		{Name: "SVFLA-001b-1080.mp4", Extension: ".mp4", Path: "/media/JAV/SVFLA-001b-1080.mp4"},
	}
	results := m.Match(files)
	require.Len(t, results, 2)
	for _, r := range results {
		require.Equal(t, PatternLetter, r.MultipartPattern)
	}

	validated := ValidateMultipartInDirectory(results)
	confirmed := 0
	for _, r := range validated {
		if r.IsMultiPart {
			confirmed++
		}
	}
	require.Equal(t, 2, confirmed)
}

// TestValidateMultipartInDirectory_CompoundQualitySuffixEndToEnd verifies that a
// compound quality suffix (e.g. 4k-HDR, 4k-h265) after the letter part marker is detected
// as letter+trailing, so two such siblings confirm as multipart.
func TestValidateMultipartInDirectory_CompoundQualitySuffixEndToEnd(t *testing.T) {
	cfg := &Config{RegexEnabled: false}
	m, err := NewMatcher(cfg)
	require.NoError(t, err)

	files := []models.FileMatchInfo{
		{Name: "SVFLA-001a-4k-HDR.mp4", Extension: ".mp4", Path: "/media/JAV/SVFLA-001a-4k-HDR.mp4"},
		{Name: "SVFLA-001b-4k-HDR.mp4", Extension: ".mp4", Path: "/media/JAV/SVFLA-001b-4k-HDR.mp4"},
	}
	results := m.Match(files)
	require.Len(t, results, 2)
	for _, r := range results {
		require.Equal(t, PatternLetter, r.MultipartPattern)
	}

	validated := ValidateMultipartInDirectory(results)
	confirmed := 0
	for _, r := range validated {
		if r.IsMultiPart {
			confirmed++
		}
	}
	require.Equal(t, 2, confirmed, "both compound-quality siblings should confirm multipart")
}

// TestValidateMultipartInDirectory_StrippedEZWithGenuineSibling confirms that a
// stripped E/Z part letter confirms when it has a genuine non-stripped sibling, so
// SVFLA-001d-4k + SVFLA-001e-4k both confirm as multipart parts D and E (E is a genuine
// part here, not a lone catalog suffix).
func TestValidateMultipartInDirectory_StrippedEZWithGenuineSibling(t *testing.T) {
	cfg := &Config{RegexEnabled: false}
	m, err := NewMatcher(cfg)
	require.NoError(t, err)

	files := []models.FileMatchInfo{
		{Name: "SVFLA-001d-4k.mp4", Extension: ".mp4", Path: "/media/JAV/SVFLA-001d-4k.mp4"},
		{Name: "SVFLA-001e-4k.mp4", Extension: ".mp4", Path: "/media/JAV/SVFLA-001e-4k.mp4"},
	}
	results := m.Match(files)
	require.Len(t, results, 2)

	validated := ValidateMultipartInDirectory(results)
	confirmed := 0
	for i, r := range validated {
		if r.IsMultiPart {
			confirmed++
		}
		wantID := "SVFLA-001"
		if r.ID != wantID {
			t.Errorf("result %d: expected ID %q, got %q", i, wantID, r.ID)
		}
	}
	if confirmed != 2 {
		t.Errorf("expected both d-4k + e-4k to confirm multipart, got %d", confirmed)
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

// TestValidateMultipartInDirectory_LoneEZCatalogSuffixRestored verifies that a lone
// E/Z-suffixed catalog ID with a quality tag (e.g. IPX-535E-4k) has its ID restored to
// IPX-535E after validation, since E is a catalog suffix (not a part letter) when there
// are no confirming siblings.
func TestValidateMultipartInDirectory_LoneEZCatalogSuffixRestored(t *testing.T) {
	cfg := &Config{RegexEnabled: false}
	m, err := NewMatcher(cfg)
	require.NoError(t, err)

	files := []models.FileMatchInfo{
		{Name: "IPX-535E-4k.mp4", Extension: ".mp4", Path: "/media/JAV/IPX-535E-4k.mp4"},
	}
	results := m.Match(files)
	require.Len(t, results, 1)
	// Pre-validation: E is optimistically stripped
	assert.Equal(t, "IPX-535", results[0].ID, "pre-validation: E stripped optimistically")
	assert.Equal(t, PatternLetter, results[0].MultipartPattern)

	validated := ValidateMultipartInDirectory(results)
	require.Len(t, validated, 1)
	assert.False(t, validated[0].IsMultiPart, "lone file must not be multipart")
	assert.Equal(t, "IPX-535E", validated[0].ID, "post-validation: lone E catalog suffix must be restored")
	assert.Equal(t, 0, validated[0].PartNumber, "PartNumber cleared")
	assert.Equal(t, "", validated[0].PartSuffix, "PartSuffix cleared")
}

// TestValidateMultipartInDirectory_SGKI071EndToEnd tests the specific regression case
// that motivated the PatternTrailing implementation: SGKI-071-un-javgg.net-{1,2}.mp4
// producing duplicate filenames in the preview.
func TestValidateMultipartInDirectory_SGKI071EndToEnd(t *testing.T) {
	cfg := &Config{
		RegexEnabled: false,
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	files := []models.FileMatchInfo{
		{Name: "SGKI-071-un-javgg.net-1.mp4", Extension: ".mp4", Path: "/videos/SGKI-071-un-javgg.net-1.mp4"},
		{Name: "SGKI-071-un-javgg.net-2.mp4", Extension: ".mp4", Path: "/videos/SGKI-071-un-javgg.net-2.mp4"},
	}

	results := matcher.Match(files)
	if len(results) != 2 {
		t.Fatalf("Expected 2 results, got %d", len(results))
	}

	for i, r := range results {
		if r.ID != "SGKI-071" {
			t.Errorf("Result %d: expected ID SGKI-071, got %s", i, r.ID)
		}
	}

	for i, r := range results {
		if r.MultipartPattern != PatternTrailing {
			t.Errorf("Result %d: expected PatternTrailing, got %s", i, r.MultipartPattern)
		}
		if r.IsMultiPart != false {
			t.Errorf("Result %d: expected IsMultiPart=false before validation, got true", i)
		}
		if r.PartNumber == 0 {
			t.Errorf("Result %d: expected non-zero PartNumber, got 0", i)
		}
	}

	validated := ValidateMultipartInDirectory(results)
	for i, r := range validated {
		if r.IsMultiPart != true {
			t.Errorf("Result %d: expected IsMultiPart=true after validation, got false", i)
		}
	}

	if validated[0].PartNumber == validated[1].PartNumber {
		t.Errorf("Part numbers should differ: both are %d", validated[0].PartNumber)
	}
}

// TestValidateMultipartInDirectory_SingleTrailingFalsePositive verifies that a lone
// file with a trailing-number pattern (e.g. IPX-535-uncen-1.mp4) is NOT falsely
// confirmed as multipart.
func TestValidateMultipartInDirectory_SingleTrailingFalsePositive(t *testing.T) {
	cfg := &Config{
		RegexEnabled: false,
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	files := []models.FileMatchInfo{
		{Name: "IPX-535-uncen-1.mp4", Extension: ".mp4", Path: "/videos/IPX-535-uncen-1.mp4"},
	}

	results := matcher.Match(files)
	if len(results) != 1 {
		t.Fatalf("Expected 1 result, got %d", len(results))
	}

	if results[0].MultipartPattern != PatternTrailing {
		t.Errorf("Expected PatternTrailing, got %s", results[0].MultipartPattern)
	}

	validated := ValidateMultipartInDirectory(results)
	if validated[0].IsMultiPart != false {
		t.Errorf("Single trailing-pattern file should NOT be confirmed as multipart")
	}
}

// TestValidateMultipartInDirectory_DotSeparatorEndToEnd tests dot-separated multipart
// files (e.g. IPX-535.part1.mp4 / IPX-535.part2.mp4).
func TestValidateMultipartInDirectory_DotSeparatorEndToEnd(t *testing.T) {
	cfg := &Config{
		RegexEnabled: false,
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	files := []models.FileMatchInfo{
		{Name: "IPX-535.part1.mp4", Extension: ".mp4", Path: "/videos/IPX-535.part1.mp4"},
		{Name: "IPX-535.part2.mp4", Extension: ".mp4", Path: "/videos/IPX-535.part2.mp4"},
	}

	results := matcher.Match(files)
	if len(results) != 2 {
		t.Fatalf("Expected 2 results, got %d", len(results))
	}

	for i, r := range results {
		if r.ID != "IPX-535" {
			t.Errorf("Result %d: expected ID IPX-535, got %s", i, r.ID)
		}
		if r.MultipartPattern != PatternExplicit {
			t.Errorf("Result %d: expected PatternExplicit for dot-part1, got %s", i, r.MultipartPattern)
		}
		if r.IsMultiPart != true {
			t.Errorf("Result %d: expected IsMultiPart=true for explicit pattern, got false", i)
		}
	}
}

// TestValidateMultipartInDirectory_TrailingLetterNoCrossValidation tests that
// trailing-number and letter-pattern files do NOT cross-validate each other,
// since they represent different conventions.
func TestValidateMultipartInDirectory_TrailingLetterNoCrossValidation(t *testing.T) {
	cfg := &Config{
		RegexEnabled: false,
	}

	matcher, err := NewMatcher(cfg)
	if err != nil {
		t.Fatalf("Failed to create matcher: %v", err)
	}

	files := []models.FileMatchInfo{
		{Name: "IPX-535-WEB-1.mp4", Extension: ".mp4", Path: "/videos/IPX-535-WEB-1.mp4"},
		{Name: "IPX-535-B.mp4", Extension: ".mp4", Path: "/videos/IPX-535-B.mp4"},
	}

	results := matcher.Match(files)
	if len(results) != 2 {
		t.Fatalf("Expected 2 results, got %d", len(results))
	}

	validated := ValidateMultipartInDirectory(results)
	for i, r := range validated {
		if r.IsMultiPart != false {
			t.Errorf("Result %d: trailing+letter should NOT cross-validate as multipart", i)
		}
	}
}

func TestValidateMultipartInDirectory_CaseInsensitivePrefix(t *testing.T) {
	results := []MatchResult{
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
			TrailingPrefix:   "-UN-JAVGG.NET",
			IsMultiPart:      false,
			File:             models.FileMatchInfo{Path: "/videos/SGKI-071-UN-JAVGG.NET-2.mp4"},
		},
	}

	validated := ValidateMultipartInDirectory(results)
	if !validated[0].IsMultiPart {
		t.Error("case-insensitive prefix should validate file 0")
	}
	if !validated[1].IsMultiPart {
		t.Error("case-insensitive prefix should validate file 1")
	}
}

func TestValidateMultipartInDirectory_MultiplePrefixGroupsSameDir(t *testing.T) {
	results := []MatchResult{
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
			TrailingPrefix:   "-uncen",
			IsMultiPart:      false,
			File:             models.FileMatchInfo{Path: "/videos/IPX-535-uncen-2.mp4"},
		},
	}

	validated := ValidateMultipartInDirectory(results)
	if !validated[0].IsMultiPart {
		t.Error("HD-1 should validate with HD-2")
	}
	if !validated[1].IsMultiPart {
		t.Error("HD-2 should validate with HD-1")
	}
	if !validated[2].IsMultiPart {
		t.Error("uncen-1 should validate with uncen-2")
	}
	if !validated[3].IsMultiPart {
		t.Error("uncen-2 should validate with uncen-1")
	}
}
