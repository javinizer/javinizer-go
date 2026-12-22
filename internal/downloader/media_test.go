package downloader

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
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
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func decodeResultPoster(t *testing.T, fs afero.Fs, p string) (image.Image, int, int) {
	t.Helper()
	f, err := fs.Open(p)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	img, err := jpeg.Decode(f)
	require.NoError(t, err)
	return img, img.Bounds().Dx(), img.Bounds().Dy()
}

func sampleLuma(img image.Image, fx, fy float64) float64 {
	b := img.Bounds()
	r, g, bl, _ := img.At(b.Min.X+int(fx*float64(b.Dx())), b.Min.Y+int(fy*float64(b.Dy()))).RGBA()
	return 0.299*float64(r>>8) + 0.587*float64(g>>8) + 0.114*float64(bl>>8)
}

func cropMovie(id, url string, bounds *models.CropBounds, autoCrop bool) *models.Movie {
	m := &models.Movie{ID: id, ContentID: strings.ToLower(id), Title: "Crop"}
	m.Poster.PosterURL, m.Poster.ShouldCropPoster = url, autoCrop
	if bounds != nil {
		m.Poster.PosterCropBounds, m.Poster.PosterCropSourceFull = bounds, true
	}
	return m
}

func posterDest(d *Downloader, m *models.Movie, dir string) string {
	return d.pathResolver.ResolvePosterPath(m, nil, true, d.buildTemplateContext(m, nil), dir)
}

func requireIdentityRefusal(t *testing.T, res *DownloadResult, err error, reason PosterRecropReason, bounds *models.CropBounds) {
	t.Helper()
	require.ErrorIs(t, err, ErrPosterRecropRequired)
	require.ErrorIs(t, res.Error, ErrPosterRecropRequired)
	var refusal *PosterRecropRequiredError
	require.ErrorAs(t, fmt.Errorf("apply poster: %w", err), &refusal)
	require.True(t, refusal.Reason == reason && refusal.Bounds == *bounds && !res.Downloaded && !res.Replaced && res.LocalPath == "" && res.Size == 0)
}

func TestValidateMediaFileAndRetryHelpers(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/ok.jpg", encodeSolidJPEG(t, 100, 100, color.RGBA{A: 255}), 0o644))
	mustWrite(t, fs, "/bad.jpg", "<!DOCTYPE html><html></html>")
	assert.NoError(t, ValidateMediaFile(fs, "/ok.jpg", "image/jpeg", "ok.jpg"))
	assert.Error(t, ValidateMediaFile(fs, "/bad.jpg", "image/jpeg", "bad.jpg"))
	for _, code := range []int{http.StatusServiceUnavailable, http.StatusInternalServerError, http.StatusTooManyRequests} {
		assert.True(t, IsRetryableStatusCode(code))
	}
	assert.False(t, IsRetryableStatusCode(http.StatusNotFound))
	assert.True(t, IsRetryableError(&statusError{statusCode: http.StatusServiceUnavailable}))
	assert.False(t, IsRetryableError(&statusError{statusCode: http.StatusNotFound}))
}

func TestDownloadPoster_FallsBackToCoverWhenPosterURLFails(t *testing.T) {
	payload := encodeSolidJPEG(t, 600, 400, color.RGBA{A: 255})
	for _, tc := range []struct {
		name      string
		status    int
		auto, man bool
		wantErr   bool
		wantCover int32
	}{
		{"direct poster 403 falls back to cover and crops", http.StatusForbidden, false, false, false, 1},
		{"auto-cropped poster 404 falls back to cover under same reservation", http.StatusNotFound, true, false, false, 1},
		{"manual crop does not silently fall back to cover", http.StatusNotFound, false, true, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pHits, cHits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/poster.jpg" {
					pHits.Add(1)
					w.WriteHeader(tc.status)
					return
				}
				cHits.Add(1)
				w.Header().Set("Content-Type", "image/jpeg")
				_, _ = w.Write(payload)
			}))
			defer srv.Close()
			m := &models.Movie{ID: "FB", Poster: models.PosterState{PosterURL: srv.URL + "/poster.jpg", CoverURL: srv.URL + "/cover.jpg", ShouldCropPoster: tc.auto}}
			if tc.man {
				m.Poster.PosterCropSourceFull = true
				m.Poster.PosterCropBounds = &models.CropBounds{Width: 0.4, Height: 1.0, SourceAspect: 1.5, SourceFingerprint: strings.Repeat("a", 64)}
			}
			res, err := NewDownloader(srv.Client(), afero.NewMemMapFs(), posterCfg(), nil).downloadPoster(context.Background(), m, "/output", nil)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.True(t, err == nil && res.Downloaded)
			}
			assert.True(t, pHits.Load() == 1 && cHits.Load() == tc.wantCover)
		})
	}
}

func TestDownloadPosterNoURLsAndCancellations(t *testing.T) {
	t.Run("no urls", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected HTTP call") }))
		defer srv.Close()
		res, err := NewDownloader(srv.Client(), afero.NewMemMapFs(), &Config{DownloadPoster: true}, nil).downloadPoster(context.Background(), &models.Movie{ID: "TEST-002"}, "/output", nil)
		require.True(t, err == nil && res.Type == MediaTypePoster && !res.Downloaded)
	})
	t.Run("extrafanart and actress canceled", func(t *testing.T) {
		srv, _ := serveBytes(t, "application/octet-stream", []byte("img"))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		d := NewDownloader(srv.Client(), afero.NewMemMapFs(), &Config{DownloadActress: true, MediaFormatConfig: organizer.MediaFormatConfig{ScreenshotFolder: "extrafanart", ActressFolder: "actress"}}, nil)
		if res, err := d.downloadExtrafanart(ctx, &models.Movie{ID: "T32", Screenshots: []string{srv.URL + "/s1.jpg"}}, "/output", nil, true); len(res) == 0 {
			assert.Error(t, err)
		}
		if _, err := d.downloadActressImages(ctx, &models.Movie{ID: "T42", Actresses: []models.Actress{{JapaneseName: "女優A", ThumbURL: "http://example.com/a.jpg"}}}, "/output"); err != nil {
			assert.ErrorIs(t, err, context.Canceled)
		}
	})
	t.Run("actress download error recorded", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }))
		defer srv.Close()
		d := NewDownloader(srv.Client(), afero.NewMemMapFs(), &Config{DownloadActress: true, MediaFormatConfig: organizer.MediaFormatConfig{ActressFolder: "actress"}}, nil)
		res, err := d.downloadActressImages(context.Background(), &models.Movie{ID: "T43", Actresses: []models.Actress{{FirstName: "Err", LastName: "Actress", ThumbURL: srv.URL + "/missing.jpg"}}}, "/output")
		require.True(t, err == nil && len(res) == 1 && res[0].Error != nil && !res[0].Downloaded)
	})
	t.Run("secondary media failures warn and canceled returns nil", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
		defer srv.Close()
		cfg := &Config{DownloadExtrafanart: true, DownloadTrailer: true, DownloadActress: true, MediaFormatConfig: organizer.MediaFormatConfig{ScreenshotFolder: "extrafanart", ScreenshotFormat: "fanart<INDEX>.jpg", TrailerFormat: "<ID>-trailer.mp4", ActressFolder: ".actors", ActressFormat: "<ACTORNAME>.jpg"}}
		m := &models.Movie{ID: "IPX-999", Screenshots: []string{srv.URL + "/s.jpg"}, TrailerURL: srv.URL + "/t.mp4", Actresses: []models.Actress{{FirstName: "Alice", ThumbURL: srv.URL + "/a.jpg"}}}
		d := NewDownloader(srv.Client(), afero.NewMemMapFs(), cfg, nil)
		res, err := d.downloadAllWithExtrafanart(context.Background(), m, "/out", nil, true)
		assert.True(t, err == nil && len(res) > 0)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err = d.downloadAllWithExtrafanart(ctx, m, "/out", nil, false)
		assert.NoError(t, err)
	})
}

func TestMediaPathResolverBranches(t *testing.T) {
	t.Run("sanitized fallback names", func(t *testing.T) {
		for _, tc := range []struct{ id, want string }{{" SAMPLE/001? ", "SAMPLE-001"}, {" . *?\x00 ", "unknown"}, {"", "unknown"}} {
			m := &models.Movie{ID: tc.id, TrailerURL: "https://media.invalid/trailer.webm"}
			ctx := template.NewContextFromMovie(m)
			r := NewMediaPathResolver(organizer.MediaFormatConfig{PosterFormat: " . *?\x00 ", FanartFormat: " . *?\x00 ", TrailerFormat: " . *?\x00 "}, nil)
			for _, dir := range []string{"", filepath.Join("library", "movie")} {
				require.Equal(t, filepath.Join(dir, tc.want+"-poster.jpg"), r.ResolvePosterPath(m, nil, true, ctx, dir))
				require.Equal(t, filepath.Join(dir, tc.want+"-fanart.jpg"), r.ResolveFanartPath(m, nil, true, ctx, dir))
				require.Equal(t, filepath.Join(dir, tc.want+"-trailer.webm"), r.ResolveTrailerPath(m, true, ctx, dir))
			}
			require.Equal(t, tc.id, ctx.ID)
		}
	})
	t.Run("screenshot fallback names", func(t *testing.T) {
		for _, tc := range []struct {
			pad  int
			want []string
		}{{3, []string{"fanart001.jpg", "fanart002.jpg", "fanart003.jpg"}}, {0, []string{"fanart1.jpg", "fanart2.jpg", "fanart3.jpg"}}} {
			m := &models.Movie{ID: "SAMPLE-003", Screenshots: []string{"one", "two", "one"}}
			ctx := template.NewContextFromMovie(m)
			ctx.Index = 42
			r := NewMediaPathResolver(organizer.MediaFormatConfig{ScreenshotFormat: " . *?\x00 ", ScreenshotPadding: tc.pad}, nil)
			require.Equal(t, tc.want, r.ResolveScreenshotNames(m, true, ctx))
			require.Equal(t, []screenshotDownload{{"one", tc.want[0]}, {"two", tc.want[1]}, {"one", tc.want[2]}}, r.planScreenshotDownloads(m, ctx))
			require.True(t, ctx.Index == 42 && len(r.ResolveScreenshotNames(m, false, ctx)) == 0)
		}
	})
	t.Run("disabled and multipart", func(t *testing.T) {
		m := &models.Movie{ID: "SAMPLE-004"}
		ctx := template.NewContextFromMovie(m)
		r := NewMediaPathResolver(organizer.MediaFormatConfig{PosterFormat: "<ID><PARTSUFFIX>-poster.jpg", FanartFormat: "<ID><PARTSUFFIX>-fanart.jpg"}, nil)
		require.True(t, r.ResolvePosterPath(m, nil, false, ctx, "/out") == "" && r.ResolveFanartPath(m, nil, false, ctx, "/out") == "")
		files := []models.FileMatchInfo{{Path: "/videos/SAMPLE-004-pt2.mp4", PartNumber: 2, PartSuffix: "-pt2", IsMultiPart: true}}
		require.Equal(t, filepath.Join("/out", "SAMPLE-004-pt2-poster.jpg"), r.ResolvePosterPath(m, files, true, ctx, "/out"))
		require.Equal(t, filepath.Join("/out", "SAMPLE-004-pt2-fanart.jpg"), r.ResolveFanartPath(m, files, true, ctx, "/out"))
		require.True(t, !ctx.IsMultiPart && ctx.PartNumber == 0 && ctx.PartSuffix == "")
	})
}

func TestDownloadPoster_CroppedFilesystemAndGeometryBranches(t *testing.T) {
	srv := serveJPEG(t, 600, 400, color.RGBA{R: 40, G: 80, B: 120, A: 255})
	m := &models.Movie{ID: "POSTER-001", Poster: models.PosterState{CoverURL: srv.URL + "/cover.jpg", ShouldCropPoster: true}}
	t.Run("existing and stat fail", func(t *testing.T) {
		fs, p := afero.NewMemMapFs(), nativePath("/output/POSTER-001-poster.jpg")
		mustWrite(t, fs, p, "existing")
		res, err := NewDownloader(srv.Client(), fs, posterCfg(), nil).downloadPoster(context.Background(), m, "/output", nil)
		require.True(t, err == nil && !res.Downloaded && res.LocalPath == p)
		statErr := errors.New("poster stat failed")
		res, err = NewDownloader(srv.Client(), newStatErrorFS(afero.NewMemMapFs(), "/output/POSTER-001-poster.jpg", statErr), posterCfg(), nil).downloadPoster(context.Background(), m, "/output", nil, true)
		require.True(t, errors.Is(err, statErr) && !res.Downloaded)
	})
	twoTone := twoToneSourceBytes(t)
	t.Run("truncated degenerate and promote fail", func(t *testing.T) {
		trunc := twoTone[:len(twoTone)/3]
		ts, hits := serveBytes(t, "image/jpeg", trunc)
		res, err := NewDownloader(http.DefaultClient, afero.NewMemMapFs(), posterCfg(), nil).downloadPoster(context.Background(), cropMovie("IPX-535", ts.URL+"/c.jpg", &models.CropBounds{Width: 0.4, Height: 1.0, SourceAspect: 1000.0 / 600.0, SourceFingerprint: assetidentity.FromBytes(trunc).Fingerprint}, true), t.TempDir(), nil)
		assert.True(t, err != nil && !res.Downloaded && hits.Load() == 1)

		ts2, _ := serveBytes(t, "image/jpeg", twoTone)
		fs2 := afero.NewMemMapFs()
		res, err = NewDownloader(http.DefaultClient, fs2, posterCfg(), nil).downloadPoster(context.Background(), cropMovie("IPX-535", ts2.URL+"/c.jpg", &models.CropBounds{X: 0.5, Y: 0.5, Width: 0.0001, Height: 0.0001, SourceAspect: 1000.0 / 600.0, SourceFingerprint: assetidentity.FromBytes(twoTone).Fingerprint}, true), t.TempDir(), nil)
		require.True(t, err == nil && res.Downloaded)
		img, w, _ := decodeResultPoster(t, fs2, res.LocalPath)
		assert.InDelta(t, 472, w, 3)
		assert.Greater(t, sampleLuma(img, 0.5, 0.5), 215.0)

		base, raw := afero.NewMemMapFs(), []byte("definitely not jpeg")
		ts3, _ := serveBytes(t, "application/octet-stream", raw)
		fs3 := newRenameFS(base, func(s, d string) error {
			if strings.HasSuffix(d, "-poster.jpg") {
				return errors.New("rename blocked")
			}
			return base.Rename(s, d)
		})
		res, err = NewDownloader(http.DefaultClient, fs3, posterCfg(), nil).downloadPoster(context.Background(), cropMovie("IPX-535", ts3.URL+"/p.jpg", &models.CropBounds{Width: 0.4, Height: 1, SourceAspect: 1000.0 / 600.0, SourceFingerprint: assetidentity.FromBytes(raw).Fingerprint}, false), t.TempDir(), nil)
		require.True(t, err != nil && !res.Downloaded && res.LocalPath == "" && res.Size == 0)
	})
}

func TestDownloadPoster_RecropIdentityAndBoundedVerification(t *testing.T) {
	a, b := encodeSolidJPEG(t, 1000, 600, color.RGBA{R: 20, A: 255}), encodeSolidJPEG(t, 1000, 600, color.RGBA{G: 220, A: 255})
	fp := assetidentity.FromBytes(a).Fingerprint
	t.Run("recrop aggregation", func(t *testing.T) {
		src := twoToneSourceBytes(t)
		srv, _ := serveBytes(t, "image/jpeg", src)
		root, fs := t.TempDir(), afero.NewMemMapFs()
		m := cropMovie("IPX-535", srv.URL+"/poster.jpg", &models.CropBounds{Width: .4, Height: 1}, true)
		m.Poster.CoverURL = srv.URL + "/cover.jpg"
		d := NewDownloader(http.DefaultClient, fs, posterCfg(), nil)
		d.config.DownloadCover, d.config.FanartFormat = true, "<ID>-fanart.jpg"
		out, err := d.Download(context.Background(), DownloadCmd{Movie: m, DestDir: root})
		require.ErrorIs(t, err, ErrPosterRecropRequired)
		coverP := filepath.Join(root, "IPX-535-fanart.jpg")
		require.Equal(t, []string{coverP}, out.CreatedPaths)
		require.Equal(t, []string{coverP}, out.DownloadedPaths)
		var cover, poster *DownloadResult
		for i := range out.Results {
			if out.Results[i].Type == MediaTypeCover {
				cover = &out.Results[i]
			} else if out.Results[i].Type == MediaTypePoster {
				poster = &out.Results[i]
			}
		}
		require.True(t, cover != nil && cover.Downloaded && poster != nil)
		requireIdentityRefusal(t, poster, err, SourceFingerprintMissing, m.Poster.PosterCropBounds)
		require.Equal(t, src, mustRead(t, fs, coverP))
	})
	t.Run("manual crop identity matrix", func(t *testing.T) {
		cause := errors.New("source measurement unavailable")
		for _, tc := range []struct {
			name, fp         string
			src              []byte
			reason           PosterRecropReason
			openErr, readErr error
		}{
			{"missing", "", a, SourceFingerprintMissing, nil, nil},
			{"malformed length", "abc", a, SourceFingerprintInvalid, nil, nil},
			{"malformed hex", strings.Repeat("g", 64), a, SourceFingerprintInvalid, nil, nil},
			{"matching", fp, a, "", nil, nil},
			{"uppercase", strings.ToUpper(fp), a, "", nil, nil},
			{"mismatch", fp, b, SourceFingerprintMismatch, nil, nil},
			{"unmeasurable open", fp, a, SourceIdentityUnavailable, cause, nil},
			{"unmeasurable read", fp, a, SourceIdentityUnavailable, nil, cause},
		} {
			t.Run(tc.name, func(t *testing.T) {
				root, base := t.TempDir(), afero.NewMemMapFs()
				fs := &hookFS{Fs: base, open: func(n string) (afero.File, error) {
					if !strings.HasSuffix(n, ".full.tmp") {
						return base.Open(n)
					}
					if tc.openErr != nil {
						return nil, tc.openErr
					}
					f, err := base.Open(n)
					if err != nil {
						return nil, err
					}
					return &hookFile{File: f, read: func(p []byte) (int, error) {
						if tc.readErr != nil {
							return 0, tc.readErr
						}
						return f.Read(p)
					}}, nil
				}}
				srv, hits := serveBytes(t, "image/jpeg", tc.src)
				bounds := &models.CropBounds{Width: .4, Height: 1, SourceAspect: 1000.0 / 600, SourceFingerprint: tc.fp}
				m := cropMovie("IPX-535", srv.URL+"/source.jpg", bounds, true)
				before, logs := m.Clone(), captureLogs(t)
				res, err := NewDownloader(http.DefaultClient, fs, posterCfg(), nil).downloadPoster(context.Background(), m, root, nil)
				require.Equal(t, before, m)
				if tc.reason == "" {
					require.True(t, err == nil && res.Downloaded)
					img, w, h := decodeResultPoster(t, base, res.LocalPath)
					require.True(t, w == 400 && h == 600 && sampleLuma(img, .5, .5) < 40.0)
				} else {
					requireIdentityRefusal(t, res, err, tc.reason, bounds)
					require.Contains(t, logs.String(), "reason="+string(tc.reason))
					entries, _ := afero.ReadDir(base, root)
					require.Empty(t, entries)
					if tc.reason == SourceIdentityUnavailable {
						require.ErrorIs(t, err, cause)
					}
				}
				wantHits := int32(1)
				if tc.reason == SourceFingerprintMissing || tc.reason == SourceFingerprintInvalid {
					wantHits = 0
				}
				require.Equal(t, wantHits, hits.Load())
			})
		}
	})
	t.Run("bounded verification", func(t *testing.T) {
		prev := maxPosterVerifyBytes
		maxPosterVerifyBytes = 64
		t.Cleanup(func() { maxPosterVerifyBytes = prev })
		srv, hits := serveBytes(t, "image/jpeg", a)
		bounds := &models.CropBounds{Width: .4, Height: 1, SourceAspect: 1000.0 / 600, SourceFingerprint: fp}
		res, err := NewDownloader(http.DefaultClient, afero.NewMemMapFs(), posterCfg(), nil).downloadPoster(context.Background(), cropMovie("IPX-535", srv.URL, bounds, false), t.TempDir(), nil)
		requireIdentityRefusal(t, res, err, SourceIdentityUnavailable, bounds)
		require.Equal(t, int32(1), hits.Load())
	})
}

type suffixSwapFS struct {
	afero.Fs
	suffix, candidate string
	fireOn, calls     int
	plant             []byte
	mu                sync.Mutex
	swapped           bool
	swapErr           error
}

func (f *suffixSwapFS) LstatIfPossible(n string) (os.FileInfo, bool, error) {
	f.mu.Lock()
	if !f.swapped && f.swapErr == nil && strings.HasSuffix(n, f.suffix) {
		f.calls++
		if f.calls == f.fireOn {
			f.candidate = n
			if err := f.Fs.Rename(n, n+".hidden"); err != nil {
				f.swapErr = err
			} else if err := afero.WriteFile(f.Fs, n, f.plant, 0o600); err != nil {
				f.swapErr = err
			} else {
				f.swapped = true
			}
		}
	}
	f.mu.Unlock()
	return baseLstat(f.Fs, n)
}

func checkHiddenCrop(t *testing.T, fs afero.Fs, dir, cand string, wantW, wantH int) {
	t.Helper()
	entries, _ := afero.ReadDir(fs, dir)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	require.ElementsMatch(t, []string{filepath.Base(cand), filepath.Base(cand) + ".hidden"}, names)
	_, w, h := decodeResultPoster(t, fs, cand+".hidden")
	require.InDelta(t, wantW, w, 3)
	require.Equal(t, wantH, h)
}

func TestDownloadPosterW47_W66_W67_CandidateSwapRefused(t *testing.T) {
	twoTone := twoToneSourceBytes(t)
	srv, _ := serveBytes(t, "image/jpeg", twoTone)
	t.Run("w66 w67 and w47 create", func(t *testing.T) {
		for _, tc := range []struct {
			name, id, sfx string
			fireOn, w, h  int
			bounds        *models.CropBounds
			useRoot       bool
		}{
			{"w66 promote", "W66-PROMOTE", ".crop.tmp", 2, 472, 600, nil, false},
			{"w67 full", "W67-FULL", ".full.tmp", 4, 1000, 600, &models.CropBounds{Width: 0.5, Height: 1, SourceAspect: 0.5, SourceFingerprint: assetidentity.FromBytes(twoTone).Fingerprint}, true},
			{"w47 create", "W47-CREATE", ".crop.tmp", 2, 472, 600, nil, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				base, dir, plant := afero.NewMemMapFs(), "/output", []byte("foreign substitute")
				if tc.useRoot {
					dir = t.TempDir()
				}
				fsW := &suffixSwapFS{Fs: base, suffix: tc.sfx, fireOn: tc.fireOn, plant: plant}
				m := cropMovie(tc.id, srv.URL+"/cover.jpg", tc.bounds, tc.bounds == nil)
				dest := filepath.Join(dir, filepath.Base(posterDest(NewDownloader(nil, base, posterCfg(), nil), m, "/output")))
				logs := captureLogs(t)
				_, err := NewDownloader(srv.Client(), fsW, posterCfg(), nil).downloadPoster(context.Background(), m, dir, nil, true)
				require.ErrorIs(t, err, errStagedInputSubstituted)
				requireMissing(t, base, dest)
				require.True(t, fsW.swapped && fsW.swapErr == nil)
				require.Equal(t, plant, mustRead(t, base, fsW.candidate))
				checkHiddenCrop(t, base, filepath.Dir(dest), fsW.candidate, tc.w, tc.h)
				require.Contains(t, logs.String(), "substitute preserved")
			})
		}
	})
	t.Run("w47 replace path", func(t *testing.T) {
		for _, tc := range []struct {
			mode  string
			wantW int
		}{{"legacy", 472}, {"center", 400}, {"fit", 1000}} {
			t.Run(tc.mode, func(t *testing.T) {
				base, plant := afero.NewMemMapFs(), []byte("w47 replace substitute")
				fsW := &suffixSwapFS{Fs: base, suffix: ".crop.tmp", fireOn: 3, plant: plant}
				m := cropMovie("W47-REPLACE", srv.URL+"/cover.jpg", nil, true)
				dest := posterDest(NewDownloader(nil, base, posterCfg(), nil), m, "/output")
				require.NoError(t, base.MkdirAll(filepath.Dir(dest), 0o755))
				mustWrite(t, base, dest, "pre-existing poster bytes")
				logs, rec := captureLogs(t), &mockLedger{}
				d := NewDownloader(srv.Client(), fsW, posterCfg(), nil)
				d.config.PosterFallbackMode = tc.mode
				res, err := d.downloadPoster(context.Background(), m, "/output", nil, true, nil, downloadLedger{opID: "w47-replace", recorder: rec})
				require.True(t, errors.Is(err, errStagedInputSubstituted) && !res.Downloaded && !res.Replaced && !res.Skipped)
				requireBody(t, base, dest, "pre-existing poster bytes")
				require.Equal(t, plant, mustRead(t, base, fsW.candidate))
				require.True(t, len(rec.get()) == 0 && len(rec.getReleased()) == 1)
				requireMissing(t, base, rec.getReleased()[0].backupPath)
				_, w, _ := decodeResultPoster(t, base, fsW.candidate+".hidden")
				require.InDelta(t, tc.wantW, w, 3)
				require.Contains(t, logs.String(), "no longer names the crop/write-produced object")
			})
		}
	})
}

func TestBindCandidateProvenanceW66_ProducerRecordGate(t *testing.T) {
	for _, isOS := range []bool{true, false} {
		name := "MemMapFs"
		var fs afero.Fs = afero.NewMemMapFs()
		cand := "/candidate"
		if isOS {
			name, fs, cand = "OsFs", afero.NewOsFs(), filepath.Join(t.TempDir(), "poster.jpg.crop.tmp")
		}
		t.Run(name+" substitute preserved", func(t *testing.T) {
			mustWrite(t, fs, cand, "cropped candidate")
			prod := captureInstalledDestIdentity(fs, cand)
			require.NoError(t, fs.Rename(cand, cand+".hidden"))
			mustWrite(t, fs, cand, "foreign substitute of different length")
			prov, err := bindCandidateProvenance(fs, cand, prod)
			require.True(t, errors.Is(err, errStagedInputSubstituted) && !prov.identity.known && prov.handle == nil)
			requireBody(t, fs, cand, "foreign substitute of different length")
		})
	}
	t.Run("Lstat wedged fd diverges", func(t *testing.T) {
		base := afero.NewMemMapFs()
		mustWrite(t, base, "/candidate", "cropped")
		prov, err := bindCandidateProvenance(newLstatFailFS(newSubstFS(base), errors.New("w57")), "/candidate", captureInstalledDestIdentity(base, "/candidate"))
		require.True(t, errors.Is(err, errStagedInputSubstituted) && !prov.identity.known && prov.handle == nil)
	})
}

func TestDownloadPosterW42_W51_W53_PromoteLegs(t *testing.T) {
	jsrv := serveJPEG(t, 600, 400, color.RGBA{A: 255})
	t.Run("w51 collision and publish completed", func(t *testing.T) {
		base, dir := afero.NewOsFs(), t.TempDir()
		m := cropMovie("W51-COLLIDE", jsrv.URL+"/p.jpg", nil, true)
		dest := posterDest(NewDownloader(nil, base, posterCfg(), nil), m, dir)
		var fired atomic.Bool
		var seen atomic.Int32
		fs := &hookFS{Fs: base, stat: func(n string) (os.FileInfo, error) {
			if filepath.Clean(n) == filepath.Clean(dest) && seen.Add(1) >= 2 && fired.CompareAndSwap(false, true) {
				if err := afero.WriteFile(base, dest, []byte("racer"), 0o644); err != nil {
					return nil, err
				}
			}
			return base.Stat(n)
		}}
		logs := captureLogs(t)
		res, err := NewDownloader(jsrv.Client(), fs, posterCfg(), nil).downloadPoster(context.Background(), m, dir, nil)
		require.True(t, err == nil && fired.Load() && !res.Downloaded && res.LocalPath == dest)
		requireBodyOS(t, dest, "racer")
		require.Contains(t, logs.String(), "keeping the existing artwork")

		dir2 := t.TempDir()
		m2 := cropMovie("W51-COMPLETED", jsrv.URL+"/p.jpg", nil, true)
		d2 := posterDest(NewDownloader(nil, base, posterCfg(), nil), m2, dir2)
		var f2 atomic.Bool
		fs2 := newRenameFS(base, func(o, n string) error {
			if filepath.Clean(n) == filepath.Clean(d2) && strings.Contains(o, ".crop.tmp") {
				f2.Store(true)
				return errors.Join(fsutil.ErrPublishNoReplaceStagedUnverified, fsutil.ErrPublishCompleted)
			}
			return base.Rename(o, n)
		})
		logs2 := captureLogs(t)
		res2, err := NewDownloader(jsrv.Client(), fs2, posterCfg(), nil).downloadPoster(context.Background(), m2, dir2, nil)
		require.True(t, err == nil && f2.Load() && res2.Downloaded && !res2.Replaced)
		require.Contains(t, logs2.String(), "completed despite")
	})
	t.Run("w42 benign and w53 bind failures", func(t *testing.T) {
		ts, _ := serveBytes(t, "image/jpeg", twoToneSourceBytes(t))
		base := afero.NewMemMapFs()
		m := cropMovie("W42-BENIGN", ts.URL+"/c.jpg", nil, true)
		dest := posterDest(NewDownloader(nil, base, posterCfg(), nil), m, "/output")
		res, err := NewDownloader(ts.Client(), newPublishCompletedRenameFS(base, dest, fmt.Errorf("pub: %w", fsutil.ErrPublishCompleted)), posterCfg(), nil).downloadPoster(context.Background(), m, "/output", nil, true)
		require.True(t, err == nil && res.Downloaded && !res.Replaced)
		_, w, _ := decodeResultPoster(t, base, dest)
		require.InDelta(t, 472, w, 3)

		osfs, dir := afero.NewOsFs(), t.TempDir()
		m2 := cropMovie("W53-BSUB", jsrv.URL+"/p.jpg", nil, true)
		prev := bindCandidateProvenanceFn
		bindCandidateProvenanceFn = func(f afero.Fs, c string, prod installedDestIdentity) (stagedInstallProvenance, error) {
			if strings.HasSuffix(c, ".crop.tmp") {
				mustWrite(t, f, c, "substitute")
				return stagedInstallProvenance{}, errStagedInputSubstituted
			}
			return prev(f, c, prod)
		}
		t.Cleanup(func() { bindCandidateProvenanceFn = prev })
		logs := captureLogs(t)
		_, err = NewDownloader(jsrv.Client(), osfs, posterCfg(), nil).downloadPoster(context.Background(), m2, dir, nil)
		require.ErrorIs(t, err, errStagedInputSubstituted)
		require.Contains(t, logs.String(), "substitute preserved")

		m3 := cropMovie("W53-OVF", jsrv.URL+"/p.jpg", nil, true)
		d3 := posterDest(NewDownloader(nil, osfs, posterCfg(), nil), m3, dir)
		mustWriteOS(t, d3, "existing artwork")
		bindCandidateProvenanceFn = func(afero.Fs, string, installedDestIdentity) (stagedInstallProvenance, error) {
			return stagedInstallProvenance{}, errCandidateProvenanceUnprobeable
		}
		_, err = NewDownloader(jsrv.Client(), osfs, posterCfg(), nil).downloadPoster(context.Background(), m3, dir, nil, true)
		require.ErrorIs(t, err, errCandidateProvenanceUnprobeable)
		requireBodyOS(t, d3, "existing artwork")
	})
}

func TestPromotePosterCandidateW53(t *testing.T) {
	a, b := nextStagedRepublishOrdinal(), nextStagedRepublishOrdinal()
	require.Greater(t, b, a)
	stage := func(t *testing.T) (afero.Fs, string, string) {
		dir := t.TempDir()
		c, d := filepath.Join(dir, "poster.jpg.crop.tmp"), filepath.Join(dir, "poster.jpg")
		mustWriteOS(t, c, "cropped candidate")
		return afero.NewOsFs(), c, d
	}
	fs, c, d := stage(t)
	out, err := promotePosterCandidateNoReplace(fs, c, d, captureInstalledDestIdentity(fs, c))
	require.True(t, err == nil && out == promotePosterCandidateSucceeded)
	requireBodyOS(t, d, "cropped candidate")

	fs, c, d = stage(t)
	mustWriteOS(t, d, "racer")
	out, err = promotePosterCandidateNoReplace(fs, c, d, captureInstalledDestIdentity(fs, c))
	require.True(t, err == nil && out == promotePosterCandidateCollision)
	requireBodyOS(t, d, "racer")

	for _, e := range []error{fsutil.ErrPublishStagedVerify, fsutil.ErrPublishStagedIdentityBreak} {
		fs, c, d = stage(t)
		prev := publishStagedBoundFn
		publishStagedBoundFn = func(p fsutil.StagedPublish) (os.FileInfo, error) {
			if p.Handle != nil {
				_ = p.Handle.Close()
			}
			return nil, e
		}
		out, err = promotePosterCandidateNoReplace(fs, c, d, captureInstalledDestIdentity(fs, c))
		publishStagedBoundFn = prev
		require.True(t, errors.Is(err, errStagedInputSubstituted) && out == promotePosterCandidateRetained)
	}
	out, err = promotePosterCandidateNoReplace(afero.NewMemMapFs(), "/missing", "/missing-dest", installedDestIdentity{})
	require.True(t, errors.Is(err, errCandidateProvenanceUnprobeable) && out == promotePosterCandidateRetained)
	fs, c, d = stage(t)
	out, err = promotePosterCandidateNoReplace(newOpenFileFS(fs, func(string, int, os.FileMode) (afero.File, error) { return nil, errors.New("w") }), c, d, captureInstalledDestIdentity(fs, c))
	require.True(t, errors.Is(err, errStagedInputSubstituted) && out == promotePosterCandidateRetained)
}

func TestW68_CropProducerAndCompletedWithIdentity(t *testing.T) {
	t.Run("pre-close fstat survives substitution", func(t *testing.T) {
		for _, mode := range []string{"legacy", "center", "fit"} {
			t.Run(mode, func(t *testing.T) {
				fs, dir := afero.NewOsFs(), t.TempDir()
				cover, poster := filepath.Join(dir, "cover.jpg"), filepath.Join(dir, "poster.jpg")
				require.NoError(t, os.WriteFile(cover, encodeSolidJPEG(t, 1000, 600, color.RGBA{255, 255, 255, 255}), 0o644))
				var mu sync.Mutex
				swapped := false
				swapFs := newLstatFS(fs, func(n string) (os.FileInfo, bool, error) {
					mu.Lock()
					if !swapped && filepath.Clean(n) == filepath.Clean(poster) {
						swapped = true
						_ = fs.Rename(n, n+".hidden")
						mustWrite(t, fs, n, "w68 substitute")
					}
					mu.Unlock()
					return baseLstat(fs, n)
				})
				info, err := imageutil.RenderPosterFromCover(swapFs, cover, poster, 0, mode)
				require.True(t, err == nil && !swapped)
				prod := installedIdentityFromFileInfo(info)
				require.True(t, prod.known && prod.hasDevIno == (runtime.GOOS != "windows"))
				prov, berr := bindCandidateProvenance(swapFs, poster, prod)
				require.True(t, errors.Is(berr, errStagedInputSubstituted) && !prov.identity.known && prov.handle == nil)
				requireBodyOS(t, poster, "w68 substitute")
			})
		}
	})
	prev := publishStagedBoundFn
	publishStagedBoundFn = func(p fsutil.StagedPublish) (os.FileInfo, error) {
		data, rerr := afero.ReadFile(p.FS, p.Staged)
		require.NoError(t, rerr)
		require.NoError(t, afero.WriteFile(p.FS, p.Dest, data, 0o644))
		_ = p.FS.Remove(p.Staged)
		if p.Handle != nil {
			_ = p.Handle.Close()
		}
		info, _ := lstatBackupCandidate(p.FS, p.Dest)
		return frozenFileInfo{FileInfo: info, size: info.Size(), modTime: info.ModTime()}, fmt.Errorf("times failed: %w", fsutil.ErrPublishCompleted)
	}
	t.Cleanup(func() { publishStagedBoundFn = prev })

	t.Run("download and replace converge", func(t *testing.T) {
		srv, _ := serveBytes(t, "application/octet-stream", []byte("w68-poster-bytes"))
		base, dest := afero.NewMemMapFs(), "/output/W68-ID/poster.jpg"
		logs := captureLogs(t)
		res, err := NewDownloader(srv.Client(), base, &Config{}, nil).download(context.Background(), srv.URL+"/p.jpg", dest, MediaTypePoster, true)
		require.True(t, err == nil && res.Downloaded && !res.Replaced && res.producerIdentity.known && destStillHoldsInstalledObject(base, dest, res.producerIdentity))
		requireBody(t, base, dest, "w68-poster-bytes")
		require.Contains(t, logs.String(), "left in place")

		fs := afero.NewMemMapFs()
		staged, d2, prov := stageWithHandle(t, fs, "/w68-replace", "new bytes from cdn")
		mustWrite(t, fs, d2, "old bytes on disk")
		rec := &mockLedger{}
		var id installedDestIdentity
		skipped, replaced, err := newLockedDownloader(fs).installOverwritingIdentity(context.Background(), staged, d2, downloadLedger{opID: "w68-rep", recorder: rec}, &id, prov)
		require.True(t, err == nil && !skipped && replaced && id.known && destStillHoldsInstalledObject(fs, d2, id) && len(rec.get()) == 1)
		requireBody(t, fs, d2, "new bytes from cdn")
	})
}

func TestPR260ActressImageFilenameMatchesRenderedNFOCredit(t *testing.T) {
	var mu sync.Mutex
	var reqs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqs = append(reqs, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte("actress image payload"))
	}))
	defer srv.Close()
	canon := models.Actress{ID: 7, FirstName: "Momo", LastName: "Sakura", JapaneseName: "さくらもも", ThumbURL: srv.URL + "/canonical.jpg", Verified: true, Origin: "user"}
	for _, tt := range []struct {
		name, wantName                string
		credited, firstName, japanese bool
		credit                        models.MovieCredit
	}{
		{"credited name", "Stage Alias", true, true, false, models.MovieCredit{CreditedName: "Stage Alias"}},
		{"canonical first name order", "Momo Sakura", false, true, false, models.MovieCredit{CreditedName: "Stage Alias"}},
		{"canonical last name order", "Sakura Momo", false, false, false, models.MovieCredit{CreditedName: "Stage Alias"}},
		{"override wins", "Director Pick", false, true, false, models.MovieCredit{CreditedName: "Stage Alias", UserOverride: true, OverrideName: "Director Pick"}},
		{"force canonical", "Momo Sakura", true, true, false, models.MovieCredit{CreditedName: "Stage Alias", DisplayForceCanonical: true}},
		{"Japanese canonical", "さくらもも", false, true, true, models.MovieCredit{CreditedName: "Stage Alias"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mu.Lock()
			reqs = nil
			mu.Unlock()
			cr := tt.credit
			cr.ActressID, cr.Actress, cr.ReportedThumbURL = canon.ID, &canon, srv.URL+"/reported.jpg"
			m := &models.Movie{ContentID: "image-parity", ID: "IMAGE-PARITY", Title: "Parity", Actresses: []models.Actress{canon}, Credits: []models.MovieCredit{cr}}
			dir := t.TempDir()
			cfg := &Config{ActorJapaneseNames: tt.japanese, ActorFirstNameOrder: tt.firstName, UseCreditedName: tt.credited, UserAgent: "test", DownloadActress: true, MediaFormatConfig: organizer.MediaFormatConfig{ActressFolder: ".actors", ActressFormat: "<ACTORNAME>.jpg"}}
			res, err := NewDownloader(http.DefaultClient, afero.NewOsFs(), cfg, nil).downloadActressImages(context.Background(), m, dir)
			require.True(t, err == nil && len(res) == 1 && res[0].Downloaded && filepath.Base(res[0].LocalPath) == tt.wantName+".jpg")
			mu.Lock()
			require.Equal(t, []string{"/canonical.jpg"}, append([]string(nil), reqs...))
			mu.Unlock()
			require.NoError(t, nfo.NewGenerator(afero.NewOsFs(), &nfo.Config{FilenameTemplate: "movie.nfo", FirstNameOrder: tt.firstName, ActressLanguageJA: tt.japanese, UseCreditedName: tt.credited}).Generate(context.Background(), m, dir, "", "", nil))
			require.Contains(t, string(mustReadOS(t, filepath.Join(dir, "movie.nfo"))), "<name>"+tt.wantName+"</name>")
		})
	}
}

func TestPR260ActressImageCreditEligibilityAndLegacyFallback(t *testing.T) {
	srv, _ := serveBytes(t, "image/jpeg", []byte("image"))
	v := models.Actress{ID: 1, FirstName: "Visible", LastName: "Person", ThumbURL: srv.URL + "/visible.jpg", Verified: true}
	c := models.Actress{ID: 2, FirstName: "Hidden", LastName: "Candidate", ThumbURL: srv.URL + "/candidate.jpg", AmbiguityQuarantined: true}
	for _, tt := range []struct {
		name                        string
		m                           *models.Movie
		wantFiles, wantNFO, denyNFO []string
	}{
		{"suppressed and quarantined excluded", &models.Movie{ID: "EXCL", Actresses: []models.Actress{v, c}, Credits: []models.MovieCredit{{ActressID: v.ID, Actress: &v, Suppressed: true}, {ActressID: c.ID, Actress: &c}}}, nil, nil, []string{"Visible Person", "Hidden Candidate"}},
		{"present unresolved credits do not fall back", &models.Movie{ID: "UNRES", Actresses: []models.Actress{v}, Credits: []models.MovieCredit{{ActressID: c.ID, Actress: &c, CreditedName: "Reported Candidate"}}}, nil, nil, []string{"Visible Person", "Reported Candidate"}},
		{"blank verified credit is skipped", &models.Movie{ID: "BC", Credits: []models.MovieCredit{{Actress: &models.Actress{ID: 3, ThumbURL: srv.URL + "/b.jpg", Verified: true}}}}, nil, nil, nil},
		{"blank legacy actress is skipped", &models.Movie{ID: "BL", Actresses: []models.Actress{{ID: 4, ThumbURL: srv.URL + "/bl.jpg", Verified: true}}}, nil, nil, nil},
		{"legacy actresses fall back", &models.Movie{ID: "LEG", Actresses: []models.Actress{v}}, []string{"Visible Person.jpg"}, []string{"Visible Person"}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := &Config{ActorFirstNameOrder: true, UnknownActressMode: models.UnknownActressModeSkip, DownloadActress: true, MediaFormatConfig: organizer.MediaFormatConfig{ActressFolder: ".actors", ActressFormat: "<ACTORNAME>.jpg"}}
			res, err := NewDownloader(http.DefaultClient, afero.NewOsFs(), cfg, nil).downloadActressImages(context.Background(), tt.m, dir)
			require.NoError(t, err)
			got := make([]string, 0, len(res))
			for _, r := range res {
				got = append(got, filepath.Base(r.LocalPath))
			}
			require.ElementsMatch(t, tt.wantFiles, got)
			require.NoError(t, nfo.NewGenerator(afero.NewOsFs(), &nfo.Config{FilenameTemplate: "movie.nfo", FirstNameOrder: true}).Generate(context.Background(), tt.m, dir, "", "", nil))
			xml := string(mustReadOS(t, filepath.Join(dir, "movie.nfo")))
			for _, n := range tt.wantNFO {
				require.Contains(t, xml, "<name>"+n+"</name>")
			}
			for _, n := range tt.denyNFO {
				require.NotContains(t, xml, "<name>"+n+"</name>")
			}
		})
	}
}
