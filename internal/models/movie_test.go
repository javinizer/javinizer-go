package models

import (
	_ "embed"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

//go:embed testdata/movie_full.json.golden
var movieFullGolden []byte

//go:embed testdata/movie_minimal.json.golden
var movieMinimalGolden []byte

func TestMovieJSONMarshaling(t *testing.T) {
	t.Parallel()
	releaseDate := time.Date(2023, 5, 15, 0, 0, 0, 0, time.UTC)
	ts := time.Date(2023, 1, 15, 10, 30, 0, 0, time.UTC)

	full := &Movie{
		ContentID: "ipx00123", ID: "IPX-123", Title: "Test Movie Full",
		Description: "A comprehensive test movie with all fields populated for testing JSON marshaling",
		ReleaseDate: &releaseDate, ReleaseYear: 2023, Runtime: 120,
		Director: "Test Director", Maker: "Test Studio", Label: "Test Label", Series: "Test Series",
		RatingScore: 8.5, RatingVotes: 100,
		Poster: PosterState{
			PosterURL:        "https://example.com/poster.jpg",
			CoverURL:         "https://example.com/cover.jpg",
			OriginalCoverURL: "https://example.com/scraped-cover.jpg",
		},
		TrailerURL: "https://example.com/trailer.mp4", OriginalFileName: "IPX-123.mp4",
		Actresses:   []Actress{{DMMID: 123456, FirstName: "Test", LastName: "Actress", JapaneseName: "テスト女優", ThumbURL: "https://example.com/actress.jpg"}},
		Genres:      []Genre{{Name: "Drama"}, {Name: "Romance"}},
		Screenshots: []string{"https://example.com/screenshot1.jpg", "https://example.com/screenshot2.jpg"},
		SourceName:  "r18dev", SourceURL: "https://www.r18.com/videos/vod/movies/detail/-/id=ipx00123/",
		CreatedAt: ts, UpdatedAt: ts,
	}

	raw, err := json.Marshal(full)
	require.NoError(t, err)
	var expFull, gotFull map[string]any
	require.NoError(t, json.Unmarshal(movieFullGolden, &expFull))
	require.NoError(t, json.Unmarshal(raw, &gotFull))
	for _, k := range []string{"content_id", "id", "title", "description", "release_year", "runtime"} {
		assert.Equal(t, expFull[k], gotFull[k])
	}
	assert.Equal(t, "https://example.com/scraped-cover.jpg", gotFull["original_cover_url"])
	assert.Len(t, gotFull["screenshot_urls"], 2)
	assert.Len(t, gotFull["actresses"], 1)
	assert.Len(t, gotFull["genres"], 2)

	var roundTrip Movie
	require.NoError(t, json.Unmarshal(raw, &roundTrip))
	assert.Equal(t, "https://example.com/scraped-cover.jpg", roundTrip.Poster.OriginalCoverURL)

	minimal := &Movie{ContentID: "ipx00123", Title: "Test Movie Minimal"}
	minRaw, err := json.Marshal(minimal)
	require.NoError(t, err)
	var expMin, gotMin map[string]any
	require.NoError(t, json.Unmarshal(movieMinimalGolden, &expMin))
	require.NoError(t, json.Unmarshal(minRaw, &gotMin))
	assert.Equal(t, expMin["content_id"], gotMin["content_id"])
	assert.Equal(t, expMin["title"], gotMin["title"])
	var unmarshaledMin Movie
	require.NoError(t, json.Unmarshal(minRaw, &unmarshaledMin))
	assert.Nil(t, unmarshaledMin.ReleaseDate)

	var fromGolden Movie
	require.NoError(t, json.Unmarshal(movieFullGolden, &fromGolden))
	assert.Equal(t, "ipx00123", fromGolden.ContentID)
	assert.NotNil(t, fromGolden.ReleaseDate)
	assert.NotEmpty(t, fromGolden.Actresses)

	var invalid Movie
	assert.ErrorContains(t, json.Unmarshal([]byte(`{"content_id": 123}`), &invalid), "cannot unmarshal number")
}

func TestMovieAndPosterStateClone(t *testing.T) {
	t.Parallel()
	var nilMovie *Movie
	assert.Nil(t, nilMovie.Clone())

	now := time.Now()
	shouldCrop := true
	orig := &Movie{
		ContentID:               "ipx00123",
		ID:                      "IPX-123",
		ReleaseDate:             &now,
		TrustedCollisionSources: []string{"dmm", "r18dev"},
		Poster: PosterState{
			OriginalShouldCropPoster: &shouldCrop,
			PosterCropBounds:         &CropBounds{X: 0.1, Y: 0.2, Width: 0.3, Height: 0.4},
			PosterCropSourceFull:     true,
		},
		Actresses: []Actress{
			{FirstName: "Yui", Translations: []ActressTranslation{{Language: "en", FirstName: "Yui"}, {Language: "ja", FirstName: "結衣"}}},
			{FirstName: "Aoi"},
		},
		Genres: []Genre{
			{Name: "Action", Translations: []GenreTranslation{{Language: "en", Name: "Action"}, {Language: "ja", Name: "アクション"}}},
			{Name: "Drama"},
		},
		Screenshots:  []string{"ss1.jpg", "ss2.jpg"},
		Translations: []MovieTranslation{{Language: "en"}, {Language: "ja"}},
	}

	clone := orig.Clone()
	require.Equal(t, orig, clone)
	assert.NotSame(t, orig.Poster.PosterCropBounds, clone.Poster.PosterCropBounds)

	later := now.Add(time.Hour)
	clone.ReleaseDate = &later
	*clone.Poster.OriginalShouldCropPoster = false
	clone.Poster.PosterCropBounds.Width = 0.9
	clone.TrustedCollisionSources[0] = "mutated"
	clone.Actresses = append(clone.Actresses, Actress{FirstName: "New"})
	clone.Actresses[0].Translations = append(clone.Actresses[0].Translations, ActressTranslation{Language: "zh"})
	clone.Genres = append(clone.Genres, Genre{Name: "New"})
	clone.Genres[0].Translations = append(clone.Genres[0].Translations, GenreTranslation{Language: "zh"})
	clone.Screenshots = append(clone.Screenshots, "new.jpg")
	clone.Translations = append(clone.Translations, MovieTranslation{Language: "zh"})

	assert.True(t, orig.ReleaseDate.Equal(now))
	assert.True(t, *orig.Poster.OriginalShouldCropPoster)
	assert.Equal(t, 0.3, orig.Poster.PosterCropBounds.Width)
	assert.Equal(t, []string{"dmm", "r18dev"}, orig.TrustedCollisionSources)
	assert.Len(t, orig.Actresses, 2)
	assert.Len(t, orig.Actresses[0].Translations, 2)
	assert.Len(t, orig.Genres, 2)
	assert.Len(t, orig.Genres[0].Translations, 2)
	assert.Len(t, orig.Screenshots, 2)
	assert.Len(t, orig.Translations, 2)

	orig.TrustedCollisionSources = nil
	assert.Nil(t, orig.Clone().TrustedCollisionSources)
}

func TestMovieCreditsAndCollisions(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		credit       MovieCredit
		useCredited  bool
		canonical    string
		wantName     string
		wantSelected bool
	}{
		{MovieCredit{UserOverride: true, OverrideName: " Canonical Name "}, false, "Canonical Name", "Canonical Name", true},
		{MovieCredit{CreditedName: " Canonical Name "}, true, "Canonical Name", "Canonical Name", true},
		{MovieCredit{CreditedName: "Alias"}, false, "Canonical Name", "Canonical Name", false},
		{MovieCredit{CreditedName: "Alias", DisplayForceCanonical: true}, true, "Canonical Name", "Canonical Name", false},
		{MovieCredit{CreditedName: " Alias "}, false, "", "Alias", true},
		{MovieCredit{CreditedName: " Alias ", DisplayForceCanonical: true}, true, "", "Alias", true},
		{MovieCredit{CreditedName: "Alias", DisplayForceCanonical: true, UserOverride: true, OverrideName: " Chosen "}, true, "", "Chosen", true},
		{MovieCredit{}, false, "", "", false},
	} {
		gotName, gotSelected := tt.credit.RenderNameWithSelection(tt.useCredited, tt.canonical)
		assert.Equal(t, tt.wantName, gotName)
		assert.Equal(t, tt.wantSelected, gotSelected)
		assert.Equal(t, tt.wantName, tt.credit.RenderName(tt.useCredited, tt.canonical))
	}

	for _, tc := range []struct {
		credit *MovieCredit
		want   bool
	}{
		{nil, false},
		{&MovieCredit{}, false},
		{&MovieCredit{Actress: &Actress{Verified: true}}, true},
		{&MovieCredit{Actress: &Actress{Verified: true, AmbiguityQuarantined: true}}, true},
		{&MovieCredit{Actress: &Actress{}}, true},
		{&MovieCredit{Actress: &Actress{AmbiguityQuarantined: true}}, false},
		{&MovieCredit{Suppressed: true, Actress: &Actress{Verified: true}}, false},
		{&MovieCredit{Suppressed: true, Actress: &Actress{AmbiguityQuarantined: true}}, false},
	} {
		assert.Equal(t, tc.want, tc.credit.RenderVisible())
	}

	verified := &Actress{FirstName: "Canonical", LastName: "Name", Verified: true}
	for _, tc := range []struct {
		credit  MovieCredit
		actress *Actress
		want    string
	}{
		{MovieCredit{UserOverride: true, OverrideName: "Mine"}, verified, "Mine"},
		{MovieCredit{CreditedName: "Reported"}, verified, verified.FullName()},
		{MovieCredit{CreditedName: "Reported"}, nil, "Reported"},
		{MovieCredit{CreditedName: "Reported"}, &Actress{FirstName: "Candidate"}, "Reported"},
		{MovieCredit{}, &Actress{FirstName: "Candidate"}, "Candidate"},
	} {
		assert.Equal(t, tc.want, tc.credit.DisplayName(tc.actress))
	}

	for _, tc := range []struct {
		credit MovieCredit
		origin string
		owned  bool
	}{
		{MovieCredit{}, "scrape", true},
		{MovieCredit{Origin: "user"}, "user", false},
		{MovieCredit{UserOverride: true}, "scrape", false},
		{MovieCredit{Suppressed: true}, "scrape", false},
	} {
		assert.Equal(t, tc.origin, tc.credit.EffectiveOrigin())
		assert.Equal(t, tc.owned, tc.credit.IsScrapeOwned())
	}

	c := CreditCollision{Status: CollisionStatusOpen}
	assert.True(t, c.IsOpen())
	assert.Zero(t, c.DistinctSourceCount())
	for _, source := range []string{"", "  ", " dmm ", "dmm", "javdb"} {
		c.AddSource(source)
	}
	assert.Equal(t, "dmm,javdb", c.SourcesSeen)
	assert.Equal(t, 2, c.DistinctSourceCount())
	c.Status = CollisionStatusResolved
	assert.False(t, c.IsOpen())
}

func TestMovieRenderCastAndNFOActorLinks(t *testing.T) {
	t.Parallel()
	var nilMovie *Movie
	credits, present := nilMovie.RenderingCredits()
	assert.Nil(t, credits)
	assert.False(t, present)

	movie := &Movie{Actresses: []Actress{{FirstName: "Legacy"}}}
	credits, present = movie.RenderingCredits()
	assert.Nil(t, credits)
	assert.False(t, present)
	movie.SetRenderCredits([]MovieCredit{})
	credits, present = movie.RenderingCredits()
	assert.True(t, present)
	assert.NotNil(t, credits)
	assert.Empty(t, credits)
	movie.Actresses[0].FirstName = "Changed"
	_, present = movie.RenderingCredits()
	assert.False(t, present)

	m := &Movie{Actresses: []Actress{{FirstName: "Old", Translations: []ActressTranslation{{}}}}}
	_, present = m.NFOActorLinks()
	assert.False(t, present)
	links := [][]ActorPresentationLink{{{Version: "1", Selection: "override", MovieContentID: "movie", CreditID: "1"}}}
	m.SetNFOActorLinks(links)
	links[0][0].CreditID = "bad"
	got, present := m.NFOActorLinks()
	require.True(t, present)
	assert.Equal(t, "1", got[0][0].CreditID)
	got[0][0].CreditID = "bad"
	clone := m.Clone()
	clone.nfoActorLinks.links[0][0].CreditID = "2"
	got, _ = m.NFOActorLinks()
	assert.Equal(t, "1", got[0][0].CreditID)
	clone.nfoActorLinks.actors[0].Translations = nil
	assert.Len(t, m.nfoActorLinks.actors[0].Translations, 1)

	wire, err := json.Marshal(m)
	require.NoError(t, err)
	var restored Movie
	require.NoError(t, json.Unmarshal(wire, &restored))
	_, present = restored.NFOActorLinks()
	assert.False(t, present)

	m.Actresses[0].FirstName = "Changed"
	got, present = m.NFOActorLinks()
	assert.True(t, present)
	assert.Nil(t, got)
}

func TestCropBoundsValid(t *testing.T) {
	t.Parallel()
	base := CropBounds{X: 0.1, Y: 0.1, Width: 0.5, Height: 0.5}
	for _, b := range []CropBounds{
		{X: -0.1, Y: 0.1, Width: 0.5, Height: 0.5},
		{X: 0.1, Y: 0.1, Width: 0.5, Height: 0.5, SourceAspect: math.NaN()},
		{X: 0.1, Y: 0.1, Width: 0.5, Height: 0.5, SourceAspect: math.Inf(1)},
		{X: 0.1, Y: 0.1, Width: 0.5, Height: 0.5, SourceFingerprint: "short"},
		{X: 0.1, Y: 0.1, Width: 0.5, Height: 0.5, SourceFingerprint: strings.Repeat("z", 64)},
	} {
		assert.False(t, b.Valid())
	}
	base.SourceFingerprint = strings.Repeat("a", 64)
	assert.True(t, base.Valid())
}
