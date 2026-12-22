package nfo

import (
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseNFO_Fixtures(t *testing.T) {
	t.Run("complete", func(t *testing.T) {
		res, err := ParseNFO(afero.NewOsFs(), "../../testdata/nfo/complete.nfo")
		require.NoError(t, err)
		require.NotNil(t, res)
		require.NotNil(t, res.Movie)
		m := res.Movie
		assert.Equal(t, []any{
			"Complete Test Movie", "完全なテスト映画", "Complete Test Movie", "IPX-123", "IPX-123",
			"This is a complete test movie with all metadata fields populated for comprehensive testing.",
			120, 2024, 8.5, 1250, "Test Director", "Test Maker", "Test Label", "Test Series",
			"https://example.com/poster.jpg", "https://example.com/trailer.mp4", "IPX-123-original.mp4",
		}, []any{
			m.Title, m.OriginalTitle, res.NFOTitle, m.ID, m.ContentID, m.Description,
			m.Runtime, m.ReleaseYear, m.RatingScore, m.RatingVotes, m.Director, m.Maker, m.Label, m.Series,
			m.Poster.CoverURL, m.TrailerURL, m.OriginalFileName,
		})
		require.NotNil(t, m.ReleaseDate)
		assert.Equal(t, time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC), m.ReleaseDate.UTC())
		require.Len(t, m.Actresses, 2)
		assert.Equal(t, []string{"Yui", "Hatano", "波多野結衣", "https://example.com/actress1.jpg"}, []string{m.Actresses[0].FirstName, m.Actresses[0].LastName, m.Actresses[0].JapaneseName, m.Actresses[0].ThumbURL})
		assert.Equal(t, []string{"Ai", "Sayama", "佐山愛"}, []string{m.Actresses[1].FirstName, m.Actresses[1].LastName, m.Actresses[1].JapaneseName})
		require.Len(t, m.Genres, 3)
		for _, g := range []string{"Drama", "Romance", "Comedy"} {
			assert.Contains(t, []string{m.Genres[0].Name, m.Genres[1].Name, m.Genres[2].Name}, g)
		}
		require.Len(t, m.Screenshots, 3)
		assert.Contains(t, m.Screenshots, "https://example.com/screenshot1.jpg")
	})

	t.Run("not found", func(t *testing.T) {
		res, err := ParseNFO(afero.NewOsFs(), "../../testdata/nfo/nonexistent.nfo")
		assert.ErrorContains(t, err, "failed to read NFO file")
		assert.Nil(t, res)
	})

	t.Run("empty fields", func(t *testing.T) {
		res, err := ParseNFO(afero.NewOsFs(), "../../testdata/nfo/empty_fields.nfo")
		require.NoError(t, err)
		require.NotNil(t, res)
		m := res.Movie
		assert.Equal(t, []string{"Movie With Empty Fields", "IPX-456", "", "", ""}, []string{m.Title, m.ID, m.Description, m.Director, m.Maker})
		require.NotNil(t, m.ReleaseDate)
		assert.Equal(t, []any{2024, time.Month(6)}, []any{m.ReleaseDate.Year(), m.ReleaseDate.Month()})
	})
}

func TestNFOToMovie_RatingExtraction_NoDefault(t *testing.T) {
	movie, warnings := nfoToMovie(&Movie{Title: "Test Movie", Ratings: ratings{Rating: []rating{
		{Name: "imdb", Max: 10, Value: 7.5, Votes: 100}, {Name: "themoviedb", Max: 10, Value: 8.0, Votes: 200},
	}}})
	assert.Empty(t, warnings)
	assert.Equal(t, []any{7.5, 100}, []any{movie.RatingScore, movie.RatingVotes})
}

func TestParseDate(t *testing.T) {
	parsed, err := parseDate("2024-01-15T10:30:00Z")
	require.NoError(t, err)
	assert.Equal(t, 2024, parsed.Year())
	_, err = parseDate("")
	assert.Error(t, err)
}

func TestParseActorToActress_EdgeCases(t *testing.T) {
	for _, tt := range []struct {
		name, first, last, japan string
		in                       actor
	}{
		{"jp name with rom alt", "Suzumori", "Remu", "涼森れむ", actor{Name: "涼森れむ", AltName: "Suzumori Remu", Role: "Actress"}},
		{"rom name with jp role", "Yui", "Hatano", "波多野結衣", actor{Name: "Yui Hatano", Role: "波多野結衣"}},
		{"rom name and alt with jp role", "Hatano", "Yui", "波多野結衣", actor{Name: "Yui Hatano", AltName: "Hatano Yui", Role: "波多野結衣"}},
		{"jp name only", "", "", "涼森れむ", actor{Name: "涼森れむ"}},
		{"rom name only", "Yui", "Hatano", "", actor{Name: "Yui Hatano"}},
		{"jp name alt rom role jp", "Remu", "Suzumori", "涼森 れむ", actor{Name: "涼森れむ", AltName: "Remu Suzumori", Role: "涼森 れむ"}},
		{"rom name trailing space", "Yui", "Hatano", "波多野結衣", actor{Name: "Yui Hatano ", Role: "波多野結衣"}},
		{"single rom name", "Madonna", "", "マドンナ", actor{Name: "Madonna", Role: "マドンナ"}},
		{"reverse rom name jp alt", "Yui", "Hatano", "波多野結衣", actor{Name: "Yui Hatano", AltName: "波多野結衣"}},
		{"reverse with jp role priority", "Remu", "Suzumori", "涼森 れむ", actor{Name: "Remu Suzumori", AltName: "涼森れむ", Role: "涼森 れむ"}},
		{"both jp prefers alt", "", "", "涼森 れむ", actor{Name: "涼森れむ", AltName: "涼森 れむ"}},
		{"both rom prefers alt", "Hatano", "Yui", "", actor{Name: "Yui Hatano", AltName: "Hatano Yui"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := parseActorToActress(tt.in)
			assert.Equal(t, []string{tt.first, tt.last, tt.japan}, []string{a.FirstName, a.LastName, a.JapaneseName})
		})
	}
}

func TestStripCodePrefixPreservesUnprefixedTitles(t *testing.T) {
	for _, tc := range []struct{ name, title, movieID, want string }{
		{"empty ID", "  手書きの題名！  ", "", "手書きの題名！"},
		{"different ID", "  [OTHER-002] Imported title!  ", "ABC-001", "[OTHER-002] Imported title!"},
		{"plain title", "  A manually edited title.  ", "ABC-001", "A manually edited title."},
		{"bracketed prefix control", "  [abc-001] 題名  ", "ABC-001", "題名"},
		{"bare prefix control", "  ABC-001 - Imported title  ", "abc-001", "Imported title"},
	} {
		t.Run(tc.name, func(t *testing.T) { require.Equal(t, tc.want, stripCodePrefix(tc.title, tc.movieID)) })
	}
}
