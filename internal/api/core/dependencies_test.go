package core

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"math"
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

	"github.com/gin-gonic/gin"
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
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/r18devdump"
	"github.com/javinizer/javinizer-go/internal/scrapeevidence"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/ssrf"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/javinizer/javinizer-go/internal/update"
	ws "github.com/javinizer/javinizer-go/internal/websocket"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

func newCoreDB(t *testing.T, dsn string) *database.DB {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return db
}

func newCfg(host string, port, maxFiles int) *config.Config {
	return &config.Config{
		Server:  config.ServerConfig{Host: host, Port: port},
		API:     config.APIConfig{Security: config.SecurityConfig{MaxFilesPerScan: maxFiles}},
		Logging: config.LoggingConfig{Level: "info"},
	}
}

func newRT(cfg *config.Config) *APIRuntime {
	rt := NewAPIRuntime(&APIDeps{CoreDeps: &commandutil.CoreDeps{ScraperRegistry: scraperutil.NewScraperRegistry()}})
	rt.SetConfig(cfg)
	rt.InitAPIConfig()
	return rt
}

func awaitCh[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("operation timed out")
		var zero T
		return zero
	}
}

func requireClosed(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-ch:
	default:
		t.Fatal(msg)
	}
}

func awaitReloadWriter(t *testing.T, rt *APIRuntime) {
	t.Helper()
	for dl := time.Now().Add(5 * time.Second); rt.reloadMu.TryRLock(); {
		rt.reloadMu.RUnlock()
		if time.Now().After(dl) {
			t.Fatal("reload writer did not queue")
		}
		runtime.Gosched()
	}
}

func joinWorkers(t *testing.T, release func(), wg *sync.WaitGroup) {
	t.Helper()
	release()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	awaitCh(t, done)
}

func withEvalSymlinksFunc(t *testing.T, fn func(string) (string, error)) {
	t.Helper()
	orig := evalSymlinksFunc
	evalSymlinksFunc = fn
	t.Cleanup(func() { evalSymlinksFunc = orig })
}

func pv(fs afero.Fs, allow, deny []string) *PathValidator {
	return NewPathValidatorWithUNC(fs, allow, deny, false, nil)
}

func writeJPEG(t *testing.T, fs afero.Fs, path string, w, h int) {
	t.Helper()
	require.NoError(t, fs.MkdirAll(filepath.Dir(path), 0755))
	f, err := fs.Create(path)
	require.NoError(t, err)
	defer func() { require.NoError(t, f.Close()) }()
	require.NoError(t, jpeg.Encode(f, image.NewRGBA(image.Rect(0, 0, w, h)), &jpeg.Options{Quality: 90}))
}

type mockAuth struct {
	initialized bool
	username    string
}

func (m *mockAuth) SessionTTL() time.Duration                             { return 24 * time.Hour }
func (m *mockAuth) PersistentSessionTTL() time.Duration                   { return 30 * 24 * time.Hour }
func (m *mockAuth) IsInitialized() bool                                   { return m.initialized }
func (m *mockAuth) AuthenticateSession(string) (string, error)            { return m.username, nil }
func (m *mockAuth) Setup(u, _ string) error                               { m.username, m.initialized = u, true; return nil }
func (m *mockAuth) Login(string, string, bool) (string, error)            { return "session-id", nil }
func (m *mockAuth) Logout(string)                                         {}
func (m *mockAuth) ValidateToken(context.Context, string) (string, error) { return "token-id", nil }
func (m *mockAuth) UpdateTokenLastUsed(context.Context, string) error     { return nil }
func (m *mockAuth) GetEnv(key string) string                              { return os.Getenv(key) }

type roundTripFn func(*http.Request) (*http.Response, error)

func (f roundTripFn) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type countingScraper struct {
	models.Scraper
	closes atomic.Int32
}

func (s *countingScraper) Name() string { return "lifecycle" }
func (s *countingScraper) Close() error { s.closes.Add(1); return nil }

type openHookFs struct {
	afero.Fs
	target           string
	entered, release chan struct{}
	eOnce, rOnce     sync.Once
	err              error
	calls            *atomic.Int32
}

func (f *openHookFs) Open(name string) (afero.File, error) {
	if filepath.Clean(name) == filepath.Clean(f.target) {
		if f.calls != nil {
			f.calls.Add(1)
		}
		if f.err != nil {
			return nil, f.err
		}
		f.eOnce.Do(func() { close(f.entered) })
		<-f.release
	}
	return f.Fs.Open(name)
}

func (f *openHookFs) unblock() { f.rOnce.Do(func() { close(f.release) }) }

type statHookFs struct {
	afero.Fs
	fn func(string) (os.FileInfo, error)
}

func (f *statHookFs) Stat(name string) (os.FileInfo, error) { return f.fn(name) }
func (f *statHookFs) Name() string                          { return "statHookFs" }

type noIdentityInfo struct{ os.FileInfo }

func (noIdentityInfo) Sys() any { return nil }

type sweepRepo struct {
	database.BatchFileOperationRepositoryInterface
	rows       []models.BatchFileOperation
	ctxSeen    chan context.Context
	once       sync.Once
	findReplFn func(context.Context) ([]models.BatchFileOperation, error)
}

func (r *sweepRepo) FindOperationsWithReplacements(ctx context.Context) ([]models.BatchFileOperation, error) {
	if r.findReplFn != nil {
		return r.findReplFn(ctx)
	}
	return nil, nil
}
func (r *sweepRepo) FindOperationsWithLedger(ctx context.Context) ([]models.BatchFileOperation, error) {
	if r.ctxSeen != nil {
		r.once.Do(func() { r.ctxSeen <- ctx })
	}
	return r.rows, nil
}
func (r *sweepRepo) FindOperationsByDestination(context.Context, string) ([]models.BatchFileOperation, error) {
	return nil, nil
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

type stubProxyResolver struct {
	domains                        []string
	downloadOverride, scraperProxy *models.ProxyConfig
}

func (s stubProxyResolver) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	if scraperutil.MatchesHostSuffix(host, s.domains...) {
		return s.downloadOverride, s.scraperProxy, true
	}
	return nil, nil, false
}

type stubResolverScraper struct {
	stubProxyResolver
	name string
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

type countingDumpLookup struct {
	models.R18DevDumpLookup
	closes atomic.Int32
}

func (c *countingDumpLookup) LookupByDVDID(context.Context, string) (string, error) {
	return "", models.ErrDumpMiss
}
func (c *countingDumpLookup) LookupByContentID(context.Context, string) (string, error) {
	return "", models.ErrDumpMiss
}
func (c *countingDumpLookup) MatchByDisplayID(context.Context, string) ([]models.DumpMatch, error) {
	return nil, models.ErrDumpMiss
}
func (c *countingDumpLookup) LookupMovie(context.Context, string) (*models.DumpMovie, error) {
	return nil, models.ErrDumpMiss
}
func (c *countingDumpLookup) Stats(context.Context) (models.DumpStats, error) {
	return models.DumpStats{}, nil
}
func (c *countingDumpLookup) Close() error { c.closes.Add(1); return nil }

type lifecycleJobStore struct {
	worker.JobStoreInterface
	mu      sync.Mutex
	workers []int
}

func (s *lifecycleJobStore) SetReconstructionDeps(m matcher.MatcherInterface, p poster.PosterGenerator, c worker.BatchJobConfig) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.JobStoreInterface.SetReconstructionDeps(m, p, c)
	s.workers = append(s.workers, c.MaxWorkers)
}

type barrierProfileRepo struct {
	database.ProfileRepositoryInterface
	barrier chan struct{}
	calls   atomic.Int32
	total   int32
}

func (b *barrierProfileRepo) FindByIDOrSlugOrName(ctx context.Context, key string) (*models.Profile, error) {
	m, err := b.ProfileRepositoryInterface.FindByIDOrSlugOrName(ctx, key)
	if err != nil {
		return nil, err
	}
	if b.calls.Add(1) == b.total {
		close(b.barrier)
	} else {
		<-b.barrier
	}
	return m, nil
}

type offlineRepo struct {
	database.ActressRepositoryInterface
	actressnamesync.Repository
	due func(context.Context) ([]database.ActressSyncJob, error)
}

func (r *offlineRepo) DueOfflineNameSyncJobs(ctx context.Context, _ time.Time, _ string, _ int) ([]database.ActressSyncJob, error) {
	return r.due(ctx)
}

func TestAPIDeps_GetConfig(t *testing.T) {
	t.Run("returns_config_when_set", func(t *testing.T) {
		cfg := &config.Config{ConfigVersion: 1}
		deps := &APIDeps{}
		rt := NewAPIRuntime(deps)
		rt.SetConfig(cfg)
		assert.Equal(t, cfg, deps.CoreDeps.GetConfig())
	})
	t.Run("panics_when_CoreDeps_is_nil", func(t *testing.T) {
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

func TestAPIDeps_BasicsAndRuntime(t *testing.T) {
	fs, js, rs := afero.NewMemMapFs(), &worker.JobStore{}, NewRuntimeState()
	cfg := &config.Config{API: config.APIConfig{Security: config.SecurityConfig{AllowedDirectories: []string{"/media"}}}, System: config.SystemConfig{TempDir: "/memfs-api-temp"}}
	deps := &APIDeps{Repos: database.Repositories{ContentRepos: database.ContentRepos{MovieRepo: &database.MovieRepository{}}, JobRepo: &database.JobRepository{}, BatchFileOpRepo: &database.BatchFileOperationRepository{}}, JobStore: js, Fs: fs}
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
	auth := &mockAuth{}
	deps.Auth = auth
	assert.Equal(t, 24*time.Hour, deps.Auth.SessionTTL())
	assert.False(t, deps.Auth.IsInitialized())
	require.NoError(t, deps.Auth.Setup("u", "p"))
	assert.True(t, deps.Auth.IsInitialized())
	emptyRT := NewAPIRuntime(&APIDeps{})
	emptyRT.InitAPIConfig()
	assert.Equal(t, APIConfig{}, emptyRT.GetAPIConfig())
	assert.Equal(t, APIConfig{}, ConfigFromAppConfig(nil))

	res := ConfigFromAppConfig(&config.Config{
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
	})
	assert.Equal(t, "0.0.0.0", res.Host)
	assert.Equal(t, 8080, res.Port)
	assert.Equal(t, 100, res.MaxFilesPerScan)
	assert.True(t, res.AllowUNC && res.ForceSecureCookies && res.NFOEnabled && res.NFOPerFile && res.AllowRevert && res.RegexEnabled && res.VersionCheckEnabled)
	assert.Equal(t, string(operationmode.OperationModeOrganize), res.OperationMode)
	assert.Equal(t, 120*time.Second, res.WorkerTimeout)
	assert.Equal(t, "data/javinizer.db", res.DatabaseDSN)

	cfg1, cfg2 := newCfg("host1", 1111, 10), newCfg("host2", 2222, 20)
	rtC := newRT(cfg1)
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 100 {
			_ = rtC.deps.CoreDeps.GetConfig()
			if ac := rtC.GetAPIConfig(); ac.Host == "host1" {
				assert.Equal(t, 1111, ac.Port)
			} else if ac.Host == "host2" {
				assert.Equal(t, 2222, ac.Port)
			}
		}
	})
	wg.Go(func() {
		for range 100 {
			rtC.ReplaceReloadable(cfg1, scraperutil.NewScraperRegistry())
			rtC.ReplaceReloadable(cfg2, scraperutil.NewScraperRegistry())
		}
	})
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
	for _, d := range []*APIDeps{{}, {CoreDeps: &commandutil.CoreDeps{}}} {
		sc, err := NewAPIRuntime(d).SparseSaveContext()
		require.NoError(t, err)
		assert.Empty(t, sc.KnownScraperNames)
	}

	raceCD := &commandutil.CoreDeps{}
	raceCD.ReplaceReloadable(config.DefaultConfig(nil, nil), scraperutil.NewScraperRegistry())
	raceRT := NewAPIRuntime(&APIDeps{CoreDeps: raceCD})
	t.Cleanup(func() { raceRT.Shutdown(); _ = raceCD.Close() })
	raceRT.SetConfig(config.DefaultConfig(nil, nil))
	wg.Go(func() {
		for range 30 {
			raceRT.EnsureRuntime()
			_ = raceRT.GetRuntime()
		}
	})
	wg.Go(func() {
		for range 30 {
			raceRT.ReplaceReloadable(config.DefaultConfig(nil, nil), scraperutil.NewScraperRegistry())
		}
	})
	wg.Go(func() {
		for range 30 {
			_, err := raceRT.SparseSaveContext()
			assert.NoError(t, err)
		}
	})
	wg.Wait()

	st := NewRuntimeState()
	assert.NotPanics(t, st.Shutdown)
	require.NotNil(t, st.ResetWebSocketHub())
	st.Shutdown()
	assert.Nil(t, st.wsHubCancel)
	assert.Nil(t, st.wsHubShutdown)
	hub := ws.NewHub()
	st.SetWebSocketHubForTesting(hub)
	assert.Equal(t, hub, st.WebSocketHub())
	st.SetWebSocketUpgraderForTesting(websocket.Upgrader{ReadBufferSize: 512})
	assert.Equal(t, 512, st.WebSocketUpgrader().ReadBufferSize)
	wg.Go(func() {
		for range 50 {
			_ = st.WebSocketHub()
			_ = st.WebSocketUpgrader()
		}
	})
	wg.Go(func() {
		for range 50 {
			st.SetWebSocketUpgrader(websocket.Upgrader{})
		}
	})
	wg.Go(func() {
		cnt := 0
		st.WithConfigUpdateLock(func() { cnt++ })
		assert.Equal(t, 1, cnt)
	})
	wg.Wait()
	stuck, cancelled := NewRuntimeState(), false
	stuck.wsHubCancel, stuck.wsHubShutdown = func() { cancelled = true }, make(chan struct{})
	start := time.Now()
	stuck.Shutdown()
	require.True(t, cancelled && stuck.wsHubCancel == nil)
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
		wg.Go(func() { f, err := rt.getWorkflowFactory(); assert.NoError(t, err); factories[i] = f })
	}
	wg.Wait()
	for i := 1; i < 10; i++ {
		assert.Same(t, factories[0], factories[i])
	}
	for range 10 {
		wg.Go(func() { wf, err := factories[0].NewScrapeOnlyWorkflow(); assert.NoError(t, err); assert.NotNil(t, wf) })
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

	pCfg := config.DefaultConfig(nil, nil)
	pCfg.Matching.Extensions, pCfg.Matching.MinSizeMB = []string{".mp4"}, 0
	rtPart := NewAPIRuntime(&APIDeps{})
	rtPart.ReplaceReloadable(pCfg, scraperutil.NewScraperRegistry())
	require.Nil(t, rtPart.GetWorkflow())
	_, err = rtPart.GetBatchWorkflow("j")
	require.ErrorContains(t, err, "scraper must not be nil")
	scan, err := rtPart.Snapshot().ScanOnlyWorkflow()
	require.NoError(t, err)
	rtPart.InvalidateWorkflowCaches()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ABC-123.mp4"), []byte("x"), 0o600))
	sr, err := scan.ScanAndMatch(t.Context(), workflow.ScanAndMatchCmd{Directory: dir})
	require.NoError(t, err)
	require.Len(t, sr.Files, 1)
	require.Equal(t, "ABC-123", sr.Files[0].MovieID)

	st, calls := NewRuntimeState(), 0
	for range 2 {
		require.Nil(t, st.GetPosterManager(func() poster.PosterManagerInterface { calls++; return nil }))
	}
	require.Equal(t, 2, calls)

	_, _, err = BootstrapAPIWithOpts(nil, "", nil, &commandutil.DependenciesOptions{})
	require.ErrorContains(t, err, "config cannot be nil")
	_, _, err = BootstrapAPI(nil, "", nil)
	require.ErrorContains(t, err, "config cannot be nil")
	badDB := config.DefaultConfig(nil, nil)
	badDB.Database.Type, badDB.Database.DSN = "unsupported", ":memory:"
	_, _, err = BootstrapAPIWithOpts(badDB, "", nil, &commandutil.DependenciesOptions{})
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

func TestHotReload_RacesAndLocks(t *testing.T) {
	cfgA, cfgB := newCfg("hostA", 1111, 100), newCfg("hostB", 2222, 200)
	rt1 := newRT(cfgA)
	swapped, proceed, errCh := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	rt1.reloadPauseAfterRegistry = func() { close(swapped); <-proceed }
	go func() { errCh <- rt1.ReloadConfig(cfgB) }()
	<-swapped
	require.Equal(t, rt1.deps.CoreDeps.GetConfig().Server.Port, rt1.GetAPIConfig().Port)
	close(proceed)
	require.NoError(t, <-errCh)

	rt2 := newRT(cfgA)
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

	rt3, stop := newRT(cfgA), make(chan struct{})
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
	require.ErrorContains(t, NewAPIRuntime(&APIDeps{}).ReloadConfig(nil), "config is nil")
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

	hold, release, relDone := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() { _ = rt3.WithReloadLock(func() error { close(hold); <-release; return nil }) }()
	<-hold
	go func() { relDone <- rt3.ReloadConfig(cfgA) }()
	select {
	case err := <-relDone:
		t.Fatalf("ReloadConfig escaped lock: %v", err)
	case <-time.After(40 * time.Millisecond):
	}
	close(release)
	require.NoError(t, <-relDone)

	fired := make(chan struct{})
	rt3.reloadPauseAfterRegistry = func() { require.Equal(t, "hostB", rt3.deps.CoreDeps.GetConfig().Server.Host); close(fired) }
	rt3.ReplaceReloadable(cfgB, scraperutil.NewScraperRegistry())
	<-fired
}

func TestBootstrapAPIDeps_EventErrorAndCandidatePrune(t *testing.T) {
	t.Setenv("JAVINIZER_DATA_DIR", t.TempDir())
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	var calls atomic.Int32
	orig := http.DefaultTransport
	http.DefaultTransport = roundTripFn(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"tag_name":"v9.9.9","prerelease":false}`)), Request: req}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = orig; assert.Equal(t, int32(1), calls.Load()) })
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

func TestReloadRegistryPartialConstructionRetainsDumpUntilShutdown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dump.db")
	_, err := r18devdump.Import(context.Background(), strings.NewReader("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\n"), path, r18devdump.ImportOptions{})
	require.NoError(t, err)
	rt := newRT(newCfg("old", 1000, 10))
	t.Cleanup(func() { require.NoError(t, rt.deps.CoreDeps.Close()) })
	oldScraper := &countingScraper{}
	rt.deps.CoreDeps.GetRegistry().RegisterInstance(oldScraper)
	var stores []*r18devdump.Store
	var scrapers []*countingScraper
	for _, port := range []int{2000, 3000} {
		cfg := newCfg("new", port, 20)
		cfg.Metadata.R18DevDump = config.R18DevDumpConfig{Enabled: true, Path: path}
		reg, good := scraperutil.NewScraperRegistry(), &countingScraper{}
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

	for _, replace := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			reg, s := scraperutil.NewScraperRegistry(), &countingScraper{}
			reg.RegisterInstance(s)
			rt := NewAPIRuntime(&APIDeps{CoreDeps: &commandutil.CoreDeps{ScraperRegistry: reg}})
			rt.EnsureRuntime()
			done := rt.TrackBackgroundTask()
			if replace {
				rt.ReplaceReloadable(&config.Config{}, scraperutil.NewScraperRegistry())
				stopped := make(chan error, 1)
				go func() { stopped <- rt.CloseAfterHTTPDrain(time.Minute) }()
				synctest.Wait()
				require.Zero(t, s.closes.Load())
				done()
				synctest.Wait()
				require.NoError(t, <-stopped)
			} else {
				require.ErrorContains(t, rt.CloseAfterHTTPDrain(time.Second), "dependencies remain open")
				require.Zero(t, s.closes.Load())
				done()
				require.NoError(t, rt.CloseAfterHTTPDrain(time.Second))
			}
			require.EqualValues(t, 1, s.closes.Load())
		})
	}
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
		rt, start := NewAPIRuntime(&APIDeps{}), make(chan struct{})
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
	fs := &openHookFs{Fs: base, target: root, entered: make(chan struct{}), release: make(chan struct{})}
	repo := &sweepRepo{rows: []models.BatchFileOperation{{ID: 1, GeneratedFiles: `{"roots":["/blocked-ledger-root"]}`, RevertStatus: models.RevertStatusApplied}}, ctxSeen: make(chan context.Context, 1)}
	rt := NewAPIRuntime(&APIDeps{})
	rt.EnsureRuntime()
	serverCtx := rt.ServerCtx()
	rt.configureStartupSweep(fs, repo)
	t.Cleanup(func() { fs.unblock(); rt.Shutdown() })
	rt.StartStartupSweep()
	<-fs.entered
	require.Same(t, serverCtx, <-repo.ctxSeen)
	require.False(t, rt.WaitBackgroundTasks(40*time.Millisecond))
	rt.StartStartupSweep()
	fs.unblock()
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
		fs2 := &openHookFs{Fs: b2, target: r2, entered: make(chan struct{}), release: make(chan struct{})}
		repo2 := &sweepRepo{rows: []models.BatchFileOperation{{ID: 1, GeneratedFiles: `{"roots":["/blocked-startup-root"]}`, RevertStatus: models.RevertStatusApplied}}, ctxSeen: make(chan context.Context, 1)}
		rtB := NewAPIRuntime(&APIDeps{})
		rtB.configureStartupSweep(fs2, repo2)
		defer func() { fs2.unblock(); rtB.Shutdown(); synctest.Wait() }()
		rtB.StartStartupSweep()
		synctest.Wait()
		requireClosed(t, fs2.entered, "did not enter fs")
		stopped := make(chan struct{})
		go func() { rtB.Shutdown(); close(stopped) }()
		synctest.Wait()
		fs2.unblock()
		synctest.Wait()
		requireClosed(t, stopped, "did not join")
	})
	synctest.Test(t, func(t *testing.T) {
		started, canceled, rel, finished := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(rel) })
		sRepo := &sweepRepo{findReplFn: func(ctx context.Context) ([]models.BatchFileOperation, error) {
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
		defer func() { unblock(); rtS.Shutdown(); synctest.Wait() }()
		rtS.StartStartupSweep()
		synctest.Wait()
		requireClosed(t, started, "did not start")
		stopped := make(chan struct{})
		go func() { rtS.Shutdown(); close(stopped) }()
		synctest.Wait()
		requireClosed(t, canceled, "did not cancel")
		unblock()
		synctest.Wait()
		requireClosed(t, finished, "did not finish")
		requireClosed(t, stopped, "did not join")
		requireClosed(t, store.done, "store not closed")
	})
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		rtA := NewAPIRuntime(&APIDeps{})
		rtA.configureStartupSweep(afero.NewMemMapFs(), &sweepRepo{findReplFn: func(context.Context) ([]models.BatchFileOperation, error) { calls++; return nil, nil }})
		rtA.Shutdown()
		rtA.StartStartupSweep()
		synctest.Wait()
		require.Zero(t, calls)
	})
}

func TestStartUpdateChecker_Enabled_FiresOneShotAndStopsOnShutdown(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	chk, rt, cfg := &countingChecker{}, NewAPIRuntime(&APIDeps{}), &config.Config{}
	cfg.System.VersionCheckEnabled, cfg.System.VersionCheckIntervalHours = true, 24
	startUpdateChecker(rt, cfg, update.ServiceOptions{Checker: chk, StatePath: filepath.Join(t.TempDir(), "update_cache.json")})
	require.Eventually(t, func() bool { return chk.count() >= 1 }, time.Second, 5*time.Millisecond)
	before := chk.count()
	rt.Shutdown()
	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, before, chk.count())
}

func TestImageCacheCleanup_AllModes(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.ImageCacheEnabled, cfg.System.ImageCacheTTLHours, cfg.System.TempDir = false, 0, t.TempDir()
	rt := NewAPIRuntime(&APIDeps{Fs: afero.NewMemMapFs()})
	rt.SetConfig(cfg)
	startImageCacheCleanup(rt, imageCacheCleanupOptions{interval: 50 * time.Millisecond})
	rt.Shutdown()

	for _, tc := range []struct {
		age      time.Duration
		interval time.Duration
	}{{400 * time.Hour, 50 * time.Millisecond}, {2 * time.Hour, time.Hour}} {
		c := config.DefaultConfig(nil, nil)
		c.System.ImageCacheEnabled, c.System.ImageCacheTTLHours, c.System.ImageCacheMaxSizeMB, c.System.TempDir = true, 168, 1, t.TempDir()
		fs := afero.NewMemMapFs()
		oldF, newF := c.System.TempDir+"/image-cache/ab/old.jpg", c.System.TempDir+"/image-cache/cd/new.jpg"
		require.NoError(t, afero.WriteFile(fs, oldF, make([]byte, 700_000), 0o644))
		require.NoError(t, fs.Chtimes(oldF, time.Now().Add(-tc.age), time.Now().Add(-tc.age)))
		require.NoError(t, afero.WriteFile(fs, newF, make([]byte, 700_000), 0o644))
		r := NewAPIRuntime(&APIDeps{Fs: fs})
		r.SetConfig(c)
		startImageCacheCleanup(r, imageCacheCleanupOptions{interval: tc.interval})
		require.Eventually(t, func() bool { ok, _ := afero.Exists(fs, oldF); return !ok }, 2*time.Second, 10*time.Millisecond)
		if tc.interval < time.Minute {
			time.Sleep(80 * time.Millisecond)
		}
		r.Shutdown()
		ok, _ := afero.Exists(fs, newF)
		assert.True(t, ok)
	}

	c2 := config.DefaultConfig(nil, nil)
	c2.System.ImageCacheEnabled, c2.System.ImageCacheTTLHours, c2.System.ImageCacheMaxSizeMB, c2.System.TempDir = true, 168, 1, t.TempDir()
	var calls atomic.Int32
	rtErr := NewAPIRuntime(&APIDeps{Fs: &openHookFs{Fs: afero.NewMemMapFs(), target: filepath.Join(c2.System.TempDir, "image-cache"), err: errors.New("root unreadable"), calls: &calls}})
	rtErr.SetConfig(c2)
	startImageCacheCleanup(rtErr, imageCacheCleanupOptions{interval: time.Hour})
	require.Eventually(t, func() bool { return calls.Load() > 0 }, 2*time.Second, 5*time.Millisecond)
	rtErr.Shutdown()

	bfs := &openHookFs{Fs: afero.NewMemMapFs(), target: filepath.Join(c2.System.TempDir, "image-cache"), entered: make(chan struct{}), release: make(chan struct{})}
	require.NoError(t, bfs.MkdirAll(bfs.target, 0o755))
	rtBlk := NewAPIRuntime(&APIDeps{Fs: bfs})
	rtBlk.SetConfig(c2)
	startImageCacheCleanup(rtBlk, imageCacheCleanupOptions{interval: time.Hour})
	<-bfs.entered
	done := make(chan struct{})
	go func() { rtBlk.Shutdown(); close(done) }()
	select {
	case <-done:
		t.Fatal("shutdown escaped cleanup")
	case <-time.After(40 * time.Millisecond):
	}
	bfs.unblock()
	<-done
	startImageCacheCleanup(rtBlk, imageCacheCleanupOptions{interval: time.Millisecond})
	assert.Nil(t, rtBlk.TrackServerDaemon())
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
	client := httpclient.NewAdaptiveMediaProxyHTTPClient(gp, models.ProxyConfig{}, []models.DownloadProxyResolver{stubProxyResolver{domains: []string{"dmm.co.jp"}, scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "jp"}}}, 5*time.Second, 2*time.Second)
	defer client.CloseIdleConnections()
	dmmReq, _ := http.NewRequest("GET", "http://pics.dmm.co.jp/ok.jpg", nil)
	require.NoError(t, client.CheckRedirect(dmmReq, []*http.Request{dmmReq}))
	for _, u := range []string{"http://127.0.0.1/secret", "http://evil.example/secret"} {
		req, _ := http.NewRequest("GET", u, nil)
		require.ErrorContains(t, client.CheckRedirect(req, []*http.Request{dmmReq}), "SSRF blocked")
	}
	require.ErrorContains(t, client.CheckRedirect(dmmReq, make([]*http.Request, 10)), "too many redirects")

	cfg, reg := config.DefaultConfig(nil, nil), scraperutil.NewScraperRegistry()
	cfg.System.TempDir, cfg.Scrapers.Priority, cfg.Scrapers.Proxy = t.TempDir(), []string{"dmm"}, gp
	reg.RegisterInstance(&stubResolverScraper{stubProxyResolver: stubProxyResolver{domains: []string{"dmm.co.jp"}, scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "jp"}}, name: "dmm"})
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
	writeJPEG(t, fs, filepath.Join(a.System.TempDir, "posters", "job", "poster-full.jpg"), 200, 300)
	writeJPEG(t, fs, filepath.Join(b.System.TempDir, "posters", "job", "poster-full.jpg"), 400, 500)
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
		old, state := rt.Snapshot(), rt.GetRuntime()
		state.posterMgrCreateMu.Lock()
		var once sync.Once
		var workers sync.WaitGroup
		defer joinWorkers(t, func() { once.Do(state.posterMgrCreateMu.Unlock) }, &workers)
		res := make(chan poster.PosterManagerInterface, 1)
		workers.Go(func() {
			if snapshot {
				res <- old.PosterManager()
			} else {
				res <- rt.GetPosterManager()
			}
		})
		for dl := time.Now().Add(5 * time.Second); ; {
			buf := make([]byte, 1<<20)
			if strings.Contains(string(buf[:runtime.Stack(buf, true)]), "(*RuntimeState).GetPosterManager") {
				break
			}
			if time.Now().After(dl) {
				t.Fatal("poster getter did not block")
			}
			runtime.Gosched()
		}
		reloaded := make(chan struct{})
		workers.Go(func() { rt.ReplaceReloadable(b, scraperutil.NewScraperRegistry()); close(reloaded) })
		awaitReloadWriter(t, rt)
		once.Do(state.posterMgrCreateMu.Unlock)
		assertPosterEpoch(t, awaitCh(t, res), a.System.TempDir, 200)
		awaitCh(t, reloaded)
		assertPosterEpoch(t, rt.Snapshot().PosterManager(), b.System.TempDir, 400)
		assertPosterEpoch(t, old.PosterManager(), a.System.TempDir, 200)
	}
	for _, populate := range []bool{false, true} {
		rt, a, b := newPosterEpochRuntime(t)
		old := rt.Snapshot()
		rt.ReplaceReloadable(b, scraperutil.NewScraperRegistry())
		var cur poster.PosterManagerInterface
		if populate {
			cur = rt.GetPosterManager()
		}
		assertPosterEpoch(t, old.PosterManager(), a.System.TempDir, 200)
		if cur == nil {
			cur = rt.GetPosterManager()
		}
		assertPosterEpoch(t, cur, b.System.TempDir, 400)
	}
}

func TestAPICore_CoverageEdges(t *testing.T) {
	if runtime.GOOS != "windows" {
		root := t.TempDir()
		t.Chdir(root)
		require.NoError(t, os.Remove(root))
		_, err := pv(afero.NewOsFs(), []string{os.TempDir()}, nil).ValidateDir("relative")
		require.Error(t, err)
	}
	dir := t.TempDir()
	got, err := pv(&statHookFs{Fs: afero.NewOsFs(), fn: afero.NewOsFs().Stat}, []string{dir}, nil).canonicalizePath(filepath.Join(dir, "missing", "child"))
	require.NoError(t, err)
	assert.Contains(t, got, "child")
	_, err = pv(&statHookFs{Fs: afero.NewOsFs(), fn: func(string) (os.FileInfo, error) { return nil, errors.New("wedged") }}, []string{dir}, nil).canonicalizePath(filepath.Join(dir, "missing", "child"))
	require.ErrorIs(t, err, apperrors.ErrPathUnresolvable)

	m := &models.Movie{ID: "IPX-001", Title: "IPX-001"}
	nfo.RemapParsedNFOTitleForMerge(m, "Scraped Title")
	assert.Equal(t, "IPX-001", m.Title)
	assert.Len(t, workflow.IdentifyDifferences(&models.Movie{Director: "A", Runtime: 100}, &models.Movie{Director: "B", Runtime: 120}, &models.Movie{Director: "M", Runtime: 110}), 2)
	ctx, db := context.Background(), newCoreDB(t, ":memory:")
	jr, hr := database.NewJobRepository(db), database.NewHistoryRepository(db)
	rtNoAlias := NewAPIRuntime(&APIDeps{CoreDeps: &commandutil.CoreDeps{ScraperRegistry: scraperutil.NewScraperRegistry(), DB: db}, Repos: database.Repositories{ContentRepos: database.ContentRepos{MovieRepo: database.NewMovieRepository(db)}}})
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

func newOfflineRT(t *testing.T, cfg *config.Config, repo database.ActressRepositoryInterface) *APIRuntime {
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
	db := newCoreDB(t, filepath.Join(t.TempDir(), "iso.db"))
	cfg := config.DefaultConfig(nil, nil)
	cfg.Metadata.OfflineScrapeEvidence.Enabled, cfg.Metadata.OfflineScrapeEvidence.ArtifactDirectory = true, dir
	cfg.Metadata.ActressDatabase.OfflineNameSync.Enabled, cfg.Metadata.ActressDatabase.OfflineNameSync.ArtifactDirectory = true, dir
	rt := newOfflineRT(t, cfg, database.NewActressRepository(db))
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
		pvVal := &struct{ s string }{"interrupted"}
		go func() {
			defer func() { rec <- recover() }()
			_, _, _ = rtP.beginOfflineScrapeEvidenceForFiles(t.Context(), true, 1, func(c context.Context, _ int) (context.Context, func()) {
				defer close(closed)
				entered <- c
				<-failPin
				panic(pvVal)
			})
		}()
		l := <-entered
		stopped := make(chan struct{})
		go func() { rtP.Shutdown(); close(stopped) }()
		synctest.Wait()
		require.ErrorIs(t, l.Err(), context.Canceled)
		close(failPin)
		require.Same(t, pvVal, <-rec)
		synctest.Wait()
		<-closed
		<-stopped
		<-store.done
	})

	require.Nil(t, absent.OfflineNameSync())
	absent.StartOfflineNameSync()
	require.Nil(t, NewAPIRuntime(nil).OfflineNameSync())
	NewAPIRuntime(nil).StartOfflineNameSync()
	require.Nil(t, newOfflineRT(t, cfg, nil).OfflineNameSync())
	inv := cfg.Clone()
	inv.Metadata.ActressDatabase.OfflineNameSync.MaxQueuedJobs = 33
	rtInv := newOfflineRT(t, inv, &offlineRepo{})
	require.Nil(t, rtInv.OfflineNameSync())
	rtInv.StartOfflineNameSync()
	rtStopped := newOfflineRT(t, config.DefaultConfig(nil, nil), &offlineRepo{})
	rtStopped.Shutdown()
	rtStopped.StartOfflineNameSync()

	cCtx, cFn := context.WithCancel(t.Context())
	cFn()
	svc, err := actressnamesync.New(cCtx, &offlineRepo{}, actressnamesync.Options{Enabled: true, ArtifactDirectory: dir})
	require.NoError(t, err)
	svc.Run()

	synctest.Test(t, func(t *testing.T) {
		started, canceled, rel := make(chan context.Context, 1), make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(rel) })
		repo := &offlineRepo{due: func(ctx context.Context) ([]database.ActressSyncJob, error) {
			started <- ctx
			<-ctx.Done()
			close(canceled)
			<-rel
			return nil, ctx.Err()
		}}
		sc := config.DefaultConfig(nil, nil)
		sc.Metadata.ActressDatabase.OfflineNameSync.Enabled, sc.Metadata.ActressDatabase.OfflineNameSync.ArtifactDirectory = true, filepath.Join(t.TempDir(), "not-provisioned")
		rtW := newOfflineRT(t, sc, repo)
		store := NewTokenStore().(*tokenStore)
		rtW.deps.TokenStore = store
		defer func() { unblock(); rtW.Shutdown() }()
		rtW.StartOfflineNameSync()
		synctest.Wait()
		<-started
		stopped := make(chan struct{})
		go func() { rtW.Shutdown(); close(stopped) }()
		synctest.Wait()
		requireClosed(t, canceled, "worker not canceled")
		unblock()
		synctest.Wait()
		requireClosed(t, stopped, "worker not joined")
		requireClosed(t, store.done, "store not closed")
	})

	origNew := newOfflineNameSyncService
	t.Cleanup(func() { newOfflineNameSyncService = origNew })
	newOfflineNameSyncService = func(context.Context, actressnamesync.Repository, actressnamesync.Options) (*actressnamesync.Service, error) {
		return nil, errors.New("init fail")
	}
	require.Nil(t, newOfflineRT(t, config.DefaultConfig(nil, nil), &offlineRepo{}).OfflineNameSync())
}

func newLifecycleRT(t *testing.T) *APIRuntime {
	t.Helper()
	db := newCoreDB(t, filepath.Join(t.TempDir(), "lifecycle.db"))
	deps := &APIDeps{CoreDeps: &commandutil.CoreDeps{DB: db}, Repos: db.Repositories(), JobStore: worker.NewInMemoryJobStore()}
	rt := NewAPIRuntime(deps)
	t.Cleanup(func() { require.NoError(t, deps.CoreDeps.Close()) })
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.MaxFilesPerScan, cfg.Performance.MaxWorkers = 100, 1
	rt.ReplaceReloadable(cfg, scraperutil.NewScraperRegistry())
	return rt
}

func TestLazyValue_LifecycleAndConcurrency(t *testing.T) {
	for _, pub := range []bool{false, true} {
		started, release, done := make(chan struct{}), make(chan struct{}), make(chan any, 1)
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		var calls atomic.Int32
		lv := newLazyValue(func() any {
			n := calls.Add(1)
			if n == 1 {
				close(started)
				<-release
			}
			return n
		}, func(v any) bool { return v == nil })
		go func() { done <- lv.Get() }()
		awaitCh(t, started)
		lv.Invalidate()
		if pub {
			require.Equal(t, int32(2), lv.Get())
		}
		unblock()
		require.Equal(t, int32(2), awaitCh(t, done))
		require.Equal(t, int32(2), calls.Load())
	}
	lv := newLazyValue(func() any { runtime.Gosched(); return new(int) }, func(v any) bool { return v == nil })
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 200 {
				if lv.Get() == nil {
					t.Error("unexpected nil")
				}
				runtime.Gosched()
			}
		})
	}
	wg.Go(func() {
		for range 200 {
			lv.Invalidate()
			runtime.Gosched()
		}
	})
	wg.Wait()

	type val struct{ id int }
	vals := [2]*val{{1}, {2}}
	started, res := make(chan int, 2), make(chan any, 2)
	rel := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
	var builds atomic.Int32
	raceLV := newLazyValue(func() any {
		idx := int(builds.Add(1)) - 1
		if idx >= 2 {
			return &val{idx + 1}
		}
		started <- idx
		<-rel[idx]
		return vals[idx]
	}, func(v any) bool { return v == nil })
	for i := range vals {
		go func() { res <- raceLV.Get() }()
		require.Equal(t, i, <-started)
	}
	for i := range vals {
		close(rel[i])
		require.Same(t, vals[0], <-res)
	}
	require.Same(t, vals[0], raceLV.Get())
}

func TestWorkflowAndBatchFactory_SerializeReload(t *testing.T) {
	rt := newLifecycleRT(t)
	before, orig := rt.Snapshot(), rt.workflowFactory.build
	built, release := make(chan any, 1), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	var workers sync.WaitGroup
	defer joinWorkers(t, unblock, &workers)
	rt.workflowFactory.build = func() any {
		f := orig()
		select {
		case built <- f:
		default:
		}
		<-release
		return f
	}
	done := make(chan workflow.WorkflowInterface, 1)
	workers.Go(func() { done <- rt.GetWorkflow() })
	require.Equal(t, 100, awaitCh(t, built).(*workflow.WorkflowFactory).MaxFilesPerScan())
	cfgB := before.Config().Clone()
	cfgB.API.Security.MaxFilesPerScan = 200
	reloaded := make(chan struct{})
	workers.Go(func() { rt.ReplaceReloadable(cfgB, scraperutil.NewScraperRegistry()); close(reloaded) })
	awaitReloadWriter(t, rt)
	unblock()
	require.NotNil(t, awaitCh(t, done))
	awaitCh(t, reloaded)
	cur, err := rt.Snapshot().WorkflowFactory()
	require.NoError(t, err)
	require.Equal(t, 200, cur.MaxFilesPerScan())
	old, err := before.WorkflowFactory()
	require.NoError(t, err)
	require.Equal(t, 100, old.MaxFilesPerScan())
	require.Same(t, cur.PosterGen(), rt.GetPosterGen())

	for _, snapMode := range []bool{false, true} {
		rtB := newLifecycleRT(t)
		st := &lifecycleJobStore{JobStoreInterface: rtB.deps.JobStore}
		rtB.deps.JobStore = st
		bef, origB := rtB.Snapshot(), rtB.batchJobFactory.build
		sCh, rCh := make(chan struct{}), make(chan struct{})
		ub2 := sync.OnceFunc(func() { close(rCh) })
		var w2 sync.WaitGroup
		defer joinWorkers(t, ub2, &w2)
		var calls atomic.Int32
		rtB.batchJobFactory.build = func() any {
			if calls.Add(1) == 1 {
				close(sCh)
				<-rCh
			}
			return origB()
		}
		dCh := make(chan worker.BatchJobFactoryInterface, 1)
		w2.Go(func() {
			if snapMode {
				dCh <- bef.BatchJobFactory()
			} else {
				dCh <- rtB.Snapshot().BatchJobFactory()
			}
		})
		awaitCh(t, sCh)
		cb := bef.Config().Clone()
		cb.Performance.MaxWorkers = 7
		relDone := make(chan struct{})
		w2.Go(func() { rtB.ReplaceReloadable(cb, scraperutil.NewScraperRegistry()); close(relDone) })
		awaitReloadWriter(t, rtB)
		ub2()
		require.NotNil(t, awaitCh(t, dCh))
		awaitCh(t, relDone)
		require.NotNil(t, rtB.Snapshot().BatchJobFactory())
		require.NotNil(t, bef.BatchJobFactory())
		st.mu.Lock()
		require.Equal(t, []int{1, 7}, st.workers)
		st.mu.Unlock()
	}

	rtNil := NewAPIRuntime(&APIDeps{})
	rtNil.SetInitialConfigs(nil, nil)
	assert.Nil(t, rtNil.DiskConfigSnapshot())
	reg := scraperutil.NewScraperRegistry()
	reg.Register(scraperutil.ScraperRegistration{Name: "r18dev", Defaults: models.ScraperSettings{Enabled: true}})
	rtP := NewAPIRuntime(&APIDeps{CoreDeps: &commandutil.CoreDeps{ScraperRegistry: reg}})
	diskCfg := config.DefaultConfig(nil, nil)
	diskCfg.Logging.Level = "info"
	ov := &models.ScraperSettings{RateLimit: 500}
	ov.SetEnabledPresence(false)
	diskCfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"r18dev": ov}
	runCfg := diskCfg.Clone()
	runCfg.Logging.Level = "debug"
	rtP.PublishPersistedConfig(runCfg, diskCfg)
	assert.Equal(t, "debug", rtP.Deps().CoreDeps.GetConfig().Logging.Level)
	assert.Equal(t, "info", rtP.DiskConfigSnapshot().Logging.Level)
	assert.True(t, rtP.Deps().CoreDeps.GetConfig().Scrapers.ResolvedSettings("r18dev").Enabled)
	sc, err := rtP.SparseSaveContext()
	require.NoError(t, err)
	assert.True(t, sc.KnownScraperNames["r18dev"])
	reg.Register(scraperutil.ScraperRegistration{Name: "proxy"})
	_, err = rtP.SparseSaveContext()
	require.Error(t, err)
}

func TestPagination_ParseAndBounds(t *testing.T) {
	for _, tc := range []struct {
		q              string
		dl, ml, wl, wo int
	}{
		{"", 50, 500, 50, 0}, {"?limit=100&offset=25", 50, 500, 100, 25}, {"?limit=1000", 50, 500, 500, 0},
		{"?limit=-10", 50, 500, 50, 0}, {"?limit=0", 50, 500, 50, 0}, {"?offset=-5", 50, 500, 50, 0},
		{"?limit=abc&offset=xyz", 50, 500, 50, 0}, {"?limit=300", 50, 200, 200, 0},
		{"?limit=500", 50, 500, 500, 0}, {"?offset=0", 50, 500, 50, 0},
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/test"+tc.q, nil)
		l, o := ParsePagination(c, tc.dl, tc.ml)
		assert.Equal(t, tc.wl, l, tc.q)
		assert.Equal(t, tc.wo, o, tc.q)
	}
	for _, tc := range []struct{ n, l, o, ws, we int }{
		{5, 2, 0, 0, 2}, {5, 2, 2, 2, 4}, {5, 2, 4, 4, 5}, {5, 2, 3, 3, 5}, {5, 2, 5, 5, 5}, {5, 2, 6, 5, 5},
		{0, 2, 0, 0, 0}, {0, math.MaxInt, math.MaxInt, 0, 0}, {5, 0, 2, 2, 2}, {5, 2, math.MaxInt, 5, 5},
		{5, math.MaxInt, 2, 2, 5}, {5, math.MaxInt, math.MaxInt, 5, 5}, {math.MaxInt, math.MaxInt, 0, 0, math.MaxInt},
		{math.MaxInt, math.MaxInt, math.MaxInt - 1, math.MaxInt - 1, math.MaxInt}, {math.MaxInt, math.MaxInt, math.MaxInt, math.MaxInt, math.MaxInt},
	} {
		s, e := PaginationBounds(tc.n, tc.l, tc.o)
		assert.Equal(t, tc.ws, s)
		assert.Equal(t, tc.we, e)
	}
}

func setupProfileRT(t *testing.T, cfg *config.Config) (*APIRuntime, database.ProfileRepositoryInterface, *countingDumpLookup) {
	t.Helper()
	root := t.TempDir()
	db := newCoreDB(t, filepath.Join(root, "profiles.db"))
	repos, dump := db.Repositories(), &countingDumpLookup{}
	cd := &commandutil.CoreDeps{DB: db, ScraperRegistry: scraperutil.NewScraperRegistry()}
	cd.RetireR18DevDump(dump, dump)
	if cfg.System.TempDir == "" {
		cfg.System.TempDir = filepath.Join(root, "tmp")
	}
	fs := afero.NewOsFs()
	rt := NewAPIRuntime(&APIDeps{CoreDeps: cd, Repos: repos, JobStore: worker.NewJobStore(repos.JobRepo, repos.BatchFileOpRepo, repos.MovieRepo, cfg.System.TempDir, template.NewEngine(), fs, worker.WithEditTransactor(db)), Fs: fs})
	rt.EnsureRuntime()
	rt.SetConfig(cfg)
	t.Cleanup(func() {
		if rs := rt.GetRuntime(); rs != nil {
			rs.Shutdown()
		}
		rt.Shutdown()
		_ = cd.Close()
	})
	return rt, repos.ProfileRepo, dump
}

func seedProfile(t *testing.T, repo database.ProfileRepositoryInterface, p *profile.Profile) *models.Profile {
	t.Helper()
	m, err := profile.EncodeModel(p)
	require.NoError(t, err)
	require.NoError(t, repo.Create(context.Background(), m))
	return m
}

func TestSnapshotForProfile_AllCases(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Matching.RegexEnabled, cfg.Matching.RegexPattern = true, `([A-Z]+-\d+)`
	cfg.Metadata.NFO.Feature.Enabled, cfg.Output.Download.DownloadPoster = false, false
	cfg.Performance.MaxWorkers, cfg.Performance.WorkerTimeout = 3, 20
	rt, repo, dump := setupProfileRT(t, cfg)
	ctx := context.Background()

	defSnap, err := rt.SnapshotForProfile(ctx, "   ")
	require.NoError(t, err)
	assert.Empty(t, defSnap.ProfileID())
	_, err = rt.SnapshotForProfile(ctx, "missing-id")
	require.ErrorIs(t, err, ErrProfileNotFound)
	_, err = NewAPIRuntime(&APIDeps{CoreDeps: &commandutil.CoreDeps{}}).SnapshotForProfile(ctx, "prof-1")
	require.ErrorIs(t, err, ErrProfileNotFound)

	rx, disp, nfoT, postT, prio := `(CUSTOM-\d+)`, "<ID> [PROFILE]", true, true, []string{"dmm"}
	p := &profile.Profile{ID: "prof-1", Slug: "custom-profile", Name: "Custom Profile", SelectedScrapers: []string{"dmm"}, Overrides: profile.ProfileOverrides{
		Matching: &profile.MatchingOverride{RegexPattern: &rx},
		Metadata: &profile.MetadataOverride{NFO: &profile.NFOOverride{DisplayTitle: &disp, Enabled: &nfoT}},
		Output:   &profile.OutputOverride{DownloadPoster: &postT},
		Scrapers: &profile.ScrapersOverride{Priority: &prio},
	}}
	m := seedProfile(t, repo, p)
	s1, err := rt.SnapshotForProfile(ctx, "custom-profile")
	require.NoError(t, err)
	assert.Equal(t, "CUSTOM-42", s1.Matcher().MatchString("CUSTOM-42.mp4"))
	assert.True(t, s1.WorkerBatchConfig().NFOEnabled && !s1.WorkerBatchConfig().PosterDisabled)
	assert.Equal(t, 20*time.Second, s1.WorkerBatchConfig().WorkerTimeout)
	assert.NotNil(t, s1.PosterManager())
	_, err = s1.ScanOnlyWorkflow()
	require.NoError(t, err)
	_, err = s1.BatchWorkflow("job-1")
	require.NoError(t, err)
	wf1, err := s1.WorkflowFactory()
	require.NoError(t, err)
	rt.InvalidateWorkflowCaches()
	s2, err := rt.SnapshotForProfile(ctx, "Custom Profile")
	require.NoError(t, err)
	wf2, _ := s2.WorkflowFactory()
	assert.Same(t, s1.Registry(), s2.Registry())
	assert.Same(t, wf1, wf2)
	assert.Same(t, s1.BatchJobFactory(), s2.BatchJobFactory())
	assert.Zero(t, dump.closes.Load())

	updRx := `(UPDATED-\d+)`
	p.Overrides.Matching.RegexPattern, p.SelectedScrapers = &updRx, []string{"r18dev"}
	um, err := profile.EncodeModel(p)
	require.NoError(t, err)
	um.ID = m.ID
	require.NoError(t, repo.Update(ctx, um))
	s3, err := rt.SnapshotForProfile(ctx, "prof-1")
	require.NoError(t, err)
	assert.Equal(t, []string{"dmm"}, s1.ResolveSelectedScrapers(nil))
	assert.Equal(t, []string{"r18dev"}, s3.ResolveSelectedScrapers(nil))
	assert.NotSame(t, s1.Registry(), s3.Registry())
	rt.InvalidateProfileCache("prof-1")
	s4, err := rt.SnapshotForProfile(ctx, "prof-1")
	require.NoError(t, err)
	assert.NotSame(t, s3.Registry(), s4.Registry())
	rc := cfg.Clone()
	rc.Metadata.NFO.Format.FilenameTemplate = "<ID>-reloaded"
	require.NoError(t, rt.ReloadConfig(rc))
	s5, err := rt.SnapshotForProfile(ctx, "prof-1")
	require.NoError(t, err)
	assert.Equal(t, "<ID>-reloaded", s5.APIConfig().NFOFilenameTemplate)

	badProf := &profile.Profile{ID: "prof-bad", Slug: "bad-profile", Name: "Bad", Overrides: profile.ProfileOverrides{Scrapers: &profile.ScrapersOverride{Overrides: map[string]*profile.ScraperSettingsOverride{"r18dev": {Extra: map[string]any{"rate_limit": -5}}}}}}
	rtFresh, _, _ := setupProfileRT(t, config.DefaultConfig(nil, nil))
	for _, r := range []*APIRuntime{rtFresh, rt} {
		_, err = r.EffectiveProfileConfig(badProf)
		require.Error(t, err)
	}
	seedProfile(t, repo, badProf)
	_, err = rt.SnapshotForProfile(ctx, "prof-bad")
	require.Error(t, err)
	_, err = rt.EffectiveProfileConfig(&profile.Profile{ID: "a", Slug: "a", Name: "a", Overrides: profile.ProfileOverrides{Scrapers: &profile.ScrapersOverride{Overrides: map[string]*profile.ScraperSettingsOverride{"dmm": {Extra: map[string]any{"api_key": "forbidden"}}}}}})
	require.Error(t, err)

	badEn, badRe := true, `(unclosed[`
	seedProfile(t, repo, &profile.Profile{ID: "prof-bad-re", Slug: "bad-re", Name: "Bad Re", Overrides: profile.ProfileOverrides{Matching: &profile.MatchingOverride{RegexEnabled: &badEn, RegexPattern: &badRe}}})
	_, err = rt.SnapshotForProfile(ctx, "bad-re")
	require.ErrorContains(t, err, "file_matching.regex_pattern is invalid")
	require.NoError(t, repo.Create(ctx, &models.Profile{ID: "prof-corrupt", Slug: "corrupt", Name: "Corrupt", Overrides: "{bad-json"}))
	_, err = rt.SnapshotForProfile(ctx, "corrupt")
	require.Error(t, err)
	assert.False(t, errors.Is(err, ErrProfileNotFound))

	cCtx, cancel := context.WithCancel(ctx)
	cancel()
	_, err = rt.SnapshotForProfile(cCtx, "any")
	require.Error(t, err)
	_, err = NewAPIRuntime(&APIDeps{CoreDeps: &commandutil.CoreDeps{}, Repos: rt.Deps().Repos}).SnapshotForProfile(ctx, "prof-1")
	require.ErrorContains(t, err, "base config is not initialized")

	rt.InvalidateProfileCache("")
	assert.Empty(t, rt.profileSnapshots)
	var nilRT *APIRuntime
	_, err = nilRT.EffectiveProfileConfig(p)
	require.Error(t, err)
	nilRT.InvalidateProfileCache("")
	var nilSnap *RuntimeSnapshot
	assert.Empty(t, nilSnap.ProfileID()+nilSnap.ProfileName()+nilSnap.ProfileDestinationDir())
	assert.Equal(t, worker.BatchJobConfig{}, nilSnap.WorkerBatchConfig())
	assert.NotNil(t, (&RuntimeSnapshot{rt: rt, cfg: cfg, runProfile: &profile.Profile{ID: "p-no-pm"}}).PosterManager())
	badCfg := cfg.Clone()
	badCfg.Matching.RegexEnabled, badCfg.Matching.RegexPattern = true, badRe
	badSnap := &RuntimeSnapshot{rt: rt, cfg: badCfg, runProfile: &profile.Profile{ID: "b", Name: "Bad", DestinationDir: "/dest/bad"}}
	assert.Equal(t, "Bad", badSnap.ProfileName())
	assert.Equal(t, "/dest/bad", badSnap.ProfileDestinationDir())
	_, err = badSnap.WorkflowFactory()
	require.Error(t, err)

	seedProfile(t, repo, &profile.Profile{ID: "prof-barrier", Slug: "barrier", Name: "Barrier Profile", DestinationDir: "/dest/barrier"})
	const contenders = 8
	rt.Deps().Repos.ProfileRepo = &barrierProfileRepo{ProfileRepositoryInterface: repo, barrier: make(chan struct{}), total: contenders}
	defer func() { rt.Deps().Repos.ProfileRepo = repo }()
	var wg sync.WaitGroup
	for range contenders {
		wg.Go(func() {
			if s, err := rt.SnapshotForProfile(ctx, "prof-barrier"); assert.NoError(t, err) && s != nil {
				assert.Equal(t, "Barrier Profile", s.ProfileName())
			}
		})
	}
	wg.Wait()
	rGen := rt.reloadGen
	assert.Equal(t, "Barrier Profile", rt.publishProfileSnapshotEntry(&profile.Profile{ID: "prof-barrier", Version: 1}, rGen, &profileSnapshotEntry{reloadGen: rGen, version: 1, runProfile: &profile.Profile{ID: "prof-barrier", Name: "Dup"}, cfg: cfg.Clone(), registry: scraperutil.NewScraperRegistry()}).ProfileName())
	assert.Equal(t, "Stale", rt.publishProfileSnapshotEntry(&profile.Profile{ID: "prof-stale", Version: 1}, rGen+99, &profileSnapshotEntry{reloadGen: rGen + 99, version: 1, runProfile: &profile.Profile{ID: "prof-stale", Name: "Stale"}, cfg: cfg.Clone(), registry: scraperutil.NewScraperRegistry()}).ProfileName())
}

func TestSnapshotAndTokenStore(t *testing.T) {
	newSnapRT := func(regex string) *APIRuntime {
		rt := NewAPIRuntime(&APIDeps{CoreDeps: &commandutil.CoreDeps{ScraperRegistry: scraperutil.NewScraperRegistry()}, Repos: database.Repositories{ContentRepos: database.ContentRepos{ContentIDMappingRepo: &database.ContentIDMappingRepository{}}}})
		rt.SetConfig(&config.Config{Server: config.ServerConfig{Host: "h", Port: 1}, System: config.SystemConfig{TempDir: "/tmp/snapNoRT"}, Matching: config.MatchingConfig{RegexEnabled: true, RegexPattern: regex}})
		rt.InitAPIConfig()
		return rt
	}
	snapT := NewSnapshotForTesting(NewAPIRuntime(&APIDeps{}), APIConfig{Host: "t", Port: 9})
	assert.Equal(t, "t", snapT.APIConfig().Host)
	assert.Nil(t, snapT.Config())
	rtBad := newSnapRT(`(unclosed[`)
	snapBad := rtBad.Snapshot()
	_, err := snapBad.WorkflowFactory()
	assert.Error(t, err)
	assert.Nil(t, snapBad.PosterGen())
	_, err = snapBad.BatchWorkflow("j")
	assert.Error(t, err)
	_, err = snapBad.ScanOnlyWorkflow()
	assert.Error(t, err)
	assert.Nil(t, snapBad.BatchJobFactory())
	rtBad.ReplaceReloadable(&config.Config{Matching: config.MatchingConfig{RegexEnabled: true, RegexPattern: `([A-Z]+-\d+)`}}, scraperutil.NewScraperRegistry())
	assert.Nil(t, snapBad.BatchJobFactory())
	assert.NotNil(t, newSnapRT(`([A-Z]+-\d+)`).Snapshot().PosterManager())
	assert.NotNil(t, newSnapRT(`([A-Z]+-\d+)`).GetPosterManager())

	synctest.Test(t, func(t *testing.T) {
		store := NewTokenStore().(*tokenStore)
		t.Cleanup(func() { CloseTokenStore(store) })
		tok, exp, err := store.Create("global", "hash")
		require.NoError(t, err)
		require.True(t, exp.After(time.Now()) && store.Validate(tok, "global", "hash"))
		require.False(t, store.Validate(tok, "other", "hash") || store.Validate(tok, "global", "bad") || store.Validate("missing", "global", "hash"))
		synctest.Wait()
		time.Sleep(6 * time.Minute)
		require.False(t, store.Validate(tok, "global", "hash"))
		time.Sleep(4 * time.Minute)
		synctest.Wait()
		store.mu.RLock()
		_, exists := store.tokens[tok]
		store.mu.RUnlock()
		require.False(t, exists)
		CloseTokenStore(store)
		<-store.done
		tok2, _, err := store.Create("global", "hash")
		require.NoError(t, err)
		time.Sleep(11 * time.Minute)
		store.CleanupExpired()
		store.mu.RLock()
		_, exists = store.tokens[tok2]
		store.mu.RUnlock()
		require.False(t, exists)
	})
	synctest.Test(t, func(t *testing.T) {
		store := NewTokenStore().(*tokenStore)
		t.Cleanup(func() { CloseTokenStore(store) })
		rt := NewAPIRuntime(&APIDeps{TokenStore: store})
		st := rt.EnsureRuntime()
		st.ResetWebSocketHub()
		st.Shutdown()
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(rt.Shutdown)
		}
		wg.Wait()
		<-store.done
	})
	h1, err := HashProxyConfig("a")
	require.NoError(t, err)
	h2, err := HashProxyConfig("a")
	require.NoError(t, err)
	h3, err := HashProxyConfig("b")
	require.NoError(t, err)
	assert.Equal(t, h1, h2)
	assert.NotEqual(t, h1, h3)
}

func TestPathValidation_CoreSymlinksAndOpen(t *testing.T) {
	tempDir := t.TempDir()
	allowed, target, forbidden := filepath.Join(tempDir, "allowed"), filepath.Join(tempDir, "allowed", "target"), filepath.Join(tempDir, "forbidden")
	for _, d := range []string{target, forbidden} {
		require.NoError(t, os.MkdirAll(d, 0755))
	}
	fp := filepath.Join(allowed, "file.txt")
	require.NoError(t, os.WriteFile(fp, []byte("x"), 0644))
	for _, tc := range []struct {
		name, path string
		allow      []string
		wantErr    error
	}{
		{"valid nested", allowed, []string{tempDir}, nil}, {"valid trailing slash", tempDir + "/", []string{tempDir}, nil},
		{"valid dot suffix", filepath.Join(tempDir, "."), []string{tempDir}, nil}, {"blank ignored", tempDir, []string{"", "  ", tempDir}, nil},
		{"only blanks", tempDir, []string{"", "  ", "\t"}, apperrors.ErrAllowedDirsEmpty}, {"empty allowlist", tempDir, []string{}, apperrors.ErrAllowedDirsEmpty},
		{"traversal", filepath.Join(allowed, "../etc/passwd"), []string{allowed}, apperrors.ErrPathOutsideAllowed}, {"outside", tempDir, []string{allowed}, apperrors.ErrPathOutsideAllowed},
		{"missing inside", filepath.Join(tempDir, "missing/123"), []string{tempDir}, apperrors.ErrPathNotExist}, {"missing outside", "/nonexistent/path/12345", []string{"/tmp"}, apperrors.ErrPathOutsideAllowed},
		{"file rejected", fp, []string{tempDir}, apperrors.ErrPathNotDir},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateScanPath(tc.path, &SecurityNarrowConfig{AllowedDirectories: tc.allow})
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
				assert.True(t, filepath.IsAbs(got))
			}
		})
	}
	_, err := ValidateScanPath("/some/path", nil)
	require.ErrorContains(t, err, "security config is required")
	_, _, err = ValidateAndOpenPath("/some/path", nil)
	require.ErrorContains(t, err, "security config is required")
	_, err = ValidateBrowsePath(tempDir, nil)
	require.Error(t, err)
	_, _, err = ValidateAndOpenBrowsePath(tempDir, nil)
	require.Error(t, err)
	t.Chdir(tempDir)
	gotCWD, err := ValidateScanPath("", &SecurityNarrowConfig{AllowedDirectories: []string{"."}})
	require.NoError(t, err)
	assert.NotEmpty(t, gotCWD)

	denied := getDeniedDirectories()
	for _, d := range []string{"/proc", "/sys", "/dev"} {
		assert.Contains(t, denied, d)
	}
	assert.NotContains(t, denied, "/etc")
	isAllowed := func(d string, a, dn []string) bool { return pv(afero.NewOsFs(), a, dn).IsDirAllowed(d) }
	canon := func(p string) (string, error) { return pv(afero.NewOsFs(), nil, nil).canonicalizePath(p) }
	if runtime.GOOS != "windows" {
		for _, d := range []string{"/proc", "/sys", "/dev"} {
			if _, err := os.Stat(d); err == nil {
				_, err = validateScanPath(d, &SecurityNarrowConfig{AllowedDirectories: []string{d}})
				require.ErrorIs(t, err, apperrors.ErrPathInDenylist)
				assert.False(t, isAllowed(d, []string{d}, nil))
			}
		}
		dm := filepath.Join(tempDir, "devmedia")
		require.NoError(t, os.Mkdir(dm, 0755))
		_, err = validateScanPath(dm, &SecurityNarrowConfig{AllowedDirectories: []string{tempDir}})
		require.NoError(t, err)
		if _, err := os.Stat("/dev/null"); err == nil {
			_, err = validateScanPath("/dev/null", &SecurityNarrowConfig{AllowedDirectories: []string{"/dev"}})
			require.ErrorIs(t, err, apperrors.ErrPathInDenylist)
		}
		if _, err := os.Stat("/proc"); err == nil {
			_, err = ValidateBrowsePath("/proc", &SecurityNarrowConfig{})
			require.Error(t, err)
			_, _, err = ValidateAndOpenPath("/proc", &SecurityNarrowConfig{AllowedDirectories: []string{"/proc"}})
			require.ErrorIs(t, err, apperrors.ErrPathInDenylist)
		}
		linkOk, linkBad, linkFile := filepath.Join(tempDir, "link_ok"), filepath.Join(tempDir, "link_bad"), filepath.Join(tempDir, "link_file")
		require.NoError(t, os.Symlink(target, linkOk))
		require.NoError(t, os.Symlink(forbidden, linkBad))
		require.NoError(t, os.Symlink(fp, linkFile))
		cfg := &SecurityNarrowConfig{AllowedDirectories: []string{allowed}}
		canonTarget, _ := filepath.EvalSymlinks(target)
		got, err := validateScanPath(linkOk, cfg)
		require.NoError(t, err)
		assert.Equal(t, canonTarget, got)
		_, err = validateScanPath(linkBad, cfg)
		require.ErrorIs(t, err, apperrors.ErrPathOutsideAllowed)
		_, err = validateScanPath(linkFile, cfg)
		require.ErrorIs(t, err, apperrors.ErrPathNotDir)
		assert.True(t, isAllowed(linkOk, []string{target}, nil) && isAllowed(target, []string{linkOk}, nil))
		f, op, err := ValidateAndOpenPath(linkOk, cfg)
		require.NoError(t, err)
		assert.Equal(t, canonTarget, op)
		_ = f.Close()

		broken := filepath.Join(tempDir, "broken")
		require.NoError(t, os.Symlink("/nonexistent/target", broken))
		_, err = canon(filepath.Join(broken, "child"))
		require.ErrorContains(t, err, "cannot resolve path")
		loopA, loopB, loop := filepath.Join(tempDir, "loopA"), filepath.Join(tempDir, "loopB"), filepath.Join(tempDir, "selfloop")
		require.NoError(t, os.Symlink(loopB, loopA))
		require.NoError(t, os.Symlink(loopA, loopB))
		_, err = canon(filepath.Join(loopA, "child"))
		require.ErrorContains(t, err, "cannot resolve path")
		require.NoError(t, os.Symlink("selfloop", loop))
		v := pv(afero.NewOsFs(), []string{tempDir}, []string{loop})
		require.False(t, v.IsDirAllowed(loop))
		_, err = v.ValidateDir(loop)
		require.ErrorIs(t, err, apperrors.ErrPathUnresolvable)
		require.True(t, v.IsDirAllowed(target))
	}

	missing, err := canon(filepath.Join(tempDir, "nested", "child"))
	require.NoError(t, err)
	assert.Equal(t, "child", filepath.Base(missing))
	assert.True(t, isAllowed(filepath.Join(allowed, "newsub"), []string{allowed}, nil))
	assert.False(t, isAllowed(filepath.Join(forbidden, "newsub"), []string{allowed}, []string{forbidden}) || isAllowed(tempDir, nil, nil))
	assert.Equal(t, ExpandHomeDir("~/test"), expandHomeDir("~/test"))
	assert.Contains(t, ExpandHomeDir("~/Documents"), "Documents")
	assert.Equal(t, "/absolute/path", ExpandHomeDir("/absolute/path"))
	assert.Equal(t, "", ExpandHomeDir(""))
	if home, err := os.UserHomeDir(); err == nil {
		assert.Equal(t, home, ExpandHomeDir("~"))
	}
	for _, tc := range []struct {
		p, parent string
		want      bool
	}{{"/dev", "/dev", true}, {"/dev/null", "/dev", true}, {"/devmedia", "/dev", false}, {"/sysinfo", "/sys", false}, {"/usr/local", "/usr", true}, {"/usr/../etc", "/usr", false}, {"../etc", "/usr", false}} {
		assert.Equal(t, tc.want, isPathWithinCanonical(tc.p, tc.parent), tc.p)
	}

	sub := filepath.Join(tempDir, "subdir")
	require.NoError(t, os.Mkdir(sub, 0755))
	cfg := &SecurityNarrowConfig{AllowedDirectories: []string{tempDir}}
	f, p, err := ValidateAndOpenPath(sub, cfg)
	require.NoError(t, err)
	assert.True(t, filepath.IsAbs(p))
	entries, err := f.ReadDir(0)
	require.NoError(t, err)
	assert.Empty(t, entries)
	_ = f.Close()
	_, _, err = ValidateAndOpenPath("/nonexistent", cfg)
	require.Error(t, err)
	_, _, err = ValidateAndOpenPath(fp, cfg)
	require.ErrorIs(t, err, apperrors.ErrPathNotDir)
	_, _, err = ValidateAndOpenPath(tempDir, &SecurityNarrowConfig{})
	require.ErrorIs(t, err, apperrors.ErrAllowedDirsEmpty)
	_, err = pv(afero.NewOsFs(), []string{tempDir}, nil).ValidateFile(sub)
	require.ErrorIs(t, err, apperrors.ErrPathNotFile)
	_, err = pv(&statHookFs{Fs: afero.NewOsFs(), fn: func(string) (os.FileInfo, error) { return nil, os.ErrPermission }}, []string{tempDir}, nil).ValidateDir(tempDir)
	require.ErrorIs(t, err, apperrors.ErrPathInvalid)
	_, err = pv(&statHookFs{Fs: afero.NewOsFs(), fn: func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }}, []string{tempDir}, nil).ValidateDir(tempDir)
	require.Error(t, err)

	origEval, origAbs := evalSymlinksFunc, filepathAbs
	evalSymlinksFunc = func(path string) (string, error) {
		if path == tempDir {
			return "relative/canonical", nil
		}
		return origEval(path)
	}
	filepathAbs = func(path string) (string, error) {
		if path == "relative/canonical" {
			return "", errors.New("abs fail")
		}
		return origAbs(path)
	}
	_, err = pv(afero.NewOsFs(), []string{tempDir}, nil).ValidateDir(tempDir)
	evalSymlinksFunc, filepathAbs = origEval, origAbs
	require.ErrorIs(t, err, apperrors.ErrPathInvalid)

	for _, stage := range []string{"stat", "open"} {
		for _, tc := range []struct {
			err  error
			want *apperrors.PathError
		}{{os.ErrNotExist, apperrors.ErrPathNotExist}, {os.ErrPermission, apperrors.ErrPathInvalid}} {
			stat := func(path string) (os.FileInfo, error) {
				if stage == "stat" {
					return nil, &os.PathError{Op: stage, Path: path, Err: tc.err}
				}
				return os.Stat(path)
			}
			hf, hp, err := openValidatedDirectory(tempDir, stat, func(path string) (*os.File, error) { return nil, &os.PathError{Op: stage, Path: path, Err: tc.err} })
			require.Nil(t, hf)
			require.Empty(t, hp)
			require.ErrorIs(t, err, tc.want)
		}
	}
	for _, regFile := range []bool{false, true} {
		d := t.TempDir()
		info, _ := os.Stat(d)
		var opened *os.File
		f, _, err := openValidatedDirectory(d, func(string) (os.FileInfo, error) { return noIdentityInfo{info}, nil }, func(path string) (*os.File, error) {
			if regFile {
				require.NoError(t, os.Remove(d))
				require.NoError(t, os.WriteFile(d, []byte("r"), 0600))
			}
			var e error
			opened, e = os.Open(path)
			if opened != nil {
				t.Cleanup(func() { _ = opened.Close() })
			}
			return opened, e
		})
		if regFile {
			require.Nil(t, f)
			require.ErrorIs(t, err, apperrors.ErrPathNotDir)
			require.ErrorIs(t, opened.Close(), os.ErrClosed)
		} else {
			require.NoError(t, err)
			_ = f.Close()
		}
	}
	fClosed, _, err := openValidatedDirectory(tempDir, os.Stat, func(path string) (*os.File, error) {
		f, e := os.Open(path)
		require.NoError(t, e)
		require.NoError(t, f.Close())
		return f, nil
	})
	require.Nil(t, fClosed)
	require.Same(t, apperrors.ErrPathInvalid, err)

	canonDir, _ := filepath.EvalSymlinks(tempDir)
	gotB, err := ValidateBrowsePath(tempDir, &SecurityNarrowConfig{})
	require.NoError(t, err)
	assert.Equal(t, canonDir, gotB)
	bf, bp, err := ValidateAndOpenBrowsePath(tempDir, &SecurityNarrowConfig{})
	require.NoError(t, err)
	assert.Equal(t, canonDir, bp)
	_ = bf.Close()
	_, err = ValidateBrowsePath(tempDir, &SecurityNarrowConfig{DeniedDirectories: []string{tempDir}})
	require.Error(t, err)
	_, err = ValidateBrowsePath(filepath.Join(tempDir, "missing"), &SecurityNarrowConfig{})
	require.Error(t, err)
	vb := NewPathValidatorBrowse(afero.NewOsFs(), []string{"/denied"}, true, []string{"srv"})
	assert.True(t, !vb.enforceAllowlist && vb.allowUNC)
	assert.Equal(t, []string{"/denied"}, vb.deny)
}

func TestPathValidation_PolicyAndUNC(t *testing.T) {
	fs := afero.NewMemMapFs()
	withEvalSymlinksFunc(t, func(string) (string, error) { return "", errors.New("reparse point not resolvable") })
	vReparse := pv(fs, nil, nil)
	_, err := vReparse.canonicalizePath("/mnt/does/not/exist")
	require.ErrorIs(t, err, apperrors.ErrPathUnresolvable)
	require.NoError(t, fs.MkdirAll("/mnt/ExtDrive", 0o755))
	_, err = vReparse.canonicalizePath("/mnt/ExtDrive")
	if runtime.GOOS == "windows" {
		require.NoError(t, err)
		withEvalSymlinksFunc(t, func(p string) (string, error) {
			if p == "/mnt/ExtDrive" {
				return "", errors.New("reparse point not resolvable")
			}
			return "", os.ErrNotExist
		})
		got, err := vReparse.canonicalizePath(filepath.Join("/mnt/ExtDrive", "new", "child"))
		require.NoError(t, err)
		assert.Equal(t, filepath.Clean(filepath.Join("/mnt/ExtDrive", "new", "child")), got)
	} else {
		require.ErrorIs(t, err, apperrors.ErrPathUnresolvable)
	}
	withEvalSymlinksFunc(t, filepath.EvalSymlinks)

	wd, err := os.Getwd()
	require.NoError(t, err)
	cwdDir, err := os.MkdirTemp(wd, "javinizer-blank-deny-*")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(cwdDir) })
	absCWD, err := filepath.Abs(cwdDir)
	require.NoError(t, err)
	assert.True(t, pv(afero.NewOsFs(), []string{absCWD}, []string{"", "/nonexistent"}).IsDirAllowed(absCWD))
	_, err = ValidateScanPath(absCWD, &SecurityNarrowConfig{AllowedDirectories: []string{absCWD}, DeniedDirectories: []string{"", "/nonexistent"}})
	require.NoError(t, err)

	for p, want := range map[string]bool{"/": true, `C:\`: true, "C:/": true, `D:\`: true, "D:/": true, "/home": false, "": false, ".": false, "/proc": false} {
		assert.Equal(t, want, isFilesystemRoot(p), p)
	}
	assert.True(t, IsFilesystemRoot("/") && IsFilesystemRoot(`C:\`) && !IsFilesystemRoot("/home"))
	tempDir := t.TempDir()
	_, usable := pv(afero.NewOsFs(), []string{"/"}, nil).effectiveAllowedBase("/")
	assert.False(t, usable)
	_, err = pv(afero.NewOsFs(), []string{"/"}, nil).ValidateDir(tempDir)
	require.True(t, apperrors.IsPathError(err, apperrors.ErrAllowedDirsEmpty))
	assert.False(t, pv(afero.NewOsFs(), []string{"/"}, nil).IsDirAllowed(tempDir))
	t.Chdir(tempDir)
	vReal := pv(afero.NewOsFs(), []string{"."}, nil)
	base, usable := vReal.effectiveAllowedBase(".")
	assert.True(t, usable && base != "")
	_, err = vReal.ValidateDir(tempDir)
	require.NoError(t, err)
	assert.True(t, vReal.IsDirAllowed(tempDir))
	if runtime.GOOS != "windows" {
		t.Chdir("/")
		outside, valid := t.TempDir(), t.TempDir()
		_, usable = pv(afero.NewOsFs(), []string{"."}, nil).effectiveAllowedBase(".")
		assert.False(t, usable)
		_, err = pv(afero.NewOsFs(), []string{"."}, nil).ValidateDir(outside)
		require.True(t, apperrors.IsPathError(err, apperrors.ErrAllowedDirsEmpty))
		assert.False(t, pv(afero.NewOsFs(), []string{"."}, nil).IsDirAllowed(outside))
		vMix := pv(afero.NewOsFs(), []string{".", valid}, nil)
		_, err = vMix.ValidateDir(valid)
		require.NoError(t, err)
		assert.True(t, vMix.IsDirAllowed(valid) && !vMix.IsDirAllowed(outside))
	}
	missing := filepath.Join(tempDir, "missing")
	origEvalSymlinks := evalSymlinksFunc
	evalSymlinksFunc = func(string) (string, error) { return "", assert.AnError }
	_, usable = pv(afero.NewOsFs(), []string{missing}, nil).effectiveAllowedBase(missing)
	evalSymlinksFunc = origEvalSymlinks
	assert.False(t, usable)
	origAbs := filepathAbs
	filepathAbs = func(string) (string, error) { return "", assert.AnError }
	_, usable = pv(afero.NewOsFs(), []string{"/tmp"}, nil).effectiveAllowedBase("/tmp")
	filepathAbs = origAbs
	assert.False(t, usable)

	for _, tc := range []struct {
		p    string
		want bool
	}{{"", false}, {"a", false}, {"/path", false}, {`\\server\share`, true}, {`\\?\unc\server\share`, true}, {`\??\UnC\s\sh`, true}, {`\\.\UNC\s\sh`, true}, {`C:\Windows`, false}} {
		assert.Equal(t, tc.want, isUNCPath(tc.p), tc.p)
	}
	if runtime.GOOS != "windows" {
		assert.Equal(t, "/some/path", stripTrailingChars("/some/path"))
		assert.False(t, isReservedDeviceName("CON"))
		out, err := normalizeUNCPath(`\\server\share`, false, nil)
		assert.NoError(t, err)
		assert.Equal(t, `\\server\share`, out)
		assert.Equal(t, "/some/path", normalizePathForPlatform("/some/path"))
		assert.Equal(t, `\\?\C:\Windows`, normalizeWindowsPath(`\\?\C:\Windows`))
	}
	origOS := currentOS
	currentOS = "windows"
	t.Cleanup(func() { currentOS = origOS })
	for _, tc := range []struct {
		path    string
		allow   bool
		servers []string
		want    bool
	}{
		{`\\NAS\media`, false, []string{"NAS"}, false}, {`\\nAs\media\movies`, true, []string{"other", "NAS"}, true},
		{`\\untrusted\media`, true, []string{"NAS"}, false}, {`\\NAS-extra\media`, true, []string{"NAS"}, false},
		{`\\NAS\media`, true, nil, false}, {`\\NAS`, true, []string{"NAS"}, false}, {`\\`, true, []string{"NAS"}, false},
		{`\\?\uNc\nAs\media`, true, []string{"NAS"}, true}, {`\??\UnC\nAs\media`, true, []string{"NAS"}, true},
		{`\\.\unC\nAs\media`, true, []string{"NAS"}, true}, {`\\?\UNC\untrusted\media`, true, []string{"NAS"}, false},
		{`\??\UNC\untrusted\media`, true, []string{"NAS"}, false}, {`\\.\UNC\untrusted\media`, true, []string{"NAS"}, false},
		{`C:\media`, false, nil, true}, {`media\movies`, false, nil, true},
	} {
		require.Equal(t, tc.want, NewPathValidatorWithUNC(nil, nil, nil, tc.allow, tc.servers).IsUNCAllowed(tc.path), tc.path)
	}
	assert.False(t, isReservedDeviceName("C") || isReservedDeviceName("AB") || isReservedDeviceName(":CON"))
	assert.True(t, isReservedDeviceName("a:CON") && isReservedDeviceName("C:CON.txt"))
	assert.Equal(t, "", stripTrailingChars(""))
	assert.Equal(t, `C:\Windows`, normalizeWindowsPath(`\??\C:\Windows`))
	assert.Equal(t, `C:\Windows`, normalizeWindowsPath(`\\.\C:\Windows`))
	assert.Equal(t, `C:\Windows`, normalizePathForPlatform(`\\?\C:\Windows`))
	assert.Equal(t, "", normalizeWindowsPath(`\??\`))
	assert.Equal(t, "", normalizeWindowsPath(`\\.\`))
	got, err := normalizeUNCPath(`C:\Videos`, true, nil)
	assert.NoError(t, err)
	assert.Equal(t, `C:\Videos`, got)
	_, err = normalizeUNCPath(`\\server\share`, false, nil)
	require.ErrorIs(t, err, apperrors.ErrUNCPathBlocked)
	vRes := pv(afero.NewOsFs(), []string{tempDir}, nil)
	for _, dev := range []string{"CON", "NUL", "COM1"} {
		_, err = vRes.ValidateDir(filepath.Join(tempDir, dev))
		require.ErrorIs(t, err, apperrors.ErrReservedDeviceName)
	}
}

func TestPathValidation_SimWin_UNCAllowedButPathMissing(t *testing.T) {
	origOS, origShort := currentOS, resolveShortPathNameFunc
	currentOS = "windows"
	resolveShortPathNameFunc = func(path string) string { return path }
	t.Cleanup(func() { currentOS, resolveShortPathNameFunc = origOS, origShort })
	fs := afero.NewMemMapFs()
	withEvalSymlinksFunc(t, func(path string) (string, error) {
		_, err := fs.Stat(path)
		return filepath.Clean(path), err
	})
	_, err := NewPathValidatorWithUNC(fs, []string{`\\server\share`}, nil, true, []string{"server"}).ValidateDir(`\\server\share`)
	require.ErrorIs(t, err, apperrors.ErrPathNotExist)
}

func BenchmarkValidateScanPath(b *testing.B) {
	d := b.TempDir()
	cfg := &SecurityNarrowConfig{AllowedDirectories: []string{d}}
	b.ResetTimer()
	for range b.N {
		_, _ = validateScanPath(d, cfg)
	}
}
