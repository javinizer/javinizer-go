package file

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
)

type ffmpegCall struct {
	args  []string
	stdin bool
}

type thumbFixture struct {
	library, tempDir string
	router           *gin.Engine
	thumb            *thumbnailer
	calls            []ffmpegCall
}

func newThumbFixture(t *testing.T) *thumbFixture {
	t.Helper()
	f := &thumbFixture{library: t.TempDir(), tempDir: t.TempDir()}
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{f.library}
	cfg.System.TempDir = f.tempDir
	f.thumb = newThumbnailer()
	f.thumb.findFFmpeg = func() (string, error) { return "ffmpeg", nil }
	f.thumb.probeDuration = func(context.Context, string) float64 { return 100 }
	f.thumb.runFFmpeg = func(_ context.Context, _ string, args []string, stdin *os.File) ([]byte, error) {
		f.calls = append(f.calls, ffmpegCall{args: args, stdin: stdin != nil})
		return []byte("\xff\xd8\xff\xe0frame"), nil
	}
	f.router = gin.New()
	f.router.GET("/thumb", f.thumb.handler(testkit.GetTestRuntime(newTestDepsFromConfig(cfg))))
	return f
}

func (f *thumbFixture) get(t *testing.T, path, size string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	q := url.Values{}
	if path != "" {
		q.Set("path", path)
	}
	if size != "" {
		q.Set("size", size)
	}
	req := httptest.NewRequest(http.MethodGet, "/thumb?"+q.Encode(), nil)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	return w
}

func writePNG(t *testing.T, path string, w, h int) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := range w {
		for y := range h {
			img.Set(x, y, color.RGBA{uint8(x), uint8(y), 128, 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	require.NoError(t, os.WriteFile(path, buf.Bytes(), 0o644))
}

func seekArg(args []string) string {
	for i, a := range args {
		if a == "-ss" && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func TestServeThumbnail_ImagesAndValidation(t *testing.T) {
	f := newThumbFixture(t)
	src := filepath.Join(f.library, "cover.png")
	writePNG(t, src, 800, 600)
	w := f.get(t, src, "128")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "image/jpeg", w.Header().Get("Content-Type"))
	assert.Equal(t, "private, max-age=86400", w.Header().Get("Cache-Control"))
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(w.Body.Bytes()))
	require.NoError(t, err)
	assert.Equal(t, 128, cfg.Width)
	assert.Equal(t, 96, cfg.Height)
	cached, err := filepath.Glob(filepath.Join(f.tempDir, "image-cache", thumbnailCacheShard, "*.jpg"))
	require.NoError(t, err)
	require.Len(t, cached, 1)
	require.NoError(t, os.WriteFile(cached[0], []byte("\xff\xd8\xff\xe0cached"), 0o644))
	assert.Equal(t, "\xff\xd8\xff\xe0cached", f.get(t, src, "128").Body.String())
	require.NotEmpty(t, w.Header().Get("ETag"))
	assert.Equal(t, http.StatusNotModified, f.get(t, src, "128", "If-None-Match", w.Header().Get("ETag")).Code)

	tiny := filepath.Join(f.library, "tiny.png")
	writePNG(t, tiny, 40, 30)
	wt := f.get(t, tiny, "")
	require.Equal(t, http.StatusOK, wt.Code)
	assert.Equal(t, "image/png", wt.Header().Get("Content-Type"))
	orig, err := os.ReadFile(tiny)
	require.NoError(t, err)
	assert.Equal(t, orig, wt.Body.Bytes())

	outside := t.TempDir()
	writePNG(t, filepath.Join(outside, "secret.png"), 10, 10)
	require.NoError(t, os.WriteFile(filepath.Join(f.library, "notes.txt"), []byte("x"), 0o644))
	require.NoError(t, os.Mkdir(filepath.Join(f.library, "folder.jpg"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(f.library, "broken.jpg"), []byte("not an image"), 0o644))
	for _, tc := range []struct {
		name, path string
		want       int
	}{
		{"missing path", "", http.StatusBadRequest},
		{"filesystem root", string(filepath.Separator), http.StatusBadRequest},
		{"directory path", f.library + string(filepath.Separator), http.StatusNotFound},
		{"unsupported extension", filepath.Join(f.library, "notes.txt"), http.StatusNotFound},
		{"missing file", filepath.Join(f.library, "missing.jpg"), http.StatusNotFound},
		{"directory with image extension", filepath.Join(f.library, "folder.jpg"), http.StatusNotFound},
		{"undecodable image", filepath.Join(f.library, "broken.jpg"), http.StatusNotFound},
		{"outside allowed directories", filepath.Join(outside, "secret.png"), http.StatusForbidden},
		{"parent traversal", filepath.Join(f.library, "..", filepath.Base(outside), "secret.png"), http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.want, f.get(t, tc.path, "").Code) })
	}

	if runtime.GOOS != "windows" {
		link := filepath.Join(f.library, "leak.png")
		require.NoError(t, os.Symlink(filepath.Join(outside, "secret.png"), link))
		assert.Equal(t, http.StatusNotFound, f.get(t, link, "").Code)
		if os.Geteuid() != 0 {
			locked := filepath.Join(f.library, "locked")
			require.NoError(t, os.Mkdir(locked, 0o755))
			writePNG(t, filepath.Join(locked, "a.png"), 10, 10)
			require.NoError(t, os.Chmod(locked, 0))
			t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
			assert.Equal(t, http.StatusNotFound, f.get(t, filepath.Join(locked, "a.png"), "").Code)
		}
	}
}

func TestServeThumbnail_Video(t *testing.T) {
	f := newThumbFixture(t)
	src := filepath.Join(f.library, "ABC-123.mp4")
	require.NoError(t, os.WriteFile(src, []byte("video"), 0o644))
	w := f.get(t, src, "200")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "image/jpeg", w.Header().Get("Content-Type"))
	require.Len(t, f.calls, 1)
	assert.Equal(t, "10.00", seekArg(f.calls[0].args))
	assert.Contains(t, strings.Join(f.calls[0].args, " "), "scale=200:200:force_original_aspect_ratio=decrease")
	if runtime.GOOS != "windows" {
		assert.True(t, f.calls[0].stdin)
		assert.Contains(t, f.calls[0].args, "/dev/stdin")
	}
	require.Equal(t, http.StatusOK, f.get(t, src, "200").Code)
	assert.Len(t, f.calls, 1)

	for _, tc := range []struct {
		name  string
		setup func(*thumbFixture)
		want  int
		check func(*testing.T, *thumbFixture)
	}{
		{"unknown duration fallback", func(fx *thumbFixture) { fx.thumb.probeDuration = func(context.Context, string) float64 { return 0 } }, 200, func(t *testing.T, fx *thumbFixture) { assert.Equal(t, "30.00", seekArg(fx.calls[0].args)) }},
		{"short clip retries first frame", func(fx *thumbFixture) {
			fx.thumb.runFFmpeg = func(_ context.Context, _ string, args []string, _ *os.File) ([]byte, error) {
				fx.calls = append(fx.calls, ffmpegCall{args: args})
				if seekArg(args) != "0.00" {
					return nil, nil
				}
				return []byte("\xff\xd8\xff\xe0first"), nil
			}
		}, 200, func(t *testing.T, fx *thumbFixture) {
			require.Len(t, fx.calls, 2)
			assert.Equal(t, "0.00", seekArg(fx.calls[1].args))
		}},
		{"ffmpeg failure", func(fx *thumbFixture) {
			fx.thumb.runFFmpeg = func(context.Context, string, []string, *os.File) ([]byte, error) { return nil, errors.New("boom") }
		}, 404, nil},
		{"empty output", func(fx *thumbFixture) {
			fx.thumb.runFFmpeg = func(context.Context, string, []string, *os.File) ([]byte, error) { return nil, nil }
		}, 404, nil},
		{"missing ffmpeg", func(fx *thumbFixture) {
			fx.thumb.findFFmpeg = func() (string, error) { return "", errFFmpegNotFound }
		}, 404, func(t *testing.T, fx *thumbFixture) { assert.Empty(t, fx.calls) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newThumbFixture(t)
			tc.setup(fx)
			p := filepath.Join(fx.library, "v.mp4")
			require.NoError(t, os.WriteFile(p, []byte("video"), 0o644))
			assert.Equal(t, tc.want, fx.get(t, p, "").Code)
			if tc.check != nil {
				tc.check(t, fx)
			}
		})
	}
}

func TestThumbnailInternals(t *testing.T) {
	t.Run("slots and cancellation", func(t *testing.T) {
		slots := make(chan struct{}, 1)
		release, err := acquire(context.Background(), slots)
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		_, err = acquire(ctx, slots)
		assert.ErrorIs(t, err, context.DeadlineExceeded)
		release()
		again, err := acquire(context.Background(), slots)
		require.NoError(t, err)
		again()
	})

	t.Run("lookupFFmpeg", func(t *testing.T) {
		find := lookupFFmpeg(ffmpegFallbackPaths)
		p1, err1 := find()
		p2, err2 := find()
		assert.Equal(t, p1, p2)
		assert.Equal(t, err1, err2)
		t.Setenv("PATH", "")
		dir := t.TempDir()
		asDir, fake := filepath.Join(dir, "dir"), filepath.Join(dir, "ffmpeg")
		require.NoError(t, os.Mkdir(asDir, 0o755))
		require.NoError(t, os.WriteFile(fake, []byte("bin"), 0o755))
		got, err := lookupFFmpeg([]string{filepath.Join(dir, "missing"), asDir, fake})()
		require.NoError(t, err)
		assert.Equal(t, fake, got)
		_, err = lookupFFmpeg([]string{filepath.Join(dir, "missing"), asDir})()
		assert.ErrorIs(t, err, errFFmpegNotFound)
	})

	t.Run("probeVideoDuration", func(t *testing.T) {
		le := binary.LittleEndian
		avih := make([]byte, 56)
		le.PutUint32(avih[0:], 40000)
		le.PutUint32(avih[16:], 250)
		le.PutUint32(avih[24:], 1)
		le.PutUint32(avih[32:], 320)
		le.PutUint32(avih[36:], 180)
		hdrl := slices.Concat([]byte("hdrlavih"), le.AppendUint32(nil, 56), avih)
		body := slices.Concat([]byte("AVI LIST"), le.AppendUint32(nil, uint32(len(hdrl))), hdrl)
		avi := filepath.Join(t.TempDir(), "clip.avi")
		require.NoError(t, os.WriteFile(avi, slices.Concat([]byte("RIFF"), le.AppendUint32(nil, uint32(len(body))), body), 0o644))
		assert.InDelta(t, 10.0, probeVideoDuration(context.Background(), avi), 0.01)
		assert.Zero(t, probeVideoDuration(context.Background(), filepath.Join(t.TempDir(), "missing.mp4")))
	})

	t.Run("image failures", func(t *testing.T) {
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := (&thumbnailer{imageSlots: make(chan struct{})}).imageThumbnail(canceled, strings.NewReader("x"), 128)
		assert.ErrorIs(t, err, context.Canceled)
		th := newThumbnailer()
		_, err = th.imageThumbnail(context.Background(), iotest.ErrReader(errors.New("disk gone")), 128)
		assert.ErrorContains(t, err, "read image: disk gone")
		_, err = th.imageThumbnail(context.Background(), io.LimitReader(zeroReader{}, thumbnailMaxImageBytes+1), 128)
		assert.ErrorContains(t, err, "image exceeds")
	})

	t.Run("video input and failures", func(t *testing.T) {
		openVideo := func(t *testing.T, f *thumbFixture) (*os.File, string) {
			src := filepath.Join(f.library, "v.mp4")
			require.NoError(t, os.WriteFile(src, []byte("video"), 0o644))
			file, err := os.Open(src)
			require.NoError(t, err)
			t.Cleanup(func() { _ = file.Close() })
			return file, src
		}
		f := newThumbFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		attempts := 0
		f.thumb.runFFmpeg = func(context.Context, string, []string, *os.File) ([]byte, error) {
			attempts++
			cancel()
			return nil, errors.New("killed")
		}
		file, src := openVideo(t, f)
		_, err := f.thumb.videoThumbnail(ctx, file, src, 128)
		assert.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, 1, attempts)

		fBusy := newThumbFixture(t)
		fBusy.thumb.videoSlots = make(chan struct{})
		file2, src2 := openVideo(t, fBusy)
		c2, cancel2 := context.WithCancel(context.Background())
		cancel2()
		_, err = fBusy.thumb.videoThumbnail(c2, file2, src2, 128)
		assert.ErrorIs(t, err, context.Canceled)
		assert.Empty(t, fBusy.calls)

		prev := videoInputFromStdin
		t.Cleanup(func() { videoInputFromStdin = prev })
		videoInputFromStdin = true
		fRewind := newThumbFixture(t)
		file3, src3 := openVideo(t, fRewind)
		require.NoError(t, file3.Close())
		_, err = fRewind.thumb.videoThumbnail(context.Background(), file3, src3, 128)
		assert.ErrorContains(t, err, "rewind video")

		videoInputFromStdin = false
		fPath := newThumbFixture(t)
		file4, src4 := openVideo(t, fPath)
		out, err := fPath.thumb.videoThumbnail(context.Background(), file4, src4, 128)
		require.NoError(t, err)
		assert.NotEmpty(t, out)
		require.Len(t, fPath.calls, 1)
		assert.False(t, fPath.calls[0].stdin)
		assert.Contains(t, fPath.calls[0].args, src4)
	})
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

type faultFs struct {
	afero.Fs
	failMkdir, failOpen               string
	failCreate, failWrite, failRename bool
}

type failingWriteFile struct{ afero.File }

func (failingWriteFile) Write([]byte) (int, error) { return 0, errors.New("disk full") }
func (fs *faultFs) MkdirAll(p string, perm os.FileMode) error {
	if p == fs.failMkdir {
		return errors.New("mkdir denied")
	}
	return fs.Fs.MkdirAll(p, perm)
}
func (fs *faultFs) Open(name string) (afero.File, error) {
	if name == fs.failOpen {
		return nil, errors.New("open denied")
	}
	return fs.Fs.Open(name)
}
func (fs *faultFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if fs.failCreate {
		return nil, errors.New("create denied")
	}
	f, err := fs.Fs.OpenFile(name, flag, perm)
	if err == nil && fs.failWrite {
		return failingWriteFile{f}, nil
	}
	return f, err
}
func (fs *faultFs) Rename(o, n string) error {
	if fs.failRename {
		return errors.New("rename denied")
	}
	return fs.Fs.Rename(o, n)
}

func TestWriteThumbnailCache(t *testing.T) {
	tempDir := filepath.FromSlash("/tmp-cache")
	cacheRoot := filepath.Join(tempDir, "image-cache")
	shard := filepath.Join(cacheRoot, thumbnailCacheShard)
	cachePath := filepath.Join(shard, "k.jpg")
	for _, tc := range []struct {
		name string
		fs   func(afero.Fs) *faultFs
	}{
		{"staging dir", func(b afero.Fs) *faultFs { return &faultFs{Fs: b, failMkdir: filepath.Join(cacheRoot, ".tmp")} }},
		{"shard dir", func(b afero.Fs) *faultFs { return &faultFs{Fs: b, failMkdir: shard} }},
		{"staged file", func(b afero.Fs) *faultFs { return &faultFs{Fs: b, failCreate: true} }},
		{"write", func(b afero.Fs) *faultFs { return &faultFs{Fs: b, failWrite: true} }},
		{"rename", func(b afero.Fs) *faultFs { return &faultFs{Fs: b, failRename: true} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := afero.NewMemMapFs()
			newThumbnailer().writeCache(tc.fs(base), &core.TempNarrowConfig{TempDir: tempDir}, cachePath, []byte("jpeg"))
			exists, err := afero.Exists(base, cachePath)
			require.NoError(t, err)
			assert.False(t, exists)
			staged, _ := afero.ReadDir(base, filepath.Join(cacheRoot, ".tmp"))
			assert.Empty(t, staged)
		})
	}
	base := afero.NewMemMapFs()
	newThumbnailer().writeCache(base, &core.TempNarrowConfig{}, cachePath, []byte("jpeg"))
	entries, _ := afero.ReadDir(base, "/")
	assert.Empty(t, entries)

	evict := func(fs afero.Fs, limitMB int) {
		th := newThumbnailer()
		th.writes.Store(thumbnailEvictEveryWrite - 1)
		th.writeCache(fs, &core.TempNarrowConfig{TempDir: tempDir, ImageCacheMaxSizeMB: limitMB}, filepath.Join(shard, "new.jpg"), []byte("jpeg"))
	}
	seed := func(t *testing.T, fs afero.Fs) string {
		old := filepath.Join(shard, "old.jpg")
		require.NoError(t, afero.WriteFile(fs, old, make([]byte, 2<<20), 0o644))
		return old
	}
	fs1 := afero.NewMemMapFs()
	old1 := seed(t, fs1)
	evict(fs1, 1)
	e, _ := afero.Exists(fs1, old1)
	assert.False(t, e)
	e, _ = afero.Exists(fs1, filepath.Join(shard, "new.jpg"))
	assert.True(t, e)

	fs2 := afero.NewMemMapFs()
	old2 := seed(t, fs2)
	evict(fs2, 0)
	e, _ = afero.Exists(fs2, old2)
	assert.True(t, e)

	fs3 := afero.NewMemMapFs()
	evict(&faultFs{Fs: fs3, failOpen: cacheRoot}, 1)
	e, _ = afero.Exists(fs3, filepath.Join(shard, "new.jpg"))
	assert.True(t, e)
}

func TestRunFFmpegProcess(t *testing.T) {
	switch os.Getenv("THUMBNAIL_FAKE_FFMPEG") {
	case "echo":
		_, _ = io.Copy(os.Stdout, os.Stdin)
		os.Exit(0)
	case "fail":
		_, _ = os.Stderr.WriteString("bad input\n")
		os.Exit(1)
	}
	exe, err := os.Executable()
	require.NoError(t, err)
	args := []string{"-test.run=^TestRunFFmpegProcess$"}
	src := filepath.Join(t.TempDir(), "in.mp4")
	require.NoError(t, os.WriteFile(src, []byte("frame-bytes"), 0o644))
	stdin, err := os.Open(src)
	require.NoError(t, err)
	defer func() { _ = stdin.Close() }()
	t.Setenv("THUMBNAIL_FAKE_FFMPEG", "echo")
	out, err := runFFmpegProcess(context.Background(), exe, args, stdin)
	require.NoError(t, err)
	assert.Equal(t, "frame-bytes", string(out))
	t.Setenv("THUMBNAIL_FAKE_FFMPEG", "fail")
	_, err = runFFmpegProcess(context.Background(), exe, args, nil)
	assert.ErrorContains(t, err, "bad input")
}
