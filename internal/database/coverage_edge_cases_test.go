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

func TestMovieAndActressCreditCleanupErrors(t *testing.T) {
	t.Run("find_by_id_loads_credits_and_errors", func(t *testing.T) {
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
	})
	t.Run("movie_delete_cleanup_rollback", func(t *testing.T) {
		db, _, credit, _ := collisionFixture(t)
		injectDatabaseCallbackError(t, db, "delete", "credit_collisions", 1)
		require.Error(t, NewMovieRepository(db).Delete(t.Context(), credit.MovieContentID))
		var movie models.Movie
		require.NoError(t, db.First(&movie, "content_id = ?", credit.MovieContentID).Error)
	})
	t.Run("actress_delete_cleanup_rollback", func(t *testing.T) {
		db, _, credit, _ := collisionFixture(t)
		injectDatabaseCallbackError(t, db, "delete", "movie_credits", 1)
		require.Error(t, NewActressRepository(db).Delete(t.Context(), credit.ActressID))
		var actress models.Actress
		require.NoError(t, db.First(&actress, credit.ActressID).Error)
	})
}

func TestActressMergeAndMoveCreditsErrorBranches(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name    string
		run     func(t *testing.T, db *DB) error
		wantErr error
	}{
		{
			name: "collision_reconciliation_drop",
			run: func(t *testing.T, db *DB) error {
				repo := NewActressRepository(db)
				target, source := models.Actress{FirstName: "Target", Verified: true, Origin: ActressOriginUser}, models.Actress{FirstName: "Source", Verified: true, Origin: ActressOriginUser}
				mustCreate(t, db, &target, &source)
				plan, err := repo.merger.PlanMerge(ctx, target.ID, source.ID, nil)
				require.NoError(t, err)
				dropTable(t, db, "credit_collisions")
				_, err = repo.merger.ExecuteMerge(ctx, plan, db)
				return err
			},
		},
		{
			name: "alias_retarget_drop",
			run: func(t *testing.T, db *DB) error {
				repo := NewActressRepository(db)
				target, source := models.Actress{FirstName: "Old", JapaneseName: "旧名", Verified: true, Origin: ActressOriginUser}, models.Actress{FirstName: "New", JapaneseName: "新名", Verified: true, Origin: ActressOriginUser}
				mustCreate(t, db, &target, &source, &models.ActressAlias{AliasName: "Legacy Alias", CanonicalName: "旧名"})
				plan, err := repo.merger.PlanMerge(ctx, target.ID, source.ID, map[string]string{"japanese_name": "source"})
				require.NoError(t, err)
				dropTable(t, db, "actress_aliases")
				_, err = repo.merger.ExecuteMerge(ctx, plan, db)
				return err
			},
		},
		{
			name: "source_lookup_drop",
			run: func(t *testing.T, db *DB) error {
				repo := NewActressRepository(db)
				target, source := models.Actress{FirstName: "Target", Verified: true, Origin: ActressOriginUser}, models.Actress{FirstName: "Source", Verified: true, Origin: ActressOriginUser}
				mustCreate(t, db, &target, &source)
				plan, err := repo.merger.PlanMerge(ctx, target.ID, source.ID, nil)
				require.NoError(t, err)
				dropTable(t, db, "actresses")
				_, err = repo.merger.ExecuteMerge(ctx, plan, db)
				return err
			},
		},
		{
			name: "target_lookup_missing",
			run: func(t *testing.T, db *DB) error {
				repo := NewActressRepository(db)
				target, source := models.Actress{DMMID: 11001, FirstName: "Target", Verified: true, Origin: ActressOriginUser}, models.Actress{DMMID: 11002, FirstName: "Source", Verified: true, Origin: ActressOriginUser}
				mustCreate(t, db, &target, &source)
				plan, err := repo.merger.PlanMerge(ctx, target.ID, source.ID, map[string]string{"dmm_id": "source"})
				require.NoError(t, err)
				plan.TargetID = 999999
				_, err = repo.merger.ExecuteMerge(ctx, plan, db)
				return err
			},
		},
		{
			name:    "duplicate_key_update",
			wantErr: ErrActressMergeUniqueConstraint,
			run: func(t *testing.T, db *DB) error {
				repo := NewActressRepository(db)
				target, source := models.Actress{FirstName: "Target", Verified: true, Origin: ActressOriginUser}, models.Actress{FirstName: "Source", Verified: true, Origin: ActressOriginUser}
				mustCreate(t, db, &target, &source)
				plan, err := repo.merger.PlanMerge(ctx, target.ID, source.ID, nil)
				require.NoError(t, err)
				injectTableError(t, db, "update", "actresses", gorm.ErrDuplicatedKey)
				_, err = repo.merger.ExecuteMerge(ctx, plan, db)
				return err
			},
		},
		{
			name: "generic_target_update_error",
			run: func(t *testing.T, db *DB) error {
				repo := NewActressRepository(db)
				target, source := models.Actress{FirstName: "Target", Verified: true, Origin: ActressOriginUser}, models.Actress{FirstName: "Source", Verified: true, Origin: ActressOriginUser}
				mustCreate(t, db, &target, &source)
				plan, err := repo.merger.PlanMerge(ctx, target.ID, source.ID, nil)
				require.NoError(t, err)
				injectDatabaseCallbackError(t, db, "update", "actresses", 1)
				_, err = repo.merger.ExecuteMerge(ctx, plan, db)
				return err
			},
		},
		{
			name: "updates_dup_key_with_dmm_swap",
			run: func(t *testing.T, db *DB) error {
				repo := NewActressRepository(db)
				target, source := models.Actress{DMMID: 30081, JapaneseName: "DupKeyTarget"}, models.Actress{DMMID: 30082, JapaneseName: "DupKeySource"}
				mustCreate(t, db, &target, &source)
				plan, err := repo.merger.PlanMerge(ctx, target.ID, source.ID, map[string]string{"dmm_id": "source"})
				require.NoError(t, err)
				injectTableErrorOnce(t, db, "update", "actresses", gorm.ErrDuplicatedKey)
				_, err = repo.merger.ExecuteMerge(ctx, plan, db)
				return err
			},
		},
		{
			name: "move_assoc_drop",
			run: func(t *testing.T, db *DB) error {
				repo := NewActressRepository(db)
				target, source := models.Actress{DMMID: 10101, JapaneseName: "MoveErrTarget"}, models.Actress{DMMID: 10102, JapaneseName: "MoveErrSource"}
				mustCreate(t, db, &target, &source)
				_, err := NewMovieRepository(db).Upsert(ctx, &models.Movie{ContentID: "move-err-test", ID: "MOVE-ERR-001", DisplayTitle: "Move Error Test", Actresses: []models.Actress{{DMMID: 10102}}})
				require.NoError(t, err)
				plan, err := repo.merger.PlanMerge(ctx, target.ID, source.ID, nil)
				require.NoError(t, err)
				dropTable(t, db, "movie_actresses")
				_, err = repo.merger.ExecuteMerge(ctx, plan, db)
				return err
			},
		},
		{
			name: "move_credits_suppressed_with_dup",
			run: func(t *testing.T, db *DB) error {
				target, source := models.Actress{FirstName: "Target", Verified: true, Origin: ActressOriginUser}, models.Actress{FirstName: "Source", Verified: true, Origin: ActressOriginUser}
				mustCreate(t, db, &target, &source)
				mustCreate(t, db,
					&models.MovieCredit{MovieContentID: "suppressed-delete-error", ActressID: target.ID, CreditedName: "Target", Origin: string(models.CreditOriginScrape)},
					&models.MovieCredit{MovieContentID: "suppressed-delete-error", ActressID: source.ID, CreditedName: "Source", Origin: string(models.CreditOriginScrape), Suppressed: true},
				)
				dropTable(t, db, "movie_actresses")
				return moveCredits(db.DB, source.ID, target.ID, "", "", "")
			},
		},
		{
			name: "move_credits_suppressed_only",
			run: func(t *testing.T, db *DB) error {
				target, source := models.Actress{FirstName: "Target", Verified: true, Origin: ActressOriginUser}, models.Actress{FirstName: "Source", Verified: true, Origin: ActressOriginUser}
				mustCreate(t, db, &target, &source)
				mustCreate(t, db, &models.MovieCredit{MovieContentID: "suppressed-delete-error-only", ActressID: source.ID, CreditedName: "Source", Origin: string(models.CreditOriginScrape), Suppressed: true})
				dropTable(t, db, "movie_actresses")
				return moveCredits(db.DB, source.ID, target.ID, "", "", "")
			},
		},
		{
			name: "move_movie_associations_pluck_drop",
			run: func(t *testing.T, db *DB) error {
				source, target := models.Actress{DMMID: 10001, JapaneseName: "PluckErrSource"}, models.Actress{DMMID: 10002, JapaneseName: "PluckErrTarget"}
				mustCreate(t, db, &source, &target)
				dropTable(t, db, "movie_actresses")
				var count int
				err := db.DB.Transaction(func(tx *gorm.DB) error {
					var moveErr error
					count, moveErr = moveMovieAssociations(tx, source.ID, target.ID)
					return moveErr
				})
				assert.Equal(t, 0, count)
				return err
			},
		},
		{
			name:    "load_pair_same_id",
			wantErr: ErrActressMergeSameID,
			run: func(t *testing.T, db *DB) error {
				_, _, err := NewActressRepository(db).merger.loadPair(ctx, 5, 5)
				return err
			},
		},
		{
			name: "plan_merge_invalid_resolution",
			run: func(t *testing.T, db *DB) error {
				repo := NewActressRepository(db)
				target, source := models.Actress{DMMID: 10061, JapaneseName: "PlanTarget", FirstName: "TgtFirst"}, models.Actress{DMMID: 10062, JapaneseName: "PlanSource", FirstName: "SrcFirst"}
				mustCreate(t, db, &target, &source)
				_, err := repo.Merge(ctx, target.ID, source.ID, map[string]string{"first_name": "invalid_value"})
				return err
			},
		},
		{
			name: "preview_merge_source_not_found",
			run: func(t *testing.T, db *DB) error {
				repo := NewActressRepository(db)
				target := models.Actress{DMMID: 30002, JapaneseName: "PreviewTgtNF"}
				mustCreate(t, db, &target)
				_, err := repo.PreviewMerge(ctx, target.ID, 99999)
				return err
			},
		},
		{
			name: "plan_merge_zero_id",
			run: func(t *testing.T, db *DB) error {
				_, err := NewActressRepository(db).Merge(ctx, 0, 1, nil)
				return err
			},
		},
		{
			name: "update_unique_dmm_conflict",
			run: func(t *testing.T, db *DB) error {
				repo := NewActressRepository(db)
				target, source, third := models.Actress{DMMID: 30041, JapaneseName: "UniqueCheckTgt"}, models.Actress{DMMID: 30042, JapaneseName: "UniqueCheckSrc"}, models.Actress{DMMID: 30043, JapaneseName: "UniqueCheckThird"}
				mustCreate(t, db, &target, &source, &third)
				return repo.Update(ctx, &models.Actress{ID: source.ID, DMMID: 30043, JapaneseName: "UniqueCheckSrc"})
			},
		},
		{
			name: "find_by_jp_and_dmm_not_found",
			run: func(t *testing.T, db *DB) error {
				_, err := NewActressRepository(db).FindByJapaneseNameAndDMMID(ctx, "NonExistent", 99999)
				return err
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.run(t, openTestDB(t))
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestRepositoryDroppedTableErrorBranches(t *testing.T) {
	now, ctx := time.Now().UTC(), context.TODO()
	type dropCase struct {
		name string
		run  func(db *DB) error
	}
	groups := []struct {
		table string
		cases []dropCase
	}{
		{"actresses", []dropCase{
			{"actress_update", func(db *DB) error {
				return NewActressRepository(db).Update(ctx, &models.Actress{ID: 1, DMMID: 99999, JapaneseName: "ErrBranch"})
			}},
			{"actress_search", func(db *DB) error { _, err := NewActressRepository(db).Search(ctx, "test"); return err }},
			{"actress_search_empty", func(db *DB) error { _, err := NewActressRepository(db).Search(ctx, ""); return err }},
			{"actress_load_pair", func(db *DB) error { _, _, err := NewActressRepository(db).merger.loadPair(ctx, 1, 2); return err }},
			{"ensure_actresses_jp", func(db *DB) error {
				return db.DB.Transaction(func(tx *gorm.DB) error {
					return NewMovieRepository(db).upserter.ensureActressesExistTx(tx, []models.Actress{{JapaneseName: "JPErrActress"}})
				})
			}},
			{"ensure_actresses_name", func(db *DB) error {
				return db.DB.Transaction(func(tx *gorm.DB) error {
					return NewMovieRepository(db).upserter.ensureActressesExistTx(tx, []models.Actress{{FirstName: "NameErrFirst", LastName: "NameErrLast"}})
				})
			}},
		}},
		{"jobs", []dropCase{
			{"job_update", func(db *DB) error {
				return NewJobRepository(db).Update(ctx, &models.Job{ID: "err-job-upd", Status: models.JobStatusPending})
			}},
			{"job_delete_organized_older_than", func(db *DB) error { return NewJobRepository(db).DeleteOrganizedOlderThan(ctx, now) }},
		}},
		{"actress_translations", []dropCase{
			{"actress_translation_delete", func(db *DB) error { return newActressTranslationRepository(db).Delete(ctx, 1, "en") }},
			{"movie_upsert_actress_trans_err", func(db *DB) error {
				_, err := NewMovieRepository(db).UpsertWithTranslations(ctx, &models.Movie{ContentID: "atrans-err-001", ID: "ATRANS-ERR-001", DisplayTitle: "Err", Actresses: []models.Actress{{DMMID: 99850, JapaneseName: "TransErrActress"}}}, nil, []models.ActressTranslationData{{ActressIndex: 0, Language: "en", DisplayName: "TransErr_EN", SourceName: "test"}})
				return err
			}},
		}},
		{"genre_replacements", []dropCase{
			{"genre_replacement_delete", func(db *DB) error { return NewGenreReplacementRepository(db).Delete(ctx, "SomeGenre") }},
		}},
		{"history", []dropCase{
			{"history_delete_by_movie_id", func(db *DB) error { return NewHistoryRepository(db).DeleteByMovieID(ctx, "MOV-001") }},
			{"history_delete_older_than", func(db *DB) error { return NewHistoryRepository(db).DeleteOlderThan(ctx, now) }},
			{"history_find_by_batch_job_id", func(db *DB) error { _, err := NewHistoryRepository(db).FindByBatchJobID(ctx, "batch-1"); return err }},
		}},
		{"movie_tags", []dropCase{
			{"movie_tag_remove", func(db *DB) error { return NewMovieTagRepository(db).RemoveTag(ctx, "mov-1", "tag1") }},
			{"movie_tag_remove_all", func(db *DB) error { return NewMovieTagRepository(db).RemoveAllTags(ctx, "mov-1") }},
			{"movie_tag_get_for_movie", func(db *DB) error { _, err := NewMovieTagRepository(db).GetTagsForMovie(ctx, "mov-1"); return err }},
			{"movie_tag_get_movies_with_tag", func(db *DB) error { _, err := NewMovieTagRepository(db).GetMoviesWithTag(ctx, "tag1"); return err }},
			{"movie_tag_list_all", func(db *DB) error { _, err := NewMovieTagRepository(db).ListAll(ctx); return err }},
			{"movie_tag_list_all_chunked", func(db *DB) error { _, err := NewMovieTagRepository(db).ListAllChunked(ctx, 100); return err }},
			{"movie_tag_get_unique_list", func(db *DB) error { _, err := NewMovieTagRepository(db).GetUniqueTagsList(ctx); return err }},
		}},
		{"content_id_mappings", []dropCase{
			{"cid_mapping_create", func(db *DB) error {
				return NewContentIDMappingRepository(db).Create(ctx, &models.ContentIDMapping{SearchID: "ERR-CID-001", ContentID: "err_content", Source: "test"})
			}},
			{"cid_mapping_delete", func(db *DB) error { return NewContentIDMappingRepository(db).Delete(ctx, "ERR-CID-001") }},
			{"cid_mapping_get_all", func(db *DB) error { _, err := NewContentIDMappingRepository(db).GetAll(ctx); return err }},
		}},
		{"events", []dropCase{
			{"event_delete_older_than", func(db *DB) error { _, err := NewEventRepository(db).DeleteOlderThan(ctx, now); return err }},
			{"event_count_group_by_source", func(db *DB) error { _, err := NewEventRepository(db).CountGroupBySource(ctx); return err }},
		}},
		{"api_tokens", []dropCase{
			{"api_token_list_active", func(db *DB) error { _, err := NewApiTokenRepository(db).ListActive(ctx); return err }},
			{"api_token_revoke", func(db *DB) error { return NewApiTokenRepository(db).Revoke(ctx, "some-id") }},
			{"api_token_update_last_used", func(db *DB) error { return NewApiTokenRepository(db).UpdateLastUsed(ctx, "some-id") }},
		}},
		{"genres", []dropCase{
			{"base_repo_list", func(db *DB) error {
				repo := NewBaseRepository[models.Genre, uint](db, "genre", func(g models.Genre) string { return g.Name }, WithNewEntity[models.Genre, uint](func() models.Genre { return models.Genre{} }))
				_, err := repo.List(ctx, 10, 0)
				return err
			}},
			{"genre_find_or_create", func(db *DB) error { _, err := newGenreRepository(db).FindOrCreate(ctx, "ErrGenre"); return err }},
		}},
		{"movies", []dropCase{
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
		}},
		{"batch_file_operations", []dropCase{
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
		}},
		{"word_replacements", []dropCase{
			{"word_replacement_get_map", func(db *DB) error { _, err := NewWordReplacementRepository(db).GetReplacementMap(ctx); return err }},
		}},
		{"actress_aliases", []dropCase{
			{"actress_alias_get_map", func(db *DB) error { _, err := NewActressAliasRepository(db).GetAliasMap(ctx); return err }},
		}},
		{"movie_translations", []dropCase{
			{"movie_translation_find_all", func(db *DB) error {
				_, err := newMovieTranslationRepository(db).base.findAllByOwner(ctx, "mov-1")
				return err
			}},
		}},
		{"genre_translations", []dropCase{
			{"genre_translation_find_all", func(db *DB) error { _, err := newGenreTranslationRepository(db).FindAllByGenre(ctx, 1); return err }},
			{"genre_translation_find_by_ids_lang", func(db *DB) error {
				_, err := newGenreTranslationRepository(db).FindByGenreIDsAndLanguage(ctx, []uint{1, 2}, "en")
				return err
			}},
			{"movie_upsert_genre_trans_err", func(db *DB) error {
				_, err := NewMovieRepository(db).UpsertWithTranslations(ctx, &models.Movie{ContentID: "trans-err-001", ID: "TRANS-ERR-001", DisplayTitle: "Err", Genres: []models.Genre{{Name: "TransErrGenre"}}}, []models.GenreTranslationData{{GenreIndex: 0, Language: "en", Name: "TransErrGenre_EN", SourceName: "test"}}, nil)
				return err
			}},
		}},
	}
	for _, g := range groups {
		db := openTestDB(t)
		dropTable(t, db, g.table)
		for _, tc := range g.cases {
			t.Run(tc.name, func(t *testing.T) { assert.Error(t, tc.run(db)) })
		}
	}
}

func TestMovieUpsertAndMiscCoverageBranches(t *testing.T) {
	ctx := context.TODO()
	t.Run("nil_context_migrations_and_unsupported_db_type", func(t *testing.T) {
		db, err := New(&Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"})
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		require.NoError(t, db.RunMigrationsOnStartup(nil))
		_, err = New(&Config{Type: "mysql", DSN: "host=localhost", LogLevel: "error"})
		assert.Error(t, err)
		for _, dsn := range []string{"", "file:?cache=shared"} {
			_, ok := sqliteFilePathFromDSN(dsn)
			assert.False(t, ok)
		}
	})
	t.Run("actress_trans_batch_bfo_count_and_misc_noops", func(t *testing.T) {
		db := openTestDB(t)
		repo := newActressTranslationRepository(db)
		a1, a2 := &models.Actress{DMMID: 50201, JapaneseName: "BatchActress1"}, &models.Actress{DMMID: 50202, JapaneseName: "BatchActress2"}
		mustCreate(t, db, a1, a2)
		require.NoError(t, repo.Upsert(ctx, &models.ActressTranslation{ActressID: a1.ID, Language: "en", DisplayName: "Actress One", SourceName: "test"}))
		require.NoError(t, repo.Upsert(ctx, &models.ActressTranslation{ActressID: a2.ID, Language: "en", DisplayName: "Actress Two", SourceName: "test"}))
		res, err := repo.FindByActressIDsAndLanguage(ctx, []uint{a1.ID, a2.ID}, "en")
		require.NoError(t, err)
		assert.Len(t, res[a1.ID], 1)
		assert.Len(t, res[a2.ID], 1)
		empty, err := repo.FindByActressIDsAndLanguage(ctx, []uint{}, "en")
		require.NoError(t, err)
		assert.Empty(t, empty)
		assert.NoError(t, upsertActressAliases(db.WithContext(ctx), []string{"SomeAlias"}, ""))
		assert.NoError(t, upsertActressAliases(db.WithContext(ctx), []string{"CanonicalName"}, "CanonicalName"))
		bfo := NewBatchFileOperationRepository(db)
		require.NoError(t, bfo.Create(ctx, &models.BatchFileOperation{BatchJobID: "bj-rev-1", MovieID: "MOV-001", OriginalPath: "/a", NewPath: "/b", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusReverted}))
		require.NoError(t, bfo.Create(ctx, &models.BatchFileOperation{BatchJobID: "bj-rev-1", MovieID: "MOV-002", OriginalPath: "/c", NewPath: "/d", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied}))
		counts, err := bfo.CountRevertedByBatchJobIDs(ctx, []string{"bj-rev-1"})
		require.NoError(t, err)
		assert.Equal(t, int64(1), counts["bj-rev-1"])
		emptyCounts, err := bfo.CountRevertedByBatchJobIDs(ctx, []string{})
		require.NoError(t, err)
		assert.Empty(t, emptyCounts)
		baseRepo := NewBaseRepository[models.Genre, uint](db, "genre", func(g models.Genre) string { return g.Name }, WithNewEntity[models.Genre, uint](func() models.Genre { return models.Genre{} }))
		err = baseRepo.Create(ctx, nil)
		assert.ErrorContains(t, err, "must not be nil")
		aLast := &models.Actress{LastName: "LastNameOnlyLookup"}
		aJP := &models.Actress{JapaneseName: "JPNamePriorityLookup", FirstName: "OtherFirst"}
		mustCreate(t, db, aLast, aJP)
		found, ok, err := lookupActressByName(db.WithContext(ctx), &models.Actress{LastName: "LastNameOnlyLookup"})
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, aLast.ID, found.ID)
		found, ok, err = lookupActressByName(db.WithContext(ctx), &models.Actress{JapaneseName: "JPNamePriorityLookup", FirstName: "DifferentFirst"})
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, "JPNamePriorityLookup", found.JapaneseName)
		dropTable(t, db, "word_replacements")
		SeedDefaultWordReplacements(ctx, NewWordReplacementRepository(db))
	})
	t.Run("movie_assoc_and_dup_errors", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			run  func(t *testing.T, db *DB) error
		}{
			{"movie_trans_dup_find_fails", func(t *testing.T, db *DB) error {
				mustCreate(t, db, &models.Movie{ContentID: "mtrans-dup-findfail", ID: "MTRANS-DUP-FF", DisplayTitle: "Test"})
				injectTableErrorOnce(t, db, "create", "movie_translations", gorm.ErrDuplicatedKey)
				return newMovieTranslationRepository(db).UpsertTx(db.WithContext(ctx), &models.MovieTranslation{MovieID: "mtrans-dup-findfail", Language: "en", Title: "FindFails Title"})
			}},
			{"movie_dup_save_assoc_err", func(t *testing.T, db *DB) error {
				mustCreate(t, db, &models.Movie{ContentID: "save-assoc-err", ID: "SAVE-ASSOC-ERR-001", DisplayTitle: "Test"})
				injectTableErrorOnce(t, db, "create", "movies", gorm.ErrDuplicatedKey)
				dropTable(t, db, "movie_genres")
				_, err := NewMovieRepository(db).Upsert(ctx, &models.Movie{ContentID: "save-assoc-err-2", ID: "SAVE-ASSOC-ERR-002", DisplayTitle: "Err", Genres: []models.Genre{{Name: "ErrGenre"}}})
				return err
			}},
			{"save_movie_with_assoc_genre_err", func(t *testing.T, db *DB) error {
				mustCreate(t, db, &models.Movie{ContentID: "smw-genre-err", ID: "SMW-GENRE-ERR-001", DisplayTitle: "Test"})
				dropTable(t, db, "genres")
				return db.DB.Transaction(func(tx *gorm.DB) error {
					return NewMovieRepository(db).upserter.saveMovieWithAssociations(tx, &models.Movie{ContentID: "smw-genre-err", ID: "SMW-GENRE-ERR-001", DisplayTitle: "Err", Genres: []models.Genre{{Name: "ErrGenre"}}})
				})
			}},
			{"save_movie_with_assoc_actress_err", func(t *testing.T, db *DB) error {
				mustCreate(t, db, &models.Movie{ContentID: "smw-actress-err", ID: "SMW-ACTRESS-ERR-001", DisplayTitle: "Test"})
				dropTable(t, db, "actresses")
				return db.DB.Transaction(func(tx *gorm.DB) error {
					return NewMovieRepository(db).upserter.saveMovieWithAssociations(tx, &models.Movie{ContentID: "smw-actress-err", ID: "SMW-ACTRESS-ERR-001", DisplayTitle: "Err", Actresses: []models.Actress{{DMMID: 20002, JapaneseName: "ErrActress"}}})
				})
			}},
			{"upsert_movie_core_assoc_replace_actress_err", func(t *testing.T, db *DB) error {
				mustCreate(t, db, &models.Movie{ContentID: "assoc-rep-actress-err", ID: "ASSOC-REP-ACTRESS-ERR-001", DisplayTitle: "Test"})
				dropTable(t, db, "movie_actresses")
				return upsertMovieCore(db.WithContext(ctx), db, &models.Movie{ContentID: "assoc-rep-actress-err", ID: "ASSOC-REP-ACTRESS-ERR-001", DisplayTitle: "Updated", Actresses: []models.Actress{{DMMID: 40111, JapaneseName: "AssocRepErrActress"}}}, nil, nil, nil)
			}},
		} {
			t.Run(tc.name, func(t *testing.T) { assert.Error(t, tc.run(t, openTestDB(t))) })
		}
	})
	t.Run("movie_tag_repository_lifecycle", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewMovieTagRepository(db)
		require.NoError(t, NewMovieRepository(db).Create(ctx, createTestMovie("TAG-UNC-001")))
		require.NoError(t, repo.AddTag(ctx, "tag-unc-001", "watched"))
		require.NoError(t, repo.AddTag(ctx, "tag-unc-001", "favorite"))
		tags, err := repo.GetTagsForMovie(ctx, "tag-unc-001")
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"favorite", "watched"}, tags)
		require.NoError(t, repo.RemoveTag(ctx, "tag-unc-001", "watched"))
		movieIDs, err := repo.GetMoviesWithTag(ctx, "favorite")
		require.NoError(t, err)
		assert.Contains(t, movieIDs, "tag-unc-001")
		paginated, err := repo.ListTagsPaginated(ctx, 10, 0)
		require.NoError(t, err)
		assert.NotEmpty(t, paginated)
		allTags, err := repo.ListAll(ctx)
		require.NoError(t, err)
		assert.NotEmpty(t, allTags)
		chunked1, err := repo.ListAllChunked(ctx, 100)
		require.NoError(t, err)
		assert.NotEmpty(t, chunked1)
		chunked2, err := repo.ListAllChunked(ctx, 0)
		require.NoError(t, err)
		assert.NotEmpty(t, chunked2)
		uniq, err := repo.GetUniqueTagsList(ctx)
		require.NoError(t, err)
		assert.Contains(t, uniq, "favorite")
		require.NoError(t, repo.RemoveAllTags(ctx, "tag-unc-001"))
		tags, err = repo.GetTagsForMovie(ctx, "tag-unc-001")
		require.NoError(t, err)
		assert.Empty(t, tags)
	})
}
