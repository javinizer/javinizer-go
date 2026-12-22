package database

import (
	"context"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestMovieRepositoryFindByIDLoadsCredits(t *testing.T) {
	db, _, credit, _ := collisionFixture(t)
	repo := NewMovieRepository(db)
	movie, err := repo.FindByID(t.Context(), credit.MovieContentID)
	require.NoError(t, err)
	require.Len(t, movie.Credits, 1)
	require.Equal(t, credit.ID, movie.Credits[0].ID)
	require.NotNil(t, movie.Credits[0].Actress)
	injectDatabaseCallbackError(t, db, "query", "movie_credits", 1)
	_, err = repo.FindByID(t.Context(), credit.MovieContentID)
	require.Error(t, err)
}

func TestMovieDeleteCreditCleanupErrorRollsBack(t *testing.T) {
	db, _, credit, _ := collisionFixture(t)
	injectDatabaseCallbackError(t, db, "delete", "credit_collisions", 1)
	err := NewMovieRepository(db).Delete(t.Context(), credit.MovieContentID)
	require.Error(t, err)
	var movie models.Movie
	require.NoError(t, db.First(&movie, "content_id = ?", credit.MovieContentID).Error)
}

func TestActressDeleteErrorsRollback(t *testing.T) {
	t.Run("cleanup", func(t *testing.T) {
		db, _, credit, _ := collisionFixture(t)
		injectDatabaseCallbackError(t, db, "delete", "movie_credits", 1)
		err := NewActressRepository(db).Delete(t.Context(), credit.ActressID)
		require.Error(t, err)
		var actress models.Actress
		require.NoError(t, db.First(&actress, credit.ActressID).Error)
	})
	t.Run("actress", func(t *testing.T) {
		db := newCreditTestDB(t)
		actress := models.Actress{FirstName: "Delete"}
		require.NoError(t, db.Create(&actress).Error)
		injectDatabaseCallbackError(t, db, "delete", "actresses", 1)
		err := NewActressRepository(db).Delete(t.Context(), actress.ID)
		require.Error(t, err)
	})
}

func TestActressMergeReturnsCollisionReconciliationError(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	target := models.Actress{FirstName: "Target", Verified: true, Origin: ActressOriginUser}
	source := models.Actress{FirstName: "Source", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&target).Error)
	require.NoError(t, db.Create(&source).Error)
	plan, err := repo.merger.PlanMerge(context.Background(), target.ID, source.ID, nil)
	require.NoError(t, err)
	require.NoError(t, db.DB.Exec("DROP TABLE credit_collisions").Error)

	_, err = repo.merger.ExecuteMerge(context.Background(), plan, db)
	require.Error(t, err)
}

func TestMoveCreditsReturnsSuppressedAssociationDeleteError(t *testing.T) {
	db := newCreditTestDB(t)
	target := models.Actress{FirstName: "Target", Verified: true, Origin: ActressOriginUser}
	source := models.Actress{FirstName: "Source", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&target).Error)
	require.NoError(t, db.Create(&source).Error)
	targetCredit := models.MovieCredit{MovieContentID: "suppressed-delete-error", ActressID: target.ID, CreditedName: "Target", Origin: string(models.CreditOriginScrape)}
	sourceCredit := models.MovieCredit{MovieContentID: "suppressed-delete-error", ActressID: source.ID, CreditedName: "Source", Origin: string(models.CreditOriginScrape), Suppressed: true}
	require.NoError(t, db.Create(&targetCredit).Error)
	require.NoError(t, db.Create(&sourceCredit).Error)
	require.NoError(t, db.DB.Exec("DROP TABLE movie_actresses").Error)

	require.Error(t, moveCredits(db.DB, source.ID, target.ID, "", "", ""))
}

func TestActressMergeReturnsAliasRetargetError(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	target := models.Actress{FirstName: "Old", JapaneseName: "旧名", Verified: true, Origin: ActressOriginUser}
	source := models.Actress{FirstName: "New", JapaneseName: "新名", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&target).Error)
	require.NoError(t, db.Create(&source).Error)
	require.NoError(t, db.Create(&models.ActressAlias{AliasName: "Legacy Alias", CanonicalName: "旧名"}).Error)
	plan, err := repo.merger.PlanMerge(context.Background(), target.ID, source.ID, map[string]string{"japanese_name": "source"})
	require.NoError(t, err)
	require.NoError(t, db.DB.Exec("DROP TABLE actress_aliases").Error)

	_, err = repo.merger.ExecuteMerge(context.Background(), plan, db)
	require.Error(t, err)
}

func TestMoveCreditsReturnsSuppressedAssociationDeleteErrorWithoutDuplicateCredit(t *testing.T) {
	db := newCreditTestDB(t)
	target := models.Actress{FirstName: "Target", Verified: true, Origin: ActressOriginUser}
	source := models.Actress{FirstName: "Source", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&target).Error)
	require.NoError(t, db.Create(&source).Error)
	sourceCredit := models.MovieCredit{MovieContentID: "suppressed-delete-error-only", ActressID: source.ID, CreditedName: "Source", Origin: string(models.CreditOriginScrape), Suppressed: true}
	require.NoError(t, db.Create(&sourceCredit).Error)
	require.NoError(t, db.DB.Exec("DROP TABLE movie_actresses").Error)

	require.Error(t, moveCredits(db.DB, source.ID, target.ID, "", "", ""))
}

func TestActressMergeReturnsSourceLookupError(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	target := models.Actress{FirstName: "Target", Verified: true, Origin: ActressOriginUser}
	source := models.Actress{FirstName: "Source", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&target).Error)
	require.NoError(t, db.Create(&source).Error)
	plan, err := repo.merger.PlanMerge(context.Background(), target.ID, source.ID, nil)
	require.NoError(t, err)
	require.NoError(t, db.DB.Exec("DROP TABLE actresses").Error)

	_, err = repo.merger.ExecuteMerge(context.Background(), plan, db)
	require.Error(t, err)
}

func TestActressMergeReturnsTargetLookupError(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	target := models.Actress{DMMID: 11001, FirstName: "Target", Verified: true, Origin: ActressOriginUser}
	source := models.Actress{DMMID: 11002, FirstName: "Source", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&target).Error)
	require.NoError(t, db.Create(&source).Error)
	plan, err := repo.merger.PlanMerge(context.Background(), target.ID, source.ID, map[string]string{"dmm_id": "source"})
	require.NoError(t, err)
	plan.TargetID = 999999

	_, err = repo.merger.ExecuteMerge(context.Background(), plan, db)
	require.Error(t, err)
}

func TestActressMergeMapsDuplicateKeyUpdateError(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	target := models.Actress{FirstName: "Target", Verified: true, Origin: ActressOriginUser}
	source := models.Actress{FirstName: "Source", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&target).Error)
	require.NoError(t, db.Create(&source).Error)
	plan, err := repo.merger.PlanMerge(context.Background(), target.ID, source.ID, nil)
	require.NoError(t, err)
	callbackName := "test:merge_duplicate_actress_update"
	require.NoError(t, db.DB.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "actresses" {
			_ = tx.AddError(gorm.ErrDuplicatedKey)
		}
	}))
	t.Cleanup(func() { _ = db.DB.Callback().Update().Remove(callbackName) })

	_, err = repo.merger.ExecuteMerge(context.Background(), plan, db)
	require.ErrorIs(t, err, ErrActressMergeUniqueConstraint)
}

func TestActressMergeReturnsGenericTargetUpdateError(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	target := models.Actress{FirstName: "Target", Verified: true, Origin: ActressOriginUser}
	source := models.Actress{FirstName: "Source", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&target).Error)
	require.NoError(t, db.Create(&source).Error)
	plan, err := repo.merger.PlanMerge(context.Background(), target.ID, source.ID, nil)
	require.NoError(t, err)
	injectDatabaseCallbackError(t, db, "update", "actresses", 1)

	_, err = repo.merger.ExecuteMerge(context.Background(), plan, db)
	require.Error(t, err)
}

func TestRepositoryDroppedTableErrorBranches(t *testing.T) {
	now := time.Now().UTC()
	ctx := context.TODO()

	type dropCase struct {
		name string
		run  func(db *DB) error
	}
	groups := []struct {
		table string
		cases []dropCase
	}{
		{
			table: "actresses",
			cases: []dropCase{
				{"actress_update", func(db *DB) error {
					return NewActressRepository(db).Update(ctx, &models.Actress{ID: 1, DMMID: 99999, JapaneseName: "ErrBranch"})
				}},
				{"actress_search", func(db *DB) error { _, err := NewActressRepository(db).Search(ctx, "test"); return err }},
				{"actress_search_empty", func(db *DB) error { _, err := NewActressRepository(db).Search(ctx, ""); return err }},
				{"actress_load_pair", func(db *DB) error { _, _, err := NewActressRepository(db).merger.loadPair(ctx, 1, 2); return err }},
			},
		},
		{
			table: "jobs",
			cases: []dropCase{
				{"job_update", func(db *DB) error {
					return NewJobRepository(db).Update(ctx, &models.Job{ID: "err-job-upd", Status: models.JobStatusPending})
				}},
				{"job_delete_organized_older_than", func(db *DB) error {
					return NewJobRepository(db).DeleteOrganizedOlderThan(ctx, now)
				}},
			},
		},
		{
			table: "actress_translations",
			cases: []dropCase{
				{"actress_translation_delete", func(db *DB) error {
					return newActressTranslationRepository(db).Delete(ctx, 1, "en")
				}},
			},
		},
		{
			table: "genre_replacements",
			cases: []dropCase{
				{"genre_replacement_delete", func(db *DB) error {
					return NewGenreReplacementRepository(db).Delete(ctx, "SomeGenre")
				}},
			},
		},
		{
			table: "history",
			cases: []dropCase{
				{"history_delete_by_movie_id", func(db *DB) error { return NewHistoryRepository(db).DeleteByMovieID(ctx, "MOV-001") }},
				{"history_delete_older_than", func(db *DB) error { return NewHistoryRepository(db).DeleteOlderThan(ctx, now) }},
				{"history_find_by_batch_job_id", func(db *DB) error {
					_, err := NewHistoryRepository(db).FindByBatchJobID(ctx, "batch-1")
					return err
				}},
			},
		},
		{
			table: "movie_tags",
			cases: []dropCase{
				{"movie_tag_remove", func(db *DB) error { return NewMovieTagRepository(db).RemoveTag(ctx, "mov-1", "tag1") }},
				{"movie_tag_remove_all", func(db *DB) error { return NewMovieTagRepository(db).RemoveAllTags(ctx, "mov-1") }},
				{"movie_tag_get_for_movie", func(db *DB) error { _, err := NewMovieTagRepository(db).GetTagsForMovie(ctx, "mov-1"); return err }},
				{"movie_tag_get_movies_with_tag", func(db *DB) error { _, err := NewMovieTagRepository(db).GetMoviesWithTag(ctx, "tag1"); return err }},
				{"movie_tag_list_all", func(db *DB) error { _, err := NewMovieTagRepository(db).ListAll(ctx); return err }},
				{"movie_tag_list_all_chunked", func(db *DB) error { _, err := NewMovieTagRepository(db).ListAllChunked(ctx, 100); return err }},
				{"movie_tag_get_unique_list", func(db *DB) error { _, err := NewMovieTagRepository(db).GetUniqueTagsList(ctx); return err }},
			},
		},
		{
			table: "content_id_mappings",
			cases: []dropCase{
				{"cid_mapping_create", func(db *DB) error {
					return NewContentIDMappingRepository(db).Create(ctx, &models.ContentIDMapping{SearchID: "ERR-CID-001", ContentID: "err_content", Source: "test"})
				}},
				{"cid_mapping_delete", func(db *DB) error { return NewContentIDMappingRepository(db).Delete(ctx, "ERR-CID-001") }},
				{"cid_mapping_get_all", func(db *DB) error { _, err := NewContentIDMappingRepository(db).GetAll(ctx); return err }},
			},
		},
		{
			table: "events",
			cases: []dropCase{
				{"event_delete_older_than", func(db *DB) error { _, err := NewEventRepository(db).DeleteOlderThan(ctx, now); return err }},
				{"event_count_group_by_source", func(db *DB) error { _, err := NewEventRepository(db).CountGroupBySource(ctx); return err }},
			},
		},
		{
			table: "api_tokens",
			cases: []dropCase{
				{"api_token_list_active", func(db *DB) error { _, err := NewApiTokenRepository(db).ListActive(ctx); return err }},
				{"api_token_revoke", func(db *DB) error { return NewApiTokenRepository(db).Revoke(ctx, "some-id") }},
				{"api_token_update_last_used", func(db *DB) error { return NewApiTokenRepository(db).UpdateLastUsed(ctx, "some-id") }},
			},
		},
		{
			table: "genres",
			cases: []dropCase{
				{"base_repo_list", func(db *DB) error {
					repo := NewBaseRepository[models.Genre, uint](
						db, "genre",
						func(g models.Genre) string { return g.Name },
						WithNewEntity[models.Genre, uint](func() models.Genre { return models.Genre{} }),
					)
					_, err := repo.List(ctx, 10, 0)
					return err
				}},
				{"genre_find_or_create", func(db *DB) error { _, err := newGenreRepository(db).FindOrCreate(ctx, "ErrGenre"); return err }},
			},
		},
		{
			table: "movies",
			cases: []dropCase{
				{"movie_list", func(db *DB) error { _, err := NewMovieRepository(db).List(ctx, 10, 0); return err }},
				{"movie_delete", func(db *DB) error { return NewMovieRepository(db).Delete(ctx, "some-id") }},
				{"movie_find_by_id", func(db *DB) error { _, err := NewMovieRepository(db).FindByID(ctx, "some-id"); return err }},
				{"movie_find_by_content_id", func(db *DB) error {
					_, err := NewMovieRepository(db).FindByContentID(ctx, "some-content-id")
					return err
				}},
				{"upsert_movie_core_save", func(db *DB) error {
					return upsertMovieCore(db.WithContext(ctx), db, &models.Movie{ContentID: "core-err-test", ID: "CORE-ERR-001", DisplayTitle: "Test"}, nil, nil, nil)
				}},
			},
		},
		{
			table: "batch_file_operations",
			cases: []dropCase{
				{"bfo_find_by_batch_job_id", func(db *DB) error {
					_, err := NewBatchFileOperationRepository(db).FindByBatchJobID(ctx, "batch-1")
					return err
				}},
				{"bfo_find_by_batch_job_id_and_status", func(db *DB) error {
					_, err := NewBatchFileOperationRepository(db).FindByBatchJobIDAndRevertStatus(ctx, "batch-1", models.RevertStatusApplied)
					return err
				}},
				{"bfo_update_revert_status", func(db *DB) error {
					return NewBatchFileOperationRepository(db).UpdateRevertStatus(ctx, 1, models.RevertStatusReverted)
				}},
				{"bfo_count_by_batch_job_id", func(db *DB) error {
					_, err := NewBatchFileOperationRepository(db).CountByBatchJobID(ctx, "batch-1")
					return err
				}},
				{"bfo_count_by_batch_job_id_and_status", func(db *DB) error {
					_, err := NewBatchFileOperationRepository(db).CountByBatchJobIDAndRevertStatus(ctx, "batch-1", models.RevertStatusApplied)
					return err
				}},
				{"bfo_count_by_batch_job_ids", func(db *DB) error {
					_, err := NewBatchFileOperationRepository(db).CountByBatchJobIDs(ctx, []string{"batch-1"})
					return err
				}},
			},
		},
		{
			table: "word_replacements",
			cases: []dropCase{
				{"word_replacement_get_map", func(db *DB) error {
					_, err := NewWordReplacementRepository(db).GetReplacementMap(ctx)
					return err
				}},
			},
		},
		{
			table: "actress_aliases",
			cases: []dropCase{
				{"actress_alias_get_map", func(db *DB) error {
					_, err := NewActressAliasRepository(db).GetAliasMap(ctx)
					return err
				}},
			},
		},
		{
			table: "movie_translations",
			cases: []dropCase{
				{"movie_translation_find_all", func(db *DB) error {
					_, err := newMovieTranslationRepository(db).base.findAllByOwner(ctx, "mov-1")
					return err
				}},
			},
		},
		{
			table: "genre_translations",
			cases: []dropCase{
				{"genre_translation_find_all", func(db *DB) error {
					_, err := newGenreTranslationRepository(db).FindAllByGenre(ctx, 1)
					return err
				}},
				{"genre_translation_find_by_ids_lang", func(db *DB) error {
					_, err := newGenreTranslationRepository(db).FindByGenreIDsAndLanguage(ctx, []uint{1, 2}, "en")
					return err
				}},
			},
		},
	}

	for _, g := range groups {
		db := newDatabaseTestDB(t)
		require.NoError(t, db.DB.Exec("DROP TABLE "+g.table).Error)
		for _, tc := range g.cases {
			t.Run(tc.name, func(t *testing.T) {
				assert.Error(t, tc.run(db))
			})
		}
	}
}

func TestCovBoost2_MovieUpsertWithTranslations_GenreTranslationUpsertErr(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewMovieRepository(db)

	movie := &models.Movie{
		ContentID: "trans-err-001", ID: "TRANS-ERR-001", DisplayTitle: "Translation Error Test",
		Genres: []models.Genre{{Name: "TransErrGenre"}},
	}
	genreTrans := []models.GenreTranslationData{{GenreIndex: 0, Language: "en", Name: "TransErrGenre_EN", SourceName: "test"}}

	// Drop genre_translations table to cause the upsert to fail
	require.NoError(t, db.DB.Exec("DROP TABLE genre_translations").Error)

	_, err := repo.UpsertWithTranslations(context.TODO(), movie, genreTrans, nil)
	assert.Error(t, err)
}

func TestCovBoost2_MovieUpsertWithTranslations_ActressTranslationUpsertErr(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewMovieRepository(db)

	movie := &models.Movie{
		ContentID: "atrans-err-001", ID: "ATRANS-ERR-001", DisplayTitle: "Actress Translation Error",
		Actresses: []models.Actress{{DMMID: 99850, JapaneseName: "TransErrActress"}},
	}
	actressTrans := []models.ActressTranslationData{{ActressIndex: 0, Language: "en", DisplayName: "TransErr_EN", SourceName: "test"}}

	require.NoError(t, db.DB.Exec("DROP TABLE actress_translations").Error)

	_, err := repo.UpsertWithTranslations(context.TODO(), movie, nil, actressTrans)
	assert.Error(t, err)
}

func TestProcessMigrationLocker_LockIsBlocking(t *testing.T) {
	locker := processMigrationLocker{}

	require.NoError(t, locker.Lock(context.Background(), nil))

	// A second lock attempt should block since processMigrationLocker uses sync.Mutex
	// We test this with a goroutine + channel to avoid deadlocking the test
	locked := make(chan struct{})
	go func() {
		_ = locker.Lock(context.Background(), nil)
		close(locked)
	}()

	// Should NOT be locked yet because the mutex is held
	select {
	case <-locked:
		t.Fatal("second lock should block while first is held")
	case <-time.After(50 * time.Millisecond):
		// Expected: still blocked
	}

	// Unlock should unblock the second goroutine
	require.NoError(t, locker.Unlock(context.Background(), nil))

	select {
	case <-locked:
		// Second lock acquired successfully after unlock
	case <-time.After(2 * time.Second):
		t.Fatal("second lock should have been acquired after unlock")
	}

	// Clean up: unlock the second lock
	require.NoError(t, locker.Unlock(context.Background(), nil))
}

func TestRunMigrationsOnStartup_NilContext(t *testing.T) {
	cfg := &Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"}
	db, err := New(cfg)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	// nil context should be handled gracefully (replaced with context.Background internally)
	require.NoError(t, db.RunMigrationsOnStartup(nil))
}

func TestMiss3_ActressTranslationFindByActressIDsAndLanguage(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := newActressTranslationRepository(db)
	actressRepo := NewActressRepository(db)

	a1 := &models.Actress{DMMID: 50201, JapaneseName: "BatchActress1"}
	a2 := &models.Actress{DMMID: 50202, JapaneseName: "BatchActress2"}
	require.NoError(t, actressRepo.Create(context.TODO(), a1))
	require.NoError(t, actressRepo.Create(context.TODO(), a2))

	require.NoError(t, repo.Upsert(context.TODO(), &models.ActressTranslation{ActressID: a1.ID, Language: "en", DisplayName: "Actress One", SourceName: "test"}))
	require.NoError(t, repo.Upsert(context.TODO(), &models.ActressTranslation{ActressID: a2.ID, Language: "en", DisplayName: "Actress Two", SourceName: "test"}))

	// Batch lookup
	result, err := repo.FindByActressIDsAndLanguage(context.TODO(), []uint{a1.ID, a2.ID}, "en")
	require.NoError(t, err)
	assert.Len(t, result[a1.ID], 1)
	assert.Len(t, result[a2.ID], 1)

	// Empty IDs
	emptyResult, err := repo.FindByActressIDsAndLanguage(context.TODO(), []uint{}, "en")
	require.NoError(t, err)
	assert.Empty(t, emptyResult)
}

func TestUpsertActressAliases_NoOpCases(t *testing.T) {
	db := newDatabaseTestDB(t)
	cases := []struct {
		name      string
		aliases   []string
		canonical string
	}{
		{"empty_canonical", []string{"SomeAlias"}, ""},
		{"canonical_as_alias", []string{"CanonicalName"}, "CanonicalName"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.NoError(t, upsertActressAliases(db.WithContext(context.TODO()), tc.aliases, tc.canonical))
		})
	}
}

func TestMiss3_BFOCountRevertedByBatchJobIDs(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBatchFileOperationRepository(db)

	require.NoError(t, repo.Create(context.TODO(), &models.BatchFileOperation{BatchJobID: "bj-rev-1", MovieID: "MOV-001", OriginalPath: "/a", NewPath: "/b", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusReverted}))
	require.NoError(t, repo.Create(context.TODO(), &models.BatchFileOperation{BatchJobID: "bj-rev-1", MovieID: "MOV-002", OriginalPath: "/c", NewPath: "/d", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied}))

	result, err := repo.CountRevertedByBatchJobIDs(context.TODO(), []string{"bj-rev-1"})
	require.NoError(t, err)
	assert.Equal(t, int64(1), result["bj-rev-1"])

	// Empty job IDs
	emptyResult, err := repo.CountRevertedByBatchJobIDs(context.TODO(), []string{})
	require.NoError(t, err)
	assert.Empty(t, emptyResult)
}

func TestMiss3_BaseRepository_CreateNil(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewBaseRepository[models.Genre, uint](
		db, "genre",
		func(g models.Genre) string { return g.Name },
		WithNewEntity[models.Genre, uint](func() models.Genre { return models.Genre{} }),
	)
	err := repo.Create(context.TODO(), nil)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "must not be nil")
}

func TestMiss4_MoveMovieAssociations_PluckError(t *testing.T) {
	db := newDatabaseTestDB(t)
	source := &models.Actress{DMMID: 10001, JapaneseName: "PluckErrSource"}
	target := &models.Actress{DMMID: 10002, JapaneseName: "PluckErrTarget"}
	require.NoError(t, db.DB.Create(source).Error)
	require.NoError(t, db.DB.Create(target).Error)

	// Drop the join table to cause a Pluck error
	require.NoError(t, db.DB.Exec("DROP TABLE movie_actresses").Error)

	var count int
	err := db.DB.Transaction(func(tx *gorm.DB) error {
		var moveErr error
		count, moveErr = moveMovieAssociations(tx, source.ID, target.ID)
		return moveErr
	})
	assert.Error(t, err)
	assert.Equal(t, 0, count)
}

func TestMiss4_LoadPair_SameID(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewActressRepository(db)
	merger := repo.merger

	_, _, err := merger.loadPair(context.TODO(), 5, 5)
	assert.Error(t, err)
	assert.ErrorIs(t, err, ErrActressMergeSameID)
}

func TestMiss4_PlanMerge_InvalidResolution(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewActressRepository(db)

	target := &models.Actress{DMMID: 10061, JapaneseName: "PlanTarget", FirstName: "TgtFirst"}
	source := &models.Actress{DMMID: 10062, JapaneseName: "PlanSource", FirstName: "SrcFirst"}
	require.NoError(t, repo.Create(context.TODO(), target))
	require.NoError(t, repo.Create(context.TODO(), source))

	_, err := repo.Merge(context.TODO(), target.ID, source.ID, map[string]string{"first_name": "invalid_value"})
	assert.Error(t, err)
}

func TestMiss4_ExecuteMerge_MoveAssocError(t *testing.T) {
	db := newDatabaseTestDB(t)
	actressRepo := NewActressRepository(db)

	target := &models.Actress{DMMID: 10101, JapaneseName: "MoveErrTarget"}
	source := &models.Actress{DMMID: 10102, JapaneseName: "MoveErrSource"}
	require.NoError(t, actressRepo.Create(context.TODO(), target))
	require.NoError(t, actressRepo.Create(context.TODO(), source))

	movie := &models.Movie{
		ContentID:    "move-err-test",
		ID:           "MOVE-ERR-001",
		DisplayTitle: "Move Error Test",
		Actresses:    []models.Actress{{DMMID: 10102}},
	}
	movieRepo := NewMovieRepository(db)
	_, err := movieRepo.Upsert(context.TODO(), movie)
	require.NoError(t, err)

	plan, err := actressRepo.merger.PlanMerge(context.TODO(), target.ID, source.ID, nil)
	require.NoError(t, err)

	// Drop the join table to cause moveMovieAssociations error
	require.NoError(t, db.DB.Exec("DROP TABLE movie_actresses").Error)

	_, err = actressRepo.merger.ExecuteMerge(context.TODO(), plan, db)
	assert.Error(t, err)
}

func TestMiss4_MovieTranslationUpsertTx_DuplicateKeyFindFails(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := newMovieTranslationRepository(db)
	movieRepo := NewMovieRepository(db)

	require.NoError(t, movieRepo.Create(context.TODO(), &models.Movie{ContentID: "mtrans-dup-findfail", ID: "MTRANS-DUP-FF", DisplayTitle: "Test"}))

	cbName := "test:inject_movie_trans_dup_find_fail"
	injectDuplicate := false
	require.NoError(t, db.DB.Callback().Create().Before("gorm:create").Register(cbName, func(tx *gorm.DB) {
		if injectDuplicate || tx.Statement == nil || tx.Statement.Schema == nil || tx.Statement.Schema.Table != "movie_translations" {
			return
		}
		injectDuplicate = true
		_ = tx.AddError(gorm.ErrDuplicatedKey)
	}))
	defer func() { _ = db.DB.Callback().Create().Remove(cbName) }()

	translation := &models.MovieTranslation{
		MovieID:  "mtrans-dup-findfail",
		Language: "en",
		Title:    "FindFails Title",
	}
	tx := db.WithContext(context.TODO())
	err := repo.UpsertTx(tx, translation)
	assert.Error(t, err)
}

func TestMiss4_LookupActressByName_LastNameOnly(t *testing.T) {
	db := newDatabaseTestDB(t)
	actressRepo := NewActressRepository(db)

	actress := &models.Actress{LastName: "LastNameOnlyLookup"}
	require.NoError(t, actressRepo.Create(context.TODO(), actress))

	found, ok, err := lookupActressByName(db.WithContext(context.TODO()), &models.Actress{LastName: "LastNameOnlyLookup"})
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, actress.ID, found.ID)
}

func TestMiss4_LookupActressByName_JapaneseNamePriority(t *testing.T) {
	db := newDatabaseTestDB(t)
	actressRepo := NewActressRepository(db)

	actress := &models.Actress{JapaneseName: "JPNamePriorityLookup", FirstName: "OtherFirst"}
	require.NoError(t, actressRepo.Create(context.TODO(), actress))

	found, ok, err := lookupActressByName(db.WithContext(context.TODO()), &models.Actress{JapaneseName: "JPNamePriorityLookup", FirstName: "DifferentFirst"})
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, "JPNamePriorityLookup", found.JapaneseName)
}

func TestMiss4_NewDB_UnsupportedType(t *testing.T) {
	cfg := &Config{Type: "mysql", DSN: "host=localhost", LogLevel: "error"}
	_, err := New(cfg)
	assert.Error(t, err)
}

func TestMiss4_WordReplacementSeed_ErrorPath(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewWordReplacementRepository(db)
	require.NoError(t, db.DB.Exec("DROP TABLE word_replacements").Error)
	SeedDefaultWordReplacements(context.TODO(), repo)
}

func TestSqliteFilePathFromDSN_EmptyCases(t *testing.T) {
	for _, dsn := range []string{"", "file:?cache=shared"} {
		t.Run(dsn, func(t *testing.T) {
			_, ok := sqliteFilePathFromDSN(dsn)
			assert.False(t, ok)
		})
	}
}

func TestMiss5_InsertOrHandleDuplicate_SaveAssocErr(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewMovieRepository(db)

	require.NoError(t, repo.Create(context.TODO(), &models.Movie{ContentID: "save-assoc-err", ID: "SAVE-ASSOC-ERR-001", DisplayTitle: "Test"}))

	// Inject duplicate key, then break saveMovieWithAssociations
	cbName := "test:inject_movie_dup_save_assoc"
	injectDuplicate := false
	require.NoError(t, db.DB.Callback().Create().Before("gorm:create").Register(cbName, func(tx *gorm.DB) {
		if injectDuplicate || tx.Statement == nil || tx.Statement.Schema == nil || tx.Statement.Schema.Table != "movies" {
			return
		}
		injectDuplicate = true
		_ = tx.AddError(gorm.ErrDuplicatedKey)
	}))
	defer func() { _ = db.DB.Callback().Create().Remove(cbName) }()

	// Upsert with genres that will fail
	require.NoError(t, db.DB.Exec("DROP TABLE movie_genres").Error)

	movie2 := &models.Movie{
		ContentID:    "save-assoc-err-2",
		ID:           "SAVE-ASSOC-ERR-002",
		DisplayTitle: "Save Assoc Err",
		Genres:       []models.Genre{{Name: "ErrGenre"}},
	}
	_, err := repo.Upsert(context.TODO(), movie2)
	assert.Error(t, err)
}

func TestMiss5_SaveMovieWithAssociations_GenreErr(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewMovieRepository(db)

	require.NoError(t, repo.Create(context.TODO(), &models.Movie{ContentID: "smw-genre-err", ID: "SMW-GENRE-ERR-001", DisplayTitle: "Test"}))

	require.NoError(t, db.DB.Exec("DROP TABLE genres").Error)

	movie := &models.Movie{
		ContentID:    "smw-genre-err",
		ID:           "SMW-GENRE-ERR-001",
		DisplayTitle: "SMW Genre Err",
		Genres:       []models.Genre{{Name: "ErrGenre"}},
	}
	err := db.DB.Transaction(func(tx *gorm.DB) error {
		return repo.upserter.saveMovieWithAssociations(tx, movie)
	})
	assert.Error(t, err)
}

func TestMiss5_SaveMovieWithAssociations_ActressErr(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewMovieRepository(db)

	require.NoError(t, repo.Create(context.TODO(), &models.Movie{ContentID: "smw-actress-err", ID: "SMW-ACTRESS-ERR-001", DisplayTitle: "Test"}))

	require.NoError(t, db.DB.Exec("DROP TABLE actresses").Error)

	movie := &models.Movie{
		ContentID:    "smw-actress-err",
		ID:           "SMW-ACTRESS-ERR-001",
		DisplayTitle: "SMW Actress Err",
		Actresses:    []models.Actress{{DMMID: 20002, JapaneseName: "ErrActress"}},
	}
	err := db.DB.Transaction(func(tx *gorm.DB) error {
		return repo.upserter.saveMovieWithAssociations(tx, movie)
	})
	assert.Error(t, err)
}

func TestMiss5_EnsureActressesExistTx_JPGroupErr(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewMovieRepository(db)

	require.NoError(t, db.DB.Exec("DROP TABLE actresses").Error)

	actresses := []models.Actress{{JapaneseName: "JPErrActress"}}
	err := db.DB.Transaction(func(tx *gorm.DB) error {
		return repo.upserter.ensureActressesExistTx(tx, actresses)
	})
	assert.Error(t, err)
}

func TestMiss5_EnsureActressesExistTx_NameGroupErr(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewMovieRepository(db)

	require.NoError(t, db.DB.Exec("DROP TABLE actresses").Error)

	actresses := []models.Actress{{FirstName: "NameErrFirst", LastName: "NameErrLast"}}
	err := db.DB.Transaction(func(tx *gorm.DB) error {
		return repo.upserter.ensureActressesExistTx(tx, actresses)
	})
	assert.Error(t, err)
}

func TestMiss6_PreviewMerge_SourceNotFound(t *testing.T) {
	db := newDatabaseTestDB(t)
	actressRepo := NewActressRepository(db)

	target := &models.Actress{DMMID: 30002, JapaneseName: "PreviewTgtNF"}
	require.NoError(t, actressRepo.Create(context.TODO(), target))

	_, err := actressRepo.PreviewMerge(context.TODO(), target.ID, 99999)
	assert.Error(t, err)
}

func TestMiss6_PlanMerge_InvalidIDs(t *testing.T) {
	db := newDatabaseTestDB(t)
	actressRepo := NewActressRepository(db)

	_, err := actressRepo.Merge(context.TODO(), 0, 1, nil)
	assert.Error(t, err)
}

func TestMiss6_ExecuteMerge_UniqueConstraintViaCheck(t *testing.T) {
	db := newDatabaseTestDB(t)
	actressRepo := NewActressRepository(db)

	target := &models.Actress{DMMID: 30041, JapaneseName: "UniqueCheckTgt"}
	source := &models.Actress{DMMID: 30042, JapaneseName: "UniqueCheckSrc"}
	third := &models.Actress{DMMID: 30043, JapaneseName: "UniqueCheckThird"}
	require.NoError(t, actressRepo.Create(context.TODO(), target))
	require.NoError(t, actressRepo.Create(context.TODO(), source))
	require.NoError(t, actressRepo.Create(context.TODO(), third))

	// Trying to update source's DMMID to match third's DMMID should fail
	srcUpdated := &models.Actress{ID: source.ID, DMMID: 30043, JapaneseName: "UniqueCheckSrc"}
	err := actressRepo.Update(context.TODO(), srcUpdated)
	// The update itself fails because DMMID 30043 is already used by third
	assert.Error(t, err)
}

func TestMiss6_ExecuteMerge_UpdatesErrDuplicatedKey(t *testing.T) {
	db := newDatabaseTestDB(t)
	actressRepo := NewActressRepository(db)

	target := &models.Actress{DMMID: 30081, JapaneseName: "DupKeyTarget"}
	source := &models.Actress{DMMID: 30082, JapaneseName: "DupKeySource"}
	require.NoError(t, actressRepo.Create(context.TODO(), target))
	require.NoError(t, actressRepo.Create(context.TODO(), source))

	plan, err := actressRepo.merger.PlanMerge(context.TODO(), target.ID, source.ID, map[string]string{"dmm_id": "source"})
	require.NoError(t, err)

	// Inject ErrDuplicatedKey on the Updates call
	cbName := "test:inject_actress_update_dup"
	injectDuplicate := false
	require.NoError(t, db.DB.Callback().Update().Before("gorm:update").Register(cbName, func(tx *gorm.DB) {
		if injectDuplicate || tx.Statement == nil || tx.Statement.Schema == nil || tx.Statement.Schema.Table != "actresses" {
			return
		}
		// Only inject on the first update (the merge update)
		injectDuplicate = true
		_ = tx.AddError(gorm.ErrDuplicatedKey)
	}))
	defer func() { _ = db.DB.Callback().Update().Remove(cbName) }()

	_, err = actressRepo.merger.ExecuteMerge(context.TODO(), plan, db)
	assert.Error(t, err)
}

func TestMiss7_ActressFindByJapaneseNameAndDMMID_NotFound(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewActressRepository(db)

	_, err := repo.FindByJapaneseNameAndDMMID(context.TODO(), "NonExistent", 99999)
	assert.Error(t, err)
}

func TestMiss7_UpsertMovieCore_AssocReplaceActressErr(t *testing.T) {
	db := newDatabaseTestDB(t)

	require.NoError(t, db.DB.Create(&models.Movie{ContentID: "assoc-rep-actress-err", ID: "ASSOC-REP-ACTRESS-ERR-001", DisplayTitle: "Test"}).Error)
	require.NoError(t, db.DB.Exec("DROP TABLE movie_actresses").Error)

	movie := &models.Movie{ContentID: "assoc-rep-actress-err", ID: "ASSOC-REP-ACTRESS-ERR-001", DisplayTitle: "Updated", Actresses: []models.Actress{{DMMID: 40111, JapaneseName: "AssocRepErrActress"}}}
	err := upsertMovieCore(db.WithContext(context.TODO()), db, movie, nil, nil, nil)
	assert.Error(t, err)
}

func TestMovieTagRepository_Uncovered(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewMovieTagRepository(db)

	movieRepo := NewMovieRepository(db)
	movie := createTestMovie("TAG-UNC-001")
	require.NoError(t, movieRepo.Create(context.TODO(), movie))

	t.Run("AddTag and GetTagsForMovie", func(t *testing.T) {
		require.NoError(t, repo.AddTag(context.TODO(), "tag-unc-001", "watched"))
		require.NoError(t, repo.AddTag(context.TODO(), "tag-unc-001", "favorite"))

		tags, err := repo.GetTagsForMovie(context.TODO(), "tag-unc-001")
		require.NoError(t, err)
		assert.Contains(t, tags, "favorite")
		assert.Contains(t, tags, "watched")
	})

	t.Run("RemoveTag", func(t *testing.T) {
		require.NoError(t, repo.RemoveTag(context.TODO(), "tag-unc-001", "watched"))
		tags, err := repo.GetTagsForMovie(context.TODO(), "tag-unc-001")
		require.NoError(t, err)
		assert.NotContains(t, tags, "watched")
	})

	t.Run("GetMoviesWithTag", func(t *testing.T) {
		movieIDs, err := repo.GetMoviesWithTag(context.TODO(), "favorite")
		require.NoError(t, err)
		assert.Contains(t, movieIDs, "tag-unc-001")
	})

	t.Run("ListTagsPaginated", func(t *testing.T) {
		tags, err := repo.ListTagsPaginated(context.TODO(), 10, 0)
		require.NoError(t, err)
		assert.GreaterOrEqual(t, len(tags), 1)
	})

	t.Run("ListAll", func(t *testing.T) {
		tagMap, err := repo.ListAll(context.TODO())
		require.NoError(t, err)
		assert.NotEmpty(t, tagMap)
	})

	t.Run("ListAllChunked", func(t *testing.T) {
		tagMap, err := repo.ListAllChunked(context.TODO(), 100)
		require.NoError(t, err)
		assert.NotEmpty(t, tagMap)

		// Zero/negative chunkSize defaults to 1000
		tagMap2, err := repo.ListAllChunked(context.TODO(), 0)
		require.NoError(t, err)
		assert.NotEmpty(t, tagMap2)
	})

	t.Run("GetUniqueTagsList", func(t *testing.T) {
		tags, err := repo.GetUniqueTagsList(context.TODO())
		require.NoError(t, err)
		assert.Contains(t, tags, "favorite")
	})

	t.Run("RemoveAllTags", func(t *testing.T) {
		require.NoError(t, repo.RemoveAllTags(context.TODO(), "tag-unc-001"))
		tags, err := repo.GetTagsForMovie(context.TODO(), "tag-unc-001")
		require.NoError(t, err)
		assert.Empty(t, tags)
	})
}

func TestMiss6_MovieDelete_TagDeleteErr(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewMovieRepository(db)

	movie := &models.Movie{ContentID: "tag-del-err", ID: "TAG-DEL-ERR-001", DisplayTitle: "Tag Delete Err"}
	require.NoError(t, repo.Create(context.TODO(), movie))

	tagRepo := NewMovieTagRepository(db)
	require.NoError(t, tagRepo.AddTag(context.TODO(), "tag-del-err", "test-tag"))

	// Break the tag table
	require.NoError(t, db.DB.Exec("DROP TABLE movie_tags").Error)

	err := repo.Delete(context.TODO(), "TAG-DEL-ERR-001")
	assert.Error(t, err)
}
