package worker

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

type execTransactor struct{ unit database.EditUnit }

func (x *execTransactor) WithEditTx(_ context.Context, fn func(database.EditUnit) error) error {
	return fn(x.unit)
}

func g1Committer(unit database.EditUnit) *EditCommitter {
	return NewEditCommitter(&execTransactor{unit: unit}, newKeyedMutexRegistry(), "JOB-C", newKeyedMutexRegistry())
}

func seedOneMovie(t *testing.T, s *JobStore, filePath, movieID string) *BatchJob {
	t.Helper()
	job := s.CreateJobBatch([]string{filePath})
	job.results.UpdateFileResult(filePath, &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: filePath, MovieID: movieID}, Status: models.JobStatusCompleted,
		Movie: &models.Movie{ID: movieID, Poster: models.PosterState{PosterURL: "orig.jpg"}},
	})
	job.Controller().SetJobStatus(models.JobStatusCompleted)
	return job
}

type g1StaleEnvelopeRepo struct {
	database.JobRepositoryInterface
	called bool
}

func (r *g1StaleEnvelopeRepo) CommitEnvelope(context.Context, *models.Job, uint64) (uint64, error) {
	r.called = true
	return 0, database.ErrStaleEnvelopeGeneration
}

type g1FailDeletePersist struct{ noopJobPersistence }

func (g1FailDeletePersist) DeleteJobFromDB(string) error {
	return errors.New("database deletion failed: forced")
}

type g1GatedPersist struct {
	inner    JobPersistencer
	armed    atomic.Bool
	enterUps chan<- struct{}
	release  <-chan struct{}
}

func (g *g1GatedPersist) PersistJob(j *BatchJob) error {
	if g.armed.Load() && g.enterUps != nil {
		close(g.enterUps)
		<-g.release
	}
	return g.inner.PersistJob(j)
}
func (g *g1GatedPersist) DeleteJobFromDB(id string) error { return g.inner.DeleteJobFromDB(id) }
func (g *g1GatedPersist) LoadJobs(ctx context.Context) ([]models.Job, error) {
	return g.inner.LoadJobs(ctx)
}
func (g *g1GatedPersist) UpsertJob(j *models.Job) error { return g.inner.UpsertJob(j) }

type g1RacingMarkTx struct{ store resultstore.Store }

func (tr g1RacingMarkTx) WithEditTx(_ context.Context, fn func(database.EditUnit) error) error {
	tr.store.MarkExcluded("/f/b.mp4")
	return fn(database.EditUnit{})
}

func TestEditCommitterPlansAndLegs(t *testing.T) {
	ctx := context.Background()
	var noPlan *EditCommitPlan
	assert.True(t, !noPlan.HasDBLegs() && !(&EditCommitPlan{}).HasDBLegs() && (&EditCommitPlan{EnvelopeFn: func() (*models.Job, error) { return nil, nil }}).HasDBLegs())
	c, pub := g1Committer(database.EditUnit{}), false
	require.NoError(t, c.Commit(ctx, nil))
	require.NoError(t, c.Commit(ctx, &EditCommitPlan{Publish: func() error { pub = true; return nil }}))
	assert.True(t, pub)
	require.ErrorContains(t, (*EditCommitter)(nil).Commit(ctx, &EditCommitPlan{UpsertMovie: &models.Movie{ID: "X"}}), "transaction seam")
	require.ErrorContains(t, NewEditCommitter(nil, nil, "", nil).Commit(ctx, &EditCommitPlan{UpsertMovie: &models.Movie{ID: "X"}}), "transaction seam")

	act := &stubActressRepo{
		findByIDFn: func(_ context.Context, id uint) (*models.Actress, error) {
			switch id {
			case 11:
				return nil, errors.New("io read")
			case 12:
				return nil, database.ErrNotFound
			case 13:
				return &models.Actress{ID: 13, FirstName: "same", LastName: "name"}, nil
			case 14:
				return &models.Actress{ID: 14, FirstName: "old", LastName: "name"}, nil
			case 21:
				return &models.Actress{ID: 21, FirstName: "same", LastName: "name", ThumbURL: "old"}, nil
			default:
				t.Fatalf("unexpected FindByID(%d)", id)
				return nil, nil
			}
		},
		renameNameFieldsFn: func(_ context.Context, id uint, f, l, j string) error {
			assert.Equal(t, []any{uint(14), "new", "name", ""}, []any{id, f, l, j})
			return errors.New("rename write")
		},
		renameIdentityFieldsFn: func(_ context.Context, id uint, f, l, j, th string) error {
			assert.Equal(t, []any{uint(21), "same", "name", "", "new"}, []any{id, f, l, j, th})
			return errors.New("thumb write")
		},
	}
	cA := g1Committer(database.EditUnit{Actresses: act})
	require.ErrorContains(t, cA.Commit(ctx, &EditCommitPlan{Renames: []ActressRenamePlan{{ID: 11}}}), "load actress")
	require.ErrorContains(t, cA.Commit(ctx, &EditCommitPlan{Renames: []ActressRenamePlan{{ID: 14, FirstName: "new", LastName: "name"}}}), "persist actress name edit")
	require.ErrorContains(t, cA.Commit(ctx, &EditCommitPlan{Renames: []ActressRenamePlan{{ID: 21, FirstName: "same", LastName: "name", ThumbURL: "new", ThumbEdited: true}}}), "persist actress identity edit")
	require.NoError(t, cA.Commit(ctx, &EditCommitPlan{Renames: []ActressRenamePlan{{ID: 12}, {ID: 13, FirstName: "same", LastName: "name"}}}))

	ex4, ex5 := &models.Movie{ID: "M-4"}, &models.Movie{ID: "M-5"}
	movies := &stubMovieRepo{
		findByIDFn: func(_ context.Context, id string) (*models.Movie, error) {
			switch id {
			case "M-2":
				return nil, database.ErrNotFound
			case "M-3":
				return nil, errors.New("io read")
			case "M-4":
				return ex4, nil
			case "M-5":
				return ex5, nil
			default:
				t.Fatalf("unexpected FindByID(%s)", id)
				return nil, nil
			}
		},
		upsertFn: func(_ context.Context, m *models.Movie) (*models.Movie, error) {
			switch m.ID {
			case "M-1":
				return nil, errors.New("db down")
			case "M-4":
				assert.Same(t, ex4, m)
				return nil, errors.New("db down")
			case "M-5":
				assert.Equal(t, &models.Movie{ID: "M-5", Title: "changed"}, m)
				return &models.Movie{ID: "M-5", Title: "changed"}, nil
			default:
				t.Fatalf("unexpected Upsert(%s)", m.ID)
				return nil, nil
			}
		},
	}
	cM := g1Committer(database.EditUnit{Movies: movies})
	require.ErrorContains(t, cM.Commit(ctx, &EditCommitPlan{UpsertMovie: &models.Movie{ID: "M-1"}}), "persist movie update")
	require.NoError(t, cM.Commit(ctx, &EditCommitPlan{MutateMovieID: "M-2", MutateMovie: func(m *models.Movie) { m.Title = "x" }}))
	require.ErrorContains(t, cM.Commit(ctx, &EditCommitPlan{MutateMovieID: "M-3", MutateMovie: func(*models.Movie) {}}), "find movie M-3")
	require.ErrorContains(t, cM.Commit(ctx, &EditCommitPlan{MutateMovieID: "M-4", MutateMovie: func(m *models.Movie) { m.Title = "x" }}), "persist mutated movie")
	require.NoError(t, cM.Commit(ctx, &EditCommitPlan{MutateMovieID: "M-5", MutateMovie: func(m *models.Movie) { m.Title = "changed" }}))
	assert.Equal(t, "changed", ex5.Title)

	require.ErrorContains(t, c.Commit(ctx, &EditCommitPlan{EnvelopeFn: func() (*models.Job, error) { return nil, errors.New("encode wedged") }}), "encode envelope")
	jobs := &hookJobRepo{
		upsertFn: func(_ context.Context, j *models.Job) error {
			assert.Equal(t, &models.Job{}, j)
			return errors.New("db down")
		},
	}
	require.ErrorContains(t, g1Committer(database.EditUnit{Jobs: jobs}).Commit(ctx, &EditCommitPlan{EnvelopeFn: func() (*models.Job, error) { return &models.Job{}, nil }}), "persist job envelope")

	staleRepo := &g1StaleEnvelopeRepo{}
	pub = false
	require.ErrorIs(t, NewEditCommitter(&execTransactor{unit: database.EditUnit{Jobs: staleRepo}}, newKeyedMutexRegistry(), "p6", nil).Commit(ctx, &EditCommitPlan{
		EnvelopeFn: func() (*models.Job, error) { return &models.Job{ID: "p6", Status: models.JobStatusRunning}, nil },
		Publish:    func() error { pub = true; return nil },
	}), database.ErrStaleEnvelopeGeneration)
	assert.True(t, staleRepo.called && !pub)

	for _, tc := range []struct {
		st      models.JobStatus
		phase   string
		wantErr bool
	}{
		{models.JobStatusPending, "", true}, {models.JobStatusRunning, string(JobPhaseScrape), true},
		{models.JobStatusRunning, "", true}, {models.JobStatusRunning, string(JobPhaseApply), false},
		{models.JobStatusCancelled, string(JobPhaseScrape), true}, {models.JobStatusCompleted, "", false},
		{models.JobStatusFailed, "", false}, {models.JobStatusCancelled, "", false},
	} {
		assert.Equal(t, tc.wantErr, editAdmissionError("J", tc.st, tc.phase) != nil)
	}

	db := newActressEditTestDB(t)
	repos := db.Repositories()
	missing := &stubActressRepo{
		findByIDFn: func(_ context.Context, id uint) (*models.Actress, error) {
			assert.Equal(t, uint(9), id)
			return nil, nil
		},
	}
	_, ej := g1SeedActressJob(t, NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(missing)), &models.Movie{ID: "A-2", Actresses: []models.Actress{{ID: 9, FirstName: "G"}}})
	require.NoError(t, ej.UpdateMovie(ctx, "file1.mp4", &models.Movie{ID: "A-2", Actresses: []models.Actress{{ID: 9, FirstName: "G2"}}}))

	bad := &stubActressRepo{
		findByIDFn: func(_ context.Context, id uint) (*models.Actress, error) {
			assert.Equal(t, uint(1), id)
			return &models.Actress{ID: 1, FirstName: "Y", LastName: "H", ThumbURL: "old"}, nil
		},
		renameIdentityFieldsFn: func(_ context.Context, id uint, f, l, j, th string) error {
			assert.Equal(t, []any{uint(1), "Y2", "H", "", "new"}, []any{id, f, l, j, th})
			return errors.New("boom")
		},
	}
	_, ej2 := g1SeedActressJob(t, NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(bad)), &models.Movie{ID: "A-1", Actresses: []models.Actress{{ID: 1, FirstName: "Y", LastName: "H", ThumbURL: "old"}}})
	require.ErrorContains(t, ej2.UpdateMovie(ctx, "file1.mp4", &models.Movie{ID: "A-1", Actresses: []models.Actress{{ID: 1, FirstName: "Y2", LastName: "H", ThumbURL: "new", ThumbEdited: true}}}), "persist actress identity edit")

	seeded := seedNamedActress(t, repos.ActressRepo, "Yui", "", "波多野結衣")
	store := NewJobStore(repos.JobRepo, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(repos.ActressRepo), WithEditTransactor(db))
	job := seedOneMovie(t, store, "/v/a.mp4", "RN-001")
	orig := jobpersist.MarshalFn
	jobpersist.MarshalFn = func(any) ([]byte, error) { return nil, errors.New("forced") }
	err := job.posterEditor.UpdateMovieFamily(ctx, "RN-001", "", &models.Movie{ID: "RN-001", Title: "X", Actresses: []models.Actress{{ID: seeded.ID, FirstName: "Yui-Ed", JapaneseName: "波多野結衣"}}}, FamilySaveOptions{})
	jobpersist.MarshalFn = orig
	require.Error(t, err)
	got, _ := repos.ActressRepo.FindByID(ctx, seeded.ID)
	assert.Equal(t, "Yui", got.FirstName)
}

func TestJobStorePersistLockingAndDelete(t *testing.T) {
	ctx := context.Background()
	store := NewInMemoryJobStore()
	job := seedOneMovie(t, store, "/v/a.mp4", "AAA-002")
	pe := job.posterEditor
	require.ErrorIs(t, pe.UpdatePosterCrop("NOPE", "c.jpg", nil, false), ErrMovieFamilyEmpty)
	require.ErrorIs(t, pe.UpdatePosterFromURL(ctx, "NOPE", "p.jpg", "c.jpg"), ErrMovieFamilyEmpty)
	require.ErrorIs(t, pe.UpdateMovieFamily(ctx, "NOPE", "", &models.Movie{ID: "NOPE"}, FamilySaveOptions{}), ErrMovieFamilyEmpty)

	inLock, relLock, done, urlDone := make(chan struct{}), make(chan struct{}), make(chan error, 1), make(chan error, 1)
	go func() {
		done <- pe.WithMovieEditLock("AAA-002", func(m *LockedMovieOps) error {
			close(inLock)
			<-relLock
			return m.UpdateMovieFamily(ctx, &models.Movie{ID: "AAA-002", Title: "S", Poster: models.PosterState{PosterURL: "orig.jpg"}})
		})
	}()
	<-inLock
	go func() { urlDone <- pe.UpdatePosterFromURL(ctx, "AAA-002", "https://x/p.jpg", "https://x/c.jpg") }()
	g1BlockCheck(t, urlDone, 60*time.Millisecond)
	close(relLock)
	require.NoError(t, <-done)
	require.NoError(t, <-urlDone)
	res, _ := job.results.GetMovieResult("/v/a.mp4")
	assert.Equal(t, "https://x/p.jpg", res.Movie.Poster.PosterURL)

	db := newActressEditTestDB(t)
	repos := db.Repositories()
	stDB := NewJobStore(repos.JobRepo, nil, repos.MovieRepo, "", nil, nil, WithEditTransactor(db))
	jE := seedOneMovie(t, stDB, "/v/a.mp4", "AAA-003")
	orig := jobpersist.MarshalFn
	jobpersist.MarshalFn = func(any) ([]byte, error) { return nil, errors.New("marshal fail") }
	require.ErrorContains(t, stDB.PersistJob(jE), "encode job")
	jobpersist.MarshalFn = orig

	jPar := stDB.CreateJobBatch([]string{"/v/a.mp4", "/v/b.mp4"})
	jPar.results.UpdateFileResult("/v/a.mp4", g1MR("/v/a.mp4", "A-1"))
	jPar.results.UpdateFileResult("/v/b.mp4", g1MR("/v/b.mp4", "B-1"))
	jPar.Controller().SetJobStatus(models.JobStatusCompleted)
	require.NoError(t, stDB.PersistJobByID(jPar.ID.String()))
	var wg sync.WaitGroup
	var errCnt atomic.Int32
	runP := func(id, title string) {
		defer wg.Done()
		if err := jPar.posterEditor.UpdateMovieFamily(ctx, id, "", &models.Movie{ID: id, Title: title}, FamilySaveOptions{}); err != nil {
			errCnt.Add(1)
		}
	}
	for range 8 {
		wg.Add(2)
		go runP("A-1", "a-edit")
		go runP("B-1", "b-edit")
	}
	wg.Wait()
	require.Zero(t, errCnt.Load())
	row, _ := repos.JobRepo.FindByID(ctx, jPar.ID.String())
	assert.True(t, row != nil && len(row.Results) > 0)
	assert.Contains(t, row.Results, "a-edit")
	assert.Contains(t, row.Results, "b-edit")

	jDel := seedOneMovie(t, stDB, "/v/a.mp4", "AAA-004")
	require.NoError(t, stDB.PersistJobByID(jDel.ID.String()))
	envRel := stDB.envLocks.Acquire(jDel.ID.String())
	pDone, dDone := make(chan error, 1), make(chan error, 1)
	go func() { pDone <- stDB.PersistJobByID(jDel.ID.String()) }()
	go func() { dDone <- stDB.DeleteJob(jDel.ID.String()) }()
	g1BlockCheck(t, pDone, 50*time.Millisecond)
	g1BlockCheck(t, dDone, 10*time.Millisecond)
	envRel()
	require.NoError(t, <-dDone)
	pErr := <-pDone
	rowD, errD := repos.JobRepo.FindByID(ctx, jDel.ID.String())
	require.True(t, (pErr == nil || errors.Is(pErr, ErrJobGone)) && rowD == nil && (errD == nil || database.IsNotFound(errD)))
	assert.ErrorIs(t, stDB.PersistJobByID(jDel.ID.String()), ErrJobGone)

	enterUps, relUps := make(chan struct{}), make(chan struct{})
	gated := &g1GatedPersist{inner: &dbJobPersistence{jobRepo: repos.JobRepo}, enterUps: enterUps, release: relUps}
	stG := NewJobStore(repos.JobRepo, nil, repos.MovieRepo, "", nil, nil, WithPersistence(gated))
	jG := seedOneMovie(t, stG, "/v/r5.mp4", "REC-005")
	gated.armed.Store(true)
	p2, d2 := make(chan error, 1), make(chan error, 1)
	go func() { p2 <- stG.PersistJobByID(jG.ID.String()) }()
	<-enterUps
	go func() { d2 <- stG.DeleteJob(jG.ID.String()) }()
	g1BlockCheck(t, d2, 60*time.Millisecond)
	close(relUps)
	require.True(t, <-p2 == nil && <-d2 == nil)
	r2, _ := repos.JobRepo.FindByID(ctx, jG.ID.String())
	require.Nil(t, r2)

	jDrain := seedOneMovie(t, store, "/v/a.mp4", "AAA-005")
	inEdit, finEdit, eDone, delDone := make(chan struct{}), make(chan struct{}), make(chan error, 1), make(chan error, 1)
	go func() {
		_, rel, err := store.AcquireEditAccess(jDrain.ID.String())
		if err != nil {
			eDone <- err
			return
		}
		defer rel()
		close(inEdit)
		<-finEdit
		eDone <- jDrain.posterEditor.UpdateMovieFamily(ctx, "AAA-005", "", &models.Movie{ID: "AAA-005", Title: "ed"}, FamilySaveOptions{})
	}()
	<-inEdit
	go func() { delDone <- store.DeleteJob(jDrain.ID.String()) }()
	g1BlockCheck(t, delDone, 60*time.Millisecond)
	close(finEdit)
	require.True(t, <-eDone == nil && <-delDone == nil)
	_, ok := store.GetJob(jDrain.ID.String())
	assert.False(t, ok)

	jRun := seedOneMovie(t, store, "/v/r2.mp4", "REC-002")
	jRun.Controller().SetJobStatus(models.JobStatusRunning)
	hold, err := jRun.admission.AdmitShared()
	require.NoError(t, err)
	defer hold()
	fastDone := make(chan error, 1)
	go func() { fastDone <- store.DeleteJob(jRun.ID.String()) }()
	require.ErrorContains(t, <-fastDone, "cannot delete running job")

	stFail := NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil)
	stFail.persistence = g1FailDeletePersist{}
	jFail := seedOneMovie(t, stFail, "/v/a.mp4", "AAA-006")
	require.ErrorContains(t, stFail.DeleteJob(jFail.ID.String()), "database deletion failed")
	ej, rel, err := stFail.AcquireEditAccess(jFail.ID.String())
	require.NoError(t, err)
	defer rel()
	require.NoError(t, ej.UpdateMovieFamily(ctx, "AAA-006", "", &models.Movie{ID: "AAA-006", Title: "ok"}, FamilySaveOptions{}))
}

func TestExcludeFamilyAndAllExcludedTerminal(t *testing.T) {
	ctx := context.Background()
	job := newBatchJob([]string{"/f/a.mp4", "/f/b.mp4"})
	seedFamilyResult(job.results, "/f/a.mp4", "r1", "EJ-1", "")
	seedFamilyResult(job.results, "/f/b.mp4", "r2", "EJ-1", "")
	require.NoError(t, job.ExcludeMovieFamily(ctx, "EJ-1"))
	assert.True(t, job.results.IsAllExcluded())
	require.NoError(t, job.WithMovieEditLock("EJ-1", func(m *LockedMovieOps) error { assert.Equal(t, "EJ-1", m.MovieID()); return nil }))

	mkEx := func(env *posterEditEnv) (resultstore.Store, *JobLifecycle, *LockedMovieOps) {
		s := resultstore.New(1, []string{"/f/a.mp4"})
		seedFamilyResult(s, "/f/a.mp4", "r", "FC", "")
		lc := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}
		env.lifecycle = lc
		pe := NewPosterEditor(s, nil)
		pe.attachEnv(env)
		return s, lc, &LockedMovieOps{pe: pe, movieID: "FC"}
	}
	_, lc1, m1 := mkEx(&posterEditEnv{persistFn: func() error { return nil }})
	require.NoError(t, m1.ExcludeFamily(ctx))
	assert.Equal(t, models.JobStatusCancelled, lc1.GetJobStatus())

	s2 := resultstore.New(2, []string{"/f/a.mp4", "/f/b.mp4"})
	seedFamilyResult(s2, "/f/a.mp4", "ra", "FAM-A", "")
	seedFamilyResult(s2, "/f/b.mp4", "rb", "FAM-B", "")
	var capEx map[string]bool
	pe2 := NewPosterEditor(s2, nil)
	pe2.attachEnv(&posterEditEnv{
		committer: NewEditCommitter(g1RacingMarkTx{store: s2}, newKeyedMutexRegistry(), "JX", newKeyedMutexRegistry()),
		envelope: func(_ map[string]*resultstore.MovieResult, _ map[string]*resultstore.ProvenanceData, ex map[string]bool) (*models.Job, error) {
			capEx = ex
			return nil, nil
		},
		lifecycle: &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})},
	})
	require.NoError(t, (&LockedMovieOps{pe: pe2, movieID: "FAM-A"}).ExcludeFamily(ctx))
	assert.True(t, capEx["/f/a.mp4"] && capEx["/f/b.mp4"])

	nilEnv := func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
		return nil, nil
	}
	_, lc3, m3 := mkEx(&posterEditEnv{committer: NewEditCommitter(&okTransactor{}, newKeyedMutexRegistry(), "JM", newKeyedMutexRegistry()), envelope: nilEnv})
	require.NoError(t, m3.ExcludeFamily(ctx))
	assert.True(t, lc3.GetJobStatus() == models.JobStatusCancelled && lc3.CompletedAt != nil)
	<-lc3.Done()

	_, lc4, m4 := mkEx(&posterEditEnv{committer: NewEditCommitter(failTransactor{err: errors.New("tx wedged")}, newKeyedMutexRegistry(), "JT", newKeyedMutexRegistry()), envelope: nilEnv})
	require.ErrorContains(t, m4.ExcludeFamily(ctx), "tx wedged")
	assert.Equal(t, models.JobStatusRunning, lc4.GetJobStatus())

	var persisted *models.Job
	jobs := &hookJobRepo{
		upsertFn: func(_ context.Context, j *models.Job) error {
			persisted = j
			return nil
		},
	}
	var liveAtEncode models.JobStatus
	var lc5 *JobLifecycle
	_, lc5, m5 := mkEx(&posterEditEnv{
		committer: NewEditCommitter(&execTransactor{unit: database.EditUnit{Jobs: jobs}}, newKeyedMutexRegistry(), "JCC", newKeyedMutexRegistry()),
		envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
			liveAtEncode = lc5.GetJobStatus()
			return &models.Job{Status: liveAtEncode}, nil
		},
	})
	require.NoError(t, m5.ExcludeFamily(ctx))
	assert.True(t, persisted != nil && persisted.Status == models.JobStatusCancelled && liveAtEncode == models.JobStatusRunning && lc5.GetJobStatus() == models.JobStatusCancelled)

	mkP := func(st models.JobStatus, fps ...string) (*JobLifecycle, resultstore.Store) {
		s := resultstore.New(1, []string{"/f/a.mp4"})
		for _, fp := range fps {
			seedFamilyResult(s, fp, "r-"+fp, "PM", "")
		}
		return &JobLifecycle{Status: st, done: make(chan struct{})}, s
	}
	ex := map[string]bool{"/f/a.mp4": true}
	l0, t0 := mkP(models.JobStatusRunning)
	l1, t1 := mkP(models.JobStatusRunning, "/f/a.mp4")
	l2, t2 := mkP(models.JobStatusPending, "/f/a.mp4")
	l3, t3 := mkP(models.JobStatusRunning, "/f/a.mp4", "/f/b.mp4")
	l4, t4 := mkP(models.JobStatusCompleted, "/f/a.mp4")
	assert.False(t, allExcludedTerminal(l0, ex, t0) || allExcludedTerminal(l3, ex, t3) || allExcludedTerminal(l4, ex, t4) || allExcludedTerminal(nil, ex, t1))
	assert.True(t, allExcludedTerminal(l1, ex, t1) && allExcludedTerminal(l2, ex, t2))
}
