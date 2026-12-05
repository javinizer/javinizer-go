package database

import (
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/require"
)

// One performer whose name matches several preserved candidate identities
// used to roll back the whole movie ("Failed to persist 102809-202: resolve
// candidate ...: normalized actress candidate has conflicting identities").
// The movie is now saved without that credit; no identity is touched.
func TestUpsertSkipsAmbiguousCreditAndKeepsMovie(t *testing.T) {
	db := newCreditTestDB(t)
	key := models.NormalizeActressNameKey("Stage Name")
	keyed := models.Actress{JapaneseName: "Stage Name", Origin: ActressOriginScrape, NameKey: key}
	keyless := models.Actress{DMMID: 91001, JapaneseName: "Ｓｔａｇｅ　Ｎａｍｅ", Origin: ActressOriginScrape}
	require.NoError(t, db.Create(&keyed).Error)
	require.NoError(t, db.Create(&keyless).Error)
	repos := db.Repositories()

	_, err := repos.MovieRepo.UpsertWithTranslations(t.Context(), creditMovie("ambiguous-credit", []models.MovieCredit{
		{CreditedName: "stage name", Scraped: models.Actress{JapaneseName: "stage name"}},
		{CreditedName: "Other Performer", Scraped: models.Actress{JapaneseName: "Other Performer"}},
	}), nil, nil)

	require.NoError(t, err)
	stored, err := repos.MovieRepo.FindByContentID(t.Context(), "ambiguous-credit")
	require.NoError(t, err)
	require.Len(t, stored.Credits, 1, "only the resolvable credit is linked")
	require.Equal(t, "Other Performer", stored.Credits[0].CreditedName)
	var collisions int64
	require.NoError(t, db.Model(&models.CreditCollision{}).Count(&collisions).Error)
	require.Zero(t, collisions)
	// Both candidates survive and no credit is pinned onto either of them.
	// (Overlapping candidates are quarantined by every upsert, ambiguous
	// credit or not; that is unchanged.)
	for _, want := range []models.Actress{keyed, keyless} {
		var got models.Actress
		require.NoError(t, db.First(&got, want.ID).Error)
		var linked int64
		require.NoError(t, db.Model(&models.MovieCredit{}).Where("actress_id = ?", want.ID).Count(&linked).Error)
		require.Zero(t, linked, "no credit links candidate %d", want.ID)
	}
}

// Two actresses with distinct DMM IDs share a stage name. A name-only credit
// on another movie must not touch the movie that credits one of them by ID.
func TestUpsertAmbiguousCreditLeavesOtherMoviesAlone(t *testing.T) {
	db := newCreditTestDB(t)
	repos := db.Repositories()
	for _, dmmID := range []int{92001, 92002} {
		require.NoError(t, db.Create(&models.Actress{DMMID: dmmID, JapaneseName: "同名", Origin: ActressOriginScrape}).Error)
	}
	_, err := repos.MovieRepo.UpsertWithTranslations(t.Context(), creditMovie("movie-a", []models.MovieCredit{
		{CreditedName: "同名", Scraped: models.Actress{DMMID: 92001, JapaneseName: "同名"}},
	}), nil, nil)
	require.NoError(t, err)

	_, err = repos.MovieRepo.UpsertWithTranslations(t.Context(), creditMovie("movie-b", []models.MovieCredit{
		{CreditedName: "同名", Scraped: models.Actress{JapaneseName: "同名"}},
	}), nil, nil)

	require.NoError(t, err)
	movieA, err := repos.MovieRepo.FindByContentID(t.Context(), "movie-a")
	require.NoError(t, err)
	require.Len(t, movieA.Credits, 1, "movie-a keeps its exact credit")
	require.NotNil(t, movieA.Credits[0].Actress)
	require.Equal(t, 92001, movieA.Credits[0].Actress.DMMID)
	require.False(t, movieA.Credits[0].Actress.AmbiguityQuarantined)
	movieB, err := repos.MovieRepo.FindByContentID(t.Context(), "movie-b")
	require.NoError(t, err)
	require.Empty(t, movieB.Credits)
}

// A credit the movie already has keeps its link when the same name later
// becomes ambiguous; a rescrape does not delete it.
func TestUpsertAmbiguousCreditKeepsExistingLink(t *testing.T) {
	db := newCreditTestDB(t)
	repos := db.Repositories()
	movie := func(name string) *models.Movie {
		return creditMovie("kept-credit", []models.MovieCredit{
			{CreditedName: name, Scraped: models.Actress{JapaneseName: name}},
		})
	}
	saved, err := repos.MovieRepo.UpsertWithTranslations(t.Context(), movie("Stage Name"), nil, nil)
	require.NoError(t, err)
	require.Len(t, saved.Credits, 1)
	linked := saved.Credits[0].ActressID
	require.NoError(t, db.Create(&models.Actress{DMMID: 93001, JapaneseName: "Ｓｔａｇｅ　Ｎａｍｅ", Origin: ActressOriginScrape}).Error)

	// The refresh spells the name with other case and width.
	_, err = repos.MovieRepo.UpsertWithTranslations(t.Context(), movie("ｓｔａｇｅ  name"), nil, nil)

	require.NoError(t, err)
	stored, err := repos.MovieRepo.FindByContentID(t.Context(), "kept-credit")
	require.NoError(t, err)
	require.Len(t, stored.Credits, 1)
	require.Equal(t, linked, stored.Credits[0].ActressID)
}

func TestSameCreditedName(t *testing.T) {
	require.True(t, sameCreditedName(models.MovieCredit{CreditedName: "A"}, models.MovieCredit{CreditedName: "A"}))
	require.True(t, sameCreditedName(models.MovieCredit{CreditedJapaneseName: "あ"}, models.MovieCredit{CreditedJapaneseName: "あ"}))
	require.True(t, sameCreditedName(models.MovieCredit{CreditedName: "Stage Name"}, models.MovieCredit{CreditedName: "ｓｔａｇｅ  name"}))
	require.False(t, sameCreditedName(models.MovieCredit{}, models.MovieCredit{}))
	require.False(t, sameCreditedName(models.MovieCredit{CreditedName: "A"}, models.MovieCredit{CreditedName: "B"}))
}
