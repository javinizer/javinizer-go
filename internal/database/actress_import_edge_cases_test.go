package database

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func requireImportProvenance(t *testing.T, db *DB, id uint, want int) {
	t.Helper()
	state, err := importNameProvenanceTx(db.DB, id)
	require.NoError(t, err)
	require.Equal(t, want, state)
}

func TestImportLegacyOverrideIsRequestOnlyAndStrict(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	a := models.Actress{DMMID: 9022, FirstName: "Old", LastName: "Keep", JapaneseName: "保持", ThumbURL: "keep.jpg", Verified: true, Origin: ActressOriginImport}
	require.NoError(t, db.Create(&a).Error)
	options := ActressImportOptions{OverwriteNames: true, OverwriteLegacyNames: true}
	in := models.Actress{ID: a.ID, FirstName: "First only"}
	result, err := repo.ImportUpsertWithOptions(t.Context(), &in, options)
	require.NoError(t, err)
	require.Equal(t, "updated", result.Outcome)
	require.Equal(t, "Keep", in.LastName)
	require.Equal(t, "保持", in.JapaneseName)
	require.Equal(t, "keep.jpg", in.ThumbURL)
	require.Equal(t, a.DMMID, in.DMMID)
	requireImportProvenance(t, db, a.ID, importNamesLegacy)
	in = models.Actress{ID: a.ID, LastName: "Must stay protected"}
	result, err = repo.ImportUpsertWithOptions(t.Context(), &in, ActressImportOptions{OverwriteNames: true})
	require.NoError(t, err)
	require.Equal(t, "protected", result.Outcome)
	require.Equal(t, "Keep", in.LastName)
	in = models.Actress{ID: a.ID, DMMID: 9999, FirstName: "Conflicting"}
	result, err = repo.ImportUpsertWithOptions(t.Context(), &in, options)
	require.ErrorIs(t, err, ErrActressImportIdentityConflict)
	require.Equal(t, "conflicted", result.Outcome)
	_, err = repo.ImportUpsertWithOptions(t.Context(), &in, ActressImportOptions{OverwriteLegacyNames: true})
	require.ErrorContains(t, err, "requires overwrite_names")
	requireImportProvenance(t, db, a.ID, importNamesLegacy)
}

func TestImportProvenanceFailureRollback(t *testing.T) {
	for _, operation := range []string{"read", "new grant", "managed restore", "legacy restore", "merge revoke"} {
		t.Run(operation, func(t *testing.T) {
			db := newCreditTestDB(t)
			repo := NewActressRepository(db)
			a := models.Actress{FirstName: "Old", Origin: ActressOriginImport, Verified: true}
			if operation == "managed restore" || operation == "merge revoke" {
				require.NoError(t, repo.ImportUpsert(t.Context(), &a))
			} else if operation != "new grant" {
				require.NoError(t, db.Create(&a).Error)
			}
			switch operation {
			case "read":
				require.NoError(t, db.Exec("DROP TABLE actress_import_name_provenance").Error)
			case "new grant", "managed restore":
				require.NoError(t, db.Exec("CREATE TRIGGER fail_grant BEFORE INSERT ON actress_import_name_provenance WHEN NEW.managed = 1 BEGIN SELECT RAISE(ABORT, 'provenance failure'); END").Error)
			case "legacy restore":
				require.NoError(t, db.Exec("CREATE TRIGGER fail_restore BEFORE DELETE ON actress_import_name_provenance BEGIN SELECT RAISE(ABORT, 'provenance failure'); END").Error)
			case "merge revoke":
				require.NoError(t, db.Exec("CREATE TRIGGER fail_revoke BEFORE INSERT ON actress_import_name_provenance WHEN NEW.managed = 0 BEGIN SELECT RAISE(ABORT, 'provenance failure'); END").Error)
			}
			in := models.Actress{ID: a.ID, FirstName: "New"}
			if operation == "merge revoke" {
				source := models.Actress{FirstName: "Old", Origin: ActressOriginUser, Verified: true}
				require.NoError(t, db.Create(&source).Error)
				_, err := repo.Merge(t.Context(), a.ID, source.ID, nil)
				require.ErrorContains(t, err, "provenance failure")
				requireImportProvenance(t, db, a.ID, importNamesManaged)
				return
			}
			_, err := repo.ImportUpsertWithOptions(t.Context(), &in, ActressImportOptions{OverwriteNames: true, OverwriteLegacyNames: true})
			require.Error(t, err)
			if operation == "new grant" {
				var count int64
				require.NoError(t, db.Model(&models.Actress{}).Count(&count).Error)
				require.Zero(t, count)
			} else {
				got, err := repo.FindByID(t.Context(), a.ID)
				require.NoError(t, err)
				require.Equal(t, "Old", got.FirstName)
			}
		})
	}
}

func TestImportCanonicalEnrichmentLifecycleFailureRollsBack(t *testing.T) {
	for _, tc := range []struct {
		name, trigger string
	}{
		{"translation", "BEFORE DELETE ON actress_translations"},
		{"snapshot", "BEFORE UPDATE ON movie_credits"},
		{"alias retarget", "BEFORE UPDATE ON actress_aliases"},
		{"alias preservation", "BEFORE INSERT ON actress_aliases"},
		{"collision", "BEFORE UPDATE ON credit_collisions"},
		{"generation", "BEFORE UPDATE OF render_generation ON movies"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newCreditTestDB(t)
			actress := models.Actress{DMMID: 891006, FirstName: "Yui"}
			require.NoError(t, NewActressRepository(db).Create(t.Context(), &actress))
			alias := models.ActressAlias{AliasName: "Stage Name", CanonicalName: "Yui"}
			require.NoError(t, NewActressAliasRepository(db).Create(t.Context(), &alias))
			translation := models.ActressTranslation{ActressID: actress.ID, Language: "en", DisplayName: "Original translation"}
			require.NoError(t, db.Create(&translation).Error)
			movie := models.Movie{ContentID: "import-rollback", ID: "import-rollback", RenderGeneration: 7}
			require.NoError(t, db.Create(&movie).Error)
			credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: actress.ID, CreditedName: "Yui", Origin: string(models.CreditOriginUser)}
			require.NoError(t, db.Create(&credit).Error)
			collision := models.CreditCollision{CreditID: credit.ID, MovieContentID: movie.ContentID, Field: models.CreditFieldCreditedName, ReportedValue: "Hatano Yui", CanonicalValue: "Yui", Status: models.CollisionStatusOpen}
			require.NoError(t, db.Create(&collision).Error)
			require.NoError(t, db.Exec("CREATE TRIGGER fail_import_lifecycle "+tc.trigger+" BEGIN SELECT RAISE(ABORT, 'injected import lifecycle failure'); END").Error)
			incoming := models.Actress{DMMID: actress.DMMID, LastName: "Hatano"}
			require.ErrorContains(t, NewActressRepository(db).ImportUpsert(t.Context(), &incoming), "injected import lifecycle failure")
			var stored models.Actress
			require.NoError(t, db.First(&stored, actress.ID).Error)
			require.Equal(t, actress, stored)
			require.NoError(t, db.First(&alias, alias.ID).Error)
			require.Equal(t, "Yui", alias.CanonicalName)
			require.NoError(t, db.First(&translation, translation.ID).Error)
			require.NoError(t, db.First(&credit, credit.ID).Error)
			require.Equal(t, "Yui", credit.CreditedName)
			require.NoError(t, db.First(&collision, collision.ID).Error)
			require.Equal(t, models.CollisionStatusOpen, collision.Status)
			require.Equal(t, "Yui", collision.CanonicalValue)
			require.NoError(t, db.First(&movie, "content_id = ?", movie.ContentID).Error)
			require.EqualValues(t, 7, movie.RenderGeneration)
			require.False(t, movie.RenderDirty)
			var aliases int64
			require.NoError(t, db.Model(&models.ActressAlias{}).Count(&aliases).Error)
			require.EqualValues(t, 1, aliases)
		})
	}
}

func TestImportManualOwnershipRollsBackWithRename(t *testing.T) {
	for _, path := range []string{"update", "rename names", "rename identity"} {
		t.Run(path, func(t *testing.T) {
			db := newCreditTestDB(t)
			repo := NewActressRepository(db)
			a := models.Actress{DMMID: 813, FirstName: "Imported"}
			require.NoError(t, repo.ImportUpsert(t.Context(), &a))
			require.NoError(t, db.Exec("CREATE TRIGGER fail_manual_alias BEFORE INSERT ON actress_aliases BEGIN SELECT RAISE(ABORT, 'manual alias failure'); END").Error)
			switch path {
			case "update":
				a.FirstName = "Manual"
				require.Error(t, repo.Update(t.Context(), &a))
			case "rename names":
				require.Error(t, repo.RenameNameFields(t.Context(), a.ID, "Manual", "", ""))
			case "rename identity":
				require.Error(t, repo.RenameIdentityFields(t.Context(), a.ID, "Manual", "", "", ""))
			}
			got, err := repo.FindByID(t.Context(), a.ID)
			require.NoError(t, err)
			require.Equal(t, "Imported", got.FirstName)
			require.Equal(t, ActressOriginImport, got.Origin)
		})
	}
}

func TestImportOverwriteNamesPolicy(t *testing.T) {
	for _, origin := range []string{ActressOriginImport, ActressOriginUser} {
		for _, overwrite := range []bool{false, true} {
			t.Run(origin+map[bool]string{false: " default", true: " overwrite"}[overwrite], func(t *testing.T) {
				db := newCreditTestDB(t)
				repo := NewActressRepository(db)
				a := models.Actress{DMMID: 700, FirstName: "Old", LastName: "Family", JapaneseName: "旧名", ThumbURL: "keep.jpg", Origin: origin, Verified: true}
				seedManagedImportFixture(t, db, &a)
				in := models.Actress{ID: a.ID, DMMID: a.DMMID, FirstName: " New ", JapaneseName: "新名", ThumbURL: "replace.jpg"}
				result, err := repo.ImportUpsertWithOptions(t.Context(), &in, ActressImportOptions{OverwriteNames: overwrite})
				require.NoError(t, err)
				if overwrite && origin == ActressOriginImport {
					require.Equal(t, "updated", result.Outcome)
					require.Equal(t, "New", in.FirstName)
					require.Equal(t, "新名", in.JapaneseName)
				} else {
					require.Equal(t, "protected", result.Outcome)
					require.Equal(t, "Old", in.FirstName)
					require.Equal(t, "旧名", in.JapaneseName)
				}
				require.Equal(t, "Family", in.LastName)
				require.Equal(t, "keep.jpg", in.ThumbURL)
				require.Equal(t, a.ID, in.ID)
				require.Equal(t, a.DMMID, in.DMMID)
				require.Equal(t, origin, in.Origin)
				repeat := in
				result, err = repo.ImportUpsertWithOptions(t.Context(), &repeat, ActressImportOptions{OverwriteNames: overwrite})
				require.NoError(t, err)
				require.Equal(t, "unchanged", result.Outcome)
			})
		}
	}
}

func TestImportOverwriteConflictsAndRollback(t *testing.T) {
	for _, tc := range []string{"unknown local", "contradictory IDs", "claimed DMM", "alias failure"} {
		t.Run(tc, func(t *testing.T) {
			db := newCreditTestDB(t)
			repo := NewActressRepository(db)
			a := models.Actress{DMMID: 702, FirstName: "Old", Origin: ActressOriginImport, Verified: true}
			seedManagedImportFixture(t, db, &a)
			in := models.Actress{ID: a.ID, FirstName: "New"}
			switch tc {
			case "unknown local":
				in.ID = 999
			case "contradictory IDs":
				in.DMMID = 703
			case "claimed DMM":
				require.NoError(t, db.Model(&a).Update("dmm_id", 0).Error)
				require.NoError(t, db.Create(&models.Actress{DMMID: 703, FirstName: "Other", Verified: true, Origin: ActressOriginImport}).Error)
				in.DMMID = 703
			case "alias failure":
				require.NoError(t, db.Exec("CREATE TRIGGER fail_import_option_alias BEFORE INSERT ON actress_aliases BEGIN SELECT RAISE(ABORT, 'injected alias failure'); END").Error)
			}
			before := in
			result, err := repo.ImportUpsertWithOptions(t.Context(), &in, ActressImportOptions{OverwriteNames: true})
			require.Error(t, err)
			require.Equal(t, before, in, "failed import must not publish uncommitted result")
			if tc != "alias failure" {
				require.ErrorIs(t, err, ErrActressImportIdentityConflict)
				require.Equal(t, "conflicted", result.Outcome)
			}
			require.NoError(t, db.First(&a, a.ID).Error)
			require.Equal(t, "Old", a.FirstName)
		})
	}
}

func TestImportOverwriteRechecksConcurrentManualOwnership(t *testing.T) {
	db, err := New(&Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "concurrent.db"), LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	a := models.Actress{DMMID: 704, FirstName: "Old", Origin: ActressOriginImport, Verified: true}
	seedManagedImportFixture(t, db, &a)
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	var once sync.Once
	require.NoError(t, db.Callback().Query().After("gorm:query").Register("test:manual_import_owner", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "actresses" {
			once.Do(func() {
				_, err := sqlDB.ExecContext(t.Context(), "UPDATE actresses SET first_name = ?, origin = ? WHERE id = ?", "Manual", ActressOriginUser, a.ID)
				require.NoError(t, err)
			})
		}
	}))
	in := models.Actress{ID: a.ID, DMMID: a.DMMID, FirstName: "Imported"}
	result, err := NewActressRepository(db).ImportUpsertWithOptions(t.Context(), &in, ActressImportOptions{OverwriteNames: true})
	require.NoError(t, err)
	require.Equal(t, "protected", result.Outcome)
	require.Equal(t, "Manual", in.FirstName)
	require.Equal(t, ActressOriginUser, in.Origin)
}

func TestImportOptionsValidationAndSparseFields(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	for _, in := range []*models.Actress{nil, {}, {DMMID: -1, FirstName: "Negative"}} {
		_, err := repo.ImportUpsertWithOptions(t.Context(), in, ActressImportOptions{OverwriteNames: true})
		require.Error(t, err)
	}
	a := models.Actress{FirstName: "Before", LastName: "Keep", JapaneseName: "保持", ThumbURL: "keep.jpg", Origin: ActressOriginImport}
	seedManagedImportFixture(t, db, &a)
	in := models.Actress{ID: a.ID, DMMID: 9876, FirstName: "After"}
	result, err := repo.ImportUpsertWithOptions(t.Context(), &in, ActressImportOptions{OverwriteNames: true})
	require.NoError(t, err)
	require.Equal(t, "updated", result.Outcome)
	require.Zero(t, in.DMMID)
	require.Equal(t, "Keep", in.LastName)
	require.Equal(t, "保持", in.JapaneseName)
	require.Equal(t, "keep.jpg", in.ThumbURL)
}

func TestImportOptionsDMMOwnershipQueryFailure(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	a := models.Actress{FirstName: "Before", Origin: ActressOriginImport, Verified: true}
	seedManagedImportFixture(t, db, &a)
	injectDatabaseCallbackError(t, db, "query", "actresses", 2)
	in := models.Actress{ID: a.ID, DMMID: 9876, FirstName: "After"}
	_, err := repo.ImportUpsertWithOptions(t.Context(), &in, ActressImportOptions{OverwriteNames: true})
	require.ErrorContains(t, err, "injected database error")
}

func TestImportOverwriteDoesNotTrustOrStealAliases(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	owner := models.Actress{DMMID: 705, FirstName: "Owner", Origin: ActressOriginImport, Verified: true}
	require.NoError(t, db.Create(&owner).Error)
	a := models.Actress{DMMID: 706, FirstName: "Old", Origin: ActressOriginImport, Verified: true}
	seedManagedImportFixture(t, db, &a)
	alias := models.ActressAlias{AliasName: "Old", CanonicalName: "Owner"}
	require.NoError(t, db.Create(&alias).Error)
	in := models.Actress{ID: a.ID, FirstName: "New", Aliases: "Owner"}
	result, err := repo.ImportUpsertWithOptions(t.Context(), &in, ActressImportOptions{OverwriteNames: true})
	require.NoError(t, err)
	require.Equal(t, "updated", result.Outcome)
	require.NoError(t, db.First(&alias, alias.ID).Error)
	require.Equal(t, "Owner", alias.CanonicalName)
	aliasOnly := models.Actress{FirstName: "Alias-only", Aliases: "Owner|New"}
	result, err = repo.ImportUpsertWithOptions(t.Context(), &aliasOnly, ActressImportOptions{OverwriteNames: true})
	require.NoError(t, err)
	require.Equal(t, "created", result.Outcome)
	require.NotEqual(t, owner.ID, aliasOnly.ID)
	require.NotEqual(t, a.ID, aliasOnly.ID)
}

func TestImportOverwriteQuarantineFailureRollsBack(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	a := models.Actress{DMMID: 707, FirstName: "Old", Origin: ActressOriginImport, Verified: true}
	seedManagedImportFixture(t, db, &a)
	require.NoError(t, db.Callback().Query().After("gorm:query").Register("test:import_quarantine_failure", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "actresses" && strings.Contains(tx.Statement.SQL.String(), "WHERE verified = ? ORDER BY id") {
			_ = tx.AddError(errors.New("quarantine unavailable"))
		}
	}))
	in := models.Actress{ID: a.ID, FirstName: "New"}
	_, err := repo.ImportUpsertWithOptions(t.Context(), &in, ActressImportOptions{OverwriteNames: true})
	require.ErrorContains(t, err, "quarantine unavailable")
	require.NoError(t, db.First(&a, a.ID).Error)
	require.Equal(t, "Old", a.FirstName)
	var count int64
	require.NoError(t, db.Model(&models.ActressAlias{}).Count(&count).Error)
	require.Zero(t, count)
}

// Existing overwrite-policy tests exercise post-safeguard managed imports.
func seedManagedImportFixture(t *testing.T, db *DB, a *models.Actress) {
	t.Helper()
	if a.Origin == ActressOriginImport {
		require.NoError(t, NewActressRepository(db).ImportUpsert(t.Context(), a))
	} else {
		require.NoError(t, db.Create(a).Error)
	}
}

func TestImportProvenanceMigrationUpgradeAndIdempotence(t *testing.T) {
	db := newCreditTestDB(t)
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	provider := newMigrationProvider(t, sqlDB)
	_, err = provider.DownTo(t.Context(), 22)
	require.NoError(t, err)
	legacy := models.Actress{FirstName: "Legacy", Origin: ActressOriginImport, Verified: true}
	require.NoError(t, db.Create(&legacy).Error)
	_, err = provider.Up(t.Context())
	require.NoError(t, err)
	requireImportProvenance(t, db, legacy.ID, importNamesLegacy)
	repo := NewActressRepository(db)
	created := models.Actress{FirstName: "New"}
	require.NoError(t, repo.ImportUpsert(t.Context(), &created))
	requireImportProvenance(t, db, created.ID, importNamesManaged)
	require.NoError(t, db.Model(&legacy).Update("first_name", "Known change").Error)
	requireImportProvenance(t, db, legacy.ID, importNamesRevoked)
	_, err = provider.Up(t.Context())
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	requireImportProvenance(t, db, created.ID, importNamesManaged)
	requireImportProvenance(t, db, legacy.ID, importNamesRevoked)
	_, err = provider.DownTo(t.Context(), 22)
	require.NoError(t, err)
	_, err = provider.Up(t.Context())
	require.NoError(t, err)
	requireImportProvenance(t, db, created.ID, importNamesLegacy)
	requireImportProvenance(t, db, legacy.ID, importNamesLegacy)
}

func TestImportProvenanceMigrationTriggerFailureIsAtomic(t *testing.T) {
	db := newCreditTestDB(t)
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	provider := newMigrationProvider(t, sqlDB)
	_, err = provider.DownTo(t.Context(), 22)
	require.NoError(t, err)
	require.NoError(t, db.Exec("CREATE TRIGGER actress_import_names_revoke AFTER UPDATE ON actresses BEGIN SELECT 1; END").Error)
	_, err = provider.Up(t.Context())
	require.Error(t, err)
	var count int64
	require.NoError(t, db.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='actress_import_name_provenance'").Scan(&count).Error)
	require.Zero(t, count)
	require.NoError(t, db.Exec("DROP TRIGGER actress_import_names_revoke").Error)
	_, err = provider.Up(t.Context())
	require.NoError(t, err)
	require.NoError(t, db.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type='trigger' AND name IN ('actress_import_names_revoke','actress_import_names_delete')").Scan(&count).Error)
	require.EqualValues(t, 2, count)
}

func TestImportEvidenceConcurrentRowsKeepQuarantine(t *testing.T) {
	db := newCreditTestDB(t)
	candidate := models.Actress{DMMID: 900001, JapaneseName: "Shared"}
	require.NoError(t, db.Create(&candidate).Error)
	require.NoError(t, db.Create(&models.Actress{Verified: true, JapaneseName: "Shared"}).Error)
	var wg sync.WaitGroup
	failures := make(chan error, 4)
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for row := 0; row < 8; row++ {
				err := retryOnLocked(func() error {
					incoming := models.Actress{DMMID: 1000 + worker*8 + row, JapaneseName: fmt.Sprintf("Imported %d %d", worker, row)}
					return NewActressRepository(db).ImportUpsert(t.Context(), &incoming)
				})
				if err != nil {
					failures <- err
					return
				}
			}
		}(worker)
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		require.NoError(t, err)
	}
	var count int64
	require.NoError(t, db.Model(&models.Actress{}).Count(&count).Error)
	require.EqualValues(t, 34, count)
	require.NoError(t, db.First(&candidate, candidate.ID).Error)
	require.True(t, candidate.AmbiguityQuarantined)
}

func TestImportCancelAfterEmptyCandidateRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cancel.db")
	db, err := New(&Config{Type: "sqlite", DSN: path, LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	repo := NewActressRepository(db)
	first := models.Actress{DMMID: 100, JapaneseName: "First"}
	require.NoError(t, repo.ImportUpsert(t.Context(), &first))
	// Explicit pending repair keeps the oracle fault/cancellation path exercised.
	require.NoError(t, db.Exec("UPDATE actress_quarantine_state SET revision=revision+1").Error)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	seen := false
	require.NoError(t, db.Callback().Query().After("gorm:query").Register("test:cancel", func(tx *gorm.DB) {
		if tx.Statement.Table == "actresses" && strings.Contains(tx.Statement.SQL.String(), "verified = ?") && tx.RowsAffected == 0 {
			seen = true
			cancel()
		}
	}))
	err = repo.ImportUpsert(ctx, &models.Actress{DMMID: 101, JapaneseName: "Second"})
	require.NoError(t, db.Callback().Query().Remove("test:cancel"))
	require.True(t, seen)
	require.Error(t, err)
	var rows []models.Actress
	require.NoError(t, db.Order("id").Find(&rows).Error)
	require.Len(t, rows, 1)
	require.Equal(t, first.ID, rows[0].ID)
}

func TestActressImportSummaryRecord(t *testing.T) {
	var summary ActressImportSummary

	summary.Record(nil, errors.New("nil result error"))
	summary.Record(&ActressImportResult{Outcome: "other"}, errors.New("non-conflict error"))
	summary.Record(&ActressImportResult{Outcome: "conflicted"}, ErrActressImportIdentityConflict)
	summary.Record(&ActressImportResult{Outcome: "created"}, nil)
	summary.Record(&ActressImportResult{Outcome: "updated"}, nil)
	summary.Record(&ActressImportResult{Outcome: "unchanged"}, nil)
	summary.Record(&ActressImportResult{Outcome: "protected"}, nil)
	summary.Record(&ActressImportResult{Outcome: "ignored"}, nil)

	assert.Equal(t, ActressImportSummary{
		Imported:   2,
		Skipped:    2,
		Errors:     3,
		Created:    1,
		Updated:    1,
		Unchanged:  1,
		Protected:  1,
		Conflicted: 1,
	}, summary)
}

func TestImportUserAliasSparsePreservesEntireIdentity(t *testing.T) {
	for _, verified := range []bool{false, true} {
		for _, fail := range []bool{false, true} {
			for _, sparse := range []bool{false, true} {
				t.Run(fmt.Sprintf("verified=%t/fail=%t/sparse=%t", verified, fail, sparse), func(t *testing.T) {
					db := newCreditTestDB(t)
					repo := NewActressRepository(db)
					a := models.Actress{DMMID: 0, FirstName: "", LastName: "Family", JapaneseName: "", ThumbURL: "manual.jpg", Aliases: "Old", Origin: ActressOriginUser, Verified: verified, AmbiguityQuarantined: true}
					require.NoError(t, db.Create(&a).Error)
					movie := models.Movie{ID: "ALIAS-001", ContentID: "alias001", RenderGeneration: 7}
					require.NoError(t, db.Create(&movie).Error)
					credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: a.ID, CreditedName: "Original evidence", UserOverride: true, Suppressed: true}
					require.NoError(t, db.Create(&credit).Error)
					alias := models.ActressAlias{AliasName: "Old claim", CanonicalName: "Family"}
					require.NoError(t, db.Create(&alias).Error)
					before, err := repo.FindByID(t.Context(), a.ID)
					require.NoError(t, err)
					if fail {
						require.NoError(t, db.Exec("CREATE TRIGGER fail_user_alias BEFORE UPDATE OF aliases ON actresses BEGIN SELECT RAISE(ABORT, 'alias metadata failure'); END").Error)
					}
					incoming := models.Actress{ID: a.ID, DMMID: 999, FirstName: "Forbidden", LastName: "Forbidden", JapaneseName: "Forbidden", ThumbURL: "forbidden.jpg", Aliases: "New"}
					if sparse {
						incoming = models.Actress{ID: a.ID, Aliases: "New"}
					}
					result, err := repo.ImportUpsertWithOptions(t.Context(), &incoming, ActressImportOptions{OverwriteNames: true})
					if fail {
						require.Error(t, err)
					} else {
						require.NoError(t, err)
						require.Equal(t, "updated", result.Outcome)
					}
					got, err := repo.FindByID(t.Context(), a.ID)
					require.NoError(t, err)
					if !fail {
						require.Equal(t, "New", got.Aliases)
						got.Aliases = before.Aliases
						got.UpdatedAt = before.UpdatedAt
						require.Equal(t, "New", incoming.Aliases)
						require.Empty(t, incoming.FirstName)
						require.Zero(t, incoming.DMMID)
					}
					require.Equal(t, before, got)
					var afterMovie models.Movie
					require.NoError(t, db.First(&afterMovie, "content_id = ?", movie.ContentID).Error)
					require.Equal(t, movie.RenderGeneration, afterMovie.RenderGeneration)
					require.Equal(t, movie.RenderDirty, afterMovie.RenderDirty)
					var afterCredit models.MovieCredit
					require.NoError(t, db.First(&afterCredit, credit.ID).Error)
					require.Equal(t, credit, afterCredit)
					var afterAliases []models.ActressAlias
					require.NoError(t, db.Find(&afterAliases).Error)
					require.Equal(t, []models.ActressAlias{alias}, afterAliases)
				})
			}
		}
	}
}

func TestAllowedCollisionResolutionMatrixMatchesValidator(t *testing.T) {
	all := []string{
		models.CollisionResolutionKeepIdentity,
		models.CollisionResolutionAdoptCanonical,
		models.CollisionResolutionAdoptAlias,
		models.CollisionResolutionReassign,
	}
	tests := []struct {
		name     string
		field    string
		status   string
		verified bool
		want     []string
	}{
		{name: "credited verified", field: models.CreditFieldCreditedName, status: models.CollisionStatusOpen, verified: true, want: all},
		{name: "credited candidate", field: models.CreditFieldCreditedName, status: models.CollisionStatusOpen, want: all},
		{name: "thumb verified", field: models.CreditFieldReportedThumb, status: models.CollisionStatusOpen, verified: true, want: []string{models.CollisionResolutionKeepIdentity, models.CollisionResolutionAdoptCanonical, models.CollisionResolutionReassign}},
		{name: "thumb candidate", field: models.CreditFieldReportedThumb, status: models.CollisionStatusOpen, want: []string{models.CollisionResolutionKeepIdentity, models.CollisionResolutionAdoptCanonical, models.CollisionResolutionReassign}},
		{name: "identity verified", field: models.CreditFieldIdentityLink, status: models.CollisionStatusOpen, verified: true, want: []string{models.CollisionResolutionKeepIdentity, models.CollisionResolutionAdoptCanonical, models.CollisionResolutionReassign}},
		{name: "identity candidate", field: models.CreditFieldIdentityLink, status: models.CollisionStatusOpen, want: []string{models.CollisionResolutionAdoptCanonical, models.CollisionResolutionReassign}},
		{name: "closed row", field: models.CreditFieldCreditedName, status: models.CollisionStatusResolved, verified: true, want: []string{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			collision := &models.CreditCollision{Field: tc.field, Status: tc.status}
			credit := &models.MovieCredit{Actress: &models.Actress{Verified: tc.verified}}
			allowed := AllowedCollisionResolutions(collision, credit)
			require.Equal(t, tc.want, allowed)
			allowedSet := make(map[string]bool, len(allowed))
			for _, resolution := range allowed {
				allowedSet[resolution] = true
			}
			for _, resolution := range all {
				targetID := uint(0)
				if resolution == models.CollisionResolutionReassign {
					targetID = 999
				}
				err := validateCollisionResolution(collision, credit, resolution, targetID)
				if allowedSet[resolution] {
					require.NoError(t, err, resolution)
				} else {
					require.Error(t, err, resolution)
				}
			}
		})
	}
}

func TestAllowedResolutionsErrorAndEmptyContracts(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		db := newCreditTestDB(t)
		got, err := NewCollisionService(db).AllowedResolutions(context.Background(), nil)
		require.NoError(t, err)
		require.Empty(t, got)
	})

	t.Run("query failure", func(t *testing.T) {
		db := newCreditTestDB(t)
		service := NewCollisionService(db)
		require.NoError(t, db.Close())
		_, err := service.AllowedResolutions(context.Background(), []models.CreditCollision{{ID: 1, CreditID: 1, Status: models.CollisionStatusOpen}})
		require.Error(t, err)
	})

	t.Run("missing credit", func(t *testing.T) {
		db := newCreditTestDB(t)
		_, err := NewCollisionService(db).AllowedResolutions(context.Background(), []models.CreditCollision{{ID: 1, CreditID: 999, Status: models.CollisionStatusOpen}})
		require.ErrorIs(t, err, ErrNotFound)
	})
}

func TestNormalizedAliasLookupFailureContracts(t *testing.T) {
	t.Run("empty alias does not query", func(t *testing.T) {
		db := newCreditTestDB(t)
		matched, err := aliasMatchesCanonicalTx(db.DB, "  ", &models.Actress{FirstName: "Canonical"})
		require.NoError(t, err)
		require.False(t, matched)
	})

	t.Run("backfill query failure", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.NoError(t, db.Close())
		require.Error(t, backfillActressAliasNameKeys(t.Context(), db.DB))
	})

	t.Run("backfill update failure rolls back", func(t *testing.T) {
		db := newCreditTestDB(t)
		alias := models.ActressAlias{AliasName: "Legacy Alias", CanonicalName: "Canonical"}
		require.NoError(t, db.Create(&alias).Error)
		require.NoError(t, db.Exec("UPDATE actress_aliases SET alias_name_key = '' WHERE id = ?", alias.ID).Error)
		require.NoError(t, db.Exec("CREATE TRIGGER fail_alias_key_backfill BEFORE UPDATE OF alias_name_key ON actress_aliases BEGIN SELECT RAISE(ABORT, 'injected'); END").Error)
		require.Error(t, backfillActressAliasNameKeys(t.Context(), db.DB))
		var key string
		require.NoError(t, db.Raw("SELECT alias_name_key FROM actress_aliases WHERE id = ?", alias.ID).Scan(&key).Error)
		require.Empty(t, key)
	})

	t.Run("startup reports backfill failure", func(t *testing.T) {
		db, err := New(&Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		db.skipTestMigrationSnapshot = true
		injectDatabaseCallbackError(t, db, "query", "actress_aliases", 1)
		err = db.RunMigrationsOnStartup(t.Context())
		require.ErrorContains(t, err, "backfill normalized actress alias keys")
	})
}

func TestNormalizedAliasConflictingOwnersFailClosedWithoutMutation(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressAliasRepository(db)
	first := models.ActressAlias{AliasName: "Stage Name", CanonicalName: "Owner A"}
	second := models.ActressAlias{AliasName: "  stage   name ", CanonicalName: "Owner B"}
	require.NoError(t, db.Create(&first).Error)
	require.NoError(t, db.Create(&second).Error)

	assertUnchanged := func(t *testing.T) {
		t.Helper()
		var aliases []models.ActressAlias
		require.NoError(t, db.Where("alias_name_key = ?", models.NormalizeActressNameKey("stage name")).Order("id").Find(&aliases).Error)
		require.Len(t, aliases, 2)
		require.Equal(t, []string{"Owner A", "Owner B"}, []string{aliases[0].CanonicalName, aliases[1].CanonicalName})
	}

	_, err := repo.FindByAliasName(t.Context(), " STAGE NAME ")
	require.ErrorIs(t, err, ErrActressAliasAmbiguous)
	_, err = repo.GetAliasMap(t.Context())
	require.ErrorIs(t, err, ErrActressAliasAmbiguous)
	_, err = findVerifiedByAliasTx(db.DB, "", "stage", "name")
	require.ErrorIs(t, err, ErrActressAliasAmbiguous)
	_, err = aliasMatchesCanonicalTx(db.DB, "stage name", &models.Actress{JapaneseName: "Owner A"})
	require.ErrorIs(t, err, ErrActressAliasAmbiguous)
	_, err = NewActressRepository(db).FindVerifiedByAlias(t.Context(), "stage name")
	require.ErrorIs(t, err, ErrActressAliasAmbiguous)
	err = repo.Create(t.Context(), &models.ActressAlias{AliasName: "stage name", CanonicalName: "Owner C"})
	require.ErrorIs(t, err, ErrActressAliasAmbiguous)
	err = repo.Upsert(t.Context(), &models.ActressAlias{AliasName: "stage name", CanonicalName: "Owner C"})
	require.ErrorIs(t, err, ErrActressAliasAmbiguous)
	err = db.Transaction(func(tx *gorm.DB) error {
		return repo.UpsertTx(tx, &models.ActressAlias{AliasName: "stage name", CanonicalName: "Owner C"})
	})
	require.ErrorIs(t, err, ErrActressAliasAmbiguous)
	err = db.Transaction(func(tx *gorm.DB) error {
		return upsertAliasTx(tx, &models.ActressAlias{AliasName: "stage name", CanonicalName: "Owner C"})
	})
	require.ErrorIs(t, err, ErrActressAliasAmbiguous)
	err = db.Transaction(func(tx *gorm.DB) error {
		return upsertActressAliases(tx, []string{"stage name"}, "Owner C")
	})
	require.ErrorIs(t, err, ErrActressAliasAmbiguous)
	require.ErrorIs(t, repo.Delete(t.Context(), "stage name"), ErrActressAliasAmbiguous)
	assertUnchanged(t)

	actress := models.Actress{DMMID: 91991, JapaneseName: "New Owner", Verified: true}
	require.NoError(t, db.Create(&actress).Error)
	err = db.Transaction(func(tx *gorm.DB) error {
		return transitionActressCanonicalNamesTx(tx, actress.ID, &models.Actress{JapaneseName: "Owner A"})
	})
	require.ErrorIs(t, err, ErrActressAliasAmbiguous)
	assertUnchanged(t)
}

func TestNormalizedAliasRepositoryFailureAndNoopContracts(t *testing.T) {
	t.Run("empty canonical has no aliases", func(t *testing.T) {
		db := newCreditTestDB(t)
		aliases, err := normalizedAliasesForCanonicalTx(db.DB, "  ")
		require.NoError(t, err)
		require.Empty(t, aliases)
	})

	t.Run("create reuses equivalent owner and rejects theft", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewActressAliasRepository(db)
		first := &models.ActressAlias{AliasName: "Create Alias", CanonicalName: "Owner A"}
		require.NoError(t, repo.Create(t.Context(), first))
		equivalent := &models.ActressAlias{AliasName: " create   alias ", CanonicalName: " owner   a "}
		require.NoError(t, repo.Create(t.Context(), equivalent))
		require.Equal(t, first.ID, equivalent.ID)
		err := repo.Create(t.Context(), &models.ActressAlias{AliasName: "CREATE ALIAS", CanonicalName: "Owner B"})
		require.ErrorIs(t, err, ErrActressAliasOwnershipConflict)
	})

	t.Run("create failure is wrapped", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.NoError(t, db.Exec("CREATE TRIGGER fail_alias_create BEFORE INSERT ON actress_aliases BEGIN SELECT RAISE(ABORT, 'injected create failure'); END").Error)
		err := NewActressAliasRepository(db).Create(t.Context(), &models.ActressAlias{AliasName: "Create Failure", CanonicalName: "Owner"})
		require.ErrorContains(t, err, "create actress alias")
	})

	t.Run("delete missing is idempotent", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.NoError(t, NewActressAliasRepository(db).Delete(t.Context(), "missing"))
	})

	t.Run("delete failure is wrapped", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewActressAliasRepository(db)
		require.NoError(t, repo.Create(t.Context(), &models.ActressAlias{AliasName: "Delete Failure", CanonicalName: "Owner"}))
		require.NoError(t, db.Exec("CREATE TRIGGER fail_alias_delete BEFORE DELETE ON actress_aliases BEGIN SELECT RAISE(ABORT, 'injected delete failure'); END").Error)
		err := repo.Delete(t.Context(), "delete failure")
		require.ErrorContains(t, err, "delete actress alias")
	})

	t.Run("alias map skips empty normalized key", func(t *testing.T) {
		db := newCreditTestDB(t)
		alias := models.ActressAlias{AliasName: "Temporary", CanonicalName: "Owner"}
		require.NoError(t, db.Create(&alias).Error)
		require.NoError(t, db.Exec("UPDATE actress_aliases SET alias_name = '', alias_name_key = '' WHERE id = ?", alias.ID).Error)
		got, err := NewActressAliasRepository(db).GetAliasMap(t.Context())
		require.NoError(t, err)
		require.Empty(t, got)
	})

	t.Run("verified canonical homonym is ambiguous", func(t *testing.T) {
		db := newCreditTestDB(t)
		for _, dmmID := range []int{91993, 91994} {
			require.NoError(t, db.Create(&models.Actress{DMMID: dmmID, JapaneseName: "Shared Owner", Verified: true}).Error)
		}
		require.NoError(t, NewActressAliasRepository(db).Create(t.Context(), &models.ActressAlias{AliasName: "Shared Alias", CanonicalName: "Shared Owner"}))
		_, err := NewActressRepository(db).FindVerifiedByAlias(t.Context(), "shared alias")
		require.ErrorIs(t, err, ErrActressAliasAmbiguous)
	})

	t.Run("canonical transition wraps post-retarget lookup failure", func(t *testing.T) {
		db := newCreditTestDB(t)
		actress := models.Actress{DMMID: 91995, JapaneseName: "New Owner", Verified: true}
		require.NoError(t, db.Create(&actress).Error)
		injectDatabaseCallbackError(t, db, "query", "actress_aliases", 2)
		err := db.Transaction(func(tx *gorm.DB) error {
			return transitionActressCanonicalNamesTx(tx, actress.ID, &models.Actress{JapaneseName: "Old Owner"})
		})
		require.ErrorContains(t, err, "find actress alias Old Owner")
	})
}

func TestAllowedResolutionsPropagatesActionContextFailure(t *testing.T) {
	t.Run("maps non-empty action context", func(t *testing.T) {
		_, service, _, collision := collisionFixture(t)
		got, err := service.AllowedResolutions(t.Context(), []models.CreditCollision{collision})
		require.NoError(t, err)
		require.NotEmpty(t, got[collision.ID])
	})

	db := newCreditTestDB(t)
	service := NewCollisionService(db)
	require.NoError(t, db.Close())
	rows := []models.CreditCollision{{ID: 1, CreditID: 1, Status: models.CollisionStatusOpen}}
	_, err := service.ActionContexts(t.Context(), rows)
	require.Error(t, err)
	_, err = service.AllowedResolutions(t.Context(), rows)
	require.Error(t, err)
}

func TestResolveCollisionLosesOpenStatusBeforeConditionalUpdate(t *testing.T) {
	db, service, _, collision := collisionFixture(t)
	callbackName := "test:close_collision_before_conditional_update"
	fired := false
	require.NoError(t, db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		if fired || tx.Statement.Table != "credit_collisions" {
			return
		}
		fired = true
		_ = tx.Exec("UPDATE credit_collisions SET status = ? WHERE id = ?", models.CollisionStatusResolved, collision.ID).Error
	}))
	t.Cleanup(func() { _ = db.Callback().Update().Remove(callbackName) })

	_, err := service.resolveTx(db.DB, collision.ID, models.CollisionResolutionKeepIdentity, 0)
	require.ErrorIs(t, err, ErrCollisionNotOpen)
	require.True(t, fired)
}

func TestImportUpsertUnreadableDMMIdentityFailsClosedAndRecovers(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	actor := models.Actress{DMMID: 991234, FirstName: "Old", LastName: "Family"}
	created, err := repo.ImportUpsertWithOptions(t.Context(), &actor, ActressImportOptions{})
	require.NoError(t, err)
	require.Equal(t, "created", created.Outcome)
	require.NotZero(t, actor.ID)
	require.True(t, actor.Verified)
	require.NoError(t, db.Create(&models.ActressTranslation{ActressID: actor.ID, Language: "en", DisplayName: "Translated"}).Error)
	require.NoError(t, db.Create(&models.ActressAlias{AliasName: "Stage Name", CanonicalName: "Family Old"}).Error)
	movie := models.Movie{ContentID: "unreadable-import-owner", ID: "UNREADABLE-OWNER", RenderGeneration: 4}
	require.NoError(t, db.Create(&movie).Error)
	require.NoError(t, db.Create(&models.MovieCredit{MovieContentID: movie.ContentID, ActressID: actor.ID, CreditedName: "Family Old", Origin: string(models.CreditOriginUser)}).Error)

	// SQLite's existing non-STRICT BOOLEAN column can contain externally
	// damaged data. Prove the actual native driver cannot hydrate this value
	// as a bool, rather than injecting a repository or query callback error.
	require.NoError(t, db.Exec("UPDATE actresses SET verified = ? WHERE id = ?", "not-a-boolean", actor.ID).Error)
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	var verified bool
	err = sqlDB.QueryRowContext(t.Context(), "SELECT verified FROM actresses WHERE id = ?", actor.ID).Scan(&verified)
	require.ErrorContains(t, err, "verified")
	require.ErrorContains(t, err, "bool")
	var storedValue, storedType string
	require.NoError(t, sqlDB.QueryRowContext(t.Context(), "SELECT CAST(verified AS TEXT), typeof(verified) FROM actresses WHERE id = ?", actor.ID).Scan(&storedValue, &storedType))
	require.Equal(t, "not-a-boolean", storedValue)
	require.Equal(t, "text", storedType)

	// Untyped row snapshots retain the damaged value and every persisted
	// column, including import provenance, without asking GORM to repair it.
	snapshot := func() map[string][]map[string]any {
		t.Helper()
		state := make(map[string][]map[string]any)
		for _, table := range []string{"actresses", "actress_aliases", "actress_translations", "movies", "movie_credits", "movie_actresses"} {
			rows, err := sqlDB.QueryContext(t.Context(), "SELECT * FROM "+table+" ORDER BY rowid ASC")
			require.NoError(t, err)
			defer func() { _ = rows.Close() }()
			columns, err := rows.Columns()
			require.NoError(t, err)
			for rows.Next() {
				values := make([]any, len(columns))
				destinations := make([]any, len(columns))
				for i := range values {
					destinations[i] = &values[i]
				}
				require.NoError(t, rows.Scan(destinations...))
				row := make(map[string]any, len(columns))
				for i, column := range columns {
					row[column] = values[i]
				}
				state[table] = append(state[table], row)
			}
			require.NoError(t, rows.Err())
			require.NoError(t, rows.Close())
		}
		return state
	}
	before := snapshot()
	incoming := models.Actress{DMMID: actor.DMMID, FirstName: " New ", LastName: "Family"}
	callerBefore := incoming
	result, err := repo.ImportUpsertWithOptions(t.Context(), &incoming, ActressImportOptions{OverwriteNames: true})
	require.Nil(t, result)
	require.ErrorContains(t, err, "find import match dmm 991234")
	require.ErrorContains(t, err, "verified")
	require.ErrorContains(t, err, "bool")
	require.Equal(t, callerBefore, incoming, "do not assign identity, trim names, or claim success on failed hydration")
	require.Equal(t, before, snapshot(), "do not mutate identity, aliases, translations, credits, or render state")

	// Repair only the malformed scalar, then repeat the same public request.
	require.NoError(t, db.Exec("UPDATE actresses SET verified = ? WHERE id = ?", true, actor.ID).Error)
	result, err = repo.ImportUpsertWithOptions(t.Context(), &incoming, ActressImportOptions{OverwriteNames: true})
	require.NoError(t, err)
	require.Equal(t, "updated", result.Outcome)
	require.Equal(t, actor.ID, incoming.ID)
	require.Equal(t, actor.DMMID, incoming.DMMID)
	require.Equal(t, "New", incoming.FirstName)
	require.True(t, incoming.Verified)
	var count int64
	require.NoError(t, db.Model(&models.Actress{}).Count(&count).Error)
	require.EqualValues(t, 1, count, "retry must update the same identity, not create a fallback duplicate")
	stored, err := repo.FindByID(t.Context(), actor.ID)
	require.NoError(t, err)
	require.Equal(t, incoming, *stored)
	var credit models.MovieCredit
	require.NoError(t, db.First(&credit, "movie_content_id = ?", movie.ContentID).Error)
	require.Equal(t, actor.ID, credit.ActressID)
	require.Equal(t, "Family New", credit.CreditedName)
	dirty, generation := tagRenderState(t, db, movie.ContentID)
	require.True(t, dirty)
	require.Equal(t, movie.RenderGeneration+1, generation)
}
