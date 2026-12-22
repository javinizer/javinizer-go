package contracts

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

func newFixedTime() time.Time {
	return time.Date(2024, 3, 15, 9, 30, 0, 0, time.UTC)
}

func sampleActress() models.Actress {
	return models.Actress{
		ID:           7,
		DMMID:        9012,
		FirstName:    "Yui",
		LastName:     "Hatano",
		JapaneseName: "波多野結衣",
		ThumbURL:     "https://example.com/yui.jpg",
		Aliases:      "Yui Hatano|Hatano Yui",
		Translations: []models.ActressTranslation{
			{
				ID:           100,
				ActressID:    7,
				Language:     "ja",
				FirstName:    "結衣",
				LastName:     "波多野",
				JapaneseName: "波多野結衣",
				DisplayName:  "波多野結衣",
				SourceName:   "dmm",
				CreatedAt:    newFixedTime(),
				UpdatedAt:    newFixedTime(),
			},
		},
		CreatedAt: newFixedTime(),
		UpdatedAt: newFixedTime(),
	}
}

func sampleGenre() models.Genre {
	return models.Genre{
		ID:   42,
		Name: "Featured Actress",
		Translations: []models.GenreTranslation{
			{
				ID:         5,
				GenreID:    42,
				Language:   "ja",
				Name:       "魅力女優",
				SourceName: "r18dev",
				CreatedAt:  newFixedTime(),
				UpdatedAt:  newFixedTime(),
			},
		},
	}
}

func sampleMovieTranslation() models.MovieTranslation {
	return models.MovieTranslation{
		ID:            55,
		MovieID:       "IPX-535",
		Language:      "ja",
		Title:         "美人女教師",
		OriginalTitle: "美人女教師",
		Description:   "あらすじ",
		Director:      "山田",
		Maker:         "IPX",
		Label:         "IPX Zeta",
		Series:        "Lady Teacher",
		SourceName:    "dmm",
		SettingsHash:  "abc12345",
		CreatedAt:     newFixedTime(),
		UpdatedAt:     newFixedTime(),
	}
}

func TestActressView_RoundTrip(t *testing.T) {
	orig := sampleActress()
	back := ActressViewToModel(ActressViewFromModel(&orig))
	require.NotNil(t, back)
	assert.Equal(t, orig, *back)
}

func TestGenreView_RoundTrip(t *testing.T) {
	orig := sampleGenre()
	back := GenreViewToModel(GenreViewFromModel(&orig))
	require.NotNil(t, back)
	assert.Equal(t, orig, *back)
}

func TestMovieTranslationView_RoundTrip(t *testing.T) {
	orig := sampleMovieTranslation()
	back := MovieTranslationViewToModel(MovieTranslationViewFromModel(&orig))
	require.NotNil(t, back)
	assert.Equal(t, orig, *back)
}

func TestCollectionViews_NilElementMappers(t *testing.T) {
	assert.Nil(t, ActressViewFromModel(nil))
	assert.Nil(t, ActressViewToModel(nil))
	assert.Nil(t, GenreViewFromModel(nil))
	assert.Nil(t, GenreViewToModel(nil))
	assert.Nil(t, MovieTranslationViewFromModel(nil))
	assert.Nil(t, MovieTranslationViewToModel(nil))
	assert.Nil(t, ActressTranslationViewFromModel(nil))
	assert.Nil(t, ActressTranslationViewToModel(nil))
	assert.Nil(t, GenreTranslationViewFromModel(nil))
	assert.Nil(t, GenreTranslationViewToModel(nil))
}

// TestBatchFileResult_UnmarshalJSON_NewMovieField verifies that the new "movie"
// JSON field is correctly unmarshaled.
func TestBatchFileResult_UnmarshalJSON_NewMovieField(t *testing.T) {
	t.Parallel()

	newJSON := `{
		"result_id": "test-uuid-456",
		"file_path": "/videos/EFGH-456.mp4",
		"movie_id": "EFGH-456",
		"status": "completed",
		"movie": {
			"id": "EFGH-456",
			"content_id": "EFGH-456",
			"title": "New Movie",
			"poster_url": "https://example.com/new-poster.jpg"
		},
		"started_at": "2024-01-15T10:00:00Z"
	}`

	var result BatchFileResult
	err := json.Unmarshal([]byte(newJSON), &result)
	require.NoError(t, err)

	assert.Equal(t, "test-uuid-456", result.ResultID)
	require.NotNil(t, result.Movie, "Movie should be populated from 'movie' field")
	assert.Equal(t, "EFGH-456", result.Movie.ID)
	assert.Equal(t, "EFGH-456", result.Movie.Code, "content_id should be projected to Code")
	assert.Equal(t, "https://example.com/new-poster.jpg", result.Movie.PosterURL)
}

// TestBatchFileResult_EmptyResultID verifies that a BatchFileResult with an
// empty result_id (from legacy DB entries) can still be unmarshaled.
// The list endpoint assigns a UUID for empty result_ids.
func TestBatchFileResult_EmptyResultID(t *testing.T) {
	t.Parallel()

	legacyNoResultID := `{
		"file_path": "/videos/ABCD-123.mp4",
		"movie_id": "ABCD-123",
		"status": "completed",
		"data": {
			"id": "ABCD-123",
			"content_id": "ABCD-123",
			"title": "Test"
		},
		"started_at": "2024-01-15T10:00:00Z"
	}`

	var result BatchFileResult
	err := json.Unmarshal([]byte(legacyNoResultID), &result)
	require.NoError(t, err)

	assert.Equal(t, "", result.ResultID, "legacy entries have empty result_id")
	require.NotNil(t, result.Movie, "Movie should still be populated from 'data'")
	assert.Equal(t, "ABCD-123", result.Movie.ID)
}

// TestBatchFileResult_LegacyDataField_PosterURLRoundTrip verifies that poster_url
// and cropped_poster_url survive the full DB→unmarshal→re-marshal round trip.
// This is critical for /jobs page thumbnails which read r.movie?.poster_url.
//
// Regression: /jobs page thumbnails not showing because the legacy "data" field
// was not mapped to "movie", causing poster URLs to be lost in the API response.
func TestRequestPresenceUnmarshalErrors(t *testing.T) {
	var scrape BatchScrapeRequest
	assert.Error(t, scrape.UnmarshalJSON([]byte(`{"files":`)))

	var update UpdateRequest
	assert.Error(t, update.UnmarshalJSON([]byte(`{"preset":`)))

	var organize OrganizeRequest
	assert.Error(t, organize.UnmarshalJSON([]byte(`{"destination":`)))

	var preview OrganizePreviewRequest
	assert.Error(t, preview.UnmarshalJSON([]byte(`{"destination":`)))

	assert.Nil(t, presentJSONFields([]byte(`{`)))
}

func TestBatchScrapeRequestPresenceIgnoresNull(t *testing.T) {
	var req BatchScrapeRequest
	require.NoError(t, json.Unmarshal([]byte(`{"files":[],"destination":null,"update":false}`), &req))
	assert.False(t, req.Has("destination"))
	assert.True(t, req.Has("update"))
}

func TestRequestUnmarshalValidForms(t *testing.T) {
	var update UpdateRequest
	require.NoError(t, json.Unmarshal([]byte(`{"preset":"aggressive"}`), &update))
	assert.True(t, update.Has("preset"))
	assert.Equal(t, "aggressive", update.Preset)

	var organize OrganizeRequest
	require.NoError(t, json.Unmarshal([]byte(`{"destination":"/output"}`), &organize))
	assert.True(t, organize.Has("destination"))
	assert.Equal(t, "/output", organize.Destination)

	var preview OrganizePreviewRequest
	require.NoError(t, json.Unmarshal([]byte(`{"destination":"/output"}`), &preview))
	assert.True(t, preview.Has("destination"))
	assert.Equal(t, "/output", preview.Destination)
}

func TestBatchFileResultRejectsMalformedMoviePayloads(t *testing.T) {
	for _, tc := range []struct{ name, payload, prefix string }{
		{"outer type", `[]`, "cannot unmarshal array"},
		{"current movie", `{"movie":"not an object","data":{"id":"LEGACY-001"}}`, "movie field:"},
		{"legacy movie", `{"movie":null,"data":"not an object"}`, "legacy data field:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var result BatchFileResult
			err := json.Unmarshal([]byte(tc.payload), &result)
			require.ErrorContains(t, err, tc.prefix)
			require.Nil(t, result.Movie, "invalid current data must not silently fall back to a legacy movie")
		})
	}
}

func TestMovieViewToModelPreservesAbsentMovie(t *testing.T) {
	require.Nil(t, MovieViewToModel(nil), "an absent editable movie must not become a phantom empty record")
}

func TestMovieCreditManualOrderIsReadOnly(t *testing.T) {
	credit := models.MovieCredit{ID: 2, ActressID: 4, ManualOrder: new(0)}
	view := MovieViewFromModel(&models.Movie{Credits: []models.MovieCredit{credit}})
	require.Equal(t, new(0), view.Credits[0].ManualOrder)
	*view.Credits[0].ManualOrder = 9
	require.Zero(t, *credit.ManualOrder)
	require.Nil(t, MovieViewToModel(view).Credits)
}

func TestMovieCreditViewFromModel(t *testing.T) {
	assert.Nil(t, MovieCreditViewFromModel(nil))
	assert.Empty(t, MovieCreditViewSliceFromModels(nil))

	view := MovieCreditViewFromModel(&models.MovieCredit{
		ID: 3, ActressID: 4, CreditedName: "Credited", CreditedJapaneseName: "名",
		ReportedThumbURL: "https://thumb", OverrideName: "Override", UserOverride: true, Suppressed: true, OrderIndex: 2,
	})
	require.NotNil(t, view)
	assert.Equal(t, uint(3), view.ID)
	assert.Equal(t, uint(4), view.ActressID)
	assert.Equal(t, "Credited", view.CreditedName)
	assert.Equal(t, "名", view.CreditedJapaneseName)
	assert.Equal(t, "https://thumb", view.ReportedThumbURL)
	assert.Equal(t, "Override", view.OverrideName)
	assert.True(t, view.UserOverride)
	assert.True(t, view.Suppressed)
	assert.Equal(t, 2, view.OrderIndex)

	views := MovieCreditViewSliceFromModels([]models.MovieCredit{{ID: 1}, {ID: 2}})
	require.Len(t, views, 2)
	assert.Equal(t, uint(1), views[0].ID)
}

// The presence flag distinguishes an omitted poster_crop_bounds key
// (preserve stored geometry) from an explicit null (clear it).
func TestUpdateMovieRequestUnmarshal_PosterCropBoundsPresence(t *testing.T) {
	t.Parallel()

	t.Run("key present as null", func(t *testing.T) {
		var r UpdateMovieRequest
		require.NoError(t, json.Unmarshal([]byte(`{"movie":{"code":"ABC-1","poster_crop_bounds":null}}`), &r))
		require.NotNil(t, r.Movie)
		assert.True(t, r.PosterCropBoundsFieldPresent)
		assert.Nil(t, r.Movie.PosterCropBounds)
	})

	t.Run("key present with value", func(t *testing.T) {
		var r UpdateMovieRequest
		require.NoError(t, json.Unmarshal([]byte(`{"movie":{"poster_crop_bounds":{"x":0.1,"y":0.1,"width":0.4,"height":0.9}}}`), &r))
		assert.True(t, r.PosterCropBoundsFieldPresent)
		require.NotNil(t, r.Movie.PosterCropBounds)
		assert.InDelta(t, 0.4, r.Movie.PosterCropBounds.Width, 1e-9)
	})

	t.Run("key omitted", func(t *testing.T) {
		var r UpdateMovieRequest
		require.NoError(t, json.Unmarshal([]byte(`{"movie":{"code":"ABC-1"}}`), &r))
		require.NotNil(t, r.Movie)
		assert.False(t, r.PosterCropBoundsFieldPresent)
	})

	t.Run("movie null leaves Movie nil for binding validation", func(t *testing.T) {
		var r UpdateMovieRequest
		require.NoError(t, json.Unmarshal([]byte(`{"movie":null}`), &r))
		assert.Nil(t, r.Movie)
		assert.False(t, r.PosterCropBoundsFieldPresent)
	})

	t.Run("typed envelope mismatch errors", func(t *testing.T) {
		// Well-formed JSON of the wrong shape reaches our envelope decode;
		// truncated input like `{` errors inside encoding/json instead.
		var r UpdateMovieRequest
		assert.Error(t, json.Unmarshal([]byte(`[1]`), &r))
	})

	t.Run("truncated input errors", func(t *testing.T) {
		var r UpdateMovieRequest
		assert.Error(t, json.Unmarshal([]byte(`{`), &r))
	})

	t.Run("non-object movie errors", func(t *testing.T) {
		var r UpdateMovieRequest
		assert.Error(t, json.Unmarshal([]byte(`{"movie":5}`), &r))
	})
}

func TestFormatTimeV4(t *testing.T) {
	now := time.Date(2024, 1, 15, 10, 30, 0, 0, time.UTC)
	result := FormatTime(now)
	assert.NotEmpty(t, result)
	assert.Contains(t, result, "2024")
}

func TestFormatTimePtrV4(t *testing.T) {
	t.Run("nil returns nil", func(t *testing.T) {
		result := FormatTimePtr(nil)
		assert.Nil(t, result)
	})

	t.Run("non-nil returns formatted string", func(t *testing.T) {
		now := time.Date(2024, 1, 15, 10, 30, 0, 0, time.UTC)
		result := FormatTimePtr(&now)
		require.NotNil(t, result)
		assert.Contains(t, *result, "2024")
	})
}
