package core_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/scrapeevidence"
)

func TestOfflineEvidenceInvalidStartupSettingsFailClosedWithoutIO(t *testing.T) {
	for _, invalid := range []string{"relative directory", "invalid maximum age"} {
		t.Run(invalid, func(t *testing.T) {
			root := t.TempDir()
			t.Chdir(root)
			artifact := filepath.Join(root, "unprovisioned")
			cfg := config.DefaultConfig(nil, nil)
			cfg.Metadata.OfflineScrapeEvidence = config.OfflineScrapeEvidenceConfig{Enabled: true, ArtifactDirectory: artifact, MaxAgeHours: 168}
			if invalid == "relative directory" {
				cfg.Metadata.OfflineScrapeEvidence.ArtifactDirectory = "unprovisioned-relative-evidence"
			} else {
				cfg.Metadata.OfflineScrapeEvidence.MaxAgeHours = 0
			}
			require.Error(t, config.ValidateOfflineScrapeEvidence(cfg.Metadata.OfflineScrapeEvidence))
			before := cfg.Clone()
			rt := core.NewAPIRuntime(&core.APIDeps{})
			rt.SetConfig(cfg)
			t.Cleanup(rt.Shutdown)
			require.Nil(t, rt.OfflineScrapeEvidence())
			ctx, release, err := rt.BeginOfflineScrapeEvidence(t.Context(), true)
			require.NoError(t, err)
			require.Equal(t, scrapeevidence.Unavailable, scrapeevidence.Resolve(ctx, nil, false).Outcome)
			release()
			release()
			require.True(t, rt.WaitBackgroundTasks(time.Second))
			require.Equal(t, before, cfg)
			entries, err := os.ReadDir(root)
			require.NoError(t, err)
			require.Empty(t, entries)

			valid := before.Clone()
			valid.Metadata.OfflineScrapeEvidence = config.OfflineScrapeEvidenceConfig{Enabled: true, ArtifactDirectory: artifact, MaxAgeHours: 168}
			fresh := core.NewAPIRuntime(&core.APIDeps{})
			fresh.SetConfig(valid)
			t.Cleanup(fresh.Shutdown)
			require.NotNil(t, fresh.OfflineScrapeEvidence())
			require.NoDirExists(t, artifact)
			live, done, err := fresh.BeginOfflineScrapeEvidence(t.Context(), true)
			require.NoError(t, err)
			require.Equal(t, scrapeevidence.Unavailable, scrapeevidence.Resolve(live, nil, false).Outcome)
			done()
			require.True(t, fresh.WaitBackgroundTasks(time.Second))
			require.NoDirExists(t, artifact)
		})
	}
}

func TestPosterManagerConcurrentMissesShareConstructionAfterInvalidation(t *testing.T) {
	state := core.NewRuntimeState()
	first := concurrentPosterManager(t, state)
	state.InvalidatePosterManager()
	second := concurrentPosterManager(t, state)
	require.NotSame(t, first, second)
}

func concurrentPosterManager(t *testing.T, state *core.RuntimeState) poster.PosterManagerInterface {
	t.Helper()
	const contenders = 32
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	entered, release, ready := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var releaseOnce, enteredOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	var wg sync.WaitGroup
	defer func() { unblock(); cancel(); wg.Wait() }()
	var calls atomic.Int32
	factory := func() poster.PosterManagerInterface {
		calls.Add(1)
		enteredOnce.Do(func() { close(entered) })
		select {
		case <-release:
		case <-ctx.Done():
		}
		return poster.NewPosterManager(afero.NewMemMapFs(), "posters", http.DefaultClient, time.Second)
	}
	results := make(chan poster.PosterManagerInterface, contenders+1)
	wg.Go(func() { results <- state.GetPosterManager(factory) })
	<-entered
	for range contenders {
		wg.Go(func() {
			select {
			case ready <- struct{}{}:
			case <-ctx.Done():
				return
			}
			results <- state.GetPosterManager(factory)
		})
	}
	for range contenders {
		<-ready
	}
	unblock()
	var mgr poster.PosterManagerInterface
	for range contenders + 1 {
		got := <-results
		require.NotNil(t, got)
		if mgr == nil {
			mgr = got
		}
		require.Same(t, mgr, got)
	}
	require.EqualValues(t, 1, calls.Load())
	require.Same(t, mgr, state.GetPosterManager(factory))
	require.EqualValues(t, 1, calls.Load())
	return mgr
}
