package workflow

import (
	"fmt"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
)

type diffSpec struct {
	field string
	get   func(m *models.Movie) any
	diff  func(nfo, scraped *models.Movie) bool
}

var diffSpecs = []diffSpec{
	{field: "title", get: func(m *models.Movie) any { return m.Title }, diff: func(n, s *models.Movie) bool { return n.Title != s.Title }},
	{field: "description", get: func(m *models.Movie) any { return m.Description }, diff: func(n, s *models.Movie) bool { return n.Description != s.Description }},
	{field: "director", get: func(m *models.Movie) any { return m.Director }, diff: func(n, s *models.Movie) bool { return n.Director != s.Director }},
	{field: "maker", get: func(m *models.Movie) any { return m.Maker }, diff: func(n, s *models.Movie) bool { return n.Maker != s.Maker }},
	{field: "label", get: func(m *models.Movie) any { return m.Label }, diff: func(n, s *models.Movie) bool { return n.Label != s.Label }},
	{field: "series", get: func(m *models.Movie) any { return m.Series }, diff: func(n, s *models.Movie) bool { return n.Series != s.Series }},
	{field: "content_id", get: func(m *models.Movie) any { return m.ContentID }, diff: func(n, s *models.Movie) bool { return n.ContentID != s.ContentID }},
	{field: "runtime", get: func(m *models.Movie) any { return m.Runtime }, diff: func(n, s *models.Movie) bool { return n.Runtime != s.Runtime }},
	{field: "rating", get: func(m *models.Movie) any { return m.RatingScore }, diff: func(n, s *models.Movie) bool { return n.RatingScore != s.RatingScore }},
	{field: "release_date", get: func(m *models.Movie) any { return formatTimePtr(m.ReleaseDate) }, diff: func(n, s *models.Movie) bool { return formatTimePtr(n.ReleaseDate) != formatTimePtr(s.ReleaseDate) }},
	{field: "cover_url", get: func(m *models.Movie) any { return m.Poster.CoverURL }, diff: func(n, s *models.Movie) bool { return n.Poster.CoverURL != s.Poster.CoverURL }},
	{field: "poster_url", get: func(m *models.Movie) any { return m.Poster.PosterURL }, diff: func(n, s *models.Movie) bool { return n.Poster.PosterURL != s.Poster.PosterURL }},
	{field: "trailer_url", get: func(m *models.Movie) any { return m.TrailerURL }, diff: func(n, s *models.Movie) bool { return n.TrailerURL != s.TrailerURL }},
	{field: "actresses", get: func(m *models.Movie) any { return formatActressList(m.Actresses) }, diff: func(n, s *models.Movie) bool { return !actressSlicesEqual(n.Actresses, s.Actresses) }},
	{field: "genres", get: func(m *models.Movie) any { return formatGenreList(m.Genres) }, diff: func(n, s *models.Movie) bool { return !genreSlicesEqual(n.Genres, s.Genres) }},
}

func identifyDifferences(nfoMovie, scrapedMovie, mergedMovie *models.Movie) []FieldDifference {
	diffs := make([]FieldDifference, 0, len(diffSpecs))
	for _, spec := range diffSpecs {
		if spec.diff(nfoMovie, scrapedMovie) {
			diffs = append(diffs, FieldDifference{
				Field:        spec.field,
				NFOValue:     spec.get(nfoMovie),
				ScrapedValue: spec.get(scrapedMovie),
				MergedValue:  spec.get(mergedMovie),
			})
		}
	}
	return diffs
}

func actressKey(a models.Actress) string {
	if a.DMMID > 0 {
		return fmt.Sprintf("dmm:%d", a.DMMID)
	}
	if a.JapaneseName != "" {
		return fmt.Sprintf("ja:%s", a.JapaneseName)
	}
	return fmt.Sprintf("en:%s", a.FullName())
}

func multisetEqual[T any](a, b []T, key func(T) string) bool {
	if len(a) != len(b) {
		return false
	}
	counts := make(map[string]int, len(a))
	for _, item := range a {
		counts[key(item)]++
	}
	for _, item := range b {
		k := key(item)
		if counts[k] == 0 {
			return false
		}
		counts[k]--
	}
	return true
}

func actressSlicesEqual(a, b []models.Actress) bool {
	return multisetEqual(a, b, actressKey)
}

func genreSlicesEqual(a, b []models.Genre) bool {
	return multisetEqual(a, b, func(g models.Genre) string { return g.Name })
}

func formatTimePtr(t *time.Time) string {
	if t == nil {
		return "<nil>"
	}
	return t.Format("2006-01-02")
}

func formatList[T any](items []T, getName func(T) string, itemType string) string {
	n := len(items)
	if n == 0 {
		return fmt.Sprintf("0 %s", itemType)
	}
	const maxShow = 3
	names := make([]string, 0, min(n, maxShow))
	for i, item := range items {
		if i >= maxShow {
			break
		}
		names = append(names, getName(item))
	}
	listStr := strings.Join(names, ", ")
	if n > maxShow {
		return fmt.Sprintf("%d %s: %s, ...", n, itemType, listStr)
	}
	return fmt.Sprintf("%d %s: %s", n, itemType, listStr)
}

func formatActressList(actresses []models.Actress) string {
	return formatList(actresses, func(a models.Actress) string { return a.FullName() }, "actresses")
}

func formatGenreList(genres []models.Genre) string {
	return formatList(genres, func(g models.Genre) string { return g.Name }, "genres")
}
