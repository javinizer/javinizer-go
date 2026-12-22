package poster

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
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
	for _, tc := range []struct{ job, id, want string }{
		{"", "ABC-123", ""},
		{"../etc", "ABC-123", ""},
		{"job1", "ABC-123", "source poster not found"},
		{"job1", "../../etc/passwd", "path separators"},
	} {
		t.Run(tc.job+"/"+tc.id, func(t *testing.T) {
			_, err := pm.CropWithBounds(context.Background(), tc.job, tc.id, 0, 0, 100, 100, 500)
			require.Error(t, err)
			if tc.want != "" {
				assert.Contains(t, err.Error(), tc.want)
			}
		})
	}

	t.Run("path traversal and valid crop", func(t *testing.T) {
		src := filepath.Join(pm.tempDir, "posters", "job1", "ABC-123-full.jpg")
		require.NoError(t, createTestJPEG(pm.fs, src, 200, 300))
		res, err := pm.CropWithBounds(context.Background(), "job1", "ABC-123", 0, 0, 100, 150, 500)
		require.NoError(t, err)
		assert.NotEmpty(t, res.CroppedPath)
		assert.ErrorContains(t, validatePathsWithinDir("/tmp/posters/job1", "/tmp/posters/job1/../../etc/passwd"), "escapes")
	})

	t.Run("corrupt full source does not replace preview", func(t *testing.T) {
		fs := afero.NewOsFs()
		pmOS := NewPosterManager(fs, t.TempDir(), nil, 0)
		dir := filepath.Join(pmOS.tempDir, "posters", "job1")
		require.NoError(t, fs.MkdirAll(filepath.Join(dir, "ABC-123-full.jpg"), 0o755))
		previewPath := filepath.Join(dir, "ABC-123.jpg")
		require.NoError(t, createTestJPEG(fs, previewPath, 200, 300))
		prev, err := afero.ReadFile(fs, previewPath)
		require.NoError(t, err)
		res, err := pmOS.CropWithBounds(t.Context(), "job1", "ABC-123", 0, 0, 100, 150, 500)
		require.Nil(t, res)
		require.ErrorContains(t, err, "failed to measure source poster")
		require.NotNil(t, errors.Unwrap(err))
		curr, err := afero.ReadFile(fs, previewPath)
		require.NoError(t, err)
		require.Equal(t, prev, curr)
		entries, err := afero.ReadDir(fs, dir)
		require.NoError(t, err)
		require.Len(t, entries, 2)
	})
}

func TestDownloadFromURL_ValidationAndErrors(t *testing.T) {
	pm := newTestManager(http.DefaultClient)
	for _, tc := range []struct{ job, id, url, want string }{
		{"job1", "", "http://example.com/img.jpg", ""},
		{"job1", "../etc", "http://example.com/img.jpg", ""},
		{"", "ABC-123", "http://example.com/img.jpg", ""},
		{"../etc", "ABC-123", "http://example.com/img.jpg", ""},
		{"job1", "ABC-123", "http://127.0.0.1/img.jpg", "SSRF"},
		{"job1", "ABC-123", "http://192.168.1.1/img.jpg", "SSRF"},
	} {
		t.Run(tc.job+"/"+tc.id+"/"+tc.url, func(t *testing.T) {
			_, err := pm.DownloadFromURL(context.Background(), tc.job, tc.id, tc.url, "", "")
			require.Error(t, err)
			if tc.want != "" {
				assert.Contains(t, err.Error(), tc.want)
			}
		})
	}

	pmBypass := newTestManagerBypassSSRF(&failingHTTPClient{})
	_, err := pmBypass.DownloadFromURL(context.Background(), "job1", "../escape", "http://example.com/img.jpg", "", "")
	assert.ErrorContains(t, err, "path separators")
	_, err = pmBypass.DownloadFromURL(context.Background(), "job1", "ABC-123", "http://example.com/img.jpg", "", "")
	assert.ErrorContains(t, err, "failed to download image")

	pmRO := NewPosterManager(afero.NewReadOnlyFs(afero.NewMemMapFs()), "/tmp", http.DefaultClient, 0).WithSSRFCheck(allowAllSSRF)
	_, err = pmRO.DownloadFromURL(context.Background(), "job1", "ABC-123", "http://example.com/img.jpg", "", "")
	assert.ErrorContains(t, err, "failed to create temp poster directory")

	srvBig := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = io.CopyN(w, zeroReader{}, maxPosterSize+2)
	}))
	defer srvBig.Close()
	_, err = newTestManagerBypassSSRF(srvBig.Client()).DownloadFromURL(context.Background(), "job1", "ABC-123", srvBig.URL+"/img.jpg", "", "")
	assert.ErrorContains(t, err, "too large")

	srvHang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-make(chan struct{})
		w.WriteHeader(http.StatusOK)
	}))
	defer srvHang.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = newTestManagerBypassSSRF(srvHang.Client()).DownloadFromURL(ctx, "job1", "ABC-123", srvHang.URL+"/img.jpg", "", "")
	assert.Error(t, err)

	srvFake := newJPEGServer(t, []byte("fake-image-data"))
	res, err := NewPosterManager(afero.NewMemMapFs(), "/tmp", srvFake.Client(), 100*time.Millisecond).WithSSRFCheck(allowAllSSRF).DownloadFromURL(context.Background(), "job1", "ST-STALL", srvFake.URL+"/img.jpg", "", "")
	require.NoError(t, err)
	require.NotNil(t, res)
}

func TestDownloadFromURL_RetryReliabilityAndMeasure(t *testing.T) {
	payload := encodePosterTestJPEG(t, 600, 400)
	resp := func(status int, cl int64, body []byte) *http.Response {
		return &http.Response{StatusCode: status, ContentLength: cl, Header: http.Header{"Content-Type": []string{"image/jpeg"}}, Body: io.NopCloser(bytes.NewReader(body))}
	}
	for _, tc := range []struct {
		name      string
		firstBody []byte
		firstCL   int64
	}{
		{"retries 0-byte body", nil, 0},
		{"retries truncated Content-Length", []byte("short"), 5000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &scriptedHTTPClient{doFn: func(attempt int32, _ *http.Request) (*http.Response, error) {
				if attempt == 1 {
					return resp(http.StatusOK, tc.firstCL, tc.firstBody), nil
				}
				return resp(http.StatusOK, int64(len(payload)), payload), nil
			}}
			res, err := newTestManagerBypassSSRF(client).DownloadFromURL(context.Background(), "job1", "RETRY-1", "http://example.com/img.jpg", "", "")
			require.NoError(t, err)
			assert.NotEmpty(t, res.CroppedPath)
			assert.Equal(t, int32(2), client.attempts.Load())
		})
	}

	t.Run("rejects HTML challenge", func(t *testing.T) {
		html := []byte("<!DOCTYPE html><html><body>Just a moment...</body></html>")
		client := &scriptedHTTPClient{doFn: func(int32, *http.Request) (*http.Response, error) {
			return resp(http.StatusOK, int64(len(html)), html), nil
		}}
		fs := afero.NewMemMapFs()
		dir := "/tmp/posters/job1"
		seedFiles(t, fs, dir, map[string]string{"HTML-1-full.jpg": "healthy-full", "HTML-1.jpg": "healthy-crop"})
		_, err := NewPosterManager(fs, "/tmp", client, 0).WithSSRFCheck(allowAllSSRF).DownloadFromURL(context.Background(), "job1", "HTML-1", "http://example.com/img.jpg", "", "")
		require.Error(t, err)
		assert.Equal(t, int32(1), client.attempts.Load())
		full, _ := afero.ReadFile(fs, dir+"/HTML-1-full.jpg")
		crop, _ := afero.ReadFile(fs, dir+"/HTML-1.jpg")
		assert.Equal(t, "healthy-full", string(full))
		assert.Equal(t, "healthy-crop", string(crop))
	})

	t.Run("canceled during retry backoff", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var reqs atomic.Int32
		client := &scriptedHTTPClient{doFn: func(int32, *http.Request) (*http.Response, error) {
			reqs.Add(1)
			go func() { time.Sleep(15 * time.Millisecond); cancel() }()
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: http.NoBody}, nil
		}}
		_, err := newTestManagerBypassSSRF(client).DownloadFromURL(ctx, "job1", "CANCEL-BACKOFF", "http://example.com/img.jpg", "", "")
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, int32(1), reqs.Load())
	})

	t.Run("measure failure after install", func(t *testing.T) {
		client := &scriptedHTTPClient{doFn: func(int32, *http.Request) (*http.Response, error) {
			return resp(http.StatusOK, int64(len(payload)), payload), nil
		}}
		base := afero.NewMemMapFs()
		fs := &hookFS{Fs: base, onOpen: func(name string) (afero.File, error) {
			if strings.HasSuffix(name, "-full.jpg") {
				return nil, io.ErrUnexpectedEOF
			}
			return base.Open(name)
		}}
		_, err := NewPosterManager(fs, "/tmp", client, 0).WithSSRFCheck(allowAllSSRF).DownloadFromURL(context.Background(), "job1", "MEAS-1", "http://example.com/img.jpg", "", "")
		require.ErrorContains(t, err, "failed to measure downloaded poster")
	})
}

func TestDownloadFromURL_ParkAndRestoreFailures(t *testing.T) {
	srv := newJPEGServer(t, jpegBytes(300, 400))
	srvBad := newJPEGServer(t, []byte("not an image"))
	dir := "/tmp/javinizer-test/posters/job1"

	cases := []struct {
		name      string
		id        string
		url       string
		files     map[string]string
		wrapFS    func(afero.Fs) afero.Fs
		wantErr   string
		checkOrig map[string]string
		bakGlobs  []string
		absent    string
	}{
		{
			name: "full park failure", id: "BAD-2", url: srv.URL + "/img.jpg",
			files: map[string]string{"BAD-2-full.jpg": "originalfull"},
			wrapFS: func(b afero.Fs) afero.Fs {
				return renameFailFS(b, func(_, n string) bool { return strings.HasSuffix(n, ".dlbak") })
			},
			wantErr:   "failed to park previous full poster",
			checkOrig: map[string]string{"BAD-2-full.jpg": "originalfull"},
		},
		{
			name: "crop park failure restore warns", id: "BAD-5", url: srv.URL + "/img.jpg",
			files: map[string]string{"BAD-5-full.jpg": "origfull", "BAD-5.jpg": "origcrop"},
			wrapFS: func(b afero.Fs) afero.Fs {
				return renameFailFS(b, func(o, n string) bool {
					return (strings.Contains(n, "BAD-5.jpg.") && strings.HasSuffix(n, ".dlbak")) || (strings.HasSuffix(o, ".dlbak") && n == dir+"/BAD-5-full.jpg")
				})
			},
			wantErr:  "failed to park previous cropped poster",
			bakGlobs: []string{"BAD-5-full.jpg.*.dlbak"},
		},
		{
			name: "defer restore warns", id: "BAD-6", url: srvBad.URL + "/img.jpg",
			files: map[string]string{"BAD-6-full.jpg": "origfull", "BAD-6.jpg": "origcrop"},
			wrapFS: func(b afero.Fs) afero.Fs {
				return &hookFS{
					Fs: b,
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
			},
			bakGlobs: []string{"BAD-6-full.jpg.*.dlbak", "BAD-6.jpg.*.dlbak"},
		},
		{
			name: "full stat error refuses download", id: "FULLST-1", url: srv.URL + "/img.jpg",
			files:     map[string]string{"FULLST-1-full.jpg": "originalfull", "FULLST-1.jpg": "originalcrop"},
			wrapFS:    func(b afero.Fs) afero.Fs { return statFailFS(b, dir+"/FULLST-1-full.jpg") },
			wantErr:   "failed to inspect previous full poster",
			checkOrig: map[string]string{"FULLST-1-full.jpg": "originalfull", "FULLST-1.jpg": "originalcrop"},
		},
		{
			name: "finalize failure restore also fails", id: "FIN-2", url: srv.URL + "/img.jpg",
			files: map[string]string{"FIN-2-full.jpg": "originalfull"},
			wrapFS: func(b afero.Fs) afero.Fs {
				return renameFailFS(b, func(_, n string) bool { return strings.HasSuffix(n, "/FIN-2-full.jpg") })
			},
			wantErr:  "failed to finalize image download",
			bakGlobs: []string{"FIN-2-full.jpg.*.dlbak"},
			absent:   "FIN-2-full.jpg",
		},
		{
			name: "crop stat error restore also fails", id: "CST-2", url: srv.URL + "/img.jpg",
			files: map[string]string{"CST-2-full.jpg": "originalfull", "CST-2.jpg": "originalcrop"},
			wrapFS: func(b afero.Fs) afero.Fs {
				return statFailFS(renameFailFS(b, func(o, _ string) bool { return strings.HasSuffix(o, ".dlbak") }), dir+"/CST-2.jpg")
			},
			wantErr:   "failed to inspect previous cropped poster",
			checkOrig: map[string]string{"CST-2.jpg": "originalcrop"},
			bakGlobs:  []string{"CST-2-full.jpg.*.dlbak"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := afero.NewMemMapFs()
			seedFiles(t, base, dir, tc.files)
			pm := NewPosterManager(tc.wrapFS(base), "/tmp/javinizer-test", srv.Client(), 0).WithSSRFCheck(allowAllSSRF)
			_, err := pm.DownloadFromURL(context.Background(), "job1", tc.id, tc.url, "", "")
			require.Error(t, err)
			if tc.wantErr != "" {
				assert.Contains(t, err.Error(), tc.wantErr)
			}
			for f, want := range tc.checkOrig {
				got, rerr := afero.ReadFile(base, filepath.Join(dir, f))
				require.NoError(t, rerr)
				assert.Equal(t, want, string(got))
			}
			for _, g := range tc.bakGlobs {
				baks, gerr := afero.Glob(base, filepath.Join(dir, g))
				require.NoError(t, gerr)
				assert.Len(t, baks, 1)
			}
			if tc.absent != "" {
				_, serr := base.Stat(filepath.Join(dir, tc.absent))
				assert.Error(t, serr)
			}
		})
	}
}

func TestStagedPoster_PromoteDiscardAndAccessors(t *testing.T) {
	srv := newJPEGServer(t, jpegBytes(200, 300))
	t.Run("discard and nil safety", func(t *testing.T) {
		base := afero.NewMemMapFs()
		pm := NewPosterManager(base, "/tmp/p2", srv.Client(), 0).WithSSRFCheck(allowAllSSRF)
		staged, err := pm.StagePosterDownload(context.Background(), StagePosterRequest{JobID: "job1", PosterID: "ST-P3", URL: srv.URL + "/img.jpg"})
		require.NoError(t, err)
		pm.DiscardStagedPoster(staged)
		entries, err := afero.ReadDir(base, "/tmp/p2/posters/job1")
		require.NoError(t, err)
		assert.Empty(t, entries)
		pm.DiscardStagedPoster(nil)
		_, err = pm.PromoteStagedPoster(nil)
		require.Error(t, err)
		_, err = pm.StagePosterDownload(context.Background(), StagePosterRequest{JobID: "../escape", PosterID: "X-1", URL: srv.URL})
		assert.Error(t, err)
		_, err = pm.StagePosterDownload(context.Background(), StagePosterRequest{JobID: "job1", PosterID: "../x", URL: srv.URL})
		assert.Error(t, err)
		_, err = pm.StagePosterDownload(context.Background(), StagePosterRequest{JobID: "job1", PosterID: "X-1", URL: "http://%zz"})
		assert.Error(t, err)
		var nilH *StagedPoster
		w, h := nilH.SourceDimensions()
		assert.Zero(t, w+h)
		s := NewStagedPosterHandleForTest("j", "s-1", "t-1", "u")
		s.sourceWidth, s.sourceHeight = 7, 11
		w2, h2 := s.SourceDimensions()
		assert.Equal(t, 7, w2)
		assert.Equal(t, 11, h2)
	})

	dir := "/tmp/p2/posters/job1"
	t.Run("promote errors and sweep", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			id     string
			stage  string
			files  map[string]string
			wrapFS func(afero.Fs) afero.Fs
			want   string
		}{
			{"staging stat error", "ST-P4", "ST-P4.stage-x", map[string]string{"ST-P4.stage-x.jpg": "s"}, func(b afero.Fs) afero.Fs { return statFailFS(b, dir+"/ST-P4.stage-x-full.jpg") }, "promote staging stat"},
			{"canonical stat error", "ST-P5", "ST-P5.stage-x", map[string]string{"ST-P5.stage-x-full.jpg": "sf", "ST-P5.stage-x.jpg": "sc", "ST-P5-full.jpg": "c"}, func(b afero.Fs) afero.Fs { return statFailFS(b, dir+"/ST-P5-full.jpg") }, "promote canonical stat"},
			{"aside failure restores earlier legs", "ST-P6", "ST-P6.stage-x", map[string]string{"ST-P6-full.jpg": "cf", "ST-P6.jpg": "cc", "ST-P6.stage-x-full.jpg": "sf", "ST-P6.stage-x.jpg": "sc"}, func(b afero.Fs) afero.Fs {
				return renameFailFS(b, func(o, n string) bool { return strings.HasSuffix(n, ".bak") && strings.Contains(o, "ST-P6.jpg") })
			}, "back up"},
			{"phase2 failure without backup", "ST-P7", "ST-P7.stage-x", map[string]string{"ST-P7.stage-x-full.jpg": "sf", "ST-P7.stage-x.jpg": "sc"}, func(b afero.Fs) afero.Fs {
				return renameFailFS(b, func(o, n string) bool { return strings.Contains(o, ".stage-") && strings.HasSuffix(n, "/ST-P7.jpg") })
			}, "promote staged poster"},
			{"restore rename wedged keeps backup", "R-4", "R-4.stage-x", map[string]string{"R-4-full.jpg": "cf", "R-4.jpg": "cc", "R-4.stage-x-full.jpg": "sf", "R-4.stage-x.jpg": "sc"}, func(b afero.Fs) afero.Fs {
				return renameFailFS(b, func(o, n string) bool {
					return (strings.Contains(o, ".stage-") && strings.HasSuffix(n, "/R-4.jpg")) || (strings.Contains(o, ".bak") && strings.HasSuffix(n, "/R-4-full.jpg"))
				})
			}, "promote staged poster"},
			{"incomplete stage partial", "INC-1", "INC-1.stage-x", map[string]string{"INC-1.stage-x.jpg": "sc", "INC-1-full.jpg": "cf", "INC-1.jpg": "cc"}, func(b afero.Fs) afero.Fs { return b }, "incomplete stage"},
			{"incomplete stage empty", "INC-2", "INC-2.stage-x", map[string]string{"INC-2.jpg": "cc"}, func(b afero.Fs) afero.Fs { return b }, "incomplete stage"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				base := afero.NewMemMapFs()
				seedFiles(t, base, dir, tc.files)
				pm := NewPosterManager(tc.wrapFS(base), "/tmp/p2", nil, 0)
				_, err := pm.PromoteStagedPoster(NewStagedPosterHandleForTest("job1", tc.stage, tc.id, ""))
				require.ErrorContains(t, err, tc.want)
				if tc.id == "ST-P6" {
					got, _ := afero.ReadFile(base, dir+"/ST-P6-full.jpg")
					assert.Equal(t, "cf", string(got))
				}
				if tc.id == "ST-P7" {
					_, e1 := base.Stat(dir + "/ST-P7-full.jpg")
					_, e2 := base.Stat(dir + "/ST-P7.jpg")
					assert.Error(t, e1)
					assert.Error(t, e2)
				}
				if tc.id == "R-4" {
					baks, _ := afero.Glob(base, dir+"/R-4-full.jpg.*.bak")
					require.Len(t, baks, 1)
					c, _ := afero.ReadFile(base, baks[0])
					assert.Equal(t, "cf", string(c))
				}
			})
		}

		base := afero.NewMemMapFs()
		seedFiles(t, base, dir, map[string]string{"ST-P9-stagez-full.jpg": "sf", "ST-P9-stagez.jpg": "s", "ST-P9.jpg": "c", "ST-P10.stage-x.jpg": "s"})
		pm := NewPosterManager(removeFailFS(base, func(n string) bool { return strings.HasSuffix(n, ".bak") }), "/tmp/p2", nil, 0)
		res, err := pm.PromoteStagedPoster(NewStagedPosterHandleForTest("job1", "ST-P9-stagez", "ST-P9", dir+"/ST-P9.jpg"))
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(dir, "ST-P9.jpg"), res.CroppedPath)
		got, _ := afero.ReadFile(base, dir+"/ST-P9.jpg")
		assert.Equal(t, "s", string(got))
		NewPosterManager(removeFailFS(base, func(string) bool { return true }), "/tmp/p2", nil, 0).DiscardStagedPoster(NewStagedPosterHandleForTest("job1", "ST-P10.stage-x", "ST-P10", ""))
	})
}

func TestCropWithBoundsAndInstallPreview_EdgeArms(t *testing.T) {
	dir := "/tmp/p2/posters/job1"
	t.Run("aside failure keeps preview", func(t *testing.T) {
		base := afero.NewMemMapFs()
		seedFiles(t, base, dir, map[string]string{"ST-3.jpg": "old-preview"})
		require.NoError(t, afero.WriteFile(base, dir+"/ST-3-full.jpg", jpegBytes(200, 300), 0o644))
		wedged := &hookFS{Fs: base, onOpenFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
			if strings.Contains(filepath.ToSlash(n), ".bak") && flag&os.O_CREATE != 0 {
				return nil, errWedge
			}
			return base.OpenFile(n, flag, perm)
		}}
		_, err := NewPosterManager(wedged, "/tmp/p2", nil, 0).CropWithBounds(context.Background(), "job1", "ST-3", 0, 0, 100, 150, 0)
		require.ErrorContains(t, err, "back up previous preview")
		got, _ := afero.ReadFile(base, dir+"/ST-3.jpg")
		assert.Equal(t, "old-preview", string(got))
	})

	t.Run("backup sweep warn keeps success", func(t *testing.T) {
		base := afero.NewMemMapFs()
		seedFiles(t, base, dir, map[string]string{"ST-5.jpg": "old-preview"})
		require.NoError(t, afero.WriteFile(base, dir+"/ST-5-full.jpg", jpegBytes(200, 300), 0o644))
		res, err := NewPosterManager(removeFailFS(base, func(n string) bool { return strings.HasSuffix(n, ".bak") }), "/tmp/p2", nil, 0).CropWithBounds(context.Background(), "job1", "ST-5", 0, 0, 100, 150, 0)
		require.NoError(t, err)
		require.NotNil(t, res)
		got, _ := afero.ReadFile(base, dir+"/ST-5.jpg")
		assert.NotEqual(t, "old-preview", string(got))
	})

	t.Run("staged cleanup warn on failure", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll(dir, 0o755))
		require.NoError(t, afero.WriteFile(base, dir+"/ST-6-full.jpg", jpegBytes(200, 300), 0o644))
		_, err := NewPosterManager(removeFailFS(base, func(n string) bool { return strings.HasSuffix(n, ".tmp") }), "/tmp/p2", nil, 0).CropWithBounds(context.Background(), "job1", "ST-6", 0, 0, 99999, 99999, 0)
		require.ErrorContains(t, err, "crop failed")
	})

	t.Run("installStagedPreview stat and sweep errors", func(t *testing.T) {
		base := afero.NewMemMapFs()
		seedFiles(t, base, dir, map[string]string{"FC-1.jpg": "old-preview", "FC-1.jpg.staged.tmp": "new-preview", "NG-2.jpg": "old", "NG-2.jpg.staged.tmp": "new"})
		err := NewPosterManager(statFailFS(base, dir+"/FC-1.jpg"), "/tmp/p2", nil, 0).installStagedPreview(dir+"/FC-1.jpg", dir+"/FC-1.jpg.staged.tmp")
		require.ErrorContains(t, err, "failed to probe preview")
		combo := removeFailFS(renameFailFS(base, func(o, n string) bool { return strings.Contains(o, ".tmp") && strings.HasSuffix(n, "/NG-2.jpg") }), func(n string) bool { return strings.HasSuffix(n, ".bak") })
		require.ErrorContains(t, NewPosterManager(combo, "/tmp/p2", nil, 0).installStagedPreview(dir+"/NG-2.jpg", dir+"/NG-2.jpg.staged.tmp"), "failed to install staged preview")
		got, _ := afero.ReadFile(base, dir+"/NG-2.jpg")
		assert.Equal(t, "old", string(got))
	})
}

func TestCopyFileAndMiscHelpers(t *testing.T) {
	mem := afero.NewMemMapFs()
	assert.Error(t, copyFile(mem, "/nonexistent.txt", "/dst.txt"))
	require.NoError(t, afero.WriteFile(mem, "/src.txt", []byte("content"), 0o644))
	failCloseFS := &hookFS{Fs: mem, onCreate: func(name string) (afero.File, error) {
		f, err := mem.Create(name)
		if err != nil {
			return nil, err
		}
		return &hookFile{File: f, onClose: func() error { return errors.New("close failed") }}, nil
	}}
	assert.ErrorContains(t, copyFile(failCloseFS, "/src.txt", "/dst.txt"), "failed to close destination file")

	require.NoError(t, afero.WriteFile(mem, "/poster.jpg", []byte("poster"), 0o644))
	got, err := MeasureAsset(mem, "/poster.jpg")
	require.NoError(t, err)
	assert.Equal(t, assetidentity.FromBytes([]byte("poster")), got)
	_, err = MeasureAsset(mem, "/missing.jpg")
	require.Error(t, err)
	assert.True(t, ValidFingerprint(got.Fingerprint))
	assert.True(t, ValidFingerprint(""))
	assert.False(t, ValidFingerprint("invalid"))
	assert.NoError(t, drainAndClose(nil))
	pm := NewPosterManager(nil, "/tmp", nil, 0)
	assert.NotSame(t, pm, pm.WithSSRFCheck(allowAllSSRF))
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
	reads, writes, bytesWritten int
	closes                      int
	underlyingCloseErr          error
}

func (f *posterIOFailureFile) Read(p []byte) (int, error) {
	f.reads++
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
	f.writes++
	if f.writeErr != nil && len(p) > 1 {
		n, err := f.File.Write(p[:1])
		f.bytesWritten += n
		if err != nil {
			return n, err
		}
		return n, f.writeErr
	}
	n, err := f.File.Write(p)
	f.bytesWritten += n
	return n, err
}
func (f *posterIOFailureFile) Close() error {
	f.closes++
	f.underlyingCloseErr = f.File.Close()
	if f.closeErr != nil {
		return f.closeErr
	}
	return f.underlyingCloseErr
}

type posterStagedIOFS struct {
	afero.Fs
	directory                     string
	createErr, writeErr, closeErr error
	createAttempts                int
	staging                       *posterIOFailureFile
	removed, renamed              []string
}

func (f *posterStagedIOFS) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if filepath.Dir(name) == f.directory && strings.HasPrefix(filepath.Base(name), "TEST-001-full-") && strings.HasSuffix(name, ".tmp") {
		f.createAttempts++
		if f.createErr != nil {
			return nil, f.createErr
		}
		file, err := f.Fs.OpenFile(name, flag, perm)
		if err != nil {
			return nil, err
		}
		f.staging = &posterIOFailureFile{File: file, writeErr: f.writeErr, closeErr: f.closeErr}
		return f.staging, nil
	}
	return f.Fs.OpenFile(name, flag, perm)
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
	source, destination         string
	readErr, writeErr, closeErr error
	in, out                     *posterIOFailureFile
}

func (f *posterCopyIOFS) Open(n string) (afero.File, error) {
	file, err := f.Fs.Open(n)
	if err != nil || n != f.source {
		return file, err
	}
	f.in = &posterIOFailureFile{File: file, readErr: f.readErr}
	return f.in, nil
}
func (f *posterCopyIOFS) Create(n string) (afero.File, error) {
	file, err := f.Fs.Create(n)
	if err != nil || n != f.destination {
		return file, err
	}
	f.out = &posterIOFailureFile{File: file, writeErr: f.writeErr, closeErr: f.closeErr}
	return f.out, nil
}

func TestPosterDownloadAndCopyStagedIOFailure(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		create, read, write, close bool
		prefix                     string
	}{
		{"create", true, false, false, false, "failed to create temp file: "},
		{"body_read", false, true, false, false, "failed to write image: "},
		{"file_write", false, false, true, false, "failed to write image: "},
		{"file_close", false, false, false, true, "failed to close temp file: "},
		{"write_error_precedes_close_error", false, false, true, true, "failed to write image: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := afero.NewMemMapFs()
			root := filepath.Join(string(filepath.Separator), "poster-io")
			dir := filepath.Join(root, "posters", "job-io")
			originals := map[string]string{
				"TEST-001-full.jpg":         "previous full poster",
				"TEST-001.jpg":              "previous cropped poster",
				"TEST-001-full-foreign.tmp": "another operation's staging bytes",
			}
			seedFiles(t, base, dir, originals)
			fault, closeFault := errors.New("injected poster I/O failure"), errors.New("injected poster close failure")
			fs := &posterStagedIOFS{Fs: base, directory: dir}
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
			client := posterStagedIOClient(func(req *http.Request) (*http.Response, error) {
				require.Equal(t, rawURL, req.URL.String())
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: body}, nil
			})
			res, err := NewPosterManager(fs, root, client, 0).WithSSRFCheck(allowAllSSRF).DownloadFromURL(context.Background(), "job-io", "TEST-001", rawURL, "", "")
			require.Nil(t, res)
			wantErr := fault
			if tc.close && !tc.write {
				wantErr = closeFault
			}
			require.ErrorIs(t, err, wantErr)
			require.EqualError(t, err, tc.prefix+wantErr.Error())
			if tc.write && tc.close {
				require.NotErrorIs(t, err, closeFault)
			}
			require.Equal(t, 1, body.closes)
			require.Empty(t, fs.renamed)
			if tc.create {
				require.Nil(t, fs.staging)
				require.Empty(t, fs.removed)
			} else {
				require.Equal(t, []string{fs.staging.Name()}, fs.removed)
				_, statErr := base.Stat(fs.staging.Name())
				require.ErrorIs(t, statErr, os.ErrNotExist)
			}
			entries, err := afero.ReadDir(base, dir)
			require.NoError(t, err)
			require.Len(t, entries, len(originals))
		})
	}

	for _, failure := range []string{"reader", "writer"} {
		t.Run("copy_"+failure, func(t *testing.T) {
			base := afero.NewMemMapFs()
			src, dst := filepath.Join(string(filepath.Separator), "source.jpg"), filepath.Join(string(filepath.Separator), "copy.tmp")
			require.NoError(t, afero.WriteFile(base, src, []byte("synthetic source content"), 0o644))
			fault, closeFault := errors.New("injected copy "+failure+" failure"), errors.New("injected copy close failure")
			fs := &posterCopyIOFS{Fs: base, source: src, destination: dst, closeErr: closeFault}
			if failure == "reader" {
				fs.readErr = fault
			} else {
				fs.writeErr = fault
			}
			err := copyFile(fs, src, dst)
			require.ErrorIs(t, err, fault)
			require.NotErrorIs(t, err, closeFault)
			require.Equal(t, 1, fs.in.closes)
			require.Equal(t, 1, fs.out.closes)
			partial, _ := afero.ReadFile(base, dst)
			require.NotEmpty(t, partial)
			require.Less(t, len(partial), len("synthetic source content"))
		})
	}
}
