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

	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/ssrf"
	"github.com/javinizer/javinizer-go/internal/testutil/ssrffixture"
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

func expireEntry(t *testing.T, fs afero.Fs, tempDir, imgURL string) {
	t.Helper()
	shardDir, hash := pathFor(tempDir, imgURL)
	p, _, found := resolveEntry(fs, shardDir, hash)
	require.True(t, found)
	old := time.Now().Add(-200 * time.Hour)
	require.NoError(t, fs.Chtimes(p, old, old))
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
	w1 := reqImage(deps, imgURL)
	require.Equal(t, http.StatusOK, w1.Code)
	w2 := reqImage(deps, imgURL)
	require.Equal(t, http.StatusOK, w2.Code)
	assert.Equal(t, "private, max-age=86400", w2.Header().Get("Cache-Control"))
	assert.Equal(t, "nosniff", w2.Header().Get("X-Content-Type-Options"))
	assert.Equal(t, int32(1), atomic.LoadInt32(&fetchCount))
	assert.Contains(t, w2.Body.String(), "fake-png-data")

	assert.Equal(t, http.StatusOK, doTempReq(http.MethodGet, "/temp/image", "/temp/image?url="+url.QueryEscape(imgURL)+"&session=abc", serveTempImage(testkit.GetTestRuntime(deps))).Code)
	assert.Equal(t, http.StatusOK, doTempReq(http.MethodGet, "/temp/image", "/temp/image?url="+url.QueryEscape(imgURL)+"&session=xyz", serveTempImage(testkit.GetTestRuntime(deps))).Code)
	assert.Equal(t, int32(1), atomic.LoadInt32(&fetchCount))

	t.Cleanup(ssrf.SetLookupIPForTest(lookupOffline))
	wOff := reqImage(deps, imgURL)
	require.Equal(t, http.StatusOK, wOff.Code)
	assert.Equal(t, "private, max-age=86400", wOff.Header().Get("Cache-Control"))
	assert.Contains(t, wOff.Body.String(), "fake-png-data")

	assert.Equal(t, http.StatusForbidden, reqImage(deps, "http://nonexistent.invalid/img.jpg").Code)

	expireEntry(t, deps.Fs, testkit.GetTestRuntime(deps).GetAPIConfig().TempConfig().TempDir, imgURL)
	wStaleOff := reqImage(deps, imgURL)
	require.Equal(t, http.StatusOK, wStaleOff.Code)
	assert.Equal(t, "no-cache", wStaleOff.Header().Get("Cache-Control"))
	assert.Equal(t, "image/png", wStaleOff.Header().Get("Content-Type"))

	t.Cleanup(ssrf.SetLookupIPForTest(lookupPublicIP))
	body.Store(pngBytes("new-data"))
	wRef := reqImage(deps, imgURL)
	require.Equal(t, http.StatusOK, wRef.Code)
	assert.Contains(t, wRef.Body.String(), "new-data")

	expireEntry(t, deps.Fs, testkit.GetTestRuntime(deps).GetAPIConfig().TempConfig().TempDir, imgURL)
	upstream.Close()
	wStaleErr := reqImage(deps, imgURL)
	require.Equal(t, http.StatusOK, wStaleErr.Code)
	assert.Equal(t, "no-cache", wStaleErr.Header().Get("Cache-Control"))
	assert.Contains(t, wStaleErr.Body.String(), "new-data")

	disDeps := newTempDeps(t, afero.NewMemMapFs(), false, 0, 0, "")
	s2 := testUpstream(t, "image/jpeg", jpegBytes("uncached"))
	t.Cleanup(s2.Close)
	wDis := reqImage(disDeps, s2.URL+"/img.jpg")
	require.Equal(t, http.StatusOK, wDis.Code)
	assert.Equal(t, "private, max-age=300", wDis.Header().Get("Cache-Control"))
	exists, _ := afero.DirExists(disDeps.Fs, filepath.Join(testkit.GetTestRuntime(disDeps).GetAPIConfig().TempConfig().TempDir, "image-cache"))
	assert.False(t, exists)
}

func TestImageCache_ContentTypesRejectsAndCoalescing(t *testing.T) {
	t.Cleanup(ssrf.SetLookupIPForTest(lookupPublicIP))
	for _, tc := range []struct {
		name, ct, wantCT string
		body             []byte
	}{
		{"webp normalized", "image/webp; charset=UTF-8", "image/webp", webpBytes("w")},
		{"avif preserved", "image/avif", "image/avif", avifBytes("a")},
		{"apng mapped", "image/apng", "image/png", pngBytes("p")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := testUpstream(t, tc.ct, tc.body)
			t.Cleanup(srv.Close)
			deps := newTempDeps(t, afero.NewMemMapFs(), true, 168, 0, "")
			assert.Equal(t, tc.wantCT, reqImage(deps, srv.URL+"/img").Header().Get("Content-Type"))
			assert.Equal(t, tc.wantCT, reqImage(deps, srv.URL+"/img").Header().Get("Content-Type"))
		})
	}

	svgSrv := testUpstream(t, "image/svg+xml", jpegBytes("<svg></svg>"))
	t.Cleanup(svgSrv.Close)
	deps := newTempDeps(t, afero.NewMemMapFs(), true, 168, 0, "")
	w := reqImage(deps, svgSrv.URL+"/img.svg")
	assert.Equal(t, http.StatusBadGateway, w.Code)
	assert.Contains(t, w.Body.String(), "failed to fetch image")
	exists, _ := afero.Exists(deps.Fs, filepath.Join(testkit.GetTestRuntime(deps).GetAPIConfig().TempConfig().TempDir, "image-cache"))
	assert.False(t, exists)

	nf := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }))
	t.Cleanup(nf.Close)
	assert.Equal(t, http.StatusBadGateway, reqImage(deps, nf.URL+"/img.jpg").Code)

	big := testUpstream(t, "image/jpeg", make([]byte, maxImageProxyResponseSize+1))
	t.Cleanup(big.Close)
	assert.Equal(t, http.StatusBadGateway, reqImage(deps, big.URL+"/big.jpg").Code)
	tmpEntries, _ := afero.ReadDir(deps.Fs, filepath.Join(testkit.GetTestRuntime(deps).GetAPIConfig().TempConfig().TempDir, "image-cache", ".tmp"))
	assert.Empty(t, tmpEntries)

	var hits int32
	slow := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		time.Sleep(150 * time.Millisecond)
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegBytes("coalesced"))
	}))
	t.Cleanup(slow.Close)
	cDeps := newTempDeps(t, afero.NewMemMapFs(), true, 168, 0, "")
	ch := serveTempImage(testkit.GetTestRuntime(cDeps))
	ctx, cancel := context.WithCancel(context.Background())
	leaderDone := make(chan struct{})
	go func() {
		defer close(leaderDone)
		r := gin.New()
		r.GET("/temp/image", ch)
		req := httptest.NewRequest(http.MethodGet, "/temp/image?url="+url.QueryEscape(slow.URL+"/img.jpg"), nil).WithContext(ctx)
		r.ServeHTTP(httptest.NewRecorder(), req)
	}()
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			assert.Equal(t, http.StatusOK, doTempReq(http.MethodGet, "/temp/image", "/temp/image?url="+url.QueryEscape(slow.URL+"/img.jpg"), ch).Code)
		}()
	}
	time.Sleep(40 * time.Millisecond)
	cancel()
	wg.Wait()
	<-leaderDone
	assert.LessOrEqual(t, atomic.LoadInt32(&hits), int32(2))
}

type atomicStubFs struct {
	afero.Fs
	renameErrs  []error
	mkdirErr    error
	renameCalls int
}

func (f *atomicStubFs) Rename(oldname, newname string) error {
	i := f.renameCalls
	f.renameCalls++
	if i < len(f.renameErrs) && f.renameErrs[i] != nil {
		return f.renameErrs[i]
	}
	return f.Fs.Rename(oldname, newname)
}
func (f *atomicStubFs) MkdirAll(path string, perm os.FileMode) error {
	if f.mkdirErr != nil {
		return f.mkdirErr
	}
	return f.Fs.MkdirAll(path, perm)
}

type renameAlwaysFailFs struct{ afero.Fs }

func (*renameAlwaysFailFs) Rename(string, string) error { return errors.New("cross-device link") }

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

type failingFs struct {
	afero.Fs
	createErr, statErr error
}

func (f *failingFs) Create(name string) (afero.File, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	return f.Fs.Create(name)
}
func (f *failingFs) Stat(name string) (os.FileInfo, error) {
	if f.statErr != nil {
		return nil, f.statErr
	}
	return f.Fs.Stat(name)
}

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

type writeFailFs struct {
	afero.Fs
	failAt int
}

func (f *writeFailFs) Create(name string) (afero.File, error) {
	file, err := f.Fs.Create(name)
	if err != nil {
		return nil, err
	}
	return &writeFailFile{File: file, failAt: f.failAt}, nil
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
	return &http.Response{Status: "200 OK", StatusCode: http.StatusOK, Header: h, Body: io.NopCloser(bytes.NewReader(body)), Request: req}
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
			err := atomicRename(&atomicStubFs{Fs: base, renameErrs: tc.renameErrs, mkdirErr: tc.mkdirErr}, "/tmp/src.bin", tc.dst)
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

	file, _, _, state := get(&failingFs{Fs: fs, statErr: errors.New("stat failed")}, filepath.Dir(filepath.Dir(shardDir)), "http://example.com/img.jpg", time.Hour)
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
	evictImageCacheToSize(&openErrFs{Fs: fs, target: filepath.Join(evDir, "image-cache")}, evDir, 1)
}

func TestFetchAndCacheAndFetchBodyBranches(t *testing.T) {
	t.Cleanup(ssrf.SetLookupIPForTest(lookupPublicIP))
	srv := testUpstream(t, "image/jpeg", jpegBytes("body"))
	t.Cleanup(srv.Close)
	garbage := testUpstream(t, "image/jpeg", []byte("not an image"))
	t.Cleanup(garbage.Close)
	junk := make([]byte, 128)
	for i := range junk {
		junk[i] = byte(i*37 + 11)
	}
	noCT := testUpstream(t, "", junk)
	t.Cleanup(noCT.Close)
	octet := testUpstream(t, "application/octet-stream", jpegBytes("octet-body"))
	t.Cleanup(octet.Close)
	empty := testUpstream(t, "image/jpeg", nil)
	t.Cleanup(empty.Close)
	pngSrv := testUpstream(t, "image/png", pngBytes("new-png"))
	t.Cleanup(pngSrv.Close)
	client := ssrf.NewSSRFSafeClient(30 * time.Second)

	res := fetchAndCache(context.Background(), afero.NewMemMapFs(), t.TempDir(), "k", "://no-scheme", client, "ua", "", 0)
	require.ErrorContains(t, res.err, "create request")

	renFs := &renameAlwaysFailFs{Fs: afero.NewMemMapFs()}
	res = fetchAndCache(context.Background(), renFs, t.TempDir(), srv.URL+"/img.jpg", srv.URL+"/img.jpg", client, "ua", "", 0)
	assert.NoError(t, res.err)
	assert.True(t, res.persistFailed)
	assert.Equal(t, jpegBytes("body"), res.body)

	readErrClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{Status: "200 OK", StatusCode: 200, Header: http.Header{"Content-Type": {"image/jpeg"}}, Body: errReadBody{}, Request: r}, nil
	})}
	res = fetchAndCache(context.Background(), afero.NewMemMapFs(), t.TempDir(), "http://e/x.jpg", "http://e/x.jpg", readErrClient, "ua", "", 0)
	require.ErrorContains(t, res.err, "write temp")
	assert.False(t, res.persistFailed)

	_, _, err := fetchBodyToMemory(context.Background(), readErrClient, "://bad-url", "ua", "")
	require.ErrorContains(t, err, "create request")
	_, _, err = fetchBodyToMemory(context.Background(), readErrClient, "http://e/x.jpg", "ua", "")
	require.ErrorContains(t, err, "read body")
	_, _, err = fetchBodyToMemory(context.Background(), &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("dial failed") })}, "http://e/a.png", "ua", "")
	require.ErrorContains(t, err, "fetch")
	_, _, err = fetchBodyToMemory(context.Background(), &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) { return fakeResp(r, "text/html", []byte("<html>")), nil })}, "http://e/a", "ua", "")
	require.ErrorContains(t, err, "uncacheable content type")
	_, _, err = fetchBodyToMemory(context.Background(), &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return fakeResp(r, "image/jpeg", make([]byte, maxImageProxyResponseSize+16)), nil
	})}, "http://e/big.jpg", "ua", "")
	require.ErrorContains(t, err, "exceeds")

	res = fetchAndCache(context.Background(), afero.NewMemMapFs(), t.TempDir(), garbage.URL+"/fake.jpg", garbage.URL+"/fake.jpg", client, "ua", "", 0)
	require.ErrorContains(t, res.err, "invalid image content")

	res = fetchAndCache(context.Background(), afero.NewMemMapFs(), t.TempDir(), noCT.URL+"/blob", noCT.URL+"/blob", client, "ua", "", 0)
	require.ErrorContains(t, res.err, "uncacheable content in headerless response")

	res = fetchAndCache(context.Background(), afero.NewMemMapFs(), t.TempDir(), octet.URL+"/img.jpg", octet.URL+"/img.jpg", client, "ua", "", 0)
	require.NoError(t, res.err)
	assert.Equal(t, "image/jpeg", res.contentType)
	assert.Contains(t, res.cachedPath, ".jpg")

	roStub := &atomicStubFs{Fs: afero.NewMemMapFs(), mkdirErr: errors.New("read-only fs")}
	res = fetchAndCache(context.Background(), roStub, t.TempDir(), empty.URL+"/e.jpg", empty.URL+"/e.jpg", client, "ua", "", 0)
	require.Error(t, res.err)
	assert.True(t, res.persistFailed)
	assert.Empty(t, res.body)

	res = fetchAndCache(context.Background(), roStub, t.TempDir(), garbage.URL+"/j.jpg", garbage.URL+"/j.jpg", client, "ua", "", 0)
	require.Error(t, res.err)
	assert.True(t, res.persistFailed)
	assert.Empty(t, res.body)

	res = fetchAndCache(context.Background(), &failingFs{Fs: afero.NewMemMapFs(), createErr: errors.New("create failed")}, t.TempDir(), srv.URL+"/c.jpg", srv.URL+"/c.jpg", client, "ua", "", 0)
	assert.Error(t, res.err)
	assert.True(t, res.persistFailed)

	res = fetchAndCache(context.Background(), &writeFailFs{Fs: afero.NewMemMapFs(), failAt: 0}, t.TempDir(), srv.URL+"/w.jpg", srv.URL+"/w.jpg", client, "ua", "", 0)
	require.ErrorContains(t, res.err, "write temp")
	assert.True(t, res.persistFailed)

	oldFs := afero.NewMemMapFs()
	td := t.TempDir()
	key := pngSrv.URL + "/img.jpg"
	oldPath := seedCacheEntry(t, oldFs, td, key, "old-jpg", 0)
	res = fetchAndCache(context.Background(), oldFs, td, key, key, client, "ua", "", 0)
	require.NoError(t, res.err)
	ex, _ := afero.Exists(oldFs, oldPath)
	assert.False(t, ex)

	origRand := randRead
	randRead = func([]byte) (int, error) { return 0, errors.New("rng exhausted") }
	t.Cleanup(func() { randRead = origRand })
	res = fetchAndCache(context.Background(), afero.NewMemMapFs(), t.TempDir(), srv.URL+"/r.jpg", srv.URL+"/r.jpg", client, "ua", "", 0)
	require.ErrorContains(t, res.err, "rand")
}
