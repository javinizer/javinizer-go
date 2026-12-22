package poster

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/assetidentity"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCropWithBounds_ValidationAndErrors(t *testing.T) {
	pm := newTestManager(http.DefaultClient)
	for _, tc := range [][3]string{{"", "ABC-123", ""}, {"../etc", "ABC-123", ""}, {"job1", "ABC-123", "source poster not found"}, {"job1", "../../etc/passwd", "path separators"}} {
		_, err := pm.CropWithBounds(context.Background(), tc[0], tc[1], 0, 0, 100, 100, 500)
		require.Error(t, err)
		if tc[2] != "" {
			assert.Contains(t, err.Error(), tc[2])
		}
	}
	src := filepath.Join(pm.tempDir, "posters", "job1", "ABC-123-full.jpg")
	require.NoError(t, createTestJPEG(pm.fs, src, 200, 300))
	res, err := pm.CropWithBounds(context.Background(), "job1", "ABC-123", 0, 0, 100, 150, 500)
	require.True(t, err == nil && res.CroppedPath != "")
	assert.ErrorContains(t, validatePathsWithinDir("/tmp/posters/job1", "/tmp/posters/job1/../../etc/passwd"), "escapes")

	fs := afero.NewOsFs()
	pmOS := NewPosterManager(fs, t.TempDir(), nil, 0)
	dir := filepath.Join(pmOS.tempDir, "posters", "job1")
	require.NoError(t, fs.MkdirAll(filepath.Join(dir, "ABC-123-full.jpg"), 0o755))
	preview := filepath.Join(dir, "ABC-123.jpg")
	require.NoError(t, createTestJPEG(fs, preview, 200, 300))
	prev, err := afero.ReadFile(fs, preview)
	require.NoError(t, err)
	res, err = pmOS.CropWithBounds(t.Context(), "job1", "ABC-123", 0, 0, 100, 150, 500)
	require.True(t, res == nil && errors.Unwrap(err) != nil)
	require.ErrorContains(t, err, "failed to measure source poster")
	curr, _ := afero.ReadFile(fs, preview)
	entries, _ := afero.ReadDir(fs, dir)
	require.True(t, bytes.Equal(prev, curr) && len(entries) == 2)
}

func TestDownloadFromURL_ValidationRetryAndPark(t *testing.T) {
	pm := newTestManager(http.DefaultClient)
	for _, tc := range [][4]string{
		{"job1", "", "http://example.com/img.jpg", ""}, {"job1", "../etc", "http://example.com/img.jpg", ""},
		{"", "ABC-123", "http://example.com/img.jpg", ""}, {"../etc", "ABC-123", "http://example.com/img.jpg", ""},
		{"job1", "ABC-123", "http://127.0.0.1/img.jpg", "SSRF"}, {"job1", "ABC-123", "http://192.168.1.1/img.jpg", "SSRF"},
	} {
		_, err := pm.DownloadFromURL(context.Background(), tc[0], tc[1], tc[2], "", "")
		require.Error(t, err)
		if tc[3] != "" {
			assert.Contains(t, err.Error(), tc[3])
		}
	}
	pmBypass := newTestManagerBypassSSRF(&failingHTTPClient{})
	_, err := pmBypass.DownloadFromURL(context.Background(), "job1", "../escape", "http://example.com/img.jpg", "", "")
	assert.ErrorContains(t, err, "path separators")
	_, err = pmBypass.DownloadFromURL(context.Background(), "job1", "ABC-123", "http://example.com/img.jpg", "", "")
	assert.ErrorContains(t, err, "failed to download image")
	_, err = NewPosterManager(afero.NewReadOnlyFs(afero.NewMemMapFs()), "/tmp", http.DefaultClient, 0).WithSSRFCheck(allowAllSSRF).DownloadFromURL(context.Background(), "job1", "ABC-123", "http://example.com/img.jpg", "", "")
	assert.ErrorContains(t, err, "failed to create temp poster directory")

	srvBig := newHandlerServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = io.CopyN(w, zeroReader{}, maxPosterSize+2)
	})
	_, err = newTestManagerBypassSSRF(srvBig.Client()).DownloadFromURL(context.Background(), "job1", "ABC-123", srvBig.URL+"/img.jpg", "", "")
	assert.ErrorContains(t, err, "too large")

	srvHang := newHandlerServer(t, func(w http.ResponseWriter, _ *http.Request) { <-make(chan struct{}); w.WriteHeader(200) })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = newTestManagerBypassSSRF(srvHang.Client()).DownloadFromURL(ctx, "job1", "ABC-123", srvHang.URL+"/img.jpg", "", "")
	assert.Error(t, err)

	srvFake := newJPEGServer(t, []byte("fake-image-data"))
	res, err := NewPosterManager(afero.NewMemMapFs(), "/tmp", srvFake.Client(), 100*time.Millisecond).WithSSRFCheck(allowAllSSRF).DownloadFromURL(context.Background(), "job1", "ST-STALL", srvFake.URL+"/img.jpg", "", "")
	require.True(t, err == nil && res != nil)

	payload := encodePosterTestJPEG(t, 600, 400)
	mkResp := func(st int, cl int64, body []byte) *http.Response {
		return &http.Response{StatusCode: st, ContentLength: cl, Header: http.Header{"Content-Type": {"image/jpeg"}}, Body: io.NopCloser(bytes.NewReader(body))}
	}
	for _, tc := range []struct {
		body []byte
		cl   int64
	}{{nil, 0}, {[]byte("short"), 5000}} {
		c := &scriptedHTTPClient{doFn: func(a int32, _ *http.Request) (*http.Response, error) {
			if a == 1 {
				return mkResp(200, tc.cl, tc.body), nil
			}
			return mkResp(200, int64(len(payload)), payload), nil
		}}
		r, err := newTestManagerBypassSSRF(c).DownloadFromURL(context.Background(), "job1", "RETRY-1", "http://example.com/img.jpg", "", "")
		require.True(t, err == nil && r.CroppedPath != "" && c.attempts.Load() == 2)
	}

	html := []byte("<!DOCTYPE html><html><body>Just a moment...</body></html>")
	hc := &scriptedHTTPClient{doFn: func(int32, *http.Request) (*http.Response, error) { return mkResp(200, int64(len(html)), html), nil }}
	fsH := afero.NewMemMapFs()
	dirH := "/tmp/posters/job1"
	seedFiles(t, fsH, dirH, map[string]string{"HTML-1-full.jpg": "healthy-full", "HTML-1.jpg": "healthy-crop"})
	_, err = NewPosterManager(fsH, "/tmp", hc, 0).WithSSRFCheck(allowAllSSRF).DownloadFromURL(context.Background(), "job1", "HTML-1", "http://example.com/img.jpg", "", "")
	fullH, _ := afero.ReadFile(fsH, dirH+"/HTML-1-full.jpg")
	cropH, _ := afero.ReadFile(fsH, dirH+"/HTML-1.jpg")
	assert.True(t, err != nil && hc.attempts.Load() == 1 && string(fullH) == "healthy-full" && string(cropH) == "healthy-crop")

	ctxB, cancelB := context.WithCancel(context.Background())
	defer cancelB()
	var reqs atomic.Int32
	bc := &scriptedHTTPClient{doFn: func(int32, *http.Request) (*http.Response, error) {
		reqs.Add(1)
		go func() { time.Sleep(15 * time.Millisecond); cancelB() }()
		return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
	}}
	_, err = newTestManagerBypassSSRF(bc).DownloadFromURL(ctxB, "job1", "CANCEL-BACKOFF", "http://example.com/img.jpg", "", "")
	require.True(t, errors.Is(err, context.Canceled) && reqs.Load() == 1)

	mc := &scriptedHTTPClient{doFn: func(int32, *http.Request) (*http.Response, error) {
		return mkResp(200, int64(len(payload)), payload), nil
	}}
	baseM := afero.NewMemMapFs()
	_, err = NewPosterManager(openFailFS(baseM, func(n string) bool { return strings.HasSuffix(n, "-full.jpg") }), "/tmp", mc, 0).WithSSRFCheck(allowAllSSRF).DownloadFromURL(context.Background(), "job1", "MEAS-1", "http://example.com/img.jpg", "", "")
	require.ErrorContains(t, err, "failed to measure downloaded poster")

	srv := newJPEGServer(t, jpegBytes(300, 400))
	srvBad := newJPEGServer(t, []byte("not an image"))
	dir := "/tmp/javinizer-test/posters/job1"
	for _, tc := range []struct {
		id, url, wantErr, absent string
		files, checkOrig         map[string]string
		bakGlobs                 []string
		wrapFS                   func(afero.Fs) afero.Fs
	}{
		{"BAD-2", srv.URL + "/img.jpg", "failed to park previous full poster", "", map[string]string{"BAD-2-full.jpg": "originalfull"}, map[string]string{"BAD-2-full.jpg": "originalfull"}, nil, func(b afero.Fs) afero.Fs {
			return renameFailFS(b, func(_, n string) bool { return strings.HasSuffix(n, ".dlbak") })
		}},
		{"BAD-5", srv.URL + "/img.jpg", "failed to park previous cropped poster", "", map[string]string{"BAD-5-full.jpg": "origfull", "BAD-5.jpg": "origcrop"}, nil, []string{"BAD-5-full.jpg.*.dlbak"}, func(b afero.Fs) afero.Fs {
			return renameFailFS(b, func(o, n string) bool {
				return (strings.Contains(n, "BAD-5.jpg.") && strings.HasSuffix(n, ".dlbak")) || (strings.HasSuffix(o, ".dlbak") && n == dir+"/BAD-5-full.jpg")
			})
		}},
		{"BAD-6", srvBad.URL + "/img.jpg", "", "", map[string]string{"BAD-6-full.jpg": "origfull", "BAD-6.jpg": "origcrop"}, nil, []string{"BAD-6-full.jpg.*.dlbak", "BAD-6.jpg.*.dlbak"}, func(b afero.Fs) afero.Fs {
			return &hookFS{Fs: b,
				onCreate: func(n string) (afero.File, error) {
					if strings.HasSuffix(filepath.ToSlash(n), "BAD-6.jpg") {
						return nil, errors.New("create wedged")
					}
					return b.Create(n)
				},
				onRename: func(o, n string) error {
					if strings.HasSuffix(filepath.ToSlash(o), ".dlbak") && (filepath.ToSlash(n) == dir+"/BAD-6-full.jpg" || filepath.ToSlash(n) == dir+"/BAD-6.jpg") {
						return errors.New("rename wedged")
					}
					return b.Rename(o, n)
				},
			}
		}},
		{"FULLST-1", srv.URL + "/img.jpg", "failed to inspect previous full poster", "", map[string]string{"FULLST-1-full.jpg": "originalfull", "FULLST-1.jpg": "originalcrop"}, map[string]string{"FULLST-1-full.jpg": "originalfull", "FULLST-1.jpg": "originalcrop"}, nil, func(b afero.Fs) afero.Fs { return statFailFS(b, dir+"/FULLST-1-full.jpg") }},
		{"FIN-2", srv.URL + "/img.jpg", "failed to finalize image download", "FIN-2-full.jpg", map[string]string{"FIN-2-full.jpg": "originalfull"}, nil, []string{"FIN-2-full.jpg.*.dlbak"}, func(b afero.Fs) afero.Fs {
			return renameFailFS(b, func(_, n string) bool { return strings.HasSuffix(n, "/FIN-2-full.jpg") })
		}},
		{"CST-2", srv.URL + "/img.jpg", "failed to inspect previous cropped poster", "", map[string]string{"CST-2-full.jpg": "originalfull", "CST-2.jpg": "originalcrop"}, map[string]string{"CST-2.jpg": "originalcrop"}, []string{"CST-2-full.jpg.*.dlbak"}, func(b afero.Fs) afero.Fs {
			return statFailFS(renameFailFS(b, func(o, _ string) bool { return strings.HasSuffix(o, ".dlbak") }), dir+"/CST-2.jpg")
		}},
	} {
		base := afero.NewMemMapFs()
		seedFiles(t, base, dir, tc.files)
		_, err := NewPosterManager(tc.wrapFS(base), "/tmp/javinizer-test", srv.Client(), 0).WithSSRFCheck(allowAllSSRF).DownloadFromURL(context.Background(), "job1", tc.id, tc.url, "", "")
		require.Error(t, err, tc.id)
		if tc.wantErr != "" {
			assert.Contains(t, err.Error(), tc.wantErr, tc.id)
		}
		for f, want := range tc.checkOrig {
			got, _ := afero.ReadFile(base, filepath.Join(dir, f))
			assert.Equal(t, want, string(got), f)
		}
		for _, g := range tc.bakGlobs {
			baks, _ := afero.Glob(base, filepath.Join(dir, g))
			assert.Len(t, baks, 1, g)
		}
		if tc.absent != "" {
			_, serr := base.Stat(filepath.Join(dir, tc.absent))
			assert.Error(t, serr, tc.absent)
		}
	}
}

func TestStagedPoster_PromoteDiscardAndAccessors(t *testing.T) {
	srv := newJPEGServer(t, jpegBytes(200, 300))
	base := afero.NewMemMapFs()
	pm := NewPosterManager(base, "/tmp/p2", srv.Client(), 0).WithSSRFCheck(allowAllSSRF)
	staged, err := pm.StagePosterDownload(context.Background(), StagePosterRequest{JobID: "job1", PosterID: "ST-P3", URL: srv.URL + "/img.jpg"})
	require.NoError(t, err)
	pm.DiscardStagedPoster(staged)
	entries, err := afero.ReadDir(base, "/tmp/p2/posters/job1")
	require.True(t, err == nil && len(entries) == 0)
	pm.DiscardStagedPoster(nil)
	_, err = pm.PromoteStagedPoster(nil)
	require.Error(t, err)
	for _, req := range []StagePosterRequest{{JobID: "../escape", PosterID: "X-1", URL: srv.URL}, {JobID: "job1", PosterID: "../x", URL: srv.URL}, {JobID: "job1", PosterID: "X-1", URL: "http://%zz"}} {
		_, err = pm.StagePosterDownload(context.Background(), req)
		assert.Error(t, err)
	}
	var nilH *StagedPoster
	w, h := nilH.SourceDimensions()
	s := NewStagedPosterHandleForTest("j", "s-1", "t-1", "u")
	s.sourceWidth, s.sourceHeight = 7, 11
	w2, h2 := s.SourceDimensions()
	assert.Equal(t, []int{0, 7, 11}, []int{w + h, w2, h2})

	dir := "/tmp/p2/posters/job1"
	for _, tc := range []struct {
		id, stage, want string
		files           map[string]string
		wrapFS          func(afero.Fs) afero.Fs
	}{
		{"ST-P4", "ST-P4.stage-x", "promote staging stat", map[string]string{"ST-P4.stage-x.jpg": "s"}, func(b afero.Fs) afero.Fs { return statFailFS(b, dir+"/ST-P4.stage-x-full.jpg") }},
		{"ST-P5", "ST-P5.stage-x", "promote canonical stat", map[string]string{"ST-P5.stage-x-full.jpg": "sf", "ST-P5.stage-x.jpg": "sc", "ST-P5-full.jpg": "c"}, func(b afero.Fs) afero.Fs { return statFailFS(b, dir+"/ST-P5-full.jpg") }},
		{"ST-P6", "ST-P6.stage-x", "back up", map[string]string{"ST-P6-full.jpg": "cf", "ST-P6.jpg": "cc", "ST-P6.stage-x-full.jpg": "sf", "ST-P6.stage-x.jpg": "sc"}, func(b afero.Fs) afero.Fs {
			return renameFailFS(b, func(o, n string) bool { return strings.HasSuffix(n, ".bak") && strings.Contains(o, "ST-P6.jpg") })
		}},
		{"ST-P7", "ST-P7.stage-x", "promote staged poster", map[string]string{"ST-P7.stage-x-full.jpg": "sf", "ST-P7.stage-x.jpg": "sc"}, func(b afero.Fs) afero.Fs {
			return renameFailFS(b, func(o, n string) bool { return strings.Contains(o, ".stage-") && strings.HasSuffix(n, "/ST-P7.jpg") })
		}},
		{"R-4", "R-4.stage-x", "promote staged poster", map[string]string{"R-4-full.jpg": "cf", "R-4.jpg": "cc", "R-4.stage-x-full.jpg": "sf", "R-4.stage-x.jpg": "sc"}, func(b afero.Fs) afero.Fs {
			return renameFailFS(b, func(o, n string) bool {
				return (strings.Contains(o, ".stage-") && strings.HasSuffix(n, "/R-4.jpg")) || (strings.Contains(o, ".bak") && strings.HasSuffix(n, "/R-4-full.jpg"))
			})
		}},
		{"INC-1", "INC-1.stage-x", "incomplete stage", map[string]string{"INC-1.stage-x.jpg": "sc", "INC-1-full.jpg": "cf", "INC-1.jpg": "cc"}, func(b afero.Fs) afero.Fs { return b }},
		{"INC-2", "INC-2.stage-x", "incomplete stage", map[string]string{"INC-2.jpg": "cc"}, func(b afero.Fs) afero.Fs { return b }},
	} {
		b := afero.NewMemMapFs()
		seedFiles(t, b, dir, tc.files)
		_, err := NewPosterManager(tc.wrapFS(b), "/tmp/p2", nil, 0).PromoteStagedPoster(NewStagedPosterHandleForTest("job1", tc.stage, tc.id, ""))
		require.ErrorContains(t, err, tc.want, tc.id)
		if tc.id == "ST-P6" {
			got, _ := afero.ReadFile(b, dir+"/ST-P6-full.jpg")
			assert.Equal(t, "cf", string(got))
		} else if tc.id == "ST-P7" {
			_, e1 := b.Stat(dir + "/ST-P7-full.jpg")
			_, e2 := b.Stat(dir + "/ST-P7.jpg")
			assert.True(t, e1 != nil && e2 != nil)
		} else if tc.id == "R-4" {
			baks, _ := afero.Glob(b, dir+"/R-4-full.jpg.*.bak")
			require.Len(t, baks, 1)
			c, _ := afero.ReadFile(b, baks[0])
			assert.Equal(t, "cf", string(c))
		}
	}

	bs := afero.NewMemMapFs()
	seedFiles(t, bs, dir, map[string]string{"ST-P9-stagez-full.jpg": "sf", "ST-P9-stagez.jpg": "s", "ST-P9.jpg": "c", "ST-P10.stage-x.jpg": "s"})
	res, err := NewPosterManager(removeFailFS(bs, func(n string) bool { return strings.HasSuffix(n, ".bak") }), "/tmp/p2", nil, 0).PromoteStagedPoster(NewStagedPosterHandleForTest("job1", "ST-P9-stagez", "ST-P9", dir+"/ST-P9.jpg"))
	got, _ := afero.ReadFile(bs, dir+"/ST-P9.jpg")
	require.True(t, err == nil && res.CroppedPath == filepath.Join(dir, "ST-P9.jpg") && string(got) == "s")
	NewPosterManager(removeFailFS(bs, func(string) bool { return true }), "/tmp/p2", nil, 0).DiscardStagedPoster(NewStagedPosterHandleForTest("job1", "ST-P10.stage-x", "ST-P10", ""))
}

func TestCropInstallCopyAndMiscHelpers(t *testing.T) {
	dir := "/tmp/p2/posters/job1"
	b1 := afero.NewMemMapFs()
	seedFiles(t, b1, dir, map[string]string{"ST-3.jpg": "old-preview"})
	require.NoError(t, afero.WriteFile(b1, dir+"/ST-3-full.jpg", jpegBytes(200, 300), 0o644))
	wedged := &hookFS{Fs: b1, onOpenFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
		if strings.Contains(filepath.ToSlash(n), ".bak") && flag&os.O_CREATE != 0 {
			return nil, errWedge
		}
		return b1.OpenFile(n, flag, perm)
	}}
	_, err := NewPosterManager(wedged, "/tmp/p2", nil, 0).CropWithBounds(context.Background(), "job1", "ST-3", 0, 0, 100, 150, 0)
	got1, _ := afero.ReadFile(b1, dir+"/ST-3.jpg")
	require.True(t, strings.Contains(err.Error(), "back up previous preview") && string(got1) == "old-preview")

	b2 := afero.NewMemMapFs()
	seedFiles(t, b2, dir, map[string]string{"ST-5.jpg": "old-preview"})
	require.NoError(t, afero.WriteFile(b2, dir+"/ST-5-full.jpg", jpegBytes(200, 300), 0o644))
	res, err := NewPosterManager(removeFailFS(b2, func(n string) bool { return strings.HasSuffix(n, ".bak") }), "/tmp/p2", nil, 0).CropWithBounds(context.Background(), "job1", "ST-5", 0, 0, 100, 150, 0)
	got2, _ := afero.ReadFile(b2, dir+"/ST-5.jpg")
	require.True(t, err == nil && res != nil && string(got2) != "old-preview")

	b3 := afero.NewMemMapFs()
	require.NoError(t, b3.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(b3, dir+"/ST-6-full.jpg", jpegBytes(200, 300), 0o644))
	_, err = NewPosterManager(removeFailFS(b3, func(n string) bool { return strings.HasSuffix(n, ".tmp") }), "/tmp/p2", nil, 0).CropWithBounds(context.Background(), "job1", "ST-6", 0, 0, 99999, 99999, 0)
	require.ErrorContains(t, err, "crop failed")

	b4 := afero.NewMemMapFs()
	seedFiles(t, b4, dir, map[string]string{"FC-1.jpg": "old-preview", "FC-1.jpg.staged.tmp": "new-preview", "NG-2.jpg": "old", "NG-2.jpg.staged.tmp": "new"})
	require.ErrorContains(t, NewPosterManager(statFailFS(b4, dir+"/FC-1.jpg"), "/tmp/p2", nil, 0).installStagedPreview(dir+"/FC-1.jpg", dir+"/FC-1.jpg.staged.tmp"), "failed to probe preview")
	combo := removeFailFS(renameFailFS(b4, func(o, n string) bool { return strings.Contains(o, ".tmp") && strings.HasSuffix(n, "/NG-2.jpg") }), func(n string) bool { return strings.HasSuffix(n, ".bak") })
	require.ErrorContains(t, NewPosterManager(combo, "/tmp/p2", nil, 0).installStagedPreview(dir+"/NG-2.jpg", dir+"/NG-2.jpg.staged.tmp"), "failed to install staged preview")
	got4, _ := afero.ReadFile(b4, dir+"/NG-2.jpg")
	assert.Equal(t, "old", string(got4))

	mem := afero.NewMemMapFs()
	assert.Error(t, copyFile(mem, "/nonexistent.txt", "/dst.txt"))
	require.NoError(t, afero.WriteFile(mem, "/src.txt", []byte("content"), 0o644))
	failCloseFS := &hookFS{Fs: mem, onCreate: func(n string) (afero.File, error) {
		f, err := mem.Create(n)
		if err != nil {
			return nil, err
		}
		return &hookFile{f, func() error { return errors.New("close failed") }}, nil
	}}
	assert.ErrorContains(t, copyFile(failCloseFS, "/src.txt", "/dst.txt"), "failed to close destination file")
	require.NoError(t, afero.WriteFile(mem, "/poster.jpg", []byte("poster"), 0o644))
	got, err := MeasureAsset(mem, "/poster.jpg")
	require.True(t, err == nil && got == assetidentity.FromBytes([]byte("poster")) && ValidFingerprint(got.Fingerprint) && ValidFingerprint("") && !ValidFingerprint("invalid"))
	_, err = MeasureAsset(mem, "/missing.jpg")
	require.Error(t, err)
	assert.NoError(t, drainAndClose(nil))
	pm0 := NewPosterManager(nil, "/tmp", nil, 0)
	assert.NotSame(t, pm0, pm0.WithSSRFCheck(allowAllSSRF))
}

type posterStagedIOClient func(*http.Request) (*http.Response, error)

func (f posterStagedIOClient) Do(req *http.Request) (*http.Response, error) { return f(req) }

type posterStagedIOBody struct {
	reader  io.Reader
	readErr error
	closes  int
}

func (b *posterStagedIOBody) Read(p []byte) (int, error) {
	n, err := b.reader.Read(p)
	if n > 0 && b.readErr != nil {
		return n, b.readErr
	}
	return n, err
}
func (b *posterStagedIOBody) Close() error { b.closes++; return nil }

type posterIOFailureFile struct {
	afero.File
	readErr, writeErr, closeErr error
	closes                      int
}

func (f *posterIOFailureFile) Read(p []byte) (int, error) {
	if f.readErr != nil && len(p) > 1 {
		n, err := f.File.Read(p[:1])
		if n > 0 {
			return n, f.readErr
		}
		return n, err
	}
	return f.File.Read(p)
}
func (f *posterIOFailureFile) Write(p []byte) (int, error) {
	if f.writeErr != nil && len(p) > 1 {
		n, err := f.File.Write(p[:1])
		if err != nil {
			return n, err
		}
		return n, f.writeErr
	}
	return f.File.Write(p)
}
func (f *posterIOFailureFile) Close() error {
	f.closes++
	err := f.File.Close()
	if f.closeErr != nil {
		return f.closeErr
	}
	return err
}

type posterStagedIOFS struct {
	afero.Fs
	dir                           string
	createErr, writeErr, closeErr error
	staging                       *posterIOFailureFile
	removed, renamed              []string
}

func (f *posterStagedIOFS) OpenFile(n string, flag int, perm os.FileMode) (afero.File, error) {
	if filepath.Dir(n) == f.dir && strings.HasPrefix(filepath.Base(n), "TEST-001-full-") && strings.HasSuffix(n, ".tmp") {
		if f.createErr != nil {
			return nil, f.createErr
		}
		file, err := f.Fs.OpenFile(n, flag, perm)
		if err != nil {
			return nil, err
		}
		f.staging = &posterIOFailureFile{File: file, writeErr: f.writeErr, closeErr: f.closeErr}
		return f.staging, nil
	}
	return f.Fs.OpenFile(n, flag, perm)
}
func (f *posterStagedIOFS) Remove(n string) error {
	f.removed = append(f.removed, n)
	return f.Fs.Remove(n)
}
func (f *posterStagedIOFS) Rename(o, n string) error {
	f.renamed = append(f.renamed, o+" -> "+n)
	return f.Fs.Rename(o, n)
}

type posterCopyIOFS struct {
	afero.Fs
	src, dst                    string
	readErr, writeErr, closeErr error
	in, out                     *posterIOFailureFile
}

func (f *posterCopyIOFS) Open(n string) (afero.File, error) {
	file, err := f.Fs.Open(n)
	if err != nil || n != f.src {
		return file, err
	}
	f.in = &posterIOFailureFile{File: file, readErr: f.readErr}
	return f.in, nil
}
func (f *posterCopyIOFS) Create(n string) (afero.File, error) {
	file, err := f.Fs.Create(n)
	if err != nil || n != f.dst {
		return file, err
	}
	f.out = &posterIOFailureFile{File: file, writeErr: f.writeErr, closeErr: f.closeErr}
	return f.out, nil
}

func TestPosterDownloadAndCopyStagedIOFailure(t *testing.T) {
	root := filepath.Join(string(filepath.Separator), "poster-io")
	dir := filepath.Join(root, "posters", "job-io")
	for _, tc := range []struct {
		name                       string
		create, read, write, close bool
		prefix                     string
	}{
		{"create", true, false, false, false, "failed to create temp file: "},
		{"body_read", false, true, false, false, "failed to write image: "},
		{"file_write", false, false, true, false, "failed to write image: "},
		{"file_close", false, false, false, true, "failed to close temp file: "},
		{"write_precedes_close", false, false, true, true, "failed to write image: "},
	} {
		base := afero.NewMemMapFs()
		originals := map[string]string{"TEST-001-full.jpg": "previous full poster", "TEST-001.jpg": "previous cropped poster", "TEST-001-full-foreign.tmp": "other"}
		seedFiles(t, base, dir, originals)
		fault, closeFault := errors.New("injected poster I/O failure"), errors.New("injected poster close failure")
		fs := &posterStagedIOFS{Fs: base, dir: dir}
		if tc.create {
			fs.createErr = fault
		}
		if tc.write {
			fs.writeErr = fault
		}
		if tc.close {
			fs.closeErr = closeFault
		}
		body := &posterStagedIOBody{reader: strings.NewReader("synthetic download bytes")}
		if tc.read {
			body.readErr = fault
		}
		const rawURL = "https://poster-io.invalid/image.jpg"
		c := posterStagedIOClient(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, rawURL, req.URL.String())
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: body}, nil
		})
		res, err := NewPosterManager(fs, root, c, 0).WithSSRFCheck(allowAllSSRF).DownloadFromURL(context.Background(), "job-io", "TEST-001", rawURL, "", "")
		wantErr := fault
		if tc.close && !tc.write {
			wantErr = closeFault
		}
		require.True(t, res == nil && errors.Is(err, wantErr) && err.Error() == tc.prefix+wantErr.Error() && body.closes == 1 && len(fs.renamed) == 0, tc.name)
		if tc.write && tc.close {
			require.NotErrorIs(t, err, closeFault)
		}
		if tc.create {
			require.True(t, fs.staging == nil && len(fs.removed) == 0)
		} else {
			_, serr := base.Stat(fs.staging.Name())
			require.True(t, len(fs.removed) == 1 && fs.removed[0] == fs.staging.Name() && errors.Is(serr, os.ErrNotExist))
		}
		entries, _ := afero.ReadDir(base, dir)
		require.Len(t, entries, len(originals))
	}

	for _, failure := range []string{"reader", "writer"} {
		base := afero.NewMemMapFs()
		src, dst := filepath.Join(string(filepath.Separator), "source.jpg"), filepath.Join(string(filepath.Separator), "copy.tmp")
		require.NoError(t, afero.WriteFile(base, src, []byte("synthetic source content"), 0o644))
		fault, closeFault := errors.New("injected copy "+failure+" failure"), errors.New("injected copy close failure")
		fs := &posterCopyIOFS{Fs: base, src: src, dst: dst, closeErr: closeFault}
		if failure == "reader" {
			fs.readErr = fault
		} else {
			fs.writeErr = fault
		}
		err := copyFile(fs, src, dst)
		partial, _ := afero.ReadFile(base, dst)
		require.True(t, errors.Is(err, fault) && !errors.Is(err, closeFault) && fs.in.closes == 1 && fs.out.closes == 1 && len(partial) > 0 && len(partial) < len("synthetic source content"))
	}
}
