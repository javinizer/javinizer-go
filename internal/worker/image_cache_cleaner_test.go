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

func TestCleanupStaleImageCache_RemovesOrphanTemps(t *testing.T) {
	fs := afero.NewMemMapFs()
	tempDir := t.TempDir()

	tmpDir := tempDir + "/image-cache/.tmp"
	require.NoError(t, fs.MkdirAll(tmpDir, 0o755))

	orphan := tmpDir + "/orphan123"
	require.NoError(t, afero.WriteFile(fs, orphan, []byte("partial"), 0o644))
	pastTime := time.Now().Add(-200 * time.Hour)
	require.NoError(t, fs.Chtimes(orphan, pastTime, pastTime))

	removed, err := CleanupStaleImageCache(fs, tempDir, 168*time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 1, removed)

	exists, _ := afero.Exists(fs, orphan)
	assert.False(t, exists, "orphan temp should be removed")
}

func TestCleanupStaleImageCache_NoopOnTTLZero(t *testing.T) {
	fs := afero.NewMemMapFs()
	tempDir := t.TempDir()

	shardDir := tempDir + "/image-cache/ab"
	require.NoError(t, fs.MkdirAll(shardDir, 0o755))
	require.NoError(t, afero.WriteFile(fs, shardDir+"/deadbeef.jpg", []byte("data"), 0o644))

	removed, err := CleanupStaleImageCache(fs, tempDir, 0)
	require.NoError(t, err)
	assert.Equal(t, 0, removed)
}

func TestCleanupStaleImageCache_NoopOnMissingDir(t *testing.T) {
	fs := afero.NewMemMapFs()
	removed, err := CleanupStaleImageCache(fs, t.TempDir(), 168*time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 0, removed)
}

func newExactStatFailFS(base afero.Fs, target string, err error) *hookFS {
	return &hookFS{
		Fs: base,
		stat: func(b afero.Fs, name string) (os.FileInfo, error) {
			if name == target {
				return nil, err
			}
			return b.Stat(name)
		},
	}
}

func newExactRemoveFailFS(base afero.Fs, target string, err error) *hookFS {
	return &hookFS{
		Fs: base,
		remove: func(b afero.Fs, name string) error {
			if name == target {
				return err
			}
			return b.Remove(name)
		},
	}
}

func seedExpiredShardEntry(t *testing.T, fs afero.Fs, tempDir, shard, name string) string {
	t.Helper()
	shardDir := filepath.Join(tempDir, "image-cache", shard)
	require.NoError(t, fs.MkdirAll(shardDir, 0o755))
	entry := filepath.Join(shardDir, name)
	require.NoError(t, afero.WriteFile(fs, entry, []byte("old"), 0o644))
	past := time.Now().Add(-400 * time.Hour)
	require.NoError(t, fs.Chtimes(entry, past, past))
	return entry
}

func TestCleanupBranch_RootReadDirGenericError(t *testing.T) {
	tempDir := t.TempDir()
	root := filepath.Join(tempDir, "image-cache")
	fs := newOpenFailExactFS(afero.NewMemMapFs(), root, errors.New("io error"))

	removed, err := CleanupStaleImageCache(fs, tempDir, 168*time.Hour)
	require.Error(t, err)
	assert.Equal(t, 0, removed)
	assert.Contains(t, err.Error(), "read image-cache dir")
}

func TestCleanupBranch_ShardReadDirNotExistSkipped(t *testing.T) {
	mem := afero.NewMemMapFs()
	tempDir := t.TempDir()
	seedExpiredShardEntry(t, mem, tempDir, "ab", "deadbeef.jpg")
	shardPath := filepath.Join(tempDir, "image-cache", "ab")
	fs := newOpenFailExactFS(mem, shardPath, &os.PathError{Op: "open", Path: shardPath, Err: os.ErrNotExist})

	removed, err := CleanupStaleImageCache(fs, tempDir, 168*time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 0, removed)
}

func TestCleanupBranch_ShardReadDirGenericErrorWarned(t *testing.T) {
	mem := afero.NewMemMapFs()
	tempDir := t.TempDir()
	seedExpiredShardEntry(t, mem, tempDir, "cd", "deadbeef.jpg")
	shardPath := filepath.Join(tempDir, "image-cache", "cd")
	fs := newOpenFailExactFS(mem, shardPath, errors.New("perm denied"))

	removed, err := CleanupStaleImageCache(fs, tempDir, 168*time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 0, removed)
}

func TestCleanupBranch_DirEntriesInsideShardSkipped(t *testing.T) {
	mem := afero.NewMemMapFs()
	tempDir := t.TempDir()
	shardDir := filepath.Join(tempDir, "image-cache", "ef")
	require.NoError(t, mem.MkdirAll(filepath.Join(shardDir, "nested"), 0o755))

	removed, err := CleanupStaleImageCache(mem, tempDir, 168*time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 0, removed)
	exists, _ := afero.DirExists(mem, filepath.Join(shardDir, "nested"))
	assert.True(t, exists)
}

func TestCleanupBranch_StatFailureSkipsRemoval(t *testing.T) {
	mem := afero.NewMemMapFs()
	tempDir := t.TempDir()
	entry := seedExpiredShardEntry(t, mem, tempDir, "ab", "deadbeef.jpg")
	fs := newExactStatFailFS(mem, entry, errors.New("stat denied"))

	removed, err := CleanupStaleImageCache(fs, tempDir, 168*time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 0, removed)
	exists, _ := afero.Exists(mem, entry)
	assert.True(t, exists)
}

func TestCleanupBranch_RemoveFailureWarned(t *testing.T) {
	mem := afero.NewMemMapFs()
	tempDir := t.TempDir()
	entry := seedExpiredShardEntry(t, mem, tempDir, "ab", "deadbeef.jpg")
	fs := newExactRemoveFailFS(mem, entry, errors.New("remove denied"))

	removed, err := CleanupStaleImageCache(fs, tempDir, 168*time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 0, removed)
	exists, _ := afero.Exists(mem, entry)
	assert.True(t, exists)
}

func seedExpiredTmpEntry(t *testing.T, fs afero.Fs, tempDir, name string) string {
	t.Helper()
	tmpDir := filepath.Join(tempDir, "image-cache", ".tmp")
	require.NoError(t, fs.MkdirAll(tmpDir, 0o755))
	entry := filepath.Join(tmpDir, name)
	require.NoError(t, afero.WriteFile(fs, entry, []byte("partial"), 0o644))
	past := time.Now().Add(-400 * time.Hour)
	require.NoError(t, fs.Chtimes(entry, past, past))
	return entry
}

func TestCleanupBranch_TmpStatFailureSkipsRemoval(t *testing.T) {
	mem := afero.NewMemMapFs()
	tempDir := t.TempDir()
	entry := seedExpiredTmpEntry(t, mem, tempDir, "orphan")
	fs := newExactStatFailFS(mem, entry, errors.New("stat denied"))

	removed, err := CleanupStaleImageCache(fs, tempDir, 168*time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 0, removed)
	exists, _ := afero.Exists(mem, entry)
	assert.True(t, exists)
}

func TestCleanupBranch_TmpRemoveFailureWarned(t *testing.T) {
	mem := afero.NewMemMapFs()
	tempDir := t.TempDir()
	entry := seedExpiredTmpEntry(t, mem, tempDir, "orphan")
	fs := newExactRemoveFailFS(mem, entry, errors.New("remove denied"))

	removed, err := CleanupStaleImageCache(fs, tempDir, 168*time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 0, removed)
	exists, _ := afero.Exists(mem, entry)
	assert.True(t, exists)
}

func TestCleanupBranch_ShardDirRemovalSurvivesConcurrentFill(t *testing.T) {
	mem := afero.NewMemMapFs()
	tempDir := t.TempDir()
	expired := seedExpiredShardEntry(t, mem, tempDir, "ab", "deadbeef.jpg")
	shardDir := filepath.Join(tempDir, "image-cache", "ab")
	planted := false
	fs := &hookFS{
		Fs: mem,
		remove: func(b afero.Fs, name string) error {
			if name == shardDir && !planted {
				planted = true
				fresher := filepath.Join(shardDir, "just-landed.jpg")
				if err := afero.WriteFile(b, fresher, []byte("fresh"), 0o644); err != nil {
					return err
				}
			}
			return b.Remove(name)
		},
	}

	removed, err := CleanupStaleImageCache(fs, tempDir, 168*time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 1, removed, "expired entry still removed")

	plantedPath := filepath.Join(shardDir, "just-landed.jpg")
	exists, _ := afero.Exists(mem, plantedPath)
	assert.True(t, exists, "fresh entry renamed into the shard mid-sweep must survive (fs.Remove refuses non-empty dirs)")
	assert.True(t, planted)
	exists, _ = afero.Exists(mem, expired)
	assert.False(t, exists)
}

func TestCleanupStaleImageCache_TmpOrphanFresh(t *testing.T) {
	fs := afero.NewMemMapFs()
	tempDir := t.TempDir()

	tmpDir := tempDir + "/image-cache/.tmp"
	require.NoError(t, fs.MkdirAll(tmpDir, 0o755))
	freshTmp := tmpDir + "/fresh-tmp"
	require.NoError(t, afero.WriteFile(fs, freshTmp, []byte("fresh"), 0o644))

	removed, err := CleanupStaleImageCache(fs, tempDir, 168*time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 0, removed, "fresh temp should not be removed")

	exists, _ := afero.Exists(fs, freshTmp)
	assert.True(t, exists)
}

func TestCleanupStaleImageCache_RetainsEntryWithinGracePeriod(t *testing.T) {
	fs := afero.NewMemMapFs()
	tempDir := t.TempDir()

	shardDir := tempDir + "/image-cache/ab"
	require.NoError(t, fs.MkdirAll(shardDir, 0o755))
	staleButRetained := shardDir + "/deadbeef.jpg"
	require.NoError(t, afero.WriteFile(fs, staleButRetained, []byte("stale"), 0o644))
	pastFreshnessWithinGrace := time.Now().Add(-200 * time.Hour)
	require.NoError(t, fs.Chtimes(staleButRetained, pastFreshnessWithinGrace, pastFreshnessWithinGrace))

	removed, err := CleanupStaleImageCache(fs, tempDir, 168*time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 0, removed, "entry past freshness TTL but within retention grace must survive the sweep")

	exists, _ := afero.Exists(fs, staleButRetained)
	assert.True(t, exists, "retained entry stays available for stale-if-error serving")
}

func seedSizedShardEntry(t *testing.T, fs afero.Fs, tempDir, shard, name string, size int, age time.Duration) string {
	t.Helper()
	shardDir := filepath.Join(tempDir, "image-cache", shard)
	require.NoError(t, fs.MkdirAll(shardDir, 0o755))
	entry := filepath.Join(shardDir, name)
	require.NoError(t, afero.WriteFile(fs, entry, make([]byte, size), 0o644))
	if age > 0 {
		old := time.Now().Add(-age)
		require.NoError(t, fs.Chtimes(entry, old, old))
	}
	return entry
}

func TestEvict_NoopOnLimitZeroOrNilFs(t *testing.T) {
	total, removed, err := EvictImageCacheToSize(afero.NewMemMapFs(), t.TempDir(), 0)
	require.NoError(t, err)
	assert.Zero(t, total)
	assert.Zero(t, removed)

	total, removed, err = EvictImageCacheToSize(nil, t.TempDir(), 1024)
	require.NoError(t, err)
	assert.Zero(t, total)
	assert.Zero(t, removed)
}

func TestEvict_NoopOnMissingRoot(t *testing.T) {
	total, removed, err := EvictImageCacheToSize(afero.NewMemMapFs(), t.TempDir(), 1024)
	require.NoError(t, err)
	assert.Zero(t, total)
	assert.Zero(t, removed)
}

func TestEvict_RootReadDirGenericError(t *testing.T) {
	tempDir := t.TempDir()
	root := filepath.Join(tempDir, "image-cache")
	fs := newOpenFailExactFS(afero.NewMemMapFs(), root, errors.New("io error"))
	_, _, err := EvictImageCacheToSize(fs, tempDir, 1024)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "read image-cache dir")
}

func TestEvict_OverLimitEvictsOldestUntilUnder(t *testing.T) {
	mem := afero.NewMemMapFs()
	tempDir := t.TempDir()
	oldest := seedSizedShardEntry(t, mem, tempDir, "ab", "old.jpg", 400, 3*time.Hour)
	middle := seedSizedShardEntry(t, mem, tempDir, "ab", "mid.jpg", 400, 2*time.Hour)
	newest := seedSizedShardEntry(t, mem, tempDir, "cd", "new.jpg", 400, 0)

	total, removed, err := EvictImageCacheToSize(mem, tempDir, 800)
	require.NoError(t, err)
	assert.Equal(t, int64(1200), total)
	assert.Equal(t, 1, removed, "only as many oldest entries as needed are evicted")

	exists, _ := afero.Exists(mem, oldest)
	assert.False(t, exists)
	for _, keep := range []string{middle, newest} {
		exists, _ = afero.Exists(mem, keep)
		assert.True(t, exists, keep)
	}
}

func TestEvict_TmpDirNeverCountedOrEvicted(t *testing.T) {
	mem := afero.NewMemMapFs()
	tempDir := t.TempDir()
	tmpDir := filepath.Join(tempDir, "image-cache", ".tmp")
	require.NoError(t, mem.MkdirAll(tmpDir, 0o755))
	partial := filepath.Join(tmpDir, "inflight")
	require.NoError(t, afero.WriteFile(mem, partial, make([]byte, 10<<20), 0o644))
	tiny := seedSizedShardEntry(t, mem, tempDir, "ab", "tiny.jpg", 10, 0)

	total, removed, err := EvictImageCacheToSize(mem, tempDir, 5)
	require.NoError(t, err)
	assert.Equal(t, int64(10), total, ".tmp orphans must not count toward the quota")
	assert.Equal(t, 1, removed)
	exists, _ := afero.Exists(mem, tiny)
	assert.False(t, exists)
	exists, _ = afero.Exists(mem, partial)
	assert.True(t, exists, "in-flight temp writes are never evicted")
}

func TestEvict_ShardReadDirFailuresSkipped(t *testing.T) {
	mem := afero.NewMemMapFs()
	tempDir := t.TempDir()
	seedSizedShardEntry(t, mem, tempDir, "ab", "a.jpg", 100, 0)
	shardPath := filepath.Join(tempDir, "image-cache", "ab")
	fs := newOpenFailExactFS(mem, shardPath, &os.PathError{Op: "open", Path: shardPath, Err: os.ErrNotExist})

	total, removed, err := EvictImageCacheToSize(fs, tempDir, 10)
	require.NoError(t, err)
	assert.Zero(t, total)
	assert.Zero(t, removed)

	fs2 := newOpenFailExactFS(mem, shardPath, errors.New("perm"))
	total, removed, err = EvictImageCacheToSize(fs2, tempDir, 10)
	require.NoError(t, err)
	assert.Zero(t, total)
	assert.Zero(t, removed)
}

func TestEvict_DirEntriesInsideShardSkipped(t *testing.T) {
	mem := afero.NewMemMapFs()
	tempDir := t.TempDir()
	require.NoError(t, mem.MkdirAll(filepath.Join(tempDir, "image-cache", "ab", "nested"), 0o755))

	total, removed, err := EvictImageCacheToSize(mem, tempDir, 10)
	require.NoError(t, err)
	assert.Zero(t, total)
	assert.Zero(t, removed)
}

func TestEvict_RemovalFailureLoggedAndContinues(t *testing.T) {
	mem := afero.NewMemMapFs()
	tempDir := t.TempDir()
	pinned := seedSizedShardEntry(t, mem, tempDir, "ab", "pinned.jpg", 400, 3*time.Hour)
	other := seedSizedShardEntry(t, mem, tempDir, "ab", "other.jpg", 400, 2*time.Hour)
	fs := newExactRemoveFailFS(mem, pinned, errors.New("remove denied"))

	total, removed, err := EvictImageCacheToSize(fs, tempDir, 100)
	require.NoError(t, err)
	assert.Equal(t, int64(800), total)
	assert.Equal(t, 1, removed, "sweep continues past the failed removal and evicts the next-oldest")
	exists, _ := afero.Exists(mem, pinned)
	assert.True(t, exists)
	exists, _ = afero.Exists(mem, other)
	assert.False(t, exists)
}

func TestEvict_OnlyProtectedEntryStaysOverQuota(t *testing.T) {
	mem := afero.NewMemMapFs()
	tempDir := t.TempDir()
	sole := seedSizedShardEntry(t, mem, tempDir, "ab", "sole.jpg", 400, 0)

	total, removed, err := EvictImageCacheToSize(mem, tempDir, 100, sole)
	require.NoError(t, err)
	assert.Equal(t, int64(400), total)
	assert.Zero(t, removed, "protected entries are never evicted; the next fill re-applies pressure")
	exists, _ := afero.Exists(mem, sole)
	assert.True(t, exists)
}

func TestClearMissingTempPosters_DirExistsButFileMissing(t *testing.T) {
	fs := afero.NewMemMapFs()
	posterDir := filepath.Join("/tmp", "posters", "job-1")
	require.NoError(t, fs.MkdirAll(posterDir, 0o755))
	// Only ABP-731's poster exists; ABP-980's is missing.
	require.NoError(t, afero.WriteFile(fs, filepath.Join(posterDir, "ABP-731.jpg"), []byte("x"), 0o644))

	results := map[string]*resultstore.MovieResult{
		"/v/ABP-731.mp4": {Movie: &models.Movie{ID: "ABP-731", Poster: models.PosterState{
			CroppedPosterURL: "/api/v1/temp/posters/job-1/ABP-731.jpg?v=1",
		}}},
		"/v/ABP-980.mp4": {Movie: &models.Movie{ID: "ABP-980", Poster: models.PosterState{
			CroppedPosterURL: "/api/v1/temp/posters/job-1/ABP-980.jpg?v=2",
		}}},
	}

	ClearMissingTempPosters(fs, "/tmp", "job-1", results)

	assert.Equal(t, "/api/v1/temp/posters/job-1/ABP-731.jpg?v=1",
		results["/v/ABP-731.mp4"].Movie.Poster.CroppedPosterURL, "existing poster preserved")
	assert.Empty(t, results["/v/ABP-980.mp4"].Movie.Poster.CroppedPosterURL,
		"missing poster cleared via single ReadDir batch check")
}
