package database

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

func TestMovieActressOrder(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewMovieRepository(db)
	ctx := t.Context()
	actors := []models.Actress{{FirstName: "Alpha", Verified: true}, {FirstName: "Beta", Verified: true}, {FirstName: "Gamma", Verified: true}}
	require.NoError(t, db.Create(&actors).Error)
	a, b, c := actors[0], actors[1], actors[2]
	scrape := func(id string, cast ...models.Actress) *models.Movie {
		t.Helper()
		var credits []models.MovieCredit
		for _, actor := range cast {
			credits = append(credits, models.MovieCredit{ActressID: actor.ID})
		}
		saved, err := repo.Upsert(ctx, creditMovie(id, credits))
		require.NoError(t, err)
		return saved
	}
	original := scrape("ordered", a, b)
	edit := func(movie *models.Movie, order string, cast ...models.Actress) *models.Movie {
		t.Helper()
		input := movie.Clone()
		input.Credits = nil
		input.ActressOrder = order
		input.Actresses = cast
		saved, err := repo.Upsert(ctx, input)
		require.NoError(t, err)
		require.Empty(t, input.ActressOrder)
		require.Empty(t, saved.ActressOrder)
		return saved
	}
	natural := edit(original, "manual", a, b)
	require.Greater(t, natural.RenderGeneration, original.RenderGeneration)
	require.Equal(t, 0, *natural.Credits[0].ManualOrder)
	same := edit(natural, "manual", a, b)
	require.Equal(t, natural.RenderGeneration, same.RenderGeneration)
	reversed := edit(same, "manual", b, a)
	require.Greater(t, reversed.RenderGeneration, same.RenderGeneration)
	for i, credit := range reversed.Credits {
		require.Equal(t, 1-i, *credit.ManualOrder)
		credit.ManualOrder = nil
		require.Equal(t, original.Credits[i], credit)
	}
	other, err := repo.Upsert(ctx, creditMovie("other", reversed.Clone().Credits))
	require.NoError(t, err)
	require.Len(t, other.Credits, 2)
	for _, credit := range other.Credits {
		require.Nil(t, credit.ManualOrder)
	}
	refreshed := scrape("ordered", c, a, b)
	require.Len(t, refreshed.Credits, 3)
	require.Nil(t, refreshed.Credits[0].ManualOrder)
	require.Equal(t, 1, *refreshed.Credits[1].ManualOrder)
	require.Equal(t, 0, *refreshed.Credits[2].ManualOrder)
	reset := edit(refreshed, "reset", b, a, c)
	require.Greater(t, reset.RenderGeneration, refreshed.RenderGeneration)
	for i, credit := range reset.Credits {
		require.Nil(t, credit.ManualOrder)
		require.Equal(t, i, credit.OrderIndex)
		require.Equal(t, refreshed.Credits[i].ActressID, credit.ActressID)
	}
	combined := edit(reset, "manual", models.Actress{FirstName: "Delta"}, a)
	require.Len(t, combined.Actresses, 2)
	for _, credit := range combined.Credits {
		switch credit.Actress.FirstName {
		case "Alpha":
			require.Equal(t, 1, *credit.ManualOrder)
		case "Delta":
			require.Equal(t, 0, *credit.ManualOrder)
		default:
			require.True(t, credit.Suppressed)
			require.Nil(t, credit.ManualOrder)
		}
	}
}

func TestMovieActressOrderCreditTransfer(t *testing.T) {
	for _, method := range []string{"merge", "reassign"} {
		t.Run(method, func(t *testing.T) {
			db := newCreditTestDB(t)
			ctx := t.Context()
			actors := []models.Actress{{FirstName: "Source", Verified: true}, {FirstName: "Target", Verified: true}}
			require.NoError(t, db.Create(&actors).Error)
			source, target := actors[0], actors[1]
			movie := models.Movie{ID: "transfer", ContentID: "transfer"}
			require.NoError(t, db.Create(&movie).Error)
			rank := 0
			credits := []models.MovieCredit{{MovieContentID: movie.ContentID, ActressID: source.ID, ManualOrder: &rank}, {MovieContentID: movie.ContentID, ActressID: target.ID, OrderIndex: 1}}
			require.NoError(t, db.Create(&credits).Error)
			repo := NewMovieCreditRepository(db)
			if method == "merge" {
				_, err := NewActressRepository(db).MergeWithOptions(ctx, target.ID, source.ID, ActressMergeOptions{Policy: MergePolicyPreserveTarget})
				require.NoError(t, err)
			} else {
				credits[0].ManualOrder = nil
				require.NoError(t, repo.ReassignCredit(ctx, &credits[0], target.ID))
			}
			saved, err := repo.ListByMovie(ctx, movie.ContentID)
			require.NoError(t, err)
			require.Len(t, saved, 1)
			require.Equal(t, target.ID, saved[0].ActressID)
			require.Equal(t, &rank, saved[0].ManualOrder)
			require.Equal(t, 1, saved[0].OrderIndex)
		})
	}
}

func TestMovieActressOrderRequiresCompleteProjection(t *testing.T) {
	db := newCreditTestDB(t)
	cast := []models.Actress{{ID: 1, FirstName: "First", Verified: true}}
	credit := models.MovieCredit{ActressID: 1, Actress: &cast[0]}
	require.ErrorIs(t, applyActressOrderTx(db.DB, "manual", cast, nil, nil), ErrInvalidActressOrder)
	require.ErrorIs(t, applyActressOrderTx(db.DB, "manual", cast, cast, nil), ErrInvalidActressOrder)
	require.ErrorIs(t, applyActressOrderTx(db.DB, "manual", nil, nil, []models.MovieCredit{credit}), ErrInvalidActressOrder)
	repo := NewMovieCreditRepository(db)
	require.NoError(t, db.Migrator().DropTable(&models.MovieCredit{}))
	require.ErrorContains(t, repo.ReassignCredit(t.Context(), &models.MovieCredit{ID: 1}, 2), "no such table")
}

func TestMovieActressOrderWriteFailure(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewMovieRepository(db)
	ctx := t.Context()
	original, err := repo.Upsert(ctx, &models.Movie{ContentID: "write-failure", ID: "write-failure", Actresses: []models.Actress{{FirstName: "Alpha"}, {FirstName: "Beta"}}})
	require.NoError(t, err)
	require.NoError(t, db.Exec("CREATE TRIGGER reject_rank BEFORE UPDATE OF manual_order ON movie_credits WHEN NEW.manual_order = 1 BEGIN SELECT RAISE(ABORT, 'rejected rank'); END").Error)
	input := original.Clone()
	input.Credits = nil
	input.ActressOrder = "manual"
	input.Actresses = []models.Actress{*original.Credits[0].Actress, *original.Credits[1].Actress}
	saved, err := repo.Upsert(ctx, input)
	require.ErrorContains(t, err, "rejected rank")
	require.Nil(t, saved)
	require.Empty(t, input.ActressOrder)
	persisted, err := repo.FindByContentID(ctx, original.ContentID)
	require.NoError(t, err)
	require.Equal(t, original.Credits, persisted.Credits)
	require.Equal(t, original.RenderGeneration, persisted.RenderGeneration)
}

func TestMovieActressOrderRollback(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewMovieRepository(db)
	ctx := t.Context()
	original, err := repo.Upsert(ctx, &models.Movie{ContentID: "rollback-order", ID: "rollback-order", Title: "Original", Actresses: []models.Actress{{FirstName: "Alpha"}, {FirstName: "Beta"}}, ActressOrder: "manual"})
	require.NoError(t, err)
	a, b := original.Actresses[0], original.Actresses[1]
	for _, tc := range []struct {
		name, order string
		cast        []models.Actress
	}{
		{"unknown", "random", []models.Actress{a, b}},
		{"missing", "manual", nil},
		{"missing reset", "reset", nil},
		{"empty identity", "manual", []models.Actress{a, {}}},
		{"duplicate", "manual", []models.Actress{b, b}},
		{"resolved duplicate", "manual", []models.Actress{a, {FirstName: a.FirstName}}},
		{"stale", "manual", []models.Actress{a, {ID: 999, FirstName: "Unknown"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := original.Clone()
			input.Title = "Not saved"
			input.ActressOrder = tc.order
			input.Actresses = tc.cast
			input.Credits = nil
			saved, err := repo.Upsert(ctx, input)
			require.ErrorIs(t, err, ErrInvalidActressOrder)
			require.Nil(t, saved)
			require.Empty(t, input.ActressOrder)
			require.Equal(t, tc.cast, input.Actresses)
			persisted, err := repo.FindByContentID(ctx, original.ContentID)
			require.NoError(t, err)
			require.Equal(t, original.Title, persisted.Title)
			require.Equal(t, original.RenderGeneration, persisted.RenderGeneration)
			require.Equal(t, original.Credits, persisted.Credits)
		})
	}
}
