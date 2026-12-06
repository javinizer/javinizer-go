package aggregator

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

func TestActressMerger_DeterministicOrdering(t *testing.T) {
	merger := newActressMerger()
	sources := []actressSource{
		{
			Source: "dmm",
			Actresses: []models.ActressInfo{
				{DMMID: 101, JapaneseName: "女優A"},
				{DMMID: 102, JapaneseName: "女優B"},
				{DMMID: 103, JapaneseName: "女優C"},
				{JapaneseName: "無ID女優1"},
				{JapaneseName: "無ID女優2"},
			},
		},
		{
			Source: "r18dev",
			Actresses: []models.ActressInfo{
				{JapaneseName: "女優B", FirstName: "Bee", LastName: "Actress"},
				{JapaneseName: "無ID女優3"},
			},
		},
	}

	want := []string{"女優A", "女優B", "女優C", "無ID女優1", "無ID女優2", "無ID女優3"}
	for i := 0; i < 50; i++ {
		got := merger.Merge(sources, actressMergeOptions{})
		require.Len(t, got, len(want))
		names := make([]string, len(got))
		for j, a := range got {
			names[j] = a.JapaneseName
		}
		assert.Equal(t, want, names)
		assert.Equal(t, "Bee", got[1].FirstName)
	}
}

func TestAssignGenres_DeduplicatesAndSkipsEmptyReplacements(t *testing.T) {
	meta := &MetadataConfig{
		GenreReplacement: genreReplacementConfigView{Enabled: true},
	}
	gp := NewGenreProcessor(meta, nil)
	gp.cache = map[string]string{
		"Big Tits": "Busty",
		"Huge":     "   ",
	}
	agg := New(&Config{
		ScrapersPriority: []string{"dmm"},
		Metadata:         meta,
	}, gp, nil, nil)

	results := []*models.ScraperResult{
		{
			Source: "dmm",
			ID:     "IPX-123",
			Title:  "Title",
			Genres: []string{"Big Tits", "Busty", "busty", "Huge", "Drama"},
		},
	}

	movie, _, err := agg.Aggregate(results)
	require.NoError(t, err)
	require.Len(t, movie.Genres, 2)
	assert.Equal(t, "Busty", movie.Genres[0].Name)
	assert.Equal(t, "Drama", movie.Genres[1].Name)
}

func TestAliasResolver_ResolvesMononymRomanizedActresses(t *testing.T) {
	cfg := &MetadataConfig{
		ActressDatabase: actressDatabaseConfigView{
			Enabled:      true,
			ConvertAlias: true,
		},
	}
	resolver := NewAliasResolver(cfg, nil)
	resolver.cache[models.NormalizeActressNameKey("RION")] = "Anzai Rara"
	resolver.cache[models.NormalizeActressNameKey("JULIA")] = "JULIA_CANON"

	a1 := &models.Actress{FirstName: "RION"}
	resolver.Resolve(a1)
	assert.Equal(t, "Anzai", a1.LastName)
	assert.Equal(t, "Rara", a1.FirstName)
	assert.Equal(t, "Anzai Rara", resolver.CanonicalName("", "RION", ""))

	a2 := &models.Actress{LastName: "JULIA"}
	resolver.Resolve(a2)
	assert.Equal(t, "JULIA_CANON", a2.JapaneseName)
	assert.Equal(t, "JULIA_CANON", resolver.CanonicalName("", "", "JULIA"))
}
