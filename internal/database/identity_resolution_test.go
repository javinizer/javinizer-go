package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestIdentityResolution_HierarchyAliasesAndGuards(t *testing.T) {
	ctx := context.Background()
	t.Run("alias and dmm hierarchy", func(t *testing.T) {
		db := openTestDB(t)
		a := models.Actress{DMMID: 321, FirstName: "Truth", LastName: "Original", JapaneseName: "本名", Verified: true}
		mustCreate(t, db, &a, &models.ActressAlias{AliasName: "Alias Name", CanonicalName: "Original Truth"}, &models.ActressAlias{AliasName: "別名", CanonicalName: "本名"}, &models.ActressAlias{AliasName: "Empty Name", CanonicalName: ""})
		for _, s := range []models.Actress{{FirstName: "Name", LastName: "Alias"}, {JapaneseName: "別名"}, {DMMID: 321, JapaneseName: "Wrong"}, {FirstName: "Truth", LastName: "Original"}} {
			found, out, err := ResolveActressIdentityTx(db.DB, &s)
			require.NoError(t, err)
			require.Equal(t, ResolutionMatched, out)
			require.Equal(t, a.ID, found.ID)
		}
		cand := models.Actress{DMMID: 654, FirstName: "Cand"}
		mustCreate(t, db, &cand)
		f, out, err := ResolveActressIdentityTx(db.DB, &models.Actress{DMMID: 654})
		require.NoError(t, err)
		require.Equal(t, ResolutionCandidateLinked, out)
		require.Equal(t, cand.ID, f.ID)
		mustCreate(t, db, &models.Actress{FirstName: "Other", JapaneseName: "本名", Verified: true})
		f, out, err = ResolveActressIdentityTx(db.DB, &models.Actress{JapaneseName: "別名"})
		require.NoError(t, err)
		require.Equal(t, ResolutionAmbiguous, out)
		rep, again, err := ResolveActressIdentityTx(db.DB, &models.Actress{JapaneseName: "別名"})
		require.NoError(t, err)
		require.Equal(t, out, again)
		require.Equal(t, f.ID, rep.ID)
		empty, err := findVerifiedByAliasTx(db.DB, "", "Name", "Empty")
		require.NoError(t, err)
		require.Empty(t, empty)
		_, _, err = ResolveActressIdentityTx(db.DB, nil)
		require.Error(t, err)
		require.Empty(t, actressNameKey(nil))
		require.Empty(t, actressNameKey(&models.Actress{}))
		for _, err := range []error{
			func() error { _, e := findVerifiedByDMMIDTx(db.DB, 0); return e }(),
			func() error { _, e := findCandidateByNameEvidenceTx(db.DB, &models.Actress{}); return e }(),
			func() error { _, e := findCandidateByDMMIDTx(db.DB, 0); return e }(),
			func() error { _, e := resolveAmbiguousCandidateTx(db.DB, &models.Actress{}, ""); return e }(),
		} {
			require.Error(t, err)
		}
		for _, s := range []models.Actress{{FirstName: "Firstonly"}, {LastName: "Lastonly"}} {
			db2 := openTestDB(t)
			s.Verified, s.Origin = true, ActressOriginUser
			mustCreate(t, db2, &s)
			got, o, err := ResolveActressIdentityTx(db2.DB, &models.Actress{FirstName: s.FirstName, LastName: s.LastName})
			require.NoError(t, err)
			require.Equal(t, ResolutionMatched, o)
			require.Equal(t, s.ID, got.ID)
		}
	})
	t.Run("swapped order, exact alias order, and legacy native ambiguity", func(t *testing.T) {
		db := openTestDB(t)
		only := models.Actress{FirstName: "Li", LastName: "Na", Verified: true, Origin: ActressOriginUser}
		mustCreate(t, db, &only)
		saved, err := NewMovieRepository(db).UpsertWithTranslations(ctx, creditMovie("swp", []models.MovieCredit{{CreditedName: "Li Na", Scraped: models.Actress{FirstName: "Na", LastName: "Li"}}}), nil, nil)
		require.NoError(t, err)
		assert.Equal(t, only.ID, saved.Credits[0].ActressID)

		db2 := openTestDB(t)
		ex, sw := models.Actress{FirstName: "Li", LastName: "Na", Verified: true, Origin: ActressOriginUser}, models.Actress{FirstName: "Na", LastName: "Li", Verified: true, Origin: ActressOriginUser}
		mustCreate(t, db2, &ex, &sw, &models.ActressAlias{AliasName: "Na Li", CanonicalName: "Na Li"})
		matches, err := findVerifiedByAliasTx(db2.DB, "", "Li", "Na")
		require.NoError(t, err)
		require.Len(t, matches, 1)
		assert.Equal(t, ex.ID, matches[0].ID)

		db3 := openTestDB(t)
		leg := models.Actress{FirstName: "依本しおり", AmbiguityQuarantined: true, Origin: ActressOriginScrape}
		mustCreate(t, db3, &leg)
		_, _, err = ResolveActressIdentityTx(db3.DB, &models.Actress{JapaneseName: "依本しおり"})
		require.ErrorIs(t, err, ErrActressCandidateAmbiguous)

		db4 := openTestDB(t)
		mustCreate(t, db4, &models.Actress{FirstName: "依本しおり", Verified: true, Origin: ActressOriginUser}, &models.Actress{JapaneseName: "依本しおり", Verified: true, Origin: ActressOriginUser})
		for i := 0; i < 2; i++ {
			sv, err := creditUpserter(db4).Upsert(ctx, creditMovie("lna", []models.MovieCredit{{CreditedJapaneseName: "依本しおり", Source: "javlibrary", Scraped: models.Actress{JapaneseName: "依本しおり"}}}))
			require.NoError(t, err)
			require.Len(t, sv.Credits, 1)
			require.EqualValues(t, 1, mustCount(t, db4, &models.CreditCollision{}, "credit_id = ? AND status = ?", sv.Credits[0].ID, models.CollisionStatusOpen))
		}
	})
	t.Run("database errors and ambiguous marker transitions", func(t *testing.T) {
		db := openTestDB(t)
		tx := db.WithContext(canceledCtx(t))
		for _, a := range []models.Actress{{DMMID: 1}, {JapaneseName: "名前"}, {FirstName: "Only"}, {}} {
			_, _, err := ResolveActressIdentityTx(tx, &a)
			require.Error(t, err)
		}
		for _, err := range []error{
			func() error { _, e := findVerifiedByNameTx(tx, "名前", "", ""); return e }(),
			func() error { _, e := findCandidateByNameEvidenceTx(tx, &models.Actress{JapaneseName: "k"}); return e }(),
			func() error {
				_, e := resolveAmbiguousCandidateTx(tx, &models.Actress{JapaneseName: "k"}, "k")
				return e
			}(),
			func() error { _, e := resolveAmbiguousCandidateTx(tx, &models.Actress{DMMID: 42}, "k"); return e }(),
			func() error { _, e := createCandidateTx(tx, &models.Actress{}, ""); return e }(),
			func() error {
				_, _, e := quarantinePositiveDMMNameMatchTx(tx, &models.Actress{DMMID: 444, FirstName: "F"})
				return e
			}(),
		} {
			require.Error(t, err)
		}
		dbD := openTestDB(t)
		injectDBError(t, dbD, "query", "actresses", 1)
		_, out, err := resolveActressIdentityDeferredTx(dbD.DB, &models.Actress{DMMID: 777000}, nil)
		require.Equal(t, ResolutionMatched, out)
		require.ErrorContains(t, err, "resolve dmm")
		dbM := openTestDB(t)
		mustCreate(t, dbM, &models.Actress{DMMID: 801, Origin: ActressOriginScrape})
		res, err := resolveAmbiguousCandidateTx(dbM.DB, &models.Actress{DMMID: 801}, "u")
		require.NoError(t, err)
		require.True(t, res.AmbiguityQuarantined)
		dbMF := openTestDB(t)
		mustCreate(t, dbMF, &models.Actress{DMMID: 803, Origin: ActressOriginScrape})
		injectDBError(t, dbMF, "update", "actresses", 1)
		_, err = resolveAmbiguousCandidateTx(dbMF.DB, &models.Actress{DMMID: 803}, "u")
		require.ErrorContains(t, err, "quarantine candidate")
		dbM2 := openTestDB(t)
		injectDBError(t, dbM2, "create", "actresses", 1)
		_, err = resolveAmbiguousCandidateTx(dbM2.DB, &models.Actress{DMMID: 805}, "u")
		require.Error(t, err)
		dbM3 := openTestDB(t)
		injectDBError(t, dbM3, "update", "actresses", 1)
		_, err = resolveAmbiguousCandidateTx(dbM3.DB, &models.Actress{DMMID: 804}, "u")
		require.ErrorContains(t, err, "quarantine candidate")
		dbK := openTestDB(t)
		mustCreate(t, dbK, &models.Actress{DMMID: 91005, JapaneseName: "Shared Evidence", Origin: ActressOriginScrape})
		_, err = findCandidateByNameEvidenceTx(dbK.DB, &models.Actress{DMMID: 91006, JapaneseName: "shared evidence"})
		require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	})
	t.Run("translation identity evidence mapping", func(t *testing.T) {
		db := openTestDB(t)
		canon := models.Actress{DMMID: 984301, FirstName: "Canonical", LastName: "Person", JapaneseName: "正規名", Verified: true, Origin: ActressOriginUser}
		mustCreate(t, db, &canon)
		for _, tc := range []struct {
			agg models.Actress
			cr  models.MovieCredit
		}{
			{models.Actress{FirstName: "Mary Jane", LastName: "Alias"}, models.MovieCredit{ActressID: canon.ID, CreditedName: "Alias Mary Jane"}},
			{models.Actress{JapaneseName: "別名"}, models.MovieCredit{ActressID: canon.ID, CreditedJapaneseName: "別名"}},
			{models.Actress{DMMID: 984302, FirstName: "Caller"}, models.MovieCredit{ActressID: canon.ID, Actress: &models.Actress{DMMID: 984302, FirstName: "Caller"}}},
			{canon, models.MovieCredit{ActressID: canon.ID}},
		} {
			m, err := actressTranslationIDsByIdentityTx(db.DB, []models.Actress{tc.agg}, []models.MovieCredit{tc.cr})
			require.NoError(t, err)
			require.Equal(t, map[int]uint{0: canon.ID}, m)
		}
		for _, tc := range []struct {
			agg, sc models.Actress
		}{
			{models.Actress{ID: 41, DMMID: 984211, FirstName: "Same"}, models.Actress{ID: 41, DMMID: 984212, FirstName: "Same"}},
			{models.Actress{ID: 51, DMMID: 984221, FirstName: "Same"}, models.Actress{ID: 52, DMMID: 984221, FirstName: "Same"}},
		} {
			m, err := actressTranslationIDsByIdentityTx(db.DB, []models.Actress{tc.agg}, []models.MovieCredit{{ActressID: canon.ID, Scraped: tc.sc}})
			require.NoError(t, err)
			require.Empty(t, m)
		}
		m, err := actressTranslationIDsByIdentityTx(db.DB, []models.Actress{{FirstName: "Agg"}}, []models.MovieCredit{{ActressID: 999999}})
		require.NoError(t, err)
		require.Empty(t, m)
		m, err = actressTranslationIDsByIdentityTx(db.DB, []models.Actress{canon}, []models.MovieCredit{{Scraped: models.Actress{FirstName: "O"}}, {ActressID: canon.ID, Scraped: canon}, {ActressID: canon.ID, Scraped: canon}})
		require.NoError(t, err)
		require.Nil(t, m)
		rem := registerTableCallback(t, db, "query", "", func(tx *gorm.DB) {
			if _, ok := tx.Statement.Dest.(*[]models.Actress); ok {
				_ = tx.AddError(errors.New("reload err"))
			}
		})
		_, err = NewMovieRepository(db).UpsertWithTranslations(ctx, &models.Movie{ContentID: "ir", ID: "ir", Actresses: []models.Actress{canon}, Credits: []models.MovieCredit{{Scraped: canon}}}, nil, []models.ActressTranslationData{{ActressIndex: 0, Language: "en", DisplayName: "E"}})
		rem()
		require.Error(t, err)
		for _, tc := range []struct {
			cr   *models.MovieCredit
			want bool
		}{
			{nil, false}, {&models.MovieCredit{}, false}, {&models.MovieCredit{CreditedName: "N"}, true},
			{&models.MovieCredit{CreditedJapaneseName: "名"}, true}, {&models.MovieCredit{OverrideName: "O"}, false},
			{&models.MovieCredit{ActressID: 7}, true}, {&models.MovieCredit{Actress: &models.Actress{}}, false},
			{&models.MovieCredit{Actress: &models.Actress{JapaneseName: "名"}}, true},
			{&models.MovieCredit{Actress: &models.Actress{DMMID: 5}}, true},
			{&models.MovieCredit{Scraped: models.Actress{LastName: "S"}}, true},
			{&models.MovieCredit{Scraped: models.Actress{DMMID: 9}}, true},
		} {
			assert.Equal(t, tc.want, creditHasIdentityEvidence(tc.cr))
		}
	})
}

func TestIdentityResolution_AliasesBackfillAndCandidateGC(t *testing.T) {
	ctx := context.Background()
	t.Run("normalized alias conflicts and noop contracts", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewActressAliasRepository(db)
		matched, err := aliasMatchesCanonicalTx(db.DB, "  ", &models.Actress{FirstName: "C"})
		require.NoError(t, err)
		require.False(t, matched)
		list, err := normalizedAliasesForCanonicalTx(db.DB, "  ")
		require.NoError(t, err)
		require.Empty(t, list)
		require.NoError(t, repo.Delete(ctx, "missing"))
		require.NoError(t, repo.Create(ctx, &models.ActressAlias{AliasName: "Temp", CanonicalName: "Owner"}))
		mustExec(t, db, "UPDATE actress_aliases SET alias_name = '', alias_name_key = '' WHERE alias_name = 'Temp'")
		m, err := repo.GetAliasMap(ctx)
		require.NoError(t, err)
		require.Empty(t, m)
		mustCreate(t, db, &models.ActressAlias{AliasName: "Stage Name", CanonicalName: "Owner A"}, &models.ActressAlias{AliasName: "  stage   name ", CanonicalName: "Owner B"})
		for _, err := range []error{
			func() error { _, e := repo.FindByAliasName(ctx, " STAGE NAME "); return e }(),
			func() error { _, e := repo.GetAliasMap(ctx); return e }(),
			func() error { _, e := findVerifiedByAliasTx(db.DB, "", "stage", "name"); return e }(),
			func() error {
				_, e := aliasMatchesCanonicalTx(db.DB, "stage name", &models.Actress{JapaneseName: "Owner A"})
				return e
			}(),
			func() error { _, e := NewActressRepository(db).FindVerifiedByAlias(ctx, "stage name"); return e }(),
			repo.Create(ctx, &models.ActressAlias{AliasName: "stage name", CanonicalName: "Owner C"}),
			repo.Upsert(ctx, &models.ActressAlias{AliasName: "stage name", CanonicalName: "Owner C"}),
			db.Transaction(func(tx *gorm.DB) error {
				return repo.UpsertTx(tx, &models.ActressAlias{AliasName: "stage name", CanonicalName: "Owner C"})
			}),
			db.Transaction(func(tx *gorm.DB) error {
				return upsertAliasTx(tx, &models.ActressAlias{AliasName: "stage name", CanonicalName: "Owner C"})
			}),
			db.Transaction(func(tx *gorm.DB) error { return upsertActressAliases(tx, []string{"stage name"}, "Owner C") }),
			repo.Delete(ctx, "stage name"),
		} {
			require.ErrorIs(t, err, ErrActressAliasAmbiguous)
		}
		a := models.Actress{DMMID: 91991, JapaneseName: "New Owner", Verified: true}
		mustCreate(t, db, &a)
		require.ErrorIs(t, db.Transaction(func(tx *gorm.DB) error {
			return transitionActressCanonicalNamesTx(tx, a.ID, &models.Actress{JapaneseName: "Owner A"})
		}), ErrActressAliasAmbiguous)
		db2 := openTestDB(t)
		mustCreate(t, db2, &models.Actress{DMMID: 91993, JapaneseName: "SO", Verified: true}, &models.Actress{DMMID: 91994, JapaneseName: "SO", Verified: true})
		require.NoError(t, NewActressAliasRepository(db2).Create(ctx, &models.ActressAlias{AliasName: "SA", CanonicalName: "SO"}))
		_, err = NewActressRepository(db2).FindVerifiedByAlias(ctx, "sa")
		require.ErrorIs(t, err, ErrActressAliasAmbiguous)
		require.NoError(t, NewActressAliasRepository(db2).Create(ctx, &models.ActressAlias{AliasName: "Del", CanonicalName: "O"}))
		failTrigger(t, db2, "fad", "BEFORE DELETE", "actress_aliases")
		require.ErrorContains(t, NewActressAliasRepository(db2).Delete(ctx, "del"), "delete actress alias")
		db3 := openTestDB(t)
		mustCreate(t, db3, &models.Actress{DMMID: 91995, JapaneseName: "NO", Verified: true})
		injectDBError(t, db3, "query", "actress_aliases", 2)
		require.ErrorContains(t, db3.Transaction(func(tx *gorm.DB) error {
			return transitionActressCanonicalNamesTx(tx, 1, &models.Actress{JapaneseName: "OO"})
		}), "find actress alias OO")
		db4 := openTestDB(t)
		injectTableError(t, db4, "create", "actress_aliases", sqlite3.Error{Code: sqlite3.ErrConstraint, ExtendedCode: sqlite3.ErrConstraintUnique})
		require.ErrorIs(t, claimNormalizedActressAliasTx(db4.DB, &models.ActressAlias{AliasName: "Ghost", CanonicalName: "Owner"}), gorm.ErrRecordNotFound)
	})
	t.Run("backfill failure contracts", func(t *testing.T) {
		db := openTestDB(t)
		alias := models.ActressAlias{AliasName: "Legacy", CanonicalName: "Canon"}
		mustCreate(t, db, &alias)
		mustExec(t, db, "UPDATE actress_aliases SET alias_name_key = '' WHERE id = ?", alias.ID)
		failTrigger(t, db, "fak", "BEFORE UPDATE OF alias_name_key", "actress_aliases")
		require.Error(t, backfillActressAliasNameKeys(ctx, db.DB))
		dbS, err := New(&Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
		require.NoError(t, err)
		t.Cleanup(func() { _ = dbS.Close() })
		dbS.skipTestMigrationSnapshot = true
		injectDBError(t, dbS, "query", "actress_aliases", 1)
		require.ErrorContains(t, dbS.RunMigrationsOnStartup(ctx), "backfill normalized actress alias keys")
		dbC := openTestDB(t)
		injectDBError(t, dbC, "query", "actresses", 1)
		require.ErrorContains(t, dbC.RunMigrationsOnStartup(ctx), "backfill normalized actress candidate keys")
		dbQ := openTestDB(t)
		mustExec(t, dbQ, "DROP INDEX idx_actresses_dmm_id_positive")
		mustExec(t, dbQ, "INSERT INTO actresses (dmm_id, japanese_name, name_key, origin, verified, ambiguity_quarantined) VALUES (90901, 'Shared', NULL, 'scrape', 0, 0), (90901, 'Ｓｈａｒｅｄ', NULL, 'scrape', 0, 0)")
		require.NoError(t, backfillActressCandidateNameKeys(ctx, dbQ.DB))
		var cands []models.Actress
		require.NoError(t, dbQ.Where("dmm_id = 90901").Find(&cands).Error)
		require.Len(t, cands, 2)
		require.True(t, cands[0].AmbiguityQuarantined && cands[1].AmbiguityQuarantined)
		for _, tc := range []struct {
			tbl string
			occ int
		}{{"credit_collisions", 1}, {"actresses", 2}, {"actress_aliases", 1}} {
			dbE := openTestDB(t)
			mustCreate(t, dbE, &models.Actress{JapaneseName: "C"})
			injectDBError(t, dbE, "query", tc.tbl, tc.occ)
			require.Error(t, backfillActressCandidateNameKeys(ctx, dbE.DB))
		}
		for _, tc := range []struct {
			sql   string
			cands []models.Actress
		}{
			{"CREATE TRIGGER fk BEFORE UPDATE OF name_key ON actresses WHEN NEW.name_key IS NULL BEGIN SELECT RAISE(ABORT, 'c'); END", []models.Actress{{DMMID: 41901, JapaneseName: "C", NameKey: "c", Origin: ActressOriginScrape}}},
			{"CREATE TRIGGER fk BEFORE UPDATE OF name_key ON actresses WHEN NEW.name_key IS NOT NULL BEGIN SELECT RAISE(ABORT, 'r'); END", []models.Actress{{JapaneseName: "Ｒ", NameKey: "l", Origin: ActressOriginScrape}}},
			{"CREATE TRIGGER fk BEFORE UPDATE OF ambiguity_quarantined ON actresses BEGIN SELECT RAISE(ABORT, 'q'); END", []models.Actress{{JapaneseName: "が", NameKey: "が", Origin: ActressOriginScrape}, {JapaneseName: "か\u3099", NameKey: "か\u3099", Origin: ActressOriginScrape}}},
			{"CREATE TRIGGER fk BEFORE UPDATE OF ambiguity_quarantined ON actresses WHEN NEW.ambiguity_quarantined = 0 BEGIN SELECT RAISE(ABORT, 'u'); END", []models.Actress{{JapaneseName: "R", Origin: ActressOriginScrape, NameKey: "l", AmbiguityQuarantined: true}}},
		} {
			dbT := openTestDB(t)
			for i := range tc.cands {
				mustCreate(t, dbT, &tc.cands[i])
			}
			mustExec(t, dbT, tc.sql)
			require.Error(t, backfillActressCandidateNameKeys(ctx, dbT.DB))
		}
		closed := openTestDB(t)
		require.NoError(t, closed.Close())
		require.Error(t, backfillActressCandidateNameKeys(ctx, closed.DB))
	})
	t.Run("DeleteStaleCandidates keeps referenced and rolls back faults", func(t *testing.T) {
		db := openTestDB(t)
		repos := db.Repositories()
		saved, err := repos.MovieRepo.UpsertWithTranslations(ctx, creditMovie("abc017", []models.MovieCredit{{CreditedName: "Still", Scraped: models.Actress{LastName: "Still", FirstName: "Credited"}}}), nil, nil)
		require.NoError(t, err)
		orphan := &models.Actress{LastName: "Orphan", Origin: "scrape"}
		rSrc, rTgt := &models.Actress{LastName: "RS", Origin: "scrape"}, &models.Actress{LastName: "RT", Verified: true, Origin: ActressOriginUser}
		mustCreate(t, db, orphan, rSrc, rTgt)
		mustCreate(t, db, &models.MovieCreditReassignment{MovieContentID: "abc017", SourceActressID: rSrc.ID, TargetActressID: rTgt.ID})
		pruned, err := repos.ActressRepo.DeleteStaleCandidates(ctx, time.Now().Add(time.Hour))
		require.NoError(t, err)
		assert.EqualValues(t, 1, pruned)
		_, err = repos.ActressRepo.FindByID(ctx, saved.Credits[0].ActressID)
		assert.NoError(t, err)
		_, err = repos.ActressRepo.FindByID(ctx, rSrc.ID)
		assert.NoError(t, err)

		for _, mode := range []string{"drop-actresses", "guard-del", "trans-del", "legacy-guard"} {
			dbF, _ := openFileDB(t, "gc-"+mode+".db", "?_foreign_keys=0")
			s := models.Actress{JapaneseName: "GC", Origin: ActressOriginScrape}
			mustCreate(t, dbF, &s)
			mustCreate(t, dbF, &models.ActressTranslation{ActressID: s.ID, Language: "en"})
			mustExec(t, dbF, "UPDATE actresses SET updated_at = ? WHERE id = ?", time.Now().UTC().Add(-48*time.Hour), s.ID)
			switch mode {
			case "drop-actresses":
				dropTable(t, dbF, "actresses")
			case "guard-del":
				failTrigger(t, dbF, "fg", "BEFORE DELETE", "actresses")
			case "trans-del":
				failTrigger(t, dbF, "ft", "BEFORE DELETE", "actress_translations")
			case "legacy-guard":
				dropTable(t, dbF, "movie_actresses")
			}
			_, err := NewActressRepository(dbF).DeleteStaleCandidates(ctx, time.Now().UTC().Add(-24*time.Hour))
			require.Error(t, err, mode)
		}
	})
	t.Run("restored resolution and alias edge branches", func(t *testing.T) {
		db := openTestDB(t)
		c1 := models.Actress{JapaneseName: "一", Verified: true}
		c2 := models.Actress{JapaneseName: "二", Verified: true}
		mustCreate(t, db, &c1, &c2, &models.ActressAlias{AliasName: "別", CanonicalName: "一"}, &models.ActressAlias{AliasName: "Name Alias", CanonicalName: "二"})
		injectDBError(t, db, "create", "actresses", 1)
		_, out, err := ResolveActressIdentityTx(db.DB, &models.Actress{JapaneseName: "別", FirstName: "Alias", LastName: "Name"})
		require.Equal(t, ResolutionAmbiguous, out)
		require.Error(t, err)

		db2 := openTestDB(t)
		injectDBError(t, db2, "create", "actresses", 1)
		_, out, err = ResolveActressIdentityTx(db2.DB, &models.Actress{DMMID: 98765})
		require.Equal(t, ResolutionCandidateLinked, out)
		require.Error(t, err)

		db3 := openTestDB(t)
		mustCreate(t, db3, &models.Actress{JapaneseName: "Same", Origin: ActressOriginScrape}, &models.Actress{JapaneseName: "ｓａｍｅ", Origin: ActressOriginScrape})
		_, err = findCandidateByNameEvidenceTx(db3.DB, &models.Actress{JapaneseName: "same"})
		require.ErrorIs(t, err, ErrActressCandidateAmbiguous)

		db4 := openTestDB(t)
		mustCreate(t, db4, &models.Actress{DMMID: 711, FirstName: "A", Origin: ActressOriginScrape})
		injectDBError(t, db4, "query", "actresses", 1)
		_, err = findCandidateByDMMIDTx(db4.DB, 711)
		require.Error(t, err)

		db5 := openTestDB(t)
		injectDBError(t, db5, "query", "actresses", 1)
		_, err = resolveAmbiguousCandidateTx(db5.DB, &models.Actress{DMMID: 712}, "k")
		require.Error(t, err)

		db6 := openTestDB(t)
		injectDBError(t, db6, "query", "actresses", 1)
		_, err = resolveAmbiguousCandidateTx(db6.DB, &models.Actress{JapaneseName: "J"}, "j")
		require.Error(t, err)

		db7 := openTestDB(t)
		mustCreate(t, db7, &models.ActressAlias{AliasName: "al", CanonicalName: "canon"})
		injectDBError(t, db7, "query", "actress_aliases", 1)
		_, _, err = ResolveActressIdentityTx(db7.DB, &models.Actress{JapaneseName: "al"})
		require.Error(t, err)

		db8 := openTestDB(t)
		injectDBError(t, db8, "query", "actresses", 1)
		_, _, err = ResolveActressIdentityTx(db8.DB, &models.Actress{JapaneseName: "x"})
		require.Error(t, err)

		db9 := openTestDB(t)
		mustCreate(t, db9, &models.ActressAlias{AliasName: "DupKey", CanonicalName: "Owner"})
		al := &models.ActressAlias{AliasName: "dupkey", CanonicalName: "Owner"}
		require.NoError(t, NewActressAliasRepository(db9).Upsert(ctx, al))
		require.NotZero(t, al.ID)

		db10 := openTestDB(t)
		mustExec(t, db10, "DROP INDEX idx_actresses_dmm_id_positive")
		mustExec(t, db10, "INSERT INTO actresses (dmm_id, japanese_name, name_key, origin, verified, ambiguity_quarantined) VALUES (0, 'SharedX', '', 'scrape', 0, 0), (50001, 'SharedX', '', 'scrape', 0, 0)")
		require.NoError(t, backfillActressCandidateNameKeys(ctx, db10.DB))
		require.EqualValues(t, 2, mustCount(t, db10, &models.Actress{}, "ambiguity_quarantined = 1"))

		db11 := openTestDB(t)
		cand := models.Actress{DMMID: 81234, FirstName: "R", Origin: ActressOriginScrape}
		fired := false
		registerTableCallback(t, db11, "create", "actresses", func(tx *gorm.DB) {
			if !fired {
				fired = true
				_ = tx.Exec("INSERT INTO actresses (dmm_id, first_name, verified, origin, created_at, updated_at) VALUES (81234, 'W', 0, 'scrape', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)").Error
				_ = tx.AddError(gorm.ErrDuplicatedKey)
			}
		})
		found, err := createCandidateTx(db11.DB.Session(&gorm.Session{SkipDefaultTransaction: true}), &cand, "")
		require.NoError(t, err)
		require.NotZero(t, found.ID)

		db12 := openTestDB(t)
		cand2 := models.Actress{FirstName: "Key", LastName: "Race", Origin: ActressOriginScrape}
		fired2 := false
		registerTableCallback(t, db12, "create", "actresses", func(tx *gorm.DB) {
			if !fired2 {
				fired2 = true
				_ = tx.Exec("INSERT INTO actresses (first_name, last_name, verified, origin, name_key, created_at, updated_at) VALUES ('Key', 'Race', 0, 'scrape', 'race key', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)").Error
				_ = tx.AddError(gorm.ErrDuplicatedKey)
			}
		})
		found2, err := createCandidateTx(db12.DB.Session(&gorm.Session{SkipDefaultTransaction: true}), &cand2, actressNameKey(&cand2))
		require.NoError(t, err)
		require.NotZero(t, found2.ID)

		db13 := openTestDB(t)
		mustCreate(t, db13, &models.Actress{JapaneseName: "QuarCand", Verified: true}, &models.Actress{DMMID: 88999, JapaneseName: "QuarCand", Origin: ActressOriginScrape, AmbiguityQuarantined: true})
		res13, out13, err := ResolveActressIdentityTx(db13.DB, &models.Actress{DMMID: 88999})
		require.NoError(t, err)
		require.Equal(t, ResolutionAmbiguous, out13)
		require.True(t, res13.AmbiguityQuarantined)
	})
}
