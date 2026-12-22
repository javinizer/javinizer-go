package version

import (
	"runtime/debug"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestVersion(t *testing.T) {
	origV, origC, origD := Version, Commit, BuildDate
	t.Cleanup(func() { Version, Commit, BuildDate = origV, origC, origD })

	Version, Commit, BuildDate = "1.2.3", "abc123", "2024-01-15"
	assert.Equal(t, "1.2.3", Short())
	for _, s := range []string{"javinizer", "1.2.3", "abc123", "2024-01-15", "go"} {
		assert.Contains(t, Info(), s)
	}
	assert.True(t, strings.HasPrefix(goVersion, "go"))

	for _, tc := range []struct {
		v, c, d             string
		info                *debug.BuildInfo
		wantV, wantC, wantD string
	}{
		{"dev", "unknown", "unknown", nil, "dev", "unknown", "unknown"},
		{"v1.2.3", "abc123", "2026-01-02", nil, "v1.2.3", "abc123", "2026-01-02"},
		{
			"dev", "unknown", "unknown",
			&debug.BuildInfo{Main: debug.Module{Version: "v1.2.3"}, Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "abcdef1234567890"}, {Key: "vcs.time", Value: "2026-02-23T00:00:00Z"}}},
			"v1.2.3", "abcdef1234567890", "2026-02-23T00:00:00Z",
		},
		{
			"v9.9.9", "deadbee", "2025-01-01",
			&debug.BuildInfo{Main: debug.Module{Version: "v1.2.3"}, Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "abcdef1234567890"}, {Key: "vcs.time", Value: "2026-02-23T00:00:00Z"}}},
			"v9.9.9", "deadbee", "2025-01-01",
		},
		{
			"dev", "unknown", "unknown",
			&debug.BuildInfo{Main: debug.Module{Version: "(devel)"}, Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "abcdef1234567890"}, {Key: "vcs.modified", Value: "true"}}},
			"dev", "abcdef1234567890-dirty", "unknown",
		},
		{"dev", "unknown", "unknown", &debug.BuildInfo{Main: debug.Module{Version: "v0.0.0-20260101120000-abcdef123456"}}, "dev", "unknown", "unknown"},
	} {
		Version, Commit, BuildDate = tc.v, tc.c, tc.d
		applyBuildInfo(tc.info)
		assert.Equal(t, tc.wantV, Version)
		assert.Equal(t, tc.wantC, Commit)
		assert.Equal(t, tc.wantD, BuildDate)
	}

	for _, tc := range []struct{ v, c, want string }{
		{"dev", "abcdef1234567890", "v0.0.0-abcdef123456"},
		{"dev", "abcdef1234567890-dirty", "v0.0.0-abcdef123456-dirty"},
		{"v9.9.9", "abcdef1234567890", "v9.9.9"},
		{"dev", "unknown", "v0.0.0"},
	} {
		Version, Commit = tc.v, tc.c
		applyDevVersion()
		assert.Equal(t, tc.want, Version)
	}

	for _, tc := range []struct {
		v    string
		want bool
	}{
		{"v0.0.0-20260101120000-abcdef123456", true},
		{"v1.2.3+dirty", true},
		{"v1.2.3", false},
		{"(devel)", false},
	} {
		assert.Equal(t, tc.want, isPseudoVersion(tc.v))
	}
}
