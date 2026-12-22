package history

import (
	"context"
	"errors"
	"testing"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type dedupNoopBatchOpRepo struct {
	database.BatchFileOperationRepositoryInterface
}

func (dedupNoopBatchOpRepo) UpdateRevertStatus(context.Context, uint, models.RevertStatusEnum) error {
	return nil
}

func TestDedupHelpers_RestoreNFOCanonicalizeFallback(t *testing.T) {
	orig := canonicalizeNFOPathFunc
	canonicalizeNFOPathFunc = func(string) (string, error) {
		return "", errors.New("canonicalize failed")
	}
	t.Cleanup(func() { canonicalizeNFOPathFunc = orig })

	fs := afero.NewMemMapFs()
	op := &models.BatchFileOperation{
		ID:           1,
		MovieID:      "ABC-123",
		OriginalPath: "rel/dir/ABC-123.mp4",
		NFOSnapshot:  "<movie/>",
	}

	warn, res := restoreNFOSoftFailure(fs, op, "rel/dir/ABC-123.nfo")
	assert.Empty(t, warn)
	assert.Nil(t, res)
	data, err := afero.ReadFile(fs, "rel/dir/ABC-123.nfo")
	require.NoError(t, err)
	assert.Equal(t, "<movie/>", string(data))

	warnHard, resHard := restoreNFOHardFailure(context.Background(), fs, dedupNoopBatchOpRepo{}, op, "rel/dir/ABC-123.nfo")
	assert.Empty(t, warnHard)
	require.NotNil(t, resHard)
	assert.Equal(t, models.RevertReasonNFORestoreFailed, resHard.Reason)
}
