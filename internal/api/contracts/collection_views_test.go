package contracts

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

func TestCollectionViews_RoundTripAndNilMappers(t *testing.T) {
	ft := time.Date(2024, 3, 15, 9, 30, 0, 0, time.UTC)
	actress := models.Actress{
		ID: 7, DMMID: 9012, FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣",
		ThumbURL: "https://example.com/yui.jpg", Aliases: "Yui Hatano|Hatano Yui",
		Translations: []models.ActressTranslation{{ID: 100, ActressID: 7, Language: "ja", FirstName: "結衣", LastName: "波多野", JapaneseName: "波多野結衣", DisplayName: "波多野結衣", SourceName: "dmm", CreatedAt: ft, UpdatedAt: ft}},
		CreatedAt:    ft, UpdatedAt: ft,
	}
	genre := models.Genre{ID: 42, Name: "Featured Actress", Translations: []models.GenreTranslation{{ID: 5, GenreID: 42, Language: "ja", Name: "魅力女優", SourceName: "r18dev", CreatedAt: ft, UpdatedAt: ft}}}
	mt := models.MovieTranslation{ID: 55, MovieID: "IPX-535", Language: "ja", Title: "美人女教師", OriginalTitle: "美人女教師", Description: "あらすじ", Director: "山田", Maker: "IPX", Label: "IPX Zeta", Series: "Lady Teacher", SourceName: "dmm", SettingsHash: "abc12345", CreatedAt: ft, UpdatedAt: ft}

	assert.Equal(t, actress, *ActressViewToModel(ActressViewFromModel(&actress)))
	assert.Equal(t, genre, *GenreViewToModel(GenreViewFromModel(&genre)))
	assert.Equal(t, mt, *MovieTranslationViewToModel(MovieTranslationViewFromModel(&mt)))
	for _, v := range []any{
		ActressViewFromModel(nil), ActressViewToModel(nil), GenreViewFromModel(nil), GenreViewToModel(nil),
		MovieTranslationViewFromModel(nil), MovieTranslationViewToModel(nil),
		ActressTranslationViewFromModel(nil), ActressTranslationViewToModel(nil),
		GenreTranslationViewFromModel(nil), GenreTranslationViewToModel(nil), MovieViewToModel(nil),
	} {
		assert.Nil(t, v)
	}
}

func TestBatchFileResult_UnmarshalJSON(t *testing.T) {
	t.Parallel()
	var res, legacy BatchFileResult
	require.NoError(t, json.Unmarshal([]byte(`{"result_id":"test-uuid-456","file_path":"/videos/EFGH-456.mp4","movie_id":"EFGH-456","status":"completed","movie":{"id":"EFGH-456","content_id":"EFGH-456","title":"New Movie","poster_url":"https://example.com/new-poster.jpg"},"started_at":"2024-01-15T10:00:00Z"}`), &res))
	assert.Equal(t, "test-uuid-456", res.ResultID)
	require.NotNil(t, res.Movie)
	assert.Equal(t, "EFGH-456", res.Movie.ID)
	assert.Equal(t, "EFGH-456", res.Movie.Code)
	assert.Equal(t, "https://example.com/new-poster.jpg", res.Movie.PosterURL)

	require.NoError(t, json.Unmarshal([]byte(`{"file_path":"/videos/ABCD-123.mp4","movie_id":"ABCD-123","status":"completed","data":{"id":"ABCD-123","content_id":"ABCD-123","title":"Test"},"started_at":"2024-01-15T10:00:00Z"}`), &legacy))
	assert.Empty(t, legacy.ResultID)
	require.NotNil(t, legacy.Movie)
	assert.Equal(t, "ABCD-123", legacy.Movie.ID)

	for _, tc := range []struct{ name, payload, prefix string }{
		{"outer type", `[]`, "cannot unmarshal array"},
		{"current movie", `{"movie":"not an object","data":{"id":"LEGACY-001"}}`, "movie field:"},
		{"legacy movie", `{"movie":null,"data":"not an object"}`, "legacy data field:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var bad BatchFileResult
			require.ErrorContains(t, json.Unmarshal([]byte(tc.payload), &bad), tc.prefix)
			require.Nil(t, bad.Movie)
		})
	}
}

func TestRequestPresenceUnmarshal(t *testing.T) {
	var scrape BatchScrapeRequest
	assert.Error(t, scrape.UnmarshalJSON([]byte(`{"files":`)))
	require.NoError(t, json.Unmarshal([]byte(`{"files":[],"destination":null,"update":false}`), &scrape))
	assert.False(t, scrape.Has("destination"))
	assert.True(t, scrape.Has("update"))

	var update UpdateRequest
	assert.Error(t, update.UnmarshalJSON([]byte(`{"preset":`)))
	require.NoError(t, json.Unmarshal([]byte(`{"preset":"aggressive"}`), &update))
	assert.True(t, update.Has("preset"))
	assert.Equal(t, "aggressive", update.Preset)

	var organize OrganizeRequest
	assert.Error(t, organize.UnmarshalJSON([]byte(`{"destination":`)))
	require.NoError(t, json.Unmarshal([]byte(`{"destination":"/output"}`), &organize))
	assert.True(t, organize.Has("destination"))
	assert.Equal(t, "/output", organize.Destination)

	var preview OrganizePreviewRequest
	assert.Error(t, preview.UnmarshalJSON([]byte(`{"destination":`)))
	require.NoError(t, json.Unmarshal([]byte(`{"destination":"/output"}`), &preview))
	assert.True(t, preview.Has("destination"))
	assert.Equal(t, "/output", preview.Destination)

	assert.Nil(t, presentJSONFields([]byte(`{`)))
}

func TestMovieCreditViews(t *testing.T) {
	credit := models.MovieCredit{ID: 2, ActressID: 4, ManualOrder: new(0)}
	view := MovieViewFromModel(&models.Movie{Credits: []models.MovieCredit{credit}})
	require.Equal(t, new(0), view.Credits[0].ManualOrder)
	*view.Credits[0].ManualOrder = 9
	require.Zero(t, *credit.ManualOrder)
	require.Nil(t, MovieViewToModel(view).Credits)
	assert.Nil(t, MovieCreditViewFromModel(nil))
	assert.Empty(t, MovieCreditViewSliceFromModels(nil))
	cv := MovieCreditViewFromModel(&models.MovieCredit{ID: 3, ActressID: 4, CreditedName: "Credited", CreditedJapaneseName: "名", ReportedThumbURL: "https://thumb", OverrideName: "Override", UserOverride: true, Suppressed: true, OrderIndex: 2})
	assert.Equal(t, &MovieCreditView{ID: 3, ActressID: 4, CreditedName: "Credited", CreditedJapaneseName: "名", ReportedThumbURL: "https://thumb", OverrideName: "Override", UserOverride: true, Suppressed: true, OrderIndex: 2}, cv)
	assert.Equal(t, uint(1), MovieCreditViewSliceFromModels([]models.MovieCredit{{ID: 1}, {ID: 2}})[0].ID)
}

func TestUpdateMovieRequestUnmarshal_PosterCropBoundsPresence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body                      string
		wantErr, wantNilMovie, wantPres bool
		wantWidth                       float64
	}{
		{"null bounds", `{"movie":{"code":"ABC-1","poster_crop_bounds":null}}`, false, false, true, 0},
		{"value bounds", `{"movie":{"poster_crop_bounds":{"x":0.1,"y":0.1,"width":0.4,"height":0.9}}}`, false, false, true, 0.4},
		{"omitted bounds", `{"movie":{"code":"ABC-1"}}`, false, false, false, 0},
		{"movie null", `{"movie":null}`, false, true, false, 0},
		{"envelope mismatch", `[1]`, true, false, false, 0},
		{"truncated", `{`, true, false, false, 0},
		{"non-object movie", `{"movie":5}`, true, false, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var r UpdateMovieRequest
			err := json.Unmarshal([]byte(tc.body), &r)
			if tc.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantNilMovie, r.Movie == nil)
			assert.Equal(t, tc.wantPres, r.PosterCropBoundsFieldPresent)
			if tc.wantWidth > 0 {
				require.NotNil(t, r.Movie.PosterCropBounds)
				assert.InDelta(t, tc.wantWidth, r.Movie.PosterCropBounds.Width, 1e-9)
			} else if !tc.wantNilMovie {
				assert.Nil(t, r.Movie.PosterCropBounds)
			}
		})
	}
}

func TestFormatTime(t *testing.T) {
	now := time.Date(2024, 1, 15, 10, 30, 0, 0, time.UTC)
	assert.Contains(t, FormatTime(now), "2024")
	assert.Nil(t, FormatTimePtr(nil))
	require.NotNil(t, FormatTimePtr(&now))
	assert.Contains(t, *FormatTimePtr(&now), "2024")
}
