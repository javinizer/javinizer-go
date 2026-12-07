package batch

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// brokenFS selectively fails one syscall class for matching paths/predicates.
type brokenFS struct {
	afero.Fs
	failOpen     func(string) bool
	failStat     func(string) bool
	failRemove   func(string) bool
	failOpenFile func(string) bool
	failMkdirAll func(string) bool
	failRenameAt map[int]bool
	renameCalls  int
}

func (b *brokenFS) MkdirAll(n string, perm os.FileMode) error {
	if b.failMkdirAll != nil && b.failMkdirAll(n) {
		return errors.New("mkdir wedged")
	}
	return b.Fs.MkdirAll(n, perm)
}

func (b *brokenFS) Open(n string) (afero.File, error) {
	if b.failOpen != nil && b.failOpen(n) {
		return nil, errors.New("open wedged")
	}
	return b.Fs.Open(n)
}

func (b *brokenFS) OpenFile(n string, flag int, perm os.FileMode) (afero.File, error) {
	if b.failOpenFile != nil && b.failOpenFile(n) {
		return nil, errors.New("openfile wedged")
	}
	return b.Fs.OpenFile(n, flag, perm)
}

func (b *brokenFS) Stat(n string) (os.FileInfo, error) {
	if b.failStat != nil && b.failStat(n) {
		return nil, errors.New("stat wedged")
	}
	return b.Fs.Stat(n)
}

func (b *brokenFS) Remove(n string) error {
	if b.failRemove != nil && b.failRemove(n) {
		return errors.New("remove wedged")
	}
	return b.Fs.Remove(n)
}

func (b *brokenFS) Rename(o, n string) error {
	b.renameCalls++
	if b.failRenameAt[b.renameCalls] {
		return errors.New("rename wedged")
	}
	return b.Fs.Rename(o, n)
}

func seedPosterPair(t *testing.T, fs afero.Fs, dir, id string) {
	t.Helper()
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, id+"-full.jpg"), []byte("full-bytes"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, id+".jpg"), []byte("crop-bytes"), 0o644))
}

func TestResolvePosterIDArms(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	store.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID: "res-1", Status: models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "CAN-7"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "AL-7"},
	})
	got, err := resolvePosterID(store, "AL-7")
	require.NoError(t, err)
	assert.Equal(t, "CAN-7", got, "canonical Movie.ID wins for poster naming")

	got, err = resolvePosterID(store, "UNINDEXED")
	require.NoError(t, err)
	assert.Equal(t, "UNINDEXED", got)

	_, err = resolvePosterID(store, "../evil")
	require.Error(t, err)

	// Canonical resolves to something non-filename-safe: rejected, not used.
	store2 := resultstore.New(1, []string{"/f/b.mp4"})
	store2.UpdateFileResult("/f/b.mp4", &resultstore.MovieResult{
		ResultID: "res-2", Status: models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "a/b"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "K-2"},
	})
	_, err = resolvePosterID(store2, "K-2")
	require.Error(t, err)

	assert.Equal(t, path.Base("CAN-7"), "CAN-7")
}
