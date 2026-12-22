package database

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func planMergeWhileMutatingPair(t *testing.T, db *DB, repo *ActressRepository, targetID, sourceID uint, resolutions map[string]string, mutate func()) *MergePlan {
	t.Helper()
	loaded := make(chan struct{})
	resume := make(chan struct{})
	var once sync.Once
	callbackName := fmt.Sprintf("test:pause-merge-plan-%d-%d", targetID, sourceID)
	require.NoError(t, db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table != "actresses" {
			return
		}
		if actress, ok := tx.Statement.Dest.(*models.Actress); ok && actress.ID == sourceID {
			once.Do(func() {
				close(loaded)
				<-resume
			})
		}
	}))
	t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })
	type planResult struct {
		plan *MergePlan
		err  error
	}
	result := make(chan planResult, 1)
	go func() {
		plan, err := repo.merger.PlanMerge(context.Background(), targetID, sourceID, resolutions)
		result <- planResult{plan: plan, err: err}
	}()
	<-loaded
	mutate()
	close(resume)
	planned := <-result
	require.NoError(t, planned.err)
	require.NoError(t, db.Callback().Query().Remove(callbackName))
	return planned.plan
}

func TestExecuteMergeRollsBackWhenFinalTargetCaptureFails(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	target := models.Actress{DMMID: 610, FirstName: "Target", ThumbURL: "target.jpg"}
	source := models.Actress{DMMID: 620, FirstName: "Source", ThumbURL: "source.jpg"}
	mustCreate(t, db, &target, &source)
	plan, err := repo.merger.PlanMerge(t.Context(), target.ID, source.ID, nil)
	require.NoError(t, err)
	finalCaptureErr := fmt.Errorf("synthetic final target capture failure")
	var sourceDeleted atomic.Bool
	deleteCallback := "test:mark_execute_merge_source_deleted"
	queryCallback := "test:fail_execute_merge_final_target_capture"
	require.NoError(t, db.Callback().Delete().After("gorm:delete").Register(deleteCallback, func(tx *gorm.DB) {
		if tx.Statement.Table == "actresses" {
			sourceDeleted.Store(true)
		}
	}))
	require.NoError(t, db.Callback().Query().After("gorm:query").Register(queryCallback, func(tx *gorm.DB) {
		actress, ok := tx.Statement.Dest.(*models.Actress)
		if ok && actress.ID == target.ID && sourceDeleted.Load() {
			tx.AddError(finalCaptureErr)
		}
	}))
	t.Cleanup(func() {
		_ = db.Callback().Delete().Remove(deleteCallback)
		_ = db.Callback().Query().Remove(queryCallback)
	})
	result, err := repo.merger.ExecuteMerge(t.Context(), plan, db)
	require.Nil(t, result)
	require.ErrorIs(t, err, finalCaptureErr)
	require.NoError(t, db.Callback().Delete().Remove(deleteCallback))
	require.NoError(t, db.Callback().Query().Remove(queryCallback))
	var actresses []models.Actress
	require.NoError(t, db.Order("id").Find(&actresses).Error)
	require.Len(t, actresses, 2)
	require.Equal(t, target.DMMID, actresses[0].DMMID)
	require.Equal(t, target.ThumbURL, actresses[0].ThumbURL)
	require.Equal(t, source.DMMID, actresses[1].DMMID)
}

func TestPlanMergePreservesOnlyExplicitDecisionIntent(t *testing.T) {
	tests := []struct {
		name          string
		initialTarget string
		initialSource string
		currentTarget string
		currentSource string
		resolutions   map[string]string
		expected      string
	}{
		{name: "old conflict to current fill omitted nil", initialTarget: "Old Target", initialSource: "Old Source", currentSource: "Current Source", expected: "Current Source"},
		{name: "old conflict to current fill omitted empty", initialTarget: "Old Target", initialSource: "Old Source", currentSource: "Current Source", resolutions: map[string]string{}, expected: "Current Source"},
		{name: "old conflict to current fill explicit target", initialTarget: "Old Target", initialSource: "Old Source", currentSource: "Current Source", resolutions: map[string]string{colFirstName: MergeResolutionTarget}},
		{name: "old conflict to current fill explicit source", initialTarget: "Old Target", initialSource: "Old Source", currentSource: "Current Source", resolutions: map[string]string{colFirstName: MergeResolutionSource}, expected: "Current Source"},
		{name: "old conflict to source cleared omitted", initialTarget: "Old Target", initialSource: "Old Source", currentTarget: "Current Target", expected: "Current Target"},
		{name: "old conflict to source cleared explicit target", initialTarget: "Old Target", initialSource: "Old Source", currentTarget: "Current Target", resolutions: map[string]string{colFirstName: MergeResolutionTarget}, expected: "Current Target"},
		{name: "old conflict to source cleared explicit source", initialTarget: "Old Target", initialSource: "Old Source", currentTarget: "Current Target", resolutions: map[string]string{colFirstName: MergeResolutionSource}},
		{name: "old fill to current conflict omitted", initialSource: "Old Source", currentTarget: "Current Target", currentSource: "Current Source", expected: "Current Target"},
		{name: "old fill to current conflict explicit target", initialSource: "Old Source", currentTarget: "Current Target", currentSource: "Current Source", resolutions: map[string]string{colFirstName: MergeResolutionTarget}, expected: "Current Target"},
		{name: "old fill to current conflict explicit source", initialSource: "Old Source", currentTarget: "Current Target", currentSource: "Current Source", resolutions: map[string]string{colFirstName: MergeResolutionSource}, expected: "Current Source"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db := newCreditTestDB(t)
			repo := NewActressRepository(db)
			target := models.Actress{FirstName: tc.initialTarget, LastName: "Target"}
			source := models.Actress{FirstName: tc.initialSource, LastName: "Source"}
			mustCreate(t, db, &target, &source)
			plan, err := repo.merger.PlanMerge(t.Context(), target.ID, source.ID, tc.resolutions)
			require.NoError(t, err)
			if tc.resolutions == nil || len(tc.resolutions) == 0 {
				require.Empty(t, plan.decisions.fields)
			}
			require.NoError(t, db.Model(&models.Actress{}).Where("id = ?", target.ID).Update(colFirstName, tc.currentTarget).Error)
			require.NoError(t, db.Model(&models.Actress{}).Where("id = ?", source.ID).Update(colFirstName, tc.currentSource).Error)
			result, err := repo.merger.ExecuteMerge(t.Context(), plan, db)
			require.NoError(t, err)
			require.Equal(t, tc.expected, result.MergedActress.FirstName)
		})
	}
}

func TestExecuteMergeRollsBackUniquenessLookupError(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	target := models.Actress{DMMID: 10, FirstName: "Target"}
	source := models.Actress{DMMID: 20, FirstName: "Source"}
	mustCreate(t, db, &target, &source)
	plan, err := repo.merger.PlanMerge(t.Context(), target.ID, source.ID, nil)
	require.NoError(t, err)
	injectDatabaseCallbackError(t, db, "query", "actresses", 3)
	_, err = repo.merger.ExecuteMerge(t.Context(), plan, db)
	require.ErrorContains(t, err, "actress by dmm_id")
	var actresses []models.Actress
	require.NoError(t, db.Order("id").Find(&actresses).Error)
	require.Len(t, actresses, 2)
}

func TestExecuteMergeRejectsExternalDMMConflictWithoutPartialWrites(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	require.NoError(t, db.Exec("DROP INDEX idx_actresses_dmm_id_positive").Error)
	target := models.Actress{DMMID: 10, FirstName: "Target"}
	source := models.Actress{DMMID: 20, FirstName: "Source"}
	conflict := models.Actress{DMMID: 20, FirstName: "Existing"}
	mustCreate(t, db, &target, &source, &conflict)
	plan, err := repo.merger.PlanMerge(t.Context(), target.ID, source.ID, map[string]string{colDMMID: MergeResolutionSource})
	require.NoError(t, err)
	_, err = repo.merger.ExecuteMerge(t.Context(), plan, db)
	require.ErrorIs(t, err, ErrActressMergeUniqueConstraint)
	var actresses []models.Actress
	require.NoError(t, db.Order("id").Find(&actresses).Error)
	require.Len(t, actresses, 3)
	require.Equal(t, 10, actresses[0].DMMID)
	require.Equal(t, 20, actresses[1].DMMID)
}

func TestExecuteMergeRecomputesFromCurrentTarget(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	target := models.Actress{DMMID: 10, FirstName: "Old", LastName: "Target", ThumbURL: "old.jpg", Aliases: "Old Alias", Origin: ActressOriginScrape}
	source := models.Actress{DMMID: 20, FirstName: "Source", LastName: "Name", ThumbURL: "source.jpg", Aliases: "Source Alias", Origin: ActressOriginScrape}
	mustCreate(t, db, &target, &source)
	plan := planMergeWhileMutatingPair(t, db, repo, target.ID, source.ID, nil, func() {
		require.NoError(t, db.Model(&models.Actress{}).Where("id = ?", target.ID).Updates(map[string]any{
			"dmm_id": 30, "first_name": "Promoted", "last_name": "Target", "thumb_url": "",
			"aliases": "Promoted Alias", "verified": true, "origin": ActressOriginUser,
		}).Error)
		require.NoError(t, db.Create(&models.ActressTranslation{ActressID: target.ID, Language: "en", DisplayName: "Translated", SourceName: "Target Promoted"}).Error)
	})
	result, err := repo.merger.ExecuteMerge(context.Background(), plan, db)
	require.NoError(t, err)
	require.Equal(t, 30, result.MergedActress.DMMID)
	require.Equal(t, "Promoted", result.MergedActress.FirstName)
	require.Equal(t, "source.jpg", result.MergedActress.ThumbURL)
	require.True(t, result.MergedActress.Verified)
	require.Equal(t, ActressOriginUser, result.MergedActress.Origin)
	require.Contains(t, result.MergedActress.Aliases, "Promoted Alias")
	require.Contains(t, result.MergedActress.Aliases, "Source Alias")
	require.Equal(t, len(buildActressMergeConflicts(&models.Actress{DMMID: 30, FirstName: "Promoted", LastName: "Target"}, &source)), result.ConflictsResolved)
	var translations []models.ActressTranslation
	require.NoError(t, db.Where("actress_id = ?", target.ID).Find(&translations).Error)
	require.Len(t, translations, 1)
	require.Equal(t, "Target Promoted", translations[0].SourceName)
}

func TestExecuteMergeRejectsCanceledContextBeforeTransaction(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	target := models.Actress{FirstName: "Target", LastName: "Name"}
	source := models.Actress{FirstName: "Source", LastName: "Name"}
	mustCreate(t, db, &target, &source)
	plan, err := repo.merger.PlanMerge(t.Context(), target.ID, source.ID, nil)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	result, err := repo.merger.ExecuteMerge(ctx, plan, db)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, result)
	var actresses []models.Actress
	require.NoError(t, db.Order("id").Find(&actresses).Error)
	require.Len(t, actresses, 2)
	require.Equal(t, target.ID, actresses[0].ID)
	require.Equal(t, source.ID, actresses[1].ID)
}

func TestExecuteMergeRecomputesExplicitSourceDecisions(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	target := models.Actress{DMMID: 10, FirstName: "Target", LastName: "Name", ThumbURL: "target.jpg", Verified: false, Origin: ActressOriginScrape}
	source := models.Actress{DMMID: 20, FirstName: "Old", LastName: "Source", ThumbURL: "old-source.jpg", Aliases: "Old Source Alias", Verified: false, Origin: ActressOriginScrape}
	mustCreate(t, db, &target, &source)
	resolutions := map[string]string{"dmm_id": "source", "first_name": "source", "last_name": "source", "thumb_url": "source"}
	plan := planMergeWhileMutatingPair(t, db, repo, target.ID, source.ID, resolutions, func() {
		require.NoError(t, db.Model(&models.Actress{}).Where("id = ?", source.ID).Updates(map[string]any{
			"dmm_id": 40, "first_name": "Current", "last_name": "Source", "thumb_url": "current-source.jpg",
			"aliases": "Current Source Alias", "verified": true, "origin": ActressOriginUser,
		}).Error)
	})
	result, err := repo.merger.ExecuteMerge(context.Background(), plan, db)
	require.NoError(t, err)
	require.Equal(t, 40, result.MergedActress.DMMID)
	require.Equal(t, "Current", result.MergedActress.FirstName)
	require.Equal(t, "Source", result.MergedActress.LastName)
	require.Equal(t, "current-source.jpg", result.MergedActress.ThumbURL)
	require.True(t, result.MergedActress.Verified)
	require.Equal(t, ActressOriginUser, result.MergedActress.Origin)
	require.Contains(t, result.MergedActress.Aliases, "Current Source Alias")
	require.NotContains(t, result.MergedActress.Aliases, "Old Source Alias")
}
