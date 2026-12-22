package worker

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func newActressEditTestDB(t *testing.T) *database.DB {
	t.Helper()
	cfg := &database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"}
	db, err := database.New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	// A canceled transaction may discard its connection. Keep the shared-memory
	// database alive even when all connections used by the tests are replaced.
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	keepAlive, err := sqlDB.Conn(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = keepAlive.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return db
}

func seedCuratedActress(t *testing.T, repo database.ActressRepositoryInterface) models.Actress {
	t.Helper()
	a := &models.Actress{
		DMMID:        12345,
		FirstName:    "Yui",
		LastName:     "Hatano",
		JapaneseName: "波多野結衣",
	}
	require.NoError(t, repo.Create(context.Background(), a))
	require.NotZero(t, a.ID)
	return *a
}

func TestUpdateMovie_ActressRenamesByID(t *testing.T) {
	t.Run("edited existing actress name persists to DB and in-memory (NFO path)", func(t *testing.T) {
		db := newActressEditTestDB(t)
		repos := db.Repositories()
		curated := seedCuratedActress(t, repos.ActressRepo)

		jq := NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(repos.ActressRepo))
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "ABC-001"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "ABC-001", Actresses: []models.Actress{curated}},
		})

		ej, ok := jq.GetBatchJob(job.ID.String())
		require.True(t, ok)

		edited := curated
		edited.FirstName = "Yui-Edited"
		require.NoError(t, ej.UpdateMovie(context.Background(), "file1.mp4",
			&models.Movie{ID: "ABC-001", Actresses: []models.Actress{edited}}))

		got, err := repos.ActressRepo.FindByID(context.Background(), curated.ID)
		require.NoError(t, err)
		assert.Equal(t, "Yui-Edited", got.FirstName, "actresses table (Actresses page) must reflect the rename")

		result, _ := job.results.GetMovieResult("file1.mp4")
		require.NotEmpty(t, result.Movie.Actresses)
		assert.Equal(t, "Yui-Edited", result.Movie.Actresses[0].FirstName,
			"in-memory movie (NFO generation) must carry the edited name")
	})

	t.Run("scrape path is untouched: without actressRepo the curated name is preserved", func(t *testing.T) {
		db := newActressEditTestDB(t)
		repos := db.Repositories()
		curated := seedCuratedActress(t, repos.ActressRepo)

		jq := NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "ABC-001"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "ABC-001", Actresses: []models.Actress{curated}},
		})

		ej, ok := jq.GetBatchJob(job.ID.String())
		require.True(t, ok)

		edited := curated
		edited.FirstName = "Yui-Edited"
		require.NoError(t, ej.UpdateMovie(context.Background(), "file1.mp4",
			&models.Movie{ID: "ABC-001", Actresses: []models.Actress{edited}}))

		got, err := repos.ActressRepo.FindByID(context.Background(), curated.ID)
		require.NoError(t, err)
		assert.Equal(t, "Yui", got.FirstName, "curated actress name must not be clobbered on the scrape/shared path")
	})

	t.Run("in-memory-only path (movieRepo nil) does not mutate the DB", func(t *testing.T) {
		db := newActressEditTestDB(t)
		repos := db.Repositories()
		curated := seedCuratedActress(t, repos.ActressRepo)

		// actressRepo is wired but movieRepo is nil: the in-memory-only edit path
		// must not rename (no DB persistence).
		jq := NewJobStore(nil, nil, nil, "", nil, nil, WithActressRepo(repos.ActressRepo))
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "ABC-001"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "ABC-001", Actresses: []models.Actress{curated}},
		})

		ej, ok := jq.GetBatchJob(job.ID.String())
		require.True(t, ok)

		edited := curated
		edited.FirstName = "Yui-Edited"
		require.NoError(t, ej.UpdateMovie(context.Background(), "file1.mp4",
			&models.Movie{ID: "ABC-001", Actresses: []models.Actress{edited}}))

		got, err := repos.ActressRepo.FindByID(context.Background(), curated.ID)
		require.NoError(t, err)
		assert.Equal(t, "Yui", got.FirstName, "in-memory-only path must not mutate the actresses table")
	})

	t.Run("new actress (ID==0) is left to the upserter, not force-renamed", func(t *testing.T) {
		db := newActressEditTestDB(t)
		repos := db.Repositories()

		jq := NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(repos.ActressRepo))
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "ABC-001"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "ABC-001"},
		})

		ej, ok := jq.GetBatchJob(job.ID.String())
		require.True(t, ok)

		newActress := models.Actress{FirstName: "Rookie", LastName: "Star", JapaneseName: "新人"}
		require.NoError(t, ej.UpdateMovie(context.Background(), "file1.mp4",
			&models.Movie{ID: "ABC-001", Actresses: []models.Actress{newActress}}))

		found, err := repos.ActressRepo.FindByFirstNameLastName(context.Background(), "Rookie", "Star")
		require.NoError(t, err)
		assert.Equal(t, "Rookie", found.FirstName, "new actress must be created by the upserter, not skipped")
	})
}

func TestUpdateMovie_ActressRenameError(t *testing.T) {
	db := newActressEditTestDB(t)
	repos := db.Repositories()

	// Mock actress repo: FindByID returns the existing (old-name) record so the
	// rename is attempted, then RenameNameFields fails. A real (open) movieRepo
	// satisfies the gate; Upsert never runs because the rename aborts first.
	badRepo := mocks.NewMockActressRepositoryInterface(t)
	badRepo.EXPECT().FindByID(mock.Anything, uint(1)).Return(
		&models.Actress{ID: 1, FirstName: "Yui", LastName: "", JapaneseName: "波多野結衣"}, nil)
	badRepo.EXPECT().RenameNameFields(mock.Anything, uint(1), "Yui-Edited", "", "波多野結衣").Return(errors.New("boom"))

	jq := NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(badRepo))
	job := jq.CreateJobBatch([]string{"file1.mp4"})
	job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "ABC-001"},
		Status:        models.JobStatusCompleted,
		Movie: &models.Movie{ID: "ABC-001", Actresses: []models.Actress{
			{ID: 1, FirstName: "Yui", JapaneseName: "波多野結衣"},
		}},
	})

	ej, ok := jq.GetBatchJob(job.ID.String())
	require.True(t, ok)

	err := ej.UpdateMovie(context.Background(), "file1.mp4",
		&models.Movie{ID: "ABC-001", Actresses: []models.Actress{
			{ID: 1, FirstName: "Yui-Edited", JapaneseName: "波多野結衣"},
		}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "persist actress name edit",
		"a failing actress rename must abort UpdateMovie with a wrapped error")
}

func TestReconstructBatchJob_ActressRepo(t *testing.T) {
	db := newActressEditTestDB(t)
	repos := db.Repositories()

	jq := &JobStore{jobs: make(map[models.JobID]*BatchJob), actressRepo: repos.ActressRepo}
	dbJob := &models.Job{ID: "recon-actress-1", Status: models.JobStatusCompleted, TotalFiles: 1}
	reconstructed := jq.reconstructBatchJob(dbJob)

	assert.Same(t, repos.ActressRepo, reconstructed.deps.ActressRepo,
		"reconstructed jobs must inherit JobStore.actressRepo via wireJobDeps")
}

// A non-NotFound FindByID error in the rename loop must abort UpdateMovie with
// a wrapped "load actress for rename" error (covers that error branch).
func TestUpdateMovie_ActressRename_LoadError(t *testing.T) {
	db := newActressEditTestDB(t)
	repos := db.Repositories()

	badRepo := mocks.NewMockActressRepositoryInterface(t)
	badRepo.EXPECT().FindByID(mock.Anything, uint(1)).Return(nil, errors.New("db unavailable"))

	jq := NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(badRepo))
	job := jq.CreateJobBatch([]string{"file1.mp4"})
	job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "ABC-001"},
		Status:        models.JobStatusCompleted,
		Movie: &models.Movie{ID: "ABC-001", Actresses: []models.Actress{
			{ID: 1, FirstName: "Yui", JapaneseName: "波多野結衣"},
		}},
	})

	ej, ok := jq.GetBatchJob(job.ID.String())
	require.True(t, ok)
	err := ej.UpdateMovie(context.Background(), "file1.mp4",
		&models.Movie{ID: "ABC-001", Actresses: []models.Actress{
			{ID: 1, FirstName: "Yui-Edited", JapaneseName: "波多野結衣"},
		}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "load actress for rename",
		"a non-NotFound FindByID error must abort UpdateMovie with a wrapped error")
}

func TestApplyActressRenamesRejectsClearingNamedIdentity(t *testing.T) {
	for _, existing := range []models.Actress{
		{FirstName: " First "}, {LastName: " Last "}, {JapaneseName: " 名前 "},
	} {
		for _, blank := range []string{"", " \t\n\u3000"} {
			for _, thumbEdited := range []bool{false, true} {
				t.Run(fmt.Sprintf("%q/%q/thumb=%v", existing.FullName(), blank, thumbEdited), func(t *testing.T) {
					repo := mocks.NewMockActressRepositoryInterface(t)
					existing.ID = 31
					repo.EXPECT().FindByID(context.Background(), uint(31)).Return(&existing, nil)
					err := ApplyActressRenames(context.Background(), repo, []ActressRenamePlan{{ID: 31, FirstName: blank, LastName: blank, JapaneseName: blank, ThumbEdited: thumbEdited, ThumbURL: "new-thumb"}})
					var invalid *InvalidActressRenameError
					require.ErrorAs(t, fmt.Errorf("wrapped: %w", err), &invalid)
					require.Equal(t, uint(31), invalid.ActressID)
					require.EqualError(t, err, "actress 31 must retain at least one non-empty name")
					// The strict mock permits no name or thumbnail write on invalid input.
				})
			}
		}
	}
}

// Legacy unnamed and DMM-only identities can still be echoed and have their
// thumbnail edited through the real transactional repository.
func TestApplyActressRenamesUnnamedDatabaseCompatibility(t *testing.T) {
	for _, dmmID := range []int{0, 123} {
		t.Run(fmt.Sprintf("dmm=%d", dmmID), func(t *testing.T) {
			db := newActressEditTestDB(t)
			actor := models.Actress{DMMID: dmmID, ThumbURL: "old-thumb"}
			require.NoError(t, db.Create(&actor).Error)
			for _, thumbEdited := range []bool{false, true} {
				require.NoError(t, db.WithEditTx(t.Context(), func(u database.EditUnit) error {
					return ApplyActressRenames(t.Context(), u.Actresses, []ActressRenamePlan{{ID: actor.ID, ThumbEdited: thumbEdited, ThumbURL: "new-thumb"}})
				}))
				actual, err := db.Repositories().ActressRepo.FindByID(t.Context(), actor.ID)
				require.NoError(t, err)
				require.Empty(t, actual.FirstName)
				require.Empty(t, actual.LastName)
				require.Empty(t, actual.JapaneseName)
				require.Equal(t, dmmID, actual.DMMID)
				if thumbEdited {
					require.Equal(t, "new-thumb", actual.ThumbURL)
				} else {
					require.Equal(t, actor.ThumbURL, actual.ThumbURL)
					require.True(t, actor.UpdatedAt.Equal(actual.UpdatedAt), "no-op echo must not write the row")
				}
			}
		})
	}
}

func TestPR260CastGuardRejectsStaleReviewWithoutChangingPersistedMovie(t *testing.T) {
	db := newActressEditTestDB(t)
	movie := &models.Movie{ContentID: "PR260-cast-guard", ID: "PR260-cast-guard", Title: "persisted"}
	require.NoError(t, db.Create(movie).Error)
	repo := database.NewMovieRepository(db)
	unit := database.EditUnit{Movies: repo}
	edit := &models.Movie{ContentID: movie.ContentID, Title: "uncommitted"}
	err := validateActressEdit(context.Background(), unit, edit, &ActressEditGuard{ExpectedCastVersion: "obsolete"})
	var conflict *EditAdmissionConflictError
	require.ErrorAs(t, err, &conflict)
	current, err := repo.FindByContentID(context.Background(), movie.ContentID)
	require.NoError(t, err)
	require.Equal(t, "persisted", current.Title)
	require.NoError(t, validateActressEdit(context.Background(), unit, edit, &ActressEditGuard{ExpectedCastVersion: models.ActressCastVersion(current.Actresses)}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, validateActressEdit(ctx, unit, edit, &ActressEditGuard{ExpectedCastVersion: "obsolete"}), context.Canceled)
	current, err = repo.FindByContentID(context.Background(), movie.ContentID)
	require.NoError(t, err)
	require.Equal(t, "persisted", current.Title)
}
func TestPR260CastGuardMissingRowDistinguishesFreshFromDeletedPersisted(t *testing.T) {
	db := newActressEditTestDB(t)
	unit := database.EditUnit{Movies: database.NewMovieRepository(db)}
	edit := &models.Movie{ID: "PR260-never-persisted-cast", Title: "new review"}
	ctx := context.Background()
	require.NoError(t, validateActressEdit(ctx, unit, edit, nil), "legacy save without an explicit cast guard stays valid")
	require.NoError(t, validateActressEdit(ctx, unit, edit, &ActressEditGuard{KnownPersisted: false}), "fresh movie has no cast row yet")
	err := validateActressEdit(ctx, unit, edit, &ActressEditGuard{KnownPersisted: true})
	var conflict *EditAdmissionConflictError
	require.ErrorAs(t, err, &conflict, "a deleted persisted row must not be recreated by review")
	require.Contains(t, conflict.Error(), "persisted movie missing")
	missing, err := unit.Movies.FindByContentID(ctx, edit.ID)
	require.Error(t, err)
	require.Nil(t, missing)
}

// seedNamedActress creates a DMM-less actress with the given names and returns
// the persisted record (with its DB id and timestamps).
func seedNamedActress(t *testing.T, repo actressRepoAlias, firstName, lastName, japaneseName string) models.Actress {
	t.Helper()
	a := &models.Actress{FirstName: firstName, LastName: lastName, JapaneseName: japaneseName}
	require.NoError(t, repo.Create(context.Background(), a))
	require.NotZero(t, a.ID)
	return *a
}

type actressRepoAlias = interface {
	Create(context.Context, *models.Actress) error
	FindByID(context.Context, uint) (*models.Actress, error)
	RenameNameFields(context.Context, uint, string, string, string) error
}

// A1: a title-only edit on a movie with fully-populated actresses must NOT
// trigger any actress rename writes (change-detection guard).
func TestUpdateMovie_TitleOnlyEdit_NoActressWrites(t *testing.T) {
	db := newActressEditTestDB(t)
	repos := db.Repositories()
	a1 := seedNamedActress(t, repos.ActressRepo, "Yui", "Hatano", "波多野結衣")
	a2 := seedNamedActress(t, repos.ActressRepo, "Rin", "", "rin")
	before1 := a1.UpdatedAt
	before2 := a2.UpdatedAt

	jq := NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(repos.ActressRepo))
	job := jq.CreateJobBatch([]string{"file1.mp4"})
	job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "ABC-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "ABC-001", Title: "Old", Actresses: []models.Actress{a1, a2}},
	})

	ej, ok := jq.GetBatchJob(job.ID.String())
	require.True(t, ok)

	// Title-only edit: actresses unchanged.
	require.NoError(t, ej.UpdateMovie(context.Background(), "file1.mp4",
		&models.Movie{ID: "ABC-001", Title: "New Title", Actresses: []models.Actress{a1, a2}}))

	// Title persisted in-memory.
	res, _ := job.results.GetMovieResult("file1.mp4")
	assert.Equal(t, "New Title", res.Movie.Title)

	// Neither actress was re-Saved: updated_at unchanged.
	got1, _ := repos.ActressRepo.FindByID(context.Background(), a1.ID)
	got2, _ := repos.ActressRepo.FindByID(context.Background(), a2.ID)
	assert.True(t, got1.UpdatedAt.Equal(before1), "unedited actress A must not be re-saved (updated_at unchanged)")
	assert.True(t, got2.UpdatedAt.Equal(before2), "unedited actress B must not be re-saved (updated_at unchanged)")
}

// CodeRabbit (PR #73): a stale/missing idGroup ID (the referenced actress was
// deleted) must be created as a genuinely new record with an auto-assigned id,
// not re-inserted with the stale primary key (which could resurrect the row or
// collide with a reused id).
func TestUpdateMovie_Rename_StaleID_CreatesFreshNotResurrected(t *testing.T) {
	db := newActressEditTestDB(t)
	repos := db.Repositories()
	b := seedNamedActress(t, repos.ActressRepo, "", "", "X")
	const staleID uint = 999999
	require.NotEqual(t, staleID, b.ID)

	jq := NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(repos.ActressRepo))
	job := jq.CreateJobBatch([]string{"file1.mp4"})
	job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "M-1"},
		Status:        models.JobStatusCompleted,
		Movie: &models.Movie{ID: "M-1", Actresses: []models.Actress{
			{ID: staleID, JapaneseName: "Y"},
		}},
	})

	ej, ok := jq.GetBatchJob(job.ID.String())
	require.True(t, ok)
	require.NoError(t, ej.UpdateMovie(context.Background(), "file1.mp4",
		&models.Movie{ID: "M-1", Actresses: []models.Actress{
			{ID: staleID, JapaneseName: "Y"},
		}}))

	res, _ := job.results.GetMovieResult("file1.mp4")
	require.NotEmpty(t, res.Movie.Actresses)
	got := res.Movie.Actresses[0]
	assert.NotEqual(t, staleID, got.ID, "stale ID must not be resurrected; a fresh auto PK should be assigned")
	assert.NotZero(t, got.ID, "a new actress row should be created")
	assert.Equal(t, "Y", got.JapaneseName)
	dbGot, err := repos.ActressRepo.FindByID(context.Background(), got.ID)
	require.NoError(t, err)
	assert.Equal(t, "Y", dbGot.JapaneseName)
}

// The non-committer rename leg must persist an explicit thumbnail edit too.
func TestUpdateMovieLegacyLegPersistsExplicitThumbnailEdit(t *testing.T) {
	db := newActressEditTestDB(t)
	repos := db.Repositories()

	identity := models.Actress{FirstName: "Yui", LastName: "Hatano", ThumbURL: "https://old.test/thumb.jpg", Verified: true, Origin: "user"}
	require.NoError(t, db.Create(&identity).Error)
	movie := models.Movie{ContentID: "THUMB-LEGACY", ID: "THUMB-LEGACY", Title: "Title"}
	require.NoError(t, db.Create(&movie).Error)
	require.NoError(t, db.Create(&models.MovieCredit{MovieContentID: movie.ContentID, ActressID: identity.ID, CreditedName: "Hatano Yui", OrderPinned: true}).Error)
	require.NoError(t, db.Model(&movie).Association("Actresses").Replace([]models.Actress{identity}))

	jq := NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(repos.ActressRepo))
	job := jq.CreateJobBatch([]string{"file1.mp4"})
	job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: movie.ID},
		Status:        models.JobStatusCompleted,
		Movie: &models.Movie{ID: movie.ID, Title: "Title", Actresses: []models.Actress{
			{ID: identity.ID, FirstName: "Yui", LastName: "Hatano", ThumbURL: "https://old.test/thumb.jpg"},
		}},
	})
	ej, ok := jq.GetBatchJob(job.ID.String())
	require.True(t, ok)

	require.NoError(t, ej.UpdateMovie(context.Background(), "file1.mp4", &models.Movie{ID: movie.ID, Title: "Title", Actresses: []models.Actress{
		{ID: identity.ID, FirstName: "Yui", LastName: "Hatano", ThumbURL: "https://new.test/thumb.jpg", ThumbEdited: true},
	}}))

	var stored models.Actress
	require.NoError(t, db.First(&stored, identity.ID).Error)
	require.Equal(t, "https://new.test/thumb.jpg", stored.ThumbURL, "the legacy rename leg must persist explicit thumbnail edits")
}
