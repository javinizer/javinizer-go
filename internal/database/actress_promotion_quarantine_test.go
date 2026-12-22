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
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestDismissedCandidatesDefaultPageAndCanceledRead(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	stamp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	candidates := make([]models.Actress, 51)
	for i := range candidates {
		candidates[i] = models.Actress{FirstName: fmt.Sprintf("Candidate %d", i), Origin: ActressOriginScrape, UpdatedAt: stamp}
	}
	require.NoError(t, db.Create(&candidates).Error)
	for _, candidate := range candidates {
		require.NoError(t, repo.SetCandidateDismissed(t.Context(), candidate.ID, true))
	}
	for _, limit := range []int{0, -1} {
		page, err := repo.ListDismissedCandidates(t.Context(), limit, 0)
		require.NoError(t, err)
		require.Len(t, page, 50)
		for i := range page {
			require.Equal(t, candidates[i].ID, page[i].ID)
		}
		tail, err := repo.ListDismissedCandidates(t.Context(), limit, 50)
		require.NoError(t, err)
		require.Len(t, tail, 1)
		require.Equal(t, candidates[50].ID, tail[0].ID)
	}
	before := previewDatabaseState(t, db)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	page, err := repo.ListDismissedCandidates(ctx, 10, 0)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, page, "failed reads must not expose partial results")
	count, err := repo.CountDismissedCandidates(ctx)
	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, count)
	require.Equal(t, before, previewDatabaseState(t, db))
	count, err = repo.CountDismissedCandidates(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 51, count)
	page, err = repo.ListDismissedCandidates(t.Context(), 1, 0)
	require.NoError(t, err)
	require.Len(t, page, 1)
	require.Equal(t, candidates[0].ID, page[0].ID)
}

func TestCandidateDismissalCleanupFailureRollsBackDeleteAndMerge(t *testing.T) {
	for _, operation := range []string{"delete", "merge"} {
		t.Run(operation, func(t *testing.T) {
			db := newRollbackContractDB(t)
			repo := NewActressRepository(db)
			source := models.Actress{FirstName: "Dismissed source", Origin: ActressOriginScrape}
			target := models.Actress{FirstName: "Verified target", Verified: true, Origin: ActressOriginUser}
			require.NoError(t, db.Create(&source).Error)
			require.NoError(t, repo.Create(t.Context(), &target))
			movie := models.Movie{ContentID: "dismissal-rollback", ID: "DISMISSAL-ROLLBACK", Actresses: []models.Actress{source}, RenderGeneration: 7}
			require.NoError(t, db.Create(&movie).Error)
			credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: source.ID, CreditedName: "Source credit", OverrideName: "Local credit", UserOverride: true, Origin: string(models.CreditOriginUser)}
			require.NoError(t, db.Create(&credit).Error)
			require.NoError(t, db.Create(&models.CreditCollision{CreditID: credit.ID, MovieContentID: movie.ContentID, Field: models.CreditFieldIdentityLink, Status: models.CollisionStatusOpen, ReportedValue: "Source evidence"}).Error)
			require.NoError(t, db.Create(&models.ActressTranslation{ActressID: source.ID, Language: "en", DisplayName: "Source translation"}).Error)
			require.NoError(t, repo.SetCandidateDismissed(t.Context(), source.ID, true))
			before := previewDatabaseState(t, db)
			require.NoError(t, db.Exec(fmt.Sprintf(`CREATE TEMP TRIGGER reject_dismissal_cleanup BEFORE DELETE ON actress_candidate_dismissals
WHEN OLD.actress_id = %d BEGIN SELECT RAISE(ABORT, 'dismissal cleanup rejected'); END`, source.ID)).Error)
			t.Cleanup(func() { _ = db.Exec("DROP TRIGGER IF EXISTS reject_dismissal_cleanup").Error })
			run := func() error {
				if operation == "delete" {
					return repo.Delete(t.Context(), source.ID)
				}
				result, err := repo.Merge(t.Context(), target.ID, source.ID, nil)
				if err != nil {
					require.Nil(t, result)
				}
				return err
			}
			requireTriggerFailure(t, run(), "dismissal cleanup rejected")
			require.Equal(t, before, previewDatabaseState(t, db), "cleanup failure must roll back identities, credits, collisions, translations, projections and render state")
			require.NoError(t, db.Exec("DROP TRIGGER reject_dismissal_cleanup").Error)
			require.NoError(t, run())
			_, err := repo.FindByID(t.Context(), source.ID)
			require.ErrorIs(t, err, ErrNotFound)
			count, err := repo.CountDismissedCandidates(t.Context())
			require.NoError(t, err)
			require.Zero(t, count)
			var remaining []models.MovieCredit
			require.NoError(t, db.Find(&remaining).Error)
			if operation == "delete" {
				require.Empty(t, remaining)
			} else {
				require.Len(t, remaining, 1)
				require.Equal(t, target.ID, remaining[0].ActressID)
				require.Equal(t, credit.OverrideName, remaining[0].OverrideName)
			}
		})
	}
}

func TestCandidateDismissalMigrationUpgradeRollbackAndCascade(t *testing.T) {
	db := newCreditTestDB(t)
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	provider := newMigrationProvider(t, sqlDB)
	_, err = provider.DownTo(t.Context(), 27)
	require.NoError(t, err)
	candidate := models.Actress{FirstName: "Existing candidate", Origin: ActressOriginScrape}
	require.NoError(t, db.Create(&candidate).Error)
	_, err = provider.Up(t.Context())
	require.NoError(t, err)
	repo := NewActressRepository(db)
	count, err := repo.CountCandidates(t.Context())
	require.NoError(t, err)
	require.Equal(t, int64(1), count)
	count, err = repo.CountDismissedCandidates(t.Context())
	require.NoError(t, err)
	require.Zero(t, count)
	require.NoError(t, repo.SetCandidateDismissed(t.Context(), candidate.ID, true))
	_, err = provider.DownTo(t.Context(), 27)
	require.NoError(t, err)
	var stored models.Actress
	require.NoError(t, db.First(&stored, candidate.ID).Error)
	require.Equal(t, candidate, stored, "rolling back queue state must not alter identities")
	_, err = provider.Up(t.Context())
	require.NoError(t, err)
	count, err = repo.CountDismissedCandidates(t.Context())
	require.NoError(t, err)
	require.Zero(t, count)
	require.NoError(t, db.Exec("PRAGMA foreign_keys = ON").Error)
	require.NoError(t, repo.SetCandidateDismissed(t.Context(), candidate.ID, true))
	require.NoError(t, db.Delete(&models.Actress{}, candidate.ID).Error)
	require.NoError(t, db.Table("actress_candidate_dismissals").Count(&count).Error)
	require.Zero(t, count, "raw identity deletion must cascade while foreign keys are enabled")
	require.Error(t, db.Exec("INSERT INTO actress_candidate_dismissals(actress_id, dismissed_at) VALUES (?, CURRENT_TIMESTAMP)", candidate.ID).Error)
}

func TestCandidateDismissalQueueLifecycle(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	stamp := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	candidates := []models.Actress{
		{FirstName: "One", Origin: ActressOriginScrape},
		{FirstName: "Two", Origin: ActressOriginScrape},
		{FirstName: "Three", Origin: ActressOriginScrape},
		{FirstName: "Verified", Origin: ActressOriginUser, Verified: true},
	}
	for i := range candidates {
		require.NoError(t, db.Create(&candidates[i]).Error)
		require.NoError(t, db.Model(&candidates[i]).UpdateColumn("updated_at", stamp).Error)
	}
	count, err := repo.CountDismissedCandidates(t.Context())
	require.NoError(t, err)
	require.Zero(t, count, "new migration must not dismiss existing candidates")
	require.NoError(t, repo.SetCandidateDismissed(t.Context(), candidates[0].ID, true))
	require.NoError(t, repo.SetCandidateDismissed(t.Context(), candidates[2].ID, true))
	var dismissedAt string
	require.NoError(t, db.Raw("SELECT dismissed_at FROM actress_candidate_dismissals WHERE actress_id = ?", candidates[0].ID).Scan(&dismissedAt).Error)
	require.NoError(t, repo.SetCandidateDismissed(t.Context(), candidates[0].ID, true))
	var repeatedAt string
	require.NoError(t, db.Raw("SELECT dismissed_at FROM actress_candidate_dismissals WHERE actress_id = ?", candidates[0].ID).Scan(&repeatedAt).Error)
	require.Equal(t, dismissedAt, repeatedAt)
	count, err = repo.CountCandidates(t.Context())
	require.NoError(t, err)
	require.Equal(t, int64(1), count)
	pending, err := repo.ListCandidates(t.Context(), 1, 0)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.Equal(t, candidates[1].ID, pending[0].ID)
	count, err = repo.CountDismissedCandidates(t.Context())
	require.NoError(t, err)
	require.Equal(t, int64(2), count)
	for offset, expected := range []uint{candidates[0].ID, candidates[2].ID} {
		page, err := repo.ListDismissedCandidates(t.Context(), 1, offset)
		require.NoError(t, err)
		require.Len(t, page, 1)
		require.Equal(t, expected, page[0].ID, "equal timestamps must use deterministic ID ordering")
	}
	empty, err := repo.ListDismissedCandidates(t.Context(), 1, 2)
	require.NoError(t, err)
	require.Empty(t, empty)
	require.ErrorIs(t, repo.PromoteCandidate(t.Context(), candidates[0].ID, "Promoted", "", "", ""), ErrCandidateDismissed)
	require.NoError(t, repo.SetCandidateDismissed(t.Context(), candidates[0].ID, false))
	require.NoError(t, repo.SetCandidateDismissed(t.Context(), candidates[0].ID, false))
	require.NoError(t, repo.PromoteCandidate(t.Context(), candidates[0].ID, "Promoted", "", "", ""))
	for _, dismissed := range []bool{false, true} {
		require.ErrorIs(t, repo.SetCandidateDismissed(t.Context(), candidates[0].ID, dismissed), ErrCandidateAlreadyVerified)
		require.ErrorIs(t, repo.SetCandidateDismissed(t.Context(), 0, dismissed), ErrInvalidLookup)
		require.True(t, IsNotFound(repo.SetCandidateDismissed(t.Context(), 99999, dismissed)))
	}
}

type dismissalRaceContextKey struct{}

func TestCandidateDismissalPromotionRace(t *testing.T) {
	for _, pausedOperation := range []string{"dismiss", "promote"} {
		t.Run(pausedOperation, func(t *testing.T) {
			db, err := New(&Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "dismissal-race.db"), LogLevel: "silent"})
			require.NoError(t, err)
			workerJoined := true // No worker exists until all setup succeeds.
			t.Cleanup(func() {
				if workerJoined {
					_ = db.Close()
				}
			})
			require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
			sqlDB, err := db.DB.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(2)
			repo := NewActressRepository(db)
			candidate := models.Actress{FirstName: "Candidate", Origin: ActressOriginScrape}
			require.NoError(t, db.Create(&candidate).Error)
			ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), dismissalRaceContextKey{}, true), 10*time.Second)
			defer cancel()
			read := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			releaseWorker := func() { releaseOnce.Do(func() { close(release) }) }
			var once sync.Once
			callback := "test:pause_dismissal_candidate_read"
			require.NoError(t, db.Callback().Query().After("gorm:query").Register(callback, func(tx *gorm.DB) {
				if tx.Statement == nil || tx.Statement.Context.Value(dismissalRaceContextKey{}) != true {
					return
				}
				loaded, ok := tx.Statement.Dest.(*models.Actress)
				if !ok || loaded.ID != candidate.ID {
					return
				}
				once.Do(func() {
					close(read)
					select {
					case <-release:
					case <-ctx.Done():
					}
				})
			}))
			t.Cleanup(func() {
				if workerJoined {
					_ = db.Callback().Query().Remove(callback)
				}
			})
			result := make(chan error, 1)
			done := make(chan struct{})
			// Registered after callback/DB cleanup, so every early Fatal releases
			// and joins the worker before those resources are torn down.
			t.Cleanup(func() {
				releaseWorker()
				cancel()
				select {
				case <-done:
					workerJoined = true
					// The success path may already have consumed the result.
					select {
					case <-result:
					default:
					}
				case <-time.After(10 * time.Second):
					// Do not race callback removal or DB closure against a stuck
					// worker; fail the test without tearing its resources down.
					t.Error("candidate dismissal race worker did not stop after cancellation")
				}
			})
			workerJoined = false
			go func() {
				defer close(done)
				if pausedOperation == "dismiss" {
					result <- repo.SetCandidateDismissed(ctx, candidate.ID, true)
				} else {
					result <- repo.PromoteCandidate(ctx, candidate.ID, "Promoted", "", "", "")
				}
			}()
			select {
			case <-read:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if pausedOperation == "dismiss" {
				err = repo.PromoteCandidate(t.Context(), candidate.ID, "Promoted", "", "", "")
			} else {
				err = repo.SetCandidateDismissed(t.Context(), candidate.ID, true)
			}
			releaseWorker()
			require.NoError(t, err)
			select {
			case err = <-result:
				if pausedOperation == "dismiss" {
					require.ErrorIs(t, err, ErrCandidateAlreadyVerified)
				} else {
					require.ErrorIs(t, err, ErrCandidateDismissed)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			require.NoError(t, db.First(&candidate, candidate.ID).Error)
			dismissed, err := candidateDismissedTx(db.DB, candidate.ID)
			require.NoError(t, err)
			require.NotEqual(t, candidate.Verified, dismissed, "only the winner's state may commit")
		})
	}
}

func TestAuditDuplicateCanonicalResolution(t *testing.T) {
	for i := 0; i < 40; i++ {
		_, err := normalizeMergeResolutions(map[string]string{"FIRST_NAME": "source", "first_name": "target"})
		require.Error(t, err, "contradictory normalized decisions must be rejected")
	}
}

func TestNormalizeEquivalentMergeDecisions(t *testing.T) {
	decisions, err := NormalizeActressMergeResolutions(map[string]string{" FIRST_NAME ": " SOURCE ", "first_name": "source"})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"first_name": "source"}, decisions)
}

func TestActressMergeMiss_MergeAliasValues_DuplicateTargetAliases(t *testing.T) {
	merged, count, added := mergeAliasValues("alias1|ALIAS1", []string{"alias2"}, "Canonical")
	// "ALIAS1" is a case-insensitive duplicate of "alias1" — should be deduped by seen[key]
	assert.Contains(t, merged, "alias1")
	assert.Equal(t, 1, count) // only alias2 added
	_ = added
}

type legacyMergePolicyRepo struct{ ActressRepositoryInterface }

func (legacyMergePolicyRepo) PreviewMerge(context.Context, uint, uint) (*ActressMergePreview, error) {
	return &ActressMergePreview{}, nil
}

func (legacyMergePolicyRepo) Merge(context.Context, uint, uint, map[string]string) (*ActressMergeResult, error) {
	return &ActressMergeResult{}, nil
}

func TestMergePolicyAdaptersAndErrors(t *testing.T) {
	legacy := legacyMergePolicyRepo{}
	_, err := PreviewActressMerge(t.Context(), legacy, 1, 2, ActressMergeOptions{})
	require.NoError(t, err)
	_, err = ApplyActressMerge(t.Context(), legacy, 1, 2, ActressMergeOptions{})
	require.NoError(t, err)
	for _, options := range []ActressMergeOptions{{Policy: "invalid"}, {Policy: MergePolicyPreserveTarget}} {
		_, err = PreviewActressMerge(t.Context(), legacy, 1, 2, options)
		require.Error(t, err)
		_, err = ApplyActressMerge(t.Context(), legacy, 1, 2, options)
		require.Error(t, err)
	}
	db, err := New(&Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	require.NoError(t, err)
	defer db.Close()
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	repo := NewActressRepository(db)
	target := models.Actress{FirstName: "Target"}
	source := models.Actress{FirstName: "Source"}
	require.NoError(t, repo.Create(t.Context(), &target))
	require.NoError(t, repo.Create(t.Context(), &source))
	_, err = repo.PreviewMergeWithOptions(t.Context(), target.ID, source.ID, ActressMergeOptions{Policy: "bad"})
	require.ErrorIs(t, err, ErrActressMergeInvalidPolicy)
	_, err = repo.MergeWithOptions(t.Context(), target.ID, source.ID, ActressMergeOptions{Policy: "bad"})
	require.ErrorIs(t, err, ErrActressMergeInvalidPolicy)
	_, err = PreviewActressMerge(t.Context(), repo, target.ID, source.ID, ActressMergeOptions{Policy: MergePolicyPreserveTarget})
	require.NoError(t, err)
	_, err = ApplyActressMerge(t.Context(), repo, target.ID, source.ID, ActressMergeOptions{Policy: MergePolicyPreserveTarget})
	require.NoError(t, err)
}

func TestCandidateMergePreservesAmbiguityUntilVerifiedIdentitySurvives(t *testing.T) {
	for _, tc := range []struct {
		name             string
		quarantineTarget bool
	}{
		{name: "quarantined target", quarantineTarget: true},
		{name: "quarantined source"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db := newCreditTestDB(t)
			actresses := NewActressRepository(db)
			movies := NewMovieRepository(db)

			canonical := models.Actress{FirstName: "Same", LastName: "Person", Verified: true, Origin: ActressOriginUser}
			require.NoError(t, db.Create(&canonical).Error)
			movie, err := movies.Upsert(ctx, creditMovie("merge-ambiguity-"+tc.name, []models.MovieCredit{{
				CreditedName: "Same Person",
				Scraped:      models.Actress{DMMID: 88101, FirstName: "Same", LastName: "Person"},
			}}))
			require.NoError(t, err)
			require.Len(t, movie.Credits, 1)
			quarantinedID := movie.Credits[0].ActressID
			ordinary := models.Actress{FirstName: "Other", LastName: "Candidate", Origin: ActressOriginScrape}
			require.NoError(t, db.Create(&ordinary).Error)

			targetID, sourceID := ordinary.ID, quarantinedID
			if tc.quarantineTarget {
				targetID, sourceID = quarantinedID, ordinary.ID
			}
			beforeGeneration := movie.RenderGeneration
			result, err := actresses.Merge(ctx, targetID, sourceID, nil)
			require.NoError(t, err)
			require.False(t, result.MergedActress.Verified)

			var survivor models.Actress
			require.NoError(t, db.First(&survivor, targetID).Error)
			require.True(t, survivor.AmbiguityQuarantined)
			resolved, outcome, err := ResolveActressIdentityTx(db.DB, &models.Actress{DMMID: 88101, FirstName: "Same", LastName: "Person"})
			require.NoError(t, err)
			require.Equal(t, ResolutionAmbiguous, outcome)
			require.Equal(t, targetID, resolved.ID)

			persisted, err := movies.FindByContentID(ctx, movie.ContentID)
			require.NoError(t, err)
			require.Empty(t, persisted.Actresses)
			if tc.quarantineTarget {
				require.Equal(t, beforeGeneration, persisted.RenderGeneration)
			} else {
				require.Equal(t, beforeGeneration+1, persisted.RenderGeneration)
			}
			counts, err := NewCreditCollisionRepository(db).CountOpenByMovieBatch(ctx, []string{movie.ContentID})
			require.NoError(t, err)
			require.EqualValues(t, 1, counts[movie.ContentID])
			require.ErrorIs(t, movies.WithApplyArtifactPublicationFence(ctx, movie.ContentID, persisted.RenderGeneration, func(*models.Movie) error { return nil }), ErrApplyArtifactPublicationBlocked)
		})
	}
}

func TestMergeAssociationAndProjectionFailuresRemainAtomic(t *testing.T) {
	t.Run("association load", func(t *testing.T) {
		ctx := context.Background()
		db := newCreditTestDB(t)
		repo := NewActressRepository(db)
		target := models.Actress{FirstName: "Target", Verified: true, Origin: ActressOriginUser}
		source := models.Actress{FirstName: "Source", Verified: true, Origin: ActressOriginUser}
		require.NoError(t, db.Create(&target).Error)
		require.NoError(t, db.Create(&source).Error)
		movie := models.Movie{ContentID: "merge-association-failure", ID: "merge-association-failure", Title: "Merge failure", Actresses: []models.Actress{source}}
		require.NoError(t, db.Create(&movie).Error)
		plan, err := repo.merger.PlanMerge(ctx, target.ID, source.ID, nil)
		require.NoError(t, err)
		injectDatabaseCallbackError(t, db, "query", "movies", 2)

		_, err = repo.merger.ExecuteMerge(ctx, plan, db)
		require.Error(t, err)
		var sourceAfter models.Actress
		require.NoError(t, db.First(&sourceAfter, source.ID).Error)
	})

	t.Run("verified projection restore", func(t *testing.T) {
		ctx := context.Background()
		db := newCreditTestDB(t)
		repo := NewActressRepository(db)
		movies := NewMovieRepository(db)
		verified := models.Actress{FirstName: "Same", LastName: "Person", Verified: true, Origin: ActressOriginUser}
		require.NoError(t, db.Create(&verified).Error)
		movie, err := movies.Upsert(ctx, creditMovie("merge-projection-failure", []models.MovieCredit{{
			CreditedName: "Same Person",
			Scraped:      models.Actress{DMMID: 88104, FirstName: "Same", LastName: "Person"},
		}}))
		require.NoError(t, err)
		candidateID := movie.Credits[0].ActressID
		plan, err := repo.merger.PlanMerge(ctx, candidateID, verified.ID, nil)
		require.NoError(t, err)
		require.NoError(t, db.Exec(`CREATE TRIGGER fail_merge_projection BEFORE INSERT ON movie_actresses BEGIN SELECT RAISE(FAIL, 'projection failure'); END`).Error)

		_, err = repo.merger.ExecuteMerge(ctx, plan, db)
		require.ErrorContains(t, err, "projection failure")
		var candidateAfter, verifiedAfter models.Actress
		require.NoError(t, db.First(&candidateAfter, candidateID).Error)
		require.NoError(t, db.First(&verifiedAfter, verified.ID).Error)
		require.False(t, candidateAfter.Verified)
		require.True(t, candidateAfter.AmbiguityQuarantined)
		require.True(t, verifiedAfter.Verified)
	})
}

func TestVerifiedMergeFieldReconcileFailureRollsBack(t *testing.T) {
	ctx := context.Background()
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	target := models.Actress{FirstName: "Target", Verified: true, Origin: ActressOriginUser}
	source := models.Actress{FirstName: "Source", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&target).Error)
	require.NoError(t, db.Create(&source).Error)
	movie := models.Movie{ContentID: "merge-reconcile-rollback", ID: "merge-reconcile-rollback", Title: "rollback", RenderGeneration: 9}
	require.NoError(t, db.Create(&movie).Error)
	credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: source.ID, CreditedName: "Reported", Origin: string(models.CreditOriginScrape)}
	require.NoError(t, db.Create(&credit).Error)
	collision := models.CreditCollision{CreditID: credit.ID, MovieContentID: movie.ContentID, Field: models.CreditFieldCreditedName, ReportedValue: "Reported", Status: models.CollisionStatusOpen}
	require.NoError(t, db.Create(&collision).Error)
	plan, err := repo.merger.PlanMerge(ctx, target.ID, source.ID, nil)
	require.NoError(t, err)
	// The first collision update is verified identity closure; fail the following
	// field-local reconciliation to prove the later transition remains atomic.
	injectDatabaseCallbackError(t, db, "update", "credit_collisions", 2)

	_, err = repo.merger.ExecuteMerge(ctx, plan, db)
	require.Error(t, err)
	var sourceAfter models.Actress
	require.NoError(t, db.First(&sourceAfter, source.ID).Error)
	var creditAfter models.MovieCredit
	require.NoError(t, db.First(&creditAfter, credit.ID).Error)
	require.Equal(t, source.ID, creditAfter.ActressID)
	var collisionAfter models.CreditCollision
	require.NoError(t, db.First(&collisionAfter, collision.ID).Error)
	require.Equal(t, models.CollisionStatusOpen, collisionAfter.Status)
	var movieAfter models.Movie
	require.NoError(t, db.First(&movieAfter, "content_id = ?", movie.ContentID).Error)
	require.Equal(t, movie.RenderGeneration, movieAfter.RenderGeneration)
}

func TestPromoteCandidateDismissalReadFailurePreservesState(t *testing.T) {
	for _, dismissed := range []bool{false, true} {
		name := "active candidate"
		if dismissed {
			name = "dismissed candidate"
		}
		t.Run(name, func(t *testing.T) {
			db := newCreditTestDB(t)
			repo := NewActressRepository(db)
			candidate := models.Actress{FirstName: "Old", LastName: "Candidate", JapaneseName: "旧名", Origin: ActressOriginScrape}
			require.NoError(t, db.Create(&candidate).Error)
			movie := models.Movie{ContentID: "promotion-read-contract", ID: "PROMOTION-READ", RenderGeneration: 12, Actresses: []models.Actress{candidate}}
			require.NoError(t, db.Create(&movie).Error)
			credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: candidate.ID, CreditedName: "Old Candidate", OverrideName: "Local credit", UserOverride: true, Origin: string(models.CreditOriginUser)}
			require.NoError(t, db.Create(&credit).Error)
			require.NoError(t, db.Create(&models.ActressTranslation{ActressID: candidate.ID, Language: "en", DisplayName: "Old translation"}).Error)
			require.NoError(t, repo.SetCandidateDismissed(t.Context(), candidate.ID, dismissed))
			before := previewDatabaseState(t, db)

			// Fail the actual dismissal lookup, not identity loading or an update.
			// A failed read must never be treated as an empty (not dismissed) result.
			failure := errors.New("dismissal lookup unavailable")
			const callback = "test:promotion-dismissal-read-failure"
			reads := 0
			require.NoError(t, db.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
				if tx.Statement.Table == "actress_candidate_dismissals" {
					reads++
					_ = tx.AddError(failure)
				}
			}))
			t.Cleanup(func() { _ = db.Callback().Query().Remove(callback) })
			promote := func() error {
				return repo.PromoteCandidate(t.Context(), candidate.ID, "New", "Candidate", "新名", "new-thumb")
			}
			require.ErrorIs(t, promote(), failure)
			require.Equal(t, 1, reads, "non-lock lookup failures must not be retried")
			require.NoError(t, db.Callback().Query().Remove(callback))
			require.Equal(t, before, previewDatabaseState(t, db), "failed promotion must preserve identity, credits, translation, disposition, and render state")

			if dismissed {
				require.ErrorIs(t, promote(), ErrCandidateDismissed)
				require.Equal(t, before, previewDatabaseState(t, db), "recovering the read must still enforce dismissal")
				require.NoError(t, repo.SetCandidateDismissed(t.Context(), candidate.ID, false))
			}
			require.NoError(t, promote())
			stored, err := repo.FindByID(t.Context(), candidate.ID)
			require.NoError(t, err)
			require.True(t, stored.Verified)
			require.Equal(t, ActressOriginUser, stored.Origin)
			require.Equal(t, "New", stored.FirstName)
			require.Equal(t, "新名", stored.JapaneseName)
			require.Equal(t, "new-thumb", stored.ThumbURL)
			var storedMovie models.Movie
			require.NoError(t, db.First(&storedMovie, "content_id = ?", movie.ContentID).Error)
			require.True(t, storedMovie.RenderDirty)
			require.Equal(t, movie.RenderGeneration+1, storedMovie.RenderGeneration)
			var storedCredit models.MovieCredit
			require.NoError(t, db.First(&storedCredit, credit.ID).Error)
			require.Equal(t, candidate.ID, storedCredit.ActressID)
			require.Equal(t, credit.OverrideName, storedCredit.OverrideName)
			require.True(t, storedCredit.UserOverride)
			var translations int64
			require.NoError(t, db.Model(&models.ActressTranslation{}).Where("actress_id = ?", candidate.ID).Count(&translations).Error)
			require.Zero(t, translations, "successful canonical rename must invalidate old translations")
		})
	}
}

func TestPromoteCandidateIgnoredUpdatePreservesStateAndRetries(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	candidate := models.Actress{FirstName: "Old", LastName: "Candidate", JapaneseName: "旧名", Origin: ActressOriginScrape}
	require.NoError(t, db.Create(&candidate).Error)
	movie := models.Movie{ContentID: "promotion-ignore", ID: "PROMOTION-IGNORE", RenderGeneration: 12, Actresses: []models.Actress{candidate}}
	require.NoError(t, db.Create(&movie).Error)
	credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: candidate.ID, CreditedName: "Old Candidate", OverrideName: "Local credit", UserOverride: true, Origin: string(models.CreditOriginUser)}
	require.NoError(t, db.Create(&credit).Error)
	require.NoError(t, db.Create(&models.ActressTranslation{ActressID: candidate.ID, Language: "en", DisplayName: "Old translation"}).Error)
	before := previewDatabaseState(t, db)
	// SQLite's supported IGNORE policy reports a successful statement with no
	// changed rows. Promotion must verify the write happened before invalidating
	// translations, transitioning aliases, or marking movie renders dirty.
	require.NoError(t, db.Exec(fmt.Sprintf(`CREATE TRIGGER ignore_candidate_promotion
  BEFORE UPDATE OF verified ON actresses WHEN OLD.id = %d AND NEW.verified = 1
  BEGIN SELECT RAISE(IGNORE); END`, candidate.ID)).Error)
	t.Cleanup(func() { _ = db.Exec("DROP TRIGGER IF EXISTS ignore_candidate_promotion").Error })
	promote := func() error {
		return repo.PromoteCandidate(t.Context(), candidate.ID, "New", "Candidate", "新名", "new-thumb")
	}
	require.ErrorIs(t, promote(), ErrCandidateAlreadyVerified)
	require.Equal(t, before, previewDatabaseState(t, db))
	require.NoError(t, db.Exec("DROP TRIGGER ignore_candidate_promotion").Error)
	require.NoError(t, promote())
	stored, err := repo.FindByID(t.Context(), candidate.ID)
	require.NoError(t, err)
	require.True(t, stored.Verified)
	require.Equal(t, ActressOriginUser, stored.Origin)
	require.Equal(t, "New", stored.FirstName)
	require.Equal(t, "新名", stored.JapaneseName)
	require.Equal(t, "new-thumb", stored.ThumbURL)
	var translations int64
	require.NoError(t, db.Model(&models.ActressTranslation{}).Where("actress_id = ?", candidate.ID).Count(&translations).Error)
	require.Zero(t, translations)
	var storedMovie models.Movie
	require.NoError(t, db.First(&storedMovie, "content_id = ?", movie.ContentID).Error)
	require.True(t, storedMovie.RenderDirty)
	require.Equal(t, movie.RenderGeneration+1, storedMovie.RenderGeneration)
	var storedCredit models.MovieCredit
	require.NoError(t, db.First(&storedCredit, credit.ID).Error)
	require.Equal(t, candidate.ID, storedCredit.ActressID)
	require.Equal(t, credit.OverrideName, storedCredit.OverrideName)
	require.True(t, storedCredit.UserOverride)
}

func TestCanonicalTranslationInvalidationRollsBackWithMutation(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	actress := models.Actress{FirstName: "Before", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&actress).Error)
	translation := models.ActressTranslation{ActressID: actress.ID, Language: "en", DisplayName: "Before EN", SourceName: "translation:openai"}
	require.NoError(t, db.Create(&translation).Error)
	require.NoError(t, db.Exec("CREATE TRIGGER fail_translation_delete BEFORE DELETE ON actress_translations BEGIN SELECT RAISE(ABORT, 'injected translation delete failure'); END").Error)

	err := repo.UpdateCanonicalFields(t.Context(), actress.ID, "After", "", "", "")
	require.Error(t, err)
	var stored models.Actress
	require.NoError(t, db.First(&stored, actress.ID).Error)
	require.Equal(t, "Before", stored.FirstName)
	require.NoError(t, db.First(&translation, translation.ID).Error)
}

type promotionCandidateReadContextKey struct{}

func TestPromoteCandidateRetriesReadThenWriterUpgradeConflict(t *testing.T) {
	db, err := New(&Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "promotion-race.db"), LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(2)
	repo := NewActressRepository(db)
	candidate := models.Actress{FirstName: "Candidate", LastName: "Before", Origin: ActressOriginScrape}
	require.NoError(t, db.Create(&candidate).Error)
	movie := models.Movie{ContentID: "promotion-writer-upgrade", ID: "promotion-writer-upgrade", RenderGeneration: 4}
	require.NoError(t, db.Create(&movie).Error)
	require.NoError(t, db.Create(&models.MovieCredit{MovieContentID: movie.ContentID, ActressID: candidate.ID}).Error)

	ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), promotionCandidateReadContextKey{}, true), 10*time.Second)
	defer cancel()
	candidateRead := make(chan struct{})
	releasePromotion := make(chan struct{})
	var once sync.Once
	callbackName := "test:pause_promotion_candidate_read"
	require.NoError(t, db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement == nil || tx.Statement.Table != "actresses" || tx.Statement.Context.Value(promotionCandidateReadContextKey{}) != true {
			return
		}
		loaded, ok := tx.Statement.Dest.(*models.Actress)
		if !ok || loaded.ID != candidate.ID {
			return
		}
		once.Do(func() {
			close(candidateRead)
			select {
			case <-releasePromotion:
			case <-ctx.Done():
			}
		})
	}))
	t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })

	promotionErr := make(chan error, 1)
	go func() {
		promotionErr <- repo.PromoteCandidate(ctx, candidate.ID, "Stale", "Request", "", "stale-thumb")
	}()
	select {
	case <-candidateRead:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	require.NoError(t, repo.UpdateCanonicalFields(t.Context(), candidate.ID, "Catalog", "Winner", "勝者", "winner-thumb"))
	close(releasePromotion)
	select {
	case err := <-promotionErr:
		require.ErrorIs(t, err, ErrCandidateAlreadyVerified)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	var stored models.Actress
	require.NoError(t, db.First(&stored, candidate.ID).Error)
	require.Equal(t, "Catalog", stored.FirstName)
	require.Equal(t, "Winner", stored.LastName)
	require.Equal(t, "勝者", stored.JapaneseName)
	require.Equal(t, "winner-thumb", stored.ThumbURL)
	require.True(t, stored.Verified)
	var staleAliases int64
	require.NoError(t, db.Model(&models.ActressAlias{}).Where("alias_name IN ? OR canonical_name IN ?", []string{"Request Stale", "Stale Request"}, []string{"Request Stale", "Stale Request"}).Count(&staleAliases).Error)
	require.Zero(t, staleAliases)
	var projectedIDs []uint
	require.NoError(t, db.Table("movie_actresses").Where("movie_content_id = ?", movie.ContentID).Pluck("actress_id", &projectedIDs).Error)
	require.Equal(t, []uint{candidate.ID}, projectedIDs)
	require.NoError(t, db.First(&movie, "content_id = ?", movie.ContentID).Error)
	require.Equal(t, int64(5), movie.RenderGeneration)
}

func TestCanonicalTranslationKeyCoversEmptyAndNormalizedIdentity(t *testing.T) {
	require.Empty(t, actressCanonicalTranslationKey(nil))
	require.Empty(t, actressCanonicalTranslationKey(&models.Actress{}))
	left := actressCanonicalTranslationKey(&models.Actress{FirstName: " ＴＡＲＧＥＴ ", LastName: "Person", JapaneseName: " 人 "})
	right := actressCanonicalTranslationKey(&models.Actress{FirstName: "target", LastName: " person ", JapaneseName: "人"})
	require.Equal(t, left, right)
}

func TestMergeTranslationReconciliationDeleteFailuresReturnError(t *testing.T) {
	t.Run("mixed canonical target invalidation", func(t *testing.T) {
		db := newCreditTestDB(t)
		injectDatabaseCallbackError(t, db, "delete", "actress_translations", 1)
		require.Error(t, reconcileMergedActressTranslationsTx(db.DB, 1, 2, "target", "source", "mixed"))
	})
	t.Run("equal canonical overlap", func(t *testing.T) {
		db := newCreditTestDB(t)
		target := models.Actress{FirstName: "Same"}
		source := models.Actress{FirstName: "Same"}
		require.NoError(t, db.Create(&target).Error)
		require.NoError(t, db.Create(&source).Error)
		require.NoError(t, db.Create(&models.ActressTranslation{ActressID: target.ID, Language: "en"}).Error)
		require.NoError(t, db.Create(&models.ActressTranslation{ActressID: source.ID, Language: "en"}).Error)
		injectDatabaseCallbackError(t, db, "delete", "actress_translations", 1)
		require.Error(t, reconcileMergedActressTranslationsTx(db.DB, target.ID, source.ID, "same", "same", "same"))
	})
}

func TestCanonicalMutationTranslationDeleteFailuresRollBack(t *testing.T) {
	tests := []struct {
		name string
		seed func(*testing.T, *DB) (*models.Actress, func(*ActressRepository) error)
	}{
		{
			name: "update",
			seed: func(t *testing.T, db *DB) (*models.Actress, func(*ActressRepository) error) {
				a := &models.Actress{FirstName: "Before", Verified: true, Origin: ActressOriginUser}
				require.NoError(t, db.Create(a).Error)
				return a, func(repo *ActressRepository) error {
					changed := *a
					changed.FirstName = "After"
					return repo.Update(t.Context(), &changed)
				}
			},
		},
		{
			name: "rename",
			seed: func(t *testing.T, db *DB) (*models.Actress, func(*ActressRepository) error) {
				a := &models.Actress{FirstName: "Before", Verified: true, Origin: ActressOriginUser}
				require.NoError(t, db.Create(a).Error)
				return a, func(repo *ActressRepository) error { return repo.RenameNameFields(t.Context(), a.ID, "After", "", "") }
			},
		},
		{
			name: "promote",
			seed: func(t *testing.T, db *DB) (*models.Actress, func(*ActressRepository) error) {
				a := &models.Actress{FirstName: "Before", Origin: ActressOriginScrape}
				require.NoError(t, db.Create(a).Error)
				return a, func(repo *ActressRepository) error {
					return repo.PromoteCandidate(t.Context(), a.ID, "After", "", "", "")
				}
			},
		},
		{
			name: "import",
			seed: func(t *testing.T, db *DB) (*models.Actress, func(*ActressRepository) error) {
				a := &models.Actress{DMMID: 991991, FirstName: "Before", Origin: ActressOriginScrape}
				require.NoError(t, db.Create(a).Error)
				return a, func(repo *ActressRepository) error {
					incoming := &models.Actress{DMMID: a.DMMID, FirstName: "After"}
					return repo.ImportUpsert(t.Context(), incoming)
				}
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			db := newCreditTestDB(t)
			actress, mutate := test.seed(t, db)
			translation := models.ActressTranslation{ActressID: actress.ID, Language: "en", DisplayName: "Before EN", SourceName: "translation:openai"}
			require.NoError(t, db.Create(&translation).Error)
			injectDatabaseCallbackError(t, db, "delete", "actress_translations", 1)
			require.Error(t, mutate(NewActressRepository(db)))
			var stored models.Actress
			require.NoError(t, db.First(&stored, actress.ID).Error)
			require.Equal(t, "Before", stored.FirstName)
			require.NoError(t, db.First(&translation, translation.ID).Error)
		})
	}
}

func TestCollisionCanonicalInvalidationLateFailuresRollBack(t *testing.T) {
	t.Run("reload current identity", func(t *testing.T) {
		db, service, _, collision := collisionFixture(t)
		callbackName := "test:fail_post_adoption_actress_reload"
		require.NoError(t, db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
			if tx.Statement == nil || tx.Statement.Schema == nil || tx.Statement.Schema.Table != "actresses" {
				return
			}
			if _, ok := tx.Statement.Dest.(*models.Actress); ok {
				_ = tx.AddError(gorm.ErrInvalidDB)
			}
		}))
		t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })
		_, err := service.Resolve(t.Context(), collision.ID, models.CollisionResolutionAdoptCanonical, 0)
		require.Error(t, err)
		var stored models.CreditCollision
		require.NoError(t, db.First(&stored, collision.ID).Error)
		require.Equal(t, models.CollisionStatusOpen, stored.Status)
	})
	t.Run("delete translations", func(t *testing.T) {
		db, service, credit, collision := collisionFixture(t)
		translation := models.ActressTranslation{ActressID: credit.ActressID, Language: "en", SourceName: "translation:openai"}
		require.NoError(t, db.Create(&translation).Error)
		injectDatabaseCallbackError(t, db, "delete", "actress_translations", 1)
		_, err := service.Resolve(t.Context(), collision.ID, models.CollisionResolutionAdoptCanonical, 0)
		require.Error(t, err)
		require.NoError(t, db.First(&translation, translation.ID).Error)
		var stored models.CreditCollision
		require.NoError(t, db.First(&stored, collision.ID).Error)
		require.Equal(t, models.CollisionStatusOpen, stored.Status)
	})
}

func TestPromoteCandidateValidationPrecedesDatabaseAccess(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	require.NoError(t, db.Close())
	err := repo.PromoteCandidate(t.Context(), 42, " ", "Last", " ", " thumb ")
	require.ErrorIs(t, err, ErrInvalidLookup)
	require.False(t, errors.Is(err, ErrCandidateAlreadyVerified))
}

func TestCandidateBackfillEvidenceReadFailures(t *testing.T) {
	for _, tc := range []struct {
		name, table string
		occurrence  int
	}{
		{name: "live collisions", table: "credit_collisions", occurrence: 1},
		{name: "verified identities", table: "actresses", occurrence: 2},
		{name: "aliases", table: "actress_aliases", occurrence: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newCreditTestDB(t)
			// Evidence reads remain fail-closed whenever candidates need reconciliation.
			require.NoError(t, db.Create(&models.Actress{JapaneseName: "Candidate"}).Error)
			injectDatabaseCallbackError(t, db, "query", tc.table, tc.occurrence)
			require.Error(t, backfillActressCandidateNameKeys(t.Context(), db.DB))
		})
	}
}

func TestCandidateBackfillChunkedReadsAndIdempotentWrites(t *testing.T) {
	for _, count := range []int{0, 1, 1000} {
		t.Run(fmt.Sprintf("candidates-%d", count), func(t *testing.T) {
			db := newCreditTestDB(t)
			candidates := make([]models.Actress, count)
			for i := range candidates {
				candidates[i] = models.Actress{JapaneseName: fmt.Sprintf("Candidate %04d", i), Origin: ActressOriginScrape}
			}
			if count > 0 {
				require.NoError(t, db.CreateInBatches(&candidates, 200).Error)
			}
			var reads, writes atomic.Int64
			require.NoError(t, db.Callback().Query().After("gorm:query").Register("count_candidate_backfill_reads", func(*gorm.DB) { reads.Add(1) }))
			require.NoError(t, db.Callback().Update().After("gorm:update").Register("count_candidate_backfill_updates", func(*gorm.DB) { writes.Add(1) }))
			require.NoError(t, db.Callback().Raw().After("gorm:raw").Register("count_candidate_backfill_raw", func(tx *gorm.DB) {
				if tx.Statement != nil && len(tx.Statement.SQL.String()) >= 6 && tx.Statement.SQL.String()[:6] == "UPDATE" && !strings.Contains(tx.Statement.SQL.String(), "actress_quarantine_state") {
					writes.Add(1)
				}
			}))
			require.NoError(t, backfillActressCandidateNameKeys(t.Context(), db.DB))
			expectedReads := 5 + 2*((count+255)/256) // Includes one persisted revision read.
			if count == 0 {
				expectedReads = 2
			}
			require.EqualValues(t, expectedReads, reads.Load())
			require.LessOrEqual(t, writes.Load(), int64(4))
			reads.Store(0)
			writes.Store(0)
			require.NoError(t, backfillActressCandidateNameKeys(t.Context(), db.DB))
			require.EqualValues(t, 2+3*min(count, 1), reads.Load(), "warm backfill performs fixed reads without rehydration")
			require.Zero(t, writes.Load())
		})
	}
}

func TestMoveMovieAssociationsDoesNotInventCastForMissingLegacyActress(t *testing.T) {
	db := newDatabaseTestDB(t)
	// Older databases can contain join rows whose actress no longer exists.
	// Such rows locate a movie but must not authorize replacing its real cast.
	require.NoError(t, db.Exec("PRAGMA foreign_keys = OFF").Error)
	target := models.Actress{FirstName: "Target", DMMID: 73101}
	other := models.Actress{FirstName: "Unrelated", DMMID: 73102}
	require.NoError(t, db.Create(&target).Error)
	require.NoError(t, db.Create(&other).Error)
	const missingID uint = 999999
	var missingCount int64
	require.NoError(t, db.Model(&models.Actress{}).Where("id = ?", missingID).Count(&missingCount).Error)
	require.Zero(t, missingCount)
	for _, withTarget := range []bool{false, true} {
		contentID := "missing-legacy-actress"
		if withTarget {
			contentID += "-with-target"
		}
		movie := models.Movie{ContentID: contentID, ID: contentID}
		require.NoError(t, db.Create(&movie).Error)
		require.NoError(t, db.Model(&movie).Association("Actresses").Append(&other))
		if withTarget {
			require.NoError(t, db.Model(&movie).Association("Actresses").Append(&target))
		}
		require.NoError(t, db.Exec("INSERT INTO movie_actresses (movie_content_id, actress_id) VALUES (?, ?)", contentID, missingID).Error)
	}
	type association struct {
		MovieContentID string
		ActressID      uint
	}
	var before []association
	require.NoError(t, db.Table("movie_actresses").Order("movie_content_id, actress_id").Find(&before).Error)
	require.Len(t, before, 5)
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		count, err := moveMovieAssociations(tx, missingID, target.ID)
		require.NoError(t, err)
		require.Zero(t, count, "an orphan join row is not a loaded source identity")
		return err
	}))
	var after []association
	require.NoError(t, db.Table("movie_actresses").Order("movie_content_id, actress_id").Find(&after).Error)
	require.Equal(t, before, after, "skipping the missing identity must preserve both real cast and legacy evidence")
}

func TestLegacyNativeQuarantinedCandidateIsNotPromoted(t *testing.T) {
	db := newCreditTestDB(t)
	legacy := models.Actress{FirstName: "依本しおり", Verified: false, AmbiguityQuarantined: true, Origin: ActressOriginScrape}
	require.NoError(t, db.Create(&legacy).Error)
	_, _, err := ResolveActressIdentityTx(db.DB, &models.Actress{JapaneseName: "依本しおり"})
	require.ErrorIs(t, err, ErrActressCandidateAmbiguous)
	var stored models.Actress
	require.NoError(t, db.First(&stored, legacy.ID).Error)
	require.Equal(t, legacy, stored)
}

func TestLegacyNativeRescrapeAmbiguityKeepsCollision(t *testing.T) {
	db := newCreditTestDB(t)
	legacy := models.Actress{FirstName: "依本しおり", Verified: true, Origin: ActressOriginUser}
	canonical := models.Actress{JapaneseName: "依本しおり", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&legacy).Error)
	require.NoError(t, db.Create(&canonical).Error)
	var candidateID uint
	var creditID uint
	for i := 0; i < 2; i++ {
		movie := creditMovie("legacy-native-ambiguous", []models.MovieCredit{
			{CreditedJapaneseName: "依本しおり", Source: "javlibrary", Scraped: models.Actress{JapaneseName: "依本しおり"}},
		})
		saved, err := creditCoverageUpserter(db).Upsert(t.Context(), movie)
		require.NoError(t, err)
		require.Len(t, saved.Credits, 1)
		credit := saved.Credits[0]
		require.NotEqual(t, legacy.ID, credit.ActressID)
		require.NotEqual(t, canonical.ID, credit.ActressID)
		if i == 0 {
			candidateID = credit.ActressID
			creditID = credit.ID
		}
		require.Equal(t, candidateID, credit.ActressID)
		require.Equal(t, creditID, credit.ID)
		var candidate models.Actress
		require.NoError(t, db.First(&candidate, candidateID).Error)
		require.False(t, candidate.Verified)
		require.True(t, candidate.AmbiguityQuarantined)
		var collisions []models.CreditCollision
		require.NoError(t, db.Where("credit_id = ? AND field = ? AND status = ?", creditID, models.CreditFieldIdentityLink, models.CollisionStatusOpen).Find(&collisions).Error)
		require.Len(t, collisions, 1)
	}
}

func failNextQuarantineRecompute(t *testing.T, db *DB) {
	t.Helper()
	// Force a pending repair so the injected oracle failure is not a clean skip.
	require.NoError(t, db.Exec("UPDATE actress_quarantine_state SET revision=revision+1").Error)
	name := fmt.Sprintf("fail-quarantine-recompute-%p", t)
	fired := false
	require.NoError(t, db.Callback().Query().After("gorm:query").Register(name, func(tx *gorm.DB) {
		if fired || tx.Statement == nil || tx.Statement.Table != "actresses" {
			return
		}
		sql := tx.Statement.SQL.String()
		if strings.Contains(sql, "verified = ?") && strings.Contains(sql, "ORDER BY id") && len(tx.Statement.Vars) > 0 && tx.Statement.Vars[0] == false {
			fired = true
			_ = tx.AddError(errors.New("quarantine recompute fault"))
		}
	}))
	t.Cleanup(func() { _ = db.Callback().Query().Remove(name) })
}

func failNextResolvedActressReload(t *testing.T, db *DB) {
	t.Helper()
	name := fmt.Sprintf("fail-resolved-reload-%p", t)
	fired := false
	require.NoError(t, db.Callback().Query().After("gorm:query").Register(name, func(tx *gorm.DB) {
		if fired || tx.Statement == nil || tx.Statement.Table != "actresses" {
			return
		}
		sql := tx.Statement.SQL.String()
		if strings.Contains(sql, "WHERE `actresses`.`id` = ?") {
			fired = true
			_ = tx.AddError(errors.New("resolved reload fault"))
		}
	}))
	t.Cleanup(func() { _ = db.Callback().Query().Remove(name) })
}

func TestMovieUpsertFinalMaintenanceFailuresRollBack(t *testing.T) {
	t.Run("render invalidation", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewMovieRepository(db)
		movie := &models.Movie{ContentID: "final-render-rollback", ID: "FINAL-RENDER-ROLLBACK", Title: "Before"}
		_, err := repo.Upsert(context.Background(), movie)
		require.NoError(t, err)

		movie.Title = "After"
		injectDatabaseCallbackError(t, db, "query", "movies", 4)
		_, err = repo.Upsert(context.Background(), movie)
		require.Error(t, err)

		var stored models.Movie
		require.NoError(t, db.First(&stored, "content_id = ?", movie.ContentID).Error)
		require.Equal(t, "Before", stored.Title)
	})

	t.Run("quarantine recompute", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewMovieRepository(db)
		movie := &models.Movie{ContentID: "final-quarantine-rollback", ID: "FINAL-QUARANTINE-ROLLBACK", Title: "Before"}
		_, err := repo.Upsert(context.Background(), movie)
		require.NoError(t, err)

		movie.Title = "After"
		failNextQuarantineRecompute(t, db)
		_, err = repo.Upsert(context.Background(), movie)
		require.ErrorContains(t, err, "quarantine recompute fault")

		var stored models.Movie
		require.NoError(t, db.First(&stored, "content_id = ?", movie.ContentID).Error)
		require.Equal(t, "Before", stored.Title)
	})
	t.Run("credit reload", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewMovieRepository(db)
		movie := &models.Movie{ContentID: "final-credit-reload-rollback", ID: "FINAL-CREDIT-RELOAD-ROLLBACK", Title: "Before"}
		_, err := repo.Upsert(context.Background(), movie)
		require.NoError(t, err)

		movie.Title = "After"
		injectDatabaseCallbackError(t, db, "query", "movie_credits", 5)
		_, err = repo.Upsert(context.Background(), movie)
		require.Error(t, err)

		var stored models.Movie
		require.NoError(t, db.First(&stored, "content_id = ?", movie.ContentID).Error)
		require.Equal(t, "Before", stored.Title)
	})
}

func TestActressMutationsRollBackWhenQuarantineFinalizationFails(t *testing.T) {
	t.Run("update", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewActressRepository(db)
		actress := models.Actress{FirstName: "Before", Verified: true, Origin: ActressOriginUser}
		require.NoError(t, db.Create(&actress).Error)
		actress.FirstName = "After"
		failNextQuarantineRecompute(t, db)
		require.ErrorContains(t, repo.Update(context.Background(), &actress), "quarantine recompute fault")
		var stored models.Actress
		require.NoError(t, db.First(&stored, actress.ID).Error)
		require.Equal(t, "Before", stored.FirstName)
	})

	t.Run("rename", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewActressRepository(db)
		actress := models.Actress{JapaneseName: "Before", Verified: true, Origin: ActressOriginUser}
		require.NoError(t, db.Create(&actress).Error)
		failNextQuarantineRecompute(t, db)
		require.ErrorContains(t, repo.RenameNameFields(context.Background(), actress.ID, "", "", "After"), "quarantine recompute fault")
		var stored models.Actress
		require.NoError(t, db.First(&stored, actress.ID).Error)
		require.Equal(t, "Before", stored.JapaneseName)
	})

	t.Run("delete", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewActressRepository(db)
		actress := models.Actress{FirstName: "Keep", Verified: true, Origin: ActressOriginUser}
		require.NoError(t, db.Create(&actress).Error)
		failNextQuarantineRecompute(t, db)
		require.ErrorContains(t, repo.Delete(context.Background(), actress.ID), "quarantine recompute fault")
		var count int64
		require.NoError(t, db.Model(&models.Actress{}).Where("id = ?", actress.ID).Count(&count).Error)
		require.EqualValues(t, 1, count)
	})

	t.Run("merge", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewActressRepository(db)
		target := models.Actress{FirstName: "Target", Verified: true, Origin: ActressOriginUser}
		source := models.Actress{FirstName: "Source", Verified: true, Origin: ActressOriginUser}
		require.NoError(t, db.Create(&target).Error)
		require.NoError(t, db.Create(&source).Error)
		failNextQuarantineRecompute(t, db)
		_, err := repo.merger.Merge(context.Background(), target.ID, source.ID, nil, db)
		require.ErrorContains(t, err, "quarantine recompute fault")
		var count int64
		require.NoError(t, db.Model(&models.Actress{}).Where("id IN ?", []uint{target.ID, source.ID}).Count(&count).Error)
		require.EqualValues(t, 2, count)
	})
}

func TestResolutionAndCollisionRollBackWhenQuarantineFinalizationFails(t *testing.T) {
	t.Run("resolution", func(t *testing.T) {
		db := newCreditTestDB(t)
		failNextQuarantineRecompute(t, db)
		_, _, err := ResolveActressIdentityTx(db.DB, &models.Actress{DMMID: 820001, JapaneseName: "Rollback Resolution"})
		require.ErrorContains(t, err, "quarantine recompute fault")
		var count int64
		require.NoError(t, db.Model(&models.Actress{}).Where("dmm_id = ?", 820001).Count(&count).Error)
		require.Zero(t, count)
	})

	t.Run("service resolution", func(t *testing.T) {
		db, service, _, collision := collisionFixture(t)
		failNextQuarantineRecompute(t, db)
		_, err := service.Resolve(context.Background(), collision.ID, models.CollisionResolutionKeepIdentity, 0)
		require.ErrorContains(t, err, "quarantine recompute fault")
		require.NoError(t, db.First(&collision, collision.ID).Error)
		require.Equal(t, models.CollisionStatusOpen, collision.Status)
	})
	t.Run("finalized reload", func(t *testing.T) {
		db := newCreditTestDB(t)
		failNextResolvedActressReload(t, db)
		_, _, err := ResolveActressIdentityTx(db.DB, &models.Actress{DMMID: 820002, JapaneseName: "Rollback Reload"})
		require.ErrorContains(t, err, "resolved reload fault")
		var count int64
		require.NoError(t, db.Model(&models.Actress{}).Where("dmm_id = ?", 820002).Count(&count).Error)
		require.Zero(t, count)
	})

}

func TestCollisionTransactionBoundariesAndFaults(t *testing.T) {
	t.Run("resolve and close finalize", func(t *testing.T) {
		db, service, credit, collision := collisionFixture(t)
		require.NoError(t, service.Collisions.Resolve(context.Background(), collision.ID, models.CollisionResolutionKeepIdentity))
		require.NoError(t, db.First(&collision, collision.ID).Error)
		require.Equal(t, models.CollisionStatusResolved, collision.Status)
		require.NoError(t, db.Model(&collision).Updates(map[string]interface{}{colStatus: models.CollisionStatusOpen, colResolution: ""}).Error)
		require.NoError(t, service.Collisions.CloseByCreditTx(db.DB, credit.ID, models.CollisionResolutionByRemoval))
		require.NoError(t, db.First(&collision, collision.ID).Error)
		require.Equal(t, models.CollisionStatusResolved, collision.Status)
	})

	t.Run("reopen update failure rolls back", func(t *testing.T) {
		db, service, _, collision := collisionFixture(t)
		require.NoError(t, db.Model(&collision).Updates(map[string]interface{}{colStatus: models.CollisionStatusResolved, colResolution: models.CollisionResolutionKeepIdentity}).Error)
		require.NoError(t, db.Exec("CREATE TRIGGER fail_collision_reopen BEFORE UPDATE ON credit_collisions BEGIN SELECT RAISE(ABORT, 'reopen fault'); END").Error)
		t.Cleanup(func() { _ = db.Exec("DROP TRIGGER IF EXISTS fail_collision_reopen").Error })
		require.ErrorContains(t, service.Collisions.Reopen(context.Background(), collision.ID), "reopen fault")
		require.NoError(t, db.First(&collision, collision.ID).Error)
		require.Equal(t, models.CollisionStatusResolved, collision.Status)
		require.False(t, collision.UserPinned)
	})

	t.Run("transfer update failure rolls back", func(t *testing.T) {
		db, service, credit, collision := collisionFixture(t)
		target := models.MovieCredit{MovieContentID: credit.MovieContentID, ActressID: credit.ActressID + 1000}
		require.NoError(t, db.Create(&target).Error)
		require.NoError(t, db.Exec("CREATE TRIGGER fail_collision_transfer BEFORE UPDATE ON credit_collisions BEGIN SELECT RAISE(ABORT, 'transfer fault'); END").Error)
		t.Cleanup(func() { _ = db.Exec("DROP TRIGGER IF EXISTS fail_collision_transfer").Error })
		require.ErrorContains(t, service.Collisions.TransferTx(db.DB, credit.ID, target.ID, target.MovieContentID), "transfer fault")
		require.NoError(t, db.First(&collision, collision.ID).Error)
		require.Equal(t, credit.ID, collision.CreditID)
	})
}

func TestCreditRenderMutationFailureKeepsStoredState(t *testing.T) {
	db, service, credit, _ := collisionFixture(t)
	require.NoError(t, db.Exec("CREATE TRIGGER fail_credit_override BEFORE UPDATE ON movie_credits BEGIN SELECT RAISE(ABORT, 'override fault'); END").Error)
	t.Cleanup(func() { _ = db.Exec("DROP TRIGGER IF EXISTS fail_credit_override").Error })
	require.ErrorContains(t, service.Credits.UpdateOverride(context.Background(), credit.ID, "Changed", true), "override fault")
	var stored models.MovieCredit
	require.NoError(t, db.First(&stored, credit.ID).Error)
	require.Empty(t, stored.OverrideName)
	require.False(t, stored.UserOverride)
}

func TestPromotionProjectionRestoreFailureRollsBackIdentity(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	candidate := models.Actress{FirstName: "Candidate", Origin: ActressOriginScrape}
	movie := models.Movie{ContentID: "promote-restore-rollback", ID: "PROMOTE-RESTORE-ROLLBACK"}
	require.NoError(t, db.Create(&candidate).Error)
	require.NoError(t, db.Create(&movie).Error)
	require.NoError(t, db.Create(&models.MovieCredit{MovieContentID: movie.ContentID, ActressID: candidate.ID}).Error)
	require.NoError(t, db.Exec("CREATE TRIGGER fail_projection_restore BEFORE INSERT ON movie_actresses BEGIN SELECT RAISE(ABORT, 'restore fault'); END").Error)
	t.Cleanup(func() { _ = db.Exec("DROP TRIGGER IF EXISTS fail_projection_restore").Error })
	require.ErrorContains(t, repo.PromoteCandidate(context.Background(), candidate.ID, "Promoted", "Identity", "", ""), "restore fault")
	require.NoError(t, db.First(&candidate, candidate.ID).Error)
	require.False(t, candidate.Verified)
	require.Equal(t, "Candidate", candidate.FirstName)
	var associations int64
	require.NoError(t, db.Table("movie_actresses").Where("movie_content_id = ? AND actress_id = ?", movie.ContentID, candidate.ID).Count(&associations).Error)
	require.Zero(t, associations)
}

func injectRawStatementError(t *testing.T, db *DB, fragment string) {
	t.Helper()
	name := fmt.Sprintf("quarantine-propagation:%s", fragment)
	seen := 0
	require.NoError(t, db.DB.Callback().Raw().Before("gorm:raw").Register(name, func(tx *gorm.DB) {
		if tx.Statement == nil || !strings.Contains(tx.Statement.SQL.String(), fragment) {
			return
		}
		seen++
		if seen == 1 {
			_ = tx.AddError(errors.New("injected raw statement error"))
		}
	}))
	t.Cleanup(func() { _ = db.DB.Callback().Raw().Remove(name) })
}

func propagationFlipFixture(t *testing.T, contentID string) *DB {
	t.Helper()
	db := newCreditTestDB(t)
	repos := db.Repositories()
	verified := models.Actress{JapaneseName: "確定名", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, repos.ActressRepo.Create(context.Background(), &verified))
	movie := creditMovie(contentID, []models.MovieCredit{{
		CreditedName:         "舞台名",
		CreditedJapaneseName: "舞台名",
		Scraped:              models.Actress{DMMID: 991003, JapaneseName: "舞台名"},
	}})
	_, err := repos.MovieRepo.UpsertWithTranslations(context.Background(), movie, nil, nil)
	require.NoError(t, err)
	return db
}

func TestPropagateQuarantineTransitionsErrors(t *testing.T) {
	t.Run("collect quarantined", func(t *testing.T) {
		db := propagationFlipFixture(t, "propagate-err-collect-quarantine")
		injectDatabaseCallbackError(t, db, "query", "movie_credits", 1)
		err := NewActressAliasRepository(db).Upsert(context.Background(), &models.ActressAlias{AliasName: "舞台名", CanonicalName: "確定名"})
		require.Error(t, err)
	})
	t.Run("collect unquarantined", func(t *testing.T) {
		db := propagationFlipFixture(t, "propagate-err-collect-unquarantine")
		aliasRepo := NewActressAliasRepository(db)
		require.NoError(t, aliasRepo.Upsert(context.Background(), &models.ActressAlias{AliasName: "舞台名", CanonicalName: "確定名"}))
		injectDatabaseCallbackError(t, db, "query", "movie_credits", 1)
		require.Error(t, aliasRepo.Delete(context.Background(), "舞台名"))
	})
	t.Run("remove join", func(t *testing.T) {
		db := propagationFlipFixture(t, "propagate-err-remove")
		injectRawStatementError(t, db, "DELETE FROM movie_actresses")
		require.Error(t, NewActressAliasRepository(db).Upsert(context.Background(), &models.ActressAlias{AliasName: "舞台名", CanonicalName: "確定名"}))
	})
	t.Run("restore join", func(t *testing.T) {
		db := propagationFlipFixture(t, "propagate-err-restore")
		aliasRepo := NewActressAliasRepository(db)
		require.NoError(t, aliasRepo.Upsert(context.Background(), &models.ActressAlias{AliasName: "舞台名", CanonicalName: "確定名"}))
		injectRawStatementError(t, db, "INSERT OR IGNORE INTO movie_actresses")
		require.Error(t, aliasRepo.Delete(context.Background(), "舞台名"))
	})
	t.Run("mark render dirty", func(t *testing.T) {
		db := propagationFlipFixture(t, "propagate-err-dirty")
		injectDatabaseCallbackError(t, db, "update", "movies", 1)
		require.Error(t, NewActressAliasRepository(db).Upsert(context.Background(), &models.ActressAlias{AliasName: "舞台名", CanonicalName: "確定名"}))
	})
}
