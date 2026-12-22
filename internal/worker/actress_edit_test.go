package worker

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func newActressEditTestDB(t *testing.T) *database.DB {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	keepAlive, err := sqlDB.Conn(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = keepAlive.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return db
}

type actressRepoAlias = interface {
	Create(context.Context, *models.Actress) error
	FindByID(context.Context, uint) (*models.Actress, error)
	RenameNameFields(context.Context, uint, string, string, string) error
}

func seedNamedActress(t *testing.T, repo actressRepoAlias, firstName, lastName, japaneseName string) models.Actress {
	t.Helper()
	a := &models.Actress{FirstName: firstName, LastName: lastName, JapaneseName: japaneseName}
	require.NoError(t, repo.Create(context.Background(), a))
	require.NotZero(t, a.ID)
	return *a
}

func g1SeedActressJob(t *testing.T, jq *JobStore, movie *models.Movie) (*BatchJob, BatchJobInterface) {
	t.Helper()
	job := jq.CreateJobBatch([]string{"file1.mp4"})
	job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: movie.ID}, Status: models.JobStatusCompleted, Movie: movie,
	})
	ej, ok := jq.GetBatchJob(job.ID.String())
	require.True(t, ok)
	return job, ej
}

func TestUpdateMovie_ActressRenamesAndErrors(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		withMovie, withActress bool
		wantDBName             string
	}{{true, true, "Yui-Edited"}, {true, false, "Yui"}, {false, true, "Yui"}} {
		db := newActressEditTestDB(t)
		repos := db.Repositories()
		cur := &models.Actress{DMMID: 12345, FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣"}
		require.NoError(t, repos.ActressRepo.Create(ctx, cur))
		var mRepo database.MovieRepositoryInterface
		if tc.withMovie {
			mRepo = repos.MovieRepo
		}
		var opts []JobStoreOption
		if tc.withActress {
			opts = append(opts, WithActressRepo(repos.ActressRepo))
		}
		job, ej := g1SeedActressJob(t, NewJobStore(nil, nil, mRepo, "", nil, nil, opts...), &models.Movie{ID: "ABC-001", Actresses: []models.Actress{*cur}})
		ed := *cur
		ed.FirstName = "Yui-Edited"
		require.NoError(t, ej.UpdateMovie(ctx, "file1.mp4", &models.Movie{ID: "ABC-001", Actresses: []models.Actress{ed}}))
		got, _ := repos.ActressRepo.FindByID(ctx, cur.ID)
		assert.Equal(t, tc.wantDBName, got.FirstName)
		if tc.withMovie && tc.withActress {
			res, _ := job.results.GetMovieResult("file1.mp4")
			assert.Equal(t, "Yui-Edited", res.Movie.Actresses[0].FirstName)
		}
	}

	db := newActressEditTestDB(t)
	repos := db.Repositories()
	_, ejNew := g1SeedActressJob(t, NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(repos.ActressRepo)), &models.Movie{ID: "ABC-001"})
	require.NoError(t, ejNew.UpdateMovie(ctx, "file1.mp4", &models.Movie{ID: "ABC-001", Actresses: []models.Actress{{FirstName: "Rookie", LastName: "Star", JapaneseName: "新人"}}}))
	found, err := repos.ActressRepo.FindByFirstNameLastName(ctx, "Rookie", "Star")
	require.NoError(t, err)
	assert.Equal(t, "Rookie", found.FirstName)

	for _, tc := range []struct {
		setup   func(*testing.T, *stubActressRepo)
		wantErr string
	}{
		{func(t *testing.T, r *stubActressRepo) {
			r.findByIDFn = func(_ context.Context, id uint) (*models.Actress, error) {
				assert.Equal(t, uint(1), id)
				return &models.Actress{ID: 1, FirstName: "Yui", JapaneseName: "波多野結衣"}, nil
			}
			r.renameNameFieldsFn = func(_ context.Context, id uint, f, l, j string) error {
				assert.Equal(t, []any{uint(1), "Yui-Edited", "", "波多野結衣"}, []any{id, f, l, j})
				return errors.New("boom")
			}
		}, "persist actress name edit"},
		{func(t *testing.T, r *stubActressRepo) {
			r.findByIDFn = func(_ context.Context, id uint) (*models.Actress, error) {
				assert.Equal(t, uint(1), id)
				return nil, errors.New("db unavailable")
			}
		}, "load actress for rename"},
	} {
		bad := &stubActressRepo{}
		tc.setup(t, bad)
		_, ej := g1SeedActressJob(t, NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(bad)), &models.Movie{ID: "ABC-001", Actresses: []models.Actress{{ID: 1, FirstName: "Yui", JapaneseName: "波多野結衣"}}})
		require.ErrorContains(t, ej.UpdateMovie(ctx, "file1.mp4", &models.Movie{ID: "ABC-001", Actresses: []models.Actress{{ID: 1, FirstName: "Yui-Edited", JapaneseName: "波多野結衣"}}}), tc.wantErr)
	}

	a1, a2 := seedNamedActress(t, repos.ActressRepo, "Yui", "Hatano", "波多野結衣"), seedNamedActress(t, repos.ActressRepo, "Rin", "", "rin")
	job, ej := g1SeedActressJob(t, NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(repos.ActressRepo)), &models.Movie{ID: "ABC-001", Title: "Old", Actresses: []models.Actress{a1, a2}})
	require.NoError(t, ej.UpdateMovie(ctx, "file1.mp4", &models.Movie{ID: "ABC-001", Title: "New", Actresses: []models.Actress{a1, a2}}))
	res, _ := job.results.GetMovieResult("file1.mp4")
	g1, _ := repos.ActressRepo.FindByID(ctx, a1.ID)
	g2, _ := repos.ActressRepo.FindByID(ctx, a2.ID)
	assert.True(t, res.Movie.Title == "New" && g1.UpdatedAt.Equal(a1.UpdatedAt) && g2.UpdatedAt.Equal(a2.UpdatedAt))

	const staleID uint = 999999
	job2, ej2 := g1SeedActressJob(t, NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(repos.ActressRepo)), &models.Movie{ID: "M-1", Actresses: []models.Actress{{ID: staleID, JapaneseName: "Y"}}})
	require.NoError(t, ej2.UpdateMovie(ctx, "file1.mp4", &models.Movie{ID: "M-1", Actresses: []models.Actress{{ID: staleID, JapaneseName: "Y"}}}))
	res2, _ := job2.results.GetMovieResult("file1.mp4")
	dbGot, _ := repos.ActressRepo.FindByID(ctx, res2.Movie.Actresses[0].ID)
	assert.True(t, res2.Movie.Actresses[0].ID != staleID && res2.Movie.Actresses[0].ID != 0 && dbGot.JapaneseName == "Y")

	id := models.Actress{FirstName: "Yui", LastName: "Hatano", ThumbURL: "https://old.test/t.jpg", Verified: true, Origin: "user"}
	require.NoError(t, db.Create(&id).Error)
	mv := models.Movie{ContentID: "THUMB-LEGACY", ID: "THUMB-LEGACY", Title: "T"}
	require.NoError(t, db.Create(&mv).Error)
	require.NoError(t, db.Create(&models.MovieCredit{MovieContentID: mv.ContentID, ActressID: id.ID, CreditedName: "Hatano Yui", OrderPinned: true}).Error)
	require.NoError(t, db.Model(&mv).Association("Actresses").Replace([]models.Actress{id}))
	_, ej3 := g1SeedActressJob(t, NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(repos.ActressRepo)), &models.Movie{ID: mv.ID, Title: "T", Actresses: []models.Actress{{ID: id.ID, FirstName: "Yui", LastName: "Hatano", ThumbURL: "https://old.test/t.jpg"}}})
	require.NoError(t, ej3.UpdateMovie(ctx, "file1.mp4", &models.Movie{ID: mv.ID, Title: "T", Actresses: []models.Actress{{ID: id.ID, FirstName: "Yui", LastName: "Hatano", ThumbURL: "https://new.test/t.jpg", ThumbEdited: true}}}))
	var stored models.Actress
	require.NoError(t, db.First(&stored, id.ID).Error)
	require.Equal(t, "https://new.test/t.jpg", stored.ThumbURL)

	jq := &JobStore{jobs: map[models.JobID]*BatchJob{}, actressRepo: repos.ActressRepo}
	assert.Same(t, repos.ActressRepo, jq.reconstructBatchJob(&models.Job{ID: "r1", Status: models.JobStatusCompleted, TotalFiles: 1}).deps.ActressRepo)
}

func TestApplyActressRenamesAndCastGuards(t *testing.T) {
	for _, existing := range []models.Actress{{FirstName: " First "}, {LastName: " Last "}, {JapaneseName: " 名前 "}} {
		for _, blank := range []string{"", " \t\n\u3000"} {
			for _, te := range []bool{false, true} {
				ex := existing
				ex.ID = 31
				repo := &stubActressRepo{
					findByIDFn: func(_ context.Context, id uint) (*models.Actress, error) {
						assert.Equal(t, uint(31), id)
						return &ex, nil
					},
				}
				err := ApplyActressRenames(context.Background(), repo, []ActressRenamePlan{{ID: 31, FirstName: blank, LastName: blank, JapaneseName: blank, ThumbEdited: te, ThumbURL: "new"}})
				var inv *InvalidActressRenameError
				require.ErrorAs(t, fmt.Errorf("w: %w", err), &inv)
				require.Equal(t, uint(31), inv.ActressID)
			}
		}
	}

	for _, dmmID := range []int{0, 123} {
		db := newActressEditTestDB(t)
		actor := models.Actress{DMMID: dmmID, ThumbURL: "old"}
		require.NoError(t, db.Create(&actor).Error)
		for _, te := range []bool{false, true} {
			require.NoError(t, db.WithEditTx(t.Context(), func(u database.EditUnit) error {
				return ApplyActressRenames(t.Context(), u.Actresses, []ActressRenamePlan{{ID: actor.ID, ThumbEdited: te, ThumbURL: "new"}})
			}))
			got, _ := db.Repositories().ActressRepo.FindByID(t.Context(), actor.ID)
			if te {
				require.Equal(t, "new", got.ThumbURL)
			} else {
				require.True(t, got.ThumbURL == actor.ThumbURL && actor.UpdatedAt.Equal(got.UpdatedAt))
			}
		}
	}

	db := newActressEditTestDB(t)
	mv := &models.Movie{ContentID: "PR260-cg", ID: "PR260-cg", Title: "persisted"}
	require.NoError(t, db.Create(mv).Error)
	repo := database.NewMovieRepository(db)
	unit := database.EditUnit{Movies: repo}
	edit := &models.Movie{ContentID: mv.ContentID, Title: "uncommitted"}
	var conflict *EditAdmissionConflictError
	require.ErrorAs(t, validateActressEdit(context.Background(), unit, edit, &ActressEditGuard{ExpectedCastVersion: "obsolete"}), &conflict)
	cur, _ := repo.FindByContentID(context.Background(), mv.ContentID)
	require.NoError(t, validateActressEdit(context.Background(), unit, edit, &ActressEditGuard{ExpectedCastVersion: models.ActressCastVersion(cur.Actresses)}))
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, validateActressEdit(cctx, unit, edit, &ActressEditGuard{ExpectedCastVersion: "obsolete"}), context.Canceled)
	fresh := &models.Movie{ID: "PR260-never", Title: "new"}
	require.NoError(t, validateActressEdit(context.Background(), unit, fresh, nil))
	require.NoError(t, validateActressEdit(context.Background(), unit, fresh, &ActressEditGuard{KnownPersisted: false}))
	require.ErrorAs(t, validateActressEdit(context.Background(), unit, fresh, &ActressEditGuard{KnownPersisted: true}), &conflict)
}
