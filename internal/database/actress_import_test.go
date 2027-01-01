package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func seedManagedImport(t *testing.T, db *DB, a *models.Actress) {
	t.Helper()
	if a.Origin == ActressOriginImport {
		require.NoError(t, NewActressRepository(db).ImportUpsert(t.Context(), a))
	} else {
		mustCreate(t, db, a)
	}
}

func TestActressImport_PoliciesProvenanceAndValidation(t *testing.T) {
	t.Run("match read error and legacy override", func(t *testing.T) {
		dbErr := openTestDB(t)
		dropTable(t, dbErr, "actresses")
		_, err := NewActressRepository(dbErr).ImportUpsertWithOptions(t.Context(), &models.Actress{DMMID: 9022, FirstName: "Broken"}, ActressImportOptions{})
		require.Error(t, err)

		db := openTestDB(t)
		repo := NewActressRepository(db)
		a := models.Actress{DMMID: 9022, FirstName: "Old", LastName: "Keep", JapaneseName: "保持", ThumbURL: "keep.jpg", Verified: true, Origin: ActressOriginImport}
		mustCreate(t, db, &a)
		opts := ActressImportOptions{OverwriteNames: true, OverwriteLegacyNames: true}
		in := models.Actress{ID: a.ID, FirstName: "First only"}
		res, err := repo.ImportUpsertWithOptions(t.Context(), &in, opts)
		require.NoError(t, err)
		require.Equal(t, "updated", res.Outcome)
		require.Equal(t, "Keep", in.LastName)
		state, err := importNameProvenanceTx(db.DB, a.ID)
		require.NoError(t, err)
		require.Equal(t, importNamesLegacy, state)
		in = models.Actress{ID: a.ID, LastName: "Protected"}
		res, err = repo.ImportUpsertWithOptions(t.Context(), &in, ActressImportOptions{OverwriteNames: true})
		require.NoError(t, err)
		require.Equal(t, "protected", res.Outcome)
		in = models.Actress{ID: a.ID, DMMID: 9999, FirstName: "Conflicting"}
		res, err = repo.ImportUpsertWithOptions(t.Context(), &in, opts)
		require.ErrorIs(t, err, ErrActressImportIdentityConflict)
		require.Equal(t, "conflicted", res.Outcome)
		_, err = repo.ImportUpsertWithOptions(t.Context(), &in, ActressImportOptions{OverwriteLegacyNames: true})
		require.ErrorContains(t, err, "requires overwrite_names")
	})
	t.Run("provenance failure rollback", func(t *testing.T) {
		for _, op := range []string{"read", "new grant", "managed restore", "legacy restore", "merge revoke"} {
			db := openTestDB(t)
			repo := NewActressRepository(db)
			a := models.Actress{FirstName: "Old", Origin: ActressOriginImport, Verified: true}
			if op == "managed restore" || op == "merge revoke" {
				require.NoError(t, repo.ImportUpsert(t.Context(), &a))
			} else if op != "new grant" {
				mustCreate(t, db, &a)
			}
			switch op {
			case "read":
				dropTable(t, db, "actress_import_name_provenance")
			case "new grant", "managed restore":
				mustExec(t, db, "CREATE TRIGGER fail_grant BEFORE INSERT ON actress_import_name_provenance WHEN NEW.managed = 1 BEGIN SELECT RAISE(ABORT, 'provenance failure'); END")
			case "legacy restore":
				failTrigger(t, db, "fail_restore", "BEFORE DELETE", "actress_import_name_provenance", "provenance failure")
			case "merge revoke":
				mustExec(t, db, "CREATE TRIGGER fail_revoke BEFORE INSERT ON actress_import_name_provenance WHEN NEW.managed = 0 BEGIN SELECT RAISE(ABORT, 'provenance failure'); END")
			}
			if op == "merge revoke" {
				src := models.Actress{FirstName: "Old", Origin: ActressOriginUser, Verified: true}
				mustCreate(t, db, &src)
				_, err := repo.Merge(t.Context(), a.ID, src.ID, nil)
				require.ErrorContains(t, err, "provenance failure")
				continue
			}
			_, err := repo.ImportUpsertWithOptions(t.Context(), &models.Actress{ID: a.ID, FirstName: "New"}, ActressImportOptions{OverwriteNames: true, OverwriteLegacyNames: true})
			require.Error(t, err)
			if op == "new grant" {
				require.Zero(t, mustCount(t, db, &models.Actress{}))
			}
		}
	})
	t.Run("overwrite policy, conflicts, and sparse validation", func(t *testing.T) {
		for _, origin := range []string{ActressOriginImport, ActressOriginUser} {
			for _, ow := range []bool{false, true} {
				db := openTestDB(t)
				repo := NewActressRepository(db)
				a := models.Actress{DMMID: 700, FirstName: "Old", LastName: "Family", JapaneseName: "旧名", ThumbURL: "keep.jpg", Origin: origin, Verified: true}
				seedManagedImport(t, db, &a)
				in := models.Actress{ID: a.ID, DMMID: a.DMMID, FirstName: " New ", JapaneseName: "新名", ThumbURL: "replace.jpg"}
				res, err := repo.ImportUpsertWithOptions(t.Context(), &in, ActressImportOptions{OverwriteNames: ow})
				require.NoError(t, err)
				want := "protected"
				if ow && origin == ActressOriginImport {
					want = "updated"
				}
				require.Equal(t, want, res.Outcome)
				res, err = repo.ImportUpsertWithOptions(t.Context(), &in, ActressImportOptions{OverwriteNames: ow})
				require.NoError(t, err)
				require.Equal(t, "unchanged", res.Outcome)
			}
		}
		for _, tc := range []string{"unknown local", "contradictory IDs", "claimed DMM", "alias failure"} {
			db := openTestDB(t)
			repo := NewActressRepository(db)
			a := models.Actress{DMMID: 702, FirstName: "Old", Origin: ActressOriginImport, Verified: true}
			seedManagedImport(t, db, &a)
			in := models.Actress{ID: a.ID, FirstName: "New"}
			switch tc {
			case "unknown local":
				in.ID = 999
			case "contradictory IDs":
				in.DMMID = 703
			case "claimed DMM":
				require.NoError(t, db.Model(&a).Update("dmm_id", 0).Error)
				mustCreate(t, db, &models.Actress{DMMID: 703, FirstName: "Other", Verified: true, Origin: ActressOriginImport})
				in.DMMID = 703
			case "alias failure":
				failTrigger(t, db, "fail_imp_alias", "BEFORE INSERT", "actress_aliases")
			}
			_, err := repo.ImportUpsertWithOptions(t.Context(), &in, ActressImportOptions{OverwriteNames: true})
			require.Error(t, err)
			if tc != "alias failure" {
				require.ErrorIs(t, err, ErrActressImportIdentityConflict)
			}
		}
		db := openTestDB(t)
		repo := NewActressRepository(db)
		for _, bad := range []*models.Actress{nil, {}, {DMMID: -1, FirstName: "Neg"}} {
			_, err := repo.ImportUpsertWithOptions(t.Context(), bad, ActressImportOptions{OverwriteNames: true})
			require.Error(t, err)
		}
		a := models.Actress{FirstName: "Before", LastName: "Keep", JapaneseName: "保持", ThumbURL: "keep.jpg", Origin: ActressOriginImport}
		seedManagedImport(t, db, &a)
		in := models.Actress{ID: a.ID, DMMID: 9876, FirstName: "After"}
		res, err := repo.ImportUpsertWithOptions(t.Context(), &in, ActressImportOptions{OverwriteNames: true})
		require.NoError(t, err)
		require.Equal(t, "updated", res.Outcome)
		require.Zero(t, in.DMMID)
		injectDBError(t, db, "query", "actresses", 2)
		_, err = repo.ImportUpsertWithOptions(t.Context(), &models.Actress{ID: a.ID, DMMID: 9876, FirstName: "X"}, ActressImportOptions{OverwriteNames: true})
		require.Error(t, err)
	})
	t.Run("summary record", func(t *testing.T) {
		var s ActressImportSummary
		s.Record(nil, errors.New("nil"))
		s.Record(&ActressImportResult{Outcome: "other"}, errors.New("err"))
		s.Record(&ActressImportResult{Outcome: "conflicted"}, ErrActressImportIdentityConflict)
		for _, o := range []string{"created", "updated", "unchanged", "protected", "ignored"} {
			s.Record(&ActressImportResult{Outcome: o}, nil)
		}
		assert.Equal(t, ActressImportSummary{Imported: 2, Skipped: 2, Errors: 3, Created: 1, Updated: 1, Unchanged: 1, Protected: 1, Conflicted: 1}, s)
	})
}

func TestActressImport_EnrichmentAliasesQuarantineAndConcurrency(t *testing.T) {
	t.Run("canonical enrichment lifecycle rollback", func(t *testing.T) {
		for _, trig := range []string{"BEFORE DELETE ON actress_translations", "BEFORE UPDATE ON movie_credits", "BEFORE UPDATE ON actress_aliases", "BEFORE INSERT ON actress_aliases", "BEFORE UPDATE ON credit_collisions", "BEFORE UPDATE OF render_generation ON movies"} {
			db := openTestDB(t)
			a := models.Actress{DMMID: 891006, FirstName: "Yui"}
			require.NoError(t, NewActressRepository(db).Create(t.Context(), &a))
			m := models.Movie{ContentID: "imp-rb", ID: "imp-rb", RenderGeneration: 7}
			mustCreate(t, db, &m, &models.ActressAlias{AliasName: "Stage", CanonicalName: "Yui"}, &models.ActressTranslation{ActressID: a.ID, Language: "en"})
			cr := models.MovieCredit{MovieContentID: m.ContentID, ActressID: a.ID, CreditedName: "Yui", Origin: string(models.CreditOriginUser)}
			mustCreate(t, db, &cr)
			mustCreate(t, db, &models.CreditCollision{CreditID: cr.ID, MovieContentID: m.ContentID, Field: models.CreditFieldCreditedName, ReportedValue: "Hatano Yui", CanonicalValue: "Yui", Status: models.CollisionStatusOpen})
			mustExec(t, db, "CREATE TRIGGER fail_imp_lc "+trig+" BEGIN SELECT RAISE(ABORT, 'injected import lifecycle failure'); END")
			require.ErrorContains(t, NewActressRepository(db).ImportUpsert(t.Context(), &models.Actress{DMMID: a.DMMID, LastName: "Hatano"}), "injected import lifecycle failure")
			var stored models.Actress
			require.NoError(t, db.First(&stored, a.ID).Error)
			require.Equal(t, a, stored)
		}
	})
	t.Run("manual ownership rollback", func(t *testing.T) {
		for _, path := range []string{"update", "rename names", "rename identity"} {
			db := openTestDB(t)
			repo := NewActressRepository(db)
			a := models.Actress{DMMID: 813, FirstName: "Imported"}
			require.NoError(t, repo.ImportUpsert(t.Context(), &a))
			failTrigger(t, db, "fail_manual_alias", "BEFORE INSERT", "actress_aliases")
			switch path {
			case "update":
				a.FirstName = "Manual"
				require.Error(t, repo.Update(t.Context(), &a))
			case "rename names":
				require.Error(t, repo.RenameNameFields(t.Context(), a.ID, "Manual", "", ""))
			case "rename identity":
				require.Error(t, repo.RenameIdentityFields(t.Context(), a.ID, "Manual", "", "", ""))
			}
			got, _ := repo.FindByID(t.Context(), a.ID)
			require.Equal(t, "Imported", got.FirstName)
		}
	})
	t.Run("alias protection and user alias sparse", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewActressRepository(db)
		owner := models.Actress{DMMID: 705, FirstName: "Owner", Origin: ActressOriginImport, Verified: true}
		a := models.Actress{DMMID: 706, FirstName: "Old", Origin: ActressOriginImport, Verified: true}
		mustCreate(t, db, &owner)
		seedManagedImport(t, db, &a)
		alias := models.ActressAlias{AliasName: "Old", CanonicalName: "Owner"}
		mustCreate(t, db, &alias)
		_, err := repo.ImportUpsertWithOptions(t.Context(), &models.Actress{ID: a.ID, FirstName: "New", Aliases: "Owner"}, ActressImportOptions{OverwriteNames: true})
		require.NoError(t, err)
		require.NoError(t, db.First(&alias, alias.ID).Error)
		require.Equal(t, "Owner", alias.CanonicalName)
		ao := models.Actress{FirstName: "Alias-only", Aliases: "Owner|New"}
		res, err := repo.ImportUpsertWithOptions(t.Context(), &ao, ActressImportOptions{OverwriteNames: true})
		require.NoError(t, err)
		require.Equal(t, "created", res.Outcome)
		for _, verified := range []bool{false, true} {
			for _, fail := range []bool{false, true} {
				for _, sparse := range []bool{false, true} {
					db2 := openTestDB(t)
					r2 := NewActressRepository(db2)
					u := models.Actress{LastName: "Family", ThumbURL: "manual.jpg", Aliases: "Old", Origin: ActressOriginUser, Verified: verified, AmbiguityQuarantined: true}
					mustCreate(t, db2, &u)
					if fail {
						failTrigger(t, db2, "fail_ua", "BEFORE UPDATE OF aliases", "actresses")
					}
					in := models.Actress{ID: u.ID, DMMID: 999, FirstName: "F", Aliases: "New"}
					if sparse {
						in = models.Actress{ID: u.ID, Aliases: "New"}
					}
					_, err := r2.ImportUpsertWithOptions(t.Context(), &in, ActressImportOptions{OverwriteNames: true})
					if fail {
						require.Error(t, err)
					} else {
						require.NoError(t, err)
						got, _ := r2.FindByID(t.Context(), u.ID)
						require.Equal(t, "New", got.Aliases)
						require.Empty(t, got.FirstName)
						require.Zero(t, got.DMMID)
					}
				}
			}
		}
	})
	t.Run("canonical name lookup failure", func(t *testing.T) {
		db := openTestDB(t)
		registerTableCallbackAt(t, db, "query", "actresses", true, func(tx *gorm.DB) {
			if strings.Contains(tx.Statement.SQL.String(), "FROM actress_canonical_keys") {
				_ = tx.AddError(errors.New("canonical lookup unavailable"))
			}
		})
		err := NewActressRepository(db).ImportUpsert(t.Context(), &models.Actress{JapaneseName: "Imp"})
		require.ErrorContains(t, err, "canonical lookup unavailable")
		require.Zero(t, mustCount(t, db, &models.Actress{}))
	})
	t.Run("quarantine failure, concurrency, cancel, and identity disappearance", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewActressRepository(db)
		a := models.Actress{DMMID: 707, FirstName: "Old", Origin: ActressOriginImport, Verified: true}
		seedManagedImport(t, db, &a)
		rem := registerTableCallbackAt(t, db, "query", "actresses", true, func(tx *gorm.DB) {
			if strings.Contains(tx.Statement.SQL.String(), "WHERE verified = ? ORDER BY id") {
				_ = tx.AddError(errors.New("quarantine unavailable"))
			}
		})
		require.ErrorContains(t, func() error {
			_, e := repo.ImportUpsertWithOptions(t.Context(), &models.Actress{ID: a.ID, FirstName: "New"}, ActressImportOptions{OverwriteNames: true})
			return e
		}(), "quarantine unavailable")
		rem()

		dbC := openTestDB(t)
		cand := models.Actress{DMMID: 900001, JapaneseName: "Shared"}
		mustCreate(t, dbC, &cand, &models.Actress{Verified: true, JapaneseName: "Shared"})
		var wg sync.WaitGroup
		failures := make(chan error, 4)
		for w := 0; w < 4; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				for r := 0; r < 8; r++ {
					if err := retryOnLocked(func() error {
						return NewActressRepository(dbC).ImportUpsert(t.Context(), &models.Actress{DMMID: 1000 + w*8 + r, JapaneseName: fmt.Sprintf("Imp %d %d", w, r)})
					}); err != nil {
						failures <- err
						return
					}
				}
			}(w)
		}
		wg.Wait()
		close(failures)
		for err := range failures {
			require.NoError(t, err)
		}
		require.EqualValues(t, 34, mustCount(t, dbC, &models.Actress{}))

		dbX, _ := openFileDB(t, "cancel.db")
		rX := NewActressRepository(dbX)
		require.NoError(t, rX.ImportUpsert(t.Context(), &models.Actress{DMMID: 100, JapaneseName: "First"}))
		mustExec(t, dbX, "UPDATE actress_quarantine_state SET revision=revision+1")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		remX := registerTableCallbackAt(t, dbX, "query", "actresses", true, func(tx *gorm.DB) {
			if strings.Contains(tx.Statement.SQL.String(), "verified = ?") && tx.RowsAffected == 0 {
				cancel()
			}
		})
		require.Error(t, rX.ImportUpsert(ctx, &models.Actress{DMMID: 101, JapaneseName: "Second"}))
		remX()

		dbD, _ := openFileDB(t, "disappears.db")
		dc := models.Actress{JapaneseName: "Cand", Origin: ActressOriginScrape, NameKey: "cand"}
		mustCreate(t, dbD, &dc)
		sqlD, _ := dbD.DB.DB()
		var once sync.Once
		registerTableCallbackAt(t, dbD, "query", "actresses", true, func(*gorm.DB) {
			once.Do(func() { _, _ = sqlD.ExecContext(t.Context(), "DELETE FROM actresses WHERE id = ?", dc.ID) })
		})
		require.ErrorContains(t, NewActressRepository(dbD).ImportUpsert(t.Context(), &models.Actress{ID: dc.ID, JapaneseName: "Imp"}), "load imported actress")
	})
}
