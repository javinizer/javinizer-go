package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func corroborationMovie(contentID, source string, dmmID int) *models.Movie {
	m := creditMovie(contentID, []models.MovieCredit{{CreditedName: "Corroborated Alias", Source: source, Scraped: models.Actress{DMMID: dmmID, LastName: "Reported", FirstName: "Name"}}})
	m.CreditPolicy = string(CollisionPolicyAutoAlias)
	return m
}

func TestCreditRepositoriesAndPipeline(t *testing.T) {
	ctx := context.Background()
	t.Run("pipeline match, suppression, pin, auto_keep", func(t *testing.T) {
		db := openTestDB(t)
		repo := db.Repositories()
		mustCreate(t, db, &models.Actress{DMMID: 777, LastName: "Hatano", FirstName: "Yui", JapaneseName: "波多野結衣", Verified: true, Origin: "user"})
		_, err := repo.MovieRepo.UpsertWithTranslations(ctx, creditMovie("abc002", []models.MovieCredit{{CreditedName: "Hatano Yui", Scraped: models.Actress{DMMID: 777, LastName: "Hatano", FirstName: "Yui"}}}), nil, nil)
		require.NoError(t, err)
		open, _ := repo.CreditCollisionRepo.ListOpenByMovie(ctx, "abc002")
		assert.Empty(t, open)
		sv, err := repo.MovieRepo.UpsertWithTranslations(ctx, creditMovie("abc006", []models.MovieCredit{{CreditedName: "Removed", Scraped: models.Actress{LastName: "Re", FirstName: "Moved"}}}), nil, nil)
		require.NoError(t, err)
		require.NoError(t, NewMovieCreditRepository(db).UpdateSuppressed(ctx, sv.Credits[0].ID, true))
		_, err = repo.MovieRepo.UpsertWithTranslations(ctx, creditMovie("abc006", []models.MovieCredit{{CreditedName: "Removed", Scraped: models.Actress{LastName: "Re", FirstName: "Moved"}}}), nil, nil)
		require.NoError(t, err)
		crs, _ := NewMovieCreditRepository(db).ListByMovie(ctx, "abc006")
		require.True(t, crs[0].Suppressed)
		mustCreate(t, db, &models.Actress{DMMID: 999, LastName: "Real", FirstName: "Person", Verified: true, Origin: "user"})
		_, err = repo.MovieRepo.UpsertWithTranslations(ctx, creditMovie("abc007", []models.MovieCredit{{CreditedName: "Conflicting", Scraped: models.Actress{DMMID: 999, LastName: "Conflicting", FirstName: "Name"}}}), nil, nil)
		require.NoError(t, err)
		_, err = repo.MovieRepo.UpsertWithTranslations(ctx, creditMovie("abc007", []models.MovieCredit{{CreditedName: "Someone Else", Scraped: models.Actress{LastName: "Someone", FirstName: "Else"}}}), nil, nil)
		require.NoError(t, err)
		crs, _ = NewMovieCreditRepository(db).ListByMovie(ctx, "abc007")
		assert.Len(t, crs, 2)
		mustCreate(t, db, &models.Actress{DMMID: 555, LastName: "Real", FirstName: "Name", Verified: true, Origin: "user"})
		mk := creditMovie("abc009", []models.MovieCredit{{CreditedName: "Other Name", Scraped: models.Actress{DMMID: 555, LastName: "Other", FirstName: "Name"}}})
		mk.CreditPolicy = "auto_keep"
		_, err = repo.MovieRepo.UpsertWithTranslations(ctx, mk, nil, nil)
		require.NoError(t, err)
		open, _ = repo.CreditCollisionRepo.ListOpenByMovie(ctx, "abc009")
		assert.Empty(t, open)
		crs, _ = NewMovieCreditRepository(db).ListByMovie(ctx, "abc009")
		assert.True(t, crs[0].DisplayForceCanonical)
	})
	t.Run("credit and collision repository lifecycle", func(t *testing.T) {
		db, svc, cr, col := collisionFixture(t)
		credits, cols := svc.Credits, svc.Collisions
		_, err := credits.FindByCreditID(ctx, 999)
		require.ErrorIs(t, err, ErrNotFound)
		require.NoError(t, credits.UpdateOrderPinned(ctx, cr.ID, 4, true))
		require.NoError(t, credits.SetDisplayForceCanonical(ctx, cr.ID, true))
		require.NoError(t, credits.UpdateOverride(ctx, cr.ID, "covered", true))
		open, _ := cols.ListOpenByActress(ctx, cr.ActressID)
		require.Len(t, open, 1)
		cnts, _ := cols.CountOpenByMovieBatch(ctx, []string{cr.MovieContentID, "missing"})
		require.EqualValues(t, 1, cnts[cr.MovieContentID])
		has, _ := cols.HasOpenForMovie(ctx, cr.MovieContentID)
		require.True(t, has)
		require.NoError(t, cols.Resolve(ctx, col.ID, models.CollisionResolutionKeepIdentity))
		has, _ = cols.HasOpenForMovie(ctx, cr.MovieContentID)
		require.False(t, has)
		require.NoError(t, cols.Reopen(ctx, col.ID))
		col.CanonicalValue = "New Truth"
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return cols.RecordTx(tx, &col, "javdb") }))
		require.Equal(t, 2, col.Occurrences)
		require.Equal(t, "dmm,javdb", col.SourcesSeen)
		require.NoError(t, cols.CloseByCredit(ctx, cr.ID, models.CollisionResolutionByRemoval))
		col.Status, col.Resolution = models.CollisionStatusResolved, models.CollisionResolutionByRemoval
		require.NoError(t, db.Save(&col).Error)
		inc := models.CreditCollision{CreditID: cr.ID, MovieContentID: cr.MovieContentID, Field: col.Field, ReportedValue: col.ReportedValue, CanonicalValue: col.CanonicalValue}
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return cols.RecordTx(tx, &inc, "javdb") }))
		require.Equal(t, models.CollisionStatusOpen, inc.Status)
		inc.Status, inc.Resolution = models.CollisionStatusResolved, models.CollisionResolutionKeepIdentity
		require.NoError(t, db.Save(&inc).Error)
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return cols.RecordTx(tx, &inc, "dmm") }))
		require.Equal(t, models.CollisionStatusResolved, inc.Status)
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
			return runCandidateQuarantineMutationTx(tx, func(s *gorm.DB) error { return credits.deleteDeferredTx(s, cr.MovieContentID, cr.ActressID) })
		}))
		require.Zero(t, mustCount(t, db, &models.MovieCredit{}, "actress_id = ?", cr.ActressID))

		db2, svc2, cr2, col2 := collisionFixture(t)
		require.NoError(t, svc2.Credits.UpdateOrderPinned(ctx, cr2.ID, 9, true))
		ref := models.MovieCredit{MovieContentID: cr2.MovieContentID, ActressID: cr2.ActressID, CreditedName: "Fresh", OrderIndex: 1, Origin: "scrape"}
		require.NoError(t, svc2.Credits.UpsertTx(db2.DB, &ref))
		sv, _ := svc2.Credits.FindByCreditID(ctx, cr2.ID)
		require.Equal(t, 9, sv.OrderIndex)
		require.Equal(t, "user", sv.Origin)
		require.NoError(t, svc2.Credits.UpdateSuppressed(ctx, cr2.ID, true))
		require.NoError(t, svc2.Credits.UpsertTx(db2.DB, &ref))
		require.True(t, ref.Suppressed)
		tgt := models.Actress{FirstName: "T", Verified: true}
		mustCreate(t, db2, &tgt)
		dest := models.MovieCredit{MovieContentID: cr2.MovieContentID, ActressID: tgt.ID}
		require.NoError(t, svc2.Credits.UpsertTx(db2.DB, &dest))
		require.NoError(t, svc2.Collisions.TransferTx(db2.DB, cr2.ID, dest.ID, cr2.MovieContentID))
		require.NoError(t, db2.First(&col2, col2.ID).Error)
		require.Equal(t, dest.ID, col2.CreditID)
	})
	t.Run("identity catalog imports and cancellations", func(t *testing.T) {
		db, svc, cr, col := collisionFixture(t)
		r := svc.Actresses
		require.NoError(t, r.UpdateCanonicalFields(ctx, cr.ActressID, "Edited", "Person", "名前", "thumb"))
		require.NoError(t, r.SetUserOwned(ctx, cr.ActressID))
		require.Error(t, r.ImportUpsert(ctx, nil))
		cand := models.Actress{DMMID: 789, FirstName: "Cand", Origin: ActressOriginScrape}
		require.NoError(t, r.Create(ctx, &cand))
		ci := models.Actress{DMMID: 789, FirstName: "Imp"}
		require.NoError(t, r.ImportUpsert(ctx, &ci))
		require.True(t, ci.Verified)
		inc := models.Actress{DMMID: 123, FirstName: "Import", LastName: "Person", JapaneseName: "輸入", ThumbURL: "t"}
		require.NoError(t, r.ImportUpsert(ctx, &inc))
		rep := models.Actress{DMMID: 123, FirstName: "Wrong"}
		require.NoError(t, r.ImportUpsert(ctx, &rep))
		require.Equal(t, "Import", rep.FirstName)
		mustCreate(t, db, &models.Actress{DMMID: 456, Verified: true, Origin: ActressOriginUser})
		fill := models.Actress{DMMID: 456, FirstName: "Filled"}
		require.NoError(t, r.ImportUpsert(ctx, &fill))
		require.Equal(t, "Filled", fill.FirstName)
		for _, can := range []string{"", "absent", "Import Person"} {
			mustCreate(t, db, &models.ActressAlias{AliasName: "al-" + can, CanonicalName: can})
			f, err := r.FindVerifiedByAlias(ctx, "al-"+can)
			if can == "Import Person" {
				require.NoError(t, err)
				require.Equal(t, inc.ID, f.ID)
			} else {
				require.ErrorIs(t, err, ErrNotFound)
			}
		}
		ms, _ := r.FindVerifiedByExactName(ctx, "", "", "")
		require.Empty(t, ms)
		ms, _ = r.FindVerifiedByExactName(ctx, "名前", "", "")
		require.Len(t, ms, 1)
		cCtx := canceledCtx(t)
		txC := db.WithContext(cCtx)
		for _, err := range []error{
			func() error { _, e := svc.Credits.ListByMovie(cCtx, "x"); return e }(),
			func() error { _, e := svc.Credits.FindByCreditID(cCtx, cr.ID); return e }(),
			svc.Credits.UpdateOverride(cCtx, cr.ID, "x", true), svc.Credits.UpdateSuppressed(cCtx, cr.ID, true),
			svc.Credits.UpdateOrderPinned(cCtx, cr.ID, 1, true), svc.Credits.SetDisplayForceCanonical(cCtx, cr.ID, true),
			func() error { _, e := svc.Collisions.ListOpenByMovie(cCtx, "x"); return e }(),
			func() error { _, e := svc.Collisions.ListOpenByActress(cCtx, cr.ActressID); return e }(),
			func() error { _, e := svc.Collisions.CountOpenByMovieBatch(cCtx, []string{"x"}); return e }(),
			func() error { _, e := svc.Collisions.HasOpenForMovie(cCtx, "x"); return e }(),
			svc.Collisions.Resolve(cCtx, col.ID, "keep_identity"), svc.Collisions.Reopen(cCtx, col.ID),
			func() error { _, e := svc.Credits.ListByMovieTx(txC, "x"); return e }(),
			func() error { _, e := svc.Collisions.ListOpenByMovieTx(txC, "x"); return e }(),
			svc.Credits.UpsertTx(txC, &cr), svc.Collisions.RecordTx(txC, &col, "x"),
			func() error { _, e := r.FindVerifiedByDMMID(cCtx, 1); return e }(),
			func() error { _, e := r.FindVerifiedByAlias(cCtx, "x"); return e }(),
			func() error { _, e := r.FindVerifiedByExactName(cCtx, "x", "", ""); return e }(),
			func() error { _, e := r.ListCandidates(cCtx, 1, 0); return e }(),
			func() error { _, e := r.CountCandidates(cCtx); return e }(),
			r.PromoteCandidate(cCtx, cr.ActressID, "a", "b", "c", "d"),
			r.SetUserOwned(cCtx, cr.ActressID), r.UpdateCanonicalFields(cCtx, cr.ActressID, "a", "b", "c", "d"),
			r.ImportUpsert(cCtx, &models.Actress{DMMID: 1}),
		} {
			require.Error(t, err)
		}
		dbAmb := openTestDB(t)
		rAmb := NewActressRepository(dbAmb)
		mustCreate(t, dbAmb, &models.Actress{DMMID: 987651, FirstName: "S", LastName: "C", Origin: ActressOriginScrape}, &models.Actress{DMMID: 987652, FirstName: "S", LastName: "C", Origin: ActressOriginScrape})
		require.ErrorContains(t, rAmb.ImportUpsert(ctx, &models.Actress{FirstName: "S", LastName: "C"}), "ambiguous import match")
		injectDBError(t, dbAmb, "query", "actresses", 1)
		require.Error(t, rAmb.ImportUpsert(ctx, &models.Actress{ID: 999999, FirstName: "N"}))
		dbCol := openTestDB(t)
		mustCreate(t, dbCol, &models.Actress{DMMID: 987652, FirstName: "C", LastName: "C", Origin: ActressOriginScrape})
		dropTable(t, dbCol, "credit_collisions")
		require.Error(t, NewActressRepository(dbCol).ImportUpsert(ctx, &models.Actress{FirstName: "C", LastName: "C"}))
	})
}

func TestCollisionService_ResolutionsMatrixAndSuppression(t *testing.T) {
	ctx := context.Background()
	t.Run("allowed resolution matrix", func(t *testing.T) {
		all := []string{models.CollisionResolutionKeepIdentity, models.CollisionResolutionAdoptCanonical, models.CollisionResolutionAdoptAlias, models.CollisionResolutionReassign}
		for _, tc := range []struct {
			field, status string
			verified      bool
			want          []string
		}{
			{models.CreditFieldCreditedName, models.CollisionStatusOpen, true, all},
			{models.CreditFieldCreditedName, models.CollisionStatusOpen, false, all},
			{models.CreditFieldReportedThumb, models.CollisionStatusOpen, true, []string{models.CollisionResolutionKeepIdentity, models.CollisionResolutionAdoptCanonical, models.CollisionResolutionReassign}},
			{models.CreditFieldReportedThumb, models.CollisionStatusOpen, false, []string{models.CollisionResolutionKeepIdentity, models.CollisionResolutionAdoptCanonical, models.CollisionResolutionReassign}},
			{models.CreditFieldIdentityLink, models.CollisionStatusOpen, true, []string{models.CollisionResolutionKeepIdentity, models.CollisionResolutionAdoptCanonical, models.CollisionResolutionReassign}},
			{models.CreditFieldIdentityLink, models.CollisionStatusOpen, false, []string{models.CollisionResolutionAdoptCanonical, models.CollisionResolutionReassign}},
			{models.CreditFieldCreditedName, models.CollisionStatusResolved, true, []string{}},
		} {
			col := &models.CreditCollision{Field: tc.field, Status: tc.status}
			cr := &models.MovieCredit{Actress: &models.Actress{Verified: tc.verified}}
			allowed := AllowedCollisionResolutions(col, cr)
			require.Equal(t, tc.want, allowed)
			set := map[string]bool{}
			for _, r := range allowed {
				set[r] = true
			}
			for _, r := range all {
				var tid uint
				if r == models.CollisionResolutionReassign {
					tid = 999
				}
				err := validateCollisionResolution(col, cr, r, tid)
				if set[r] {
					require.NoError(t, err)
				} else {
					require.Error(t, err)
				}
			}
		}
		_, svc, _, col := collisionFixture(t)
		got, err := svc.AllowedResolutions(ctx, nil)
		require.NoError(t, err)
		require.Empty(t, got)
		got, err = svc.AllowedResolutions(ctx, []models.CreditCollision{col})
		require.NoError(t, err)
		require.NotEmpty(t, got[col.ID])
		_, err = svc.AllowedResolutions(ctx, []models.CreditCollision{{ID: 1, CreditID: 999, Status: models.CollisionStatusOpen}})
		require.ErrorIs(t, err, ErrNotFound)
		dbC := openTestDB(t)
		require.NoError(t, dbC.Close())
		_, err = NewCollisionService(dbC).ActionContexts(ctx, []models.CreditCollision{{ID: 1, CreditID: 1, Status: models.CollisionStatusOpen}})
		require.Error(t, err)
		_, err = NewCollisionService(dbC).AllowedResolutions(ctx, []models.CreditCollision{{ID: 1, CreditID: 1, Status: models.CollisionStatusOpen}})
		require.Error(t, err)
		require.Equal(t, collisionFieldEffect{}, collisionEffect(models.CreditFieldCreditedName, models.CollisionResolutionAdoptCanonical))
		require.Equal(t, collisionFieldEffect{}, collisionEffect(models.CreditFieldReportedThumb, models.CollisionResolutionAutoKeep))
	})
	t.Run("all resolutions, reassign merge, and auto-alias", func(t *testing.T) {
		for _, tc := range []struct{ res, field, rep, jp string }{
			{"keep_identity", "credited_name", "Reported Person", ""}, {"keep_identity", "identity_link", "Reported Person", ""},
			{"adopt_canonical", "credited_name", "Reported Person", ""}, {"adopt_canonical", "credited_name", "Solo", ""},
			{"adopt_canonical", "credited_name", "日本名", ""}, {"adopt_canonical", "reported_thumb_url", "https://example.com/t.jpg", ""},
			{"adopt_canonical", "identity_link", "Reported Person", ""}, {"adopt_canonical", "identity_link", "Reported Person", "日本名"},
			{"adopt_alias", "credited_name", "Reported Person", ""},
		} {
			db, svc, cr, col := collisionFixture(t)
			col.Field, col.ReportedValue = tc.field, tc.rep
			require.NoError(t, db.Save(&col).Error)
			if tc.jp != "" {
				require.NoError(t, db.Model(&cr).Update("credited_japanese_name", tc.jp).Error)
			}
			mustCreate(t, db, &models.Movie{ContentID: "sib", ID: "sib"}, &models.MovieCredit{MovieContentID: "sib", ActressID: cr.ActressID})
			rem, err := svc.Resolve(ctx, col.ID, tc.res, 0)
			require.NoError(t, err)
			require.Zero(t, rem)
			_, err = svc.Resolve(ctx, col.ID, tc.res, 0)
			require.ErrorIs(t, err, ErrCollisionNotOpen)
		}
		db, svc, src, col := collisionFixture(t)
		tgt := models.Actress{FirstName: "Person", LastName: "Reported", Verified: true, Origin: ActressOriginUser}
		mustCreate(t, db, &tgt)
		require.NoError(t, db.Model(&models.Movie{ContentID: src.MovieContentID}).Association("Actresses").Replace([]models.Actress{{ID: src.ActressID}}))
		_, err := svc.Resolve(ctx, col.ID, models.CollisionResolutionReassign, tgt.ID)
		require.NoError(t, err)
		_, err = db.Repositories().MovieRepo.UpsertWithTranslations(ctx, creditMovie(src.MovieContentID, []models.MovieCredit{{CreditedName: col.ReportedValue, Scraped: models.Actress{FirstName: "Truth", LastName: "Original"}}}), nil, nil)
		require.NoError(t, err)
		crs, _ := svc.Credits.ListByMovie(ctx, src.MovieContentID)
		require.Equal(t, tgt.ID, crs[0].ActressID)

		dbM, svcM, sM, cM := collisionFixture(t)
		tM := models.Actress{FirstName: "T", Verified: true}
		mustCreate(t, dbM, &tM)
		sM.UserOverride, sM.Suppressed, sM.DisplayForceCanonical, sM.OrderPinned = true, true, true, true
		sM.OverrideName, sM.Origin, sM.OrderIndex = "User Name", "user", 7
		require.NoError(t, dbM.Save(&sM).Error)
		dest := models.MovieCredit{MovieContentID: sM.MovieContentID, ActressID: tM.ID, Origin: "scrape"}
		mustCreate(t, dbM, &dest, &models.CreditCollision{CreditID: sM.ID, MovieContentID: sM.MovieContentID, Field: models.CreditFieldReportedThumb, ReportedValue: "o", Status: models.CollisionStatusOpen})
		mustCreate(t, dbM, &models.CreditCollision{CreditID: dest.ID, MovieContentID: sM.MovieContentID, Field: cM.Field, ReportedValue: cM.ReportedValue, Status: models.CollisionStatusOpen, Occurrences: 2, SourcesSeen: "javdb,dmm", UserPinned: true})
		rem, err := svcM.Resolve(ctx, cM.ID, models.CollisionResolutionReassign, tM.ID)
		require.NoError(t, err)
		require.Equal(t, 2, rem)

		dbA, _ := openFileDB(t, "corrob.sqlite")
		aA := models.Actress{DMMID: 42603, LastName: "Canon", FirstName: "Owner", Verified: true, Origin: ActressOriginUser}
		mustCreate(t, dbA, &aA)
		start := make(chan struct{})
		errs := make(chan error, 2)
		var wg sync.WaitGroup
		for _, srcName := range []string{"sourceA", "sourceB"} {
			wg.Add(1)
			go func(sn string) {
				defer wg.Done()
				<-start
				_, e := NewMovieRepository(dbA).Upsert(ctx, corroborationMovie("conc", sn, aA.DMMID))
				errs <- e
			}(srcName)
		}
		close(start)
		wg.Wait()
		close(errs)
		for e := range errs {
			require.NoError(t, e)
		}
		require.EqualValues(t, 1, mustCount(t, dbA, &models.ActressAlias{}))

		dbR := openTestDB(t)
		aR := models.Actress{DMMID: 42605, LastName: "Canon", FirstName: "Owner", Verified: true, Origin: ActressOriginUser}
		mustCreate(t, dbR, &aR, &models.ActressAlias{AliasName: "Corroborated Alias", CanonicalName: "Different"})
		_, err = NewMovieRepository(dbR).Upsert(ctx, corroborationMovie("own", "sourceA", aR.DMMID))
		require.NoError(t, err)
		_, err = NewMovieRepository(dbR).Upsert(ctx, corroborationMovie("own", "sourceB", aR.DMMID))
		require.ErrorIs(t, err, ErrActressAliasOwnershipConflict)
	})
	t.Run("suppression restore and alias conflicts", func(t *testing.T) {
		for _, tc := range []struct {
			name, trig string
			restore    bool
		}{
			{"suppress-col", "BEFORE UPDATE OF status ON credit_collisions", false},
			{"suppress-proj", "BEFORE DELETE ON movie_actresses", false},
			{"restore-col", "BEFORE UPDATE OF status ON credit_collisions", true},
			{"restore-proj", "BEFORE INSERT ON movie_actresses", true},
		} {
			db, svc, cr, col := collisionFixture(t)
			require.NoError(t, db.Model(&col).Update("user_pinned", true).Error)
			mustExec(t, db, "INSERT INTO movie_actresses (movie_content_id, actress_id) VALUES (?, ?)", cr.MovieContentID, cr.ActressID)
			if tc.restore {
				require.NoError(t, svc.SetCreditSuppressed(ctx, cr.ID, true))
			}
			mustExec(t, db, "CREATE TRIGGER fs "+tc.trig+" BEGIN SELECT RAISE(ABORT, 'suppression fault'); END")
			require.ErrorContains(t, svc.SetCreditSuppressed(ctx, cr.ID, !tc.restore), "suppression fault")
		}
		for _, mode := range []string{"japanese", "alias", "alias-fault"} {
			db, svc, cr, col := collisionFixture(t)
			require.NoError(t, db.Model(&cr).Updates(map[string]any{"credited_name": "", "credited_japanese_name": "日本名"}).Error)
			require.NoError(t, db.Model(&col).Updates(map[string]any{"reported_value": "日本名", "canonical_value": "Truth Original"}).Error)
			if mode == "japanese" {
				require.NoError(t, db.Model(&models.Actress{}).Where("id = ?", cr.ActressID).Update("japanese_name", "日本名").Error)
			} else {
				require.NoError(t, db.Model(&models.Actress{}).Where("id = ?", cr.ActressID).Update("japanese_name", "別名").Error)
				mustCreate(t, db, &models.ActressAlias{AliasName: "日本名", CanonicalName: "Original Truth"})
			}
			require.NoError(t, svc.SetCreditSuppressed(ctx, cr.ID, true))
			var rem func()
			if mode == "alias-fault" {
				rem = registerTableCallback(t, db, "query", "actress_aliases", func(tx *gorm.DB) { _ = tx.AddError(errors.New("alias lookup fault")) })
			}
			err := svc.SetCreditSuppressed(ctx, cr.ID, false)
			if mode == "alias-fault" {
				rem()
				require.ErrorContains(t, err, "alias lookup fault")
			} else {
				require.NoError(t, err)
			}
		}
		dbN, svcN, crN, colN := collisionFixture(t)
		require.NoError(t, dbN.Model(&models.Actress{}).Where("id = ?", crN.ActressID).Update("thumb_url", "https://e.com/o.jpg").Error)
		require.NoError(t, svcN.SetCreditSuppressed(ctx, crN.ID, true))
		failTrigger(t, dbN, "fri", "BEFORE INSERT", "credit_collisions", "new collision insert fault")
		require.ErrorContains(t, svcN.SetCreditSuppressed(ctx, crN.ID, false), "new collision insert fault")
		require.ErrorContains(t, dbN.Transaction(func(tx *gorm.DB) error { return restoreSuppressedCreditCollisionsTx(tx, nil) }), "credit identity is missing")
		require.ErrorContains(t, dbN.Transaction(func(tx *gorm.DB) error {
			return restoreSuppressedCreditCollisionsTx(tx, &models.MovieCredit{ID: crN.ID})
		}), "credit identity is missing")
		require.NoError(t, dbN.First(&colN, colN.ID).Error)

		dbP, svcP, crP, colP := collisionFixture(t)
		require.NoError(t, dbP.Model(&models.Actress{}).Where("id = ?", crP.ActressID).Update("verified", false).Error)
		require.NoError(t, dbP.Model(&crP).Updates(map[string]any{"credited_name": "", "credited_japanese_name": "日本語名"}).Error)
		require.NoError(t, dbP.Model(&colP).Updates(map[string]any{"field": models.CreditFieldIdentityLink, "reported_value": "日本語名", "user_pinned": true}).Error)
		require.NoError(t, svcP.SetCreditSuppressed(ctx, crP.ID, true))
		require.NoError(t, svcP.SetCreditSuppressed(ctx, crP.ID, false))

		dbQ := openTestDB(t)
		mustCreate(t, dbQ, &models.Actress{FirstName: "C", LastName: "One", JapaneseName: "同名女優", Verified: true, Origin: ActressOriginUser}, &models.Actress{FirstName: "C", LastName: "Two", JapaneseName: "同名女優", Verified: true, Origin: ActressOriginUser})
		cand := models.Actress{DMMID: 992011, JapaneseName: "同名女優", Origin: ActressOriginScrape}
		mustCreate(t, dbQ, &cand, &models.Movie{ContentID: "csr", ID: "csr"})
		crQ := models.MovieCredit{MovieContentID: "csr", ActressID: cand.ID, Origin: string(models.CreditOriginScrape)}
		mustCreate(t, dbQ, &crQ)
		require.NoError(t, NewCollisionService(dbQ).SetCreditSuppressed(ctx, crQ.ID, true))
		require.NoError(t, NewCollisionService(dbQ).SetCreditSuppressed(ctx, crQ.ID, false))
		require.Zero(t, mustTableCount(t, dbQ, "movie_actresses", "movie_content_id = 'csr'"))

		dbIg, svcIg, crIg, _ := collisionFixture(t)
		ignoreTrigger(t, dbIg, "ign_sup", "BEFORE UPDATE OF suppressed", "movie_credits")
		require.ErrorIs(t, svcIg.SetCreditSuppressed(ctx, crIg.ID, true), ErrNotFound)

		dbAl, svcAl, _, colAl := collisionFixture(t)
		colAl.CanonicalValue = ""
		require.NoError(t, dbAl.Save(&colAl).Error)
		mustCreate(t, dbAl, &models.ActressAlias{AliasName: colAl.ReportedValue, CanonicalName: "Old"})
		_, err := svcAl.Resolve(ctx, colAl.ID, models.CollisionResolutionAdoptAlias, 0)
		require.ErrorIs(t, err, ErrActressAliasOwnershipConflict)
	})
}

type cancelOnFenceGuardContext struct {
	context.Context
	mu           sync.Mutex
	guardCalls   int
	hitCount     int
	triggerOn    int
	callerSuffix string
}

func (c *cancelOnFenceGuardContext) Err() error {
	pc, _, _, ok := runtime.Caller(1)
	if !ok || !strings.HasSuffix(runtime.FuncForPC(pc).Name(), c.callerSuffix) {
		return c.Context.Err()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hitCount++; c.triggerOn > 0 && c.hitCount != c.triggerOn {
		return c.Context.Err()
	}
	c.guardCalls++
	return context.Canceled
}

func TestPublicationFencesAndCollisionErrorMatrix(t *testing.T) {
	ctx := context.Background()
	t.Run("artifact and apply publication fences", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewMovieRepository(db)
		called := false
		cb := func(*models.Movie) error { called = true; return nil }
		for _, artifact := range []bool{false, true} {
			for _, tc := range []struct {
				id string
				fn func(*models.Movie) error
			}{{" ", cb}, {"guard", nil}} {
				var err error
				if artifact {
					err = repo.WithApplyArtifactPublicationFence(ctx, tc.id, 1, tc.fn)
				} else {
					err = repo.WithApplyPublicationFence(ctx, tc.id, 1, tc.fn)
				}
				require.Error(t, err)
			}
		}
		require.ErrorIs(t, repo.WithApplyArtifactPublicationFence(ctx, "missing", 1, cb), ErrNotFound)
		require.ErrorIs(t, repo.WithApplyArtifactPublicationFence(canceledCtx(t), "missing", 1, cb), context.Canceled)
		seedArtifactMovie(t, db, "stale", 8, true)
		require.ErrorIs(t, repo.WithApplyArtifactPublicationFence(ctx, "stale", 7, cb), ErrApplyPublicationStale)
		require.ErrorIs(t, repo.WithApplyPublicationFence(ctx, "stale", 7, cb), ErrApplyPublicationStale)
		seedArtifactMovie(t, db, "clean", 10, false)
		require.EqualError(t, repo.WithApplyArtifactPublicationFence(ctx, "clean", 10, func(*models.Movie) error { return errors.New("p") }), "p")
		_ = loadArtifactMovie(t, db, "clean")
		seedArtifactMovie(t, db, "mut", 21, false)
		require.ErrorIs(t, repo.WithApplyArtifactPublicationFence(ctx, "mut", 21, func(m *models.Movie) error { m.RenderGeneration++; return nil }), ErrApplyPublicationStale)
		require.NoError(t, repo.WithApplyPublicationFence(ctx, "stale", 8, func(m *models.Movie) error { assert.True(t, m.RenderDirty); return nil }))
		require.True(t, loadArtifactMovie(t, db, "stale").RenderDirty)
		require.False(t, called)

		for _, tc := range []struct {
			trig            string
			artifact, dirty bool
			want            error
		}{
			{"BEFORE UPDATE OF render_generation ON movies", false, true, ErrNotFound},
			{"BEFORE UPDATE OF render_generation ON movies", true, true, ErrNotFound},
			{"BEFORE UPDATE OF render_dirty ON movies", true, false, ErrApplyPublicationStale},
			{"BEFORE UPDATE OF render_dirty ON movies", true, true, ErrApplyPublicationStale},
		} {
			dbI := openTestDB(t)
			seedArtifactMovie(t, dbI, "ig", 4, tc.dirty)
			ignoreTrigger(t, dbI, "pi", tc.trig[:strings.Index(tc.trig, " ON ")], "movies")
			var err error
			if tc.artifact {
				err = NewMovieRepository(dbI).WithApplyArtifactPublicationFence(ctx, "ig", 4, cb)
			} else {
				err = NewMovieRepository(dbI).WithApplyPublicationFence(ctx, "ig", 4, cb)
			}
			require.ErrorIs(t, err, tc.want)
			dbF := openTestDB(t)
			seedArtifactMovie(t, dbF, "ft", 4, tc.dirty)
			failTrigger(t, dbF, "pf", tc.trig[:strings.Index(tc.trig, " ON ")], "movies", "writer fault")
			if tc.artifact {
				err = NewMovieRepository(dbF).WithApplyArtifactPublicationFence(ctx, "ft", 4, cb)
			} else {
				err = NewMovieRepository(dbF).WithApplyPublicationFence(ctx, "ft", 4, cb)
			}
			require.ErrorContains(t, err, "writer fault")
		}
		for _, mode := range []string{"movie removed", "generation changed", "collision opened", "collision lookup failed", "context canceled", "final context canceled"} {
			dbA := openTestDB(t)
			seedArtifactMovie(t, dbA, "fa", 7, false)
			a := models.Actress{FirstName: "F", Verified: true}
			mustCreate(t, dbA, &a)
			cr := models.MovieCredit{MovieContentID: "fa", ActressID: a.ID}
			mustCreate(t, dbA, &cr)
			c, cancel := context.WithCancel(ctx)
			defer cancel()
			pub := 0
			if mode == "final context canceled" {
				registerTableCallbackAt(t, dbA, "query", "credit_collisions", true, func(*gorm.DB) {
					if pub > 0 {
						cancel()
					}
				})
			}
			err := NewMovieRepository(dbA).WithApplyArtifactPublicationFence(c, "fa", 7, func(*models.Movie) error {
				pub++
				switch mode {
				case "movie removed":
					return dbA.Exec("DELETE FROM movies WHERE content_id = 'fa'").Error
				case "generation changed":
					return dbA.Exec("UPDATE movies SET render_generation = 8 WHERE content_id = 'fa'").Error
				case "collision opened":
					return dbA.Create(&models.CreditCollision{CreditID: cr.ID, MovieContentID: "fa", Status: models.CollisionStatusOpen, Field: models.CreditFieldCreditedName}).Error
				case "collision lookup failed":
					return dbA.Exec("DROP TABLE credit_collisions").Error
				case "context canceled":
					cancel()
				}
				return nil
			})
			require.Error(t, err, mode)
		}
		for _, trig := range []int{1, 2} {
			dbG := openTestDB(t)
			seedArtifactMovie(t, dbG, "cg", 12, true)
			c := &cancelOnFenceGuardContext{Context: ctx, callerSuffix: "(*MovieRepository).verifyArtifactPublicationFenceTx", triggerOn: trig}
			require.ErrorIs(t, NewMovieRepository(dbG).WithApplyArtifactPublicationFence(c, "cg", 12, func(*models.Movie) error { return nil }), context.Canceled)
		}
		for _, tbl := range []string{"movie_credits", "movie_translations"} {
			for _, art := range []bool{false, true} {
				dbL := openTestDB(t)
				seedArtifactMovie(t, dbL, "lf", 2, false)
				mustCreate(t, dbL, &models.MovieTranslation{MovieID: "lf", Language: "en"})
				dropTable(t, dbL, tbl)
				var err error
				if art {
					err = NewMovieRepository(dbL).WithApplyArtifactPublicationFence(ctx, "lf", 2, cb)
				} else {
					err = NewMovieRepository(dbL).WithApplyPublicationFence(ctx, "lf", 2, cb)
				}
				require.ErrorContains(t, err, tbl)
			}
		}
		for _, sup := range []bool{false, true} {
			dbQ := openTestDB(t)
			m := models.Movie{ContentID: "lq", ID: "lq", RenderGeneration: 4}
			c := models.Actress{DMMID: 96001, JapaneseName: "LC", Origin: ActressOriginScrape, AmbiguityQuarantined: true}
			mustCreate(t, dbQ, &m, &c)
			mustCreate(t, dbQ, &models.MovieCredit{MovieContentID: "lq", ActressID: c.ID, Suppressed: sup})
			err := NewMovieRepository(dbQ).WithApplyArtifactPublicationFence(ctx, "lq", 4, func(*models.Movie) error { return nil })
			if sup {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, ErrApplyArtifactPublicationBlocked)
			}
		}
		dbDr := openTestDB(t)
		require.NoError(t, dbDr.Migrator().DropTable(&models.Actress{}))
		require.ErrorContains(t, rejectBlockedArtifactPublicationTx(ctx, dbDr.DB, "x"), "quarantined candidate credits")
		dbCn := openTestDB(t)
		cc, cancel := context.WithCancel(ctx)
		defer cancel()
		registerTableCallbackAt(t, dbCn, "row", "", true, func(tx *gorm.DB) {
			if strings.Contains(tx.Statement.SQL.String(), "movie_credits") {
				cancel()
			}
		})
		require.ErrorIs(t, rejectBlockedArtifactPublicationTx(cc, dbCn.DB, "x"), context.Canceled)
		var nilDB *DB
		require.ErrorIs(t, nilDB.WithEditTx(ctx, func(EditUnit) error { return nil }), gorm.ErrInvalidDB)
		require.ErrorIs(t, invalidateMovieRenderGenerationTx(openTestDB(t).DB, &models.Movie{ContentID: "lost", RenderGeneration: 3}, &models.Movie{ContentID: "lost", Title: "A", RenderGeneration: 3}), ErrApplyPublicationStale)
	})
	t.Run("collision service and credit error branches", func(t *testing.T) {
		dbF := openTestDB(t)
		require.IsType(t, models.ActressAlias{}, NewActressAliasRepository(dbF).newEntity())
		require.IsType(t, models.CreditCollision{}, NewCreditCollisionRepository(dbF).newEntity())
		require.IsType(t, models.MovieCredit{}, NewMovieCreditRepository(dbF).newEntity())
		require.Equal(t, PolicyDecision{}, ApplyFieldCollisionPolicy(CollisionPolicyAutoKeep, nil, "", nil))
		require.Equal(t, PolicyDecision{}, ApplyFieldCollisionPolicy(CollisionPolicyAutoKeep, &models.CreditCollision{UserPinned: true}, "", nil))
		require.Equal(t, PolicyDecision{}, ApplyFieldCollisionPolicy(CollisionPolicyAutoKeep, &models.CreditCollision{Field: models.CreditFieldIdentityLink}, "", nil))
		require.Equal(t, "b", mergeSourceLists("", "b"))
		require.Equal(t, "a", mergeSourceLists("a", ""))
		require.Equal(t, "a,b", mergeSourceLists("a,,a", " b "))
		require.Equal(t, "movie/0", NewMovieCreditRepository(dbF).labelFunc(models.MovieCredit{MovieContentID: "movie"}))
		require.Equal(t, "0/", NewCreditCollisionRepository(dbF).labelFunc(models.CreditCollision{}))
		require.Equal(t, "", NewActressAliasRepository(dbF).labelFunc(models.ActressAlias{}))
		require.Equal(t, []string{"a", "b"}, uniqueContentIDs([]string{"", "b", "a", "b"}))
		ids, err := movieContentIDsForActressesTx(dbF.DB)
		require.NoError(t, err)
		require.Nil(t, ids)
		snaps, err := captureMovieRenderSnapshotsTx(dbF.DB, []string{"missing"})
		require.NoError(t, err)
		require.Empty(t, snaps)
		require.NoError(t, invalidateChangedMovieRenderInputsTx(dbF.DB, movieRenderSnapshot{"d": {renderGeneration: 2}}, []string{"d"}))
		mustCreate(t, dbF, &models.Movie{ContentID: "elig", ID: "elig"})
		bf, _ := captureMovieRenderSnapshotsTx(dbF.DB, []string{"elig"})
		dropTable(t, dbF, "credit_collisions")
		require.Error(t, invalidateChangedMovieRenderInputsTx(dbF.DB, bf, []string{"elig"}))

		for _, tc := range []struct {
			name, op, tbl, res, field string
			occ                       int
		}{
			{"resolve update", "update", "credit_collisions", models.CollisionResolutionKeepIdentity, models.CreditFieldCreditedName, 1},
			{"load col", "query", "credit_collisions", models.CollisionResolutionKeepIdentity, models.CreditFieldCreditedName, 1},
			{"load cr", "query", "movie_credits", models.CollisionResolutionKeepIdentity, models.CreditFieldCreditedName, 1},
			{"force canon", "update", "movie_credits", models.CollisionResolutionKeepIdentity, models.CreditFieldCreditedName, 1},
			{"id adopt", "update", "actresses", models.CollisionResolutionAdoptCanonical, models.CreditFieldIdentityLink, 1},
			{"thumb adopt", "update", "actresses", models.CollisionResolutionAdoptCanonical, models.CreditFieldReportedThumb, 1},
			{"cjk adopt", "update", "actresses", models.CollisionResolutionAdoptCanonical, models.CreditFieldCreditedName, 1},
			{"west adopt", "update", "actresses", models.CollisionResolutionAdoptCanonical, models.CreditFieldCreditedName, 1},
			{"alias fc", "update", "movie_credits", models.CollisionResolutionAdoptAlias, models.CreditFieldCreditedName, 1},
			{"canon dirty", "update", "movies", models.CollisionResolutionAdoptCanonical, models.CreditFieldCreditedName, 1},
			{"movie dirty", "update", "movies", models.CollisionResolutionKeepIdentity, models.CreditFieldIdentityLink, 1},
			{"rem count", "query", "credit_collisions", models.CollisionResolutionKeepIdentity, models.CreditFieldIdentityLink, 2},
			{"alias retarget drop", "drop", "actress_aliases", models.CollisionResolutionAdoptCanonical, models.CreditFieldCreditedName, 0},
		} {
			db, svc, _, col := collisionFixture(t)
			col.Field = tc.field
			if tc.name == "cjk adopt" {
				col.ReportedValue = "日本名"
			} else {
				col.ReportedValue = "Last First"
			}
			require.NoError(t, db.Save(&col).Error)
			switch {
			case tc.op == "drop":
				dropTable(t, db, tc.tbl)
			case tc.tbl == "movies":
				failTrigger(t, db, "fmu", "BEFORE UPDATE", "movies")
			default:
				injectDBError(t, db, tc.op, tc.tbl, tc.occ)
			}
			_, err := svc.Resolve(ctx, col.ID, tc.res, 0)
			require.Error(t, err, tc.name)
		}
		for _, tc := range []struct {
			name, res string
			same      bool
		}{{"unknown", "invalid", false}, {"missing", "reassign", false}, {"same", "reassign", true}} {
			_, svc, cr, col := collisionFixture(t)
			var tid uint
			if tc.same {
				tid = cr.ActressID
			}
			_, err := svc.Resolve(ctx, col.ID, tc.res, tid)
			require.Error(t, err, tc.name)
		}
		dbL, svcL, _, colL := collisionFixture(t)
		fired := false
		registerTableCallback(t, dbL, "update", "credit_collisions", func(tx *gorm.DB) {
			if !fired {
				fired = true
				_ = tx.Exec("UPDATE credit_collisions SET status = ? WHERE id = ?", models.CollisionStatusResolved, colL.ID).Error
			}
		})
		_, err = svcL.resolveTx(dbL.DB, colL.ID, models.CollisionResolutionKeepIdentity, 0)
		require.ErrorIs(t, err, ErrCollisionNotOpen)

		for _, op := range []string{"delete", "update"} {
			dbM := openTestDB(t)
			s, tgt := models.Actress{FirstName: "S"}, models.Actress{FirstName: "T"}
			mustCreate(t, dbM, &s, &tgt)
			mustCreate(t, dbM, &models.ActressTranslation{ActressID: s.ID, Language: "en"})
			fn := s.FullName()
			if op == "delete" {
				mustCreate(t, dbM, &models.ActressTranslation{ActressID: tgt.ID, Language: "en"})
				fn = tgt.FullName()
			}
			injectDBError(t, dbM, op, "actress_translations", 1)
			require.Error(t, moveCredits(dbM.DB, s.ID, tgt.ID, tgt.FullName(), s.FullName(), fn))
		}
		for _, tc := range []struct {
			op, tbl string
			occ     int
		}{{"query", "movie_credits", 1}, {"query", "actress_translations", 1}} {
			dbM := openTestDB(t)
			injectDBError(t, dbM, tc.op, tc.tbl, tc.occ)
			require.Error(t, moveCredits(dbM.DB, 1, 2, "S", "S", "S"))
		}
		dbS := openTestDB(t)
		s2, t2 := models.Actress{FirstName: "S"}, models.Actress{FirstName: "T"}
		mustCreate(t, dbS, &s2, &t2)
		mustCreate(t, dbS, &models.ActressTranslation{ActressID: t2.ID, Language: "en", SourceName: "Old"})
		injectDBError(t, dbS, "delete", "actress_translations", 1)
		require.Error(t, moveCredits(dbS.DB, s2.ID, t2.ID, "Old", "New", "New"))

		for _, tc := range []struct {
			name string
			run  func(t *testing.T) error
		}{
			{"override_upd", func(t *testing.T) error {
				db, s, cr, _ := collisionFixture(t)
				injectDBError(t, db, "update", "movie_credits", 1)
				return s.UpdateCreditOverride(ctx, cr.ID, "x", true)
			}},
			{"override_pluck", func(t *testing.T) error {
				db, s, cr, _ := collisionFixture(t)
				injectDBError(t, db, "query", "movie_credits", 1)
				return s.UpdateCreditOverride(ctx, cr.ID, "x", true)
			}},
			{"override_miss", func(t *testing.T) error {
				return NewMovieCreditRepository(openTestDB(t)).UpdateOverride(ctx, 999, "x", true)
			}},
			{"override_trig", func(t *testing.T) error {
				db, s, cr, _ := collisionFixture(t)
				failTrigger(t, db, "fco", "BEFORE UPDATE", "movie_credits")
				return s.Credits.UpdateOverride(ctx, cr.ID, "C", true)
			}},
			{"sup_pluck", func(t *testing.T) error {
				db, s, cr, _ := collisionFixture(t)
				injectDBError(t, db, "query", "movie_credits", 1)
				return s.SetCreditSuppressed(ctx, cr.ID, false)
			}},
			{"sup_miss", func(t *testing.T) error { return setCreditSuppressedDeferredTx(openTestDB(t).DB, 999, true) }},
			{"sup_closed", func(t *testing.T) error {
				db := openTestDB(t)
				_ = db.Close()
				return setCreditSuppressedDeferredTx(db.DB, 1, true)
			}},
			{"sup_col_read", func(t *testing.T) error {
				db, s, cr, _ := collisionFixture(t)
				_ = s.SetCreditSuppressed(ctx, cr.ID, true)
				injectDBError(t, db, "query", "credit_collisions", 1)
				return s.SetCreditSuppressed(ctx, cr.ID, false)
			}},
			{"sup_legacy", func(t *testing.T) error {
				db, s, cr, _ := collisionFixture(t)
				failTrigger(t, db, "fl", "BEFORE INSERT", "movie_actresses")
				return s.SetCreditSuppressed(ctx, cr.ID, false)
			}},
			{"reassign_map_drop", func(t *testing.T) error {
				db, _, cr, _ := collisionFixture(t)
				tg := models.Actress{FirstName: "T", Verified: true}
				mustCreate(t, db, &tg)
				dropTable(t, db, "movie_credit_reassignments")
				return reassignCreditTx(db.DB, &cr, tg.ID)
			}},
			{"reassign_lookup", func(t *testing.T) error {
				db, _, cr, _ := collisionFixture(t)
				injectDBError(t, db, "query", "movie_credits", 1)
				return reassignCreditTx(db.DB, &cr, cr.ActressID+10)
			}},
			{"reassign_empty_cid", func(t *testing.T) error {
				db, _, cr, _ := collisionFixture(t)
				tg := models.Actress{FirstName: "T", Verified: true}
				mustCreate(t, db, &tg)
				cr.MovieContentID = ""
				cr.ID = 999
				return NewMovieCreditRepository(db).ReassignCredit(ctx, &cr, tg.ID)
			}},
			{"reassign_tgt_q", func(t *testing.T) error {
				db, _, cr, _ := collisionFixture(t)
				tg := models.Actress{FirstName: "T", Verified: true}
				mustCreate(t, db, &tg)
				injectDBError(t, db, "query", "movie_credits", 3)
				return NewMovieCreditRepository(db).ReassignCredit(ctx, &cr, tg.ID)
			}},
			{"reassign_dest_upd", func(t *testing.T) error {
				db, _, s, _ := collisionFixture(t)
				tg := models.Actress{FirstName: "T", Verified: true}
				mustCreate(t, db, &tg)
				mustCreate(t, db, &models.MovieCredit{MovieContentID: s.MovieContentID, ActressID: tg.ID})
				s.UserOverride = true
				injectDBError(t, db, "update", "movie_credits", 1)
				return reassignCreditTx(db.DB, &s, tg.ID)
			}},
			{"reassign_direct_upd", func(t *testing.T) error {
				db, _, s, _ := collisionFixture(t)
				tg := models.Actress{FirstName: "T", Verified: true}
				mustCreate(t, db, &tg)
				injectDBError(t, db, "update", "movie_credits", 1)
				return reassignCreditTx(db.DB, &s, tg.ID)
			}},
			{"reassign_del", func(t *testing.T) error {
				db, _, s, _ := collisionFixture(t)
				tg := models.Actress{FirstName: "T", Verified: true}
				mustCreate(t, db, &tg)
				mustCreate(t, db, &models.MovieCredit{MovieContentID: s.MovieContentID, ActressID: tg.ID})
				injectDBError(t, db, "delete", "movie_credits", 1)
				return reassignCreditTx(db.DB, &s, tg.ID)
			}},
			{"reassign_leg_ins", func(t *testing.T) error {
				db, _, s, _ := collisionFixture(t)
				tg := models.Actress{FirstName: "T", Verified: true}
				mustCreate(t, db, &tg)
				dropTable(t, db, "movie_actresses")
				return reassignCreditTx(db.DB, &s, tg.ID)
			}},
			{"reassign_leg_del", func(t *testing.T) error {
				db, _, s, _ := collisionFixture(t)
				tg := models.Actress{FirstName: "T", Verified: true}
				mustCreate(t, db, &tg)
				_ = db.Model(&models.Movie{ContentID: s.MovieContentID}).Association("Actresses").Replace([]models.Actress{{ID: s.ActressID}})
				failTrigger(t, db, "fld", "BEFORE DELETE", "movie_actresses")
				return reassignCreditTx(db.DB, &s, tg.ID)
			}},
			{"reassign_col_reconcile", func(t *testing.T) error {
				db, s, src, sel := collisionFixture(t)
				tg := models.Actress{FirstName: "T", Verified: true}
				mustCreate(t, db, &tg)
				_ = db.Model(&models.Movie{ContentID: src.MovieContentID}).Association("Actresses").Replace([]models.Actress{{ID: src.ActressID}})
				mustCreate(t, db, &models.CreditCollision{CreditID: src.ID, MovieContentID: src.MovieContentID, Field: models.CreditFieldCreditedName, ReportedValue: "O", Status: models.CollisionStatusOpen})
				failTrigger(t, db, "frc", "BEFORE UPDATE OF canonical_value", "credit_collisions")
				_, e := s.Resolve(ctx, sel.ID, models.CollisionResolutionReassign, tg.ID)
				return e
			}},
			{"transfer_q1", func(t *testing.T) error {
				db, _, cr, _ := collisionFixture(t)
				injectDBError(t, db, "query", "credit_collisions", 1)
				return transferCollisionsTx(db.DB, cr.ID, cr.ID+1)
			}},
			{"transfer_q2", func(t *testing.T) error {
				db, _, cr, _ := collisionFixture(t)
				injectDBError(t, db, "query", "credit_collisions", 2)
				return transferCollisionsTx(db.DB, cr.ID, cr.ID+1)
			}},
			{"transfer_upd", func(t *testing.T) error {
				db, _, cr, _ := collisionFixture(t)
				injectDBError(t, db, "update", "credit_collisions", 1)
				return transferCollisionsTx(db.DB, cr.ID, cr.ID+1)
			}},
			{"transfer_merged_upd", func(t *testing.T) error {
				db, _, s, sc := collisionFixture(t)
				tg := models.Actress{FirstName: "T", Verified: true}
				mustCreate(t, db, &tg)
				tc := models.MovieCredit{MovieContentID: s.MovieContentID, ActressID: tg.ID}
				mustCreate(t, db, &tc)
				mustCreate(t, db, &models.CreditCollision{CreditID: tc.ID, MovieContentID: s.MovieContentID, Field: sc.Field, ReportedValue: sc.ReportedValue, Status: models.CollisionStatusOpen})
				injectDBError(t, db, "update", "credit_collisions", 1)
				return transferCollisionsTx(db.DB, s.ID, tc.ID)
			}},
			{"transfer_merged_del", func(t *testing.T) error {
				db, _, s, sc := collisionFixture(t)
				tg := models.Actress{FirstName: "T", Verified: true}
				mustCreate(t, db, &tg)
				tc := models.MovieCredit{MovieContentID: s.MovieContentID, ActressID: tg.ID}
				mustCreate(t, db, &tc)
				mustCreate(t, db, &models.CreditCollision{CreditID: tc.ID, MovieContentID: s.MovieContentID, Field: sc.Field, ReportedValue: sc.ReportedValue, Status: models.CollisionStatusOpen})
				injectDBError(t, db, "delete", "credit_collisions", 1)
				return transferCollisionsTx(db.DB, s.ID, tc.ID)
			}},
			{"col_reopen_trig", func(t *testing.T) error {
				db, s, _, c := collisionFixture(t)
				_ = db.Model(&c).Update("status", models.CollisionStatusResolved).Error
				failTrigger(t, db, "fcr", "BEFORE UPDATE", "credit_collisions")
				return s.Collisions.Reopen(ctx, c.ID)
			}},
			{"col_record_upd", func(t *testing.T) error {
				db, s, cr, c := collisionFixture(t)
				injectDBError(t, db, "update", "credit_collisions", 1)
				return s.Collisions.RecordTx(db.DB, &models.CreditCollision{CreditID: cr.ID, MovieContentID: cr.MovieContentID, Field: c.Field, ReportedValue: c.ReportedValue}, "dmm")
			}},
			{"col_record_create", func(t *testing.T) error {
				db, s, cr, c := collisionFixture(t)
				_ = db.Delete(&c).Error
				injectDBError(t, db, "create", "credit_collisions", 1)
				return s.Collisions.RecordTx(db.DB, &models.CreditCollision{CreditID: cr.ID, MovieContentID: cr.MovieContentID, Field: c.Field, ReportedValue: c.ReportedValue}, "dmm")
			}},
			{"col_record_lookup", func(t *testing.T) error {
				db, _, cr, _ := collisionFixture(t)
				injectDBError(t, db, "query", "credit_collisions", 1)
				return NewCreditCollisionRepository(db).RecordTx(db.DB, &models.CreditCollision{CreditID: cr.ID, MovieContentID: cr.MovieContentID, Field: models.CreditFieldReportedThumb, ReportedValue: "e"}, "ft")
			}},
			{"dup_cand_reload", func(t *testing.T) error {
				db := openTestDB(t)
				injectTableError(t, db, "create", "actresses", gorm.ErrDuplicatedKey)
				_, e := createCandidateTx(db.DB, &models.Actress{DMMID: 777001}, "")
				return e
			}},
			{"dup_credit_reload", func(t *testing.T) error {
				db := openTestDB(t)
				injectTableError(t, db, "create", "movie_credits", gorm.ErrDuplicatedKey)
				return NewMovieCreditRepository(db).UpsertTx(db.DB, &models.MovieCredit{MovieContentID: "m", ActressID: 1})
			}},
			{"adopt_refresh_rb", func(t *testing.T) error {
				db, s, cr, c := collisionFixture(t)
				mustCreate(t, db, &models.Movie{ContentID: "sn", ID: "sn"}, &models.MovieCredit{MovieContentID: "sn", ActressID: cr.ActressID, CreditedName: "Original Truth", Origin: string(models.CreditOriginUser)})
				injectDBError(t, db, "update", "movie_credits", 1)
				_, e := s.Resolve(ctx, c.ID, models.CollisionResolutionAdoptCanonical, 0)
				return e
			}},
			{"canon_proj_rb", func(t *testing.T) error {
				db, _, cr, _ := collisionFixture(t)
				failTrigger(t, db, "fp", "BEFORE INSERT", "movie_actresses")
				return NewActressRepository(db).UpdateCanonicalFields(ctx, cr.ActressID, "C", "N", "", "t")
			}},
			{"canon_col_rec", func(t *testing.T) error {
				db, _, cr, _ := collisionFixture(t)
				injectDBError(t, db, "query", "credit_collisions", 2)
				return NewActressRepository(db).UpdateCanonicalFields(ctx, cr.ActressID, "C", "N", "", "t")
			}},
			{"canon_miss", func(t *testing.T) error {
				return NewActressRepository(openTestDB(t)).UpdateCanonicalFields(ctx, 999, "x", "", "", "")
			}},
			{"import_proj_rb", func(t *testing.T) error {
				db := openTestDB(t)
				c := models.Actress{FirstName: "C", Origin: ActressOriginScrape}
				mustCreate(t, db, &c, &models.Movie{ContentID: "ip", ID: "ip"})
				mustCreate(t, db, &models.MovieCredit{MovieContentID: "ip", ActressID: c.ID})
				failTrigger(t, db, "fip", "BEFORE INSERT", "movie_actresses")
				c.FirstName = "I"
				return NewActressRepository(db).ImportUpsert(ctx, &c)
			}},
			{"cat_refresh_rb", func(t *testing.T) error {
				db, _, cr, _ := collisionFixture(t)
				injectDBError(t, db, "update", "movie_credits", 1)
				return NewActressRepository(db).UpdateCanonicalFields(ctx, cr.ActressID, "N", "I", "新", "")
			}},
		} {
			t.Run(tc.name, func(t *testing.T) { require.Error(t, tc.run(t)) })
		}
		for _, tc := range []struct {
			op, tbl string
		}{{"update", "actresses"}, {"create", "actress_aliases"}, {"query", "credit_collisions"}} {
			db, _, cr, _ := collisionFixture(t)
			injectDBError(t, db, tc.op, tc.tbl, 1)
			require.Error(t, NewActressRepository(db).UpdateCanonicalFields(ctx, cr.ActressID, "C", "N", "", "t"))
		}
		dbC, svcC, crC, colC := collisionFixture(t)
		mustCreate(t, dbC, &models.ActressTranslation{ActressID: crC.ActressID, Language: "en"})
		injectDBError(t, dbC, "delete", "actress_translations", 1)
		_, err = svcC.Resolve(ctx, colC.ID, models.CollisionResolutionAdoptCanonical, 0)
		require.Error(t, err)
		dbC2, svcC2, _, colC2 := collisionFixture(t)
		registerTableCallback(t, dbC2, "query", "actresses", func(tx *gorm.DB) {
			if _, ok := tx.Statement.Dest.(*models.Actress); ok {
				_ = tx.AddError(gorm.ErrInvalidDB)
			}
		})
		_, err = svcC2.Resolve(ctx, colC2.ID, models.CollisionResolutionAdoptCanonical, 0)
		require.Error(t, err)

		for _, tc := range []struct {
			name string
			run  func(ctx context.Context, r *ActressRepository, a models.Actress) error
		}{
			{"update", func(c context.Context, r *ActressRepository, a models.Actress) error {
				a.Aliases = "x"
				return r.Update(c, &a)
			}},
			{"rename", func(c context.Context, r *ActressRepository, a models.Actress) error {
				return r.RenameNameFields(c, a.ID, "x", a.LastName, a.JapaneseName)
			}},
			{"delete", func(c context.Context, r *ActressRepository, a models.Actress) error { return r.Delete(c, a.ID) }},
			{"promote", func(c context.Context, r *ActressRepository, a models.Actress) error {
				return r.PromoteCandidate(c, a.ID, "x", a.LastName, a.JapaneseName, a.ThumbURL)
			}},
			{"canonical", func(c context.Context, r *ActressRepository, a models.Actress) error {
				return r.UpdateCanonicalFields(c, a.ID, "x", a.LastName, a.JapaneseName, a.ThumbURL)
			}},
			{"import", func(c context.Context, r *ActressRepository, a models.Actress) error {
				a.FirstName, a.Origin, a.Verified = "i", ActressOriginScrape, false
				return r.ImportUpsert(c, &a)
			}},
		} {
			for _, tbl := range []string{"movie_credits", "movies"} {
				db, _, cr, _ := collisionFixture(t)
				var a models.Actress
				require.NoError(t, db.First(&a, cr.ActressID).Error)
				injectDBError(t, db, "query", tbl, 1)
				require.Error(t, tc.run(ctx, NewActressRepository(db), a), tc.name+"/"+tbl)
			}
		}
		dbRC := openTestDB(t)
		_, sRC, crRC, _ := collisionFixture(t)
		_ = dbRC
		dbR, sR, crR, _ := collisionFixture(t)
		_ = dbR.Delete(&crR).Error
		firedR := false
		registerTableCallback(t, dbR, "create", "movie_credits", func(tx *gorm.DB) {
			if !firedR {
				firedR = true
				_ = tx.Exec("INSERT INTO movie_credits (movie_content_id, actress_id, credited_name, created_at, updated_at) VALUES (?, ?, 'w', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)", crR.MovieContentID, crR.ActressID).Error
				_ = tx.AddError(gorm.ErrDuplicatedKey)
			}
		})
		inc := models.MovieCredit{MovieContentID: crR.MovieContentID, ActressID: crR.ActressID, CreditedName: "r"}
		require.NoError(t, sR.Credits.UpsertTx(dbR.DB, &inc))
		inc.CreditedName = "c"
		injectDBError(t, dbR, "update", "movie_credits", 1)
		require.Error(t, sR.Credits.UpsertTx(dbR.DB, &inc))
		_ = sRC
		_ = crRC
	})
}

type previewFaultDriver struct {
	afterSetup, afterBegin func()
	closes                 *atomic.Int32
}
type previewFaultConn struct {
	*sqlite3.SQLiteConn
	d previewFaultDriver
}
type previewFaultTx struct {
	driver.Tx
	done func()
}

func (d previewFaultDriver) Open(name string) (driver.Conn, error) {
	c, err := (&sqlite3.SQLiteDriver{}).Open(name)
	if err != nil {
		return nil, err
	}
	return &previewFaultConn{c.(*sqlite3.SQLiteConn), d}, nil
}
func (c *previewFaultConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.SQLiteConn.BeginTx(ctx, opts)
	if err == nil && c.d.afterBegin != nil {
		c.d.afterBegin()
	}
	return &previewFaultTx{tx, nil}, err
}
func (c *previewFaultConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	res, err := c.SQLiteConn.ExecContext(ctx, q, args)
	if err == nil && q == "PRAGMA busy_timeout=50" && c.d.afterSetup != nil {
		c.d.afterSetup()
	}
	return res, err
}
func (c *previewFaultConn) Close() error {
	if c.d.closes != nil {
		c.d.closes.Add(1)
		_ = c.SQLiteConn.Close()
		return errors.New("close fault")
	}
	return c.SQLiteConn.Close()
}
func (tx *previewFaultTx) Rollback() error { return tx.Tx.Rollback() }

type previewInvalidPool struct{ gorm.ConnPool }

var previewDriverSeq atomic.Uint64

func TestPreviewTx_AndRestoredCollisionBranches(t *testing.T) {
	ctx := context.Background()
	t.Run("preview unavailable, cancel, rollback fault, and restore", func(t *testing.T) {
		fn := func(EditUnit) error { return nil }
		var nilDB *DB
		require.ErrorIs(t, nilDB.WithPreviewTx(ctx, fn), gorm.ErrInvalidDB)
		db, _ := openFileDB(t, "preview.db")
		mustExec(t, db, "CREATE TABLE preview_probe (id INTEGER PRIMARY KEY, value TEXT)")
		broken := db.WithContext(ctx)
		broken.Statement.ConnPool = previewInvalidPool{}
		require.ErrorIs(t, (&DB{DB: broken}).WithPreviewTx(ctx, fn), gorm.ErrInvalidDB)
		tx := db.Begin()
		require.ErrorIs(t, (&DB{DB: tx}).WithPreviewTx(ctx, fn), gorm.ErrInvalidDB)
		_ = tx.Rollback()
		require.ErrorIs(t, db.WithPreviewTx(canceledCtx(t), fn), context.Canceled)
		for _, phase := range []string{"after setup", "after begin"} {
			c, cancel := context.WithCancel(ctx)
			defer cancel()
			drv := previewFaultDriver{}
			if phase == "after setup" {
				drv.afterSetup = cancel
			} else {
				drv.afterBegin = cancel
			}
			dn := fmt.Sprintf("prev-adm-%d", previewDriverSeq.Add(1))
			sql.Register(dn, drv)
			gdb, err := gorm.Open(sqlite.Dialector{DriverName: dn, DSN: filepath.Join(t.TempDir(), "b.db") + "?_busy_timeout=4321"}, &gorm.Config{})
			require.NoError(t, err)
			pDB := &DB{DB: gdb}
			t.Cleanup(func() { _ = pDB.Close() })
			pool, _ := gdb.DB()
			pool.SetMaxOpenConns(1)
			mustExec(t, pDB, "CREATE TABLE bp(id INTEGER PRIMARY KEY)")
			require.ErrorIs(t, pDB.WithPreviewTx(c, fn), context.Canceled)
		}
		for _, closeFault := range []bool{false, true} {
			var closes atomic.Int32
			path := filepath.Join(t.TempDir(), "rb.db")
			dial := sqlite.Open(path)
			if closeFault {
				dn := fmt.Sprintf("prev-cf-%d", previewDriverSeq.Add(1))
				sql.Register(dn, previewFaultDriver{closes: &closes})
				dial = sqlite.Dialector{DriverName: dn, DSN: path}
			}
			gdb, err := gorm.Open(dial, &gorm.Config{})
			require.NoError(t, err)
			rDB := &DB{DB: gdb}
			t.Cleanup(func() { _ = rDB.Close() })
			mustExec(t, rDB, "CREATE TABLE preview_probe (id INTEGER PRIMARY KEY, value TEXT)")
			pool, _ := gdb.DB()
			pool.SetMaxOpenConns(1)
			conn, _ := pool.Conn(ctx)
			_ = conn.Raw(func(raw any) error {
				var sc *sqlite3.SQLiteConn
				if closeFault {
					sc = raw.(*previewFaultConn).SQLiteConn
				} else {
					sc = raw.(*sqlite3.SQLiteConn)
				}
				sc.RegisterAuthorizer(func(op int, a, _, _ string) int {
					if op == sqlite3.SQLITE_TRANSACTION && a == "ROLLBACK" {
						return sqlite3.SQLITE_DENY
					}
					return sqlite3.SQLITE_OK
				})
				return nil
			})
			_ = conn.Close()
			cbErr := errors.New("cb fail")
			err = rDB.WithPreviewTx(ctx, func(u EditUnit) error {
				_ = u.Movies.(*MovieRepository).GetDB().Exec("INSERT INTO preview_probe VALUES (1, 't')").Error
				return cbErr
			})
			require.ErrorIs(t, err, cbErr)
			require.ErrorContains(t, err, "rollback movie preview")
			if closeFault {
				require.Equal(t, int32(1), closes.Load())
			}
		}
		for _, mode := range []string{"success", "read error", "setup error", "restore error", "begin deny"} {
			mDB, _ := openFileDB(t, "pm.db")
			mustExec(t, mDB, "CREATE TABLE preview_probe (id INTEGER PRIMARY KEY, value TEXT)")
			pool, _ := mDB.DB.DB()
			pool.SetMaxOpenConns(1)
			conn, _ := pool.Conn(ctx)
			var finished atomic.Bool
			_ = conn.Raw(func(raw any) error {
				raw.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, a, b, _ string) int {
					if mode == "begin deny" && op == sqlite3.SQLITE_TRANSACTION && a == "BEGIN" {
						return sqlite3.SQLITE_DENY
					}
					if op == sqlite3.SQLITE_PRAGMA && a == "busy_timeout" && ((mode == "read error" && b == "") || (mode == "setup error" && b == "50") || (mode == "restore error" && finished.Load())) {
						return sqlite3.SQLITE_DENY
					}
					return sqlite3.SQLITE_OK
				})
				return nil
			})
			_ = conn.Close()
			err := mDB.WithPreviewTx(ctx, func(u EditUnit) error {
				finished.Store(true)
				return u.Movies.(*MovieRepository).GetDB().Exec("INSERT INTO preview_probe VALUES (1, 't')").Error
			})
			if mode == "success" {
				require.NoError(t, err)
			} else {
				require.Error(t, err, mode)
			}
		}
	})
	t.Run("restored collision, cleanup, reassignment, and credit errors", func(t *testing.T) {
		db, _, cr, _ := collisionFixture(t)
		injectDBError(t, db, "delete", "credit_collisions", 1)
		require.Error(t, NewMovieRepository(db).Delete(ctx, cr.MovieContentID))
		db2, _, cr2, _ := collisionFixture(t)
		injectDBError(t, db2, "delete", "movie_credits", 1)
		require.Error(t, NewActressRepository(db2).Delete(ctx, cr2.ActressID))
		db3, svc3, _, col3 := collisionFixture(t)
		injectDBError(t, db3, "query", "actresses", 1)
		_, err := svc3.Resolve(ctx, col3.ID, models.CollisionResolutionReassign, 99999)
		require.Error(t, err)
		db4, svc4, cr4, col4 := collisionFixture(t)
		require.NoError(t, db4.Model(&col4).Updates(map[string]any{"status": models.CollisionStatusResolved, "resolution": models.CollisionResolutionKeepIdentity}).Error)
		injectDBError(t, db4, "query", "credit_collisions", 1)
		_, err = svc4.Resolve(ctx, col4.ID, models.CollisionResolutionKeepIdentity, 0)
		require.Error(t, err)
		require.NoError(t, svc4.Collisions.CloseByCreditTx(db4.DB, cr4.ID, models.CollisionResolutionByRemoval))
		db5, svc5, _, col5 := collisionFixture(t)
		injectDBError(t, db5, "query", "actresses", 1)
		_, err = svc5.Resolve(ctx, col5.ID, models.CollisionResolutionAdoptCanonical, 0)
		require.Error(t, err)
		db6, _, cr6, _ := collisionFixture(t)
		mustCreate(t, db6, &models.Movie{ContentID: "m6", ID: "m6"})
		injectDBError(t, db6, "query", "movie_credits", 1)
		require.Error(t, NewMovieCreditRepository(db6).UpsertTx(db6.DB, &models.MovieCredit{MovieContentID: cr6.MovieContentID, ActressID: cr6.ActressID}))
		db7, svc7, cr7, col7 := collisionFixture(t)
		require.NoError(t, db7.Model(&col7).Update("reported_value", "Solo").Error)
		dropTable(t, db7, "actress_aliases")
		_, err = svc7.Resolve(ctx, col7.ID, models.CollisionResolutionAdoptAlias, 0)
		require.Error(t, err)
		db8 := openTestDB(t)
		a8, b8, c8 := models.Actress{DMMID: 95011}, models.Actress{DMMID: 95012}, models.Actress{DMMID: 95013}
		mustCreate(t, db8, &a8, &b8, &c8, &models.Movie{ContentID: "r8", ID: "r8"})
		mustCreate(t, db8, &models.MovieCreditReassignment{MovieContentID: "r8", SourceActressID: a8.ID, TargetActressID: b8.ID}, &models.MovieCreditReassignment{MovieContentID: "r8", SourceActressID: c8.ID, TargetActressID: a8.ID})
		require.NoError(t, moveCreditReassignmentsTx(db8.DB, a8.ID, b8.ID))
		_ = cr7
		db9, svc9, cr9, col9 := collisionFixture(t)
		tgt9 := models.Actress{FirstName: "T9", Verified: true, Origin: ActressOriginUser}
		mustCreate(t, db9, &tgt9)
		injectDBError(t, db9, "query", "movie_credits", 2)
		_, err = svc9.Resolve(ctx, col9.ID, models.CollisionResolutionReassign, tgt9.ID)
		require.Error(t, err)
		require.NoError(t, db9.Delete(&cr9).Error)
		db10, svc10, cr10, _ := collisionFixture(t)
		require.NoError(t, svc10.SetCreditSuppressed(ctx, cr10.ID, true))
		db10R, _, cr10R, _ := collisionFixture(t)
		require.NoError(t, db10R.Model(&cr10R).Updates(map[string]any{"credited_name": "", "credited_japanese_name": "別名"}).Error)
		require.NoError(t, NewCollisionService(db10R).SetCreditSuppressed(ctx, cr10R.ID, true))
		injectDBError(t, db10R, "query", "credit_collisions", 1)
		require.Error(t, NewCollisionService(db10R).SetCreditSuppressed(ctx, cr10R.ID, false))
		_ = db10
		db11, svc11, cr11, _ := collisionFixture(t)
		require.NoError(t, svc11.Credits.SetDisplayForceCanonical(ctx, cr11.ID, true))
		require.NoError(t, db11.Model(&cr11).Update("origin", "scrape").Error)
		dropTable(t, db11, "movie_credits")
		require.Error(t, svc11.Credits.UpdateOrderPinned(ctx, cr11.ID, 1, true))
		dropTable(t, db11, "credit_collisions")
		require.Error(t, svc11.Collisions.CloseByCredit(ctx, cr11.ID, models.CollisionResolutionByRemoval))
		db12, _, cr12, _ := collisionFixture(t)
		mustCreate(t, db12, &models.Movie{ContentID: "m12", ID: "m12"})
		require.NoError(t, NewMovieRepository(db12).Delete(ctx, cr12.MovieContentID))
		db13, svc13, cr13, col13 := collisionFixture(t)
		tgt13 := models.Actress{FirstName: "T13", Verified: true, Origin: ActressOriginUser}
		mustCreate(t, db13, &tgt13)
		require.NoError(t, db13.Model(&col13).Update("field", models.CreditFieldIdentityLink).Error)
		_, err = svc13.Resolve(ctx, col13.ID, models.CollisionResolutionReassign, tgt13.ID)
		require.NoError(t, err)
		_ = cr13
		db14, svc14, _, col14 := collisionFixture(t)
		require.NoError(t, db14.Model(&col14).Update("reported_value", "日本名").Error)
		require.NoError(t, db14.Model(&models.Actress{}).Where("id = ?", col14.CreditID).Update("verified", true).Error)
		injectDBError(t, db14, "query", "actresses", 1)
		require.Error(t, func() error {
			_, e := svc14.Resolve(ctx, col14.ID, models.CollisionResolutionAdoptCanonical, 0)
			return e
		}())
		db15, _, cr15, col15 := collisionFixture(t)
		injectDBError(t, db15, "query", "credit_collisions", 1)
		_, err = NewCollisionService(db15).Resolve(ctx, col15.ID, models.CollisionResolutionKeepIdentity, 0)
		require.Error(t, err)
		require.NoError(t, db15.WithContext(ctx).First(&cr15, cr15.ID).Error)
		db16, _, _, col16 := collisionFixture(t)
		injectDBError(t, db16, "query", "credit_collisions", 1)
		require.Error(t, NewCreditCollisionRepository(db16).RecordTx(db16.DB, &col16, "dmm"))
		db17 := openTestDB(t)
		require.NoError(t, db17.WithEditTx(ctx, func(u EditUnit) error {
			return u.Movies.Create(ctx, createTestMovie("EDIT-TX-1"))
		}))

		db18, svc18, _, col18 := collisionFixture(t)
		injectDBError(t, db18, "query", "credit_collisions", 1)
		_, err = svc18.resolveTx(db18.DB, col18.ID, models.CollisionResolutionKeepIdentity, 0)
		require.Error(t, err)
		db19, svc19, _, col19 := collisionFixture(t)
		injectDBError(t, db19, "query", "movie_credits", 1)
		_, err = svc19.resolveTx(db19.DB, col19.ID, models.CollisionResolutionKeepIdentity, 0)
		require.Error(t, err)
		db20, svc20, cr20, col20 := collisionFixture(t)
		injectDBError(t, db20, "query", "credit_collisions", 2)
		_, err = svc20.resolveTx(db20.DB, col20.ID, models.CollisionResolutionKeepIdentity, 0)
		require.Error(t, err)
		db21, svc21, _, _ := collisionFixture(t)
		require.NoError(t, svc21.UpdateCreditOverride(ctx, cr20.ID, "ok", true))
		db22, svc22, cr22, _ := collisionFixture(t)
		require.NoError(t, svc22.SetCreditSuppressed(ctx, cr22.ID, true))
		require.NoError(t, db22.Preload("Actress").First(&cr22, cr22.ID).Error)
		injectDBError(t, db22, "query", "credit_collisions", 1)
		require.Error(t, restoreSuppressedCreditCollisionsTx(db22.DB, &cr22))
		db23 := openTestDB(t)
		injectDBError(t, db23, "query", "actresses", 1)
		require.Error(t, reconcileActressCollisionsTx(db23.DB, 1))
		db24, _, cr24, _ := collisionFixture(t)
		injectDBError(t, db24, "query", "actresses", 1)
		require.Error(t, reassignCreditDeferredTx(db24.DB, &cr24, 99999))
		db25, _, cr25, _ := collisionFixture(t)
		injectDBError(t, db25, "query", "movie_credits", 1)
		require.Error(t, NewMovieCreditRepository(db25).ReassignCredit(ctx, &cr25, 99999))
		db26 := openTestDB(t)
		a26, b26, d26 := models.Actress{DMMID: 96001}, models.Actress{DMMID: 96002}, models.Actress{DMMID: 96003}
		mustCreate(t, db26, &a26, &b26, &d26, &models.Movie{ContentID: "loop", ID: "loop"})
		mustCreate(t, db26, &models.MovieCreditReassignment{MovieContentID: "loop", SourceActressID: d26.ID, TargetActressID: a26.ID}, &models.MovieCreditReassignment{MovieContentID: "loop", SourceActressID: b26.ID, TargetActressID: d26.ID})
		require.NoError(t, moveCreditReassignmentsTx(db26.DB, a26.ID, b26.ID))
		mustExec(t, db26, "DELETE FROM movie_credit_reassignments")
		mustCreate(t, db26, &models.MovieCreditReassignment{MovieContentID: "loop", SourceActressID: a26.ID, TargetActressID: a26.ID})
		require.NoError(t, moveCreditReassignmentsTx(db26.DB, a26.ID, b26.ID))
		_ = db21
	})
}
