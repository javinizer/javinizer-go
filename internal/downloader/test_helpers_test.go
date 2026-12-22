package downloader

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	rollbackQuarantineSuffix = fsutil.BackupQuarantineSuffix
	restoreSourceNoFollow    = fsutil.OpenNoFollowFlag
)

type hookFS struct {
	afero.Fs
	open     func(string) (afero.File, error)
	openFile func(string, int, os.FileMode) (afero.File, error)
	stat     func(string) (os.FileInfo, error)
	rename   func(string, string) error
	remove   func(string) error
}

func (h *hookFS) Open(n string) (afero.File, error) {
	if h.open != nil {
		return h.open(n)
	}
	return h.Fs.Open(n)
}
func (h *hookFS) OpenFile(n string, f int, p os.FileMode) (afero.File, error) {
	if h.openFile != nil {
		return h.openFile(n, f, p)
	}
	return h.Fs.OpenFile(n, f, p)
}
func (h *hookFS) Stat(n string) (os.FileInfo, error) {
	if h.stat != nil {
		return h.stat(n)
	}
	return h.Fs.Stat(n)
}
func (h *hookFS) Rename(o, n string) error {
	if h.rename != nil {
		return h.rename(o, n)
	}
	return h.Fs.Rename(o, n)
}
func (h *hookFS) Remove(n string) error {
	if h.remove != nil {
		return h.remove(n)
	}
	return h.Fs.Remove(n)
}

type hookLstaterFS struct {
	hookFS
	lstat func(string) (os.FileInfo, bool, error)
}

func (h *hookLstaterFS) LstatIfPossible(n string) (os.FileInfo, bool, error) {
	if h.lstat != nil {
		return h.lstat(n)
	}
	return baseLstat(h.Fs, n)
}
func baseLstat(fs afero.Fs, n string) (os.FileInfo, bool, error) {
	if ls, ok := fs.(afero.Lstater); ok {
		return ls.LstatIfPossible(n)
	}
	info, err := fs.Stat(n)
	return info, false, err
}

type hookFile struct {
	afero.File
	stat  func() (os.FileInfo, error)
	read  func([]byte) (int, error)
	write func([]byte) (int, error)
	close func() error
}

func (f *hookFile) Stat() (os.FileInfo, error) {
	if f.stat != nil {
		return f.stat()
	}
	return f.File.Stat()
}
func (f *hookFile) Read(p []byte) (int, error) {
	if f.read != nil {
		return f.read(p)
	}
	return f.File.Read(p)
}
func (f *hookFile) Write(p []byte) (int, error) {
	if f.write != nil {
		return f.write(p)
	}
	return f.File.Write(p)
}
func (f *hookFile) Close() error {
	if f.close != nil {
		return f.close()
	}
	return f.File.Close()
}

type replacementRecord struct{ replacedPath, backupPath string }
type pendingRecord struct{ replacedPath, backupPath, kind string }
type mockLedger struct {
	mu                                sync.Mutex
	records, released                 []replacementRecord
	pendings                          []pendingRecord
	recorded, confirmed, releaseCalls int
	marks                             int
	recordErr, confirmErr, releaseErr error
	markErr                           error
	recordHook, confirmHook           func()
	releaseHook                       func(string) error
	fs                                afero.Fs
}

func (l *mockLedger) RecordReplacement(_ context.Context, _, replacedPath, backupPath string, _ ...models.ReplacementBackupFacts) error {
	if l.recordHook != nil {
		l.recordHook()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recorded++
	if l.recordErr != nil {
		return l.recordErr
	}
	l.records = append(l.records, replacementRecord{replacedPath, backupPath})
	return nil
}
func (l *mockLedger) ConfirmReplacement(context.Context, string, string, string) error {
	if l.confirmHook != nil {
		l.confirmHook()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.confirmed++
	return l.confirmErr
}
func (l *mockLedger) MarkReplacementRestorePendingKind(_ context.Context, _, replacedPath, backupPath, kind string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.marks++
	if l.markErr != nil {
		return l.markErr
	}
	l.pendings = append(l.pendings, pendingRecord{replacedPath, backupPath, kind})
	return nil
}
func (l *mockLedger) ReleaseReplacement(_ context.Context, _, replacedPath, backupPath string) error {
	l.mu.Lock()
	l.releaseCalls++
	hook, relErr := l.releaseHook, l.releaseErr
	l.mu.Unlock()
	if hook != nil {
		return hook(backupPath)
	}
	if relErr != nil {
		return relErr
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.released = append(l.released, replacementRecord{replacedPath, backupPath})
	for i, r := range l.records {
		if r.replacedPath == replacedPath && r.backupPath == backupPath {
			l.records = append(l.records[:i], l.records[i+1:]...)
			break
		}
	}
	return nil
}
func (l *mockLedger) get() []replacementRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]replacementRecord(nil), l.records...)
}
func (l *mockLedger) getReleased() []replacementRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]replacementRecord(nil), l.released...)
}
func (l *mockLedger) getPendings() []pendingRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]pendingRecord(nil), l.pendings...)
}
func (l *mockLedger) firstRecord() replacementRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.records[0]
}
func (l *mockLedger) counts() (int, int, int, int, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.recorded, l.confirmed, l.releaseCalls, l.marks, len(l.pendings)
}

type frozenFileInfo struct {
	os.FileInfo
	size    int64
	modTime time.Time
}

func (f frozenFileInfo) Size() int64        { return f.size }
func (f frozenFileInfo) ModTime() time.Time { return f.modTime }

type modeInfo struct {
	os.FileInfo
	mode os.FileMode
}

func (i modeInfo) Mode() os.FileMode { return i.mode }

type substInfo struct{ os.FileInfo }

func (substInfo) Size() int64 { return 9999 }

type failReader struct{ err error }

func (r *failReader) Read([]byte) (int, error) { return 0, r.err }

type stubHTTPClient struct {
	fn func(*http.Request) (*http.Response, error)
}

func (c stubHTTPClient) Do(req *http.Request) (*http.Response, error) { return c.fn(req) }

func stub[T any](t *testing.T, p *T, v T) {
	t.Helper()
	prev := *p
	*p = v
	t.Cleanup(func() { *p = prev })
}
func nativePath(p string) string { return filepath.FromSlash(p) }
func pathEq(a, b string) bool    { return filepath.Clean(a) == filepath.Clean(b) }
func sha256Hex(b []byte) string  { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func mustRead(t *testing.T, fs afero.Fs, p string) []byte {
	t.Helper()
	b, err := afero.ReadFile(fs, p)
	require.NoError(t, err)
	return b
}
func mustReadOS(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	require.NoError(t, err)
	return b
}
func mustWrite(t *testing.T, fs afero.Fs, p, s string) {
	t.Helper()
	require.NoError(t, afero.WriteFile(fs, p, []byte(s), 0o644))
}
func mustWriteAll(t *testing.T, fs afero.Fs, p, s string) {
	t.Helper()
	require.NoError(t, fs.MkdirAll(filepath.Dir(p), 0o755))
	mustWrite(t, fs, p, s)
}
func mustWriteOS(t *testing.T, p, s string) {
	t.Helper()
	require.NoError(t, os.WriteFile(p, []byte(s), 0o644))
}
func mustStat(t *testing.T, fs afero.Fs, p string) os.FileInfo {
	t.Helper()
	i, err := fs.Stat(p)
	require.NoError(t, err)
	return i
}
func mustLstat(t *testing.T, p string) os.FileInfo {
	t.Helper()
	i, err := os.Lstat(p)
	require.NoError(t, err)
	return i
}
func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
}
func requireMissing(t *testing.T, fs afero.Fs, p string) {
	t.Helper()
	_, err := fs.Stat(p)
	require.True(t, os.IsNotExist(err), "expected %s missing, got %v", p, err)
}
func requireMissingOS(t *testing.T, p string) {
	t.Helper()
	_, err := os.Lstat(p)
	require.True(t, os.IsNotExist(err), "expected %s missing, got %v", p, err)
}
func requireBody(t *testing.T, fs afero.Fs, p, want string) {
	t.Helper()
	require.Equal(t, want, string(mustRead(t, fs, p)))
}
func requireBodyOS(t *testing.T, p, want string) {
	t.Helper()
	require.Equal(t, want, string(mustReadOS(t, p)))
}
func swapFile(t *testing.T, fs afero.Fs, p, body string) {
	t.Helper()
	_ = fs.Remove(p)
	mustWrite(t, fs, p, body)
}
func dirNames(t *testing.T, fs afero.Fs, dir string) []string {
	t.Helper()
	entries, err := afero.ReadDir(fs, dir)
	require.NoError(t, err)
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names
}

func newOpenFS(base afero.Fs, fn func(string) (afero.File, error)) *hookFS {
	return &hookFS{Fs: base, open: fn}
}
func newOpenFileFS(base afero.Fs, fn func(string, int, os.FileMode) (afero.File, error)) *hookFS {
	return &hookFS{Fs: base, openFile: fn}
}
func newStatFS(base afero.Fs, fn func(string) (os.FileInfo, error)) *hookFS {
	return &hookFS{Fs: base, stat: fn}
}
func newRenameFS(base afero.Fs, fn func(string, string) error) *hookFS {
	return &hookFS{Fs: base, rename: fn}
}
func newLstatFS(base afero.Fs, fn func(string) (os.FileInfo, bool, error)) *hookLstaterFS {
	return &hookLstaterFS{hookFS: hookFS{Fs: base}, lstat: fn}
}
func wrapOpenFile(base afero.Fs, match func(string, int) bool, wrap func(string, afero.File) afero.File) *hookFS {
	return newOpenFileFS(base, func(n string, f int, p os.FileMode) (afero.File, error) {
		fh, err := base.OpenFile(n, f, p)
		if err != nil || (match != nil && !match(n, f)) {
			return fh, err
		}
		return wrap(n, fh), nil
	})
}
func newCloseSwapFS(base afero.Fs, match func(string, int) bool, body string, swaps int) (*hookFS, *[]string) {
	var swapped []string
	return wrapOpenFile(base, func(n string, f int) bool { return swaps != 0 && match(n, f) }, func(n string, fh afero.File) afero.File {
		swapped = append(swapped, n)
		if swaps > 0 {
			swaps--
		}
		return &hookFile{File: fh, close: func() error {
			if err := fh.Close(); err != nil {
				return err
			}
			_ = base.Remove(n)
			return afero.WriteFile(base, n, []byte(body), 0o600)
		}}
	}), &swapped
}
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	t.Cleanup(logging.SetOutput(&buf))
	return &buf
}
func newLockedDownloader(fs afero.Fs) *Downloader {
	return NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
}
func newMemDL(client httpclient.HTTPClient, cfg *Config) *Downloader {
	if cfg == nil {
		cfg = &Config{}
	}
	return NewDownloader(client, afero.NewMemMapFs(), cfg, nil)
}
func posterCfg() *Config {
	return &Config{DownloadPoster: true, MediaFormatConfig: organizer.MediaFormatConfig{PosterFormat: "<ID>-poster.jpg"}}
}
func serveBytes(t *testing.T, ct string, payload []byte) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		if ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		_, _ = w.Write(payload)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}
func encodeSolidJPEG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), &image.Uniform{C: c}, image.Point{}, draw.Src)
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}))
	return buf.Bytes()
}
func serveJPEG(t *testing.T, w, h int, c color.RGBA) *httptest.Server {
	t.Helper()
	srv, _ := serveBytes(t, "image/jpeg", encodeSolidJPEG(t, w, h, c))
	return srv
}
func twoToneSourceBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 1000, 600))
	for y := 0; y < 600; y++ {
		for x := 0; x < 1000; x++ {
			if x < 500 {
				img.Set(x, y, color.Black)
			} else {
				img.Set(x, y, color.White)
			}
		}
	}
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}))
	return buf.Bytes()
}
func noisyJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	rng, img := rand.New(rand.NewSource(1)), image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(rng.Intn(256)), uint8(rng.Intn(256)), uint8(rng.Intn(256)), 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: 100}))
	return buf.Bytes()
}
func newStatErrorFS(base afero.Fs, path string, err error) *hookFS {
	return newStatFS(base, func(n string) (os.FileInfo, error) {
		if pathEq(n, nativePath(path)) {
			return nil, err
		}
		return base.Stat(n)
	})
}
func newLstatFailFS(base afero.Fs, err error) *hookLstaterFS {
	return newLstatFS(base, func(string) (os.FileInfo, bool, error) { return nil, false, err })
}
func newStatFailOpenFileFS(base afero.Fs, err error) *hookFS {
	return wrapOpenFile(base, nil, func(_ string, f afero.File) afero.File {
		return &hookFile{File: f, stat: func() (os.FileInfo, error) { return nil, err }}
	})
}
func newSubstFS(base afero.Fs) *hookFS {
	return wrapOpenFile(base, nil, func(_ string, f afero.File) afero.File {
		return &hookFile{File: f, stat: func() (os.FileInfo, error) {
			info, err := f.Stat()
			if err != nil {
				return nil, err
			}
			return substInfo{FileInfo: info}, nil
		}}
	})
}
func newPublishCompletedRenameFS(base afero.Fs, dest string, err error) *hookFS {
	return newRenameFS(base, func(o, n string) error {
		if pathEq(n, dest) {
			if rerr := base.Rename(o, n); rerr != nil {
				return rerr
			}
			return err
		}
		return base.Rename(o, n)
	})
}
func failRenameWhen(base afero.Fs, match func(string, string) bool, err error) *hookFS {
	return newRenameFS(base, func(o, n string) error {
		if match(o, n) {
			return err
		}
		return base.Rename(o, n)
	})
}
func failOpenFileWhen(base afero.Fs, match func(string, int) bool, err error) *hookFS {
	return newOpenFileFS(base, func(n string, f int, p os.FileMode) (afero.File, error) {
		if match(n, f) {
			return nil, err
		}
		return base.OpenFile(n, f, p)
	})
}
func failLstatWhen(base afero.Fs, match func(string) bool, err error) *hookLstaterFS {
	return newLstatFS(base, func(n string) (os.FileInfo, bool, error) {
		if match(n) {
			return nil, true, err
		}
		return baseLstat(base, n)
	})
}
func resetBackupOrdinal(t *testing.T) {
	t.Helper()
	prev := backupOrdinal.Load()
	backupOrdinal.Store(0)
	t.Cleanup(func() { backupOrdinal.Store(prev) })
}
func backupCandidate(dest, opID string, ord uint64) string {
	return fsutil.HiddenSiblingPath(dest, backupSuffixForDest+"."+sha1hex8(opID)+"."+strconv.FormatUint(ord, 16))
}
func stageWithHandle(t *testing.T, fs afero.Fs, dir, body string) (string, string, stagedInstallProvenance) {
	t.Helper()
	staged, dest := filepath.Join(dir, ".staged-download"), filepath.Join(dir, "poster.jpg")
	mustWriteAll(t, fs, staged, body)
	fh, err := fs.Open(staged)
	require.NoError(t, err)
	info, err := fh.Stat()
	require.NoError(t, err)
	return staged, dest, stagedInstallProvenance{identity: installedIdentityFromFileInfo(info), handle: fh}
}
func assertNoUniqueTemps(t *testing.T, fs afero.Fs, dir string) {
	t.Helper()
	for _, name := range dirNames(t, fs, dir) {
		for _, sfx := range []string{".tmp", ".full.tmp", ".crop.tmp"} {
			assert.False(t, strings.HasSuffix(name, sfx), "temp remains: %s", filepath.Join(dir, name))
		}
	}
}

type mockReadCloser struct {
	data     []byte
	pos      int
	closed   atomic.Bool
	delay    time.Duration
	zeroByte bool
	done     chan struct{}
}

func newMockReadCloser(data []byte, delay time.Duration) *mockReadCloser {
	return &mockReadCloser{data: data, delay: delay, done: make(chan struct{})}
}
func (m *mockReadCloser) Read(p []byte) (int, error) {
	if m.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	if m.delay > 0 {
		select {
		case <-time.After(m.delay):
		case <-m.done:
			return 0, io.ErrClosedPipe
		}
	}
	if m.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	if m.zeroByte {
		return 0, nil
	}
	if m.pos >= len(m.data) {
		return 0, io.EOF
	}
	n := copy(p, m.data[m.pos:])
	m.pos += n
	return n, nil
}
func (m *mockReadCloser) Close() error {
	if m.closed.CompareAndSwap(false, true) {
		close(m.done)
	}
	return nil
}
