package downloader

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/assetidentity"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/imageutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func posterBranchServer() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		img := image.NewRGBA(image.Rect(0, 0, 600, 400))
		for y := 0; y < 400; y++ {
			for x := 0; x < 600; x++ {
				img.Set(x, y, color.RGBA{R: 40, G: 80, B: 120, A: 255})
			}
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_ = jpeg.Encode(w, img, &jpeg.Options{Quality: 90})
	}))
}

func posterBranchDownloader(client *http.Client, fs afero.Fs) *Downloader {
	return NewDownloader(client, fs, &Config{
		DownloadPoster: true,
		MediaFormatConfig: organizer.MediaFormatConfig{
			PosterFormat: "<ID>-poster.jpg",
		},
	}, nil)
}

func TestDownloadPoster_CroppedFilesystemBranches(t *testing.T) {
	server := posterBranchServer()
	defer server.Close()
	movie := &models.Movie{ID: "POSTER-001", Poster: models.PosterState{CoverURL: server.URL + "/cover.jpg", ShouldCropPoster: true}}

	t.Run("existing without overwrite", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		path := nativePath("/output/POSTER-001-poster.jpg")
		require.NoError(t, afero.WriteFile(fs, path, []byte("existing"), 0644))
		result, err := posterBranchDownloader(server.Client(), fs).downloadPoster(context.Background(), movie, "/output", nil)
		require.NoError(t, err)
		assert.False(t, result.Downloaded)
		assert.Equal(t, path, result.LocalPath)
	})

	t.Run("stat failure", func(t *testing.T) {
		base := afero.NewMemMapFs()
		statErr := errors.New("poster stat failed")
		fs := newStatErrorFS(base, nativePath("/output/POSTER-001-poster.jpg"), statErr)
		result, err := posterBranchDownloader(server.Client(), fs).downloadPoster(context.Background(), movie, "/output", nil, true)
		require.Error(t, err)
		assert.ErrorIs(t, err, statErr)
		assert.False(t, result.Downloaded)
	})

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
	var source bytes.Buffer
	require.NoError(t, jpeg.Encode(&source, img, &jpeg.Options{Quality: 95}))
	return source.Bytes()
}

func serveTwoToneSource(t *testing.T) *httptest.Server {
	t.Helper()
	server, _ := identityServer(t, twoToneSourceBytes(t))
	return server
}

func newGeometryDownloader(fs afero.Fs) *Downloader {
	return NewDownloader(http.DefaultClient, fs, &Config{
		DownloadPoster:  true,
		MaxPosterHeight: 0,
		MediaFormatConfig: organizer.MediaFormatConfig{
			PosterFormat: "<ID>-poster.jpg",
		},
	}, nil)
}

func decodeResultPoster(t *testing.T, fs afero.Fs, path string) (image.Image, int, int) {
	t.Helper()
	f, err := fs.Open(path)
	require.NoError(t, err)
	defer f.Close()
	img, err := jpeg.Decode(f)
	require.NoError(t, err, "poster at %s must decode as jpeg", path)
	return img, img.Bounds().Dx(), img.Bounds().Dy()
}

func sampleLuma(img image.Image, fx, fy float64) float64 {
	b := img.Bounds()
	x := b.Min.X + int(fx*float64(b.Dx()))
	y := b.Min.Y + int(fy*float64(b.Dy()))
	r, g, bl, _ := img.At(x, y).RGBA()
	return 0.299*float64(r>>8) + 0.587*float64(g>>8) + 0.114*float64(bl>>8)
}

func geometryMovie(url string, bounds *models.CropBounds, autoCrop bool) *models.Movie {
	m := &models.Movie{ID: "IPX-535", ContentID: "ipx00535", Title: "Crop"}
	m.Poster.PosterURL = url
	m.Poster.ShouldCropPoster = autoCrop
	if bounds != nil {
		m.Poster.PosterCropBounds = bounds
		m.Poster.PosterCropSourceFull = true
	}
	return m
}

var errTestRenameFail = errors.New("rename blocked")

func TestDownloadPoster_GeometryCropFailureFallsToAutoCropError(t *testing.T) {
	destDir := t.TempDir()
	srv := serveTwoToneSource(t)
	resp, err := http.Get(srv.URL)
	require.NoError(t, err)
	full, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	_ = resp.Body.Close()
	trunc := full[:len(full)/3]
	var hits atomic.Int32
	ts2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(trunc)
	}))
	t.Cleanup(ts2.Close)

	fs := afero.NewMemMapFs()
	movie := geometryMovie(ts2.URL+"/cover.jpg", &models.CropBounds{
		X: 0, Y: 0, Width: 0.4, Height: 1.0, SourceAspect: 1000.0 / 600.0, SourceFingerprint: assetidentity.FromBytes(trunc).Fingerprint,
	}, true)
	result, err := newGeometryDownloader(fs).downloadPoster(context.Background(), movie, destDir, nil)
	assert.Error(t, err, "broken source fails exactly like the pre-change auto-crop path")
	require.False(t, result.Downloaded)
	assert.Equal(t, int32(1), hits.Load())
}

func TestDownloadPoster_DegenerateRectFallsBack(t *testing.T) {
	destDir := t.TempDir()
	server := serveTwoToneSource(t)
	fs := afero.NewMemMapFs()
	movie := geometryMovie(server.URL+"/cover.jpg", &models.CropBounds{
		X: 0.5, Y: 0.5, Width: 0.0001, Height: 0.0001, SourceAspect: 1000.0 / 600.0, SourceFingerprint: assetidentity.FromBytes(twoToneSourceBytes(t)).Fingerprint,
	}, true)

	result, err := newGeometryDownloader(fs).downloadPoster(context.Background(), movie, destDir, nil)
	require.NoError(t, err)
	require.True(t, result.Downloaded)
	img, w, _ := decodeResultPoster(t, fs, result.LocalPath)
	assert.InDelta(t, 472, w, 3, "degenerate geometry must fall back to auto-crop")
	assert.Greater(t, sampleLuma(img, 0.5, 0.5), 215.0)
}

func TestDownloadPoster_PromoteFailureIsCleanError(t *testing.T) {
	destDir := t.TempDir()
	base := afero.NewMemMapFs()
	fs := &hookFS{
		Fs: base,
		rename: func(src, dst string) error {
			if strings.HasSuffix(dst, "-poster.jpg") {
				return errTestRenameFail
			}
			return base.Rename(src, dst)
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte("definitely not jpeg"))
	}))
	t.Cleanup(srv.Close)
	movie := geometryMovie(srv.URL+"/poster.jpg", &models.CropBounds{
		X: 0, Y: 0, Width: 0.4, Height: 1, SourceAspect: 1000.0 / 600.0, SourceFingerprint: assetidentity.FromBytes([]byte("definitely not jpeg")).Fingerprint,
	}, false)

	result, err := newGeometryDownloader(fs).downloadPoster(context.Background(), movie, destDir, nil)
	require.Error(t, err)
	assert.False(t, result.Downloaded)
	assert.Empty(t, result.LocalPath, "removed temp path must never leak into the result")
	assert.Zero(t, result.Size)
}

func p4JPEG(c color.RGBA) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 1000, 600))
	draw.Draw(img, img.Bounds(), &image.Uniform{C: c}, image.Point{}, draw.Src)
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90})
	return buf.Bytes()
}

func identityServer(t *testing.T, source []byte) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	hits := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(source)
	}))
	t.Cleanup(server.Close)
	return server, hits
}

func newIdentityReadFS(base afero.Fs, openErr, readErr error, afterRead func(string) error) *hookFS {
	return &hookFS{
		Fs: base,
		open: func(name string) (afero.File, error) {
			if strings.HasSuffix(name, ".full.tmp") {
				if openErr != nil {
					return nil, openErr
				}
				file, err := base.Open(name)
				if err != nil {
					return nil, err
				}
				return &hookFile{
					File: file,
					read: func(p []byte) (int, error) {
						if readErr != nil {
							return 0, readErr
						}
						return file.Read(p)
					},
					close: func() error {
						err := file.Close()
						if err == nil && afterRead != nil {
							return afterRead(file.Name())
						}
						return err
					},
				}, nil
			}
			return base.Open(name)
		},
	}
}

func requireIdentityRefusal(t *testing.T, result *DownloadResult, err error, reason PosterRecropReason, bounds *models.CropBounds) {
	t.Helper()
	require.ErrorIs(t, err, ErrPosterRecropRequired)
	require.ErrorIs(t, result.Error, ErrPosterRecropRequired)
	var refusal *PosterRecropRequiredError
	require.ErrorAs(t, fmt.Errorf("apply poster: %w", err), &refusal)
	require.Equal(t, reason, refusal.Reason)
	require.Equal(t, *bounds, refusal.Bounds)
	require.False(t, result.Downloaded)
	require.False(t, result.Replaced)
	require.Empty(t, result.LocalPath)
	require.Zero(t, result.Size)
}

func TestDownloadPoster_RecropAggregation(t *testing.T) {
	source := twoToneSourceBytes(t)
	server, _ := identityServer(t, source)
	root := t.TempDir()
	fs := afero.NewMemMapFs()
	movie := geometryMovie(server.URL+"/poster.jpg", &models.CropBounds{Width: .4, Height: 1}, true)
	movie.Poster.CoverURL = server.URL + "/cover.jpg"
	d := newGeometryDownloader(fs)
	d.config.DownloadCover = true
	d.config.FanartFormat = "<ID>-fanart.jpg"
	outcome, err := d.Download(context.Background(), DownloadCmd{Movie: movie, DestDir: root})
	require.ErrorIs(t, err, ErrPosterRecropRequired)
	require.NotNil(t, outcome)
	coverPath := filepath.Join(root, "IPX-535-fanart.jpg")
	require.Equal(t, []string{coverPath}, outcome.CreatedPaths)
	require.Equal(t, []string{coverPath}, outcome.DownloadedPaths)
	var cover, poster *DownloadResult
	for _, result := range outcome.Results {
		switch result.Type {
		case MediaTypeCover:
			cover = &result
		case MediaTypePoster:
			poster = &result
		}
	}
	require.NotNil(t, cover)
	require.True(t, cover.Downloaded)
	require.NotNil(t, poster)
	requireIdentityRefusal(t, poster, err, SourceFingerprintMissing, movie.Poster.PosterCropBounds)
	got, err := afero.ReadFile(fs, coverPath)
	require.NoError(t, err)
	require.Equal(t, source, got)
}

func TestDownloadPoster_ManualCropIdentity(t *testing.T) {
	a := p4JPEG(color.RGBA{R: 20, A: 255})
	b := p4JPEG(color.RGBA{G: 220, A: 255})
	fingerprint := assetidentity.FromBytes(a).Fingerprint
	cause := errors.New("source measurement unavailable")
	for _, tc := range []struct {
		name, fingerprint string
		source            []byte
		reason            PosterRecropReason
		openErr, readErr  error
	}{
		{name: "missing", source: a, reason: SourceFingerprintMissing},
		{name: "malformed length", fingerprint: "abc", source: a, reason: SourceFingerprintInvalid},
		{name: "malformed hex", fingerprint: strings.Repeat("g", 64), source: a, reason: SourceFingerprintInvalid},
		{name: "matching", fingerprint: fingerprint, source: a},
		{name: "uppercase", fingerprint: strings.ToUpper(fingerprint), source: a},
		{name: "mismatch", fingerprint: fingerprint, source: b, reason: SourceFingerprintMismatch},
		{name: "unmeasurable open", fingerprint: fingerprint, source: a, reason: SourceIdentityUnavailable, openErr: cause},
		{name: "unmeasurable read", fingerprint: fingerprint, source: a, reason: SourceIdentityUnavailable, readErr: cause},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			base := afero.NewMemMapFs()
			fs := newIdentityReadFS(base, tc.openErr, tc.readErr, nil)
			server, hits := identityServer(t, tc.source)
			bounds := &models.CropBounds{Width: .4, Height: 1, SourceAspect: 1000.0 / 600, SourceFingerprint: tc.fingerprint}
			movie := geometryMovie(server.URL+"/source.jpg", bounds, true)
			before := movie.Clone()
			var logs bytes.Buffer
			restore := logging.SetOutput(&logs)
			defer restore()
			result, err := newGeometryDownloader(fs).downloadPoster(context.Background(), movie, root, nil)
			require.Equal(t, before, movie, "downloader must never mutate review intent")
			if tc.reason == "" {
				require.NoError(t, err)
				require.True(t, result.Downloaded)
				img, width, height := decodeResultPoster(t, base, result.LocalPath)
				require.Equal(t, 400, width)
				require.Equal(t, 600, height)
				require.Less(t, sampleLuma(img, .5, .5), 40.0)
			} else {
				requireIdentityRefusal(t, result, err, tc.reason, bounds)
				require.Contains(t, logs.String(), "code="+PosterRecropRequiredCode)
				require.Contains(t, logs.String(), "reason="+string(tc.reason))
				_, statErr := base.Stat(filepath.Join(root, "IPX-535-poster.jpg"))
				require.ErrorIs(t, statErr, os.ErrNotExist)
				entries, _ := afero.ReadDir(base, root)
				require.Empty(t, entries)
				if tc.reason == SourceIdentityUnavailable {
					require.ErrorIs(t, fmt.Errorf("workflow: %w", err), cause)
					require.Contains(t, err.Error(), cause.Error())
				}
			}
			if tc.reason == SourceFingerprintMissing || tc.reason == SourceFingerprintInvalid {
				require.Zero(t, hits.Load())
			} else {
				require.Equal(t, int32(1), hits.Load())
			}
		})
	}
}

func TestDownloadPoster_BoundedVerification(t *testing.T) {
	prev := maxPosterVerifyBytes
	maxPosterVerifyBytes = 64
	t.Cleanup(func() { maxPosterVerifyBytes = prev })
	a := p4JPEG(color.RGBA{R: 20, A: 255})
	server, hits := identityServer(t, a)
	fs := afero.NewMemMapFs()
	bounds := &models.CropBounds{Width: .4, Height: 1, SourceAspect: 1000.0 / 600, SourceFingerprint: assetidentity.FromBytes(a).Fingerprint}
	result, err := newGeometryDownloader(fs).downloadPoster(context.Background(), geometryMovie(server.URL, bounds, false), t.TempDir(), nil)
	requireIdentityRefusal(t, result, err, SourceIdentityUnavailable, bounds)
	require.Equal(t, int32(1), hits.Load())
}

func w68WriteJPEG(t *testing.T, fs afero.Fs, path string, width, height int, col color.Color) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, col)
		}
	}
	f, err := fs.Create(path)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	require.NoError(t, jpeg.Encode(f, img, &jpeg.Options{Quality: 95}))
}

func TestCropProducerW68_PreCloseFstatSurvivesPostCloseSubstitution(t *testing.T) {
	for _, mode := range []string{"legacy", "center", "fit"} {
		t.Run(mode, func(t *testing.T) {
			fs := afero.NewOsFs()
			dir := t.TempDir()
			cover := filepath.Join(dir, "cover.jpg")
			poster := filepath.Join(dir, "poster.jpg")
			w68WriteJPEG(t, fs, cover, 1000, 600, color.White)

			plant := []byte("w68 post-close substitute — foreign bytes")
			var mu sync.Mutex
			swapped := false
			swapFs := &hookLstaterFS{
				hookFS: hookFS{Fs: fs},
				lstat: func(name string) (os.FileInfo, bool, error) {
					mu.Lock()
					if !swapped && filepath.Clean(name) == filepath.Clean(poster) {
						swapped = true
						_ = fs.Rename(name, name+".hidden")
						_ = afero.WriteFile(fs, name, plant, 0o644)
					}
					mu.Unlock()
					if ls, ok := fs.(afero.Lstater); ok {
						return ls.LstatIfPossible(name)
					}
					info, err := fs.Stat(name)
					return info, false, err
				},
			}

			cropInfo, err := imageutil.RenderPosterFromCover(swapFs, cover, poster, 0, mode)
			require.NoError(t, err)
			require.NotNil(t, cropInfo)
			require.False(t, swapped, "the crop producer captured the identity from the open handle — no post-close lookup ran")

			producer := installedIdentityFromFileInfo(cropInfo)
			require.True(t, producer.known)
			if runtime.GOOS == "windows" {
				require.False(t, producer.hasDevIno, "windows OsFs Sys() is *Win32FileAttributeData — no dev/inode; the size+mtime fallback binds instead")
			} else {
				require.True(t, producer.hasDevIno, "OsFs carries kernel identity through the open handle")
			}

			prov, bindErr := bindCandidateProvenance(swapFs, poster, producer)
			require.ErrorIs(t, bindErr, errStagedInputSubstituted)
			require.False(t, prov.identity.known, "nothing verifiable is handed down on the refusal")
			require.Nil(t, prov.handle, "the refusal fires BEFORE any handle is opened")
			got, rerr := os.ReadFile(poster)
			require.NoError(t, rerr)
			require.Equal(t, plant, got, "the substitute is preserved byte-intact for manual cleanup")

		})
	}
}

func TestDownloadW68_PublishCompletedWithIdentityFilesProducerRecord(t *testing.T) {
	payload := []byte("w68-poster-bytes")
	server := w41MediaServer(t, payload)

	base := afero.NewMemMapFs()
	dest := "/output/W68-ID/poster.jpg"
	d := NewDownloader(server.Client(), base, &Config{}, nil)

	prev := publishStagedBoundFn
	publishStagedBoundFn = func(p fsutil.StagedPublish) (os.FileInfo, error) {
		stagedBytes, rerr := afero.ReadFile(p.FS, p.Staged)
		require.NoError(t, rerr, "the staged copy holds the downloaded bytes at publish time")
		require.NoError(t, afero.WriteFile(p.FS, p.Dest, stagedBytes, 0o644),
			"the completed publish lands the staged bytes at dest")
		_ = p.FS.Remove(p.Staged)
		if p.Handle != nil {
			_ = p.Handle.Close()
		}
		info, lerr := p.FS.Stat(p.Dest)
		require.NoError(t, lerr)
		return w64FrozenFileInfo{FileInfo: info, size: info.Size(), modTime: info.ModTime()},
			fmt.Errorf("staged times for %s never applied — no fd-scoped times primitive on this platform and the name-based fallback is refused; the destination carries the published bytes: %w", p.Dest, fsutil.ErrPublishCompleted)
	}
	t.Cleanup(func() { publishStagedBoundFn = prev })

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	defer restoreLog()

	result, err := d.download(context.Background(), server.URL+"/poster.jpg", dest, MediaTypePoster, true)
	require.NoError(t, err, "the completed-with-identity publish is a success, not a failure")
	require.True(t, result.Downloaded, "the verified completed publish is recorded as a completed download")
	require.NoError(t, result.Error)
	require.False(t, result.Replaced, "create-path completed publish keeps replaced=false → dest enters CreatedPaths")
	require.True(t, result.producerIdentity.known, "the verified published identity rides the result")
	require.Equal(t, int64(len(payload)), result.producerIdentity.size)
	require.True(t, destStillHoldsInstalledObject(base, dest, result.producerIdentity),
		"the record names the landed destination object")
	require.Equal(t, payload, mustReadDownloaderW7(t, base, dest))
	require.Contains(t, logs.String(), "left in place", "the possibly-foreign staged name is warn-logged for manual cleanup")
}

func TestInstallOverwritingW68_ReplaceCompletedWithIdentityConverges(t *testing.T) {
	fs := afero.NewMemMapFs()
	old := []byte("old bytes on disk")
	staged, dest := w25InstallFixture(t, fs, old)

	prev := publishStagedBoundFn
	publishStagedBoundFn = func(p fsutil.StagedPublish) (os.FileInfo, error) {
		stagedBytes, rerr := afero.ReadFile(p.FS, p.Staged)
		require.NoError(t, rerr, "the staged copy holds the new bytes at publish time")
		require.NoError(t, afero.WriteFile(p.FS, p.Dest, stagedBytes, 0o644),
			"the completed publish lands the staged bytes at dest")
		_ = p.FS.Remove(p.Staged)
		if p.Handle != nil {
			_ = p.Handle.Close()
		}
		info, lerr := lstatBackupCandidate(p.FS, p.Dest)
		require.NoError(t, lerr)
		return w64FrozenFileInfo{FileInfo: info, size: info.Size(), modTime: info.ModTime()},
			fmt.Errorf("staged times for %s never applied — no fd-scoped times primitive on this platform and the name-based fallback is refused; the destination carries the published bytes: %w", p.Dest, fsutil.ErrPublishCompleted)
	}
	t.Cleanup(func() { publishStagedBoundFn = prev })

	fh, err := fs.Open(staged)
	require.NoError(t, err)
	stagedInfo, serr := fh.Stat()
	require.NoError(t, serr)
	prov := stagedInstallProvenance{identity: installedIdentityFromFileInfo(stagedInfo), handle: fh}

	recorder := &armedTestLedger{}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())

	var installedID installedDestIdentity
	skipped, replaced, err := d.installOverwritingIdentity(context.Background(), staged, dest,
		downloadLedger{opID: "w68-replace-completed", recorder: recorder}, &installedID, prov)
	require.NoError(t, err, "the completed-with-identity publish is a success, not a failure")
	require.False(t, skipped)
	require.True(t, replaced, "the pre-existing dest was replaced")
	require.True(t, installedID.known, "the verified published identity rides the result")
	require.Equal(t, int64(len("new bytes from cdn")), installedID.size)
	require.True(t, destStillHoldsInstalledObject(fs, dest, installedID),
		"the record names the landed destination object")
	require.Equal(t, "new bytes from cdn", string(mustReadDownloaderW7(t, fs, dest)))
	require.Len(t, recorder.get(), 1, "the confirmed install leaves the journaled backup armed for sweep/revert arbitration")
}

func TestPR260ActressImageFilenameMatchesRenderedNFOCredit(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "image/jpeg")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("actress image payload"))
	}))
	defer server.Close()

	canonical := models.Actress{ID: 7, FirstName: "Momo", LastName: "Sakura", JapaneseName: "さくらもも", ThumbURL: server.URL + "/canonical.jpg", Verified: true, Origin: "user"}
	tests := []struct {
		name           string
		credited       bool
		firstNameOrder bool
		japanese       bool
		credit         models.MovieCredit
		wantName       string
	}{
		{name: "credited name", credited: true, firstNameOrder: true, credit: models.MovieCredit{CreditedName: "Stage Alias"}, wantName: "Stage Alias"},
		{name: "canonical first name order", firstNameOrder: true, credit: models.MovieCredit{CreditedName: "Stage Alias"}, wantName: "Momo Sakura"},
		{name: "canonical last name order", credit: models.MovieCredit{CreditedName: "Stage Alias"}, wantName: "Sakura Momo"},
		{name: "override wins", credited: false, firstNameOrder: true, credit: models.MovieCredit{CreditedName: "Stage Alias", UserOverride: true, OverrideName: "Director Pick"}, wantName: "Director Pick"},
		{name: "force canonical", credited: true, firstNameOrder: true, credit: models.MovieCredit{CreditedName: "Stage Alias", DisplayForceCanonical: true}, wantName: "Momo Sakura"},
		{name: "Japanese canonical", credited: false, firstNameOrder: true, japanese: true, credit: models.MovieCredit{CreditedName: "Stage Alias"}, wantName: "さくらもも"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mu.Lock()
			requests = nil
			mu.Unlock()
			credit := tt.credit
			credit.ActressID = canonical.ID
			credit.Actress = &canonical
			credit.ReportedThumbURL = server.URL + "/reported-must-not-be-used.jpg"
			movie := &models.Movie{ContentID: "image-parity", ID: "IMAGE-PARITY", Title: "Parity", Actresses: []models.Actress{canonical}, Credits: []models.MovieCredit{credit}}
			dir := t.TempDir()
			cfg := &Config{
				ActorJapaneseNames: tt.japanese, ActorFirstNameOrder: tt.firstNameOrder, UseCreditedName: tt.credited,
				UserAgent: "test", DownloadActress: true,
				MediaFormatConfig: organizer.MediaFormatConfig{ActressFolder: ".actors", ActressFormat: "<ACTORNAME>.jpg"},
			}
			d := NewDownloader(http.DefaultClient, afero.NewOsFs(), cfg, nil)
			results, err := d.downloadActressImages(context.Background(), movie, dir)
			require.NoError(t, err)
			require.Len(t, results, 1)
			require.True(t, results[0].Downloaded)
			require.Equal(t, tt.wantName+".jpg", filepath.Base(results[0].LocalPath))
			require.FileExists(t, results[0].LocalPath)
			mu.Lock()
			require.Equal(t, []string{"/canonical.jpg"}, append([]string(nil), requests...))
			mu.Unlock()

			gen := nfo.NewGenerator(afero.NewOsFs(), &nfo.Config{FilenameTemplate: "movie.nfo", FirstNameOrder: tt.firstNameOrder, ActressLanguageJA: tt.japanese, UseCreditedName: tt.credited})
			require.NoError(t, gen.Generate(context.Background(), movie, dir, "", "", nil))
			xml, err := os.ReadFile(filepath.Join(dir, "movie.nfo"))
			require.NoError(t, err)
			require.Contains(t, string(xml), fmt.Sprintf("<name>%s</name>", tt.wantName))
		})
	}
}

func TestPR260ActressImageCreditEligibilityAndLegacyFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("image")) }))
	defer server.Close()
	verified := models.Actress{ID: 1, FirstName: "Visible", LastName: "Person", ThumbURL: server.URL + "/visible.jpg", Verified: true}
	candidate := models.Actress{ID: 2, FirstName: "Hidden", LastName: "Candidate", ThumbURL: server.URL + "/candidate.jpg", Verified: false, AmbiguityQuarantined: true}

	tests := []struct {
		name      string
		movie     *models.Movie
		wantFiles []string
		wantNFO   []string
		denyNFO   []string
	}{
		{name: "suppressed and quarantined excluded", movie: &models.Movie{ID: "EXCLUDED", Actresses: []models.Actress{verified, candidate}, Credits: []models.MovieCredit{{ActressID: verified.ID, Actress: &verified, Suppressed: true}, {ActressID: candidate.ID, Actress: &candidate}}}, denyNFO: []string{"Visible Person", "Hidden Candidate"}},
		{name: "present unresolved credits do not fall back", movie: &models.Movie{ID: "UNRESOLVED", Actresses: []models.Actress{verified}, Credits: []models.MovieCredit{{ActressID: candidate.ID, Actress: &candidate, CreditedName: "Reported Candidate"}}}, denyNFO: []string{"Visible Person", "Reported Candidate"}},
		{name: "blank verified credit is skipped", movie: &models.Movie{ID: "BLANK-CREDIT", Credits: []models.MovieCredit{{Actress: &models.Actress{ID: 3, ThumbURL: server.URL + "/blank.jpg", Verified: true}}}}},
		{name: "blank legacy actress is skipped", movie: &models.Movie{ID: "BLANK-LEGACY", Actresses: []models.Actress{{ID: 4, ThumbURL: server.URL + "/blank-legacy.jpg", Verified: true}}, Credits: nil}},
		{name: "legacy actresses fall back", movie: &models.Movie{ID: "LEGACY", Actresses: []models.Actress{verified}, Credits: nil}, wantFiles: []string{"Visible Person.jpg"}, wantNFO: []string{"Visible Person"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			d := NewDownloader(http.DefaultClient, afero.NewOsFs(), &Config{ActorFirstNameOrder: true, UnknownActressMode: models.UnknownActressModeSkip, DownloadActress: true, MediaFormatConfig: organizer.MediaFormatConfig{ActressFolder: ".actors", ActressFormat: "<ACTORNAME>.jpg"}}, nil)
			results, err := d.downloadActressImages(context.Background(), tt.movie, dir)
			require.NoError(t, err)
			got := make([]string, 0, len(results))
			for _, result := range results {
				got = append(got, filepath.Base(result.LocalPath))
			}
			require.ElementsMatch(t, tt.wantFiles, got)

			gen := nfo.NewGenerator(afero.NewOsFs(), &nfo.Config{FilenameTemplate: "movie.nfo", FirstNameOrder: true})
			require.NoError(t, gen.Generate(context.Background(), tt.movie, dir, "", "", nil))
			xml, err := os.ReadFile(filepath.Join(dir, "movie.nfo"))
			require.NoError(t, err)
			for _, name := range tt.wantNFO {
				require.Contains(t, string(xml), "<name>"+name+"</name>")
			}
			for _, name := range tt.denyNFO {
				require.False(t, strings.Contains(string(xml), "<name>"+name+"</name>"))
			}
		})
	}
}
