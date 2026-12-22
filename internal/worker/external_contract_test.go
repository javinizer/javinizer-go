package worker_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

type g1UnusedWF struct{ workflow.WorkflowInterface }
type g1ScrapeWF struct{ workflow.WorkflowInterface }

func (*g1ScrapeWF) Scrape(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	return &scrape.ScrapeResult{Movie: &models.Movie{ID: "LIFECYCLE-001", Title: "retained metadata"}}, nil, nil
}

type g1PanicHistory struct {
	database.HistoryRepositoryInterface
	calls atomic.Int32
}

func (r *g1PanicHistory) Create(context.Context, *models.History) error {
	r.calls.Add(1)
	panic("history panic")
}

type g1FailedMovieRepo struct {
	database.MovieRepositoryInterface
}

func (*g1FailedMovieRepo) UpsertWithTranslations(context.Context, *models.Movie, []models.GenreTranslationData, []models.ActressTranslationData) (*models.Movie, error) {
	return nil, errors.New("movie write refused")
}

func g1WaitAndClosed(t *testing.T, job worker.ControlledJob, sub worker.JobEventSubscriber) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- job.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("wait timed out")
	}
	for {
		select {
		case _, ok := <-sub.Events():
			if !ok {
				return err
			}
		default:
			t.Fatal("event stream not closed")
		}
	}
}

func TestDeletePollAndScrapeLifecycleContracts(t *testing.T) {
	mkJob := func() (*worker.JobStore, worker.BatchJobInterface) {
		s := worker.NewInMemoryJobStore()
		j := s.CreateJob([]string{"movie.mp4"})
		j.SetJobStatus(models.JobStatusCompleted)
		return s, j
	}

	synctest.Test(t, func(t *testing.T) {
		store, job := mkJob()
		_, rel, err := store.AcquireEditAccess(job.GetID())
		require.NoError(t, err)
		deleted, admitted := make(chan error, 1), make(chan error, 1)
		go func() { deleted <- store.DeleteJob(job.GetID()) }()
		synctest.Wait()
		require.Empty(t, deleted)
		go func() {
			_, r, e := store.AcquireEditAccess(job.GetID())
			if r != nil {
				r()
			}
			admitted <- e
		}()
		synctest.Wait()
		require.Empty(t, admitted)
		rel()
		require.NoError(t, <-deleted)
		require.ErrorIs(t, <-admitted, worker.ErrJobGone)
		require.True(t, store.JobGone(job.GetID()))
		require.ErrorIs(t, store.PersistJobByID(job.GetID()), worker.ErrJobGone)
		require.ErrorIs(t, store.DeleteJob(job.GetID()), worker.ErrJobGone)
	})

	synctest.Test(t, func(t *testing.T) {
		store, job := mkJob()
		job.SetWorkflow(&g1UnusedWF{})
		_, rel, err := store.AcquireEditAccess(job.GetID())
		require.NoError(t, err)
		deleted, started := make(chan error, 1), make(chan error, 1)
		go func() { deleted <- store.DeleteJob(job.GetID()) }()
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		go func() { started <- job.StartApply(ctx, worker.ApplyPhaseConfig{}) }()
		synctest.Wait()
		require.EqualError(t, <-deleted, "cannot delete running job")
		cancel()
		require.NoError(t, <-started)
		require.ErrorContains(t, job.Wait(), "cancelled")
		_, r2, err := store.AcquireEditAccess(job.GetID())
		require.NoError(t, err)
		r2()
		rel()
		require.NoError(t, store.DeleteJob(job.GetID()))
		require.True(t, store.JobGone(job.GetID()))
	})

	h := &g1PanicHistory{}
	j1 := worker.NewInMemoryJobStore().CreateJob([]string{"m.mp4"}, &worker.JobConfig{BatchJobDeps: worker.BatchJobDeps{WF: &g1ScrapeWF{}, BatchCfg: worker.BatchJobConfig{MaxWorkers: 1}, HistoryRepo: h}})
	s1 := j1.Subscribe()
	defer s1.Close()
	require.NoError(t, j1.StartScrape(t.Context(), []string{"m.mp4"}, worker.ScrapePhaseConfig{}))
	require.ErrorContains(t, g1WaitAndClosed(t, j1, s1), "failed")
	require.True(t, h.calls.Load() == 1 && j1.GetCurrentPhase() == "")
	r1, _ := j1.GetMovieResult("m.mp4")
	require.Equal(t, "retained metadata", r1.Movie.Title)
	late := j1.Subscribe()
	defer late.Close()
	require.ErrorContains(t, g1WaitAndClosed(t, j1, late), "failed")
	require.Error(t, j1.StartApply(t.Context(), worker.ApplyPhaseConfig{}))

	j2 := worker.NewInMemoryJobStore().CreateJob([]string{"m.mp4"}, &worker.JobConfig{BatchJobDeps: worker.BatchJobDeps{WF: &g1ScrapeWF{}, BatchCfg: worker.BatchJobConfig{MaxWorkers: 1}, MovieRepo: &g1FailedMovieRepo{}}})
	s2 := j2.Subscribe()
	defer s2.Close()
	var cb atomic.Int32
	require.NoError(t, j2.StartScrape(t.Context(), []string{"m.mp4"}, worker.ScrapePhaseConfig{OnFileScrapeFailed: func(string, string, string) { cb.Add(1); panic("cb panic") }}))
	require.NoError(t, g1WaitAndClosed(t, j2, s2))
	r2, _ := j2.GetMovieResult("m.mp4")
	require.True(t, cb.Load() == 2 && j2.GetJobStatus() == models.JobStatusCompleted && r2.Status == models.JobStatusFailed && r2.Movie.Title == "retained metadata")
	require.Contains(t, r2.Error, "persist panic: cb panic")
	require.NoError(t, j2.Wait())
}
