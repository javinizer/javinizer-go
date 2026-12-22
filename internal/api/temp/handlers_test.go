package temp

import (
	"errors"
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

func newTempDeps(t *testing.T, fs afero.Fs, enabled bool, ttlHours, maxMB int, tempDir string) *core.APIDeps {
	t.Helper()
	if tempDir == "" {
		tempDir = t.TempDir()
	}
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.ImageCacheEnabled = enabled
	cfg.System.ImageCacheTTLHours = ttlHours
	if maxMB > 0 {
		cfg.System.ImageCacheMaxSizeMB = maxMB
	}
	cfg.System.TempDir = tempDir
	deps := &core.APIDeps{Fs: fs}
	rt := core.NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	testkit.SetTestRuntime(deps, rt)
	return deps
}

func doTempReq(method, route, target string, h gin.HandlerFunc) *httptest.ResponseRecorder {
	r := gin.New()
	r.Handle(method, route, h)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(method, target, nil))
	return w
}

func reqImage(deps *core.APIDeps, rawURL string) *httptest.ResponseRecorder {
	return doTempReq(http.MethodGet, "/temp/image", "/temp/image?url="+url.QueryEscape(rawURL), serveTempImage(testkit.GetTestRuntime(deps)))
}

func newGinCtx(w *httptest.ResponseRecorder) *gin.Context {
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/temp/image", nil)
	return c
}

func testUpstream(t *testing.T, ct string, body []byte) *httptest.Server {
	return ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		_, _ = w.Write(body)
	}))
}

func TestServeTempAndCroppedPosters(t *testing.T) {
	tempDir := t.TempDir()
	posterDir := filepath.Join(tempDir, "posters", "test-job-id")
	require.NoError(t, os.MkdirAll(posterDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(posterDir, "test-poster.jpg"), []byte("fake"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(tempDir, "sensitive.jpg"), []byte("secret"), 0o644))

	deps := newTempDeps(t, nil, false, 0, 0, tempDir)
	th := serveTempPoster(testkit.GetTestRuntime(deps))
	for _, tc := range []struct {
		path string
		code int
	}{
		{"/temp/posters/test-job-id/test-poster.jpg", http.StatusOK},
		{"/temp/posters/../../../etc/passwd", http.StatusNotFound},
		{"/temp/posters/test-job-id/../../../etc/passwd", http.StatusNotFound},
		{"/temp/posters/test-job-id/test.png", http.StatusNotFound},
		{"/temp/posters/test-job-id/nonexistent.jpg", http.StatusNotFound},
		{"/temp/posters/job/id/test.jpg", http.StatusNotFound},
		{"/temp/posters/test-job-id/test\\poster.jpg", http.StatusNotFound},
		{"/temp/posters/test-job-id/../sensitive.jpg", http.StatusNotFound},
	} {
		assert.Equal(t, tc.code, doTempReq(http.MethodGet, "/temp/posters/:jobId/:filename", tc.path, th).Code, tc.path)
	}

	origWd, err := os.Getwd()
	require.NoError(t, err)
	cropDir := t.TempDir()
	require.NoError(t, os.Chdir(cropDir))
	t.Cleanup(func() { _ = os.Chdir(origWd) })
	require.NoError(t, os.MkdirAll(filepath.Join("data", "posters"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join("data", "posters", "test-cropped.jpg"), []byte("fake"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join("data", "sensitive.jpg"), []byte("secret"), 0o644))

	ch := serveCroppedPoster()
	for _, tc := range []struct {
		name string
		code int
	}{
		{"test-cropped.jpg", http.StatusOK},
		{"../../../etc/passwd", http.StatusNotFound},
		{"test.png", http.StatusNotFound},
		{"nonexistent.JPG", http.StatusNotFound},
		{"nonexistent.jpg", http.StatusNotFound},
		{"testfile", http.StatusNotFound},
		{"subdir/test.jpg", http.StatusNotFound},
		{"../sensitive.jpg", http.StatusNotFound},
	} {
		w := doTempReq(http.MethodGet, "/posters/:filename", "/posters/"+tc.name, ch)
		assert.Equal(t, tc.code, w.Code, tc.name)
		if tc.code == http.StatusOK {
			assert.Equal(t, "public, max-age=86400", w.Header().Get("Cache-Control"))
		}
	}

	cr := httptest.NewRecorder()
	cc, _ := gin.CreateTestContext(cr)
	cc.Params = gin.Params{{Key: "filename", Value: `unsafe\\name.jpg`}}
	ch(cc)
	require.Equal(t, http.StatusNotFound, cr.Code)

	tr := httptest.NewRecorder()
	tcx, _ := gin.CreateTestContext(tr)
	tcx.Params = gin.Params{{Key: "jobId", Value: `unsafe\\job`}, {Key: "filename", Value: "image.jpg"}}
	th(tcx)
	require.Equal(t, http.StatusNotFound, tr.Code)

	dir := filepath.Join("root", "posters")
	require.True(t, pathWithinDir(dir, filepath.Join(dir, "image.jpg")))
	require.False(t, pathWithinDir(dir, filepath.Join("root", "outside.jpg")))
	p, ok := resolvePosterPath(dir, "job", "image.jpg")
	require.True(t, ok)
	require.Equal(t, filepath.Join(dir, "job", "image.jpg"), p)
	_, ok = resolvePosterPath(dir, "..", "image.jpg")
	require.False(t, ok)
}

type mockJobStoreForTemp struct {
	worker.JobStoreInterface
	getJobFn func(string) (*worker.BatchJobStatus, bool)
}

func (m *mockJobStoreForTemp) GetJob(id string) (*worker.BatchJobStatus, bool) { return m.getJobFn(id) }

func TestServeTempPoster_JobStoreTempDirAndRegisterRoutes(t *testing.T) {
	jobTempDir := t.TempDir()
	jobID := "job-with-tempdir"
	require.NoError(t, os.MkdirAll(filepath.Join(jobTempDir, "posters", jobID), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(jobTempDir, "posters", jobID, "poster.jpg"), []byte("jpeg"), 0o644))
	deps := &core.APIDeps{JobStore: &mockJobStoreForTemp{getJobFn: func(id string) (*worker.BatchJobStatus, bool) {
		if id == jobID {
			return &worker.BatchJobStatus{TempDir: jobTempDir}, true
		}
		return nil, false
	}}}
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = t.TempDir()
	testkit.GetTestRuntime(deps).SetConfig(cfg)
	assert.Equal(t, http.StatusOK, doTempReq(http.MethodGet, "/temp/posters/:jobId/:filename", "/temp/posters/"+jobID+"/poster.jpg", serveTempPoster(testkit.GetTestRuntime(deps))).Code)
	assert.NotPanics(t, func() { RegisterRoutes(gin.New().Group("/api/v1"), testkit.GetTestRuntime(&core.APIDeps{})) })
}

func TestServeTempImage_BasicAndPersistFailedHEAD(t *testing.T) {
	t.Cleanup(ssrf.SetLookupIPForTest(lookupPublicIP))
	for _, tc := range []struct {
		name, rawURL   string
		upstream, want int
	}{
		{"valid proxy", "", http.StatusOK, http.StatusOK},
		{"upstream non-200", "", http.StatusForbidden, http.StatusBadGateway},
		{"invalid URL", "not-a-url", http.StatusOK, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "https://configured.example.com/", r.Header.Get("Referer"))
				assert.NotEmpty(t, r.Header.Get("User-Agent"))
				w.Header().Set("Content-Type", "image/jpeg")
				w.WriteHeader(tc.upstream)
				_, _ = w.Write(jpegBytes("fake-image"))
			}))
			defer srv.Close()
			cfg := config.DefaultConfig(nil, nil)
			cfg.System.ImageCacheEnabled = false
			cfg.Scrapers.Referer = "https://configured.example.com/"
			deps := &core.APIDeps{}
			rt := core.NewAPIRuntime(deps)
			rt.SetConfig(cfg)
			testkit.SetTestRuntime(deps, rt)
			target := tc.rawURL
			if target == "" {
				target = srv.URL + "/img.jpg"
			}
			w := reqImage(deps, target)
			assert.Equal(t, tc.want, w.Code)
			if tc.want == http.StatusOK {
				assert.Equal(t, "image/jpeg", w.Header().Get("Content-Type"))
				assert.Equal(t, jpegStr("fake-image"), w.Body.String())
			}
		})
	}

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
	cfg.System.TempDir, cfg.System.ImageCacheEnabled, cfg.System.ImageCacheTTLHours = t.TempDir(), true, 24
	cfg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: proxyURL}}}
	deps := &core.APIDeps{CoreDeps: &commandutil.CoreDeps{}, Fs: afero.NewReadOnlyFs(afero.NewMemMapFs())}
	deps.CoreDeps.SetConfig(cfg)
	rt := core.NewAPIRuntime(deps)
	t.Cleanup(rt.Shutdown)
	rt.InitAPIConfig()
	r := gin.New()
	r.HEAD("/temp/image", serveTempImage(rt))
	r.GET("/temp/image", serveTempImage(rt))
	target := "/temp/image?url=" + url.QueryEscape("http://localhost/persist-failed-head.jpg")
	headW, getW := httptest.NewRecorder(), httptest.NewRecorder()
	r.ServeHTTP(headW, httptest.NewRequest(http.MethodHead, target, nil))
	require.Equal(t, http.StatusOK, headW.Code)
	assert.Empty(t, headW.Body.Bytes())
	assert.Equal(t, "image/jpeg", headW.Header().Get("Content-Type"))
	assert.Equal(t, imageProxyCSP, headW.Header().Get("Content-Security-Policy"))
	assert.NotEmpty(t, headW.Header().Get(assetidentity.FingerprintHeader))
	r.ServeHTTP(getW, httptest.NewRequest(http.MethodGet, target, nil))
	require.Equal(t, http.StatusOK, getW.Code)
	assert.Equal(t, imgData, getW.Body.Bytes())
}

type readFailFile struct{ afero.File }

func (*readFailFile) Read([]byte) (int, error) { return 0, errors.New("read failed") }

type openHookFs struct {
	afero.Fs
	match     func(string) bool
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

func seedCacheEntry(t *testing.T, fs afero.Fs, tempDir, rawURL, content string, ageHours int) string {
	t.Helper()
	shardDir, hash := pathFor(tempDir, rawURL)
	require.NoError(t, fs.MkdirAll(shardDir, 0o755))
	entry := filepath.Join(shardDir, hash+".jpg")
	require.NoError(t, afero.WriteFile(fs, entry, []byte(content), 0o644))
	if ageHours > 0 {
		old := time.Now().Add(-time.Duration(ageHours) * time.Hour)
		require.NoError(t, fs.Chtimes(entry, old, old))
	}
	return entry
}

func isTmpCacheFile(name string) bool { return filepath.Base(filepath.Dir(name)) == ".tmp" }

func TestServeTempImage_HandlerBranches(t *testing.T) {
	t.Cleanup(ssrf.SetLookupIPForTest(lookupPublicIP))
	srv := testUpstream(t, "image/jpeg", jpegBytes("temp-body"))
	t.Cleanup(srv.Close)

	mem := afero.NewMemMapFs()
	deps := newTempDeps(t, mem, true, 1, 0, "")
	td := testkit.GetTestRuntime(deps).GetAPIConfig().TempConfig().TempDir
	entry := seedCacheEntry(t, mem, td, "http://93.184.216.34/fresh.jpg", "cached", 0)
	deps.Fs = &openHookFs{Fs: mem, match: func(n string) bool { return n == entry }, mode: "readfail"}
	assert.Equal(t, http.StatusBadGateway, reqImage(deps, "http://93.184.216.34/fresh.jpg").Code)

	assert.Equal(t, http.StatusBadGateway, reqImage(newTempDeps(t, &openHookFs{Fs: afero.NewMemMapFs(), mode: "readfail", match: func(n string) bool { return strings.HasSuffix(n, ".jpg") && !strings.Contains(n, "/.tmp/") }}, true, 1, 0, ""), srv.URL+"/img.jpg").Code)

	renDeps := newTempDeps(t, &renameAlwaysFailFs{Fs: afero.NewMemMapFs()}, true, 1, 0, "")
	w := reqImage(renDeps, srv.URL+"/img.jpg")
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, jpegStr("temp-body"), w.Body.String())
	assert.Equal(t, "private, max-age=300", w.Header().Get("Cache-Control"))

	hookRen := &renameAlwaysFailFs{Fs: &openHookFs{Fs: afero.NewMemMapFs(), mode: "error", failAfter: 1, match: isTmpCacheFile}}
	w = reqImage(newTempDeps(t, hookRen, true, 1, 0, ""), srv.URL+"/img.jpg")
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, jpegStr("temp-body"), w.Body.String())

	t.Run("stale entry open/copy failure", func(t *testing.T) {
		t.Cleanup(ssrf.SetLookupIPForTest(nil))
		for _, mode := range []string{"error", "readfail"} {
			m := afero.NewMemMapFs()
			d := newTempDeps(t, &openHookFs{Fs: m, mode: mode, match: func(n string) bool { return strings.HasSuffix(n, ".jpg") }}, true, 1, 0, "")
			seedCacheEntry(t, m, testkit.GetTestRuntime(d).GetAPIConfig().TempConfig().TempDir, "http://127.0.0.1:9/stale.jpg", "stale", 2)
			assert.Equal(t, http.StatusForbidden, reqImage(d, "http://127.0.0.1:9/stale.jpg").Code)
		}
		assert.Equal(t, http.StatusForbidden, reqImage(newTempDeps(t, afero.NewMemMapFs(), true, 1, 0, ""), "http://localhost/blocked.jpg").Code)
	})

	assert.Equal(t, http.StatusBadRequest, reqImage(newTempDeps(t, afero.NewMemMapFs(), true, 168, 0, ""), "").Code)
	w = reqImage(newTempDeps(t, afero.NewMemMapFs(), true, 168, 0, ""), srv.URL+"/hit.jpg")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "private, max-age=86400", w.Header().Get("Cache-Control"))
	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))

	errOpen := reqImage(newTempDeps(t, &openHookFs{Fs: afero.NewMemMapFs(), mode: "error", match: func(n string) bool { return filepath.Ext(n) == ".jpg" }}, true, 168, 0, ""), srv.URL+"/err.jpg")
	assert.Equal(t, http.StatusBadGateway, errOpen.Code)
	assert.Contains(t, errOpen.Body.String(), "failed to open")
}

func TestServeTempImage_CoalescingAndOverQuota(t *testing.T) {
	t.Cleanup(ssrf.SetLookupIPForTest(lookupPublicIP))
	var hits int32
	slow := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		time.Sleep(120 * time.Millisecond)
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegBytes("shared-body"))
	}))
	t.Cleanup(slow.Close)
	deps := newTempDeps(t, &mkdirSuffixFailFs{Fs: afero.NewMemMapFs(), suffix: ".tmp"}, true, 1, 0, "")
	h := serveTempImage(testkit.GetTestRuntime(deps))
	var wg sync.WaitGroup
	results := make([]*httptest.ResponseRecorder, 5)
	for i := range results {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx] = doTempReq(http.MethodGet, "/temp/image", "/temp/image?url="+url.QueryEscape(slow.URL+"/img.jpg"), h)
		}(i)
	}
	wg.Wait()
	assert.Equal(t, int32(1), atomic.LoadInt32(&hits))
	for _, w := range results {
		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, jpegStr("shared-body"), w.Body.String())
	}

	var refetchHits int32
	once := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if atomic.AddInt32(&refetchHits, 1) == 1 {
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(jpegBytes("once"))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(once.Close)
	w := reqImage(newTempDeps(t, &openHookFs{Fs: afero.NewMemMapFs(), mode: "error", match: isTmpCacheFile}, true, 1, 0, ""), once.URL+"/img.jpg")
	assert.Equal(t, http.StatusBadGateway, w.Code)
	assert.Equal(t, int32(2), atomic.LoadInt32(&refetchHits))

	payload := append([]byte(testJpegMagic), make([]byte, 1_200_000)...)
	big := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(120 * time.Millisecond)
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(payload)
	}))
	t.Cleanup(big.Close)
	qDeps := newTempDeps(t, afero.NewMemMapFs(), true, 24, 1, "")
	qh := serveTempImage(testkit.GetTestRuntime(qDeps))
	qRes := make([]*httptest.ResponseRecorder, 3)
	for i := range qRes {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			qRes[idx] = doTempReq(http.MethodGet, "/temp/image", "/temp/image?url="+url.QueryEscape(big.URL+"/big.jpg"), qh)
		}(i)
	}
	wg.Wait()
	for _, r := range qRes {
		require.Equal(t, http.StatusOK, r.Code)
		assert.Equal(t, len(payload), r.Body.Len())
	}
}

func TestServeTempImageUncached_AndRedactURL(t *testing.T) {
	t.Cleanup(ssrf.SetLookupIPForTest(lookupPublicIP))
	for _, tc := range []struct{ in, want string }{
		{"https://user:pass@cdn.example.com/img.jpg?sig=abc123&exp=9", "https://cdn.example.com/img.jpg"},
		{"https://cdn.example.com/img.jpg", "https://cdn.example.com/img.jpg"},
		{"https://cdn.example.com/img.jpg?sig=x#frag", "https://cdn.example.com/img.jpg#frag"},
		{"://nope", "<invalid-url>"},
	} {
		got := redactImageURL(tc.in)
		assert.Equal(t, tc.want, got)
		assert.NotContains(t, got, "sig=")
		assert.NotContains(t, got, "user:pass")
	}

	w := httptest.NewRecorder()
	serveTempImageUncached(newGinCtx(w), &core.TempNarrowConfig{}, "http://exa mple.invalid/x.jpg", "http://93.184.216.34/x.jpg")
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "failed to create request")

	dead := testUpstream(t, "image/jpeg", jpegBytes("x"))
	deadURL := dead.URL + "/gone.jpg"
	dead.Close()
	w = httptest.NewRecorder()
	serveTempImageUncached(newGinCtx(w), &core.TempNarrowConfig{}, deadURL, deadURL)
	assert.Equal(t, http.StatusBadGateway, w.Code)
	assert.Contains(t, w.Body.String(), "failed to fetch image")

	noCT := testUpstream(t, "", jpegBytes("abc"))
	t.Cleanup(noCT.Close)
	w = httptest.NewRecorder()
	serveTempImageUncached(newGinCtx(w), &core.TempNarrowConfig{}, noCT.URL+"/x", noCT.URL+"/x")
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, defaultContentType, w.Header().Get("Content-Type"))
	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))

	trunc := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(trunc.Close)
	w = httptest.NewRecorder()
	serveTempImageUncached(newGinCtx(w), &core.TempNarrowConfig{}, trunc.URL+"/t.jpg", trunc.URL+"/t.jpg")
	assert.Equal(t, http.StatusBadGateway, w.Code)

	oversized := make([]byte, maxImageProxyResponseSize+1)
	copy(oversized, jpegBytes("big"))
	for _, tc := range []struct {
		name, ct string
		body     []byte
		code     int
	}{
		{"html", "text/html; charset=utf-8", []byte("<html><script>alert(1)</script></html>"), http.StatusBadGateway},
		{"svg", "image/svg+xml", []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`), http.StatusBadGateway},
		{"spoofed jpeg", "image/jpeg", []byte("<html><script>alert(1)</script></html>"), http.StatusBadGateway},
		{"empty body", "image/jpeg", nil, http.StatusBadGateway},
		{"oversized", "image/jpeg", oversized, http.StatusBadGateway},
		{"valid raster", "image/jpeg", jpegBytes("ok"), http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testUpstream(t, tc.ct, tc.body)
			t.Cleanup(s.Close)
			rw := httptest.NewRecorder()
			serveTempImageUncached(newGinCtx(rw), &core.TempNarrowConfig{}, s.URL+"/x", s.URL+"/x")
			assert.Equal(t, tc.code, rw.Code)
			if tc.code == http.StatusOK {
				assert.Equal(t, "default-src 'none'; sandbox", rw.Header().Get("Content-Security-Policy"))
				assert.Equal(t, "nosniff", rw.Header().Get("X-Content-Type-Options"))
			} else {
				assert.NotContains(t, rw.Body.String(), "<script>")
				assert.NotContains(t, rw.Body.String(), "<svg")
			}
		})
	}

	t.Cleanup(ssrf.SetLookupIPForTest(lookupOffline))
	assert.Equal(t, http.StatusForbidden, reqImage(newTempDeps(t, afero.NewMemMapFs(), true, 168, 0, ""), "http://nonexistent.invalid/img.jpg").Code)
}

type writeBodyErrorWriter struct {
	header http.Header
	status int
}

func (w *writeBodyErrorWriter) Header() http.Header     { return w.header }
func (w *writeBodyErrorWriter) WriteHeader(s int)       { w.status = s }
func (*writeBodyErrorWriter) Write([]byte) (int, error) { return 0, errors.New("writer failed") }

func TestWriteImageBodyWriterFailureAborts(t *testing.T) {
	writer := &writeBodyErrorWriter{header: make(http.Header)}
	c, _ := gin.CreateTestContext(writer)
	c.Request = httptest.NewRequest(http.MethodGet, "/temp/image", nil)
	writeImageBody(c, []byte("body"))
	assert.True(t, c.IsAborted())
	assert.Equal(t, http.StatusOK, writer.status)
}
