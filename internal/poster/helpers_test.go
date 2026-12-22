package poster

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	httpclientiface "github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

type errWedgeType struct{}

func (errWedgeType) Error() string { return "wedged" }

var errWedge = errWedgeType{}

type hookFS struct {
	afero.Fs
	onCreate   func(name string) (afero.File, error)
	onOpen     func(name string) (afero.File, error)
	onOpenFile func(name string, flag int, perm os.FileMode) (afero.File, error)
	onStat     func(name string) (os.FileInfo, error)
	onRemove   func(name string) error
	onRename   func(oldname, newname string) error
	onMkdirAll func(path string, perm os.FileMode) error
}

func (f *hookFS) Create(n string) (afero.File, error) {
	if f.onCreate != nil {
		return f.onCreate(n)
	}
	return f.Fs.Create(n)
}
func (f *hookFS) Open(n string) (afero.File, error) {
	if f.onOpen != nil {
		return f.onOpen(n)
	}
	return f.Fs.Open(n)
}
func (f *hookFS) OpenFile(n string, flag int, perm os.FileMode) (afero.File, error) {
	if f.onOpenFile != nil {
		return f.onOpenFile(n, flag, perm)
	}
	return f.Fs.OpenFile(n, flag, perm)
}
func (f *hookFS) Stat(n string) (os.FileInfo, error) {
	if f.onStat != nil {
		return f.onStat(n)
	}
	return f.Fs.Stat(n)
}
func (f *hookFS) Remove(n string) error {
	if f.onRemove != nil {
		return f.onRemove(n)
	}
	return f.Fs.Remove(n)
}
func (f *hookFS) Rename(o, n string) error {
	if f.onRename != nil {
		return f.onRename(o, n)
	}
	return f.Fs.Rename(o, n)
}
func (f *hookFS) MkdirAll(p string, perm os.FileMode) error {
	if f.onMkdirAll != nil {
		return f.onMkdirAll(p, perm)
	}
	return f.Fs.MkdirAll(p, perm)
}

type hookFile struct {
	afero.File
	onRead  func(p []byte) (int, error)
	onWrite func(p []byte) (int, error)
	onClose func() error
}

func (f *hookFile) Read(p []byte) (int, error) {
	if f.onRead != nil {
		return f.onRead(p)
	}
	return f.File.Read(p)
}
func (f *hookFile) Write(p []byte) (int, error) {
	if f.onWrite != nil {
		return f.onWrite(p)
	}
	return f.File.Write(p)
}
func (f *hookFile) Close() error {
	if f.onClose != nil {
		return f.onClose()
	}
	return f.File.Close()
}

type brokenFS struct {
	afero.Fs
	failOpen     func(string) bool
	failStat     func(string) bool
	failRemove   func(string) bool
	failOpenFile func(string) bool
	failMkdirAll func(string) bool
	failRenameAt map[int]bool
	renameCalls  int
}

func (b *brokenFS) MkdirAll(n string, perm os.FileMode) error {
	if b.failMkdirAll != nil && b.failMkdirAll(n) {
		return errors.New("mkdir wedged")
	}
	return b.Fs.MkdirAll(n, perm)
}
func (b *brokenFS) Open(n string) (afero.File, error) {
	if b.failOpen != nil && b.failOpen(n) {
		return nil, errors.New("open wedged")
	}
	return b.Fs.Open(n)
}
func (b *brokenFS) OpenFile(n string, flag int, perm os.FileMode) (afero.File, error) {
	if b.failOpenFile != nil && b.failOpenFile(n) {
		return nil, errors.New("openfile wedged")
	}
	return b.Fs.OpenFile(n, flag, perm)
}
func (b *brokenFS) Stat(n string) (os.FileInfo, error) {
	if b.failStat != nil && b.failStat(n) {
		return nil, errors.New("stat wedged")
	}
	return b.Fs.Stat(n)
}
func (b *brokenFS) Remove(n string) error {
	if b.failRemove != nil && b.failRemove(n) {
		return errors.New("remove wedged")
	}
	return b.Fs.Remove(n)
}
func (b *brokenFS) Rename(o, n string) error {
	b.renameCalls++
	if b.failRenameAt[b.renameCalls] {
		return errors.New("rename wedged")
	}
	return b.Fs.Rename(o, n)
}

func renameFailFS(base afero.Fs, fail func(old, new string) bool) afero.Fs {
	return &hookFS{Fs: base, onRename: func(o, n string) error {
		if fail(filepath.ToSlash(o), filepath.ToSlash(n)) {
			return errors.New("rename wedged")
		}
		return base.Rename(o, n)
	}}
}

func statFailFS(base afero.Fs, path string) afero.Fs {
	return &hookFS{Fs: base, onStat: func(n string) (os.FileInfo, error) {
		if filepath.ToSlash(n) == filepath.ToSlash(path) {
			return nil, os.ErrPermission
		}
		return base.Stat(n)
	}}
}

func removeFailFS(base afero.Fs, fail func(name string) bool) afero.Fs {
	return &hookFS{Fs: base, onRemove: func(n string) error {
		if fail(filepath.ToSlash(n)) {
			return errWedge
		}
		return base.Remove(n)
	}}
}

func failWriteTmpFS(base afero.Fs) afero.Fs {
	return &hookFS{Fs: base, onOpenFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
		if strings.HasSuffix(n, ".tmp") && (flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC) != 0) {
			return nil, errors.New("write blocked")
		}
		return base.OpenFile(n, flag, perm)
	}}
}

func jpegBytes(w, h int) []byte {
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h)), &jpeg.Options{Quality: 90})
	return buf.Bytes()
}

func encodePosterTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h)), &jpeg.Options{Quality: 90}))
	return buf.Bytes()
}

func createTestJPEG(fs afero.Fs, path string, width, height int) error {
	if err := fs.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := fs.Create(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return jpeg.Encode(f, image.NewRGBA(image.Rect(0, 0, width, height)), &jpeg.Options{Quality: 90})
}

func seedFiles(t *testing.T, fs afero.Fs, dir string, files map[string]string) {
	t.Helper()
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	for name, content := range files {
		require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, name), []byte(content), 0o644))
	}
}

func seedPosterPair(t *testing.T, fs afero.Fs, dir, id string) {
	t.Helper()
	seedFiles(t, fs, dir, map[string]string{id + "-full.jpg": "full-bytes", id + ".jpg": "crop-bytes"})
}

func newTestManager(httpClient httpclientiface.HTTPClient) *PosterManager {
	return NewPosterManager(afero.NewMemMapFs(), "/tmp/javinizer-test", httpClient, 0)
}

func newTestManagerBypassSSRF(httpClient httpclientiface.HTTPClient) *PosterManager {
	return newTestManager(httpClient).WithSSRFCheck(func(string) error { return nil })
}

func allowAllSSRF(string) error { return nil }

func newJPEGServer(t *testing.T, body []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

type failingHTTPClient struct{}

func (*failingHTTPClient) Do(*http.Request) (*http.Response, error) {
	return nil, errors.New("network failure")
}

type scriptedHTTPClient struct {
	attempts atomic.Int32
	doFn     func(attempt int32, req *http.Request) (*http.Response, error)
}

func (c *scriptedHTTPClient) Do(req *http.Request) (*http.Response, error) {
	return c.doFn(c.attempts.Add(1), req)
}

type fakePosterManager struct {
	stageErr   error
	promoteErr error
	discarded  int
	handle     *StagedPoster
	cropRes    *cropResult
}

func (f *fakePosterManager) CropWithBounds(context.Context, string, string, int, int, int, int, int) (*cropResult, error) {
	return &cropResult{}, nil
}
func (f *fakePosterManager) DownloadFromURL(context.Context, string, string, string, string, string) (*cropResult, error) {
	return &cropResult{}, nil
}
func (f *fakePosterManager) StagePosterDownload(context.Context, StagePosterRequest) (*StagedPoster, error) {
	return f.handle, f.stageErr
}
func (f *fakePosterManager) PromoteStagedPoster(*StagedPoster) (*cropResult, error) {
	return f.cropRes, f.promoteErr
}
func (f *fakePosterManager) DiscardStagedPoster(*StagedPoster) { f.discarded++ }
