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
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func (d *Downloader) download(ctx context.Context, url, destPath string, mediaType MediaType, options ...any) (*DownloadResult, error) {
	return d.downloadAttempts(ctx, url, destPath, mediaType, 0, options...)
}

type testDownloadProxyResolver struct {
	match            func(host string) bool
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
		Actresses: []models.Actress{
			{FirstName: "Momo", LastName: "Sakura", ThumbURL: "http://example.com/a1.jpg"},
			{FirstName: "Test", LastName: "Actress", ThumbURL: "http://example.com/a2.jpg"},
		},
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
	cfg := &Config{DownloadCover: true, DownloadPoster: true, DownloadExtrafanart: true, DownloadTrailer: true, DownloadActress: true}
	res, err := NewDownloader(http.DefaultClient, afero.NewOsFs(), cfg, nil).downloadAllWithExtrafanart(context.Background(), m, t.TempDir(), nil, true)
	require.True(t, err == nil && len(res) == 6)
	counts := make(map[MediaType]int)
	for _, r := range res {
		assert.True(t, r.Error == nil && r.Downloaded)
		counts[r.Type]++
	}
	assert.True(t, counts[MediaTypeCover] == 1 && counts[MediaTypeExtrafanart] == 2)
	mu.Lock()
	assert.Equal(t, map[string]int{"/cover.jpg": 1, "/poster.jpg": 1, "/s1.jpg": 1, "/s2.jpg": 1, "/trailer.mp4": 1, "/a1.jpg": 1}, reqs)
	mu.Unlock()
}

func TestDownloader_DownloadExtrafanart_PartialFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/s2.jpg" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte("screenshot data"))
	}))
	defer srv.Close()
	m := createTestMovie()
	m.Screenshots = []string{srv.URL + "/s1.jpg", srv.URL + "/s2.jpg", srv.URL + "/s3.jpg"}
	cfg := &Config{DownloadExtrafanart: true, MediaFormatConfig: organizer.MediaFormatConfig{ScreenshotFolder: "extrafanart"}}
	res, err := NewDownloader(http.DefaultClient, afero.NewOsFs(), cfg, nil).downloadExtrafanart(context.Background(), m, t.TempDir(), nil, true)
	require.True(t, err == nil && len(res) == 3)
	ok, fail := 0, 0
	for _, r := range res {
		if r.Downloaded {
			ok++
		} else if r.Error != nil {
			fail++
		}
	}
	assert.True(t, ok == 2 && fail == 1)
}

func TestDownload_CancelledContextAndTimeout(t *testing.T) {
	t.Run("cancelled", func(t *testing.T) {
		called := false
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		res, err := NewDownloader(stubHTTPClient{fn: func(*http.Request) (*http.Response, error) { called = true; return nil, nil }}, afero.NewMemMapFs(), &Config{DownloadTimeout: 60}, nil).download(ctx, "https://example.com/t.jpg", "/tmp/t.jpg", MediaTypePoster)
		assert.True(t, errors.Is(err, context.Canceled) && !res.Downloaded && !called)
	})
	t.Run("timeout", func(t *testing.T) {
		if testing.Short() {
			t.Skip("short mode")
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
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		start := time.Now()
		res, err := NewDownloader(NewHTTPClient(HTTPClientConfig{Timeout: time.Second}), afero.NewOsFs(), &Config{DownloadCover: true, DownloadTimeout: 1}, nil).downloadCover(ctx, m, t.TempDir(), nil)
		assert.True(t, IsDownloadStalled(err) && !res.Downloaded && time.Since(start) <= 5*time.Second)
	})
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

func TestReleaseExchangedPlaceholderW37_Legs(t *testing.T) {
	claimOf := func(t *testing.T, fsys afero.Fs, p string) os.FileInfo {
		t.Helper()
		require.NoError(t, afero.WriteFile(fsys, p, nil, 0o600))
		info, _ := fsys.Stat(p)
		return info
	}
	releaseClaimedReservation(afero.NewOsFs(), filepath.Join(t.TempDir(), "gone.dlbak.0123"), nil)
	t.Run("vanished and verified", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, releaseExchangedPlaceholder(base, "/never", claimOf(t, base, "/claim")))
		require.NoError(t, releaseExchangedPlaceholder(base, "/dest", claimOf(t, base, "/dest")))
		requireMissing(t, base, "/dest")
	})
	t.Run("lookup err and foreign kept", func(t *testing.T) {
		base, sentinel := afero.NewMemMapFs(), errors.New("lstat wedged")
		cl := claimOf(t, base, "/claim")
		require.ErrorIs(t, releaseExchangedPlaceholder(newLstatFS(base, func(n string) (os.FileInfo, bool, error) {
			if n == "/dest" {
				return nil, false, sentinel
			}
			return baseLstat(base, n)
		}), "/dest", cl), sentinel)
		mustWrite(t, base, "/dest", "foreign")
		require.ErrorIs(t, releaseExchangedPlaceholder(base, "/dest", cl), fsutil.ErrPublishCollision)
		requireBody(t, base, "/dest", "foreign")
	})
	t.Run("scratch swap claim fail and pre-take swap", func(t *testing.T) {
		base := afero.NewMemMapFs()
		cl := claimOf(t, base, "/dest")
		require.ErrorIs(t, releaseExchangedPlaceholder(&w37xScratchSwapFs{Fs: base}, "/dest", cl), fsutil.ErrTakeAsideForeign)
		requireBody(t, base, "/dest", "w37x foreign scratch")
		entries, _ := afero.ReadDir(base, "/")
		for _, e := range entries {
			require.NotContains(t, e.Name(), rollbackQuarantineSuffix)
		}

		b2, sentinel := afero.NewMemMapFs(), errors.New("entropy wedged")
		c2 := claimOf(t, b2, "/dest")
		prev := rollbackQuarantineRandReader
		rollbackQuarantineRandReader = &failReader{err: sentinel}
		require.ErrorIs(t, releaseExchangedPlaceholder(b2, "/dest", c2), sentinel)
		rollbackQuarantineRandReader = prev

		b3 := afero.NewMemMapFs()
		c3 := claimOf(t, b3, "/dest")
		require.ErrorIs(t, releaseExchangedPlaceholder(destSwapOnTakeFS(b3, "/dest"), "/dest", c3), fsutil.ErrPublishCollision)
		requireBody(t, b3, "/dest", "racer pre-take swap")
	})
}

func TestDestPlaceholderMatchesClaimW37_Legs(t *testing.T) {
	tmp := t.TempDir()
	mk := func(n string, data []byte) os.FileInfo {
		p := filepath.Join(tmp, n)
		require.NoError(t, os.WriteFile(p, data, 0o600))
		info, _ := os.Lstat(p)
		return info
	}
	cl := mk("claim", nil)
	require.True(t, destPlaceholderMatchesClaim(cl, cl) && !destPlaceholderMatchesClaim(nil, cl))
	mk("other", nil)
	_ = os.Chtimes(filepath.Join(tmp, "other"), cl.ModTime(), cl.ModTime())
	ot, _ := os.Lstat(filepath.Join(tmp, "other"))
	require.Equal(t, runtime.GOOS == "windows", destPlaceholderMatchesClaim(ot, cl))
	mk("mut", nil)
	_ = os.Chtimes(filepath.Join(tmp, "mut"), cl.ModTime().Add(123), cl.ModTime().Add(123))
	mu, _ := os.Lstat(filepath.Join(tmp, "mut"))
	require.False(t, destPlaceholderMatchesClaim(mu, cl) || destPlaceholderMatchesClaim(mk("ne", []byte("x")), cl))
	link := filepath.Join(tmp, "link")
	require.NoError(t, os.Symlink(filepath.Join(tmp, "claim"), link))
	li, _ := os.Lstat(link)
	require.False(t, destPlaceholderMatchesClaim(li, cl))
	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/a", nil, 0o600))
	require.NoError(t, afero.WriteFile(base, "/b", nil, 0o600))
	_ = base.Chtimes("/b", cl.ModTime(), cl.ModTime())
	mi, _ := base.Stat("/a")
	cm, _ := base.Stat("/b")
	require.True(t, destPlaceholderMatchesClaim(mi, mi) && destPlaceholderMatchesClaim(cm, cl))
}

type w37RemoveFailFs struct {
	afero.Fs
	victim, name, terminal string
	err                    error
	vacates                int
}

func (f *w37RemoveFailFs) Rename(o, n string) error {
	if f.name != "" && o == f.name && strings.Contains(n, ".vac.") {
		f.vacates++
		if f.vacates == 2 {
			f.terminal = n
		}
	}
	return f.Fs.Rename(o, n)
}
func (f *w37RemoveFailFs) OpenFile(n string, flag int, p os.FileMode) (afero.File, error) {
	if f.name == "" && flag&os.O_EXCL != 0 && strings.Contains(n, f.victim) && !strings.Contains(n, ".vac.") {
		f.name = n
	}
	return f.Fs.OpenFile(n, flag, p)
}
func (f *w37RemoveFailFs) Remove(n string) error {
	if f.terminal != "" && n == f.terminal {
		return f.err
	}
	return f.Fs.Remove(n)
}

type w37xScratchSwapFs struct {
	afero.Fs
	scratch    string
	moved      bool
	afterMoves int
}

func (f *w37xScratchSwapFs) OpenFile(n string, flag int, p os.FileMode) (afero.File, error) {
	if f.scratch == "" && flag&os.O_EXCL != 0 && strings.Contains(n, rollbackQuarantineSuffix) && !strings.Contains(n, ".vac.") {
		f.scratch = n
	}
	return f.Fs.OpenFile(n, flag, p)
}
func (f *w37xScratchSwapFs) Rename(o, n string) error {
	err := f.Fs.Rename(o, n)
	if err == nil && n == f.scratch && !strings.Contains(o, rollbackQuarantineSuffix) {
		f.moved = true
	}
	return err
}
func (f *w37xScratchSwapFs) Stat(n string) (os.FileInfo, error) {
	if f.moved && n == f.scratch {
		f.afterMoves++
		if f.afterMoves == 2 && f.Fs.Remove(n) == nil {
			if err := afero.WriteFile(f.Fs, n, []byte("w37x foreign scratch"), 0o600); err != nil {
				return nil, err
			}
		}
	}
	return f.Fs.Stat(n)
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

func TestReleaseClaimedReservationW59(t *testing.T) {
	for _, tc := range []struct {
		name           string
		failAt, swapAt int
		failErr        error
		swap, want     string
	}{
		{"first reproof mismatch preserves", 0, 2, nil, "foreign-occupant", "foreign-occupant"},
		{"second reproof indeterminate preserves", 3, 0, errors.New("indeterminate"), "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs, bk := afero.NewOsFs(), filepath.Join(t.TempDir(), "poster.jpg.dlbak.0123")
			f, _ := fs.OpenFile(bk, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			_ = f.Close()
			cl, _ := fs.Stat(bk)
			calls := 0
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
		})
	}
}

func TestHandoffViaVerifiedRenameW38(t *testing.T) {
	pair := func(t *testing.T, base afero.Fs, dir string) (string, string, os.FileInfo) {
		require.NoError(t, base.MkdirAll(dir, 0o755))
		dest := filepath.Join(dir, "poster.jpg")
		mustWrite(t, base, dest, "current")
		bk, cl, err := claimOverwriteBackupPath(base, dest, "w38-op")
		require.NoError(t, err)
		return dest, bk, cl
	}
	t.Run("claim fail and take swap", func(t *testing.T) {
		base, sentinel := afero.NewMemMapFs(), errors.New("entropy wedged")
		d, bk, cl := pair(t, base, "/out/w38-cf")
		prev := rollbackQuarantineRandReader
		rollbackQuarantineRandReader = &failReader{err: sentinel}
		err := handoffViaVerifiedRename(base, d, bk, cl)
		rollbackQuarantineRandReader = prev
		require.ErrorIs(t, err, sentinel)
		requireBody(t, base, d, "current")
		requireMissing(t, base, bk)

		b2 := afero.NewMemMapFs()
		d2, bk2, cl2 := pair(t, b2, "/out/w38-ts")
		require.ErrorIs(t, handoffViaVerifiedRename(destSwapOnTakeFS(b2, bk2), d2, bk2, cl2), fsutil.ErrPublishCollision)
		requireBody(t, b2, d2, "current")
		requireBody(t, b2, bk2, "racer pre-take swap")
	})
	t.Run("reoccupied vanished indeterminate and unlink wedge", func(t *testing.T) {
		base, dir := afero.NewMemMapFs(), "/out/w38-re"
		d, bk, cl := pair(t, base, dir)
		done := false
		err := handoffViaVerifiedRename(newRenameFS(base, func(o, n string) error {
			e := base.Rename(o, n)
			if e == nil && !done && o == bk && strings.Contains(n, rollbackQuarantineSuffix) {
				done = true
				return afero.WriteFile(base, bk, []byte("plant"), 0o600)
			}
			return e
		}), d, bk, cl)
		require.True(t, errors.Is(err, fsutil.ErrPublishCollision) && errors.Is(err, fsutil.ErrTakeAsideRestoreFailed))
		requireBody(t, base, bk, "plant")

		b2 := afero.NewMemMapFs()
		d2, bk2, cl2 := pair(t, b2, "/out/w38-rv")
		taken, lookups := false, 0
		err = handoffViaVerifiedRename(&hookFS{
			Fs: b2,
			rename: func(o, n string) error {
				e := b2.Rename(o, n)
				if e == nil && !taken && o == bk2 && strings.Contains(n, rollbackQuarantineSuffix) {
					taken = true
					return afero.WriteFile(b2, bk2, []byte("racer"), 0o600)
				}
				return e
			},
			stat: func(n string) (os.FileInfo, error) {
				if taken && n == bk2 {
					lookups++
					if lookups == 2 {
						_ = b2.Remove(n)
					}
				}
				return b2.Stat(n)
			},
		}, d2, bk2, cl2)
		require.True(t, errors.Is(err, fsutil.ErrPublishCollision) && !errors.Is(err, fsutil.ErrTakeAsideRestoreFailed))
		requireMissing(t, b2, bk2)

		b3, sentinel := afero.NewMemMapFs(), errors.New("freedom wedged")
		d3, bk3, cl3 := pair(t, b3, "/out/w38-fi")
		tk3, fired := false, false
		err = handoffViaVerifiedRename(&hookFS{
			Fs: b3,
			rename: func(o, n string) error {
				e := b3.Rename(o, n)
				if e == nil && o == bk3 && strings.Contains(n, rollbackQuarantineSuffix) {
					tk3 = true
				}
				return e
			},
			stat: func(n string) (os.FileInfo, error) {
				if tk3 && !fired && n == bk3 {
					fired = true
					return nil, sentinel
				}
				return b3.Stat(n)
			},
		}, d3, bk3, cl3)
		require.ErrorIs(t, err, sentinel)
		requireMissing(t, b3, bk3)

		b4, dir4 := afero.NewMemMapFs(), "/out/w38-uw"
		d4, bk4, cl4 := pair(t, b4, dir4)
		require.NoError(t, handoffViaVerifiedRename(&w37RemoveFailFs{Fs: b4, victim: rollbackQuarantineSuffix, err: errors.New("wedged")}, d4, bk4, cl4))
		requireBody(t, b4, bk4, "current")
		requireMissing(t, b4, d4)
	})
}

func TestImageCompression(t *testing.T) {
	on, off := &Downloader{config: &Config{MaxImageSizeKB: 100, ImageQuality: 85}}, &Downloader{config: &Config{}}
	assert.True(t, on.shouldCompressImage(MediaTypeCover, nil) && on.shouldCompressImage(MediaTypePoster, []any{true}) && on.shouldCompressImage(MediaTypeExtrafanart, nil))
	assert.False(t, on.shouldCompressImage(MediaTypeTrailer, nil) || on.shouldCompressImage(MediaTypeActress, nil) || on.shouldCompressImage(MediaTypePoster, []any{true, skipImageCompression{}}) || off.shouldCompressImage(MediaTypeCover, nil))
	for _, cfg := range []*Config{{MaxImageWidth: 3000}, {MaxImageHeight: 3000}} {
		assert.True(t, (&Downloader{config: cfg}).shouldCompressImage(MediaTypeCover, nil))
	}
	srv, _ := serveBytes(t, "image/jpeg", noisyJPEG(t, 1200, 800))
	fs := afero.NewMemMapFs()
	res, err := NewDownloader(srv.Client(), fs, &Config{DownloadPoster: true, MaxImageWidth: 200, MaxImageHeight: 200, ImageQuality: 80, MediaFormatConfig: organizer.MediaFormatConfig{PosterFormat: "<ID>-poster.jpg"}}, nil).downloadPoster(context.Background(), &models.Movie{ID: "STAR-500", Poster: models.PosterState{CoverURL: srv.URL + "/p.jpg", ShouldCropPoster: true}}, "/out", nil)
	require.True(t, err == nil && res.Downloaded)
	c1, _ := jpeg.DecodeConfig(bytes.NewReader(mustRead(t, fs, res.LocalPath)))
	assert.True(t, c1.Width <= 200 && c1.Height <= 200)
	assertNoUniqueTemps(t, fs, "/out")

	orig := noisyJPEG(t, 640, 480)
	require.Greater(t, len(orig), 40*1024)
	srv2, _ := serveBytes(t, "image/jpeg", orig)
	fs2 := afero.NewMemMapFs()
	res, err = NewDownloader(srv2.Client(), fs2, &Config{DownloadCover: true, MaxImageWidth: 320, MaxImageHeight: 320, MaxImageSizeKB: 40, ImageQuality: 80, MediaFormatConfig: organizer.MediaFormatConfig{FanartFormat: "<ID>-fanart.jpg"}}, nil).downloadCover(context.Background(), &models.Movie{ID: "STAR-835", Poster: models.PosterState{CoverURL: srv2.URL + "/c.jpg"}}, "/out", nil)
	require.True(t, err == nil && res.Downloaded)
	saved := mustRead(t, fs2, res.LocalPath)
	c2, _ := jpeg.DecodeConfig(bytes.NewReader(saved))
	assert.True(t, int64(len(saved)) == res.Size && c2.Width == 320 && c2.Height == 240)
}

func TestCompressDownloadedImage(t *testing.T) {
	big, small := noisyJPEG(t, 320, 240), noisyJPEG(t, 120, 16)
	const maxKB, staged = 10, "/out/cover.jpg.staged.tmp"
	for _, tt := range []struct {
		name, fail, dest string
		data             []byte
		missing, same    bool
		written          int64
		maxW             int
	}{
		{"small", "", "", []byte("small"), false, true, 0, 0},
		{"within limits", "", "", small, false, true, 0, 320},
		{"resolution triggers", "", "", small, false, false, 0, 60},
		{"missing", "", "", big, true, true, 0, 0},
		{"not image", "", "", bytes.Repeat([]byte("x"), maxKB*1024+1), false, true, 0, 0},
		{"non-JPEG", "", "/out/cover.png", big, false, true, 0, 0},
		{"above limit", "", "", big, false, true, maxCompressInputBytes + 1, 0},
		{"claim fail", "claim", "", big, false, true, 0, 0},
		{"write fail", "write", "", big, false, true, 0, 0},
		{"close fail", "close", "", big, false, true, 0, 0},
		{"stat fail", "stat", "", big, false, true, 0, 0},
		{"compressed", "", "", big, false, false, 0, 0},
		{"swapped old kept", "swap", "", big, false, false, 0, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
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
					_ = base.Remove(staged)
					mustWrite(t, base, staged, "foreign occupant")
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
				return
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
		})
	}
}

func TestReadStagedImage(t *testing.T) {
	base := afero.NewMemMapFs()
	mustWrite(t, base, "/staged.tmp", "0123456789")
	data, id, err := readStagedImage(base, "/staged.tmp")
	require.True(t, err == nil && string(data) == "0123456789" && destStillHoldsInstalledObject(base, "/staged.tmp", id))
	for _, fail := range []string{"stat", "read"} {
		_, _, err = readStagedImage(&hookFS{Fs: base, open: func(n string) (afero.File, error) {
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
		}}, "/staged.tmp")
		assert.ErrorContains(t, err, fail+" failed")
	}
	_, _, err = readStagedImage(base, "/missing.tmp")
	assert.Error(t, err)
	old := maxCompressInputBytes
	maxCompressInputBytes = 4
	t.Cleanup(func() { maxCompressInputBytes = old })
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
	_, dlErr := NewDownloader(http.DefaultClient, afero.NewMemMapFs(), &Config{DownloadTimeout: 60}, nil).download(context.Background(), "://invalid", "/tmp/file.jpg", MediaTypeCover)
	assert.Error(t, dlErr)
	f, refErr := openRestoreSourceNoFollow(newOpenFileFS(afero.NewMemMapFs(), func(string, int, os.FileMode) (afero.File, error) { return nil, fsutil.ErrOpenNoFollowSymlink }), "/bk/poster.jpg.dlbak")
	require.True(t, f == nil && errors.Is(refErr, ErrRestoreSourceRefused))
}

func TestReservationWaitAndRetry(t *testing.T) {
	d, m := NewDownloader(http.DefaultClient, afero.NewMemMapFs(), posterCfg(), nil), &models.Movie{ID: "TEST-CANCEL", Poster: models.PosterState{CoverURL: "https://example.com/c.png", ShouldCropPoster: true}}
	p := d.pathResolver.ResolvePosterPath(m, nil, true, d.buildTemplateContext(m, nil), "/output")
	dedup := &sync.Map{}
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

type digestFS struct {
	afero.Fs
	openErr    error
	beforeOpen func()
	wrap       func(afero.File) afero.File
	openPath   string
}

func (f *digestFS) LstatIfPossible(p string) (os.FileInfo, bool, error) { return baseLstat(f.Fs, p) }
func (f *digestFS) Open(p string) (afero.File, error) {
	if f.openErr != nil {
		return nil, f.openErr
	}
	if f.beforeOpen != nil {
		f.beforeOpen()
	}
	if f.openPath != "" {
		p = f.openPath
	}
	file, err := restoreOpenReplacementSource(f.Fs, p)
	if err == nil && f.wrap != nil {
		file = f.wrap(file)
	}
	return file, err
}

type digestFile struct {
	afero.File
	stat       func() (os.FileInfo, error)
	beforeRead func()
	readErr    error
	invalidFD  bool
}

func (f *digestFile) Stat() (os.FileInfo, error) {
	if f.stat != nil {
		return f.stat()
	}
	return f.File.Stat()
}
func (f *digestFile) Read(p []byte) (int, error) {
	if f.beforeRead != nil {
		cb := f.beforeRead
		f.beforeRead = nil
		cb()
	}
	if f.readErr != nil {
		return 0, f.readErr
	}
	return f.File.Read(p)
}
func (f *digestFile) Fd() uintptr {
	if f.invalidFD {
		return ^uintptr(0)
	}
	if fd, ok := f.File.(interface{ Fd() uintptr }); ok {
		return fd.Fd()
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
		t.Run(name, func(t *testing.T) {
			if name == "post-read-successor" && runtime.GOOS == "windows" {
				t.Skip("Windows no-follow handles prevent rename during read")
			}
			base, path, own := afero.NewOsFs(), filepath.Join(t.TempDir(), "output"), "owneddata"
			mustWrite(t, base, path+".input", own)
			installed, err := fsutil.CopyFileNoReplaceVerifiedInstall(base, path+".input", path, func(string, os.FileInfo) error { return nil })
			require.NoError(t, err)
			info, _ := base.Stat(path)
			if _, _, strong := fsutil.BoundObjectIdentity(base, path, info); !strong {
				t.Skip("native strong identity unavailable")
			}
			fault, fs := errors.New("digest fault"), &digestFS{Fs: base}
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
			case "open-error":
				fs.openErr = fault
			case "handle-aba":
				mustWrite(t, base, path+".foreign", "foreign!!")
				_ = base.Chtimes(path+".foreign", info.ModTime(), info.ModTime())
				fs.openPath = path + ".foreign"
			case "handle-successor":
				fs.beforeOpen = func() { swap("foreign!!") }
			}
			if name == "weak-successor" {
				fs.beforeOpen = func() { swap("foreign longer payload") }
			}
			fs.wrap = func(file afero.File) afero.File {
				calls := 0
				return &digestFile{
					File: file, invalidFD: name == "missing-handle-key",
					stat: func() (os.FileInfo, error) {
						calls++
						if name == "stat-error" || name == "post-stat-error" && calls == 2 {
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
					readErr:    map[bool]error{true: fault}[name == "read-error"],
					beforeRead: map[bool]func(){true: func() { swap("foreign!!") }}[name == "post-read-successor"],
				}
			}
			digest, err := digestVerifiedInstall(fs, path, installed)
			if name == "strong" || name == "weak" {
				require.True(t, err == nil && digest == sha256Hex([]byte(own)))
			} else {
				require.True(t, err != nil && digest == "")
			}
			if name == "handle-aba" {
				requireBody(t, base, path, own)
				requireBody(t, base, path+".foreign", "foreign!!")
			}
		})
	}
}

func TestDownload_UserAgentAndExtrafanartOverride(t *testing.T) {
	golden, err := os.ReadFile(filepath.Join("testdata", "poster.jpg.golden"))
	require.NoError(t, err)
	mockHTTP := mocks.NewMockHTTPClient(t)
	mockHTTP.EXPECT().Do(mock.MatchedBy(func(req *http.Request) bool {
		return req.URL.String() == "https://example.com/test.jpg" && req.Header.Get("User-Agent") == "TestAgent/1.0"
	})).Return(&http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(golden))}, nil).Once()
	res, err := NewDownloader(mockHTTP, afero.NewMemMapFs(), &Config{DownloadTimeout: 60, UserAgent: "TestAgent/1.0"}, nil).download(context.Background(), "https://example.com/test.jpg", "/tmp/test.jpg", MediaTypePoster)
	assert.True(t, err == nil && res.Downloaded)

	srv, _ := serveBytes(t, "application/octet-stream", []byte("screenshot"))
	m := createTestMovie()
	m.Screenshots = []string{srv.URL + "/1.jpg"}
	f := false
	out, err := NewDownloader(http.DefaultClient, afero.NewMemMapFs(), &Config{DownloadExtrafanart: true, MediaFormatConfig: organizer.MediaFormatConfig{ScreenshotFolder: "extrafanart", ScreenshotFormat: "fanart<INDEX:2>.jpg", ScreenshotPadding: 2}}, nil).Download(context.Background(), DownloadCmd{Movie: m, DestDir: "/movie", DownloadExtrafanart: &f})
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
	assert.Error(t, op.ExecuteWithRetry(context.Background(), func() error { c++; return &statusError{statusCode: 503} }, -1, "https://example.com/a.jpg"))
	assert.Equal(t, 1, c)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.ErrorIs(t, op.ExecuteWithRetry(ctx, func() error { return nil }, 2, "https://example.com/a.jpg"), context.Canceled)
	op2, c2 := &retryableOperation{initialDelay: 2 * time.Millisecond, maxDelay: time.Millisecond}, 0
	assert.NoError(t, op2.ExecuteWithRetry(context.Background(), func() error {
		c2++
		if c2 < 2 {
			return &statusError{statusCode: 503}
		}
		return nil
	}, 2, "https://example.com/a.jpg"))
	assert.Equal(t, 2, c2)
	ctx2, cancel2 := context.WithCancel(context.Background())
	assert.ErrorIs(t, (&retryableOperation{initialDelay: time.Second, maxDelay: time.Second}).ExecuteWithRetry(ctx2, func() error { cancel2(); return &statusError{statusCode: 503} }, 2, "https://example.com/a.jpg"), context.Canceled)

	dns := &net.DNSError{Err: "resolver unavailable", Name: "media.invalid"}
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{&statusError{statusCode: 503}, true}, {&statusError{statusCode: 500}, true}, {&statusError{statusCode: 429}, true},
		{&statusError{statusCode: 404}, false}, {&statusError{statusCode: 403}, false}, {&statusError{statusCode: 401}, false}, {&statusError{statusCode: 400}, false},
		{&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}, true},
		{&net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}, true},
		{&net.DNSError{Err: "no such host", Name: "example.invalid"}, true},
		{&net.OpError{Op: "read", Net: "tcp", Err: timeoutErr{}}, true},
		{fmt.Errorf("dl: %w", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}), true},
		{fmt.Errorf("dl: %w", &net.DNSError{Err: "no such host", Name: "example.invalid"}), true},
		{fmt.Errorf("dl: %w", &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}), true},
		{fmt.Errorf("dl: %w", &statusError{statusCode: 503}), true}, {fmt.Errorf("dl: %w", &statusError{statusCode: 404}), false},
		{typedDNSFailure{cause: dns}, true}, {fmt.Errorf("dl: %w", typedDNSFailure{cause: dns}), true},
		{nil, false}, {errors.New("unknown"), false},
	} {
		assert.Equal(t, tc.want, isRetryableError(tc.err))
	}
}

func TestInstalledReplacementFactsWithoutBoundIdentity(t *testing.T) {
	fs, p, body := afero.NewMemMapFs(), "/installed/poster.jpg", "installed image bytes"
	mustWrite(t, fs, p, body)
	info, _ := fs.Stat(p)
	facts, err := captureInstalledReplacementFacts(fs, p)
	require.True(t, err == nil && facts.Size == int64(len(body)) && facts.ModUnix == info.ModTime().Unix() && facts.SHA256 == sha256Hex([]byte(body)))
	if runtime.GOOS != "windows" {
		lp, target := filepath.Join(t.TempDir(), "installed-link"), "missing-video.mp4"
		require.NoError(t, os.Symlink(target, lp))
		li, _ := os.Lstat(lp)
		facts, err = captureInstalledReplacementFacts(afero.NewOsFs(), lp)
		require.True(t, err == nil && facts.Size == int64(len(target)) && facts.ModUnix == li.ModTime().Unix() && facts.SHA256 == sha256Hex([]byte(target)))
	}
}

func TestFilenameAndTrailerPathSanitization(t *testing.T) {
	d := NewDownloader(nil, nil, &Config{MediaFormatConfig: organizer.MediaFormatConfig{ActressFormat: "<ACTORNAME>.jpg"}}, nil)
	m := &models.Movie{ID: "IPX-123"}
	for _, tc := range []struct{ a, want string }{{"../../etc/passwd", "-..-etc-passwd.jpg"}, {`A:B*C?D"E<F>G|H\I`, "A -BCD'E(F)G-H-I.jpg"}, {"CON", "_CON.jpg"}} {
		got := d.generateActressFilename(m, tc.a, "<ACTORNAME>.jpg")
		assert.True(t, got == tc.want && filepath.Base(got) == got)
	}
	res := NewMediaPathResolver(organizer.MediaFormatConfig{TrailerFormat: "<ID>-trailer"}, template.NewEngine())
	ctx := &template.Context{ID: "IPX-123"}
	for _, tc := range []struct{ url, ext string }{
		{"https://cdn.example.com/v/ipx.mp4?Expires=1&Signature=a/b:c", ".mp4"},
		{"https://cdn.example.com/v/ipx.webm?token=123#t=5", ".webm"},
		{"https://cdn.example.com/v/ipx.mp4:evil", ".mp4"},
		{"https://cdn.example.com/v/ipx.verylongextension", ".mp4"},
		{"https://cdn.example.com/v/stream?id=42", ".mp4"},
		{"://bad-url", ".mp4"},
	} {
		got := res.ResolveTrailerPath(&models.Movie{ID: "IPX-123", TrailerURL: tc.url}, true, ctx, "/out")
		require.True(t, got == filepath.Join("/out", "IPX-123-trailer"+tc.ext) && !strings.ContainsAny(got, "?:"))
	}
}

func TestProxySelectionAndHTTPClient(t *testing.T) {
	gp := &models.ProxyProfile{URL: "http://global:8080"}
	c := &adaptiveDownloaderHTTPClient{httpCfg: HTTPClientConfig{GlobalProxyConfig: &models.ProxyConfig{Enabled: true, Profiles: map[string]models.ProxyProfile{"custom": {URL: "http://custom:8080"}}}, GlobalProxy: gp}}
	assert.Equal(t, "http://custom:8080", c.resolveScraperDownloadProxy(&models.ProxyConfig{Enabled: true, Profile: "custom"}, nil).URL)
	assert.Nil(t, c.resolveScraperDownloadProxy(nil, &models.ProxyConfig{Enabled: false}))
	assert.Equal(t, "http://global:8080", c.resolveScraperDownloadProxy(nil, nil).URL)
	assert.Nil(t, c.selectProxyForRequest(nil))
	assert.Nil(t, c.selectProxyForRequest(httptest.NewRequest(http.MethodGet, "http:///path", nil)))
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

	fb := &adaptiveDownloaderHTTPClient{
		directClient:   direct,
		httpCfg:        HTTPClientConfig{GlobalProxyConfig: &models.ProxyConfig{Enabled: true}, GlobalProxy: &models.ProxyProfile{URL: "http://[::1]:%invalid"}},
		proxyResolvers: []models.DownloadProxyResolver{testDownloadProxyResolver{match: func(string) bool { return true }, downloadOverride: &models.ProxyConfig{Enabled: true}}},
		clients:        make(map[string]httpclient.HTTPClient),
	}
	resp, err = fb.Do(req)
	require.True(t, err == nil && resp.StatusCode == http.StatusOK)
	_ = resp.Body.Close()

	orig := newHTTPClientFunc
	newHTTPClientFunc = func(*models.ProxyProfile, time.Duration) (*http.Client, error) { return nil, errors.New("mock") }
	t.Cleanup(func() { newHTTPClientFunc = orig })
	fallback := NewHTTPClient(HTTPClientConfig{Timeout: 5 * time.Second, DownloadProxy: &models.ProxyProfile{URL: "http://proxy.example.com:8080"}})
	req2, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/fixture", nil)
	req2.Header.Set("X-Fixture", "constructor")
	resp, err = fallback.Do(req2)
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.Equal(t, "ok", string(body))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = fallback.Do(req2.Clone(ctx))
	require.ErrorIs(t, err, context.Canceled)

	cache := &adaptiveDownloaderHTTPClient{timeout: 10 * time.Second, clients: make(map[string]httpclient.HTTPClient)}
	prof := &models.ProxyProfile{URL: "http://proxy:8080", Username: "u", Password: "p"}
	c1, err := cache.getOrCreateProxyClient(prof)
	require.NoError(t, err)
	c2, err := cache.getOrCreateProxyClient(prof)
	require.True(t, err == nil && c1 == c2)
}

func TestInstallOverwritingW45_AndValidateHandle(t *testing.T) {
	fix := func(t *testing.T, fs afero.Fs, dir, body string) (string, string, stagedInstallProvenance) {
		staged, dest, prov := stageWithHandle(t, fs, dir, body)
		require.NoError(t, prov.handle.Close())
		prov.handle = nil
		return staged, dest, prov
	}
	fs := afero.NewMemMapFs()
	s, d, p := fix(t, fs, "/w45/create", "AAA")
	_ = fs.Remove(s)
	mustWrite(t, fs, s, "BBBB-foreign-substitute")
	sk, rp, err := newLockedDownloader(fs).installOverwriting(context.Background(), s, d, downloadLedger{}, p)
	require.True(t, errors.Is(err, errStagedInputSubstituted) && !sk && !rp)
	requireBody(t, fs, s, "BBBB-foreign-substitute")
	requireMissing(t, fs, d)

	s2, d2, p2 := fix(t, fs, "/w45/vanish", "AAA")
	_ = fs.Remove(s2)
	_, _, err = newLockedDownloader(fs).installOverwriting(context.Background(), s2, d2, downloadLedger{}, p2)
	require.True(t, err != nil && !errors.Is(err, errStagedInputSubstituted))

	s3, d3, p3 := fix(t, fs, "/w45/replace", "NEW-VALID")
	mustWrite(t, fs, d3, "old poster bytes")
	_ = fs.Remove(s3)
	mustWrite(t, fs, s3, "SUBSTITUTE!!!bigger")
	rec := &mockLedger{}
	sk, rp, err = newLockedDownloader(fs).installOverwriting(context.Background(), s3, d3, downloadLedger{opID: "w45-swap", recorder: rec}, p3)
	require.True(t, errors.Is(err, errStagedInputSubstituted) && !sk && rp && len(rec.getReleased()) == 1)
	requireBody(t, fs, d3, "old poster bytes")
	requireBody(t, fs, s3, "SUBSTITUTE!!!bigger")
	requireMissing(t, fs, rec.getReleased()[0].backupPath)

	if runtime.GOOS != "windows" {
		osfs, dir := afero.NewOsFs(), t.TempDir()
		s4, d4, p4 := fix(t, osfs, dir, "VALID")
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
	_, _, err = validateDownloadedMedia(&hookFS{Fs: fs, open: func(n string) (afero.File, error) {
		f, oerr := fs.Open(n)
		require.NoError(t, oerr)
		return &hookFile{File: f, stat: func() (os.FileInfo, error) { return nil, statErr }}, nil
	}}, "/tmp-dl", "", "/out/cover.jpg")
	require.ErrorIs(t, err, statErr)
}

type w45SwapFS struct {
	afero.Fs
	mu      sync.Mutex
	swapped bool
	swapErr error
}

func (f *w45SwapFS) LstatIfPossible(n string) (os.FileInfo, bool, error) {
	f.mu.Lock()
	if !f.swapped && f.swapErr == nil && strings.HasSuffix(n, ".tmp") {
		if _, err := f.Fs.Stat(n); err == nil {
			if runtime.GOOS != "windows" {
				f.swapErr = f.Fs.Rename(n, n+".hidden")
			}
			if f.swapErr == nil {
				f.swapErr = afero.WriteFile(f.Fs, n, []byte("planted substitute payload"), 0o600)
			}
			if f.swapErr == nil {
				f.swapped = true
			}
		}
	}
	err := f.swapErr
	f.mu.Unlock()
	if err != nil {
		return nil, false, err
	}
	return baseLstat(f.Fs, n)
}

func TestDownloadW45_SwapBetweenValidationAndInstallRefused(t *testing.T) {
	payload := []byte("\xff\xd8\xff\xe0 genuine downloaded jpeg bytes")
	srv, _ := serveBytes(t, "application/octet-stream", payload)
	dir := t.TempDir()
	dest := filepath.Join(dir, "poster.jpg")
	res, err := NewDownloader(http.DefaultClient, &w45SwapFS{Fs: afero.NewOsFs()}, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry()).download(context.Background(), srv.URL+"/p.jpg", dest, MediaTypePoster, true)
	require.True(t, errors.Is(err, errStagedInputSubstituted) && errors.Is(res.Error, errStagedInputSubstituted) && !res.Downloaded)
	requireMissingOS(t, dest)
	entries, _ := os.ReadDir(dir)
	var tmps, hids []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			tmps = append(tmps, e.Name())
		} else if strings.HasSuffix(e.Name(), ".tmp.hidden") {
			hids = append(hids, e.Name())
		}
	}
	require.Len(t, tmps, 1)
	requireBodyOS(t, filepath.Join(dir, tmps[0]), "planted substitute payload")
	if runtime.GOOS == "windows" {
		require.Empty(t, hids)
	} else {
		require.Len(t, hids, 1)
		require.Equal(t, payload, mustReadOS(t, filepath.Join(dir, hids[0])))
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
	require.True(t, err == nil && got == "PART-001-02-B-true-Yui Hatano" && ctx.Index == 0)
	require.True(t, d.generateActressFilename(m, "Portrait", "") == "" && len(eng.ctxs) == 1)
	eng.err = errors.New("render failed")
	require.True(t, d.generateActressFilename(m, "Bad/Name", "<ACTORS>") == "Bad-Name.jpg" && len(eng.ctxs) == 2 && !eng.ctxs[1].IsMultiPart && eng.ctxs[1].PartNumber == 0)
}
