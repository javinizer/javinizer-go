package temp

import (
	"errors"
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
	"github.com/javinizer/javinizer-go/internal/assetidentity"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ssrf"
	"github.com/javinizer/javinizer-go/internal/testutil/ssrffixture"
	"github.com/javinizer/javinizer-go/internal/worker"
)

func newTestDeps(cfg *config.Config) *core.APIDeps {
	deps := &core.APIDeps{}
	rt := core.NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	testkit.SetTestRuntime(deps, rt)
	return deps
}

func TestServeTempPoster(t *testing.T) {
	// Create temp directory structure
	tempDir := t.TempDir()

	// Create temp/posters/test-job-id directory (relative to tempDir)
	jobID := "test-job-id"
	posterDir := filepath.Join(tempDir, "posters", jobID)
	require.NoError(t, os.MkdirAll(posterDir, 0755))

	posterPath := filepath.Join(posterDir, "test-poster.jpg")
	require.NoError(t, os.WriteFile(posterPath, []byte("fake jpeg data"), 0644))

	cfg := config.DefaultConfig(nil, nil)
	cfg.System.ImageCacheEnabled = false
	cfg.System.TempDir = tempDir
	deps := newTestDeps(cfg)

	tests := []struct {
		name           string
		jobID          string
		filename       string
		expectedStatus int
	}{
		{
			name:           "valid request",
			jobID:          jobID,
			filename:       "test-poster.jpg",
			expectedStatus: http.StatusOK,
		},
		{
			name:           "path traversal in jobID",
			jobID:          "../../../etc",
			filename:       "passwd",
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "path traversal in filename",
			jobID:          jobID,
			filename:       "../../../etc/passwd",
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "non-jpg extension",
			jobID:          jobID,
			filename:       "test.png",
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "non-existent file",
			jobID:          jobID,
			filename:       "nonexistent.jpg",
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "jobID with path separator",
			jobID:          "job/id",
			filename:       "test.jpg",
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "filename with backslash",
			jobID:          jobID,
			filename:       "test\\poster.jpg",
			expectedStatus: http.StatusNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			router := newTestRouter(http.MethodGet, "/temp/posters/:jobId/:filename", serveTempPoster(testkit.GetTestRuntime(deps)))

			w := performRequest(router, http.MethodGet, "/temp/posters/"+tt.jobID+"/"+tt.filename, nil)

			assert.Equal(t, tt.expectedStatus, w.Code)
		})
	}
}

func TestServeTempPoster_PathTraversalDefenseInDepth(t *testing.T) {
	// Create temp directory structure
	tempDir := t.TempDir()

	// Create the poster directory: tempDir/posters/jobID
	jobID := "test-job"
	posterDir := filepath.Join(tempDir, "posters", jobID)
	require.NoError(t, os.MkdirAll(posterDir, 0755))

	// Create a sensitive file outside the poster directory (at same level as "posters")
	sensitiveFile := filepath.Join(tempDir, "sensitive.jpg")
	require.NoError(t, os.WriteFile(sensitiveFile, []byte("sensitive data"), 0644))

	cfg := config.DefaultConfig(nil, nil)
	cfg.System.ImageCacheEnabled = false
	cfg.System.TempDir = tempDir
	deps := newTestDeps(cfg)

	router := newTestRouter(http.MethodGet, "/temp/posters/:jobId/:filename", serveTempPoster(testkit.GetTestRuntime(deps)))

	// Try to access sensitive.jpg via path traversal (../sensitive.jpg from tempDir/posters/jobID/)
	w := performRequest(router, http.MethodGet, "/temp/posters/"+jobID+"/../sensitive.jpg", nil)

	// Should return 404 not found (defense-in-depth blocks the traversal)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestServeCroppedPoster(t *testing.T) {
	// Create temp directory structure
	tempDir := t.TempDir()
	originalWd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(tempDir))
	defer func() { _ = os.Chdir(originalWd) }()

	posterDir := filepath.Join("data", "posters")
	require.NoError(t, os.MkdirAll(posterDir, 0755))

	posterPath := filepath.Join(posterDir, "test-cropped.jpg")
	require.NoError(t, os.WriteFile(posterPath, []byte("fake jpeg data"), 0644))

	tests := []struct {
		name           string
		filename       string
		expectedStatus int
		checkHeaders   bool
	}{
		{
			name:           "valid request",
			filename:       "test-cropped.jpg",
			expectedStatus: http.StatusOK,
			checkHeaders:   true,
		},
		{
			name:           "path traversal attempt",
			filename:       "../../../etc/passwd",
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "non-jpg extension",
			filename:       "test.png",
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "uppercase JPG extension",
			filename:       "nonexistent.JPG",
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "non-existent file",
			filename:       "nonexistent.jpg",
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "filename with path separator",
			filename:       "subdir/test.jpg",
			expectedStatus: http.StatusNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			router := newTestRouter(http.MethodGet, "/posters/:filename", serveCroppedPoster())

			w := performRequest(router, http.MethodGet, "/posters/"+tt.filename, nil)

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.checkHeaders && w.Code == http.StatusOK {
				assert.Equal(t, "public, max-age=86400", w.Header().Get("Cache-Control"))
			}
		})
	}
}

func TestServeCroppedPoster_PathTraversalDefenseInDepth(t *testing.T) {
	// Create temp directory structure
	tempDir := t.TempDir()
	originalWd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(tempDir))
	defer func() { _ = os.Chdir(originalWd) }()

	posterDir := filepath.Join("data", "posters")
	require.NoError(t, os.MkdirAll(posterDir, 0755))

	sensitiveFile := filepath.Join("data", "sensitive.jpg")
	require.NoError(t, os.WriteFile(sensitiveFile, []byte("sensitive data"), 0644))

	router := newTestRouter(http.MethodGet, "/posters/:filename", serveCroppedPoster())

	// Try to access sensitive.jpg via path traversal
	w := performRequest(router, http.MethodGet, "/posters/../sensitive.jpg", nil)

	// Should return 404 not found
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestServeTempImage(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("8.8.8.8")}, nil
	})
	t.Cleanup(cleanup)

	tests := []struct {
		name           string
		imageURL       string
		upstreamStatus int
		expectedStatus int
	}{
		{
			name:           "valid image proxy",
			upstreamStatus: http.StatusOK,
			expectedStatus: http.StatusOK,
		},
		{
			name:           "upstream non-200",
			upstreamStatus: http.StatusForbidden,
			expectedStatus: http.StatusBadGateway,
		},
		{
			name:           "invalid image URL",
			imageURL:       "not-a-url",
			upstreamStatus: http.StatusOK,
			expectedStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expectedReferer := "https://configured.example.com/"
			upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, expectedReferer, r.Header.Get("Referer"))
				assert.NotEmpty(t, r.Header.Get("User-Agent"))
				w.Header().Set("Content-Type", "image/jpeg")
				w.WriteHeader(tt.upstreamStatus)
				_, _ = w.Write(jpegBytes("fake-image"))
			}))
			defer upstream.Close()

			cfg := config.DefaultConfig(nil, nil)
			cfg.System.ImageCacheEnabled = false
			cfg.Scrapers.Referer = expectedReferer
			deps := newTestDeps(cfg)

			router := newTestRouter(http.MethodGet, "/temp/image", serveTempImage(testkit.GetTestRuntime(deps)))

			target := tt.imageURL
			if target == "" {
				target = upstream.URL + "/img.jpg"
			}

			w := performRequest(router, http.MethodGet, "/temp/image?url="+url.QueryEscape(target), nil)

			assert.Equal(t, tt.expectedStatus, w.Code)
			if tt.expectedStatus == http.StatusOK {
				assert.Equal(t, "image/jpeg", w.Header().Get("Content-Type"))
				assert.Equal(t, jpegStr("fake-image"), w.Body.String())
			}
		})
	}
}

func TestServeTempImage_PersistFailedFallback_HEADOmitsBody(t *testing.T) {
	t.Setenv(ssrf.ProxyTrustedCIDRsEnv, "127.0.0.1/32")

	t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}))

	imgData := jpegBytes("persist-failed-head-test")
	proxyURL, _, _, _ := startMockSOCKS5ImageProxy(t, imgData)

	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = t.TempDir()
	cfg.System.ImageCacheEnabled = true
	cfg.System.ImageCacheTTLHours = 24
	cfg.Scrapers.Proxy = models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "main",
		Profiles: map[string]models.ProxyProfile{
			"main": {URL: proxyURL},
		},
	}

	deps := &core.APIDeps{
		CoreDeps: &commandutil.CoreDeps{},
		Fs:       afero.NewReadOnlyFs(afero.NewMemMapFs()),
	}
	deps.CoreDeps.SetConfig(cfg)
	rt := core.NewAPIRuntime(deps)
	t.Cleanup(rt.Shutdown)
	rt.InitAPIConfig()

	router := gin.New()
	router.HEAD("/temp/image", serveTempImage(rt))
	router.GET("/temp/image", serveTempImage(rt))

	target := "http://localhost/persist-failed-head.jpg"
	headW := performRequest(router, http.MethodHead, "/temp/image?url="+url.QueryEscape(target), nil)

	require.Equal(t, http.StatusOK, headW.Code)
	assert.Empty(t, headW.Body.Bytes(), "HEAD response must not write body on persistFailed fallback")
	assert.Equal(t, "image/jpeg", headW.Header().Get("Content-Type"))
	assert.Equal(t, imageProxyCSP, headW.Header().Get("Content-Security-Policy"))
	assert.NotEmpty(t, headW.Header().Get(assetidentity.FingerprintHeader))

	getW := performRequest(router, http.MethodGet, "/temp/image?url="+url.QueryEscape(target), nil)

	require.Equal(t, http.StatusOK, getW.Code)
	assert.Equal(t, imgData, getW.Body.Bytes())
}

type readFailFile struct {
	afero.File
}

func (f *readFailFile) Read(p []byte) (int, error) { return 0, errors.New("read failed") }

type openHookFs struct {
	afero.Fs
	match     func(name string) bool
	mode      string
	failAfter int32
	opens     int32
}

func (f *openHookFs) Open(name string) (afero.File, error) {
	if f.match(name) && atomic.AddInt32(&f.opens, 1) > f.failAfter {
		if f.mode == "error" {
			return nil, errors.New("open denied")
		}
		real, err := f.Fs.Open(name)
		if err != nil {
			return nil, err
		}
		return &readFailFile{File: real}, nil
	}
	return f.Fs.Open(name)
}

func newImageCacheDeps(t *testing.T, fs afero.Fs) *core.APIDeps {
	t.Helper()
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.ImageCacheEnabled = true
	cfg.System.ImageCacheTTLHours = 1
	cfg.System.TempDir = t.TempDir()
	deps := &core.APIDeps{Fs: fs}
	rt := core.NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	testkit.SetTestRuntime(deps, rt)
	return deps
}

func serveImageRequest(t *testing.T, deps *core.APIDeps, rawURL string) *httptest.ResponseRecorder {
	t.Helper()
	router := newTestRouter(http.MethodGet, "/temp/image", serveTempImage(testkit.GetTestRuntime(deps)))
	w := performRequest(router, http.MethodGet, "/temp/image?url="+url.QueryEscape(rawURL), nil)
	return w
}

func seedCacheEntry(t *testing.T, fs afero.Fs, tempDir, normalizedURL, content string, ageHours int) string {
	t.Helper()
	shardDir, hashPrefix := pathFor(tempDir, normalizedURL)
	require.NoError(t, fs.MkdirAll(shardDir, 0o755))
	entry := filepath.Join(shardDir, hashPrefix+".jpg")
	require.NoError(t, afero.WriteFile(fs, entry, []byte(content), 0o644))
	if ageHours > 0 {
		old := time.Now().Add(-time.Duration(ageHours) * time.Hour)
		require.NoError(t, fs.Chtimes(entry, old, old))
	}
	return entry
}

func testUpstream(t *testing.T, payload string) *httptest.Server {
	return ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegBytes(payload))
	}))
}

func TestBranch_FreshCacheHit_CopyFailure(t *testing.T) {
	mem := afero.NewMemMapFs()
	rawURL := "http://93.184.216.34/fresh.jpg"
	deps := newImageCacheDeps(t, mem)
	entry := seedCacheEntry(t, mem, depsTempDir(t, deps), rawURL, "cached", 0)

	hooked := &openHookFs{Fs: mem, match: func(name string) bool { return name == entry }, mode: "readfail"}
	deps.Fs = hooked

	w := serveImageRequest(t, deps, rawURL)
	assert.Equal(t, http.StatusBadGateway, w.Code)
}

func depsTempDir(t *testing.T, deps *core.APIDeps) string {
	t.Helper()
	rt := testkit.GetTestRuntime(deps)
	return rt.GetAPIConfig().TempConfig().TempDir
}

func TestBranch_CachedResultBranch_CopyFailure(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)
	upstream := testUpstream(t, "cached-body")
	t.Cleanup(upstream.Close)

	hooked := &openHookFs{
		Fs:   afero.NewMemMapFs(),
		mode: "readfail",
		match: func(name string) bool {
			return strings.HasSuffix(name, ".jpg") && !strings.Contains(name, "/.tmp/")
		},
	}
	deps := newImageCacheDeps(t, hooked)

	w := serveImageRequest(t, deps, upstream.URL+"/img.jpg")
	assert.Equal(t, http.StatusBadGateway, w.Code)
}

func TestBranch_RenameFailure_ServesFromTemp(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)
	upstream := testUpstream(t, "temp-body")
	t.Cleanup(upstream.Close)

	fs := &renameAlwaysFailFs{Fs: afero.NewMemMapFs()}
	deps := newImageCacheDeps(t, fs)

	w := serveImageRequest(t, deps, upstream.URL+"/img.jpg")
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, jpegStr("temp-body"), w.Body.String())
	assert.Equal(t, "private, max-age=300", w.Header().Get("Cache-Control"))
}

func TestBranch_RenameFailure_TempUnreadable_FallsBackToSharedMemoryServe(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)
	upstream := testUpstream(t, "temp-body")
	t.Cleanup(upstream.Close)

	hooked := &openHookFs{
		Fs:        afero.NewMemMapFs(),
		mode:      "error",
		failAfter: 1,
		match:     isTmpCacheFile,
	}
	fs := &renameAlwaysFailFs{Fs: hooked}
	deps := newImageCacheDeps(t, fs)

	w := serveImageRequest(t, deps, upstream.URL+"/img.jpg")
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, jpegStr("temp-body"), w.Body.String(), "unreadable temp artifact degrades to shared in-memory bytes")
}

func isTmpCacheFile(name string) bool {
	return filepath.Base(filepath.Dir(name)) == ".tmp"
}

func TestBranch_StaleEntry_OpenFailureFallsToForbidden(t *testing.T) {
	mem := afero.NewMemMapFs()
	rawURL := "http://127.0.0.1:9/stale-open.jpg"
	hooked := &openHookFs{Fs: mem, mode: "error", match: func(name string) bool {
		return strings.HasSuffix(name, ".jpg")
	}}
	deps := newImageCacheDeps(t, hooked)
	seedCacheEntry(t, mem, depsTempDir(t, deps), rawURL, "stale", 2)

	w := serveImageRequest(t, deps, rawURL)
	assert.Equal(t, http.StatusForbidden, w.Code)
}

func TestBranch_StaleEntry_CopyFailureFallsToForbidden(t *testing.T) {
	mem := afero.NewMemMapFs()
	rawURL := "http://127.0.0.1:9/stale-copy.jpg"
	hooked := &openHookFs{Fs: mem, mode: "readfail", match: func(name string) bool {
		return strings.HasSuffix(name, ".jpg")
	}}
	deps := newImageCacheDeps(t, hooked)
	seedCacheEntry(t, mem, depsTempDir(t, deps), rawURL, "stale", 2)

	w := serveImageRequest(t, deps, rawURL)
	assert.Equal(t, http.StatusForbidden, w.Code)
}

func newGinTestContext(w *httptest.ResponseRecorder) *gin.Context {
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/temp/image", nil)
	return c
}

func TestBranch_Uncached_CreateRequestError(t *testing.T) {
	w := httptest.NewRecorder()
	c := newGinTestContext(w)
	serveTempImageUncached(c, &core.TempNarrowConfig{}, "http://exa mple.invalid/x.jpg", "http://93.184.216.34/x.jpg")
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "failed to create request")
}

func TestBranch_Uncached_UpstreamFetchError(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)
	srv := testUpstream(t, "x")
	deadURL := srv.URL + "/gone.jpg"
	srv.Close()

	w := httptest.NewRecorder()
	c := newGinTestContext(w)
	serveTempImageUncached(c, &core.TempNarrowConfig{}, deadURL, deadURL)
	assert.Equal(t, http.StatusBadGateway, w.Code)
	assert.Contains(t, w.Body.String(), "failed to fetch image")
}

func TestBranch_Uncached_EmptyContentTypeUsesDefault(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)
	srv := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(jpegBytes("abc"))
	}))
	t.Cleanup(srv.Close)

	w := httptest.NewRecorder()
	c := newGinTestContext(w)
	serveTempImageUncached(c, &core.TempNarrowConfig{}, srv.URL+"/x", srv.URL+"/x")
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, defaultContentType, w.Header().Get("Content-Type"))
	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
}

func TestBranch_PersistFailure_SharedAcrossWaiters(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	var hits int32
	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		time.Sleep(120 * time.Millisecond)
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegBytes("shared-body"))
	}))
	t.Cleanup(upstream.Close)

	fs := &mkdirSuffixFailFs{Fs: afero.NewMemMapFs(), suffix: ".tmp"}
	deps := newImageCacheDeps(t, fs)
	router := newTestRouter(http.MethodGet, "/temp/image", serveTempImage(testkit.GetTestRuntime(deps)))

	const waiters = 5
	results := make([]*httptest.ResponseRecorder, waiters)
	var wg sync.WaitGroup
	for i := 0; i < waiters; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			w := performRequest(router, http.MethodGet, "/temp/image?url="+url.QueryEscape(upstream.URL+"/img.jpg"), nil)
			results[idx] = w
		}(i)
	}
	wg.Wait()

	hitCount := atomic.LoadInt32(&hits)
	assert.Equal(t, int32(1), hitCount, "N concurrent waiters cost exactly one upstream fetch; the drained response is shared in memory")
	for _, w := range results {
		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, jpegStr("shared-body"), w.Body.String())
	}
}

func TestBranch_PersistFailure_RefetchFails(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	var hits int32
	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&hits, 1) == 1 {
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(jpegBytes("once"))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(upstream.Close)

	hooked := &openHookFs{Fs: afero.NewMemMapFs(), mode: "error", match: isTmpCacheFile}
	deps := newImageCacheDeps(t, hooked)

	w := serveImageRequest(t, deps, upstream.URL+"/img.jpg")
	assert.Equal(t, http.StatusBadGateway, w.Code)
	assert.Contains(t, w.Body.String(), "failed to fetch image")
	assert.Equal(t, int32(2), atomic.LoadInt32(&hits), "in-flight bytes already consumed by the failed persist; exactly one shared refetch is attempted")
}

func TestRedactImageURL(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"strips userinfo and query", "https://user:pass@cdn.example.com/img.jpg?sig=abc123&exp=9", "https://cdn.example.com/img.jpg"},
		{"plain url unchanged", "https://cdn.example.com/img.jpg", "https://cdn.example.com/img.jpg"},
		{"fragment kept, query stripped", "https://cdn.example.com/img.jpg?sig=x#frag", "https://cdn.example.com/img.jpg#frag"},
		{"invalid url redacted wholesale", "://nope", "<invalid-url>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := redactImageURL(tc.in)
			assert.Equal(t, tc.want, got)
			assert.NotContains(t, got, "sig=")
			assert.NotContains(t, got, "user:pass")
		})
	}
}

func TestBranch_OverQuotaFill_AllWaitersServedFromSharedEntry(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	payload := append([]byte("\xff\xd8\xff\xe0"), make([]byte, 1_200_000)...)
	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(120 * time.Millisecond)
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(payload)
	}))
	t.Cleanup(upstream.Close)

	cfg := config.DefaultConfig(nil, nil)
	cfg.System.ImageCacheEnabled = true
	cfg.System.ImageCacheTTLHours = 24
	cfg.System.ImageCacheMaxSizeMB = 1
	cfg.System.TempDir = t.TempDir()
	fs := afero.NewMemMapFs()
	deps := &core.APIDeps{Fs: fs}
	rt := core.NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	testkit.SetTestRuntime(deps, rt)

	router := newTestRouter(http.MethodGet, "/temp/image", serveTempImage(testkit.GetTestRuntime(deps)))

	const waiters = 3
	results := make([]*httptest.ResponseRecorder, waiters)
	var wg sync.WaitGroup
	for i := 0; i < waiters; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			w := performRequest(router, http.MethodGet, "/temp/image?url="+url.QueryEscape(upstream.URL+"/big.jpg"), nil)
			results[idx] = w
		}(i)
	}
	wg.Wait()

	for _, w := range results {
		require.Equal(t, http.StatusOK, w.Code, "every coalesced waiter must serve; eviction must not delete the shared fill")
		assert.Equal(t, len(payload), w.Body.Len())
	}
}

func newHandlerCoverageDeps(t *testing.T, enabled bool, ttlHours int) (*core.APIDeps, afero.Fs, string) {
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

func handlerRouter(deps *core.APIDeps) *gin.Engine {
	r := newTestRouter(http.MethodGet, "/temp/image", serveTempImage(testkit.GetTestRuntime(deps)))
	return r
}

func handlerRequest(router *gin.Engine, rawURL string) *httptest.ResponseRecorder {
	w := performRequest(router, http.MethodGet, "/temp/image?url="+url.QueryEscape(rawURL), nil)
	return w
}

func TestHandlerCoverage_MissingURL(t *testing.T) {
	deps, _, _ := newHandlerCoverageDeps(t, true, 168)
	w := handlerRouter(deps)
	r := handlerRequest(w, "")
	assert.Equal(t, http.StatusBadRequest, r.Code)
}

func TestHandlerCoverage_HitCacheControl(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(jpegBytes("hit-data"))
	}))
	t.Cleanup(upstream.Close)

	deps, _, _ := newHandlerCoverageDeps(t, true, 168)
	w := handlerRouter(deps)
	r := handlerRequest(w, upstream.URL+"/img.jpg")
	require.Equal(t, http.StatusOK, r.Code)
	assert.Equal(t, "private, max-age=86400", r.Header().Get("Cache-Control"))
	assert.Equal(t, "nosniff", r.Header().Get("X-Content-Type-Options"))
}

func TestHandlerCoverage_SSRFFailureNoStale(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupOffline)
	t.Cleanup(cleanup)

	deps, _, _ := newHandlerCoverageDeps(t, true, 168)
	w := handlerRouter(deps)
	r := handlerRequest(w, "http://nonexistent.invalid/img.jpg")
	assert.Equal(t, http.StatusForbidden, r.Code)
}

func TestHandlerCoverage_TempPathOpenError(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(jpegBytes("data"))
	}))
	t.Cleanup(upstream.Close)

	fs := afero.NewMemMapFs()
	tempDir := t.TempDir()
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.ImageCacheEnabled = true
	cfg.System.ImageCacheTTLHours = 168
	cfg.System.TempDir = tempDir

	openFailingFs := &tempOpenFailFs{Fs: fs}
	openFailingFs.tempDir = tempDir
	deps := &core.APIDeps{Fs: openFailingFs}
	rt := core.NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	testkit.SetTestRuntime(deps, rt)

	w := handlerRouter(deps)
	r := handlerRequest(w, upstream.URL+"/img.jpg")
	// fetchAndCache writes to temp successfully (Create works), then rename succeeds,
	// then the handler tries to Open the cached file which fails.
	assert.Equal(t, http.StatusBadGateway, r.Code)
	assert.Contains(t, r.Body.String(), "failed to open")
}

type tempOpenFailFs struct {
	afero.Fs
	tempDir string
}

func (f *tempOpenFailFs) Open(name string) (afero.File, error) {
	if filepath.Base(name) == "" || len(name) == 0 {
		return f.Fs.Open(name)
	}
	if filepath.Ext(name) == ".jpg" {
		return nil, errors.New("open failed")
	}
	return f.Fs.Open(name)
}

func TestServeCroppedPoster_InvalidFilename_Uncovered(t *testing.T) {
	router := newTestRouter(http.MethodGet, "/posters/:filename", serveCroppedPoster())

	tests := []struct {
		name           string
		filename       string
		expectedStatus int
	}{
		{
			name:           "path traversal in filename",
			filename:       "../../../etc/passwd",
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "non-jpg extension",
			filename:       "test.png",
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "no extension",
			filename:       "testfile",
			expectedStatus: http.StatusNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := performRequest(router, http.MethodGet, "/posters/"+tt.filename, nil)
			assert.Equal(t, tt.expectedStatus, w.Code)
		})
	}
}

// mockJobStoreForTemp implements worker.JobStoreInterface for testing the JobStore.TempDir path.
// Unimplemented methods panic to make test failures obvious.
type mockJobStoreForTemp struct {
	worker.JobStoreInterface // embed to satisfy interface
	getJobFn                 func(id string) (*worker.BatchJobStatus, bool)
}

func (m *mockJobStoreForTemp) GetJob(id string) (*worker.BatchJobStatus, bool) {
	if m.getJobFn != nil {
		return m.getJobFn(id)
	}
	return nil, false
}

// TestServeTempPoster_JobStoreWithTempDir tests the path where JobStore returns a
// job with a TempDir override — hits the "job.TempDir" branch in serveTempPoster.
func TestServeTempPoster_JobStoreWithTempDir(t *testing.T) {
	defaultTempDir := t.TempDir()
	jobTempDir := t.TempDir()

	jobID := "job-with-tempdir"
	posterDir := filepath.Join(jobTempDir, "posters", jobID)
	require.NoError(t, os.MkdirAll(posterDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(posterDir, "poster.jpg"), []byte("jpeg"), 0644))

	cfg := config.DefaultConfig(nil, nil)
	cfg.System.ImageCacheEnabled = false
	cfg.System.TempDir = defaultTempDir

	mockStore := &mockJobStoreForTemp{
		getJobFn: func(id string) (*worker.BatchJobStatus, bool) {
			if id == jobID {
				status := &worker.BatchJobStatus{}
				status.TempDir = jobTempDir
				return status, true
			}
			return nil, false
		},
	}

	deps := &core.APIDeps{JobStore: mockStore}
	testkit.GetTestRuntime(deps)
	testkit.GetTestRuntime(deps).SetConfig(cfg)

	router := newTestRouter(http.MethodGet, "/temp/posters/:jobId/:filename", serveTempPoster(testkit.GetTestRuntime(deps)))

	w := performRequest(router, http.MethodGet, "/temp/posters/"+jobID+"/poster.jpg", nil)

	assert.Equal(t, http.StatusOK, w.Code)
}

func TestPathWithinDirPR260(t *testing.T) {
	dir := filepath.Join("root", "posters")
	inside := filepath.Join(dir, "image.jpg")
	outside := filepath.Join("root", "outside.jpg")
	require.True(t, pathWithinDir(dir, inside))
	require.False(t, pathWithinDir(dir, outside))

	path, ok := resolvePosterPath(dir, "job", "image.jpg")
	require.True(t, ok)
	require.Equal(t, filepath.Join(dir, "job", "image.jpg"), path)
	_, ok = resolvePosterPath(dir, "..", "image.jpg")
	require.False(t, ok)
}

func TestPosterHandlersRejectUnsafeSegmentsPR260(t *testing.T) {
	croppedRecorder := httptest.NewRecorder()
	croppedContext, _ := gin.CreateTestContext(croppedRecorder)
	croppedContext.Params = gin.Params{{Key: "filename", Value: `unsafe\\name.jpg`}}
	serveCroppedPoster()(croppedContext)
	require.Equal(t, 404, croppedRecorder.Code)

	cfg := config.DefaultConfig(nil, nil)
	deps := newTestDeps(cfg)
	tempRecorder := httptest.NewRecorder()
	tempContext, _ := gin.CreateTestContext(tempRecorder)
	tempContext.Params = gin.Params{{Key: "jobId", Value: `unsafe\\job`}, {Key: "filename", Value: "image.jpg"}}
	serveTempPoster(testkit.GetTestRuntime(deps))(tempContext)
	require.Equal(t, 404, tempRecorder.Code)
}

func TestRegisterRoutes(t *testing.T) {
	r := gin.New()
	protected := r.Group("/api/v1")

	deps := &core.APIDeps{}

	assert.NotPanics(t, func() {
		RegisterRoutes(protected, testkit.GetTestRuntime(deps))
	})
}

func newTestRouter(method, path string, handler gin.HandlerFunc) *gin.Engine {
	router := gin.New()
	router.Handle(method, path, handler)
	return router
}

func performRequest(router http.Handler, method, target string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestServeTempImageUncachedEmptyTruncatedBodyAborts(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)
	srv := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	recorder := httptest.NewRecorder()
	c := newGinTestContext(recorder)
	serveTempImageUncached(c, &core.TempNarrowConfig{}, srv.URL+"/truncated.jpg", srv.URL+"/truncated.jpg")

	assert.Equal(t, http.StatusBadGateway, recorder.Code)
}

func TestServeTempImageUncached_BlocksXSSAndNonRasterPayloads(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	cases := []struct {
		name        string
		contentType string
		body        []byte
	}{
		{
			name:        "text/html rejected",
			contentType: "text/html; charset=utf-8",
			body:        []byte("<html><script>alert(1)</script></html>"),
		},
		{
			name:        "image/svg+xml rejected",
			contentType: "image/svg+xml",
			body:        []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`),
		},
		{
			name:        "spoofed image/jpeg containing html rejected",
			contentType: "image/jpeg",
			body:        []byte("<html><script>alert(1)</script></html>"),
		},
		{
			name:        "empty body rejected",
			contentType: "image/jpeg",
			body:        nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.contentType != "" {
					w.Header().Set("Content-Type", tc.contentType)
				}
				w.WriteHeader(http.StatusOK)
				if len(tc.body) > 0 {
					_, _ = w.Write(tc.body)
				}
			}))
			t.Cleanup(srv.Close)

			w := httptest.NewRecorder()
			c := newGinTestContext(w)
			serveTempImageUncached(c, &core.TempNarrowConfig{}, srv.URL+"/x", srv.URL+"/x")
			assert.Equal(t, http.StatusBadGateway, w.Code)
			assert.NotContains(t, w.Body.String(), "<script>")
			assert.NotContains(t, w.Body.String(), "<svg")
		})
	}

	t.Run("oversized image rejected with 502", func(t *testing.T) {
		oversized := make([]byte, maxImageProxyResponseSize+1)
		copy(oversized, jpegBytes("big"))
		srv := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/jpeg")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(oversized)
		}))
		t.Cleanup(srv.Close)

		w := httptest.NewRecorder()
		c := newGinTestContext(w)
		serveTempImageUncached(c, &core.TempNarrowConfig{}, srv.URL+"/big.jpg", srv.URL+"/big.jpg")
		assert.Equal(t, http.StatusBadGateway, w.Code)
	})

	t.Run("valid raster image sets sandbox CSP header", func(t *testing.T) {
		srv := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/jpeg")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(jpegBytes("ok"))
		}))
		t.Cleanup(srv.Close)

		w := httptest.NewRecorder()
		c := newGinTestContext(w)
		serveTempImageUncached(c, &core.TempNarrowConfig{}, srv.URL+"/ok.jpg", srv.URL+"/ok.jpg")
		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "image/jpeg", w.Header().Get("Content-Type"))
		assert.Equal(t, "default-src 'none'; sandbox", w.Header().Get("Content-Security-Policy"))
		assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	})
}

type writeBodyErrorWriter struct {
	header http.Header
	status int
}

func (w *writeBodyErrorWriter) Header() http.Header { return w.header }

func (w *writeBodyErrorWriter) WriteHeader(status int) { w.status = status }

func (w *writeBodyErrorWriter) Write([]byte) (int, error) { return 0, errors.New("writer failed") }

func TestWriteImageBodyWriterFailureAborts(t *testing.T) {
	writer := &writeBodyErrorWriter{header: make(http.Header)}
	c, _ := gin.CreateTestContext(writer)
	c.Request = httptest.NewRequest(http.MethodGet, "/temp/image", nil)

	writeImageBody(c, []byte("body"))

	assert.True(t, c.IsAborted())
	// Gin has already committed the 200 header before the underlying writer
	// reports its error; the important contract is that the context is aborted.
	assert.Equal(t, http.StatusOK, writer.status)
}
