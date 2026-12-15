package models

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestActressOrderVersionAndProjection(t *testing.T) {
	movie := &Movie{Credits: []MovieCredit{
		{ID: 1, ActressID: 7, Actress: &Actress{ID: 7, FirstName: "Alice"}, ManualOrder: new(0)},
		{ID: 2, ActressID: 8, Suppressed: true},
		{ID: 3, ActressID: 9, Actress: &Actress{ID: 9, FirstName: "Zoe"}},
	}}
	version := ActressOrderVersion(movie.Credits)
	visible := []MovieCredit{movie.Credits[0], movie.Credits[2]}
	require.Equal(t, version, ActressOrderVersion(visible))
	copy := movie.Clone()
	*copy.Credits[0].ManualOrder = 1
	require.NotEqual(t, version, ActressOrderVersion(copy.Credits))
	require.Equal(t, 0, *movie.Credits[0].ManualOrder)
	copy.Credits[0].ManualOrder = nil
	require.NotEqual(t, version, ActressOrderVersion(copy.Credits))
	ordered, _ := movie.OrderedRenderingCredits("alphabetical_desc")
	require.Equal(t, uint(7), ordered[0].ActressID)
}

func TestActressOrderStableEnglishNames(t *testing.T) {
	cast := []Actress{
		{ID: 1, JapaneseName: "あ"},
		{ID: 2, LastName: "Minami", FirstName: "Yui"},
		{ID: 3, FirstName: "Anna", Translations: []ActressTranslation{{DisplayName: "アンナ"}}},
		{ID: 4, LastName: " minami ", FirstName: "AI"},
		{ID: 5, LastName: "MINAMI", FirstName: "ai"},
		{ID: 6, JapaneseName: "い"},
	}
	for _, tc := range []struct {
		order string
		ids   []uint
	}{
		{"", []uint{1, 2, 3, 4, 5, 6}},
		{"original", []uint{1, 2, 3, 4, 5, 6}},
		{"alphabetical_asc", []uint{3, 4, 5, 2, 1, 6}},
		{"alphabetical_desc", []uint{2, 4, 5, 3, 1, 6}},
	} {
		t.Run(tc.order, func(t *testing.T) {
			ordered := OrderedActresses(cast, tc.order)
			for i, id := range tc.ids {
				require.Equal(t, id, ordered[i].ID)
				if id == 3 {
					require.Equal(t, "アンナ", ordered[i].Translations[0].DisplayName)
				}
			}
			ordered[0].ID = 99
			require.Equal(t, uint(1), cast[0].ID)
		})
	}
}

func TestActressOrderManualProjection(t *testing.T) {
	movie := &Movie{Credits: []MovieCredit{
		{ID: 1, Actress: &Actress{LastName: "Z"}, OrderIndex: 9},
		{ID: 2, Actress: &Actress{LastName: "B"}, ManualOrder: new(1)},
		{ID: 3, Actress: &Actress{LastName: "C"}, ManualOrder: new(0)},
	}}
	movie.SetRenderCredits(append(movie.Credits, MovieCredit{Actress: &Actress{LastName: "A"}}))
	for _, order := range []string{"original", "alphabetical_asc", "alphabetical_desc"} {
		credits, present := movie.OrderedRenderingCredits(order)
		require.True(t, present)
		var names []string
		for _, c := range credits {
			names = append(names, c.Actress.LastName)
		}
		require.Equal(t, []string{"C", "B", "Z", "A"}, names)
		require.Equal(t, 9, credits[2].OrderIndex)
		require.Equal(t, uint(1), movie.Credits[0].ID)
	}
	movie.Credits = []MovieCredit{{ID: 1}, {ID: 2, Actress: &Actress{LastName: "Z"}}}
	credits, _ := movie.OrderedRenderingCredits("alphabetical_desc")
	require.Equal(t, uint(2), credits[0].ID)
}
