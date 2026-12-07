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
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type ffmpegCall struct {
	args  []string
	stdin bool
}

type thumbFixture struct {
	library string
	tempDir string
	router  *gin.Engine
	thumb   *thumbnailer
	calls   []ffmpegCall
}

func newThumbFixture(t *testing.T) *thumbFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	f := &thumbFixture{library: t.TempDir(), tempDir: t.TempDir()}
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{f.library}
	cfg.System.TempDir = f.tempDir
	deps := newTestDepsFromConfig(cfg)

	f.thumb = newThumbnailer()
	f.thumb.findFFmpeg = func() (string, error) { return "ffmpeg", nil }
	f.thumb.probeDuration = func(context.Context, string) float64 { return 100 }
	f.thumb.runFFmpeg = func(_ context.Context, _ string, args []string, stdin *os.File) ([]byte, error) {
		f.calls = append(f.calls, ffmpegCall{args: args, stdin: stdin != nil})
		return []byte("\xff\xd8\xff\xe0frame"), nil
	}
	f.router = gin.New()
	f.router.GET("/thumb", f.thumb.handler(testkit.GetTestRuntime(deps)))
	return f
}

func (f *thumbFixture) get(t *testing.T, path string, size string, headers ...string) *httptest.ResponseRecorder {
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
	for x := 0; x < w; x++ {
		for y := 0; y < h; y++ {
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

func TestServeThumbnail_ImageResizedAndCached(t *testing.T) {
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
	again := f.get(t, src, "128")
	require.Equal(t, http.StatusOK, again.Code)
	assert.Equal(t, "\xff\xd8\xff\xe0cached", again.Body.String())

	etag := w.Header().Get("ETag")
	require.NotEmpty(t, etag)
	notModified := f.get(t, src, "128", "If-None-Match", etag)
	assert.Equal(t, http.StatusNotModified, notModified.Code)
}

func TestServeThumbnail_SmallImageServedUnchanged(t *testing.T) {
	f := newThumbFixture(t)
	src := filepath.Join(f.library, "tiny.png")
	writePNG(t, src, 40, 30)
	w := f.get(t, src, "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "image/png", w.Header().Get("Content-Type"))
	original, err := os.ReadFile(src)
	require.NoError(t, err)
	assert.Equal(t, original, w.Body.Bytes())
}

func TestServeThumbnail_RequestValidation(t *testing.T) {
	f := newThumbFixture(t)
	outside := t.TempDir()
	writePNG(t, filepath.Join(outside, "secret.png"), 10, 10)
	require.NoError(t, os.WriteFile(filepath.Join(f.library, "notes.txt"), []byte("x"), 0o644))
	require.NoError(t, os.Mkdir(filepath.Join(f.library, "folder.jpg"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(f.library, "broken.jpg"), []byte("not an image"), 0o644))

	cases := []struct {
		name string
		path string
		want int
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
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := f.get(t, tc.path, "")
			assert.Equal(t, tc.want, w.Code, w.Body.String())
		})
	}
}

func TestServeThumbnail_SymlinkEscapeRejected(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privileges on Windows")
	}
	f := newThumbFixture(t)
	outside := t.TempDir()
	writePNG(t, filepath.Join(outside, "secret.png"), 10, 10)
	link := filepath.Join(f.library, "leak.png")
	require.NoError(t, os.Symlink(filepath.Join(outside, "secret.png"), link))
	w := f.get(t, link, "")
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestServeThumbnail_VideoFrame(t *testing.T) {
	f := newThumbFixture(t)
	src := filepath.Join(f.library, "ABC-123.mp4")
	require.NoError(t, os.WriteFile(src, []byte("video"), 0o644))

	w := f.get(t, src, "200")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "image/jpeg", w.Header().Get("Content-Type"))
	require.Len(t, f.calls, 1)
	assert.Equal(t, "10.00", seekArg(f.calls[0].args), "seeks 10%% into a 100s video")
	assert.Contains(t, strings.Join(f.calls[0].args, " "), "scale=200:200:force_original_aspect_ratio=decrease")
	if runtime.GOOS != "windows" {
		assert.True(t, f.calls[0].stdin, "ffmpeg reads the validated descriptor")
		assert.Contains(t, f.calls[0].args, "/dev/stdin")
	}

	require.Equal(t, http.StatusOK, f.get(t, src, "200").Code)
	assert.Len(t, f.calls, 1)
}

func TestServeThumbnail_VideoSeekFallbacks(t *testing.T) {
	t.Run("unknown duration seeks to the fallback offset", func(t *testing.T) {
		f := newThumbFixture(t)
		f.thumb.probeDuration = func(context.Context, string) float64 { return 0 }
		src := filepath.Join(f.library, "a.mkv")
		require.NoError(t, os.WriteFile(src, []byte("video"), 0o644))
		require.Equal(t, http.StatusOK, f.get(t, src, "").Code)
		assert.Equal(t, "30.00", seekArg(f.calls[0].args))
	})

	t.Run("short clip retries from the first frame", func(t *testing.T) {
		f := newThumbFixture(t)
		attempts := 0
		f.thumb.runFFmpeg = func(_ context.Context, _ string, args []string, _ *os.File) ([]byte, error) {
			attempts++
			f.calls = append(f.calls, ffmpegCall{args: args})
			if seekArg(args) != "0.00" {
				return nil, nil
			}
			return []byte("\xff\xd8\xff\xe0first"), nil
		}
		src := filepath.Join(f.library, "b.mp4")
		require.NoError(t, os.WriteFile(src, []byte("video"), 0o644))
		w := f.get(t, src, "")
		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, 2, attempts)
		assert.Equal(t, "0.00", seekArg(f.calls[1].args))
	})

	t.Run("ffmpeg failure on every attempt returns 404", func(t *testing.T) {
		f := newThumbFixture(t)
		f.thumb.runFFmpeg = func(context.Context, string, []string, *os.File) ([]byte, error) {
			return nil, errors.New("boom")
		}
		src := filepath.Join(f.library, "c.mp4")
		require.NoError(t, os.WriteFile(src, []byte("video"), 0o644))
		assert.Equal(t, http.StatusNotFound, f.get(t, src, "").Code)
	})

	t.Run("empty output on every attempt returns 404", func(t *testing.T) {
		f := newThumbFixture(t)
		f.thumb.runFFmpeg = func(context.Context, string, []string, *os.File) ([]byte, error) { return nil, nil }
		src := filepath.Join(f.library, "d.mp4")
		require.NoError(t, os.WriteFile(src, []byte("video"), 0o644))
		assert.Equal(t, http.StatusNotFound, f.get(t, src, "").Code)
	})

	t.Run("missing ffmpeg returns 404", func(t *testing.T) {
		f := newThumbFixture(t)
		f.thumb.findFFmpeg = func() (string, error) { return "", errFFmpegNotFound }
		src := filepath.Join(f.library, "e.mp4")
		require.NoError(t, os.WriteFile(src, []byte("video"), 0o644))
		assert.Equal(t, http.StatusNotFound, f.get(t, src, "").Code)
		assert.Empty(t, f.calls)
	})
}

func TestVideoThumbnail_CanceledContext(t *testing.T) {
	f := newThumbFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	attempts := 0
	f.thumb.runFFmpeg = func(context.Context, string, []string, *os.File) ([]byte, error) {
		attempts++
		cancel()
		return nil, errors.New("killed")
	}
	src := filepath.Join(f.library, "f.mp4")
	require.NoError(t, os.WriteFile(src, []byte("video"), 0o644))
	file, err := os.Open(src)
	require.NoError(t, err)
	defer func() { _ = file.Close() }()
	_, err = f.thumb.videoThumbnail(ctx, file, src, 128)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, 1, attempts, "a canceled request does not retry")
}

func TestThumbnailSlots_RespectCancellation(t *testing.T) {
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
}

func TestParseThumbnailSize(t *testing.T) {
	cases := map[string]int{"": 256, "abc": 256, "-5": 256, "0": 256, "10": 64, "300": 300, "9000": 512}
	for raw, want := range cases {
		assert.Equal(t, want, parseThumbnailSize(raw), raw)
	}
}

func TestWriteThumbnailCache_EvictsPeriodically(t *testing.T) {
	f := newThumbFixture(t)
	src := filepath.Join(f.library, "g.png")
	writePNG(t, src, 300, 300)
	f.thumb.writes.Store(thumbnailEvictEveryWrite - 1)
	require.Equal(t, http.StatusOK, f.get(t, src, "").Code)
	assert.Equal(t, int64(thumbnailEvictEveryWrite), f.thumb.writes.Load())
	cached, err := filepath.Glob(filepath.Join(f.tempDir, "image-cache", thumbnailCacheShard, "*.jpg"))
	require.NoError(t, err)
	assert.Len(t, cached, 1, "the entry just written is protected from eviction")
}

func TestLookupFFmpeg_IsStable(t *testing.T) {
	find := lookupFFmpeg(ffmpegFallbackPaths)
	p1, err1 := find()
	p2, err2 := find()
	assert.Equal(t, p1, p2)
	assert.Equal(t, err1, err2)
}

func TestServeThumbnail_RealFFmpeg(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns ffmpeg")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	f := newThumbFixture(t)
	f.thumb.findFFmpeg = func() (string, error) { return ffmpeg, nil }
	f.thumb.runFFmpeg = runFFmpegProcess
	f.thumb.probeDuration = probeVideoDuration
	src := filepath.Join(f.library, "clip.mp4")
	gen := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-y", "-f", "lavfi",
		"-i", "testsrc=duration=4:size=320x180:rate=10", "-pix_fmt", "yuv420p", src)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Skipf("cannot synthesize test video: %v: %s", err, out)
	}
	w := f.get(t, src, "128")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(w.Body.Bytes()))
	require.NoError(t, err)
	assert.Equal(t, 128, cfg.Width)
	assert.Equal(t, 72, cfg.Height)
}

func TestFFmpegFrameArgs_PlaylistCannotReadOutsideFiles(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns ffmpeg")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	outside := filepath.Join(dir, "outside.ts")
	gen := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-y", "-f", "lavfi",
		"-i", "testsrc=duration=2:size=160x90:rate=10", "-pix_fmt", "yuv420p", "-f", "mpegts", outside)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Skipf("cannot synthesize test video: %v: %s", err, out)
	}
	playlist := filepath.Join(dir, "disguised.mp4")
	require.NoError(t, os.WriteFile(playlist, []byte(
		"#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXTINF:2.0,\n"+outside+"\n#EXT-X-ENDLIST\n"), 0o644))

	// Older ffmpeg builds detect HLS from file contents; forcing the demuxer
	// reproduces that on any build.
	asPlaylist := func(args []string) []string {
		i := slices.Index(args, "-i")
		return slices.Concat(args[:i], []string{"-f", "hls"}, args[i:])
	}
	args := ffmpegFrameArgs(playlist, 0, 128)

	w := slices.Index(args, "-format_whitelist")
	require.GreaterOrEqual(t, w, 0)
	unguarded := slices.Delete(slices.Clone(args), w, w+2)
	frame, err := runFFmpegProcess(context.Background(), ffmpeg, asPlaylist(unguarded), nil)
	require.NoError(t, err, "without the whitelist the playlist should reach the outside file")
	require.NotEmpty(t, frame)

	frame, err = runFFmpegProcess(context.Background(), ffmpeg, asPlaylist(args), nil)
	assert.Error(t, err)
	assert.Empty(t, frame)
}

func TestLookupFFmpeg_PrefersPath(t *testing.T) {
	dir := t.TempDir()
	name := "ffmpeg"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	fakeFFmpeg := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(fakeFFmpeg, []byte("bin"), 0o755))
	t.Setenv("PATH", dir)

	got, err := lookupFFmpeg(nil)()
	require.NoError(t, err)
	assert.Equal(t, fakeFFmpeg, got)
}

func TestLookupFFmpeg_FallsBackToKnownLocations(t *testing.T) {
	t.Setenv("PATH", "")
	dir := t.TempDir()
	asDir := filepath.Join(dir, "dir")
	require.NoError(t, os.Mkdir(asDir, 0o755))
	fakeFFmpeg := filepath.Join(dir, "ffmpeg")
	require.NoError(t, os.WriteFile(fakeFFmpeg, []byte("bin"), 0o755))

	got, err := lookupFFmpeg([]string{filepath.Join(dir, "missing"), asDir, fakeFFmpeg})()
	require.NoError(t, err)
	assert.Equal(t, fakeFFmpeg, got)

	_, err = lookupFFmpeg([]string{filepath.Join(dir, "missing"), asDir})()
	assert.ErrorIs(t, err, errFFmpegNotFound)
}

func TestProbeVideoDuration(t *testing.T) {
	le := binary.LittleEndian
	avih := make([]byte, 56)
	le.PutUint32(avih[0:], 40000) // microseconds per frame: 25 fps
	le.PutUint32(avih[16:], 250)  // total frames: 10 s
	le.PutUint32(avih[24:], 1)
	le.PutUint32(avih[32:], 320)
	le.PutUint32(avih[36:], 180)
	hdrl := slices.Concat([]byte("hdrlavih"), le.AppendUint32(nil, 56), avih)
	body := slices.Concat([]byte("AVI LIST"), le.AppendUint32(nil, uint32(len(hdrl))), hdrl)
	avi := filepath.Join(t.TempDir(), "clip.avi")
	require.NoError(t, os.WriteFile(avi, slices.Concat([]byte("RIFF"), le.AppendUint32(nil, uint32(len(body))), body), 0o644))

	assert.InDelta(t, 10.0, probeVideoDuration(context.Background(), avi), 0.01)
	assert.Zero(t, probeVideoDuration(context.Background(), filepath.Join(t.TempDir(), "missing.mp4")))
}

func TestServeThumbnail_UnopenableDirectory(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs POSIX permissions enforced for the test user")
	}
	f := newThumbFixture(t)
	locked := filepath.Join(f.library, "locked")
	require.NoError(t, os.Mkdir(locked, 0o755))
	writePNG(t, filepath.Join(locked, "a.png"), 10, 10)
	require.NoError(t, os.Chmod(locked, 0))
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	assert.Equal(t, http.StatusNotFound, f.get(t, filepath.Join(locked, "a.png"), "").Code)
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestImageThumbnail_Failures(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	busy := &thumbnailer{imageSlots: make(chan struct{})}
	_, err := busy.imageThumbnail(canceled, strings.NewReader("x"), 128)
	assert.ErrorIs(t, err, context.Canceled)

	th := newThumbnailer()
	_, err = th.imageThumbnail(context.Background(), iotest.ErrReader(errors.New("disk gone")), 128)
	assert.ErrorContains(t, err, "read image: disk gone")

	_, err = th.imageThumbnail(context.Background(), io.LimitReader(zeroReader{}, thumbnailMaxImageBytes+1), 128)
	assert.ErrorContains(t, err, "image exceeds")
}

func setVideoInputFromStdin(t *testing.T, v bool) {
	t.Helper()
	prev := videoInputFromStdin
	videoInputFromStdin = v
	t.Cleanup(func() { videoInputFromStdin = prev })
}

func TestVideoThumbnail_InputAndFailures(t *testing.T) {
	newVideo := func(t *testing.T, f *thumbFixture) (*os.File, string) {
		src := filepath.Join(f.library, "v.mp4")
		require.NoError(t, os.WriteFile(src, []byte("video"), 0o644))
		file, err := os.Open(src)
		require.NoError(t, err)
		t.Cleanup(func() { _ = file.Close() })
		return file, src
	}

	t.Run("busy slots honor cancellation", func(t *testing.T) {
		f := newThumbFixture(t)
		f.thumb.videoSlots = make(chan struct{})
		file, src := newVideo(t, f)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := f.thumb.videoThumbnail(ctx, file, src, 128)
		assert.ErrorIs(t, err, context.Canceled)
		assert.Empty(t, f.calls)
	})

	t.Run("unrewindable source", func(t *testing.T) {
		setVideoInputFromStdin(t, true)
		f := newThumbFixture(t)
		file, src := newVideo(t, f)
		require.NoError(t, file.Close())
		_, err := f.thumb.videoThumbnail(context.Background(), file, src, 128)
		assert.ErrorContains(t, err, "rewind video")
		assert.Empty(t, f.calls)
	})

	t.Run("without stdin ffmpeg reopens the validated path", func(t *testing.T) {
		setVideoInputFromStdin(t, false)
		f := newThumbFixture(t)
		file, src := newVideo(t, f)
		out, err := f.thumb.videoThumbnail(context.Background(), file, src, 128)
		require.NoError(t, err)
		assert.NotEmpty(t, out)
		require.Len(t, f.calls, 1)
		assert.False(t, f.calls[0].stdin)
		assert.Contains(t, f.calls[0].args, src)
	})
}

type faultFs struct {
	afero.Fs
	failMkdir  string
	failOpen   string
	failCreate bool
	failWrite  bool
	failRename bool
}

type failingWriteFile struct{ afero.File }

func (failingWriteFile) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func (fs *faultFs) MkdirAll(path string, perm os.FileMode) error {
	if path == fs.failMkdir {
		return errors.New("mkdir denied")
	}
	return fs.Fs.MkdirAll(path, perm)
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
	file, err := fs.Fs.OpenFile(name, flag, perm)
	if err == nil && fs.failWrite {
		return failingWriteFile{file}, nil
	}
	return file, err
}

func (fs *faultFs) Rename(oldname, newname string) error {
	if fs.failRename {
		return errors.New("rename denied")
	}
	return fs.Fs.Rename(oldname, newname)
}

func TestWriteThumbnailCache_Failures(t *testing.T) {
	tempDir := filepath.FromSlash("/tmp-cache")
	cacheRoot := filepath.Join(tempDir, "image-cache")
	cachePath := filepath.Join(cacheRoot, thumbnailCacheShard, "k.jpg")
	cases := []struct {
		name string
		fs   func(base afero.Fs) *faultFs
	}{
		{"staging dir", func(b afero.Fs) *faultFs { return &faultFs{Fs: b, failMkdir: filepath.Join(cacheRoot, ".tmp")} }},
		{"shard dir", func(b afero.Fs) *faultFs { return &faultFs{Fs: b, failMkdir: filepath.Dir(cachePath)} }},
		{"staged file", func(b afero.Fs) *faultFs { return &faultFs{Fs: b, failCreate: true} }},
		{"write", func(b afero.Fs) *faultFs { return &faultFs{Fs: b, failWrite: true} }},
		{"rename", func(b afero.Fs) *faultFs { return &faultFs{Fs: b, failRename: true} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := afero.NewMemMapFs()
			newThumbnailer().writeCache(tc.fs(base), &core.TempNarrowConfig{TempDir: tempDir}, cachePath, []byte("jpeg"))
			exists, err := afero.Exists(base, cachePath)
			require.NoError(t, err)
			assert.False(t, exists)
			staged, _ := afero.ReadDir(base, filepath.Join(cacheRoot, ".tmp"))
			assert.Empty(t, staged, "no staged file left behind")
		})
	}

	t.Run("no temp dir configured", func(t *testing.T) {
		base := afero.NewMemMapFs()
		newThumbnailer().writeCache(base, &core.TempNarrowConfig{}, cachePath, []byte("jpeg"))
		entries, _ := afero.ReadDir(base, "/")
		assert.Empty(t, entries)
	})
}

func TestWriteThumbnailCache_EvictionQuota(t *testing.T) {
	tempDir := filepath.FromSlash("/tmp-cache")
	shard := filepath.Join(tempDir, "image-cache", thumbnailCacheShard)
	cachePath := filepath.Join(shard, "new.jpg")
	evictingWrite := func(fs afero.Fs, limitMB int) {
		th := newThumbnailer()
		th.writes.Store(thumbnailEvictEveryWrite - 1)
		th.writeCache(fs, &core.TempNarrowConfig{TempDir: tempDir, ImageCacheMaxSizeMB: limitMB}, cachePath, []byte("jpeg"))
	}
	seed := func(t *testing.T, fs afero.Fs) string {
		old := filepath.Join(shard, "old.jpg")
		require.NoError(t, afero.WriteFile(fs, old, make([]byte, 2<<20), 0o644))
		return old
	}

	t.Run("over quota evicts older entries", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		old := seed(t, fs)
		evictingWrite(fs, 1)
		oldExists, _ := afero.Exists(fs, old)
		newExists, _ := afero.Exists(fs, cachePath)
		assert.False(t, oldExists)
		assert.True(t, newExists)
	})

	t.Run("unset quota falls back to the default", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		old := seed(t, fs)
		evictingWrite(fs, 0)
		kept, _ := afero.Exists(fs, old)
		assert.True(t, kept, "2 MB is under the fallback quota")
	})

	t.Run("unreadable cache keeps the new entry", func(t *testing.T) {
		base := afero.NewMemMapFs()
		evictingWrite(&faultFs{Fs: base, failOpen: filepath.Join(tempDir, "image-cache")}, 1)
		kept, _ := afero.Exists(base, cachePath)
		assert.True(t, kept)
	})
}

func TestRunFFmpegProcess(t *testing.T) {
	if os.Getenv("THUMBNAIL_FAKE_FFMPEG") == "echo" {
		_, _ = io.Copy(os.Stdout, os.Stdin)
		os.Exit(0)
	}
	if os.Getenv("THUMBNAIL_FAKE_FFMPEG") == "fail" {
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
