package history

import (
	"context"
	"errors"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
)

// PersistRevertedStatus persists a job's reverted status, retrying on
// ErrStaleEnvelopeGeneration when concurrent envelope commits advance the row.
func PersistRevertedStatus(ctx context.Context, repo database.JobRepositoryInterface, job *models.Job) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := repo.Update(ctx, job); err == nil {
			return nil
		} else if !errors.Is(err, database.ErrStaleEnvelopeGeneration) {
			return err
		}

		latest, err := repo.FindByID(ctx, job.ID)
		if err != nil {
			return err
		}
		if latest == nil {
			return database.ErrNotFound
		}
		latest.Status = job.Status
		latest.RevertedAt = job.RevertedAt
		*job = *latest
	}
}

// MarkJobReverted transitions job to JobStatusReverted with a current timestamp
// and persists it via PersistRevertedStatus.
func MarkJobReverted(ctx context.Context, repo database.JobRepositoryInterface, job *models.Job) error {
	now := time.Now()
	job.Status = models.JobStatusReverted
	job.RevertedAt = &now
	return PersistRevertedStatus(ctx, repo, job)
}

// HasPendingRevertOperations reports whether any operations for batchJobID
// remain in applied or failed revert status.
func HasPendingRevertOperations(ctx context.Context, repo database.BatchFileOperationRepositoryInterface, batchJobID string) (bool, error) {
	appliedCount, err := repo.CountByBatchJobIDAndRevertStatus(ctx, batchJobID, models.RevertStatusApplied)
	if err != nil {
		return false, err
	}
	failedCount, err := repo.CountByBatchJobIDAndRevertStatus(ctx, batchJobID, models.RevertStatusFailed)
	if err != nil {
		return false, err
	}
	return appliedCount > 0 || failedCount > 0, nil
}
