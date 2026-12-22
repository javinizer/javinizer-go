package database

import (
	"context"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/require"
)

func collisionFixture(t *testing.T) (*DB, *CollisionService, models.MovieCredit, models.CreditCollision) {
	t.Helper()
	db := newCreditTestDB(t)
	actress := models.Actress{FirstName: "Truth", LastName: "Original", Verified: true, Origin: "user"}
	require.NoError(t, db.Create(&actress).Error)
	movie := models.Movie{ContentID: "collision-movie", ID: "collision-movie", Title: "Collision"}
	require.NoError(t, db.Create(&movie).Error)
	credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: actress.ID, CreditedName: "Reported Person", ReportedThumbURL: "https://example.com/new.jpg", Origin: "scrape"}
	require.NoError(t, db.Create(&credit).Error)
	collision := models.CreditCollision{CreditID: credit.ID, MovieContentID: movie.ContentID, Field: models.CreditFieldCreditedName, ReportedValue: "Reported Person", CanonicalValue: "Original Truth", Status: models.CollisionStatusOpen, Occurrences: 1, SourcesSeen: "dmm"}
	require.NoError(t, db.Create(&collision).Error)
	return db, NewCollisionService(db), credit, collision
}

func TestCollisionServiceReassignSynchronizesLegacyActressAssociation(t *testing.T) {
	db, service, credit, collision := collisionFixture(t)
	sourceActressID := credit.ActressID
	target := models.Actress{FirstName: "Person", LastName: "Reported", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&target).Error)
	movie := models.Movie{ContentID: credit.MovieContentID}
	require.NoError(t, db.Model(&movie).Association("Actresses").Replace([]models.Actress{{ID: credit.ActressID}}))
	_, err := service.Resolve(context.Background(), collision.ID, models.CollisionResolutionReassign, target.ID)
	require.NoError(t, err)
	var ids []uint
	require.NoError(t, db.Table("movie_actresses").Where("movie_content_id = ?", credit.MovieContentID).Pluck("actress_id", &ids).Error)
	require.ElementsMatch(t, []uint{target.ID}, ids)
	require.NoError(t, db.First(&credit, credit.ID).Error)
	require.Equal(t, target.ID, credit.ActressID)
	rescrape := creditMovie(credit.MovieContentID, []models.MovieCredit{{
		CreditedName: collision.ReportedValue,
		Scraped:      models.Actress{FirstName: "Truth", LastName: "Original"},
	}})
	_, err = db.Repositories().MovieRepo.UpsertWithTranslations(context.Background(), rescrape, nil, nil)
	require.NoError(t, err)
	credits, err := service.Credits.ListByMovie(context.Background(), credit.MovieContentID)
	require.NoError(t, err)
	require.Len(t, credits, 1)
	require.Equal(t, target.ID, credits[0].ActressID)
	var reassignment models.MovieCreditReassignment
	require.NoError(t, db.First(&reassignment, "movie_content_id = ? AND source_actress_id = ?", credit.MovieContentID, sourceActressID).Error)
	require.Equal(t, target.ID, reassignment.TargetActressID)
}

func TestCollisionServiceResolutions(t *testing.T) {
	cases := []struct{ name, resolution, field, reported, japanese string }{
		{"keep name", "keep_identity", "credited_name", "Reported Person", ""},
		{"keep link", "keep_identity", "identity_link", "Reported Person", ""},
		{"adopt western", "adopt_canonical", "credited_name", "Reported Person", ""},
		{"adopt single", "adopt_canonical", "credited_name", "Solo", ""},
		{"adopt japanese", "adopt_canonical", "credited_name", "日本名", ""},
		{"adopt thumb", "adopt_canonical", "reported_thumb_url", "https://example.com/thumb.jpg", ""},
		{"promote western", "adopt_canonical", "identity_link", "Reported Person", ""},
		{"promote japanese", "adopt_canonical", "identity_link", "Reported Person", "日本名"},
		{"alias", "adopt_alias", "credited_name", "Reported Person", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, service, credit, collision := collisionFixture(t)
			collision.Field, collision.ReportedValue = tc.field, tc.reported
			require.NoError(t, db.Save(&collision).Error)
			if tc.japanese != "" {
				require.NoError(t, db.Model(&credit).Update("credited_japanese_name", tc.japanese).Error)
			}
			sibling := models.Movie{ContentID: "sibling", ID: "sibling", Title: "Sibling"}
			mustCreate(t, db, &sibling)
			mustCreate(t, db, &models.MovieCredit{MovieContentID: sibling.ContentID, ActressID: credit.ActressID})
			remaining, err := service.Resolve(context.Background(), collision.ID, tc.resolution, 0)
			require.NoError(t, err)
			require.Zero(t, remaining)
			require.NoError(t, db.First(&collision, collision.ID).Error)
			require.Equal(t, models.CollisionStatusResolved, collision.Status)
			require.Equal(t, tc.resolution, collision.Resolution)
			require.NoError(t, db.First(&credit, credit.ID).Error)
			var actress models.Actress
			require.NoError(t, db.First(&actress, credit.ActressID).Error)
			var movie models.Movie
			require.NoError(t, db.First(&movie, "content_id = ?", credit.MovieContentID).Error)
			require.True(t, movie.RenderDirty)
			require.EqualValues(t, 1, movie.RenderGeneration)
			require.NoError(t, db.First(&sibling, "content_id = ?", sibling.ContentID).Error)
			require.Equal(t, tc.resolution == "adopt_canonical", sibling.RenderDirty)
			switch tc.resolution {
			case "keep_identity":
				require.Equal(t, "Truth", actress.FirstName)
				require.Equal(t, tc.field == models.CreditFieldCreditedName, credit.DisplayForceCanonical)
			case "adopt_alias":
				require.True(t, credit.DisplayForceCanonical)
				var alias models.ActressAlias
				require.NoError(t, db.First(&alias, "alias_name = ?", tc.reported).Error)
				require.Equal(t, "Original Truth", alias.CanonicalName)
			case "adopt_canonical":
				switch tc.field {
				case "reported_thumb_url":
					require.Equal(t, tc.reported, actress.ThumbURL)
				case "identity_link":
					require.True(t, actress.Verified)
					require.Equal(t, "user", actress.Origin)
					require.Equal(t, credit.ReportedThumbURL, actress.ThumbURL)
					if tc.japanese != "" {
						require.Equal(t, tc.japanese, actress.JapaneseName)
					} else {
						require.Equal(t, "Person", actress.FirstName)
					}
				default:
					if tc.reported == "日本名" {
						require.Equal(t, tc.reported, actress.JapaneseName)
					} else if tc.reported == "Solo" {
						require.Equal(t, "Solo", actress.FirstName)
						require.Empty(t, actress.LastName)
					} else {
						require.Equal(t, "Person", actress.FirstName)
						require.Equal(t, "Reported", actress.LastName)
					}
				}
			}
			_, err = service.Resolve(context.Background(), collision.ID, tc.resolution, 0)
			require.ErrorIs(t, err, ErrCollisionNotOpen)
		})
	}
}

func TestCollisionServiceReassignRollsBackCollisionReconciliation(t *testing.T) {
	db, service, source, selected := collisionFixture(t)
	target := models.Actress{FirstName: "Target", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&target).Error)
	movie := models.Movie{ContentID: source.MovieContentID}
	require.NoError(t, db.Model(&movie).Association("Actresses").Replace([]models.Actress{{ID: source.ActressID}}))
	extra := models.CreditCollision{
		CreditID: source.ID, MovieContentID: source.MovieContentID, Field: models.CreditFieldCreditedName,
		ReportedValue: "Other Person", CanonicalValue: "stale", Status: models.CollisionStatusOpen,
	}
	require.NoError(t, db.Create(&extra).Error)
	failTrigger(t, db, "fail_reassign_collision_reconcile", "BEFORE UPDATE OF canonical_value", "credit_collisions", "injected")
	_, err := service.Resolve(context.Background(), selected.ID, models.CollisionResolutionReassign, target.ID)
	require.Error(t, err)
	var savedSelected models.CreditCollision
	require.NoError(t, db.First(&savedSelected, selected.ID).Error)
	require.Equal(t, models.CollisionStatusOpen, savedSelected.Status)
	require.Empty(t, savedSelected.Resolution)
	var savedExtra models.CreditCollision
	require.NoError(t, db.First(&savedExtra, extra.ID).Error)
	require.Equal(t, source.ID, savedExtra.CreditID)
	var savedCredit models.MovieCredit
	require.NoError(t, db.First(&savedCredit, source.ID).Error)
	require.Equal(t, source.ActressID, savedCredit.ActressID)
	targetCredits := mustCount(t, db, &models.MovieCredit{}, "movie_content_id = ? AND actress_id = ?", source.MovieContentID, target.ID)
	require.Zero(t, targetCredits)
	var actressIDs []uint
	require.NoError(t, db.Table("movie_actresses").Where("movie_content_id = ?", source.MovieContentID).Pluck("actress_id", &actressIDs).Error)
	require.ElementsMatch(t, []uint{source.ActressID}, actressIDs)
}

func TestCollisionServiceCandidateSuppressionRestoreKeepsProjectionQuarantined(t *testing.T) {
	db := newCreditTestDB(t)
	for _, lastName := range []string{"One", "Two"} {
		verified := models.Actress{FirstName: "Candidate", LastName: lastName, JapaneseName: "同名女優", Verified: true, Origin: ActressOriginUser}
		require.NoError(t, db.Create(&verified).Error)
	}
	candidate := models.Actress{DMMID: 992011, JapaneseName: "同名女優", Origin: ActressOriginScrape}
	require.NoError(t, db.Create(&candidate).Error)
	movie := models.Movie{ContentID: "candidate-suppression-restore", ID: "candidate-suppression-restore"}
	require.NoError(t, db.Create(&movie).Error)
	credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: candidate.ID, CreditedName: candidate.FullName(), Origin: string(models.CreditOriginScrape)}
	require.NoError(t, db.Create(&credit).Error)
	service := NewCollisionService(db)
	require.NoError(t, service.SetCreditSuppressed(context.Background(), credit.ID, true))
	require.NoError(t, service.SetCreditSuppressed(context.Background(), credit.ID, false))
	var actressIDs []uint
	require.NoError(t, db.Table("movie_actresses").Where("movie_content_id = ?", movie.ContentID).Pluck("actress_id", &actressIDs).Error)
	require.Empty(t, actressIDs)
	var stored models.MovieCredit
	require.NoError(t, db.First(&stored, credit.ID).Error)
	require.False(t, stored.Suppressed)
	collisionCount := mustCount(t, db, &models.CreditCollision{}, "credit_id = ?", credit.ID)
	require.Zero(t, collisionCount)
}

func TestCollisionServiceAliasRetargetErrorRollsBack(t *testing.T) {
	db, service, _, collision := collisionFixture(t)
	dropTable(t, db, "actress_aliases")
	_, err := service.Resolve(context.Background(), collision.ID, models.CollisionResolutionAdoptCanonical, 0)
	require.Error(t, err)
}

func TestCollisionServiceAdoptCanonicalReconciliationErrorRollsBack(t *testing.T) {
	db, service, credit, collision := collisionFixture(t)
	siblingMovie := models.Movie{ContentID: "sibling-reconcile-error", ID: "sibling-reconcile-error"}
	require.NoError(t, db.Create(&siblingMovie).Error)
	siblingCredit := models.MovieCredit{MovieContentID: siblingMovie.ContentID, ActressID: credit.ActressID}
	require.NoError(t, db.Create(&siblingCredit).Error)
	siblingCollision := models.CreditCollision{
		CreditID:       siblingCredit.ID,
		MovieContentID: siblingMovie.ContentID,
		Field:          models.CreditFieldCreditedName,
		ReportedValue:  "Other Person",
		CanonicalValue: "Old",
		Status:         models.CollisionStatusOpen,
	}
	require.NoError(t, db.Create(&siblingCollision).Error)
	injectDatabaseCallbackError(t, db, "update", "credit_collisions", 2)
	_, err := service.Resolve(context.Background(), collision.ID, models.CollisionResolutionAdoptCanonical, 0)
	require.Error(t, err)
	require.NoError(t, db.First(&collision, collision.ID).Error)
	require.Equal(t, models.CollisionStatusOpen, collision.Status)
	require.NoError(t, db.First(&credit, credit.ID).Error)
	var actress models.Actress
	require.NoError(t, db.First(&actress, credit.ActressID).Error)
	require.Equal(t, "Truth", actress.FirstName)
}

func TestCollisionServiceInvalidResolutionRollsBack(t *testing.T) {
	for _, tc := range []struct {
		name, resolution string
		same             bool
	}{
		{"unknown", "invalid", false}, {"missing target", "reassign", false}, {"same target", "reassign", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, service, credit, collision := collisionFixture(t)
			var target uint
			if tc.same {
				target = credit.ActressID
			}
			_, err := service.Resolve(context.Background(), collision.ID, tc.resolution, target)
			require.Error(t, err)
			require.NoError(t, db.First(&collision, collision.ID).Error)
			require.Equal(t, models.CollisionStatusOpen, collision.Status)
			require.Empty(t, collision.Resolution)
		})
	}
}

func TestCollisionServiceReassignMergesUserFieldsAndCollisions(t *testing.T) {
	db, service, source, collision := collisionFixture(t)
	target := models.Actress{FirstName: "Target", Verified: true}
	require.NoError(t, db.Create(&target).Error)
	source.UserOverride, source.Suppressed, source.DisplayForceCanonical, source.OrderPinned = true, true, true, true
	source.OverrideName, source.Origin, source.OrderIndex = "User Name", "user", 7
	require.NoError(t, db.Save(&source).Error)
	destination := models.MovieCredit{MovieContentID: source.MovieContentID, ActressID: target.ID, Origin: "scrape"}
	require.NoError(t, db.Create(&destination).Error)
	other := models.CreditCollision{CreditID: destination.ID, MovieContentID: source.MovieContentID, Field: collision.Field, ReportedValue: collision.ReportedValue, Status: models.CollisionStatusOpen, Occurrences: 2, SourcesSeen: "javdb,dmm", UserPinned: true}
	require.NoError(t, db.Create(&other).Error)
	unique := models.CreditCollision{CreditID: source.ID, MovieContentID: source.MovieContentID, Field: models.CreditFieldReportedThumb, ReportedValue: "other", Status: models.CollisionStatusOpen}
	require.NoError(t, db.Create(&unique).Error)
	remaining, err := service.Resolve(context.Background(), collision.ID, models.CollisionResolutionReassign, target.ID)
	require.NoError(t, err)
	require.Equal(t, 2, remaining)
	require.NoError(t, db.First(&destination, destination.ID).Error)
	require.True(t, destination.UserOverride)
	require.True(t, destination.Suppressed)
	require.True(t, destination.DisplayForceCanonical)
	require.True(t, destination.OrderPinned)
	require.Equal(t, 7, destination.OrderIndex)
	require.Equal(t, "User Name", destination.OverrideName)
	require.Equal(t, "user", destination.Origin)
	require.NoError(t, db.First(&other, other.ID).Error)
	require.Equal(t, 3, other.Occurrences)
	require.Equal(t, "javdb,dmm", other.SourcesSeen)
	require.True(t, other.UserPinned)
	require.NoError(t, db.First(&unique, unique.ID).Error)
	require.Equal(t, destination.ID, unique.CreditID)
	count := mustCount(t, db, &models.MovieCredit{}, "id = ?", source.ID)
	require.Zero(t, count)
}

func TestCollisionServiceAliasRejectsExistingOwner(t *testing.T) {
	db, service, credit, collision := collisionFixture(t)
	collision.CanonicalValue = ""
	require.NoError(t, db.Save(&collision).Error)
	alias := models.ActressAlias{AliasName: collision.ReportedValue, CanonicalName: "Old"}
	require.NoError(t, db.Create(&alias).Error)
	_, err := service.Resolve(context.Background(), collision.ID, models.CollisionResolutionAdoptAlias, 0)
	require.ErrorIs(t, err, ErrActressAliasOwnershipConflict)
	_, err = service.Actresses.FindByID(context.Background(), credit.ActressID)
	require.NoError(t, err)
	require.NoError(t, db.First(&alias, alias.ID).Error)
	require.Equal(t, "Old", alias.CanonicalName)
	require.NoError(t, db.First(&collision, collision.ID).Error)
	require.Equal(t, models.CollisionStatusOpen, collision.Status)
}
