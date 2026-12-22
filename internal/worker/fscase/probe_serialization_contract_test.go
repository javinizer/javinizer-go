package fscase_test

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/worker/fscase"
)

type delayedProbeFS struct {
	afero.Fs
	mu                     sync.Mutex
	writes, reads, removes []string
	entered                chan struct{}
	release                <-chan struct{}
}

func (f *delayedProbeFS) OpenFile(name string, flag int, mode os.FileMode) (afero.File, error) {
	f.mu.Lock()
	first := len(f.writes) == 0
	f.writes = append(f.writes, name)
	f.mu.Unlock()
	if first {
		close(f.entered)
		<-f.release
	}
	return f.Fs.OpenFile(name, flag, mode)
}
func (f *delayedProbeFS) Open(name string) (afero.File, error) {
	f.mu.Lock()
	f.reads = append(f.reads, name)
	f.mu.Unlock()
	return f.Fs.Open(name)
}
func (f *delayedProbeFS) Remove(name string) error {
	f.mu.Lock()
	f.removes = append(f.removes, name)
	f.mu.Unlock()
	return f.Fs.Remove(name)
}
func (f *delayedProbeFS) snapshot() (w, r, rm []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.writes...), append([]string(nil), f.reads...), append([]string(nil), f.removes...)
}

func TestFSCaseCacheConcurrentCallersShareProbeAndPreserveFiles(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := filepath.Join(t.TempDir(), "owned")
	require.NoError(t, base.MkdirAll(dir, 0o755))
	sentinel, payload := filepath.Join(dir, ".javinizer_case_test_1"), []byte("preexisting")
	require.NoError(t, afero.WriteFile(base, sentinel, payload, 0o600))
	before, err := base.Stat(sentinel)
	require.NoError(t, err)

	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	fs := &delayedProbeFS{Fs: base, entered: make(chan struct{}), release: release}
	cache := fscase.NewFSCaseCache(fs)
	const followers = 8
	results, started := make(chan bool, followers+1), make(chan struct{}, followers)
	var wg sync.WaitGroup
	t.Cleanup(func() { unblock(); wg.Wait() })
	launch := func(follower bool) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if follower {
				started <- struct{}{}
			}
			results <- cache.IsCaseInsensitive(dir)
		}()
	}
	launch(false)
	select {
	case <-fs.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("probe did not start")
	}
	for range followers {
		launch(true)
	}
	for range followers {
		<-started
	}
	unblock()
	for range followers + 1 {
		require.False(t, <-results)
	}
	w, r, rm := fs.snapshot()
	require.Len(t, w, 2)
	require.Equal(t, []string{w[0]}, r)
	require.ElementsMatch(t, w, rm)
	require.True(t, filepath.Dir(w[0]) == dir && strings.HasPrefix(filepath.Base(w[0]), ".javinizer_case_test_") && w[0] != sentinel)
	require.Equal(t, filepath.Join(dir, ".JAVINIZER_CASE_TEST_"+strings.TrimPrefix(filepath.Base(w[0]), ".javinizer_case_test_")), w[1])
	got, _ := afero.ReadFile(base, sentinel)
	after, _ := base.Stat(sentinel)
	entries, _ := afero.ReadDir(base, dir)
	require.True(t, string(got) == string(payload) && before.Mode() == after.Mode() && before.ModTime().Equal(after.ModTime()) && len(entries) == 1 && entries[0].Name() == filepath.Base(sentinel))

	require.False(t, cache.IsCaseInsensitive(dir))
	cw, cr, crm := fs.snapshot()
	require.Equal(t, w, cw)
	require.Equal(t, r, cr)
	require.Equal(t, rm, crm)
}
