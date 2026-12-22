package worker

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

// execTransactor runs the plan legs against a mocked EditUnit.
type execTransactor struct {
	unit database.EditUnit
}

func (x *execTransactor) WithEditTx(_ context.Context, fn func(database.EditUnit) error) error {
	return fn(x.unit)
}

func newTestCommitter(unit database.EditUnit) *EditCommitter {
	return NewEditCommitter(&execTransactor{unit: unit}, newKeyedMutexRegistry(), "JOB-C", newKeyedMutexRegistry())
}

// Plan shape validity without legs.
func TestEditCommitPlanHasDBLegsAndNilPlan(t *testing.T) {
	var noPlan *EditCommitPlan
	assert.False(t, noPlan.HasDBLegs())
	assert.False(t, (&EditCommitPlan{}).HasDBLegs())
	assert.True(t, (&EditCommitPlan{EnvelopeFn: func() (*models.Job, error) { return nil, nil }}).HasDBLegs())

	c := newTestCommitter(database.EditUnit{})
	require.NoError(t, c.Commit(context.Background(), nil))
	published := false
	require.NoError(t, c.Commit(context.Background(), &EditCommitPlan{Publish: func() error { published = true; return nil }}))
	assert.True(t, published, "publish-only plan publishes immediately")
}

func TestEditCommitterRequiresTransactor(t *testing.T) {
	var nilC *EditCommitter
	err := nilC.Commit(context.Background(), &EditCommitPlan{UpsertMovie: &models.Movie{ID: "X"}})
	require.ErrorContains(t, err, "transaction seam")
	bare := NewEditCommitter(nil, nil, "", nil)
	require.ErrorContains(t, bare.Commit(context.Background(), &EditCommitPlan{UpsertMovie: &models.Movie{ID: "X"}}), "transaction seam")
}

// Renames leg matrix: load error, not-found skip, no-op skip, rename failure.
func TestEditCommitterRenameLegMatrix(t *testing.T) {
	actresses := mocks.NewMockActressRepositoryInterface(t)
	// 11: load error (not NotFound) -> aborts the tx
	actresses.EXPECT().FindByID(context.Background(), uint(11)).Return(nil, errors.New("io read"))
	// 12: not found -> skipped
	actresses.EXPECT().FindByID(context.Background(), uint(12)).Return(nil, database.ErrNotFound)
	// 13: unchanged -> skipped
	actresses.EXPECT().FindByID(context.Background(), uint(13)).Return(&models.Actress{ID: 13, FirstName: "same", LastName: "name"}, nil)
	// 14: changed but rename write fails -> abort
	actresses.EXPECT().FindByID(context.Background(), uint(14)).Return(&models.Actress{ID: 14, FirstName: "old", LastName: "name"}, nil)
	actresses.EXPECT().RenameNameFields(context.Background(), uint(14), "new", "name", "").Return(errors.New("rename write"))

	c := newTestCommitter(database.EditUnit{Actresses: actresses})
	plan := &EditCommitPlan{Renames: []ActressRenamePlan{
		{ID: 11},
	}}
	require.ErrorContains(t, c.Commit(context.Background(), plan), "load actress")

	plan = &EditCommitPlan{Renames: []ActressRenamePlan{{ID: 14, FirstName: "new", LastName: "name"}}}
	require.ErrorContains(t, c.Commit(context.Background(), plan), "persist actress name edit")

	plan = &EditCommitPlan{Renames: []ActressRenamePlan{{ID: 12}, {ID: 13, FirstName: "same", LastName: "name"}}}
	require.NoError(t, c.Commit(context.Background(), plan), "skip arms leave the plan green")
}

func TestEditCommitterMovieLegs(t *testing.T) {
	movies := mocks.NewMockMovieRepositoryInterface(t)
	c := newTestCommitter(database.EditUnit{Movies: movies})

	t.Run("upsert failure aborts", func(t *testing.T) {
		movies.EXPECT().Upsert(context.Background(), &models.Movie{ID: "M-1"}).Return(nil, errors.New("db down"))
		err := c.Commit(context.Background(), &EditCommitPlan{UpsertMovie: &models.Movie{ID: "M-1"}})
		require.ErrorContains(t, err, "persist movie update")
	})

	t.Run("mutate not found skips", func(t *testing.T) {
		movies.EXPECT().FindByID(context.Background(), "M-2").Return(nil, database.ErrNotFound)
		err := c.Commit(context.Background(), &EditCommitPlan{MutateMovieID: "M-2", MutateMovie: func(m *models.Movie) { m.Title = "x" }})
		require.NoError(t, err)
	})

	t.Run("mutate lookup error aborts", func(t *testing.T) {
		movies.EXPECT().FindByID(context.Background(), "M-3").Return(nil, errors.New("io read"))
		err := c.Commit(context.Background(), &EditCommitPlan{MutateMovieID: "M-3", MutateMovie: func(m *models.Movie) {}})
		require.ErrorContains(t, err, "find movie M-3")
	})

	t.Run("mutate upsert failure aborts", func(t *testing.T) {
		existing := &models.Movie{ID: "M-4"}
		movies.EXPECT().FindByID(context.Background(), "M-4").Return(existing, nil)
		movies.EXPECT().Upsert(context.Background(), existing).Return(nil, errors.New("db down"))
		err := c.Commit(context.Background(), &EditCommitPlan{MutateMovieID: "M-4", MutateMovie: func(m *models.Movie) { m.Title = "x" }})
		require.ErrorContains(t, err, "persist mutated movie")
	})

	t.Run("mutate happy path runs the mutation", func(t *testing.T) {
		existing := &models.Movie{ID: "M-5"}
		movies.EXPECT().FindByID(context.Background(), "M-5").Return(existing, nil)
		movies.EXPECT().Upsert(context.Background(), &models.Movie{ID: "M-5", Title: "changed"}).Return(&models.Movie{ID: "M-5", Title: "changed"}, nil)
		err := c.Commit(context.Background(), &EditCommitPlan{MutateMovieID: "M-5", MutateMovie: func(m *models.Movie) { m.Title = "changed" }})
		require.NoError(t, err)
		assert.Equal(t, "changed", existing.Title)
	})
}

func TestEditCommitterEnvelopeLegErrors(t *testing.T) {
	c := newTestCommitter(database.EditUnit{})
	err := c.Commit(context.Background(), &EditCommitPlan{EnvelopeFn: func() (*models.Job, error) { return nil, errors.New("encode wedged") }})
	require.ErrorContains(t, err, "encode envelope")

	jobs := mocks.NewMockJobRepositoryInterface(t)
	c2 := newTestCommitter(database.EditUnit{Jobs: jobs})
	jobs.EXPECT().Upsert(context.Background(), &models.Job{}).Return(errors.New("db down"))
	err = c2.Commit(context.Background(), &EditCommitPlan{EnvelopeFn: func() (*models.Job, error) { return &models.Job{}, nil }})
	require.ErrorContains(t, err, "persist job envelope")
}

func TestEditAdmissionErrorMatrix(t *testing.T) {
	assert.Error(t, editAdmissionError("J", models.JobStatusPending, ""), "pending jobs reject edits")
	assert.Error(t, editAdmissionError("J", models.JobStatusRunning, string(JobPhaseScrape)), "running scrape-phase rejects")
	assert.Error(t, editAdmissionError("J", models.JobStatusRunning, ""), "running with unknown phase rejects")
	assert.NoError(t, editAdmissionError("J", models.JobStatusRunning, string(JobPhaseApply)), "running apply-phase admits")
	// Terminal-looking status with a lingering phase marker = cancelling-but-probably-draining scrape (P1-D): rejects.
	assert.Error(t, editAdmissionError("J", models.JobStatusCancelled, string(JobPhaseScrape)))
	assert.NoError(t, editAdmissionError("J", models.JobStatusCompleted, ""))
	assert.NoError(t, editAdmissionError("J", models.JobStatusFailed, ""))
	assert.NoError(t, editAdmissionError("J", models.JobStatusCancelled, ""))
}

func TestJobEditorExcludeFamilyAndKeyedSection(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4", "/f/b.mp4"})
	seedFamilyResult(job.results, "/f/a.mp4", "res-e1", "EJ-1", "")
	seedFamilyResult(job.results, "/f/b.mp4", "res-e2", "EJ-1", "")
	require.NoError(t, job.ExcludeMovieFamily(context.Background(), "EJ-1"))
	assert.True(t, job.results.IsAllExcluded())
	require.NoError(t, job.WithMovieEditLock("EJ-1", func(m *LockedMovieOps) error {
		assert.Equal(t, "EJ-1", m.MovieID())
		return nil
	}))
}

// --- jobPersistencer deleted-job arm ---

func TestUpdateMovie_ActressMissingSkipsRename(t *testing.T) {
	db := newActressEditTestDB(t)
	repos := db.Repositories()

	missing := mocks.NewMockActressRepositoryInterface(t)
	// FindByID returns no record and no error: the legacy rename leg must skip
	// the row instead of aborting the save.
	missing.EXPECT().FindByID(mock.Anything, uint(9)).Return(nil, nil)

	jq := NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(missing))
	job := jq.CreateJobBatch([]string{"file1.mp4"})
	job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "ABC-002"},
		Status:        models.JobStatusCompleted,
		Movie: &models.Movie{ID: "ABC-002", Actresses: []models.Actress{
			{ID: 9, FirstName: "Ghost", LastName: "Actress"},
		}},
	})

	ej, ok := jq.GetBatchJob(job.ID.String())
	require.True(t, ok)

	require.NoError(t, ej.UpdateMovie(context.Background(), "file1.mp4",
		&models.Movie{ID: "ABC-002", Actresses: []models.Actress{
			{ID: 9, FirstName: "Ghost-Edited", LastName: "Actress"},
		}}))
}

type staleEnvelopeRepoP6 struct {
	*mocks.MockJobRepositoryInterface
	called bool
}

func (r *staleEnvelopeRepoP6) CommitEnvelope(context.Context, *models.Job, uint64) (uint64, error) {
	r.called = true
	return 0, database.ErrStaleEnvelopeGeneration
}

type editTxP6 struct {
	jobs database.JobRepositoryInterface
}

func (t editTxP6) WithEditTx(ctx context.Context, fn func(database.EditUnit) error) error {
	return fn(database.EditUnit{Jobs: t.jobs})
}

func TestEditCommitter_StaleEnvelopeGenerationRollsBackPublication(t *testing.T) {
	base := mocks.NewMockJobRepositoryInterface(t)
	repo := &staleEnvelopeRepoP6{MockJobRepositoryInterface: base}
	published := false

	committer := NewEditCommitter(editTxP6{jobs: repo}, newKeyedMutexRegistry(), "p6-stale-edit", nil)
	err := committer.Commit(context.Background(), &EditCommitPlan{
		EnvelopeFn: func() (*models.Job, error) {
			return &models.Job{ID: "p6-stale-edit", Status: models.JobStatusRunning}, nil
		},
		Publish: func() error {
			published = true
			return nil
		},
	})

	require.ErrorIs(t, err, database.ErrStaleEnvelopeGeneration)
	require.True(t, repo.called, "the edit transaction must use the generation-aware envelope seam")
	require.False(t, published, "a stale candidate must never publish in memory")
}

func TestUpdateMovie_ActressThumbnailEditError(t *testing.T) {
	db := newActressEditTestDB(t)
	repos := db.Repositories()

	badRepo := mocks.NewMockActressRepositoryInterface(t)
	badRepo.EXPECT().FindByID(mock.Anything, uint(1)).Return(
		&models.Actress{ID: 1, FirstName: "Yui", LastName: "Hatano", ThumbURL: "https://old.test/thumb.jpg"}, nil)
	badRepo.EXPECT().RenameIdentityFields(mock.Anything, uint(1), "Yui-Edited", "Hatano", "", "https://new.test/thumb.jpg").Return(errors.New("boom"))

	jq := NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(badRepo))
	job := jq.CreateJobBatch([]string{"file1.mp4"})
	job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "ABC-001"},
		Status:        models.JobStatusCompleted,
		Movie: &models.Movie{ID: "ABC-001", Actresses: []models.Actress{
			{ID: 1, FirstName: "Yui", LastName: "Hatano", ThumbURL: "https://old.test/thumb.jpg"},
		}},
	})

	ej, ok := jq.GetBatchJob(job.ID.String())
	require.True(t, ok)

	err := ej.UpdateMovie(context.Background(), "file1.mp4",
		&models.Movie{ID: "ABC-001", Actresses: []models.Actress{
			{ID: 1, FirstName: "Yui-Edited", LastName: "Hatano", ThumbURL: "https://new.test/thumb.jpg", ThumbEdited: true},
		}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "persist actress identity edit",
		"a failing thumbnail identity edit must abort UpdateMovie with a wrapped error")
}

func TestEditCommitterThumbnailEditFailureAborts(t *testing.T) {
	actresses := mocks.NewMockActressRepositoryInterface(t)
	actresses.EXPECT().FindByID(context.Background(), uint(21)).Return(
		&models.Actress{ID: 21, FirstName: "same", LastName: "name", ThumbURL: "old-thumb"}, nil)
	actresses.EXPECT().RenameIdentityFields(context.Background(), uint(21), "same", "name", "", "new-thumb").Return(errors.New("thumb write"))

	c := newTestCommitter(database.EditUnit{Actresses: actresses})
	err := c.Commit(context.Background(), &EditCommitPlan{Renames: []ActressRenamePlan{
		{ID: 21, FirstName: "same", LastName: "name", ThumbURL: "new-thumb", ThumbEdited: true},
	}})
	require.ErrorContains(t, err, "persist actress identity edit")
}

// TestRenameLeg_RollbackKeepsOriginalName — the actres rename leg rolls back
// WITH the tx: a forced envelope failure after the renames must leave the
// actress row name unchanged.
func TestRenameLeg_RollbackKeepsOriginalName(t *testing.T) {
	db := newActressEditTestDB(t)
	repos := db.Repositories()
	seeded := seedNamedActress(t, repos.ActressRepo, "Yui", "", "波多野結衣")

	store := NewJobStore(repos.JobRepo, nil, repos.MovieRepo, "", nil, nil,
		WithActressRepo(repos.ActressRepo), WithEditTransactor(db))
	job := seedOneMovie(t, store, "/v/a.mp4", "RN-001")

	orig := jobpersist.MarshalFn
	jobpersist.MarshalFn = func(v any) ([]byte, error) { return nil, errors.New("forced envelope failure") }
	err := job.posterEditor.UpdateMovieFamily(context.Background(), "RN-001", "", &models.Movie{
		ID:        "RN-001",
		Title:     "X",
		Actresses: []models.Actress{{ID: seeded.ID, FirstName: "Yui-Edited", JapaneseName: "波多野結衣"}},
	}, FamilySaveOptions{})
	jobpersist.MarshalFn = orig
	require.Error(t, err)

	got, err := repos.ActressRepo.FindByID(context.Background(), seeded.ID)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "Yui", got.FirstName, "rename must roll back with the composite tx")
}

func seedOneMovie(t *testing.T, s *JobStore, filePath, movieID string) *BatchJob {
	t.Helper()
	job := s.CreateJobBatch([]string{filePath})
	job.results.UpdateFileResult(filePath, &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: filePath, MovieID: movieID},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: movieID, Poster: models.PosterState{PosterURL: "orig.jpg"}},
	})
	job.Controller().SetJobStatus(models.JobStatusCompleted)
	return job
}

// TestJobEditLock_SerializesSaveAgainstPosterSourceChange — a held family
// op (gated pause inside an AtomicUpdateFileResult publication on the lock
// section) makes a concurrent UpdatePosterFromURL wait; final state is
// last-op-wins, never interleaved geometry resurrection.
func TestJobEditLock_SerializesSaveAgainstPosterSourceChange(t *testing.T) {
	store := NewInMemoryJobStore()
	job := seedOneMovie(t, store, "/v/a.mp4", "AAA-002")
	pe := job.posterEditor

	inLock := make(chan struct{})
	releaseLock := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- pe.WithMovieEditLock("AAA-002", func(m *LockedMovieOps) error {
			close(inLock)
			<-releaseLock
			return m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "AAA-002", Title: "Saved", Poster: models.PosterState{PosterURL: "orig.jpg"}})
		})
	}()
	<-inLock

	urlDone := make(chan error, 1)
	go func() {
		urlDone <- pe.UpdatePosterFromURL(context.Background(), "AAA-002", "https://x/p.jpg", "https://x/c.jpg")
	}()

	select {
	case err := <-urlDone:
		t.Fatalf("UpdatePosterFromURL completed while family key held (err=%v)", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(releaseLock)
	require.NoError(t, <-done)
	require.NoError(t, <-urlDone)

	res, _ := job.results.GetMovieResult("/v/a.mp4")
	assert.Equal(t, "https://x/p.jpg", res.Movie.Poster.PosterURL, "from-URL op landed last under the key")
}

// TestPersist_EncodeFailure_SurfacedLikeRepoError — an envelope encode
// (marshal) failure rides the same typed error channel as a repo upsert
// failure (D2/D4 pivot), instead of vanishing into persist_error state only.
func TestPersist_EncodeFailure_SurfacedLikeRepoError(t *testing.T) {
	db := newActressEditTestDB(t)
	repos := db.Repositories()
	store := NewJobStore(repos.JobRepo, nil, repos.MovieRepo, "", nil, nil, WithEditTransactor(db))
	job := seedOneMovie(t, store, "/v/a.mp4", "AAA-003")

	orig := jobpersist.MarshalFn
	jobpersist.MarshalFn = func(v any) ([]byte, error) { return nil, errors.New("forced marshal failure") }
	defer func() { jobpersist.MarshalFn = orig }()

	err := store.PersistJob(job)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "encode job")
}

// TestJobStorePersist_ParallelEdits_EnvelopeNeverRegresses — two concurrent
// edits to DIFFERENT movies of the same job: the final committed envelope
// contains BOTH even when the first edit's publish is gated past the second
// edit's publication (envelope lock + candidate-merged snapshot at commit).
func TestJobStorePersist_ParallelEdits_EnvelopeNeverRegresses(t *testing.T) {
	db := newActressEditTestDB(t)
	repos := db.Repositories()
	store := NewJobStore(repos.JobRepo, nil, repos.MovieRepo, "", nil, nil, WithEditTransactor(db))
	job := store.CreateJobBatch([]string{"/v/a.mp4", "/v/b.mp4"})
	job.results.UpdateFileResult("/v/a.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/v/a.mp4", MovieID: "A-1"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "A-1", Title: "a"},
	})
	job.results.UpdateFileResult("/v/b.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/v/b.mp4", MovieID: "B-1"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "B-1", Title: "b"},
	})
	job.Controller().SetJobStatus(models.JobStatusCompleted)
	require.NoError(t, store.PersistJobByID(job.ID.String()))

	var wg sync.WaitGroup
	var errs []error
	var mu sync.Mutex
	run := func(movieID, title string) {
		defer wg.Done()
		if err := job.posterEditor.UpdateMovieFamily(context.Background(), movieID, "", &models.Movie{ID: movieID, Title: title}, FamilySaveOptions{}); err != nil {
			mu.Lock()
			errs = append(errs, err)
			mu.Unlock()
		}
	}
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go run("A-1", "a-edit")
		go run("B-1", "b-edit")
	}
	wg.Wait()
	require.Empty(t, errs)

	row, err := repos.JobRepo.FindByID(context.Background(), job.ID.String())
	require.NoError(t, err)
	require.NotNil(t, row)
	env := row.Results
	assert.Contains(t, env, "a-edit", "final envelope must contain edit A")
	assert.Contains(t, env, "b-edit", "final envelope must contain edit B")
}

// TestDeleteJob_InFlightPersistDoesNotResurrect — a persist that began
// before DeleteJob committed must not re-insert the jobs row (tombstone
// re-check inside the envelope lock; delete side serializes row-delete +
// tombstone-mark under the same lock).
func TestDeleteJob_InFlightPersistDoesNotResurrect(t *testing.T) {
	db := newActressEditTestDB(t)
	repos := db.Repositories()
	store := NewJobStore(repos.JobRepo, nil, repos.MovieRepo, "", nil, nil, WithEditTransactor(db))
	job := seedOneMovie(t, store, "/v/a.mp4", "AAA-004")
	require.NoError(t, store.PersistJobByID(job.ID.String()))

	// Pin the envelope lock in the test goroutine: the racing persist blocks
	// on it; DeleteJob's [row-delete + tombstone] section ALSO blocks on it,
	// proving the serialization that prevents resurrection.
	envRelease := store.envLocks.Acquire(job.ID.String())
	persistDone := make(chan error, 1)
	deleteDone := make(chan error, 1)
	go func() { persistDone <- store.PersistJobByID(job.ID.String()) }()
	go func() { deleteDone <- store.DeleteJob(job.ID.String()) }()
	select {
	case err := <-persistDone:
		t.Fatalf("persist should be blocked on the envelope lock, got %v", err)
	case err := <-deleteDone:
		t.Fatalf("delete should be blocked on the envelope lock, got %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	envRelease() // winner order is implementation-defined; either way no resurrect
	require.NoError(t, <-deleteDone)
	persistErr := <-persistDone
	require.True(t, persistErr == nil || errors.Is(persistErr, ErrJobGone), "persist must land before delete or skip via tombstone, got %v", persistErr)

	row, err := repos.JobRepo.FindByID(context.Background(), job.ID.String())
	if err == nil && row != nil {
		t.Fatalf("deleted job row resurrected by racing persist")
	}
	require.True(t, err == nil || database.IsNotFound(err), "unexpected find error: %v", err)
	// Tombstone surfaces typed gone.
	assert.ErrorIs(t, store.PersistJobByID(job.ID.String()), ErrJobGone)
}

// TestDeleteJob_WaitsForActiveEdits_DrainBarrier — DeleteJob takes the
// exclusive admission lease: an in-flight edit (gated inside the family key
// under a shared lease) completes fully before the delete proceeds,
// never half-applied against unregistered state.
func TestDeleteJob_WaitsForActiveEdits_DrainBarrier(t *testing.T) {
	store := NewInMemoryJobStore()
	job := seedOneMovie(t, store, "/v/a.mp4", "AAA-005")

	inEdit := make(chan struct{})
	finishEdit := make(chan struct{})
	editDone := make(chan error, 1)
	go func() {
		editDone <- func() error {
			_, release, err := store.AcquireEditAccess(job.ID.String())
			if err != nil {
				return err
			}
			defer release()
			close(inEdit)
			<-finishEdit
			err2 := job.posterEditor.UpdateMovieFamily(context.Background(), "AAA-005", "", &models.Movie{ID: "AAA-005", Title: "edited"}, FamilySaveOptions{})
			return err2
		}()
	}()
	<-inEdit

	deleteDone := make(chan error, 1)
	go func() { deleteDone <- store.DeleteJob(job.ID.String()) }()
	select {
	case err := <-deleteDone:
		t.Fatalf("DeleteJob returned while an edit lease was held: %v", err)
	case <-time.After(120 * time.Millisecond):
	}
	close(finishEdit)
	require.NoError(t, <-editDone)
	require.NoError(t, <-deleteDone)
	_, ok := store.GetJob(job.ID.String())
	assert.False(t, ok)
}

// TestDeleteJob_DBFailureKeepsJobUsable — a failed DB row delete leaves the
// job registered, un-cancelled, and editable (D3 order: no lifecycle
// mutation precedes a confirmed row delete).
func TestDeleteJob_DBFailureKeepsJobUsable(t *testing.T) {
	db := newActressEditTestDB(t)
	repos := db.Repositories()
	store := NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil) // nil jobRepo
	store.persistence = &alwaysFailDeletePersistence{}
	job := seedOneMovie(t, store, "/v/a.mp4", "AAA-006")

	err := store.DeleteJob(job.ID.String())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "database deletion failed")
	_, ok := store.GetJob(job.ID.String())
	require.True(t, ok, "job must remain usable after a failed delete")
	assert.False(t, job.Lifecycle().IsDeleted())
	assert.False(t, store.JobGone(job.ID.String()))
	// Still editable: an admitted save succeeds.
	editJob, rel, aerr := store.AcquireEditAccess(job.ID.String())
	require.NoError(t, aerr)
	defer rel()
	require.NoError(t, editJob.UpdateMovieFamily(context.Background(), "AAA-006", "", &models.Movie{ID: "AAA-006", Title: "post-failure edit"}, FamilySaveOptions{}))
}

// AcquireEditAccessErrKind is a test helper returning just the error.
func (s *JobStore) AcquireEditAccessErrKind(id string) error {
	_, _, err := s.AcquireEditAccess(id)
	return err
}

// TestEditor_EmptyFamilyReturnsTypedError (D10): crop/from-url/PATCH variants
// re-resolve the family inside the lock and surface ErrMovieFamilyEmpty
// (404-mappable) instead of silently succeeding on nothing.
func TestEditor_EmptyFamilyReturnsTypedError(t *testing.T) {
	store := NewInMemoryJobStore()
	job := seedOneMovie(t, store, "/v/a.mp4", "AAA-009")
	pe := job.posterEditor

	require.ErrorIs(t, pe.UpdatePosterCrop("NOPE-1", "c.jpg", nil, false), ErrMovieFamilyEmpty)
	require.ErrorIs(t, pe.UpdatePosterFromURL(context.Background(), "NOPE-1", "p.jpg", "c.jpg"), ErrMovieFamilyEmpty)
	require.ErrorIs(t, pe.UpdateMovieFamily(context.Background(), "NOPE-1", "", &models.Movie{ID: "NOPE-1"}, FamilySaveOptions{}), ErrMovieFamilyEmpty)
}

// alwaysFailDeletePersistence is a JobPersistencer whose DeleteJobFromDB
// always fails, used to prove delete-failure leaves the job usable.
type alwaysFailDeletePersistence struct{ noopJobPersistence }

func (alwaysFailDeletePersistence) DeleteJobFromDB(id string) error {
	return errors.New("database deletion failed: forced")
}

// --- Council-review blind-spot regressions (B1/B2/B3/C4) ---

// TestDeleteJob_RunningJobFailsFast_NotDrainBlocked (B2): DeleteJob on a
// Running job must return promptly with the running-error even while a
// shared admission lease is held (the phase case). The exclusive drain must
// NOT wait out a whole phase.
func TestDeleteJob_RunningJobFailsFast_NotDrainBlocked(t *testing.T) {
	store := NewInMemoryJobStore()
	job := seedOneMovie(t, store, "/v/r2.mp4", "REC-002")
	job.Controller().SetJobStatus(models.JobStatusRunning)
	leaseHold, err := job.admission.AdmitShared() // simulate an in-flight phase lease
	require.NoError(t, err)
	defer leaseHold()

	done := make(chan error, 1)
	go func() { done <- store.DeleteJob(job.ID.String()) }()
	select {
	case err := <-done:
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cannot delete running job")
	case <-time.After(2 * time.Second):
		t.Fatal("DeleteJob on a Running job must fail fast, not drain-wait the phase")
	}
}

// gatedPersistencer delays the envelope UPSERT inside the envelope lock when
// armed — tests arm it for exactly the one racing persist call (job creation
// itself persists and must not trip the latch).
type gatedPersistencer struct {
	inner    JobPersistencer
	armed    atomic.Bool
	enterUps chan<- struct{}
	release  <-chan struct{}
}

// Pointer receivers: the store holds the same instance the test arms (a
// value copy would make armed.Store land on the test's private replica).
func (g *gatedPersistencer) PersistJob(j *BatchJob) error {
	if g.armed.Load() {
		if g.enterUps != nil {
			close(g.enterUps) // signals: inside envelope lock, about to upsert
			<-g.release
		}
	}
	return g.inner.PersistJob(j)
}
func (g *gatedPersistencer) DeleteJobFromDB(id string) error { return g.inner.DeleteJobFromDB(id) }
func (g *gatedPersistencer) LoadJobs(ctx context.Context) ([]models.Job, error) {
	return g.inner.LoadJobs(ctx)
}
func (g *gatedPersistencer) UpsertJob(j *models.Job) error { return g.inner.UpsertJob(j) }

// TestDeleteJob_InFlightPersistDoesNotResurrect_PersistWins: persist is
// deterministically pinned INSIDE the envelope lock, delete waits on the
// same lock; the delete must still win finally (row gone, no resurrect).
func TestDeleteJob_InFlightPersistDoesNotResurrect_PersistWins(t *testing.T) {
	db := newActressEditTestDB(t)
	repos := db.Repositories()
	enterUps := make(chan struct{})
	releaseUps := make(chan struct{})
	gated := &gatedPersistencer{
		inner:    &dbJobPersistence{jobRepo: repos.JobRepo},
		enterUps: enterUps,
		release:  releaseUps,
	}
	store := NewJobStore(repos.JobRepo, nil, repos.MovieRepo, "", nil, nil, WithPersistence(gated))
	job := seedOneMovie(t, store, "/v/r5.mp4", "REC-005")
	gated.armed.Store(true)

	persistDone := make(chan error, 1)
	go func() { persistDone <- store.PersistJobByID(job.ID.String()) }()
	<-enterUps // persister is inside the envelope lock now

	deleteDone := make(chan error, 1)
	go func() { deleteDone <- store.DeleteJob(job.ID.String()) }()
	select {
	case err := <-deleteDone:
		t.Fatalf("delete must wait for the in-flight persist: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	close(releaseUps)
	require.NoError(t, <-persistDone)
	require.NoError(t, <-deleteDone)

	row, err := repos.JobRepo.FindByID(context.Background(), job.ID.String())
	if err == nil && row != nil {
		t.Fatalf("row resurrected: delete landed before upsert without tombstone guard")
	}
}

// Legacy (no committer) arm: publish marks everything excluded, cancelIfAll
// runs Cancel() on any Pending/Running job — the all-excluded auto-cancel
// contract the review pane's bulk-exclude relies on (codex r31).
func TestExcludeFamilyLegacyCancelsWhenAllExcluded(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-a", "FC-L1", "")
	lc := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}
	pe := NewPosterEditor(store, nil)
	pe.attachEnv(&posterEditEnv{lifecycle: lc, persistFn: func() error { return nil }})
	m := &LockedMovieOps{pe: pe, movieID: "FC-L1"}
	require.NoError(t, m.ExcludeFamily(context.Background()))
	assert.Equal(t, models.JobStatusCancelled, lc.GetJobStatus())
}

// audit R4: the candidate envelope's exclusion map must be computed under the
// envelope lock — a racing exclusion commit on another family shares only the
// in-memory store, and a pre-captured snapshot would erase its entry.
func TestExcludeFamilyEnvelopeCapturesRacingExclusion(t *testing.T) {
	store := resultstore.New(2, []string{"/f/a.mp4", "/f/b.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-a", "FAM-A", "")
	seedFamilyResult(store, "/f/b.mp4", "res-b", "FAM-B", "")
	lc := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}
	committer := NewEditCommitter(racingMarkTransactor{store: store}, newKeyedMutexRegistry(), "JOB-X", newKeyedMutexRegistry())
	var captured map[string]bool
	pe := NewPosterEditor(store, nil)
	pe.attachEnv(&posterEditEnv{
		committer: committer,
		envelope: func(_ map[string]*resultstore.MovieResult, _ map[string]*resultstore.ProvenanceData, excluded map[string]bool) (*models.Job, error) {
			captured = excluded
			return nil, nil // nil row: skip the DB upsert leg in this fixture
		},
		lifecycle: lc,
	})
	m := &LockedMovieOps{pe: pe, movieID: "FAM-A"}
	require.NoError(t, m.ExcludeFamily(context.Background()))
	assert.True(t, captured["/f/a.mp4"], "op A's own exclusion present")
	assert.True(t, captured["/f/b.mp4"], "racing exclusion from family B survives into the durable envelope")
}

// racingMarkTransactor lands a competing exclusion INSIDE the transaction
// window (after any pre-commit capture would run) so the regression test pins
// the in-lock recompute.
type racingMarkTransactor struct {
	store resultstore.Store
}

func (tr racingMarkTransactor) WithEditTx(_ context.Context, fn func(database.EditUnit) error) error {
	tr.store.MarkExcluded("/f/b.mp4") // B's racing exclusion lands mid-commit
	return fn(database.EditUnit{})
}

// Marker-flip after the commit must STILL drive the full lifecycle Cancel()
// (done channel close + CompletedAt + status transition) — Waiting on Done()
// for a marked job must complete, not hang.
func TestExcludeFamilyCommitterShareCancelCompletesLifecycle(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-a", "FC-MARK", "")
	lc := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}
	committer := NewEditCommitter(&okTransactor{}, newKeyedMutexRegistry(), "JOB-FCM", newKeyedMutexRegistry())
	pe := NewPosterEditor(store, nil)
	pe.attachEnv(&posterEditEnv{
		committer: committer,
		envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
			return nil, nil // nil row: upsert leg skips
		},
		lifecycle: lc,
	})
	m := &LockedMovieOps{pe: pe, movieID: "FC-MARK"}
	require.NoError(t, m.ExcludeFamily(context.Background()))
	assert.Equal(t, models.JobStatusCancelled, lc.GetJobStatus())
	assert.True(t, lc.CompletedAt != nil)
	select {
	case <-lc.Done():
		// CompletedAt mirrors Done: cancel completed the transition
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled job's done channel must close after exclusion")
	}
}

// commit-leg tx failure: no transient Cancelled is ever published to the
// live lifecycle (codex r33) — the in-memory job simply remains its original
// status; there is nothing to roll back.
func TestExcludeFamilyCommitterTxnFailureLeavesLiveStatus(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-x", "FC-T1", "")
	lc := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}
	committer := NewEditCommitter(failTransactor{err: errors.New("tx wedged")}, newKeyedMutexRegistry(), "JOB-FCX", newKeyedMutexRegistry())
	pe := NewPosterEditor(store, nil)
	pe.attachEnv(&posterEditEnv{
		committer: committer,
		envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
			return nil, nil // nil row: upsert leg skips
		},
		lifecycle: lc,
	})
	m := &LockedMovieOps{pe: pe, movieID: "FC-T1"}
	require.ErrorContains(t, m.ExcludeFamily(context.Background()), "tx wedged")
	assert.Equal(t, models.JobStatusRunning, lc.GetJobStatus(), "tx failure leaves the live lifecycle untouched")
}

// The terminal predicate must not fire when there are no results to speak of
// (an empty results snapshot encodes no Cancelled status).
func TestAllExcludedTerminalEmptySnapshotSkips(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"}) // no results registered
	lc := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}
	assert.False(t, allExcludedTerminal(lc, map[string]bool{"/f/a.mp4": true}, store))
}

func TestAllExcludedTerminalPredicateMatrix(t *testing.T) {
	mk := func(status models.JobStatus, results []string) (*JobLifecycle, resultstore.Store) {
		store := resultstore.New(1, []string{"/f/a.mp4"})
		for _, fp := range results {
			seedFamilyResult(store, fp, "res-"+fp, "FC-PM", "")
		}
		return &JobLifecycle{Status: status, done: make(chan struct{})}, store
	}
	// all covered + cancellable → terminal
	lc1, s1 := mk(models.JobStatusRunning, []string{"/f/a.mp4"})
	assert.True(t, allExcludedTerminal(lc1, map[string]bool{"/f/a.mp4": true}, s1))
	lc2, s2 := mk(models.JobStatusPending, []string{"/f/a.mp4"})
	assert.True(t, allExcludedTerminal(lc2, map[string]bool{"/f/a.mp4": true}, s2))
	// a result outside the exclusion set → not terminal
	lc3, s3 := mk(models.JobStatusRunning, []string{"/f/a.mp4"})
	seedFamilyResult(s3, "/f/b.mp4", "res-b", "OTHER-1", "")
	assert.False(t, allExcludedTerminal(lc3, map[string]bool{"/f/a.mp4": true}, s3))
	// terminal already → predicate stays false (cancelIfAll reads status)
	lc4, s4 := mk(models.JobStatusCompleted, []string{"/f/a.mp4"})
	assert.False(t, allExcludedTerminal(lc4, map[string]bool{"/f/a.mp4": true}, s4))
	// nil lifecycle → false
	_, s5 := mk(models.JobStatusRunning, []string{"/f/a.mp4"})
	assert.False(t, allExcludedTerminal(nil, map[string]bool{"/f/a.mp4": true}, s5))
}

// codex r33 regression: the committed envelope row carries Cancelled while
// the LIVE lifecycle still reads Running at envelope-encode time — a racing
// AcquireEditAccess therefore never observes the transient status, and a
// failing commit cannot persist it.
func TestExcludeFamilyEncodesCancelledInCandidateOnly(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-cc", "FC-CC", "")
	lc := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}
	jobs := mocks.NewMockJobRepositoryInterface(t)
	var persisted *models.Job
	jobs.EXPECT().Upsert(mock.Anything, mock.AnythingOfType("*models.Job")).
		Run(func(_ context.Context, j *models.Job) { persisted = j }).Return(nil)
	committer := NewEditCommitter(&execTransactor{unit: database.EditUnit{Jobs: jobs}}, newKeyedMutexRegistry(), "JOB-CC", newKeyedMutexRegistry())
	pe := NewPosterEditor(store, nil)
	var liveAtEncode models.JobStatus
	pe.attachEnv(&posterEditEnv{
		committer: committer,
		envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
			liveAtEncode = lc.GetJobStatus()
			return &models.Job{Status: lc.GetJobStatus()}, nil
		},
		lifecycle: lc,
	})
	m := &LockedMovieOps{pe: pe, movieID: "FC-CC"}
	require.NoError(t, m.ExcludeFamily(context.Background()))
	require.NotNil(t, persisted, "terminal exclusion must persist the envelope row")
	assert.Equal(t, models.JobStatusCancelled, persisted.Status, "candidate envelope encodes Cancelled")
	assert.Equal(t, models.JobStatusRunning, liveAtEncode, "live lifecycle must NOT carry the transient Cancelled during the commit")
	assert.Equal(t, models.JobStatusCancelled, lc.GetJobStatus(), "post-commit Cancel() still completes the real transition")
}
