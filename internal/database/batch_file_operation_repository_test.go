package database

import (
	"context"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBatchFileOperationRepository_BasicQueries(t *testing.T) {
	ctx := context.TODO()
	db := openTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	ops := []*models.BatchFileOperation{
		{BatchJobID: "batch-1", MovieID: "ABC-010", OriginalPath: "/orig/1.mp4", NewPath: "/new/1.mp4", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied},
		{BatchJobID: "batch-1", MovieID: "ABC-011", OriginalPath: "/orig/2.mp4", NewPath: "/new/2.mp4", OperationType: models.OperationTypeCopy, RevertStatus: models.RevertStatusApplied},
		{BatchJobID: "batch-1", MovieID: "ABC-012", OriginalPath: "/orig/3.mp4", NewPath: "/new/3.mp4", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusReverted},
	}
	require.NoError(t, repo.CreateBatch(ctx, ops))
	assert.NotZero(t, ops[0].ID)
	all, err := repo.FindByBatchJobID(ctx, "batch-1")
	require.NoError(t, err)
	assert.Len(t, all, 3)
	applied, err := repo.FindByBatchJobIDAndRevertStatus(ctx, "batch-1", models.RevertStatusApplied)
	require.NoError(t, err)
	assert.Len(t, applied, 2)
	reverted, err := repo.FindByBatchJobIDAndRevertStatus(ctx, "batch-1", models.RevertStatusReverted)
	require.NoError(t, err)
	assert.Len(t, reverted, 1)
	failed, err := repo.FindByBatchJobIDAndRevertStatus(ctx, "batch-1", models.RevertStatusFailed)
	require.NoError(t, err)
	assert.Empty(t, failed)
	cnt, err := repo.CountByBatchJobID(ctx, "batch-1")
	require.NoError(t, err)
	assert.Equal(t, int64(3), cnt)
	cnt, err = repo.CountByBatchJobID(ctx, "nonexistent-batch")
	require.NoError(t, err)
	assert.Zero(t, cnt)
	cnt, err = repo.CountByBatchJobIDAndRevertStatus(ctx, "batch-1", models.RevertStatusApplied)
	require.NoError(t, err)
	assert.Equal(t, int64(2), cnt)
	cnt, err = repo.CountByBatchJobIDAndRevertStatus(ctx, "batch-1", models.RevertStatusReverted)
	require.NoError(t, err)
	assert.Equal(t, int64(1), cnt)
	histRepo := NewHistoryRepository(db)
	require.NoError(t, histRepo.Create(ctx, &models.History{MovieID: "NO-BATCH", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess}))
	histRes, err := histRepo.FindByBatchJobID(ctx, "nonexistent-batch-999")
	require.NoError(t, err)
	assert.Empty(t, histRes)
}
