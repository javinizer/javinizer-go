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

func copyFMI(m map[string]models.FileMatchInfo) map[string]models.FileMatchInfo {
	out := make(map[string]models.FileMatchInfo, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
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

func TestResolveManualInputOverride_RedactsURLInMovieID(t *testing.T) {
	rawURL := "https://example.com/video?token=secret"
	fmi := map[string]models.FileMatchInfo{"/d/video.mp4": fmiFor("/d/video.mp4", "matcher-id", 1)}
	res := resolveManualInputOverride([]string{"/d/video.mp4"}, map[string]string{"/d/video.mp4": rawURL}, fmi, []string{"/d/video.mp4"})
	assert.Equal(t, rawURL, res.overrides["/d/video.mp4"])
	assert.NotContains(t, fmi["/d/video.mp4"].MovieID, "token=secret")
	assert.NotContains(t, fmi["/d/video.mp4"].MovieID, "secret")
	assert.Equal(t, "https://example.com/video", fmi["/d/video.mp4"].MovieID)
	assert.True(t, fmi["/d/video.mp4"].IsMultiPart)
}

func TestResolveManualInputOverride_CoversDefensiveGuards(t *testing.T) {
	cases := []struct {
		name      string
		submitted []string
		inputs    map[string]string
		fmi       map[string]models.FileMatchInfo
		all       []string
		check     func(*testing.T, map[string]string, map[string]models.FileMatchInfo)
	}{
		{
			"non-submitted skipped", []string{"/d/ABC-001-pt1.mp4"},
			map[string]string{"/d/ABC-001-pt1.mp4": "IPX-999", "/d/unsubmitted.mp4": "IPX-888"},
			map[string]models.FileMatchInfo{"/d/ABC-001-pt1.mp4": fmiFor("/d/ABC-001-pt1.mp4", "ABC-001", 1), "/d/unsubmitted.mp4": fmiFor("/d/unsubmitted.mp4", "ABC-001", 2)},
			[]string{"/d/ABC-001-pt1.mp4", "/d/unsubmitted.mp4"},
			func(t *testing.T, out map[string]string, _ map[string]models.FileMatchInfo) {
				assert.Equal(t, "IPX-999", out["/d/ABC-001-pt1.mp4"])
				assert.Equal(t, "IPX-888", out["/d/unsubmitted.mp4"])
			},
		},
		{
			"missing fileMatchInfo skipped", []string{"/d/missing.mp4"},
			map[string]string{"/d/missing.mp4": "IPX-999"}, map[string]models.FileMatchInfo{}, []string{"/d/missing.mp4"},
			func(t *testing.T, out map[string]string, fmi map[string]models.FileMatchInfo) {
				assert.Equal(t, "IPX-999", out["/d/missing.mp4"])
				assert.NotContains(t, fmi, "/d/missing.mp4")
			},
		},
		{
			"empty MovieID skipped", []string{"/d/empty-id.mp4"},
			map[string]string{"/d/empty-id.mp4": "IPX-999"},
			map[string]models.FileMatchInfo{"/d/empty-id.mp4": {Path: "/d/empty-id.mp4", Name: "empty-id.mp4"}},
			[]string{"/d/empty-id.mp4"},
			func(t *testing.T, out map[string]string, _ map[string]models.FileMatchInfo) {
				assert.Equal(t, "IPX-999", out["/d/empty-id.mp4"])
			},
		},
		{
			"discovered sibling already in result skipped", []string{"/d/ABC-001-pt1.mp4"},
			map[string]string{"/d/ABC-001-pt1.mp4": "IPX-999", "/d/ABC-001-pt2.mp4": "IPX-888"},
			map[string]models.FileMatchInfo{"/d/ABC-001-pt1.mp4": fmiFor("/d/ABC-001-pt1.mp4", "ABC-001", 1), "/d/ABC-001-pt2.mp4": fmiFor("/d/ABC-001-pt2.mp4", "ABC-001", 2)},
			[]string{"/d/ABC-001-pt1.mp4", "/d/ABC-001-pt2.mp4"},
			func(t *testing.T, out map[string]string, _ map[string]models.FileMatchInfo) {
				assert.Equal(t, "IPX-888", out["/d/ABC-001-pt2.mp4"])
			},
		},
		{
			"discovered sibling missing fileMatchInfo skipped", []string{"/d/ABC-001-pt1.mp4"},
			map[string]string{"/d/ABC-001-pt1.mp4": "IPX-999"},
			map[string]models.FileMatchInfo{"/d/ABC-001-pt1.mp4": fmiFor("/d/ABC-001-pt1.mp4", "ABC-001", 1)},
			[]string{"/d/ABC-001-pt1.mp4", "/d/ABC-001-pt2.mp4"},
			func(t *testing.T, out map[string]string, _ map[string]models.FileMatchInfo) {
				assert.NotContains(t, out, "/d/ABC-001-pt2.mp4")
			},
		},
		{
			"whitespace-only skipped", []string{"/d/ABC-001-pt1.mp4"},
			map[string]string{"/d/ABC-001-pt1.mp4": "   "},
			map[string]models.FileMatchInfo{"/d/ABC-001-pt1.mp4": fmiFor("/d/ABC-001-pt1.mp4", "ABC-001", 1)},
			[]string{"/d/ABC-001-pt1.mp4"},
			func(t *testing.T, _ map[string]string, fmi map[string]models.FileMatchInfo) {
				assert.Equal(t, "ABC-001", fmi["/d/ABC-001-pt1.mp4"].MovieID)
				assert.True(t, fmi["/d/ABC-001-pt1.mp4"].IsMultiPart)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := resolveManualInputOverride(tc.submitted, tc.inputs, tc.fmi, tc.all)
			tc.check(t, res.overrides, tc.fmi)
		})
	}
}

func TestResolveManualInputOverride_ExcludesAmbiguousSiblingFromAllFiles(t *testing.T) {
	res := resolveManualInputOverride(
		[]string{"/d/ABC-001-pt1.mp4", "/d/ABC-001-pt2.mp4"},
		map[string]string{"/d/ABC-001-pt1.mp4": "IPX-111", "/d/ABC-001-pt2.mp4": "IPX-222"},
		map[string]models.FileMatchInfo{
			"/d/ABC-001-pt1.mp4": fmiFor("/d/ABC-001-pt1.mp4", "ABC-001", 1),
			"/d/ABC-001-pt2.mp4": fmiFor("/d/ABC-001-pt2.mp4", "ABC-001", 2),
			"/d/ABC-001-pt3.mp4": fmiFor("/d/ABC-001-pt3.mp4", "ABC-001", 3),
		},
		[]string{"/d/ABC-001-pt1.mp4", "/d/ABC-001-pt2.mp4", "/d/ABC-001-pt3.mp4"},
	)
	assert.Contains(t, res.allFiles, "/d/ABC-001-pt1.mp4")
	assert.Contains(t, res.allFiles, "/d/ABC-001-pt2.mp4")
	assert.NotContains(t, res.allFiles, "/d/ABC-001-pt3.mp4")
}

func TestValidateManualInputIDCollisionsCoverage(t *testing.T) {
	defaultM, err := matcher.NewMatcher(&matcher.Config{})
	require.NoError(t, err)
	customM, err := matcher.NewMatcher(&matcher.Config{RegexEnabled: true, RegexPattern: `([A-Z]+-\d+-X)`})
	require.NoError(t, err)
	cases := []struct {
		name    string
		inputs  map[string]string
		files   []string
		m       *matcher.Matcher
		wantErr string
	}{
		{"malformed ignored", map[string]string{"/videos/OTHER-001.mp4": ""}, []string{"/videos/OTHER-001.mp4"}, nil, ""},
		{"duplicate siblings allowed", map[string]string{"/c/OTHER-001.mp4": ""}, []string{"/a/IPX-535.mp4", "/b/IPX-535.mp4", "/c/OTHER-001.mp4"}, defaultM, ""},
		{"multipart single override allowed", map[string]string{"/a/IPX-535.mp4": "IPX-535"}, []string{"/a/IPX-535.mp4", "/b/IPX-535.mp4"}, defaultM, ""},
		{"configured matcher detects collision", map[string]string{"/b/unrelated.mp4": "ABC-123-X"}, []string{"/a/ABC-123-X.mp4", "/b/unrelated.mp4"}, customM, "collides"},
	}
	for _, tc := range cases {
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
	baseFMI := map[string]models.FileMatchInfo{
		"/d/ABC-001-pt1.mp4": fmiFor("/d/ABC-001-pt1.mp4", "ABC-001", 1),
		"/d/ABC-001-pt2.mp4": fmiFor("/d/ABC-001-pt2.mp4", "ABC-001", 2),
	}
	allFiles := []string{"/d/ABC-001-pt1.mp4", "/d/ABC-001-pt2.mp4"}
	wantRes := resolveManualInputOverride(submitted, manual, copyFMI(baseFMI), allFiles).overrides
	require.Equal(t, "IPX-999", wantRes["/d/ABC-001-pt1.mp4"])
	require.Equal(t, "IPX-999", wantRes["/d/ABC-001-pt2.mp4"])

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
				if got := resolveManualInputOverride(submitted, manual, copyFMI(baseFMI), allFiles).overrides; !mapsEqual(got, wantRes) {
					t.Errorf("resolve diverged: %v vs %v", got, wantRes)
					return
				}
				got, gerr := validateAndSanitizeManualInputs(rawInputs, vFiles, nil, nil)
				if gerr != nil || !mapsEqual(got, wantVal) {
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
	cases := []struct {
		name    string
		raw     map[string]string
		files   []string
		m       *matcher.Matcher
		want    map[string]string
		wantErr string
	}{
		{"collision", map[string]string{"/videos/OTHER-001.mp4": "IPX-535"}, []string{"/videos/OTHER-001.mp4", "/videos/IPX-535.mp4"}, m, nil, "collides"},
		{"overlong", map[string]string{"/d/a.mp4": strings.Repeat("x", maxManualInputLen+1)}, []string{"/d/a.mp4"}, nil, nil, "exceeds"},
		{"more inputs than files", map[string]string{"/d/a.mp4": "IPX-1", "/d/b.mp4": "IPX-2"}, []string{"/d/a.mp4"}, nil, nil, "exceeds files count"},
		{"orphan key", map[string]string{"/orphan/path": "IPX-123"}, []string{"/real/a.mp4", "/real/b.mp4"}, nil, nil, "/orphan/path"},
		{"key in files", map[string]string{"/real/a.mp4": "IPX-123"}, []string{"/real/a.mp4", "/real/b.mp4"}, nil, map[string]string{"/real/a.mp4": "IPX-123"}, ""},
		{"trims before URL validation", map[string]string{"/d/a.mp4": "  https://no-handler.example.com/v/123  "}, []string{"/d/a.mp4"}, nil, nil, "no enabled scraper can handle URL"},
		{"drops empty after trim", map[string]string{"/d/a.mp4": "   "}, []string{"/d/a.mp4"}, nil, map[string]string{}, ""},
	}
	for _, tc := range cases {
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
		err := validateManualURL(in, nil)
		require.ErrorContains(t, err, "unsupported URL scheme")
	}
	err := validateManualURL("https://no-handler.example.com/v/123?token=secret", nil)
	require.ErrorContains(t, err, "no enabled scraper can handle URL")
	assert.NotContains(t, err.Error(), "secret")
	err = validateManualURL("https://exa\tmple.com/v/123?token=secret", nil)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "token=secret")
}
