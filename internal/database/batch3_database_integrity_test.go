package database

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/models"
)

func TestBatch3_P1_28_DuplicateKeyRecoveryWithRealSQLiteError(t *testing.T) {
	t.Run("raceRetryCreate recovers on real sqlite3 unique constraint", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.False(t, db.Config.TranslateError)
		existing := models.Genre{Name: "RealSQLiteDup"}
		require.NoError(t, db.Create(&existing).Error)

		incoming := models.Genre{Name: "RealSQLiteDup"}
		var reloaded models.Genre
		err := raceRetryCreate(db.DB, &incoming, func(tx *gorm.DB) error {
			return tx.Where("name = ?", "RealSQLiteDup").First(&reloaded).Error
		})
		require.NoError(t, err)
		assert.Equal(t, existing.ID, reloaded.ID)
	})

	t.Run("insertOrHandleDuplicateTx recovers on real sqlite3 unique constraint", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.False(t, db.Config.TranslateError)
		repo := NewMovieRepository(db)
		first := createTestMovie("DUP-SQLITE-001")
		require.NoError(t, repo.Create(context.Background(), first))

		incoming := createTestMovie("DUP-SQLITE-001")
		incoming.Title = "Updated After Race"
		var result *models.Movie
		err := db.Transaction(func(tx *gorm.DB) error {
			return repo.upserter.insertOrHandleDuplicateTx(tx, incoming, &result)
		})
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.Equal(t, "Updated After Race", result.Title)
	})

	t.Run("translation upsertTx recovers on real sqlite3 unique constraint without TranslateError", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.False(t, db.Config.TranslateError)
		genre, err := newGenreRepository(db).FindOrCreate(context.Background(), "TransRace")
		require.NoError(t, err)
		repo := newGenreTranslationRepository(db)

		winner := &models.GenreTranslation{GenreID: genre.ID, Language: "en", Name: "Winner", SourceName: "w"}
		name := "test:batch3-translation-race"
		seeded := false
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
			if !seeded && tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "genre_translations" {
				seeded = true
				require.NoError(t, db.Session(&gorm.Session{NewDB: true}).Exec(
					"INSERT INTO genre_translations (genre_id, language, name, source_name, created_at, updated_at) VALUES (?, ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)",
					winner.GenreID, winner.Language, winner.Name, winner.SourceName,
				).Error)
			}
		}))
		t.Cleanup(func() { _ = db.Callback().Create().Remove(name) })

		loser := &models.GenreTranslation{GenreID: genre.ID, Language: "en", Name: "LoserWinsUpdate", SourceName: "l"}
		require.NoError(t, repo.Upsert(context.Background(), loser))
		stored, err := repo.FindByGenreAndLanguage(context.Background(), genre.ID, "en")
		require.NoError(t, err)
		assert.Equal(t, "LoserWinsUpdate", stored.Name)
		assert.NotZero(t, loser.ID)
	})

	t.Run("ActressRepository.Merge maps real sqlite3 unique constraint to ErrActressMergeUniqueConstraint", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.False(t, db.Config.TranslateError)
		repo := NewActressRepository(db)
		target := models.Actress{DMMID: 41001, FirstName: "Target", Verified: true, Origin: ActressOriginUser}
		source := models.Actress{DMMID: 41002, FirstName: "Source", Verified: true, Origin: ActressOriginUser}
		require.NoError(t, db.Create(&target).Error)
		require.NoError(t, db.Create(&source).Error)

		name := "test:batch3-merge-unique-err"
		require.NoError(t, db.Callback().Update().Before("gorm:update").Register(name, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "actresses" {
				_ = tx.AddError(sqlite3.Error{Code: sqlite3.ErrConstraint, ExtendedCode: sqlite3.ErrConstraintUnique})
			}
		}))
		t.Cleanup(func() { _ = db.Callback().Update().Remove(name) })

		_, err := repo.Merge(context.Background(), target.ID, source.ID, map[string]string{"dmm_id": "target"})
		require.ErrorIs(t, err, ErrActressMergeUniqueConstraint)
	})
}

func TestBatch3_P1_29_NonUTCTimestampComparisons(t *testing.T) {
	t.Run("DeleteStaleCandidates compares normalized UTC datetimes", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewActressRepository(db)

		oldCand := models.Actress{FirstName: "OldCand", Verified: false, Origin: ActressOriginScrape}
		newCand := models.Actress{FirstName: "NewCand", Verified: false, Origin: ActressOriginScrape}
		require.NoError(t, db.Create(&oldCand).Error)
		require.NoError(t, db.Create(&newCand).Error)

		require.NoError(t, db.Exec("UPDATE actresses SET updated_at = ? WHERE id = ?", "2026-01-01T10:00:00+09:00", oldCand.ID).Error)
		require.NoError(t, db.Exec("UPDATE actresses SET updated_at = ? WHERE id = ?", "2026-01-01T14:00:00+09:00", newCand.ID).Error)

		est := time.FixedZone("EST", -5*3600)
		cutoff := time.Date(2025, 12, 31, 22, 0, 0, 0, est)
		pruned, err := repo.DeleteStaleCandidates(context.Background(), cutoff)
		require.NoError(t, err)
		assert.Equal(t, int64(1), pruned)

		var remaining []models.Actress
		require.NoError(t, db.Find(&remaining).Error)
		require.Len(t, remaining, 1)
		assert.Equal(t, newCand.ID, remaining[0].ID)
	})

	t.Run("DeleteOrganizedOlderThan compares normalized UTC datetimes", func(t *testing.T) {
		db := newDatabaseTestDB(t)
		repo := NewJobRepository(db)

		now := time.Now().UTC()
		oldJob := &models.Job{ID: "tz-old", Status: models.JobStatusOrganized, StartedAt: now, OrganizedAt: &now}
		newJob := &models.Job{ID: "tz-new", Status: models.JobStatusOrganized, StartedAt: now, OrganizedAt: &now}
		require.NoError(t, repo.Create(context.Background(), oldJob))
		require.NoError(t, repo.Create(context.Background(), newJob))

		require.NoError(t, db.Exec("UPDATE jobs SET organized_at = ? WHERE id = ?", "2026-01-01T10:00:00+09:00", oldJob.ID).Error)
		require.NoError(t, db.Exec("UPDATE jobs SET organized_at = ? WHERE id = ?", "2026-01-01T14:00:00+09:00", newJob.ID).Error)

		est := time.FixedZone("EST", -5*3600)
		cutoff := time.Date(2025, 12, 31, 22, 0, 0, 0, est)
		require.NoError(t, repo.DeleteOrganizedOlderThan(context.Background(), cutoff))

		list, err := repo.List(context.Background())
		require.NoError(t, err)
		require.Len(t, list, 1)
		assert.Equal(t, newJob.ID, list[0].ID)
	})
}

func TestBatch3_P1_30_ReconcileActressCollisionsAndSuppressedFilters(t *testing.T) {
	t.Run("reconcileActressCollisionsTx filters suppressed, skips by_suppression/by_removal, and guards identity_link on Verified", func(t *testing.T) {
		db := newCreditTestDB(t)
		candidate := models.Actress{JapaneseName: "候補女優", Verified: false, AmbiguityQuarantined: true, Origin: ActressOriginScrape}
		require.NoError(t, db.Create(&candidate).Error)

		movieA := models.Movie{ContentID: "p130a", ID: "P130-A", Title: "A"}
		movieB := models.Movie{ContentID: "p130b", ID: "P130-B", Title: "B"}
		movieC := models.Movie{ContentID: "p130c", ID: "P130-C", Title: "C"}
		movieD := models.Movie{ContentID: "p130d", ID: "P130-D", Title: "D"}
		for _, m := range []*models.Movie{&movieA, &movieB, &movieC, &movieD} {
			require.NoError(t, db.Create(m).Error)
		}

		suppressedCredit := models.MovieCredit{MovieContentID: movieA.ContentID, ActressID: candidate.ID, CreditedName: "候補女優", Suppressed: true}
		bySuppressionCredit := models.MovieCredit{MovieContentID: movieB.ContentID, ActressID: candidate.ID, CreditedName: "候補女優", Suppressed: false}
		byRemovalCredit := models.MovieCredit{MovieContentID: movieC.ContentID, ActressID: candidate.ID, CreditedName: "候補女優", Suppressed: false}
		openCredit := models.MovieCredit{MovieContentID: movieD.ContentID, ActressID: candidate.ID, CreditedName: "候補女優", Suppressed: false}
		for _, c := range []*models.MovieCredit{&suppressedCredit, &bySuppressionCredit, &byRemovalCredit, &openCredit} {
			require.NoError(t, db.Create(c).Error)
		}

		colSuppressed := models.CreditCollision{
			CreditID: suppressedCredit.ID, MovieContentID: movieA.ContentID, Field: models.CreditFieldIdentityLink,
			ReportedValue: "候補女優", CanonicalValue: "Old", Status: models.CollisionStatusResolved, Resolution: models.CollisionResolutionBySuppression,
		}
		colBySuppression := models.CreditCollision{
			CreditID: bySuppressionCredit.ID, MovieContentID: movieB.ContentID, Field: models.CreditFieldIdentityLink,
			ReportedValue: "候補女優", CanonicalValue: "Old", Status: models.CollisionStatusResolved, Resolution: models.CollisionResolutionBySuppression,
		}
		colByRemoval := models.CreditCollision{
			CreditID: byRemovalCredit.ID, MovieContentID: movieC.ContentID, Field: models.CreditFieldIdentityLink,
			ReportedValue: "候補女優", CanonicalValue: "Old", Status: models.CollisionStatusResolved, Resolution: models.CollisionResolutionByRemoval,
		}
		colOpenUnverified := models.CreditCollision{
			CreditID: openCredit.ID, MovieContentID: movieD.ContentID, Field: models.CreditFieldIdentityLink,
			ReportedValue: "候補女優", CanonicalValue: "Old", Status: models.CollisionStatusOpen,
		}
		for _, col := range []*models.CreditCollision{&colSuppressed, &colBySuppression, &colByRemoval, &colOpenUnverified} {
			require.NoError(t, db.Create(col).Error)
		}

		require.NoError(t, reconcileActressCollisionsTx(db.DB, candidate.ID))

		var gotSuppressed, gotBySupp, gotByRem, gotOpen models.CreditCollision
		require.NoError(t, db.First(&gotSuppressed, colSuppressed.ID).Error)
		require.NoError(t, db.First(&gotBySupp, colBySuppression.ID).Error)
		require.NoError(t, db.First(&gotByRem, colByRemoval.ID).Error)
		require.NoError(t, db.First(&gotOpen, colOpenUnverified.ID).Error)

		assert.Equal(t, models.CollisionStatusResolved, gotSuppressed.Status)
		assert.Equal(t, "Old", gotSuppressed.CanonicalValue)
		assert.Equal(t, models.CollisionStatusResolved, gotBySupp.Status)
		assert.Equal(t, models.CollisionResolutionBySuppression, gotBySupp.Resolution)
		assert.Equal(t, models.CollisionStatusResolved, gotByRem.Status)
		assert.Equal(t, models.CollisionResolutionByRemoval, gotByRem.Resolution)
		assert.Equal(t, models.CollisionStatusOpen, gotOpen.Status)

		require.NoError(t, db.Model(&models.Actress{}).Where("id = ?", candidate.ID).UpdateColumn("ambiguity_quarantined", false).Error)
		require.NoError(t, reconcileActressCollisionsTx(db.DB, candidate.ID))
		require.NoError(t, db.First(&gotOpen, colOpenUnverified.ID).Error)
		assert.Equal(t, models.CollisionStatusOpen, gotOpen.Status)

		require.NoError(t, db.Model(&models.Actress{}).Where("id = ?", candidate.ID).UpdateColumn("verified", true).Error)
		require.NoError(t, reconcileActressCollisionsTx(db.DB, candidate.ID))
		require.NoError(t, db.First(&gotOpen, colOpenUnverified.ID).Error)
		assert.Equal(t, models.CollisionStatusResolved, gotOpen.Status)
		assert.Equal(t, models.CollisionResolutionAdoptCanonical, gotOpen.Resolution)
	})

	t.Run("ActressRepository.Update preserves AmbiguityQuarantined", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewActressRepository(db)
		candidate := models.Actress{JapaneseName: "隔離候補", Verified: false, AmbiguityQuarantined: true, Origin: ActressOriginScrape}
		require.NoError(t, db.Create(&candidate).Error)
		movie := models.Movie{ContentID: "p130q", ID: "P130-Q", Title: "Q"}
		require.NoError(t, db.Create(&movie).Error)
		credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: candidate.ID, CreditedName: "隔離候補"}
		require.NoError(t, db.Create(&credit).Error)
		col := models.CreditCollision{
			CreditID: credit.ID, MovieContentID: movie.ContentID, Field: models.CreditFieldIdentityLink,
			ReportedValue: "隔離候補", CanonicalValue: "隔離候補", Status: models.CollisionStatusOpen,
		}
		require.NoError(t, db.Create(&col).Error)

		incoming := candidate
		incoming.ThumbURL = "https://example.com/new.jpg"
		incoming.AmbiguityQuarantined = false
		require.NoError(t, repo.Update(context.Background(), &incoming))

		var stored models.Actress
		require.NoError(t, db.First(&stored, candidate.ID).Error)
		assert.True(t, stored.AmbiguityQuarantined)
		var storedCol models.CreditCollision
		require.NoError(t, db.First(&storedCol, col.ID).Error)
		assert.Equal(t, models.CollisionStatusOpen, storedCol.Status)
	})

	t.Run("CreditCollisionRepository open queries filter suppressed credits", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewCreditCollisionRepository(db)
		actress := models.Actress{JapaneseName: "抑制テスト", Verified: true, Origin: ActressOriginUser}
		require.NoError(t, db.Create(&actress).Error)
		movie := models.Movie{ContentID: "p130supp", ID: "P130-SUPP", Title: "Supp"}
		require.NoError(t, db.Create(&movie).Error)

		suppressedCredit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: actress.ID, CreditedName: "A", Suppressed: true}
		require.NoError(t, db.Create(&suppressedCredit).Error)
		col := models.CreditCollision{
			CreditID: suppressedCredit.ID, MovieContentID: movie.ContentID, Field: models.CreditFieldCreditedName,
			ReportedValue: "Other", CanonicalValue: "抑制テスト", Status: models.CollisionStatusOpen,
		}
		require.NoError(t, db.Create(&col).Error)

		list, err := repo.ListOpenByMovie(context.Background(), movie.ContentID)
		require.NoError(t, err)
		assert.Empty(t, list)

		txList, err := repo.ListOpenByMovieTx(db.DB, movie.ContentID)
		require.NoError(t, err)
		assert.Empty(t, txList)

		has, err := repo.HasOpenForMovie(context.Background(), movie.ContentID)
		require.NoError(t, err)
		assert.False(t, has)

		byActress, err := repo.ListOpenByActress(context.Background(), actress.ID)
		require.NoError(t, err)
		assert.Empty(t, byActress)
	})
}

func TestBatch3_P2_46_ClaimNormalizedActressAliasRaceAndLock(t *testing.T) {
	t.Run("transient SQLITE_BUSY retries and succeeds", func(t *testing.T) {
		db := newCreditTestDB(t)
		origDelay := lockRetryBaseDelay
		lockRetryBaseDelay = time.Millisecond
		t.Cleanup(func() { lockRetryBaseDelay = origDelay })

		attempts := 0
		name := "test:batch3-alias-busy-once"
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "actress_aliases" {
				attempts++
				if attempts == 1 {
					_ = tx.AddError(sqlite3.Error{Code: sqlite3.ErrBusy})
				}
			}
		}))
		t.Cleanup(func() { _ = db.Callback().Create().Remove(name) })

		alias := &models.ActressAlias{AliasName: "Retry Alias", CanonicalName: "Owner A"}
		require.NoError(t, NewActressAliasRepository(db).Create(context.Background(), alias))
		assert.Equal(t, 2, attempts)
		assert.NotZero(t, alias.ID)
	})

	t.Run("duplicate key on create re-queries and succeeds idempotently for same owner", func(t *testing.T) {
		db := newCreditTestDB(t)
		seeded := false
		name := "test:batch3-alias-dup-same"
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
			if !seeded && tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "actress_aliases" {
				seeded = true
				require.NoError(t, db.Session(&gorm.Session{NewDB: true}).Create(&models.ActressAlias{
					AliasName: "SameRaceAlias", CanonicalName: "Owner Same",
				}).Error)
			}
		}))
		t.Cleanup(func() { _ = db.Callback().Create().Remove(name) })

		claim := &models.ActressAlias{AliasName: "SameRaceAlias", CanonicalName: " owner same "}
		require.NoError(t, claimNormalizedActressAliasTx(db.DB, claim))
		assert.NotZero(t, claim.ID)
	})

	t.Run("duplicate key on create returns conflict for different owner", func(t *testing.T) {
		db := newCreditTestDB(t)
		seeded := false
		name := "test:batch3-alias-dup-diff"
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
			if !seeded && tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "actress_aliases" {
				seeded = true
				require.NoError(t, db.Session(&gorm.Session{NewDB: true}).Create(&models.ActressAlias{
					AliasName: "DiffRaceAlias", CanonicalName: "Owner A",
				}).Error)
			}
		}))
		t.Cleanup(func() { _ = db.Callback().Create().Remove(name) })

		claim := &models.ActressAlias{AliasName: "DiffRaceAlias", CanonicalName: "Owner B"}
		err := claimNormalizedActressAliasTx(db.DB, claim)
		require.ErrorIs(t, err, ErrActressAliasOwnershipConflict)
	})

	t.Run("duplicate key reload miss returns wrapped find error", func(t *testing.T) {
		db := newCreditTestDB(t)
		name := "test:batch3-alias-dup-miss"
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "actress_aliases" {
				_ = tx.AddError(sqlite3.Error{Code: sqlite3.ErrConstraint, ExtendedCode: sqlite3.ErrConstraintUnique})
			}
		}))
		t.Cleanup(func() { _ = db.Callback().Create().Remove(name) })

		claim := &models.ActressAlias{AliasName: "GhostAlias", CanonicalName: "Owner"}
		err := claimNormalizedActressAliasTx(db.DB, claim)
		require.Error(t, err)
		assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
	})
}

func TestBatch3_P2_47_ResolveActressGroupDuplicateReload(t *testing.T) {
	t.Run("reload miss with nil error returns ErrRecordNotFound", func(t *testing.T) {
		db := newCreditTestDB(t)
		name := "test:batch3-resolve-miss-nil"
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "actresses" {
				_ = tx.AddError(sqlite3.Error{Code: sqlite3.ErrConstraint, ExtendedCode: sqlite3.ErrConstraintUnique})
			}
		}))
		t.Cleanup(func() { _ = db.Callback().Create().Remove(name) })

		lookup := func(*gorm.DB, *models.Actress) (models.Actress, bool, error) {
			return models.Actress{}, false, nil
		}
		actresses := []models.Actress{{DMMID: 777101, FirstName: "Ghost"}}
		err := NewMovieRepository(db).upserter.resolveActressGroup(db.DB, actresses, []actressGroupEntry{{index: 0, act: &actresses[0]}}, lookup)
		require.ErrorIs(t, err, gorm.ErrRecordNotFound)
		assert.Zero(t, actresses[0].ID)
	})

	t.Run("idGroup stale PK recovers via lookupActressByName on unique constraint", func(t *testing.T) {
		db := newCreditTestDB(t)
		existing := models.Actress{DMMID: 777202, LastName: "Existing", Verified: true, Origin: ActressOriginUser}
		require.NoError(t, db.Create(&existing).Error)

		actresses := []models.Actress{{ID: 999999, DMMID: 777202, FirstName: "Recovered", LastName: "Existing"}}
		err := NewMovieRepository(db).upserter.resolveActressGroup(db.DB, actresses, []actressGroupEntry{{index: 0, act: &actresses[0]}}, lookupActressByID)
		require.NoError(t, err)
		assert.Equal(t, existing.ID, actresses[0].ID)
		assert.Equal(t, "Recovered", actresses[0].FirstName)
	})
}

func TestBatch3_P2_48_AtomicUpsertsAndLockRetry(t *testing.T) {
	t.Run("concurrent atomic upserts succeed on file-backed SQLite", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "atomic-upserts.db")
		db, err := New(&Config{Type: "sqlite", DSN: dbPath, LogLevel: "silent"})
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		require.NoError(t, db.RunMigrationsOnStartup(context.Background()))

		mappingRepo := NewContentIDMappingRepository(db)
		genreRepo := NewGenreReplacementRepository(db)
		wordRepo := NewWordReplacementRepository(db)

		const workers = 8
		var wg sync.WaitGroup
		errCh := make(chan error, workers*3)
		start := make(chan struct{})
		for i := 0; i < workers; i++ {
			i := i
			wg.Add(3)
			go func() {
				defer wg.Done()
				<-start
				errCh <- mappingRepo.Create(context.Background(), &models.ContentIDMapping{
					SearchID:  "CONC-001",
					ContentID: fmt.Sprintf("conc00%d", i),
					Source:    "dmm",
				})
			}()
			go func() {
				defer wg.Done()
				<-start
				errCh <- genreRepo.Upsert(context.Background(), &models.GenreReplacement{
					Original:    "ConcGenre",
					Replacement: fmt.Sprintf("Genre-%d", i),
				})
			}()
			go func() {
				defer wg.Done()
				<-start
				errCh <- wordRepo.Upsert(context.Background(), &models.WordReplacement{
					Original:    "ConcWord",
					Replacement: fmt.Sprintf("Word-%d", i),
					MatchMode:   models.MatchModeLiteral,
				})
			}()
		}
		close(start)
		wg.Wait()
		close(errCh)
		for err := range errCh {
			require.NoError(t, err)
		}

		var mCount, gCount, wCount int64
		require.NoError(t, db.Model(&models.ContentIDMapping{}).Where("search_id = ?", "CONC-001").Count(&mCount).Error)
		require.NoError(t, db.Model(&models.GenreReplacement{}).Where("original = ?", "ConcGenre").Count(&gCount).Error)
		require.NoError(t, db.Model(&models.WordReplacement{}).Where("original = ?", "ConcWord").Count(&wCount).Error)
		assert.Equal(t, int64(1), mCount)
		assert.Equal(t, int64(1), gCount)
		assert.Equal(t, int64(1), wCount)
	})

	t.Run("retryOnLocked retries transient SQLITE_BUSY for all three upserts", func(t *testing.T) {
		db := newDatabaseTestDB(t)
		origDelay := lockRetryBaseDelay
		lockRetryBaseDelay = time.Millisecond
		t.Cleanup(func() { lockRetryBaseDelay = origDelay })

		hits := map[string]int{}
		name := "test:batch3-atomic-busy"
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Schema != nil {
				tbl := tx.Statement.Schema.Table
				if tbl == "content_id_mappings" || tbl == "genre_replacements" || tbl == "word_replacements" {
					hits[tbl]++
					if hits[tbl] == 1 {
						_ = tx.AddError(sqlite3.Error{Code: sqlite3.ErrBusy})
					}
				}
			}
		}))
		t.Cleanup(func() { _ = db.Callback().Create().Remove(name) })

		m := &models.ContentIDMapping{SearchID: "lock-01", ContentID: "lock001", Source: "dmm"}
		require.NoError(t, NewContentIDMappingRepository(db).Create(context.Background(), m))
		assert.Equal(t, 2, hits["content_id_mappings"])
		assert.NotZero(t, m.ID)

		g := &models.GenreReplacement{Original: "LockGenre", Replacement: "Fixed"}
		require.NoError(t, NewGenreReplacementRepository(db).Upsert(context.Background(), g))
		assert.Equal(t, 2, hits["genre_replacements"])
		assert.NotZero(t, g.ID)

		w := &models.WordReplacement{Original: "LockWord", Replacement: "Fixed", MatchMode: models.MatchModeWildcard}
		require.NoError(t, NewWordReplacementRepository(db).Upsert(context.Background(), w))
		assert.Equal(t, 2, hits["word_replacements"])
		assert.NotZero(t, w.ID)
	})

	t.Run("upserting loaded replacement refreshes UpdatedAt", func(t *testing.T) {
		db := newDatabaseTestDB(t)
		ctx := context.Background()
		past := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)

		genreRepo := NewGenreReplacementRepository(db)
		g := &models.GenreReplacement{Original: "OldGenre", Replacement: "V1", UpdatedAt: past}
		require.NoError(t, genreRepo.Create(ctx, g))
		require.NoError(t, db.Model(&models.GenreReplacement{}).Where("id = ?", g.ID).Update("updated_at", past).Error)
		loadedG, err := genreRepo.FindByOriginal(ctx, "OldGenre")
		require.NoError(t, err)
		loadedG.Replacement = "V2"
		require.NoError(t, genreRepo.Upsert(ctx, loadedG))
		assert.True(t, loadedG.UpdatedAt.After(past))
		reloadedG, err := genreRepo.FindByOriginal(ctx, "OldGenre")
		require.NoError(t, err)
		assert.True(t, reloadedG.UpdatedAt.After(past))

		wordRepo := NewWordReplacementRepository(db)
		w := &models.WordReplacement{Original: "OldWord", Replacement: "V1", MatchMode: models.MatchModeLiteral, UpdatedAt: past}
		require.NoError(t, wordRepo.Create(ctx, w))
		require.NoError(t, db.Model(&models.WordReplacement{}).Where("id = ?", w.ID).Update("updated_at", past).Error)
		loadedW, err := wordRepo.FindByOriginal(ctx, "OldWord")
		require.NoError(t, err)
		loadedW.Replacement = "V2"
		require.NoError(t, wordRepo.Upsert(ctx, loadedW))
		assert.True(t, loadedW.UpdatedAt.After(past))
		reloadedW, err := wordRepo.FindByOriginal(ctx, "OldWord")
		require.NoError(t, err)
		assert.True(t, reloadedW.UpdatedAt.After(past))
	})
}

func TestBatch3_P2_49_DeleteOrganizedOlderThanNoHookDoesNotWedgePruning(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewJobRepository(db)
	opRepo := NewBatchFileOperationRepository(db)

	organizedAt := time.Now().UTC().Add(-48 * time.Hour)
	job := &models.Job{ID: "p249-unwedged", Status: models.JobStatusOrganized, StartedAt: organizedAt, OrganizedAt: &organizedAt}
	require.NoError(t, repo.Create(context.Background(), job))
	require.NoError(t, opRepo.Create(context.Background(), &models.BatchFileOperation{
		BatchJobID:     job.ID,
		OriginalPath:   "/p249/src",
		NewPath:        "/p249/dst",
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{Destination: "/p249/dst", Backup: "/p249/dst.bak"}}}),
	}))

	err := repo.DeleteOrganizedOlderThan(context.Background(), time.Now().UTC().Add(-24*time.Hour))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cleanup hook is not configured")

	found, err := repo.FindByID(context.Background(), job.ID)
	require.NoError(t, err)
	assert.Equal(t, models.JobStatusOrganized, found.Status)

	hookCalled := false
	repo.SetOrganizedJobPruneHook(func(_ context.Context, ops []models.BatchFileOperation) error {
		hookCalled = len(ops) == 1
		return nil
	})
	require.NoError(t, repo.DeleteOrganizedOlderThan(context.Background(), time.Now().UTC().Add(-24*time.Hour)))
	assert.True(t, hookCalled)
	_, err = repo.FindByID(context.Background(), job.ID)
	require.ErrorIs(t, err, ErrNotFound)
}

func TestBatch3_P2_50_UpsertWithoutRendererRunsQuarantineBeforeReload(t *testing.T) {
	db := newCreditTestDB(t)
	movieRepo := NewMovieRepository(db)
	ctx := context.Background()

	candidate := models.Actress{DMMID: 99501, JapaneseName: "重複女優A", Verified: false, Origin: ActressOriginScrape}
	require.NoError(t, db.Create(&candidate).Error)

	movie := createTestMovie("P250-001")
	movie.Credits = []models.MovieCredit{
		{
			CreditedName:         "重複女優A",
			CreditedJapaneseName: "重複女優A",
			Source:               "dmm",
			Scraped:              models.Actress{DMMID: 99501, JapaneseName: "重複女優A"},
		},
	}
	first, err := movieRepo.Upsert(ctx, movie)
	require.NoError(t, err)
	require.Len(t, first.Actresses, 1)

	verifiedOwner := models.Actress{JapaneseName: "重複女優A", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&verifiedOwner).Error)

	movie2 := createTestMovie("P250-001")
	movie2.Credits = []models.MovieCredit{
		{
			CreditedName:         "重複女優A",
			CreditedJapaneseName: "重複女優A",
			Source:               "dmm",
			Scraped:              models.Actress{DMMID: 99501, JapaneseName: "重複女優A"},
		},
	}
	second, err := movieRepo.Upsert(ctx, movie2)
	require.NoError(t, err)

	var persisted models.Movie
	require.NoError(t, db.Preload("Actresses").First(&persisted, "content_id = ?", second.ContentID).Error)
	assert.Empty(t, second.Actresses)
	assert.Empty(t, persisted.Actresses)
	assert.True(t, second.RenderDirty)
	assert.Equal(t, persisted.RenderGeneration, second.RenderGeneration)
	assert.Greater(t, second.RenderGeneration, first.RenderGeneration)

	collisions, err := NewCreditCollisionRepository(db).ListOpenByMovie(ctx, second.ContentID)
	require.NoError(t, err)
	require.NotEmpty(t, collisions)
	assert.Equal(t, models.CreditFieldIdentityLink, collisions[0].Field)
}

func TestBatch3_P2_51_MovieUpdateOmitsRenderState(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewMovieRepository(db)
	ctx := context.Background()

	movie := createTestMovie("P251-001")
	require.NoError(t, repo.Create(ctx, movie))
	require.NoError(t, db.Model(&models.Movie{}).Where("content_id = ?", movie.ContentID).Updates(map[string]any{
		"render_dirty":      true,
		"render_generation": 5,
	}).Error)

	stale := createTestMovie("P251-001")
	stale.Title = "Changed Title"
	stale.RenderDirty = false
	stale.RenderGeneration = 0
	require.NoError(t, repo.Update(ctx, stale))

	var stored models.Movie
	require.NoError(t, db.First(&stored, "content_id = ?", movie.ContentID).Error)
	assert.Equal(t, "Changed Title", stored.Title)
	assert.True(t, stored.RenderDirty)
	assert.Equal(t, int64(6), stored.RenderGeneration)

	unchanged := createTestMovie("P251-001")
	unchanged.Title = "Changed Title"
	unchanged.RenderDirty = false
	unchanged.RenderGeneration = 0
	require.NoError(t, repo.Update(ctx, unchanged))

	require.NoError(t, db.First(&stored, "content_id = ?", movie.ContentID).Error)
	assert.True(t, stored.RenderDirty)
	assert.Equal(t, int64(6), stored.RenderGeneration)
}

func TestBatch3_P2_52_MovieDeleteByContentIDAndLegacyTags(t *testing.T) {
	t.Run("deletes by content_id and removes unambiguous legacy tags", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewMovieRepository(db)
		ctx := context.Background()

		movie := &models.Movie{ContentID: "p2520001", ID: "P252-001", Title: "Delete By CID"}
		require.NoError(t, repo.Create(ctx, movie))
		require.NoError(t, db.Create(&models.MovieTag{MovieID: movie.ContentID, Tag: "canonical-tag"}).Error)
		require.NoError(t, db.Create(&models.MovieTag{MovieID: movie.ID, Tag: "legacy-tag"}).Error)

		require.NoError(t, repo.Delete(ctx, movie.ContentID))

		_, err := repo.FindByContentID(ctx, movie.ContentID)
		require.ErrorIs(t, err, ErrNotFound)
		var tagCount int64
		require.NoError(t, db.Model(&models.MovieTag{}).Where("movie_id IN ?", []string{movie.ContentID, movie.ID}).Count(&tagCount).Error)
		assert.Zero(t, tagCount)
	})

	t.Run("preserves ambiguous legacy tags shared with another movie", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewMovieRepository(db)
		ctx := context.Background()

		movieA := &models.Movie{ContentID: "p252ambigA", ID: "P252-DUP", Title: "A"}
		movieB := &models.Movie{ContentID: "p252ambigB", ID: "P252-DUP", Title: "B"}
		require.NoError(t, repo.Create(ctx, movieA))
		require.NoError(t, repo.Create(ctx, movieB))
		require.NoError(t, db.Create(&models.MovieTag{MovieID: movieA.ContentID, Tag: "tagA"}).Error)
		require.NoError(t, db.Create(&models.MovieTag{MovieID: movieB.ContentID, Tag: "tagB"}).Error)
		require.NoError(t, db.Create(&models.MovieTag{MovieID: "P252-DUP", Tag: "shared-legacy"}).Error)

		require.NoError(t, repo.Delete(ctx, movieA.ContentID))

		var remaining []models.MovieTag
		require.NoError(t, db.Order("movie_id ASC").Find(&remaining).Error)
		require.Len(t, remaining, 2)
		assert.Equal(t, "P252-DUP", remaining[0].MovieID)
		assert.Equal(t, movieB.ContentID, remaining[1].MovieID)
	})
}

func TestBatch3_P3_8_TokenRegenerateTOCTOUAndDeterministicOrdering(t *testing.T) {
	t.Run("Regenerate returns ErrNotFound if revoked concurrently before update", func(t *testing.T) {
		db := newDatabaseTestDB(t)
		repo := NewApiTokenRepository(db)
		ctx := context.Background()

		token := &models.ApiToken{ID: "toctou-tok", Name: "race", TokenHash: "oldhash", TokenPrefix: "oldpref"}
		require.NoError(t, repo.Create(ctx, token))

		revoked := false
		name := "test:batch3-token-revoke-race"
		require.NoError(t, db.Callback().Update().Before("gorm:update").Register(name, func(tx *gorm.DB) {
			if !revoked && tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "api_tokens" {
				revoked = true
				require.NoError(t, db.Session(&gorm.Session{NewDB: true}).Exec(
					"UPDATE api_tokens SET revoked_at = CURRENT_TIMESTAMP WHERE id = ?", token.ID,
				).Error)
			}
		}))
		t.Cleanup(func() { _ = db.Callback().Update().Remove(name) })

		res, err := repo.Regenerate(ctx, token.ID, "newhash", "newpref")
		require.Nil(t, res)
		require.ErrorIs(t, err, ErrNotFound)

		stored, err := repo.FindByID(ctx, token.ID)
		require.NoError(t, err)
		assert.Equal(t, "oldhash", stored.TokenHash)
		assert.Equal(t, "oldpref", stored.TokenPrefix)
		assert.NotNil(t, stored.RevokedAt)
	})

	t.Run("EventRepository.FindFiltered handles limit<=0 and breaks timestamp ties by id DESC", func(t *testing.T) {
		db := newDatabaseTestDB(t)
		repo := NewEventRepository(db)
		ctx := context.Background()
		ts := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
		for i := 1; i <= 3; i++ {
			require.NoError(t, repo.Create(ctx, &models.Event{
				EventType: models.EventCategorySystem,
				Severity:  models.SeverityInfo,
				Source:    "tie",
				Message:   fmt.Sprintf("ev-%d", i),
				CreatedAt: ts,
			}))
		}

		all, err := repo.FindFiltered(ctx, EventFilter{Source: "tie"}, 0, 0)
		require.NoError(t, err)
		require.Len(t, all, 3)
		assert.Equal(t, []string{"ev-3", "ev-2", "ev-1"}, []string{all[0].Message, all[1].Message, all[2].Message})

		listed, err := repo.List(ctx, 10, 0)
		require.NoError(t, err)
		require.Len(t, listed, 3)
		assert.Equal(t, []string{"ev-3", "ev-2", "ev-1"}, []string{listed[0].Message, listed[1].Message, listed[2].Message})
	})

	t.Run("HistoryRepository.ListFiltered breaks timestamp ties by id DESC", func(t *testing.T) {
		db := newDatabaseTestDB(t)
		repo := NewHistoryRepository(db)
		ctx := context.Background()
		ts := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
		for i := 1; i <= 3; i++ {
			require.NoError(t, repo.Create(ctx, &models.History{
				MovieID:   fmt.Sprintf("HIST-%d", i),
				Operation: models.HistoryOpScrape,
				Status:    models.HistoryStatusSuccess,
				CreatedAt: ts,
			}))
		}

		rows, err := repo.ListFiltered(ctx, HistoryFilter{Operation: models.HistoryOpScrape}, 10, 0)
		require.NoError(t, err)
		require.Len(t, rows, 3)
		assert.Equal(t, []string{"HIST-3", "HIST-2", "HIST-1"}, []string{rows[0].MovieID, rows[1].MovieID, rows[2].MovieID})
	})
}

func TestBatch3_P3_9_RetargetAliasesDeletesSelfReferentialRows(t *testing.T) {
	t.Run("deletes alias matching new canonical and updates remaining aliases", func(t *testing.T) {
		db := newCreditTestDB(t)
		actress := models.Actress{JapaneseName: "Old Stage", Verified: true, Origin: ActressOriginUser}
		require.NoError(t, db.Create(&actress).Error)
		aliasRepo := NewActressAliasRepository(db)
		require.NoError(t, aliasRepo.Create(context.Background(), &models.ActressAlias{AliasName: "Ｎｅｗ　Ｓｔａｇｅ", CanonicalName: "Old Stage"}))
		require.NoError(t, aliasRepo.Create(context.Background(), &models.ActressAlias{AliasName: "Third Name", CanonicalName: "Old Stage"}))

		proof := map[string]struct{}{models.NormalizeActressNameKey("Old Stage"): {}}
		require.NoError(t, retargetProvenCanonicalAliasesDeferredTx(db.DB, actress.ID, actress.ID, "Old Stage", "New Stage", proof))

		var remaining []models.ActressAlias
		require.NoError(t, db.Order("id ASC").Find(&remaining).Error)
		require.Len(t, remaining, 1)
		assert.Equal(t, "Third Name", remaining[0].AliasName)
		assert.Equal(t, "New Stage", remaining[0].CanonicalName)
	})

	t.Run("propagates delete error when deleting self-referential alias fails", func(t *testing.T) {
		db := newCreditTestDB(t)
		actress := models.Actress{JapaneseName: "Old Stage", Verified: true, Origin: ActressOriginUser}
		require.NoError(t, db.Create(&actress).Error)
		require.NoError(t, NewActressAliasRepository(db).Create(context.Background(), &models.ActressAlias{AliasName: "New Stage", CanonicalName: "Old Stage"}))
		require.NoError(t, db.Exec("CREATE TRIGGER fail_self_alias_del BEFORE DELETE ON actress_aliases BEGIN SELECT RAISE(ABORT, 'delete blocked'); END").Error)

		proof := map[string]struct{}{models.NormalizeActressNameKey("Old Stage"): {}}
		err := retargetProvenCanonicalAliasesDeferredTx(db.DB, actress.ID, actress.ID, "Old Stage", "New Stage", proof)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "delete blocked")
	})
}

func TestBatch3_P3_10_MoveCreditReassignmentsFlattensChainsAndDropsSelfLoops(t *testing.T) {
	db := newCreditTestDB(t)
	a := models.Actress{DMMID: 95001, FirstName: "A", Verified: true, Origin: ActressOriginUser}
	src := models.Actress{DMMID: 95002, FirstName: "Src", Verified: true, Origin: ActressOriginUser}
	tgt := models.Actress{DMMID: 95003, FirstName: "Tgt", Verified: true, Origin: ActressOriginUser}
	d := models.Actress{DMMID: 95004, FirstName: "D", Verified: true, Origin: ActressOriginUser}
	for _, act := range []*models.Actress{&a, &src, &tgt, &d} {
		require.NoError(t, db.Create(act).Error)
	}
	for _, cid := range []string{"m-chain-1", "m-loop-1", "m-chain-2", "m-loop-2"} {
		require.NoError(t, db.Create(&models.Movie{ContentID: cid, ID: cid, Title: cid}).Error)
	}

	seed := []models.MovieCreditReassignment{
		{MovieContentID: "m-chain-1", SourceActressID: a.ID, TargetActressID: src.ID},
		{MovieContentID: "m-chain-1", SourceActressID: tgt.ID, TargetActressID: d.ID},
		{MovieContentID: "m-loop-1", SourceActressID: d.ID, TargetActressID: src.ID},
		{MovieContentID: "m-loop-1", SourceActressID: tgt.ID, TargetActressID: d.ID},
		{MovieContentID: "m-chain-2", SourceActressID: a.ID, TargetActressID: tgt.ID},
		{MovieContentID: "m-chain-2", SourceActressID: src.ID, TargetActressID: d.ID},
		{MovieContentID: "m-loop-2", SourceActressID: d.ID, TargetActressID: tgt.ID},
		{MovieContentID: "m-loop-2", SourceActressID: src.ID, TargetActressID: d.ID},
	}
	for i := range seed {
		require.NoError(t, db.Create(&seed[i]).Error)
	}

	require.NoError(t, moveCreditReassignmentsTx(db.DB, src.ID, tgt.ID))

	m1, err := loadCreditReassignmentsTx(db.DB, "m-chain-1")
	require.NoError(t, err)
	assert.Equal(t, map[uint]uint{a.ID: d.ID, tgt.ID: d.ID}, m1)

	m2, err := loadCreditReassignmentsTx(db.DB, "m-loop-1")
	require.NoError(t, err)
	assert.Equal(t, map[uint]uint{tgt.ID: d.ID}, m2)

	m3, err := loadCreditReassignmentsTx(db.DB, "m-chain-2")
	require.NoError(t, err)
	assert.Equal(t, map[uint]uint{a.ID: d.ID, tgt.ID: d.ID}, m3)

	m4, err := loadCreditReassignmentsTx(db.DB, "m-loop-2")
	require.NoError(t, err)
	assert.Equal(t, map[uint]uint{tgt.ID: d.ID}, m4)
}

func TestBatch3_P3_11_IsLockedDetectsValueSQLiteError(t *testing.T) {
	assert.True(t, isLocked(sqlite3.Error{Code: sqlite3.ErrBusy}))
	assert.True(t, isLocked(sqlite3.Error{Code: sqlite3.ErrLocked}))
	assert.True(t, isLocked(fmt.Errorf("wrapped: %w", sqlite3.Error{Code: sqlite3.ErrBusy})))
	assert.False(t, isLocked(sqlite3.Error{Code: sqlite3.ErrConstraint, ExtendedCode: sqlite3.ErrConstraintTrigger}))
	assert.True(t, isLocked(&sqlite3.Error{Code: sqlite3.ErrBusy}))
	assert.False(t, isLocked(errors.New("unrelated")))
}
