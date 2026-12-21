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
)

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
