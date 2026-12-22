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

// Embedded golden files for JSON marshaling tests
//
//go:embed testdata/movie_full.json.golden
var movieFullGolden []byte

//go:embed testdata/movie_minimal.json.golden
var movieMinimalGolden []byte

// TestMovieJSONMarshaling tests JSON serialization and deserialization (AC-2.3.3)
func TestMovieJSONMarshaling(t *testing.T) {
	t.Run("marshal full movie to JSON", func(t *testing.T) {
		t.Parallel()
		releaseDate := time.Date(2023, 5, 15, 0, 0, 0, 0, time.UTC)
		createdAt := time.Date(2023, 1, 15, 10, 30, 0, 0, time.UTC)
		updatedAt := time.Date(2023, 1, 15, 10, 30, 0, 0, time.UTC)

		movie := &Movie{
			ContentID:   "ipx00123",
			ID:          "IPX-123",
			Title:       "Test Movie Full",
			Description: "A comprehensive test movie with all fields populated for testing JSON marshaling",
			ReleaseDate: &releaseDate,
			ReleaseYear: 2023,
			Runtime:     120,
			Director:    "Test Director",
			Maker:       "Test Studio",
			Label:       "Test Label",
			Series:      "Test Series",
			RatingScore: 8.5,
			RatingVotes: 100,
			Poster: PosterState{
				PosterURL: "https://example.com/poster.jpg",
				CoverURL:  "https://example.com/cover.jpg",
			},
			TrailerURL:       "https://example.com/trailer.mp4",
			OriginalFileName: "IPX-123.mp4",
			Actresses: []Actress{
				{
					DMMID:        123456,
					FirstName:    "Test",
					LastName:     "Actress",
					JapaneseName: "テスト女優",
					ThumbURL:     "https://example.com/actress.jpg",
				},
			},
			Genres: []Genre{
				{Name: "Drama"},
				{Name: "Romance"},
			},
			Screenshots: []string{
				"https://example.com/screenshot1.jpg",
				"https://example.com/screenshot2.jpg",
				"https://example.com/screenshot3.jpg",
			},
			SourceName: "r18dev",
			SourceURL:  "https://www.r18.com/videos/vod/movies/detail/-/id=ipx00123/",
			CreatedAt:  createdAt,
			UpdatedAt:  updatedAt,
		}

		// Marshal to JSON
		actualJSON, err := json.MarshalIndent(movie, "", "  ")
		require.NoError(t, err, "Failed to marshal movie to JSON")

		// Compare with golden file
		var expected, actual map[string]interface{}
		err = json.Unmarshal(movieFullGolden, &expected)
		require.NoError(t, err, "Failed to unmarshal golden file")
		err = json.Unmarshal(actualJSON, &actual)
		require.NoError(t, err, "Failed to unmarshal actual JSON")

		// Compare key fields (not exact match due to time formatting differences)
		assert.Equal(t, expected["content_id"], actual["content_id"])
		assert.Equal(t, expected["id"], actual["id"])
		assert.Equal(t, expected["title"], actual["title"])
		assert.Equal(t, expected["description"], actual["description"])
		assert.Equal(t, expected["release_year"], actual["release_year"])
		assert.Equal(t, expected["runtime"], actual["runtime"])
		assert.NotNil(t, actual["actresses"])
		assert.NotNil(t, actual["genres"])
		assert.NotNil(t, actual["screenshot_urls"])
	})

	t.Run("marshal minimal movie to JSON", func(t *testing.T) {
		t.Parallel()
		movie := &Movie{
			ContentID: "ipx00123",
			Title:     "Test Movie Minimal",
		}

		actualJSON, err := json.MarshalIndent(movie, "", "  ")
		require.NoError(t, err, "Failed to marshal minimal movie to JSON")

		var expected, actual map[string]interface{}
		err = json.Unmarshal(movieMinimalGolden, &expected)
		require.NoError(t, err, "Failed to unmarshal golden file")
		err = json.Unmarshal(actualJSON, &actual)
		require.NoError(t, err, "Failed to unmarshal actual JSON")

		// Compare key fields
		assert.Equal(t, expected["content_id"], actual["content_id"])
		assert.Equal(t, expected["title"], actual["title"])
	})

	t.Run("unmarshal valid JSON to Movie struct", func(t *testing.T) {
		t.Parallel()
		var movie Movie
		err := json.Unmarshal(movieFullGolden, &movie)

		require.NoError(t, err, "Failed to unmarshal JSON to Movie")
		assert.Equal(t, "ipx00123", movie.ContentID)
		assert.Equal(t, "IPX-123", movie.ID)
		assert.Equal(t, "Test Movie Full", movie.Title)
		assert.NotNil(t, movie.ReleaseDate)
		assert.Equal(t, 2023, movie.ReleaseYear)
		assert.NotEmpty(t, movie.Actresses)
		assert.NotEmpty(t, movie.Genres)
		assert.NotEmpty(t, movie.Screenshots)
	})

	t.Run("unmarshal invalid JSON returns error", func(t *testing.T) {
		t.Parallel()
		invalidJSON := []byte(`{"content_id": 123, "title": "Test"}`)
		var movie Movie
		err := json.Unmarshal(invalidJSON, &movie)

		// JSON unmarshaling returns error for type mismatches
		// This test ensures we handle JSON errors gracefully
		assert.Error(t, err, "Should return error for type mismatch")
		assert.Contains(t, err.Error(), "cannot unmarshal number")
	})

	t.Run("nil ReleaseDate pointer handles correctly", func(t *testing.T) {
		t.Parallel()
		movie := &Movie{
			ContentID:   "ipx00123",
			Title:       "Test Movie",
			ReleaseDate: nil,
		}

		jsonData, err := json.Marshal(movie)
		require.NoError(t, err, "Failed to marshal movie with nil ReleaseDate")

		var unmarshaled Movie
		err = json.Unmarshal(jsonData, &unmarshaled)
		require.NoError(t, err, "Failed to unmarshal movie with nil ReleaseDate")
		assert.Nil(t, unmarshaled.ReleaseDate)
	})

	t.Run("Screenshots array serializes to JSON array", func(t *testing.T) {
		t.Parallel()
		movie := &Movie{
			ContentID: "ipx00123",
			Title:     "Test Movie",
			Screenshots: []string{
				"https://example.com/screenshot1.jpg",
				"https://example.com/screenshot2.jpg",
			},
		}

		jsonData, err := json.Marshal(movie)
		require.NoError(t, err)

		var result map[string]interface{}
		err = json.Unmarshal(jsonData, &result)
		require.NoError(t, err)

		screenshots, ok := result["screenshot_urls"].([]interface{})
		assert.True(t, ok, "screenshot_urls should be an array")
		assert.Len(t, screenshots, 2)
	})

	t.Run("Actresses and Genres relationships serialize as arrays", func(t *testing.T) {
		t.Parallel()
		movie := &Movie{
			ContentID: "ipx00123",
			Title:     "Test Movie",
			Actresses: []Actress{
				{FirstName: "Actress 1"},
				{FirstName: "Actress 2"},
			},
			Genres: []Genre{
				{Name: "Drama"},
				{Name: "Action"},
			},
		}

		jsonData, err := json.Marshal(movie)
		require.NoError(t, err)

		var result map[string]interface{}
		err = json.Unmarshal(jsonData, &result)
		require.NoError(t, err)

		actresses, ok := result["actresses"].([]interface{})
		assert.True(t, ok, "actresses should be an array")
		assert.Len(t, actresses, 2)

		genres, ok := result["genres"].([]interface{})
		assert.True(t, ok, "genres should be an array")
		assert.Len(t, genres, 2)
	})

	t.Run("original_cover_url round-trips through JSON", func(t *testing.T) {
		t.Parallel()
		movie := &Movie{
			ContentID: "ipx00123",
			Title:     "Test Movie",
			Poster: PosterState{
				CoverURL:         "https://example.com/cover.jpg",
				OriginalCoverURL: "https://example.com/scraped-cover.jpg",
			},
		}

		jsonData, err := json.Marshal(movie)
		require.NoError(t, err)

		var raw map[string]interface{}
		require.NoError(t, json.Unmarshal(jsonData, &raw))
		assert.Equal(t, "https://example.com/cover.jpg", raw["cover_url"])
		assert.Equal(t, "https://example.com/scraped-cover.jpg", raw["original_cover_url"],
			"original_cover_url must be present in the flat wire format")

		var unmarshaled Movie
		require.NoError(t, json.Unmarshal(jsonData, &unmarshaled))
		assert.Equal(t, "https://example.com/scraped-cover.jpg", unmarshaled.Poster.OriginalCoverURL,
			"original_cover_url must survive a marshal/unmarshal round-trip")
	})
}

func TestMovieClone_DeepCopiesTrustedCollisionSources(t *testing.T) {
	orig := &Movie{
		ContentID:               "ipx00123",
		ID:                      "IPX-123",
		TrustedCollisionSources: []string{"dmm", "r18dev"},
	}
	cloned := orig.Clone()
	require.Equal(t, []string{"dmm", "r18dev"}, cloned.TrustedCollisionSources)

	cloned.TrustedCollisionSources[0] = "mutated"
	assert.Equal(t, []string{"dmm", "r18dev"}, orig.TrustedCollisionSources)

	orig.TrustedCollisionSources = nil
	assert.Nil(t, orig.Clone().TrustedCollisionSources)
}

func TestMovieClone_NilReceiver(t *testing.T) {
	t.Parallel()
	var m *Movie
	if got := m.Clone(); got != nil {
		t.Errorf("(*Movie)(nil).Clone() = %v, want nil", got)
	}
}

func TestMovieClone_PointerFields_Independent(t *testing.T) {
	t.Parallel()
	now := time.Now()
	shouldCrop := true
	orig := &Movie{
		ReleaseDate: &now,
		Poster: PosterState{
			OriginalShouldCropPoster: &shouldCrop,
		},
	}
	clone := orig.Clone()

	// Modify clone's pointers
	later := now.Add(time.Hour)
	clone.ReleaseDate = &later
	*clone.Poster.OriginalShouldCropPoster = false

	if !orig.ReleaseDate.Equal(now) {
		t.Errorf("original ReleaseDate changed: got %v, want %v", *orig.ReleaseDate, now)
	}
	if *orig.Poster.OriginalShouldCropPoster != true {
		t.Errorf("original OriginalShouldCropPoster changed: got %v, want true", *orig.Poster.OriginalShouldCropPoster)
	}
}

func TestMovieClone_SliceFields_Independent(t *testing.T) {
	t.Parallel()
	orig := &Movie{
		Actresses:    []Actress{{FirstName: "Yui"}, {FirstName: "Aoi"}},
		Genres:       []Genre{{Name: "Action"}, {Name: "Drama"}},
		Screenshots:  []string{"ss1.jpg", "ss2.jpg"},
		Translations: []MovieTranslation{{Language: "en"}, {Language: "ja"}},
	}
	clone := orig.Clone()

	clone.Actresses = append(clone.Actresses, Actress{FirstName: "New"})
	clone.Genres = append(clone.Genres, Genre{Name: "New"})
	clone.Screenshots = append(clone.Screenshots, "new.jpg")
	clone.Translations = append(clone.Translations, MovieTranslation{Language: "zh"})

	if len(orig.Actresses) != 2 {
		t.Errorf("original Actresses length: got %d, want 2", len(orig.Actresses))
	}
	if len(orig.Genres) != 2 {
		t.Errorf("original Genres length: got %d, want 2", len(orig.Genres))
	}
	if len(orig.Screenshots) != 2 {
		t.Errorf("original Screenshots length: got %d, want 2", len(orig.Screenshots))
	}
	if len(orig.Translations) != 2 {
		t.Errorf("original Translations length: got %d, want 2", len(orig.Translations))
	}
}

func TestMovieClone_NestedSliceFields_Independent(t *testing.T) {
	t.Parallel()
	orig := &Movie{
		Actresses: []Actress{
			{FirstName: "Yui", Translations: []ActressTranslation{
				{Language: "en", FirstName: "Yui"},
				{Language: "ja", FirstName: "結衣"},
			}},
		},
		Genres: []Genre{
			{Name: "Action", Translations: []GenreTranslation{
				{Language: "en", Name: "Action"},
				{Language: "ja", Name: "アクション"},
			}},
		},
	}
	clone := orig.Clone()

	// Modify nested translations in clone
	clone.Actresses[0].Translations = append(clone.Actresses[0].Translations, ActressTranslation{Language: "zh"})
	clone.Genres[0].Translations = append(clone.Genres[0].Translations, GenreTranslation{Language: "zh"})

	if len(orig.Actresses[0].Translations) != 2 {
		t.Errorf("original Actresses[0].Translations length: got %d, want 2", len(orig.Actresses[0].Translations))
	}
	if len(orig.Genres[0].Translations) != 2 {
		t.Errorf("original Genres[0].Translations length: got %d, want 2", len(orig.Genres[0].Translations))
	}
}

func TestRenderNameWithSelectionDistinguishesCreditNamesFromCanonicalFallback(t *testing.T) {
	tests := []struct {
		name         string
		credit       MovieCredit
		useCredited  bool
		canonical    string
		wantName     string
		wantSelected bool
	}{
		{name: "override equal canonical", credit: MovieCredit{UserOverride: true, OverrideName: " Canonical Name "}, canonical: "Canonical Name", wantName: "Canonical Name", wantSelected: true},
		{name: "credited equal canonical", credit: MovieCredit{CreditedName: " Canonical Name "}, useCredited: true, canonical: "Canonical Name", wantName: "Canonical Name", wantSelected: true},
		{name: "canonical fallback", credit: MovieCredit{CreditedName: "Alias"}, canonical: "Canonical Name", wantName: "Canonical Name"},
		{name: "forced canonical fallback", credit: MovieCredit{CreditedName: "Alias", DisplayForceCanonical: true}, useCredited: true, canonical: "Canonical Name", wantName: "Canonical Name"},
		{name: "credited fallback without canonical", credit: MovieCredit{CreditedName: " Alias "}, canonical: "", wantName: "Alias", wantSelected: true},
		{name: "forced credited fallback without canonical", credit: MovieCredit{CreditedName: " Alias ", DisplayForceCanonical: true}, useCredited: true, wantName: "Alias", wantSelected: true},
		{name: "forced override without canonical", credit: MovieCredit{CreditedName: "Alias", DisplayForceCanonical: true, UserOverride: true, OverrideName: " Chosen "}, useCredited: true, wantName: "Chosen", wantSelected: true},
		{name: "empty fallback", credit: MovieCredit{}, canonical: "", wantName: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotName, gotSelected := tt.credit.RenderNameWithSelection(tt.useCredited, tt.canonical)
			require.Equal(t, tt.wantName, gotName)
			require.Equal(t, tt.wantSelected, gotSelected)
			require.Equal(t, tt.wantName, tt.credit.RenderName(tt.useCredited, tt.canonical))
		})
	}
}

func TestMovieCredit_RenderVisible(t *testing.T) {
	testCases := []struct {
		name   string
		credit *MovieCredit
		want   bool
	}{
		{"nil credit", nil, false},
		{"nil actress", &MovieCredit{}, false},
		{"verified actress", &MovieCredit{Actress: &Actress{Verified: true}}, true},
		{"verified and quarantined", &MovieCredit{Actress: &Actress{Verified: true, AmbiguityQuarantined: true}}, true},
		{"unverified unquarantined", &MovieCredit{Actress: &Actress{}}, true},
		{"unverified quarantined", &MovieCredit{Actress: &Actress{AmbiguityQuarantined: true}}, false},
		{"suppressed verified", &MovieCredit{Suppressed: true, Actress: &Actress{Verified: true}}, false},
		{"suppressed unverified quarantined", &MovieCredit{Suppressed: true, Actress: &Actress{AmbiguityQuarantined: true}}, false},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.credit.RenderVisible())
		})
	}
}

func TestMovieCreditDisplayAndOwnership(t *testing.T) {
	a := &Actress{FirstName: "Canonical", LastName: "Name", Verified: true}
	for _, tc := range []struct {
		name    string
		credit  MovieCredit
		actress *Actress
		want    string
	}{
		{"override", MovieCredit{UserOverride: true, OverrideName: "Mine"}, a, "Mine"},
		{"canonical", MovieCredit{CreditedName: "Reported"}, a, a.FullName()},
		{"missing identity", MovieCredit{CreditedName: "Reported"}, nil, "Reported"},
		{"candidate", MovieCredit{CreditedName: "Reported"}, &Actress{FirstName: "Candidate"}, "Reported"},
		{"empty report", MovieCredit{}, &Actress{FirstName: "Candidate"}, "Candidate"},
	} {
		t.Run(tc.name, func(t *testing.T) { require.Equal(t, tc.want, tc.credit.DisplayName(tc.actress)) })
	}
	for _, tc := range []struct {
		credit MovieCredit
		origin string
		owned  bool
	}{{MovieCredit{}, "scrape", true}, {MovieCredit{Origin: "user"}, "user", false}, {MovieCredit{UserOverride: true}, "scrape", false}, {MovieCredit{Suppressed: true}, "scrape", false}} {
		require.Equal(t, tc.origin, tc.credit.EffectiveOrigin())
		require.Equal(t, tc.owned, tc.credit.IsScrapeOwned())
	}
	require.Equal(t, "movie_credits", (MovieCredit{}).TableName())
	require.Equal(t, "movie_credit_reassignments", (MovieCreditReassignment{}).TableName())
}
func TestCreditCollisionSources(t *testing.T) {
	c := CreditCollision{Status: CollisionStatusOpen}
	require.True(t, c.IsOpen())
	require.Zero(t, c.DistinctSourceCount())
	for _, source := range []string{"", "  ", " dmm ", "dmm", "javdb"} {
		c.AddSource(source)
	}
	require.Equal(t, "dmm,javdb", c.SourcesSeen)
	require.Equal(t, 2, c.DistinctSourceCount())
	c.Status = CollisionStatusResolved
	require.False(t, c.IsOpen())
	require.Equal(t, "credit_collisions", c.TableName())
}

func TestMovieRenderCastEmptyPresenceAndNilFallback(t *testing.T) {
	var nilMovie *Movie
	credits, present := nilMovie.RenderingCredits()
	require.Nil(t, credits)
	require.False(t, present)
	movie := &Movie{Actresses: []Actress{{FirstName: "Legacy"}}}
	credits, present = movie.RenderingCredits()
	require.Nil(t, credits)
	require.False(t, present)
	movie.SetRenderCredits([]MovieCredit{})
	credits, present = movie.RenderingCredits()
	require.True(t, present)
	require.NotNil(t, credits)
	require.Empty(t, credits)
	movie.Actresses[0].FirstName = "Changed"
	_, present = movie.RenderingCredits()
	require.False(t, present)
}

func TestNFOActorLinksArePrivateDetachedAndInvalidated(t *testing.T) {
	m := &Movie{Actresses: []Actress{{FirstName: "Old", Translations: []ActressTranslation{{}}}}}
	_, present := m.NFOActorLinks()
	require.False(t, present)
	links := [][]ActorPresentationLink{{{Version: "1", Selection: "override", MovieContentID: "movie", CreditID: "1"}}}
	m.SetNFOActorLinks(links)
	links[0][0].CreditID = "bad"
	got, present := m.NFOActorLinks()
	require.True(t, present)
	require.Equal(t, "1", got[0][0].CreditID)
	got[0][0].CreditID = "bad"
	clone := m.Clone()
	clone.nfoActorLinks.links[0][0].CreditID = "2"
	got, _ = m.NFOActorLinks()
	require.Equal(t, "1", got[0][0].CreditID)
	clone.nfoActorLinks.actors[0].Translations = nil
	require.Len(t, m.nfoActorLinks.actors[0].Translations, 1)
	wire, err := json.Marshal(m)
	require.NoError(t, err)
	var restored Movie
	require.NoError(t, json.Unmarshal(wire, &restored))
	_, present = restored.NFOActorLinks()
	require.False(t, present)
	m.Actresses[0].FirstName = "Changed"
	got, present = m.NFOActorLinks()
	require.True(t, present)
	require.Nil(t, got)
}

func TestCropBoundsValidFingerprintAndNonFiniteBranches(t *testing.T) {
	base := CropBounds{X: 0.1, Y: 0.1, Width: 0.5, Height: 0.5}
	for name, bounds := range map[string]CropBounds{
		"aspect NaN":          func() CropBounds { b := base; b.SourceAspect = math.NaN(); return b }(),
		"aspect infinity":     func() CropBounds { b := base; b.SourceAspect = math.Inf(1); return b }(),
		"short fingerprint":   func() CropBounds { b := base; b.SourceFingerprint = "short"; return b }(),
		"non-hex fingerprint": func() CropBounds { b := base; b.SourceFingerprint = strings.Repeat("z", 64); return b }(),
	} {
		t.Run(name, func(t *testing.T) {
			assert.False(t, bounds.Valid())
		})
	}
	valid := base
	valid.SourceFingerprint = strings.Repeat("a", 64)
	assert.True(t, valid.Valid())
}

// Clone must deep-copy PosterCropBounds so mutating a clone cannot corrupt
// the stored job result.
func TestPosterStateCloneDeepCopiesCropBounds(t *testing.T) {
	t.Parallel()

	orig := PosterState{
		PosterCropBounds:     &CropBounds{X: 0.1, Y: 0.2, Width: 0.3, Height: 0.4},
		PosterCropSourceFull: true,
	}
	clone := orig.Clone()

	require.NotNil(t, clone.PosterCropBounds)
	assert.Equal(t, *orig.PosterCropBounds, *clone.PosterCropBounds)
	assert.NotSame(t, orig.PosterCropBounds, clone.PosterCropBounds)
	assert.True(t, clone.PosterCropSourceFull)

	clone.PosterCropBounds.Width = 0.9
	assert.Equal(t, 0.3, orig.PosterCropBounds.Width, "clone mutation leaked into original")
}
