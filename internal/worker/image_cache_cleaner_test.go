package worker

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func g1SeedCache(t *testing.T, fs afero.Fs, tempDir, sub, name string, size int, age time.Duration) string {
	t.Helper()
	p := filepath.Join(tempDir, "image-cache", sub, name)
	mustWriteFile(t, fs, p, string(make([]byte, size)))
	if age > 0 {
		past := time.Now().Add(-age)
		require.NoError(t, fs.Chtimes(p, past, past))
	}
	return p
}

func g1ExactStatFail(base afero.Fs, target string) *hookFS {
	return &hookFS{Fs: base, stat: func(b afero.Fs, n string) (os.FileInfo, error) {
		if n == target {
			return nil, errors.New("stat denied")
		}
		return b.Stat(n)
	}}
}

func g1ExactRemoveFail(base afero.Fs, target string) *hookFS {
	return &hookFS{Fs: base, remove: func(b afero.Fs, n string) error {
		if n == target {
			return errors.New("remove denied")
		}
		return b.Remove(n)
	}}
}

func TestCleanupStaleImageCache(t *testing.T) {
	const ttl = 168 * time.Hour
	fs0, dir0 := afero.NewMemMapFs(), t.TempDir()
	g1SeedCache(t, fs0, dir0, "ab", "x.jpg", 4, 0)
	n1, e1 := CleanupStaleImageCache(fs0, dir0, 0)
	n2, e2 := CleanupStaleImageCache(afero.NewMemMapFs(), t.TempDir(), ttl)
	assert.True(t, e1 == nil && n1 == 0 && e2 == nil && n2 == 0)
	_, err := CleanupStaleImageCache(newOpenFailExactFS(afero.NewMemMapFs(), filepath.Join(dir0, "image-cache"), errors.New("io")), dir0, ttl)
	require.ErrorContains(t, err, "read image-cache dir")

	for _, tc := range []struct {
		setup   func(*testing.T, afero.Fs, string) (afero.Fs, string)
		wantRem int
		wantExt bool
	}{
		{func(t *testing.T, fs afero.Fs, d string) (afero.Fs, string) {
			return fs, g1SeedCache(t, fs, d, ".tmp", "o", 7, 200*time.Hour)
		}, 1, false},
		{func(t *testing.T, fs afero.Fs, d string) (afero.Fs, string) {
			return fs, g1SeedCache(t, fs, d, ".tmp", "f", 5, 0)
		}, 0, true},
		{func(t *testing.T, fs afero.Fs, d string) (afero.Fs, string) {
			return fs, g1SeedCache(t, fs, d, "ab", "g.jpg", 5, 200*time.Hour)
		}, 0, true},
		{func(t *testing.T, fs afero.Fs, d string) (afero.Fs, string) {
			p, sp := g1SeedCache(t, fs, d, "ab", "x.jpg", 3, 400*time.Hour), filepath.Join(d, "image-cache", "ab")
			return newOpenFailExactFS(fs, sp, &os.PathError{Op: "open", Path: sp, Err: os.ErrNotExist}), p
		}, 0, true},
		{func(t *testing.T, fs afero.Fs, d string) (afero.Fs, string) {
			return newOpenFailExactFS(fs, filepath.Join(d, "image-cache", "cd"), errors.New("perm")), g1SeedCache(t, fs, d, "cd", "x.jpg", 3, 400*time.Hour)
		}, 0, true},
		{func(t *testing.T, fs afero.Fs, d string) (afero.Fs, string) {
			p := filepath.Join(d, "image-cache", "ef", "nested")
			require.NoError(t, fs.MkdirAll(p, 0o755))
			return fs, p
		}, 0, true},
		{func(t *testing.T, fs afero.Fs, d string) (afero.Fs, string) {
			p := g1SeedCache(t, fs, d, "ab", "x.jpg", 3, 400*time.Hour)
			return g1ExactStatFail(fs, p), p
		}, 0, true},
		{func(t *testing.T, fs afero.Fs, d string) (afero.Fs, string) {
			p := g1SeedCache(t, fs, d, "ab", "x.jpg", 3, 400*time.Hour)
			return g1ExactRemoveFail(fs, p), p
		}, 0, true},
		{func(t *testing.T, fs afero.Fs, d string) (afero.Fs, string) {
			p := g1SeedCache(t, fs, d, ".tmp", "o", 3, 400*time.Hour)
			return g1ExactStatFail(fs, p), p
		}, 0, true},
		{func(t *testing.T, fs afero.Fs, d string) (afero.Fs, string) {
			p := g1SeedCache(t, fs, d, ".tmp", "o", 3, 400*time.Hour)
			return g1ExactRemoveFail(fs, p), p
		}, 0, true},
	} {
		mem, dir := afero.NewMemMapFs(), t.TempDir()
		fs, target := tc.setup(t, mem, dir)
		n, err := CleanupStaleImageCache(fs, dir, ttl)
		ex, _ := afero.Exists(mem, target)
		assert.True(t, err == nil && n == tc.wantRem && ex == tc.wantExt)
	}

	mem, dir := afero.NewMemMapFs(), t.TempDir()
	exp, sDir, planted := g1SeedCache(t, mem, dir, "ab", "old.jpg", 3, 400*time.Hour), filepath.Join(dir, "image-cache", "ab"), false
	fs := &hookFS{Fs: mem, remove: func(b afero.Fs, n string) error {
		if n == sDir && !planted {
			planted = true
			if err := afero.WriteFile(b, filepath.Join(sDir, "fresh.jpg"), []byte("f"), 0o644); err != nil {
				return err
			}
		}
		return b.Remove(n)
	}}
	n, err := CleanupStaleImageCache(fs, dir, ttl)
	assert.True(t, err == nil && n == 1 && planted)
	mustStatOK(t, mem, filepath.Join(sDir, "fresh.jpg"))
	mustNotExist(t, mem, exp)
}

func TestEvictImageCacheToSizeAndMissingPosters(t *testing.T) {
	for _, tc := range []struct {
		fs    afero.Fs
		limit int64
	}{{afero.NewMemMapFs(), 0}, {nil, 1024}, {afero.NewMemMapFs(), 1024}} {
		tot, rem, err := EvictImageCacheToSize(tc.fs, t.TempDir(), tc.limit)
		assert.True(t, err == nil && tot == 0 && rem == 0)
	}
	dir := t.TempDir()
	_, _, err := EvictImageCacheToSize(newOpenFailExactFS(afero.NewMemMapFs(), filepath.Join(dir, "image-cache"), errors.New("io")), dir, 1024)
	require.ErrorContains(t, err, "read image-cache dir")

	mem := afero.NewMemMapFs()
	old, mid, nw, part := g1SeedCache(t, mem, dir, "ab", "old.jpg", 400, 3*time.Hour), g1SeedCache(t, mem, dir, "ab", "mid.jpg", 400, 2*time.Hour), g1SeedCache(t, mem, dir, "cd", "new.jpg", 400, 0), g1SeedCache(t, mem, dir, ".tmp", "inflight", 4096, 0)
	require.NoError(t, mem.MkdirAll(filepath.Join(dir, "image-cache", "ab", "nested"), 0o755))
	tot, rem, err := EvictImageCacheToSize(mem, dir, 800)
	assert.True(t, err == nil && tot == 1200 && rem == 1)
	mustNotExist(t, mem, old)
	mustStatOK(t, mem, mid)
	mustStatOK(t, mem, nw)
	mustStatOK(t, mem, part)

	tot, rem, err = EvictImageCacheToSize(g1ExactRemoveFail(mem, mid), dir, 100)
	assert.True(t, err == nil && tot == 800 && rem == 1)
	mustStatOK(t, mem, mid)
	mustNotExist(t, mem, nw)
	tot, rem, err = EvictImageCacheToSize(mem, dir, 100, mid)
	assert.True(t, err == nil && tot == 400 && rem == 0)

	sp := filepath.Join(dir, "image-cache", "ab")
	for _, e := range []error{&os.PathError{Op: "open", Path: sp, Err: os.ErrNotExist}, errors.New("perm")} {
		tot, rem, err = EvictImageCacheToSize(newOpenFailExactFS(mem, sp, e), dir, 10)
		assert.True(t, err == nil && tot == 0 && rem == 0)
	}

	fsP := mkMemFS(t, map[string]string{filepath.Join("/tmp", "posters", "job-1", "ABP-731.jpg"): "x"})
	res := map[string]*resultstore.MovieResult{
		"/v/1.mp4": {Movie: &models.Movie{ID: "ABP-731", Poster: models.PosterState{CroppedPosterURL: "/api/v1/temp/posters/job-1/ABP-731.jpg?v=1"}}},
		"/v/2.mp4": {Movie: &models.Movie{ID: "ABP-980", Poster: models.PosterState{CroppedPosterURL: "/api/v1/temp/posters/job-1/ABP-980.jpg?v=2"}}},
	}
	ClearMissingTempPosters(fsP, "/tmp", "job-1", res)
	assert.True(t, res["/v/1.mp4"].Movie.Poster.CroppedPosterURL == "/api/v1/temp/posters/job-1/ABP-731.jpg?v=1" && res["/v/2.mp4"].Movie.Poster.CroppedPosterURL == "")
}
