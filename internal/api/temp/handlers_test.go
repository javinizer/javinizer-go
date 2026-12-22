package temp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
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
	"github.com/javinizer/javinizer-go/internal/assetidentity"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/ssrf"
	"github.com/javinizer/javinizer-go/internal/testutil/ssrffixture"
	"github.com/javinizer/javinizer-go/internal/worker"
)

const (
	testJpegMagic  = "\xff\xd8\xff\xe0"
	testPngMagic   = "\x89PNG\r\n\x1a\n"
	testWebpHeader = "RIFF\x00\x00\x00\x00WEBP"
	testAvifHeader = "\x00\x00\x00\x1cftypavif"
)

func jpegBytes(s string) []byte { return append([]byte(testJpegMagic), s...) }
func jpegStr(s string) string   { return testJpegMagic + s }
func pngBytes(s string) []byte  { return append([]byte(testPngMagic), s...) }
func webpBytes(s string) []byte { return append([]byte(testWebpHeader), s...) }
func avifBytes(s string) []byte { return append([]byte(testAvifHeader), s...) }

func lookupPublicIP(string) ([]net.IP, error) { return []net.IP{net.ParseIP("8.8.8.8")}, nil }
func lookupOffline(string) ([]net.IP, error) {
	return nil, fmt.Errorf("DNS resolution failed (offline)")
}
func lookupRemoteOrLiteral(remote string) func(string) ([]net.IP, error) {
	return func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		return []net.IP{net.ParseIP(remote)}, nil
	}
}

func newTempDeps(t *testing.T, fs afero.Fs, enabled bool, ttlHours, maxMB int, tempDir string) *core.APIDeps {
	t.Helper()
	if tempDir == "" {
		tempDir = t.TempDir()
	}
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.ImageCacheEnabled, cfg.System.ImageCacheTTLHours, cfg.System.TempDir = enabled, ttlHours, tempDir
	if maxMB > 0 {
		cfg.System.ImageCacheMaxSizeMB = maxMB
	}
	deps := &core.APIDeps{Fs: fs}
	rt := core.NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	testkit.SetTestRuntime(deps, rt)
	return deps
}

func newProxyRT(t *testing.T, fs afero.Fs, cacheEnabled bool, cfgMut func(*config.Config), reg *scraperutil.ScraperRegistry) *core.APIRuntime {
	t.Helper()
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir, cfg.System.ImageCacheEnabled, cfg.System.ImageCacheTTLHours = t.TempDir(), cacheEnabled, 24
	if cfgMut != nil {
		cfgMut(cfg)
	}
	deps := &core.APIDeps{CoreDeps: &commandutil.CoreDeps{ScraperRegistry: reg}, Fs: fs}
	deps.CoreDeps.SetConfig(cfg)
	rt := core.NewAPIRuntime(deps)
	t.Cleanup(rt.Shutdown)
	rt.InitAPIConfig()
	return rt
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

func newGinCtx(w http.ResponseWriter) *gin.Context {
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/temp/image", nil)
	return c
}

func testUpstream(t *testing.T, ct string, body []byte) *httptest.Server {
	s := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(s.Close)
	return s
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

func tempDirOf(deps *core.APIDeps) string {
	return testkit.GetTestRuntime(deps).GetAPIConfig().TempConfig().TempDir
}

func expireEntry(t *testing.T, fs afero.Fs, tempDir, imgURL string) {
	t.Helper()
	shardDir, hash := pathFor(tempDir, imgURL)
	p, _, found := resolveEntry(fs, shardDir, hash)
	require.True(t, found)
	old := time.Now().Add(-200 * time.Hour)
	require.NoError(t, fs.Chtimes(p, old, old))
}

func isTmpCacheFile(name string) bool { return filepath.Base(filepath.Dir(name)) == ".tmp" }

type readFailFile struct{ afero.File }

func (*readFailFile) Read([]byte) (int, error) { return 0, errors.New("read failed") }

type writeFailFile struct {
	afero.File
	written, failAt int
}

func (w *writeFailFile) Write(p []byte) (int, error) {
	if w.written >= w.failAt {
		return 0, errors.New("disk full")
	}
	n, err := w.File.Write(p)
	w.written += n
	return n, err
}

type hookFs struct {
	afero.Fs
	openFn      func(string) (afero.File, error)
	mkdirErr    error
	mkdirSuffix string
	createErr   error
	statErr     error
	renameErrs  []error
	renameAll   error
	renameCalls int
	writeFailAt *int
	openMatch   func(string) bool
	openMode    string
	failAfter   int32
	opens       int32
}

func (f *hookFs) Open(name string) (afero.File, error) {
	if f.openFn != nil {
		return f.openFn(name)
	}
	if f.openMatch != nil && f.openMatch(name) && atomic.AddInt32(&f.opens, 1) > f.failAfter {
		if f.openMode == "error" {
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
func (f *hookFs) MkdirAll(path string, perm os.FileMode) error {
	if f.mkdirSuffix != "" && filepath.Base(path) == f.mkdirSuffix {
		return errors.New("mkdir denied")
	}
	if f.mkdirErr != nil {
		return f.mkdirErr
	}
	return f.Fs.MkdirAll(path, perm)
}
func (f *hookFs) Create(name string) (afero.File, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	file, err := f.Fs.Create(name)
	if err == nil && f.writeFailAt != nil {
		return &writeFailFile{File: file, failAt: *f.writeFailAt}, nil
	}
	return file, err
}
func (f *hookFs) Stat(name string) (os.FileInfo, error) {
	if f.statErr != nil {
		return nil, f.statErr
	}
	return f.Fs.Stat(name)
}
func (f *hookFs) Rename(oldname, newname string) error {
	if f.renameAll != nil {
		return f.renameAll
	}
	i := f.renameCalls
	f.renameCalls++
	if i < len(f.renameErrs) && f.renameErrs[i] != nil {
		return f.renameErrs[i]
	}
	return f.Fs.Rename(oldname, newname)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type errReadBody struct{}

func (errReadBody) Read([]byte) (int, error) { return 0, errors.New("stream reset") }
func (errReadBody) Close() error             { return nil }

func fakeResp(req *http.Request, ct string, body []byte) *http.Response {
	h := make(http.Header)
	if ct != "" {
		h.Set("Content-Type", ct)
	}
	return &http.Response{Status: "200 OK", StatusCode: 200, Header: h, Body: io.NopCloser(bytes.NewReader(body)), Request: req}
}

type mockJobStoreForTemp struct {
	worker.JobStoreInterface
	getJobFn func(string) (*worker.BatchJobStatus, bool)
}

func (m *mockJobStoreForTemp) GetJob(id string) (*worker.BatchJobStatus, bool) { return m.getJobFn(id) }

type writeBodyErrorWriter struct {
	header http.Header
	status int
}

func (w *writeBodyErrorWriter) Header() http.Header     { return w.header }
func (w *writeBodyErrorWriter) WriteHeader(s int)       { w.status = s }
func (*writeBodyErrorWriter) Write([]byte) (int, error) { return 0, errors.New("writer failed") }

type dmmProxyTestScraper struct{ settings models.ScraperSettings }

func (*dmmProxyTestScraper) Name() string                      { return "dmm" }
func (*dmmProxyTestScraper) IsEnabled() bool                   { return true }
func (s *dmmProxyTestScraper) Config() *models.ScraperSettings { return &s.settings }
func (*dmmProxyTestScraper) Close() error                      { return nil }
func (*dmmProxyTestScraper) Search(context.Context, string) (*models.ScraperResult, error) {
	return nil, nil
}
func (*dmmProxyTestScraper) GetURL(context.Context, string) (string, error) { return "", nil }
func (s *dmmProxyTestScraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	return scraperutil.ResolveDownloadProxyForHost(host, &s.settings, "dmm.co.jp", "dmm.com", "localhost")
}

type socksReader struct {
	c   net.Conn
	err error
}

func (s *socksReader) read(n int) []byte {
	if s.err != nil {
		return nil
	}
	b := make([]byte, n)
	_, s.err = io.ReadFull(s.c, b)
	return b
}

func startMockSOCKS5ImageProxy(t *testing.T, imgData []byte) (string, *atomic.Int32, *sync.Mutex, *[]string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	var hits atomic.Int32
	var mu sync.Mutex
	var targets []string
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				sr := &socksReader{c: c}
				hdr := sr.read(2)
				if sr.err != nil {
					return
				}
				if sr.read(int(hdr[1])); sr.err != nil {
					return
				}
				if _, err := c.Write([]byte{0x05, 0x00}); err != nil {
					return
				}
				reqHdr := sr.read(4)
				if sr.err != nil {
					return
				}
				var host string
				switch reqHdr[3] {
				case 0x01:
					host = net.IP(sr.read(4)).String()
				case 0x03:
					l := sr.read(1)
					if sr.err != nil {
						return
					}
					host = string(sr.read(int(l[0])))
				default:
					return
				}
				portBuf := sr.read(2)
				if sr.err != nil {
					return
				}
				mu.Lock()
				targets = append(targets, fmt.Sprintf("%s:%d", host, binary.BigEndian.Uint16(portBuf)))
				mu.Unlock()
				if _, err := c.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0}); err != nil {
					return
				}
				if _, err := http.ReadRequest(bufio.NewReader(c)); err != nil {
					return
				}
				hits.Add(1)
				_, _ = fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\nConnection: close\r\n\r\n", len(imgData))
				_, _ = c.Write(imgData)
			}(conn)
		}
	}()
	return "socks5://" + ln.Addr().String(), &hits, &mu, &targets
}

func TestServeTempAndCroppedPosters(t *testing.T) {
	tempDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(tempDir, "posters", "test-job-id"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(tempDir, "posters", "test-job-id", "test-poster.jpg"), []byte("fake"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(tempDir, "sensitive.jpg"), []byte("secret"), 0o644))
	th := serveTempPoster(testkit.GetTestRuntime(newTempDeps(t, nil, false, 0, 0, tempDir)))
	for _, tc := range []struct {
		p string
		c int
	}{
		{"/temp/posters/test-job-id/test-poster.jpg", 200}, {"/temp/posters/../../../etc/passwd", 404},
		{"/temp/posters/test-job-id/../../../etc/passwd", 404}, {"/temp/posters/test-job-id/test.png", 404},
		{"/temp/posters/test-job-id/nonexistent.jpg", 404}, {"/temp/posters/job/id/test.jpg", 404},
		{"/temp/posters/test-job-id/test\\poster.jpg", 404}, {"/temp/posters/test-job-id/../sensitive.jpg", 404},
	} {
		assert.Equal(t, tc.c, doTempReq("GET", "/temp/posters/:jobId/:filename", tc.p, th).Code, tc.p)
	}

	t.Chdir(t.TempDir())
	require.NoError(t, os.MkdirAll(filepath.Join("data", "posters"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join("data", "posters", "test-cropped.jpg"), []byte("fake"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join("data", "sensitive.jpg"), []byte("secret"), 0o644))
	ch := serveCroppedPoster()
	for _, tc := range []struct {
		n string
		c int
	}{
		{"test-cropped.jpg", 200}, {"../../../etc/passwd", 404}, {"test.png", 404}, {"nonexistent.JPG", 404},
		{"nonexistent.jpg", 404}, {"testfile", 404}, {"subdir/test.jpg", 404}, {"../sensitive.jpg", 404},
	} {
		w := doTempReq("GET", "/posters/:filename", "/posters/"+tc.n, ch)
		assert.Equal(t, tc.c, w.Code, tc.n)
		if tc.c == 200 {
			assert.Equal(t, "public, max-age=86400", w.Header().Get("Cache-Control"))
		}
	}
	for _, tc := range []struct {
		h      gin.HandlerFunc
		params gin.Params
	}{
		{ch, gin.Params{{Key: "filename", Value: `unsafe\\name.jpg`}}},
		{th, gin.Params{{Key: "jobId", Value: `unsafe\\job`}, {Key: "filename", Value: "image.jpg"}}},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Params = tc.params
		tc.h(c)
		require.Equal(t, 404, w.Code)
	}
	dir := filepath.Join("root", "posters")
	assert.True(t, pathWithinDir(dir, filepath.Join(dir, "image.jpg")))
	assert.False(t, pathWithinDir(dir, filepath.Join("root", "outside.jpg")))
	p, ok := resolvePosterPath(dir, "job", "image.jpg")
	require.True(t, ok)
	assert.Equal(t, filepath.Join(dir, "job", "image.jpg"), p)
	_, ok = resolvePosterPath(dir, "..", "image.jpg")
	assert.False(t, ok)
}

func TestServeTempPoster_JobStoreTempDirAndRegisterRoutes(t *testing.T) {
	jobTempDir, jobID := t.TempDir(), "job-with-tempdir"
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
	assert.Equal(t, 200, doTempReq("GET", "/temp/posters/:jobId/:filename", "/temp/posters/"+jobID+"/poster.jpg", serveTempPoster(testkit.GetTestRuntime(deps))).Code)
	assert.NotPanics(t, func() { RegisterRoutes(gin.New().Group("/api/v1"), testkit.GetTestRuntime(&core.APIDeps{})) })
}

func TestServeTempImage_BasicAndPersistFailedHEAD(t *testing.T) {
	t.Cleanup(ssrf.SetLookupIPForTest(lookupPublicIP))
	for _, tc := range []struct {
		name, rawURL   string
		upstream, want int
	}{
		{"valid proxy", "", 200, 200}, {"upstream non-200", "", 403, 502}, {"invalid URL", "not-a-url", 200, 400},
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
			cfg.System.ImageCacheEnabled, cfg.Scrapers.Referer = false, "https://configured.example.com/"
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
			if tc.want == 200 {
				assert.Equal(t, "image/jpeg", w.Header().Get("Content-Type"))
				assert.Equal(t, jpegStr("fake-image"), w.Body.String())
			}
		})
	}
	t.Setenv(ssrf.ProxyTrustedCIDRsEnv, "127.0.0.1/32")
	t.Cleanup(ssrf.SetLookupIPForTest(lookupRemoteOrLiteral("93.184.216.34")))
	imgData := jpegBytes("persist-failed-head-test")
	proxyURL, _, _, _ := startMockSOCKS5ImageProxy(t, imgData)
	rt := newProxyRT(t, afero.NewReadOnlyFs(afero.NewMemMapFs()), true, func(cfg *config.Config) {
		cfg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: proxyURL}}}
	}, nil)
	r := gin.New()
	r.HEAD("/temp/image", serveTempImage(rt))
	r.GET("/temp/image", serveTempImage(rt))
	target := "/temp/image?url=" + url.QueryEscape("http://localhost/persist-failed-head.jpg")
	headW, getW := httptest.NewRecorder(), httptest.NewRecorder()
	r.ServeHTTP(headW, httptest.NewRequest("HEAD", target, nil))
	require.Equal(t, 200, headW.Code)
	assert.Empty(t, headW.Body.Bytes())
	assert.Equal(t, "image/jpeg", headW.Header().Get("Content-Type"))
	assert.Equal(t, imageProxyCSP, headW.Header().Get("Content-Security-Policy"))
	assert.NotEmpty(t, headW.Header().Get(assetidentity.FingerprintHeader))
	r.ServeHTTP(getW, httptest.NewRequest("GET", target, nil))
	require.Equal(t, 200, getW.Code)
	assert.Equal(t, imgData, getW.Body.Bytes())
}

func TestServeTempImage_HandlerBranches(t *testing.T) {
	t.Cleanup(ssrf.SetLookupIPForTest(lookupPublicIP))
	srv := testUpstream(t, "image/jpeg", jpegBytes("temp-body"))
	mem := afero.NewMemMapFs()
	deps := newTempDeps(t, mem, true, 1, 0, "")
	entry := seedCacheEntry(t, mem, tempDirOf(deps), "http://93.184.216.34/fresh.jpg", "cached", 0)
	deps.Fs = &hookFs{Fs: mem, openMatch: func(n string) bool { return n == entry }, openMode: "readfail"}
	assert.Equal(t, 502, reqImage(deps, "http://93.184.216.34/fresh.jpg").Code)
	assert.Equal(t, 502, reqImage(newTempDeps(t, &hookFs{Fs: afero.NewMemMapFs(), openMode: "readfail", openMatch: func(n string) bool { return strings.HasSuffix(n, ".jpg") && !strings.Contains(n, "/.tmp/") }}, true, 1, 0, ""), srv.URL+"/img.jpg").Code)

	for _, fs := range []afero.Fs{
		&hookFs{Fs: afero.NewMemMapFs(), renameAll: errors.New("cross-device link")},
		&hookFs{Fs: &hookFs{Fs: afero.NewMemMapFs(), openMode: "error", failAfter: 1, openMatch: isTmpCacheFile}, renameAll: errors.New("cross-device link")},
	} {
		w := reqImage(newTempDeps(t, fs, true, 1, 0, ""), srv.URL+"/img.jpg")
		assert.Equal(t, 200, w.Code)
		assert.Equal(t, jpegStr("temp-body"), w.Body.String())
	}

	t.Run("stale entry open/copy failure", func(t *testing.T) {
		t.Cleanup(ssrf.SetLookupIPForTest(nil))
		for _, mode := range []string{"error", "readfail"} {
			m := afero.NewMemMapFs()
			d := newTempDeps(t, &hookFs{Fs: m, openMode: mode, openMatch: func(n string) bool { return strings.HasSuffix(n, ".jpg") }}, true, 1, 0, "")
			seedCacheEntry(t, m, tempDirOf(d), "http://127.0.0.1:9/stale.jpg", "stale", 2)
			assert.Equal(t, 403, reqImage(d, "http://127.0.0.1:9/stale.jpg").Code)
		}
		assert.Equal(t, 403, reqImage(newTempDeps(t, afero.NewMemMapFs(), true, 1, 0, ""), "http://localhost/blocked.jpg").Code)
	})

	assert.Equal(t, 400, reqImage(newTempDeps(t, afero.NewMemMapFs(), true, 168, 0, ""), "").Code)
	w := reqImage(newTempDeps(t, afero.NewMemMapFs(), true, 168, 0, ""), srv.URL+"/hit.jpg")
	require.Equal(t, 200, w.Code)
	assert.Equal(t, "private, max-age=86400", w.Header().Get("Cache-Control"))
	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	errOpen := reqImage(newTempDeps(t, &hookFs{Fs: afero.NewMemMapFs(), openMode: "error", openMatch: func(n string) bool { return filepath.Ext(n) == ".jpg" }}, true, 168, 0, ""), srv.URL+"/err.jpg")
	assert.Equal(t, 502, errOpen.Code)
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
	h := serveTempImage(testkit.GetTestRuntime(newTempDeps(t, &hookFs{Fs: afero.NewMemMapFs(), mkdirSuffix: ".tmp"}, true, 1, 0, "")))
	var wg sync.WaitGroup
	results := make([]*httptest.ResponseRecorder, 5)
	for i := range results {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx] = doTempReq("GET", "/temp/image", "/temp/image?url="+url.QueryEscape(slow.URL+"/img.jpg"), h)
		}(i)
	}
	wg.Wait()
	assert.Equal(t, int32(1), atomic.LoadInt32(&hits))
	for _, w := range results {
		require.Equal(t, 200, w.Code)
		assert.Equal(t, jpegStr("shared-body"), w.Body.String())
	}

	var refetchHits int32
	once := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if atomic.AddInt32(&refetchHits, 1) == 1 {
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(jpegBytes("once"))
			return
		}
		w.WriteHeader(500)
	}))
	t.Cleanup(once.Close)
	assert.Equal(t, 502, reqImage(newTempDeps(t, &hookFs{Fs: afero.NewMemMapFs(), openMode: "error", openMatch: isTmpCacheFile}, true, 1, 0, ""), once.URL+"/img.jpg").Code)
	assert.Equal(t, int32(2), atomic.LoadInt32(&refetchHits))

	payload := append([]byte(testJpegMagic), make([]byte, 1_200_000)...)
	big := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(120 * time.Millisecond)
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(payload)
	}))
	t.Cleanup(big.Close)
	qh := serveTempImage(testkit.GetTestRuntime(newTempDeps(t, afero.NewMemMapFs(), true, 24, 1, "")))
	qRes := make([]*httptest.ResponseRecorder, 3)
	for i := range qRes {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			qRes[idx] = doTempReq("GET", "/temp/image", "/temp/image?url="+url.QueryEscape(big.URL+"/big.jpg"), qh)
		}(i)
	}
	wg.Wait()
	for _, r := range qRes {
		require.Equal(t, 200, r.Code)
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
	assert.Equal(t, 400, w.Code)
	assert.Contains(t, w.Body.String(), "failed to create request")

	dead := testUpstream(t, "image/jpeg", jpegBytes("x"))
	deadURL := dead.URL + "/gone.jpg"
	dead.Close()
	w = httptest.NewRecorder()
	serveTempImageUncached(newGinCtx(w), &core.TempNarrowConfig{}, deadURL, deadURL)
	assert.Equal(t, 502, w.Code)
	assert.Contains(t, w.Body.String(), "failed to fetch image")

	noCT := testUpstream(t, "", jpegBytes("abc"))
	w = httptest.NewRecorder()
	serveTempImageUncached(newGinCtx(w), &core.TempNarrowConfig{}, noCT.URL+"/x", noCT.URL+"/x")
	assert.Equal(t, 200, w.Code)
	assert.Equal(t, defaultContentType, w.Header().Get("Content-Type"))
	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))

	trunc := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(200)
	}))
	t.Cleanup(trunc.Close)
	w = httptest.NewRecorder()
	serveTempImageUncached(newGinCtx(w), &core.TempNarrowConfig{}, trunc.URL+"/t.jpg", trunc.URL+"/t.jpg")
	assert.Equal(t, 502, w.Code)

	oversized := make([]byte, maxImageProxyResponseSize+1)
	copy(oversized, jpegBytes("big"))
	for _, tc := range []struct {
		name, ct string
		body     []byte
		code     int
	}{
		{"html", "text/html; charset=utf-8", []byte("<html><script>alert(1)</script></html>"), 502},
		{"svg", "image/svg+xml", []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`), 502},
		{"spoofed jpeg", "image/jpeg", []byte("<html><script>alert(1)</script></html>"), 502},
		{"empty", "image/jpeg", nil, 502},
		{"oversized", "image/jpeg", oversized, 502},
		{"valid raster", "image/jpeg", jpegBytes("ok"), 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testUpstream(t, tc.ct, tc.body)
			rw := httptest.NewRecorder()
			serveTempImageUncached(newGinCtx(rw), &core.TempNarrowConfig{}, s.URL+"/x", s.URL+"/x")
			assert.Equal(t, tc.code, rw.Code)
			if tc.code == 200 {
				assert.Equal(t, "default-src 'none'; sandbox", rw.Header().Get("Content-Security-Policy"))
				assert.Equal(t, "nosniff", rw.Header().Get("X-Content-Type-Options"))
			} else {
				assert.NotContains(t, rw.Body.String(), "<script>")
				assert.NotContains(t, rw.Body.String(), "<svg")
			}
		})
	}
	t.Cleanup(ssrf.SetLookupIPForTest(lookupOffline))
	assert.Equal(t, 403, reqImage(newTempDeps(t, afero.NewMemMapFs(), true, 168, 0, ""), "http://nonexistent.invalid/img.jpg").Code)

	writer := &writeBodyErrorWriter{header: make(http.Header)}
	c := newGinCtx(writer)
	writeImageBody(c, []byte("body"))
	assert.True(t, c.IsAborted())
	assert.Equal(t, 200, writer.status)
}

func TestImageCache_HitOfflineDisabledAndSession(t *testing.T) {
	t.Cleanup(ssrf.SetLookupIPForTest(lookupPublicIP))
	var fetchCount int32
	var body atomic.Value
	body.Store(pngBytes("fake-png-data"))
	upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&fetchCount, 1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(body.Load().([]byte))
	}))
	t.Cleanup(upstream.Close)
	deps := newTempDeps(t, afero.NewMemMapFs(), true, 168, 0, "")
	imgURL := upstream.URL + "/img.png"
	require.Equal(t, 200, reqImage(deps, imgURL).Code)
	w2 := reqImage(deps, imgURL)
	require.Equal(t, 200, w2.Code)
	assert.Equal(t, "private, max-age=86400", w2.Header().Get("Cache-Control"))
	assert.Equal(t, "nosniff", w2.Header().Get("X-Content-Type-Options"))
	assert.Contains(t, w2.Body.String(), "fake-png-data")
	h := serveTempImage(testkit.GetTestRuntime(deps))
	assert.Equal(t, 200, doTempReq("GET", "/temp/image", "/temp/image?url="+url.QueryEscape(imgURL)+"&session=abc", h).Code)
	assert.Equal(t, 200, doTempReq("GET", "/temp/image", "/temp/image?url="+url.QueryEscape(imgURL)+"&session=xyz", h).Code)
	assert.Equal(t, int32(1), atomic.LoadInt32(&fetchCount))

	t.Cleanup(ssrf.SetLookupIPForTest(lookupOffline))
	wOff := reqImage(deps, imgURL)
	require.Equal(t, 200, wOff.Code)
	assert.Equal(t, "private, max-age=86400", wOff.Header().Get("Cache-Control"))
	assert.Equal(t, 403, reqImage(deps, "http://nonexistent.invalid/img.jpg").Code)

	expireEntry(t, deps.Fs, tempDirOf(deps), imgURL)
	wStale := reqImage(deps, imgURL)
	require.Equal(t, 200, wStale.Code)
	assert.Equal(t, "no-cache", wStale.Header().Get("Cache-Control"))
	assert.Equal(t, "image/png", wStale.Header().Get("Content-Type"))

	t.Cleanup(ssrf.SetLookupIPForTest(lookupPublicIP))
	body.Store(pngBytes("new-data"))
	assert.Contains(t, reqImage(deps, imgURL).Body.String(), "new-data")
	expireEntry(t, deps.Fs, tempDirOf(deps), imgURL)
	upstream.Close()
	wStaleErr := reqImage(deps, imgURL)
	require.Equal(t, 200, wStaleErr.Code)
	assert.Equal(t, "no-cache", wStaleErr.Header().Get("Cache-Control"))
	assert.Contains(t, wStaleErr.Body.String(), "new-data")

	disDeps := newTempDeps(t, afero.NewMemMapFs(), false, 0, 0, "")
	s2 := testUpstream(t, "image/jpeg", jpegBytes("uncached"))
	wDis := reqImage(disDeps, s2.URL+"/img.jpg")
	require.Equal(t, 200, wDis.Code)
	assert.Equal(t, "private, max-age=300", wDis.Header().Get("Cache-Control"))
	exists, _ := afero.DirExists(disDeps.Fs, filepath.Join(tempDirOf(disDeps), "image-cache"))
	assert.False(t, exists)
}

func TestImageCache_ContentTypesRejectsAndCoalescing(t *testing.T) {
	t.Cleanup(ssrf.SetLookupIPForTest(lookupPublicIP))
	for _, tc := range []struct {
		name, ct, wantCT string
		body             []byte
	}{
		{"webp", "image/webp; charset=UTF-8", "image/webp", webpBytes("w")},
		{"avif", "image/avif", "image/avif", avifBytes("a")},
		{"apng", "image/apng", "image/png", pngBytes("p")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := testUpstream(t, tc.ct, tc.body)
			deps := newTempDeps(t, afero.NewMemMapFs(), true, 168, 0, "")
			assert.Equal(t, tc.wantCT, reqImage(deps, srv.URL+"/img").Header().Get("Content-Type"))
			assert.Equal(t, tc.wantCT, reqImage(deps, srv.URL+"/img").Header().Get("Content-Type"))
		})
	}
	deps := newTempDeps(t, afero.NewMemMapFs(), true, 168, 0, "")
	svgSrv := testUpstream(t, "image/svg+xml", jpegBytes("<svg></svg>"))
	w := reqImage(deps, svgSrv.URL+"/img.svg")
	assert.Equal(t, 502, w.Code)
	assert.Contains(t, w.Body.String(), "failed to fetch image")
	ex, _ := afero.Exists(deps.Fs, filepath.Join(tempDirOf(deps), "image-cache"))
	assert.False(t, ex)

	nf := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404) }))
	t.Cleanup(nf.Close)
	assert.Equal(t, 502, reqImage(deps, nf.URL+"/img.jpg").Code)
	big := testUpstream(t, "image/jpeg", make([]byte, maxImageProxyResponseSize+1))
	assert.Equal(t, 502, reqImage(deps, big.URL+"/big.jpg").Code)
	tmpEntries, _ := afero.ReadDir(deps.Fs, filepath.Join(tempDirOf(deps), "image-cache", ".tmp"))
	assert.Empty(t, tmpEntries)

	var hits int32
	slow := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		time.Sleep(150 * time.Millisecond)
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegBytes("coalesced"))
	}))
	t.Cleanup(slow.Close)
	ch := serveTempImage(testkit.GetTestRuntime(newTempDeps(t, afero.NewMemMapFs(), true, 168, 0, "")))
	ctx, cancel := context.WithCancel(context.Background())
	leaderDone := make(chan struct{})
	go func() {
		defer close(leaderDone)
		r := gin.New()
		r.GET("/temp/image", ch)
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/temp/image?url="+url.QueryEscape(slow.URL+"/img.jpg"), nil).WithContext(ctx))
	}()
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			assert.Equal(t, 200, doTempReq("GET", "/temp/image", "/temp/image?url="+url.QueryEscape(slow.URL+"/img.jpg"), ch).Code)
		}()
	}
	time.Sleep(40 * time.Millisecond)
	cancel()
	wg.Wait()
	<-leaderDone
	assert.LessOrEqual(t, atomic.LoadInt32(&hits), int32(2))
}

func TestAtomicRenameAndHelpers(t *testing.T) {
	for _, tc := range []struct {
		name, dst, errSub string
		existing          bool
		renameErrs        []error
		mkdirErr          error
	}{
		{"direct", "/tmp/dst.bin", "", false, nil, nil},
		{"ENOENT retries", "/new/dir/dst.bin", "", false, []error{os.ErrNotExist}, nil},
		{"mkdir error", "/new/dir/dst.bin", "mkdir denied", false, []error{os.ErrNotExist}, errors.New("mkdir denied")},
		{"IsExist retries", "/tmp/dst.bin", "", true, []error{os.ErrExist}, nil},
		{"generic error", "/tmp/dst.bin", "io error", false, []error{errors.New("io error")}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := afero.NewMemMapFs()
			require.NoError(t, afero.WriteFile(base, "/tmp/src.bin", []byte("data"), 0o644))
			if tc.existing {
				require.NoError(t, afero.WriteFile(base, tc.dst, []byte("old"), 0o644))
			}
			err := atomicRename(&hookFs{Fs: base, renameErrs: tc.renameErrs, mkdirErr: tc.mkdirErr}, "/tmp/src.bin", tc.dst)
			if tc.errSub != "" {
				require.ErrorContains(t, err, tc.errSub)
				return
			}
			require.NoError(t, err)
			got, _ := afero.ReadFile(base, tc.dst)
			assert.Equal(t, []byte("data"), got)
		})
	}
	for ext, want := range map[string]string{".jpg": "image/jpeg", ".png": "image/png", ".webp": "image/webp", ".gif": "image/gif", ".avif": "image/avif", ".unknown": "image/jpeg", "": "image/jpeg"} {
		assert.Equal(t, want, contentTypeForExt(ext))
	}
	for ct, want := range map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/webp": ".webp", "image/gif": ".gif", "image/avif": ".avif", "image/apng": ".png", "image/svg+xml": ".jpg", "": ".jpg", "unknown/type": ".jpg", "image/webp; charset=UTF-8": ".webp"} {
		assert.Equal(t, want, extForContentType(ct))
	}
	fs := afero.NewMemMapFs()
	shardDir, hash := pathFor(t.TempDir(), "http://example.com/img.jpg")
	require.NoError(t, fs.MkdirAll(filepath.Join(shardDir, "nested"), 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(shardDir, "other.jpg"), []byte("x"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(shardDir, hash+".txt"), []byte("y"), 0o644))
	_, _, ok := resolveEntry(fs, shardDir, hash)
	assert.False(t, ok)
	entry := filepath.Join(shardDir, hash+".jpg")
	require.NoError(t, afero.WriteFile(fs, entry, []byte("data"), 0o644))
	p, ext, ok := resolveEntry(fs, shardDir, hash)
	require.True(t, ok)
	assert.Equal(t, entry, p)
	assert.Equal(t, ".jpg", ext)
	paths, _, ok := resolveAllEntries(fs, shardDir, hash)
	require.True(t, ok)
	assert.Len(t, paths, 1)
	_, _, ok = resolveAllEntries(fs, "/missing", "abcd")
	assert.False(t, ok)
	require.NoError(t, fs.MkdirAll("/cache/ef", 0o755))
	require.NoError(t, afero.WriteFile(fs, "/cache/ef/stray.tmp", []byte("j"), 0o644))
	_, _, ok = resolveAllEntries(fs, "/cache/ef", strings.Repeat("ef", 32))
	assert.False(t, ok)
	file, _, _, state := get(&hookFs{Fs: fs, statErr: errors.New("stat failed")}, filepath.Dir(filepath.Dir(shardDir)), "http://example.com/img.jpg", time.Hour)
	assert.Nil(t, file)
	assert.Equal(t, CacheAbsent, state)

	evDir := t.TempDir()
	seed := filepath.Join(evDir, "image-cache", "ab", "a.jpg")
	require.NoError(t, fs.MkdirAll(filepath.Dir(seed), 0o755))
	require.NoError(t, afero.WriteFile(fs, seed, make([]byte, 2048), 0o644))
	evictImageCacheToSize(fs, evDir, 0)
	evictImageCacheToSize(fs, evDir, 1)
	ex, _ := afero.Exists(fs, seed)
	assert.True(t, ex)
	big := filepath.Join(evDir, "image-cache", "cd", "b.jpg")
	require.NoError(t, fs.MkdirAll(filepath.Dir(big), 0o755))
	require.NoError(t, afero.WriteFile(fs, big, make([]byte, 2<<20), 0o644))
	evictImageCacheToSize(fs, evDir, 1)
	ex, _ = afero.Exists(fs, seed)
	assert.False(t, ex)
	evictImageCacheToSize(&hookFs{Fs: fs, openFn: func(name string) (afero.File, error) {
		if name == filepath.Join(evDir, "image-cache") {
			return nil, errors.New("open denied")
		}
		return fs.Open(name)
	}}, evDir, 1)
}

func TestFetchAndCacheAndFetchBodyBranches(t *testing.T) {
	t.Cleanup(ssrf.SetLookupIPForTest(lookupPublicIP))
	srv := testUpstream(t, "image/jpeg", jpegBytes("body"))
	garbage := testUpstream(t, "image/jpeg", []byte("not an image"))
	junk := make([]byte, 128)
	for i := range junk {
		junk[i] = byte(i*37 + 11)
	}
	noCT := testUpstream(t, "", junk)
	octet := testUpstream(t, "application/octet-stream", jpegBytes("octet-body"))
	empty := testUpstream(t, "image/jpeg", nil)
	pngSrv := testUpstream(t, "image/png", pngBytes("new-png"))
	client := ssrf.NewSSRFSafeClient(30 * time.Second)
	readErrClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{Status: "200 OK", StatusCode: 200, Header: http.Header{"Content-Type": {"image/jpeg"}}, Body: errReadBody{}, Request: r}, nil
	})}
	zero := 0
	roStub := &hookFs{Fs: afero.NewMemMapFs(), mkdirErr: errors.New("read-only fs")}
	for _, tc := range []struct {
		name, key, rawURL string
		fs                afero.Fs
		cl                *http.Client
		errSub            string
		wantPersist       bool
		wantBody          []byte
	}{
		{"bad url", "k", "://no-scheme", afero.NewMemMapFs(), client, "create request", false, nil},
		{"rename fail", srv.URL + "/img.jpg", srv.URL + "/img.jpg", &hookFs{Fs: afero.NewMemMapFs(), renameAll: errors.New("xdev")}, client, "", true, jpegBytes("body")},
		{"stream read err", "http://e/x.jpg", "http://e/x.jpg", afero.NewMemMapFs(), readErrClient, "write temp", false, nil},
		{"invalid image", garbage.URL + "/fake.jpg", garbage.URL + "/fake.jpg", afero.NewMemMapFs(), client, "invalid image content", false, nil},
		{"headerless junk", noCT.URL + "/blob", noCT.URL + "/blob", afero.NewMemMapFs(), client, "uncacheable content in headerless response", false, nil},
		{"octet jpeg", octet.URL + "/img.jpg", octet.URL + "/img.jpg", afero.NewMemMapFs(), client, "", false, nil},
		{"empty ro", empty.URL + "/e.jpg", empty.URL + "/e.jpg", roStub, client, "read-only fs", true, nil},
		{"garbage ro", garbage.URL + "/j.jpg", garbage.URL + "/j.jpg", roStub, client, "read-only fs", true, nil},
		{"create fail", srv.URL + "/c.jpg", srv.URL + "/c.jpg", &hookFs{Fs: afero.NewMemMapFs(), createErr: errors.New("create failed")}, client, "create", true, nil},
		{"write fail", srv.URL + "/w.jpg", srv.URL + "/w.jpg", &hookFs{Fs: afero.NewMemMapFs(), writeFailAt: &zero}, client, "write temp", true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := fetchAndCache(context.Background(), tc.fs, t.TempDir(), tc.key, tc.rawURL, tc.cl, "ua", "", 0)
			assert.Equal(t, tc.wantPersist, res.persistFailed)
			if tc.errSub != "" {
				assert.ErrorContains(t, res.err, tc.errSub)
			} else {
				require.NoError(t, res.err)
			}
			if tc.wantBody != nil {
				assert.Equal(t, tc.wantBody, res.body)
			}
			if tc.name == "octet jpeg" {
				assert.Equal(t, "image/jpeg", res.contentType)
				assert.Contains(t, res.cachedPath, ".jpg")
			}
		})
	}
	for _, tc := range []struct {
		raw string
		cl  *http.Client
		sub string
	}{
		{"://bad-url", readErrClient, "create request"},
		{"http://e/x.jpg", readErrClient, "read body"},
		{"http://e/a.png", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("dial failed") })}, "fetch"},
		{"http://e/a", &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) { return fakeResp(r, "text/html", []byte("<html>")), nil })}, "uncacheable content type"},
		{"http://e/big.jpg", &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return fakeResp(r, "image/jpeg", make([]byte, maxImageProxyResponseSize+16)), nil
		})}, "exceeds"},
	} {
		_, _, err := fetchBodyToMemory(context.Background(), tc.cl, tc.raw, "ua", "")
		require.ErrorContains(t, err, tc.sub)
	}
	oldFs, td, key := afero.NewMemMapFs(), t.TempDir(), pngSrv.URL+"/img.jpg"
	oldPath := seedCacheEntry(t, oldFs, td, key, "old-jpg", 0)
	require.NoError(t, fetchAndCache(context.Background(), oldFs, td, key, key, client, "ua", "", 0).err)
	ex, _ := afero.Exists(oldFs, oldPath)
	assert.False(t, ex)

	origRand := randRead
	randRead = func([]byte) (int, error) { return 0, errors.New("rng exhausted") }
	t.Cleanup(func() { randRead = origRand })
	require.ErrorContains(t, fetchAndCache(context.Background(), afero.NewMemMapFs(), t.TempDir(), srv.URL+"/r.jpg", srv.URL+"/r.jpg", client, "ua", "", 0).err, "rand")
}

func TestServeTempImage_ProxyRouting(t *testing.T) {
	t.Setenv(ssrf.ProxyTrustedCIDRsEnv, "127.0.0.1/32")
	t.Cleanup(ssrf.SetLookupIPForTest(lookupRemoteOrLiteral("93.184.216.34")))
	imgData := jpegBytes("proxied-image")
	proxyURL, proxyHits, mu, targets := startMockSOCKS5ImageProxy(t, imgData)
	for _, cacheEnabled := range []bool{false, true} {
		label := map[bool]string{false: "uncached", true: "cached"}[cacheEnabled]
		for _, perScraper := range []bool{false, true} {
			name := "configured/" + label
			var reg *scraperutil.ScraperRegistry
			urlPath := "http://localhost/" + label + ".jpg"
			if perScraper {
				name = "per-scraper/" + label
				urlPath = "http://localhost/dig/digital/video/juvr00237/juvr00237ps.jpg"
				reg = scraperutil.NewScraperRegistry()
				reg.RegisterInstance(&dmmProxyTestScraper{settings: models.ScraperSettings{Enabled: true, Proxy: &models.ProxyConfig{Enabled: true, Profile: "jp"}}})
			}
			t.Run(name, func(t *testing.T) {
				before := proxyHits.Load()
				rt := newProxyRT(t, afero.NewMemMapFs(), cacheEnabled, func(cfg *config.Config) {
					if perScraper {
						cfg.Scrapers.Priority = []string{"dmm"}
						cfg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, Profiles: map[string]models.ProxyProfile{"jp": {URL: proxyURL}}}
					} else {
						cfg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: proxyURL}}}
					}
				}, reg)
				w := doTempReq("GET", "/temp/image", "/temp/image?url="+url.QueryEscape(urlPath), serveTempImage(rt))
				require.Equal(t, 200, w.Code, w.Body.String())
				assert.Equal(t, imgData, w.Body.Bytes())
				assert.Equal(t, before+1, proxyHits.Load())
			})
		}
	}
	mu.Lock()
	assert.Equal(t, []string{"93.184.216.34:80", "93.184.216.34:80", "93.184.216.34:80", "93.184.216.34:80"}, *targets)
	mu.Unlock()
}

func TestServeTempImage_ProxiedScraperDomainBypassesPoisonedLocalDNS(t *testing.T) {
	t.Cleanup(ssrf.SetLookupIPForTest(lookupRemoteOrLiteral("10.0.4.41")))
	imgData := jpegBytes("dmm-remote-dns-image")
	var hits atomic.Int32
	var mu sync.Mutex
	var seen []string
	orig := newTempImageHTTPClient
	newTempImageHTTPClient = func(_ models.ProxyConfig, _ models.ProxyConfig, _ []models.DownloadProxyResolver, timeout, _ time.Duration, _ ...string) *http.Client {
		return &http.Client{Timeout: timeout, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			mu.Lock()
			seen = append(seen, r.URL.String())
			mu.Unlock()
			return fakeResp(r, "image/jpeg", imgData), nil
		})}
	}
	t.Cleanup(func() { newTempImageHTTPClient = orig })
	target := "http://awsimgsrc.dmm.co.jp/pics_dig/digital/video/1fsvss00004/1fsvss00004ps.jpg"
	for _, cacheEnabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "uncached", true: "cached"}[cacheEnabled], func(t *testing.T) {
			before := hits.Load()
			reg := scraperutil.NewScraperRegistry()
			reg.RegisterInstance(&dmmProxyTestScraper{settings: models.ScraperSettings{Enabled: true, Proxy: &models.ProxyConfig{Enabled: true, Profile: "jp"}}})
			rt := newProxyRT(t, afero.NewMemMapFs(), cacheEnabled, func(cfg *config.Config) {
				cfg.Scrapers.Priority = []string{"dmm"}
				cfg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "jp", Profiles: map[string]models.ProxyProfile{"jp": {URL: "http://jp-proxy.example:8080"}}}
			}, reg)
			h := serveTempImage(rt)
			w := doTempReq("GET", "/temp/image", "/temp/image?url="+url.QueryEscape(target), h)
			require.Equal(t, 200, w.Code, w.Body.String())
			assert.Equal(t, imgData, w.Body.Bytes())
			assert.Equal(t, before+1, hits.Load())
			assert.Equal(t, 403, doTempReq("GET", "/temp/image", "/temp/image?url="+url.QueryEscape("http://evil.example/secret.jpg"), h).Code)
			assert.Equal(t, 403, doTempReq("GET", "/temp/image", "/temp/image?url="+url.QueryEscape("http://10.0.4.41/secret.jpg"), h).Code)
		})
	}
	mu.Lock()
	require.Equal(t, []string{target, target}, seen)
	mu.Unlock()
}
