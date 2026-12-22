package batch

import (
	"maps"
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

func TestResolveManualInputOverride(t *testing.T) {
	rawURL := "https://example.com/video?token=secret"
	urlFMI := map[string]models.FileMatchInfo{"/d/video.mp4": fmiFor("/d/video.mp4", "matcher-id", 1)}
	res := resolveManualInputOverride([]string{"/d/video.mp4"}, map[string]string{"/d/video.mp4": rawURL}, urlFMI, []string{"/d/video.mp4"})
	assert.Equal(t, rawURL, res.overrides["/d/video.mp4"])
	assert.Equal(t, "https://example.com/video", urlFMI["/d/video.mp4"].MovieID)
	assert.True(t, urlFMI["/d/video.mp4"].IsMultiPart)
	assert.NotContains(t, urlFMI["/d/video.mp4"].MovieID, "secret")

	p1, p2, p3 := "/d/ABC-001-pt1.mp4", "/d/ABC-001-pt2.mp4", "/d/ABC-001-pt3.mp4"
	for _, tc := range []struct {
		name, wantID, missing string
		submitted, all        []string
		inputs                map[string]string
		fmi                   map[string]models.FileMatchInfo
	}{
		{"non-submitted", "", "", []string{p1}, []string{p1, "/d/u.mp4"}, map[string]string{p1: "IPX-999", "/d/u.mp4": "IPX-888"}, map[string]models.FileMatchInfo{p1: fmiFor(p1, "ABC-001", 1), "/d/u.mp4": fmiFor("/d/u.mp4", "ABC-001", 2)}},
		{"missing fmi", "", "/d/m.mp4", []string{"/d/m.mp4"}, []string{"/d/m.mp4"}, map[string]string{"/d/m.mp4": "IPX-999"}, map[string]models.FileMatchInfo{}},
		{"empty MovieID", "", "", []string{"/d/e.mp4"}, []string{"/d/e.mp4"}, map[string]string{"/d/e.mp4": "IPX-999"}, map[string]models.FileMatchInfo{"/d/e.mp4": {Path: "/d/e.mp4", Name: "e.mp4"}}},
		{"sibling present", "", "", []string{p1}, []string{p1, p2}, map[string]string{p1: "IPX-999", p2: "IPX-888"}, map[string]models.FileMatchInfo{p1: fmiFor(p1, "ABC-001", 1), p2: fmiFor(p2, "ABC-001", 2)}},
		{"sibling missing fmi", "", p2, []string{p1}, []string{p1, p2}, map[string]string{p1: "IPX-999"}, map[string]models.FileMatchInfo{p1: fmiFor(p1, "ABC-001", 1)}},
		{"whitespace skipped", "ABC-001", "", []string{p1}, []string{p1}, map[string]string{p1: "   "}, map[string]models.FileMatchInfo{p1: fmiFor(p1, "ABC-001", 1)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := resolveManualInputOverride(tc.submitted, tc.inputs, tc.fmi, tc.all)
			assert.Equal(t, tc.inputs, out.overrides)
			if tc.wantID != "" {
				assert.True(t, tc.fmi[p1].MovieID == tc.wantID && tc.fmi[p1].IsMultiPart)
			}
			if tc.missing != "" {
				assert.NotContains(t, tc.fmi, tc.missing)
			}
		})
	}
	res = resolveManualInputOverride([]string{p1, p2}, map[string]string{p1: "IPX-111", p2: "IPX-222"}, map[string]models.FileMatchInfo{p1: fmiFor(p1, "ABC-001", 1), p2: fmiFor(p2, "ABC-001", 2), p3: fmiFor(p3, "ABC-001", 3)}, []string{p1, p2, p3})
	assert.True(t, len(res.allFiles) == 2 && res.allFiles[0] == p1 && res.allFiles[1] == p2)
}

func TestManualInputValidationAndConcurrency(t *testing.T) {
	defaultM, err := matcher.NewMatcher(&matcher.Config{})
	require.NoError(t, err)
	customM, err := matcher.NewMatcher(&matcher.Config{RegexEnabled: true, RegexPattern: `([A-Z]+-\d+-X)`})
	require.NoError(t, err)
	for _, tc := range []struct {
		name, wantErr string
		inputs        map[string]string
		files         []string
		m             *matcher.Matcher
	}{
		{"malformed ignored", "", map[string]string{"/videos/OTHER-001.mp4": ""}, []string{"/videos/OTHER-001.mp4"}, nil},
		{"duplicate siblings", "", map[string]string{"/c/OTHER-001.mp4": ""}, []string{"/a/IPX-535.mp4", "/b/IPX-535.mp4", "/c/OTHER-001.mp4"}, defaultM},
		{"multipart single", "", map[string]string{"/a/IPX-535.mp4": "IPX-535"}, []string{"/a/IPX-535.mp4", "/b/IPX-535.mp4"}, defaultM},
		{"custom collision", "collides", map[string]string{"/b/unrelated.mp4": "ABC-123-X"}, []string{"/a/ABC-123-X.mp4", "/b/unrelated.mp4"}, customM},
	} {
		var err error
		if tc.m == nil {
			err = validateManualInputIDCollisions(tc.inputs, nil, tc.files, nil)
		} else {
			err = validateManualInputIDCollisions(tc.inputs, nil, tc.files, tc.m)
		}
		if tc.wantErr == "" {
			require.NoError(t, err, tc.name)
		} else {
			require.ErrorContains(t, err, tc.wantErr, tc.name)
		}
	}

	assert.Equal(t, "IPX123", sanitizeManualInput("IPX\u200B123\u200D\t\n\r\x00\uFEFF"))
	assert.Equal(t, "  IPX-123  ", sanitizeManualInput("  IPX-123  "))
	for _, tc := range []struct {
		name, wantErr string
		raw, want     map[string]string
		files         []string
		m             *matcher.Matcher
	}{
		{"collision", "collides", map[string]string{"/videos/OTHER-001.mp4": "IPX-535"}, nil, []string{"/videos/OTHER-001.mp4", "/videos/IPX-535.mp4"}, defaultM},
		{"overlong", "exceeds", map[string]string{"/d/a.mp4": strings.Repeat("x", maxManualInputLen+1)}, nil, []string{"/d/a.mp4"}, nil},
		{"too many", "exceeds files count", map[string]string{"/d/a.mp4": "IPX-1", "/d/b.mp4": "IPX-2"}, nil, []string{"/d/a.mp4"}, nil},
		{"orphan", "/orphan/path", map[string]string{"/orphan/path": "IPX-123"}, nil, []string{"/real/a.mp4", "/real/b.mp4"}, nil},
		{"valid", "", map[string]string{"/real/a.mp4": "IPX-123"}, map[string]string{"/real/a.mp4": "IPX-123"}, []string{"/real/a.mp4", "/real/b.mp4"}, nil},
		{"trim URL", "no enabled scraper can handle URL", map[string]string{"/d/a.mp4": "  https://no-handler.example.com/v/123  "}, nil, []string{"/d/a.mp4"}, nil},
		{"drop empty", "", map[string]string{"/d/a.mp4": "   "}, map[string]string{}, []string{"/d/a.mp4"}, nil},
	} {
		var got map[string]string
		var err error
		if tc.m == nil {
			got, err = validateAndSanitizeManualInputs(tc.raw, tc.files, nil, nil)
		} else {
			got, err = validateAndSanitizeManualInputs(tc.raw, tc.files, nil, tc.m)
		}
		if tc.wantErr != "" {
			require.True(t, err != nil && strings.Contains(err.Error(), tc.wantErr) && got == nil, tc.name)
		} else {
			require.NoError(t, err, tc.name)
			assert.Equal(t, tc.want, got, tc.name)
		}
	}

	for _, in := range []string{"file:///etc/passwd", "javascript:alert(1)", "ftp://example.com", "gopher://x"} {
		require.ErrorContains(t, validateManualURL(in, nil), "unsupported URL scheme")
	}
	for _, tc := range []struct{ raw, sub string }{
		{"https://no-handler.example.com/v/123?token=secret", "no enabled scraper can handle URL"},
		{"https://exa\tmple.com/v/123?token=secret", ""},
	} {
		err := validateManualURL(tc.raw, nil)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "secret")
		if tc.sub != "" {
			assert.Contains(t, err.Error(), tc.sub)
		}
	}

	submitted, manual, allFiles := []string{"/d/ABC-001-pt1.mp4"}, map[string]string{"/d/ABC-001-pt1.mp4": "IPX-999"}, []string{"/d/ABC-001-pt1.mp4", "/d/ABC-001-pt2.mp4"}
	baseFMI := map[string]models.FileMatchInfo{allFiles[0]: fmiFor(allFiles[0], "ABC-001", 1), allFiles[1]: fmiFor(allFiles[1], "ABC-001", 2)}
	wantRes := resolveManualInputOverride(submitted, manual, maps.Clone(baseFMI), allFiles).overrides
	vFiles, rawInputs := []string{allFiles[0], allFiles[1], "/b/SSIS-002.mp4"}, map[string]string{allFiles[0]: "  IPX-999  ", "/b/SSIS-002.mp4": "SSIS-002"}
	wantVal, err := validateAndSanitizeManualInputs(rawInputs, vFiles, nil, nil)
	require.NoError(t, err)
	var wg sync.WaitGroup
	wg.Add(32)
	for range 32 {
		go func() {
			defer wg.Done()
			for range 200 {
				if !maps.Equal(resolveManualInputOverride(submitted, manual, maps.Clone(baseFMI), allFiles).overrides, wantRes) {
					t.Error("resolve diverged")
					return
				}
				if got, gerr := validateAndSanitizeManualInputs(rawInputs, vFiles, nil, nil); gerr != nil || !maps.Equal(got, wantVal) {
					t.Errorf("validate failed/diverged: %v %v", got, gerr)
					return
				}
			}
		}()
	}
	wg.Wait()
	assert.Equal(t, map[string]string{allFiles[0]: "IPX-999"}, manual)
}
