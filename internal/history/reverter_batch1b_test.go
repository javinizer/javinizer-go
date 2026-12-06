package history

import (
	"context"
	"testing"

	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestRevertScrape_UnknownMovieUnwrapsToErrNoOperationsFound(t *testing.T) {
	repo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
	repo.On("FindByBatchJobID", mock.Anything, "batch-1").Return([]models.BatchFileOperation{
		{ID: 1, BatchJobID: "batch-1", MovieID: "ABC-001", RevertStatus: models.RevertStatusApplied},
	}, nil).Once()

	r := &Reverter{batchFileOpRepo: repo}
	res, err := r.RevertScrape(context.Background(), "batch-1", "UNKNOWN-999")
	require.Nil(t, res)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrNoOperationsFound)
	assert.EqualError(t, err, "no processable operations found for movie UNKNOWN-999 in batch batch-1")
}
