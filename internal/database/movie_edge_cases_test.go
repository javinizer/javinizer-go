package database

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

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

func TestMoveCreditReassignmentsTxRemovesSelfMappings(t *testing.T) {
	db := newCreditTestDB(t)
	source := models.Actress{DMMID: 92001, FirstName: "Source"}
	target := models.Actress{DMMID: 92002, FirstName: "Target"}
	require.NoError(t, db.Create(&source).Error)
	require.NoError(t, db.Create(&target).Error)
	require.NoError(t, db.Create(&models.Movie{ContentID: "reassignment-self", ID: "reassignment-self", Title: "Self"}).Error)
	require.NoError(t, db.Create(&models.MovieCreditReassignment{
		MovieContentID:  "reassignment-self",
		SourceActressID: source.ID,
		TargetActressID: source.ID,
	}).Error)

	require.NoError(t, moveCreditReassignmentsTx(db.DB, source.ID, target.ID))
	var count int64
	require.NoError(t, db.Model(&models.MovieCreditReassignment{}).Count(&count).Error)
	require.Zero(t, count)
}

func TestCreditReassignmentCallerErrors(t *testing.T) {
	t.Run("merge", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewActressRepository(db)
		target := models.Actress{DMMID: 95001}
		source := models.Actress{DMMID: 95002}
		require.NoError(t, db.Create(&target).Error)
		require.NoError(t, db.Create(&source).Error)
		plan, err := repo.merger.PlanMerge(context.Background(), target.ID, source.ID, map[string]string{"dmm_id": "target"})
		require.NoError(t, err)
		require.NoError(t, db.Migrator().DropTable(&models.MovieCreditReassignment{}))

		_, err = repo.merger.ExecuteMerge(context.Background(), plan, db)
		require.Error(t, err)
	})

	t.Run("actress delete", func(t *testing.T) {
		db := newCreditTestDB(t)
		actress := models.Actress{DMMID: 95003}
		require.NoError(t, db.Create(&actress).Error)
		require.NoError(t, db.Migrator().DropTable(&models.MovieCreditReassignment{}))

		require.Error(t, NewActressRepository(db).Delete(context.Background(), actress.ID))
	})

	t.Run("movie delete", func(t *testing.T) {
		db := newCreditTestDB(t)
		movie := models.Movie{ContentID: "reassignment-caller-error", ID: "reassignment-caller-error", Title: "Caller error"}
		require.NoError(t, db.Create(&movie).Error)
		require.NoError(t, db.Migrator().DropTable(&models.MovieCreditReassignment{}))

		require.Error(t, NewMovieRepository(db).Delete(context.Background(), movie.ID))
	})
}

func TestMoveCreditReassignmentsTxDeleteError(t *testing.T) {
	db := newCreditTestDB(t)
	source := models.Actress{DMMID: 93001}
	target := models.Actress{DMMID: 93002}
	require.NoError(t, db.Create(&source).Error)
	require.NoError(t, db.Create(&target).Error)
	require.NoError(t, db.Create(&models.Movie{ContentID: "reassignment-delete-error", ID: "reassignment-delete-error", Title: "Delete error"}).Error)
	require.NoError(t, db.Create(&models.MovieCreditReassignment{
		MovieContentID:  "reassignment-delete-error",
		SourceActressID: source.ID,
		TargetActressID: target.ID,
	}).Error)
	require.NoError(t, db.Exec("CREATE TRIGGER fail_credit_reassignment_move_delete BEFORE DELETE ON movie_credit_reassignments BEGIN SELECT RAISE(ABORT, 'injected database error'); END").Error)
	t.Cleanup(func() { _ = db.Exec("DROP TRIGGER fail_credit_reassignment_move_delete").Error })

	require.Error(t, moveCreditReassignmentsTx(db.DB, source.ID, target.ID))
}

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

// These callbacks inject application-visible GORM errors at storage boundaries.
// They exercise error propagation and transaction rollback, not actual disk or
// driver failures. Every case starts with valid movie, actress, and cast data.
func TestAddUserCreditInjectedStorageFailuresRemainAtomic(t *testing.T) {
	for _, tc := range []struct {
		name, operation string
		existing        bool
		occurrence      int
		matches         func(*gorm.DB) bool
	}{
		{"write admission", "raw", false, 1, func(tx *gorm.DB) bool {
			return strings.HasPrefix(tx.Statement.SQL.String(), "UPDATE movies SET content_id = content_id WHERE 0")
		}},
		{"movie lookup", "query", false, 1, func(tx *gorm.DB) bool {
			_, ok := tx.Statement.Dest.(*[]models.Movie)
			return ok
		}},
		{"actress lookup", "query", false, 1, func(tx *gorm.DB) bool {
			_, ok := tx.Statement.Dest.(*models.Actress)
			return ok
		}},
		{"legacy cast lookup", "query", false, 1, func(tx *gorm.DB) bool {
			return tx.Statement.Table == "actresses" && len(tx.Statement.Joins) > 0
		}},
		{"legacy order lookup", "row", false, 1, userCreditOrderLookup},
		{"legacy credit creation", "create", false, 1, func(tx *gorm.DB) bool {
			credit, ok := tx.Statement.Dest.(*models.MovieCredit)
			return ok && credit.LegacyInferred
		}},
		{"existing credit lookup", "query", true, 1, func(tx *gorm.DB) bool {
			_, ok := tx.Statement.Dest.(*models.MovieCredit)
			return ok && len(tx.Statement.Preloads) == 0
		}},
		{"credit ownership update", "update", true, 1, func(tx *gorm.DB) bool {
			return tx.Statement.Table == "movie_credits"
		}},
		{"new credit order lookup", "row", false, 2, userCreditOrderLookup},
		{"new credit creation", "create", false, 1, func(tx *gorm.DB) bool {
			credit, ok := tx.Statement.Dest.(*models.MovieCredit)
			return ok && !credit.LegacyInferred
		}},
		{"cast projection insert", "raw", false, 1, func(tx *gorm.DB) bool {
			return strings.HasPrefix(tx.Statement.SQL.String(), "INSERT OR IGNORE INTO movie_actresses")
		}},
		{"quarantine revision lookup", "query", false, 1, func(tx *gorm.DB) bool {
			return tx.Statement.Table == "actress_quarantine_state"
		}},
		{"result snapshot lookup", "query", false, 1, func(tx *gorm.DB) bool {
			_, ok := tx.Statement.Dest.(*models.MovieCredit)
			return ok && len(tx.Statement.Preloads) > 0
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newCreditTestDB(t)
			legacy := seedUserCreditActress(t, db, "Legacy")
			added := seedUserCreditActress(t, db, "Added")
			const contentID = "credit-storage-failure"
			seedArtifactPublicationMovie(t, db, contentID, 7, false)
			require.NoError(t, db.Exec("INSERT INTO movie_actresses (movie_content_id, actress_id) VALUES (?, ?)", contentID, legacy.ID).Error)
			if tc.existing {
				credit := models.MovieCredit{MovieContentID: contentID, ActressID: added.ID, Origin: string(models.CreditOriginScrape), CreditedName: "Reported", OverrideName: "Custom", UserOverride: true, OrderPinned: true, OrderIndex: 4}
				require.NoError(t, db.Create(&credit).Error)
			}
			var beforeCredits []models.MovieCredit
			require.NoError(t, db.Order("id").Find(&beforeCredits).Error)
			var beforeActresses []models.Actress
			require.NoError(t, db.Order("id").Find(&beforeActresses).Error)
			var beforeRevision struct{ Revision, ConsumedRevision int64 }
			require.NoError(t, db.Table("actress_quarantine_state").Where("id = 1").Take(&beforeRevision).Error)

			injected := errors.New("injected add-user-credit storage failure")
			seen, fired := 0, false
			callback := func(tx *gorm.DB) {
				if fired || !tc.matches(tx) {
					return
				}
				seen++
				if seen == tc.occurrence {
					fired = true
					_ = tx.AddError(injected)
				}
			}
			const hook = "test:add_user_credit_storage_failure"
			var register func(string, func(*gorm.DB)) error
			var remove func(string) error
			switch tc.operation {
			case "query":
				register, remove = db.Callback().Query().Before("gorm:query").Register, db.Callback().Query().Remove
			case "row":
				register, remove = db.Callback().Row().Before("gorm:row").Register, db.Callback().Row().Remove
			case "create":
				register, remove = db.Callback().Create().Before("gorm:create").Register, db.Callback().Create().Remove
			case "update":
				register, remove = db.Callback().Update().Before("gorm:update").Register, db.Callback().Update().Remove
			case "raw":
				register, remove = db.Callback().Raw().Before("gorm:raw").Register, db.Callback().Raw().Remove
			default:
				t.Fatalf("unknown callback operation %q", tc.operation)
			}
			require.NoError(t, register(hook, callback))
			t.Cleanup(func() { _ = remove(hook) })

			result, err := NewMovieCreditRepository(db).AddUserCredit(t.Context(), contentID, added.ID)
			require.True(t, fired, "the requested storage boundary must be reached")
			require.ErrorIs(t, err, injected)
			require.Nil(t, result, "a failed transaction must not return an uncommitted credit")
			require.NoError(t, remove(hook))

			var afterCredits []models.MovieCredit
			require.NoError(t, db.Order("id").Find(&afterCredits).Error)
			require.Equal(t, beforeCredits, afterCredits, "legacy materialization and target credit changes must roll back")
			var projection []uint
			require.NoError(t, db.Table("movie_actresses").Where("movie_content_id = ?", contentID).Pluck("actress_id", &projection).Error)
			require.Equal(t, []uint{legacy.ID}, projection)
			var afterActresses []models.Actress
			require.NoError(t, db.Order("id").Find(&afterActresses).Error)
			require.Equal(t, beforeActresses, afterActresses)
			var afterRevision struct{ Revision, ConsumedRevision int64 }
			require.NoError(t, db.Table("actress_quarantine_state").Where("id = 1").Take(&afterRevision).Error)
			require.Equal(t, beforeRevision, afterRevision, "quarantine trigger revisions must roll back too")
			movie := loadArtifactPublicationMovie(t, db, contentID)
			require.Equal(t, int64(7), movie.RenderGeneration)
			require.False(t, movie.RenderDirty)

			// The same public operation succeeds after the temporary fault is gone.
			result, err = NewMovieCreditRepository(db).AddUserCredit(t.Context(), contentID, added.ID)
			require.NoError(t, err)
			require.Equal(t, added.ID, result.ActressID)
			require.Equal(t, string(models.CreditOriginUser), result.Origin)
			var credits []models.MovieCredit
			require.NoError(t, db.Where("movie_content_id = ?", contentID).Find(&credits).Error)
			require.Len(t, credits, 2)
		})
	}
}

func userCreditOrderLookup(tx *gorm.DB) bool {
	return tx.Statement.Table == "movie_credits" &&
		len(tx.Statement.Selects) == 1 && tx.Statement.Selects[0] == "COALESCE(MAX(order_index), -1) + 1"
}

func TestAddUserCreditRejectsMovieCreatedWithoutContentID(t *testing.T) {
	db := newCreditTestDB(t)
	movies := NewMovieRepository(db)
	actress := seedUserCreditActress(t, db, "Verified")
	// Unlike UpsertWithTranslations, the public Create operation accepts a
	// legacy ID without deriving ContentID. AddUserCredit must reject this
	// reachable input rather than attach credits to an empty movie key.
	movie := models.Movie{ID: "legacy-id", Title: "Legacy movie", RenderGeneration: 3}
	require.NoError(t, movies.Create(t.Context(), &movie))
	before, err := movies.FindByID(t.Context(), movie.ID)
	require.NoError(t, err)
	require.Equal(t, "", before.ContentID)

	credit, err := NewMovieCreditRepository(db).AddUserCredit(t.Context(), movie.ID, actress.ID)
	require.ErrorIs(t, err, ErrInvalidLookup)
	require.ErrorContains(t, err, "has no content ID")
	require.Nil(t, credit)

	after, err := movies.FindByID(t.Context(), movie.ID)
	require.NoError(t, err)
	require.Equal(t, before, after)
	var count int64
	require.NoError(t, db.Model(&models.MovieCredit{}).Count(&count).Error)
	require.Zero(t, count)
	require.NoError(t, db.Table("movie_actresses").Count(&count).Error)
	require.Zero(t, count)
}

func seedUserCreditActress(t *testing.T, db *DB, name string) models.Actress {
	t.Helper()
	actress := models.Actress{FirstName: name, Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&actress).Error)
	return actress
}

func TestAddUserCreditPreservesOverridesAndRejectsSuppressed(t *testing.T) {
	db := newCreditTestDB(t)
	actress := seedUserCreditActress(t, db, "Restore")
	seedArtifactPublicationMovie(t, db, "restore", 2, false)
	original := models.MovieCredit{MovieContentID: "restore", ActressID: actress.ID, Origin: "scrape", OverrideName: "Custom", UserOverride: true, OrderIndex: 17, OrderPinned: true, DisplayForceCanonical: true, CreditedName: "Reported"}
	require.NoError(t, db.Create(&original).Error)
	result, err := NewMovieCreditRepository(db).AddUserCredit(t.Context(), "restore", actress.ID)
	require.NoError(t, err)
	require.False(t, result.Suppressed)
	require.Equal(t, "user", result.Origin)
	require.Equal(t, original.OverrideName, result.OverrideName)
	require.True(t, result.UserOverride)
	require.True(t, result.OrderPinned)
	require.True(t, result.DisplayForceCanonical)
	require.Equal(t, original.OrderIndex, result.OrderIndex)
	require.Equal(t, original.CreditedName, result.CreditedName)
	// Ownership-only edits leave the rendered output and generation unchanged.
	require.Equal(t, int64(2), loadArtifactPublicationMovie(t, db, "restore").RenderGeneration)
	require.NoError(t, db.Model(&original).Update("suppressed", true).Error)
	result, err = NewMovieCreditRepository(db).AddUserCredit(t.Context(), "restore", actress.ID)
	require.ErrorIs(t, err, ErrMovieCreditSuppressed)
	require.Nil(t, result)
	var suppressed models.MovieCredit
	require.NoError(t, db.First(&suppressed, original.ID).Error)
	require.True(t, suppressed.Suppressed)
}

func TestAddUserCreditValidationAndAmbiguity(t *testing.T) {
	db := newCreditTestDB(t)
	actress := seedUserCreditActress(t, db, "Valid")
	candidate := models.Actress{FirstName: "Candidate"}
	require.NoError(t, db.Create(&candidate).Error)
	for _, movie := range []models.Movie{{ContentID: "one", ID: "DUP"}, {ContentID: "two", ID: "DUP"}, {ContentID: "DUP", ID: "unique"}} {
		require.NoError(t, db.Create(&movie).Error)
	}
	repo := NewMovieCreditRepository(db)
	for _, tc := range []struct {
		name, movie string
		actress     uint
		want        error
	}{
		{"blank", " ", actress.ID, ErrInvalidLookup}, {"zero", "one", 0, ErrInvalidLookup},
		{"missing movie", "absent", actress.ID, ErrNotFound}, {"missing actress", "one", 99999, ErrNotFound},
		{"candidate", "one", candidate.ID, ErrMovieCreditUnverified}, {"cross-field ambiguity", "DUP", actress.ID, ErrMovieCreditAmbiguous},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := repo.AddUserCredit(t.Context(), tc.movie, tc.actress)
			require.ErrorIs(t, err, tc.want)
			require.Nil(t, result)
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := repo.AddUserCredit(ctx, "one", actress.ID)
	require.ErrorIs(t, err, context.Canceled)
	var count int64
	require.NoError(t, db.Model(&models.MovieCredit{}).Count(&count).Error)
	require.Zero(t, count)
}

func TestAddUserCreditSerializesIndependentWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credits.db")
	first := lifecycleSyncOpen(t, path)
	defer first.Close()
	second := lifecycleSyncOpen(t, path)
	defer second.Close()
	require.NoError(t, second.Exec("PRAGMA busy_timeout = 0").Error)
	seedArtifactPublicationMovie(t, first, "concurrent", 1, false)
	a := seedUserCreditActress(t, first, "First")
	b := seedUserCreditActress(t, first, "Second")
	admitted, conflict, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var admitOnce, conflictOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	matches := func(tx *gorm.DB) bool {
		return strings.HasPrefix(tx.Statement.SQL.String(), "UPDATE movies SET content_id = content_id WHERE 0")
	}
	require.NoError(t, first.Callback().Raw().After("gorm:raw").Register("hold_credit_writer", func(tx *gorm.DB) {
		if matches(tx) && tx.Error == nil {
			admitOnce.Do(func() { close(admitted); <-release })
		}
	}))
	require.NoError(t, second.Callback().Raw().After("gorm:raw").Register("observe_credit_conflict", func(tx *gorm.DB) {
		if matches(tx) && isLocked(tx.Error) {
			conflictOnce.Do(func() { close(conflict) })
		}
	}))
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	results := make(chan error, 2)
	go func() {
		_, err := NewMovieCreditRepository(first).AddUserCredit(ctx, "concurrent", a.ID)
		results <- err
	}()
	select {
	case <-admitted:
	case <-ctx.Done():
		t.Fatal("first writer never acquired write admission")
	}
	go func() {
		_, err := NewMovieCreditRepository(second).AddUserCredit(ctx, "concurrent", b.ID)
		results <- err
	}()
	select {
	case <-conflict:
	case <-ctx.Done():
		t.Fatal("second writer never observed SQLite lock contention")
	}
	unblock()
	require.NoError(t, <-results)
	require.NoError(t, <-results)
	credits, err := NewMovieCreditRepository(first).ListByMovie(t.Context(), "concurrent")
	require.NoError(t, err)
	require.Len(t, credits, 2)
	require.Equal(t, 0, credits[0].OrderIndex)
	require.Equal(t, 1, credits[1].OrderIndex)
	require.Equal(t, int64(3), loadArtifactPublicationMovie(t, first, "concurrent").RenderGeneration)
}

func TestUpsertDisplayTitleUsesHydratedCreditsAndInvalidatesOnce(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewMovieRepository(db)
	canonical := models.Actress{FirstName: "Canonical", LastName: "Person", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&canonical).Error)
	movie, err := repo.Upsert(t.Context(), &models.Movie{ID: "TITLE-001", Title: "Base", DisplayTitle: "Old", Actresses: []models.Actress{canonical}})
	require.NoError(t, err)
	movie.SkipCreditReconcile = true
	beforeGeneration := movie.RenderGeneration
	render := func(_ context.Context, loaded *models.Movie) string {
		require.Len(t, loaded.Credits, 1)
		require.NotNil(t, loaded.Credits[0].Actress)
		return loaded.Credits[0].Actress.FullName() + " " + loaded.Title
	}
	saved, err := UpsertWithDisplayTitle(t.Context(), repo, movie, nil, nil, render)
	require.NoError(t, err)
	require.Equal(t, "Person Canonical Base", saved.DisplayTitle)
	require.Equal(t, saved.DisplayTitle, movie.DisplayTitle, "family envelope aliases the incoming movie")
	require.True(t, saved.RenderDirty)
	require.Equal(t, beforeGeneration+1, saved.RenderGeneration)
	stored, err := repo.FindByID(t.Context(), movie.ID)
	require.NoError(t, err)
	require.Equal(t, saved.DisplayTitle, stored.DisplayTitle)
	require.Equal(t, saved.RenderGeneration, stored.RenderGeneration)
	saved.SkipCreditReconcile = true
	saved.DisplayTitle = "Provisional title before credit hydration"
	again, err := UpsertWithDisplayTitle(t.Context(), repo, saved, nil, nil, render)
	require.NoError(t, err)
	require.Equal(t, beforeGeneration+1, again.RenderGeneration, "unchanged final title must not advance generation")
}

func TestUpsertDisplayTitleRollsBackEveryFinalizationFailure(t *testing.T) {
	for _, stage := range []string{"title write", "render invalidation", "render state reload"} {
		t.Run(stage, func(t *testing.T) {
			db := newCreditTestDB(t)
			repo := NewMovieRepository(db)
			original, err := repo.Upsert(t.Context(), &models.Movie{ID: "TITLE-FAIL", Title: "Before", DisplayTitle: "Before derived"})
			require.NoError(t, err)
			candidate := original.Clone()
			candidate.Title = "After"
			rendered := false
			injected := errors.New("injected " + stage)
			name := "test:title-finalization"
			hook := func(tx *gorm.DB) {
				if !rendered || tx.Statement.Table != "movies" {
					return
				}
				if stage == "title write" || (stage == "render invalidation" && len(tx.Statement.Selects) == 0) || (stage == "render state reload" && strings.Join(tx.Statement.Selects, ",") == "render_dirty,render_generation") {
					tx.AddError(injected)
				}
			}
			if stage == "title write" {
				require.NoError(t, db.Callback().Update().Before("gorm:update").Register(name, hook))
				defer db.Callback().Update().Remove(name)
			} else {
				require.NoError(t, db.Callback().Query().Before("gorm:query").Register(name, hook))
				defer db.Callback().Query().Remove(name)
			}
			_, err = UpsertWithDisplayTitle(t.Context(), repo, candidate, nil, nil, func(context.Context, *models.Movie) string {
				rendered = true
				return "After derived"
			})
			require.ErrorIs(t, err, injected)
			rendered = false
			stored, err := repo.FindByID(t.Context(), original.ID)
			require.NoError(t, err)
			require.Equal(t, original.Title, stored.Title)
			require.Equal(t, original.DisplayTitle, stored.DisplayTitle)
			require.Equal(t, original.RenderGeneration, stored.RenderGeneration)
			require.Equal(t, original.DisplayTitle, candidate.DisplayTitle, "failed render must not be echoed as committed")
		})
	}
}

type titleLegacyRepository struct {
	MovieRepositoryInterface
	got *models.Movie
}

func (r *titleLegacyRepository) UpsertWithTranslations(_ context.Context, movie *models.Movie, _ []models.GenreTranslationData, _ []models.ActressTranslationData) (*models.Movie, error) {
	r.got = movie.Clone()
	return movie, nil
}

func TestUpsertDisplayTitleLegacyRepository(t *testing.T) {
	repo := &titleLegacyRepository{}
	movie := &models.Movie{Title: "Base"}
	_, err := UpsertWithDisplayTitle(t.Context(), repo, movie, nil, nil, func(context.Context, *models.Movie) string { return "Derived" })
	require.NoError(t, err)
	require.Equal(t, "Derived", repo.got.DisplayTitle)
	_, err = UpsertWithDisplayTitle(t.Context(), repo, movie, nil, nil, nil)
	require.NoError(t, err)
	require.Equal(t, "Derived", repo.got.DisplayTitle)
}

func TestDuplicateMovieReloadFailureRollsBackRecoveryWrites(t *testing.T) {
	db := newCreditTestDB(t)
	original := models.Movie{ContentID: "duplicate-reload", ID: "DUP-001", Title: "Original title", Genres: []models.Genre{{Name: "Original genre"}}}
	before, err := NewMovieRepository(db).Upsert(t.Context(), &original)
	require.NoError(t, err)

	pool, err := db.DB.DB()
	require.NoError(t, err)
	// Use the real SQLite primary-key violation, translated to the GORM error
	// handled by the duplicate-recovery helper. No insert result is fabricated.
	facade, err := gorm.Open(sqlite.Dialector{Conn: pool}, &gorm.Config{TranslateError: true, Logger: db.Config.Logger})
	require.NoError(t, err)
	repo := NewMovieRepository(&DB{DB: facade})
	reloadErr := errors.New("duplicate recovery reload unavailable")
	faults := 0
	const hook = "test:duplicate-recovery-reload-failure"
	require.NoError(t, facade.Callback().Query().Before("gorm:query").Register(hook, func(tx *gorm.DB) {
		if faults == 0 && tx.Statement.Table == "movies" && len(tx.Statement.Preloads) == 3 {
			faults++
			_ = tx.AddError(reloadErr)
		}
	}))
	t.Cleanup(func() { require.NoError(t, facade.Callback().Query().Remove(hook)) })

	incoming := models.Movie{ContentID: original.ContentID, ID: original.ID, Title: "Uncommitted replacement", Genres: []models.Genre{{Name: "Uncommitted genre"}}}
	var result *models.Movie
	err = facade.WithContext(t.Context()).Transaction(func(tx *gorm.DB) error {
		return repo.upserter.insertOrHandleDuplicateTx(tx, &incoming, &result)
	})
	require.ErrorIs(t, err, reloadErr)
	require.ErrorContains(t, err, "reload movie duplicate-reload")
	require.Equal(t, 1, faults, "failure must occur at the final preload after recovery writes")
	require.Nil(t, result, "an unreadable recovery result must not escape the transaction")

	after, err := NewMovieRepository(db).FindByID(t.Context(), original.ID)
	require.NoError(t, err)
	require.Equal(t, before, after, "movie fields and associations must remain unchanged")
	var rejectedGenres int64
	require.NoError(t, db.Model(&models.Genre{}).Where("name = ?", "Uncommitted genre").Count(&rejectedGenres).Error)
	require.Zero(t, rejectedGenres, "genre creation must roll back with the failed reload")

	// The same helper and database remain usable after the one-shot read fault.
	err = facade.WithContext(t.Context()).Transaction(func(tx *gorm.DB) error {
		return repo.upserter.insertOrHandleDuplicateTx(tx, &incoming, &result)
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, incoming.Title, result.Title)
	require.Len(t, result.Genres, 1)
	require.Equal(t, "Uncommitted genre", result.Genres[0].Name)
	require.Equal(t, before.CreatedAt, result.CreatedAt)
}

func TestMovieRepository_Deep_CreateDuplicateError(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewMovieRepository(db)

	movie1 := createTestMovie("IPX-DUP-001")
	err := repo.Create(context.TODO(), movie1)
	require.NoError(t, err)

	// Creating the same movie again should error (duplicate content_id)
	movie2 := createTestMovie("IPX-DUP-001")
	err = repo.Create(context.TODO(), movie2)
	assert.Error(t, err, "creating duplicate movie should error")
}

// movieEntityID (line 22): fallback to ID when ContentID is empty
func TestMovieEntityID_FallbackToID(t *testing.T) {
	m := &models.Movie{ContentID: "", ID: "ABC-123"}
	assert.Equal(t, "ABC-123", movieEntityID(m))
}

func TestMovieTagLegacyNormalizationRollsBackWithInvalidation(t *testing.T) {
	db := newDatabaseTestDB(t)
	movie := models.Movie{ContentID: "rollback-content", ID: "ROLLBACK-DISPLAY"}
	require.NoError(t, db.Create(&movie).Error)
	require.NoError(t, db.Create(&models.MovieTag{MovieID: movie.ID, Tag: "legacy"}).Error)
	require.NoError(t, db.Exec("CREATE TRIGGER fail_legacy_tag_generation BEFORE UPDATE OF render_generation ON movies BEGIN SELECT RAISE(ABORT, 'generation failure'); END").Error)
	repo := NewMovieTagRepository(db)
	require.Error(t, repo.RemoveTag(t.Context(), movie.ID, "legacy"))
	var row models.MovieTag
	require.NoError(t, db.Where("movie_id = ? AND tag = ?", movie.ID, "legacy").Take(&row).Error)
	_, generation := tagRenderState(t, db, movie.ContentID)
	require.Zero(t, generation)
}

func TestMovieTagAddExistingLegacyTagCanonicalizesWithoutConflict(t *testing.T) {
	db := newDatabaseTestDB(t)
	movie := models.Movie{ContentID: "legacy-add-content", ID: "LEGACY-ADD"}
	require.NoError(t, db.Create(&movie).Error)
	require.NoError(t, db.Create(&models.MovieTag{MovieID: movie.ID, Tag: "existing"}).Error)
	repo := NewMovieTagRepository(db)
	require.NoError(t, repo.AddTag(t.Context(), movie.ID, "existing"))
	var rows []models.MovieTag
	require.NoError(t, db.Where("tag = ?", "existing").Find(&rows).Error)
	require.Len(t, rows, 1)
	require.Equal(t, movie.ContentID, rows[0].MovieID)
	_, generation := tagRenderState(t, db, movie.ContentID)
	require.Zero(t, generation)
}

func TestMovieTagCanonicalizationFailurePaths(t *testing.T) {
	t.Run("empty key remains orphan", func(t *testing.T) {
		db := newDatabaseTestDB(t)
		key, err := resolveMovieTagKey(db.DB, "")
		require.NoError(t, err)
		require.Equal(t, movieTagKey{canonical: ""}, key)
	})
	t.Run("ambiguous display ID is rejected", func(t *testing.T) {
		db := newDatabaseTestDB(t)
		require.NoError(t, db.Create(&models.Movie{ContentID: "ambiguous-a", ID: "AMBIGUOUS"}).Error)
		require.NoError(t, db.Create(&models.Movie{ContentID: "ambiguous-b", ID: "AMBIGUOUS"}).Error)
		_, err := NewMovieTagRepository(db).GetTagsForMovie(t.Context(), "AMBIGUOUS")
		require.ErrorContains(t, err, "ambiguous")
	})
	t.Run("resolver query error", func(t *testing.T) {
		db := newDatabaseTestDB(t)
		require.NoError(t, db.Exec("DROP TABLE movies").Error)
		_, err := resolveMovieTagKey(db.DB, "missing-schema")
		require.Error(t, err)
	})
	for _, operation := range []struct {
		name string
		run  func(*MovieTagRepository) error
	}{
		{name: "add resolve", run: func(repo *MovieTagRepository) error { return repo.AddTag(t.Context(), "key", "tag") }},
		{name: "remove resolve", run: func(repo *MovieTagRepository) error { return repo.RemoveTag(t.Context(), "key", "tag") }},
		{name: "read resolve", run: func(repo *MovieTagRepository) error { _, err := repo.GetTagsForMovie(t.Context(), "key"); return err }},
	} {
		t.Run(operation.name, func(t *testing.T) {
			db := newDatabaseTestDB(t)
			require.NoError(t, db.Exec("DROP TABLE movies").Error)
			require.Error(t, operation.run(NewMovieTagRepository(db)))
		})
	}
	t.Run("add legacy lookup", func(t *testing.T) {
		db := newDatabaseTestDB(t)
		movie := models.Movie{ContentID: "lookup-error-content", ID: "LOOKUP-ERROR"}
		require.NoError(t, db.Create(&movie).Error)
		require.NoError(t, db.Exec("DROP TABLE movie_tags").Error)
		require.Error(t, NewMovieTagRepository(db).AddTag(t.Context(), movie.ID, "tag"))
	})
	for _, trigger := range []struct {
		name          string
		sql           string
		seedCanonical bool
	}{
		{name: "delete", seedCanonical: true, sql: "CREATE TRIGGER fail_legacy_delete BEFORE DELETE ON movie_tags BEGIN SELECT RAISE(ABORT, 'delete failure'); END"},
		{name: "update", sql: "CREATE TRIGGER fail_legacy_update BEFORE UPDATE OF movie_id ON movie_tags BEGIN SELECT RAISE(ABORT, 'update failure'); END"},
	} {
		t.Run("normalize "+trigger.name, func(t *testing.T) {
			db := newDatabaseTestDB(t)
			movie := models.Movie{ContentID: "normalize-" + trigger.name, ID: "NORMALIZE-" + trigger.name}
			require.NoError(t, db.Create(&movie).Error)
			require.NoError(t, db.Create(&models.MovieTag{MovieID: movie.ID, Tag: "tag"}).Error)
			if trigger.seedCanonical {
				require.NoError(t, db.Create(&models.MovieTag{MovieID: movie.ContentID, Tag: "tag"}).Error)
			}
			require.NoError(t, db.Exec(trigger.sql).Error)
			require.Error(t, NewMovieTagRepository(db).RemoveTag(t.Context(), movie.ID, "missing"))
		})
	}
	t.Run("invalidation finds no row", func(t *testing.T) {
		db := newDatabaseTestDB(t)
		movie := models.Movie{ContentID: "vanishing-content", ID: "VANISHING"}
		require.NoError(t, db.Create(&movie).Error)
		require.NoError(t, db.Exec("CREATE TRIGGER vanish_before_tag_invalidation BEFORE UPDATE OF render_generation ON movies BEGIN DELETE FROM movies WHERE content_id = OLD.content_id; SELECT RAISE(IGNORE); END").Error)
		repo := NewMovieTagRepository(db)
		require.Error(t, repo.AddTag(t.Context(), movie.ID, "tag"))
		var count int64
		require.NoError(t, db.Model(&models.MovieTag{}).Where("tag = ?", "tag").Count(&count).Error)
		require.Zero(t, count)
		require.NoError(t, db.First(&models.Movie{}, "content_id = ?", movie.ContentID).Error)
	})
}

func TestMovieTagAddNormalizationFailureRollsBackAndCanRetry(t *testing.T) {
	db := newDatabaseTestDB(t)
	movie := tagRenderMovie(t, db, "normalization-rollback")
	repo := NewMovieTagRepository(db)

	// Normalization first removes a duplicate legacy row, then moves the
	// remaining legacy-only row. Reject the latter after the deletion has run.
	seed := []models.MovieTag{
		{MovieID: movie.ContentID, Tag: "shared"},
		{MovieID: movie.ID, Tag: "shared"},
		{MovieID: movie.ID, Tag: "legacy-only"},
	}
	require.NoError(t, db.Create(&seed).Error)
	var before []models.MovieTag
	require.NoError(t, db.Order("id ASC").Find(&before).Error)
	var movieBefore models.Movie
	require.NoError(t, db.First(&movieBefore, "content_id = ?", movie.ContentID).Error)
	require.NoError(t, db.Exec(`CREATE TRIGGER reject_tag_normalization_update
		BEFORE UPDATE OF movie_id ON movie_tags
		WHEN NOT EXISTS (SELECT 1 FROM movie_tags
			WHERE movie_id = 'DISPLAY-normalization-rollback' AND tag = 'shared')
		BEGIN SELECT RAISE(ABORT, 'owned normalization update rejected'); END`).Error)

	err := repo.AddTag(t.Context(), movie.ID, "new")
	require.ErrorContains(t, err, "normalize movie tag key "+movie.ID)
	require.ErrorContains(t, err, "owned normalization update rejected")

	// Check physical rows, not only GetTagsForMovie: its canonicalized view
	// would hide the loss of the duplicate legacy row if rollback were broken.
	var after []models.MovieTag
	require.NoError(t, db.Order("id ASC").Find(&after).Error)
	require.Equal(t, before, after, "restore deleted legacy duplicate and do not add the requested tag")
	var movieAfter models.Movie
	require.NoError(t, db.First(&movieAfter, "content_id = ?", movie.ContentID).Error)
	require.Equal(t, movieBefore, movieAfter, "failed normalization must not change movie or render state")

	// Removing only the owned fault permits the same public operation to
	// complete, canonicalizing old rows and invalidating rendering once.
	require.NoError(t, db.Exec("DROP TRIGGER reject_tag_normalization_update").Error)
	require.NoError(t, repo.AddTag(t.Context(), movie.ID, "new"))
	var retried []models.MovieTag
	require.NoError(t, db.Order("tag ASC").Find(&retried).Error)
	require.Len(t, retried, 3)
	for _, tag := range retried {
		require.Equal(t, movie.ContentID, tag.MovieID)
	}
	require.Equal(t, "legacy-only", retried[0].Tag)
	require.Equal(t, seed[2].ID, retried[0].ID, "legacy-only row is moved, not recreated")
	require.Equal(t, "new", retried[1].Tag)
	require.Equal(t, "shared", retried[2].Tag)
	require.Equal(t, seed[0].ID, retried[2].ID, "canonical duplicate survives normalization")
	tags, err := repo.GetTagsForMovie(t.Context(), movie.ID)
	require.NoError(t, err)
	require.Equal(t, []string{"legacy-only", "new", "shared"}, tags)
	dirty, generation := tagRenderState(t, db, movie.ContentID)
	require.True(t, dirty)
	require.Equal(t, movieBefore.RenderGeneration+1, generation)
}

func tagRenderMovie(t *testing.T, db *DB, contentID string) models.Movie {
	t.Helper()
	movie := models.Movie{ContentID: contentID, ID: "DISPLAY-" + contentID}
	require.NoError(t, db.Create(&movie).Error)
	return movie
}

func tagRenderState(t *testing.T, db *DB, contentID string) (bool, int64) {
	t.Helper()
	var movie models.Movie
	require.NoError(t, db.Select("render_dirty", "render_generation").First(&movie, "content_id = ?", contentID).Error)
	return movie.RenderDirty, movie.RenderGeneration
}

func TestMovieTagConcurrentMutationsDoNotLoseGeneration(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "tags.sqlite")
	db, err := New(&Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	t.Cleanup(func() { _ = db.Close() })
	movie := tagRenderMovie(t, db, "tag-concurrent")
	repo := NewMovieTagRepository(db)

	const mutations = 8
	start := make(chan struct{})
	errs := make(chan error, mutations)
	var wg sync.WaitGroup
	for i := 0; i < mutations; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs <- repo.AddTag(context.Background(), movie.ID, fmt.Sprintf("tag-%d", i))
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	_, generation := tagRenderState(t, db, movie.ContentID)
	require.EqualValues(t, mutations, generation)
	tags, err := repo.GetTagsForMovie(t.Context(), movie.ContentID)
	require.NoError(t, err)
	require.Len(t, tags, mutations)
}

// The public logger boundary runs after the missing lookup releases its rows.
// It coordinates a real competing repository write without changing SQL,
// query results, or driver errors.
type movieTranslationLookupRendezvous struct {
	logger.Interface
	miss       chan struct{}
	writerDone chan struct{}
	once       sync.Once
	duplicates atomic.Int32
}

func (l *movieTranslationLookupRendezvous) Trace(ctx context.Context, begin time.Time, sql func() (string, int64), err error) {
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		l.duplicates.Add(1)
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		query, _ := sql()
		if strings.Contains(query, "`movie_translations`") {
			l.once.Do(func() {
				close(l.miss)
				select {
				case <-l.writerDone:
				case <-ctx.Done():
				}
			})
		}
	}
	l.Interface.Trace(ctx, begin, sql, err)
}

// Movie translations have a private repository constructor, so this sibling of
// the external actress/genre contract lives in package database. TranslateError
// remains an explicit caller option, not a change to database.New's defaults.
func TestMovieTranslationDuplicateRecoveryPreservesWinnerWhenUpdatePolicyRejects(t *testing.T) {
	db, err := New(&Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "race.db"), LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	require.False(t, db.Config.TranslateError)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	movie := createTestMovie("MOVIE-TRANSLATION-RACE")
	require.NoError(t, NewMovieRepository(db).Create(ctx, movie))
	gate := &movieTranslationLookupRendezvous{Interface: db.Config.Logger, miss: make(chan struct{}), writerDone: make(chan struct{})}
	pool, err := db.DB.DB()
	require.NoError(t, err)
	facade, err := gorm.Open(sqlite.Dialector{Conn: pool}, &gorm.Config{TranslateError: true, Logger: gate, NowFunc: db.Config.NowFunc})
	require.NoError(t, err)
	ordinary := newMovieTranslationRepository(db)
	competing := newMovieTranslationRepository(&DB{DB: facade})
	created := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	winner := &models.MovieTranslation{MovieID: movie.ContentID, Language: "en", Title: "Winning title", Description: "Winning description", SourceName: "winner", CreatedAt: created}
	loser := &models.MovieTranslation{MovieID: movie.ContentID, Language: "en", Title: "Replacement title", Description: "Replacement description", SourceName: "loser"}
	require.NoError(t, db.Exec("CREATE TRIGGER reject_movie_translation_replacement BEFORE UPDATE ON movie_translations BEGIN SELECT RAISE(ABORT, 'movie translation replacement policy'); END").Error)
	writerResult := make(chan error, 1)
	var winnerSnapshot *models.MovieTranslation
	go func() {
		defer close(gate.writerDone)
		select {
		case <-gate.miss:
			err := ordinary.Upsert(ctx, winner)
			if err == nil {
				winnerSnapshot, err = ordinary.base.findByOwnerAndLanguage(ctx, movie.ContentID, "en")
			}
			writerResult <- err
		case <-ctx.Done():
			writerResult <- ctx.Err()
		}
	}()
	t.Cleanup(func() { cancel(); <-gate.writerDone })
	err = competing.Upsert(ctx, loser)
	require.NoError(t, <-writerResult)
	require.EqualValues(t, 1, gate.duplicates.Load(), "losing insert must hit a real translated unique constraint")
	var constraint sqlite3.Error
	require.ErrorAs(t, err, &constraint)
	require.Equal(t, sqlite3.ErrConstraintTrigger, constraint.ExtendedCode)
	require.ErrorContains(t, err, "update translation "+movie.ContentID+"/en")
	require.ErrorContains(t, err, "movie translation replacement policy")
	require.Equal(t, winner.ID, loser.ID)
	require.Equal(t, winner.CreatedAt, loser.CreatedAt)
	stored, err := ordinary.base.findByOwnerAndLanguage(ctx, movie.ContentID, "en")
	require.NoError(t, err)
	require.Equal(t, winnerSnapshot, stored, "failed recovery must preserve winner fields, identity, and timestamps")
	var count int64
	require.NoError(t, db.Model(&models.MovieTranslation{}).Count(&count).Error)
	require.EqualValues(t, 1, count)
	require.NoError(t, db.Exec("DROP TRIGGER reject_movie_translation_replacement").Error)
	require.NoError(t, competing.Upsert(ctx, loser))
	stored, err = ordinary.base.findByOwnerAndLanguage(ctx, movie.ContentID, "en")
	require.NoError(t, err)
	require.Equal(t, winner.ID, stored.ID)
	require.Equal(t, winner.CreatedAt, stored.CreatedAt)
	require.Equal(t, loser.Title, stored.Title)
	require.Equal(t, loser.Description, stored.Description)
	require.Equal(t, loser.SourceName, stored.SourceName)
	require.NoError(t, db.Model(&models.MovieTranslation{}).Count(&count).Error)
	require.EqualValues(t, 1, count)
	require.False(t, db.Config.TranslateError, "facade options must not mutate the owning database")
}

func TestNormalizedInputCastDoesNotEscapeOuterRollback(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewMovieRepository(db)
	saved, err := repo.Upsert(t.Context(), &models.Movie{ID: "ROLLBACK", ContentID: "rollback", Actresses: []models.Actress{{FirstName: "Original"}}})
	require.NoError(t, err)
	candidate := saved.Clone()
	candidate.Actresses = append(candidate.Actresses, candidate.Actresses[0])
	sentinel := errors.New("outer envelope failure")
	err = db.WithEditTx(t.Context(), func(u EditUnit) error {
		accepted, err := u.Movies.Upsert(t.Context(), candidate)
		require.NoError(t, err)
		require.Len(t, candidate.Actresses, 1)
		require.Equal(t, accepted.Actresses, candidate.Actresses)
		return sentinel
	})
	require.ErrorIs(t, err, sentinel)
	persisted, err := repo.FindByContentID(t.Context(), saved.ContentID)
	require.NoError(t, err)
	require.Equal(t, saved.Actresses, persisted.Actresses)
}

func creditCoverageUpserter(db *DB) *MovieUpserter {
	return NewMovieUpserter(db.Repositories().MovieRepo.(*MovieRepository))
}

func creditCoverageMovie(t *testing.T, db *DB, id string) *models.Movie {
	t.Helper()
	movie := &models.Movie{ContentID: id, ID: id, Title: id}
	require.NoError(t, db.Create(movie).Error)
	return movie
}

func creditCoverageRepos(db *DB) (*CreditCollisionRepository, *ActressAliasRepository) {
	return NewCreditCollisionRepository(db), NewActressAliasRepository(db)
}

func TestRecordFieldCollisionsTxBranches(t *testing.T) {
	db := newCreditTestDB(t)
	u := creditCoverageUpserter(db)
	movie := creditCoverageMovie(t, db, "field-branches")
	actress := models.Actress{LastName: "Real", FirstName: "Name", ThumbURL: "real.jpg", Verified: true}
	require.NoError(t, db.Create(&actress).Error)
	credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: actress.ID, Scraped: models.Actress{LastName: "Real", FirstName: "Name", ThumbURL: "real.jpg"}}
	require.NoError(t, db.Create(&credit).Error)
	collisions, _ := creditCoverageRepos(db)
	require.NoError(t, u.recordFieldCollisionsTx(db.DB, collisions, &credit, &actress, CollisionPolicyBlock, nil))

	credit.CreditedName = "Different Name"
	credit.ReportedThumbURL = "different.jpg"
	require.NoError(t, u.recordFieldCollisionsTx(db.DB, collisions, &credit, &actress, CollisionPolicyBlock, nil))
	var existing models.CreditCollision
	require.NoError(t, db.First(&existing, "credit_id = ? AND field = ?", credit.ID, models.CreditFieldCreditedName).Error)
	existing.Status = models.CollisionStatusResolved
	require.NoError(t, db.Save(&existing).Error)
	require.NoError(t, u.recordFieldCollisionsTx(db.DB, collisions, &credit, &actress, CollisionPolicyAutoKeep, nil))
}

func TestPersistCreditsTxQueryAndIdentityErrors(t *testing.T) {
	t.Run("credit list", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.NoError(t, db.Migrator().DropTable(&models.MovieCredit{}))
		err := creditCoverageUpserter(db).persistCreditsTx(db.DB, &models.Movie{ContentID: "missing", Credits: []models.MovieCredit{}})
		require.Error(t, err)
	})
	t.Run("collision list", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.NoError(t, db.Migrator().DropTable(&models.CreditCollision{}))
		err := creditCoverageUpserter(db).persistCreditsTx(db.DB, &models.Movie{ContentID: "missing", Credits: []models.MovieCredit{}})
		require.Error(t, err)
	})
	t.Run("identity", func(t *testing.T) {
		db := newCreditTestDB(t)
		name := "coverage:identity-query"
		require.NoError(t, db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "actresses" {
				_ = tx.AddError(errors.New("identity query failed"))
			}
		}))
		defer func() { _ = db.Callback().Query().Remove(name) }()
		err := creditCoverageUpserter(db).persistCreditsTx(db.DB, &models.Movie{ContentID: "identity-error", Credits: []models.MovieCredit{{CreditedName: "New Person"}}})
		require.Error(t, err)
	})
	t.Run("identity collision reconciliation", func(t *testing.T) {
		db := newCreditTestDB(t)
		movie := creditCoverageMovie(t, db, "identity-collision-reconcile-error")
		injectDatabaseCallbackError(t, db, "update", "credit_collisions", 1)
		movie.Credits = []models.MovieCredit{{CreditedName: "New Person"}}
		require.Error(t, creditCoverageUpserter(db).persistCreditsTx(db.DB, movie))
	})
}

func TestPersistCreditsTxWriteErrors(t *testing.T) {
	t.Run("credit upsert through public path", func(t *testing.T) {
		db := newCreditTestDB(t)
		name := "coverage:credit-create"
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "movie_credits" {
				_ = tx.AddError(errors.New("credit create failed"))
			}
		}))
		defer func() { _ = db.Callback().Create().Remove(name) }()
		movie := creditMovie("credit-write-error", []models.MovieCredit{{CreditedName: "New Person"}})
		_, err := db.Repositories().MovieRepo.UpsertWithTranslations(context.Background(), movie, nil, nil)
		require.Error(t, err)
	})
	t.Run("ambiguous collision", func(t *testing.T) {
		db := newCreditTestDB(t)
		u := creditCoverageUpserter(db)
		movie := creditCoverageMovie(t, db, "ambiguous-write-error")
		for _, first := range []string{"One", "Two"} {
			a := models.Actress{JapaneseName: "同名", FirstName: first, Verified: true}
			require.NoError(t, db.Create(&a).Error)
		}
		name := "coverage:ambiguous-collision-create"
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "credit_collisions" {
				_ = tx.AddError(errors.New("collision create failed"))
			}
		}))
		defer func() { _ = db.Callback().Create().Remove(name) }()
		movie.Credits = []models.MovieCredit{{CreditedName: "同名", Scraped: models.Actress{JapaneseName: "同名"}}}
		require.Error(t, u.persistCreditsTx(db.DB, movie))
	})
	t.Run("field collision", func(t *testing.T) {
		db := newCreditTestDB(t)
		u := creditCoverageUpserter(db)
		movie := creditCoverageMovie(t, db, "field-write-error")
		a := models.Actress{DMMID: 7201, LastName: "Real", FirstName: "Name", Verified: true}
		require.NoError(t, db.Create(&a).Error)
		name := "coverage:field-collision-create"
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "credit_collisions" {
				_ = tx.AddError(errors.New("collision create failed"))
			}
		}))
		defer func() { _ = db.Callback().Create().Remove(name) }()
		movie.Credits = []models.MovieCredit{{CreditedName: "Wrong Name", Scraped: models.Actress{DMMID: a.DMMID}}}
		require.Error(t, u.persistCreditsTx(db.DB, movie))
	})
}

func TestRecordFieldCollisionsTxErrors(t *testing.T) {
	cases := []struct {
		name       string
		operation  string
		table      string
		policy     CollisionPolicy
		trusted    map[string]bool
		createFail bool
	}{
		{name: "record", operation: "create", table: "credit_collisions", policy: CollisionPolicyBlock, createFail: true},
		{name: "reconcile", operation: "update", table: "credit_collisions", policy: CollisionPolicyBlock},
		{name: "resolve", operation: "update", table: "credit_collisions", policy: CollisionPolicyAutoKeep},
		{name: "force canonical", operation: "update", table: "movie_credits", policy: CollisionPolicyAutoKeep},
		{name: "alias", operation: "create", table: "actress_aliases", policy: CollisionPolicyAutoAlias, trusted: map[string]bool{"trusted": true}, createFail: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newCreditTestDB(t)
			u := creditCoverageUpserter(db)
			movie := creditCoverageMovie(t, db, "field-error-"+strings.ReplaceAll(tc.name, " ", "-"))
			actress := models.Actress{LastName: "Real", FirstName: "Name", Verified: true}
			require.NoError(t, db.Create(&actress).Error)
			credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: actress.ID, CreditedName: "Wrong Name", Source: "trusted"}
			require.NoError(t, db.Create(&credit).Error)
			collisions, _ := creditCoverageRepos(db)
			callbackName := "coverage:field-error:" + tc.name
			updates := 0
			inject := func(tx *gorm.DB) {
				if tx.Statement == nil || tx.Statement.Table != tc.table {
					return
				}
				updates++
				if tc.name != "resolve" || updates == 3 {
					_ = tx.AddError(errors.New("injected " + tc.name))
				}
			}
			if tc.operation == "create" {
				require.NoError(t, db.Callback().Create().Before("gorm:create").Register(callbackName, inject))
				defer func() { _ = db.Callback().Create().Remove(callbackName) }()
			} else {
				require.NoError(t, db.Callback().Update().Before("gorm:update").Register(callbackName, inject))
				defer func() { _ = db.Callback().Update().Remove(callbackName) }()
			}
			err := u.recordFieldCollisionsTx(db.DB, collisions, &credit, &actress, tc.policy, tc.trusted)
			require.Error(t, err)
		})
	}
}

func TestPersistCreditsTxProjectionErrors(t *testing.T) {
	t.Run("delete collisions", func(t *testing.T) {
		db := newCreditTestDB(t)
		u := creditCoverageUpserter(db)
		movie := creditCoverageMovie(t, db, "reconcile-delete-collisions-error")
		a := models.Actress{FirstName: "Absent", Verified: true}
		require.NoError(t, db.Create(&a).Error)
		credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: a.ID, Origin: "scrape"}
		require.NoError(t, db.Create(&credit).Error)
		name := "coverage:delete-collisions"
		require.NoError(t, db.Callback().Raw().Before("gorm:raw").Register(name, func(tx *gorm.DB) {
			if tx.Statement != nil && strings.Contains(tx.Statement.SQL.String(), "DELETE FROM credit_collisions") {
				_ = tx.AddError(errors.New("delete collisions failed"))
			}
		}))
		defer func() { _ = db.Callback().Raw().Remove(name) }()
		movie.Credits = []models.MovieCredit{}
		require.Error(t, u.persistCreditsTx(db.DB, movie))
	})
	t.Run("ensure actresses", func(t *testing.T) {
		db := newCreditTestDB(t)
		u := creditCoverageUpserter(db)
		movie := creditCoverageMovie(t, db, "ensure-actresses-error")
		a := models.Actress{DMMID: 7301, LastName: "Real", FirstName: "Name", Verified: true}
		require.NoError(t, db.Create(&a).Error)
		queries := 0
		name := "coverage:ensure-actresses"
		require.NoError(t, db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "actresses" {
				queries++
				if queries == 3 {
					_ = tx.AddError(errors.New("ensure actresses failed"))
				}
			}
		}))
		defer func() { _ = db.Callback().Query().Remove(name) }()
		movie.Credits = []models.MovieCredit{{CreditedName: "Real Name", Scraped: models.Actress{DMMID: a.DMMID}}}
		require.Error(t, u.persistCreditsTx(db.DB, movie))
	})
	t.Run("replace association", func(t *testing.T) {
		db := newCreditTestDB(t)
		u := creditCoverageUpserter(db)
		movie := creditCoverageMovie(t, db, "replace-association-error")
		a := models.Actress{DMMID: 7302, LastName: "Real", FirstName: "Name", Verified: true}
		require.NoError(t, db.Create(&a).Error)
		name := "coverage:replace-association"
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "movie_actresses" {
				_ = tx.AddError(errors.New("replace association failed"))
			}
		}))
		defer func() { _ = db.Callback().Create().Remove(name) }()
		movie.Credits = []models.MovieCredit{{CreditedName: "Real Name", Scraped: models.Actress{DMMID: a.DMMID}}}
		require.Error(t, u.persistCreditsTx(db.DB, movie))
	})
}

func TestPersistCreditsTxReconcileErrors(t *testing.T) {
	cases := []struct {
		name      string
		operation string
		table     string
	}{
		{name: "close collisions", operation: "update", table: "credit_collisions"},
		{name: "delete credit", operation: "delete", table: "movie_credits"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newCreditTestDB(t)
			u := creditCoverageUpserter(db)
			movie := creditCoverageMovie(t, db, "reconcile-error-"+strings.ReplaceAll(tc.name, " ", "-"))
			a := models.Actress{FirstName: "Absent", Verified: true}
			require.NoError(t, db.Create(&a).Error)
			credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: a.ID, Origin: "scrape"}
			require.NoError(t, db.Create(&credit).Error)
			callbackName := "coverage:reconcile-error:" + tc.name
			inject := func(tx *gorm.DB) {
				if tx.Statement != nil && tx.Statement.Table == tc.table {
					_ = tx.AddError(errors.New("injected " + tc.name))
				}
			}
			if tc.operation == "update" {
				require.NoError(t, db.Callback().Update().Before("gorm:update").Register(callbackName, inject))
				defer func() { _ = db.Callback().Update().Remove(callbackName) }()
			} else {
				require.NoError(t, db.Callback().Delete().Before("gorm:delete").Register(callbackName, inject))
				defer func() { _ = db.Callback().Delete().Remove(callbackName) }()
			}
			movie.Credits = []models.MovieCredit{}
			require.Error(t, u.persistCreditsTx(db.DB, movie))
		})
	}
}

// Snapshot the durable rows, not the operation-owned movie: upsert is allowed to
// resolve IDs in its input even when its transaction ultimately rolls back.
func moviePersistenceRows(t *testing.T, db *gorm.DB) map[string][]map[string]any {
	t.Helper()
	rows := make(map[string][]map[string]any)
	for _, table := range []struct{ name, order string }{
		{"movies", "content_id"}, {"actresses", "id"}, {"genres", "id"},
		{"movie_credits", "id"}, {"credit_collisions", "id"}, {"actress_aliases", "id"},
		{"movie_translations", "id"}, {"actress_translations", "id"}, {"genre_translations", "id"},
		{"movie_credit_reassignments", "id"},
		{"movie_actresses", "movie_content_id, actress_id"}, {"movie_genres", "movie_content_id, genre_id"},
	} {
		var records []map[string]any
		require.NoError(t, db.Session(&gorm.Session{NewDB: true}).Table(table.name).Order(table.order).Find(&records).Error)
		rows[table.name] = records
	}
	return rows
}

func moviePersistenceFixture(t *testing.T) (*DB, *models.Movie, models.Actress) {
	t.Helper()
	db := newCreditTestDB(t)
	actress := models.Actress{DMMID: 879001, LastName: "Canonical", FirstName: "Person", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&actress).Error)
	genre := models.Genre{Name: "Original genre"}
	require.NoError(t, db.Create(&genre).Error)
	var target *models.Movie
	for _, contentID := range []string{"persistence-target", "persistence-unrelated"} {
		movie := &models.Movie{
			ContentID: contentID, ID: strings.ToUpper(contentID), Title: "Original title",
			Actresses: []models.Actress{actress}, Genres: []models.Genre{genre},
			Translations: []models.MovieTranslation{{Language: "en", Title: "Original translation", SettingsHash: "original"}},
		}
		require.NoError(t, db.Create(movie).Error)
		credit := models.MovieCredit{
			MovieContentID: contentID, ActressID: actress.ID, CreditedName: actress.FullName(),
			Origin: "user", UserOverride: true, OverrideName: "Curated display", OrderPinned: true, OrderIndex: 7,
		}
		require.NoError(t, db.Create(&credit).Error)
		require.NoError(t, db.Create(&models.CreditCollision{
			CreditID: credit.ID, MovieContentID: contentID, Field: models.CreditFieldReportedThumb,
			ReportedValue: "curated-evidence.jpg", CanonicalValue: "canonical.jpg", Status: models.CollisionStatusOpen, UserPinned: true,
		}).Error)
		if target == nil {
			target = movie
		}
	}
	require.NoError(t, db.Create(&models.ActressAlias{AliasName: "Existing alias", CanonicalName: actress.FullName()}).Error)
	require.NoError(t, db.Create(&models.ActressTranslation{ActressID: actress.ID, Language: "en", FirstName: "Original actress"}).Error)
	require.NoError(t, db.Create(&models.GenreTranslation{GenreID: genre.ID, Language: "en", Name: "Original genre translation"}).Error)
	return db, target, actress
}

func moviePersistenceInput(movie *models.Movie, actress models.Actress) *models.Movie {
	return &models.Movie{
		ContentID: movie.ContentID, ID: movie.ID, Title: "Updated title",
		Genres: []models.Genre{{Name: "New genre"}}, Actresses: []models.Actress{actress},
		Translations: []models.MovieTranslation{{Language: "en", Title: "Updated translation", SettingsHash: "updated"}},
		CreditPolicy: "auto_alias", TrustedCollisionSources: []string{"trusted"},
		Credits: []models.MovieCredit{{
			ActressID: actress.ID, CreditedName: "New stage name", Source: "trusted", Origin: "scrape",
			Scraped: models.Actress{DMMID: actress.DMMID, LastName: "New", FirstName: "Stage"},
		}},
	}
}

func moviePersistenceHasWhere(tx *gorm.DB, sql string) bool {
	where, ok := tx.Statement.Clauses["WHERE"].Expression.(clause.Where)
	if !ok {
		return false
	}
	for _, expression := range where.Exprs {
		if expression, ok := expression.(clause.Expr); ok && expression.SQL == sql {
			return true
		}
	}
	return false
}

// Fail exactly one identified query boundary after SQLite has read the row but
// before GORM preloads associations. No rows or schema are sabotaged, and no
// query-count assumptions couple the test to unrelated resolver work.
func failMoviePersistenceQuery(t *testing.T, db *DB, match func(*gorm.DB) bool) (error, *int, *map[string][]map[string]any) {
	t.Helper()
	failure := errors.New("movie persistence read failed")
	fired := 0
	var inTransaction map[string][]map[string]any
	name := "test:movie-persistence-read"
	require.NoError(t, db.Callback().Query().After("gorm:query").Before("gorm:preload").Register(name, func(tx *gorm.DB) {
		if fired == 0 && tx.Error == nil && match(tx) {
			fired++
			inTransaction = moviePersistenceRows(t, tx)
			_ = tx.AddError(failure)
		}
	}))
	t.Cleanup(func() { require.NoError(t, db.Callback().Query().Remove(name)) })
	return failure, &fired, &inTransaction
}

func TestMovieUpserterPersistenceFailureRollback(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		prepare    func(*models.Movie)
		match      func(*gorm.DB) bool
		writes     bool
	}{
		{
			name: "display ID fallback", want: "find movie PERSISTENCE-TARGET",
			prepare: func(movie *models.Movie) { movie.ContentID = "not-persisted" },
			match: func(tx *gorm.DB) bool {
				return tx.Statement.Table == "movies" && moviePersistenceHasWhere(tx, "id = ?")
			},
		},
		{
			name: "legacy actress primary key", want: "ensure actresses for movie persistence-target",
			prepare: func(movie *models.Movie) { movie.Credits = nil },
			match: func(tx *gorm.DB) bool {
				_, singleActress := tx.Statement.Dest.(*models.Actress)
				return singleActress && strings.Contains(tx.Statement.SQL.String(), "WHERE `actresses`.`id` = ?")
			},
			writes: true,
		},
		{
			name: "credit projection primary key", want: "movie persistence read failed",
			match: func(tx *gorm.DB) bool {
				_, singleActress := tx.Statement.Dest.(*models.Actress)
				return singleActress && strings.Contains(tx.Statement.SQL.String(), "WHERE `actresses`.`id` = ?")
			},
			writes: true,
		},
		{
			name: "translation identity", want: "reload resolved credit actresses for translations",
			match: func(tx *gorm.DB) bool {
				return tx.Statement.Table == "actresses" && moviePersistenceHasWhere(tx, "id IN ?")
			},
			writes: true,
		},
		{
			name: "genre translation carry fields", want: "save movie persistence-target: reload genres persistence-target",
			match: func(tx *gorm.DB) bool {
				return tx.Statement.Table == "genres" && strings.Contains(tx.Statement.SQL.String(), "JOIN `movie_genres`")
			},
			writes: true,
		},
		{
			name: "actress translation carry fields", want: "save movie persistence-target: reload actresses persistence-target",
			match: func(tx *gorm.DB) bool {
				return tx.Statement.Table == "actresses" && strings.Contains(tx.Statement.SQL.String(), "JOIN `movie_actresses`")
			},
			writes: true,
		},
		{
			name: "post write movie reload", want: "reload movie persistence-target",
			match: func(tx *gorm.DB) bool {
				movie, ok := tx.Statement.Dest.(*models.Movie)
				return ok && movie.Title == "Updated title" && len(tx.Statement.Preloads) == 3
			},
			writes: true,
		},
		{
			name: "post write movie credits reload", want: "list credits for movie persistence-target",
			match: func() func(*gorm.DB) bool {
				sawReload := false
				return func(tx *gorm.DB) bool {
					if movie, ok := tx.Statement.Dest.(*models.Movie); ok && movie.Title == "Updated title" && len(tx.Statement.Preloads) == 3 {
						sawReload = true
						return false
					}
					_, ok := tx.Statement.Dest.(*[]models.MovieCredit)
					return sawReload && ok && tx.Statement.Table == "movie_credits" && len(tx.Statement.Preloads) == 1
				}
			}(),
			writes: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, existing, actress := moviePersistenceFixture(t)
			before := moviePersistenceRows(t, db.DB)
			input := moviePersistenceInput(existing, actress)
			if tc.prepare != nil {
				tc.prepare(input)
			}
			failure, fired, inTransaction := failMoviePersistenceQuery(t, db, tc.match)
			result, err := creditCoverageUpserter(db).UpsertWithTranslations(t.Context(), input,
				[]models.GenreTranslationData{{GenreIndex: 0, Language: "en", Name: "New translated genre"}},
				[]models.ActressTranslationData{{ActressIndex: 0, Language: "en", FirstName: "New translated actress"}})
			require.Equal(t, 1, *fired, "must exercise the intended database boundary")
			require.ErrorIs(t, err, failure)
			require.ErrorContains(t, err, tc.want)
			require.Nil(t, result)
			if tc.writes {
				require.Len(t, (*inTransaction)["genres"], len(before["genres"])+1, "a real write must precede the injected failure")
			}
			if tc.name == "translation identity" || tc.name == "post write movie reload" {
				require.Len(t, (*inTransaction)["actress_aliases"], len(before["actress_aliases"])+1, "credit reconciliation must have created the accepted alias")
				require.NotEqual(t, before["movie_credits"], (*inTransaction)["movie_credits"])
			}
			if tc.name == "post write movie reload" {
				for _, table := range []string{"movies", "movie_genres", "movie_translations", "actress_translations", "genre_translations"} {
					require.NotEqual(t, before[table], (*inTransaction)[table], table+" must be written before reload")
				}
			}
			require.Equal(t, before, moviePersistenceRows(t, db.DB), "rollback must restore every row, including curated and unrelated records")
		})
	}
}

func legacyCastErrorFixture(t *testing.T, suppressed bool) (*DB, *MovieRepository, models.Movie, models.Actress, models.MovieCredit) {
	t.Helper()
	db := newCreditTestDB(t)
	repo := NewMovieRepository(db)
	movie := models.Movie{ContentID: "legacy-error", ID: "LEGACY-ERROR"}
	actress := models.Actress{FirstName: "Existing", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&movie).Error)
	require.NoError(t, db.Create(&actress).Error)
	credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: actress.ID, Origin: string(models.CreditOriginScrape), Suppressed: suppressed}
	require.NoError(t, db.Create(&credit).Error)
	return db, repo, movie, actress, credit
}

func TestLegacyCastEditReconcileErrors(t *testing.T) {
	t.Run("upsert lookup", func(t *testing.T) {
		db, repo, movie, _, _ := legacyCastErrorFixture(t, false)
		injectDatabaseCallbackError(t, db, "query", "movie_credits", 2)
		_, err := repo.Upsert(t.Context(), &movie)
		require.Error(t, err)
	})
	t.Run("unsuppress", func(t *testing.T) {
		db, repo, movie, actress, _ := legacyCastErrorFixture(t, true)
		movie.Actresses = []models.Actress{actress}
		injectDatabaseCallbackError(t, db, "update", "movie_credits", 1)
		err := repo.upserter.reconcileLegacyActressEditsTx(db.DB, &movie)
		require.Error(t, err)
	})
	t.Run("add", func(t *testing.T) {
		db, repo, movie, actress, _ := legacyCastErrorFixture(t, false)
		added := models.Actress{FirstName: "Added", Verified: true, Origin: ActressOriginUser}
		require.NoError(t, db.Create(&added).Error)
		movie.Actresses = []models.Actress{actress, added}
		injectDatabaseCallbackError(t, db, "create", "movie_credits", 1)
		err := repo.upserter.reconcileLegacyActressEditsTx(db.DB, &movie)
		require.Error(t, err)
	})
	t.Run("dirty mark", func(t *testing.T) {
		db, repo, movie, actress, _ := legacyCastErrorFixture(t, false)
		added := models.Actress{FirstName: "Added", Verified: true, Origin: ActressOriginUser}
		require.NoError(t, db.Create(&added).Error)
		movie.Actresses = []models.Actress{actress, added}
		require.NoError(t, db.Exec("CREATE TRIGGER fail_legacy_dirty BEFORE UPDATE OF render_dirty ON movies BEGIN SELECT RAISE(ABORT, 'injected'); END").Error)
		_, err := repo.Upsert(t.Context(), &movie)
		require.Error(t, err)
	})
	t.Run("suppress", func(t *testing.T) {
		db, repo, movie, _, _ := legacyCastErrorFixture(t, false)
		injectDatabaseCallbackError(t, db, "update", "movie_credits", 1)
		err := repo.upserter.reconcileLegacyActressEditsTx(db.DB, &movie)
		require.Error(t, err)
	})
}

func TestResolveVerifiedSingleNameIdentity(t *testing.T) {
	for _, actress := range []models.Actress{{FirstName: "Firstonly"}, {LastName: "Lastonly"}} {
		t.Run(actress.FullName(), func(t *testing.T) {
			db := newCreditTestDB(t)
			actress.Verified = true
			actress.Origin = ActressOriginUser
			require.NoError(t, db.Create(&actress).Error)
			found, outcome, err := ResolveActressIdentityTx(db.DB, &models.Actress{FirstName: actress.FirstName, LastName: actress.LastName})
			require.NoError(t, err)
			require.Equal(t, ResolutionMatched, outcome)
			require.Equal(t, actress.ID, found.ID)
		})
	}
}
