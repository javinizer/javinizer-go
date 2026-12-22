package fscase

import (
	"io"
	"os"
	"sync"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
)

type errorReader struct{}

func (*errorReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

type secondWriteFailsFs struct {
	afero.Fs
	n int
}

func (f *secondWriteFailsFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	f.n++
	if f.n >= 2 {
		return nil, os.ErrPermission
	}
	return f.Fs.OpenFile(name, flag, perm)
}

type noReadFs struct{ afero.Fs }

func (*noReadFs) Open(string) (afero.File, error) { return nil, os.ErrPermission }

func TestFSCaseCache(t *testing.T) {
	cache, dir := NewFSCaseCache(afero.NewMemMapFs()), t.TempDir()
	_ = cache.fs.MkdirAll(dir, 0o755)
	_ = cache.IsCaseInsensitive(dir)
	cache.mu.RLock()
	_, ok := cache.cache[dir]
	cache.mu.RUnlock()
	assert.True(t, ok)

	cache.Reset()
	cache.mu.RLock()
	_, ok = cache.cache[dir]
	cache.mu.RUnlock()
	assert.False(t, ok)

	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() { defer wg.Done(); _ = cache.IsCaseInsensitive(dir) }()
	}
	wg.Wait()
	cache.mu.RLock()
	_, ok = cache.cache[dir]
	cache.mu.RUnlock()
	assert.True(t, ok)

	for _, fs := range []afero.Fs{afero.NewReadOnlyFs(afero.NewMemMapFs()), &secondWriteFailsFs{Fs: afero.NewMemMapFs()}, &noReadFs{Fs: afero.NewMemMapFs()}} {
		c := NewFSCaseCache(fs)
		_ = c.fs.MkdirAll("/test", 0o755)
		assert.False(t, c.isCaseInsensitiveFS("/test"))
	}

	orig := randReader
	randReader = &errorReader{}
	assert.Equal(t, "fallback", randomProbeToken())
	randReader = orig
	_ = NewFSCaseCache(nil).IsCaseInsensitive(t.TempDir())
}
