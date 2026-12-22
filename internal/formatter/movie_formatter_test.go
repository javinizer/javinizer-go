package formatter

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func renderMovie(m *models.Movie, r []*models.ScraperResult) string {
	var buf bytes.Buffer
	WriteMovie(&buf, m, r)
	return buf.String()
}

func TestWriteMovie(t *testing.T) {
	rd := time.Date(2026, 2, 20, 0, 0, 0, 0, time.UTC)
	manyGenres := make([]models.Genre, 12)
	for i := range manyGenres {
		manyGenres[i] = models.Genre{Name: fmt.Sprintf("Genre%d", i)}
	}
	tests := []struct {
		name             string
		movie            *models.Movie
		results          []*models.ScraperResult
		contains, absent []string
	}{
		{name: "nil"},
		{
			name: "full",
			movie: &models.Movie{
				ID: "IPX-123", ContentID: "ipx00123", Title: "Sample Movie",
				Description: "Long description text rendered in the separate description section.",
				ReleaseDate: &rd, Runtime: 125, Director: "Dir", Maker: "Mkr", Label: "Lbl", Series: "Ser",
				RatingScore: 8.7, RatingVotes: 210, SourceName: "r18dev",
				Poster:      models.PosterState{CoverURL: "https://img.test/c.jpg", PosterURL: "https://img.test/p.jpg"},
				TrailerURL:  "https://img.test/t.mp4",
				Screenshots: []string{"https://img.test/s1.jpg", "https://img.test/s2.jpg"},
				Actresses: []models.Actress{
					{DMMID: 1234, FirstName: "Jane", LastName: "Doe", JapaneseName: "花子", ThumbURL: "https://img.test/th.jpg"},
					{JapaneseName: "波多野結衣"},
				},
				Genres: []models.Genre{{Name: "Drama"}, {Name: "Romance"}},
				Translations: []models.MovieTranslation{
					{Language: "en", SourceName: "r18dev"},
					{Language: "zh", SourceName: "javdb"},
					{Language: "fr", SourceName: "r18dev"},
				},
			},
			results: []*models.ScraperResult{{Source: "r18dev", SourceURL: "https://r18dev.test/IPX-123"}},
			contains: []string{
				"IPX-123", "ipx00123", "Sample Movie", "2026-02-20", "125 min", "Dir", "Mkr", "Lbl", "Ser",
				"8.7/10 (210 votes)", "Actresses (2)", "Doe Jane (花子) - ID: 1234", "Thumb: https://img.test/th.jpg",
				"波多野結衣", "Drama, Romance", "English (r18dev), Chinese (javdb), fr (r18dev)", "Sources",
				"Source URLs:", "r18dev       : https://r18dev.test/IPX-123", "Media URLs:",
				"Cover URL    : https://img.test/c.jpg", "Poster URL   : https://img.test/p.jpg",
				"Trailer URL  : https://img.test/t.mp4", "Screenshots  : 2 total", "Description:",
			},
			absent: []string{"波多野結衣 (波多野結衣)"},
		},
		{
			name: "edge omissions",
			movie: &models.Movie{
				ID: "MIN-001", ContentID: "MIN-001", Title: "Minimal", RatingScore: 8.7, SourceName: "internal",
				Poster:       models.PosterState{CoverURL: "https://img.test/same.jpg", PosterURL: "https://img.test/same.jpg"},
				Genres:       manyGenres,
				Translations: []models.MovieTranslation{{Language: "ja"}},
			},
			contains: []string{"MIN-001", "Minimal", "8.7/10", "and 4 more", "Sources", "internal", "Cover URL"},
			absent:   []string{"ContentID", "0 votes", "Translations", "Source URLs:", "Poster URL", "Description:"},
		},
		{
			name:     "bare",
			movie:    &models.Movie{ID: "BARE-1"},
			contains: []string{"BARE-1"},
			absent:   []string{"Source URLs:", "Media URLs:", "Description:", "Sources"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := renderMovie(tc.movie, tc.results)
			if tc.movie == nil {
				assert.Empty(t, out)
				return
			}
			for _, s := range tc.contains {
				assert.Contains(t, out, s)
			}
			for _, s := range tc.absent {
				assert.NotContains(t, out, s)
			}
		})
	}
}

func TestWriteMovie_WrappingAndImmutability(t *testing.T) {
	for _, tc := range []struct {
		name, title string
		wantWraps   bool
	}{
		{"short", "A quiet morning by the river", false},
		{"long", "A quiet morning by the river where the city wakes slowly and neighbors walk past the market with fresh flowers while sunlight reaches the old bridge and the first boats begin their journey toward the sea", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &models.Movie{
				ID: "FIX-001", Title: tc.title,
				Translations: []models.MovieTranslation{
					{MovieID: "FIX-001", Language: "en", SourceName: "r18dev", Title: tc.title},
					{MovieID: "FIX-001", Language: "fr", SourceName: "translation:deepl", Title: "Un matin calme"},
				},
			}
			before := *m
			before.Translations = append([]models.MovieTranslation(nil), m.Translations...)
			out := renderMovie(m, nil)
			require.Equal(t, before, *m)
			require.Equal(t, out, renderMovie(m, nil))

			contPrefix := strings.Repeat(" ", 15)
			var frags []string
			conts := 0
			for _, line := range strings.Split(out, "\n") {
				require.LessOrEqual(t, len(line), 120)
				if strings.HasPrefix(line, contPrefix) {
					frags = append(frags, strings.TrimPrefix(line, contPrefix))
					conts++
				} else if lbl, val, ok := strings.Cut(line, " : "); ok && strings.TrimSpace(lbl) == "Title" {
					frags = append(frags, val)
				}
			}
			require.Equal(t, strings.Join(strings.Fields(tc.title), " "), strings.Join(frags, " "))
			assert.Equal(t, tc.wantWraps, conts > 0)
		})
	}
	assert.Equal(t, []string{""}, wrapText("", 80))
	assert.Equal(t, []string{"hello world"}, wrapText("hello world", 0))
	assert.Equal(t, []string{"hello world", "foo bar baz"}, wrapText("hello world foo bar baz", 11))
}
