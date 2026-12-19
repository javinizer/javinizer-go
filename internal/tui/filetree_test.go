package tui

import (
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildFileItemsAndAppendDirFiles(t *testing.T) {
	base := t.TempDir()
	sub := filepath.Join(base, "sub")
	nested := filepath.Join(sub, "nested")
	rootB := filepath.Join(base, "b.mp4")
	rootA := filepath.Join(base, "a.mp4")
	subZ := filepath.Join(sub, "z.mp4")
	subA := filepath.Join(sub, "a.mp4")
	outside := filepath.Join(filepath.Dir(base), "outside.mp4")

	dirFiles := map[string][]models.FileMatchInfo{
		base: {
			{Path: rootB, Name: "b.mp4", Size: 20},
			{Path: rootA, Name: "a.mp4", Size: 10},
		},
		sub: {
			{Path: subZ, Name: "z.mp4", Size: 30},
			{Path: filepath.ToSlash(subA), Name: "a.mp4", Size: 40},
		},
	}
	matchMap := map[string]models.FileMatchInfo{
		rootA: {MovieID: "IPX-001"},
		subA:  {MovieID: "IPX-002"},
	}

	items := buildFileItems(base, dirFiles, []string{base, sub, nested, filepath.Dir(outside)}, matchMap)
	require.Len(t, items, 10)

	assert.True(t, items[0].IsDir)
	assert.Equal(t, base, items[0].Path)
	assert.Equal(t, 0, items[0].Depth)

	assert.Equal(t, "a.mp4", items[1].Name)
	assert.Equal(t, 1, items[1].Depth)
	assert.True(t, items[1].Matched)
	assert.Equal(t, "IPX-001", items[1].ID)

	assert.Equal(t, "b.mp4", items[2].Name)
	assert.False(t, items[2].Matched)

	assert.True(t, items[3].IsDir)
	assert.Equal(t, sub, items[3].Path)
	assert.Equal(t, 0, items[3].Depth)

	assert.Equal(t, "a.mp4", items[4].Name)
	assert.Equal(t, 1, items[4].Depth)
	assert.True(t, items[4].Matched)
	assert.Equal(t, "IPX-002", items[4].ID)

	assert.Equal(t, "z.mp4", items[5].Name)
	assert.False(t, items[5].Matched)

	assert.True(t, items[6].IsDir)
	assert.Equal(t, nested, items[6].Path)
	assert.Equal(t, 1, items[6].Depth)

	assert.True(t, items[7].IsDir)
	assert.Equal(t, 0, items[7].Depth)

	assert.Equal(t, "a.mp4", items[8].Name)
	assert.Equal(t, 0, items[8].Depth)
	assert.True(t, items[8].Matched)
	assert.Equal(t, "IPX-001", items[8].ID)

	assert.Equal(t, "b.mp4", items[9].Name)
	assert.Equal(t, 0, items[9].Depth)
	assert.False(t, items[9].Matched)
}
