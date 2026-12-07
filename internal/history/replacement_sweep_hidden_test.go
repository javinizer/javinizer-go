package history

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReplacementSweeper_HiddenAndLegacyDLBakDestinations(t *testing.T) {
	assert.Equal(t, "poster.jpg", destinationBaseFromBackupName(".jvz.poster.jpg.dlbak.0123456789abcdef.1"))
	assert.Equal(t, ".hidden.jpg", destinationBaseFromBackupName(".jvz..hidden.jpg.dlbak.0123456789abcdef.1"))
	assert.Equal(t, "poster.jpg", destinationBaseFromBackupName("poster.jpg.dlbak.0123456789abcdef"))
	assert.Equal(t, ".hidden.jpg", destinationBaseFromBackupName(".hidden.jpg.dlbak.0123456789abcdef"))

	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "movie")
	require.NoError(t, fs.MkdirAll(dir, 0o755))

	dest := filepath.Join(dir, "poster.jpg")
	backup := fsutil.HiddenSiblingPath(dest, ".dlbak."+p3HexA+".1")
	writeSweepFile(t, fs, backup, "original-poster", time.Hour)
	journalRow(t, repo, "job-hidden-sweep", "HID-001", dest, backup, 1, models.RevertStatusApplied)

	healed, err := NewReplacementSweeper(fs, repo).SweepDestinations(ctx, []string{dest})
	require.NoError(t, err)
	assert.Equal(t, 1, healed)

	got, err := afero.ReadFile(fs, dest)
	require.NoError(t, err)
	assert.Equal(t, "original-poster", string(got))
	_, err = fs.Stat(backup)
	assert.Error(t, err)
}
