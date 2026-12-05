package workflow

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type countingLstatFs struct {
	afero.Fs
	opens atomic.Int64
	reads atomic.Int64
}

type countingReadFile struct {
	afero.File
	reads *atomic.Int64
}

func (f *countingReadFile) Read(p []byte) (int, error) {
	f.reads.Add(1)
	return f.File.Read(p)
}

func (c *countingLstatFs) Open(name string) (afero.File, error) {
	c.opens.Add(1)
	f, err := c.Fs.Open(name)
	if err != nil {
		return nil, err
	}
	return &countingReadFile{File: f, reads: &c.reads}, nil
}

func (c *countingLstatFs) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	return c.Fs.(afero.Lstater).LstatIfPossible(name)
}

func TestCaptureVideoReviewFileCached_HitsAndInvalidates(t *testing.T) {
	origMin := previewVideoDigestCacheMinSize
	previewVideoDigestCacheMinSize = 1
	previewVideoDigestCacheMu.Lock()
	clear(previewVideoDigestCache)
	previewVideoDigestCacheMu.Unlock()
	t.Cleanup(func() {
		previewVideoDigestCacheMinSize = origMin
		previewVideoDigestCacheMu.Lock()
		clear(previewVideoDigestCache)
		previewVideoDigestCacheMu.Unlock()
	})

	dir := t.TempDir()
	path := filepath.Join(dir, "video.mkv")
	require.NoError(t, os.WriteFile(path, []byte("initial-video-bytes"), 0o600))

	fs := &countingLstatFs{Fs: afero.NewOsFs()}

	first, err := captureVideoReviewFileCached(context.Background(), fs, path)
	require.NoError(t, err)
	require.NotEmpty(t, first.Digest)
	assert.Equal(t, int64(1), fs.opens.Load())

	second, err := captureVideoReviewFileCached(context.Background(), fs, path)
	require.NoError(t, err)
	assert.Equal(t, first, second)
	assert.Equal(t, int64(1), fs.opens.Load())

	require.NoError(t, os.WriteFile(path, []byte("updated-video-bytes-longer"), 0o600))
	later := time.Now().Add(2 * time.Second)
	require.NoError(t, os.Chtimes(path, later, later))

	third, err := captureVideoReviewFileCached(context.Background(), fs, path)
	require.NoError(t, err)
	assert.NotEqual(t, first.Digest, third.Digest)
	assert.Equal(t, int64(2), fs.opens.Load())

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	other := filepath.Join(dir, "canceled.mkv")
	require.NoError(t, os.WriteFile(other, []byte("bytes"), 0o600))
	_, err = captureVideoReviewFileCached(canceledCtx, fs, other)
	require.ErrorIs(t, err, context.Canceled)

	previewVideoDigestCacheMu.Lock()
	for i := 0; i < previewVideoDigestCacheMaxEntries; i++ {
		previewVideoDigestCache[videoReviewDigestKey{path: path, size: int64(i + 1000)}] = "stub"
	}
	previewVideoDigestCacheMu.Unlock()
	evictPath := filepath.Join(dir, "evict.mkv")
	require.NoError(t, os.WriteFile(evictPath, []byte("evict-bytes"), 0o600))
	fourth, err := captureVideoReviewFileCached(context.Background(), fs, evictPath)
	require.NoError(t, err)
	assert.NotEmpty(t, fourth.Digest)
	previewVideoDigestCacheMu.Lock()
	assert.Equal(t, 1, len(previewVideoDigestCache))
	previewVideoDigestCacheMu.Unlock()
}

func TestInspectVideoCollisionWithoutTokenSkipsHashing(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mkv")
	dst := filepath.Join(dir, "dst.mkv")
	require.NoError(t, os.WriteFile(src, []byte("source-bytes"), 0o600))
	require.NoError(t, os.WriteFile(dst, []byte("dest-bytes"), 0o600))

	fs := &countingLstatFs{Fs: afero.NewOsFs()}
	collision, err := inspectVideoCollisionWithToken(context.Background(), fs, src, dst, "scope", false)
	require.NoError(t, err)
	require.NotNil(t, collision)
	assert.Equal(t, videoCollisionKindFile, collision.Kind)
	assert.Empty(t, collision.ReviewToken)
	assert.Equal(t, int64(0), fs.reads.Load())
}
