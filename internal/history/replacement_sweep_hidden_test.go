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

func TestReplacementSweeper_LegacyDestinationWithHiddenPrefixDisambiguatedByJournal(t *testing.T) {
	ctx := context.Background()

	t.Run("SweepDestinations preserves legacy .jvz destination and skips unrelated dest", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		repo := newP3OpRepo()
		dir := filepath.Join(t.TempDir(), "legacy")
		require.NoError(t, fs.MkdirAll(dir, 0o755))

		legacyDest := filepath.Join(dir, ".jvz.poster.jpg")
		unrelatedDest := filepath.Join(dir, "poster.jpg")
		legacyBackup := legacyDest + ".dlbak." + p3HexA + ".1"
		writeSweepFile(t, fs, legacyBackup, "legacy-jvz-bytes", time.Hour)
		journalRow(t, repo, "job-legacy-jvz", "LEG-001", legacyDest, legacyBackup, 1, models.RevertStatusApplied)

		sweeper := NewReplacementSweeper(fs, repo)

		healed, err := sweeper.SweepDestinations(ctx, []string{unrelatedDest})
		require.NoError(t, err)
		assert.Equal(t, 0, healed)
		_, err = fs.Stat(unrelatedDest)
		assert.Error(t, err, "must not restore legacy .jvz backup onto stripped filename")
		_, err = fs.Stat(legacyBackup)
		assert.NoError(t, err, "legacy backup must remain untouched when targeting unrelated dest")

		healed, err = sweeper.SweepDestinations(ctx, []string{legacyDest})
		require.NoError(t, err)
		assert.Equal(t, 1, healed)

		got, err := afero.ReadFile(fs, legacyDest)
		require.NoError(t, err)
		assert.Equal(t, "legacy-jvz-bytes", string(got))
		_, err = fs.Stat(unrelatedDest)
		assert.Error(t, err)
		_, err = fs.Stat(legacyBackup)
		assert.Error(t, err)
	})

	t.Run("Sweep restores legacy .jvz destination to its journaled filename", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		repo := newP3OpRepo()
		dir := filepath.Join(t.TempDir(), "legacy-full")
		require.NoError(t, fs.MkdirAll(dir, 0o755))

		legacyDest := filepath.Join(dir, ".jvz.poster.jpg")
		unrelatedDest := filepath.Join(dir, "poster.jpg")
		legacyBackup := legacyDest + ".dlbak." + p3HexA + ".2"
		writeSweepFile(t, fs, legacyBackup, "legacy-full-bytes", time.Hour)
		journalRow(t, repo, "job-legacy-full", "LEG-002", legacyDest, legacyBackup, 1, models.RevertStatusApplied)

		healed, err := NewReplacementSweeper(fs, repo).Sweep(ctx)
		require.NoError(t, err)
		assert.Equal(t, 1, healed)

		got, err := afero.ReadFile(fs, legacyDest)
		require.NoError(t, err)
		assert.Equal(t, "legacy-full-bytes", string(got))
		_, err = fs.Stat(unrelatedDest)
		assert.Error(t, err)
		_, err = fs.Stat(legacyBackup)
		assert.Error(t, err)
	})
}
