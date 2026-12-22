package database

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestUnicodeMigrationPreservesDifferentOwnersAsAmbiguous(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "unicode-conflict.db")
	cfg := &Config{Type: "sqlite", DSN: path, LogLevel: "silent"}
	db, err := New(cfg)
	require.NoError(t, err)
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	provider := newMigrationProvider(t, sqlDB)
	_, err = provider.UpTo(ctx, 18)
	require.NoError(t, err)
	require.NoError(t, db.Exec(
		"INSERT INTO actress_aliases (alias_name, canonical_name) VALUES (?, ?), (?, ?)",
		"が", "Owner A", "か\u3099", "Owner B",
	).Error)
	require.NoError(t, db.Close())
	db, err = New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(ctx))
	_, err = NewActressAliasRepository(db).FindByAliasName(ctx, "が")
	require.ErrorIs(t, err, ErrActressAliasAmbiguous)
	var count int64
	require.NoError(t, db.Model(&models.ActressAlias{}).Where("alias_name_key = ?", models.NormalizeActressNameKey("が")).Count(&count).Error)
	require.EqualValues(t, 2, count)
	owner := models.Actress{DMMID: 99101, JapaneseName: "Owner A", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&owner).Error)
	movie := creditMovie("unicode-ambiguous-gate", []models.MovieCredit{{
		CreditedName: "か\u3099", Scraped: models.Actress{DMMID: owner.DMMID},
	}})
	_, err = NewMovieRepository(db).Upsert(ctx, movie)
	require.ErrorIs(t, err, ErrActressAliasAmbiguous)
	movies := mustCount(t, db, &models.Movie{}, "content_id = ?", movie.ContentID)
	require.Zero(t, movies)
}

func TestAliasClaimDatabaseLockFailsClosed(t *testing.T) {
	db := newCreditTestDB(t)
	origDelay := lockRetryBaseDelay
	lockRetryBaseDelay = time.Millisecond
	t.Cleanup(func() { lockRetryBaseDelay = origDelay })
	name := "test:alias-claim-sqlite-busy"
	attempts := 0
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "actress_aliases" {
			attempts++
			_ = tx.AddError(sqlite3.Error{Code: sqlite3.ErrBusy})
		}
	}))
	t.Cleanup(func() { _ = db.Callback().Create().Remove(name) })
	err := NewActressAliasRepository(db).Create(t.Context(), &models.ActressAlias{AliasName: "Locked Alias", CanonicalName: "Owner"})
	require.Error(t, err)
	require.True(t, isLocked(err))
	require.NotErrorIs(t, err, ErrActressAliasOwnershipConflict)
	require.Equal(t, defaultLockRetries, attempts)
	count := mustCount(t, db, &models.ActressAlias{})
	require.Zero(t, count)
}

func TestCanonicalRetargetRejectsHomonymousIdentityAndRollsBack(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	first := models.Actress{DMMID: 88001, JapaneseName: "Shared Name", Verified: true, Origin: ActressOriginUser}
	second := models.Actress{DMMID: 88002, JapaneseName: "Shared Name", Verified: true, Origin: ActressOriginUser}
	mustCreate(t, db, &first, &second)
	alias := models.ActressAlias{AliasName: "Second Only Alias", CanonicalName: "Shared Name"}
	require.NoError(t, NewActressAliasRepository(db).Create(t.Context(), &alias))
	err := repo.RenameNameFields(t.Context(), first.ID, "", "", "First Renamed")
	require.ErrorIs(t, err, ErrActressAliasOwnershipConflict)
	var storedFirst models.Actress
	require.NoError(t, db.First(&storedFirst, first.ID).Error)
	require.Equal(t, "Shared Name", storedFirst.JapaneseName)
	var storedAlias models.ActressAlias
	require.NoError(t, db.First(&storedAlias, alias.ID).Error)
	require.Equal(t, "Shared Name", storedAlias.CanonicalName)
}

func TestRetargetProvenCanonicalAliasesRejectsUnprovenOwner(t *testing.T) {
	db := newCreditTestDB(t)
	err := retargetProvenCanonicalAliasesDeferredTx(db.DB, 0, 0, "Owner A", "Owner B", map[string]struct{}{})
	require.ErrorIs(t, err, ErrActressAliasOwnershipConflict)
}

func TestCanonicalRetargetIdentityProofFailureContracts(t *testing.T) {
	t.Run("owner verification query", func(t *testing.T) {
		db := newCreditTestDB(t)
		owner := models.Actress{JapaneseName: "Old Owner", Verified: true, Origin: ActressOriginUser}
		mustCreate(t, db, &owner)
		mustCreate(t, db, &models.ActressAlias{AliasName: "Old Alias", CanonicalName: owner.JapaneseName})
		injectDatabaseCallbackError(t, db, "query", "actresses", 1)
		err := retargetProvenCanonicalAliasesDeferredTx(db.DB, owner.ID, owner.ID, owner.JapaneseName, "New Owner", map[string]struct{}{models.NormalizeActressNameKey(owner.JapaneseName): {}})
		require.ErrorContains(t, err, "verify unique actress alias owner")
	})
	t.Run("snapshot outside merge pair", func(t *testing.T) {
		db := newCreditTestDB(t)
		target := models.Actress{JapaneseName: "New Owner", Verified: true, Origin: ActressOriginUser}
		require.NoError(t, db.Create(&target).Error)
		err := transitionActressCanonicalNamesForMergeTx(db.DB, target.ID, target.ID+1, &models.Actress{ID: target.ID + 2, JapaneseName: "Old Owner"})
		require.ErrorIs(t, err, ErrActressAliasOwnershipConflict)
	})
}

func TestCandidateNameKeyBackfillFailureContracts(t *testing.T) {
	t.Run("list", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.NoError(t, db.Close())
		require.Error(t, backfillActressCandidateNameKeys(t.Context(), db.DB))
	})
	for _, tc := range []struct {
		name, trigger string
		candidates    []models.Actress
	}{
		{"clear", "CREATE TRIGGER fail_candidate_key_clear BEFORE UPDATE OF name_key ON actresses WHEN NEW.name_key IS NULL BEGIN SELECT RAISE(ABORT, 'clear'); END", []models.Actress{{DMMID: 41901, JapaneseName: "Clear", NameKey: "clear", Origin: ActressOriginScrape}}},
		{"rekey", "CREATE TRIGGER fail_candidate_key_rekey BEFORE UPDATE OF name_key ON actresses WHEN NEW.name_key IS NOT NULL BEGIN SELECT RAISE(ABORT, 'rekey'); END", []models.Actress{{JapaneseName: "Ｒｅｋｅｙ", NameKey: "legacy-rekey", Origin: ActressOriginScrape}}},
		{"quarantine", "CREATE TRIGGER fail_candidate_key_quarantine BEFORE UPDATE OF ambiguity_quarantined ON actresses BEGIN SELECT RAISE(ABORT, 'quarantine'); END", []models.Actress{{JapaneseName: "が", NameKey: "が", Origin: ActressOriginScrape}, {JapaneseName: "か\u3099", NameKey: "か\u3099", Origin: ActressOriginScrape}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newCreditTestDB(t)
			for i := range tc.candidates {
				require.NoError(t, db.Create(&tc.candidates[i]).Error)
			}
			require.NoError(t, db.Exec(tc.trigger).Error)
			require.Error(t, backfillActressCandidateNameKeys(t.Context(), db.DB))
		})
	}
	t.Run("startup reports candidate backfill", func(t *testing.T) {
		db := newCreditTestDB(t)
		injectDatabaseCallbackError(t, db, "query", "actresses", 1)
		err := db.RunMigrationsOnStartup(t.Context())
		require.ErrorContains(t, err, "backfill normalized actress candidate keys")
	})
}

func TestImportUpsertFailsIfMatchedIdentityDisappearsBeforeTransaction(t *testing.T) {
	path := filepath.Join(t.TempDir(), "import-disappears.db")
	db, err := New(&Config{Type: "sqlite", DSN: path, LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	candidate := models.Actress{JapaneseName: "Candidate", Origin: ActressOriginScrape, NameKey: "candidate"}
	require.NoError(t, db.Create(&candidate).Error)
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	var once sync.Once
	require.NoError(t, db.Callback().Query().After("gorm:query").Register("test:delete_import_owner", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "actresses" {
			once.Do(func() {
				_, execErr := sqlDB.ExecContext(t.Context(), "DELETE FROM actresses WHERE id = ?", candidate.ID)
				require.NoError(t, execErr)
			})
		}
	}))
	err = NewActressRepository(db).ImportUpsert(t.Context(), &models.Actress{ID: candidate.ID, JapaneseName: "Imported"})
	require.ErrorContains(t, err, "load imported actress")
}
