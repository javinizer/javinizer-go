package core

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/ssrf"
)

func TestStartImageCacheCleanupNoopOnTTLZero(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.ImageCacheEnabled = false
	cfg.System.ImageCacheTTLHours = 0
	cfg.System.TempDir = t.TempDir()
	fs := afero.NewMemMapFs()
	deps := &APIDeps{Fs: fs}
	rt := NewAPIRuntime(deps)
	rt.SetConfig(cfg)

	startImageCacheCleanup(rt, imageCacheCleanupOptions{interval: 100 * time.Millisecond})
	time.Sleep(150 * time.Millisecond)

	rt.Shutdown()
}

func TestStartImageCacheCleanup_RemovesExpiredEntries(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.ImageCacheEnabled = true
	cfg.System.ImageCacheTTLHours = 168
	cfg.System.TempDir = t.TempDir()
	fs := afero.NewMemMapFs()

	// Pre-populate the cache with an expired entry
	shardDir := cfg.System.TempDir + "/image-cache/ab"
	require.NoError(t, fs.MkdirAll(shardDir, 0o755))
	expired := shardDir + "/deadbeef1234.jpg"
	require.NoError(t, afero.WriteFile(fs, expired, []byte("old"), 0o644))
	pastTime := time.Now().Add(-400 * time.Hour)
	require.NoError(t, fs.Chtimes(expired, pastTime, pastTime))

	deps := &APIDeps{Fs: fs}
	rt := NewAPIRuntime(deps)
	rt.SetConfig(cfg)

	startImageCacheCleanup(rt, imageCacheCleanupOptions{interval: 100 * time.Millisecond})
	time.Sleep(250 * time.Millisecond)
	rt.Shutdown()

	exists, _ := afero.Exists(fs, expired)
	assert.False(t, exists, "expired entry should be removed by startup sweep")
}

func TestStartImageCacheCleanup_EvictsOverQuotaEntries(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.ImageCacheEnabled = true
	cfg.System.ImageCacheTTLHours = 168
	cfg.System.ImageCacheMaxSizeMB = 1
	cfg.System.TempDir = t.TempDir()
	fs := afero.NewMemMapFs()

	payload := make([]byte, 700_000)
	oldest := cfg.System.TempDir + "/image-cache/ab/old.jpg"
	require.NoError(t, fs.MkdirAll(cfg.System.TempDir+"/image-cache/ab", 0o755))
	require.NoError(t, afero.WriteFile(fs, oldest, payload, 0o644))
	past := time.Now().Add(-2 * time.Hour)
	require.NoError(t, fs.Chtimes(oldest, past, past))
	newest := cfg.System.TempDir + "/image-cache/cd/new.jpg"
	require.NoError(t, fs.MkdirAll(cfg.System.TempDir+"/image-cache/cd", 0o755))
	require.NoError(t, afero.WriteFile(fs, newest, payload, 0o644))

	deps := &APIDeps{Fs: fs}
	rt := NewAPIRuntime(deps)
	rt.SetConfig(cfg)

	startImageCacheCleanup(rt, imageCacheCleanupOptions{interval: time.Hour})
	require.Eventually(t, func() bool {
		exists, _ := afero.Exists(fs, oldest)
		return !exists
	}, 2*time.Second, 10*time.Millisecond, "startup sweep must evict the oldest entry to enforce the size quota")
	rt.Shutdown()

	exists, _ := afero.Exists(fs, newest)
	assert.True(t, exists, "the newest entry survives")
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

func TestStartImageCacheCleanup_CleanupErrorLogged(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.ImageCacheEnabled = true
	cfg.System.ImageCacheTTLHours = 1
	cfg.System.TempDir = t.TempDir()

	var calls int32
	fs := &cacheRootOpenFailFs{
		Fs:    afero.NewMemMapFs(),
		root:  filepath.Join(cfg.System.TempDir, "image-cache"),
		calls: &calls,
	}

	deps := &APIDeps{Fs: fs}
	rt := NewAPIRuntime(deps)
	rt.SetConfig(cfg)

	startImageCacheCleanup(rt, imageCacheCleanupOptions{interval: time.Hour})
	require.Eventually(t, func() bool {
		return atomic.LoadInt32(&calls) > 0
	}, 2*time.Second, 5*time.Millisecond, "startup sweep should attempt to read the image-cache root")
	rt.Shutdown()
}

type stubMediaProxyResolver struct {
	domains          []string
	downloadOverride *models.ProxyConfig
	scraperProxy     *models.ProxyConfig
}

func (s stubMediaProxyResolver) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	if scraperutil.MatchesHostSuffix(host, s.domains...) {
		return s.downloadOverride, s.scraperProxy, true
	}
	return nil, nil, false
}

type stubResolverScraper struct {
	name             string
	domains          []string
	downloadOverride *models.ProxyConfig
	scraperProxy     *models.ProxyConfig
}

func (s *stubResolverScraper) Name() string { return s.name }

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

func TestRuntimeSnapshot_DownloadProxyResolversAndPosterManager(t *testing.T) {
	var nilSnap *RuntimeSnapshot
	assert.Nil(t, nilSnap.DownloadProxyResolvers())

	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = t.TempDir()
	cfg.Scrapers.Priority = []string{"dmm"}

	reg := scraperutil.NewScraperRegistry()
	reg.RegisterInstance(&stubResolverScraper{
		name:         "dmm",
		domains:      []string{"dmm.co.jp", "dmm.com"},
		scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "jp"},
	})

	deps := &APIDeps{
		CoreDeps: &commandutil.CoreDeps{ScraperRegistry: reg},
		Fs:       afero.NewMemMapFs(),
	}
	deps.CoreDeps.SetConfig(cfg)
	rt := NewAPIRuntime(deps)
	t.Cleanup(rt.Shutdown)
	rt.InitAPIConfig()

	snap := rt.Snapshot()
	resolvers := snap.DownloadProxyResolvers()
	require.Len(t, resolvers, 1)
	assert.NotNil(t, snap.PosterManager())
	assert.NotNil(t, rt.GetPosterManager())
}

func TestNewAdaptiveMediaProxyHTTPClient_ProxiedScraperDomainRemoteDNSAndRedirects(t *testing.T) {
	t.Setenv(ssrf.ProxyTrustedCIDRsEnv, "127.0.0.1/32")

	t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		return []net.IP{net.ParseIP("10.0.4.41")}, nil
	}))

	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("dmm-ok"))
	}))
	defer proxySrv.Close()

	globalProxy := models.ProxyConfig{
		Enabled: true,
		Profiles: map[string]models.ProxyProfile{
			"jp": {URL: proxySrv.URL},
		},
	}
	resolvers := []models.DownloadProxyResolver{
		stubMediaProxyResolver{
			domains:      []string{"dmm.co.jp", "dmm.com"},
			scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "jp"},
		},
	}

	client := httpclient.NewAdaptiveMediaProxyHTTPClient(globalProxy, models.ProxyConfig{}, resolvers, 5*time.Second, 2*time.Second)
	defer client.CloseIdleConnections()

	dmmReq, err := http.NewRequest(http.MethodGet, "http://pics.dmm.co.jp/ok.jpg", nil)
	require.NoError(t, err)
	require.NoError(t, client.CheckRedirect(dmmReq, []*http.Request{dmmReq}))

	privateReq, err := http.NewRequest(http.MethodGet, "http://127.0.0.1/secret", nil)
	require.NoError(t, err)
	require.ErrorContains(t, client.CheckRedirect(privateReq, []*http.Request{dmmReq}), "SSRF blocked: redirect to private/internal IP")

	evilReq, err := http.NewRequest(http.MethodGet, "http://evil.example/secret", nil)
	require.NoError(t, err)
	require.ErrorContains(t, client.CheckRedirect(evilReq, []*http.Request{dmmReq}), "SSRF blocked: redirect to private/internal IP")

	tenVia := make([]*http.Request, 10)
	require.ErrorContains(t, client.CheckRedirect(dmmReq, tenVia), "too many redirects")

	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = t.TempDir()
	cfg.Scrapers.Priority = []string{"dmm"}
	cfg.Scrapers.Proxy = globalProxy
	reg := scraperutil.NewScraperRegistry()
	reg.RegisterInstance(&stubResolverScraper{
		name:         "dmm",
		domains:      []string{"dmm.co.jp", "dmm.com"},
		scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "jp"},
	})
	pm := newPosterManagerFromConfigWithTempDir(afero.NewMemMapFs(), cfg, reg, cfg.System.TempDir)
	_, err = pm.DownloadFromURL(context.Background(), "00000000-0000-0000-0000-000000000001", "FSVSS-004", "http://10.0.4.41/blocked.jpg", "ua", "")
	require.ErrorContains(t, err, "SSRF validation failed")
}

func TestEffectiveOriginPort(t *testing.T) {
	for _, tc := range []struct {
		name, origin, port string
	}{
		{"default HTTP", "http://example.test", "80"},
		{"default HTTPS", "https://example.test", "443"},
		{"explicit HTTP", "http://example.test:8080", "8080"},
		{"explicit HTTPS", "https://example.test:8443", "8443"},
		{"no default for a non-HTTP scheme", "ftp://example.test", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := url.Parse(tc.origin)
			require.NoError(t, err)
			require.Equal(t, tc.port, EffectiveOriginPort(parsed))
		})
	}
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
	require.NotNil(t, pm)
	result, err := pm.CropWithBounds(t.Context(), "job", "poster", 0, 0, 100, 100, 0)
	require.NoError(t, err)
	require.Equal(t, filepath.Join(root, "posters", "job", "poster-full.jpg"), result.FullPath)
	require.Equal(t, filepath.Join(root, "posters", "job", "poster.jpg"), result.CroppedPath)
	require.Equal(t, width, result.SourceWidth)
}

func awaitPosterConstructionBlocked(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		buf := make([]byte, 1<<20)
		n := runtime.Stack(buf, true)
		for _, stack := range strings.Split(string(buf[:n]), "\n\n") {
			if strings.Contains(stack, "TestPosterManagerConstructionPinsReloadEpoch") && strings.Contains(stack, "(*RuntimeState).GetPosterManager") && strings.Contains(stack, "sync.(*Mutex).Lock") {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("poster getter did not block on construction lock")
		}
		runtime.Gosched()
	}
}

func TestPosterManagerConstructionPinsReloadEpoch(t *testing.T) {
	for _, snapshot := range []bool{false, true} {
		name := "direct"
		if snapshot {
			name = "snapshot"
		}
		t.Run(name, func(t *testing.T) {
			rt, a, b := newPosterEpochRuntime(t)
			old := rt.Snapshot()
			state := rt.GetRuntime()
			state.posterMgrCreateMu.Lock()
			var once sync.Once
			release := func() { once.Do(state.posterMgrCreateMu.Unlock) }
			var workers sync.WaitGroup
			defer joinLifecycleWorkers(t, release, &workers)
			result := make(chan poster.PosterManagerInterface, 1)
			workers.Add(1)
			go func() {
				defer workers.Done()
				if snapshot {
					result <- old.PosterManager()
				} else {
					result <- rt.GetPosterManager()
				}
			}()
			awaitPosterConstructionBlocked(t)
			acquired := rt.reloadMu.TryLock()
			if acquired {
				rt.reloadMu.Unlock()
			}
			require.False(t, acquired, "a getter waiting for cache construction must pin its config epoch")
			reloaded := make(chan struct{})
			workers.Add(1)
			go func() {
				defer workers.Done()
				rt.ReplaceReloadable(b, scraperutil.NewScraperRegistry())
				close(reloaded)
			}()
			awaitReloadWriter(t, rt)
			release()
			first := awaitLifecycle(t, result)
			awaitLifecycle(t, reloaded)
			assertPosterEpoch(t, first, a.System.TempDir, 200)
			current := rt.Snapshot().PosterManager()
			require.NotSame(t, first, current)
			assertPosterEpoch(t, current, b.System.TempDir, 400)
			stale := old.PosterManager()
			require.NotSame(t, current, stale)
			assertPosterEpoch(t, stale, a.System.TempDir, 200)
			require.Same(t, current, rt.GetPosterManager())
			require.Same(t, current, rt.Snapshot().PosterManager())
		})
	}
}

func TestStalePosterSnapshotBypassesCurrentCache(t *testing.T) {
	for _, populate := range []bool{false, true} {
		name := "empty_current_cache"
		if populate {
			name = "populated_current_cache"
		}
		t.Run(name, func(t *testing.T) {
			rt, a, b := newPosterEpochRuntime(t)
			old := rt.Snapshot()
			rt.ReplaceReloadable(b, scraperutil.NewScraperRegistry())
			var current poster.PosterManagerInterface
			if populate {
				current = rt.GetPosterManager()
			}
			state := rt.GetRuntime()
			state.posterMgrCreateMu.Lock()
			var once sync.Once
			release := func() { once.Do(state.posterMgrCreateMu.Unlock) }
			var workers sync.WaitGroup
			defer joinLifecycleWorkers(t, release, &workers)
			result := make(chan poster.PosterManagerInterface, 1)
			workers.Add(1)
			go func() { defer workers.Done(); result <- old.PosterManager() }()
			stale := awaitLifecycle(t, result)
			assertPosterEpoch(t, stale, a.System.TempDir, 200)
			release()
			if current == nil {
				current = rt.GetPosterManager()
			}
			require.NotSame(t, current, stale)
			assertPosterEpoch(t, current, b.System.TempDir, 400)
			require.Same(t, current, rt.Snapshot().PosterManager())
		})
	}
}
