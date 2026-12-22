package core

import (
	"context"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gorilla/websocket"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/r18devdump"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/update"
	ws "github.com/javinizer/javinizer-go/internal/websocket"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

func writeCoreTestJPEG(t *testing.T, fs afero.Fs, path string, width, height int) {
	t.Helper()
	require.NoError(t, fs.MkdirAll(filepath.Dir(path), 0755))
	file, err := fs.Create(path)
	require.NoError(t, err)
	defer func() { require.NoError(t, file.Close()) }()

	img := image.NewRGBA(image.Rect(0, 0, width, height))
	require.NoError(t, jpeg.Encode(file, img, &jpeg.Options{Quality: 90}))
}

func TestAPIDeps_BatchHandlerDependencies(t *testing.T) {
	fs := afero.NewMemMapFs()
	jobStore := &worker.JobStore{}
	movieRepo := &database.MovieRepository{}
	jobRepo := &database.JobRepository{}
	batchFileOpRepo := &database.BatchFileOperationRepository{}
	rs := NewRuntimeState()
	cfg := &config.Config{
		API: config.APIConfig{
			Security: config.SecurityConfig{AllowedDirectories: []string{"/media"}},
		},
		System: config.SystemConfig{TempDir: "/memfs-api-temp"},
	}

	deps := &APIDeps{
		Repos: database.Repositories{
			ContentRepos: database.ContentRepos{
				MovieRepo: movieRepo,
			},
			JobRepo:         jobRepo,
			BatchFileOpRepo: batchFileOpRepo,
		},
		JobStore: jobStore,
		Fs:       fs,
	}
	runtime := NewAPIRuntime(deps)
	runtime.Runtime = rs
	runtime.SetConfig(cfg)
	runtime.InitAPIConfig()

	// Per DEEP-3: BatchDeps interface removed; test directly through *APIDeps.
	assert.Equal(t, []string{"/media"}, runtime.GetAPIConfig().AllowedDirectories)
	assert.Equal(t, fs, deps.GetFs())
	assert.Equal(t, jobStore, deps.GetJobStore())
	assert.Equal(t, rs, runtime.GetRuntime())
	assert.NotNil(t, runtime.NewMatcher())
	assert.NotNil(t, runtime.GetPosterManager())
}

func TestAPIRuntime_RuntimeShutdown(t *testing.T) {
	rs := NewRuntimeState()
	_ = rs.ResetWebSocketHub()
	require.NotNil(t, rs.wsHubShutdown, "Shutdown channel should be set")

	deps := &APIDeps{}
	rt := NewAPIRuntime(deps)
	rt.Runtime = rs

	shutdownDone := make(chan struct{})
	go func() {
		rt.GetRuntime().Shutdown()
		close(shutdownDone)
	}()

	select {
	case <-shutdownDone:
	case <-time.After(2 * time.Second):
		t.Fatal("runtime shutdown did not complete within 2 seconds")
	}

	assert.Nil(t, rs.wsHubCancel, "Runtime shutdown should clear cancel function")
}

func TestAPIDeps_ConcurrentAccess(t *testing.T) {
	deps := &APIDeps{}
	rt := NewAPIRuntime(deps)
	cfg1 := &config.Config{ConfigVersion: 1}
	cfg2 := &config.Config{ConfigVersion: 2}

	rt.SetConfig(cfg1)

	done := make(chan bool)

	go func() {
		for i := 0; i < 100; i++ {
			_ = deps.CoreDeps.GetConfig()
		}
		done <- true
	}()

	go func() {
		for i := 0; i < 100; i++ {
			rt.SetConfig(cfg2)
		}
		done <- true
	}()

	for i := 0; i < 2; i++ {
		<-done
	}

	finalCfg := deps.CoreDeps.GetConfig()
	assert.Contains(t, []int{1, 2}, finalCfg.ConfigVersion, "Final config should be one of the set values")
}

type mockAuthProvider struct {
	initialized bool
	username    string
}

func (m *mockAuthProvider) SessionTTL() time.Duration {
	return 24 * time.Hour
}

func (m *mockAuthProvider) PersistentSessionTTL() time.Duration {
	return 30 * 24 * time.Hour
}

func (m *mockAuthProvider) IsInitialized() bool {
	return m.initialized
}

func (m *mockAuthProvider) AuthenticateSession(sessionID string) (string, error) {
	return m.username, nil
}

func (m *mockAuthProvider) Setup(username, password string) error {
	m.username = username
	m.initialized = true
	return nil
}

func (m *mockAuthProvider) Login(username, password string, rememberMe bool) (string, error) {
	return "session-id", nil
}

func (m *mockAuthProvider) Logout(sessionID string) {}

func (m *mockAuthProvider) ValidateToken(_ context.Context, _ string) (string, error) {
	return "token-id", nil
}

func (m *mockAuthProvider) UpdateTokenLastUsed(_ context.Context, _ string) error {
	return nil
}

func (m *mockAuthProvider) GetEnv(key string) string {
	return os.Getenv(key)
}

func TestAPIDeps_AuthProvider(t *testing.T) {
	auth := &mockAuthProvider{initialized: false}
	deps := &APIDeps{Auth: auth}

	assert.Equal(t, 24*time.Hour, deps.Auth.SessionTTL())
	assert.False(t, deps.Auth.IsInitialized())

	err := deps.Auth.Setup("testuser", "testpass")
	require.NoError(t, err)
	assert.True(t, deps.Auth.IsInitialized())
}

func TestAPIDeps_InitAPIConfig(t *testing.T) {
	t.Run("populates apiCfg from config", func(t *testing.T) {
		cfg := &config.Config{
			Server:  config.ServerConfig{Host: "0.0.0.0", Port: 9090},
			API:     config.APIConfig{Security: config.SecurityConfig{MaxFilesPerScan: 42}},
			System:  config.SystemConfig{TempDir: "/tmp/jav"},
			Logging: config.LoggingConfig{Level: "debug"},
		}
		deps := &APIDeps{}
		rt := NewAPIRuntime(deps)
		rt.SetConfig(cfg)
		rt.InitAPIConfig()

		apiCfg := rt.GetAPIConfig()
		assert.Equal(t, "0.0.0.0", apiCfg.Host)
		assert.Equal(t, 9090, apiCfg.Port)
		assert.Equal(t, 42, apiCfg.MaxFilesPerScan)
		assert.Equal(t, "/tmp/jav", apiCfg.TempDir)
		assert.Equal(t, "debug", apiCfg.LogLevel)
	})

	t.Run("no-op when config is nil", func(t *testing.T) {
		deps := &APIDeps{}
		rt := NewAPIRuntime(deps)
		// Should not panic
		rt.InitAPIConfig()
		apiCfg := rt.GetAPIConfig()
		assert.Equal(t, APIConfig{}, apiCfg, "APIConfig should remain zero-value when config is nil")
	})
}

func TestAPIDeps_GetAPIConfig_ConcurrentAccess(t *testing.T) {
	cfg1 := &config.Config{
		Server:  config.ServerConfig{Host: "host1", Port: 1111},
		Logging: config.LoggingConfig{Level: "info"},
	}
	cfg2 := &config.Config{
		Server:  config.ServerConfig{Host: "host2", Port: 2222},
		Logging: config.LoggingConfig{Level: "debug"},
	}

	deps := &APIDeps{}
	rt := NewAPIRuntime(deps)
	rt.SetConfig(cfg1)
	rt.InitAPIConfig()

	var wg sync.WaitGroup
	wg.Add(2)

	// Reader goroutine: continuously read APIConfig
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			apiCfg := rt.GetAPIConfig()
			// Each snapshot should be internally consistent (host and port from same config)
			if apiCfg.Host == "host1" {
				assert.Equal(t, 1111, apiCfg.Port, "host1 should have port 1111")
			}
			if apiCfg.Host == "host2" {
				assert.Equal(t, 2222, apiCfg.Port, "host2 should have port 2222")
			}
		}
	}()

	// Writer goroutine: swap between two configs
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			rt.ReplaceReloadable(cfg1, scraperutil.NewScraperRegistry())
			rt.ReplaceReloadable(cfg2, scraperutil.NewScraperRegistry())
		}
	}()

	wg.Wait()
}

func TestConfigFromAppConfig(t *testing.T) {
	t.Run("returns zero value for nil config", func(t *testing.T) {
		result := ConfigFromAppConfig(nil)
		assert.Equal(t, APIConfig{}, result)
	})

	t.Run("extracts all fields correctly", func(t *testing.T) {
		cfg := &config.Config{
			Server: config.ServerConfig{Host: "0.0.0.0", Port: 8080},
			API: config.APIConfig{
				Security: config.SecurityConfig{
					AllowedDirectories: []string{"/media"},
					DeniedDirectories:  []string{"/etc"},
					MaxFilesPerScan:    100,
					ScanTimeoutSeconds: 30,
					AllowedOrigins:     []string{"http://localhost:3000"},
					AllowUNC:           true,
					AllowedUNCServers:  []string{"//nas"},
					RateLimit:          config.RateLimitConfig{RequestsPerMinute: 60},
					TrustedProxies:     []string{"10.0.0.1"},
					ForceSecureCookies: true,
				},
			},
			Scrapers: config.ScrapersConfig{
				Priority:     []string{"r18dev", "dmm"},
				UserAgent:    "TestAgent",
				Referer:      "https://example.com/",
				Proxy:        models.ProxyConfig{Enabled: true, DefaultProfile: "myproxy"},
				FlareSolverr: models.FlareSolverrConfig{Enabled: true, URL: "http://fs:8191"},
			},
			Metadata: config.MetadataConfig{
				NFO: config.NFOConfig{
					Feature: config.NFOFeatureConfig{
						Enabled: true,
						PerFile: true,
					},
					Format: config.NFOFormatConfig{
						FilenameTemplate: "{id}.nfo",
						DisplayTitle:     "original",
					},
				},
				Translation: config.TranslationConfig{
					Enabled:        true,
					Provider:       "openai",
					TargetLanguage: "en",
				},
			},
			Output: config.OutputConfig{
				Operation: config.OutputOperationConfig{
					AllowRevert: true,
				},
			},
			Performance: config.PerformanceConfig{
				MaxWorkers:    8,
				WorkerTimeout: 120,
			},
			Matching: config.MatchingConfig{
				RegexEnabled: true,
				RegexPattern: "([A-Z]+-\\d+)",
			},
			System: config.SystemConfig{
				TempDir:             "/tmp/jav",
				VersionCheckEnabled: true,
			},
			Logging: config.LoggingConfig{Level: "debug"},
			Database: config.DatabaseConfig{
				DSN:      "data/javinizer.db",
				LogLevel: "warn",
			},
		}

		result := ConfigFromAppConfig(cfg)

		// Security
		assert.Equal(t, []string{"/media"}, result.AllowedDirectories)
		assert.Equal(t, []string{"/etc"}, result.DeniedDirectories)
		assert.Equal(t, 100, result.MaxFilesPerScan)
		assert.Equal(t, 30, result.ScanTimeoutSeconds)
		assert.Equal(t, []string{"http://localhost:3000"}, result.AllowedOrigins)
		assert.True(t, result.AllowUNC)
		assert.Equal(t, []string{"//nas"}, result.AllowedUNCServers)
		assert.Equal(t, 60, result.RateLimitRPM)
		assert.Equal(t, []string{"10.0.0.1"}, result.TrustedProxies)
		assert.True(t, result.ForceSecureCookies)

		// Server
		assert.Equal(t, "0.0.0.0", result.Host)
		assert.Equal(t, 8080, result.Port)

		// Scrapers
		assert.Equal(t, []string{"r18dev", "dmm"}, result.ScraperPriority)
		assert.Equal(t, "TestAgent", result.ScraperUserAgent)
		assert.Equal(t, "https://example.com/", result.ScraperReferer)
		assert.True(t, result.ProxyConfig.Enabled)
		assert.Equal(t, "myproxy", result.ProxyConfig.DefaultProfile)
		assert.True(t, result.FlareSolverrConfig.Enabled)
		assert.Equal(t, "http://fs:8191", result.FlareSolverrConfig.URL)

		// Metadata
		assert.True(t, result.NFOEnabled)
		assert.Equal(t, "{id}.nfo", result.NFOFilenameTemplate)
		assert.True(t, result.NFOPerFile)
		assert.Equal(t, "original", result.NFODisplayTitle)
		assert.True(t, result.TranslationConfig.Enabled)
		assert.Equal(t, "openai", result.TranslationConfig.Provider)

		// Output
		assert.Equal(t, string(operationmode.OperationModeOrganize), result.OperationMode)
		assert.True(t, result.AllowRevert)

		// Performance
		assert.Equal(t, 8, result.MaxWorkers)
		assert.Equal(t, 120*time.Second, result.WorkerTimeout)

		// Matching
		assert.True(t, result.RegexEnabled)
		assert.Equal(t, "([A-Z]+-\\d+)", result.RegexPattern)

		// System
		assert.Equal(t, "/tmp/jav", result.TempDir)
		assert.True(t, result.VersionCheckEnabled)

		// Logging
		assert.Equal(t, "debug", result.LogLevel)

		// Database
		assert.Equal(t, "data/javinizer.db", result.DatabaseDSN)
		assert.Equal(t, "warn", result.DatabaseLogLevel)
	})
}

func TestAPIRuntime_BackgroundTaskTracking(t *testing.T) {
	t.Run("returns true immediately with no tracked tasks", func(t *testing.T) {
		rt := NewAPIRuntime(&APIDeps{})
		rt.EnsureRuntime()
		start := time.Now()
		assert.True(t, rt.WaitBackgroundTasks(5*time.Second))
		assert.Less(t, time.Since(start), 500*time.Millisecond)
	})

	t.Run("waits until the task releases", func(t *testing.T) {
		rt := NewAPIRuntime(&APIDeps{})
		rt.EnsureRuntime()
		done := rt.TrackBackgroundTask()

		release := make(chan struct{})
		go func() {
			<-release
			done()
		}()

		settled := make(chan bool, 1)
		go func() {
			settled <- rt.WaitBackgroundTasks(5 * time.Second)
		}()

		select {
		case ok := <-settled:
			t.Fatalf("wait returned %v while the tracked task was still held", ok)
		case <-time.After(100 * time.Millisecond):
		}

		close(release)
		select {
		case ok := <-settled:
			assert.True(t, ok)
		case <-time.After(5 * time.Second):
			t.Fatal("wait did not return after the tracked task released")
		}
	})

	t.Run("timeout reports false while task is still tracked", func(t *testing.T) {
		rt := NewAPIRuntime(&APIDeps{})
		rt.EnsureRuntime()
		done := rt.TrackBackgroundTask()

		assert.False(t, rt.WaitBackgroundTasks(100*time.Millisecond),
			"must report false when a task outlives the timeout")

		// After release, the counter drains to zero and the wait succeeds.
		done()
		assert.True(t, rt.WaitBackgroundTasks(5*time.Second))
	})
}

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

func TestBootstrapAPIWithOptsValidationAndWiring(t *testing.T) {
	t.Run("nil config", func(t *testing.T) {
		deps, rt, err := BootstrapAPIWithOpts(nil, "", nil, &commandutil.DependenciesOptions{})
		require.ErrorContains(t, err, "config cannot be nil")
		require.Nil(t, deps)
		require.Nil(t, rt)
	})
	t.Run("dependency construction error", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		cfg.Database.Type = "unsupported"
		cfg.Database.DSN = ":memory:"
		deps, rt, err := BootstrapAPIWithOpts(cfg, "", nil, &commandutil.DependenciesOptions{})
		require.ErrorContains(t, err, "failed to initialize database")
		require.Nil(t, deps)
		require.Nil(t, rt)
	})
	for _, injected := range []bool{false, true} {
		name := "default dependencies"
		if injected {
			name = "injected scraper registry"
		}
		t.Run(name, func(t *testing.T) {
			cfg := config.DefaultConfig(nil, nil)
			cfg.Database.DSN = ":memory:"
			cfg.System.TempDir = t.TempDir()
			cfg.System.VersionCheckEnabled = false
			var opts *commandutil.DependenciesOptions
			registry := scraperutil.NewScraperRegistry()
			if injected {
				opts = &commandutil.DependenciesOptions{ScraperRegistry: registry}
			}
			deps, rt, err := BootstrapAPIWithOpts(cfg, "", nil, opts)
			require.NoError(t, err)
			require.NotNil(t, deps)
			require.NotNil(t, rt)
			t.Cleanup(func() { rt.Shutdown(); require.NoError(t, deps.CoreDeps.Close()) })
			require.Same(t, cfg, deps.CoreDeps.GetConfig())
			require.NotNil(t, deps.JobStore)
			require.NotNil(t, deps.TokenStore)
			require.NotNil(t, deps.Repos.MovieRepo)
			if injected {
				require.Same(t, registry, deps.CoreDeps.GetRegistry())
			}
			require.Nil(t, rt.updateCheckerDone, "disabled version checking must not start outbound work")
			svc := rt.OfflineNameSync()
			require.NotNil(t, svc, "bootstrap must pin a service for the capable concrete repository even when disabled")
			select {
			case <-svc.Ready():
				t.Fatal("bootstrap must not start artifact initialization or the offline worker")
			default:
			}
		})
	}
}

func TestRuntimeWorkflowConstructionFailureIsReported(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Matching.RegexEnabled = true
	cfg.Matching.RegexPattern = "["
	rt := NewAPIRuntime(&APIDeps{})
	rt.ReplaceReloadable(cfg, scraperutil.NewScraperRegistry())
	require.Nil(t, rt.GetWorkflow())
	require.Nil(t, rt.NewMatcher())
	require.Nil(t, rt.GetPosterGen())
	wf, err := rt.GetBatchWorkflow("job")
	require.Nil(t, wf)
	require.ErrorContains(t, err, "workflow factory not available")
	wf, err = rt.Snapshot().ScanOnlyWorkflow()
	require.Nil(t, wf)
	require.ErrorContains(t, err, "workflow factory not available")
}

func TestRuntimePartialWiringKeepsScanAvailable(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Matching.Extensions = []string{".mp4"}
	cfg.Matching.MinSizeMB = 0
	rt := NewAPIRuntime(&APIDeps{})
	rt.ReplaceReloadable(cfg, scraperutil.NewScraperRegistry())
	require.Nil(t, rt.GetWorkflow(), "missing movie repository must prevent scrape-only workflow construction")
	batch, err := rt.GetBatchWorkflow("fixture-job")
	require.Nil(t, batch)
	require.ErrorContains(t, err, "scraper must not be nil for full workflow")
	scan, err := rt.Snapshot().ScanOnlyWorkflow()
	require.NoError(t, err)
	require.NotNil(t, scan, "scan-only remains available without the movie repository")

	dir := t.TempDir()
	path := filepath.Join(dir, "ABC-123.mp4")
	require.NoError(t, os.WriteFile(path, []byte("local scanner fixture"), 0o600))
	result, err := scan.ScanAndMatch(t.Context(), workflow.ScanAndMatchCmd{Directory: dir})
	require.NoError(t, err)
	require.Len(t, result.Files, 1)
	require.Equal(t, path, result.Files[0].Path)
	require.Equal(t, "ABC-123", result.Files[0].MovieID)
}

func TestRuntimePosterManagerConstructionFailureIsNotCached(t *testing.T) {
	state := NewRuntimeState()
	calls := 0
	for i := 0; i < 2; i++ {
		require.Nil(t, state.GetPosterManager(func() poster.PosterManagerInterface { calls++; return nil }))
	}
	require.Equal(t, 2, calls, "failed construction must be retried rather than cached")
}

func TestRuntimeShutdownReturnsWhenHubDoesNotExit(t *testing.T) {
	state := NewRuntimeState()
	cancelled := false
	state.wsHubCancel = func() { cancelled = true }
	state.wsHubShutdown = make(chan struct{})
	started := time.Now()
	state.Shutdown()
	require.True(t, cancelled)
	require.Nil(t, state.wsHubCancel)
	require.Nil(t, state.wsHubShutdown)
	elapsed := time.Since(started)
	require.GreaterOrEqual(t, elapsed, 450*time.Millisecond, "shutdown must wait for the hub before abandoning it")
	require.Less(t, elapsed, 3*time.Second, "a stuck hub must not block shutdown indefinitely")
	state.Shutdown()
}

func TestBootstrapAPI_NilConfig(t *testing.T) {
	_, _, err := BootstrapAPI(nil, "", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "config cannot be nil")
}

func TestInvalidateWorkflowCachesOnRuntime(t *testing.T) {
	t.Run("returns function that calls InvalidateWorkflowCaches", func(t *testing.T) {
		deps := &APIDeps{}
		rt := NewAPIRuntime(deps)
		fn := InvalidateWorkflowCachesOnRuntime(rt)
		assert.NotPanics(t, fn, "Returned function should not panic")
	})

	t.Run("invalidates caches on deps with factories", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		cfg.Database.DSN = ":memory:"
		db, err := database.New(database.ConfigFromAppConfig(cfg))
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		require.NoError(t, db.RunMigrationsOnStartup(context.Background()))

		_, err = config.Prepare(cfg)
		require.NoError(t, err)

		registry := scraperutil.NewScraperRegistry()
		repos := db.Repositories()

		deps := &APIDeps{
			CoreDeps: &commandutil.CoreDeps{
				ScraperRegistry: registry,
				DB:              db,
			},
			Repos: repos,
		}
		rt := NewAPIRuntime(deps)
		rt.SetConfig(cfg)
		rt.InitAPIConfig()

		// Build the factory so caches exist
		factory, err := rt.getWorkflowFactory()
		require.NoError(t, err)
		require.NotNil(t, factory)

		fn := InvalidateWorkflowCachesOnRuntime(rt)
		assert.NotPanics(t, fn)
	})
}

func TestAPIRuntime_ReplaceReloadable_NilConfig(t *testing.T) {
	deps := &APIDeps{}
	rt := NewAPIRuntime(deps)

	// ReplaceReloadable(nil, ...) should panic — nil config is a programming error
	assert.Panics(t, func() {
		rt.ReplaceReloadable(nil, nil)
	}, "ReplaceReloadable should panic when called with nil config")
}

func TestRuntimeState_Shutdown_NilHub(t *testing.T) {
	rt := NewRuntimeState()
	// Shutdown with no hub should complete without blocking
	done := make(chan struct{})
	go func() {
		rt.Shutdown()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Shutdown with nil hub should complete immediately")
	}
}

func TestHashProxyConfig_UnmarshallableInput(t *testing.T) {
	_, err := HashProxyConfig(make(chan int))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "hash proxy config")
}

func TestAPIDeps_GetWorkflowFactory_ConcurrentDoubleCheck(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = ":memory:"
	db, err := database.New(database.ConfigFromAppConfig(cfg))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))

	_, err = config.Prepare(cfg)
	require.NoError(t, err)

	registry := scraperutil.NewScraperRegistry()
	repos := db.Repositories()

	deps := &APIDeps{
		CoreDeps: &commandutil.CoreDeps{
			ScraperRegistry: registry,
			DB:              db,
		},
		Repos: repos,
	}
	rt := NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	rt.InitAPIConfig()

	// Hit getWorkflowFactory from multiple goroutines to exercise the double-check path
	var wg sync.WaitGroup
	errs := make([]error, 10)
	factories := make([]*workflow.WorkflowFactory, 10)

	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			f, err := rt.getWorkflowFactory()
			factories[idx] = f
			errs[idx] = err
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		require.NoError(t, err, "goroutine %d should succeed", i)
		assert.NotNil(t, factories[i], "goroutine %d should get factory", i)
	}

	// All should return the same cached factory
	for i := 1; i < 10; i++ {
		assert.Equal(t, factories[0], factories[i], "goroutine %d should get same factory", i)
	}
}

func TestAPIDeps_GetScanOnlyWorkflowFactory_ConcurrentDoubleCheck(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = ":memory:"
	db, err := database.New(database.ConfigFromAppConfig(cfg))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))

	_, err = config.Prepare(cfg)
	require.NoError(t, err)

	registry := scraperutil.NewScraperRegistry()
	repos := db.Repositories()

	deps := &APIDeps{
		CoreDeps: &commandutil.CoreDeps{
			ScraperRegistry: registry,
			DB:              db,
		},
		Repos: repos,
	}
	rt := NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	rt.InitAPIConfig()

	// Per DEEP-8: single factory — test concurrent access to getWorkflowFactory
	var wg sync.WaitGroup
	errs := make([]error, 10)
	factories := make([]*workflow.WorkflowFactory, 10)

	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			f, err := rt.getWorkflowFactory()
			factories[idx] = f
			errs[idx] = err
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		require.NoError(t, err, "goroutine %d should succeed", i)
	}
	for i := 1; i < 10; i++ {
		assert.Equal(t, factories[0], factories[i])
	}
}

func TestAPIDeps_GetScrapeOnlyWorkflowFactory_ConcurrentDoubleCheck(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = ":memory:"
	db, err := database.New(database.ConfigFromAppConfig(cfg))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))

	_, err = config.Prepare(cfg)
	require.NoError(t, err)

	registry := scraperutil.NewScraperRegistry()
	repos := db.Repositories()

	deps := &APIDeps{
		CoreDeps: &commandutil.CoreDeps{
			ScraperRegistry: registry,
			DB:              db,
		},
		Repos: repos,
	}
	rt := NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	rt.InitAPIConfig()

	// Per DEEP-8: single factory produces all workflow modes concurrently
	var wg sync.WaitGroup
	workflows := make([]workflow.WorkflowInterface, 10)
	errs2 := make([]error, 10)

	factory, err := rt.getWorkflowFactory()
	require.NoError(t, err)

	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			workflows[idx], errs2[idx] = factory.NewScrapeOnlyWorkflow()
		}(i)
	}
	wg.Wait()

	for i, err := range errs2 {
		require.NoError(t, err, "goroutine %d should succeed", i)
	}
	for i := range workflows {
		assert.NotNil(t, workflows[i], "goroutine %d should get workflow", i)
	}
}

func TestPathValidator_Validate_StatPermissionError(t *testing.T) {
	tempDir := t.TempDir()

	// Create a memmap fs validator that will fail on Stat with a non-NotExist error
	// We use a custom Fs that returns a permission error on Stat
	fs := &statErrorFs{delegate: afero.NewOsFs(), err: os.ErrPermission}

	v := NewPathValidatorWithUNC(fs, []string{tempDir}, nil, false, nil)
	_, err := v.ValidateDir(tempDir)
	require.Error(t, err)
	// The error should be ErrPathInvalid (not ErrPathNotExist)
}

// statErrorFs wraps an afero.Fs and returns a custom error on Stat calls.
type statErrorFs struct {
	delegate afero.Fs
	err      error
}

func (f *statErrorFs) Create(name string) (afero.File, error) {
	return f.delegate.Create(name)
}

func (f *statErrorFs) Mkdir(name string, perm os.FileMode) error {
	return f.delegate.Mkdir(name, perm)
}

func (f *statErrorFs) MkdirAll(name string, perm os.FileMode) error {
	return f.delegate.MkdirAll(name, perm)
}

func (f *statErrorFs) Open(name string) (afero.File, error) {
	return f.delegate.Open(name)
}

func (f *statErrorFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	return f.delegate.OpenFile(name, flag, perm)
}

func (f *statErrorFs) Remove(name string) error {
	return f.delegate.Remove(name)
}

func (f *statErrorFs) RemoveAll(name string) error {
	return f.delegate.RemoveAll(name)
}

func (f *statErrorFs) Rename(oldname, newname string) error {
	return f.delegate.Rename(oldname, newname)
}

func (f *statErrorFs) Stat(name string) (os.FileInfo, error) {
	return nil, f.err
}

func (f *statErrorFs) Name() string {
	return f.delegate.Name()
}

func (f *statErrorFs) Chmod(name string, perm os.FileMode) error {
	return f.delegate.Chmod(name, perm)
}

func (f *statErrorFs) Chtimes(name string, atime, mtime time.Time) error {
	return f.delegate.Chtimes(name, atime, mtime)
}

func (f *statErrorFs) Chown(name string, uid, gid int) error {
	return f.delegate.Chown(name, uid, gid)
}

func TestBootstrapAPI_EmitEventError(t *testing.T) {
	mockBootstrapRelease(t)
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = ":memory:"
	cfg.System.VersionCheckEnabled = true
	cfg.System.VersionCheckIntervalHours = 24

	coreDeps, err := commandutil.NewDependencies(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = coreDeps.Close() })
	// Make event persistence fail deterministically, instead of relying on a
	// possibly unready database. The rest of the bootstrap must still succeed.
	require.NoError(t, coreDeps.DB.Migrator().DropTable(&models.Event{}))
	deps, rt, err := bootstrapAPIDeps(cfg, "config.yaml", nil, coreDeps)
	require.NoError(t, err)
	require.NotNil(t, deps)
	require.NotNil(t, rt)
	t.Cleanup(rt.Shutdown)
	assert.NotNil(t, deps.EventEmitter)
	assert.NotNil(t, deps.JobStore)
	assert.NotNil(t, rt.updateCheckerDone)
	assert.False(t, coreDeps.DB.Migrator().HasTable(&models.Event{}))
	emitted, failed := deps.EventEmitter.Stats()
	assert.Zero(t, emitted)
	assert.Equal(t, int64(1), failed, "bootstrap must attempt the startup event and tolerate its write failure")
}

func TestRuntimeState_Shutdown_WithActiveHub(t *testing.T) {
	rt := NewRuntimeState()
	hub := rt.ResetWebSocketHub()
	require.NotNil(t, hub)

	// Shutdown should complete within a reasonable time
	done := make(chan struct{})
	go func() {
		rt.Shutdown()
		close(done)
	}()

	select {
	case <-done:
		// Success
	case <-time.After(2 * time.Second):
		t.Fatal("Shutdown should complete within 2 seconds")
	}
}

// TestAPIRuntime_ReloadConfig_NilCoreDepsGuard covers the CoreDeps == nil
// guard (line 59-61): when ReplaceReloadable was never called, CoreDeps is
// still nil and ReloadConfig must refuse.
func TestAPIRuntime_ReloadConfig_NilCoreDepsGuard(t *testing.T) {
	deps := &APIDeps{CoreDeps: nil}
	rt := NewAPIRuntime(deps)
	cfg := config.DefaultConfig(nil, nil)
	err := rt.ReloadConfig(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "CoreDeps is not initialized")
}

// TestAPIRuntime_ReloadConfig_DumpErrWarned covers the dumpErr != nil warn
// branch (line 71-75): when the dump path is corrupt, OpenR18DevDumpLookup
// surfaces an error that is logged at warn but reload continues.
func TestAPIRuntime_ReloadConfig_DumpErrWarned(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Metadata.R18DevDump.Enabled = true
	// Point at a corrupt (non-SQLite) file so OpenR18DevDumpLookup returns an error.
	corrupt := filepath.Join(t.TempDir(), "corrupt.db")
	require.NoError(t, os.WriteFile(corrupt, []byte("not sqlite"), 0o600))
	cfg.Metadata.R18DevDump.Path = corrupt

	deps := &APIDeps{}
	rt := NewAPIRuntime(deps)
	rt.ReplaceReloadable(cfg, scraperutil.NewScraperRegistry())

	// ReloadConfig must succeed despite the broken dump (warn + HTTP fallback).
	err := rt.ReloadConfig(cfg)
	require.NoError(t, err, "broken dump should warn but not abort reload")
}

func TestAPIDeps_Shutdown(t *testing.T) {
	t.Run("cancels server context", func(t *testing.T) {
		deps := &APIDeps{}
		rt := NewAPIRuntime(deps)
		ctx := rt.ServerCtx()
		require.NotNil(t, ctx)
		require.NoError(t, ctx.Err())

		rt.Shutdown()

		// After shutdown, the context should be cancelled
		<-ctx.Done()
		assert.Error(t, ctx.Err())
	})
}

func TestAPIDeps_GetPosterManager_NilConfig(t *testing.T) {
	deps := &APIDeps{
		CoreDeps: &commandutil.CoreDeps{
			ScraperRegistry: scraperutil.NewScraperRegistry(),
		},
	}
	// No config set on CoreDeps
	rt := NewAPIRuntime(deps)
	pm := rt.GetPosterManager()
	assert.Nil(t, pm)
}

func TestAPIDeps_ServerCtx_Cancellation(t *testing.T) {
	deps := &APIDeps{}
	rt := NewAPIRuntime(deps)
	ctx := rt.ServerCtx()

	// Start a goroutine that waits on the context
	done := make(chan struct{})
	go func() {
		<-ctx.Done()
		close(done)
	}()

	rt.Shutdown()

	select {
	case <-done:
		// Context was cancelled as expected
	case <-time.After(time.Second):
		t.Fatal("ServerCtx was not cancelled after Shutdown")
	}
}

func newHotReloadRaceConfig(host string, port, maxFilesPerScan int) *config.Config {
	return &config.Config{
		Server: config.ServerConfig{Host: host, Port: port},
		API: config.APIConfig{
			Security: config.SecurityConfig{
				MaxFilesPerScan: maxFilesPerScan,
			},
		},
		Logging: config.LoggingConfig{Level: "info"},
	}
}

func newHotReloadRaceRuntime(t *testing.T, cfg *config.Config) *APIRuntime {
	t.Helper()
	deps := &APIDeps{
		CoreDeps: &commandutil.CoreDeps{ScraperRegistry: scraperutil.NewScraperRegistry()},
	}
	rt := NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	rt.InitAPIConfig()
	return rt
}

// TestHotReload_Race_Window1_NewCfg_OldAPIConfig demonstrates that a concurrent
// request can observe the new config/registry (published by ReplaceReloadable)
// alongside the still-old APIConfig snapshot, before invalidateFactories runs.
func TestHotReload_Race_Window1_NewCfg_OldAPIConfig(t *testing.T) {
	cfgA := newHotReloadRaceConfig("hostA", 1111, 100)
	cfgB := newHotReloadRaceConfig("hostB", 2222, 200)
	rt := newHotReloadRaceRuntime(t, cfgA)

	cfgSwapped := make(chan struct{})
	proceed := make(chan struct{})
	rt.reloadPauseAfterRegistry = func() {
		close(cfgSwapped)
		<-proceed
	}

	reloadDone := make(chan error, 1)
	go func() { reloadDone <- rt.ReloadConfig(cfgB) }()

	<-cfgSwapped

	// Frozen mid-reload: CoreDeps has published the new cfg/registry, but
	// invalidateFactories has not yet refreshed the APIConfig snapshot. A
	// request reading both must see them agree.
	gotCfg := rt.deps.CoreDeps.GetConfig()
	gotAPICfg := rt.GetAPIConfig()
	require.Equal(t, gotCfg.Server.Port, gotAPICfg.Port,
		"race window 1: published cfg/registry (port %d) and APIConfig snapshot (port %d) disagree mid-reload",
		gotCfg.Server.Port, gotAPICfg.Port)

	close(proceed)
	require.NoError(t, <-reloadDone)
}

// TestHotReload_Race_Window2_NewAPIConfig_OldFactory demonstrates that a
// concurrent request can observe the new APIConfig snapshot (published inside
// invalidateFactories) alongside a still-cached workflow factory built from the
// old config, before the factory cache is invalidated.
func TestHotReload_Race_Window2_NewAPIConfig_OldFactory(t *testing.T) {
	cfgA := newHotReloadRaceConfig("hostA", 1111, 100)
	cfgB := newHotReloadRaceConfig("hostB", 2222, 200)
	rt := newHotReloadRaceRuntime(t, cfgA)

	// Pre-build and cache the workflow factory from cfgA. Its MaxFilesPerScan
	// (derived from cfg.API.Security.MaxFilesPerScan) is 100.
	factoryA, err := rt.getWorkflowFactory()
	require.NoError(t, err)
	require.NotNil(t, factoryA)
	require.Equal(t, 100, factoryA.MaxFilesPerScan(), "precondition: cached factory built from cfgA")

	apiCfgSwapped := make(chan struct{})
	proceed := make(chan struct{})
	rt.reloadPauseAfterAPICfg = func() {
		close(apiCfgSwapped)
		<-proceed
	}

	reloadDone := make(chan error, 1)
	go func() { reloadDone <- rt.ReloadConfig(cfgB) }()

	<-apiCfgSwapped

	// Frozen mid-reload: the APIConfig snapshot is already new (cfgB), but the
	// cached workflow factory is still the one built from cfgA — it has not been
	// invalidated yet. A request reading both executes with a stale factory.
	gotAPICfg := rt.GetAPIConfig()
	factory, err := rt.getWorkflowFactory()
	require.NoError(t, err)
	require.NotNil(t, factory)
	require.Equal(t, gotAPICfg.MaxFilesPerScan, factory.MaxFilesPerScan(),
		"race window 2: new APIConfig (MaxFilesPerScan %d) and cached workflow factory (MaxFilesPerScan %d) disagree mid-reload",
		gotAPICfg.MaxFilesPerScan, factory.MaxFilesPerScan())

	close(proceed)
	require.NoError(t, <-reloadDone)
}

// TestHotReload_Race_Stress is a fixed-code regression guard: many concurrent
// readers using Snapshot() (the fix's reader contract) and a reloader swapping
// between two configs via the atomic ReplaceReloadable. Under -race it verifies
// no memory race, and the invariant (snapshot cfg port == snapshot APIConfig
// port) must never be violated — the snapshot holds reloadMu.RLock across both
// reads, so it always observes a single consistent epoch.
func TestHotReload_Race_Stress(t *testing.T) {
	cfgA := newHotReloadRaceConfig("hostA", 1111, 100)
	cfgB := newHotReloadRaceConfig("hostB", 2222, 200)
	rt := newHotReloadRaceRuntime(t, cfgA)

	var wg sync.WaitGroup
	stop := make(chan struct{})

	const readers = 8
	wg.Add(readers)
	for i := 0; i < readers; i++ {
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				snap := rt.Snapshot()
				if snap.cfg.Server.Port != snap.apiCfg.Port {
					t.Errorf("race: snapshot cfg port %d != APIConfig port %d", snap.cfg.Server.Port, snap.apiCfg.Port)
					return
				}
			}
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			cfg := cfgA
			if i%2 == 1 {
				cfg = cfgB
			}
			rt.ReplaceReloadable(cfg, scraperutil.NewScraperRegistry())
		}
		close(stop)
	}()

	wg.Wait()
}

// TestHotReload_Race_CrossAccessor_SnapshotIsConsistent demonstrates the
// cross-accessor race that Snapshot() closes (issue #44, Phase 3): a handler
// that reads GetAPIConfig() and then getWorkflowFactory() separately can observe
// a reload landing between the two calls — new APIConfig with an old cached
// factory, or vice versa. Taking one Snapshot() and reading both from it pins a
// single epoch, so apiCfg and the factory's config-derived MaxFilesPerScan
// always agree.
//
// The raw cross-accessor path is exposed here only as a contrast and is gated
// behind a flag (it is inherently racy by design); the snapshot path is the
// supported contract and must never disagree.
func TestHotReload_Race_CrossAccessor_SnapshotIsConsistent(t *testing.T) {
	cfgA := newHotReloadRaceConfig("hostA", 1111, 100)
	cfgB := newHotReloadRaceConfig("hostB", 2222, 200)
	rt := newHotReloadRaceRuntime(t, cfgA)

	var wg sync.WaitGroup
	stop := make(chan struct{})

	const readers = 8
	wg.Add(readers)
	for i := 0; i < readers; i++ {
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				snap := rt.Snapshot()
				factory, err := snap.WorkflowFactory()
				if err != nil {
					continue // factory unavailable this iteration; not a consistency failure
				}
				if snap.apiCfg.MaxFilesPerScan != factory.MaxFilesPerScan() {
					t.Errorf("snapshot: APIConfig MaxFilesPerScan %d != factory MaxFilesPerScan %d",
						snap.apiCfg.MaxFilesPerScan, factory.MaxFilesPerScan())
					return
				}
			}
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			cfg := cfgA
			if i%2 == 1 {
				cfg = cfgB
			}
			rt.ReplaceReloadable(cfg, scraperutil.NewScraperRegistry())
		}
		close(stop)
	}()

	wg.Wait()
}

// TestReplaceReloadable_FiresPauseAfterRegistry covers the test-only
// reloadPauseAfterRegistry seam on the ReplaceReloadable path (distinct from
// ReloadConfig's seam). It asserts the seam fires after the atomic publish so
// the new cfg/registry are already visible when it runs.
func TestReplaceReloadable_FiresPauseAfterRegistry(t *testing.T) {
	cfgA := newHotReloadRaceConfig("hostA", 1111, 100)
	cfgB := newHotReloadRaceConfig("hostB", 2222, 200)
	rt := newHotReloadRaceRuntime(t, cfgA)

	fired := make(chan struct{})
	rt.reloadPauseAfterRegistry = func() {
		require.Equal(t, "hostB", rt.deps.CoreDeps.GetConfig().Server.Host,
			"seam must fire after the cfg/registry are published")
		close(fired)
	}

	rt.ReplaceReloadable(cfgB, scraperutil.NewScraperRegistry())
	require.NotNil(t, rt.GetAPIConfig(), "APIConfig must be rebuilt after ReplaceReloadable")
	select {
	case <-fired:
	default:
		t.Fatal("reloadPauseAfterRegistry seam did not fire")
	}
}

func TestCloseAfterHTTPDrainWithoutCoreDependencies(t *testing.T) {
	// A partially initialized runtime can own cancellation/token cleanup without
	// having acquired a database or scraper registry yet.
	rt := NewAPIRuntime(&APIDeps{})
	ctx := rt.ServerCtx()
	require.NoError(t, rt.CloseAfterHTTPDrain(time.Second))
	require.Error(t, ctx.Err(), "partial initialization must still cancel runtime work")
	require.Nil(t, rt.TrackServerTask(), "cleanup must close new task admission")
	require.NoError(t, rt.CloseAfterHTTPDrain(time.Second))
}

func newCandidateGCCoreDepsPR260(t *testing.T) (*config.Config, *commandutil.CoreDeps) {
	t.Helper()
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = ":memory:"
	cfg.System.VersionCheckEnabled = false
	cfg.System.ImageCacheEnabled = false
	cfg.Metadata.ActressDatabase.CandidateRetentionDays = 30
	deps, err := commandutil.NewDependencies(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = deps.Close() })
	return cfg, deps
}

func TestBootstrapAPIDepsPrunesStaleCandidatesPR260(t *testing.T) {
	cfg, coreDeps := newCandidateGCCoreDepsPR260(t)
	staleAt := time.Now().AddDate(0, 0, -60)
	candidate := &models.Actress{JapaneseName: "stale", Origin: "scrape", CreatedAt: staleAt, UpdatedAt: staleAt}
	require.NoError(t, coreDeps.DB.Repositories().ActressRepo.Create(context.Background(), candidate))
	deps, rt, err := bootstrapAPIDeps(cfg, "", nil, coreDeps)
	require.NoError(t, err)
	t.Cleanup(rt.Shutdown)
	remaining, err := deps.Repos.ActressRepo.CountCandidates(context.Background())
	require.NoError(t, err)
	require.Zero(t, remaining)
}

func TestBootstrapAPIDepsContinuesWhenCandidatePruneFailsPR260(t *testing.T) {
	cfg, coreDeps := newCandidateGCCoreDepsPR260(t)
	require.NoError(t, coreDeps.DB.Migrator().DropTable(&models.Actress{}))
	_, rt, err := bootstrapAPIDeps(cfg, "", nil, coreDeps)
	require.NoError(t, err)
	t.Cleanup(rt.Shutdown)
}

func TestReloadRegistryPartialConstructionRetainsDumpUntilShutdown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dump.db")
	dump := "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\n"
	_, err := r18devdump.Import(context.Background(), strings.NewReader(dump), path, r18devdump.ImportOptions{})
	require.NoError(t, err)
	oldConfig := newHotReloadRaceConfig("old", 1000, 10)
	rt := newHotReloadRaceRuntime(t, oldConfig)
	t.Cleanup(func() { require.NoError(t, rt.deps.CoreDeps.Close()) })
	oldRegistry := rt.deps.CoreDeps.GetRegistry()
	oldScraper := &lifecycleCountingScraper{}
	oldRegistry.RegisterInstance(oldScraper)
	var stores []*r18devdump.Store
	var scrapers []*lifecycleCountingScraper
	for _, port := range []int{2000, 3000} {
		cfg := newHotReloadRaceConfig("new", port, 20)
		cfg.Metadata.R18DevDump = config.R18DevDumpConfig{Enabled: true, Path: path}
		reg := scraperutil.NewScraperRegistry()
		good := &lifecycleCountingScraper{}
		scrapers = append(scrapers, good)
		attempted := false
		reg.Register(scraperutil.ScraperRegistration{
			Name: "broken",
			Constructor: func(deps scraperutil.ScraperDeps) (models.Scraper, error) {
				attempted = true
				require.NotNil(t, deps.R18DevDump)
				return nil, errors.New("constructor unavailable")
			},
		})
		reg.Register(scraperutil.ScraperRegistration{
			Name: "lifecycle",
			Constructor: func(deps scraperutil.ScraperDeps) (models.Scraper, error) {
				store, ok := deps.R18DevDump.(*r18devdump.Store)
				require.True(t, ok)
				stores = append(stores, store)
				return good, nil
			},
		})
		require.NoError(t, rt.WithReloadLock(func() error { return rt.reloadConfigLocked(cfg, reg) }))
		require.True(t, attempted)
		require.Same(t, cfg, rt.deps.CoreDeps.GetConfig())
		require.Same(t, reg, rt.deps.CoreDeps.GetRegistry())
		require.Equal(t, port, rt.GetAPIConfig().Port)
		require.Len(t, reg.GetAllInstances(), 1)
		require.Zero(t, oldScraper.closes.Load())
		for _, scraper := range scrapers {
			require.Zero(t, scraper.closes.Load())
		}
		for _, store := range stores {
			stats, err := store.Stats(context.Background())
			require.NoError(t, err)
			require.EqualValues(t, 1, stats.RowCount)
		}
	}
	require.NoError(t, rt.deps.CoreDeps.Close())
	require.EqualValues(t, 1, oldScraper.closes.Load())
	for _, scraper := range scrapers {
		require.EqualValues(t, 1, scraper.closes.Load())
	}
	for _, store := range stores {
		_, err := store.Stats(context.Background())
		require.ErrorContains(t, err, "database is closed")
	}
}

func TestRuntimeState_Shutdown(t *testing.T) {
	t.Run("no-op when no WebSocket hub", func(t *testing.T) {
		rt := NewRuntimeState()
		assert.NotPanics(t, func() {
			rt.Shutdown()
		}, "Shutdown on empty RuntimeState should not panic")
	})

	t.Run("stops WebSocket hub", func(t *testing.T) {
		rt := NewRuntimeState()
		hub := rt.ResetWebSocketHub()
		require.NotNil(t, hub, "ResetWebSocketHub should return a hub")
		require.NotNil(t, rt.wsHubShutdown, "Shutdown channel should be set")

		shutdownDone := make(chan struct{})
		go func() {
			rt.Shutdown()
			close(shutdownDone)
		}()

		select {
		case <-shutdownDone:
		case <-time.After(2 * time.Second):
			t.Fatal("Shutdown did not complete within 2 seconds")
		}

		assert.Nil(t, rt.wsHubCancel, "WebSocket hub cancel should be cleared after shutdown")
		assert.Nil(t, rt.wsHubShutdown, "WebSocket hub shutdown channel should be cleared")
	})
}

func TestRuntimeState_SetWebSocketHubForTesting(t *testing.T) {
	rt := NewRuntimeState()
	testHub := ws.NewHub()

	rt.SetWebSocketHubForTesting(testHub)
	assert.Equal(t, testHub, rt.WebSocketHub(), "SetWebSocketHubForTesting should set the hub")
}

func TestRuntimeState_SetWebSocketUpgraderForTesting(t *testing.T) {
	rt := NewRuntimeState()
	testUpgrader := websocket.Upgrader{
		ReadBufferSize: 512,
	}

	rt.SetWebSocketUpgraderForTesting(testUpgrader)
	got := rt.WebSocketUpgrader()
	assert.Equal(t, testUpgrader.ReadBufferSize, got.ReadBufferSize, "SetWebSocketUpgraderForTesting should set the upgrader")
}

func TestRuntimeState_ConcurrentAccess(t *testing.T) {
	rt := NewRuntimeState()

	done := make(chan bool)

	go func() {
		for i := 0; i < 100; i++ {
			_ = rt.WebSocketHub()
			_ = rt.WebSocketUpgrader()
		}
		done <- true
	}()

	go func() {
		for i := 0; i < 100; i++ {
			rt.SetWebSocketUpgrader(websocket.Upgrader{})
		}
		done <- true
	}()

	go func() {
		for i := 0; i < 100; i++ {
			_ = rt.WebSocketHub()
		}
		done <- true
	}()

	for i := 0; i < 3; i++ {
		<-done
	}
}

func TestRuntimeState_WithConfigUpdateLock(t *testing.T) {
	rt := NewRuntimeState()
	counter := 0
	done := make(chan struct{}, 2)
	for range 2 {
		go func() {
			for range 50 {
				rt.WithConfigUpdateLock(func() {
					counter++
				})
			}
			done <- struct{}{}
		}()
	}
	<-done
	<-done
	if counter != 100 {
		t.Fatalf("expected 100, got %d", counter)
	}
}

type lifecycleCountingScraper struct {
	models.Scraper
	closes atomic.Int32
}

func (s *lifecycleCountingScraper) Name() string { return "lifecycle" }

func (s *lifecycleCountingScraper) Close() error { s.closes.Add(1); return nil }

func TestCloseAfterHTTPDrainJoinsLegacyTaskBeforeRetiredRegistryClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		old := scraperutil.NewScraperRegistry()
		s := &lifecycleCountingScraper{}
		old.RegisterInstance(s)
		deps := &commandutil.CoreDeps{ScraperRegistry: old}
		rt := NewAPIRuntime(&APIDeps{CoreDeps: deps})
		rt.EnsureRuntime()
		done := rt.TrackBackgroundTask()
		rt.ReplaceReloadable(&config.Config{}, scraperutil.NewScraperRegistry())
		stopped := make(chan error, 1)
		go func() { stopped <- rt.CloseAfterHTTPDrain(time.Minute) }()
		synctest.Wait()
		require.Zero(t, s.closes.Load())
		require.Error(t, rt.ServerCtx().Err())
		done()
		synctest.Wait()
		require.NoError(t, <-stopped)
		require.EqualValues(t, 1, s.closes.Load())
		require.NoError(t, rt.CloseAfterHTTPDrain(time.Minute))
		require.EqualValues(t, 1, s.closes.Load())
	})
}

func TestCloseAfterHTTPDrainTimeoutKeepsDependenciesAlive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reg := scraperutil.NewScraperRegistry()
		s := &lifecycleCountingScraper{}
		reg.RegisterInstance(s)
		rt := NewAPIRuntime(&APIDeps{CoreDeps: &commandutil.CoreDeps{ScraperRegistry: reg}})
		rt.EnsureRuntime()
		done := rt.TrackBackgroundTask()
		require.ErrorContains(t, rt.CloseAfterHTTPDrain(time.Second), "dependencies remain open")
		require.Zero(t, s.closes.Load())
		done()
		require.NoError(t, rt.CloseAfterHTTPDrain(time.Second))
		require.EqualValues(t, 1, s.closes.Load())
	})
}

func TestServerTaskShutdownJoinsBeforeDependencyClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewTokenStore().(*tokenStore)
		rt := NewAPIRuntime(&APIDeps{TokenStore: store})
		release := rt.TrackServerTask()
		require.NotNil(t, release)
		stopped := make(chan struct{})
		go func() { rt.Shutdown(); close(stopped) }()
		synctest.Wait()
		require.Error(t, rt.ServerCtx().Err())
		require.Nil(t, rt.TrackServerTask(), "late admission must be rejected")
		select {
		case <-stopped:
			t.Fatal("shutdown returned before task cleanup")
		default:
		}
		select {
		case <-store.done:
			t.Fatal("dependency closed before task cleanup")
		default:
		}
		require.False(t, rt.WaitBackgroundTasks(time.Millisecond))
		release()
		synctest.Wait()
		select {
		case <-stopped:
		default:
			t.Fatal("shutdown failed to join")
		}
		select {
		case <-store.done:
		default:
			t.Fatal("dependency was not closed")
		}
		require.True(t, rt.WaitBackgroundTasks(time.Second))
		rt.Shutdown()
	})
}

func TestServerTaskConcurrentAdmissionAndShutdown(t *testing.T) {
	for range 100 {
		rt := NewAPIRuntime(&APIDeps{})
		start := make(chan struct{})
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				<-start
				if done := rt.TrackServerTask(); done != nil {
					<-rt.ServerCtx().Done()
					done()
				}
			})
		}
		wg.Go(func() { <-start; rt.Shutdown() })
		close(start)
		wg.Wait()
		require.Nil(t, rt.TrackServerTask())
	}
}

func TestStartupSweepLaunchDoesNotBlockBootstrap(t *testing.T) {
	const (
		root   = "/blocked-ledger-root"
		dest   = root + "/poster.jpg"
		backup = dest + ".dlbak.0123456789abcdef"
	)

	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll(root, 0o755))
	require.NoError(t, afero.WriteFile(base, backup, []byte("pre-crash"), 0o644))
	old := time.Now().Add(-time.Hour)
	require.NoError(t, base.Chtimes(backup, old, old))

	fs := &blockedStartupSweepFs{
		Fs:      base,
		dir:     root,
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	repo := &startupSweepDBFixture{
		rows: []models.BatchFileOperation{{
			ID:             1,
			GeneratedFiles: `{"roots":["/blocked-ledger-root"]}`,
			RevertStatus:   models.RevertStatusApplied,
		}},
		ctxSeen: make(chan context.Context, 1),
	}

	rt := NewAPIRuntime(&APIDeps{})
	rt.EnsureRuntime()
	serverCtx := rt.ServerCtx()
	rt.configureStartupSweep(fs, repo)
	require.True(t, rt.WaitBackgroundTasks(50*time.Millisecond),
		"bootstrap configuration must not run the sweep inline")
	t.Cleanup(func() {
		fs.releaseReadDir()
		rt.Shutdown()
		_ = rt.WaitBackgroundTasks(500 * time.Millisecond)
	})

	// This is the server-owned launch that happens after bootstrap has returned.
	// The launch call itself must complete while the sweep is blocked in ReadDir.
	launchReturned := make(chan struct{})
	go func() {
		rt.StartStartupSweep()
		close(launchReturned)
	}()
	select {
	case <-launchReturned:
	case <-time.After(250 * time.Millisecond):
		t.Fatal("startup sweep launch blocked bootstrap")
	}
	select {
	case <-fs.started:
	case <-time.After(250 * time.Millisecond):
		t.Fatal("startup sweep did not reach the blocked filesystem call")
	}

	select {
	case got := <-repo.ctxSeen:
		require.Same(t, serverCtx, got, "sweep must use the server lifetime context")
	case <-time.After(250 * time.Millisecond):
		t.Fatal("startup sweep did not begin its database scan")
	}
	require.False(t, rt.WaitBackgroundTasks(50*time.Millisecond),
		"the blocked sweep must remain outstanding after bootstrap returns")

	// A second server-construction call is still one-shot; it must not start a
	// second sweep while the first one is blocked.
	scansBeforeSecondLaunch := len(repo.scanContexts())
	rt.StartStartupSweep()
	fs.releaseReadDir()
	require.True(t, rt.WaitBackgroundTasks(500*time.Millisecond),
		"background startup sweep did not complete after the filesystem unblocked")
	contexts := repo.scanContexts()
	require.Len(t, contexts, scansBeforeSecondLaunch, "second launch must not start another sweep")
	require.GreaterOrEqual(t, len(contexts), 2, "cleanup prepass and fresh index must both finish")
	for _, got := range contexts {
		require.Same(t, serverCtx, got, "every ledger scan must use the server lifetime context")
	}

	got, err := afero.ReadFile(base, dest)
	require.NoError(t, err)
	require.Equal(t, []byte("pre-crash"), got, "the background task must still run sweep repair logic")
	exists, err := afero.Exists(base, backup)
	require.NoError(t, err)
	require.True(t, exists, "an unjournaled marker remains conservatively inspectable")

	rt.Shutdown()
	select {
	case <-serverCtx.Done():
	case <-time.After(250 * time.Millisecond):
		t.Fatal("startup sweep context was not cancelled by runtime shutdown")
	}
}

func TestStartStartupSweep_NilAndUnconfiguredAreNoop(t *testing.T) {
	var nilRuntime *APIRuntime
	nilRuntime.StartStartupSweep()
	startStartupSweep(nil, nil, nil)

	rt := NewAPIRuntime(&APIDeps{})
	rt.EnsureRuntime()
	rt.StartStartupSweep()
	require.True(t, rt.WaitBackgroundTasks(100*time.Millisecond))
	startStartupSweep(rt, nil, nil)
}

type blockedStartupSweepFs struct {
	afero.Fs
	dir         string
	started     chan struct{}
	release     chan struct{}
	startedOnce sync.Once
	releaseOnce sync.Once
}

func (f *blockedStartupSweepFs) Open(name string) (afero.File, error) {
	if filepath.Clean(name) == filepath.Clean(f.dir) {
		f.startedOnce.Do(func() { close(f.started) })
		<-f.release
	}
	return f.Fs.Open(name)
}

func (f *blockedStartupSweepFs) releaseReadDir() {
	f.releaseOnce.Do(func() { close(f.release) })
}

type startupSweepDBFixture struct {
	database.BatchFileOperationRepositoryInterface
	rows     []models.BatchFileOperation
	ctxSeen  chan context.Context
	ctxOnce  sync.Once
	ctxMu    sync.Mutex
	contexts []context.Context
}

func (r *startupSweepDBFixture) FindOperationsWithReplacements(context.Context) ([]models.BatchFileOperation, error) {
	return nil, nil
}

func (r *startupSweepDBFixture) FindOperationsWithLedger(ctx context.Context) ([]models.BatchFileOperation, error) {
	// Observe the lifetime context once without turning later ledger reads
	// (cleanup prepass followed by fresh index) into an unintended blocking seam.
	r.ctxOnce.Do(func() { r.ctxSeen <- ctx })
	r.ctxMu.Lock()
	r.contexts = append(r.contexts, ctx)
	r.ctxMu.Unlock()
	return r.rows, nil
}

func (r *startupSweepDBFixture) FindOperationsByDestination(context.Context, string) ([]models.BatchFileOperation, error) {
	return nil, nil
}

func (r *startupSweepDBFixture) scanContexts() []context.Context {
	r.ctxMu.Lock()
	defer r.ctxMu.Unlock()
	return append([]context.Context(nil), r.contexts...)
}

func TestStartupSweepShutdownJoinsPostCancellationCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{})
		canceled := make(chan struct{})
		cleanupRelease := make(chan struct{})
		finished := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(cleanupRelease) }) }
		repo := &startupSweepShutdownRepo{findReplacements: func(ctx context.Context) ([]models.BatchFileOperation, error) {
			close(started)
			<-ctx.Done()
			close(canceled)
			// Cancellation is observed before the worker has released its resources.
			<-cleanupRelease
			close(finished)
			return nil, ctx.Err()
		}}
		store := NewTokenStore().(*tokenStore)
		rt := NewAPIRuntime(&APIDeps{TokenStore: store})
		rt.configureStartupSweep(afero.NewMemMapFs(), repo)
		defer func() {
			release()
			rt.Shutdown()
			synctest.Wait()
		}()
		rt.StartStartupSweep()
		synctest.Wait()
		requireClosedStartupSweepSignal(t, started, "startup sweep did not enter the repository")

		stopped := make(chan struct{})
		go func() { rt.Shutdown(); close(stopped) }()
		synctest.Wait()
		requireClosedStartupSweepSignal(t, canceled, "shutdown did not cancel the sweep")
		select {
		case <-stopped:
			t.Error("shutdown returned before startup sweep cleanup completed")
		default:
		}
		select {
		case <-store.done:
			t.Error("runtime dependency closed before startup sweep cleanup completed")
		default:
		}

		release()
		synctest.Wait()
		requireClosedStartupSweepSignal(t, finished, "startup sweep cleanup did not finish")
		requireClosedStartupSweepSignal(t, stopped, "shutdown did not join the completed sweep")
		requireClosedStartupSweepSignal(t, store.done, "runtime dependency did not close after the sweep")
	})
}

func TestStartupSweepShutdownJoinsBlockedFilesystem(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const root = "/blocked-startup-root"
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll(root, 0o755))
		fs := &blockedStartupSweepFs{Fs: base, dir: root, started: make(chan struct{}), release: make(chan struct{})}
		repo := &startupSweepDBFixture{
			rows:    []models.BatchFileOperation{{ID: 1, GeneratedFiles: `{"roots":["/blocked-startup-root"]}`, RevertStatus: models.RevertStatusApplied}},
			ctxSeen: make(chan context.Context, 1),
		}
		rt := NewAPIRuntime(&APIDeps{})
		rt.configureStartupSweep(fs, repo)
		defer func() {
			fs.releaseReadDir()
			rt.Shutdown()
			synctest.Wait()
		}()
		rt.StartStartupSweep()
		synctest.Wait()
		requireClosedStartupSweepSignal(t, fs.started, "startup sweep did not enter filesystem I/O")

		stopped := make(chan struct{})
		go func() { rt.Shutdown(); close(stopped) }()
		synctest.Wait()
		require.ErrorIs(t, rt.ServerCtx().Err(), context.Canceled)
		// afero.Open has no context parameter: cancellation cannot interrupt it.
		// Preserve dependency ownership until the outstanding I/O actually returns.
		select {
		case <-stopped:
			t.Error("shutdown returned while startup sweep filesystem I/O was still blocked")
		default:
		}
		fs.releaseReadDir()
		synctest.Wait()
		requireClosedStartupSweepSignal(t, stopped, "shutdown did not finish after filesystem I/O returned")
	})
}

func TestStartupSweepRejectsAdmissionAfterShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		repo := &startupSweepShutdownRepo{findReplacements: func(context.Context) ([]models.BatchFileOperation, error) {
			calls++
			return nil, nil
		}}
		rt := NewAPIRuntime(&APIDeps{})
		rt.configureStartupSweep(afero.NewMemMapFs(), repo)
		rt.Shutdown()
		require.Nil(t, rt.Runtime)
		rt.StartStartupSweep()
		synctest.Wait()
		require.Zero(t, calls, "a stopped runtime must not begin a repository scan")
		require.Nil(t, rt.Runtime, "rejected sweep admission must not initialize background task state")
	})
}

type startupSweepShutdownRepo struct {
	database.BatchFileOperationRepositoryInterface
	findReplacements func(context.Context) ([]models.BatchFileOperation, error)
}

func (r *startupSweepShutdownRepo) FindOperationsWithReplacements(ctx context.Context) ([]models.BatchFileOperation, error) {
	return r.findReplacements(ctx)
}

func (r *startupSweepShutdownRepo) FindOperationsWithLedger(context.Context) ([]models.BatchFileOperation, error) {
	return nil, nil
}

func requireClosedStartupSweepSignal(t *testing.T, signal <-chan struct{}, message string) {
	t.Helper()
	select {
	case <-signal:
	default:
		t.Fatal(message)
	}
}

// countingChecker is a stub update.Checker for the API bootstrap wiring tests.
// It records how many times the latest version was queried and never touches
// the network, keeping the bootstrap tests hermetic.
type countingChecker struct {
	mu      sync.Mutex
	calls   int
	version *update.VersionInfo
}

func (c *countingChecker) CheckLatestVersion(_ context.Context) (*update.VersionInfo, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	if c.version == nil {
		return &update.VersionInfo{Version: "v0.0.0", TagName: "v0.0.0"}, nil
	}
	return c.version, nil
}

func (c *countingChecker) callsCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

// newCheckerConfig builds a config with the given version-check flag. The
// interval is set to 24h so the bootstrap's ticker (derived from config) never
// fires during a test — only the one-shot startup check is observable, which
// is exactly the wiring these tests assert.
func newCheckerConfig(enabled bool) *config.Config {
	cfg := &config.Config{}
	cfg.System.VersionCheckEnabled = enabled
	cfg.System.VersionCheckIntervalHours = 24
	return cfg
}

// newCheckerRuntime returns a minimal APIRuntime suitable for exercising
// startUpdateChecker. startUpdateChecker only touches rt.ServerCtx() (and
// rt.Shutdown() cancels it), so a bare APIDeps is sufficient and avoids
// standing up the full database/scraper stack.
func newCheckerRuntime(t *testing.T) *APIRuntime {
	t.Helper()
	return NewAPIRuntime(&APIDeps{})
}

// stubOpts returns ServiceOptions that inject the stub checker and isolate the
// on-disk cache to a temp dir, so the bootstrap never hits the network or the
// real data directory.
func stubOpts(t *testing.T, chk *countingChecker) update.ServiceOptions {
	t.Helper()
	return update.ServiceOptions{
		Checker:   chk,
		StatePath: filepath.Join(t.TempDir(), "update_cache.json"),
	}
}

// TestStartUpdateChecker_Enabled_FiresOneShotAndStopsOnShutdown covers ACs (a)
// and (c) at the bootstrap seam: with version checks enabled, the one-shot
// startup check fires immediately (warming the cache), and rt.Shutdown()
// cancels the server context so the background ticker stops cleanly.
func TestStartUpdateChecker_Enabled_FiresOneShotAndStopsOnShutdown(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

	chk := &countingChecker{}
	rt := newCheckerRuntime(t)

	startUpdateChecker(rt, newCheckerConfig(true), stubOpts(t, chk))

	// The one-shot check is dispatched at startup and must query the stub
	// before the first GetStatus read would otherwise hit a nil cache.
	require.Eventually(t, func() bool { return chk.callsCount() >= 1 }, time.Second, 5*time.Millisecond,
		"one-shot startup check must fire when version checks are enabled")

	callsBeforeShutdown := chk.callsCount()
	rt.Shutdown()

	// After shutdown the server context is cancelled, so the ticker (24h
	// interval) must not produce any further checks.
	time.Sleep(150 * time.Millisecond)
	assert.Equal(t, callsBeforeShutdown, chk.callsCount(),
		"rt.Shutdown must stop the background update checker")
}

// bootstrapReleaseTransport never delegates to a socket transport. Tests that
// replace the process-wide default transport must remain non-parallel.
type bootstrapReleaseTransport func(*http.Request) (*http.Response, error)

func (f bootstrapReleaseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// mockBootstrapRelease keeps BootstrapAPI's production update wiring enabled,
// while satisfying its release request entirely in memory. Runtime shutdown
// must be registered after this helper so it precedes transport restoration.
func mockBootstrapRelease(t *testing.T) {
	t.Helper()
	t.Setenv("JAVINIZER_DATA_DIR", t.TempDir())
	// Bootstrap only needs the scraper lifecycle here. Use its existing mock
	// registry seam so scraper constructors do not clone the default transport
	// while the update checker uses this in-memory RoundTripper.
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	var calls atomic.Int32
	original := http.DefaultTransport
	http.DefaultTransport = bootstrapReleaseTransport(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		assert.Equal(t, http.MethodGet, req.Method)
		assert.Equal(t, "https://api.github.com/repos/javinizer/javinizer-go/releases/latest", req.URL.String())
		assert.Equal(t, "Javinizer-Updater", req.Header.Get("User-Agent"))
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"tag_name":"v9.9.9","prerelease":false}`)),
			Request:    req,
		}, nil
	})
	t.Cleanup(func() {
		http.DefaultTransport = original
		assert.Equal(t, int32(1), calls.Load(), "bootstrap must make exactly one warm-up check")
	})
}

// TestAPIRuntime_WithReloadLock_SerializesReload proves the lock is held for
// writing: a concurrent ReloadConfig (which acquires reloadMu) cannot proceed
// until fn returns, and completes once the lock is released.
func TestAPIRuntime_WithReloadLock_SerializesReload(t *testing.T) {
	cfg := newHotReloadRaceConfig("host", 1, 10)
	rt := newHotReloadRaceRuntime(t, cfg)

	hold := make(chan struct{})
	release := make(chan struct{})
	fnDone := make(chan struct{})

	go func() {
		_ = rt.WithReloadLock(func() error {
			close(hold)
			<-release
			return nil
		})
		close(fnDone)
	}()

	<-hold

	// Snapshot uses reloadMu.RLock; it must block while fn holds the write lock.
	snapDone := make(chan struct{})
	go func() {
		_ = rt.Snapshot()
		close(snapDone)
	}()
	select {
	case <-snapDone:
		t.Fatal("Snapshot should block while WithReloadLock holds reloadMu")
	case <-time.After(80 * time.Millisecond):
	}

	// ReloadConfig acquires reloadMu.Lock; it must also block.
	var reloadStarted atomic.Bool
	reloadDone := make(chan error, 1)
	go func() {
		reloadStarted.Store(true)
		reloadDone <- rt.ReloadConfig(cfg)
	}()
	// Let the goroutine reach reloadMu.Lock().
	time.Sleep(50 * time.Millisecond)
	select {
	case err := <-reloadDone:
		t.Fatalf("ReloadConfig should block under WithReloadLock, got %v", err)
	case <-time.After(100 * time.Millisecond):
		// expected: still blocked
	}

	close(release)
	<-fnDone

	select {
	case err := <-reloadDone:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("ReloadConfig did not complete after WithReloadLock released")
	}
	select {
	case <-snapDone:
	case <-time.After(3 * time.Second):
		t.Fatal("Snapshot did not complete after WithReloadLock released")
	}
	assert.True(t, reloadStarted.Load())
}

func TestAPIRuntime_ReloadConfigLocked(t *testing.T) {
	cfg := newHotReloadRaceConfig("host", 1, 10)
	rt := newHotReloadRaceRuntime(t, cfg)
	unlock := rt.LockReload()

	require.NoError(t, rt.ReloadConfigLocked(cfg))
	assert.EqualError(t, rt.ReloadConfigLocked(nil), "ReloadConfig: config is nil")

	unlock()
}

func TestAPIRuntime_LockReload_SerializesSnapshot(t *testing.T) {
	rt := newHotReloadRaceRuntime(t, newHotReloadRaceConfig("host", 1, 10))
	unlock := rt.LockReload()

	snapDone := make(chan struct{})
	go func() {
		_ = rt.Snapshot()
		close(snapDone)
	}()

	select {
	case <-snapDone:
		t.Fatal("Snapshot should block while LockReload holds reloadMu")
	case <-time.After(80 * time.Millisecond):
	}

	unlock()
	select {
	case <-snapDone:
	case <-time.After(3 * time.Second):
		t.Fatal("Snapshot did not complete after LockReload released")
	}
}

func TestAPIDeps_GetConfig(t *testing.T) {
	t.Run("returns config when set", func(t *testing.T) {
		cfg := &config.Config{ConfigVersion: 1}
		deps := &APIDeps{}
		rt := NewAPIRuntime(deps)
		rt.SetConfig(cfg)

		got := deps.CoreDeps.GetConfig()
		assert.Equal(t, cfg, got)
	})

	t.Run("panics when CoreDeps is nil", func(t *testing.T) {
		deps := &APIDeps{}
		assert.PanicsWithValue(t, "commandutil: GetConfig() called with nil CoreDeps — this is a construction bug", func() {
			deps.CoreDeps.GetConfig()
		})
	})
}

func TestAPIDeps_NilCoreDeps_Panics(t *testing.T) {
	deps := &APIDeps{}
	assert.PanicsWithValue(t, "commandutil: GetRegistry() called with nil CoreDeps — this is a construction bug", func() {
		deps.CoreDeps.GetRegistry()
	})
}
