package history

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
)

type stubRevertJobRepo struct {
	database.JobRepositoryInterface
	latest           *models.Job
	firstErr         error
	findErr          error
	secondErr        error
	staleUpdateCount int
	returnNil        bool
	cancelOnFind     context.CancelFunc
	updateCalls      int
}

func (r *stubRevertJobRepo) Update(_ context.Context, job *models.Job) error {
	r.updateCalls++
	if r.staleUpdateCount > 0 {
		r.staleUpdateCount--
		return database.ErrStaleEnvelopeGeneration
	}
	switch r.updateCalls {
	case 1:
		if r.firstErr != nil {
			return r.firstErr
		}
	case 2:
		if r.secondErr != nil {
			return r.secondErr
		}
	}
	if r.latest != nil {
		*r.latest = *job
	}
	return nil
}

func (r *stubRevertJobRepo) FindByID(_ context.Context, _ string) (*models.Job, error) {
	if r.cancelOnFind != nil {
		r.cancelOnFind()
		r.cancelOnFind = nil
	}
	if r.findErr != nil {
		return nil, r.findErr
	}
	if r.returnNil || r.latest == nil {
		return nil, nil
	}
	latest := *r.latest
	return &latest, nil
}

type stubRevertOpCountRepo struct {
	database.BatchFileOperationRepositoryInterface
	appliedCount int64
	appliedErr   error
	failedCount  int64
	failedErr    error
}

func (r *stubRevertOpCountRepo) CountByBatchJobIDAndRevertStatus(_ context.Context, _ string, status models.RevertStatusEnum) (int64, error) {
	switch status {
	case models.RevertStatusApplied:
		return r.appliedCount, r.appliedErr
	case models.RevertStatusFailed:
		return r.failedCount, r.failedErr
	default:
		return 0, nil
	}
}

func TestPersistRevertedStatusRetriesStaleGeneration(t *testing.T) {
	revertedAt := time.Now().UTC()
	repo := &stubRevertJobRepo{
		firstErr: database.ErrStaleEnvelopeGeneration,
		latest: &models.Job{
			ID:                 "revert-retry",
			Status:             models.JobStatusOrganized,
			EnvelopeGeneration: 7,
		},
	}
	job := &models.Job{ID: "revert-retry", Status: models.JobStatusReverted, RevertedAt: &revertedAt, EnvelopeGeneration: 6}

	require.NoError(t, PersistRevertedStatus(context.Background(), repo, job))
	require.Equal(t, 2, repo.updateCalls)
	require.Equal(t, models.JobStatusReverted, job.Status)
	require.Equal(t, uint64(7), job.EnvelopeGeneration)
	require.Equal(t, &revertedAt, repo.latest.RevertedAt)
}

func TestPersistRevertedStatusRetriesRepeatedStaleGenerations(t *testing.T) {
	repo := &stubRevertJobRepo{
		staleUpdateCount: 2,
		latest: &models.Job{
			ID:                 "revert-repeated-stale",
			Status:             models.JobStatusOrganized,
			EnvelopeGeneration: 9,
		},
	}
	job := &models.Job{ID: "revert-repeated-stale", Status: models.JobStatusReverted, EnvelopeGeneration: 7}

	require.NoError(t, PersistRevertedStatus(context.Background(), repo, job))
	require.Equal(t, 3, repo.updateCalls)
	require.Equal(t, models.JobStatusReverted, job.Status)
	require.Equal(t, uint64(9), job.EnvelopeGeneration)
}

func TestPersistRevertedStatusStopsWhenContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	repo := &stubRevertJobRepo{
		firstErr:     database.ErrStaleEnvelopeGeneration,
		latest:       &models.Job{ID: "revert-context", EnvelopeGeneration: 3},
		cancelOnFind: cancel,
	}

	err := PersistRevertedStatus(ctx, repo, &models.Job{ID: "revert-context", Status: models.JobStatusReverted})
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, repo.updateCalls)
}

func TestPersistRevertedStatusBranches(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		repo := &stubRevertJobRepo{}
		require.NoError(t, PersistRevertedStatus(context.Background(), repo, &models.Job{ID: "success"}))
		require.Equal(t, 1, repo.updateCalls)
	})
	t.Run("non-stale failure", func(t *testing.T) {
		errWant := errors.New("write failed")
		repo := &stubRevertJobRepo{firstErr: errWant}
		require.ErrorIs(t, PersistRevertedStatus(context.Background(), repo, &models.Job{ID: "error"}), errWant)
		require.Equal(t, 1, repo.updateCalls)
	})
	t.Run("reload failure", func(t *testing.T) {
		errWant := errors.New("reload failed")
		repo := &stubRevertJobRepo{firstErr: database.ErrStaleEnvelopeGeneration, findErr: errWant}
		require.ErrorIs(t, PersistRevertedStatus(context.Background(), repo, &models.Job{ID: "reload-error"}), errWant)
	})
	t.Run("missing reload", func(t *testing.T) {
		repo := &stubRevertJobRepo{firstErr: database.ErrStaleEnvelopeGeneration, returnNil: true}
		require.ErrorIs(t, PersistRevertedStatus(context.Background(), repo, &models.Job{ID: "missing"}), database.ErrNotFound)
	})
	t.Run("retry failure", func(t *testing.T) {
		errWant := errors.New("retry failed")
		repo := &stubRevertJobRepo{
			firstErr:  database.ErrStaleEnvelopeGeneration,
			secondErr: errWant,
			latest:    &models.Job{ID: "retry-error", EnvelopeGeneration: 2},
		}
		require.ErrorIs(t, PersistRevertedStatus(context.Background(), repo, &models.Job{ID: "retry-error", EnvelopeGeneration: 1}), errWant)
		require.Equal(t, 2, repo.updateCalls)
	})
}

func TestMarkJobReverted(t *testing.T) {
	repo := &stubRevertJobRepo{latest: &models.Job{ID: "job-1", Status: models.JobStatusOrganized}}
	job := &models.Job{ID: "job-1", Status: models.JobStatusOrganized}

	require.NoError(t, MarkJobReverted(context.Background(), repo, job))
	assert.Equal(t, models.JobStatusReverted, job.Status)
	require.NotNil(t, job.RevertedAt)
	assert.Equal(t, models.JobStatusReverted, repo.latest.Status)
	assert.Equal(t, job.RevertedAt, repo.latest.RevertedAt)
}

func TestHasPendingRevertOperations(t *testing.T) {
	ctx := context.Background()

	t.Run("none pending", func(t *testing.T) {
		has, err := HasPendingRevertOperations(ctx, &stubRevertOpCountRepo{}, "job-1")
		require.NoError(t, err)
		assert.False(t, has)
	})
	t.Run("applied pending", func(t *testing.T) {
		has, err := HasPendingRevertOperations(ctx, &stubRevertOpCountRepo{appliedCount: 1}, "job-1")
		require.NoError(t, err)
		assert.True(t, has)
	})
	t.Run("failed pending", func(t *testing.T) {
		has, err := HasPendingRevertOperations(ctx, &stubRevertOpCountRepo{failedCount: 2}, "job-1")
		require.NoError(t, err)
		assert.True(t, has)
	})
	t.Run("applied count error", func(t *testing.T) {
		wantErr := errors.New("applied count failed")
		_, err := HasPendingRevertOperations(ctx, &stubRevertOpCountRepo{appliedErr: wantErr}, "job-1")
		require.ErrorIs(t, err, wantErr)
	})
	t.Run("failed count error", func(t *testing.T) {
		wantErr := errors.New("failed count failed")
		_, err := HasPendingRevertOperations(ctx, &stubRevertOpCountRepo{failedErr: wantErr}, "job-1")
		require.ErrorIs(t, err, wantErr)
	})
}
