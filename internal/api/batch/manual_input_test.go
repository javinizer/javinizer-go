package batch

import (
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
)

func fmiFor(path, movieID string, part int) models.FileMatchInfo {
	return models.FileMatchInfo{Path: path, Name: path, MovieID: movieID, IsMultiPart: true, PartNumber: part}
}

func TestResolveManualInputOverride_RedactsURLInMovieID(t *testing.T) {
	submitted := []string{"/d/video.mp4"}
	rawURL := "https://example.com/video?token=secret"
	manualInputs := map[string]string{
		"/d/video.mp4": rawURL,
	}
	fileMatchInfo := map[string]models.FileMatchInfo{
		"/d/video.mp4": fmiFor("/d/video.mp4", "matcher-id", 1),
	}
	allFiles := submitted

	resolved := resolveManualInputOverride(submitted, manualInputs, fileMatchInfo, allFiles)
	result := resolved.overrides

	assert.Equal(t, rawURL, result["/d/video.mp4"], "RawInputOverride (result map) keeps the raw URL for the scraper")
	assert.NotContains(t, fileMatchInfo["/d/video.mp4"].MovieID, "token=secret", "MovieID grouping key has query token redacted")
	assert.NotContains(t, fileMatchInfo["/d/video.mp4"].MovieID, "secret", "MovieID grouping key does not leak the token value")
	assert.Equal(t, "https://example.com/video", fileMatchInfo["/d/video.mp4"].MovieID, "MovieID is the redacted URL (scheme+host+path only)")
	// Single file with a single manual input is NOT ambiguous, so multipart
	// metadata is preserved even though the redacted manual ID differs from the
	// matcher ID (a genuine single-part correction, not a split).
	assert.True(t, fileMatchInfo["/d/video.mp4"].IsMultiPart, "IsMultiPart preserved for non-ambiguous single-file manual input")
}

func TestResolveManualInputOverride_CoversDefensiveGuards(t *testing.T) {
	// Cover the defensive guard branches in resolveManualInputOverride.
	// Each sub-test targets a specific continue branch.

	t.Run("manual input for non-submitted file is skipped", func(t *testing.T) {
		// A manual input whose path is NOT in submittedFiles should be
		// skipped in the movieInput loop (line 47: !submitted[path]).
		submitted := []string{"/d/ABC-001-pt1.mp4"}
		manualInputs := map[string]string{
			"/d/ABC-001-pt1.mp4": "IPX-999",
			"/d/unsubmitted.mp4": "IPX-888",
		}
		fileMatchInfo := map[string]models.FileMatchInfo{
			"/d/ABC-001-pt1.mp4": fmiFor("/d/ABC-001-pt1.mp4", "ABC-001", 1),
			"/d/unsubmitted.mp4": fmiFor("/d/unsubmitted.mp4", "ABC-001", 2),
		}
		allFiles := []string{"/d/ABC-001-pt1.mp4", "/d/unsubmitted.mp4"}

		resolved := resolveManualInputOverride(submitted, manualInputs, fileMatchInfo, allFiles)
		result := resolved.overrides

		assert.Equal(t, "IPX-999", result["/d/ABC-001-pt1.mp4"])
		// The unsubmitted file's input (IPX-888) was seeded into result and is
		// NOT overwritten by propagation (it already has an entry).
		assert.Equal(t, "IPX-888", result["/d/unsubmitted.mp4"], "unsubmitted file keeps its own explicit input, not overwritten by propagation")
	})

	t.Run("submitted file with no fileMatchInfo entry is skipped", func(t *testing.T) {
		// A submitted file with a manual input but no fileMatchInfo entry
		// hits the !ok branch (line 51: !ok || fmi.MovieID == "").
		submitted := []string{"/d/missing.mp4"}
		manualInputs := map[string]string{"/d/missing.mp4": "IPX-999"}
		fileMatchInfo := map[string]models.FileMatchInfo{} // no entry for missing.mp4
		allFiles := submitted

		resolved := resolveManualInputOverride(submitted, manualInputs, fileMatchInfo, allFiles)
		result := resolved.overrides

		assert.Equal(t, "IPX-999", result["/d/missing.mp4"], "input still seeded into result even without fileMatchInfo")
		// fileMatchInfo should now have the override applied (the override loop
		// adds an entry since the input is non-empty, but !ok skips it — verify
		// no entry was created)
		_, hasFMI := fileMatchInfo["/d/missing.mp4"]
		assert.False(t, hasFMI, "no fileMatchInfo entry created when original was absent")
	})

	t.Run("submitted file with empty MovieID in fileMatchInfo is skipped", func(t *testing.T) {
		// A submitted file whose fileMatchInfo has an empty MovieID
		// hits the fmi.MovieID == "" branch (line 51).
		submitted := []string{"/d/empty-id.mp4"}
		manualInputs := map[string]string{"/d/empty-id.mp4": "IPX-999"}
		fileMatchInfo := map[string]models.FileMatchInfo{
			"/d/empty-id.mp4": {Path: "/d/empty-id.mp4", Name: "empty-id.mp4", MovieID: ""},
		}
		allFiles := submitted

		resolved := resolveManualInputOverride(submitted, manualInputs, fileMatchInfo, allFiles)
		result := resolved.overrides

		assert.Equal(t, "IPX-999", result["/d/empty-id.mp4"])
	})

	t.Run("discovered sibling already in result is skipped", func(t *testing.T) {
		// A discovered sibling that already has a result entry hits the
		// `has` branch (line 73: _, has := result[path]).
		submitted := []string{"/d/ABC-001-pt1.mp4"}
		manualInputs := map[string]string{
			"/d/ABC-001-pt1.mp4": "IPX-999",
			"/d/ABC-001-pt2.mp4": "IPX-888", // pt2 is a discovered sibling but also has an explicit input
		}
		fileMatchInfo := map[string]models.FileMatchInfo{
			"/d/ABC-001-pt1.mp4": fmiFor("/d/ABC-001-pt1.mp4", "ABC-001", 1),
			"/d/ABC-001-pt2.mp4": fmiFor("/d/ABC-001-pt2.mp4", "ABC-001", 2),
		}
		allFiles := []string{"/d/ABC-001-pt1.mp4", "/d/ABC-001-pt2.mp4"}

		resolved := resolveManualInputOverride(submitted, manualInputs, fileMatchInfo, allFiles)
		result := resolved.overrides

		assert.Equal(t, "IPX-888", result["/d/ABC-001-pt2.mp4"], "explicit input preserved, not overwritten by propagation")
	})

	t.Run("discovered sibling with no fileMatchInfo is skipped", func(t *testing.T) {
		// A discovered sibling that has no fileMatchInfo entry hits the
		// !ok branch (line 77: !ok || fmi.MovieID == "").
		submitted := []string{"/d/ABC-001-pt1.mp4"}
		manualInputs := map[string]string{"/d/ABC-001-pt1.mp4": "IPX-999"}
		fileMatchInfo := map[string]models.FileMatchInfo{
			"/d/ABC-001-pt1.mp4": fmiFor("/d/ABC-001-pt1.mp4", "ABC-001", 1),
			// pt2 has no fileMatchInfo entry
		}
		allFiles := []string{"/d/ABC-001-pt1.mp4", "/d/ABC-001-pt2.mp4"}

		resolved := resolveManualInputOverride(submitted, manualInputs, fileMatchInfo, allFiles)
		result := resolved.overrides

		_, hasSibling := result["/d/ABC-001-pt2.mp4"]
		assert.False(t, hasSibling, "sibling with no fileMatchInfo is not propagated")
	})

	t.Run("manual input with whitespace-only string is skipped", func(t *testing.T) {
		// A manual input that is all whitespace hits the trimmed == ""
		// branch (line 94).
		submitted := []string{"/d/ABC-001-pt1.mp4"}
		manualInputs := map[string]string{"/d/ABC-001-pt1.mp4": "   "}
		fileMatchInfo := map[string]models.FileMatchInfo{
			"/d/ABC-001-pt1.mp4": fmiFor("/d/ABC-001-pt1.mp4", "ABC-001", 1),
		}
		allFiles := submitted

		resolveManualInputOverride(submitted, manualInputs, fileMatchInfo, allFiles)

		assert.Equal(t, "ABC-001", fileMatchInfo["/d/ABC-001-pt1.mp4"].MovieID, "whitespace-only input does not override MovieID")
		assert.True(t, fileMatchInfo["/d/ABC-001-pt1.mp4"].IsMultiPart, "multipart metadata preserved for whitespace-only input")
	})
}

func TestResolveManualInputOverride_ExcludesAmbiguousSiblingFromAllFiles(t *testing.T) {
	// pt1→IPX-111, pt2→IPX-222 (ambiguous), pt3 is auto-discovered.
	// pt3 should be excluded from allFiles since the group is ambiguous.
	submitted := []string{"/d/ABC-001-pt1.mp4", "/d/ABC-001-pt2.mp4"}
	manualInputs := map[string]string{
		"/d/ABC-001-pt1.mp4": "IPX-111",
		"/d/ABC-001-pt2.mp4": "IPX-222",
	}
	fileMatchInfo := map[string]models.FileMatchInfo{
		"/d/ABC-001-pt1.mp4": fmiFor("/d/ABC-001-pt1.mp4", "ABC-001", 1),
		"/d/ABC-001-pt2.mp4": fmiFor("/d/ABC-001-pt2.mp4", "ABC-001", 2),
		"/d/ABC-001-pt3.mp4": fmiFor("/d/ABC-001-pt3.mp4", "ABC-001", 3),
	}
	allFiles := []string{"/d/ABC-001-pt1.mp4", "/d/ABC-001-pt2.mp4", "/d/ABC-001-pt3.mp4"}

	resolved := resolveManualInputOverride(submitted, manualInputs, fileMatchInfo, allFiles)

	assert.Contains(t, resolved.allFiles, "/d/ABC-001-pt1.mp4", "submitted pt1 included")
	assert.Contains(t, resolved.allFiles, "/d/ABC-001-pt2.mp4", "submitted pt2 included")
	assert.NotContains(t, resolved.allFiles, "/d/ABC-001-pt3.mp4", "discovered pt3 excluded from ambiguous group")
}

func TestValidateManualInputIDCollisionsCoverage(t *testing.T) {
	t.Run("malformed override is ignored by the collision pass", func(t *testing.T) {
		err := validateManualInputIDCollisions(map[string]string{"/videos/OTHER-001.mp4": ""}, nil, []string{"/videos/OTHER-001.mp4"}, nil)
		require.NoError(t, err)
	})

	t.Run("filename-only duplicate siblings are allowed", func(t *testing.T) {
		fileMatcher, err := matcher.NewMatcher(&matcher.Config{})
		require.NoError(t, err)
		files := []string{"/a/IPX-535.mp4", "/b/IPX-535.mp4", "/c/OTHER-001.mp4"}
		err = validateManualInputIDCollisions(map[string]string{"/c/OTHER-001.mp4": ""}, nil, files, fileMatcher)
		require.NoError(t, err)
	})

	t.Run("multipart siblings with one override are allowed", func(t *testing.T) {
		fileMatcher, err := matcher.NewMatcher(&matcher.Config{})
		require.NoError(t, err)
		files := []string{"/a/IPX-535.mp4", "/b/IPX-535.mp4"}
		err = validateManualInputIDCollisions(map[string]string{"/a/IPX-535.mp4": "IPX-535"}, nil, files, fileMatcher)
		require.NoError(t, err)
	})

	t.Run("configured matcher participates in collision detection", func(t *testing.T) {
		fileMatcher, err := matcher.NewMatcher(&matcher.Config{
			RegexEnabled: true,
			RegexPattern: `([A-Z]+-\d+-X)`,
		})
		require.NoError(t, err)
		files := []string{"/a/ABC-123-X.mp4", "/b/unrelated.mp4"}
		err = validateManualInputIDCollisions(
			map[string]string{"/b/unrelated.mp4": "ABC-123-X"},
			nil,
			files,
			fileMatcher,
		)
		require.Error(t, err)
		require.Contains(t, err.Error(), "collides")
	})
}

func TestValidateAndSanitizeManualInputs_RejectsSubmittedIDCollision(t *testing.T) {
	files := []string{"/videos/OTHER-001.mp4", "/videos/IPX-535.mp4"}
	inputs := map[string]string{"/videos/OTHER-001.mp4": "IPX-535"}
	fileMatcher, matcherErr := matcher.NewMatcher(&matcher.Config{})
	require.NoError(t, matcherErr)

	_, err := validateAndSanitizeManualInputs(inputs, files, nil, fileMatcher)
	require.Error(t, err)
	require.Contains(t, err.Error(), "collides")
}

func copyFMI(m map[string]models.FileMatchInfo) map[string]models.FileMatchInfo {
	out := make(map[string]models.FileMatchInfo, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// TestResolveManualInputOverride_ConcurrentReadSafety asserts the manual-input
// override resolution is safe under the race detector when many goroutines
// resolve equivalent inputs concurrently. resolveManualInputOverride mutates
// fileMatchInfo in place (Layer 1: override the grouping key), so each
// goroutine resolves against its own copy of fileMatchInfo — the production
// caller invokes it once per scrape, never concurrently on a shared map.
// The result map is per-call, and manualInputs is read-only across the call,
// so concurrent callers each observe identical, deterministic results. The
// discovered-sibling propagation case (the new manual-input path) is included
// so the race detector exercises the full build path, not just the
// early-return shortcuts.
func TestResolveManualInputOverride_ConcurrentReadSafety(t *testing.T) {
	t.Parallel()

	submitted := []string{"/d/ABC-001-pt1.mp4"}
	manualInputs := map[string]string{"/d/ABC-001-pt1.mp4": "IPX-999"}
	baseFMI := map[string]models.FileMatchInfo{
		"/d/ABC-001-pt1.mp4": fmiFor("/d/ABC-001-pt1.mp4", "ABC-001", 1),
		"/d/ABC-001-pt2.mp4": fmiFor("/d/ABC-001-pt2.mp4", "ABC-001", 2),
	}
	allFiles := []string{"/d/ABC-001-pt1.mp4", "/d/ABC-001-pt2.mp4"}

	wantResolved := resolveManualInputOverride(submitted, manualInputs, copyFMI(baseFMI), allFiles)
	want := wantResolved.overrides
	require.Equal(t, "IPX-999", want["/d/ABC-001-pt1.mp4"])
	require.Equal(t, "IPX-999", want["/d/ABC-001-pt2.mp4"], "precondition: discovered sibling inherits submitter input")

	const goroutines = 32
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for g := 0; g < goroutines; g++ {
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				gotResolved := resolveManualInputOverride(submitted, manualInputs, copyFMI(baseFMI), allFiles)
				got := gotResolved.overrides
				if !mapsEqual(got, want) {
					t.Errorf("concurrent resolve diverged: got %v want %v", got, want)
					return
				}
			}
		}()
	}
	wg.Wait()
}

// TestValidateAndSanitizeManualInputs_ConcurrentReadSafety asserts the
// manual-input sanitization+validation layer (the 400 gate on the batch create
// path, lifecycle.go) is race-free and deterministic when many goroutines
// validate the same shared inputs concurrently. Plain IDs (no scheme) are used
// so validation passes without a scraper registry, isolating the manual-input
// data path from external deps.
func TestValidateAndSanitizeManualInputs_ConcurrentReadSafety(t *testing.T) {
	t.Parallel()

	files := []string{"/d/ABC-001-pt1.mp4", "/d/ABC-001-pt2.mp4", "/b/SSIS-002.mp4"}
	rawInputs := map[string]string{
		"/d/ABC-001-pt1.mp4": "  IPX-999  ",
		"/b/SSIS-002.mp4":    "SSIS-002",
	}

	want, err := validateAndSanitizeManualInputs(rawInputs, files, nil, nil)
	require.NoError(t, err)
	require.Len(t, want, 2)

	const goroutines = 32
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for g := 0; g < goroutines; g++ {
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				got, gerr := validateAndSanitizeManualInputs(rawInputs, files, nil, nil)
				if gerr != nil {
					t.Errorf("concurrent validate failed: %v", gerr)
					return
				}
				if !mapsEqual(got, want) {
					t.Errorf("concurrent validate diverged: got %v want %v", got, want)
					return
				}
			}
		}()
	}
	wg.Wait()
}

// TestResolveManualInputOverride_ConcurrentSharedInputs_NoMutation asserts that
// concurrent resolution never mutates the shared read-only input map
// manualInputs: a caller must treat manualInputs as read-only. fileMatchInfo
// is now an in/out parameter (Layer 1 overrides its grouping key), so each
// goroutine resolves against its own copy and the production caller invokes
// the resolver once per scrape, never concurrently on a shared map. This
// guards the contract the usecase relies on (the same manualInputs feed into
// the job's RawInputOverride) — if a concurrent resolver mutated it, a later
// caller or the scrape phase would observe corrupted data.
func TestResolveManualInputOverride_ConcurrentSharedInputs_NoMutation(t *testing.T) {
	t.Parallel()

	submitted := []string{"/d/ABC-001-pt1.mp4"}
	manualInputs := map[string]string{"/d/ABC-001-pt1.mp4": "IPX-999"}
	baseFMI := map[string]models.FileMatchInfo{
		"/d/ABC-001-pt1.mp4": fmiFor("/d/ABC-001-pt1.mp4", "ABC-001", 1),
		"/d/ABC-001-pt2.mp4": fmiFor("/d/ABC-001-pt2.mp4", "ABC-001", 2),
	}
	allFiles := []string{"/d/ABC-001-pt1.mp4", "/d/ABC-001-pt2.mp4"}

	manualSnapshot := map[string]string{"/d/ABC-001-pt1.mp4": "IPX-999"}

	const goroutines = 32
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for g := 0; g < goroutines; g++ {
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				_ = resolveManualInputOverride(submitted, manualInputs, copyFMI(baseFMI), allFiles)
			}
		}()
	}
	wg.Wait()

	assert.Equal(t, manualSnapshot, manualInputs, "shared manualInputs must not be mutated by concurrent resolvers")
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func TestSanitizeManualInput_StripsFormatAndControlChars(t *testing.T) {
	// Cf (format): zero-width space U+200B, zero-width joiner U+200D, BOM U+FEFF.
	// Cc (control): NUL \x00, TAB \t, LF \n, CR \r.
	// Space U+0020 is NOT Cf/Cc (it is Zs) and must be preserved for downstream TrimSpace.
	t.Run("strips Cf/Cc, preserves visible runes", func(t *testing.T) {
		got := sanitizeManualInput("IPX\u200B123\u200D\t\n\r\x00\uFEFF")
		assert.Equal(t, "IPX123", got)
	})

	t.Run("preserves spaces (TrimSpace is downstream)", func(t *testing.T) {
		assert.Equal(t, "  IPX-123  ", sanitizeManualInput("  IPX-123  "))
	})
}

func TestValidateManualURL_RejectsNonHTTPScheme(t *testing.T) {
	for _, input := range []string{"file:///etc/passwd", "javascript:alert(1)", "ftp://example.com", "gopher://x"} {
		err := validateManualURL(input, nil)
		require.Error(t, err, "non-http(s) scheme %q must be rejected", input)
		assert.Contains(t, err.Error(), "unsupported URL scheme", input)
	}
}

func TestValidateAndSanitizeManualInputs_RejectsOverlongValue(t *testing.T) {
	raw := map[string]string{"/d/a.mp4": strings.Repeat("x", maxManualInputLen+1)}
	_, err := validateAndSanitizeManualInputs(raw, []string{"/d/a.mp4"}, nil, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exceeds")
}

func TestValidateAndSanitizeManualInputs_RejectsMoreInputsThanFiles(t *testing.T) {
	raw := map[string]string{"/d/a.mp4": "IPX-1", "/d/b.mp4": "IPX-2"}
	_, err := validateAndSanitizeManualInputs(raw, []string{"/d/a.mp4"}, nil, nil) // 2 inputs, 1 file
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exceeds files count")
}

func TestValidateAndSanitizeManualInputs_RejectsKeyNotInFiles(t *testing.T) {
	testCases := []struct {
		name     string
		raw      map[string]string
		files    []string
		wantErr  bool
		contains string
	}{
		{
			name:     "orphan key passes count check but is not in files",
			raw:      map[string]string{"/orphan/path": "IPX-123"},
			files:    []string{"/real/a.mp4", "/real/b.mp4"},
			wantErr:  true,
			contains: "/orphan/path",
		},
		{
			name:    "key in files passes (regression guard)",
			raw:     map[string]string{"/real/a.mp4": "IPX-123"},
			files:   []string{"/real/a.mp4", "/real/b.mp4"},
			wantErr: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := validateAndSanitizeManualInputs(tc.raw, tc.files, nil, nil)
			if tc.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.contains)
				assert.Nil(t, got)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tc.raw, got)
			}
		})
	}
}

// A whitespace-padded URL is trimmed before the scheme/CanHandleURL check, so
// an unhandleable URL with edge whitespace is rejected (400) just like its
// trimmed counterpart — previously the leading space made url.Parse return
// Scheme="" so it took the plain-ID branch and bypassed the check.
func TestValidateAndSanitizeManualInputs_TrimsBeforeURLValidation(t *testing.T) {
	raw := map[string]string{"/d/a.mp4": "  https://no-handler.example.com/v/123  "}
	got, err := validateAndSanitizeManualInputs(raw, []string{"/d/a.mp4"}, nil, nil)
	require.Error(t, err, "whitespace-padded unhandleable URL must be rejected after trim")
	assert.Contains(t, err.Error(), "no enabled scraper can handle URL")
	assert.Nil(t, got)
}

// Empty-after-trim entries are dropped from the sanitized map (not stored as "")
// so the override map carries no no-op entries.
func TestValidateAndSanitizeManualInputs_DropsEmptyAfterTrim(t *testing.T) {
	raw := map[string]string{"/d/a.mp4": "   "}
	got, err := validateAndSanitizeManualInputs(raw, []string{"/d/a.mp4"}, nil, nil)
	require.NoError(t, err)
	_, present := got["/d/a.mp4"]
	assert.False(t, present, "empty-after-trim entry should be dropped, not stored as \"\"")
}

// The "no enabled scraper" 400 error redacts the URL query so a token in the
// echoed URL is not leaked back to the client.
func TestValidateManualURL_RedactsQueryInError(t *testing.T) {
	err := validateManualURL("https://no-handler.example.com/v/123?token=secret", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no enabled scraper can handle URL")
	assert.NotContains(t, err.Error(), "token=secret", "query token must be redacted from the error")
	assert.NotContains(t, err.Error(), "secret")
}

// A malformed URL triggering a url.Parse error must not echo the raw input
// (which may carry a query token) back in the 400.
func TestValidateManualURL_RedactsParseError(t *testing.T) {
	// A control char in the host forces url.Parse to fail while keeping a
	// query-like token; the error must not contain the token.
	err := validateManualURL("https://exa\tmple.com/v/123?token=secret", nil)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "token=secret", "parse error must not echo the raw query token")
}
