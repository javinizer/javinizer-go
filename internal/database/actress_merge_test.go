package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type legacyMergePolicyRepo struct{ ActressRepositoryInterface }

func (legacyMergePolicyRepo) PreviewMerge(context.Context, uint, uint) (*ActressMergePreview, error) {
	return &ActressMergePreview{}, nil
}
func (legacyMergePolicyRepo) Merge(context.Context, uint, uint, map[string]string) (*ActressMergeResult, error) {
	return &ActressMergeResult{}, nil
}

func planMergeWhileMutating(t *testing.T, db *DB, repo *ActressRepository, targetID, sourceID uint, res map[string]string, mutate func()) *MergePlan {
	t.Helper()
	loaded, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	rem := registerTableCallbackAt(t, db, "query", "actresses", true, func(tx *gorm.DB) {
		if a, ok := tx.Statement.Dest.(*models.Actress); ok && a.ID == sourceID {
			once.Do(func() { close(loaded); <-resume })
		}
	})
	type out struct {
		p   *MergePlan
		err error
	}
	ch := make(chan out, 1)
	go func() {
		p, err := repo.merger.PlanMerge(context.Background(), targetID, sourceID, res)
		ch <- out{p, err}
	}()
	<-loaded
	mutate()
	close(resume)
	got := <-ch
	rem()
	require.NoError(t, got.err)
	return got.p
}

func failNextQuarantineRecompute(t *testing.T, db *DB) {
	t.Helper()
	mustExec(t, db, "UPDATE actress_quarantine_state SET revision=revision+1")
	fired := false
	registerTableCallbackAt(t, db, "query", "actresses", true, func(tx *gorm.DB) {
		if !fired && strings.Contains(tx.Statement.SQL.String(), "verified = ?") && strings.Contains(tx.Statement.SQL.String(), "ORDER BY id") && len(tx.Statement.Vars) > 0 && tx.Statement.Vars[0] == false {
			fired = true
			_ = tx.AddError(errors.New("quarantine recompute fault"))
		}
	})
}

func TestActressMerge_PoliciesPreviewAndResolutions(t *testing.T) {
	ctx := context.Background()
	t.Run("merge policy adapters and normalization", func(t *testing.T) {
		_, err := normalizeMergeResolutions(map[string]string{"FIRST_NAME": "source", "first_name": "target"})
		require.Error(t, err)
		d, err := NormalizeActressMergeResolutions(map[string]string{" FIRST_NAME ": " SOURCE ", "first_name": "source"})
		require.NoError(t, err)
		require.Equal(t, map[string]string{"first_name": "source"}, d)
		merged, count, _ := mergeAliasValues("alias1|ALIAS1", []string{"alias2"}, "Canonical")
		assert.Contains(t, merged, "alias1")
		assert.Equal(t, 1, count)
		legacy := legacyMergePolicyRepo{}
		_, err = PreviewActressMerge(ctx, legacy, 1, 2, ActressMergeOptions{})
		require.NoError(t, err)
		_, err = ApplyActressMerge(ctx, legacy, 1, 2, ActressMergeOptions{})
		require.NoError(t, err)
		for _, opt := range []ActressMergeOptions{{Policy: "invalid"}, {Policy: MergePolicyPreserveTarget}} {
			_, err = PreviewActressMerge(ctx, legacy, 1, 2, opt)
			require.Error(t, err)
			_, err = ApplyActressMerge(ctx, legacy, 1, 2, opt)
			require.Error(t, err)
		}
		db := openTestDB(t)
		repo := NewActressRepository(db)
		tgt, src := models.Actress{FirstName: "Target"}, models.Actress{DMMID: 60001, JapaneseName: "ソース", LastName: "Source"}
		require.NoError(t, repo.Create(ctx, &tgt))
		require.NoError(t, repo.Create(ctx, &src))
		prev, err := repo.PreviewMerge(ctx, tgt.ID, src.ID)
		require.NoError(t, err)
		assert.Empty(t, prev.Conflicts)
		assert.Equal(t, 60001, prev.ProposedMerged.DMMID)
		_, err = repo.PreviewMergeWithOptions(ctx, tgt.ID, src.ID, ActressMergeOptions{Policy: "bad"})
		require.ErrorIs(t, err, ErrActressMergeInvalidPolicy)
		_, err = repo.MergeWithOptions(ctx, tgt.ID, src.ID, ActressMergeOptions{Policy: "bad"})
		require.ErrorIs(t, err, ErrActressMergeInvalidPolicy)
		_, err = PreviewActressMerge(ctx, repo, tgt.ID, src.ID, ActressMergeOptions{Policy: MergePolicyPreserveTarget})
		require.NoError(t, err)
		_, err = ApplyActressMerge(ctx, repo, tgt.ID, src.ID, ActressMergeOptions{Policy: MergePolicyPreserveTarget})
		require.NoError(t, err)
	})
	t.Run("plan merge explicit decision intent", func(t *testing.T) {
		for _, tc := range []struct {
			name, it, is, ct, cs, want string
			res                        map[string]string
		}{
			{"old conflict->fill nil", "OT", "OS", "", "CS", "CS", nil},
			{"old conflict->fill empty", "OT", "OS", "", "CS", "CS", map[string]string{}},
			{"old conflict->fill tgt", "OT", "OS", "", "CS", "", map[string]string{colFirstName: MergeResolutionTarget}},
			{"old conflict->fill src", "OT", "OS", "", "CS", "CS", map[string]string{colFirstName: MergeResolutionSource}},
			{"old conflict->src cleared nil", "OT", "OS", "CT", "", "CT", nil},
			{"old conflict->src cleared tgt", "OT", "OS", "CT", "", "CT", map[string]string{colFirstName: MergeResolutionTarget}},
			{"old conflict->src cleared src", "OT", "OS", "CT", "", "", map[string]string{colFirstName: MergeResolutionSource}},
			{"old fill->conflict nil", "", "OS", "CT", "CS", "CT", nil},
			{"old fill->conflict tgt", "", "OS", "CT", "CS", "CT", map[string]string{colFirstName: MergeResolutionTarget}},
			{"old fill->conflict src", "", "OS", "CT", "CS", "CS", map[string]string{colFirstName: MergeResolutionSource}},
		} {
			db := openTestDB(t)
			repo := NewActressRepository(db)
			tgt, src := models.Actress{FirstName: tc.it, LastName: "T"}, models.Actress{FirstName: tc.is, LastName: "S"}
			mustCreate(t, db, &tgt, &src)
			plan, err := repo.merger.PlanMerge(ctx, tgt.ID, src.ID, tc.res)
			require.NoError(t, err)
			require.NoError(t, db.Model(&models.Actress{}).Where("id = ?", tgt.ID).Update(colFirstName, tc.ct).Error)
			require.NoError(t, db.Model(&models.Actress{}).Where("id = ?", src.ID).Update(colFirstName, tc.cs).Error)
			res, err := repo.merger.ExecuteMerge(ctx, plan, db)
			require.NoError(t, err)
			require.Equal(t, tc.want, res.MergedActress.FirstName, tc.name)
		}
	})
	t.Run("recomputes from current target and explicit source", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewActressRepository(db)
		tgt := models.Actress{DMMID: 10, FirstName: "Old", LastName: "Target", ThumbURL: "old.jpg", Aliases: "OldA", Origin: ActressOriginScrape}
		src := models.Actress{DMMID: 20, FirstName: "Source", LastName: "Name", ThumbURL: "src.jpg", Aliases: "SrcA", Origin: ActressOriginScrape}
		mustCreate(t, db, &tgt, &src)
		plan := planMergeWhileMutating(t, db, repo, tgt.ID, src.ID, nil, func() {
			require.NoError(t, db.Model(&models.Actress{}).Where("id = ?", tgt.ID).Updates(map[string]any{"dmm_id": 30, "first_name": "Promoted", "thumb_url": "", "aliases": "PromA", "verified": true, "origin": ActressOriginUser}).Error)
		})
		res, err := repo.merger.ExecuteMerge(ctx, plan, db)
		require.NoError(t, err)
		require.Equal(t, 30, res.MergedActress.DMMID)
		require.Equal(t, "src.jpg", res.MergedActress.ThumbURL)
		require.Contains(t, res.MergedActress.Aliases, "PromA")

		db2 := openTestDB(t)
		r2 := NewActressRepository(db2)
		t2 := models.Actress{DMMID: 10, FirstName: "T", LastName: "N", ThumbURL: "t.jpg", Origin: ActressOriginScrape}
		s2 := models.Actress{DMMID: 20, FirstName: "Old", LastName: "S", ThumbURL: "old.jpg", Aliases: "OldS", Origin: ActressOriginScrape}
		mustCreate(t, db2, &t2, &s2)
		p2 := planMergeWhileMutating(t, db2, r2, t2.ID, s2.ID, map[string]string{"dmm_id": "source", "first_name": "source", "last_name": "source", "thumb_url": "source"}, func() {
			require.NoError(t, db2.Model(&models.Actress{}).Where("id = ?", s2.ID).Updates(map[string]any{"dmm_id": 40, "first_name": "Curr", "thumb_url": "curr.jpg", "aliases": "CurrS", "verified": true, "origin": ActressOriginUser}).Error)
		})
		r, err := r2.merger.ExecuteMerge(ctx, p2, db2)
		require.NoError(t, err)
		require.Equal(t, 40, r.MergedActress.DMMID)
		require.Equal(t, "curr.jpg", r.MergedActress.ThumbURL)
		require.NotContains(t, r.MergedActress.Aliases, "OldS")
	})
	t.Run("merge preserves ambiguity quarantine", func(t *testing.T) {
		for _, qTarget := range []bool{false, true} {
			db := openTestDB(t)
			actresses, movies := NewActressRepository(db), NewMovieRepository(db)
			mustCreate(t, db, &models.Actress{FirstName: "Same", LastName: "Person", Verified: true, Origin: ActressOriginUser})
			m, err := movies.Upsert(ctx, creditMovie("ma", []models.MovieCredit{{CreditedName: "Same Person", Scraped: models.Actress{DMMID: 88101, FirstName: "Same", LastName: "Person"}}}))
			require.NoError(t, err)
			qID := m.Credits[0].ActressID
			ord := models.Actress{FirstName: "Other", Origin: ActressOriginScrape}
			mustCreate(t, db, &ord)
			tgtID, srcID := ord.ID, qID
			if qTarget {
				tgtID, srcID = qID, ord.ID
			}
			res, err := actresses.Merge(ctx, tgtID, srcID, nil)
			require.NoError(t, err)
			require.False(t, res.MergedActress.Verified)
			var surv models.Actress
			require.NoError(t, db.First(&surv, tgtID).Error)
			require.True(t, surv.AmbiguityQuarantined)
		}
	})
}

func TestActressMerge_RollbacksAndCanonicalTransitions(t *testing.T) {
	ctx := context.Background()
	t.Run("execute merge failures roll back", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewActressRepository(db)
		tgt, src := models.Actress{DMMID: 610, FirstName: "T", ThumbURL: "t.jpg"}, models.Actress{DMMID: 620, FirstName: "S", ThumbURL: "s.jpg"}
		mustCreate(t, db, &tgt, &src)
		plan, _ := repo.merger.PlanMerge(ctx, tgt.ID, src.ID, nil)
		_, err := repo.merger.ExecuteMerge(canceledCtx(t), plan, db)
		require.ErrorIs(t, err, context.Canceled)
		var deleted atomic.Bool
		r1 := registerTableCallbackAt(t, db, "delete", "actresses", true, func(*gorm.DB) { deleted.Store(true) })
		r2 := registerTableCallbackAt(t, db, "query", "actresses", true, func(tx *gorm.DB) {
			if a, ok := tx.Statement.Dest.(*models.Actress); ok && a.ID == tgt.ID && deleted.Load() {
				_ = tx.AddError(errors.New("final capture fail"))
			}
		})
		_, err = repo.merger.ExecuteMerge(ctx, plan, db)
		r1()
		r2()
		require.ErrorContains(t, err, "final capture fail")
		require.EqualValues(t, 2, mustCount(t, db, &models.Actress{}))

		db2 := openTestDB(t)
		r2p := NewActressRepository(db2)
		t2, s2 := models.Actress{DMMID: 10, FirstName: "T"}, models.Actress{DMMID: 20, FirstName: "S"}
		mustCreate(t, db2, &t2, &s2)
		p2, _ := r2p.merger.PlanMerge(ctx, t2.ID, s2.ID, nil)
		injectDBError(t, db2, "query", "actresses", 3)
		_, err = r2p.merger.ExecuteMerge(ctx, p2, db2)
		require.ErrorContains(t, err, "actress by dmm_id")

		db3 := openTestDB(t)
		r3 := NewActressRepository(db3)
		mustExec(t, db3, "DROP INDEX idx_actresses_dmm_id_positive")
		t3, s3, c3 := models.Actress{DMMID: 10, FirstName: "T"}, models.Actress{DMMID: 20, FirstName: "S"}, models.Actress{DMMID: 20, FirstName: "E"}
		mustCreate(t, db3, &t3, &s3, &c3)
		p3, _ := r3.merger.PlanMerge(ctx, t3.ID, s3.ID, map[string]string{colDMMID: MergeResolutionSource})
		_, err = r3.merger.ExecuteMerge(ctx, p3, db3)
		require.ErrorIs(t, err, ErrActressMergeUniqueConstraint)

		db4 := openTestDB(t)
		r4 := NewActressRepository(db4)
		t4 := models.Actress{DMMID: 91001, FirstName: "T", Aliases: "SA"}
		s4 := models.Actress{DMMID: 91002, FirstName: "S", Aliases: "SA"}
		mustCreate(t, db4, &t4, &s4, &models.ActressAlias{AliasName: "SA", CanonicalName: "Old"})
		_, err = r4.Merge(ctx, t4.ID, s4.ID, map[string]string{"dmm_id": "target"})
		require.ErrorIs(t, err, ErrActressAliasOwnershipConflict)
	})
	t.Run("association, alias, delete, reconcile, and late merge faults", func(t *testing.T) {
		for _, stage := range []string{"movie preload", "target insert", "alias write", "source delete", "credits", "dirty", "field reconcile"} {
			db := openRollbackDB(t)
			repo := NewActressRepository(db)
			tgt := models.Actress{DMMID: 730021, FirstName: "T", Verified: true, Origin: ActressOriginUser}
			src := models.Actress{DMMID: 730022, FirstName: "S", JapaneseName: "元", Verified: true, Origin: ActressOriginUser}
			mustCreate(t, db, &tgt, &src, &models.ActressAlias{AliasName: "SA", CanonicalName: src.JapaneseName})
			m := models.Movie{ContentID: "mr", ID: "MR", Actresses: []models.Actress{src}, RenderGeneration: 7}
			mustCreate(t, db, &m)
			cr := models.MovieCredit{MovieContentID: m.ContentID, ActressID: src.ID, Origin: string(models.CreditOriginScrape)}
			mustCreate(t, db, &cr)
			mustCreate(t, db, &models.CreditCollision{CreditID: cr.ID, MovieContentID: m.ContentID, Field: models.CreditFieldCreditedName, ReportedValue: "R", Status: models.CollisionStatusOpen})
			if stage == "field reconcile" {
				mustCreate(t, db, &models.CreditCollision{CreditID: cr.ID, MovieContentID: m.ContentID, Field: models.CreditFieldReportedThumb, ReportedValue: "R2", Status: models.CollisionStatusOpen})
			}
			before := dbSnapshot(t, db)
			var err error
			switch stage {
			case "movie preload":
				rem := registerTableCallback(t, db, "query", "movies", func(tx *gorm.DB) {
					if _, ok := tx.Statement.Preloads["Actresses"]; ok {
						_ = tx.AddError(errors.New("preload fail"))
					}
				})
				_, err = repo.Merge(ctx, tgt.ID, src.ID, map[string]string{"first_name": MergeResolutionSource})
				rem()
			case "target insert":
				failTrigger(t, db, "ft_ins", "BEFORE INSERT", "movie_actresses", "target association rejected")
				_, err = repo.Merge(ctx, tgt.ID, src.ID, map[string]string{"first_name": MergeResolutionSource})
			case "alias write":
				injectDBError(t, db, "create", "actress_aliases", 1)
				_, err = repo.Merge(ctx, tgt.ID, src.ID, map[string]string{"dmm_id": "target"})
			case "source delete":
				injectDBError(t, db, "delete", "actresses", 1)
				_, err = repo.Merge(ctx, tgt.ID, src.ID, map[string]string{"dmm_id": "target"})
			case "credits":
				plan, _ := repo.merger.PlanMerge(ctx, tgt.ID, src.ID, nil)
				injectDBError(t, db, "query", "movie_credits", 1)
				_, err = repo.merger.ExecuteMerge(ctx, plan, db)
			case "dirty":
				plan, _ := repo.merger.PlanMerge(ctx, tgt.ID, src.ID, nil)
				failTrigger(t, db, "ft_dir", "BEFORE UPDATE", "movies")
				_, err = repo.merger.ExecuteMerge(ctx, plan, db)
			case "field reconcile":
				plan, _ := repo.merger.PlanMerge(ctx, tgt.ID, src.ID, nil)
				injectDBError(t, db, "update", "credit_collisions", 2)
				_, err = repo.merger.ExecuteMerge(ctx, plan, db)
			}
			require.Error(t, err, stage)
			require.Equal(t, before, dbSnapshot(t, db), stage)
		}
		db := openTestDB(t)
		require.NoError(t, db.Exec("PRAGMA foreign_keys = OFF").Error)
		tgt, other := models.Actress{FirstName: "T", DMMID: 73101}, models.Actress{FirstName: "O", DMMID: 73102}
		mustCreate(t, db, &tgt, &other, &models.Movie{ContentID: "m-orph", ID: "m-orph"})
		mustExec(t, db, "INSERT INTO movie_actresses (movie_content_id, actress_id) VALUES ('m-orph', ?), ('m-orph', 999999)", other.ID)
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
			n, e := moveMovieAssociations(tx, 999999, tgt.ID)
			require.Zero(t, n)
			return e
		}))
		db2 := openTestDB(t)
		r2 := NewActressRepository(db2)
		ver := models.Actress{FirstName: "Same", LastName: "Person", Verified: true, Origin: ActressOriginUser}
		mustCreate(t, db2, &ver)
		m, _ := NewMovieRepository(db2).Upsert(ctx, creditMovie("mpf", []models.MovieCredit{{CreditedName: "Same Person", Scraped: models.Actress{DMMID: 88104, FirstName: "Same", LastName: "Person"}}}))
		plan, _ := r2.merger.PlanMerge(ctx, m.Credits[0].ActressID, ver.ID, nil)
		failTrigger(t, db2, "fmp", "BEFORE INSERT", "movie_actresses", "projection failure")
		_, err := r2.merger.ExecuteMerge(ctx, plan, db2)
		require.ErrorContains(t, err, "projection failure")
	})
	t.Run("quarantine finalization rollbacks", func(t *testing.T) {
		for _, op := range []string{"movie", "update", "rename", "delete", "merge", "resolve", "service", "reload"} {
			db, svc, _, col := collisionFixture(t)
			if op == "reload" {
				registerTableCallbackAt(t, db, "query", "actresses", true, func(tx *gorm.DB) {
					if strings.Contains(tx.Statement.SQL.String(), "WHERE `actresses`.`id` = ?") {
						_ = tx.AddError(errors.New("resolved reload fault"))
					}
				})
				_, _, err := ResolveActressIdentityTx(db.DB, &models.Actress{DMMID: 820002, JapaneseName: "R"})
				require.ErrorContains(t, err, "resolved reload fault")
				continue
			}
			a := models.Actress{FirstName: "Before", Verified: true, Origin: ActressOriginUser}
			s := models.Actress{FirstName: "Source", Verified: true, Origin: ActressOriginUser}
			mustCreate(t, db, &a, &s)
			failNextQuarantineRecompute(t, db)
			repo := NewActressRepository(db)
			var err error
			switch op {
			case "movie":
				_, err = NewMovieRepository(db).Upsert(ctx, &models.Movie{ContentID: "fqr", ID: "fqr", Title: "After"})
			case "update":
				a.FirstName = "After"
				err = repo.Update(ctx, &a)
			case "rename":
				err = repo.RenameNameFields(ctx, a.ID, "", "", "After")
			case "delete":
				err = repo.Delete(ctx, a.ID)
			case "merge":
				_, err = repo.merger.Merge(ctx, a.ID, s.ID, nil, db)
			case "resolve":
				_, _, err = ResolveActressIdentityTx(db.DB, &models.Actress{DMMID: 820001, JapaneseName: "R"})
			case "service":
				_, err = svc.Resolve(ctx, col.ID, models.CollisionResolutionKeepIdentity, 0)
			}
			require.ErrorContains(t, err, "quarantine recompute fault", op)
		}
	})
	t.Run("translation reconciliation, rename, and retarget faults", func(t *testing.T) {
		require.Empty(t, actressCanonicalTranslationKey(nil))
		require.Empty(t, actressCanonicalTranslationKey(&models.Actress{}))
		require.Equal(t, actressCanonicalTranslationKey(&models.Actress{FirstName: " Ｔ ", LastName: "P", JapaneseName: "人"}), actressCanonicalTranslationKey(&models.Actress{FirstName: "t", LastName: " p ", JapaneseName: "人"}))
		for _, tc := range []struct {
			tl, sl, op string
			occ        int
		}{{" EN ", "ja", "update", 1}, {"en", "ja", "query", 2}, {"en", " JA ", "update", 1}} {
			db := openTestDB(t)
			t1, s1 := models.Actress{FirstName: "Same"}, models.Actress{FirstName: "Same"}
			mustCreate(t, db, &t1, &s1)
			mustCreate(t, db, &models.ActressTranslation{ActressID: t1.ID, Language: tc.tl}, &models.ActressTranslation{ActressID: s1.ID, Language: tc.sl})
			injectDBError(t, db, tc.op, "actress_translations", tc.occ)
			require.Error(t, reconcileMergedActressTranslationsTx(db.DB, t1.ID, s1.ID, "same", "same", "same"))
		}
		dbOv := openTestDB(t)
		to, so := models.Actress{FirstName: "Same"}, models.Actress{FirstName: "Same"}
		mustCreate(t, dbOv, &to, &so)
		mustCreate(t, dbOv, &models.ActressTranslation{ActressID: to.ID, Language: "EN", DisplayName: "t", SourceName: "pt"}, &models.ActressTranslation{ActressID: so.ID, Language: " en ", DisplayName: "s", SourceName: "ps"})
		require.NoError(t, reconcileMergedActressTranslationsTx(dbOv.DB, to.ID, so.ID, "same", "same", "same"))
		var trs []models.ActressTranslation
		require.NoError(t, dbOv.Find(&trs).Error)
		require.Len(t, trs, 1)
		require.Equal(t, "en", trs[0].Language)
		for _, mixed := range []bool{false, true} {
			db := openTestDB(t)
			if mixed {
				injectDBError(t, db, "delete", "actress_translations", 1)
				require.Error(t, reconcileMergedActressTranslationsTx(db.DB, 1, 2, "t", "s", "m"))
			} else {
				a, b := models.Actress{FirstName: "Same"}, models.Actress{FirstName: "Same"}
				mustCreate(t, db, &a, &b)
				mustCreate(t, db, &models.ActressTranslation{ActressID: a.ID, Language: "en"}, &models.ActressTranslation{ActressID: b.ID, Language: "en"})
				injectDBError(t, db, "delete", "actress_translations", 1)
				require.Error(t, reconcileMergedActressTranslationsTx(db.DB, a.ID, b.ID, "same", "same", "same"))
			}
		}
		closed := openTestDB(t)
		require.NoError(t, closed.Close())
		require.Error(t, saveMergedActressTx(closed.DB, &models.Actress{ID: 1}, &models.Actress{ID: 1}))

		for _, name := range []string{"update", "rename", "promote", "import", "canonical"} {
			db := openTestDB(t)
			repo := NewActressRepository(db)
			a := models.Actress{DMMID: 991991, FirstName: "Before", Origin: ActressOriginScrape}
			if name == "update" || name == "rename" || name == "canonical" {
				a.Verified, a.Origin = true, ActressOriginUser
			}
			mustCreate(t, db, &a)
			mustCreate(t, db, &models.ActressTranslation{ActressID: a.ID, Language: "en"})
			injectDBError(t, db, "delete", "actress_translations", 1)
			var err error
			switch name {
			case "update":
				a.FirstName = "After"
				err = repo.Update(ctx, &a)
			case "rename":
				err = repo.RenameNameFields(ctx, a.ID, "After", "", "")
			case "promote":
				err = repo.PromoteCandidate(ctx, a.ID, "After", "", "", "")
			case "import":
				err = repo.ImportUpsert(ctx, &models.Actress{DMMID: a.DMMID, FirstName: "After"})
			case "canonical":
				err = repo.UpdateCanonicalFields(ctx, a.ID, "After", "", "", "")
			}
			require.Error(t, err, name)
		}

		for _, tc := range []struct{ op, tbl string }{{"update", "actress_aliases"}, {"update", "credit_collisions"}, {"update", "actresses"}} {
			db := openTestDB(t)
			a := models.Actress{FirstName: "Truth", LastName: "Orig", Verified: true, Origin: ActressOriginUser}
			m := models.Movie{ContentID: "ri", ID: "ri", RenderGeneration: 7}
			mustCreate(t, db, &a, &m, &models.ActressAlias{AliasName: "AA", CanonicalName: a.FullName()})
			cr := models.MovieCredit{MovieContentID: m.ContentID, ActressID: a.ID, CreditedName: "P"}
			mustCreate(t, db, &cr)
			mustCreate(t, db, &models.CreditCollision{CreditID: cr.ID, MovieContentID: m.ContentID, Field: models.CreditFieldCreditedName, ReportedValue: "RP", CanonicalValue: a.FullName(), Status: models.CollisionStatusOpen})
			injectDBError(t, db, tc.op, tc.tbl, 1)
			require.Error(t, NewActressRepository(db).RenameNameFields(ctx, a.ID, "P", "R", ""))
		}
		dbN := openTestDB(t)
		require.Nil(t, canonicalActressRepresentations(nil))
		require.NoError(t, transitionActressCanonicalNamesTx(dbN.DB, 1, nil))
		require.Error(t, transitionActressCanonicalNamesTx(dbN.DB, 999999, &models.Actress{FirstName: "B"}))
		unnamed := models.Actress{Origin: ActressOriginScrape}
		mustCreate(t, dbN, &unnamed)
		require.NoError(t, transitionActressCanonicalNamesTx(dbN.DB, unnamed.ID, &models.Actress{FirstName: "B"}))
		cur := models.Actress{FirstName: "After", JapaneseName: "新名", Verified: true, Origin: ActressOriginImport}
		mustCreate(t, dbN, &cur, &models.ActressAlias{AliasName: "旧名", CanonicalName: "Name Before"})
		mustExec(t, dbN, "CREATE TRIGGER fail_oa BEFORE UPDATE ON actress_aliases WHEN OLD.alias_name = '旧名' BEGIN SELECT RAISE(ABORT, 'fail'); END")
		require.Error(t, transitionActressCanonicalNamesTx(dbN.DB, cur.ID, &models.Actress{FirstName: "Before", LastName: "Name", JapaneseName: "旧名"}))
		require.NoError(t, refreshIdentitySnapshotCreditsTx(dbN.DB, 1, nil, "F", "L", ""))
		require.NoError(t, refreshIdentitySnapshotCreditsTx(dbN.DB, 1, &models.Actress{ThumbURL: "u"}, "F", "L", ""))
		require.NoError(t, refreshIdentitySnapshotCreditsTx(dbN.DB, 1, &models.Actress{FirstName: "O", LastName: "N"}, "", "", ""))

		dbSR := openTestDB(t)
		idA := models.Actress{FirstName: "Boom", LastName: "Case", Verified: true, Origin: ActressOriginUser}
		mustCreate(t, dbSR, &idA)
		mustCreate(t, dbSR, &models.MovieCredit{MovieContentID: "bm", ActressID: idA.ID, CreditedName: "Case Boom", Origin: string(models.CreditOriginUser)})
		failTrigger(t, dbSR, "fcu", "BEFORE UPDATE", "movie_credits", "boom")
		require.ErrorContains(t, NewActressRepository(dbSR).RenameIdentityFields(ctx, idA.ID, "New", "Boom", "", ""), "identity snapshot credits")

		dbH := openTestDB(t)
		f1, f2 := models.Actress{DMMID: 88001, JapaneseName: "Shared", Verified: true, Origin: ActressOriginUser}, models.Actress{DMMID: 88002, JapaneseName: "Shared", Verified: true, Origin: ActressOriginUser}
		mustCreate(t, dbH, &f1, &f2, &models.ActressAlias{AliasName: "S2", CanonicalName: "Shared"})
		require.ErrorIs(t, NewActressRepository(dbH).RenameNameFields(ctx, f1.ID, "", "", "Renamed"), ErrActressAliasOwnershipConflict)
		require.ErrorIs(t, retargetProvenCanonicalAliasesDeferredTx(dbH.DB, 0, 0, "A", "B", map[string]struct{}{}), ErrActressAliasOwnershipConflict)
		require.ErrorIs(t, transitionActressCanonicalNamesForMergeTx(dbH.DB, f1.ID, f1.ID+1, &models.Actress{ID: f1.ID + 99, JapaneseName: "Old"}), ErrActressAliasOwnershipConflict)
		dbSelf := openTestDB(t)
		sa := models.Actress{JapaneseName: "Old Stage", Verified: true, Origin: ActressOriginUser}
		mustCreate(t, dbSelf, &sa, &models.ActressAlias{AliasName: "New Stage", CanonicalName: "Old Stage"})
		failTrigger(t, dbSelf, "fsa", "BEFORE DELETE", "actress_aliases", "delete blocked")
		require.ErrorContains(t, retargetProvenCanonicalAliasesDeferredTx(dbSelf.DB, sa.ID, sa.ID, "Old Stage", "New Stage", map[string]struct{}{models.NormalizeActressNameKey("Old Stage"): {}}), "delete blocked")
		dbQ := openTestDB(t)
		ow := models.Actress{JapaneseName: "Old Owner", Verified: true, Origin: ActressOriginUser}
		mustCreate(t, dbQ, &ow, &models.ActressAlias{AliasName: "Old Alias", CanonicalName: ow.JapaneseName})
		injectDBError(t, dbQ, "query", "actresses", 1)
		require.ErrorContains(t, retargetProvenCanonicalAliasesDeferredTx(dbQ.DB, ow.ID, ow.ID, ow.JapaneseName, "New", map[string]struct{}{models.NormalizeActressNameKey(ow.JapaneseName): {}}), "verify unique actress alias owner")
		_ = fmt.Sprintf
		dbT := openTestDB(t)
		require.Error(t, NewActressRepository(dbT).RenameNameFields(ctx, 999999, "N", "N", ""))
	})
	t.Run("restored merge and actress repo branches", func(t *testing.T) {
		r := NewActressRepository(openTestDB(t))
		_, _, err := r.merger.loadPair(ctx, 0, 1)
		require.ErrorIs(t, err, ErrActressMergeInvalidID)
		_, _, err = r.merger.loadPair(ctx, 5, 5)
		require.ErrorIs(t, err, ErrActressMergeSameID)
		_, err = r.PreviewMerge(ctx, 1, 99999)
		require.Error(t, err)
		_, err = r.Merge(ctx, 0, 1, nil)
		require.Error(t, err)

		for _, tc := range []struct {
			name    string
			run     func(t *testing.T, db *DB) error
			wantErr error
		}{
			{"col_drop", func(t *testing.T, db *DB) error {
				rp := NewActressRepository(db)
				a, b := models.Actress{FirstName: "T", Verified: true}, models.Actress{FirstName: "S", Verified: true}
				mustCreate(t, db, &a, &b)
				p, _ := rp.merger.PlanMerge(ctx, a.ID, b.ID, nil)
				dropTable(t, db, "credit_collisions")
				_, e := rp.merger.ExecuteMerge(ctx, p, db)
				return e
			}, nil},
			{"alias_drop", func(t *testing.T, db *DB) error {
				rp := NewActressRepository(db)
				a, b := models.Actress{FirstName: "O", JapaneseName: "旧", Verified: true}, models.Actress{FirstName: "N", JapaneseName: "新", Verified: true}
				mustCreate(t, db, &a, &b, &models.ActressAlias{AliasName: "LA", CanonicalName: "旧"})
				p, _ := rp.merger.PlanMerge(ctx, a.ID, b.ID, map[string]string{"japanese_name": "source"})
				dropTable(t, db, "actress_aliases")
				_, e := rp.merger.ExecuteMerge(ctx, p, db)
				return e
			}, nil},
			{"src_drop", func(t *testing.T, db *DB) error {
				rp := NewActressRepository(db)
				a, b := models.Actress{FirstName: "T", Verified: true}, models.Actress{FirstName: "S", Verified: true}
				mustCreate(t, db, &a, &b)
				p, _ := rp.merger.PlanMerge(ctx, a.ID, b.ID, nil)
				dropTable(t, db, "actresses")
				_, e := rp.merger.ExecuteMerge(ctx, p, db)
				return e
			}, nil},
			{"tgt_missing", func(t *testing.T, db *DB) error {
				rp := NewActressRepository(db)
				a, b := models.Actress{DMMID: 11001, FirstName: "T", Verified: true}, models.Actress{DMMID: 11002, FirstName: "S", Verified: true}
				mustCreate(t, db, &a, &b)
				p, _ := rp.merger.PlanMerge(ctx, a.ID, b.ID, map[string]string{"dmm_id": "source"})
				p.TargetID = 999999
				_, e := rp.merger.ExecuteMerge(ctx, p, db)
				return e
			}, nil},
			{"dup_key_upd", func(t *testing.T, db *DB) error {
				rp := NewActressRepository(db)
				a, b := models.Actress{FirstName: "T", Verified: true}, models.Actress{FirstName: "S", Verified: true}
				mustCreate(t, db, &a, &b)
				p, _ := rp.merger.PlanMerge(ctx, a.ID, b.ID, nil)
				injectTableError(t, db, "update", "actresses", gorm.ErrDuplicatedKey)
				_, e := rp.merger.ExecuteMerge(ctx, p, db)
				return e
			}, ErrActressMergeUniqueConstraint},
			{"gen_upd_err", func(t *testing.T, db *DB) error {
				rp := NewActressRepository(db)
				a, b := models.Actress{FirstName: "T", Verified: true}, models.Actress{FirstName: "S", Verified: true}
				mustCreate(t, db, &a, &b)
				p, _ := rp.merger.PlanMerge(ctx, a.ID, b.ID, nil)
				injectDBError(t, db, "update", "actresses", 1)
				_, e := rp.merger.ExecuteMerge(ctx, p, db)
				return e
			}, nil},
			{"dmm_swap_temp", func(t *testing.T, db *DB) error {
				rp := NewActressRepository(db)
				a, b := models.Actress{DMMID: 30081, JapaneseName: "T"}, models.Actress{DMMID: 30082, JapaneseName: "S"}
				mustCreate(t, db, &a, &b)
				p, _ := rp.merger.PlanMerge(ctx, a.ID, b.ID, map[string]string{"dmm_id": "source"})
				injectTableErrorOnce(t, db, "update", "actresses", gorm.ErrDuplicatedKey)
				_, e := rp.merger.ExecuteMerge(ctx, p, db)
				return e
			}, nil},
			{"move_assoc_drop", func(t *testing.T, db *DB) error {
				rp := NewActressRepository(db)
				a, b := models.Actress{DMMID: 10101, JapaneseName: "T"}, models.Actress{DMMID: 10102, JapaneseName: "S"}
				mustCreate(t, db, &a, &b)
				_, _ = NewMovieRepository(db).Upsert(ctx, &models.Movie{ContentID: "me", ID: "ME", Actresses: []models.Actress{{DMMID: 10102}}})
				p, _ := rp.merger.PlanMerge(ctx, a.ID, b.ID, nil)
				dropTable(t, db, "movie_actresses")
				_, e := rp.merger.ExecuteMerge(ctx, p, db)
				return e
			}, nil},
			{"sup_with_dup", func(t *testing.T, db *DB) error {
				a, b := models.Actress{FirstName: "T", Verified: true}, models.Actress{FirstName: "S", Verified: true}
				mustCreate(t, db, &a, &b)
				mustCreate(t, db, &models.MovieCredit{MovieContentID: "sd", ActressID: a.ID, Origin: "scrape"}, &models.MovieCredit{MovieContentID: "sd", ActressID: b.ID, Origin: "scrape", Suppressed: true})
				dropTable(t, db, "movie_actresses")
				return moveCredits(db.DB, b.ID, a.ID, "", "", "")
			}, nil},
			{"sup_only", func(t *testing.T, db *DB) error {
				a, b := models.Actress{FirstName: "T", Verified: true}, models.Actress{FirstName: "S", Verified: true}
				mustCreate(t, db, &a, &b)
				mustCreate(t, db, &models.MovieCredit{MovieContentID: "so", ActressID: b.ID, Origin: "scrape", Suppressed: true})
				dropTable(t, db, "movie_actresses")
				return moveCredits(db.DB, b.ID, a.ID, "", "", "")
			}, nil},
			{"move_credits_del_err", func(t *testing.T, db *DB) error {
				a, b := models.Actress{FirstName: "T", Verified: true}, models.Actress{FirstName: "S", Verified: true}
				mustCreate(t, db, &a, &b)
				mustCreate(t, db, &models.MovieCredit{MovieContentID: "dc", ActressID: a.ID, Origin: "scrape"}, &models.MovieCredit{MovieContentID: "dc", ActressID: b.ID, Origin: "scrape"})
				injectDBError(t, db, "delete", "movie_credits", 1)
				return moveCredits(db.DB, b.ID, a.ID, "", "", "")
			}, nil},
			{"move_credits_upd_err", func(t *testing.T, db *DB) error {
				a, b := models.Actress{FirstName: "T", Verified: true}, models.Actress{FirstName: "S", Verified: true}
				mustCreate(t, db, &a, &b)
				mustCreate(t, db, &models.MovieCredit{MovieContentID: "uc", ActressID: b.ID, Origin: "scrape"})
				injectDBError(t, db, "update", "movie_credits", 1)
				return moveCredits(db.DB, b.ID, a.ID, "", "", "")
			}, nil},
			{"move_assoc_pluck_drop", func(t *testing.T, db *DB) error {
				a, b := models.Actress{DMMID: 10001}, models.Actress{DMMID: 10002}
				mustCreate(t, db, &a, &b)
				dropTable(t, db, "movie_actresses")
				return db.Transaction(func(tx *gorm.DB) error { _, e := moveMovieAssociations(tx, a.ID, b.ID); return e })
			}, nil},
			{"invalid_res", func(t *testing.T, db *DB) error {
				rp := NewActressRepository(db)
				a, b := models.Actress{DMMID: 10061, FirstName: "T"}, models.Actress{DMMID: 10062, FirstName: "S"}
				mustCreate(t, db, &a, &b)
				_, e := rp.Merge(ctx, a.ID, b.ID, map[string]string{"first_name": "bad"})
				return e
			}, nil},
			{"preview_src_missing", func(t *testing.T, db *DB) error {
				rp := NewActressRepository(db)
				a := models.Actress{DMMID: 30002}
				mustCreate(t, db, &a)
				_, e := rp.PreviewMerge(ctx, a.ID, 99999)
				return e
			}, nil},
			{"merge_zero_id", func(t *testing.T, db *DB) error {
				_, e := NewActressRepository(db).Merge(ctx, 0, 1, nil)
				return e
			}, nil},
			{"upd_uniq_dmm", func(t *testing.T, db *DB) error {
				rp := NewActressRepository(db)
				a, b := models.Actress{DMMID: 30041}, models.Actress{DMMID: 30042}
				mustCreate(t, db, &a, &b)
				return rp.Update(ctx, &models.Actress{ID: b.ID, DMMID: 30041})
			}, nil},
			{"preview_conflict_and_bystander", func(t *testing.T, db *DB) error {
				rp := NewActressRepository(db)
				a := models.Actress{DMMID: 1, FirstName: "A", Verified: true}
				b := models.Actress{DMMID: 2, FirstName: "B", Verified: true}
				c := models.Actress{FirstName: "O", Verified: true}
				mustCreate(t, db, &a, &b, &c)
				mustCreate(t, db, &models.Movie{ContentID: "bm", ID: "BM", Actresses: []models.Actress{b, c}})
				_, e := rp.Merge(ctx, a.ID, b.ID, map[string]string{"dmm_id": "target", "first_name": "target"})
				require.NoError(t, e)
				return errors.New("ok")
			}, nil},
			{"promote_alias_err", func(t *testing.T, db *DB) error {
				c := models.Actress{FirstName: "Old", LastName: "S", Origin: ActressOriginScrape}
				mustCreate(t, db, &c)
				injectDBError(t, db, "create", "actress_aliases", 1)
				return NewActressRepository(db).PromoteCandidate(ctx, c.ID, "New", "C", "", "")
			}, nil},
			{"promote_missing", func(t *testing.T, db *DB) error {
				return NewActressRepository(db).PromoteCandidate(ctx, 999999, "F", "L", "", "")
			}, nil},
			{"find_ver_dmm_missing", func(t *testing.T, db *DB) error {
				_, e := NewActressRepository(db).FindVerifiedByDMMID(ctx, 99999)
				return e
			}, nil},
			{"find_ver_alias_err", func(t *testing.T, db *DB) error {
				mustCreate(t, db, &models.ActressAlias{AliasName: "al", CanonicalName: "cn"})
				injectDBError(t, db, "query", "actresses", 1)
				_, e := NewActressRepository(db).FindVerifiedByAlias(ctx, "al")
				return e
			}, nil},
			{"find_ver_alias_missing", func(t *testing.T, db *DB) error {
				_, e := NewActressRepository(db).FindVerifiedByAlias(ctx, "no")
				return e
			}, nil},
			{"import_create_err", func(t *testing.T, db *DB) error {
				injectDBError(t, db, "create", "actresses", 1)
				return NewActressRepository(db).ImportUpsert(ctx, &models.Actress{DMMID: 99111, FirstName: "n"})
			}, nil},
			{"move_credits_dup_collision", func(t *testing.T, db *DB) error {
				a, b := models.Actress{FirstName: "T", Verified: true}, models.Actress{FirstName: "S", Verified: true}
				mustCreate(t, db, &a, &b)
				c1, c2 := models.MovieCredit{MovieContentID: "mc", ActressID: a.ID}, models.MovieCredit{MovieContentID: "mc", ActressID: b.ID}
				mustCreate(t, db, &c1, &c2)
				mustCreate(t, db, &models.CreditCollision{CreditID: c2.ID, MovieContentID: "mc", Field: models.CreditFieldCreditedName, ReportedValue: "x", Status: models.CollisionStatusOpen})
				injectDBError(t, db, "query", "credit_collisions", 1)
				return moveCredits(db.DB, b.ID, a.ID, "", "", "")
			}, nil},
		} {
			t.Run(tc.name, func(t *testing.T) {
				err := tc.run(t, openTestDB(t))
				if tc.wantErr != nil {
					require.ErrorIs(t, err, tc.wantErr)
				} else {
					require.Error(t, err)
				}
			})
		}
		_, err = NewActressRepository(openTestDB(t)).ListCandidates(ctx, 10, 5)
		require.NoError(t, err)
		dbC := openTestDB(t)
		tA := models.Actress{FirstName: "T", Verified: true}
		sA := models.Actress{FirstName: "S", Verified: true}
		mustCreate(t, dbC, &tA, &sA)
		_, err = NewActressRepository(dbC).MergeWithOptions(ctx, tA.ID, sA.ID, ActressMergeOptions{Policy: "bad"})
		require.Error(t, err)
		dbAL := openTestDB(t)
		mustCreate(t, dbAL, &models.ActressAlias{AliasName: "al", CanonicalName: "cn"})
		injectDBError(t, dbAL, "query", "actresses", 1)
		_, err = findVerifiedByAliasTx(dbAL.DB, "al", "", "")
		require.Error(t, err)

		dbMA := openTestDB(t)
		tMA, sMA := models.Actress{FirstName: "T", Verified: true}, models.Actress{FirstName: "S", Verified: true}
		mustCreate(t, dbMA, &tMA, &sMA)
		mustCreate(t, dbMA, &models.Movie{ContentID: "ma-both", ID: "ma-both", Actresses: []models.Actress{tMA, sMA}})
		_, err = NewActressRepository(dbMA).MergeWithOptions(ctx, tMA.ID, sMA.ID, ActressMergeOptions{Policy: MergePolicyPreserveTarget})
		require.NoError(t, err)
		for _, occ := range []int{1, 2} {
			dbQ := openTestDB(t)
			tQ, sQ := models.Actress{FirstName: "T", Verified: true}, models.Actress{FirstName: "S", Verified: true}
			mustCreate(t, dbQ, &tQ, &sQ)
			mustCreate(t, dbQ, &models.Movie{ContentID: "mq", ID: "mq", Actresses: []models.Actress{sQ}})
			injectDBError(t, dbQ, "query", "movies", occ)
			require.Error(t, dbQ.Transaction(func(tx *gorm.DB) error { _, e := moveMovieAssociations(tx, sQ.ID, tQ.ID); return e }))
		}
		dbMC := openTestDB(t)
		tMC, sMC := models.Actress{FirstName: "T", Verified: true}, models.Actress{FirstName: "S", Verified: true}
		mustCreate(t, dbMC, &tMC, &sMC)
		mustCreate(t, dbMC, &models.MovieCredit{MovieContentID: "mc", ActressID: sMC.ID})
		injectDBError(t, dbMC, "query", "movie_credits", 2)
		require.Error(t, moveCredits(dbMC.DB, sMC.ID, tMC.ID, "", "", ""))
		dbME := openTestDB(t)
		tME, sME := models.Actress{FirstName: "T", Verified: true}, models.Actress{FirstName: "S", Verified: true}
		mustCreate(t, dbME, &tME, &sME)
		mustCreate(t, dbME, &models.MovieCredit{MovieContentID: "me", ActressID: sME.ID})
		pME, _ := NewActressRepository(dbME).merger.PlanMerge(ctx, tME.ID, sME.ID, nil)
		injectDBError(t, dbME, "update", "movie_credits", 1)
		_, err = NewActressRepository(dbME).merger.ExecuteMerge(ctx, pME, dbME)
		require.Error(t, err)
		dbPM := openTestDB(t)
		tPM, sPM := models.Actress{FirstName: "Alpha", Verified: true}, models.Actress{FirstName: "Beta", Verified: true}
		mustCreate(t, dbPM, &tPM, &sPM)
		_, err = NewActressRepository(dbPM).PreviewMergeWithOptions(ctx, tPM.ID, sPM.ID, ActressMergeOptions{Policy: MergePolicyPreserveTarget})
		require.NoError(t, err)
		_, err = NewActressRepository(dbPM).FindVerifiedByDMMID(ctx, 0)
		require.ErrorIs(t, err, ErrNotFound)
		_, err = NewActressRepository(dbPM).List(ctx, 10, 5)
		require.NoError(t, err)
	})
}
