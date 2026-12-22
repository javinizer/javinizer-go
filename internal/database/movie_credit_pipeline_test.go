package database

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

func creditMovie(id string, credits []models.MovieCredit) *models.Movie {
	m := &models.Movie{ContentID: id, ID: id, Title: "Test " + id, Credits: credits}
	for i := range m.Credits {
		m.Credits[i].MovieContentID = id
		m.Credits[i].Origin = string(models.CreditOriginScrape)
	}
	return m
}

func TestUpsertWithCredits_DMMIDMatchLeavesIdentityUnchanged(t *testing.T) {
	db := newCreditTestDB(t)
	repo := db.Repositories()
	require.NoError(t, repo.ActressRepo.Create(context.Background(), &models.Actress{
		DMMID: 777, LastName: "Hatano", FirstName: "Yui", JapaneseName: "波多野結衣", Verified: true, Origin: "user",
	}))
	movie := creditMovie("abc002", []models.MovieCredit{
		{CreditedName: "Hatano Yui", Scraped: models.Actress{DMMID: 777, LastName: "Hatano", FirstName: "Yui"}},
	})
	_, err := repo.MovieRepo.UpsertWithTranslations(context.Background(), movie, nil, nil)
	require.NoError(t, err)
	actress, err := repo.ActressRepo.FindVerifiedByDMMID(context.Background(), 777)
	require.NoError(t, err)
	assert.Equal(t, "波多野結衣", actress.JapaneseName)
	credit, err := NewMovieCreditRepository(db).ListByMovie(context.Background(), "abc002")
	require.NoError(t, err)
	require.Len(t, credit, 1)
	assert.Equal(t, actress.ID, credit[0].ActressID)
	open, err := repo.CreditCollisionRepo.ListOpenByMovie(context.Background(), "abc002")
	require.NoError(t, err)
	assert.Empty(t, open, "identical normalized name must not collide")
}

func TestUpsertWithCredits_SuppressedNotResurrected(t *testing.T) {
	db := newCreditTestDB(t)
	repo := db.Repositories()
	first := creditMovie("abc006", []models.MovieCredit{
		{CreditedName: "Removed", Scraped: models.Actress{LastName: "Re", FirstName: "Moved"}},
	})
	saved, err := repo.MovieRepo.UpsertWithTranslations(context.Background(), first, nil, nil)
	require.NoError(t, err)
	require.NoError(t, NewMovieCreditRepository(db).UpdateSuppressed(context.Background(), saved.Credits[0].ID, true))
	second := creditMovie("abc006", []models.MovieCredit{
		{CreditedName: "Removed", Scraped: models.Actress{LastName: "Re", FirstName: "Moved"}},
	})
	_, err = repo.MovieRepo.UpsertWithTranslations(context.Background(), second, nil, nil)
	require.NoError(t, err)
	credits, err := NewMovieCreditRepository(db).ListByMovie(context.Background(), "abc006")
	require.NoError(t, err)
	require.Len(t, credits, 1)
	assert.True(t, credits[0].Suppressed, "suppression tombstone must survive re-scrape of the same cast")
}

func TestUpsertWithCredits_OpenCollisionPinsCredit(t *testing.T) {
	db := newCreditTestDB(t)
	repo := db.Repositories()
	first := creditMovie("abc007", []models.MovieCredit{
		{CreditedName: "Conflicting", Scraped: models.Actress{DMMID: 999, LastName: "Conflicting", FirstName: "Name"}},
	})
	require.NoError(t, repo.ActressRepo.Create(context.Background(), &models.Actress{
		DMMID: 999, LastName: "Real", FirstName: "Person", Verified: true, Origin: "user",
	}))
	_, err := repo.MovieRepo.UpsertWithTranslations(context.Background(), first, nil, nil)
	require.NoError(t, err)
	open, err := repo.CreditCollisionRepo.ListOpenByMovie(context.Background(), "abc007")
	require.NoError(t, err)
	require.Len(t, open, 1)
	second := creditMovie("abc007", []models.MovieCredit{
		{CreditedName: "Someone Else", Scraped: models.Actress{LastName: "Someone", FirstName: "Else"}},
	})
	_, err = repo.MovieRepo.UpsertWithTranslations(context.Background(), second, nil, nil)
	require.NoError(t, err)
	credits, err := NewMovieCreditRepository(db).ListByMovie(context.Background(), "abc007")
	require.NoError(t, err)
	assert.Len(t, credits, 2, "open collision must pin its credit from reconciliation deletion")
	stillOpen, err := repo.CreditCollisionRepo.ListOpenByMovie(context.Background(), "abc007")
	require.NoError(t, err)
	assert.NotEmpty(t, stillOpen)
}

func TestCollisionPolicyAutoKeep(t *testing.T) {
	db := newCreditTestDB(t)
	repo := db.Repositories()
	require.NoError(t, repo.ActressRepo.Create(context.Background(), &models.Actress{
		DMMID: 555, LastName: "Real", FirstName: "Name", Verified: true, Origin: "user",
	}))
	movie := creditMovie("abc009", []models.MovieCredit{
		{CreditedName: "Other Name", Scraped: models.Actress{DMMID: 555, LastName: "Other", FirstName: "Name"}},
	})
	movie.CreditPolicy = "auto_keep"
	_, err := repo.MovieRepo.UpsertWithTranslations(context.Background(), movie, nil, nil)
	require.NoError(t, err)
	open, err := repo.CreditCollisionRepo.ListOpenByMovie(context.Background(), "abc009")
	require.NoError(t, err)
	assert.Empty(t, open, "auto_keep must auto-resolve field collisions")
	credits, err := NewMovieCreditRepository(db).ListByMovie(context.Background(), "abc009")
	require.NoError(t, err)
	require.Len(t, credits, 1)
	assert.True(t, credits[0].DisplayForceCanonical)
}

func TestPersistCreditsTxReturnsPreservedCreditReloadError(t *testing.T) {
	db := newCreditTestDB(t)
	u := creditCoverageUpserter(db)
	movie := creditCoverageMovie(t, db, "preserved-credit-reload-error")
	actress := models.Actress{FirstName: "Reload", LastName: "Error", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&actress).Error)
	require.NoError(t, db.Create(&models.MovieCredit{
		MovieContentID: movie.ContentID,
		ActressID:      actress.ID,
		Origin:         string(models.CreditOriginUser),
	}).Error)
	injectDatabaseCallbackError(t, db, "query", "movie_credits", 2)
	require.Error(t, u.persistCreditsTx(db.DB, movie))
}

func TestPromoteCandidateIdentityCollisionCleanupFailure(t *testing.T) {
	db := newCreditTestDB(t)
	repo := db.Repositories()
	candidate := models.Actress{FirstName: "Cleanup", LastName: "Failure", Origin: ActressOriginScrape}
	require.NoError(t, repo.ActressRepo.Create(context.Background(), &candidate))
	require.NoError(t, db.Migrator().DropTable(&models.CreditCollision{}))
	require.Error(t, repo.ActressRepo.PromoteCandidate(context.Background(), candidate.ID, "Cleanup", "Failure", "", ""))
	var stored models.Actress
	require.NoError(t, db.First(&stored, candidate.ID).Error)
	require.False(t, stored.Verified)
}

func TestPromoteCandidateRollsBackProjectionRestoreFailure(t *testing.T) {
	db := newCreditTestDB(t)
	repo := db.Repositories()
	movie := creditMovie("promote-association-failure", []models.MovieCredit{{
		CreditedName: "Association Failure",
		Scraped:      models.Actress{FirstName: "Association", LastName: "Failure"},
	}})
	saved, err := repo.MovieRepo.Upsert(context.Background(), movie)
	require.NoError(t, err)
	actressID := saved.Credits[0].ActressID
	require.NoError(t, db.Migrator().DropTable("movie_actresses"))
	require.Error(t, repo.ActressRepo.PromoteCandidate(context.Background(), actressID, "Association", "Failure", "", ""))
	var candidate models.Actress
	require.NoError(t, db.First(&candidate, actressID).Error)
	assert.False(t, candidate.Verified)
}

func TestDeleteStaleCandidatesKeepsReferenced(t *testing.T) {
	db := newCreditTestDB(t)
	repo := db.Repositories()
	movie := creditMovie("abc017", []models.MovieCredit{
		{CreditedName: "Still Credited", Scraped: models.Actress{LastName: "Still", FirstName: "Credited"}},
	})
	saved, err := repo.MovieRepo.UpsertWithTranslations(context.Background(), movie, nil, nil)
	require.NoError(t, err)
	referencedID := saved.Credits[0].ActressID
	orphan := &models.Actress{LastName: "Orphan", FirstName: "Candidate", Verified: false, Origin: "scrape"}
	require.NoError(t, repo.ActressRepo.Create(context.Background(), orphan))
	reassignmentSource := &models.Actress{LastName: "Reassigned", FirstName: "Source", Verified: false, Origin: "scrape"}
	target := &models.Actress{LastName: "Reassigned", FirstName: "Target", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, repo.ActressRepo.Create(context.Background(), reassignmentSource))
	require.NoError(t, repo.ActressRepo.Create(context.Background(), target))
	require.NoError(t, db.Create(&models.MovieCreditReassignment{
		MovieContentID: movie.ContentID, SourceActressID: reassignmentSource.ID, TargetActressID: target.ID,
	}).Error)
	pruned, err := repo.ActressRepo.DeleteStaleCandidates(context.Background(), time.Now().Add(time.Hour))
	require.NoError(t, err)
	assert.Equal(t, int64(1), pruned)
	_, err = repo.ActressRepo.FindByID(context.Background(), referencedID)
	assert.NoError(t, err, "candidate with credits must not be pruned")
	_, err = repo.ActressRepo.FindByID(context.Background(), reassignmentSource.ID)
	assert.NoError(t, err, "candidate referenced by a reassignment must not be pruned")
}
