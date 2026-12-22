package core

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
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

	"github.com/javinizer/javinizer-go/internal/actresscache"
	"github.com/javinizer/javinizer-go/internal/actresscache/artifactstore"
	"github.com/javinizer/javinizer-go/internal/actresscache/offline"
	"github.com/javinizer/javinizer-go/internal/actresscache/sources/r18dump"
	"github.com/javinizer/javinizer-go/internal/actressnamesync"
	"github.com/javinizer/javinizer-go/internal/api/apperrors"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/r18devdump"
	"github.com/javinizer/javinizer-go/internal/scrapeevidence"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/ssrf"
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
	require.NoError(t, jpeg.Encode(file, image.NewRGBA(image.Rect(0, 0, width, height)), &jpeg.Options{Quality: 90}))
}

type mockAuthProvider struct {
	initialized bool
	username    string
}

func (m *mockAuthProvider) SessionTTL() time.Duration                  { return 24 * time.Hour }
func (m *mockAuthProvider) PersistentSessionTTL() time.Duration        { return 30 * 24 * time.Hour }
func (m *mockAuthProvider) IsInitialized() bool                        { return m.initialized }
func (m *mockAuthProvider) AuthenticateSession(string) (string, error) { return m.username, nil }
func (m *mockAuthProvider) Setup(u, _ string) error                    { m.username = u; m.initialized = true; return nil }
func (m *mockAuthProvider) Login(string, string, bool) (string, error) { return "session-id", nil }
func (m *mockAuthProvider) Logout(string)                              {}
func (m *mockAuthProvider) ValidateToken(context.Context, string) (string, error) {
	return "token-id", nil
}
func (m *mockAuthProvider) UpdateTokenLastUsed(context.Context, string) error { return nil }
func (m *mockAuthProvider) GetEnv(key string) string                          { return os.Getenv(key) }

func TestAPIDeps_GetConfig(t *testing.T) {
	t.Run("returns config when set", func(t *testing.T) {
		cfg := &config.Config{ConfigVersion: 1}
		deps := &APIDeps{}
		rt := NewAPIRuntime(deps)
		rt.SetConfig(cfg)
		assert.Equal(t, cfg, deps.CoreDeps.GetConfig())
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

func TestAPIDeps_BasicsAndConfigConversion(t *testing.T) {
	fs := afero.NewMemMapFs()
	js := &worker.JobStore{}
	rs := NewRuntimeState()
	cfg := &config.Config{
		API:    config.APIConfig{Security: config.SecurityConfig{AllowedDirectories: []string{"/media"}}},
		System: config.SystemConfig{TempDir: "/memfs-api-temp"},
	}
	deps := &APIDeps{
		Repos:    database.Repositories{ContentRepos: database.ContentRepos{MovieRepo: &database.MovieRepository{}}, JobRepo: &database.JobRepository{}, BatchFileOpRepo: &database.BatchFileOperationRepository{}},
		JobStore: js,
		Fs:       fs,
	}
	rt := NewAPIRuntime(deps)
	rt.Runtime = rs
	rt.SetConfig(cfg)
	rt.InitAPIConfig()
	assert.Equal(t, []string{"/media"}, rt.GetAPIConfig().AllowedDirectories)
	assert.Equal(t, fs, deps.GetFs())
	assert.Equal(t, js, deps.GetJobStore())
	assert.Equal(t, rs, rt.GetRuntime())
	assert.NotNil(t, rt.NewMatcher())
	assert.NotNil(t, rt.GetPosterManager())

	auth := &mockAuthProvider{}
	deps.Auth = auth
	assert.Equal(t, 24*time.Hour, deps.Auth.SessionTTL())
	assert.False(t, deps.Auth.IsInitialized())
	require.NoError(t, deps.Auth.Setup("u", "p"))
	assert.True(t, deps.Auth.IsInitialized())

	emptyRT := NewAPIRuntime(&APIDeps{})
	emptyRT.InitAPIConfig()
	assert.Equal(t, APIConfig{}, emptyRT.GetAPIConfig())
	assert.Equal(t, APIConfig{}, ConfigFromAppConfig(nil))

	fullCfg := &config.Config{
		Server:      config.ServerConfig{Host: "0.0.0.0", Port: 8080},
		API:         config.APIConfig{Security: config.SecurityConfig{AllowedDirectories: []string{"/media"}, DeniedDirectories: []string{"/etc"}, MaxFilesPerScan: 100, ScanTimeoutSeconds: 30, AllowedOrigins: []string{"http://localhost:3000"}, AllowUNC: true, AllowedUNCServers: []string{"//nas"}, RateLimit: config.RateLimitConfig{RequestsPerMinute: 60}, TrustedProxies: []string{"10.0.0.1"}, ForceSecureCookies: true}},
		Scrapers:    config.ScrapersConfig{Priority: []string{"r18dev", "dmm"}, UserAgent: "TestAgent", Referer: "https://example.com/", Proxy: models.ProxyConfig{Enabled: true, DefaultProfile: "myproxy"}, FlareSolverr: models.FlareSolverrConfig{Enabled: true, URL: "http://fs:8191"}},
		Metadata:    config.MetadataConfig{NFO: config.NFOConfig{Feature: config.NFOFeatureConfig{Enabled: true, PerFile: true}, Format: config.NFOFormatConfig{FilenameTemplate: "{id}.nfo", DisplayTitle: "original"}}, Translation: config.TranslationConfig{Enabled: true, Provider: "openai", TargetLanguage: "en"}},
		Output:      config.OutputConfig{Operation: config.OutputOperationConfig{AllowRevert: true}},
		Performance: config.PerformanceConfig{MaxWorkers: 8, WorkerTimeout: 120},
		Matching:    config.MatchingConfig{RegexEnabled: true, RegexPattern: `([A-Z]+-\d+)`},
		System:      config.SystemConfig{TempDir: "/tmp/jav", VersionCheckEnabled: true},
		Logging:     config.LoggingConfig{Level: "debug"},
		Database:    config.DatabaseConfig{DSN: "data/javinizer.db", LogLevel: "warn"},
	}
	res := ConfigFromAppConfig(fullCfg)
	assert.Equal(t, "0.0.0.0", res.Host)
	assert.Equal(t, 8080, res.Port)
	assert.Equal(t, 100, res.MaxFilesPerScan)
	assert.True(t, res.AllowUNC && res.ForceSecureCookies && res.NFOEnabled && res.NFOPerFile && res.AllowRevert && res.RegexEnabled && res.VersionCheckEnabled)
	assert.Equal(t, string(operationmode.OperationModeOrganize), res.OperationMode)
	assert.Equal(t, 120*time.Second, res.WorkerTimeout)
	assert.Equal(t, "data/javinizer.db", res.DatabaseDSN)
}

func TestAPIRuntime_ConcurrencyAndBackgroundTasks(t *testing.T) {
	cfg1 := &config.Config{ConfigVersion: 1, Server: config.ServerConfig{Host: "host1", Port: 1111}, Logging: config.LoggingConfig{Level: "info"}}
	cfg2 := &config.Config{ConfigVersion: 2, Server: config.ServerConfig{Host: "host2", Port: 2222}, Logging: config.LoggingConfig{Level: "debug"}}
	deps := &APIDeps{}
	rt := NewAPIRuntime(deps)
	rt.SetConfig(cfg1)
	rt.InitAPIConfig()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 100 {
			_ = deps.CoreDeps.GetConfig()
			ac := rt.GetAPIConfig()
			if ac.Host == "host1" {
				assert.Equal(t, 1111, ac.Port)
			}
			if ac.Host == "host2" {
				assert.Equal(t, 2222, ac.Port)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range 100 {
			rt.ReplaceReloadable(cfg1, scraperutil.NewScraperRegistry())
			rt.ReplaceReloadable(cfg2, scraperutil.NewScraperRegistry())
		}
	}()
	wg.Wait()

	rtBG := NewAPIRuntime(&APIDeps{})
	assert.Nil(t, rtBG.GetRuntime())
	assert.True(t, rtBG.WaitBackgroundTasks(time.Second))
	done := rtBG.TrackBackgroundTask()
	require.NotNil(t, rtBG.GetRuntime())
	assert.False(t, rtBG.WaitBackgroundTasks(50*time.Millisecond))
	done()
	assert.True(t, rtBG.WaitBackgroundTasks(5*time.Second))
	rtBG.Shutdown()

	ctx, err := NewAPIRuntime(&APIDeps{}).SparseSaveContext()
	require.NoError(t, err)
	assert.Empty(t, ctx.KnownScraperNames)
	ctx2, err := NewAPIRuntime(&APIDeps{CoreDeps: &commandutil.CoreDeps{}}).SparseSaveContext()
	require.NoError(t, err)
	assert.Empty(t, ctx2.KnownScraperNames)

	raceCD := &commandutil.CoreDeps{}
	raceCD.ReplaceReloadable(config.DefaultConfig(nil, nil), scraperutil.NewScraperRegistry())
	raceRT := NewAPIRuntime(&APIDeps{CoreDeps: raceCD})
	t.Cleanup(func() { raceRT.Shutdown(); _ = raceCD.Close() })
	raceRT.SetConfig(config.DefaultConfig(nil, nil))
	wg.Add(3)
	go func() {
		defer wg.Done()
		for range 30 {
			raceRT.EnsureRuntime()
			_ = raceRT.GetRuntime()
		}
	}()
	go func() {
		defer wg.Done()
		for range 30 {
			raceRT.ReplaceReloadable(config.DefaultConfig(nil, nil), scraperutil.NewScraperRegistry())
		}
	}()
	go func() {
		defer wg.Done()
		for range 30 {
			_, err := raceRT.SparseSaveContext()
			assert.NoError(t, err)
		}
	}()
	wg.Wait()
}

func TestRuntimeState_HubAndLock(t *testing.T) {
	rs := NewRuntimeState()
	assert.NotPanics(t, rs.Shutdown)
	hub := rs.ResetWebSocketHub()
	require.NotNil(t, hub)
	rs.Shutdown()
	assert.Nil(t, rs.wsHubCancel)
	assert.Nil(t, rs.wsHubShutdown)

	testHub := ws.NewHub()
	rs.SetWebSocketHubForTesting(testHub)
	assert.Equal(t, testHub, rs.WebSocketHub())
	rs.SetWebSocketUpgraderForTesting(websocket.Upgrader{ReadBufferSize: 512})
	assert.Equal(t, 512, rs.WebSocketUpgrader().ReadBufferSize)

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for range 50 {
			_ = rs.WebSocketHub()
			_ = rs.WebSocketUpgrader()
		}
	}()
	go func() {
		defer wg.Done()
		for range 50 {
			rs.SetWebSocketUpgrader(websocket.Upgrader{})
		}
	}()
	go func() {
		defer wg.Done()
		cnt := 0
		rs.WithConfigUpdateLock(func() { cnt++ })
		assert.Equal(t, 1, cnt)
	}()
	wg.Wait()

	stuck := NewRuntimeState()
	cancelled := false
	stuck.wsHubCancel = func() { cancelled = true }
	stuck.wsHubShutdown = make(chan struct{})
	start := time.Now()
	stuck.Shutdown()
	require.True(t, cancelled)
	require.Nil(t, stuck.wsHubCancel)
	require.GreaterOrEqual(t, time.Since(start), 450*time.Millisecond)
	stuck.Shutdown()
}

func TestWorkflowFactory_BootstrapAndReload(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = ":memory:"
	db, err := database.New(database.ConfigFromAppConfig(cfg))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	_, err = config.Prepare(cfg)
	require.NoError(t, err)
	rt := NewAPIRuntime(&APIDeps{CoreDeps: &commandutil.CoreDeps{ScraperRegistry: scraperutil.NewScraperRegistry(), DB: db}, Repos: db.Repositories()})
	rt.SetConfig(cfg)
	rt.InitAPIConfig()
	assert.NotPanics(t, InvalidateWorkflowCachesOnRuntime(NewAPIRuntime(&APIDeps{})))
	var wg sync.WaitGroup
	factories := make([]*workflow.WorkflowFactory, 10)
	for i := range 10 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			f, err := rt.getWorkflowFactory()
			assert.NoError(t, err)
			factories[idx] = f
		}(i)
	}
	wg.Wait()
	for i := 1; i < 10; i++ {
		assert.Same(t, factories[0], factories[i])
	}
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			wf, err := factories[0].NewScrapeOnlyWorkflow()
			assert.NoError(t, err)
			assert.NotNil(t, wf)
		}()
	}
	wg.Wait()
	assert.NotPanics(t, InvalidateWorkflowCachesOnRuntime(rt))

	bad := config.DefaultConfig(nil, nil)
	bad.Matching.RegexEnabled, bad.Matching.RegexPattern = true, "["
	rtBad := NewAPIRuntime(&APIDeps{})
	rtBad.ReplaceReloadable(bad, scraperutil.NewScraperRegistry())
	require.Nil(t, rtBad.GetWorkflow())
	require.Nil(t, rtBad.NewMatcher())
	require.Nil(t, rtBad.GetPosterGen())
	_, err = rtBad.GetBatchWorkflow("job")
	require.ErrorContains(t, err, "workflow factory not available")
	_, err = rtBad.Snapshot().ScanOnlyWorkflow()
	require.ErrorContains(t, err, "workflow factory not available")
	assert.Panics(t, func() { rtBad.ReplaceReloadable(nil, nil) })
	assert.Nil(t, NewAPIRuntime(&APIDeps{CoreDeps: &commandutil.CoreDeps{ScraperRegistry: scraperutil.NewScraperRegistry()}}).GetPosterManager())

	partialCfg := config.DefaultConfig(nil, nil)
	partialCfg.Matching.Extensions, partialCfg.Matching.MinSizeMB = []string{".mp4"}, 0
	rtPart := NewAPIRuntime(&APIDeps{})
	rtPart.ReplaceReloadable(partialCfg, scraperutil.NewScraperRegistry())
	require.Nil(t, rtPart.GetWorkflow())
	_, err = rtPart.GetBatchWorkflow("j")
	require.ErrorContains(t, err, "scraper must not be nil")
	scan, err := rtPart.Snapshot().ScanOnlyWorkflow()
	require.NoError(t, err)
	rtPart.InvalidateWorkflowCaches()
	dir := t.TempDir()
	fp := filepath.Join(dir, "ABC-123.mp4")
	require.NoError(t, os.WriteFile(fp, []byte("x"), 0o600))
	sr, err := scan.ScanAndMatch(t.Context(), workflow.ScanAndMatchCmd{Directory: dir})
	require.NoError(t, err)
	require.Len(t, sr.Files, 1)
	require.Equal(t, "ABC-123", sr.Files[0].MovieID)

	st := NewRuntimeState()
	calls := 0
	for range 2 {
		require.Nil(t, st.GetPosterManager(func() poster.PosterManagerInterface { calls++; return nil }))
	}
	require.Equal(t, 2, calls)

	_, _, err = BootstrapAPIWithOpts(nil, "", nil, &commandutil.DependenciesOptions{})
	require.ErrorContains(t, err, "config cannot be nil")
	_, _, err = BootstrapAPI(nil, "", nil)
	require.ErrorContains(t, err, "config cannot be nil")
	badDBCfg := config.DefaultConfig(nil, nil)
	badDBCfg.Database.Type, badDBCfg.Database.DSN = "unsupported", ":memory:"
	_, _, err = BootstrapAPIWithOpts(badDBCfg, "", nil, &commandutil.DependenciesOptions{})
	require.ErrorContains(t, err, "failed to initialize database")
	for _, injected := range []bool{false, true} {
		bc := config.DefaultConfig(nil, nil)
		bc.Database.DSN, bc.System.TempDir, bc.System.VersionCheckEnabled = ":memory:", t.TempDir(), false
		var opts *commandutil.DependenciesOptions
		reg := scraperutil.NewScraperRegistry()
		if injected {
			opts = &commandutil.DependenciesOptions{ScraperRegistry: reg}
		}
		deps, brt, err := BootstrapAPIWithOpts(bc, "", nil, opts)
		require.NoError(t, err)
		t.Cleanup(func() { brt.Shutdown(); require.NoError(t, deps.CoreDeps.Close()) })
		require.Same(t, bc, deps.CoreDeps.GetConfig())
		if injected {
			require.Same(t, reg, deps.CoreDeps.GetRegistry())
		}
		require.Nil(t, brt.updateCheckerDone)
		require.NotNil(t, brt.OfflineNameSync())
	}
	_, err = HashProxyConfig(make(chan int))
	require.ErrorContains(t, err, "hash proxy config")
}

func newHotReloadRaceConfig(host string, port, maxFiles int) *config.Config {
	return &config.Config{
		Server:  config.ServerConfig{Host: host, Port: port},
		API:     config.APIConfig{Security: config.SecurityConfig{MaxFilesPerScan: maxFiles}},
		Logging: config.LoggingConfig{Level: "info"},
	}
}

func newHotReloadRaceRuntime(t *testing.T, cfg *config.Config) *APIRuntime {
	t.Helper()
	rt := NewAPIRuntime(&APIDeps{CoreDeps: &commandutil.CoreDeps{ScraperRegistry: scraperutil.NewScraperRegistry()}})
	rt.SetConfig(cfg)
	rt.InitAPIConfig()
	return rt
}

func TestHotReload_RacesAndLocks(t *testing.T) {
	cfgA, cfgB := newHotReloadRaceConfig("hostA", 1111, 100), newHotReloadRaceConfig("hostB", 2222, 200)
	rt1 := newHotReloadRaceRuntime(t, cfgA)
	swapped, proceed := make(chan struct{}), make(chan struct{})
	rt1.reloadPauseAfterRegistry = func() { close(swapped); <-proceed }
	errCh := make(chan error, 1)
	go func() { errCh <- rt1.ReloadConfig(cfgB) }()
	<-swapped
	require.Equal(t, rt1.deps.CoreDeps.GetConfig().Server.Port, rt1.GetAPIConfig().Port)
	close(proceed)
	require.NoError(t, <-errCh)

	rt2 := newHotReloadRaceRuntime(t, cfgA)
	fA, err := rt2.getWorkflowFactory()
	require.NoError(t, err)
	rt2.InvalidateWorkflowCaches()
	require.Equal(t, 100, fA.MaxFilesPerScan())
	apiSwapped, proceed2 := make(chan struct{}), make(chan struct{})
	rt2.reloadPauseAfterAPICfg = func() { close(apiSwapped); <-proceed2 }
	go func() { errCh <- rt2.ReloadConfig(cfgB) }()
	<-apiSwapped
	f, err := rt2.getWorkflowFactory()
	require.NoError(t, err)
	require.Equal(t, rt2.GetAPIConfig().MaxFilesPerScan, f.MaxFilesPerScan())
	close(proceed2)
	require.NoError(t, <-errCh)

	rt3 := newHotReloadRaceRuntime(t, cfgA)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				snap := rt3.Snapshot()
				if snap.cfg.Server.Port != snap.apiCfg.Port {
					t.Errorf("epoch mismatch: %d != %d", snap.cfg.Server.Port, snap.apiCfg.Port)
				}
				if fac, err := snap.WorkflowFactory(); err == nil && snap.apiCfg.MaxFilesPerScan != fac.MaxFilesPerScan() {
					t.Errorf("factory mismatch: %d != %d", snap.apiCfg.MaxFilesPerScan, fac.MaxFilesPerScan())
				}
			}
		})
	}
	for i := range 100 {
		c := cfgA
		if i%2 == 1 {
			c = cfgB
		}
		rt3.ReplaceReloadable(c, scraperutil.NewScraperRegistry())
	}
	close(stop)
	wg.Wait()

	require.ErrorContains(t, NewAPIRuntime(&APIDeps{}).ReloadConfig(cfgA), "CoreDeps is not initialized")
	corrupt := filepath.Join(t.TempDir(), "corrupt.db")
	require.NoError(t, os.WriteFile(corrupt, []byte("not sqlite"), 0o600))
	dumpCfg := config.DefaultConfig(nil, nil)
	dumpCfg.Metadata.R18DevDump.Enabled, dumpCfg.Metadata.R18DevDump.Path = true, corrupt
	rtDump := NewAPIRuntime(&APIDeps{})
	rtDump.ReplaceReloadable(dumpCfg, scraperutil.NewScraperRegistry())
	require.NoError(t, rtDump.ReloadConfig(dumpCfg))

	unlock := rt3.LockReload()
	require.NoError(t, rt3.ReloadConfigLocked(cfgA))
	assert.EqualError(t, rt3.ReloadConfigLocked(nil), "ReloadConfig: config is nil")
	snapDone := make(chan struct{})
	go func() { _ = rt3.Snapshot(); close(snapDone) }()
	select {
	case <-snapDone:
		t.Fatal("Snapshot should block while LockReload held")
	case <-time.After(40 * time.Millisecond):
	}
	unlock()
	<-snapDone

	hold, release := make(chan struct{}), make(chan struct{})
	go func() { _ = rt3.WithReloadLock(func() error { close(hold); <-release; return nil }) }()
	<-hold
	relDone := make(chan error, 1)
	go func() { relDone <- rt3.ReloadConfig(cfgA) }()
	select {
	case err := <-relDone:
		t.Fatalf("ReloadConfig escaped lock: %v", err)
	case <-time.After(40 * time.Millisecond):
	}
	close(release)
	require.NoError(t, <-relDone)

	fired := make(chan struct{})
	rt3.reloadPauseAfterRegistry = func() {
		require.Equal(t, "hostB", rt3.deps.CoreDeps.GetConfig().Server.Host)
		close(fired)
	}
	rt3.ReplaceReloadable(cfgB, scraperutil.NewScraperRegistry())
	<-fired
}

func TestBootstrapAPIDeps_EventErrorAndCandidatePrune(t *testing.T) {
	mockBootstrapRelease := func(t *testing.T) {
		t.Helper()
		t.Setenv("JAVINIZER_DATA_DIR", t.TempDir())
		t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
		var calls atomic.Int32
		orig := http.DefaultTransport
		http.DefaultTransport = bootstrapReleaseTransport(func(req *http.Request) (*http.Response, error) {
			calls.Add(1)
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"tag_name":"v9.9.9","prerelease":false}`)), Request: req}, nil
		})
		t.Cleanup(func() { http.DefaultTransport = orig; assert.Equal(t, int32(1), calls.Load()) })
	}
	mockBootstrapRelease(t)
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN, cfg.System.VersionCheckEnabled, cfg.System.VersionCheckIntervalHours = ":memory:", true, 24
	cd, err := commandutil.NewDependencies(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cd.Close() })
	require.NoError(t, cd.DB.Migrator().DropTable(&models.Event{}))
	deps, rt, err := bootstrapAPIDeps(cfg, "config.yaml", nil, cd)
	require.NoError(t, err)
	t.Cleanup(rt.Shutdown)
	_, failed := deps.EventEmitter.Stats()
	assert.Equal(t, int64(1), failed)

	for _, drop := range []bool{false, true} {
		cc := config.DefaultConfig(nil, nil)
		cc.Database.DSN, cc.System.VersionCheckEnabled, cc.System.ImageCacheEnabled, cc.Metadata.ActressDatabase.CandidateRetentionDays = ":memory:", false, false, 30
		cd2, err := commandutil.NewDependencies(cc)
		require.NoError(t, err)
		t.Cleanup(func() { _ = cd2.Close() })
		if drop {
			require.NoError(t, cd2.DB.Migrator().DropTable(&models.Actress{}))
		} else {
			old := time.Now().AddDate(0, 0, -60)
			require.NoError(t, cd2.DB.Repositories().ActressRepo.Create(context.Background(), &models.Actress{JapaneseName: "stale", Origin: "scrape", CreatedAt: old, UpdatedAt: old}))
		}
		d2, rt2, err := bootstrapAPIDeps(cc, "", nil, cd2)
		require.NoError(t, err)
		t.Cleanup(rt2.Shutdown)
		if !drop {
			rem, err := d2.Repos.ActressRepo.CountCandidates(context.Background())
			require.NoError(t, err)
			require.Zero(t, rem)
		}
	}
}

type bootstrapReleaseTransport func(*http.Request) (*http.Response, error)

func (f bootstrapReleaseTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type lifecycleCountingScraper struct {
	models.Scraper
	closes atomic.Int32
}

func (s *lifecycleCountingScraper) Name() string { return "lifecycle" }
func (s *lifecycleCountingScraper) Close() error { s.closes.Add(1); return nil }

func TestReloadRegistryPartialConstructionRetainsDumpUntilShutdown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dump.db")
	_, err := r18devdump.Import(context.Background(), strings.NewReader("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\n"), path, r18devdump.ImportOptions{})
	require.NoError(t, err)
	rt := newHotReloadRaceRuntime(t, newHotReloadRaceConfig("old", 1000, 10))
	t.Cleanup(func() { require.NoError(t, rt.deps.CoreDeps.Close()) })
	oldScraper := &lifecycleCountingScraper{}
	rt.deps.CoreDeps.GetRegistry().RegisterInstance(oldScraper)
	var stores []*r18devdump.Store
	var scrapers []*lifecycleCountingScraper
	for _, port := range []int{2000, 3000} {
		cfg := newHotReloadRaceConfig("new", port, 20)
		cfg.Metadata.R18DevDump = config.R18DevDumpConfig{Enabled: true, Path: path}
		reg := scraperutil.NewScraperRegistry()
		good := &lifecycleCountingScraper{}
		scrapers = append(scrapers, good)
		reg.Register(scraperutil.ScraperRegistration{Name: "broken", Constructor: func(scraperutil.ScraperDeps) (models.Scraper, error) { return nil, errors.New("boom") }})
		reg.Register(scraperutil.ScraperRegistration{Name: "lifecycle", Constructor: func(d scraperutil.ScraperDeps) (models.Scraper, error) {
			stores = append(stores, d.R18DevDump.(*r18devdump.Store))
			return good, nil
		}})
		require.NoError(t, rt.WithReloadLock(func() error { return rt.reloadConfigLocked(cfg, reg) }))
		require.Zero(t, oldScraper.closes.Load())
		for _, st := range stores {
			stats, err := st.Stats(context.Background())
			require.NoError(t, err)
			require.EqualValues(t, 1, stats.RowCount)
		}
	}
	require.NoError(t, rt.deps.CoreDeps.Close())
	require.EqualValues(t, 1, oldScraper.closes.Load())
	for _, s := range scrapers {
		require.EqualValues(t, 1, s.closes.Load())
	}
	for _, st := range stores {
		_, err := st.Stats(context.Background())
		require.ErrorContains(t, err, "database is closed")
	}
}

func TestShutdownDrainAndServerTasks(t *testing.T) {
	rtPartial := NewAPIRuntime(&APIDeps{})
	require.NoError(t, rtPartial.CloseAfterHTTPDrain(time.Second))
	require.Nil(t, rtPartial.TrackServerTask())
	require.NoError(t, rtPartial.CloseAfterHTTPDrain(time.Second))

	synctest.Test(t, func(t *testing.T) {
		old := scraperutil.NewScraperRegistry()
		s := &lifecycleCountingScraper{}
		old.RegisterInstance(s)
		rt := NewAPIRuntime(&APIDeps{CoreDeps: &commandutil.CoreDeps{ScraperRegistry: old}})
		rt.EnsureRuntime()
		done := rt.TrackBackgroundTask()
		rt.ReplaceReloadable(&config.Config{}, scraperutil.NewScraperRegistry())
		stopped := make(chan error, 1)
		go func() { stopped <- rt.CloseAfterHTTPDrain(time.Minute) }()
		synctest.Wait()
		require.Zero(t, s.closes.Load())
		done()
		synctest.Wait()
		require.NoError(t, <-stopped)
		require.EqualValues(t, 1, s.closes.Load())
	})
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
	synctest.Test(t, func(t *testing.T) {
		store := NewTokenStore().(*tokenStore)
		rt := NewAPIRuntime(&APIDeps{TokenStore: store})
		release := rt.TrackServerTask()
		stopped := make(chan struct{})
		go func() { rt.Shutdown(); close(stopped) }()
		synctest.Wait()
		require.Nil(t, rt.TrackServerTask())
		require.False(t, rt.WaitBackgroundTasks(time.Millisecond))
		release()
		synctest.Wait()
		<-stopped
		<-store.done
		rt.Shutdown()
	})
	for range 20 {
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

type blockedStartupSweepFs struct {
	afero.Fs
	dir                      string
	started, release         chan struct{}
	startedOnce, releaseOnce sync.Once
}

func (f *blockedStartupSweepFs) Open(name string) (afero.File, error) {
	if filepath.Clean(name) == filepath.Clean(f.dir) {
		f.startedOnce.Do(func() { close(f.started) })
		<-f.release
	}
	return f.Fs.Open(name)
}

func (f *blockedStartupSweepFs) releaseReadDir() { f.releaseOnce.Do(func() { close(f.release) }) }

type startupSweepDBFixture struct {
	database.BatchFileOperationRepositoryInterface
	rows    []models.BatchFileOperation
	ctxSeen chan context.Context
	ctxOnce sync.Once
	ctxMu   sync.Mutex
	ctxs    []context.Context
}

func (r *startupSweepDBFixture) FindOperationsWithReplacements(context.Context) ([]models.BatchFileOperation, error) {
	return nil, nil
}
func (r *startupSweepDBFixture) FindOperationsWithLedger(ctx context.Context) ([]models.BatchFileOperation, error) {
	r.ctxOnce.Do(func() { r.ctxSeen <- ctx })
	r.ctxMu.Lock()
	r.ctxs = append(r.ctxs, ctx)
	r.ctxMu.Unlock()
	return r.rows, nil
}
func (r *startupSweepDBFixture) FindOperationsByDestination(context.Context, string) ([]models.BatchFileOperation, error) {
	return nil, nil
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

func requireClosedStartupSweepSignal(t *testing.T, signal <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-signal:
	default:
		t.Fatal(msg)
	}
}

func TestStartupSweep_LifecycleAndShutdown(t *testing.T) {
	var nilRT *APIRuntime
	nilRT.StartStartupSweep()
	startStartupSweep(nil, nil, nil)
	rtNoop := NewAPIRuntime(&APIDeps{})
	rtNoop.EnsureRuntime()
	rtNoop.StartStartupSweep()
	startStartupSweep(rtNoop, nil, nil)

	const root, dest, backup = "/blocked-ledger-root", "/blocked-ledger-root/poster.jpg", "/blocked-ledger-root/poster.jpg.dlbak.0123456789abcdef"
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll(root, 0o755))
	require.NoError(t, afero.WriteFile(base, backup, []byte("pre-crash"), 0o644))
	old := time.Now().Add(-time.Hour)
	require.NoError(t, base.Chtimes(backup, old, old))
	fs := &blockedStartupSweepFs{Fs: base, dir: root, started: make(chan struct{}), release: make(chan struct{})}
	repo := &startupSweepDBFixture{rows: []models.BatchFileOperation{{ID: 1, GeneratedFiles: `{"roots":["/blocked-ledger-root"]}`, RevertStatus: models.RevertStatusApplied}}, ctxSeen: make(chan context.Context, 1)}
	rt := NewAPIRuntime(&APIDeps{})
	rt.EnsureRuntime()
	serverCtx := rt.ServerCtx()
	rt.configureStartupSweep(fs, repo)
	t.Cleanup(func() { fs.releaseReadDir(); rt.Shutdown() })
	rt.StartStartupSweep()
	<-fs.started
	require.Same(t, serverCtx, <-repo.ctxSeen)
	require.False(t, rt.WaitBackgroundTasks(40*time.Millisecond))
	rt.StartStartupSweep()
	fs.releaseReadDir()
	require.True(t, rt.WaitBackgroundTasks(time.Second))
	got, err := afero.ReadFile(base, dest)
	require.NoError(t, err)
	require.Equal(t, []byte("pre-crash"), got)
	rt.Shutdown()
	<-serverCtx.Done()

	synctest.Test(t, func(t *testing.T) {
		const r2 = "/blocked-startup-root"
		b2 := afero.NewMemMapFs()
		require.NoError(t, b2.MkdirAll(r2, 0o755))
		fs2 := &blockedStartupSweepFs{Fs: b2, dir: r2, started: make(chan struct{}), release: make(chan struct{})}
		repo2 := &startupSweepDBFixture{rows: []models.BatchFileOperation{{ID: 1, GeneratedFiles: `{"roots":["/blocked-startup-root"]}`, RevertStatus: models.RevertStatusApplied}}, ctxSeen: make(chan context.Context, 1)}
		rtB := NewAPIRuntime(&APIDeps{})
		rtB.configureStartupSweep(fs2, repo2)
		defer func() { fs2.releaseReadDir(); rtB.Shutdown(); synctest.Wait() }()
		rtB.StartStartupSweep()
		synctest.Wait()
		requireClosedStartupSweepSignal(t, fs2.started, "did not enter fs")
		stopped := make(chan struct{})
		go func() { rtB.Shutdown(); close(stopped) }()
		synctest.Wait()
		fs2.releaseReadDir()
		synctest.Wait()
		requireClosedStartupSweepSignal(t, stopped, "did not join")
	})

	synctest.Test(t, func(t *testing.T) {
		started, canceled, rel, finished := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
		var once sync.Once
		release := func() { once.Do(func() { close(rel) }) }
		sRepo := &startupSweepShutdownRepo{findReplacements: func(ctx context.Context) ([]models.BatchFileOperation, error) {
			close(started)
			<-ctx.Done()
			close(canceled)
			<-rel
			close(finished)
			return nil, ctx.Err()
		}}
		store := NewTokenStore().(*tokenStore)
		rtS := NewAPIRuntime(&APIDeps{TokenStore: store})
		rtS.configureStartupSweep(afero.NewMemMapFs(), sRepo)
		defer func() { release(); rtS.Shutdown(); synctest.Wait() }()
		rtS.StartStartupSweep()
		synctest.Wait()
		requireClosedStartupSweepSignal(t, started, "did not start")
		stopped := make(chan struct{})
		go func() { rtS.Shutdown(); close(stopped) }()
		synctest.Wait()
		requireClosedStartupSweepSignal(t, canceled, "did not cancel")
		release()
		synctest.Wait()
		requireClosedStartupSweepSignal(t, finished, "did not finish")
		requireClosedStartupSweepSignal(t, stopped, "did not join")
		requireClosedStartupSweepSignal(t, store.done, "store not closed")
	})
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		r := &startupSweepShutdownRepo{findReplacements: func(context.Context) ([]models.BatchFileOperation, error) { calls++; return nil, nil }}
		rtA := NewAPIRuntime(&APIDeps{})
		rtA.configureStartupSweep(afero.NewMemMapFs(), r)
		rtA.Shutdown()
		rtA.StartStartupSweep()
		synctest.Wait()
		require.Zero(t, calls)
	})
}

type countingChecker struct {
	mu    sync.Mutex
	calls int
}

func (c *countingChecker) CheckLatestVersion(context.Context) (*update.VersionInfo, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	return &update.VersionInfo{Version: "v0.0.0", TagName: "v0.0.0"}, nil
}
func (c *countingChecker) count() int { c.mu.Lock(); defer c.mu.Unlock(); return c.calls }

func TestStartUpdateChecker_Enabled_FiresOneShotAndStopsOnShutdown(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	chk := &countingChecker{}
	rt := NewAPIRuntime(&APIDeps{})
	cfg := &config.Config{}
	cfg.System.VersionCheckEnabled, cfg.System.VersionCheckIntervalHours = true, 24
	startUpdateChecker(rt, cfg, update.ServiceOptions{Checker: chk, StatePath: filepath.Join(t.TempDir(), "update_cache.json")})
	require.Eventually(t, func() bool { return chk.count() >= 1 }, time.Second, 5*time.Millisecond)
	before := chk.count()
	rt.Shutdown()
	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, before, chk.count())
}

type cacheRootOpenFailFs struct {
	afero.Fs
	root  string
	calls *int32
}

func (f *cacheRootOpenFailFs) Open(name string) (afero.File, error) {
	if name == f.root {
		atomic.AddInt32(f.calls, 1)
		return nil, errors.New("root unreadable")
	}
	return f.Fs.Open(name)
}

type blockingOpenFs struct {
	afero.Fs
	target           string
	entered, release chan struct{}
	once             sync.Once
}

func (f *blockingOpenFs) Open(name string) (afero.File, error) {
	if filepath.Clean(name) == filepath.Clean(f.target) {
		f.once.Do(func() { close(f.entered); <-f.release })
	}
	return f.Fs.Open(name)
}

func TestImageCacheCleanup_AllModes(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.ImageCacheEnabled, cfg.System.ImageCacheTTLHours, cfg.System.TempDir = false, 0, t.TempDir()
	rt := NewAPIRuntime(&APIDeps{Fs: afero.NewMemMapFs()})
	rt.SetConfig(cfg)
	startImageCacheCleanup(rt, imageCacheCleanupOptions{interval: 50 * time.Millisecond})
	rt.Shutdown()

	cfg2 := config.DefaultConfig(nil, nil)
	cfg2.System.ImageCacheEnabled, cfg2.System.ImageCacheTTLHours, cfg2.System.ImageCacheMaxSizeMB, cfg2.System.TempDir = true, 168, 1, t.TempDir()
	fs := afero.NewMemMapFs()
	expired := cfg2.System.TempDir + "/image-cache/ab/old.jpg"
	newest := cfg2.System.TempDir + "/image-cache/cd/new.jpg"
	require.NoError(t, afero.WriteFile(fs, expired, make([]byte, 700_000), 0o644))
	require.NoError(t, fs.Chtimes(expired, time.Now().Add(-400*time.Hour), time.Now().Add(-400*time.Hour)))
	require.NoError(t, afero.WriteFile(fs, newest, make([]byte, 700_000), 0o644))
	rt2 := NewAPIRuntime(&APIDeps{Fs: fs})
	rt2.SetConfig(cfg2)
	startImageCacheCleanup(rt2, imageCacheCleanupOptions{interval: 50 * time.Millisecond})
	require.Eventually(t, func() bool { ok, _ := afero.Exists(fs, expired); return !ok }, 2*time.Second, 10*time.Millisecond)
	time.Sleep(80 * time.Millisecond)
	rt2.Shutdown()
	ok, _ := afero.Exists(fs, newest)
	assert.True(t, ok)

	cfgEvict := config.DefaultConfig(nil, nil)
	cfgEvict.System.ImageCacheEnabled, cfgEvict.System.ImageCacheTTLHours, cfgEvict.System.ImageCacheMaxSizeMB, cfgEvict.System.TempDir = true, 168, 1, t.TempDir()
	fsEvict := afero.NewMemMapFs()
	oldEvict := cfgEvict.System.TempDir + "/image-cache/ab/old.jpg"
	newEvict := cfgEvict.System.TempDir + "/image-cache/cd/new.jpg"
	require.NoError(t, afero.WriteFile(fsEvict, oldEvict, make([]byte, 700_000), 0o644))
	require.NoError(t, fsEvict.Chtimes(oldEvict, time.Now().Add(-2*time.Hour), time.Now().Add(-2*time.Hour)))
	require.NoError(t, afero.WriteFile(fsEvict, newEvict, make([]byte, 700_000), 0o644))
	rtEvict := NewAPIRuntime(&APIDeps{Fs: fsEvict})
	rtEvict.SetConfig(cfgEvict)
	startImageCacheCleanup(rtEvict, imageCacheCleanupOptions{interval: time.Hour})
	require.Eventually(t, func() bool { ok, _ := afero.Exists(fsEvict, oldEvict); return !ok }, 2*time.Second, 10*time.Millisecond)
	rtEvict.Shutdown()

	var calls int32
	rtErr := NewAPIRuntime(&APIDeps{Fs: &cacheRootOpenFailFs{Fs: afero.NewMemMapFs(), root: filepath.Join(cfg2.System.TempDir, "image-cache"), calls: &calls}})
	rtErr.SetConfig(cfg2)
	startImageCacheCleanup(rtErr, imageCacheCleanupOptions{interval: time.Hour})
	require.Eventually(t, func() bool { return atomic.LoadInt32(&calls) > 0 }, 2*time.Second, 5*time.Millisecond)
	rtErr.Shutdown()

	bfs := &blockingOpenFs{Fs: afero.NewMemMapFs(), target: filepath.Join(cfg2.System.TempDir, "image-cache"), entered: make(chan struct{}), release: make(chan struct{})}
	require.NoError(t, bfs.MkdirAll(bfs.target, 0o755))
	rtBlk := NewAPIRuntime(&APIDeps{Fs: bfs})
	rtBlk.SetConfig(cfg2)
	startImageCacheCleanup(rtBlk, imageCacheCleanupOptions{interval: time.Hour})
	<-bfs.entered
	done := make(chan struct{})
	go func() { rtBlk.Shutdown(); close(done) }()
	select {
	case <-done:
		t.Fatal("shutdown escaped cleanup")
	case <-time.After(40 * time.Millisecond):
	}
	close(bfs.release)
	<-done
	startImageCacheCleanup(rtBlk, imageCacheCleanupOptions{interval: time.Millisecond})
	assert.Nil(t, rtBlk.TrackServerDaemon())
}

type stubMediaProxyResolver struct {
	domains                        []string
	downloadOverride, scraperProxy *models.ProxyConfig
}

func (s stubMediaProxyResolver) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	if scraperutil.MatchesHostSuffix(host, s.domains...) {
		return s.downloadOverride, s.scraperProxy, true
	}
	return nil, nil, false
}

type stubResolverScraper struct {
	name                           string
	domains                        []string
	downloadOverride, scraperProxy *models.ProxyConfig
}

func (s *stubResolverScraper) Name() string    { return s.name }
func (s *stubResolverScraper) IsEnabled() bool { return true }
func (s *stubResolverScraper) Config() *models.ScraperSettings {
	return &models.ScraperSettings{Enabled: true}
}
func (s *stubResolverScraper) Close() error { return nil }
func (s *stubResolverScraper) Search(context.Context, string) (*models.ScraperResult, error) {
	return nil, nil
}
func (s *stubResolverScraper) GetURL(context.Context, string) (string, error) { return "", nil }
func (s *stubResolverScraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	if scraperutil.MatchesHostSuffix(host, s.domains...) {
		return s.downloadOverride, s.scraperProxy, true
	}
	return nil, nil, false
}

func TestMediaProxyPosterManagerAndOrigins(t *testing.T) {
	var nilSnap *RuntimeSnapshot
	assert.Nil(t, nilSnap.DownloadProxyResolvers())
	t.Setenv(ssrf.ProxyTrustedCIDRsEnv, "127.0.0.1/32")
	t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		return []net.IP{net.ParseIP("10.0.4.41")}, nil
	}))
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer proxySrv.Close()
	gp := models.ProxyConfig{Enabled: true, Profiles: map[string]models.ProxyProfile{"jp": {URL: proxySrv.URL}}}
	client := httpclient.NewAdaptiveMediaProxyHTTPClient(gp, models.ProxyConfig{}, []models.DownloadProxyResolver{stubMediaProxyResolver{domains: []string{"dmm.co.jp"}, scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "jp"}}}, 5*time.Second, 2*time.Second)
	defer client.CloseIdleConnections()
	dmmReq, _ := http.NewRequest("GET", "http://pics.dmm.co.jp/ok.jpg", nil)
	require.NoError(t, client.CheckRedirect(dmmReq, []*http.Request{dmmReq}))
	privReq, _ := http.NewRequest("GET", "http://127.0.0.1/secret", nil)
	require.ErrorContains(t, client.CheckRedirect(privReq, []*http.Request{dmmReq}), "SSRF blocked")
	evilReq, _ := http.NewRequest("GET", "http://evil.example/secret", nil)
	require.ErrorContains(t, client.CheckRedirect(evilReq, []*http.Request{dmmReq}), "SSRF blocked")
	require.ErrorContains(t, client.CheckRedirect(dmmReq, make([]*http.Request, 10)), "too many redirects")

	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir, cfg.Scrapers.Priority, cfg.Scrapers.Proxy = t.TempDir(), []string{"dmm"}, gp
	reg := scraperutil.NewScraperRegistry()
	reg.RegisterInstance(&stubResolverScraper{name: "dmm", domains: []string{"dmm.co.jp"}, scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "jp"}})
	pm := newPosterManagerFromConfigWithTempDir(afero.NewMemMapFs(), cfg, reg, cfg.System.TempDir)
	_, err := pm.DownloadFromURL(context.Background(), "00000000-0000-0000-0000-000000000001", "FSVSS-004", "http://10.0.4.41/blocked.jpg", "ua", "")
	require.ErrorContains(t, err, "SSRF validation failed")

	for origin, want := range map[string]string{"http://example.test": "80", "https://example.test": "443", "http://example.test:8080": "8080", "https://example.test:8443": "8443", "ftp://example.test": ""} {
		u, err := url.Parse(origin)
		require.NoError(t, err)
		require.Equal(t, want, EffectiveOriginPort(u))
	}

	rt := NewAPIRuntime(&APIDeps{CoreDeps: &commandutil.CoreDeps{ScraperRegistry: reg}, Fs: afero.NewMemMapFs()})
	t.Cleanup(rt.Shutdown)
	rt.deps.CoreDeps.SetConfig(cfg)
	rt.InitAPIConfig()
	rt.EnsureRuntime()
	snap := rt.Snapshot()
	require.Len(t, snap.DownloadProxyResolvers(), 1)
	assert.Same(t, snap.PosterManager(), snap.PosterManagerForTempDir(""))
	assert.Same(t, snap.PosterManager(), snap.PosterManagerForTempDir(cfg.System.TempDir))
	assert.NotSame(t, snap.PosterManager(), snap.PosterManagerForTempDir(t.TempDir()))
	assert.Nil(t, NewSnapshotForTesting(rt, rt.GetAPIConfig()).PosterManagerForTempDir(t.TempDir()))
}

func newPosterEpochRuntime(t *testing.T) (*APIRuntime, *config.Config, *config.Config) {
	t.Helper()
	a := config.DefaultConfig(nil, nil)
	a.System.TempDir = filepath.Join(t.TempDir(), "epoch-A")
	b := a.Clone()
	b.System.TempDir = filepath.Join(t.TempDir(), "epoch-B")
	fs := afero.NewMemMapFs()
	rt := NewAPIRuntime(&APIDeps{CoreDeps: &commandutil.CoreDeps{}, Fs: fs})
	rt.ReplaceReloadable(a, scraperutil.NewScraperRegistry())
	rt.EnsureRuntime()
	t.Cleanup(func() { rt.GetRuntime().Shutdown(); require.NoError(t, rt.deps.CoreDeps.Close()) })
	writeCoreTestJPEG(t, fs, filepath.Join(a.System.TempDir, "posters", "job", "poster-full.jpg"), 200, 300)
	writeCoreTestJPEG(t, fs, filepath.Join(b.System.TempDir, "posters", "job", "poster-full.jpg"), 400, 500)
	return rt, a, b
}

func assertPosterEpoch(t *testing.T, pm poster.PosterManagerInterface, root string, width int) {
	t.Helper()
	res, err := pm.CropWithBounds(t.Context(), "job", "poster", 0, 0, 100, 100, 0)
	require.NoError(t, err)
	require.Equal(t, filepath.Join(root, "posters", "job", "poster-full.jpg"), res.FullPath)
	require.Equal(t, width, res.SourceWidth)
}

func TestPosterManagerConstructionPinsReloadEpochAndStaleBypass(t *testing.T) {
	for _, snapshot := range []bool{false, true} {
		rt, a, b := newPosterEpochRuntime(t)
		old := rt.Snapshot()
		state := rt.GetRuntime()
		state.posterMgrCreateMu.Lock()
		var once sync.Once
		release := func() { once.Do(state.posterMgrCreateMu.Unlock) }
		var workers sync.WaitGroup
		defer joinLifecycleWorkers(t, release, &workers)
		res := make(chan poster.PosterManagerInterface, 1)
		workers.Add(1)
		go func() {
			defer workers.Done()
			if snapshot {
				res <- old.PosterManager()
			} else {
				res <- rt.GetPosterManager()
			}
		}()
		deadline := time.Now().Add(5 * time.Second)
		for {
			buf := make([]byte, 1<<20)
			if strings.Contains(string(buf[:runtime.Stack(buf, true)]), "(*RuntimeState).GetPosterManager") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("poster getter did not block")
			}
			runtime.Gosched()
		}
		reloaded := make(chan struct{})
		workers.Add(1)
		go func() {
			defer workers.Done()
			rt.ReplaceReloadable(b, scraperutil.NewScraperRegistry())
			close(reloaded)
		}()
		awaitReloadWriter(t, rt)
		release()
		first := awaitLifecycle(t, res)
		awaitLifecycle(t, reloaded)
		assertPosterEpoch(t, first, a.System.TempDir, 200)
		assertPosterEpoch(t, rt.Snapshot().PosterManager(), b.System.TempDir, 400)
		assertPosterEpoch(t, old.PosterManager(), a.System.TempDir, 200)
	}
	for _, populate := range []bool{false, true} {
		rt, a, b := newPosterEpochRuntime(t)
		old := rt.Snapshot()
		rt.ReplaceReloadable(b, scraperutil.NewScraperRegistry())
		var current poster.PosterManagerInterface
		if populate {
			current = rt.GetPosterManager()
		}
		assertPosterEpoch(t, old.PosterManager(), a.System.TempDir, 200)
		if current == nil {
			current = rt.GetPosterManager()
		}
		assertPosterEpoch(t, current, b.System.TempDir, 400)
	}
}

type statOnlyFS struct {
	afero.Fs
	statFn func(string) (os.FileInfo, error)
}

func (s *statOnlyFS) Stat(name string) (os.FileInfo, error) {
	if s.statFn != nil {
		return s.statFn(name)
	}
	return s.Fs.Stat(name)
}

func TestAPICore_CoverageEdges(t *testing.T) {
	if runtime.GOOS != "windows" {
		root := t.TempDir()
		t.Chdir(root)
		require.NoError(t, os.Remove(root))
		_, err := NewPathValidatorWithUNC(afero.NewOsFs(), []string{os.TempDir()}, nil, false, nil).ValidateDir("relative")
		require.Error(t, err)
	}
	dir := t.TempDir()
	got, err := NewPathValidatorWithUNC(&statOnlyFS{Fs: afero.NewOsFs()}, []string{dir}, nil, false, nil).canonicalizePath(filepath.Join(dir, "missing", "child"))
	require.NoError(t, err)
	assert.Contains(t, got, "child")
	_, err = NewPathValidatorWithUNC(&statOnlyFS{Fs: afero.NewOsFs(), statFn: func(string) (os.FileInfo, error) { return nil, errors.New("wedged") }}, []string{dir}, nil, false, nil).canonicalizePath(filepath.Join(dir, "missing", "child"))
	require.ErrorIs(t, err, apperrors.ErrPathUnresolvable)

	m := &models.Movie{ID: "IPX-001", Title: "IPX-001"}
	nfo.RemapParsedNFOTitleForMerge(m, "Scraped Title")
	assert.Equal(t, "IPX-001", m.Title)
	assert.Len(t, workflow.IdentifyDifferences(&models.Movie{Director: "A", Runtime: 100}, &models.Movie{Director: "B", Runtime: 120}, &models.Movie{Director: "M", Runtime: 110}), 2)
	ctx := context.Background()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.RunMigrationsOnStartup(ctx))
	jr, hr := database.NewJobRepository(db), database.NewHistoryRepository(db)
	rtNoAlias := NewAPIRuntime(&APIDeps{
		CoreDeps: &commandutil.CoreDeps{ScraperRegistry: scraperutil.NewScraperRegistry(), DB: db},
		Repos:    database.Repositories{ContentRepos: database.ContentRepos{MovieRepo: database.NewMovieRepository(db)}},
	})
	rtNoAlias.SetConfig(config.DefaultConfig(nil, nil))
	rtNoAlias.InitAPIConfig()
	require.NotNil(t, rtNoAlias.GetWorkflow())
	rtNoAlias.InvalidateWorkflowCaches()
	require.NotNil(t, worker.NewJobStore(jr, nil, nil, "", nil, nil, worker.WithHistoryRepo(hr)).CreateJob([]string{"/a.mp4"}))
	require.NotEmpty(t, worker.NewJobStore(jr, nil, nil, "", nil, nil, worker.WithHistoryRepo(hr)).ListJobs())
	ar := database.NewActressRepository(db)
	actress := &models.Actress{FirstName: "Old", LastName: "Name", JapaneseName: "旧名"}
	require.NoError(t, ar.Create(ctx, actress))
	require.NoError(t, db.DB.Exec("DROP TABLE credit_collisions").Error)
	actress.JapaneseName = "新名"
	require.Error(t, ar.Update(ctx, actress))
}

func installRuntimeEvidence(t *testing.T, directory, name string) string {
	t.Helper()
	snap, err := actresscache.Build(t.Context(), []actresscache.Evidence{{Source: "r18dev", SourceID: "007", Metadata: actresscache.Metadata{JapaneseName: name}, Provenance: actresscache.Provenance{ObservedAt: time.Now().UTC(), SourceURL: "https://example.invalid/local", DatasetSHA256: strings.Repeat("a", 64), ParserRevision: "test"}}}, offline.DefaultLimits().Store.Artifact)
	require.NoError(t, err)
	manifest, err := json.Marshal(artifactstore.Manifest{Version: 1, Scope: "supplied-file-only", ArtifactSHA256: snap.Digest(), ArtifactBytes: int64(len(snap.Bytes())), Source: r18dump.Receipt{SHA256: strings.Repeat("a", 64), Bytes: 1, Rows: 1, ActressRows: 1}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(directory, snap.Digest()+".ndjson"), snap.Bytes(), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(directory, "current.json"), append(manifest, '\n'), 0600))
	return snap.Digest()
}

type offlineRuntimeRepository struct {
	database.ActressRepositoryInterface
	actressnamesync.Repository
	due func(context.Context) ([]database.ActressSyncJob, error)
}

func (r *offlineRuntimeRepository) DueOfflineNameSyncJobs(ctx context.Context, _ time.Time, _ string, _ int) ([]database.ActressSyncJob, error) {
	return r.due(ctx)
}

func newOfflineRuntime(t *testing.T, cfg *config.Config, repo database.ActressRepositoryInterface) *APIRuntime {
	t.Helper()
	rt := NewAPIRuntime(&APIDeps{Repos: database.Repositories{ContentRepos: database.ContentRepos{ActressRepo: repo}}})
	rt.SetConfig(cfg)
	t.Cleanup(rt.Shutdown)
	return rt
}

func TestOfflineEvidenceAndNameSyncRuntime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := NewAPIRuntime(nil)
		ctx, rel, err := rt.BeginOfflineScrapeEvidence(t.Context(), true)
		require.NoError(t, err)
		done := make(chan struct{})
		go func() { rt.Shutdown(); close(done) }()
		synctest.Wait()
		require.ErrorIs(t, ctx.Err(), context.Canceled)
		rel()
		rel()
		synctest.Wait()
		<-done
		_, _, err = rt.BeginOfflineScrapeEvidence(t.Context(), true)
		require.ErrorIs(t, err, ErrOfflineEvidenceShuttingDown)
		_, err = rt.AdmitOfflineEvidenceOperation(true)
		require.ErrorIs(t, err, ErrOfflineEvidenceShuttingDown)
		off, r2, err := rt.BeginOfflineScrapeEvidence(t.Context(), false)
		require.NoError(t, err)
		defer r2()
		require.Nil(t, scrapeevidence.Resolve(off, nil, false))
	})

	dir := t.TempDir()
	digestA := installRuntimeEvidence(t, dir, "A")
	db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "iso.db"), LogLevel: "silent"})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	cfg := config.DefaultConfig(nil, nil)
	cfg.Metadata.OfflineScrapeEvidence.Enabled = true
	cfg.Metadata.OfflineScrapeEvidence.ArtifactDirectory = dir
	cfg.Metadata.ActressDatabase.OfflineNameSync.Enabled = true
	cfg.Metadata.ActressDatabase.OfflineNameSync.ArtifactDirectory = dir
	rt := newOfflineRuntime(t, cfg, database.NewActressRepository(db))
	rt.StartOfflineNameSync()
	<-rt.OfflineNameSync().Ready()
	ctx, rel, err := rt.BeginOfflineScrapeEvidenceForFiles(t.Context(), true, 4)
	require.NoError(t, err)
	defer rel()
	digestB := installRuntimeEvidence(t, dir, "B")
	_, err = rt.OfflineNameSync().Reload(t.Context())
	require.NoError(t, err)
	raw := &models.ScraperResult{Source: "r18dev"}
	raw.SetR18DumpActorReferences([]string{"007"})
	require.Equal(t, digestA, scrapeevidence.Resolve(ctx, []*models.ScraperResult{raw}, false).SnapshotDigest)
	fresh, relF, err := rt.BeginOfflineScrapeEvidence(t.Context(), true)
	require.NoError(t, err)
	defer relF()
	require.Equal(t, digestB, scrapeevidence.Resolve(fresh, []*models.ScraperResult{raw}, false).SnapshotDigest)
	encoded, err := json.Marshal(raw)
	require.NoError(t, err)
	var forged models.ScraperResult
	require.NoError(t, json.Unmarshal(encoded, &forged))
	untrusted, relU, err := rt.BeginOfflineScrapeEvidence(t.Context(), true)
	require.NoError(t, err)
	defer relU()
	require.Equal(t, scrapeevidence.UnsupportedIdentity, scrapeevidence.Resolve(untrusted, []*models.ScraperResult{&forged}, false).Outcome)
	require.Nil(t, scrapeevidence.Resolve(t.Context(), []*models.ScraperResult{raw}, false))

	var absent *APIRuntime
	require.Nil(t, absent.OfflineScrapeEvidence())
	_, err = absent.AdmitOfflineEvidenceOperation(true)
	require.ErrorIs(t, err, ErrOfflineEvidenceShuttingDown)
	rOff, err := absent.AdmitOfflineEvidenceOperation(false)
	require.NoError(t, err)
	rOff()
	_, _, err = absent.BeginOfflineScrapeEvidence(t.Context(), true)
	require.ErrorIs(t, err, ErrOfflineEvidenceShuttingDown)
	_, rOff2, err := absent.BeginOfflineScrapeEvidence(t.Context(), false)
	require.NoError(t, err)
	rOff2()

	rtNil := NewAPIRuntime(nil)
	defer rtNil.Shutdown()
	off, rOff3 := rtNil.LinkOfflineEvidenceOperationContext(nil, false)
	rOff3()
	require.NoError(t, off.Err())
	linked, rL := rtNil.LinkOfflineEvidenceOperationContext(nil, true)
	rL()
	require.ErrorIs(t, linked.Err(), context.Canceled)
	rtNil.Shutdown()
	parent, cancelP := context.WithCancel(t.Context())
	defer cancelP()
	la, rLA := rtNil.LinkOfflineEvidenceOperationContext(parent, true)
	require.ErrorIs(t, la.Err(), context.Canceled)
	rLA()
	lo, rLO := rtNil.LinkOfflineEvidenceOperationContext(parent, false)
	require.Same(t, parent, lo)
	rLO()

	synctest.Test(t, func(t *testing.T) {
		store := NewTokenStore().(*tokenStore)
		rtP := NewAPIRuntime(&APIDeps{TokenStore: store})
		entered, failPin, rec, closed := make(chan context.Context, 1), make(chan struct{}), make(chan any, 1), make(chan struct{})
		pv := &struct{ s string }{"interrupted"}
		go func() {
			defer func() { rec <- recover() }()
			_, _, _ = rtP.beginOfflineScrapeEvidenceForFiles(t.Context(), true, 1, func(c context.Context, _ int) (context.Context, func()) {
				defer close(closed)
				entered <- c
				<-failPin
				panic(pv)
			})
		}()
		l := <-entered
		stopped := make(chan struct{})
		go func() { rtP.Shutdown(); close(stopped) }()
		synctest.Wait()
		require.ErrorIs(t, l.Err(), context.Canceled)
		close(failPin)
		require.Same(t, pv, <-rec)
		synctest.Wait()
		<-closed
		<-stopped
		<-store.done
	})

	require.Nil(t, absent.OfflineNameSync())
	absent.StartOfflineNameSync()
	require.Nil(t, NewAPIRuntime(nil).OfflineNameSync())
	NewAPIRuntime(nil).StartOfflineNameSync()
	require.Nil(t, newOfflineRuntime(t, cfg, nil).OfflineNameSync())
	invalid := cfg.Clone()
	invalid.Metadata.ActressDatabase.OfflineNameSync.MaxQueuedJobs = 33
	rtInv := newOfflineRuntime(t, invalid, &offlineRuntimeRepository{})
	require.Nil(t, rtInv.OfflineNameSync())
	rtInv.StartOfflineNameSync()
	rtStopped := newOfflineRuntime(t, config.DefaultConfig(nil, nil), &offlineRuntimeRepository{})
	rtStopped.Shutdown()
	rtStopped.StartOfflineNameSync()

	canceledCtx, cancelFn := context.WithCancel(t.Context())
	cancelFn()
	canceledSvc, err := actressnamesync.New(canceledCtx, &offlineRuntimeRepository{}, actressnamesync.Options{Enabled: true, ArtifactDirectory: dir})
	require.NoError(t, err)
	canceledSvc.Run()

	synctest.Test(t, func(t *testing.T) {
		started, canceled, rel := make(chan context.Context, 1), make(chan struct{}), make(chan struct{})
		var once sync.Once
		relFn := func() { once.Do(func() { close(rel) }) }
		repo := &offlineRuntimeRepository{due: func(ctx context.Context) ([]database.ActressSyncJob, error) {
			started <- ctx
			<-ctx.Done()
			close(canceled)
			<-rel
			return nil, ctx.Err()
		}}
		syncCfg := config.DefaultConfig(nil, nil)
		syncCfg.Metadata.ActressDatabase.OfflineNameSync.Enabled = true
		syncCfg.Metadata.ActressDatabase.OfflineNameSync.ArtifactDirectory = filepath.Join(t.TempDir(), "not-provisioned")
		rtW := newOfflineRuntime(t, syncCfg, repo)
		store := NewTokenStore().(*tokenStore)
		rtW.deps.TokenStore = store
		defer func() { relFn(); rtW.Shutdown() }()
		rtW.StartOfflineNameSync()
		synctest.Wait()
		<-started
		stopped := make(chan struct{})
		go func() { rtW.Shutdown(); close(stopped) }()
		synctest.Wait()
		requireClosedStartupSweepSignal(t, canceled, "worker not canceled")
		relFn()
		synctest.Wait()
		requireClosedStartupSweepSignal(t, stopped, "worker not joined")
		requireClosedStartupSweepSignal(t, store.done, "store not closed")
	})

	origNew := newOfflineNameSyncService
	t.Cleanup(func() { newOfflineNameSyncService = origNew })
	newOfflineNameSyncService = func(context.Context, actressnamesync.Repository, actressnamesync.Options) (*actressnamesync.Service, error) {
		return nil, errors.New("init fail")
	}
	require.Nil(t, newOfflineRuntime(t, config.DefaultConfig(nil, nil), &offlineRuntimeRepository{}).OfflineNameSync())
}
