package downloader

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"math/rand"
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

type testDownloadProxyResolver struct {
	match            func(host string) bool
	downloadOverride *models.ProxyConfig
	scraperProxy     *models.ProxyConfig
}

func (r testDownloadProxyResolver) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	if r.match == nil {
		return nil, nil, false
	}
	if !r.match(strings.ToLower(strings.TrimSpace(host))) {
		return nil, nil, false
	}
	return r.downloadOverride, r.scraperProxy, true
}

func createTestMovie() *models.Movie {
	releaseDate := time.Date(2020, 9, 13, 0, 0, 0, 0, time.UTC)
	return &models.Movie{
		ID:          "IPX-535",
		ContentID:   "ipx00535",
		Title:       "Test Movie",
		ReleaseDate: &releaseDate,
		Poster:      models.PosterState{CoverURL: "http://example.com/cover.jpg"},
		TrailerURL:  "http://example.com/trailer.mp4",
		Screenshots: []string{
			"http://example.com/screenshot1.jpg",
			"http://example.com/screenshot2.jpg",
			"http://example.com/screenshot3.jpg",
		},
		Actresses: []models.Actress{
			{
				FirstName: "Momo",
				LastName:  "Sakura",
				ThumbURL:  "http://example.com/actress1.jpg",
			},
			{
				FirstName: "Test",
				LastName:  "Actress",
				ThumbURL:  "http://example.com/actress2.jpg",
			},
		},
	}
}

func TestDownloader_DownloadAll(t *testing.T) {
	var imageData bytes.Buffer
	require.NoError(t, jpeg.Encode(&imageData, image.NewRGBA(image.Rect(0, 0, 100, 150)), nil))
	var mu sync.Mutex
	requests := make(map[string]int)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		mu.Lock()
		requests[r.URL.Path]++
		mu.Unlock()
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(imageData.Bytes())
	}))
	defer server.Close()

	tmpDir := t.TempDir()
	movie := createTestMovie()
	movie.Poster.CoverURL = server.URL + "/cover.jpg"
	movie.Poster.PosterURL = server.URL + "/poster.jpg"
	movie.TrailerURL = server.URL + "/trailer.mp4"
	movie.Screenshots = []string{
		server.URL + "/screenshot1.jpg",
		server.URL + "/screenshot2.jpg",
	}
	movie.Actresses[0].ThumbURL = server.URL + "/actress1.jpg"
	movie.Actresses[1].ThumbURL = ""

	cfg := &Config{
		DownloadCover:       true,
		DownloadPoster:      true,
		DownloadExtrafanart: true,
		DownloadTrailer:     true,
		DownloadActress:     true,
	}

	downloader := NewDownloader(http.DefaultClient, afero.NewOsFs(), cfg, nil)

	results, err := downloader.downloadAllWithExtrafanart(context.Background(), movie, tmpDir, nil, true)
	if err != nil {
		t.Fatalf("downloadAll failed: %v", err)
	}

	require.Len(t, results, 6)
	for _, result := range results {
		assert.NoError(t, result.Error)
		assert.True(t, result.Downloaded, "media %s should be saved", result.Type)
	}
	mu.Lock()
	assert.Equal(t, map[string]int{
		"/cover.jpg": 1, "/poster.jpg": 1, "/screenshot1.jpg": 1,
		"/screenshot2.jpg": 1, "/trailer.mp4": 1, "/actress1.jpg": 1,
	}, requests)
	mu.Unlock()

	typeCounts := make(map[MediaType]int)
	for _, result := range results {
		typeCounts[result.Type]++
	}

	if typeCounts[MediaTypeCover] != 1 {
		t.Errorf("Expected 1 cover, got %d", typeCounts[MediaTypeCover])
	}
	if typeCounts[MediaTypeExtrafanart] != 2 {
		t.Errorf("Expected 2 screenshots, got %d", typeCounts[MediaTypeExtrafanart])
	}
}

func TestDownloader_DownloadExtrafanart_PartialFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/screenshot2.jpg" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("screenshot data"))
	}))
	defer server.Close()

	tmpDir := t.TempDir()
	movie := createTestMovie()
	movie.Screenshots = []string{
		server.URL + "/screenshot1.jpg",
		server.URL + "/screenshot2.jpg",
		server.URL + "/screenshot3.jpg",
	}

	cfg := &Config{
		DownloadExtrafanart: true,
		MediaFormatConfig: organizer.MediaFormatConfig{
			ScreenshotFolder: "extrafanart",
		},
	}

	downloader := NewDownloader(http.DefaultClient, afero.NewOsFs(), cfg, nil)

	results, err := downloader.downloadExtrafanart(context.Background(), movie, tmpDir, nil, true)
	if err != nil {
		t.Fatalf("downloadExtrafanart failed: %v", err)
	}

	if len(results) != 3 {
		t.Errorf("Expected 3 results (including failures), got %d", len(results))
	}

	successCount := 0
	failureCount := 0
	for _, result := range results {
		if result.Downloaded {
			successCount++
		} else if result.Error != nil {
			failureCount++
		}
	}

	if successCount != 2 {
		t.Errorf("Expected 2 successful downloads, got %d", successCount)
	}

	if failureCount != 1 {
		t.Errorf("Expected 1 failed download, got %d", failureCount)
	}
}

func TestDownload_CancelledContext(t *testing.T) {
	mockHTTP := mocks.NewMockHTTPClient(t)
	memFS := afero.NewMemMapFs()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	cfg := &Config{DownloadTimeout: 60}
	downloader := NewDownloader(mockHTTP, memFS, cfg, nil)

	result, err := downloader.download(ctx, "https://example.com/test.jpg", "/tmp/test.jpg", MediaTypePoster)

	assert.Error(t, err)
	assert.True(t, errors.Is(err, context.Canceled), "expected context.Canceled error, got: %v", err)
	assert.False(t, result.Downloaded)

	mockHTTP.AssertNotCalled(t, "Do", mock.Anything)
}

func TestDownloader_Download_Timeout(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping timeout test in short mode")
	}

	handlerDone := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", "10000")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial"))
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		<-handlerDone
	}))
	defer server.Close()
	defer close(handlerDone)

	tmpDir := t.TempDir()
	movie := createTestMovie()
	movie.Poster.CoverURL = server.URL + "/slow.jpg"

	cfg := &Config{
		DownloadCover:   true,
		DownloadTimeout: 1,
	}

	httpClient := NewHTTPClient(HTTPClientConfig{
		Timeout: time.Duration(cfg.DownloadTimeout) * time.Second,
	})

	downloader := NewDownloader(httpClient, afero.NewOsFs(), cfg, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	start := time.Now()
	result, err := downloader.downloadCover(ctx, movie, tmpDir, nil)
	elapsed := time.Since(start)

	if err == nil {
		t.Error("Expected stall timeout error")
	}

	if result.Downloaded {
		t.Error("Expected Downloaded to be false on stall timeout")
	}

	if elapsed > 5*time.Second {
		t.Errorf("Stall watchdog took too long: %v (expected ~1s idle timeout)", elapsed)
	}

	if !IsDownloadStalled(err) {
		t.Errorf("Expected errDownloadStalled, got: %v", err)
	}
}

func TestDownloader_NewHTTPClient_WithDownloadProxy(t *testing.T) {
	downloadProxy := &models.ProxyProfile{URL: "http://global-proxy.example.com:8080"}

	client := NewHTTPClient(HTTPClientConfig{
		Timeout:       60 * time.Second,
		DownloadProxy: downloadProxy,
	})

	adaptiveClient, ok := client.(*adaptiveDownloaderHTTPClient)
	if !ok {
		t.Fatalf("Expected *adaptiveDownloaderHTTPClient, got %T", client)
	}
	if adaptiveClient.forceClient == nil {
		t.Fatal("Expected forceClient to be configured when download proxy is provided")
	}
}

func BenchmarkDownload(b *testing.B) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data := make([]byte, 1024*1024)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	}))
	defer server.Close()

	fs := afero.NewMemMapFs()
	cfg := &Config{
		DownloadCover: true,
		MediaFormatConfig: organizer.MediaFormatConfig{
			FanartFormat: "<ID>-fanart.jpg",
		},
	}
	downloader := NewDownloader(http.DefaultClient, fs, cfg, nil)

	movie := createTestMovie()
	movie.Poster.CoverURL = server.URL + "/cover.jpg"
	destDir := "/tmp/benchmark"

	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_, err := downloader.downloadCover(context.Background(), movie, destDir, nil)
		if err != nil {
			b.Fatalf("downloadCover failed: %v", err)
		}
	}
}

func (d *Downloader) download(ctx context.Context, url, destPath string, mediaType MediaType, options ...any) (*DownloadResult, error) {
	return d.downloadAttempts(ctx, url, destPath, mediaType, 0, options...)
}

func TestReleaseClaimedReservationW37X_VanishedIsNoOp(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	backup := filepath.Join(dir, "gone.dlbak.0123456789abcdef")
	releaseClaimedReservation(fs, backup, nil)
}

func TestReleaseExchangedPlaceholderW37_Legs(t *testing.T) {
	claimOf := func(t *testing.T, fsys afero.Fs, path string) os.FileInfo {
		t.Helper()
		require.NoError(t, afero.WriteFile(fsys, path, nil, 0o600))
		info, err := fsys.Stat(path)
		require.NoError(t, err)
		return info
	}

	t.Run("vanished completes itself", func(t *testing.T) {
		base := afero.NewMemMapFs()
		claim := claimOf(t, base, "/claim")
		require.NoError(t, releaseExchangedPlaceholder(base, "/never-existed", claim))
	})

	t.Run("indeterminate lookup refuses", func(t *testing.T) {
		base := afero.NewMemMapFs()
		claim := claimOf(t, base, "/claim")
		sentinel := errors.New("w37 lstat wedged")
		fsys := newW37LstatFailFs(base, "/dest", sentinel)
		err := releaseExchangedPlaceholder(fsys, "/dest", claim)
		require.ErrorIs(t, err, sentinel)
	})

	t.Run("foreign occupant kept", func(t *testing.T) {
		base := afero.NewMemMapFs()
		claim := claimOf(t, base, "/claim")
		require.NoError(t, afero.WriteFile(base, "/dest", []byte("foreign"), 0o600))
		err := releaseExchangedPlaceholder(base, "/dest", claim)
		require.ErrorIs(t, err, fsutil.ErrPublishCollision)
		require.Equal(t, "foreign", string(mustReadDownloaderW7(t, base, "/dest")), "foreign bytes intact")
	})

	t.Run("scratch swap under the unlink refuses and preserves the foreign object", func(t *testing.T) {
		base := afero.NewMemMapFs()
		claim := claimOf(t, base, "/dest")
		fsys := &w37xScratchSwapFs{Fs: base}
		err := releaseExchangedPlaceholder(fsys, "/dest", claim)
		require.ErrorIs(t, err, fsutil.ErrTakeAsideForeign,
			"the swapped scratch occupant is never unlinked")
		require.Equal(t, "w37x foreign scratch", string(mustReadDownloaderW7(t, base, "/dest")),
			"the refusal's no-replace restore re-homes the occupant onto the free source name — byte-intact")
		entries, rerr := afero.ReadDir(base, "/")
		require.NoError(t, rerr)
		for _, e := range entries {
			require.NotContains(t, e.Name(), rollbackQuarantineSuffix, "no scratch litter after the restore")
		}
	})

	t.Run("scratch claim failure refuses with the placeholder intact", func(t *testing.T) {
		base := afero.NewMemMapFs()
		claim := claimOf(t, base, "/dest")
		sentinel := errors.New("w37x entropy wedged")
		prev := rollbackQuarantineRandReader
		rollbackQuarantineRandReader = &w37xFailReader{err: sentinel}
		t.Cleanup(func() { rollbackQuarantineRandReader = prev })

		err := releaseExchangedPlaceholder(base, "/dest", claim)
		require.ErrorIs(t, err, sentinel)
		info, serr := base.Stat("/dest")
		require.NoError(t, serr, "the placeholder is untouched when no scratch could be reserved")
		require.Zero(t, info.Size())
	})

	t.Run("racer swapped dest pre-take — moved object restored byte-intact", func(t *testing.T) {
		base := afero.NewMemMapFs()
		claim := claimOf(t, base, "/dest")
		fsys, _ := newW37xDestSwapOnTakeFs(base, "/dest")
		err := releaseExchangedPlaceholder(fsys, "/dest", claim)
		require.ErrorIs(t, err, fsutil.ErrPublishCollision,
			"the take-aside proof caught the mid-take swap")
		require.Equal(t, "racer pre-take swap", string(mustReadDownloaderW7(t, base, "/dest")),
			"the racer's object took dest back via the no-replace restore — never removed")
	})

	t.Run("verified placeholder removed", func(t *testing.T) {
		base := afero.NewMemMapFs()
		claim := claimOf(t, base, "/dest")
		require.NoError(t, releaseExchangedPlaceholder(base, "/dest", claim))
		_, err := base.Stat("/dest")
		require.True(t, os.IsNotExist(err))
	})
}

func TestDestPlaceholderMatchesClaimW37_Legs(t *testing.T) {
	tmp := t.TempDir()
	mk := func(name string, data []byte) os.FileInfo {
		p := filepath.Join(tmp, name)
		require.NoError(t, os.WriteFile(p, data, 0o600))
		info, err := os.Lstat(p)
		require.NoError(t, err)
		return info
	}

	claim := mk("claim", nil)
	require.True(t, destPlaceholderMatchesClaim(claim, claim), "the placeholder itself matches")
	require.False(t, destPlaceholderMatchesClaim(nil, claim), "a nil occupant never matches")

	mk("other", nil)
	require.NoError(t, os.Chtimes(filepath.Join(tmp, "other"), claim.ModTime(), claim.ModTime()))
	otherSameTime, err := os.Lstat(filepath.Join(tmp, "other"))
	require.NoError(t, err)
	if runtime.GOOS == "windows" {
		require.True(t, destPlaceholderMatchesClaim(otherSameTime, claim),
			"windows exposes no dev/ino — the shape binding alone answers")
	} else {
		require.False(t, destPlaceholderMatchesClaim(otherSameTime, claim),
			"same shape, different inode — dev/inode binding refuses")
	}

	mk("mutated", nil)
	require.NoError(t, os.Chtimes(filepath.Join(tmp, "mutated"), claim.ModTime().Add(123), claim.ModTime().Add(123)))
	mutatedInfo, err := os.Lstat(filepath.Join(tmp, "mutated"))
	require.NoError(t, err)
	require.False(t, destPlaceholderMatchesClaim(mutatedInfo, claim), "mtime divergence refuses")

	nonEmpty := mk("nonempty", []byte("x"))
	require.False(t, destPlaceholderMatchesClaim(nonEmpty, claim), "non-empty refuses")

	link := filepath.Join(tmp, "link")
	require.NoError(t, os.Symlink(filepath.Join(tmp, "claim"), link))
	linkInfo, err := os.Lstat(link)
	require.NoError(t, err)
	require.False(t, destPlaceholderMatchesClaim(linkInfo, claim), "a symlink refuses")

	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/a", nil, 0o600))
	memInfo, err := base.Stat("/a")
	require.NoError(t, err)
	require.True(t, destPlaceholderMatchesClaim(memInfo, memInfo),
		"no dev/inode exposed on either side — shape match answers")

	require.NoError(t, afero.WriteFile(base, "/b", nil, 0o600))
	curMem, err := base.Stat("/b")
	require.NoError(t, err)
	require.NoError(t, base.Chtimes("/b", claim.ModTime(), claim.ModTime()))
	curMem, err = base.Stat("/b")
	require.NoError(t, err)
	require.True(t, destPlaceholderMatchesClaim(curMem, claim),
		"claim dev/ino with unexposed occupant identity degrades to the shape binding")
}

func newW37LstatFailFs(base afero.Fs, victim string, err error) *hookLstaterFS {
	return &hookLstaterFS{
		hookFS: hookFS{Fs: base},
		lstat: func(name string) (os.FileInfo, bool, error) {
			if name == victim {
				return nil, false, err
			}
			if ls, ok := base.(afero.Lstater); ok {
				return ls.LstatIfPossible(name)
			}
			info, serr := base.Stat(name)
			return info, false, serr
		},
	}
}

type w37RemoveFailFs struct {
	afero.Fs
	victim   string
	err      error
	name     string
	vacates  int
	terminal string
}

func (f *w37RemoveFailFs) Rename(oldname, newname string) error {
	if f.name != "" && oldname == f.name && strings.Contains(newname, ".vac.") {
		f.vacates++
		if f.vacates == 2 {
			f.terminal = newname
		}
	}
	return f.Fs.Rename(oldname, newname)
}

func (f *w37RemoveFailFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if f.name == "" && flag&os.O_EXCL != 0 && strings.Contains(name, f.victim) && !strings.Contains(name, ".vac.") {
		f.name = name
	}
	return f.Fs.OpenFile(name, flag, perm)
}

func (f *w37RemoveFailFs) Remove(name string) error {
	if f.terminal != "" && name == f.terminal {
		return f.err
	}
	return f.Fs.Remove(name)
}

type w37xFailReader struct{ err error }

func (r *w37xFailReader) Read([]byte) (int, error) { return 0, r.err }

type w37xScratchSwapFs struct {
	afero.Fs
	scratch    string
	moved      bool
	afterMoves int
}

func (f *w37xScratchSwapFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if f.scratch == "" && flag&os.O_EXCL != 0 && strings.Contains(name, rollbackQuarantineSuffix) && !strings.Contains(name, ".vac.") {
		f.scratch = name
	}
	return f.Fs.OpenFile(name, flag, perm)
}

func (f *w37xScratchSwapFs) Rename(oldname, newname string) error {
	err := f.Fs.Rename(oldname, newname)
	if err == nil && newname == f.scratch && !strings.Contains(oldname, rollbackQuarantineSuffix) {
		f.moved = true
	}
	return err
}

func (f *w37xScratchSwapFs) Stat(name string) (os.FileInfo, error) {
	if f.moved && name == f.scratch {
		f.afterMoves++
		if f.afterMoves == 2 {
			if err := f.Fs.Remove(name); err == nil {
				if werr := afero.WriteFile(f.Fs, name, []byte("w37x foreign scratch"), 0o600); werr != nil {
					return nil, werr
				}
			}
		}
	}
	return f.Fs.Stat(name)
}

func newW37xDestSwapOnTakeFs(base afero.Fs, dest string) (*hookFS, *bool) {
	var done bool
	return &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			if !done && oldname == dest && strings.Contains(newname, rollbackQuarantineSuffix) {
				done = true
				_ = base.Remove(dest)
				if err := afero.WriteFile(base, dest, []byte("racer pre-take swap"), 0o600); err != nil {
					return err
				}
			}
			return base.Rename(oldname, newname)
		},
	}, &done
}

func TestReleaseClaimedReservationW59_FirstReproofMismatchPreserves(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	backup := filepath.Join(dir, "poster.jpg.dlbak.0123456789abcdef")

	f, err := fs.OpenFile(backup, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	claim, err := fs.Stat(backup)
	require.NoError(t, err)

	wfs := newW59ReproofLstatFs(fs, backup, 0, nil, 2, []byte("foreign-occupant"))
	releaseClaimedReservation(wfs, backup, claim)

	got, err := os.ReadFile(backup)
	require.NoError(t, err)
	require.Equal(t, "foreign-occupant", string(got), "the foreign occupant survives the reproof refusal")
}

func TestReleaseClaimedReservationW59_SecondReproofIndeterminatePreserves(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	backup := filepath.Join(dir, "poster.jpg.dlbak.0123456789abcdef")

	f, err := fs.OpenFile(backup, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	claim, err := fs.Stat(backup)
	require.NoError(t, err)

	wfs := newW59ReproofLstatFs(fs, backup, 3, errors.New("simulated indeterminate second adjacency lookup"), 0, nil)
	releaseClaimedReservation(wfs, backup, claim)

	got, err := os.ReadFile(backup)
	require.NoError(t, err, "the reservation placeholder survives the second indeterminate refusal")
	require.Empty(t, got, "nothing was written and nothing was unlinked")
}

func newW59ReproofLstatFs(base afero.Fs, victim string, failAt int, failErr error, swapAt int, swap []byte) *hookLstaterFS {
	var calls int
	return &hookLstaterFS{
		hookFS: hookFS{Fs: base},
		lstat: func(name string) (os.FileInfo, bool, error) {
			if name == victim {
				calls++
				if failAt > 0 && calls == failAt {
					return nil, false, failErr
				}
				if swapAt > 0 && calls == swapAt {
					if werr := afero.WriteFile(base, name, swap, 0o644); werr != nil {
						return nil, false, werr
					}
				}
			}
			if ls, ok := base.(afero.Lstater); ok {
				return ls.LstatIfPossible(name)
			}
			info, err := base.Stat(name)
			return info, false, err
		},
	}
}

func w38Pair(t *testing.T, base afero.Fs, dir string) (dest, backup string, claim os.FileInfo) {
	t.Helper()
	require.NoError(t, base.MkdirAll(dir, 0o755))
	dest = filepath.Join(dir, "poster.jpg")
	require.NoError(t, afero.WriteFile(base, dest, []byte("current"), 0o644))
	var err error
	backup, claim, err = claimOverwriteBackupPath(base, dest, "w38-op")
	require.NoError(t, err)
	return dest, backup, claim
}

func TestHandoffViaVerifiedRenameW38_ScratchClaimFailureReleasesReservation(t *testing.T) {
	base := afero.NewMemMapFs()
	dest, backup, claim := w38Pair(t, base, "/out/w38-claimfail")
	sentinel := errors.New("w38 entropy wedged")
	prev := rollbackQuarantineRandReader
	rollbackQuarantineRandReader = &w37xFailReader{err: sentinel}
	t.Cleanup(func() { rollbackQuarantineRandReader = prev })

	err := handoffViaVerifiedRename(base, dest, backup, claim)
	require.ErrorIs(t, err, sentinel)
	require.ErrorContains(t, err, "take-aside scratch claim")
	require.Equal(t, "current", string(mustReadDownloaderW7(t, base, dest)), "destination untouched")
	_, serr := base.Stat(backup)
	require.ErrorIs(t, serr, os.ErrNotExist, "the still-ours reservation was released")
}

func TestHandoffViaVerifiedRenameW38_TakeMovedForeignObjectRestored(t *testing.T) {
	base := afero.NewMemMapFs()
	dest, backup, claim := w38Pair(t, base, "/out/w38-takeswap")
	fs, _ := newW37xDestSwapOnTakeFs(base, backup)

	err := handoffViaVerifiedRename(fs, dest, backup, claim)
	require.ErrorIs(t, err, fsutil.ErrPublishCollision, "the take-aside proof refused the foreign object")
	require.ErrorContains(t, err, "take-aside of the reservation")
	require.Equal(t, "current", string(mustReadDownloaderW7(t, base, dest)), "destination untouched")
	require.Equal(t, "racer pre-take swap", string(mustReadDownloaderW7(t, base, backup)),
		"the racer's occupant moved back onto the reservation name byte-intact — never displaced, never unlinked")
}

func TestHandoffViaVerifiedRenameW38_ReoccupiedAfterTakePreservesPlant(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/out/w38-reoccupied"
	dest, backup, claim := w38Pair(t, base, dir)
	plant := []byte("racer reclaimed the freed name")
	var done bool
	fs := &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			err := base.Rename(oldname, newname)
			if err == nil && !done && oldname == backup && strings.Contains(newname, rollbackQuarantineSuffix) {
				done = true
				if perr := afero.WriteFile(base, backup, plant, 0o600); perr != nil {
					return perr
				}
			}
			return err
		},
	}

	err := handoffViaVerifiedRename(fs, dest, backup, claim)
	require.ErrorIs(t, err, fsutil.ErrPublishCollision, "the re-occupancy is the typed collision class")
	require.ErrorIs(t, err, fsutil.ErrTakeAsideRestoreFailed,
		"the no-replace restore refused to clobber the racer's claimant")
	require.Equal(t, "current", string(mustReadDownloaderW7(t, base, dest)), "destination untouched")
	require.Equal(t, plant, mustReadDownloaderW7(t, base, backup), "the racer's plant is preserved byte-intact")
	entries, rerr := afero.ReadDir(base, dir)
	require.NoError(t, rerr)
	var scratches []string
	for _, e := range entries {
		if strings.Contains(e.Name(), rollbackQuarantineSuffix) {
			scratches = append(scratches, e.Name())
		}
	}
	require.Len(t, scratches, 1, "our placeholder stays recoverable at the scratch name")
	info, serr := base.Stat(filepath.Join(dir, scratches[0]))
	require.NoError(t, serr)
	require.Zero(t, info.Size(), "the scratch holds the 0-byte reservation placeholder")
}

func TestHandoffViaVerifiedRenameW38_ReoccupiedThenVanishedRestoredAndReleased(t *testing.T) {
	base := afero.NewMemMapFs()
	dest, backup, claim := w38Pair(t, base, "/out/w38-reoccupied-vanished")
	plant := []byte("transient racer")
	var taken bool
	var lookups int
	fs := &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			err := base.Rename(oldname, newname)
			if err == nil && !taken && oldname == backup && strings.Contains(newname, rollbackQuarantineSuffix) {
				taken = true
				if perr := afero.WriteFile(base, backup, plant, 0o600); perr != nil {
					return perr
				}
			}
			return err
		},
		stat: func(name string) (os.FileInfo, error) {
			if taken && name == backup {
				lookups++
				if lookups == 2 {
					if err := base.Remove(name); err != nil {
						return nil, err
					}
				}
			}
			return base.Stat(name)
		},
	}

	err := handoffViaVerifiedRename(fs, dest, backup, claim)
	require.ErrorIs(t, err, fsutil.ErrPublishCollision, "the freedom-proof occupancy is still the typed refusal")
	require.NotErrorIs(t, err, fsutil.ErrTakeAsideRestoreFailed,
		"the vanished claimant frees the name for the no-replace restore")
	require.Equal(t, "current", string(mustReadDownloaderW7(t, base, dest)), "destination untouched")
	_, serr := base.Stat(backup)
	require.ErrorIs(t, serr, os.ErrNotExist,
		"the restored own placeholder was released — the name ends free for the retry")
}

func TestHandoffViaVerifiedRenameW38_IndeterminateFreedomProofRefuses(t *testing.T) {
	base := afero.NewMemMapFs()
	dest, backup, claim := w38Pair(t, base, "/out/w38-freedom-indet")
	sentinel := errors.New("w38 freedom lookup wedged")
	var taken, fired bool
	fs := &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			err := base.Rename(oldname, newname)
			if err == nil && oldname == backup && strings.Contains(newname, rollbackQuarantineSuffix) {
				taken = true
			}
			return err
		},
		stat: func(name string) (os.FileInfo, error) {
			if taken && !fired && name == backup {
				fired = true
				return nil, sentinel
			}
			return base.Stat(name)
		},
	}

	err := handoffViaVerifiedRename(fs, dest, backup, claim)
	require.ErrorIs(t, err, sentinel)
	require.ErrorContains(t, err, "indeterminate after the take-aside")
	require.Equal(t, "current", string(mustReadDownloaderW7(t, base, dest)), "destination untouched")
	_, serr := base.Stat(backup)
	require.ErrorIs(t, serr, os.ErrNotExist,
		"the restored placeholder was released again — the name ends free for the retry")
}

func TestHandoffViaVerifiedRenameW38_ScratchUnlinkWedgeLeavesInertLitter(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/out/w38-unlink-wedge"
	dest, backup, claim := w38Pair(t, base, dir)
	fs := &w37RemoveFailFs{Fs: base, victim: rollbackQuarantineSuffix, err: errors.New("w38 scratch unlink wedged")}

	require.NoError(t, handoffViaVerifiedRename(fs, dest, backup, claim),
		"the handoff stands — the bound unlink wedge is warn-only litter")
	require.Equal(t, "current", string(mustReadDownloaderW7(t, base, backup)))
	_, serr := base.Stat(dest)
	require.ErrorIs(t, serr, os.ErrNotExist)
	entries, rerr := afero.ReadDir(base, dir)
	require.NoError(t, rerr)
	var scratches []string
	for _, e := range entries {
		if strings.Contains(e.Name(), rollbackQuarantineSuffix) {
			scratches = append(scratches, e.Name())
		}
	}
	require.Len(t, scratches, 1, "the taken-aside placeholder lingers as inert litter")
}

func noisyJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	rng := rand.New(rand.NewSource(1))
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(rng.Intn(256)), uint8(rng.Intn(256)), uint8(rng.Intn(256)), 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: 100}))
	return buf.Bytes()
}

func TestShouldCompressImage(t *testing.T) {
	on := &Downloader{config: &Config{MaxImageSizeKB: 100, ImageQuality: 85}}
	off := &Downloader{config: &Config{}}

	assert.True(t, on.shouldCompressImage(MediaTypeCover, nil))
	assert.True(t, on.shouldCompressImage(MediaTypePoster, []any{true}))
	assert.True(t, on.shouldCompressImage(MediaTypeExtrafanart, nil))
	assert.False(t, on.shouldCompressImage(MediaTypeTrailer, nil))
	assert.False(t, on.shouldCompressImage(MediaTypeActress, nil))
	assert.False(t, on.shouldCompressImage(MediaTypePoster, []any{true, skipImageCompression{}}))
	assert.False(t, off.shouldCompressImage(MediaTypeCover, nil))

	for _, cfg := range []*Config{{MaxImageWidth: 3000}, {MaxImageHeight: 3000}} {
		assert.True(t, (&Downloader{config: cfg}).shouldCompressImage(MediaTypeCover, nil), "a resolution limit alone enables it")
	}
}

func TestDownloadPoster_AppliesImageLimitsToCrop(t *testing.T) {
	original := noisyJPEG(t, 1200, 800)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(original)
	}))
	defer server.Close()

	fs := newMemFS()
	d := NewDownloader(server.Client(), fs, &Config{
		DownloadPoster:    true,
		MaxImageWidth:     200,
		MaxImageHeight:    200,
		ImageQuality:      80,
		MediaFormatConfig: organizer.MediaFormatConfig{PosterFormat: "<ID>-poster.jpg"},
	}, nil)
	movie := &models.Movie{ID: "STAR-500", Poster: models.PosterState{CoverURL: server.URL + "/pac_a.jpg", ShouldCropPoster: true}}

	result, err := d.downloadPoster(context.Background(), movie, "/out", nil)
	require.NoError(t, err)
	require.True(t, result.Downloaded)

	saved, err := afero.ReadFile(fs, result.LocalPath)
	require.NoError(t, err)
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(saved))
	require.NoError(t, err)
	assert.LessOrEqual(t, cfg.Width, 200)
	assert.LessOrEqual(t, cfg.Height, 200)
	entries, err := afero.ReadDir(fs, "/out")
	require.NoError(t, err)
	for _, e := range entries {
		assert.NotContains(t, e.Name(), ".tmp", "no crop or compression scratch is left behind")
	}
}

func TestDownloadCover_AppliesImageLimits(t *testing.T) {
	original := noisyJPEG(t, 640, 480)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(original)
	}))
	defer server.Close()

	const maxKB = 40
	require.Greater(t, len(original), maxKB*1024)
	fs := newMemFS()
	d := NewDownloader(server.Client(), fs, &Config{
		DownloadCover:     true,
		MaxImageWidth:     320,
		MaxImageHeight:    320,
		MaxImageSizeKB:    maxKB,
		ImageQuality:      80,
		MediaFormatConfig: organizer.MediaFormatConfig{FanartFormat: "<ID>-fanart.jpg"},
	}, nil)
	movie := &models.Movie{ID: "STAR-835", Poster: models.PosterState{CoverURL: server.URL + "/cover.jpg"}}

	result, err := d.downloadCover(context.Background(), movie, "/out", nil)
	require.NoError(t, err)
	require.True(t, result.Downloaded)

	saved, err := afero.ReadFile(fs, result.LocalPath)
	require.NoError(t, err)
	assert.EqualValues(t, len(saved), result.Size)
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(saved))
	require.NoError(t, err)
	assert.Equal(t, 320, cfg.Width)
	assert.Equal(t, 240, cfg.Height)
}

type faultyFs struct {
	afero.Fs
	fail string
	swap string
}

func (f *faultyFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if flag&os.O_EXCL == 0 {
		return f.Fs.OpenFile(name, flag, perm)
	}
	if f.fail == "claim" {
		return nil, errors.New("read-only filesystem")
	}
	if f.fail == "swap" {
		if err := f.Fs.Remove(f.swap); err != nil {
			return nil, err
		}
		if err := afero.WriteFile(f.Fs, f.swap, []byte("foreign occupant"), 0o600); err != nil {
			return nil, err
		}
	}
	file, err := f.Fs.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	return &faultyFile{File: file, fail: f.fail}, nil
}

type faultyFile struct {
	afero.File
	fail string
}

func (f *faultyFile) Write(p []byte) (int, error) {
	if f.fail == "write" {
		return 0, errors.New("disk full")
	}
	return f.File.Write(p)
}

func (f *faultyFile) Stat() (os.FileInfo, error) {
	if f.fail == "stat" {
		return nil, errors.New("stat failed")
	}
	return f.File.Stat()
}

func (f *faultyFile) Close() error {
	err := f.File.Close()
	if f.fail == "close" {
		return errors.New("close failed")
	}
	return err
}

func TestCompressDownloadedImage(t *testing.T) {
	big := noisyJPEG(t, 320, 240)
	const maxKB = 10
	const staged = "/out/cover.jpg.staged.tmp"
	require.Greater(t, len(big), maxKB*1024)
	notImage := bytes.Repeat([]byte("x"), maxKB*1024+1)
	small := noisyJPEG(t, 120, 16)
	require.Less(t, len(small), maxKB*1024)

	tests := []struct {
		name     string
		data     []byte
		missing  bool
		fail     string
		dest     string
		written  int64
		maxWidth int
		wantSame bool
	}{
		{name: "already within budget", data: []byte("small"), wantSame: true},
		{name: "within size and resolution limits", data: small, maxWidth: 320, wantSame: true},
		{name: "resolution limit alone triggers on a small file", data: small, maxWidth: 60},
		{name: "unreadable staged file", data: big, missing: true, wantSame: true},
		{name: "not an image", data: notImage, wantSame: true},
		{name: "non-JPEG destination name", data: big, dest: "/out/cover.png", wantSame: true},
		{name: "input above the in-memory limit", data: big, written: maxCompressInputBytes + 1, wantSame: true},
		{name: "staging claim fails", data: big, fail: "claim", wantSame: true},
		{name: "staging write fails", data: big, fail: "write", wantSame: true},
		{name: "staging close fails", data: big, fail: "close", wantSame: true},
		{name: "staging stat fails", data: big, fail: "stat", wantSame: true},
		{name: "compressed into a new staging file", data: big},
		{name: "substituted old stage is not deleted", data: big, fail: "swap"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := newMemFS()
			if !tt.missing {
				require.NoError(t, afero.WriteFile(base, staged, tt.data, 0o600))
			}
			d := &Downloader{fs: &faultyFs{Fs: base, fail: tt.fail, swap: staged}, config: &Config{MaxImageWidth: tt.maxWidth, MaxImageSizeKB: maxKB, ImageQuality: 80}}

			dest := "/out/cover.jpg"
			if tt.dest != "" {
				dest = tt.dest
			}
			written := int64(len(tt.data))
			if tt.written != 0 {
				written = tt.written
			}
			gotPath, gotSize, gotIdentity := d.compressDownloadedImage(staged, dest, written, "http://example.test/cover.jpg")

			if tt.wantSame {
				assert.Equal(t, staged, gotPath)
				assert.Equal(t, written, gotSize)
				assert.False(t, gotIdentity.known, "no new staging file, no identity")
				if !tt.missing {
					saved, err := afero.ReadFile(base, staged)
					require.NoError(t, err)
					assert.Equal(t, tt.data, saved, "original staging bytes untouched")
				}
				entries, _ := afero.ReadDir(base, "/out")
				for _, e := range entries {
					assert.Equal(t, "cover.jpg.staged.tmp", e.Name())
				}
				return
			}
			assert.NotEqual(t, staged, gotPath)
			assert.True(t, gotIdentity.known, "the new staging file's identity comes from its write handle")
			assert.Equal(t, gotSize, gotIdentity.size)
			if tt.fail == "swap" {
				occupant, err := afero.ReadFile(base, staged)
				require.NoError(t, err)
				assert.Equal(t, "foreign occupant", string(occupant), "a substituted stage is left in place")
			} else {
				exists, err := afero.Exists(base, staged)
				require.NoError(t, err)
				assert.False(t, exists, "original staging file removed after success")
			}
			saved, err := afero.ReadFile(base, gotPath)
			require.NoError(t, err)
			assert.EqualValues(t, len(saved), gotSize)
			_, err = jpeg.DecodeConfig(bytes.NewReader(saved))
			assert.NoError(t, err)
		})
	}
}

func TestReadStagedImage(t *testing.T) {
	base := newMemFS()
	require.NoError(t, afero.WriteFile(base, "/staged.tmp", []byte("0123456789"), 0o600))

	data, id, err := readStagedImage(base, "/staged.tmp")
	require.NoError(t, err)
	assert.Equal(t, "0123456789", string(data))
	assert.True(t, destStillHoldsInstalledObject(base, "/staged.tmp", id))

	for _, fail := range []string{"stat", "read"} {
		_, _, err := readStagedImage(&hookFS{
			Fs: base,
			open: func(name string) (afero.File, error) {
				file, oerr := base.Open(name)
				if oerr != nil {
					return nil, oerr
				}
				return &hookFile{
					File: file,
					stat: func() (os.FileInfo, error) {
						if fail == "stat" {
							return nil, errors.New("stat failed")
						}
						return file.Stat()
					},
					read: func(p []byte) (int, error) {
						if fail == "read" {
							return 0, errors.New("read failed")
						}
						return file.Read(p)
					},
				}, nil
			},
		}, "/staged.tmp")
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

func TestConfigFromAppConfig(t *testing.T) {
	t.Run("nil config returns nil", func(t *testing.T) {
		assert.Nil(t, ConfigFromAppConfig(nil, nfo.NFONameConfig{}))
	})

	t.Run("extracts settings from app config", func(t *testing.T) {
		cfg := &config.Config{
			Output: config.OutputConfig{
				MediaFormat: config.OutputMediaFormatConfig{
					PosterFormat:      "jpg",
					FanartFormat:      "webp",
					TrailerFormat:     "mp4",
					ScreenshotFormat:  "jpg",
					ScreenshotFolder:  "screenshots",
					ScreenshotPadding: 4,
					ActressFolder:     "actress",
					ActressFormat:     "{name}",
				},
				Download: config.OutputDownloadConfig{
					DownloadCover:       true,
					DownloadPoster:      true,
					DownloadExtrafanart: false,
					DownloadTrailer:     true,
					DownloadActress:     false,
					DownloadTimeout:     30,
				},
			},
		}
		result := ConfigFromAppConfig(cfg, nfo.NFONameConfigFromAppConfig(cfg))
		require.NotNil(t, result)
		assert.Equal(t, "jpg", result.PosterFormat)
		assert.True(t, result.DownloadCover)
		assert.Equal(t, 30, result.DownloadTimeout)
	})
}

func TestDownloadPartialError(t *testing.T) {
	err := &DownloadPartialError{Attempted: 3, Succeeded: 1}
	assert.Contains(t, err.Error(), "3 critical media attempted")
	assert.Contains(t, err.Error(), "1 succeeded")
}

func newMemFS() afero.Fs {
	return afero.NewMemMapFs()
}

func TestStallReader_DisarmAlreadyClosed(t *testing.T) {
	body := newMockReadCloser([]byte("x"), 10*time.Millisecond)
	r := NewStallReader(body, 100*time.Millisecond, context.Background())
	r.Disarm()
	r.Disarm()
	r.Close()
}

func TestDownloadPoster_ReturnsReservationWaitCancellation(t *testing.T) {
	fs := afero.NewMemMapFs()
	d := NewDownloader(http.DefaultClient, fs, &Config{DownloadPoster: true, MediaFormatConfig: organizer.MediaFormatConfig{PosterFormat: "<ID>-poster.jpg"}}, nil)
	movie := &models.Movie{ID: "TEST-CANCEL", Poster: models.PosterState{CoverURL: "https://example.com/cover.png", ShouldCropPoster: true}}
	tmplCtx := d.buildTemplateContext(movie, nil)
	path := d.pathResolver.ResolvePosterPath(movie, nil, true, tmplCtx, "/output")
	dedup := &sync.Map{}
	owner, skipped, err := acquireDownloadReservation(context.Background(), dedup, path)
	require.NoError(t, err)
	assert.False(t, skipped)
	require.NotNil(t, owner)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := d.downloadPoster(ctx, movie, "/output", nil, true, dedup)
	assert.ErrorIs(t, err, context.Canceled)
	assert.ErrorIs(t, result.Error, context.Canceled)
	finishDownloadReservation(dedup, path, owner, false)
}

func TestDownloadPoster_CroppedSkipsClaimedDestination(t *testing.T) {
	fs := afero.NewMemMapFs()
	d := NewDownloader(http.DefaultClient, fs, &Config{DownloadPoster: true, MediaFormatConfig: organizer.MediaFormatConfig{PosterFormat: "<ID>-poster.jpg"}}, nil)
	movie := &models.Movie{ID: "TEST-SKIP", Poster: models.PosterState{CoverURL: "https://example.com/cover.png", ShouldCropPoster: true}}
	tmplCtx := d.buildTemplateContext(movie, nil)
	path := d.pathResolver.ResolvePosterPath(movie, nil, true, tmplCtx, "/output")
	dedup := &sync.Map{}
	dedup.Store(path, struct{}{})

	result, err := d.downloadPoster(context.Background(), movie, "/output", nil, true, dedup)
	require.NoError(t, err)
	assert.True(t, result.Skipped)
	assert.False(t, result.Downloaded)
}

func TestAcquireDownloadReservationRetriesFailedReservation(t *testing.T) {
	dedup := &sync.Map{}
	path := "/output/shared.jpg"
	failed := &downloadReservation{done: make(chan struct{})}
	dedup.Store(path, failed)
	close(failed.done)
	go func() {
		time.Sleep(time.Millisecond)
		dedup.Delete(path)
	}()

	reservation, skipped, err := acquireDownloadReservation(context.Background(), dedup, path)
	require.NoError(t, err)
	assert.False(t, skipped)
	require.NotNil(t, reservation)
	finishDownloadReservation(dedup, path, reservation, true)
}

func TestDownload_ReturnsReservationWaitCancellation(t *testing.T) {
	fs := afero.NewMemMapFs()
	d := NewDownloader(http.DefaultClient, fs, &Config{}, nil)
	dedup := &sync.Map{}
	path := "/output/shared.jpg"
	owner, skipped, err := acquireDownloadReservation(context.Background(), dedup, path)
	require.NoError(t, err)
	assert.False(t, skipped)
	require.NotNil(t, owner)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := d.download(ctx, "https://example.com/shared.jpg", path, MediaTypeCover, true, dedup)
	assert.ErrorIs(t, err, context.Canceled)
	assert.ErrorIs(t, result.Error, context.Canceled)
	finishDownloadReservation(dedup, path, owner, false)
}

type digestInstallTestFS struct {
	afero.Fs
	openErr    error
	beforeOpen func()
	wrap       func(afero.File) afero.File
	openPath   string
}

func (f *digestInstallTestFS) LstatIfPossible(path string) (os.FileInfo, bool, error) {
	return f.Fs.(afero.Lstater).LstatIfPossible(path)
}

func (f *digestInstallTestFS) Open(path string) (afero.File, error) {
	if f.openErr != nil {
		return nil, f.openErr
	}
	if f.beforeOpen != nil {
		f.beforeOpen()
	}
	if f.openPath != "" {
		path = f.openPath
	}
	file, err := restoreOpenReplacementSource(f.Fs, path)
	if err == nil && f.wrap != nil {
		file = f.wrap(file)
	}
	return file, err
}

type digestInstallTestFile struct {
	afero.File
	stat       func() (os.FileInfo, error)
	beforeRead func()
	readErr    error
	invalidFD  bool
}

func (f *digestInstallTestFile) Stat() (os.FileInfo, error) {
	if f.stat != nil {
		return f.stat()
	}
	return f.File.Stat()
}

func (f *digestInstallTestFile) Read(p []byte) (int, error) {
	if f.beforeRead != nil {
		callback := f.beforeRead
		f.beforeRead = nil
		callback()
	}
	if f.readErr != nil {
		return 0, f.readErr
	}
	return f.File.Read(p)
}

func (f *digestInstallTestFile) Fd() uintptr {
	if f.invalidFD {
		return ^uintptr(0)
	}
	if fd, ok := f.File.(interface{ Fd() uintptr }); ok {
		return fd.Fd()
	}
	return ^uintptr(0)
}

type digestInstallTestInfo struct {
	os.FileInfo
	mode os.FileMode
	size int64
}

func (i digestInstallTestInfo) Mode() os.FileMode { return i.mode }
func (i digestInstallTestInfo) Size() int64       { return i.size }

type digestInstallMissingKeyInfo struct{ os.FileInfo }

func (digestInstallMissingKeyInfo) Sys() interface{} { return nil }

func TestDigestVerifiedInstall(t *testing.T) {
	cases := []string{"strong", "weak", "nil-identity", "link-identity", "open-error", "stat-error", "nil-info", "nonregular", "handle-successor", "handle-aba", "missing-handle-key", "weak-successor", "metadata-change", "read-error", "post-stat-error", "post-read-successor"}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			base := afero.NewOsFs()
			path := filepath.Join(t.TempDir(), "output")
			own := []byte("owneddata")
			if name == "post-read-successor" && runtime.GOOS == "windows" {
				t.Skip("Windows no-follow source handles prevent destination renames during the read")
			}
			source := path + ".input"
			require.NoError(t, afero.WriteFile(base, source, own, 0o600))
			installed, err := fsutil.CopyFileNoReplaceVerifiedInstall(base, source, path, func(string, os.FileInfo) error { return nil })
			require.NoError(t, err)
			info, err := base.Stat(path)
			require.NoError(t, err)
			_, _, strong := fsutil.BoundObjectIdentity(base, path, info)
			if !strong {
				t.Skip("native strong identity unavailable")
			}
			fault := errors.New("injected digest fault")
			fs := &digestInstallTestFS{Fs: base}
			swap := func(payload []byte) {
				require.NoError(t, base.Rename(path, path+".owned"))
				require.NoError(t, afero.WriteFile(base, path, payload, 0o600))
				require.NoError(t, base.Chtimes(path, info.ModTime(), info.ModTime()))
			}
			if name == "weak" || name == "weak-successor" {
				installed = fsutil.NewWeakBoundInstallIdentity(info)
			}
			if name == "link-identity" {
				installed = fsutil.NewBoundInstallLinkIdentity(nil, path+".target")
			}
			if name == "nil-identity" {
				installed = nil
			}
			if name == "open-error" {
				fs.openErr = fault
			}
			if name == "handle-aba" {
				foreign := path + ".foreign"
				require.NoError(t, afero.WriteFile(base, foreign, []byte("foreign!!"), 0o600))
				require.NoError(t, base.Chtimes(foreign, info.ModTime(), info.ModTime()))
				fs.openPath = foreign
			}
			if name == "handle-successor" {
				fs.beforeOpen = func() { swap([]byte("foreign!!")) }
			}
			if name == "weak-successor" {
				fs.beforeOpen = func() { swap([]byte("foreign longer payload")) }
			}
			fs.wrap = func(file afero.File) afero.File {
				wrapped := &digestInstallTestFile{File: file, invalidFD: name == "missing-handle-key"}
				calls := 0
				wrapped.stat = func() (os.FileInfo, error) {
					calls++
					if name == "stat-error" || name == "post-stat-error" && calls == 2 {
						return nil, fault
					}
					if name == "nil-info" {
						return nil, nil
					}

					current, err := file.Stat()
					if err != nil {
						return nil, err
					}
					if name == "missing-handle-key" {
						return digestInstallMissingKeyInfo{FileInfo: current}, nil
					}
					if name == "nonregular" {
						return digestInstallTestInfo{FileInfo: current, mode: os.ModeDir, size: current.Size()}, nil
					}
					if name == "metadata-change" {
						return digestInstallTestInfo{FileInfo: current, mode: current.Mode(), size: current.Size() + 1}, nil
					}
					return current, nil
				}
				if name == "read-error" {
					wrapped.readErr = fault
				}
				if name == "post-read-successor" {
					wrapped.beforeRead = func() { swap([]byte("foreign!!")) }
				}
				return wrapped
			}
			digest, err := digestVerifiedInstall(fs, path, installed)
			if name == "strong" || name == "weak" {
				require.NoError(t, err)
				sum := sha256.Sum256(own)
				require.Equal(t, hex.EncodeToString(sum[:]), digest)
			} else {
				require.Error(t, err)
				require.Empty(t, digest)
			}
			if name == "handle-aba" {
				payload, err := afero.ReadFile(base, path)
				require.NoError(t, err)
				require.Equal(t, own, payload)
				payload, err = afero.ReadFile(base, path+".foreign")
				require.NoError(t, err)
				require.Equal(t, "foreign!!", string(payload))
			}
		})
	}
}

func TestDownload_UserAgent(t *testing.T) {
	goldenPath := filepath.Join("testdata", "poster.jpg.golden")
	goldenData, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("Failed to load golden file: %v", err)
	}

	mockHTTP := mocks.NewMockHTTPClient(t)
	memFS := afero.NewMemMapFs()

	url := "https://example.com/test.jpg"
	destPath := "/tmp/test.jpg"
	expectedUserAgent := "TestAgent/1.0"

	mockHTTP.EXPECT().
		Do(mock.MatchedBy(func(req *http.Request) bool {
			return req.URL.String() == url && req.Header.Get("User-Agent") == expectedUserAgent
		})).
		Return(&http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(bytes.NewReader(goldenData)),
		}, nil).
		Once()

	cfg := &Config{
		DownloadTimeout: 60,
		UserAgent:       "TestAgent/1.0",
	}
	downloader := NewDownloader(mockHTTP, memFS, cfg, nil)

	result, err := downloader.download(context.Background(), url, destPath, MediaTypePoster)

	assert.NoError(t, err)
	assert.True(t, result.Downloaded)
}

func TestRetryableOperation_ExecuteWithRetry_EdgeCases(t *testing.T) {
	t.Run("negative maxRetries runs once", func(t *testing.T) {
		op := &retryableOperation{initialDelay: time.Millisecond, maxDelay: 2 * time.Millisecond}
		calls := 0
		err := op.ExecuteWithRetry(context.Background(), func() error {
			calls++
			return &statusError{statusCode: 503}
		}, -1, "https://example.com/a.jpg")
		assert.Error(t, err)
		assert.Equal(t, 1, calls)
	})

	t.Run("already canceled context returns immediately", func(t *testing.T) {
		op := &retryableOperation{initialDelay: time.Millisecond, maxDelay: 2 * time.Millisecond}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := op.ExecuteWithRetry(ctx, func() error { return nil }, 2, "https://example.com/a.jpg")
		assert.ErrorIs(t, err, context.Canceled)
	})

	t.Run("delay is capped at maxDelay", func(t *testing.T) {
		op := &retryableOperation{initialDelay: 2 * time.Millisecond, maxDelay: time.Millisecond}
		calls := 0
		err := op.ExecuteWithRetry(context.Background(), func() error {
			calls++
			if calls < 2 {
				return &statusError{statusCode: 503}
			}
			return nil
		}, 2, "https://example.com/a.jpg")
		assert.NoError(t, err)
		assert.Equal(t, 2, calls)
	})

	t.Run("context canceled during backoff returns ctx error", func(t *testing.T) {
		op := &retryableOperation{initialDelay: time.Second, maxDelay: time.Second}
		ctx, cancel := context.WithCancel(context.Background())
		err := op.ExecuteWithRetry(ctx, func() error {
			cancel()
			return &statusError{statusCode: 503}
		}, 2, "https://example.com/a.jpg")
		assert.ErrorIs(t, err, context.Canceled)
	})
}

func TestIsRetryableError(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		wantRetry bool
	}{
		{
			name:      "503 service unavailable - retryable",
			err:       &statusError{statusCode: 503},
			wantRetry: true,
		},
		{
			name:      "500 internal server error - retryable",
			err:       &statusError{statusCode: 500},
			wantRetry: true,
		},
		{
			name:      "429 too many requests - retryable",
			err:       &statusError{statusCode: 429},
			wantRetry: true,
		},
		{
			name:      "404 not found - non-retryable",
			err:       &statusError{statusCode: 404},
			wantRetry: false,
		},
		{
			name:      "403 forbidden - non-retryable",
			err:       &statusError{statusCode: 403},
			wantRetry: false,
		},
		{
			name:      "401 unauthorized - non-retryable",
			err:       &statusError{statusCode: 401},
			wantRetry: false,
		},
		{
			name:      "400 bad request - non-retryable",
			err:       &statusError{statusCode: 400},
			wantRetry: false,
		},
		{
			name:      "connection refused - retryable",
			err:       &net.OpError{Op: "dial", Net: "tcp", Err: fmt.Errorf("connection refused")},
			wantRetry: true,
		},
		{
			name:      "connection reset - retryable",
			err:       &net.OpError{Op: "read", Net: "tcp", Err: fmt.Errorf("connection reset by peer")},
			wantRetry: true,
		},
		{
			name:      "no such host - retryable",
			err:       &net.DNSError{Err: "no such host", Name: "example.invalid"},
			wantRetry: true,
		},
		{
			name:      "i/o timeout - retryable",
			err:       &net.OpError{Op: "read", Net: "tcp", Err: newTimeoutError()},
			wantRetry: true,
		},
		{
			name:      "wrapped net.Error - retryable",
			err:       fmt.Errorf("download failed: %w", &net.OpError{Op: "dial", Net: "tcp", Err: fmt.Errorf("connection refused")}),
			wantRetry: true,
		},
		{
			name:      "wrapped net.DNSError - retryable",
			err:       fmt.Errorf("download failed: %w", &net.DNSError{Err: "no such host", Name: "example.invalid"}),
			wantRetry: true,
		},
		{
			name:      "wrapped net.OpError - retryable",
			err:       fmt.Errorf("download failed: %w", &net.OpError{Op: "read", Net: "tcp", Err: fmt.Errorf("connection reset by peer")}),
			wantRetry: true,
		},
		{
			name:      "wrapped statusError 503 - retryable",
			err:       fmt.Errorf("download failed: %w", &statusError{statusCode: 503}),
			wantRetry: true,
		},
		{
			name:      "wrapped statusError 404 - non-retryable",
			err:       fmt.Errorf("download failed: %w", &statusError{statusCode: 404}),
			wantRetry: false,
		},
		{
			name:      "nil error - non-retryable",
			err:       nil,
			wantRetry: false,
		},
		{
			name:      "unknown error - non-retryable",
			err:       fmt.Errorf("unknown error"),
			wantRetry: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isRetryableError(tt.err)
			assert.Equal(t, tt.wantRetry, got)
		})
	}
}

type timeoutError struct{}

func (e *timeoutError) Error() string   { return "i/o timeout" }
func (e *timeoutError) Timeout() bool   { return true }
func (e *timeoutError) Temporary() bool { return true }

func newTimeoutError() *timeoutError { return &timeoutError{} }

func TestDownload_ExtrafanartExplicitFalseOverridesConfig(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("screenshot"))
	}))
	defer server.Close()

	movie := createTestMovie()
	movie.Screenshots = []string{server.URL + "/1.jpg"}

	cfg := &Config{
		DownloadExtrafanart: true,
		DownloadCover:       false,
		DownloadPoster:      false,
		MediaFormatConfig: organizer.MediaFormatConfig{
			ScreenshotFolder:  "extrafanart",
			ScreenshotFormat:  "fanart<INDEX:2>.jpg",
			ScreenshotPadding: 2,
		},
	}
	dl := NewDownloader(http.DefaultClient, afero.NewMemMapFs(), cfg, nil)

	falseVal := false
	outcome, err := dl.Download(context.Background(), DownloadCmd{
		Movie:               movie,
		DestDir:             "/movie",
		DownloadExtrafanart: &falseVal,
	})
	require.NoError(t, err)
	require.NotNil(t, outcome)

	for _, r := range outcome.Results {
		assert.NotEqual(t, MediaTypeExtrafanart, r.Type, "explicit &false must suppress extrafanart")
	}
}

func TestInstalledReplacementFactsWithoutBoundIdentity(t *testing.T) {
	t.Run("regular file hashes installed bytes", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		const path = "/installed/poster.jpg"
		contents := []byte("installed image bytes")
		require.NoError(t, afero.WriteFile(fs, path, contents, 0o600))
		info, err := fs.Stat(path)
		require.NoError(t, err)
		facts, err := captureInstalledReplacementFacts(fs, path)
		require.NoError(t, err)
		sum := sha256.Sum256(contents)
		require.Equal(t, int64(len(contents)), facts.Size)
		require.Equal(t, info.ModTime().Unix(), facts.ModUnix)
		require.Equal(t, hex.EncodeToString(sum[:]), facts.SHA256)
		remaining, err := afero.ReadFile(fs, path)
		require.NoError(t, err)
		require.Equal(t, contents, remaining)
	})
	t.Run("dangling symlink hashes link text without following it", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink creation requires privileges on Windows")
		}
		path := filepath.Join(t.TempDir(), "installed-link")
		const target = "missing-video.mp4"
		require.NoError(t, os.Symlink(target, path))
		info, err := os.Lstat(path)
		require.NoError(t, err)
		facts, err := captureInstalledReplacementFacts(afero.NewOsFs(), path)
		require.NoError(t, err)
		sum := sha256.Sum256([]byte(target))
		require.Equal(t, int64(len(target)), facts.Size)
		require.Equal(t, info.ModTime().Unix(), facts.ModUnix)
		require.Equal(t, hex.EncodeToString(sum[:]), facts.SHA256)
		remaining, err := os.Readlink(path)
		require.NoError(t, err)
		require.Equal(t, target, remaining)
	})
}

func TestResolveScraperDownloadProxy_NilGlobalProxyConfig(t *testing.T) {
	c := &adaptiveDownloaderHTTPClient{
		httpCfg: HTTPClientConfig{
			GlobalProxyConfig: nil,
		},
	}
	result := c.resolveScraperDownloadProxy(nil, nil)
	assert.Nil(t, result, "nil global proxy config → nil")
}

func TestDownload_RequestCreationFailure(t *testing.T) {
	memFS := afero.NewMemMapFs()
	cfg := &Config{DownloadTimeout: 60}
	downloader := NewDownloader(http.DefaultClient, memFS, cfg, nil)

	result, err := downloader.download(context.Background(), "://invalid", "/tmp/file.jpg", MediaTypeCover)
	assert.Error(t, err)
	assert.NotNil(t, result)
	assert.False(t, result.Downloaded)
}

func TestGenerateActressFilename_SanitizesTraversalAndInvalidChars(t *testing.T) {
	cfg := &Config{
		MediaFormatConfig: organizer.MediaFormatConfig{
			ActressFormat: "<ACTORNAME>.jpg",
		},
	}
	d := NewDownloader(nil, nil, cfg, nil)
	movie := &models.Movie{ID: "IPX-123"}

	cases := []struct {
		name        string
		actressName string
		want        string
	}{
		{
			name:        "unix path traversal",
			actressName: "../../etc/passwd",
			want:        "-..-etc-passwd.jpg",
		},
		{
			name:        "windows invalid chars",
			actressName: `A:B*C?D"E<F>G|H\I`,
			want:        "A -BCD'E(F)G-H-I.jpg",
		},
		{
			name:        "windows reserved device name",
			actressName: "CON",
			want:        "_CON.jpg",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := d.generateActressFilename(movie, tc.actressName, "<ACTORNAME>.jpg")
			assert.Equal(t, tc.want, got)
			assert.NotContains(t, got, "/")
			assert.NotContains(t, got, "\\")
			assert.NotContains(t, got, "../")
			assert.Equal(t, filepath.Base(got), got)
		})
	}
}

func TestResolveTrailerPath_SanitizesQueryStringsAndInvalidExts(t *testing.T) {
	resolver := NewMediaPathResolver(organizer.MediaFormatConfig{
		TrailerFormat: "<ID>-trailer",
	}, template.NewEngine())
	ctx := &template.Context{ID: "IPX-123"}

	cases := []struct {
		name       string
		trailerURL string
		want       string
	}{
		{
			name:       "signed query string stripped",
			trailerURL: "https://cdn.example.com/videos/ipx123.mp4?Expires=1700000000&Signature=abc/def:ghi",
			want:       filepath.Join("/out", "IPX-123-trailer.mp4"),
		},
		{
			name:       "webm with query and fragment",
			trailerURL: "https://cdn.example.com/videos/ipx123.webm?token=123#t=5",
			want:       filepath.Join("/out", "IPX-123-trailer.webm"),
		},
		{
			name:       "extension with invalid chars falls back to mp4",
			trailerURL: "https://cdn.example.com/videos/ipx123.mp4:evil",
			want:       filepath.Join("/out", "IPX-123-trailer.mp4"),
		},
		{
			name:       "overly long extension falls back to mp4",
			trailerURL: "https://cdn.example.com/videos/ipx123.verylongextension",
			want:       filepath.Join("/out", "IPX-123-trailer.mp4"),
		},
		{
			name:       "no extension falls back to mp4",
			trailerURL: "https://cdn.example.com/videos/stream?id=42",
			want:       filepath.Join("/out", "IPX-123-trailer.mp4"),
		},
		{
			name:       "malformed url falls back to mp4",
			trailerURL: "://bad-url",
			want:       filepath.Join("/out", "IPX-123-trailer.mp4"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			movie := &models.Movie{ID: "IPX-123", TrailerURL: tc.trailerURL}
			got := resolver.ResolveTrailerPath(movie, true, ctx, "/out")
			require.Equal(t, tc.want, got)
			assert.NotContains(t, got, "?")
			assert.NotContains(t, got, ":")
		})
	}
}

func newGetRequest(url string) *http.Request {
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	return req
}

func TestResolveScraperDownloadProxy_DownloadOverrideWithProfile(t *testing.T) {
	c := &adaptiveDownloaderHTTPClient{
		httpCfg: HTTPClientConfig{
			GlobalProxyConfig: &models.ProxyConfig{
				Enabled:  true,
				Profiles: map[string]models.ProxyProfile{"custom": {URL: "http://custom:8080"}},
			},
			GlobalProxy: &models.ProxyProfile{URL: "http://global:8080"},
		},
	}
	result := c.resolveScraperDownloadProxy(&models.ProxyConfig{Enabled: true, Profile: "custom"}, nil)
	require.NotNil(t, result)
	assert.Equal(t, "http://custom:8080", result.URL)
}

func TestResolveScraperDownloadProxy_ScraperProxyDisabled(t *testing.T) {
	c := &adaptiveDownloaderHTTPClient{
		httpCfg: HTTPClientConfig{
			GlobalProxyConfig: &models.ProxyConfig{Enabled: true},
			GlobalProxy:       &models.ProxyProfile{URL: "http://global:8080"},
		},
	}
	result := c.resolveScraperDownloadProxy(nil, &models.ProxyConfig{Enabled: false})
	assert.Nil(t, result, "scraper proxy disabled → nil")
}

func TestResolveScraperDownloadProxy_NoOverridesReturnsGlobal(t *testing.T) {
	c := &adaptiveDownloaderHTTPClient{
		httpCfg: HTTPClientConfig{
			GlobalProxyConfig: &models.ProxyConfig{Enabled: true},
			GlobalProxy:       &models.ProxyProfile{URL: "http://global:8080"},
		},
	}
	result := c.resolveScraperDownloadProxy(nil, nil)
	require.NotNil(t, result)
	assert.Equal(t, "http://global:8080", result.URL)
}

func TestSelectProxyForRequest_NilRequest(t *testing.T) {
	c := &adaptiveDownloaderHTTPClient{}
	assert.Nil(t, c.selectProxyForRequest(nil))
}

func TestSelectProxyForRequest_EmptyHost(t *testing.T) {
	c := &adaptiveDownloaderHTTPClient{}
	req := httptest.NewRequest(http.MethodGet, "http:///path", nil)
	assert.Nil(t, c.selectProxyForRequest(req))
}

func TestSelectProxyForRequest_NoResolverMatch_GlobalProxyFallback(t *testing.T) {
	c := &adaptiveDownloaderHTTPClient{
		httpCfg: HTTPClientConfig{
			GlobalProxy: &models.ProxyProfile{URL: "http://global:8080"},
		},
		proxyResolvers: []models.DownloadProxyResolver{
			testDownloadProxyResolver{match: func(host string) bool { return false }},
		},
	}
	req := httptest.NewRequest(http.MethodGet, "http://example.com/x.jpg", nil)
	result := c.selectProxyForRequest(req)
	require.NotNil(t, result)
	assert.Equal(t, "http://global:8080", result.URL)
}

func TestDo_ForceClientUsed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	forceClient, _ := httpclient.NewHTTPClient(nil, 10*time.Second)
	c := &adaptiveDownloaderHTTPClient{forceClient: forceClient}
	req := newGetRequest(server.URL)
	resp, err := c.Do(req)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestDo_ProxyClientCreationFails_FallsBackToDirect(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	directClient, _ := httpclient.NewHTTPClient(nil, 10*time.Second)
	c := &adaptiveDownloaderHTTPClient{
		directClient: directClient,
		httpCfg: HTTPClientConfig{
			GlobalProxyConfig: &models.ProxyConfig{Enabled: true},
			GlobalProxy:       &models.ProxyProfile{URL: "http://[::1]:%invalid"},
		},
		proxyResolvers: []models.DownloadProxyResolver{
			testDownloadProxyResolver{
				match:            func(host string) bool { return true },
				downloadOverride: &models.ProxyConfig{Enabled: true},
			},
		},
		clients: make(map[string]httpclient.HTTPClient),
	}
	req := newGetRequest(server.URL + "/x.jpg")
	resp, err := c.Do(req)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestNewHTTPClient_FallbackOnProxyClientError(t *testing.T) {
	origFunc := newHTTPClientFunc
	newHTTPClientFunc = func(proxyProfile *models.ProxyProfile, timeout time.Duration) (*http.Client, error) {
		return nil, errors.New("mock proxy error")
	}
	t.Cleanup(func() { newHTTPClientFunc = origFunc })

	proxyURL := "http://proxy.example.com:8080"
	cfg := HTTPClientConfig{
		Timeout:       5 * time.Second,
		DownloadProxy: &models.ProxyProfile{URL: proxyURL},
	}
	client := NewHTTPClient(cfg)
	if client == nil {
		t.Fatal("expected non-nil client")
	}
	assertDownloadClientCanRequest(t, client)
}

func assertDownloadClientCanRequest(t *testing.T, client httpclient.HTTPClient) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/fixture" || r.Header.Get("X-Fixture") != "constructor" {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, "download fallback fixture")
	}))
	defer server.Close()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/fixture", nil)
	require.NoError(t, err)
	req.Header.Set("X-Fixture", "constructor")
	req.Close = true
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "download fallback fixture", string(body))

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	resp, err = client.Do(req.Clone(ctx))
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, resp)
}

func TestGetOrCreateProxyClient_CachesClient(t *testing.T) {
	c := &adaptiveDownloaderHTTPClient{
		timeout: 10 * time.Second,
		clients: make(map[string]httpclient.HTTPClient),
	}
	profile := &models.ProxyProfile{URL: "http://proxy:8080", Username: "u", Password: "p"}
	client1, err := c.getOrCreateProxyClient(profile)
	require.NoError(t, err)
	client2, err := c.getOrCreateProxyClient(profile)
	require.NoError(t, err)
	assert.Same(t, client1, client2, "should return cached client")
}

func TestOpenRestoreSourceNoFollowMapsSymlinkRefusal(t *testing.T) {
	fs := &hookFS{
		Fs: afero.NewMemMapFs(),
		openFile: func(string, int, os.FileMode) (afero.File, error) {
			return nil, fsutil.ErrOpenNoFollowSymlink
		},
	}
	f, err := openRestoreSourceNoFollow(fs, "/bk/poster.jpg.dlbak")
	require.Nil(t, f)
	require.True(t, errors.Is(err, ErrRestoreSourceRefused))
}

type typedDNSFailure struct {
	cause *net.DNSError
}

func (e typedDNSFailure) Error() string { return "resolver adapter: " + e.cause.Error() }
func (e typedDNSFailure) As(target any) bool {
	if dns, ok := target.(**net.DNSError); ok {
		*dns = e.cause
		return true
	}
	return false
}

func TestRetryClassificationHonorsTypedDNSProjection(t *testing.T) {
	cause := &net.DNSError{Err: "resolver unavailable", Name: "media.invalid"}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"adapter", typedDNSFailure{cause: cause}},
		{"wrapped adapter", fmt.Errorf("download failed: %w", typedDNSFailure{cause: cause})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var networkError net.Error
			if errors.As(tc.err, &networkError) {
				t.Fatal("fixture unexpectedly exposes the general net.Error interface")
			}
			var dnsError *net.DNSError
			if !errors.As(tc.err, &dnsError) || dnsError != cause {
				t.Fatal("fixture does not preserve the typed resolver cause")
			}
			if !isRetryableError(tc.err) {
				t.Fatal("typed DNS failures must remain retryable through adapters and wrappers")
			}
		})
	}

	for _, err := range []error{errors.New("invalid media"), fmt.Errorf("download failed: %w", errors.New("invalid media"))} {
		if isRetryableError(err) {
			t.Fatalf("ordinary application error must not be retried: %v", err)
		}
	}
}

var errW45Stat = errors.New("w45 staged handle stat failure")

type w45Ledger struct {
	mu        sync.Mutex
	records   int
	released  []string
	confirmed int
}

func (l *w45Ledger) RecordReplacement(context.Context, string, string, string, ...models.ReplacementBackupFacts) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.records++
	return nil
}

func (l *w45Ledger) ConfirmReplacement(context.Context, string, string, string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.confirmed++
	return nil
}

func (l *w45Ledger) ReleaseReplacement(_ context.Context, _, _, backup string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.released = append(l.released, backup)
	return nil
}

func (l *w45Ledger) MarkReplacementRestorePendingKind(context.Context, string, string, string, string) error {
	return nil
}

func w45Fixture(t *testing.T, fs afero.Fs, dir, stagedBody string) (staged, dest string, provenance stagedInstallProvenance) {
	t.Helper()
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	dest = dir + "/poster.jpg"
	staged = dir + "/.staged-download"
	require.NoError(t, afero.WriteFile(fs, staged, []byte(stagedBody), 0o644))
	fh, err := fs.Open(staged)
	require.NoError(t, err)
	info, err := fh.Stat()
	require.NoError(t, err)
	require.NoError(t, fh.Close())
	return staged, dest, stagedInstallProvenance{identity: installedIdentityFromFileInfo(info)}
}

func TestInstallOverwritingW45_CreatePathRefusesSubstitutedStagedInput(t *testing.T) {
	fs := afero.NewMemMapFs()
	staged, dest, provenance := w45Fixture(t, fs, "/w45/create", "AAA")

	require.NoError(t, fs.Remove(staged))
	require.NoError(t, afero.WriteFile(fs, staged, []byte("BBBB-foreign-substitute"), 0o644))

	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{}, provenance)
	require.Error(t, err)
	require.ErrorIs(t, err, errStagedInputSubstituted)
	require.False(t, skipped)
	require.False(t, replaced)

	kept, rerr := afero.ReadFile(fs, staged)
	require.NoError(t, rerr)
	require.Equal(t, "BBBB-foreign-substitute", string(kept), "the foreign substitute is foreign bytes — never unlinked")
	exists, derr := afero.Exists(fs, dest)
	require.NoError(t, derr)
	require.False(t, exists, "the destination must not store the substitute")
}

func TestInstallOverwritingW45_VanishedStagedInputIsNotASubstitution(t *testing.T) {
	fs := afero.NewMemMapFs()
	staged, dest, provenance := w45Fixture(t, fs, "/w45/vanish", "AAA")
	require.NoError(t, fs.Remove(staged))

	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	_, _, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{}, provenance)
	require.Error(t, err)
	require.NotErrorIs(t, err, errStagedInputSubstituted, "a lookup failure is indeterminate, not a proven substitution")
}

func TestInstallOverwritingW45_ReplacePathRefusesSubstitutedStagedInput(t *testing.T) {
	fs := afero.NewMemMapFs()
	staged, dest, provenance := w45Fixture(t, fs, "/w45/replace", "NEW-VALID")
	require.NoError(t, afero.WriteFile(fs, dest, []byte("old poster bytes"), 0o644))

	require.NoError(t, fs.Remove(staged))
	require.NoError(t, afero.WriteFile(fs, staged, []byte("SUBSTITUTE!!!bigger"), 0o644))

	ledger := &w45Ledger{}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest,
		downloadLedger{opID: "w45-swap", recorder: ledger}, provenance)
	require.Error(t, err)
	require.ErrorIs(t, err, errStagedInputSubstituted)
	require.False(t, skipped)
	require.True(t, replaced)

	got, rerr := afero.ReadFile(fs, dest)
	require.NoError(t, rerr)
	require.Equal(t, "old poster bytes", string(got), "the rollback restore returned the pre-existing bytes")
	kept, serr := afero.ReadFile(fs, staged)
	require.NoError(t, serr)
	require.Equal(t, "SUBSTITUTE!!!bigger", string(kept), "the substitute is preserved")
	require.Len(t, ledger.released, 1, "the armed journal entry was retracted with the rollback")
	backupExists, berr := afero.Exists(fs, ledger.released[0])
	require.NoError(t, berr)
	require.False(t, backupExists, "the set-aside was consumed by the restore-aside")
}

func TestInstallOverwritingW45_SymlinkOccupantRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privileges on windows")
	}
	fs := afero.NewOsFs()
	dir := t.TempDir()
	staged := filepath.Join(dir, ".staged-download")
	dest := filepath.Join(dir, "poster.jpg")
	require.NoError(t, os.WriteFile(staged, []byte("VALID"), 0o644))
	fh, err := os.Open(staged)
	require.NoError(t, err)
	info, err := fh.Stat()
	require.NoError(t, err)
	require.NoError(t, fh.Close())
	require.NoError(t, os.Remove(staged))
	target := filepath.Join(dir, "foreign-target")
	require.NoError(t, os.WriteFile(target, []byte("foreign bytes"), 0o644))
	if serr := os.Symlink(target, staged); serr != nil {
		t.Skipf("symlink unavailable: %v", serr)
	}

	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	_, _, ierr := d.installOverwriting(context.Background(), staged, dest,
		downloadLedger{}, stagedInstallProvenance{identity: installedIdentityFromFileInfo(info)})
	require.ErrorIs(t, ierr, errStagedInputSubstituted)
	linkInfo, lerr := os.Lstat(staged)
	require.NoError(t, lerr)
	require.NotZero(t, linkInfo.Mode()&os.ModeSymlink, "the planted link object stays byte-intact")
	_, derr := os.Lstat(dest)
	require.True(t, os.IsNotExist(derr))
}

func TestValidateDownloadedMediaW45_ReturnsHandleIdentity(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/tmp-dl", []byte("\xff\xd8\xff\xe0jpeg-bytes"), 0o644))

	info, handle, err := validateDownloadedMedia(fs, "/tmp-dl", "", "/out/cover.jpg")
	require.NoError(t, err)
	require.NotNil(t, info)
	require.NotNil(t, handle, "wave-48: acceptance hands the validated object's handle back OPEN")
	defer func() { _ = handle.Close() }()
	require.EqualValues(t, len("\xff\xd8\xff\xe0jpeg-bytes"), info.Size())
	provenance := installedIdentityFromFileInfo(info)
	require.True(t, provenance.known, "the validated record freezes into a usable provenance snapshot")

	_, _, err = validateDownloadedMedia(&hookFS{
		Fs: fs,
		open: func(name string) (afero.File, error) {
			file, oerr := fs.Open(name)
			if oerr != nil {
				return nil, oerr
			}
			return &hookFile{
				File: file,
				stat: func() (os.FileInfo, error) { return nil, errW45Stat },
			}, nil
		},
	}, "/tmp-dl", "", "/out/cover.jpg")
	require.ErrorContains(t, err, "failed to stat downloaded file")
	require.ErrorIs(t, err, errW45Stat)
}

type w45SwapFS struct {
	afero.Fs
	mu      sync.Mutex
	swapped bool
	swapErr error
}

func (f *w45SwapFS) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	f.mu.Lock()
	if !f.swapped && f.swapErr == nil && strings.HasSuffix(name, ".tmp") {
		if _, err := f.Fs.Stat(name); err == nil {
			if runtime.GOOS == "windows" {
				if werr := afero.WriteFile(f.Fs, name, []byte("planted substitute payload"), 0o600); werr != nil {
					f.swapErr = werr
				} else {
					f.swapped = true
				}
			} else if rerr := f.Fs.Rename(name, name+".hidden"); rerr != nil {
				f.swapErr = rerr
			} else if werr := afero.WriteFile(f.Fs, name, []byte("planted substitute payload"), 0o600); werr != nil {
				f.swapErr = werr
			} else {
				f.swapped = true
			}
		}
	}
	swapErr := f.swapErr
	f.mu.Unlock()
	if ls, ok := f.Fs.(afero.Lstater); ok && swapErr == nil {
		return ls.LstatIfPossible(name)
	}
	return nil, false, errors.New("w45 swap double failed")
}

func TestDownloadW45_SwapBetweenValidationAndInstallRefused(t *testing.T) {
	payload := []byte("\xff\xd8\xff\xe0 genuine downloaded jpeg bytes")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	tmpDir := t.TempDir()
	dest := filepath.Join(tmpDir, "poster.jpg")
	fsys := &w45SwapFS{Fs: afero.NewOsFs()}
	d := NewDownloader(http.DefaultClient, fsys, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())

	result, err := d.download(context.Background(), server.URL+"/poster.jpg", dest, MediaTypePoster, true)
	require.Error(t, err)
	require.NotNil(t, result)
	require.ErrorIs(t, result.Error, errStagedInputSubstituted)
	require.False(t, result.Downloaded)

	_, derr := os.Lstat(dest)
	require.True(t, os.IsNotExist(derr), "the substitute must never land at the destination")

	entries, rerr := os.ReadDir(tmpDir)
	require.NoError(t, rerr)
	var tempNames, hiddenNames []string
	for _, e := range entries {
		switch {
		case strings.HasSuffix(e.Name(), ".tmp"):
			tempNames = append(tempNames, e.Name())
		case strings.HasSuffix(e.Name(), ".tmp.hidden"):
			hiddenNames = append(hiddenNames, e.Name())
		}
	}
	require.Len(t, tempNames, 1, "the retained staged name is warn-left for manual cleanup")
	substitute, serr := os.ReadFile(filepath.Join(tmpDir, tempNames[0]))
	require.NoError(t, serr)
	require.Equal(t, "planted substitute payload", string(substitute),
		"http.download must NOT unlink the substitute on the substitution refusal")
	if runtime.GOOS == "windows" {
		require.Empty(t, hiddenNames, "the rename-away race is inexpressible under a held handle on Windows")
	} else {
		require.Len(t, hiddenNames, 1)
		validated, verr := os.ReadFile(filepath.Join(tmpDir, hiddenNames[0]))
		require.NoError(t, verr)
		require.Equal(t, payload, validated, "the validated object rode out the refusal untouched")
	}
}

type renderOptionsRecordingEngine struct {
	template.EngineInterface
	contexts []*template.Context
	err      error
}

func (e *renderOptionsRecordingEngine) Execute(format string, ctx *template.Context) (string, error) {
	e.contexts = append(e.contexts, ctx.Clone())
	if e.err != nil {
		return "", e.err
	}
	return e.EngineInterface.Execute(format, ctx)
}

func TestTemplateRenderOptionsDownloaderMultipartAndFallback(t *testing.T) {
	engine := &renderOptionsRecordingEngine{EngineInterface: template.NewEngine()}
	d := NewDownloader(nil, afero.NewMemMapFs(), &Config{ActorFirstNameOrder: true}, engine)
	movie := &models.Movie{ID: "PART-001", Actresses: []models.Actress{{FirstName: "Yui", LastName: "Hatano"}}}
	ctx := d.buildTemplateContext(movie, &MultipartInfo{IsMultiPart: true, PartNumber: 2, PartSuffix: "-B"})
	got, err := engine.Execute("<ID>-<PART:02><PARTSUFFIX>-<MULTIPART>-<ACTORS>", ctx)
	require.NoError(t, err)
	require.Equal(t, "PART-001-02-B-true-Yui Hatano", got)
	require.Zero(t, ctx.Index)

	require.Empty(t, d.generateActressFilename(movie, "Portrait", ""))
	require.Len(t, engine.contexts, 1, "an empty portrait format never invokes the engine")
	engine.err = errors.New("render failed")
	require.Equal(t, "Bad-Name.jpg", d.generateActressFilename(movie, "Bad/Name", "<ACTORS>"))
	require.Len(t, engine.contexts, 2)
	require.False(t, engine.contexts[1].IsMultiPart, "portrait context does not inherit media multipart state")
	require.Zero(t, engine.contexts[1].PartNumber)
}
