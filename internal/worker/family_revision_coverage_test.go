package worker

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFamilyRevisionSnapshotNilAccessor(t *testing.T) {
	require.Nil(t, (*movieFamily)(nil).Snapshot("ANY-1"))
	require.Nil(t, newMovieFamily(nil, nil, nil, "", "").Snapshot("ANY-1"))
}
