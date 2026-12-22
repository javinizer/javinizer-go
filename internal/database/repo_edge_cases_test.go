package database

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestBaseRepositoryDefaultFactoryOwnsGenreLifecycle(t *testing.T) {
	db := newDatabaseTestDB(t)
	// Omitting WithNewEntity is a supported constructor default. These genres
	// have no movie associations, so deletion exercises only generic CRUD.
	repo := NewBaseRepository[models.Genre, uint](db, "genre", func(g models.Genre) string { return g.Name })
	ctx := context.Background()
	count, err := repo.Count(ctx)
	require.NoError(t, err)
	require.Zero(t, count)
	first := models.Genre{Name: "default-factory-first"}
	second := models.Genre{Name: "default-factory-survivor"}
	require.NoError(t, repo.Create(ctx, &first))
	require.NoError(t, repo.Create(ctx, &second))
	require.NotZero(t, first.ID)
	require.NotEqual(t, first.ID, second.ID)
	count, err = repo.Count(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 2, count)
	require.NoError(t, repo.Delete(ctx, first.ID))
	count, err = repo.Count(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	missing, err := repo.FindByID(ctx, first.ID)
	require.ErrorIs(t, err, ErrNotFound)
	require.Nil(t, missing)
	survivor, err := repo.FindByID(ctx, second.ID)
	require.NoError(t, err)
	require.Equal(t, second, *survivor)
}

func TestDelegatedErrorMessage_IncludesEntityLabel(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewGenreReplacementRepository(db)

	replacement := &models.GenreReplacement{Original: "BigTits", Replacement: "Large"}
	require.NoError(t, repo.Create(context.TODO(), replacement))

	duplicate := &models.GenreReplacement{Original: "BigTits", Replacement: "Other"}
	err := repo.Create(context.TODO(), duplicate)
	if err != nil {
		errMsg := err.Error()
		assert.Contains(t, errMsg, "genre replacement",
			"delegated Create error should include entity name 'genre replacement', got: %s", errMsg)
	}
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

func TestMovieRepositoryUpsert_MoviesTableMissingReturnsError(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewMovieRepository(db)

	require.NoError(t, db.DB.Exec("DROP TABLE movies").Error)
	_, err := repo.Upsert(context.TODO(), createTestMovie("IPX-ERR-MOVIES"))
	require.Error(t, err)
}

func TestMovieRepositoryUpsert_UpdatePathTranslationError(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewMovieRepository(db)

	movie := createTestMovie("IPX-ERR-TRANS-UPD")
	_, err := repo.Upsert(context.TODO(), movie)
	require.NoError(t, err)

	require.NoError(t, db.DB.Exec("DROP TABLE movie_translations").Error)

	movie.Title = "Updated with translation"
	movie.Translations = []models.MovieTranslation{
		{Language: "en", Title: "English"},
	}
	_, err = repo.Upsert(context.TODO(), movie)
	require.Error(t, err)
}

func TestMovieRepositoryDelete_ErrorBranches(t *testing.T) {
	t.Run("missing movie_actresses table", func(t *testing.T) {
		db := newDatabaseTestDB(t)
		repo := NewMovieRepository(db)

		movie := createTestMovie("IPX-DEL-ERR-1")
		_, err := repo.Upsert(context.TODO(), movie)
		require.NoError(t, err)
		require.NoError(t, db.DB.Exec("DROP TABLE movie_actresses").Error)

		err = repo.Delete(context.TODO(), movie.ID)
		require.Error(t, err)
	})

	t.Run("missing movie_translations table", func(t *testing.T) {
		db := newDatabaseTestDB(t)
		repo := NewMovieRepository(db)

		movie := createTestMovie("IPX-DEL-ERR-2")
		_, err := repo.Upsert(context.TODO(), movie)
		require.NoError(t, err)
		require.NoError(t, db.DB.Exec("DROP TABLE movie_translations").Error)

		err = repo.Delete(context.TODO(), movie.ID)
		require.Error(t, err)
	})

	t.Run("missing movie_tags table", func(t *testing.T) {
		db := newDatabaseTestDB(t)
		repo := NewMovieRepository(db)

		movie := createTestMovie("IPX-DEL-ERR-3")
		_, err := repo.Upsert(context.TODO(), movie)
		require.NoError(t, err)
		require.NoError(t, db.DB.Exec("DROP TABLE movie_tags").Error)

		err = repo.Delete(context.TODO(), movie.ID)
		require.Error(t, err)
	})

	t.Run("returns nil for empty content_id row", func(t *testing.T) {
		db := newDatabaseTestDB(t)
		repo := NewMovieRepository(db)

		require.NoError(t, db.DB.Exec(
			"INSERT INTO movies (content_id, id, created_at, updated_at) VALUES ('', ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)",
			"IPX-DEL-EMPTY-CID",
		).Error)

		err := repo.Delete(context.TODO(), "IPX-DEL-EMPTY-CID")
		require.NoError(t, err)

		var count int64
		require.NoError(t, db.DB.Table("movies").Where("id = ?", "IPX-DEL-EMPTY-CID").Count(&count).Error)
		assert.Equal(t, int64(1), count)
	})
}

func newDatabaseTestDB(t *testing.T) *DB {
	t.Helper()

	cfg := &Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"}

	db, err := New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return db
}

func TestNormalizeActressSortAndOrderClauses(t *testing.T) {
	tests := []struct {
		name        string
		sortBy      string
		sortOrder   string
		wantSortBy  string
		wantOrder   string
		wantErr     bool
		wantClauses []string
	}{
		{
			name:        "invalid sort returns error",
			sortBy:      "unknown",
			sortOrder:   "desc",
			wantSortBy:  "",
			wantOrder:   "",
			wantErr:     true,
			wantClauses: nil,
		},
		{
			name:        "id sort",
			sortBy:      "id",
			sortOrder:   "desc",
			wantSortBy:  "id",
			wantOrder:   "desc",
			wantClauses: []string{"id desc"},
		},
		{
			name:        "dmm id sort",
			sortBy:      "dmm_id",
			sortOrder:   "asc",
			wantSortBy:  "dmm_id",
			wantOrder:   "asc",
			wantClauses: []string{"dmm_id asc", "id asc"},
		},
		{
			name:        "japanese name sort",
			sortBy:      "japanese_name",
			sortOrder:   "desc",
			wantSortBy:  "japanese_name",
			wantOrder:   "desc",
			wantClauses: []string{"japanese_name desc", "id desc"},
		},
		{
			name:        "first name sort",
			sortBy:      "first_name",
			sortOrder:   "desc",
			wantSortBy:  "first_name",
			wantOrder:   "desc",
			wantClauses: []string{"first_name desc", "last_name desc", "id desc"},
		},
		{
			name:        "last name sort",
			sortBy:      "last_name",
			sortOrder:   "asc",
			wantSortBy:  "last_name",
			wantOrder:   "asc",
			wantClauses: []string{"last_name asc", "first_name asc", "id asc"},
		},
		{
			name:        "created at sort",
			sortBy:      "created_at",
			sortOrder:   "desc",
			wantSortBy:  "created_at",
			wantOrder:   "desc",
			wantClauses: []string{"created_at desc", "id desc"},
		},
		{
			name:        "updated at sort",
			sortBy:      "updated_at",
			sortOrder:   "asc",
			wantSortBy:  "updated_at",
			wantOrder:   "asc",
			wantClauses: []string{"updated_at asc", "id asc"},
		},
		{
			name:        "name alias normalizes order to asc",
			sortBy:      "name",
			sortOrder:   "invalid",
			wantSortBy:  "name",
			wantOrder:   "asc",
			wantClauses: []string{"last_name asc", "first_name asc", "japanese_name asc", "id asc"},
		},
		{
			name:        "empty sort defaults to name asc",
			sortBy:      "",
			sortOrder:   "",
			wantSortBy:  "name",
			wantOrder:   "asc",
			wantClauses: []string{"last_name asc", "first_name asc", "japanese_name asc", "id asc"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotSortBy, gotOrder, err := normalizeActressSort(tt.sortBy, tt.sortOrder)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, tt.wantSortBy, gotSortBy)
			assert.Equal(t, tt.wantOrder, gotOrder)
			assert.Equal(t, tt.wantClauses, actressOrderClauses(gotSortBy, gotOrder))
		})
	}
}

// cancelOnFenceGuardContext makes the repository's explicit cancellation
// boundaries deterministic without timers or process-wide hooks. Calls made
// by database/sql and nested helpers still observe the underlying context.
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
	c.hitCount++
	if c.triggerOn > 0 && c.hitCount != c.triggerOn {
		return c.Context.Err()
	}
	c.guardCalls++
	return context.Canceled
}

func (c *cancelOnFenceGuardContext) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.guardCalls
}

func TestDatabaseFailureBranchesRemainAtomic(t *testing.T) {
	t.Run("import quarantine finalizer rolls back saved identity", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewActressRepository(db)
		original := models.Actress{DMMID: 730001, FirstName: "Original", LastName: "Identity", Verified: true, Origin: ActressOriginImport}
		require.NoError(t, db.Create(&original).Error)

		armed, fired := false, false
		const updateHook = "import_finalizer_arm"
		const queryHook = "import_finalizer_fault"
		require.NoError(t, db.Callback().Update().After("gorm:update").Register(updateHook, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "actresses" && tx.Error == nil {
				armed = true
			}
		}))
		require.NoError(t, db.Callback().Query().Before("gorm:query").Register(queryHook, func(tx *gorm.DB) {
			if armed && !fired && tx.Statement != nil && tx.Statement.Table == "actresses" {
				fired = true
				_ = tx.AddError(context.Canceled)
			}
		}))
		t.Cleanup(func() {
			_ = db.Callback().Update().Remove(updateHook)
			_ = db.Callback().Query().Remove(queryHook)
		})

		incoming := models.Actress{ID: original.ID, DMMID: original.DMMID, FirstName: "Changed", LastName: "Identity"}
		err := repo.ImportUpsert(t.Context(), &incoming)
		require.ErrorIs(t, err, context.Canceled)
		require.True(t, fired, "fault must occur only after the import save")
		var stored models.Actress
		require.NoError(t, db.First(&stored, original.ID).Error)
		require.Equal(t, original.FirstName, stored.FirstName)
		require.Equal(t, original.Origin, stored.Origin)
	})

	t.Run("alias lookup error aborts identity resolution", func(t *testing.T) {
		db := newCreditTestDB(t)
		owner := models.Actress{JapaneseName: "正規名", Verified: true, Origin: ActressOriginUser}
		require.NoError(t, db.Create(&owner).Error)
		require.NoError(t, db.Create(&models.ActressAlias{AliasName: "別名", CanonicalName: owner.JapaneseName}).Error)
		injectDatabaseCallbackError(t, db, "query", "actress_aliases", 1)

		resolved, _, err := ResolveActressIdentityTx(db.DB, &models.Actress{JapaneseName: "別名"})
		require.ErrorContains(t, err, "resolve alias")
		require.Nil(t, resolved)
		var count int64
		require.NoError(t, db.Model(&models.Actress{}).Count(&count).Error)
		require.EqualValues(t, 1, count)
	})

	t.Run("candidate creation error leaves no identity", func(t *testing.T) {
		db := newCreditTestDB(t)
		injectDatabaseCallbackError(t, db, "create", "actresses", 1)

		resolved, outcome, err := ResolveActressIdentityTx(db.DB, &models.Actress{JapaneseName: "未登録"})
		require.ErrorContains(t, err, "create candidate")
		require.Nil(t, resolved)
		require.Equal(t, ResolutionCandidateLinked, outcome)
		var count int64
		require.NoError(t, db.Model(&models.Actress{}).Where("japanese_name = ?", "未登録").Count(&count).Error)
		require.Zero(t, count)
	})

	t.Run("reassign target lookup error rolls back resolved collision", func(t *testing.T) {
		db, service, credit, collision := collisionFixture(t)
		target := models.Actress{FirstName: "Target", Verified: true, Origin: ActressOriginUser}
		require.NoError(t, db.Create(&target).Error)

		armed, fired := false, false
		const updateHook = "reassign_target_arm"
		const queryHook = "reassign_target_fault"
		require.NoError(t, db.Callback().Update().After("gorm:update").Register(updateHook, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "credit_collisions" && tx.Error == nil {
				armed = true
			}
		}))
		require.NoError(t, db.Callback().Query().Before("gorm:query").Register(queryHook, func(tx *gorm.DB) {
			if armed && !fired && tx.Statement != nil && tx.Statement.Table == "actresses" {
				fired = true
				_ = tx.AddError(context.Canceled)
			}
		}))
		t.Cleanup(func() {
			_ = db.Callback().Update().Remove(updateHook)
			_ = db.Callback().Query().Remove(queryHook)
		})

		_, err := service.Resolve(t.Context(), collision.ID, models.CollisionResolutionReassign, target.ID)
		require.ErrorIs(t, err, context.Canceled)
		require.True(t, fired)
		var storedCollision models.CreditCollision
		require.NoError(t, db.First(&storedCollision, collision.ID).Error)
		require.Equal(t, models.CollisionStatusOpen, storedCollision.Status)
		require.Empty(t, storedCollision.Resolution)
		var storedCredit models.MovieCredit
		require.NoError(t, db.First(&storedCredit, credit.ID).Error)
		require.Equal(t, credit.ActressID, storedCredit.ActressID)
		var reassignments int64
		require.NoError(t, db.Model(&models.MovieCreditReassignment{}).Count(&reassignments).Error)
		require.Zero(t, reassignments)
	})

	t.Run("collision lookup error records no evidence", func(t *testing.T) {
		db, _, credit, _ := collisionFixture(t)
		injectDatabaseCallbackError(t, db, "query", "credit_collisions", 1)
		collision := models.CreditCollision{CreditID: credit.ID, MovieContentID: credit.MovieContentID, Field: models.CreditFieldReportedThumb, ReportedValue: "new evidence"}

		err := NewCreditCollisionRepository(db).RecordTx(db.DB, &collision, "fault-test")
		require.ErrorContains(t, err, "find collision")
		var count int64
		require.NoError(t, db.Model(&models.CreditCollision{}).Where("reported_value = ?", collision.ReportedValue).Count(&count).Error)
		require.Zero(t, count)
	})

	t.Run("credit lookup error prevents insert", func(t *testing.T) {
		db := newCreditTestDB(t)
		movie := models.Movie{ContentID: "credit-lookup-fault", ID: "credit-lookup-fault"}
		actress := models.Actress{FirstName: "Candidate", Origin: ActressOriginScrape}
		require.NoError(t, db.Create(&movie).Error)
		require.NoError(t, db.Create(&actress).Error)
		injectDatabaseCallbackError(t, db, "query", "movie_credits", 1)
		credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: actress.ID}

		err := NewMovieCreditRepository(db).UpsertTx(db.DB, &credit)
		require.ErrorContains(t, err, "find")
		var count int64
		require.NoError(t, db.Model(&models.MovieCredit{}).Where("movie_content_id = ?", movie.ContentID).Count(&count).Error)
		require.Zero(t, count)
	})

	t.Run("credit pair delete error preserves row", func(t *testing.T) {
		db, _, credit, _ := collisionFixture(t)
		injectDatabaseCallbackError(t, db, "delete", "movie_credits", 1)

		err := NewMovieCreditRepository(db).deleteDeferredTx(db.DB, credit.MovieContentID, credit.ActressID)
		require.ErrorContains(t, err, "delete")
		var stored models.MovieCredit
		require.NoError(t, db.First(&stored, credit.ID).Error)
		require.Equal(t, credit.ActressID, stored.ActressID)
	})
}

func TestArtifactPublicationCancellationGuardsFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name          string
		triggerOn     int
		wantPublished int
	}{
		{name: "before publisher", triggerOn: 1, wantPublished: 0},
		{name: "before final clean", triggerOn: 2, wantPublished: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupBaseRepoTestDB(t)
			contentID := "explicit-context-guard-" + tc.name
			seedArtifactPublicationMovie(t, db, contentID, 12, true)
			ctx := &cancelOnFenceGuardContext{
				Context:      context.Background(),
				callerSuffix: "(*MovieRepository).verifyArtifactPublicationFenceTx",
				triggerOn:    tc.triggerOn,
			}
			published := 0

			err := NewMovieRepository(db).WithApplyArtifactPublicationFence(ctx, contentID, 12, func(*models.Movie) error {
				published++
				return nil
			})
			require.ErrorIs(t, err, context.Canceled)
			require.Equal(t, tc.wantPublished, published)
			require.Equal(t, 1, ctx.callCount())
			stored := loadArtifactPublicationMovie(t, db, contentID)
			require.True(t, stored.RenderDirty, "cancellation must never finalize publication")
			require.EqualValues(t, 12, stored.RenderGeneration)
		})
	}
}

// TestGenreReplacementRepositoryDeleteByIDV2 tests DeleteByID
func TestGenreReplacementRepositoryDeleteByIDV2(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewGenreReplacementRepository(db)

	gr := &models.GenreReplacement{Original: "to_delete", Replacement: "deleted_genre"}
	err := repo.Create(context.Background(), gr)
	require.NoError(t, err)
	require.NotZero(t, gr.ID)

	// DeleteByID should succeed
	err = repo.DeleteByID(context.Background(), gr.ID)
	require.NoError(t, err)

	_, err = repo.FindByID(context.Background(), gr.ID)
	assert.Error(t, err)
}

func TestIsLocked_DetectsErrBusy(t *testing.T) {
	err := &sqlite3.Error{Code: sqlite3.ErrBusy}
	assert.True(t, isLocked(err))
}

func TestPrepareMovieResolvesCallerIDsFromStoredAssociations(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewMovieRepository(db)
	movie := createTestMovie("RESOLVE-001")
	movie.Genres = []models.Genre{{Name: "resolution genre"}}
	movie.Actresses = []models.Actress{
		{DMMID: 88001, JapaneseName: "識別子女優"},
		{FirstName: "Name", LastName: "Match", JapaneseName: "名前女優"},
	}
	_, err := repo.Upsert(context.Background(), movie)
	require.NoError(t, err)
	stored, err := repo.FindByID(context.Background(), movie.ContentID)
	require.NoError(t, err)
	require.Len(t, stored.Genres, 1)
	require.Len(t, stored.Actresses, 2)
	expectedIDs := make(map[string]uint)
	for _, actress := range stored.Actresses {
		expectedIDs[actress.JapaneseName] = actress.ID
	}
	require.NotZero(t, expectedIDs["識別子女優"])
	require.NotZero(t, expectedIDs["名前女優"])
	input := *stored
	input.Genres = []models.Genre{{Name: stored.Genres[0].Name}}
	input.Actresses = []models.Actress{
		{DMMID: 88001, JapaneseName: "caller spelling"},
		{FirstName: "Name", LastName: "Match", JapaneseName: "名前女優"},
	}
	prepared, err := prepareMovieForUpsert(db.DB, &input,
		[]models.GenreTranslationData{{GenreIndex: 0, Language: "en", Name: "translated"}},
		[]models.ActressTranslationData{{ActressIndex: 0, Language: "en"}, {ActressIndex: 1, Language: "en"}})
	require.NoError(t, err)
	require.Same(t, &input, prepared.movie)
	require.Equal(t, stored.Genres[0].ID, input.Genres[0].ID)
	require.Equal(t, expectedIDs["識別子女優"], input.Actresses[0].ID)
	require.Equal(t, expectedIDs["名前女優"], input.Actresses[1].ID)
	after, err := repo.FindByID(context.Background(), movie.ContentID)
	require.NoError(t, err)
	require.Equal(t, stored, after, "resolution must not modify stored associations")
}

func TestMovieTranslationRejectionRollsBackCoreUpdate(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewMovieRepository(db)
	movie := createTestMovie("TRANSLATION-POLICY-001")
	_, err := repo.Upsert(context.Background(), movie)
	require.NoError(t, err)
	before, err := repo.FindByID(context.Background(), movie.ContentID)
	require.NoError(t, err)
	require.NoError(t, db.Exec(`CREATE TRIGGER reject_helper_translation BEFORE INSERT ON movie_translations BEGIN SELECT RAISE(ABORT, 'fixture movie translation rejected'); END`).Error)
	changed := *before
	changed.Title = "must roll back"
	err = db.Transaction(func(tx *gorm.DB) error {
		return upsertMovieCore(tx, db, &changed, []models.MovieTranslation{{Language: "en", Title: "blocked"}}, nil, nil)
	})
	var sqliteErr sqlite3.Error
	require.ErrorAs(t, err, &sqliteErr)
	require.Equal(t, sqlite3.ErrConstraintTrigger, sqliteErr.ExtendedCode)
	require.EqualError(t, err, "create translation "+movie.ContentID+"/en: fixture movie translation rejected")
	after, err := repo.FindByID(context.Background(), movie.ContentID)
	require.NoError(t, err)
	require.Equal(t, before, after)
	var count int64
	require.NoError(t, db.Model(&models.MovieTranslation{}).Count(&count).Error)
	require.Zero(t, count)
}

func TestUnresolvedTranslationIdentitiesDoNotCreateOrphans(t *testing.T) {
	db := newDatabaseTestDB(t)
	movie := createTestMovie("UNRESOLVED-001")
	// These caller identities are not in the stored association set. Preparation
	// leaves their IDs unresolved; persistence must skip rather than invent IDs.
	movie.Genres = []models.Genre{{Name: "unknown genre"}}
	movie.Actresses = []models.Actress{{JapaneseName: "未登録女優"}}
	prepared, err := prepareMovieForUpsert(db.DB, movie,
		[]models.GenreTranslationData{{GenreIndex: 0, Language: "en", Name: "unknown"}},
		[]models.ActressTranslationData{{ActressIndex: 0, Language: "en", DisplayName: "unknown"}})
	require.NoError(t, err)
	require.Zero(t, movie.Genres[0].ID)
	require.Zero(t, movie.Actresses[0].ID)
	require.NoError(t, persistTranslations(db.DB, db, prepared, nil))
	for _, model := range []any{&models.GenreTranslation{}, &models.ActressTranslation{}, &models.MovieTranslation{}, &models.Movie{}} {
		var count int64
		require.NoError(t, db.Model(model).Count(&count).Error)
		require.Zero(t, count, "unresolved translations must not create records")
	}
}

func seedEnvelopeGenerationJobP6(t *testing.T, repo *JobRepository, id string) *models.Job {
	t.Helper()
	job := &models.Job{
		ID:        id,
		Status:    models.JobStatusRunning,
		Files:     "[]",
		Results:   "initial",
		StartedAt: time.Now().UTC(),
	}
	require.NoError(t, repo.Create(context.Background(), job))
	return job
}

func TestJobRepository_VersionedSaveRejectsStaleEnvelope(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewJobRepository(db)
	job := seedEnvelopeGenerationJobP6(t, repo, "p6-versioned-save-stale")
	preserveDurableEnvelopeColumns(&models.Job{}, &models.Job{})
	applyPlan := `{"phase":"apply"}`
	now := time.Now().UTC()
	job.ApplyPlan = &applyPlan
	job.CompletedAt = &now
	job.OrganizedAt = &now
	job.RevertedAt = &now
	require.NoError(t, db.DB.Model(&models.Job{}).Where("id = ?", job.ID).Updates(map[string]any{
		"apply_plan":   applyPlan,
		"completed_at": now,
		"organized_at": now,
		"reverted_at":  now,
	}).Error)

	accepted := *job
	accepted.Results = "accepted-envelope"
	_, err := repo.CommitEnvelope(context.Background(), &accepted, 0)
	require.NoError(t, err)

	staleUpdate := *job
	staleUpdate.Status = models.JobStatusReverted
	staleUpdate.Completed = 99
	staleUpdate.Results = "stale-update"
	require.ErrorIs(t, repo.Update(context.Background(), &staleUpdate), ErrStaleEnvelopeGeneration)

	staleUpsert := *job
	staleUpsert.Status = models.JobStatusRunning
	staleUpsert.Results = "stale-upsert"
	require.ErrorIs(t, repo.Upsert(context.Background(), &staleUpsert), ErrStaleEnvelopeGeneration)

	loaded, err := repo.FindByID(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, uint64(1), loaded.EnvelopeGeneration)
	require.Equal(t, "accepted-envelope", loaded.Results)
	require.Equal(t, models.JobStatusRunning, loaded.Status)
	require.Zero(t, loaded.Completed)

	validUpdate := *loaded
	validUpdate.Status = models.JobStatusReverted
	validUpdate.Completed = 7
	validUpdate.Results = "must-be-ignored"
	require.NoError(t, repo.Update(context.Background(), &validUpdate))
	loaded, err = repo.FindByID(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, uint64(2), loaded.EnvelopeGeneration)
	require.Equal(t, "accepted-envelope", loaded.Results)
	require.Equal(t, models.JobStatusReverted, loaded.Status)
	require.Equal(t, 7, loaded.Completed)

	sameGeneration := *loaded
	sameGeneration.Status = models.JobStatusRunning
	sameGeneration.Results = "same-generation-stale"
	require.NoError(t, repo.Upsert(context.Background(), &sameGeneration))
	loaded, err = repo.FindByID(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, uint64(3), loaded.EnvelopeGeneration)
	require.Equal(t, models.JobStatusRunning, loaded.Status)
	require.Equal(t, "accepted-envelope", loaded.Results)
}

func TestJobRepository_VersionedSaveFailureDoesNotPublishGeneration(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewJobRepository(db)
	job := seedEnvelopeGenerationJobP6(t, repo, "p6-versioned-save-failure")
	updates := 0
	const callbackName = "test:cancel_versioned_save"
	require.NoError(t, db.DB.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "jobs" {
			updates++
			if updates == 2 {
				_ = tx.AddError(context.Canceled)
			}
		}
	}))
	defer func() { _ = db.DB.Callback().Update().Remove(callbackName) }()

	candidate := *job
	candidate.Status = models.JobStatusCompleted
	err := repo.Update(context.Background(), &candidate)
	require.Error(t, err)
	require.True(t, errors.Is(err, context.Canceled), "save failure should preserve cancellation: %v", err)
	require.Zero(t, candidate.EnvelopeGeneration)
	loaded, findErr := repo.FindByID(context.Background(), job.ID)
	require.NoError(t, findErr)
	require.Zero(t, loaded.EnvelopeGeneration)
	require.Equal(t, models.JobStatusRunning, loaded.Status)
}

func TestJobRepository_VersionedSaveMissingRowCreateFailure(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewJobRepository(db)
	const callbackName = "test:versioned_save_create_failure"
	require.NoError(t, db.DB.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "jobs" {
			_ = tx.AddError(context.Canceled)
		}
	}))
	defer func() { _ = db.DB.Callback().Create().Remove(callbackName) }()

	err := repo.Update(context.Background(), &models.Job{ID: "p6-versioned-save-create-failure", Status: models.JobStatusRunning})
	require.ErrorIs(t, err, context.Canceled)
}

func TestJobRepository_CommitEnvelope_ErrorBranches(t *testing.T) {
	t.Run("nil job", func(t *testing.T) {
		db := newDatabaseTestDB(t)
		_, err := NewJobRepository(db).CommitEnvelope(context.Background(), nil, 0)
		require.Error(t, err)
	})

	t.Run("update failure", func(t *testing.T) {
		db := newDatabaseTestDB(t)
		repo := NewJobRepository(db)
		job := seedEnvelopeGenerationJobP6(t, repo, "p6-generation-update-error")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := repo.CommitEnvelope(ctx, job, 0)
		require.Error(t, err)
	})
	t.Run("versioned status lookup failure", func(t *testing.T) {
		db := newDatabaseTestDB(t)
		repo := NewJobRepository(db)
		job := seedEnvelopeGenerationJobP6(t, repo, "p6-versioned-status-error")
		ctx, cancel := context.WithCancel(context.Background())
		const callbackName = "test:cancel_versioned_status_lookup"
		require.NoError(t, db.DB.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
			cancel()
		}))
		defer func() { _ = db.DB.Callback().Query().Remove(callbackName) }()
		candidate := *job
		candidate.EnvelopeGeneration = 99
		err := repo.Update(ctx, &candidate)
		require.Error(t, err)
		require.True(t, errors.Is(err, context.Canceled), "status lookup failure should preserve cancellation: %v", err)
	})
	t.Run("update result error", func(t *testing.T) {
		db := newDatabaseTestDB(t)
		repo := NewJobRepository(db)
		job := seedEnvelopeGenerationJobP6(t, repo, "p6-generation-result-error")
		require.NoError(t, db.DB.Exec("DROP TABLE jobs").Error)
		_, err := repo.CommitEnvelope(context.Background(), job, 0)
		require.Error(t, err)
	})

	cancelAfterUpdate := func(t *testing.T, name string, expected uint64) error {
		t.Helper()
		db := newDatabaseTestDB(t)
		repo := NewJobRepository(db)
		job := seedEnvelopeGenerationJobP6(t, repo, name)
		ctx, cancel := context.WithCancel(context.Background())
		fired := false
		require.NoError(t, db.DB.Callback().Update().After("gorm:update").Register(name, func(tx *gorm.DB) {
			if !fired && tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "jobs" {
				fired = true
				cancel()
			}
		}))
		defer func() { _ = db.DB.Callback().Update().Remove(name) }()
		candidate := *job
		candidate.Results = name
		_, err := repo.CommitEnvelope(ctx, &candidate, expected)
		return err
	}

	t.Run("status lookup failure", func(t *testing.T) {
		err := cancelAfterUpdate(t, "p6-generation-status-error", 99)
		require.Error(t, err)
		require.True(t, errors.Is(err, context.Canceled), "status lookup failure should preserve cancellation: %v", err)
	})
	t.Run("missing row", func(t *testing.T) {
		db := newDatabaseTestDB(t)
		repo := NewJobRepository(db)
		job := seedEnvelopeGenerationJobP6(t, repo, "p6-generation-missing")
		require.NoError(t, repo.Delete(context.Background(), job.ID))
		_, err := repo.CommitEnvelope(context.Background(), job, 99)
		require.ErrorIs(t, err, ErrNotFound)
	})
	t.Run("generation scan failure", func(t *testing.T) {
		err := cancelAfterUpdate(t, "p6-generation-scan-error", 0)
		require.Error(t, err)
		require.True(t, errors.Is(err, context.Canceled), "generation scan failure should preserve cancellation: %v", err)
	})
}

func TestJobRepository_CommitEnvelope_RespectsPruneFence(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewJobRepository(db)
	job := seedEnvelopeGenerationJobP6(t, repo, "p6-generation-pruning")
	require.NoError(t, db.DB.Model(&models.Job{}).Where("id = ?", job.ID).Update("status", "pruning").Error)

	candidate := *job
	candidate.Results = "must-not-land-during-prune"
	_, err := repo.CommitEnvelope(context.Background(), &candidate, 0)
	require.ErrorIs(t, err, ErrJobPruning)

	loaded, findErr := repo.FindByID(context.Background(), job.ID)
	require.NoError(t, findErr)
	require.Equal(t, models.JobStatus("pruning"), loaded.Status)
	require.Zero(t, loaded.EnvelopeGeneration)
	require.Equal(t, "initial", loaded.Results)
}

func TestJobRepository_CommitEnvelope_ConcurrentSameBaseHasOneWinner(t *testing.T) {
	db := newDatabaseTestDB(t)
	repoA := NewJobRepository(db)
	repoB := NewJobRepository(db)
	job := seedEnvelopeGenerationJobP6(t, repoA, "p6-generation-race")

	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for i, repo := range []*JobRepository{repoA, repoB} {
		wg.Add(1)
		go func(i int, repo *JobRepository) {
			defer wg.Done()
			<-start
			candidate := *job
			candidate.Results = "winner-" + string(rune('a'+i))
			_, err := repo.CommitEnvelope(context.Background(), &candidate, 0)
			results <- err
		}(i, repo)
	}
	close(start)
	wg.Wait()
	close(results)

	var accepted, stale int
	for err := range results {
		switch {
		case err == nil:
			accepted++
		case errors.Is(err, ErrStaleEnvelopeGeneration):
			stale++
		default:
			t.Fatalf("unexpected concurrent commit error: %v", err)
		}
	}
	require.Equal(t, 1, accepted)
	require.Equal(t, 1, stale)
	loaded, err := repoA.FindByID(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, uint64(1), loaded.EnvelopeGeneration)
}

// codex P3 R5-1: destinations are matched against the JSON-encoded column —
// Windows paths contain backslashes that JSON escapes, so the LIKE prefilter
// must be built from the JSON spelling or Windows lookups return nothing and
// dest sequences restart at 1.
func TestFindOperationsByDestination_WindowsJSONEscaping(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	ctx := context.Background()

	winDest := `D:\media\library\ABC-001\poster.jpg`
	raw := `{"replacements":[{"destination":"D:\\media\\library\\ABC-001\\poster.jpg","backup":"D:\\media\\library\\ABC-001\\poster.jpg.dlbak.aaaaaaaaaaaaaaaa","dest_seq":1}]}`
	op := &models.BatchFileOperation{
		BatchJobID: "job-1", MovieID: "ABC-001", OriginalPath: "C:\\rip\\abc.mkv",
		OperationType: models.OperationTypeCopy, GeneratedFiles: raw,
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, op))

	hits, err := repo.FindOperationsByDestination(ctx, winDest)
	require.NoError(t, err)
	require.Len(t, hits, 1, "Windows destination must round-trip the JSON LIKE prefilter")
	require.Equal(t, "ABC-001", hits[0].MovieID)

	// Substring destinations must NOT match.
	misses, err := repo.FindOperationsByDestination(ctx, `D:\media\library\ABC-001\poster2.jpg`)
	require.NoError(t, err)
	require.Empty(t, misses)
}

// codex P3 R7-2: the cross-form ownership fallback must propagate query
// failures — destructive callers treat empty-with-error as keep-and-retry.
func TestFindOperationsByDestination_FallbackErrorPropagates(t *testing.T) {
	// The fallback seam is exercised directly: a failing ledger scan must
	// surface as an error, never as an empty result.
	helper := fallbackSeam{}
	sentinel := errors.New("db wedged")
	identity := func(p string) string { return p }
	type ctxKey struct{}
	ctx := context.WithValue(context.Background(), ctxKey{}, "marker")
	gotCtx := context.Context(nil)
	_, err := helper.finish(ctx, nil, "/slash/form/poster.jpg", identity, func(c context.Context) ([]models.BatchFileOperation, error) {
		gotCtx = c
		return nil, sentinel
	})
	require.ErrorIs(t, err, sentinel, "fallback failure must surface, not masquerade as absence")
	require.Equal(t, "marker", gotCtx.Value(ctxKey{}), "R10-1: the caller's context rides the fallback scan")
}

// codex P3 R12-1: destination matching follows the probed root semantics —
// this regression pins the legacy insensitive behavior explicitly.
func TestFallbackSeam_CaseVariantDestinationMatches(t *testing.T) {
	previous := fsutil.CaseSensitiveProbe
	fsutil.CaseSensitiveProbe = func(string) (bool, error) { return false, nil }
	fsutil.ResetCaseSensitivityCache()
	t.Cleanup(func() {
		fsutil.CaseSensitiveProbe = previous
		fsutil.ResetCaseSensitivityCache()
	})

	raw := `{"replacements":[{"destination":"C:\\Media\\poster.jpg","backup":"C:\\Media\\poster.jpg.dlbak.aaaaaaaaaaaaaaaa","dest_seq":1}]}`
	cand := models.BatchFileOperation{MovieID: "CV-1", GeneratedFiles: raw}
	helper := fallbackSeam{}
	scanCalls := 0
	matched, err := helper.finish(context.Background(), []models.BatchFileOperation{cand}, `c:\media\poster.jpg`, fsutil.DestKey, func(context.Context) ([]models.BatchFileOperation, error) {
		scanCalls++
		return []models.BatchFileOperation{cand}, nil
	})
	require.NoError(t, err)
	// The injected insensitive probe preserves the legacy folded match.
	require.Len(t, matched, 1, "case variants match after the insensitive DestKey probe")
	require.Equal(t, 1, scanCalls, "LIKE on raw still misses the other spelling — folded scan rescues")
}

// codex P3 R14-1: a partial prefilter hit (caller's spelling journaled) must
// NOT hide differently-spelled rows owning the SAME destination — the seam
// unions both sources.
func TestFallbackSeam_UnionDeduplicatesMixedSpellings(t *testing.T) {
	// W12 flip: this earlier R14-1 regression intentionally selects the
	// Windows separator seam; the new POSIX distinction is covered in fsutil
	// and history *_cov_w12_test.go files.
	previous := fsutil.PathBackslashesAreSeparators
	fsutil.PathBackslashesAreSeparators = true
	t.Cleanup(func() { fsutil.PathBackslashesAreSeparators = previous })

	backslash := `{"replacements":[{"destination":"C:\\Media\\poster.jpg","backup":"C:\\Media\\poster.jpg.dlbak.aaaaaaaaaaaaaaaa","dest_seq":1}]}`
	slash := `{"replacements":[{"destination":"C:/Media/poster.jpg","backup":"C:/Media/poster.jpg.dlbak.bbbbbbbbbbbbbbbb","dest_seq":2}]}`
	candBackslash := models.BatchFileOperation{ID: 7, MovieID: "CV-BS", GeneratedFiles: backslash}
	candSlash := models.BatchFileOperation{ID: 9, MovieID: "CV-SL", GeneratedFiles: slash}

	helper := fallbackSeam{}
	query := `C:/Media/poster.jpg` // slash-form query — the SQL prefilter (raw form) misses all
	matched, err := helper.finish(context.Background(), []models.BatchFileOperation{candBackslash}, query, fsutil.DestKey, func(context.Context) ([]models.BatchFileOperation, error) {
		return []models.BatchFileOperation{candBackslash, candSlash}, nil
	})
	require.NoError(t, err)
	// Both journal spellings resolve to the same destination key.
	require.Len(t, matched, 2, "slash and backslash forms match under the Windows seam")
	ids := map[uint]bool{}
	for _, op := range matched {
		ids[op.ID] = true
	}
	require.True(t, ids[7] && ids[9], "deduped union of prefilter + normalized scan")
}

// A dead DB surfaces a query error, not a fake empty result.
func TestFindOperationsByDestination_QueryError(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	require.NoError(t, db.Close())

	_, qerr := repo.FindOperationsByDestination(context.Background(), "/x/poster.jpg")
	require.Error(t, qerr)

	db2 := newDatabaseTestDB(t)
	repo2 := NewBatchFileOperationRepository(db2)
	require.NoError(t, db2.Close())
	_, qerr = repo2.FindOperationsWithLedger(context.Background())
	require.Error(t, qerr)
}

// FindOperationsWithLedger: mixed rows filter to ledger-carrying ones.
func TestFindOperationsWithLedger_Contents(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	ctx := context.Background()

	require.NoError(t, repo.Create(ctx, &models.BatchFileOperation{
		BatchJobID: "j1", MovieID: "M1", OriginalPath: "/a.mkv", GeneratedFiles: `{"delete":["/x.nfo"]}`,
		RevertStatus: models.RevertStatusApplied,
	}))
	require.NoError(t, repo.Create(ctx, &models.BatchFileOperation{
		BatchJobID: "j1", MovieID: "M2", OriginalPath: "/b.mkv", GeneratedFiles: "",
		RevertStatus: models.RevertStatusApplied,
	}))

	rows, err := repo.FindOperationsWithLedger(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "M1", rows[0].MovieID)
}

func TestReplacementBackupCandidatesMalformedNonceUsesCompleteProjection(t *testing.T) {
	repo := backupCandidateRepo(t)
	// Neither of these valid ledgers mentions the requested malformed name.
	// Returning only a nonce match could falsely authorize shared-backup cleanup.
	firstRaw := backupCandidateJSON("/first.dlbak.0123456789abcdef")
	secondRaw := backupCandidateJSON("/second.dlbak.fedcba9876543210")
	firstID := seedBackupCandidate(t, repo, firstRaw)
	secondID := seedBackupCandidate(t, repo, secondRaw)
	seedBackupCandidate(t, repo, "") // Non-ledger rows are still outside the projection.
	for _, name := range []string{
		"/x.dlbak.0123456789abcdeg",  // Correct length but not hexadecimal.
		"/x.dlbak.0123456789abcdef.", // A present ordinal must not be empty.
	} {
		t.Run(name, func(t *testing.T) {
			require.Empty(t, replacementBackupNonce(name))
			rows, err := repo.FindReplacementBackupCandidates(t.Context(), name)
			require.NoError(t, err)
			require.Len(t, rows, 2)
			require.Equal(t, firstID, rows[0].ID)
			require.Equal(t, secondID, rows[1].ID)
			require.Equal(t, firstRaw, rows[0].GeneratedFiles)
			require.Equal(t, secondRaw, rows[1].GeneratedFiles)
			for _, row := range rows {
				require.Empty(t, row.NFOSnapshot, "fallback must retain the narrow projection")
				require.Empty(t, row.NewPath)
				require.Empty(t, row.BatchJobID)
			}
		})
	}
}

func backupCandidateRepo(t *testing.T) *BatchFileOperationRepository {
	t.Helper()
	db, err := New(&Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	return NewBatchFileOperationRepository(db)
}

func seedBackupCandidate(t *testing.T, repo *BatchFileOperationRepository, raw string) uint {
	t.Helper()
	op := &models.BatchFileOperation{BatchJobID: "candidate-test", OriginalPath: "/source", NewPath: "/unrelated/video", NFOSnapshot: strings.Repeat("large nfo snapshot ", 256), GeneratedFiles: raw}
	require.NoError(t, repo.Create(t.Context(), op))
	return op.ID
}

func backupCandidateJSON(backup string) string {
	return models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{Backup: backup, Destination: "/unrelated/destination"}}})
}

func TestReplacementBackupCandidatesProjectionAndQueryBudget(t *testing.T) {
	repo := backupCandidateRepo(t)
	for i := 0; i < 300; i++ {
		seedBackupCandidate(t, repo, backupCandidateJSON(fmt.Sprintf("/old/%d.nfo.dlbak.%016x.1", i, i+1)))
	}
	const backup = "/current.nfo.dlbak.abcdef0123456789.2"
	id := seedBackupCandidate(t, repo, backupCandidateJSON(backup))
	queries := 0
	require.NoError(t, repo.GetDB().Callback().Query().After("gorm:query").Register("candidate_query_count", func(tx *gorm.DB) {
		queries++
		require.NotContains(t, strings.ToLower(tx.Statement.SQL.String()), "nfo_snapshot")
	}))
	t.Cleanup(func() { _ = repo.GetDB().Callback().Query().Remove("candidate_query_count") })
	rows, err := repo.FindReplacementBackupCandidates(t.Context(), backup)
	require.NoError(t, err)
	require.Equal(t, 1, queries)
	require.Len(t, rows, 1)
	require.Equal(t, id, rows[0].ID)
	require.Empty(t, rows[0].NFOSnapshot)
	// Legacy/unsupported spellings retain every ledger, but still never snapshots.
	rows, err = repo.FindReplacementBackupCandidates(t.Context(), "/legacy.bak")
	require.NoError(t, err)
	require.Equal(t, 2, queries)
	require.Len(t, rows, 301)
	for _, row := range rows {
		require.Empty(t, row.NFOSnapshot)
	}
}

func TestReplacementBackupCandidatesFailureAndNonceFallback(t *testing.T) {
	repo := backupCandidateRepo(t)
	seedBackupCandidate(t, repo, backupCandidateJSON("/any"))
	for _, name := range []string{"/x.dlbak.short", "/x.dlbak.0123456789abcdef.bad-ordinal", "/x.dlbak.0123456789abcdef.1.quarantine", "/x.dlbak.0123456789abcdef/.."} {
		require.Empty(t, replacementBackupNonce(name))
		rows, err := repo.FindReplacementBackupCandidates(t.Context(), name)
		require.NoError(t, err)
		require.Len(t, rows, 1)
	}
	require.Equal(t, "0123456789abcdef", replacementBackupNonce("/x.DLBAK.0123456789ABCDEF.F"))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := repo.FindReplacementBackupCandidates(ctx, "/x.dlbak.0123456789abcdef")
	require.ErrorIs(t, err, context.Canceled)
	require.NoError(t, repo.GetDB().Migrator().DropTable(&models.BatchFileOperation{}))
	_, err = repo.FindReplacementBackupCandidates(t.Context(), "/x.dlbak.0123456789abcdef")
	require.Error(t, err)
}

func TestArtifactPublicationFinalizationRechecksAuthority(t *testing.T) {
	for _, mode := range []string{"movie removed", "generation changed", "collision opened", "collision lookup failed", "context canceled", "final context canceled"} {
		t.Run(mode, func(t *testing.T) {
			db := setupBaseRepoTestDB(t)
			seedArtifactPublicationMovie(t, db, "final-authority", 7, false)
			actress := models.Actress{FirstName: "Final", Verified: true}
			require.NoError(t, db.Create(&actress).Error)
			credit := models.MovieCredit{MovieContentID: "final-authority", ActressID: actress.ID, CreditedName: "Final"}
			require.NoError(t, db.Create(&credit).Error)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			published := 0
			if mode == "final context canceled" {
				const hook = "cancel_final_publication_collision_count"
				require.NoError(t, db.Callback().Query().After("gorm:query").Register(hook, func(tx *gorm.DB) {
					if published > 0 && tx.Statement != nil && tx.Statement.Table == "credit_collisions" {
						cancel()
					}
				}))
				t.Cleanup(func() { _ = db.Callback().Query().Remove(hook) })
			}
			err := NewMovieRepository(db).WithApplyArtifactPublicationFence(ctx, "final-authority", 7, func(*models.Movie) error {
				published++
				var mutation error
				switch mode {
				case "movie removed":
					mutation = db.Exec("DELETE FROM movies WHERE content_id = ?", "final-authority").Error
				case "generation changed":
					mutation = db.Exec("UPDATE movies SET render_generation = 8 WHERE content_id = ?", "final-authority").Error
				case "collision opened":
					mutation = db.Create(&models.CreditCollision{CreditID: credit.ID, MovieContentID: "final-authority", Status: models.CollisionStatusOpen, Field: models.CreditFieldCreditedName}).Error
				case "collision lookup failed":
					mutation = db.Exec("DROP TABLE credit_collisions").Error
				case "context canceled":
					cancel()
				}
				return mutation
			})
			require.Equal(t, 1, published)
			switch mode {
			case "movie removed":
				require.ErrorIs(t, err, ErrNotFound)
			case "generation changed":
				require.ErrorIs(t, err, ErrApplyPublicationStale)
			case "collision opened":
				require.ErrorIs(t, err, ErrApplyArtifactPublicationBlocked)
			case "collision lookup failed":
				require.ErrorContains(t, err, "credit_collisions")
			case "context canceled", "final context canceled":
				require.True(t, errors.Is(err, context.Canceled), "%v", err)
			}
		})
	}
}

func TestCandidateBackfillQuarantinesLegacyDuplicatePositiveIdentity(t *testing.T) {
	db := newCreditTestDB(t)
	require.NoError(t, db.Exec("DROP INDEX idx_actresses_dmm_id_positive").Error)
	for _, name := range []string{"Shared", "Ｓｈａｒｅｄ"} {
		require.NoError(t, db.Exec("INSERT INTO actresses (dmm_id, japanese_name, name_key, origin, verified, ambiguity_quarantined) VALUES (?, ?, ?, ?, ?, ?)", 90901, name, nil, ActressOriginScrape, false, false).Error)
	}

	require.NoError(t, backfillActressCandidateNameKeys(t.Context(), db.DB))
	var candidates []models.Actress
	require.NoError(t, db.Where("dmm_id = ?", 90901).Order("id").Find(&candidates).Error)
	require.Len(t, candidates, 2)
	for i := range candidates {
		require.True(t, candidates[i].AmbiguityQuarantined)
		require.Empty(t, candidates[i].NameKey)
	}
}

func TestCandidateBackfillRollsBackWhenLegacyQuarantineCannotBeCleared(t *testing.T) {
	db := newCreditTestDB(t)
	candidate := models.Actress{JapaneseName: "Recovered", Origin: ActressOriginScrape, NameKey: "legacy", AmbiguityQuarantined: true}
	require.NoError(t, db.Create(&candidate).Error)
	require.NoError(t, db.Exec("CREATE TRIGGER fail_candidate_unquarantine BEFORE UPDATE OF ambiguity_quarantined ON actresses WHEN NEW.ambiguity_quarantined = 0 BEGIN SELECT RAISE(ABORT, 'unquarantine refused'); END").Error)

	err := backfillActressCandidateNameKeys(t.Context(), db.DB)
	require.ErrorContains(t, err, "unquarantine refused")
	var stored models.Actress
	require.NoError(t, db.First(&stored, candidate.ID).Error)
	require.True(t, stored.AmbiguityQuarantined)
	require.Equal(t, "legacy", stored.NameKey, "transaction rollback must retain the prior key")
}

func TestRepositoryCreateConstraintContext(t *testing.T) {
	t.Run("genre name", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := newGenreRepository(db)
		original := models.Genre{Name: "Existing genre"}
		require.NoError(t, repo.Create(t.Context(), &original))
		err := repo.Create(t.Context(), &models.Genre{Name: original.Name})
		var constraint sqlite3.Error
		require.ErrorAs(t, err, &constraint)
		require.Equal(t, sqlite3.ErrConstraintUnique, constraint.ExtendedCode)
		require.ErrorContains(t, err, "create genre Existing genre")
		stored, err := repo.FindByID(t.Context(), original.ID)
		require.NoError(t, err)
		require.Equal(t, original, *stored)
		count, err := repo.Count(t.Context())
		require.NoError(t, err)
		require.Equal(t, int64(1), count)
	})
	t.Run("history ID", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewHistoryRepository(db)
		original := models.History{MovieID: "original", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess}
		require.NoError(t, repo.Create(t.Context(), &original))
		err := repo.Create(t.Context(), &models.History{ID: original.ID, MovieID: "replacement"})
		var constraint sqlite3.Error
		require.ErrorAs(t, err, &constraint)
		require.Equal(t, sqlite3.ErrConstraintPrimaryKey, constraint.ExtendedCode)
		require.ErrorContains(t, err, fmt.Sprintf("create history %d", original.ID))
		stored, err := repo.FindByID(t.Context(), original.ID)
		require.NoError(t, err)
		require.Equal(t, original, *stored)
		count, err := repo.Count(t.Context())
		require.NoError(t, err)
		require.Equal(t, int64(1), count)
	})
	t.Run("job ID", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewJobRepository(db)
		original := models.Job{ID: "existing-job", Status: models.JobStatusCompleted, TotalFiles: 4}
		require.NoError(t, repo.Create(t.Context(), &original))
		err := repo.Create(t.Context(), &models.Job{ID: original.ID, Status: models.JobStatusFailed})
		var constraint sqlite3.Error
		require.ErrorAs(t, err, &constraint)
		require.Equal(t, sqlite3.ErrConstraintPrimaryKey, constraint.ExtendedCode)
		require.ErrorContains(t, err, "create job existing-job")
		stored, err := repo.FindByID(t.Context(), original.ID)
		require.NoError(t, err)
		require.Equal(t, original, *stored)
		count, err := repo.Count(t.Context())
		require.NoError(t, err)
		require.Equal(t, int64(1), count)
	})
}

func TestRepositoryCountUsesEntityTable(t *testing.T) {
	db, _, _ := moviePersistenceFixture(t)
	operationRepo := NewBatchFileOperationRepository(db)
	for i := 0; i < 3; i++ {
		require.NoError(t, operationRepo.Create(t.Context(), &models.BatchFileOperation{
			MovieID: "persistence-target", OriginalPath: fmt.Sprintf("source-%d.mp4", i), NewPath: fmt.Sprintf("organized-%d.mp4", i),
			OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied,
		}))
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range []struct {
		name  string
		want  int64
		count func(context.Context) (int64, error)
	}{
		{"movies", 2, NewMovieRepository(db).Count},
		{"genres", 1, newGenreRepository(db).Count},
		{"batch file operations", 3, operationRepo.Count},
	} {
		t.Run(tc.name, func(t *testing.T) {
			count, err := tc.count(t.Context())
			require.NoError(t, err)
			require.Equal(t, tc.want, count, "count must select the repository's entity table")
			count, err = tc.count(cancelled)
			require.ErrorIs(t, err, context.Canceled)
			require.ErrorContains(t, err, "count "+tc.name)
			require.Zero(t, count)
			count, err = tc.count(t.Context())
			require.NoError(t, err)
			require.Equal(t, tc.want, count, "cancellation must not poison later queries")
		})
	}
}

// Keep TEMP triggers on the same SQLite connection used by the public calls.
func newRollbackContractDB(t *testing.T) *DB {
	t.Helper()
	db := newCreditTestDB(t)
	pool, err := db.DB.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	pool.SetMaxIdleConns(1)
	return db
}

func TestAliasGroupQueryFailuresReturnNoPartialGroup(t *testing.T) {
	for _, tc := range []struct {
		name, input, column, key string
	}{
		{"canonical lookup", "Canonical", "canonical_name_key", "canonical"},
		{"alias lookup", "Alias", "alias_name_key", "alias"},
		{"resolved canonical lookup", "Alias", "canonical_name_key", "canonical"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newRollbackContractDB(t)
			repo := NewActressAliasRepository(db)
			require.NoError(t, repo.Create(t.Context(), &models.ActressAlias{AliasName: "Alias", CanonicalName: "Canonical"}))
			before := previewDatabaseState(t, db)
			fault := errors.New("alias group lookup unavailable")
			fired := 0
			const hook = "test:alias_group_lookup_failure"
			require.NoError(t, db.Callback().Query().After("gorm:query").Register(hook, func(tx *gorm.DB) {
				if tx.Statement.Table == "actress_aliases" && strings.Contains(tx.Statement.SQL.String(), tc.column+" = ?") &&
					len(tx.Statement.Vars) > 0 && tx.Statement.Vars[0] == tc.key {
					fired++
					_ = tx.AddError(fault)
				}
			}))
			t.Cleanup(func() { _ = db.Callback().Query().Remove(hook) })

			group, err := repo.GetAliasGroup(t.Context(), tc.input)
			require.ErrorIs(t, err, fault)
			require.Equal(t, AliasGroup{}, group, "a failed lookup must not expose a partial canonical or names list")
			require.Equal(t, 1, fired)
			require.NoError(t, db.Callback().Query().Remove(hook))
			require.Equal(t, before, previewDatabaseState(t, db))
			group, err = repo.GetAliasGroup(t.Context(), tc.input)
			require.NoError(t, err)
			require.Equal(t, AliasGroup{Canonical: "Canonical", Names: []string{"Canonical", "Alias"}}, group)
		})
	}
}

func requireTriggerFailure(t *testing.T, err error, message string) {
	t.Helper()
	var sqliteErr sqlite3.Error
	require.ErrorAs(t, err, &sqliteErr)
	require.Equal(t, sqlite3.ErrConstraintTrigger, sqliteErr.ExtendedCode)
	require.EqualError(t, sqliteErr, message)
}

func TestActressMergeAssociationFailuresRollBackIdentityAndCredits(t *testing.T) {
	for _, stage := range []string{"movie preload", "target association insert"} {
		t.Run(stage, func(t *testing.T) {
			db := newRollbackContractDB(t)
			repo := NewActressRepository(db)
			target := models.Actress{DMMID: 730021, FirstName: "Target", Aliases: "Target alias", Verified: true, Origin: ActressOriginUser}
			source := models.Actress{DMMID: 730022, FirstName: "Source", Aliases: "Source alias", Verified: true, Origin: ActressOriginUser}
			other := models.Actress{FirstName: "Bystander", Verified: true, Origin: ActressOriginUser}
			for _, actress := range []*models.Actress{&target, &source, &other} {
				require.NoError(t, repo.Create(t.Context(), actress))
			}
			aliasRepo := NewActressAliasRepository(db)
			require.NoError(t, aliasRepo.Create(t.Context(), &models.ActressAlias{AliasName: "Target alias", CanonicalName: "Target"}))
			require.NoError(t, aliasRepo.Create(t.Context(), &models.ActressAlias{AliasName: "Source alias", CanonicalName: "Source"}))
			movie := models.Movie{ContentID: "merge-rollback", ID: "MERGE-ROLLBACK", Title: "Preserved", Actresses: []models.Actress{source, other}, RenderGeneration: 7}
			require.NoError(t, db.Create(&movie).Error)
			require.NoError(t, db.Create(&models.MovieCredit{MovieContentID: movie.ContentID, ActressID: source.ID, CreditedName: "Source credit", OverrideName: "Local credit", UserOverride: true, Origin: string(models.CreditOriginUser)}).Error)
			require.NoError(t, db.Create(&models.ActressTranslation{ActressID: source.ID, Language: "en", DisplayName: "Source translation"}).Error)
			before := previewDatabaseState(t, db)

			fault := errors.New("movie association preload unavailable")
			fired := 0
			const hook = "test:merge_movie_preload_failure"
			const trigger = "reject_merge_target_association"
			if stage == "movie preload" {
				require.NoError(t, db.Callback().Query().Before("gorm:query").Register(hook, func(tx *gorm.DB) {
					if _, loadingMovies := tx.Statement.Dest.(*[]models.Movie); loadingMovies && tx.Statement.Table == "movies" {
						if _, ok := tx.Statement.Preloads["Actresses"]; ok {
							fired++
							_ = tx.AddError(fault)
						}
					}
				}))
				t.Cleanup(func() { _ = db.Callback().Query().Remove(hook) })
			} else {
				require.NoError(t, db.Exec(fmt.Sprintf(`CREATE TEMP TRIGGER %s BEFORE INSERT ON movie_actresses
WHEN NEW.movie_content_id = 'merge-rollback' AND NEW.actress_id = %d
BEGIN SELECT RAISE(ABORT, 'target association rejected'); END`, trigger, target.ID)).Error)
				t.Cleanup(func() { _ = db.Exec("DROP TRIGGER IF EXISTS " + trigger).Error })
			}

			result, err := repo.Merge(t.Context(), target.ID, source.ID, map[string]string{"first_name": MergeResolutionSource})
			require.Nil(t, result)
			require.ErrorContains(t, err, "actress movie associations")
			if stage == "movie preload" {
				require.ErrorIs(t, err, fault)
				require.Equal(t, 1, fired)
				require.NoError(t, db.Callback().Query().Remove(hook))
			} else {
				requireTriggerFailure(t, err, "target association rejected")
				require.NoError(t, db.Exec("DROP TRIGGER "+trigger).Error)
			}
			// Includes both complete identities, canonical/alias indexes, credits,
			// translations, movie joins, and render generation/timestamps.
			require.Equal(t, before, previewDatabaseState(t, db))
			result, err = repo.Merge(t.Context(), target.ID, source.ID, map[string]string{"first_name": MergeResolutionSource})
			require.NoError(t, err, "removing the scoped fault allows the same public operation to finish")
			require.Equal(t, 1, result.UpdatedMovies)
			_, err = repo.FindByID(t.Context(), source.ID)
			require.ErrorIs(t, err, ErrNotFound)
		})
	}
}

func TestMovieDeleteFailuresRollBackAllAssociatedRows(t *testing.T) {
	for _, tc := range []struct{ name, table, key, context string }{
		{"genre clear", "movie_genres", "movie_content_id", "clear genres for movie"},
		{"final movie delete", "movies", "content_id", "delete movie"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newRollbackContractDB(t)
			actress := models.Actress{FirstName: "Preserved", Verified: true, Origin: ActressOriginUser}
			former := models.Actress{FirstName: "Former assignment", Verified: true, Origin: ActressOriginUser}
			genre := models.Genre{Name: "Preserved genre"}
			require.NoError(t, db.Create(&actress).Error)
			require.NoError(t, db.Create(&former).Error)
			require.NoError(t, db.Create(&genre).Error)
			movie := models.Movie{ContentID: "delete-rollback", ID: "DELETE-ROLLBACK", Title: "Preserved movie", Actresses: []models.Actress{actress}, Genres: []models.Genre{genre}, RenderGeneration: 9}
			require.NoError(t, db.Create(&movie).Error)
			credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: actress.ID, CreditedName: "Preserved credit", Origin: string(models.CreditOriginUser)}
			require.NoError(t, db.Create(&credit).Error)
			require.NoError(t, db.Create(&models.CreditCollision{CreditID: credit.ID, MovieContentID: movie.ContentID, Field: models.CreditFieldCreditedName, ReportedValue: credit.CreditedName, CanonicalValue: actress.FirstName, Status: models.CollisionStatusOpen, Occurrences: 1, SourcesSeen: "fixture"}).Error)
			require.NoError(t, db.Create(&models.MovieCreditReassignment{MovieContentID: movie.ContentID, SourceActressID: former.ID, TargetActressID: actress.ID}).Error)
			require.NoError(t, db.Create(&models.MovieTranslation{MovieID: movie.ContentID, Language: "en", Title: "Preserved translation"}).Error)
			require.NoError(t, db.Create(&models.MovieTag{MovieID: movie.ContentID, Tag: "Preserved tag"}).Error)
			before := previewDatabaseState(t, db)
			require.NoError(t, db.Exec(fmt.Sprintf(`CREATE TEMP TRIGGER reject_movie_delete BEFORE DELETE ON %s
WHEN OLD.%s = 'delete-rollback' BEGIN SELECT RAISE(ABORT, 'movie delete rejected'); END`, tc.table, tc.key)).Error)
			t.Cleanup(func() { _ = db.Exec("DROP TRIGGER IF EXISTS reject_movie_delete").Error })

			repo := NewMovieRepository(db)
			err := repo.Delete(t.Context(), movie.ID)
			require.ErrorContains(t, err, tc.context)
			requireTriggerFailure(t, err, "movie delete rejected")
			require.Equal(t, before, previewDatabaseState(t, db), "earlier association and metadata deletes must roll back")
			require.NoError(t, db.Exec("DROP TRIGGER reject_movie_delete").Error)
			require.NoError(t, repo.Delete(t.Context(), movie.ID))
			for _, table := range []string{"movies", "movie_actresses", "movie_genres", "movie_credits", "credit_collisions", "movie_credit_reassignments", "movie_translations", "movie_tags"} {
				var count int64
				require.NoError(t, db.Table(table).Count(&count).Error)
				require.Zero(t, count, table)
			}
			var count int64
			require.NoError(t, db.Model(&models.Actress{}).Count(&count).Error)
			require.EqualValues(t, 2, count, "deleting a movie must retain the shared identities")
			require.NoError(t, db.Model(&models.Genre{}).Count(&count).Error)
			require.EqualValues(t, 1, count, "deleting a movie must retain the shared genre")
		})
	}
}

func TestNonJournalMetadataWriteFailurePreservesEntireOperation(t *testing.T) {
	db := newRollbackContractDB(t)
	repo := NewBatchFileOperationRepository(db)
	job := models.Job{ID: "metadata-failure", Status: models.JobStatusRunning, Files: "[]", StartedAt: time.Now().UTC()}
	require.NoError(t, NewJobRepository(db).Create(t.Context(), &job))
	op := models.BatchFileOperation{
		BatchJobID: job.ID, MovieID: "ORIGINAL", OriginalPath: "/source/original.mp4", NewPath: "/library/original.mp4",
		OperationType: models.OperationTypeMove, NFOSnapshot: "<movie>original</movie>", NFOPath: "/library/original.nfo",
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{"/library"}}),
		RevertStatus:   models.RevertStatusApplied, OriginalDirPath: "/source",
	}
	require.NoError(t, repo.Create(t.Context(), &op))
	original, err := repo.FindByID(t.Context(), op.ID)
	require.NoError(t, err)
	before := previewDatabaseState(t, db)
	require.NoError(t, db.Exec(fmt.Sprintf(`CREATE TEMP TRIGGER reject_operation_metadata BEFORE UPDATE OF new_path ON batch_file_operations
WHEN OLD.id = %d BEGIN SELECT RAISE(ABORT, 'operation metadata rejected'); END`, op.ID)).Error)
	t.Cleanup(func() { _ = db.Exec("DROP TRIGGER IF EXISTS reject_operation_metadata").Error })

	incoming := *original
	incoming.MovieID = "CHANGED"
	incoming.NewPath = "/library/changed.mp4"
	incoming.NFOSnapshot = "<movie>changed</movie>"
	incoming.NFOPath = "/library/changed.nfo"
	incoming.InPlaceRenamed = true
	incoming.RevertStatus = models.RevertStatusFailed
	incoming.GeneratedFiles = `{"roots":["/stale-journal"]}`
	incoming.CreatedAt = original.CreatedAt.Add(-time.Hour)
	err = repo.UpdateNonJournalFields(t.Context(), &incoming)
	require.ErrorContains(t, err, "update non-journal fields")
	requireTriggerFailure(t, err, "operation metadata rejected")
	require.Equal(t, before, previewDatabaseState(t, db), "journal, status, metadata and both timestamps must survive the rejected UPDATE")

	require.NoError(t, db.Exec("DROP TRIGGER reject_operation_metadata").Error)
	require.NoError(t, repo.UpdateNonJournalFields(t.Context(), &incoming), "failed BEGIN IMMEDIATE work must release its writer lock")
	stored, err := repo.FindByID(t.Context(), op.ID)
	require.NoError(t, err)
	require.Equal(t, incoming.MovieID, stored.MovieID)
	require.Equal(t, incoming.NewPath, stored.NewPath)
	require.Equal(t, incoming.NFOSnapshot, stored.NFOSnapshot)
	require.Equal(t, incoming.NFOPath, stored.NFOPath)
	require.True(t, stored.InPlaceRenamed)
	require.Equal(t, incoming.RevertStatus, stored.RevertStatus)
	require.Equal(t, incoming.CreatedAt, stored.CreatedAt)
	require.Equal(t, original.GeneratedFiles, stored.GeneratedFiles, "even a successful metadata update must not overwrite the journal")
}

func TestMissingOperationUnderLiveJobIsNotResurrected(t *testing.T) {
	db := newRollbackContractDB(t)
	job := models.Job{ID: "missing-operation", Status: models.JobStatusRunning, Files: "[]", StartedAt: time.Now().UTC()}
	require.NoError(t, NewJobRepository(db).Create(t.Context(), &job))
	before := previewDatabaseState(t, db)
	repo := NewBatchFileOperationRepository(db)
	err := repo.Update(t.Context(), &models.BatchFileOperation{ID: 730031, BatchJobID: job.ID, NewPath: "/must-not-exist", RevertStatus: models.RevertStatusApplied})
	require.ErrorIs(t, err, ErrNotFound)
	require.NotErrorIs(t, err, ErrJobPruning)
	require.Equal(t, before, previewDatabaseState(t, db))
	stored, err := repo.FindByID(t.Context(), 730031)
	require.ErrorIs(t, err, ErrNotFound)
	require.Nil(t, stored)
}

func updatePolicyDB(t *testing.T) *DB {
	t.Helper()
	db := setupBaseRepoTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return db
}

func rejectPolicyUpdate(t *testing.T, db *DB, table string) {
	t.Helper()
	// All callers use fixed table names and an isolated database. The policy
	// rejects updates, not reads, so the original record can still be verified.
	require.NoError(t, db.Exec(fmt.Sprintf("CREATE TRIGGER reject_policy_update BEFORE UPDATE ON %s BEGIN SELECT RAISE(ABORT, 'record is protected'); END", table)).Error)
}

func TestReplacementUpsertPolicyPreservesExistingRecord(t *testing.T) {
	t.Run("genre", func(t *testing.T) {
		db := updatePolicyDB(t)
		repo := NewGenreReplacementRepository(db)
		ctx := context.Background()
		require.NoError(t, repo.Upsert(ctx, &models.GenreReplacement{Original: "protected", Replacement: "kept"}))
		before, err := repo.FindByOriginal(ctx, "protected")
		require.NoError(t, err)
		rejectPolicyUpdate(t, db, "genre_replacements")
		err = repo.Upsert(ctx, &models.GenreReplacement{Original: "protected", Replacement: "rejected"})
		require.EqualError(t, err, "update genre replacement protected: record is protected")
		after, err := repo.FindByOriginal(ctx, "protected")
		require.NoError(t, err)
		require.Equal(t, before, after)
	})
	t.Run("word", func(t *testing.T) {
		db := updatePolicyDB(t)
		repo := NewWordReplacementRepository(db)
		ctx := context.Background()
		require.NoError(t, repo.Upsert(ctx, &models.WordReplacement{Original: "protected", Replacement: "kept", MatchMode: models.MatchModeWildcard}))
		before, err := repo.FindByOriginal(ctx, "protected")
		require.NoError(t, err)
		rejectPolicyUpdate(t, db, "word_replacements")
		err = repo.Upsert(ctx, &models.WordReplacement{Original: "protected", Replacement: "rejected", MatchMode: models.MatchModeLiteral})
		require.EqualError(t, err, "update word replacement protected: record is protected")
		after, err := repo.FindByOriginal(ctx, "protected")
		require.NoError(t, err)
		require.Equal(t, before, after)
	})
}

func TestTokenRegenerationPolicyPreservesHashAndPrefix(t *testing.T) {
	db := updatePolicyDB(t)
	repo := NewApiTokenRepository(db)
	ctx := context.Background()
	require.NoError(t, repo.Create(ctx, &models.ApiToken{ID: "protected", Name: "fixture", TokenHash: "1111111111111111111111111111111111111111111111111111111111111111", TokenPrefix: "11111111"}))
	before, err := repo.FindByID(ctx, "protected")
	require.NoError(t, err)
	rejectPolicyUpdate(t, db, "api_tokens")
	result, err := repo.Regenerate(ctx, "protected", "2222222222222222222222222222222222222222222222222222222222222222", "22222222")
	require.Nil(t, result)
	require.EqualError(t, err, "regenerate api token protected: record is protected")
	after, err := repo.FindByID(ctx, "protected")
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestTranslationUpsertPolicyPreservesExistingRecord(t *testing.T) {
	t.Run("movie", func(t *testing.T) {
		db := updatePolicyDB(t)
		ctx := context.Background()
		require.NoError(t, NewMovieRepository(db).Create(ctx, createTestMovie("POLICY-001")))
		repo := newMovieTranslationRepository(db)
		require.NoError(t, repo.Upsert(ctx, &models.MovieTranslation{MovieID: "POLICY-001", Language: "en", Title: "kept", Description: "original description"}))
		before, err := repo.base.findByOwnerAndLanguage(ctx, "POLICY-001", "en")
		require.NoError(t, err)
		rejectPolicyUpdate(t, db, "movie_translations")
		err = repo.Upsert(ctx, &models.MovieTranslation{MovieID: "POLICY-001", Language: "en", Title: "rejected"})
		require.EqualError(t, err, "update translation POLICY-001/en: record is protected")
		after, err := repo.base.findByOwnerAndLanguage(ctx, "POLICY-001", "en")
		require.NoError(t, err)
		require.Equal(t, before, after)
	})
	t.Run("genre", func(t *testing.T) {
		db := updatePolicyDB(t)
		ctx := context.Background()
		genre, err := newGenreRepository(db).FindOrCreate(ctx, "Policy genre")
		require.NoError(t, err)
		repo := newGenreTranslationRepository(db)
		require.NoError(t, repo.Upsert(ctx, &models.GenreTranslation{GenreID: genre.ID, Language: "en", Name: "kept"}))
		before, err := repo.FindByGenreAndLanguage(ctx, genre.ID, "en")
		require.NoError(t, err)
		rejectPolicyUpdate(t, db, "genre_translations")
		err = repo.Upsert(ctx, &models.GenreTranslation{GenreID: genre.ID, Language: "en", Name: "rejected"})
		require.EqualError(t, err, fmt.Sprintf("update genre translation %d/en: record is protected", genre.ID))
		after, err := repo.FindByGenreAndLanguage(ctx, genre.ID, "en")
		require.NoError(t, err)
		require.Equal(t, before, after)
	})
	t.Run("actress", func(t *testing.T) {
		db := updatePolicyDB(t)
		ctx := context.Background()
		actress := &models.Actress{DMMID: 10001, JapaneseName: "Policy actress"}
		require.NoError(t, NewActressRepository(db).Create(ctx, actress))
		repo := newActressTranslationRepository(db)
		require.NoError(t, repo.Upsert(ctx, &models.ActressTranslation{ActressID: actress.ID, Language: "en", DisplayName: "kept"}))
		before, err := repo.FindByActressAndLanguage(ctx, actress.ID, "en")
		require.NoError(t, err)
		rejectPolicyUpdate(t, db, "actress_translations")
		err = repo.Upsert(ctx, &models.ActressTranslation{ActressID: actress.ID, Language: "en", DisplayName: "rejected"})
		require.EqualError(t, err, fmt.Sprintf("update actress translation %d/en: record is protected", actress.ID))
		after, err := repo.FindByActressAndLanguage(ctx, actress.ID, "en")
		require.NoError(t, err)
		require.Equal(t, before, after)
	})
}

func TestJobRepository_CommitEnvelope_GenerationCAS(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewJobRepository(db)
	job := seedEnvelopeGenerationJobP6(t, repo, "p6-generation-cas")

	candidate := *job
	candidate.Results = "generation-one"
	accepted, err := repo.CommitEnvelope(context.Background(), &candidate, 0)
	require.NoError(t, err)
	require.Equal(t, uint64(1), accepted)
	require.Equal(t, uint64(1), candidate.EnvelopeGeneration)

	loaded, err := repo.FindByID(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, uint64(1), loaded.EnvelopeGeneration)
	require.Equal(t, "generation-one", loaded.Results)

	stale := *loaded
	stale.Results = "stale-writer"
	_, err = repo.CommitEnvelope(context.Background(), &stale, 0)
	require.ErrorIs(t, err, ErrStaleEnvelopeGeneration)

	future := *loaded
	future.Results = "future-writer"
	_, err = repo.CommitEnvelope(context.Background(), &future, 99)
	require.ErrorIs(t, err, ErrStaleEnvelopeGeneration)

	unchanged, err := repo.FindByID(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, uint64(1), unchanged.EnvelopeGeneration)
	require.Equal(t, "generation-one", unchanged.Results)
}
