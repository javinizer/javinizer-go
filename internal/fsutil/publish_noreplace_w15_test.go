package fsutil

import (
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func TestPublishNoReplaceW15_OsFsOccupiedDestinationCollides(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	staged := filepath.Join(dir, "staged.tmp")
	dst := filepath.Join(dir, "poster.jpg")
	require.NoError(t, afero.WriteFile(fs, staged, []byte("staged"), 0o644))
	require.NoError(t, afero.WriteFile(fs, dst, []byte("racer-bytes"), 0o644))

	err := PublishNoReplace(fs, staged, dst)
	require.ErrorIs(t, err, ErrPublishCollision)

	got, readErr := afero.ReadFile(fs, dst)
	require.NoError(t, readErr)
	require.Equal(t, "racer-bytes", string(got))
	kept, readErr := afero.ReadFile(fs, staged)
	require.NoError(t, readErr)
	require.Equal(t, "staged", string(kept))
}

func TestPublishNoReplaceW15_OsFsMissingSourceIsNotACollision(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	err := PublishNoReplace(fs, filepath.Join(dir, "never-staged.tmp"), filepath.Join(dir, "poster.jpg"))
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrPublishCollision)
}
