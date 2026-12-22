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

func TestResolveManualInputOverride_RedactsURLInMovieID(t *testing.T) {
	rawURL := "https://example.com/video?token=secret"
	fmi := map[string]models.FileMatchInfo{"/d/video.mp4": fmiFor("/d/video.mp4", "matcher-id", 1)}
	res := resolveManualInputOverride([]string{"/d/video.mp4"}, map[string]string{"/d/video.mp4": rawURL}, fmi, []string{"/d/video.mp4"})
	assert.Equal(t, rawURL, res.overrides["/d/video.mp4"])
	assert.Equal(t, "https://example.com/video", fmi["/d/video.mp4"].MovieID)
	assert.True(t, fmi["/d/video.mp4"].IsMultiPart)
	assert.NotContains(t, fmi["/d/video.mp4"].MovieID, "secret")
}

func TestResolveManualInputOverride_CoversDefensiveGuards(t *testing.T) {
	p1, p2 := "/d/ABC-001-pt1.mp4", "/d/ABC-001-pt2.mp4"
	for _, tc := range []struct {
		name      string
		submitted []string
		inputs    map[string]string
		fmi       map[string]models.FileMatchInfo
		all       []string
		wantOut   map[string]string
		wantID    string
		missing   string
	}{
		{"non-submitted skipped", []string{p1}, map[string]string{p1: "IPX-999", "/d/u.mp4": "IPX-888"}, map[string]models.FileMatchInfo{p1: fmiFor(p1, "ABC-001", 1), "/d/u.mp4": fmiFor("/d/u.mp4", "ABC-001", 2)}, []string{p1, "/d/u.mp4"}, map[string]string{p1: "IPX-999", "/d/u.mp4": "IPX-888"}, "", ""},
		{"missing fileMatchInfo skipped", []string{"/d/m.mp4"}, map[string]string{"/d/m.mp4": "IPX-999"}, map[string]models.FileMatchInfo{}, []string{"/d/m.mp4"}, map[string]string{"/d/m.mp4": "IPX-999"}, "", "/d/m.mp4"},
		{"empty MovieID skipped", []string{"/d/e.mp4"}, map[string]string{"/d/e.mp4": "IPX-999"}, map[string]models.FileMatchInfo{"/d/e.mp4": {Path: "/d/e.mp4", Name: "e.mp4"}}, []string{"/d/e.mp4"}, map[string]string{"/d/e.mp4": "IPX-999"}, "", ""},
		{"sibling already in result", []string{p1}, map[string]string{p1: "IPX-999", p2: "IPX-888"}, map[string]models.FileMatchInfo{p1: fmiFor(p1, "ABC-001", 1), p2: fmiFor(p2, "ABC-001", 2)}, []string{p1, p2}, map[string]string{p1: "IPX-999", p2: "IPX-888"}, "", ""},
		{"sibling missing fmi", []string{p1}, map[string]string{p1: "IPX-999"}, map[string]models.FileMatchInfo{p1: fmiFor(p1, "ABC-001", 1)}, []string{p1, p2}, map[string]string{p1: "IPX-999"}, "", p2},
		{"whitespace skipped", []string{p1}, map[string]string{p1: "   "}, map[string]models.FileMatchInfo{p1: fmiFor(p1, "ABC-001", 1)}, []string{p1}, map[string]string{p1: "   "}, "ABC-001", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := resolveManualInputOverride(tc.submitted, tc.inputs, tc.fmi, tc.all)
			assert.Equal(t, tc.wantOut, res.overrides)
			if tc.wantID != "" {
				assert.Equal(t, tc.wantID, tc.fmi[p1].MovieID)
				assert.True(t, tc.fmi[p1].IsMultiPart)
			}
			if tc.missing != "" {
				assert.NotContains(t, tc.fmi, tc.missing)
			}
		})
	}
	res := resolveManualInputOverride(
		[]string{p1, p2}, map[string]string{p1: "IPX-111", p2: "IPX-222"},
		map[string]models.FileMatchInfo{p1: fmiFor(p1, "ABC-001", 1), p2: fmiFor(p2, "ABC-001", 2), "/d/ABC-001-pt3.mp4": fmiFor("/d/ABC-001-pt3.mp4", "ABC-001", 3)},
		[]string{p1, p2, "/d/ABC-001-pt3.mp4"},
	)
	assert.Contains(t, res.allFiles, p1)
	assert.Contains(t, res.allFiles, p2)
	assert.NotContains(t, res.allFiles, "/d/ABC-001-pt3.mp4")
}

func TestValidateManualInputIDCollisionsCoverage(t *testing.T) {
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
		{"duplicate siblings allowed", "", map[string]string{"/c/OTHER-001.mp4": ""}, []string{"/a/IPX-535.mp4", "/b/IPX-535.mp4", "/c/OTHER-001.mp4"}, defaultM},
		{"multipart single override allowed", "", map[string]string{"/a/IPX-535.mp4": "IPX-535"}, []string{"/a/IPX-535.mp4", "/b/IPX-535.mp4"}, defaultM},
		{"configured matcher detects collision", "collides", map[string]string{"/b/unrelated.mp4": "ABC-123-X"}, []string{"/a/ABC-123-X.mp4", "/b/unrelated.mp4"}, customM},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			if tc.m == nil {
				err = validateManualInputIDCollisions(tc.inputs, nil, tc.files, nil)
			} else {
				err = validateManualInputIDCollisions(tc.inputs, nil, tc.files, tc.m)
			}
			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantErr)
			}
		})
	}
}

func TestManualInput_ConcurrentReadSafety(t *testing.T) {
	t.Parallel()
	submitted := []string{"/d/ABC-001-pt1.mp4"}
	manual := map[string]string{"/d/ABC-001-pt1.mp4": "IPX-999"}
	baseFMI := map[string]models.FileMatchInfo{"/d/ABC-001-pt1.mp4": fmiFor("/d/ABC-001-pt1.mp4", "ABC-001", 1), "/d/ABC-001-pt2.mp4": fmiFor("/d/ABC-001-pt2.mp4", "ABC-001", 2)}
	allFiles := []string{"/d/ABC-001-pt1.mp4", "/d/ABC-001-pt2.mp4"}
	wantRes := resolveManualInputOverride(submitted, manual, maps.Clone(baseFMI), allFiles).overrides
	require.Equal(t, map[string]string{"/d/ABC-001-pt1.mp4": "IPX-999", "/d/ABC-001-pt2.mp4": "IPX-999"}, wantRes)
	vFiles := []string{"/d/ABC-001-pt1.mp4", "/d/ABC-001-pt2.mp4", "/b/SSIS-002.mp4"}
	rawInputs := map[string]string{"/d/ABC-001-pt1.mp4": "  IPX-999  ", "/b/SSIS-002.mp4": "SSIS-002"}
	wantVal, err := validateAndSanitizeManualInputs(rawInputs, vFiles, nil, nil)
	require.NoError(t, err)
	require.Len(t, wantVal, 2)

	var wg sync.WaitGroup
	wg.Add(32)
	for g := 0; g < 32; g++ {
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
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
	assert.Equal(t, map[string]string{"/d/ABC-001-pt1.mp4": "IPX-999"}, manual)
}

func TestSanitizeAndValidateManualInputs(t *testing.T) {
	assert.Equal(t, "IPX123", sanitizeManualInput("IPX\u200B123\u200D\t\n\r\x00\uFEFF"))
	assert.Equal(t, "  IPX-123  ", sanitizeManualInput("  IPX-123  "))

	m, err := matcher.NewMatcher(&matcher.Config{})
	require.NoError(t, err)
	for _, tc := range []struct {
		name, wantErr string
		raw           map[string]string
		files         []string
		m             *matcher.Matcher
		want          map[string]string
	}{
		{"collision", "collides", map[string]string{"/videos/OTHER-001.mp4": "IPX-535"}, []string{"/videos/OTHER-001.mp4", "/videos/IPX-535.mp4"}, m, nil},
		{"overlong", "exceeds", map[string]string{"/d/a.mp4": strings.Repeat("x", maxManualInputLen+1)}, []string{"/d/a.mp4"}, nil, nil},
		{"more inputs than files", "exceeds files count", map[string]string{"/d/a.mp4": "IPX-1", "/d/b.mp4": "IPX-2"}, []string{"/d/a.mp4"}, nil, nil},
		{"orphan key", "/orphan/path", map[string]string{"/orphan/path": "IPX-123"}, []string{"/real/a.mp4", "/real/b.mp4"}, nil, nil},
		{"key in files", "", map[string]string{"/real/a.mp4": "IPX-123"}, []string{"/real/a.mp4", "/real/b.mp4"}, nil, map[string]string{"/real/a.mp4": "IPX-123"}},
		{"trims before URL validation", "no enabled scraper can handle URL", map[string]string{"/d/a.mp4": "  https://no-handler.example.com/v/123  "}, []string{"/d/a.mp4"}, nil, nil},
		{"drops empty after trim", "", map[string]string{"/d/a.mp4": "   "}, []string{"/d/a.mp4"}, nil, map[string]string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got map[string]string
			var err error
			if tc.m == nil {
				got, err = validateAndSanitizeManualInputs(tc.raw, tc.files, nil, nil)
			} else {
				got, err = validateAndSanitizeManualInputs(tc.raw, tc.files, nil, tc.m)
			}
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				assert.Nil(t, got)
				return
			}
			require.NoError(t, err)
			if len(tc.want) == 0 {
				assert.Empty(t, got)
			} else {
				assert.Equal(t, tc.want, got)
			}
		})
	}
}

func TestValidateManualURL(t *testing.T) {
	for _, in := range []string{"file:///etc/passwd", "javascript:alert(1)", "ftp://example.com", "gopher://x"} {
		require.ErrorContains(t, validateManualURL(in, nil), "unsupported URL scheme")
	}
	err := validateManualURL("https://no-handler.example.com/v/123?token=secret", nil)
	require.ErrorContains(t, err, "no enabled scraper can handle URL")
	assert.NotContains(t, err.Error(), "secret")
	err = validateManualURL("https://exa\tmple.com/v/123?token=secret", nil)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "token=secret")
}
