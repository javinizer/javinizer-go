package downloader

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/color"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (d *Downloader) download(ctx context.Context, url, destPath string, mediaType MediaType, options ...any) (*DownloadResult, error) {
	return d.downloadAttempts(ctx, url, destPath, mediaType, 0, options...)
}

type testDownloadProxyResolver struct {
	match            func(string) bool
	downloadOverride *models.ProxyConfig
	scraperProxy     *models.ProxyConfig
}

func (r testDownloadProxyResolver) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	if r.match == nil || !r.match(strings.ToLower(strings.TrimSpace(host))) {
		return nil, nil, false
	}
	return r.downloadOverride, r.scraperProxy, true
}

func createTestMovie() *models.Movie {
	rd := time.Date(2020, 9, 13, 0, 0, 0, 0, time.UTC)
	return &models.Movie{
		ID: "IPX-535", ContentID: "ipx00535", Title: "Test Movie", ReleaseDate: &rd,
		Poster:      models.PosterState{CoverURL: "http://example.com/cover.jpg"},
		TrailerURL:  "http://example.com/trailer.mp4",
		Screenshots: []string{"http://example.com/s1.jpg", "http://example.com/s2.jpg", "http://example.com/s3.jpg"},
		Actresses:   []models.Actress{{FirstName: "Momo", LastName: "Sakura", ThumbURL: "http://example.com/a1.jpg"}, {FirstName: "Test", LastName: "Actress", ThumbURL: "http://example.com/a2.jpg"}},
	}
}

func TestDownloader_DownloadAll(t *testing.T) {
	img := encodeSolidJPEG(t, 100, 150, color.RGBA{A: 255})
	var mu sync.Mutex
	reqs := make(map[string]int)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		mu.Lock()
		reqs[r.URL.Path]++
		mu.Unlock()
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(img)
	}))
	defer srv.Close()
	m := createTestMovie()
	m.Poster.CoverURL, m.Poster.PosterURL, m.TrailerURL = srv.URL+"/cover.jpg", srv.URL+"/poster.jpg", srv.URL+"/trailer.mp4"
	m.Screenshots = []string{srv.URL + "/s1.jpg", srv.URL + "/s2.jpg"}
	m.Actresses[0].ThumbURL, m.Actresses[1].ThumbURL = srv.URL+"/a1.jpg", ""
	res, err := NewDownloader(http.DefaultClient, afero.NewOsFs(), &Config{DownloadCover: true, DownloadPoster: true, DownloadExtrafanart: true, DownloadTrailer: true, DownloadActress: true}, nil).downloadAllWithExtrafanart(context.Background(), m, t.TempDir(), nil, true)
	require.True(t, err == nil && len(res) == 6)
	counts := make(map[MediaType]int)
	for _, r := range res {
		assert.True(t, r.Error == nil && r.Downloaded)
		counts[r.Type]++
	}
	mu.Lock()
	assert.True(t, counts[MediaTypeCover] == 1 && counts[MediaTypeExtrafanart] == 2)
	assert.Equal(t, map[string]int{"/cover.jpg": 1, "/poster.jpg": 1, "/s1.jpg": 1, "/s2.jpg": 1, "/trailer.mp4": 1, "/a1.jpg": 1}, reqs)
	mu.Unlock()
}

func TestDownload_CancelledContextAndTimeout(t *testing.T) {
	called := false
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := newMemDL(stubHTTPClient{fn: func(*http.Request) (*http.Response, error) { called = true; return nil, nil }}, &Config{DownloadTimeout: 60}).download(ctx, "https://example.com/t.jpg", "/tmp/t.jpg", MediaTypePoster)
	assert.True(t, errors.Is(err, context.Canceled) && !res.Downloaded && !called)
	if testing.Short() {
		return
	}
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", "10000")
		_, _ = w.Write([]byte("partial"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-done
	}))
	defer srv.Close()
	defer close(done)
	m := createTestMovie()
	m.Poster.CoverURL = srv.URL + "/slow.jpg"
	tctx, tcancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer tcancel()
	start := time.Now()
	res, err = NewDownloader(NewHTTPClient(HTTPClientConfig{Timeout: time.Second}), afero.NewOsFs(), &Config{DownloadCover: true, DownloadTimeout: 1}, nil).downloadCover(tctx, m, t.TempDir(), nil)
	assert.True(t, IsDownloadStalled(err) && !res.Downloaded && time.Since(start) <= 5*time.Second)
}

func BenchmarkDownload(b *testing.B) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(make([]byte, 1024*1024)) }))
	defer srv.Close()
	d := NewDownloader(http.DefaultClient, afero.NewMemMapFs(), &Config{DownloadCover: true, MediaFormatConfig: organizer.MediaFormatConfig{FanartFormat: "<ID>-fanart.jpg"}}, nil)
	m := createTestMovie()
	m.Poster.CoverURL = srv.URL + "/cover.jpg"
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := d.downloadCover(context.Background(), m, "/tmp/benchmark", nil); err != nil {
			b.Fatal(err)
		}
	}
}

func destSwapOnTakeFS(base afero.Fs, dest string) *hookFS {
	done := false
	return newRenameFS(base, func(o, n string) error {
		if !done && o == dest && strings.Contains(n, rollbackQuarantineSuffix) {
			done = true
			_ = base.Remove(dest)
			if err := afero.WriteFile(base, dest, []byte("racer pre-take swap"), 0o600); err != nil {
				return err
			}
		}
		return base.Rename(o, n)
	})
}

func TestReleaseExchangedPlaceholderW37_Legs(t *testing.T) {
	claimOf := func(fsys afero.Fs, p string) os.FileInfo {
		require.NoError(t, afero.WriteFile(fsys, p, nil, 0o600))
		return mustStat(t, fsys, p)
	}
	releaseClaimedReservation(afero.NewOsFs(), filepath.Join(t.TempDir(), "gone.dlbak.0123"), nil)
	base, sentinel := afero.NewMemMapFs(), errors.New("lstat wedged")
	require.NoError(t, releaseExchangedPlaceholder(base, "/never", claimOf(base, "/claim")))
	require.NoError(t, releaseExchangedPlaceholder(base, "/dest", claimOf(base, "/dest")))
	requireMissing(t, base, "/dest")

	cl := claimOf(base, "/claim")
	require.ErrorIs(t, releaseExchangedPlaceholder(failLstatWhen(base, func(n string) bool { return n == "/dest" }, sentinel), "/dest", cl), sentinel)
	mustWrite(t, base, "/dest", "foreign")
	require.ErrorIs(t, releaseExchangedPlaceholder(base, "/dest", cl), fsutil.ErrPublishCollision)
	requireBody(t, base, "/dest", "foreign")

	scratch, moved, afterMoves := "", false, 0
	b1 := afero.NewMemMapFs()
	c1 := claimOf(b1, "/dest")
	fs1 := &hookFS{
		Fs: b1,
		openFile: func(n string, flag int, p os.FileMode) (afero.File, error) {
			if scratch == "" && flag&os.O_EXCL != 0 && strings.Contains(n, rollbackQuarantineSuffix) && !strings.Contains(n, ".vac.") {
				scratch = n
			}
			return b1.OpenFile(n, flag, p)
		},
		rename: func(o, n string) error {
			err := b1.Rename(o, n)
			if err == nil && n == scratch && !strings.Contains(o, rollbackQuarantineSuffix) {
				moved = true
			}
			return err
		},
		stat: func(n string) (os.FileInfo, error) {
			if moved && n == scratch {
				if afterMoves++; afterMoves == 2 && b1.Remove(n) == nil {
					if err := afero.WriteFile(b1, n, []byte("w37x foreign scratch"), 0o600); err != nil {
						return nil, err
					}
				}
			}
			return b1.Stat(n)
		},
	}
	require.ErrorIs(t, releaseExchangedPlaceholder(fs1, "/dest", c1), fsutil.ErrTakeAsideForeign)
	requireBody(t, b1, "/dest", "w37x foreign scratch")
	for _, name := range dirNames(t, b1, "/") {
		require.NotContains(t, name, rollbackQuarantineSuffix)
	}
	b2 := afero.NewMemMapFs()
	c2 := claimOf(b2, "/dest")
	prevRand := rollbackQuarantineRandReader
	rollbackQuarantineRandReader = &failReader{err: sentinel}
	require.ErrorIs(t, releaseExchangedPlaceholder(b2, "/dest", c2), sentinel)
	rollbackQuarantineRandReader = prevRand

	b3 := afero.NewMemMapFs()
	c3 := claimOf(b3, "/dest")
	require.ErrorIs(t, releaseExchangedPlaceholder(destSwapOnTakeFS(b3, "/dest"), "/dest", c3), fsutil.ErrPublishCollision)
	requireBody(t, b3, "/dest", "racer pre-take swap")
}

func TestReleaseClaimedReservationW59(t *testing.T) {
	for _, tc := range []struct {
		failAt, swapAt int
		failErr        error
		swap, want     string
	}{{0, 2, nil, "foreign-occupant", "foreign-occupant"}, {3, 0, errors.New("indeterminate"), "", ""}} {
		fs, bk, calls := afero.NewOsFs(), filepath.Join(t.TempDir(), "poster.jpg.dlbak.0123"), 0
		f, _ := fs.OpenFile(bk, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		_ = f.Close()
		cl := mustStat(t, fs, bk)
		releaseClaimedReservation(newLstatFS(fs, func(n string) (os.FileInfo, bool, error) {
			if n == bk {
				calls++
				if tc.failAt > 0 && calls == tc.failAt {
					return nil, false, tc.failErr
				}
				if tc.swapAt > 0 && calls == tc.swapAt {
					mustWrite(t, fs, n, tc.swap)
				}
			}
			return baseLstat(fs, n)
		}), bk, cl)
		requireBodyOS(t, bk, tc.want)
	}
}

func TestHandoffViaVerifiedRenameW38(t *testing.T) {
	pair := func(base afero.Fs, dir string) (string, string, os.FileInfo) {
		dest := filepath.Join(dir, "poster.jpg")
		mustWriteAll(t, base, dest, "current")
		bk, cl, err := claimOverwriteBackupPath(base, dest, "w38-op")
		require.NoError(t, err)
		return dest, bk, cl
	}
	base, sentinel := afero.NewMemMapFs(), errors.New("entropy wedged")
	d, bk, cl := pair(base, "/out/w38-cf")
	prev := rollbackQuarantineRandReader
	rollbackQuarantineRandReader = &failReader{err: sentinel}
	err := handoffViaVerifiedRename(base, d, bk, cl)
	rollbackQuarantineRandReader = prev
	require.True(t, errors.Is(err, sentinel))
	requireBody(t, base, d, "current")
	requireMissing(t, base, bk)
	d2, bk2, cl2 := pair(base, "/out/w38-ts")
	require.ErrorIs(t, handoffViaVerifiedRename(destSwapOnTakeFS(base, bk2), d2, bk2, cl2), fsutil.ErrPublishCollision)
	requireBody(t, base, d2, "current")
	requireBody(t, base, bk2, "racer pre-take swap")

	for _, tc := range []struct {
		dir                         string
		vanish, lookup, wantRestore bool
	}{{"/out/w38-re", false, false, true}, {"/out/w38-rv", true, false, false}, {"/out/w38-fi", false, true, false}} {
		mb, taken, lookups := afero.NewMemMapFs(), false, 0
		dm, bkm, clm := pair(mb, tc.dir)
		hfs := &hookFS{
			Fs: mb,
			rename: func(o, n string) error {
				e := mb.Rename(o, n)
				if e == nil && !taken && o == bkm && strings.Contains(n, rollbackQuarantineSuffix) {
					taken = true
					if !tc.lookup {
						return afero.WriteFile(mb, bkm, []byte("plant"), 0o600)
					}
				}
				return e
			},
			stat: func(n string) (os.FileInfo, error) {
				if taken && n == bkm {
					lookups++
					if tc.vanish && lookups == 2 {
						_ = mb.Remove(n)
					} else if tc.lookup && lookups == 1 {
						return nil, sentinel
					}
				}
				return mb.Stat(n)
			},
		}
		err = handoffViaVerifiedRename(hfs, dm, bkm, clm)
		if tc.lookup {
			require.ErrorIs(t, err, sentinel)
			requireMissing(t, mb, bkm)
		} else if tc.wantRestore {
			require.True(t, errors.Is(err, fsutil.ErrPublishCollision) && errors.Is(err, fsutil.ErrTakeAsideRestoreFailed))
			requireBody(t, mb, bkm, "plant")
		} else {
			require.True(t, errors.Is(err, fsutil.ErrPublishCollision) && !errors.Is(err, fsutil.ErrTakeAsideRestoreFailed))
			requireMissing(t, mb, bkm)
		}
	}
	b4, name, term, vac := afero.NewMemMapFs(), "", "", 0
	d4, bk4, cl4 := pair(b4, "/out/w38-uw")
	require.NoError(t, handoffViaVerifiedRename(&hookFS{
		Fs: b4,
		openFile: func(n string, flag int, p os.FileMode) (afero.File, error) {
			if name == "" && flag&os.O_EXCL != 0 && strings.Contains(n, rollbackQuarantineSuffix) && !strings.Contains(n, ".vac.") {
				name = n
			}
			return b4.OpenFile(n, flag, p)
		},
		rename: func(o, n string) error {
			if name != "" && o == name && strings.Contains(n, ".vac.") {
				if vac++; vac == 2 {
					term = n
				}
			}
			return b4.Rename(o, n)
		},
		remove: func(n string) error {
			if term != "" && n == term {
				return errors.New("wedged")
			}
			return b4.Remove(n)
		},
	}, d4, bk4, cl4))
	requireBody(t, b4, bk4, "current")
	requireMissing(t, b4, d4)
}

func TestImageCompression(t *testing.T) {
	on, off := &Downloader{config: &Config{MaxImageSizeKB: 100, ImageQuality: 85}}, &Downloader{config: &Config{}}
	assert.True(t, on.shouldCompressImage(MediaTypeCover, nil) && on.shouldCompressImage(MediaTypePoster, []any{true}) && on.shouldCompressImage(MediaTypeExtrafanart, nil) && (&Downloader{config: &Config{MaxImageWidth: 3000}}).shouldCompressImage(MediaTypeCover, nil) && (&Downloader{config: &Config{MaxImageHeight: 3000}}).shouldCompressImage(MediaTypeCover, nil))
	assert.False(t, on.shouldCompressImage(MediaTypeTrailer, nil) || on.shouldCompressImage(MediaTypeActress, nil) || on.shouldCompressImage(MediaTypePoster, []any{true, skipImageCompression{}}) || off.shouldCompressImage(MediaTypeCover, nil))
	srv, _ := serveBytes(t, "image/jpeg", noisyJPEG(t, 1200, 800))
	fs := afero.NewMemMapFs()
	res, err := NewDownloader(srv.Client(), fs, &Config{DownloadPoster: true, MaxImageWidth: 200, MaxImageHeight: 200, ImageQuality: 80, MediaFormatConfig: organizer.MediaFormatConfig{PosterFormat: "<ID>-poster.jpg"}}, nil).downloadPoster(context.Background(), &models.Movie{ID: "STAR-500", Poster: models.PosterState{CoverURL: srv.URL + "/p.jpg", ShouldCropPoster: true}}, "/out", nil)
	require.True(t, err == nil && res.Downloaded)
	c1, _ := jpeg.DecodeConfig(bytes.NewReader(mustRead(t, fs, res.LocalPath)))
	assert.True(t, c1.Width <= 200 && c1.Height <= 200)
	assertNoUniqueTemps(t, fs, "/out")

	orig := noisyJPEG(t, 640, 480)
	srv2, _ := serveBytes(t, "image/jpeg", orig)
	fs2 := afero.NewMemMapFs()
	res, err = NewDownloader(srv2.Client(), fs2, &Config{DownloadCover: true, MaxImageWidth: 320, MaxImageHeight: 320, MaxImageSizeKB: 40, ImageQuality: 80, MediaFormatConfig: organizer.MediaFormatConfig{FanartFormat: "<ID>-fanart.jpg"}}, nil).downloadCover(context.Background(), &models.Movie{ID: "STAR-835", Poster: models.PosterState{CoverURL: srv2.URL + "/c.jpg"}}, "/out", nil)
	saved := mustRead(t, fs2, res.LocalPath)
	c2, _ := jpeg.DecodeConfig(bytes.NewReader(saved))
	assert.True(t, len(orig) > 40*1024 && err == nil && res.Downloaded && int64(len(saved)) == res.Size && c2.Width == 320 && c2.Height == 240)
}

func TestCompressDownloadedImage(t *testing.T) {
	big, small := noisyJPEG(t, 320, 240), noisyJPEG(t, 120, 16)
	const maxKB, staged = 10, "/out/cover.jpg.staged.tmp"
	for _, tt := range []struct {
		fail, dest    string
		data          []byte
		missing, same bool
		written       int64
		maxW          int
	}{
		{"", "", []byte("small"), false, true, 0, 0},
		{"", "", small, false, true, 0, 320},
		{"", "", small, false, false, 0, 60},
		{"", "", big, true, true, 0, 0},
		{"", "", bytes.Repeat([]byte("x"), maxKB*1024+1), false, true, 0, 0},
		{"", "/out/cover.png", big, false, true, 0, 0},
		{"", "", big, false, true, maxCompressInputBytes + 1, 0},
		{"claim", "", big, false, true, 0, 0},
		{"write", "", big, false, true, 0, 0},
		{"close", "", big, false, true, 0, 0},
		{"stat", "", big, false, true, 0, 0},
		{"", "", big, false, false, 0, 0},
		{"swap", "", big, false, false, 0, 0},
	} {
		base := afero.NewMemMapFs()
		if !tt.missing {
			require.NoError(t, afero.WriteFile(base, staged, tt.data, 0o600))
		}
		fs := newOpenFileFS(base, func(n string, flag int, p os.FileMode) (afero.File, error) {
			if flag&os.O_EXCL == 0 {
				return base.OpenFile(n, flag, p)
			}
			if tt.fail == "claim" {
				return nil, errors.New("rofs")
			}
			if tt.fail == "swap" {
				swapFile(t, base, staged, "foreign occupant")
			}
			f, err := base.OpenFile(n, flag, p)
			if err != nil {
				return nil, err
			}
			return &hookFile{
				File: f,
				write: func(b []byte) (int, error) {
					if tt.fail == "write" {
						return 0, errors.New("full")
					}
					return f.Write(b)
				},
				stat: func() (os.FileInfo, error) {
					if tt.fail == "stat" {
						return nil, errors.New("stat")
					}
					return f.Stat()
				},
				close: func() error {
					err := f.Close()
					if tt.fail == "close" {
						return errors.New("close")
					}
					return err
				},
			}, nil
		})
		dest, written := "/out/cover.jpg", int64(len(tt.data))
		if tt.dest != "" {
			dest = tt.dest
		}
		if tt.written != 0 {
			written = tt.written
		}
		gotP, gotS, gotID := (&Downloader{fs: fs, config: &Config{MaxImageWidth: tt.maxW, MaxImageSizeKB: maxKB, ImageQuality: 80}}).compressDownloadedImage(staged, dest, written, "http://example.test/cover.jpg")
		if tt.same {
			assert.True(t, gotP == staged && gotS == written && !gotID.known)
			continue
		}
		assert.True(t, gotP != staged && gotID.known)
		if tt.fail == "swap" {
			requireBody(t, base, staged, "foreign occupant")
		} else {
			requireMissing(t, base, staged)
		}
		saved := mustRead(t, base, gotP)
		_, err := jpeg.DecodeConfig(bytes.NewReader(saved))
		assert.True(t, err == nil && int64(len(saved)) == gotS)
	}
}

func TestReadStagedImage(t *testing.T) {
	base := afero.NewMemMapFs()
	mustWrite(t, base, "/staged.tmp", "0123456789")
	data, id, err := readStagedImage(base, "/staged.tmp")
	require.True(t, err == nil && string(data) == "0123456789" && destStillHoldsInstalledObject(base, "/staged.tmp", id))
	for _, fail := range []string{"stat", "read"} {
		_, _, err = readStagedImage(newOpenFS(base, func(n string) (afero.File, error) {
			f, oerr := base.Open(n)
			if oerr != nil {
				return nil, oerr
			}
			return &hookFile{
				File: f,
				stat: func() (os.FileInfo, error) {
					if fail == "stat" {
						return nil, errors.New("stat failed")
					}
					return f.Stat()
				},
				read: func(b []byte) (int, error) {
					if fail == "read" {
						return 0, errors.New("read failed")
					}
					return f.Read(b)
				},
			}, nil
		}), "/staged.tmp")
		assert.ErrorContains(t, err, fail+" failed")
	}
	_, _, err = readStagedImage(base, "/missing.tmp")
	assert.Error(t, err)
	stub(t, &maxCompressInputBytes, int64(4))
	_, _, err = readStagedImage(base, "/staged.tmp")
	assert.ErrorContains(t, err, "compression input limit")
}

func TestConfigAndMiscHelpers(t *testing.T) {
	assert.Nil(t, ConfigFromAppConfig(nil, nfo.NFONameConfig{}))
	cfg := &config.Config{Output: config.OutputConfig{
		MediaFormat: config.OutputMediaFormatConfig{PosterFormat: "jpg", FanartFormat: "webp", TrailerFormat: "mp4", ScreenshotFormat: "jpg", ScreenshotFolder: "screenshots", ScreenshotPadding: 4, ActressFolder: "actress", ActressFormat: "{name}"},
		Download:    config.OutputDownloadConfig{DownloadCover: true, DownloadPoster: true, DownloadTrailer: true, DownloadTimeout: 30},
	}}
	res := ConfigFromAppConfig(cfg, nfo.NFONameConfigFromAppConfig(cfg))
	require.True(t, res != nil && res.PosterFormat == "jpg" && res.DownloadCover && res.DownloadTimeout == 30)
	assert.Contains(t, (&DownloadPartialError{Attempted: 3, Succeeded: 1}).Error(), "3 critical media attempted")
	r := NewStallReader(newMockReadCloser([]byte("x"), 10*time.Millisecond), 100*time.Millisecond, context.Background())
	r.Disarm()
	r.Disarm()
	_ = r.Close()
	assert.Nil(t, (&adaptiveDownloaderHTTPClient{}).resolveScraperDownloadProxy(nil, nil))
	_, dlErr := newMemDL(http.DefaultClient, &Config{DownloadTimeout: 60}).download(context.Background(), "://invalid", "/tmp/file.jpg", MediaTypeCover)
	assert.Error(t, dlErr)
	f, refErr := openRestoreSourceNoFollow(failOpenFileWhen(afero.NewMemMapFs(), func(string, int) bool { return true }, fsutil.ErrOpenNoFollowSymlink), "/bk/poster.jpg.dlbak")
	require.True(t, f == nil && errors.Is(refErr, ErrRestoreSourceRefused))
}

func TestReservationWaitAndRetry(t *testing.T) {
	d, m := newMemDL(http.DefaultClient, posterCfg()), &models.Movie{ID: "TEST-CANCEL", Poster: models.PosterState{CoverURL: "https://example.com/c.png", ShouldCropPoster: true}}
	p, dedup := d.pathResolver.ResolvePosterPath(m, nil, true, d.buildTemplateContext(m, nil), "/output"), &sync.Map{}
	owner, _, err := acquireDownloadReservation(context.Background(), dedup, p)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := d.downloadPoster(ctx, m, "/output", nil, true, dedup)
	assert.True(t, errors.Is(err, context.Canceled) && errors.Is(res.Error, context.Canceled))
	finishDownloadReservation(dedup, p, owner, false)

	d2 := &sync.Map{}
	d2.Store(p, struct{}{})
	res, err = d.downloadPoster(context.Background(), m, "/output", nil, true, d2)
	require.True(t, err == nil && res.Skipped && !res.Downloaded)

	d3, sp := &sync.Map{}, "/output/shared.jpg"
	failed := &downloadReservation{done: make(chan struct{})}
	close(failed.done)
	d3.Store(sp, failed)
	go func() { time.Sleep(time.Millisecond); d3.Delete(sp) }()
	got, skipped, err := acquireDownloadReservation(context.Background(), d3, sp)
	require.True(t, err == nil && !skipped)
	finishDownloadReservation(d3, sp, got, true)

	d4 := &sync.Map{}
	ow4, _, _ := acquireDownloadReservation(context.Background(), d4, sp)
	res, err = d.download(ctx, "https://example.com/shared.jpg", sp, MediaTypeCover, true, d4)
	assert.True(t, errors.Is(err, context.Canceled) && errors.Is(res.Error, context.Canceled))
	finishDownloadReservation(d4, sp, ow4, false)
}

type digestFile struct {
	hookFile
	invalidFD bool
}

func (f *digestFile) Fd() uintptr {
	if !f.invalidFD {
		if fd, ok := f.File.(interface{ Fd() uintptr }); ok {
			return fd.Fd()
		}
	}
	return ^uintptr(0)
}

type digestInfo struct {
	os.FileInfo
	mode os.FileMode
	size int64
}

func (i digestInfo) Mode() os.FileMode { return i.mode }
func (i digestInfo) Size() int64       { return i.size }

type nilSysInfo struct{ os.FileInfo }

func (nilSysInfo) Sys() interface{} { return nil }

func TestDigestVerifiedInstall(t *testing.T) {
	for _, name := range []string{"strong", "weak", "nil-identity", "link-identity", "open-error", "stat-error", "nil-info", "nonregular", "handle-successor", "handle-aba", "missing-handle-key", "weak-successor", "metadata-change", "read-error", "post-stat-error", "post-read-successor"} {
		if name == "post-read-successor" && runtime.GOOS == "windows" {
			continue
		}
		base, path, own := afero.NewOsFs(), filepath.Join(t.TempDir(), "output"), "owneddata"
		mustWrite(t, base, path+".input", own)
		installed, err := fsutil.CopyFileNoReplaceVerifiedInstall(base, path+".input", path, func(string, os.FileInfo) error { return nil })
		require.NoError(t, err)
		info := mustStat(t, base, path)
		if _, _, strong := fsutil.BoundObjectIdentity(base, path, info); !strong {
			t.Skip("native strong identity unavailable")
		}
		fault, openPath := errors.New("digest fault"), path
		swap := func(s string) {
			require.NoError(t, base.Rename(path, path+".owned"))
			mustWrite(t, base, path, s)
			_ = base.Chtimes(path, info.ModTime(), info.ModTime())
		}
		switch name {
		case "weak", "weak-successor":
			installed = fsutil.NewWeakBoundInstallIdentity(info)
		case "link-identity":
			installed = fsutil.NewBoundInstallLinkIdentity(nil, path+".target")
		case "nil-identity":
			installed = nil
		case "handle-aba":
			openPath = path + ".foreign"
			mustWrite(t, base, openPath, "foreign!!")
			_ = base.Chtimes(openPath, info.ModTime(), info.ModTime())
		}
		fs := &hookLstaterFS{hookFS: hookFS{Fs: base, open: func(string) (afero.File, error) {
			if name == "open-error" {
				return nil, fault
			}
			if name == "handle-successor" {
				swap("foreign!!")
			}
			if name == "weak-successor" {
				swap("foreign longer payload")
			}
			file, oerr := restoreOpenReplacementSource(base, openPath)
			if oerr != nil {
				return nil, oerr
			}
			calls, didRead := 0, false
			return &digestFile{invalidFD: name == "missing-handle-key", hookFile: hookFile{
				File: file,
				stat: func() (os.FileInfo, error) {
					calls++
					if name == "stat-error" || (name == "post-stat-error" && calls == 2) {
						return nil, fault
					}
					if name == "nil-info" {
						return nil, nil
					}
					cur, serr := file.Stat()
					if serr != nil {
						return nil, serr
					}
					switch name {
					case "missing-handle-key":
						return nilSysInfo{FileInfo: cur}, nil
					case "nonregular":
						return digestInfo{FileInfo: cur, mode: os.ModeDir, size: cur.Size()}, nil
					case "metadata-change":
						return digestInfo{FileInfo: cur, mode: cur.Mode(), size: cur.Size() + 1}, nil
					}
					return cur, nil
				},
				read: func(b []byte) (int, error) {
					if name == "post-read-successor" && !didRead {
						didRead = true
						swap("foreign!!")
					}
					if name == "read-error" {
						return 0, fault
					}
					return file.Read(b)
				},
			}}, nil
		}}}
		digest, derr := digestVerifiedInstall(fs, path, installed)
		if name == "strong" || name == "weak" {
			require.True(t, derr == nil && digest == sha256Hex([]byte(own)), name)
		} else {
			require.True(t, derr != nil && digest == "", name)
		}
		if name == "handle-aba" {
			requireBody(t, base, path, own)
			requireBody(t, base, openPath, "foreign!!")
		}
	}
}

func TestDownload_UserAgentAndExtrafanartOverride(t *testing.T) {
	golden, err := os.ReadFile(filepath.Join("testdata", "poster.jpg.golden"))
	require.NoError(t, err)
	calls := 0
	client := stubHTTPClient{fn: func(req *http.Request) (*http.Response, error) {
		calls++
		assert.True(t, req.URL.String() == "https://example.com/test.jpg" && req.Header.Get("User-Agent") == "TestAgent/1.0")
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(golden))}, nil
	}}
	res, err := newMemDL(client, &Config{DownloadTimeout: 60, UserAgent: "TestAgent/1.0"}).download(context.Background(), "https://example.com/test.jpg", "/tmp/test.jpg", MediaTypePoster)
	assert.True(t, err == nil && res.Downloaded && calls == 1)

	srv, _ := serveBytes(t, "application/octet-stream", []byte("screenshot"))
	m, f := createTestMovie(), false
	m.Screenshots = []string{srv.URL + "/1.jpg"}
	out, err := newMemDL(http.DefaultClient, &Config{DownloadExtrafanart: true, MediaFormatConfig: organizer.MediaFormatConfig{ScreenshotFolder: "extrafanart", ScreenshotFormat: "fanart<INDEX:2>.jpg", ScreenshotPadding: 2}}).Download(context.Background(), DownloadCmd{Movie: m, DestDir: "/movie", DownloadExtrafanart: &f})
	require.NoError(t, err)
	for _, r := range out.Results {
		assert.NotEqual(t, MediaTypeExtrafanart, r.Type)
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

type typedDNSFailure struct{ cause *net.DNSError }

func (e typedDNSFailure) Error() string { return "resolver adapter: " + e.cause.Error() }
func (e typedDNSFailure) As(target any) bool {
	if dns, ok := target.(**net.DNSError); ok {
		*dns = e.cause
		return true
	}
	return false
}

func TestRetryBehaviorAndClassification(t *testing.T) {
	op, c := &retryableOperation{initialDelay: time.Millisecond, maxDelay: 2 * time.Millisecond}, 0
	assert.True(t, op.ExecuteWithRetry(context.Background(), func() error { c++; return &statusError{statusCode: 503} }, -1, "https://example.com/a.jpg") != nil && c == 1)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.ErrorIs(t, op.ExecuteWithRetry(ctx, func() error { return nil }, 2, "https://example.com/a.jpg"), context.Canceled)
	op2, c2 := &retryableOperation{initialDelay: 2 * time.Millisecond, maxDelay: time.Millisecond}, 0
	assert.True(t, op2.ExecuteWithRetry(context.Background(), func() error {
		c2++
		if c2 < 2 {
			return &statusError{statusCode: 503}
		}
		return nil
	}, 2, "https://example.com/a.jpg") == nil && c2 == 2)
	ctx2, cancel2 := context.WithCancel(context.Background())
	assert.ErrorIs(t, (&retryableOperation{initialDelay: time.Second, maxDelay: time.Second}).ExecuteWithRetry(ctx2, func() error { cancel2(); return &statusError{statusCode: 503} }, 2, "https://example.com/a.jpg"), context.Canceled)

	dns := &net.DNSError{Err: "resolver unavailable", Name: "media.invalid"}
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{&statusError{statusCode: 503}, true}, {&statusError{statusCode: 500}, true}, {&statusError{statusCode: 429}, true},
		{&statusError{statusCode: 404}, false}, {&statusError{statusCode: 403}, false}, {&statusError{statusCode: 401}, false}, {&statusError{statusCode: 400}, false},
		{&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}, true}, {&net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}, true},
		{&net.DNSError{Err: "no such host", Name: "example.invalid"}, true}, {&net.OpError{Op: "read", Net: "tcp", Err: timeoutErr{}}, true},
		{fmt.Errorf("dl: %w", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}), true}, {fmt.Errorf("dl: %w", &net.DNSError{Err: "no such host", Name: "example.invalid"}), true},
		{fmt.Errorf("dl: %w", &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}), true},
		{fmt.Errorf("dl: %w", &statusError{statusCode: 503}), true}, {fmt.Errorf("dl: %w", &statusError{statusCode: 404}), false},
		{typedDNSFailure{cause: dns}, true}, {fmt.Errorf("dl: %w", typedDNSFailure{cause: dns}), true}, {nil, false}, {errors.New("unknown"), false},
	} {
		assert.Equal(t, tc.want, isRetryableError(tc.err))
	}
}

func TestInstalledReplacementFactsWithoutBoundIdentity(t *testing.T) {
	fs, p, body := afero.NewMemMapFs(), "/installed/poster.jpg", "installed image bytes"
	mustWrite(t, fs, p, body)
	info := mustStat(t, fs, p)
	facts, err := captureInstalledReplacementFacts(fs, p)
	require.True(t, err == nil && facts.Size == int64(len(body)) && facts.ModUnix == info.ModTime().Unix() && facts.SHA256 == sha256Hex([]byte(body)))
	if runtime.GOOS != "windows" {
		lp, target := filepath.Join(t.TempDir(), "installed-link"), "missing-video.mp4"
		require.NoError(t, os.Symlink(target, lp))
		li := mustLstat(t, lp)
		facts, err = captureInstalledReplacementFacts(afero.NewOsFs(), lp)
		require.True(t, err == nil && facts.Size == int64(len(target)) && facts.ModUnix == li.ModTime().Unix() && facts.SHA256 == sha256Hex([]byte(target)))
	}
}

func TestFilenameAndTrailerPathSanitization(t *testing.T) {
	d, m := NewDownloader(nil, nil, &Config{MediaFormatConfig: organizer.MediaFormatConfig{ActressFormat: "<ACTORNAME>.jpg"}}, nil), &models.Movie{ID: "IPX-123"}
	for _, tc := range []struct{ a, want string }{{"../../etc/passwd", "-..-etc-passwd.jpg"}, {`A:B*C?D"E<F>G|H\I`, "A -BCD'E(F)G-H-I.jpg"}, {"CON", "_CON.jpg"}} {
		got := d.generateActressFilename(m, tc.a, "<ACTORNAME>.jpg")
		assert.True(t, got == tc.want && filepath.Base(got) == got)
	}
	res, ctx := NewMediaPathResolver(organizer.MediaFormatConfig{TrailerFormat: "<ID>-trailer"}, template.NewEngine()), &template.Context{ID: "IPX-123"}
	for _, tc := range []struct{ url, ext string }{
		{"https://cdn.example.com/v/ipx.mp4?Expires=1&Signature=a/b:c", ".mp4"}, {"https://cdn.example.com/v/ipx.webm?token=123#t=5", ".webm"},
		{"https://cdn.example.com/v/ipx.mp4:evil", ".mp4"}, {"https://cdn.example.com/v/ipx.verylongextension", ".mp4"}, {"https://cdn.example.com/v/stream?id=42", ".mp4"}, {"://bad-url", ".mp4"},
	} {
		got := res.ResolveTrailerPath(&models.Movie{ID: "IPX-123", TrailerURL: tc.url}, true, ctx, "/out")
		require.True(t, got == filepath.Join("/out", "IPX-123-trailer"+tc.ext) && !strings.ContainsAny(got, "?:"))
	}
}

func TestProxySelectionAndHTTPClient(t *testing.T) {
	gp := &models.ProxyProfile{URL: "http://global:8080"}
	c := &adaptiveDownloaderHTTPClient{httpCfg: HTTPClientConfig{GlobalProxyConfig: &models.ProxyConfig{Enabled: true, Profiles: map[string]models.ProxyProfile{"custom": {URL: "http://custom:8080"}}}, GlobalProxy: gp}}
	assert.True(t, c.resolveScraperDownloadProxy(&models.ProxyConfig{Enabled: true, Profile: "custom"}, nil).URL == "http://custom:8080" && c.resolveScraperDownloadProxy(nil, &models.ProxyConfig{Enabled: false}) == nil && c.resolveScraperDownloadProxy(nil, nil).URL == "http://global:8080" && c.selectProxyForRequest(nil) == nil && c.selectProxyForRequest(httptest.NewRequest(http.MethodGet, "http:///path", nil)) == nil)
	c.proxyResolvers = []models.DownloadProxyResolver{testDownloadProxyResolver{match: func(string) bool { return false }}}
	assert.Equal(t, "http://global:8080", c.selectProxyForRequest(httptest.NewRequest(http.MethodGet, "http://example.com/x.jpg", nil)).URL)
	ac, ok := NewHTTPClient(HTTPClientConfig{Timeout: 60 * time.Second, DownloadProxy: gp}).(*adaptiveDownloaderHTTPClient)
	require.True(t, ok && ac.forceClient != nil)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fixture" && r.Header.Get("X-Fixture") != "constructor" {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()
	direct, _ := httpclient.NewHTTPClient(nil, 10*time.Second)
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/x.jpg", nil)
	resp, err := (&adaptiveDownloaderHTTPClient{forceClient: direct}).Do(req)
	require.True(t, err == nil && resp.StatusCode == http.StatusOK)
	_ = resp.Body.Close()
	resp, err = (&adaptiveDownloaderHTTPClient{
		directClient:   direct,
		httpCfg:        HTTPClientConfig{GlobalProxyConfig: &models.ProxyConfig{Enabled: true}, GlobalProxy: &models.ProxyProfile{URL: "http://[::1]:%invalid"}},
		proxyResolvers: []models.DownloadProxyResolver{testDownloadProxyResolver{match: func(string) bool { return true }, downloadOverride: &models.ProxyConfig{Enabled: true}}},
		clients:        make(map[string]httpclient.HTTPClient),
	}).Do(req)
	require.True(t, err == nil && resp.StatusCode == http.StatusOK)
	_ = resp.Body.Close()

	stub(t, &newHTTPClientFunc, func(*models.ProxyProfile, time.Duration) (*http.Client, error) { return nil, errors.New("mock") })
	fallback := NewHTTPClient(HTTPClientConfig{Timeout: 5 * time.Second, DownloadProxy: &models.ProxyProfile{URL: "http://proxy.example.com:8080"}})
	req2, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/fixture", nil)
	req2.Header.Set("X-Fixture", "constructor")
	resp, err = fallback.Do(req2)
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = fallback.Do(req2.Clone(ctx))
	require.True(t, string(body) == "ok" && errors.Is(err, context.Canceled))

	cache, prof := &adaptiveDownloaderHTTPClient{timeout: 10 * time.Second, clients: make(map[string]httpclient.HTTPClient)}, &models.ProxyProfile{URL: "http://proxy:8080", Username: "u", Password: "p"}
	c1, err1 := cache.getOrCreateProxyClient(prof)
	c2, err2 := cache.getOrCreateProxyClient(prof)
	require.True(t, err1 == nil && err2 == nil && c1 == c2)
}

func TestInstallOverwritingW45_AndValidateHandle(t *testing.T) {
	fix := func(fs afero.Fs, dir, body string) (string, string, stagedInstallProvenance) {
		s, d, p := stageWithHandle(t, fs, dir, body)
		require.NoError(t, p.handle.Close())
		p.handle = nil
		return s, d, p
	}
	fs := afero.NewMemMapFs()
	s, d, p := fix(fs, "/w45/create", "AAA")
	swapFile(t, fs, s, "BBBB-foreign-substitute")
	sk, rp, err := newLockedDownloader(fs).installOverwriting(context.Background(), s, d, downloadLedger{}, p)
	require.True(t, errors.Is(err, errStagedInputSubstituted) && !sk && !rp)
	requireBody(t, fs, s, "BBBB-foreign-substitute")
	requireMissing(t, fs, d)

	s2, d2, p2 := fix(fs, "/w45/vanish", "AAA")
	_ = fs.Remove(s2)
	_, _, err = newLockedDownloader(fs).installOverwriting(context.Background(), s2, d2, downloadLedger{}, p2)
	require.True(t, err != nil && !errors.Is(err, errStagedInputSubstituted))

	s3, d3, p3 := fix(fs, "/w45/replace", "NEW-VALID")
	mustWrite(t, fs, d3, "old poster bytes")
	swapFile(t, fs, s3, "SUBSTITUTE!!!bigger")
	rec := &mockLedger{}
	sk, rp, err = newLockedDownloader(fs).installOverwriting(context.Background(), s3, d3, downloadLedger{opID: "w45-swap", recorder: rec}, p3)
	require.True(t, errors.Is(err, errStagedInputSubstituted) && !sk && rp && len(rec.getReleased()) == 1)
	requireBody(t, fs, d3, "old poster bytes")
	requireBody(t, fs, s3, "SUBSTITUTE!!!bigger")
	requireMissing(t, fs, rec.getReleased()[0].backupPath)

	if runtime.GOOS != "windows" {
		osfs, dir := afero.NewOsFs(), t.TempDir()
		s4, d4, p4 := fix(osfs, dir, "VALID")
		_ = os.Remove(s4)
		mustWriteOS(t, filepath.Join(dir, "tgt"), "foreign")
		if os.Symlink(filepath.Join(dir, "tgt"), s4) == nil {
			_, _, err = newLockedDownloader(osfs).installOverwriting(context.Background(), s4, d4, downloadLedger{}, p4)
			require.ErrorIs(t, err, errStagedInputSubstituted)
		}
	}
	mustWrite(t, fs, "/tmp-dl", "\xff\xd8\xff\xe0jpeg-bytes")
	info, h, err := validateDownloadedMedia(fs, "/tmp-dl", "", "/out/cover.jpg")
	require.True(t, err == nil && installedIdentityFromFileInfo(info).known)
	_ = h.Close()
	statErr := errors.New("stat fail")
	_, _, err = validateDownloadedMedia(newOpenFS(fs, func(n string) (afero.File, error) {
		f, oerr := fs.Open(n)
		require.NoError(t, oerr)
		return &hookFile{File: f, stat: func() (os.FileInfo, error) { return nil, statErr }}, nil
	}), "/tmp-dl", "", "/out/cover.jpg")
	require.ErrorIs(t, err, statErr)
}

func TestDownloadW45_SwapBetweenValidationAndInstallRefused(t *testing.T) {
	payload, dir, osfs := []byte("\xff\xd8\xff\xe0 genuine downloaded jpeg bytes"), t.TempDir(), afero.NewOsFs()
	srv, _ := serveBytes(t, "application/octet-stream", payload)
	dest := filepath.Join(dir, "poster.jpg")
	var mu sync.Mutex
	var swapped bool
	var swapErr error
	swapFS := newLstatFS(osfs, func(n string) (os.FileInfo, bool, error) {
		mu.Lock()
		if !swapped && swapErr == nil && strings.HasSuffix(n, ".tmp") {
			if _, err := osfs.Stat(n); err == nil {
				if runtime.GOOS != "windows" {
					swapErr = osfs.Rename(n, n+".hidden")
				}
				if swapErr == nil {
					swapErr = afero.WriteFile(osfs, n, []byte("planted substitute payload"), 0o600)
				}
				swapped = swapErr == nil
			}
		}
		err := swapErr
		mu.Unlock()
		if err != nil {
			return nil, false, err
		}
		return baseLstat(osfs, n)
	})
	res, err := NewDownloader(http.DefaultClient, swapFS, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry()).download(context.Background(), srv.URL+"/p.jpg", dest, MediaTypePoster, true)
	require.True(t, errors.Is(err, errStagedInputSubstituted) && errors.Is(res.Error, errStagedInputSubstituted) && !res.Downloaded)
	requireMissingOS(t, dest)
	var tmps, hids []string
	for _, name := range dirNames(t, osfs, dir) {
		if strings.HasSuffix(name, ".tmp") {
			tmps = append(tmps, name)
		} else if strings.HasSuffix(name, ".tmp.hidden") {
			hids = append(hids, name)
		}
	}
	require.Len(t, tmps, 1)
	requireBodyOS(t, filepath.Join(dir, tmps[0]), "planted substitute payload")
	if runtime.GOOS == "windows" {
		require.Empty(t, hids)
	} else {
		require.True(t, len(hids) == 1 && bytes.Equal(payload, mustReadOS(t, filepath.Join(dir, hids[0]))))
	}
}

type renderRecEngine struct {
	template.EngineInterface
	ctxs []*template.Context
	err  error
}

func (e *renderRecEngine) Execute(fmtStr string, ctx *template.Context) (string, error) {
	e.ctxs = append(e.ctxs, ctx.Clone())
	if e.err != nil {
		return "", e.err
	}
	return e.EngineInterface.Execute(fmtStr, ctx)
}

func TestTemplateRenderOptionsDownloaderMultipartAndFallback(t *testing.T) {
	eng := &renderRecEngine{EngineInterface: template.NewEngine()}
	d := NewDownloader(nil, afero.NewMemMapFs(), &Config{ActorFirstNameOrder: true}, eng)
	m := &models.Movie{ID: "PART-001", Actresses: []models.Actress{{FirstName: "Yui", LastName: "Hatano"}}}
	ctx := d.buildTemplateContext(m, &MultipartInfo{IsMultiPart: true, PartNumber: 2, PartSuffix: "-B"})
	got, err := eng.Execute("<ID>-<PART:02><PARTSUFFIX>-<MULTIPART>-<ACTORS>", ctx)
	require.True(t, err == nil && got == "PART-001-02-B-true-Yui Hatano" && ctx.Index == 0 && d.generateActressFilename(m, "Portrait", "") == "" && len(eng.ctxs) == 1)
	eng.err = errors.New("render failed")
	require.True(t, d.generateActressFilename(m, "Bad/Name", "<ACTORS>") == "Bad-Name.jpg" && len(eng.ctxs) == 2 && !eng.ctxs[1].IsMultiPart && eng.ctxs[1].PartNumber == 0)
}
