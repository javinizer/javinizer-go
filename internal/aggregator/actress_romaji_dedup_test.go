package aggregator

import (
	"fmt"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/require"
)

// Romaji-only sources (JavLibrary in English) credit an actress without a
// Japanese name, so her name key differs from the Japanese-keyed credit of
// the same person from another source. The movie must still list her once.
func TestAggregateMergesRomajiOnlyActressCredit(t *testing.T) {
	type credit struct {
		source  string
		actress models.ActressInfo
	}
	r18dev := models.ActressInfo{DMMID: 1, FirstName: "Kana", LastName: "Momonogi", JapaneseName: "桃乃木かな", ThumbURL: "r18.jpg"}
	romaji := models.ActressInfo{FirstName: "Momonogi", LastName: "Kana"}
	merged := models.Actress{DMMID: 1, FirstName: "Kana", LastName: "Momonogi", JapaneseName: "桃乃木かな", ThumbURL: "r18.jpg"}

	for _, tc := range []struct {
		name    string
		credits []credit // in priority order
		want    []models.Actress
	}{
		{
			name:    "japanese-named source first",
			credits: []credit{{"r18dev", r18dev}, {"javlibrary", romaji}},
			want:    []models.Actress{merged},
		},
		{
			name:    "romaji-only source first",
			credits: []credit{{"javlibrary", romaji}, {"r18dev", r18dev}},
			want:    []models.Actress{{DMMID: 1, FirstName: "Momonogi", LastName: "Kana", JapaneseName: "桃乃木かな", ThumbURL: "r18.jpg"}},
		},
		{
			name:    "two romaji-only sources in opposite name order",
			credits: []credit{{"javlibrary", romaji}, {"dmm", models.ActressInfo{FirstName: "Kana", LastName: "Momonogi"}}},
			want:    []models.Actress{{FirstName: "Momonogi", LastName: "Kana"}},
		},
		{
			name: "japanese name learned through a romaji match finds a later japanese-only credit",
			credits: []credit{
				{"javlibrary", romaji},
				{"javdb", models.ActressInfo{FirstName: "Kana", LastName: "Momonogi", JapaneseName: "桃乃木かな"}},
				{"javbus", models.ActressInfo{JapaneseName: "桃乃木かな"}},
			},
			want: []models.Actress{{FirstName: "Momonogi", LastName: "Kana", JapaneseName: "桃乃木かな"}},
		},
		{
			name:    "single name is not enough to merge",
			credits: []credit{{"r18dev", r18dev}, {"javlibrary", models.ActressInfo{FirstName: "Kana"}}},
			want:    []models.Actress{merged, {FirstName: "Kana"}},
		},
		{
			name:    "partial name match is not enough to merge",
			credits: []credit{{"r18dev", r18dev}, {"javlibrary", models.ActressInfo{FirstName: "Momonogi", LastName: "Kanako"}}},
			want:    []models.Actress{merged, {FirstName: "Momonogi", LastName: "Kanako"}},
		},
		{
			name:    "different japanese names keep same-romaji actresses apart",
			credits: []credit{{"r18dev", r18dev}, {"javdb", models.ActressInfo{FirstName: "Kana", LastName: "Momonogi", JapaneseName: "桃野木佳奈"}}},
			want:    []models.Actress{merged, {FirstName: "Kana", LastName: "Momonogi", JapaneseName: "桃野木佳奈"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			priority := make([]string, 0, len(tc.credits))
			inputs := make([]*models.ScraperResult, 0, len(tc.credits))
			for _, c := range tc.credits {
				priority = append(priority, c.source)
				inputs = append(inputs, &models.ScraperResult{Source: c.source, ID: "IPX-001", Title: "T", Actresses: []models.ActressInfo{c.actress}})
			}
			agg := New(ConfigFromAppConfig(&config.Config{Scrapers: config.ScrapersConfig{Priority: priority}}), nil, nil, nil)

			movie, _, err := agg.Aggregate(inputs)
			require.NoError(t, err)

			require.Equal(t, creditedNames(tc.want), creditedNames(movie.Actresses))
		})
	}
}

// creditedNames renders the fields a user sees for each credited actress.
func creditedNames(actresses []models.Actress) []string {
	out := make([]string, len(actresses))
	for i, a := range actresses {
		out[i] = fmt.Sprintf("dmmid=%d first=%s last=%s ja=%s thumb=%s", a.DMMID, a.FirstName, a.LastName, a.JapaneseName, a.ThumbURL)
	}
	return out
}
