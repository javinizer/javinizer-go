package temp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/ssrf"
	"github.com/javinizer/javinizer-go/internal/testutil/ssrffixture"
)

const testJpegMagic = "\xff\xd8\xff\xe0"

func jpegBytes(s string) []byte { return append([]byte(testJpegMagic), s...) }

func jpegStr(s string) string { return testJpegMagic + s }

func newCacheTestDeps(t *testing.T, enabled bool, ttlHours int) (*core.APIDeps, afero.Fs, string) {
	t.Helper()
	tempDir := t.TempDir()
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.ImageCacheEnabled = enabled
	cfg.System.ImageCacheTTLHours = ttlHours
	cfg.System.TempDir = tempDir
	fs := afero.NewMemMapFs()
	deps := &core.APIDeps{Fs: fs}
	rt := core.NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	testkit.SetTestRuntime(deps, rt)
	return deps, fs, tempDir
}

func cacheTestRouter(deps *core.APIDeps) *gin.Engine {
	r := newTestRouter(http.MethodGet, "/temp/image", serveTempImage(testkit.GetTestRuntime(deps)))
	return r
}

func requestImage(router *gin.Engine, rawURL string) *httptest.ResponseRecorder {
	w := performRequest(router, http.MethodGet, "/temp/image?url="+url.QueryEscape(rawURL), nil)
	return w
}

func lookupPublicIP(host string) ([]net.IP, error) {
	return []net.IP{net.ParseIP("8.8.8.8")}, nil
}

func lookupOffline(host string) ([]net.IP, error) {
	return nil, fmt.Errorf("DNS resolution failed (offline)")
}

func TestImageCache_FreshHitServesFromDiskNoFetch(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	var fetchCount int32
	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&fetchCount, 1)
		w.Header().Set("Content-Type", "image/png")
		w.Write(pngBytes("fake-png-data"))
	}))
	t.Cleanup(upstream.Close)

	deps, _, _ := newCacheTestDeps(t, true, 168)
	router := cacheTestRouter(deps)

	w1 := requestImage(router, upstream.URL+"/img.png")
	require.Equal(t, http.StatusOK, w1.Code)
	assert.Equal(t, int32(1), atomic.LoadInt32(&fetchCount), "first request should fetch")

	w2 := requestImage(router, upstream.URL+"/img.png")
	require.Equal(t, http.StatusOK, w2.Code)
	assert.Equal(t, "private, max-age=86400", w2.Header().Get("Cache-Control"))
	assert.Equal(t, "nosniff", w2.Header().Get("X-Content-Type-Options"))
	assert.Equal(t, int32(1), atomic.LoadInt32(&fetchCount), "second request should NOT fetch")
	assert.Contains(t, w2.Body.String(), "fake-png-data")
}

func TestImageCache_OfflineHitServedFromDisk(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(jpegBytes("offline-test-data"))
	}))
	t.Cleanup(upstream.Close)

	deps, _, _ := newCacheTestDeps(t, true, 168)
	router := cacheTestRouter(deps)

	w1 := requestImage(router, upstream.URL+"/img.jpg")
	require.Equal(t, http.StatusOK, w1.Code)
	assert.Contains(t, w1.Body.String(), "offline-test-data")

	cleanup2 := ssrf.SetLookupIPForTest(lookupOffline)
	t.Cleanup(cleanup2)

	w2 := requestImage(router, upstream.URL+"/img.jpg")
	require.Equal(t, http.StatusOK, w2.Code, "offline hit should serve from cache")
	assert.Equal(t, "private, max-age=86400", w2.Header().Get("Cache-Control"))
	assert.Contains(t, w2.Body.String(), "offline-test-data")
}

func TestImageCache_DisabledNoDiskWrites(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(jpegBytes("uncached"))
	}))
	t.Cleanup(upstream.Close)

	deps, fs, tempDir := newCacheTestDeps(t, false, 0)
	router := cacheTestRouter(deps)

	w := requestImage(router, upstream.URL+"/img.jpg")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "private, max-age=300", w.Header().Get("Cache-Control"))

	exists, _ := afero.DirExists(fs, filepath.Join(tempDir, "image-cache"))
	assert.False(t, exists, "no cache dir should be created when disabled")
}

func TestImageCache_ContentTypeNormalization(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/webp; charset=UTF-8")
		w.Write(webpBytes("webp-data"))
	}))
	t.Cleanup(upstream.Close)

	deps, _, _ := newCacheTestDeps(t, true, 168)
	router := cacheTestRouter(deps)

	w := requestImage(router, upstream.URL+"/img.webp")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "image/webp", w.Header().Get("Content-Type"), "params stripped on miss")

	w2 := requestImage(router, upstream.URL+"/img.webp")
	require.Equal(t, http.StatusOK, w2.Code)
	assert.Equal(t, "image/webp", w2.Header().Get("Content-Type"), "normalized on hit")
}

func TestImageCache_SVGRejectedOnMiss(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Write(jpegBytes("<svg></svg>"))
	}))
	t.Cleanup(upstream.Close)

	deps, fs, tempDir := newCacheTestDeps(t, true, 168)
	router := cacheTestRouter(deps)

	w := requestImage(router, upstream.URL+"/img.svg")
	require.Equal(t, http.StatusBadGateway, w.Code)
	assert.Contains(t, w.Body.String(), "failed to fetch image")

	exists, _ := afero.Exists(fs, filepath.Join(tempDir, "image-cache"))
	assert.False(t, exists, "rejected SVG must not be persisted")
}

func TestImageCache_StaleIfErrorServesStaleBytes(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(jpegBytes("stale-data"))
	}))
	t.Cleanup(upstream.Close)

	deps, fs, tempDir := newCacheTestDeps(t, true, 168)
	router := cacheTestRouter(deps)
	imgURL := upstream.URL + "/img.jpg"

	w1 := requestImage(router, imgURL)
	require.Equal(t, http.StatusOK, w1.Code)

	shardDir, hashPrefix := pathFor(tempDir, imgURL)
	entryPath, _, found := resolveEntry(fs, shardDir, hashPrefix)
	require.True(t, found, "cache entry should exist")
	pastTime := time.Now().Add(-200 * time.Hour)
	require.NoError(t, fs.Chtimes(entryPath, pastTime, pastTime))

	upstream.Close()

	w2 := requestImage(router, imgURL)
	require.Equal(t, http.StatusOK, w2.Code, "stale entry should be served on re-fetch failure")
	assert.Equal(t, "no-cache", w2.Header().Get("Cache-Control"))
	assert.Contains(t, w2.Body.String(), "stale-data")
	assert.Equal(t, "nosniff", w2.Header().Get("X-Content-Type-Options"))
	assert.Equal(t, "image/jpeg", w2.Header().Get("Content-Type"), "stale serve should have proper MIME type, not extension")
}

func TestImageCache_ConcurrentCoalescing(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	var fetchCount int32
	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&fetchCount, 1)
		time.Sleep(100 * time.Millisecond)
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(jpegBytes("coalesced"))
	}))
	t.Cleanup(upstream.Close)

	deps, _, _ := newCacheTestDeps(t, true, 168)
	router := cacheTestRouter(deps)

	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := requestImage(router, upstream.URL+"/img.jpg")
			assert.Equal(t, http.StatusOK, w.Code)
		}()
	}
	wg.Wait()

	assert.Equal(t, int32(1), atomic.LoadInt32(&fetchCount), "only one fetch should occur")
}

func TestImageCache_AbsentEntryFetchFailureReturns502(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(upstream.Close)

	deps, _, _ := newCacheTestDeps(t, true, 168)
	router := cacheTestRouter(deps)

	w := requestImage(router, upstream.URL+"/img.jpg")
	assert.Equal(t, http.StatusBadGateway, w.Code, "absent entry + non-200 should return 502")
}

func TestImageCache_AbsentEntrySSRFFailureReturns403(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupOffline)
	t.Cleanup(cleanup)

	deps, _, _ := newCacheTestDeps(t, true, 168)
	router := cacheTestRouter(deps)

	w := requestImage(router, "http://nonexistent.invalid/img.jpg")
	assert.Equal(t, http.StatusForbidden, w.Code, "absent entry + SSRF/DNS failure should return 403")
}

func TestImageCache_SessionParamDoesNotFragment(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	var fetchCount int32
	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&fetchCount, 1)
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(jpegBytes("session-test"))
	}))
	t.Cleanup(upstream.Close)

	deps, _, _ := newCacheTestDeps(t, true, 168)
	router := cacheTestRouter(deps)

	imgURL := upstream.URL + "/img.jpg"

	w1 := performRequest(router, http.MethodGet, "/temp/image?url="+url.QueryEscape(imgURL)+"&session=abc", nil)
	require.Equal(t, http.StatusOK, w1.Code)

	w2 := performRequest(router, http.MethodGet, "/temp/image?url="+url.QueryEscape(imgURL)+"&session=xyz", nil)
	require.Equal(t, http.StatusOK, w2.Code)

	assert.Equal(t, int32(1), atomic.LoadInt32(&fetchCount), "different session params should not fragment the cache")
}

func TestImageCache_AvifPreserved(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/avif")
		w.Write(avifBytes("avif-data"))
	}))
	t.Cleanup(upstream.Close)

	deps, _, _ := newCacheTestDeps(t, true, 168)
	router := cacheTestRouter(deps)

	w := requestImage(router, upstream.URL+"/img.avif")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "image/avif", w.Header().Get("Content-Type"))

	w2 := requestImage(router, upstream.URL+"/img.avif")
	require.Equal(t, http.StatusOK, w2.Code)
	assert.Equal(t, "image/avif", w2.Header().Get("Content-Type"))
}

func TestImageCache_ApngMappedToPng(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/apng")
		w.Write(pngBytes("apng-data"))
	}))
	t.Cleanup(upstream.Close)

	deps, _, _ := newCacheTestDeps(t, true, 168)
	router := cacheTestRouter(deps)

	w := requestImage(router, upstream.URL+"/img.apng")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "image/png", w.Header().Get("Content-Type"), "apng should be mapped to png")

	w2 := requestImage(router, upstream.URL+"/img.apng")
	require.Equal(t, http.StatusOK, w2.Code)
	assert.Equal(t, "image/png", w2.Header().Get("Content-Type"))
}

func TestImageCache_StaleRefreshOverwritesEntry(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	var data atomic.Value
	data.Store(jpegBytes("old-data"))
	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(data.Load().([]byte))
	}))
	t.Cleanup(upstream.Close)

	deps, fs, tempDir := newCacheTestDeps(t, true, 168)
	router := cacheTestRouter(deps)
	imgURL := upstream.URL + "/img.jpg"

	w1 := requestImage(router, imgURL)
	require.Equal(t, http.StatusOK, w1.Code)
	assert.Contains(t, w1.Body.String(), "old-data")

	shardDir, hashPrefix := pathFor(tempDir, imgURL)
	entryPath, _, found := resolveEntry(fs, shardDir, hashPrefix)
	require.True(t, found)
	pastTime := time.Now().Add(-200 * time.Hour)
	require.NoError(t, fs.Chtimes(entryPath, pastTime, pastTime))

	data.Store(jpegBytes("new-data"))

	w2 := requestImage(router, imgURL)
	require.Equal(t, http.StatusOK, w2.Code)
	assert.Contains(t, w2.Body.String(), "new-data", "should serve refreshed bytes")
}

func TestImageCache_OversizedReturns502(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(make([]byte, maxImageProxyResponseSize+1))
	}))
	t.Cleanup(upstream.Close)

	deps, fs, tempDir := newCacheTestDeps(t, true, 168)
	router := cacheTestRouter(deps)

	w := requestImage(router, upstream.URL+"/big.jpg")
	assert.Equal(t, http.StatusBadGateway, w.Code, "oversized response should return 502")

	tmpEntries, _ := afero.ReadDir(fs, filepath.Join(tempDir, "image-cache", ".tmp"))
	assert.Empty(t, tmpEntries, "oversized temp file should be cleaned up")
}

func TestImageCache_SSRFFailureWithStaleServesStale(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(jpegBytes("cached-while-online"))
	}))
	t.Cleanup(upstream.Close)

	deps, fs, tempDir := newCacheTestDeps(t, true, 168)
	router := cacheTestRouter(deps)
	imgURL := upstream.URL + "/img.jpg"

	w1 := requestImage(router, imgURL)
	require.Equal(t, http.StatusOK, w1.Code)

	shardDir, hashPrefix := pathFor(tempDir, imgURL)
	entryPath, _, found := resolveEntry(fs, shardDir, hashPrefix)
	require.True(t, found)
	pastTime := time.Now().Add(-200 * time.Hour)
	require.NoError(t, fs.Chtimes(entryPath, pastTime, pastTime))

	cleanup2 := ssrf.SetLookupIPForTest(lookupOffline)
	t.Cleanup(cleanup2)

	w2 := requestImage(router, imgURL)
	require.Equal(t, http.StatusOK, w2.Code, "stale entry + SSRF failure should serve stale")
	assert.Equal(t, "no-cache", w2.Header().Get("Cache-Control"))
	assert.Contains(t, w2.Body.String(), "cached-while-online")
	assert.Equal(t, "image/jpeg", w2.Header().Get("Content-Type"), "stale serve should have proper MIME type")
}

func TestImageCache_LeaderDisconnectDoesNotCancelSharedFetch(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	var fetchStarted int32
	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&fetchStarted, 1)
		time.Sleep(200 * time.Millisecond)
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(jpegBytes("leader-disconnect-test"))
	}))
	t.Cleanup(upstream.Close)

	deps, _, _ := newCacheTestDeps(t, true, 168)
	router := cacheTestRouter(deps)
	imgURL := upstream.URL + "/img.jpg"

	ctx, cancel := context.WithCancel(context.Background())
	req1 := httptest.NewRequest(http.MethodGet, "/temp/image?url="+url.QueryEscape(imgURL), nil).WithContext(ctx)
	w1 := httptest.NewRecorder()

	go func() {
		router.ServeHTTP(w1, req1)
	}()

	time.Sleep(50 * time.Millisecond)
	cancel()

	w2 := requestImage(router, imgURL)
	require.Equal(t, http.StatusOK, w2.Code, "follower should still get the image after leader disconnect")
	assert.Contains(t, w2.Body.String(), "leader-disconnect-test")
}

const testPngMagic = "\x89PNG\r\n\x1a\n"

const testWebpHeader = "RIFF\x00\x00\x00\x00WEBP"

const testAvifHeader = "\x00\x00\x00\x1cftypavif"

func pngBytes(s string) []byte { return append([]byte(testPngMagic), s...) }

func webpBytes(s string) []byte { return append([]byte(testWebpHeader), s...) }

func avifBytes(s string) []byte { return append([]byte(testAvifHeader), s...) }

type atomicStubFs struct {
	afero.Fs
	renameErrs  []error
	mkdirErr    error
	renameCalls int
}

func (f *atomicStubFs) Rename(oldname, newname string) error {
	idx := f.renameCalls
	f.renameCalls++
	if idx < len(f.renameErrs) && f.renameErrs[idx] != nil {
		return f.renameErrs[idx]
	}
	return f.Fs.Rename(oldname, newname)
}

func (f *atomicStubFs) MkdirAll(path string, perm os.FileMode) error {
	if f.mkdirErr != nil {
		return f.mkdirErr
	}
	return f.Fs.MkdirAll(path, perm)
}

func TestAtomicRename_NotExistBranch_MkdirsAndRetries(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/tmp/src.bin", []byte("data"), 0o644))
	fs := &atomicStubFs{Fs: base, renameErrs: []error{os.ErrNotExist}}

	err := atomicRename(fs, "/tmp/src.bin", "/new/dir/dst.bin")
	require.NoError(t, err)
	exists, _ := afero.Exists(base, "/new/dir/dst.bin")
	assert.True(t, exists)
}

func TestAtomicRename_MkdirAllFailure_ReturnsError(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/tmp/src.bin", []byte("data"), 0o644))
	fs := &atomicStubFs{Fs: base, renameErrs: []error{os.ErrNotExist}, mkdirErr: errors.New("mkdir denied")}

	err := atomicRename(fs, "/tmp/src.bin", "/new/dir/dst.bin")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mkdir denied")
}

func TestAtomicRename_IsExistBranch_RemovesAndRetries(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/tmp/src.bin", []byte("data"), 0o644))
	require.NoError(t, afero.WriteFile(base, "/tmp/dst.bin", []byte("old"), 0o644))
	fs := &atomicStubFs{Fs: base, renameErrs: []error{os.ErrExist}}

	err := atomicRename(fs, "/tmp/src.bin", "/tmp/dst.bin")
	require.NoError(t, err)
	data, err := afero.ReadFile(base, "/tmp/dst.bin")
	require.NoError(t, err)
	assert.Equal(t, []byte("data"), data)
}

func TestAtomicRename_GenericError_ReturnsError(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/tmp/src.bin", []byte("data"), 0o644))
	fs := &atomicStubFs{Fs: base, renameErrs: []error{errors.New("io error")}}

	err := atomicRename(fs, "/tmp/src.bin", "/tmp/dst.bin")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "io error")
}

type renameAlwaysFailFs struct {
	afero.Fs
}

func (f *renameAlwaysFailFs) Rename(oldname, newname string) error {
	return errors.New("cross-device link")
}

func TestFetch_GenericRenameError_ReturnsError(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegBytes("rename-fail-test"))
	}))
	t.Cleanup(upstream.Close)

	fs := &renameAlwaysFailFs{Fs: afero.NewMemMapFs()}
	tempDir := t.TempDir()
	client := ssrf.NewSSRFSafeClient(30 * time.Second)

	result := fetchAndCache(context.Background(), fs, tempDir, upstream.URL+"/img.jpg", upstream.URL+"/img.jpg", client, "test-agent", "", 0)
	assert.NoError(t, result.err)
	assert.Empty(t, result.cachedPath)
	assert.True(t, result.persistFailed)
	assert.Equal(t, jpegBytes("rename-fail-test"), result.body)

	var leftovers []string
	_ = afero.Walk(fs, "/", func(p string, info os.FileInfo, werr error) error {
		if werr == nil && info != nil && !info.IsDir() && strings.Contains(p, ".tmp") {
			leftovers = append(leftovers, p)
		}
		return nil
	})
	assert.Empty(t, leftovers, "temp artifact must be reclaimed when the rename fails")
}

func TestBranch_ResolveEntry_SkipsSubdirectories(t *testing.T) {
	fs := afero.NewMemMapFs()
	shardDir := "/cache/ab"
	hashPrefix := strings.Repeat("ab", 32)
	require.NoError(t, fs.MkdirAll(filepath.Join(shardDir, "nested"), 0o755))
	entry := filepath.Join(shardDir, hashPrefix+".jpg")
	require.NoError(t, afero.WriteFile(fs, entry, []byte("data"), 0o644))

	path, ext, ok := resolveEntry(fs, shardDir, hashPrefix)
	require.True(t, ok)
	assert.Equal(t, entry, path)
	assert.Equal(t, ".jpg", ext)
}

func TestBranch_ResolveAllEntries_OnlyJunkReturnsFalse(t *testing.T) {
	fs := afero.NewMemMapFs()
	shardDir := "/cache/ef"
	require.NoError(t, fs.MkdirAll(shardDir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(shardDir, "stray.tmp"), []byte("junk"), 0o644))

	paths, _, ok := resolveAllEntries(fs, shardDir, strings.Repeat("ef", 32))
	assert.False(t, ok)
	assert.Nil(t, paths)
}

type openErrFs struct {
	afero.Fs
	target string
}

func (f *openErrFs) Open(name string) (afero.File, error) {
	if name == f.target {
		return nil, errors.New("open denied")
	}
	return f.Fs.Open(name)
}

func TestBranch_FetchAndCache_CreateRequestError(t *testing.T) {
	fs := afero.NewMemMapFs()
	client := ssrf.NewSSRFSafeClient(30 * time.Second)
	result := fetchAndCache(context.Background(), fs, t.TempDir(), "key", "://no-scheme", client, "ua", "", 0)
	require.Error(t, result.err)
	assert.Contains(t, result.err.Error(), "create request")
}

type mkdirSuffixFailFs struct {
	afero.Fs
	suffix string
}

func (f *mkdirSuffixFailFs) MkdirAll(path string, perm os.FileMode) error {
	if filepath.Base(path) == f.suffix {
		return errors.New("mkdir denied")
	}
	return f.Fs.MkdirAll(path, perm)
}

type roundTripFunc func(req *http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type errReadBody struct{}

func (errReadBody) Read([]byte) (int, error) { return 0, errors.New("stream reset") }

func (errReadBody) Close() error { return nil }

func TestBranch_FetchAndCache_ReadSideCopyError(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		h := make(http.Header)
		h.Set("Content-Type", "image/jpeg")
		return &http.Response{
			Status:     "200 OK",
			StatusCode: http.StatusOK,
			Header:     h,
			Body:       errReadBody{},
			Request:    req,
		}, nil
	})}

	fs := afero.NewMemMapFs()
	result := fetchAndCache(context.Background(), fs, t.TempDir(), "http://example.com/x.jpg", "http://example.com/x.jpg", client, "ua", "", 0)
	require.Error(t, result.err)
	assert.False(t, result.persistFailed, "read-side failures must not mark the run as persist-failed")
	assert.Contains(t, result.err.Error(), "write temp")
}

func fakeImageResponse(req *http.Request, status int, contentType string, body []byte) *http.Response {
	h := make(http.Header)
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	return &http.Response{
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(bytes.NewReader(body)),
		Request:    req,
	}
}

func TestBranch_FetchBodyToMemory_CreateRequestError(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, errors.New("must not be called")
	})}
	_, _, err := fetchBodyToMemory(context.Background(), client, "://bad-url", "ua", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "create request")
}

func TestBranch_FetchBodyToMemory_DoError(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, errors.New("dial failed")
	})}
	_, _, err := fetchBodyToMemory(context.Background(), client, "http://example.com/a.png", "ua", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "fetch")
}

func TestBranch_FetchBodyToMemory_RejectsNonImageCT(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return fakeImageResponse(req, http.StatusOK, "text/html", []byte("<html>")), nil
	})}
	_, _, err := fetchBodyToMemory(context.Background(), client, "http://example.com/a", "ua", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "uncacheable content type")
}

func TestBranch_FetchBodyToMemory_OversizeRejected(t *testing.T) {
	big := make([]byte, maxImageProxyResponseSize+16)
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return fakeImageResponse(req, http.StatusOK, "image/jpeg", big), nil
	})}
	_, _, err := fetchBodyToMemory(context.Background(), client, "http://example.com/big.jpg", "ua", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exceeds")
}

func TestBranch_FetchBodyToMemory_ReadError(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		h := make(http.Header)
		h.Set("Content-Type", "image/jpeg")
		return &http.Response{
			Status:     "200 OK",
			StatusCode: http.StatusOK,
			Header:     h,
			Body:       errReadBody{},
			Request:    req,
		}, nil
	})}
	_, _, err := fetchBodyToMemory(context.Background(), client, "http://example.com/x.jpg", "ua", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "read body")
}

func TestBranch_FetchAndCache_RejectsDeclaredImageButGarbageBytes(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte("this is not actually an image"))
	}))
	t.Cleanup(upstream.Close)

	fs := afero.NewMemMapFs()
	client := ssrf.NewSSRFSafeClient(30 * time.Second)
	result := fetchAndCache(context.Background(), fs, t.TempDir(), upstream.URL+"/fake.jpg", upstream.URL+"/fake.jpg", client, "ua", "", 0)
	require.Error(t, result.err)
	assert.Contains(t, result.err.Error(), "invalid image content")
	assert.Empty(t, result.cachedPath)
	var files []string
	_ = afero.Walk(fs, "/", func(_ string, info os.FileInfo, _ error) error {
		if info != nil && !info.IsDir() {
			files = append(files, info.Name())
		}
		return nil
	})
	assert.Empty(t, files, "rejected content must not leave any persisted file")
}

func TestBranch_FetchAndCache_HeaderlessBinaryGarbageRejected(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	junk := make([]byte, 128)
	for i := range junk {
		junk[i] = byte(i*37 + 11)
	}
	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header()["Content-Type"] = nil
		_, _ = w.Write(junk)
	}))
	t.Cleanup(upstream.Close)

	fs := afero.NewMemMapFs()
	client := ssrf.NewSSRFSafeClient(30 * time.Second)
	result := fetchAndCache(context.Background(), fs, t.TempDir(), upstream.URL+"/blob", upstream.URL+"/blob", client, "ua", "", 0)
	require.Error(t, result.err)
	assert.Contains(t, result.err.Error(), "uncacheable content in headerless response")
}

func TestBranch_FetchAndCache_OctetStreamCT_SniffedAsImage(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(jpegBytes("octet-body"))
	}))
	t.Cleanup(upstream.Close)

	fs := afero.NewMemMapFs()
	client := ssrf.NewSSRFSafeClient(30 * time.Second)
	result := fetchAndCache(context.Background(), fs, t.TempDir(), upstream.URL+"/img.jpg", upstream.URL+"/img.jpg", client, "ua", "", 0)
	require.NoError(t, result.err)
	assert.Equal(t, "image/jpeg", result.contentType)
	assert.Contains(t, result.cachedPath, ".jpg")
}

func TestBranch_FetchAndCache_PersistFail_DrainUnusable_RefetchEmpty(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)

	fs := &atomicStubFs{Fs: afero.NewMemMapFs(), mkdirErr: errors.New("read-only fs")}
	client := ssrf.NewSSRFSafeClient(30 * time.Second)
	result := fetchAndCache(context.Background(), fs, t.TempDir(), upstream.URL+"/empty.jpg", upstream.URL+"/empty.jpg", client, "ua", "", 0)
	require.Error(t, result.err)
	assert.True(t, result.persistFailed)
	assert.Empty(t, result.body, "an empty upstream body cannot be salvaged for degraded serving")
}

func TestBranch_FetchAndCache_PersistFail_DrainRejectsGarbage(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte("declared image, actually junk"))
	}))
	t.Cleanup(upstream.Close)

	fs := &atomicStubFs{Fs: afero.NewMemMapFs(), mkdirErr: errors.New("read-only fs")}
	client := ssrf.NewSSRFSafeClient(30 * time.Second)
	result := fetchAndCache(context.Background(), fs, t.TempDir(), upstream.URL+"/junk.jpg", upstream.URL+"/junk.jpg", client, "ua", "", 0)
	require.Error(t, result.err)
	assert.True(t, result.persistFailed)
	assert.Empty(t, result.body, "junk drained from the failed persist must not be served")
}

func TestBranch_EvictImageCacheToSize(t *testing.T) {
	mem := afero.NewMemMapFs()
	dir := t.TempDir()
	seed := filepath.Join(dir, "image-cache", "ab", "a.jpg")
	require.NoError(t, mem.MkdirAll(filepath.Dir(seed), 0o755))
	require.NoError(t, afero.WriteFile(mem, seed, make([]byte, 2048), 0o644))

	evictImageCacheToSize(mem, dir, 0)
	exists, _ := afero.Exists(mem, seed)
	assert.True(t, exists, "zero quota is a no-op")

	evictImageCacheToSize(mem, dir, 1)
	exists, _ = afero.Exists(mem, seed)
	assert.True(t, exists, "2 KB stays under a 1 MB quota")

	big := filepath.Join(dir, "image-cache", "cd", "b.jpg")
	require.NoError(t, mem.MkdirAll(filepath.Dir(big), 0o755))
	require.NoError(t, afero.WriteFile(mem, big, make([]byte, 2<<20), 0o644))
	evictImageCacheToSize(mem, dir, 1)
	exists, _ = afero.Exists(mem, seed)
	assert.False(t, exists, "oldest entry evicted once over quota")

	broken := &openErrFs{Fs: mem, target: filepath.Join(dir, "image-cache")}
	evictImageCacheToSize(broken, dir, 1)
}

type failingRenameFs struct {
	afero.Fs
	renameErr error
	failCount int32
	maxFails  int32
}

func (f *failingRenameFs) Rename(oldname, newname string) error {
	if f.renameErr != nil && atomic.AddInt32(&f.failCount, 1) <= f.maxFails {
		return f.renameErr
	}
	return f.Fs.Rename(oldname, newname)
}

type failingFs struct {
	afero.Fs
	mkdirAllErr error
	createErr   error
	renameErr   error
	openErr     error
	statErr     error
	removeErr   error
}

func (f *failingFs) MkdirAll(path string, perm os.FileMode) error {
	if f.mkdirAllErr != nil {
		return f.mkdirAllErr
	}
	return f.Fs.MkdirAll(path, perm)
}

func (f *failingFs) Create(name string) (afero.File, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	return f.Fs.Create(name)
}

func (f *failingFs) Rename(oldname, newname string) error {
	if f.renameErr != nil {
		return f.renameErr
	}
	return f.Fs.Rename(oldname, newname)
}

func (f *failingFs) Open(name string) (afero.File, error) {
	if f.openErr != nil {
		return nil, f.openErr
	}
	return f.Fs.Open(name)
}

func (f *failingFs) Stat(name string) (os.FileInfo, error) {
	if f.statErr != nil {
		return nil, f.statErr
	}
	return f.Fs.Stat(name)
}

func (f *failingFs) Remove(name string) error {
	if f.removeErr != nil {
		return f.removeErr
	}
	return f.Fs.Remove(name)
}

func TestCoverage_ContentTypeForAllExtensions(t *testing.T) {
	assert.Equal(t, "image/jpeg", contentTypeForExt(".jpg"))
	assert.Equal(t, "image/png", contentTypeForExt(".png"))
	assert.Equal(t, "image/webp", contentTypeForExt(".webp"))
	assert.Equal(t, "image/gif", contentTypeForExt(".gif"))
	assert.Equal(t, "image/avif", contentTypeForExt(".avif"))
	assert.Equal(t, "image/jpeg", contentTypeForExt(".unknown"))
	assert.Equal(t, "image/jpeg", contentTypeForExt(""))
}

func TestCoverage_ExtForAllContentTypes(t *testing.T) {
	assert.Equal(t, ".jpg", extForContentType("image/jpeg"))
	assert.Equal(t, ".png", extForContentType("image/png"))
	assert.Equal(t, ".webp", extForContentType("image/webp"))
	assert.Equal(t, ".gif", extForContentType("image/gif"))
	assert.Equal(t, ".avif", extForContentType("image/avif"))
	assert.Equal(t, ".png", extForContentType("image/apng"))
	assert.Equal(t, ".jpg", extForContentType("image/svg+xml"))
	assert.Equal(t, ".jpg", extForContentType(""))
	assert.Equal(t, ".jpg", extForContentType("unknown/type"))
	assert.Equal(t, ".webp", extForContentType("image/webp; charset=UTF-8"))
}

func TestCoverage_ResolveEntryNoMatch(t *testing.T) {
	fs := afero.NewMemMapFs()
	tempDir := t.TempDir()
	shardDir, hashPrefix := pathFor(tempDir, "http://example.com/img.jpg")
	require.NoError(t, fs.MkdirAll(shardDir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(shardDir, "other.jpg"), []byte("x"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(shardDir, hashPrefix+".txt"), []byte("y"), 0o644))

	_, _, ok := resolveEntry(fs, shardDir, hashPrefix)
	assert.False(t, ok, "non-matching hash should not resolve")
}

func TestCoverage_ResolveAllEntriesWithDirs(t *testing.T) {
	fs := afero.NewMemMapFs()
	tempDir := t.TempDir()
	shardDir, hashPrefix := pathFor(tempDir, "http://example.com/img.jpg")
	require.NoError(t, fs.MkdirAll(shardDir, 0o755))
	require.NoError(t, fs.MkdirAll(filepath.Join(shardDir, "subdir"), 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(shardDir, hashPrefix+".jpg"), []byte("1"), 0o644))

	paths, _, ok := resolveAllEntries(fs, shardDir, hashPrefix)
	require.True(t, ok)
	assert.Len(t, paths, 1)
}

func TestCoverage_ResolveAllEntriesMissingDir(t *testing.T) {
	fs := afero.NewMemMapFs()
	_, _, ok := resolveAllEntries(fs, "/nonexistent", "abcd")
	assert.False(t, ok)
}

func TestCoverage_GetStatError(t *testing.T) {
	fs := afero.NewMemMapFs()
	tempDir := t.TempDir()
	rawURL := "http://example.com/img.jpg"
	shardDir, hashPrefix := pathFor(tempDir, rawURL)
	require.NoError(t, fs.MkdirAll(shardDir, 0o755))
	entryPath := filepath.Join(shardDir, hashPrefix+".jpg")
	require.NoError(t, afero.WriteFile(fs, entryPath, []byte("data"), 0o644))

	failingStat := &failingFs{Fs: fs, statErr: errors.New("stat failed")}
	file, _, _, state := get(failingStat, tempDir, rawURL, time.Hour)
	assert.Nil(t, file)
	assert.Equal(t, CacheAbsent, state)
}

func TestCoverage_AtomicRenameENOENT(t *testing.T) {
	fs := afero.NewMemMapFs()
	src := "/tmp/src.txt"
	dst := "/nonexistent/dst.txt"
	require.NoError(t, afero.WriteFile(fs, src, []byte("data"), 0o644))

	err := atomicRename(fs, src, dst)
	require.NoError(t, err, "ENOENT should trigger MkdirAll retry")

	data, _ := afero.ReadFile(fs, dst)
	assert.Equal(t, "data", string(data))
}

func TestCoverage_AtomicRenameOverExisting(t *testing.T) {
	fs := afero.NewMemMapFs()
	src := "/tmp/src.txt"
	dst := "/tmp/dst.txt"
	require.NoError(t, afero.WriteFile(fs, src, []byte("new"), 0o644))
	require.NoError(t, afero.WriteFile(fs, dst, []byte("old"), 0o644))

	err := atomicRename(fs, src, dst)
	require.NoError(t, err, "rename over existing should succeed via remove+retry")

	data, _ := afero.ReadFile(fs, dst)
	assert.Equal(t, "new", string(data))
}

func TestCoverage_AtomicRenameDirectSuccess(t *testing.T) {
	fs := afero.NewMemMapFs()
	src := "/tmp/src.txt"
	dst := "/tmp/dst.txt"
	require.NoError(t, afero.WriteFile(fs, src, []byte("data"), 0o644))

	err := atomicRename(fs, src, dst)
	require.NoError(t, err)
}

func TestCoverage_AtomicRenameIsExistRetry(t *testing.T) {
	fs := &failingRenameFs{Fs: afero.NewMemMapFs(), renameErr: os.ErrExist, maxFails: 1}
	src := "/tmp/src.txt"
	dst := "/tmp/dst.txt"
	require.NoError(t, afero.WriteFile(fs, src, []byte("new"), 0o644))
	require.NoError(t, afero.WriteFile(fs, dst, []byte("old"), 0o644))

	err := atomicRename(fs, src, dst)
	require.NoError(t, err, "IsExist retry should succeed after Remove")

	data, _ := afero.ReadFile(fs, dst)
	assert.Equal(t, "new", string(data))
}

func TestCoverage_AtomicRenameOtherError(t *testing.T) {
	fs := &failingRenameFs{Fs: afero.NewMemMapFs(), renameErr: errors.New("permission denied"), maxFails: 999}
	src := "/tmp/src.txt"
	dst := "/tmp/dst.txt"
	require.NoError(t, afero.WriteFile(fs, src, []byte("data"), 0o644))

	err := atomicRename(fs, src, dst)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "permission denied")
}

func TestCoverage_FetchAndCacheCreateTempError(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(jpegBytes("test"))
	}))
	t.Cleanup(upstream.Close)

	fs := &failingFs{Fs: afero.NewMemMapFs(), createErr: errors.New("create failed")}
	tempDir := t.TempDir()
	client := ssrf.NewSSRFSafeClient(60 * time.Second)

	result := fetchAndCache(context.Background(), fs, tempDir, upstream.URL+"/img.jpg", upstream.URL+"/img.jpg", client, "test-agent", "", 0)
	assert.Error(t, result.err)
	assert.True(t, result.persistFailed)
}

func TestCoverage_FetchAndCacheOldExtCleanup(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write(pngBytes("new-png"))
	}))
	t.Cleanup(upstream.Close)

	fs := afero.NewMemMapFs()
	tempDir := t.TempDir()
	cacheKey := upstream.URL + "/img.jpg"
	shardDir, hashPrefix := pathFor(tempDir, cacheKey)
	require.NoError(t, fs.MkdirAll(shardDir, 0o755))
	oldPath := filepath.Join(shardDir, hashPrefix+".jpg")
	require.NoError(t, afero.WriteFile(fs, oldPath, []byte("old-jpg"), 0o644))

	client := ssrf.NewSSRFSafeClient(60 * time.Second)
	result := fetchAndCache(context.Background(), fs, tempDir, cacheKey, cacheKey, client, "test-agent", "", 0)
	require.NoError(t, result.err)
	assert.Equal(t, "image/png", result.contentType)

	exists, _ := afero.Exists(fs, oldPath)
	assert.False(t, exists, "old .jpg variant should be removed after successful rename")
}

func TestCoverageFinal_AtomicRename_IsExistRetry(t *testing.T) {
	fs := &failingRenameFs{Fs: afero.NewMemMapFs(), renameErr: os.ErrExist, maxFails: 1}
	src := "/tmp/src.txt"
	dst := "/tmp/dst.txt"
	require.NoError(t, afero.WriteFile(fs, src, []byte("new"), 0o644))
	require.NoError(t, afero.WriteFile(fs, dst, []byte("old"), 0o644))
	err := atomicRename(fs, src, dst)
	require.NoError(t, err)
}

func TestRandFailure_FetchAndCache_ReturnsError(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(jpegBytes("rand-fail-test"))
	}))
	t.Cleanup(upstream.Close)

	fs := afero.NewMemMapFs()
	tempDir := t.TempDir()
	client := ssrf.NewSSRFSafeClient(30 * time.Second)

	orig := randRead
	randRead = func(b []byte) (int, error) { return 0, errors.New("rng exhausted") }
	t.Cleanup(func() { randRead = orig })

	result := fetchAndCache(context.Background(), fs, tempDir, upstream.URL+"/img.jpg", upstream.URL+"/img.jpg", client, "test-agent", "", 0)
	assert.Error(t, result.err)
	assert.Contains(t, result.err.Error(), "rand")
}

func TestDiskWriteFailure_FetchAndCache_PersistFailedTrue(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(make([]byte, 1024))
	}))
	t.Cleanup(upstream.Close)

	fs := &writeFailFs{Fs: afero.NewMemMapFs(), failAfterBytes: 0}
	tempDir := t.TempDir()
	client := ssrf.NewSSRFSafeClient(30 * time.Second)

	result := fetchAndCache(context.Background(), fs, tempDir, upstream.URL+"/img.jpg", upstream.URL+"/img.jpg", client, "test-agent", "", 0)
	assert.Error(t, result.err)
	assert.True(t, result.persistFailed)
	assert.Contains(t, result.err.Error(), "write temp")
}

type writeFailFile struct {
	afero.File
	written int
	failAt  int
}

func (w *writeFailFile) Write(p []byte) (int, error) {
	if w.written >= w.failAt {
		return 0, errors.New("disk full")
	}
	n, err := w.File.Write(p)
	w.written += n
	return n, err
}

type writeFailFs struct {
	afero.Fs
	failAfterBytes int
}

func (f *writeFailFs) Create(name string) (afero.File, error) {
	file, err := f.Fs.Create(name)
	if err != nil {
		return nil, err
	}
	return &writeFailFile{File: file, failAt: f.failAfterBytes}, nil
}
