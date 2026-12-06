package matcher

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

func TestValidateMultipartInDirectory_SecondPassDoesNotPromoteRestoredEZFile(t *testing.T) {
	m, err := NewMatcher(&Config{RegexEnabled: false})
	require.NoError(t, err)

	files := []models.FileMatchInfo{
		{Name: "FOO-001-A.mp4", Extension: ".mp4", Path: "/media/dir/FOO-001-A.mp4"},
		{Name: "FOO-001-B.mp4", Extension: ".mp4", Path: "/media/dir/FOO-001-B.mp4"},
		{Name: "FOO-001-C.mp4", Extension: ".mp4", Path: "/media/dir/FOO-001-C.mp4"},
		{Name: "FOO-001H.mp4", Extension: ".mp4", Path: "/media/dir/FOO-001H.mp4"},
		{Name: "BAR-001E-4k.mp4", Extension: ".mp4", Path: "/media/dir/BAR-001E-4k.mp4"},
		{Name: "BAR-001E-a-4k.mp4", Extension: ".mp4", Path: "/media/dir/BAR-001E-a-4k.mp4"},
	}

	matched := m.Match(files)
	require.Len(t, matched, 6)

	validated := ValidateMultipartInDirectory(matched)
	require.Len(t, validated, 6)

	byName := make(map[string]MatchResult, len(validated))
	for _, r := range validated {
		byName[r.File.Name] = r
	}

	barE := byName["BAR-001E-4k.mp4"]
	assert.Equal(t, "BAR-001E", barE.ID)
	assert.False(t, barE.IsMultiPart)
	assert.Equal(t, 0, barE.PartNumber)
	assert.Equal(t, "", barE.PartSuffix)
	assert.Equal(t, PatternNone, barE.MultipartPattern)

	barEA := byName["BAR-001E-a-4k.mp4"]
	assert.Equal(t, "BAR-001E", barEA.ID)
	assert.False(t, barEA.IsMultiPart)
	assert.Equal(t, 0, barEA.PartNumber)
	assert.Equal(t, "", barEA.PartSuffix)
}
