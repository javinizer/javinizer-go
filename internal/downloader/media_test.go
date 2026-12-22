package downloader

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/assetidentity"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateMediaFile(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/ok.jpg", encodeTestJPEG(t, 100, 100), 0o644))
	require.NoError(t, afero.WriteFile(fs, "/bad.jpg", []byte("<!DOCTYPE html><html></html>"), 0o644))

	assert.NoError(t, ValidateMediaFile(fs, "/ok.jpg", "image/jpeg", "ok.jpg"))
	assert.Error(t, ValidateMediaFile(fs, "/bad.jpg", "image/jpeg", "bad.jpg"))
}

func TestDownloadPoster_FallsBackToCoverWhenPosterURLFails(t *testing.T) {
	payload := encodeTestJPEG(t, 600, 400)

	t.Run("direct poster 403 falls back to cover and crops", func(t *testing.T) {
		var posterHits, coverHits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/poster.jpg" {
				posterHits.Add(1)
				w.WriteHeader(http.StatusForbidden)
				return
			}
			coverHits.Add(1)
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(payload)
		}))
		defer server.Close()

		fs := afero.NewMemMapFs()
		d := NewDownloader(server.Client(), fs, &Config{
			DownloadPoster:    true,
			MediaFormatConfig: organizer.MediaFormatConfig{PosterFormat: "<ID>-poster.jpg"},
		}, nil)
		movie := &models.Movie{
			ID: "FB-DIRECT",
			Poster: models.PosterState{
				PosterURL: server.URL + "/poster.jpg",
				CoverURL:  server.URL + "/cover.jpg",
			},
		}

		res, err := d.downloadPoster(context.Background(), movie, "/output", nil)
		require.NoError(t, err)
		assert.True(t, res.Downloaded)
		assert.Equal(t, int32(1), posterHits.Load())
		assert.Equal(t, int32(1), coverHits.Load())
	})

	t.Run("auto-cropped poster 404 falls back to cover under same reservation", func(t *testing.T) {
		var posterHits, coverHits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/poster.jpg" {
				posterHits.Add(1)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			coverHits.Add(1)
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(payload)
		}))
		defer server.Close()

		fs := afero.NewMemMapFs()
		d := NewDownloader(server.Client(), fs, &Config{
			DownloadPoster:    true,
			MediaFormatConfig: organizer.MediaFormatConfig{PosterFormat: "<ID>-poster.jpg"},
		}, nil)
		movie := &models.Movie{
			ID: "FB-CROP",
			Poster: models.PosterState{
				PosterURL:        server.URL + "/poster.jpg",
				CoverURL:         server.URL + "/cover.jpg",
				ShouldCropPoster: true,
			},
		}

		res, err := d.downloadPoster(context.Background(), movie, "/output", nil)
		require.NoError(t, err)
		assert.True(t, res.Downloaded)
		assert.Equal(t, int32(1), posterHits.Load())
		assert.Equal(t, int32(1), coverHits.Load())
	})

	t.Run("manual crop does not silently fall back to cover", func(t *testing.T) {
		var posterHits, coverHits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/poster.jpg" {
				posterHits.Add(1)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			coverHits.Add(1)
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(payload)
		}))
		defer server.Close()

		fs := afero.NewMemMapFs()
		d := NewDownloader(server.Client(), fs, &Config{
			DownloadPoster:    true,
			MediaFormatConfig: organizer.MediaFormatConfig{PosterFormat: "<ID>-poster.jpg"},
		}, nil)
		movie := &models.Movie{
			ID: "FB-MANUAL",
			Poster: models.PosterState{
				PosterURL:            server.URL + "/poster.jpg",
				CoverURL:             server.URL + "/cover.jpg",
				PosterCropSourceFull: true,
				PosterCropBounds: &models.CropBounds{
					X: 0, Y: 0, Width: 0.4, Height: 1.0, SourceAspect: 1.5, SourceFingerprint: strings.Repeat("a", 64),
				},
			},
		}

		_, err := d.downloadPoster(context.Background(), movie, "/output", nil)
		require.Error(t, err)
		assert.Equal(t, int32(1), posterHits.Load())
		assert.Equal(t, int32(0), coverHits.Load())
	})
}

func TestDownloadPoster_NoURLs(t *testing.T) {
	memFS := afero.NewMemMapFs()
	cfg := &Config{DownloadPoster: true}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("should not make HTTP request when no URLs available")
	}))
	defer srv.Close()

	downloader := NewDownloader(srv.Client(), memFS, cfg, nil)
	movie := &models.Movie{
		ID:     "TEST-002",
		Poster: models.PosterState{CoverURL: "", PosterURL: ""},
	}
	result, err := downloader.downloadPoster(context.Background(), movie, "/output", nil)
	require.NoError(t, err)
	assert.Equal(t, MediaTypePoster, result.Type)
	assert.False(t, result.Downloaded)
}

func TestDownloadExtrafanart_ContextCancellation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("img"))
	}))
	defer srv.Close()

	memFS := afero.NewMemMapFs()
	cfg := &Config{MediaFormatConfig: organizer.MediaFormatConfig{ScreenshotFolder: "extrafanart", ScreenshotFormat: ""}}
	downloader := NewDownloader(srv.Client(), memFS, cfg, nil)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	movie := &models.Movie{
		ID:          "TEST-032",
		Screenshots: []string{srv.URL + "/s1.jpg", srv.URL + "/s2.jpg"},
	}
	results, err := downloader.downloadExtrafanart(ctx, movie, "/output", nil, true)
	if len(results) == 0 {
		assert.Error(t, err)
	}
}

func TestDownloadActressImages_ContextCancellation(t *testing.T) {
	memFS := afero.NewMemMapFs()
	cfg := &Config{DownloadActress: true, MediaFormatConfig: organizer.MediaFormatConfig{ActressFolder: "actress"}}
	downloader := NewDownloader(http.DefaultClient, memFS, cfg, nil)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	movie := &models.Movie{
		ID: "TEST-042",
		Actresses: []models.Actress{
			{JapaneseName: "女優A", ThumbURL: "http://example.com/a.jpg"},
		},
	}
	results, err := downloader.downloadActressImages(ctx, movie, "/output")
	_ = results
	if err != nil {
		assert.ErrorIs(t, err, context.Canceled)
	}
}

var _ = fmt.Sprintf
var _ = io.Discard

func TestMediaPathResolverSanitizedFallbackNames(t *testing.T) {
	for _, tc := range []struct {
		name, id, wantID string
	}{
		{"sanitized ID", " SAMPLE/001? ", "SAMPLE-001"},
		{"unknown ID", " . *?\x00 ", "unknown"},
		{"empty ID", "", "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			movie := &models.Movie{ID: tc.id, TrailerURL: "https://media.invalid/trailer.webm"}
			ctx := template.NewContextFromMovie(movie)
			format := " . *?\x00 "
			resolver := NewMediaPathResolver(organizer.MediaFormatConfig{
				PosterFormat: format, FanartFormat: format, TrailerFormat: format,
			}, nil)
			for _, folder := range []string{"", filepath.Join("library", "movie")} {
				require.Equal(t, filepath.Join(folder, tc.wantID+"-poster.jpg"), resolver.ResolvePosterPath(movie, nil, true, ctx, folder))
				require.Equal(t, filepath.Join(folder, tc.wantID+"-fanart.jpg"), resolver.ResolveFanartPath(movie, nil, true, ctx, folder))
				require.Equal(t, filepath.Join(folder, tc.wantID+"-trailer.webm"), resolver.ResolveTrailerPath(movie, true, ctx, folder))
			}
			require.Equal(t, tc.id, ctx.ID, "fallback naming must not rewrite the input context")
		})
	}
}

func TestMediaPathResolverScreenshotSanitizedFallbackNames(t *testing.T) {
	for _, tc := range []struct {
		name    string
		padding int
		want    []string
	}{
		{"padded", 3, []string{"fanart001.jpg", "fanart002.jpg", "fanart003.jpg"}},
		{"unpadded", 0, []string{"fanart1.jpg", "fanart2.jpg", "fanart3.jpg"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			movie := &models.Movie{ID: "SAMPLE-003", Screenshots: []string{"one", "two", "one"}}
			ctx := template.NewContextFromMovie(movie)
			ctx.Index = 42
			resolver := NewMediaPathResolver(organizer.MediaFormatConfig{
				ScreenshotFormat: " . *?\x00 ", ScreenshotPadding: tc.padding,
			}, nil)
			require.Equal(t, tc.want, resolver.ResolveScreenshotNames(movie, true, ctx))
			require.Equal(t, []screenshotDownload{
				{url: "one", filename: tc.want[0]},
				{url: "two", filename: tc.want[1]},
				{url: "one", filename: tc.want[2]},
			}, resolver.planScreenshotDownloads(movie, ctx), "every occurrence must keep its preview filename")
			require.Equal(t, 42, ctx.Index, "per-screenshot indices must not mutate the caller's context")
			require.Empty(t, resolver.ResolveScreenshotNames(movie, false, ctx))
		})
	}
}

func TestMediaPathResolverImageDisabledAndMultiPart(t *testing.T) {
	movie := &models.Movie{ID: "SAMPLE-004"}
	ctx := template.NewContextFromMovie(movie)
	resolver := NewMediaPathResolver(organizer.MediaFormatConfig{
		PosterFormat: "<ID><PARTSUFFIX>-poster.jpg",
		FanartFormat: "<ID><PARTSUFFIX>-fanart.jpg",
	}, nil)

	require.Empty(t, resolver.ResolvePosterPath(movie, nil, false, ctx, "/out"))
	require.Empty(t, resolver.ResolveFanartPath(movie, nil, false, ctx, "/out"))

	files := []models.FileMatchInfo{
		{Path: "/videos/SAMPLE-004-pt2.mp4", PartNumber: 2, PartSuffix: "-pt2", IsMultiPart: true},
	}
	require.Equal(t, filepath.Join("/out", "SAMPLE-004-pt2-poster.jpg"), resolver.ResolvePosterPath(movie, files, true, ctx, "/out"))
	require.Equal(t, filepath.Join("/out", "SAMPLE-004-pt2-fanart.jpg"), resolver.ResolveFanartPath(movie, files, true, ctx, "/out"))
	require.False(t, ctx.IsMultiPart)
	require.Equal(t, 0, ctx.PartNumber)
	require.Empty(t, ctx.PartSuffix)
}

func TestDownloadPosterW66_PromotePreBindSubstitutionRefused(t *testing.T) {
	server := serveTwoToneSource(t)

	base := afero.NewMemMapFs()
	plant := []byte("w66 promote-window foreign substitute — planted post-crop, pre-bind")
	fsW := &w47CropSwapFs{Fs: base, fireOn: 2, plant: plant}
	movie := w42CropMovie("W66-PROMOTE", server.URL+"/cover.jpg")
	dest := w42ResolvePosterDest(NewDownloader(nil, base, w42CropPosterConfig(), nil), movie)
	d := NewDownloader(server.Client(), fsW, w42CropPosterConfig(), nil)

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	defer restoreLog()

	result, err := d.downloadPoster(context.Background(), movie, "/output", nil)
	require.Error(t, err)
	require.ErrorIs(t, err, errStagedInputSubstituted)
	require.ErrorIs(t, result.Error, errStagedInputSubstituted)
	require.False(t, result.Downloaded)
	require.False(t, result.Replaced)
	require.Empty(t, result.LocalPath)

	_, statErr := base.Stat(dest)
	require.ErrorIs(t, statErr, os.ErrNotExist, "the substitute must never reach the destination")

	require.True(t, fsW.swapped, "the pre-bind swap replay fired")
	require.Equal(t, plant, mustReadDownloaderW7(t, base, fsW.candidate),
		"the promote bind's producer-record gate kept the surviving name byte-intact")

	entries, readErr := afero.ReadDir(base, filepath.Dir(dest))
	require.NoError(t, readErr)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	require.ElementsMatch(t, []string{filepath.Base(fsW.candidate), filepath.Base(fsW.candidate) + ".hidden"}, names,
		"full.tmp scratch reaped under its own identity binding; the retained candidate carries the substitute")

	_, w, h := decodeResultPoster(t, base, fsW.candidate+".hidden")
	require.InDelta(t, 472, w, 3)
	require.Equal(t, 600, h)

	require.Contains(t, logs.String(), "no longer names the crop/write-produced object")
	require.Contains(t, logs.String(), "substitute preserved")
}

func TestBindCandidateProvenanceW66_ProducerRecordGate(t *testing.T) {

	t.Run("pre-bind substitute refused on OsFs, substitute preserved", func(t *testing.T) {
		fs := afero.NewOsFs()
		dir := t.TempDir()
		candidate := filepath.Join(dir, "poster.jpg.crop.tmp")
		require.NoError(t, os.WriteFile(candidate, []byte("cropped candidate"), 0o644))
		producer := captureInstalledDestIdentity(fs, candidate)
		require.True(t, producer.known)
		plant := []byte("w66 osfs pre-bind substitute of foreign length")
		require.NoError(t, os.Rename(candidate, candidate+".hidden"))
		require.NoError(t, os.WriteFile(candidate, plant, 0o644))

		prov, err := bindCandidateProvenance(fs, candidate, producer)
		require.ErrorIs(t, err, errStagedInputSubstituted)
		require.False(t, prov.identity.known, "nothing verifiable is handed down on the refusal")
		require.Nil(t, prov.handle, "the refusal fires BEFORE any handle is opened")
		got, rerr := os.ReadFile(candidate)
		require.NoError(t, rerr)
		require.Equal(t, plant, got, "the foreign substitute stays byte-intact for manual cleanup")
	})

	t.Run("pre-bind substitute refused on MemMapFs, substitute preserved", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(fs, "/candidate", []byte("cropped"), 0o644))
		producer := captureInstalledDestIdentity(fs, "/candidate")
		plant := []byte("w66 memfs pre-bind substitute — different length")
		require.NoError(t, fs.Rename("/candidate", "/candidate.hidden"))
		require.NoError(t, afero.WriteFile(fs, "/candidate", plant, 0o644))

		prov, err := bindCandidateProvenance(fs, "/candidate", producer)
		require.ErrorIs(t, err, errStagedInputSubstituted)
		require.False(t, prov.identity.known)
		require.Nil(t, prov.handle)
		got, rerr := afero.ReadFile(fs, "/candidate")
		require.NoError(t, rerr)
		require.Equal(t, plant, got, "the foreign substitute stays byte-intact for manual cleanup")
	})

	t.Run("Lstat wedged — fd fstat diverging from the producer record refuses", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/candidate", []byte("cropped"), 0o644))
		producer := captureInstalledDestIdentity(base, "/candidate")
		require.True(t, producer.known)
		fs := newW57LstatFailFs(newW54SubstFs(base))

		prov, err := bindCandidateProvenance(fs, "/candidate", producer)
		require.ErrorIs(t, err, errStagedInputSubstituted)
		require.False(t, prov.identity.known)
		require.Nil(t, prov.handle, "the diverging fd is closed on the refusal")
	})
}

func w67FallbackMovie(t *testing.T, id, url string) *models.Movie {
	return &models.Movie{ID: id, Poster: models.PosterState{
		PosterURL:            url,
		PosterCropBounds:     &models.CropBounds{X: 0, Y: 0, Width: 0.5, Height: 1, SourceAspect: 0.5, SourceFingerprint: assetidentity.FromBytes(twoToneSourceBytes(t)).Fingerprint},
		PosterCropSourceFull: true,
	}}
}

func TestDownloadPosterW67_FullCandidateSwapBetweenProducerAndBindRefused(t *testing.T) {
	server := serveTwoToneSource(t)
	root := t.TempDir()

	base := afero.NewMemMapFs()
	plant := []byte("w67 foreign substitute — planted post-producer-record, pre-bind")
	var mu sync.Mutex
	var calls int
	var candidate string
	var swapped bool
	var swapErr error
	fsW := &hookLstaterFS{
		hookFS: hookFS{Fs: base},
		lstat: func(name string) (os.FileInfo, bool, error) {
			mu.Lock()
			if !swapped && swapErr == nil && strings.HasSuffix(name, ".full.tmp") {
				calls++
				if calls == 4 {
					candidate = name
					if rerr := base.Rename(name, name+".hidden"); rerr != nil {
						swapErr = rerr
					} else if werr := afero.WriteFile(base, name, plant, 0o600); werr != nil {
						swapErr = werr
					} else {
						swapped = true
					}
				}
			}
			mu.Unlock()
			if ls, ok := base.(afero.Lstater); ok {
				return ls.LstatIfPossible(name)
			}
			info, err := base.Stat(name)
			return info, false, err
		},
	}
	movie := w67FallbackMovie(t, "W67-FULL", server.URL+"/cover.jpg")
	dest := filepath.Join(root, filepath.Base(w42ResolvePosterDest(NewDownloader(nil, base, w42CropPosterConfig(), nil), movie)))
	d := NewDownloader(server.Client(), fsW, w42CropPosterConfig(), nil)

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	defer restoreLog()

	result, err := d.downloadPoster(context.Background(), movie, root, nil, true)
	require.Error(t, err)
	require.ErrorIs(t, err, errStagedInputSubstituted)
	require.ErrorIs(t, result.Error, errStagedInputSubstituted)
	require.False(t, result.Downloaded)
	require.False(t, result.Replaced)
	require.Empty(t, result.LocalPath)

	_, statErr := base.Stat(dest)
	require.ErrorIs(t, statErr, os.ErrNotExist, "the substitute must never reach the destination")

	require.True(t, swapped, "the producer-record→bind swap replay fired")
	require.NoError(t, swapErr)
	require.Equal(t, plant, mustReadDownloaderW7(t, base, candidate),
		"the refusal kept the surviving name byte-intact for manual cleanup")

	entries, readErr := afero.ReadDir(base, filepath.Dir(dest))
	require.NoError(t, readErr)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	require.ElementsMatch(t, []string{filepath.Base(candidate), filepath.Base(candidate) + ".hidden"}, names,
		"the retained candidate keeps the substitute; the crop scratch stayed absent")

	_, w, h := decodeResultPoster(t, base, candidate+".hidden")
	require.Equal(t, 1000, w)
	require.Equal(t, 600, h)

	require.Contains(t, logs.String(), "no longer names the crop/write-produced object")
	require.Contains(t, logs.String(), "substitute preserved")
}

func newW51PromotePublishErrorFs(base afero.Fs, dest string, err error) (*hookFS, *atomic.Bool) {
	var fired atomic.Bool
	return &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			if filepath.Clean(newname) == filepath.Clean(dest) && strings.Contains(oldname, ".crop.tmp") {
				fired.Store(true)
				return err
			}
			return base.Rename(oldname, newname)
		},
	}, &fired
}

func w51PosterMovie(id, url string) *models.Movie {
	return &models.Movie{ID: id, Poster: models.PosterState{PosterURL: url, ShouldCropPoster: true}}
}

func w51PosterConfig() *Config {
	return &Config{
		DownloadPoster: true,
		MediaFormatConfig: organizer.MediaFormatConfig{
			PosterFormat: "<ID>-poster.jpg",
		},
	}
}

func w51PosterDest(t *testing.T, d *Downloader, movie *models.Movie, destDir string) string {
	t.Helper()
	return d.pathResolver.ResolvePosterPath(movie, nil, true, d.buildTemplateContext(movie, nil), destDir)
}

func TestDownloadPosterW51_PromoteCollisionKeepsRacerBytes(t *testing.T) {
	server := covW1BPosterServer()
	defer server.Close()

	base := afero.NewOsFs()
	destDir := t.TempDir()
	racer := []byte("the racer's own destination bytes")
	movie := w51PosterMovie("W51-COLLIDE", server.URL+"/poster.jpg")
	dest := w51PosterDest(t, NewDownloader(nil, base, w51PosterConfig(), nil), movie, destDir)
	var fired atomic.Bool
	var seen atomic.Int32
	fs := &hookFS{
		Fs: base,
		stat: func(name string) (os.FileInfo, error) {
			if filepath.Clean(name) == filepath.Clean(dest) {
				if seen.Add(1) >= 2 && fired.CompareAndSwap(false, true) {
					if err := afero.WriteFile(base, dest, racer, 0o644); err != nil {
						return nil, err
					}
				}
			}
			return base.Stat(name)
		},
	}
	d := NewDownloader(server.Client(), fs, w51PosterConfig(), nil)

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	defer restoreLog()

	result, err := d.downloadPoster(context.Background(), movie, destDir, nil)
	require.NoError(t, err, "the racer's win is the existing-artwork outcome, not a failure")
	require.True(t, fired.Load(), "the collision wedge must have fired")
	require.False(t, result.Downloaded, "nothing was downloaded INTO dest by this pass")
	require.Equal(t, dest, result.LocalPath, "the racer-occupied destination is the resolved artwork")
	require.Equal(t, int64(len(racer)), result.Size)

	got, readErr := os.ReadFile(dest)
	require.NoError(t, readErr)
	require.Equal(t, racer, got, "the mid-window racer's bytes are preserved — the pre-shape POSIX rename destroyed them")
	require.Contains(t, logs.String(), "keeping the existing artwork")

	entries, rerr := os.ReadDir(destDir)
	require.NoError(t, rerr)
	for _, e := range entries {
		require.NotContains(t, e.Name(), ".full.tmp", "the candidate temp is reaped")
		require.NotContains(t, e.Name(), ".crop.tmp", "the crop temp is reaped")
	}
}

func TestDownloadPosterW51_PromotePublishCompletedRetainsCandidate(t *testing.T) {
	server := covW1BPosterServer()
	defer server.Close()

	base := afero.NewOsFs()
	destDir := t.TempDir()
	joined := errors.Join(fsutil.ErrPublishNoReplaceStagedUnverified, fsutil.ErrPublishCompleted)
	movie := w51PosterMovie("W51-COMPLETED", server.URL+"/poster.jpg")
	dest := w51PosterDest(t, NewDownloader(nil, base, w51PosterConfig(), nil), movie, destDir)
	fs, fired := newW51PromotePublishErrorFs(base, dest, joined)
	d := NewDownloader(server.Client(), fs, w51PosterConfig(), nil)

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	defer restoreLog()

	result, err := d.downloadPoster(context.Background(), movie, destDir, nil)
	require.NoError(t, err, "a completed-despite-error publish is a completed download (wave-42 discipline)")
	require.True(t, fired.Load(), "the completed wedge must have fired")
	require.True(t, result.Downloaded)
	require.False(t, result.Replaced)
	require.NoError(t, result.Error)
	require.Contains(t, logs.String(), "completed despite")

	entries, rerr := os.ReadDir(destDir)
	require.NoError(t, rerr)
	retained := false
	for _, e := range entries {
		if strings.Contains(e.Name(), ".crop.tmp") {
			retained = true
		}
		require.NotContains(t, e.Name(), ".full.tmp", "the full-download scratch was reaped")
	}
	require.True(t, retained, "the candidate temp survives for manual cleanup")
}

func TestNextStagedRepublishOrdinalW53(t *testing.T) {
	a := nextStagedRepublishOrdinal()
	b := nextStagedRepublishOrdinal()
	require.Positive(t, a)
	require.Greater(t, b, a, "the ordinal is strictly monotonic across mints")
}

func w53StageCandidate(t *testing.T, body string) (fs afero.Fs, candidate, dest string) {
	t.Helper()
	base := afero.NewOsFs()
	dir := t.TempDir()
	candidate = filepath.Join(dir, "poster.jpg.crop.tmp")
	dest = filepath.Join(dir, "poster.jpg")
	require.NoError(t, os.WriteFile(candidate, []byte(body), 0o644))
	return base, candidate, dest
}

func TestPromotePosterCandidateW53_BoundHandlePublishesCleanly(t *testing.T) {
	fs, candidate, dest := w53StageCandidate(t, "cropped candidate")
	outcome, err := promotePosterCandidateNoReplace(fs, candidate, dest, captureInstalledDestIdentity(fs, candidate))
	require.NoError(t, err)
	require.Equal(t, promotePosterCandidateSucceeded, outcome)
	got, rerr := os.ReadFile(dest)
	require.NoError(t, rerr)
	require.Equal(t, "cropped candidate", string(got))
}

func TestPromotePosterCandidateW53_CollisionKeepsRacer(t *testing.T) {
	fs, candidate, dest := w53StageCandidate(t, "cropped candidate")
	require.NoError(t, os.WriteFile(dest, []byte("racer"), 0o644))
	outcome, err := promotePosterCandidateNoReplace(fs, candidate, dest, captureInstalledDestIdentity(fs, candidate))
	require.NoError(t, err, "a collision is the existing-artwork outcome, not a failure")
	require.Equal(t, promotePosterCandidateCollision, outcome)
	got, rerr := os.ReadFile(dest)
	require.NoError(t, rerr)
	require.Equal(t, "racer", string(got), "the racer's bytes are preserved")
}

func TestPromotePosterCandidateW53_PrePublishSubstitutionRefused(t *testing.T) {
	fs, candidate, dest := w53StageCandidate(t, "cropped candidate")
	prev := publishStagedBoundFn
	publishStagedBoundFn = func(p fsutil.StagedPublish) (os.FileInfo, error) {
		if p.Handle != nil {
			_ = p.Handle.Close()
		}
		return nil, fsutil.ErrPublishStagedVerify
	}
	t.Cleanup(func() { publishStagedBoundFn = prev })
	outcome, err := promotePosterCandidateNoReplace(fs, candidate, dest, captureInstalledDestIdentity(fs, candidate))
	require.Error(t, err)
	require.ErrorIs(t, err, errStagedInputSubstituted)
	require.Equal(t, promotePosterCandidateRetained, outcome, "the substitute is preserved byte-intact")
	_, derr := os.Lstat(dest)
	require.True(t, os.IsNotExist(derr), "no byte ever flowed into the destination")
}

func TestPromotePosterCandidateW53_BoundPublishIdentityBreakRefused(t *testing.T) {
	fs, candidate, dest := w53StageCandidate(t, "cropped candidate")
	prev := publishStagedBoundFn
	publishStagedBoundFn = func(p fsutil.StagedPublish) (os.FileInfo, error) {
		if p.Handle != nil {
			_ = p.Handle.Close()
		}
		return nil, fsutil.ErrPublishStagedIdentityBreak
	}
	t.Cleanup(func() { publishStagedBoundFn = prev })
	outcome, err := promotePosterCandidateNoReplace(fs, candidate, dest, captureInstalledDestIdentity(fs, candidate))
	require.Error(t, err)
	require.ErrorIs(t, err, errStagedInputSubstituted)
	require.Equal(t, promotePosterCandidateRetained, outcome)
}

func TestPromotePosterCandidateW53_BothFailRefusesClosed(t *testing.T) {
	fs := afero.NewMemMapFs()
	outcome, err := promotePosterCandidateNoReplace(fs, "/missing-candidate", "/missing-dest", installedDestIdentity{})
	require.Error(t, err)
	require.ErrorIs(t, err, errCandidateProvenanceUnprobeable)
	require.Equal(t, promotePosterCandidateRetained, outcome)
}

func TestPromotePosterCandidateW53_DegradedRecordedOnlyPostureRefused(t *testing.T) {
	fs, candidate, dest := w53StageCandidate(t, "cropped candidate")
	sentinel := errors.New("w53 candidate open wedge")
	degraded := &hookFS{
		Fs:       fs,
		openFile: func(string, int, os.FileMode) (afero.File, error) { return nil, sentinel },
	}
	outcome, err := promotePosterCandidateNoReplace(degraded, candidate, dest, captureInstalledDestIdentity(fs, candidate))
	require.ErrorIs(t, err, errStagedInputSubstituted, "the degraded leg re-acquires or refuses — never publishes by name")
	require.Equal(t, promotePosterCandidateRetained, outcome)
	_, rerr := os.ReadFile(dest)
	require.Error(t, rerr, "the destination is untouched — nothing published by name")
	got, _ := os.ReadFile(candidate)
	require.Equal(t, "cropped candidate", string(got), "the candidate is preserved byte-intact")
}

func TestDownloadPosterW53_PromoteBindSubstitutionRetainsSubstitute(t *testing.T) {
	server := covW1BPosterServer()
	defer server.Close()

	base := afero.NewOsFs()
	destDir := t.TempDir()
	movie := w51PosterMovie("W53-BSUB", server.URL+"/poster.jpg")
	dest := w51PosterDest(t, NewDownloader(nil, base, w51PosterConfig(), nil), movie, destDir)
	d := NewDownloader(server.Client(), base, w51PosterConfig(), nil)

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	defer restoreLog()

	plant := []byte("w53 promote-window foreign substitute — planted post-crop, pre-bind")
	planted := false
	prev := bindCandidateProvenanceFn
	real := bindCandidateProvenanceFn
	bindCandidateProvenanceFn = func(fs afero.Fs, candidate string, producer installedDestIdentity) (stagedInstallProvenance, error) {
		if strings.HasSuffix(candidate, ".crop.tmp") {
			if werr := afero.WriteFile(fs, candidate, plant, 0o600); werr == nil {
				planted = true
			}
			return stagedInstallProvenance{}, errStagedInputSubstituted
		}
		return real(fs, candidate, producer)
	}
	t.Cleanup(func() { bindCandidateProvenanceFn = prev })

	result, err := d.downloadPoster(context.Background(), movie, destDir, nil)
	require.Error(t, err)
	require.ErrorIs(t, err, errStagedInputSubstituted)
	require.ErrorIs(t, result.Error, errStagedInputSubstituted, "fullResult.Error carries the typed refusal")
	require.False(t, result.Downloaded)
	require.False(t, result.Replaced)
	require.False(t, result.Skipped)
	require.Empty(t, result.LocalPath)
	require.Contains(t, logs.String(), "substitute preserved")

	require.True(t, planted, "the seam planted the substitute at the promote-time bind")
	_, derr := os.Lstat(dest)
	require.True(t, os.IsNotExist(derr), "no byte ever flowed into the destination")

	entries, rerr := os.ReadDir(destDir)
	require.NoError(t, rerr)
	var retained []string
	for _, e := range entries {
		require.NotContains(t, e.Name(), ".full.tmp", "the full-source scratch still reaps under its identity binding")
		if strings.Contains(e.Name(), ".crop.tmp") {
			retained = append(retained, e.Name())
		}
	}
	require.Len(t, retained, 1, "exactly the possibly-foreign candidate name is retained")
	got, gerr := os.ReadFile(filepath.Join(destDir, retained[0]))
	require.NoError(t, gerr)
	require.Equal(t, plant, got, "the substitute is preserved byte-intact (stagedRetained gated the deferred cleanup off it)")
}

func TestDownloadPosterW53_OverwriteBothFailRefusesClosed(t *testing.T) {
	server := covW1BPosterServer()
	defer server.Close()

	base := afero.NewOsFs()
	destDir := t.TempDir()
	movie := w51PosterMovie("W53-OVF", server.URL+"/poster.jpg")
	dest := w51PosterDest(t, NewDownloader(nil, base, w51PosterConfig(), nil), movie, destDir)
	require.NoError(t, os.WriteFile(dest, []byte("existing artwork"), 0o644))
	d := NewDownloader(server.Client(), base, w51PosterConfig(), nil)

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	defer restoreLog()

	prev := bindCandidateProvenanceFn
	bindCandidateProvenanceFn = func(_ afero.Fs, _ string, _ installedDestIdentity) (stagedInstallProvenance, error) {
		return stagedInstallProvenance{}, errCandidateProvenanceUnprobeable
	}
	t.Cleanup(func() { bindCandidateProvenanceFn = prev })

	result, err := d.downloadPoster(context.Background(), movie, destDir, nil, true)
	require.Error(t, err)
	require.ErrorIs(t, err, errCandidateProvenanceUnprobeable)
	require.False(t, result.Downloaded)
	require.False(t, result.Replaced)
	require.Contains(t, logs.String(), "could not be proven")

	got, rerr := os.ReadFile(dest)
	require.NoError(t, rerr)
	require.Equal(t, "existing artwork", string(got), "the destination's existing bytes are preserved")
}

func w42CropPosterConfig() *Config {
	return &Config{
		DownloadPoster: true,
		MediaFormatConfig: organizer.MediaFormatConfig{
			PosterFormat: "<ID>-poster.jpg",
		},
	}
}

func w42ResolvePosterDest(d *Downloader, movie *models.Movie) string {
	return d.pathResolver.ResolvePosterPath(movie, nil, true, d.buildTemplateContext(movie, nil), "/output")
}

func w42CropMovie(id, url string) *models.Movie {
	return &models.Movie{ID: id, Poster: models.PosterState{PosterURL: url, ShouldCropPoster: true}}
}

func TestDownloadPosterW42_PublishCompletedBenignRecordsCreated(t *testing.T) {
	server := serveTwoToneSource(t)

	base := afero.NewMemMapFs()
	movie := w42CropMovie("W42-BENIGN", server.URL+"/cover.jpg")
	dest := w42ResolvePosterDest(NewDownloader(nil, base, w42CropPosterConfig(), nil), movie)
	completedErr := fmt.Errorf("no-replace publish %s -> %s: staged cleanup failed AND publish rollback failed: %w",
		dest+".staged", dest, fsutil.ErrPublishCompleted)
	fsW, _ := newW41PublishCompletedRenameFs(base, dest, completedErr, nil)
	d := NewDownloader(server.Client(), fsW, w42CropPosterConfig(), nil)

	result, err := d.downloadPoster(context.Background(), movie, "/output", nil, true)
	require.NoError(t, err)
	require.True(t, result.Downloaded)
	require.NoError(t, result.Error)
	require.False(t, result.Replaced, "replaced=false → dest enters CreatedPaths exactly like (a)")
	require.Equal(t, dest, result.LocalPath)
	require.Greater(t, result.Size, int64(0))

	_, w, _ := decodeResultPoster(t, base, dest)
	require.InDelta(t, 472, w, 3, "the published bytes are the cropped candidate")

	entries, readErr := afero.ReadDir(base, filepath.Dir(dest))
	require.NoError(t, readErr)
	require.Len(t, entries, 1, "the benign leg leaves NO retained name — candidate vacated by the rename, full scratch reaped")
	require.Equal(t, filepath.Base(dest), entries[0].Name())
}

func encodeTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}))
	return buf.Bytes()
}

func TestIsRetryableHelpers(t *testing.T) {
	assert.True(t, IsRetryableStatusCode(http.StatusServiceUnavailable))
	assert.True(t, IsRetryableStatusCode(http.StatusInternalServerError))
	assert.True(t, IsRetryableStatusCode(http.StatusTooManyRequests))
	assert.False(t, IsRetryableStatusCode(http.StatusNotFound))
	assert.True(t, IsRetryableError(&statusError{statusCode: http.StatusServiceUnavailable}))
	assert.False(t, IsRetryableError(&statusError{statusCode: http.StatusNotFound}))
}

type w47CropSwapFs struct {
	afero.Fs
	fireOn    int
	plant     []byte
	mu        sync.Mutex
	calls     int
	candidate string
	swapped   bool
	swapErr   error
}

func (f *w47CropSwapFs) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	f.mu.Lock()
	if !f.swapped && f.swapErr == nil && strings.HasSuffix(name, ".crop.tmp") {
		f.calls++
		if f.calls == f.fireOn {
			f.candidate = name
			if rerr := f.Fs.Rename(name, name+".hidden"); rerr != nil {
				f.swapErr = rerr
			} else if werr := afero.WriteFile(f.Fs, name, f.plant, 0o600); werr != nil {
				f.swapErr = werr
			} else {
				f.swapped = true
			}
		}
	}
	f.mu.Unlock()
	if ls, ok := f.Fs.(afero.Lstater); ok {
		return ls.LstatIfPossible(name)
	}
	info, err := f.Fs.Stat(name)
	return info, false, err
}

func TestDownloadPosterW47_CandidateSwapBetweenCropAndInstallRefused(t *testing.T) {
	server := serveTwoToneSource(t)

	base := afero.NewMemMapFs()
	fsW := &w47CropSwapFs{Fs: base, fireOn: 2, plant: []byte("w47 foreign candidate substitute — planted post-crop")}
	movie := w42CropMovie("W47-CREATE", server.URL+"/cover.jpg")
	dest := w42ResolvePosterDest(NewDownloader(nil, base, w42CropPosterConfig(), nil), movie)
	d := NewDownloader(server.Client(), fsW, w42CropPosterConfig(), nil)

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	defer restoreLog()

	outcome, err := d.Download(context.Background(), DownloadCmd{Movie: movie, DestDir: "/output", OverwriteExistingMedia: true})
	require.Error(t, err)
	var partial *DownloadPartialError
	require.ErrorAs(t, err, &partial, "the refused poster is a failed critical download")
	require.NotNil(t, outcome)
	require.NotContains(t, outcome.CreatedPaths, dest, "nothing was published — the refusal must not enter CreatedPaths")
	require.NotContains(t, outcome.DownloadedPaths, dest)

	var result DownloadResult
	found := false
	for _, r := range outcome.Results {
		if r.Type == MediaTypePoster {
			result, found = r, true
		}
	}
	require.True(t, found, "a poster result is produced")
	require.ErrorIs(t, result.Error, errStagedInputSubstituted)
	require.False(t, result.Downloaded)
	require.False(t, result.Replaced)
	require.False(t, result.Skipped)
	require.Empty(t, result.LocalPath)

	_, statErr := base.Stat(dest)
	require.ErrorIs(t, statErr, os.ErrNotExist, "the substitute must never reach the destination")

	require.True(t, fsW.swapped, "the window swap replay fired")
	require.NoError(t, fsW.swapErr)
	require.NotEmpty(t, fsW.candidate)
	require.Equal(t, fsW.plant, mustReadDownloaderW7(t, base, fsW.candidate),
		"the stagedRetained gate kept the deferred cleanup off the candidate name — foreign bytes preserved")

	entries, readErr := afero.ReadDir(base, filepath.Dir(dest))
	require.NoError(t, readErr)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	require.ElementsMatch(t, []string{filepath.Base(fsW.candidate), filepath.Base(fsW.candidate) + ".hidden"}, names,
		"full.tmp scratch reaped; the retained candidate name carries the preserved substitute")

	_, w, h := decodeResultPoster(t, base, fsW.candidate+".hidden")
	require.InDelta(t, 472, w, 3)
	require.Equal(t, 600, h)

	require.Contains(t, logs.String(), "no longer names the crop/write-produced object")
	require.Contains(t, logs.String(), "substitute preserved")
}

func TestDownloadPosterW47_ReplacePathRefusesSubstitutedCandidate(t *testing.T) {
	for _, mode := range []string{"legacy", "center", "fit"} {
		t.Run(mode, func(t *testing.T) {
			server := serveTwoToneSource(t)

			base := afero.NewMemMapFs()
			preExisting := []byte("pre-existing poster bytes — never published-over")
			fsW := &w47CropSwapFs{Fs: base, fireOn: 3, plant: []byte("w47 replace-window foreign substitute")}
			movie := w42CropMovie("W47-REPLACE", server.URL+"/cover.jpg")
			dest := w42ResolvePosterDest(NewDownloader(nil, base, w42CropPosterConfig(), nil), movie)
			require.NoError(t, base.MkdirAll(filepath.Dir(dest), 0o755))
			require.NoError(t, afero.WriteFile(base, dest, preExisting, 0o644))

			var logs bytes.Buffer
			restoreLog := logging.SetOutput(&logs)
			defer restoreLog()

			recorder := &armedTestLedger{}
			d := NewDownloader(server.Client(), fsW, w42CropPosterConfig(), nil)
			d.config.PosterFallbackMode = mode
			result, err := d.downloadPoster(context.Background(), movie, "/output", nil, true, nil,
				downloadLedger{opID: "w47-replace", recorder: recorder})
			require.Error(t, err)
			require.ErrorIs(t, err, errStagedInputSubstituted)
			require.ErrorIs(t, result.Error, errStagedInputSubstituted)
			require.False(t, result.Downloaded)
			require.False(t, result.Replaced)
			require.False(t, result.Skipped)
			require.Empty(t, result.LocalPath)

			require.Equal(t, preExisting, mustReadDownloaderW7(t, base, dest),
				"the publish-failure compensation restored the pre-existing destination bytes")

			require.True(t, fsW.swapped, "the window swap replay fired")
			require.Equal(t, fsW.plant, mustReadDownloaderW7(t, base, fsW.candidate),
				"the substitute is preserved byte-intact at the retained candidate name")

			require.Empty(t, recorder.get(), "the armed journal entry was retracted with the rollback")
			require.Len(t, recorder.released, 1)
			_, berr := base.Stat(recorder.released[0].backupPath)
			require.ErrorIs(t, berr, os.ErrNotExist, "the set-aside was consumed by the no-replace restore")

			_, w, _ := decodeResultPoster(t, base, fsW.candidate+".hidden")
			expectedWidth := 472
			if mode == "center" {
				expectedWidth = 400
			} else if mode == "fit" {
				expectedWidth = 1000
			}
			require.InDelta(t, expectedWidth, w, 3)

			require.Contains(t, logs.String(), "no longer names the crop/write-produced object")

		})
	}
}
