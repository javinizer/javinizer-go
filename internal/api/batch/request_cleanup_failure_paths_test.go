package batch

import (
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func TestCleanupJobTempPostersInvalidIDAndRemovalFailure(t *testing.T) {
	base := afero.NewMemMapFs()
	const root = "/temporary"
	require.NoError(t, base.MkdirAll(root, 0700))
	sentinel := filepath.Join(root, "keep.txt")
	require.NoError(t, afero.WriteFile(base, sentinel, []byte("preserve"), 0600))
	cleanupJobTempPosters(base, "../..", root)
	data, err := afero.ReadFile(base, sentinel)
	require.NoError(t, err)
	require.Equal(t, "preserve", string(data))
	const id = "12345678-1234-1234-1234-123456789012"
	poster := filepath.Join(root, "posters", id, "poster.jpg")
	require.NoError(t, base.MkdirAll(filepath.Dir(poster), 0700))
	require.NoError(t, afero.WriteFile(base, poster, []byte("poster"), 0600))
	cleanupJobTempPosters(afero.NewReadOnlyFs(base), id, root)
	data, err = afero.ReadFile(base, poster)
	require.NoError(t, err)
	require.Equal(t, "poster", string(data))
}
