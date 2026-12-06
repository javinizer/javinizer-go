package core

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type blockingOpenFs struct {
	afero.Fs
	target  string
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (f *blockingOpenFs) Open(name string) (afero.File, error) {
	if filepath.Clean(name) == filepath.Clean(f.target) {
		f.once.Do(func() {
			close(f.entered)
			<-f.release
		})
	}
	return f.Fs.Open(name)
}

func TestAPIRuntime_EnsureRuntimeAndReloadRace(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	coreDeps := &commandutil.CoreDeps{}
	coreDeps.ReplaceReloadable(cfg, scraperutil.NewScraperRegistry())
	deps := &APIDeps{CoreDeps: coreDeps}
	rt := NewAPIRuntime(deps)
	t.Cleanup(func() {
		rt.Shutdown()
		_ = coreDeps.Close()
	})
	rt.SetConfig(cfg)

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			rt.EnsureRuntime()
			_ = rt.GetRuntime()
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			rt.ReplaceReloadable(cfg, scraperutil.NewScraperRegistry())
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			_, err := rt.SparseSaveContext()
			assert.NoError(t, err)
		}
	}()
	wg.Wait()
}

func TestAPIRuntime_ActiveRegistryLockedNilGuards(t *testing.T) {
	rt := NewAPIRuntime(&APIDeps{})
	t.Cleanup(rt.Shutdown)

	ctx, err := rt.SparseSaveContext()
	require.NoError(t, err)
	assert.Empty(t, ctx.KnownScraperNames)

	rtWithEmptyCore := NewAPIRuntime(&APIDeps{CoreDeps: &commandutil.CoreDeps{}})
	t.Cleanup(rtWithEmptyCore.Shutdown)
	ctx2, err := rtWithEmptyCore.SparseSaveContext()
	require.NoError(t, err)
	assert.Empty(t, ctx2.KnownScraperNames)
}

func TestStartImageCacheCleanup_JoinedByShutdown(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.ImageCacheEnabled = true
	cfg.System.ImageCacheTTLHours = 24
	cfg.System.TempDir = t.TempDir()

	bfs := &blockingOpenFs{
		Fs:      afero.NewMemMapFs(),
		target:  filepath.Join(cfg.System.TempDir, "image-cache"),
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	require.NoError(t, bfs.MkdirAll(bfs.target, 0o755))

	rt := NewAPIRuntime(&APIDeps{Fs: bfs})
	rt.SetConfig(cfg)

	startImageCacheCleanup(rt, imageCacheCleanupOptions{interval: time.Hour})

	select {
	case <-bfs.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for cleanup sweep to start")
	}

	shutdownDone := make(chan struct{})
	go func() {
		rt.Shutdown()
		close(shutdownDone)
	}()

	select {
	case <-shutdownDone:
		t.Fatal("Shutdown returned while image cache cleanup sweep was still running")
	case <-time.After(50 * time.Millisecond):
	}

	close(bfs.release)

	select {
	case <-shutdownDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Shutdown did not finish after cleanup sweep unblocked")
	}
}

func TestStartImageCacheCleanup_RejectedAfterShutdown(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.ImageCacheEnabled = true
	cfg.System.ImageCacheTTLHours = 24
	cfg.System.TempDir = t.TempDir()

	rt := NewAPIRuntime(&APIDeps{Fs: afero.NewMemMapFs()})
	rt.SetConfig(cfg)
	rt.Shutdown()

	startImageCacheCleanup(rt, imageCacheCleanupOptions{interval: time.Millisecond})
	assert.Nil(t, rt.TrackServerDaemon())
}

func TestAPIRuntime_BackgroundTasksWithNilRuntime(t *testing.T) {
	rt := NewAPIRuntime(&APIDeps{})
	t.Cleanup(rt.Shutdown)

	assert.Nil(t, rt.GetRuntime())
	assert.True(t, rt.WaitBackgroundTasks(time.Second))

	done := rt.TrackBackgroundTask()
	require.NotNil(t, rt.GetRuntime())
	done()
	assert.True(t, rt.WaitBackgroundTasks(time.Second))
}

func TestRuntimeSnapshot_PosterManagerForTempDir(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = t.TempDir()
	altDir := t.TempDir()

	coreDeps := &commandutil.CoreDeps{}
	coreDeps.ReplaceReloadable(cfg, scraperutil.NewScraperRegistry())
	deps := &APIDeps{CoreDeps: coreDeps, Fs: afero.NewMemMapFs()}
	rt := NewAPIRuntime(deps)
	t.Cleanup(func() {
		rt.Shutdown()
		_ = coreDeps.Close()
	})
	rt.SetConfig(cfg)
	rt.EnsureRuntime()

	snap := rt.Snapshot()
	defaultPM := snap.PosterManager()
	require.NotNil(t, defaultPM)
	assert.Same(t, defaultPM, snap.PosterManagerForTempDir(""))
	assert.Same(t, defaultPM, snap.PosterManagerForTempDir(cfg.System.TempDir))

	altPM := snap.PosterManagerForTempDir(altDir)
	require.NotNil(t, altPM)
	assert.NotSame(t, defaultPM, altPM)

	nilCfgSnap := NewSnapshotForTesting(rt, rt.GetAPIConfig())
	assert.Nil(t, nilCfgSnap.PosterManagerForTempDir(altDir))
}
