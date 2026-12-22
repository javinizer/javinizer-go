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
	var refusal *PosterRecropRequiredError
	require.True(t, errors.Is(err, ErrPosterRecropRequired) && errors.Is(res.Error, ErrPosterRecropRequired))
	require.ErrorAs(t, fmt.Errorf("apply poster: %w", err), &refusal)
	require.True(t, refusal.Reason == reason && refusal.Bounds == *bounds && !res.Downloaded && !res.Replaced && res.LocalPath == "" && res.Size == 0)
}

func TestValidateMediaFileAndRetryHelpers(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/ok.jpg", encodeSolidJPEG(t, 100, 100, color.RGBA{A: 255}), 0o644))
	mustWrite(t, fs, "/bad.jpg", "<!DOCTYPE html><html></html>")
	assert.True(t, ValidateMediaFile(fs, "/ok.jpg", "image/jpeg", "ok.jpg") == nil && ValidateMediaFile(fs, "/bad.jpg", "image/jpeg", "bad.jpg") != nil && IsRetryableStatusCode(503) && IsRetryableStatusCode(500) && IsRetryableStatusCode(429) && !IsRetryableStatusCode(404) && IsRetryableError(&statusError{statusCode: 503}) && !IsRetryableError(&statusError{statusCode: 404}))
}

func TestDownloadPoster_FallsBackToCoverWhenPosterURLFails(t *testing.T) {
	payload := encodeSolidJPEG(t, 600, 400, color.RGBA{A: 255})
	for _, tc := range []struct {
		status    int
		auto, man bool
		wantErr   bool
		wantCover int32
	}{{403, false, false, false, 1}, {404, true, false, false, 1}, {404, false, true, true, 0}} {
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
		m := &models.Movie{ID: "FB", Poster: models.PosterState{PosterURL: srv.URL + "/poster.jpg", CoverURL: srv.URL + "/cover.jpg", ShouldCropPoster: tc.auto}}
		if tc.man {
			m.Poster.PosterCropSourceFull = true
			m.Poster.PosterCropBounds = &models.CropBounds{Width: 0.4, Height: 1.0, SourceAspect: 1.5, SourceFingerprint: strings.Repeat("a", 64)}
		}
		res, err := newMemDL(srv.Client(), posterCfg()).downloadPoster(context.Background(), m, "/output", nil)
		srv.Close()
		require.True(t, (err != nil) == tc.wantErr && (tc.wantErr || res.Downloaded) && pHits.Load() == 1 && cHits.Load() == tc.wantCover)
	}
}

func TestDownloadPosterNoURLsAndCancellations(t *testing.T) {
	srvNo := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected HTTP call") }))
	defer srvNo.Close()
	res, err := newMemDL(srvNo.Client(), &Config{DownloadPoster: true}).downloadPoster(context.Background(), &models.Movie{ID: "TEST-002"}, "/output", nil)
	require.True(t, err == nil && res.Type == MediaTypePoster && !res.Downloaded)

	srv, _ := serveBytes(t, "application/octet-stream", []byte("img"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d := newMemDL(srv.Client(), &Config{DownloadActress: true, MediaFormatConfig: organizer.MediaFormatConfig{ScreenshotFolder: "extrafanart", ActressFolder: "actress"}})
	if rs, rerr := d.downloadExtrafanart(ctx, &models.Movie{ID: "T32", Screenshots: []string{srv.URL + "/s1.jpg"}}, "/output", nil, true); len(rs) == 0 {
		assert.Error(t, rerr)
	}
	if _, rerr := d.downloadActressImages(ctx, &models.Movie{ID: "T42", Actresses: []models.Actress{{JapaneseName: "女優A", ThumbURL: "http://example.com/a.jpg"}}}, "/output"); rerr != nil {
		assert.ErrorIs(t, rerr, context.Canceled)
	}

	s404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }))
	defer s404.Close()
	rs, err := newMemDL(s404.Client(), &Config{DownloadActress: true, MediaFormatConfig: organizer.MediaFormatConfig{ActressFolder: "actress"}}).downloadActressImages(context.Background(), &models.Movie{ID: "T43", Actresses: []models.Actress{{FirstName: "Err", LastName: "Actress", ThumbURL: s404.URL + "/missing.jpg"}}}, "/output")
	require.True(t, err == nil && len(rs) == 1 && rs[0].Error != nil && !rs[0].Downloaded)

	s502 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer s502.Close()
	d2 := newMemDL(s502.Client(), &Config{DownloadExtrafanart: true, DownloadTrailer: true, DownloadActress: true, MediaFormatConfig: organizer.MediaFormatConfig{ScreenshotFolder: "extrafanart", ScreenshotFormat: "fanart<INDEX>.jpg", TrailerFormat: "<ID>-trailer.mp4", ActressFolder: ".actors", ActressFormat: "<ACTORNAME>.jpg"}})
	m := &models.Movie{ID: "IPX-999", Screenshots: []string{s502.URL + "/s.jpg"}, TrailerURL: s502.URL + "/t.mp4", Actresses: []models.Actress{{FirstName: "Alice", ThumbURL: s502.URL + "/a.jpg"}}}
	rs, err = d2.downloadAllWithExtrafanart(context.Background(), m, "/out", nil, true)
	_, err2 := d2.downloadAllWithExtrafanart(ctx, m, "/out", nil, false)
	assert.True(t, err == nil && len(rs) > 0 && err2 == nil)
}

func TestMediaPathResolverBranches(t *testing.T) {
	for _, tc := range []struct{ id, want string }{{" SAMPLE/001? ", "SAMPLE-001"}, {" . *?\x00 ", "unknown"}, {"", "unknown"}} {
		m := &models.Movie{ID: tc.id, TrailerURL: "https://media.invalid/trailer.webm"}
		ctx := template.NewContextFromMovie(m)
		r := NewMediaPathResolver(organizer.MediaFormatConfig{PosterFormat: " . *?\x00 ", FanartFormat: " . *?\x00 ", TrailerFormat: " . *?\x00 "}, nil)
		for _, dir := range []string{"", filepath.Join("library", "movie")} {
			require.True(t, r.ResolvePosterPath(m, nil, true, ctx, dir) == filepath.Join(dir, tc.want+"-poster.jpg") && r.ResolveFanartPath(m, nil, true, ctx, dir) == filepath.Join(dir, tc.want+"-fanart.jpg") && r.ResolveTrailerPath(m, true, ctx, dir) == filepath.Join(dir, tc.want+"-trailer.webm"))
		}
		require.Equal(t, tc.id, ctx.ID)
	}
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
	m, files := &models.Movie{ID: "SAMPLE-004"}, []models.FileMatchInfo{{Path: "/videos/SAMPLE-004-pt2.mp4", PartNumber: 2, PartSuffix: "-pt2", IsMultiPart: true}}
	ctx := template.NewContextFromMovie(m)
	r := NewMediaPathResolver(organizer.MediaFormatConfig{PosterFormat: "<ID><PARTSUFFIX>-poster.jpg", FanartFormat: "<ID><PARTSUFFIX>-fanart.jpg"}, nil)
	require.True(t, r.ResolvePosterPath(m, nil, false, ctx, "/out") == "" && r.ResolveFanartPath(m, nil, false, ctx, "/out") == "" && r.ResolvePosterPath(m, files, true, ctx, "/out") == filepath.Join("/out", "SAMPLE-004-pt2-poster.jpg") && r.ResolveFanartPath(m, files, true, ctx, "/out") == filepath.Join("/out", "SAMPLE-004-pt2-fanart.jpg") && !ctx.IsMultiPart && ctx.PartNumber == 0 && ctx.PartSuffix == "")
}

func TestDownloadPoster_CroppedFilesystemAndGeometryBranches(t *testing.T) {
	srv := serveJPEG(t, 600, 400, color.RGBA{R: 40, G: 80, B: 120, A: 255})
	m := &models.Movie{ID: "POSTER-001", Poster: models.PosterState{CoverURL: srv.URL + "/cover.jpg", ShouldCropPoster: true}}
	fs, p, statErr := afero.NewMemMapFs(), nativePath("/output/POSTER-001-poster.jpg"), errors.New("poster stat failed")
	mustWrite(t, fs, p, "existing")
	res, err := NewDownloader(srv.Client(), fs, posterCfg(), nil).downloadPoster(context.Background(), m, "/output", nil)
	require.True(t, err == nil && !res.Downloaded && res.LocalPath == p)
	res, err = NewDownloader(srv.Client(), newStatErrorFS(afero.NewMemMapFs(), "/output/POSTER-001-poster.jpg", statErr), posterCfg(), nil).downloadPoster(context.Background(), m, "/output", nil, true)
	require.True(t, errors.Is(err, statErr) && !res.Downloaded)

	twoTone := twoToneSourceBytes(t)
	trunc := twoTone[:len(twoTone)/3]
	ts, hits := serveBytes(t, "image/jpeg", trunc)
	res, err = newMemDL(http.DefaultClient, posterCfg()).downloadPoster(context.Background(), cropMovie("IPX-535", ts.URL+"/c.jpg", &models.CropBounds{Width: 0.4, Height: 1.0, SourceAspect: 1000.0 / 600.0, SourceFingerprint: assetidentity.FromBytes(trunc).Fingerprint}, true), t.TempDir(), nil)
	assert.True(t, err != nil && !res.Downloaded && hits.Load() == 1)

	ts2, _ := serveBytes(t, "image/jpeg", twoTone)
	fs2 := afero.NewMemMapFs()
	res, err = NewDownloader(http.DefaultClient, fs2, posterCfg(), nil).downloadPoster(context.Background(), cropMovie("IPX-535", ts2.URL+"/c.jpg", &models.CropBounds{X: 0.5, Y: 0.5, Width: 0.0001, Height: 0.0001, SourceAspect: 1000.0 / 600.0, SourceFingerprint: assetidentity.FromBytes(twoTone).Fingerprint}, true), t.TempDir(), nil)
	require.True(t, err == nil && res.Downloaded)
	img, w, _ := decodeResultPoster(t, fs2, res.LocalPath)
	assert.True(t, w >= 469 && w <= 475 && sampleLuma(img, 0.5, 0.5) > 215.0)

	base, raw := afero.NewMemMapFs(), []byte("definitely not jpeg")
	ts3, _ := serveBytes(t, "application/octet-stream", raw)
	fs3 := failRenameWhen(base, func(_, d string) bool { return strings.HasSuffix(d, "-poster.jpg") }, errors.New("rename blocked"))
	res, err = NewDownloader(http.DefaultClient, fs3, posterCfg(), nil).downloadPoster(context.Background(), cropMovie("IPX-535", ts3.URL+"/p.jpg", &models.CropBounds{Width: 0.4, Height: 1, SourceAspect: 1000.0 / 600.0, SourceFingerprint: assetidentity.FromBytes(raw).Fingerprint}, false), t.TempDir(), nil)
	require.True(t, err != nil && !res.Downloaded && res.LocalPath == "" && res.Size == 0)
}

func TestDownloadPoster_RecropIdentityAndBoundedVerification(t *testing.T) {
	a, b := encodeSolidJPEG(t, 1000, 600, color.RGBA{R: 20, A: 255}), encodeSolidJPEG(t, 1000, 600, color.RGBA{G: 220, A: 255})
	fp := assetidentity.FromBytes(a).Fingerprint
	src := twoToneSourceBytes(t)
	srv, _ := serveBytes(t, "image/jpeg", src)
	root, fs := t.TempDir(), afero.NewMemMapFs()
	m := cropMovie("IPX-535", srv.URL+"/poster.jpg", &models.CropBounds{Width: .4, Height: 1}, true)
	m.Poster.CoverURL = srv.URL + "/cover.jpg"
	d := NewDownloader(http.DefaultClient, fs, posterCfg(), nil)
	d.config.DownloadCover, d.config.FanartFormat = true, "<ID>-fanart.jpg"
	out, err := d.Download(context.Background(), DownloadCmd{Movie: m, DestDir: root})
	coverP := filepath.Join(root, "IPX-535-fanart.jpg")
	require.True(t, errors.Is(err, ErrPosterRecropRequired) && len(out.CreatedPaths) == 1 && out.CreatedPaths[0] == coverP && len(out.DownloadedPaths) == 1 && out.DownloadedPaths[0] == coverP)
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

	cause := errors.New("source measurement unavailable")
	for _, tc := range []struct {
		fp               string
		src              []byte
		reason           PosterRecropReason
		openErr, readErr error
	}{
		{"", a, SourceFingerprintMissing, nil, nil},
		{"abc", a, SourceFingerprintInvalid, nil, nil},
		{strings.Repeat("g", 64), a, SourceFingerprintInvalid, nil, nil},
		{fp, a, "", nil, nil},
		{strings.ToUpper(fp), a, "", nil, nil},
		{fp, b, SourceFingerprintMismatch, nil, nil},
		{fp, a, SourceIdentityUnavailable, cause, nil},
		{fp, a, SourceIdentityUnavailable, nil, cause},
	} {
		r2, base := t.TempDir(), afero.NewMemMapFs()
		fsH := newOpenFS(base, func(n string) (afero.File, error) {
			if !strings.HasSuffix(n, ".full.tmp") {
				return base.Open(n)
			}
			if tc.openErr != nil {
				return nil, tc.openErr
			}
			f, oerr := base.Open(n)
			if oerr != nil || tc.readErr == nil {
				return f, oerr
			}
			return &hookFile{File: f, read: func([]byte) (int, error) { return 0, tc.readErr }}, nil
		})
		s2, hits := serveBytes(t, "image/jpeg", tc.src)
		bounds := &models.CropBounds{Width: .4, Height: 1, SourceAspect: 1000.0 / 600, SourceFingerprint: tc.fp}
		mv := cropMovie("IPX-535", s2.URL+"/source.jpg", bounds, true)
		before, logs := mv.Clone(), captureLogs(t)
		res, rerr := NewDownloader(http.DefaultClient, fsH, posterCfg(), nil).downloadPoster(context.Background(), mv, r2, nil)
		require.Equal(t, before, mv)
		wantHits := int32(1)
		if tc.reason == "" {
			require.True(t, rerr == nil && res.Downloaded)
			img, w, h := decodeResultPoster(t, base, res.LocalPath)
			require.True(t, w == 400 && h == 600 && sampleLuma(img, .5, .5) < 40.0)
		} else {
			requireIdentityRefusal(t, res, rerr, tc.reason, bounds)
			entries, _ := afero.ReadDir(base, r2)
			require.True(t, strings.Contains(logs.String(), "reason="+string(tc.reason)) && len(entries) == 0 && (tc.reason != SourceIdentityUnavailable || errors.Is(rerr, cause)))
			if tc.reason == SourceFingerprintMissing || tc.reason == SourceFingerprintInvalid {
				wantHits = 0
			}
		}
		require.Equal(t, wantHits, hits.Load())
	}

	stub(t, &maxPosterVerifyBytes, int64(64))
	sb, hits := serveBytes(t, "image/jpeg", a)
	bounds := &models.CropBounds{Width: .4, Height: 1, SourceAspect: 1000.0 / 600, SourceFingerprint: fp}
	res, err := newMemDL(http.DefaultClient, posterCfg()).downloadPoster(context.Background(), cropMovie("IPX-535", sb.URL, bounds, false), t.TempDir(), nil)
	requireIdentityRefusal(t, res, err, SourceIdentityUnavailable, bounds)
	require.Equal(t, int32(1), hits.Load())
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
		if f.calls++; f.calls == f.fireOn {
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

func TestDownloadPosterW47_W66_W67_CandidateSwapRefused(t *testing.T) {
	twoTone := twoToneSourceBytes(t)
	srv, _ := serveBytes(t, "image/jpeg", twoTone)
	for _, tc := range []struct {
		id, sfx      string
		fireOn, w, h int
		bounds       *models.CropBounds
		useRoot      bool
	}{
		{"W66-PROMOTE", ".crop.tmp", 2, 472, 600, nil, false},
		{"W67-FULL", ".full.tmp", 4, 1000, 600, &models.CropBounds{Width: 0.5, Height: 1, SourceAspect: 0.5, SourceFingerprint: assetidentity.FromBytes(twoTone).Fingerprint}, true},
		{"W47-CREATE", ".crop.tmp", 2, 472, 600, nil, false},
	} {
		base, dir, plant := afero.NewMemMapFs(), "/output", []byte("foreign substitute")
		if tc.useRoot {
			dir = t.TempDir()
		}
		fsW, m := &suffixSwapFS{Fs: base, suffix: tc.sfx, fireOn: tc.fireOn, plant: plant}, cropMovie(tc.id, srv.URL+"/cover.jpg", tc.bounds, tc.bounds == nil)
		dest := filepath.Join(dir, filepath.Base(posterDest(NewDownloader(nil, base, posterCfg(), nil), m, "/output")))
		logs := captureLogs(t)
		_, err := NewDownloader(srv.Client(), fsW, posterCfg(), nil).downloadPoster(context.Background(), m, dir, nil, true)
		require.True(t, errors.Is(err, errStagedInputSubstituted) && fsW.swapped && fsW.swapErr == nil && strings.Contains(logs.String(), "substitute preserved"))
		requireMissing(t, base, dest)
		require.Equal(t, plant, mustRead(t, base, fsW.candidate))
		require.ElementsMatch(t, []string{filepath.Base(fsW.candidate), filepath.Base(fsW.candidate) + ".hidden"}, dirNames(t, base, filepath.Dir(dest)))
		_, w, h := decodeResultPoster(t, base, fsW.candidate+".hidden")
		require.True(t, w >= tc.w-3 && w <= tc.w+3 && h == tc.h)
	}
	for _, tc := range []struct {
		mode  string
		wantW int
	}{{"legacy", 472}, {"center", 400}, {"fit", 1000}} {
		base, plant := afero.NewMemMapFs(), []byte("w47 replace substitute")
		fsW, m := &suffixSwapFS{Fs: base, suffix: ".crop.tmp", fireOn: 3, plant: plant}, cropMovie("W47-REPLACE", srv.URL+"/cover.jpg", nil, true)
		dest := posterDest(NewDownloader(nil, base, posterCfg(), nil), m, "/output")
		mustWriteAll(t, base, dest, "pre-existing poster bytes")
		logs, rec := captureLogs(t), &mockLedger{}
		d := NewDownloader(srv.Client(), fsW, posterCfg(), nil)
		d.config.PosterFallbackMode = tc.mode
		res, err := d.downloadPoster(context.Background(), m, "/output", nil, true, nil, downloadLedger{opID: "w47-replace", recorder: rec})
		require.True(t, errors.Is(err, errStagedInputSubstituted) && !res.Downloaded && !res.Replaced && !res.Skipped && len(rec.get()) == 0 && len(rec.getReleased()) == 1 && strings.Contains(logs.String(), "no longer names the crop/write-produced object"))
		requireBody(t, base, dest, "pre-existing poster bytes")
		require.Equal(t, plant, mustRead(t, base, fsW.candidate))
		requireMissing(t, base, rec.getReleased()[0].backupPath)
		_, w, _ := decodeResultPoster(t, base, fsW.candidate+".hidden")
		require.InDelta(t, tc.wantW, w, 3)
	}
}

func TestBindCandidateProvenanceW66_ProducerRecordGate(t *testing.T) {
	for _, fs := range []afero.Fs{afero.NewOsFs(), afero.NewMemMapFs()} {
		cand := "/candidate"
		if _, isOS := fs.(*afero.OsFs); isOS {
			cand = filepath.Join(t.TempDir(), "poster.jpg.crop.tmp")
		}
		mustWrite(t, fs, cand, "cropped candidate")
		prod := captureInstalledDestIdentity(fs, cand)
		require.NoError(t, fs.Rename(cand, cand+".hidden"))
		mustWrite(t, fs, cand, "foreign substitute of different length")
		prov, err := bindCandidateProvenance(fs, cand, prod)
		require.True(t, errors.Is(err, errStagedInputSubstituted) && !prov.identity.known && prov.handle == nil)
		requireBody(t, fs, cand, "foreign substitute of different length")
	}
	base := afero.NewMemMapFs()
	mustWrite(t, base, "/candidate", "cropped")
	prov, err := bindCandidateProvenance(newLstatFailFS(newSubstFS(base), errors.New("w57")), "/candidate", captureInstalledDestIdentity(base, "/candidate"))
	require.True(t, errors.Is(err, errStagedInputSubstituted) && !prov.identity.known && prov.handle == nil)
}

func TestDownloadPosterW42_W51_W53_PromoteLegs(t *testing.T) {
	jsrv, base := serveJPEG(t, 600, 400, color.RGBA{A: 255}), afero.NewOsFs()
	dir, m := t.TempDir(), cropMovie("W51-COLLIDE", jsrv.URL+"/p.jpg", nil, true)
	dest := posterDest(NewDownloader(nil, base, posterCfg(), nil), m, dir)
	var fired atomic.Bool
	var seen atomic.Int32
	fs := newStatFS(base, func(n string) (os.FileInfo, error) {
		if pathEq(n, dest) && seen.Add(1) >= 2 && fired.CompareAndSwap(false, true) {
			if err := afero.WriteFile(base, dest, []byte("racer"), 0o644); err != nil {
				return nil, err
			}
		}
		return base.Stat(n)
	})
	logs := captureLogs(t)
	res, err := NewDownloader(jsrv.Client(), fs, posterCfg(), nil).downloadPoster(context.Background(), m, dir, nil)
	require.True(t, err == nil && fired.Load() && !res.Downloaded && res.LocalPath == dest && strings.Contains(logs.String(), "keeping the existing artwork"))
	requireBodyOS(t, dest, "racer")

	dir2, m2 := t.TempDir(), cropMovie("W51-COMPLETED", jsrv.URL+"/p.jpg", nil, true)
	d2 := posterDest(NewDownloader(nil, base, posterCfg(), nil), m2, dir2)
	var f2 atomic.Bool
	fs2 := newRenameFS(base, func(o, n string) error {
		if pathEq(n, d2) && strings.Contains(o, ".crop.tmp") {
			f2.Store(true)
			return errors.Join(fsutil.ErrPublishNoReplaceStagedUnverified, fsutil.ErrPublishCompleted)
		}
		return base.Rename(o, n)
	})
	logs2 := captureLogs(t)
	res2, err := NewDownloader(jsrv.Client(), fs2, posterCfg(), nil).downloadPoster(context.Background(), m2, dir2, nil)
	require.True(t, err == nil && f2.Load() && res2.Downloaded && !res2.Replaced && strings.Contains(logs2.String(), "completed despite"))

	ts, _ := serveBytes(t, "image/jpeg", twoToneSourceBytes(t))
	mb := afero.NewMemMapFs()
	m3 := cropMovie("W42-BENIGN", ts.URL+"/c.jpg", nil, true)
	d3 := posterDest(NewDownloader(nil, mb, posterCfg(), nil), m3, "/output")
	res3, err := NewDownloader(ts.Client(), newPublishCompletedRenameFS(mb, d3, fmt.Errorf("pub: %w", fsutil.ErrPublishCompleted)), posterCfg(), nil).downloadPoster(context.Background(), m3, "/output", nil, true)
	_, w, _ := decodeResultPoster(t, mb, d3)
	require.True(t, err == nil && res3.Downloaded && !res3.Replaced && w >= 469 && w <= 475)

	prev := bindCandidateProvenanceFn
	stub(t, &bindCandidateProvenanceFn, func(f afero.Fs, c string, prod installedDestIdentity) (stagedInstallProvenance, error) {
		if strings.HasSuffix(c, ".crop.tmp") {
			mustWrite(t, f, c, "substitute")
			return stagedInstallProvenance{}, errStagedInputSubstituted
		}
		return prev(f, c, prod)
	})
	logs3 := captureLogs(t)
	_, err = NewDownloader(jsrv.Client(), base, posterCfg(), nil).downloadPoster(context.Background(), cropMovie("W53-BSUB", jsrv.URL+"/p.jpg", nil, true), dir, nil)
	require.True(t, errors.Is(err, errStagedInputSubstituted) && strings.Contains(logs3.String(), "substitute preserved"))

	m4 := cropMovie("W53-OVF", jsrv.URL+"/p.jpg", nil, true)
	d4 := posterDest(NewDownloader(nil, base, posterCfg(), nil), m4, dir)
	mustWriteOS(t, d4, "existing artwork")
	bindCandidateProvenanceFn = func(afero.Fs, string, installedDestIdentity) (stagedInstallProvenance, error) {
		return stagedInstallProvenance{}, errCandidateProvenanceUnprobeable
	}
	_, err = NewDownloader(jsrv.Client(), base, posterCfg(), nil).downloadPoster(context.Background(), m4, dir, nil, true)
	require.ErrorIs(t, err, errCandidateProvenanceUnprobeable)
	requireBodyOS(t, d4, "existing artwork")
}

func TestPromotePosterCandidateW53(t *testing.T) {
	a, b := nextStagedRepublishOrdinal(), nextStagedRepublishOrdinal()
	require.Greater(t, b, a)
	stage := func() (afero.Fs, string, string) {
		dir := t.TempDir()
		c, d := filepath.Join(dir, "poster.jpg.crop.tmp"), filepath.Join(dir, "poster.jpg")
		mustWriteOS(t, c, "cropped candidate")
		return afero.NewOsFs(), c, d
	}
	fs, c, d := stage()
	out, err := promotePosterCandidateNoReplace(fs, c, d, captureInstalledDestIdentity(fs, c))
	require.True(t, err == nil && out == promotePosterCandidateSucceeded)
	requireBodyOS(t, d, "cropped candidate")

	fs, c, d = stage()
	mustWriteOS(t, d, "racer")
	out, err = promotePosterCandidateNoReplace(fs, c, d, captureInstalledDestIdentity(fs, c))
	require.True(t, err == nil && out == promotePosterCandidateCollision)
	requireBodyOS(t, d, "racer")

	prevPub := publishStagedBoundFn
	for _, e := range []error{fsutil.ErrPublishStagedVerify, fsutil.ErrPublishStagedIdentityBreak} {
		fs, c, d = stage()
		publishStagedBoundFn = func(p fsutil.StagedPublish) (os.FileInfo, error) {
			if p.Handle != nil {
				_ = p.Handle.Close()
			}
			return nil, e
		}
		out, err = promotePosterCandidateNoReplace(fs, c, d, captureInstalledDestIdentity(fs, c))
		publishStagedBoundFn = prevPub
		require.True(t, errors.Is(err, errStagedInputSubstituted) && out == promotePosterCandidateRetained)
	}
	out, err = promotePosterCandidateNoReplace(afero.NewMemMapFs(), "/missing", "/missing-dest", installedDestIdentity{})
	require.True(t, errors.Is(err, errCandidateProvenanceUnprobeable) && out == promotePosterCandidateRetained)
	fs, c, d = stage()
	out, err = promotePosterCandidateNoReplace(failOpenFileWhen(fs, func(string, int) bool { return true }, errors.New("w")), c, d, captureInstalledDestIdentity(fs, c))
	require.True(t, errors.Is(err, errStagedInputSubstituted) && out == promotePosterCandidateRetained)
}

func TestW68_CropProducerAndCompletedWithIdentity(t *testing.T) {
	for _, mode := range []string{"legacy", "center", "fit"} {
		fs, dir := afero.NewOsFs(), t.TempDir()
		cover, poster := filepath.Join(dir, "cover.jpg"), filepath.Join(dir, "poster.jpg")
		require.NoError(t, os.WriteFile(cover, encodeSolidJPEG(t, 1000, 600, color.RGBA{255, 255, 255, 255}), 0o644))
		var mu sync.Mutex
		swapped := false
		swapFs := newLstatFS(fs, func(n string) (os.FileInfo, bool, error) {
			mu.Lock()
			if !swapped && pathEq(n, poster) {
				swapped = true
				_ = fs.Rename(n, n+".hidden")
				mustWrite(t, fs, n, "w68 substitute")
			}
			mu.Unlock()
			return baseLstat(fs, n)
		})
		info, err := imageutil.RenderPosterFromCover(swapFs, cover, poster, 0, mode)
		prod := installedIdentityFromFileInfo(info)
		require.True(t, err == nil && !swapped && prod.known && prod.hasDevIno == (runtime.GOOS != "windows"))
		prov, berr := bindCandidateProvenance(swapFs, poster, prod)
		require.True(t, errors.Is(berr, errStagedInputSubstituted) && !prov.identity.known && prov.handle == nil)
		requireBodyOS(t, poster, "w68 substitute")
	}
	stub(t, &publishStagedBoundFn, func(p fsutil.StagedPublish) (os.FileInfo, error) {
		data, err := afero.ReadFile(p.FS, p.Staged)
		require.NoError(t, err)
		require.NoError(t, afero.WriteFile(p.FS, p.Dest, data, 0o644))
		_ = p.FS.Remove(p.Staged)
		if p.Handle != nil {
			_ = p.Handle.Close()
		}
		info, _ := lstatBackupCandidate(p.FS, p.Dest)
		return frozenFileInfo{FileInfo: info, size: info.Size(), modTime: info.ModTime()}, fmt.Errorf("times failed: %w", fsutil.ErrPublishCompleted)
	})
	srv, _ := serveBytes(t, "application/octet-stream", []byte("w68-poster-bytes"))
	base, dest, logs := afero.NewMemMapFs(), "/output/W68-ID/poster.jpg", captureLogs(t)
	res, err := NewDownloader(srv.Client(), base, &Config{}, nil).download(context.Background(), srv.URL+"/p.jpg", dest, MediaTypePoster, true)
	require.True(t, err == nil && res.Downloaded && !res.Replaced && res.producerIdentity.known && destStillHoldsInstalledObject(base, dest, res.producerIdentity) && strings.Contains(logs.String(), "left in place"))
	requireBody(t, base, dest, "w68-poster-bytes")

	fs := afero.NewMemMapFs()
	staged, d2, prov := stageWithHandle(t, fs, "/w68-replace", "new bytes from cdn")
	mustWrite(t, fs, d2, "old bytes on disk")
	rec := &mockLedger{}
	var id installedDestIdentity
	skipped, replaced, err := newLockedDownloader(fs).installOverwritingIdentity(context.Background(), staged, d2, downloadLedger{opID: "w68-rep", recorder: rec}, &id, prov)
	require.True(t, err == nil && !skipped && replaced && id.known && destStillHoldsInstalledObject(fs, d2, id) && len(rec.get()) == 1)
	requireBody(t, fs, d2, "new bytes from cdn")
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
		wantName                      string
		credited, firstName, japanese bool
		credit                        models.MovieCredit
	}{
		{"Stage Alias", true, true, false, models.MovieCredit{CreditedName: "Stage Alias"}},
		{"Momo Sakura", false, true, false, models.MovieCredit{CreditedName: "Stage Alias"}},
		{"Sakura Momo", false, false, false, models.MovieCredit{CreditedName: "Stage Alias"}},
		{"Director Pick", false, true, false, models.MovieCredit{CreditedName: "Stage Alias", UserOverride: true, OverrideName: "Director Pick"}},
		{"Momo Sakura", true, true, false, models.MovieCredit{CreditedName: "Stage Alias", DisplayForceCanonical: true}},
		{"さくらもも", false, true, true, models.MovieCredit{CreditedName: "Stage Alias"}},
	} {
		mu.Lock()
		reqs = nil
		mu.Unlock()
		cr := tt.credit
		cr.ActressID, cr.Actress, cr.ReportedThumbURL = canon.ID, &canon, srv.URL+"/reported.jpg"
		m, dir := &models.Movie{ContentID: "image-parity", ID: "IMAGE-PARITY", Title: "Parity", Actresses: []models.Actress{canon}, Credits: []models.MovieCredit{cr}}, t.TempDir()
		cfg := &Config{ActorJapaneseNames: tt.japanese, ActorFirstNameOrder: tt.firstName, UseCreditedName: tt.credited, UserAgent: "test", DownloadActress: true, MediaFormatConfig: organizer.MediaFormatConfig{ActressFolder: ".actors", ActressFormat: "<ACTORNAME>.jpg"}}
		res, err := NewDownloader(http.DefaultClient, afero.NewOsFs(), cfg, nil).downloadActressImages(context.Background(), m, dir)
		mu.Lock()
		gotReqs := append([]string(nil), reqs...)
		mu.Unlock()
		require.True(t, err == nil && len(res) == 1 && res[0].Downloaded && filepath.Base(res[0].LocalPath) == tt.wantName+".jpg" && len(gotReqs) == 1 && gotReqs[0] == "/canonical.jpg")
		require.NoError(t, nfo.NewGenerator(afero.NewOsFs(), &nfo.Config{FilenameTemplate: "movie.nfo", FirstNameOrder: tt.firstName, ActressLanguageJA: tt.japanese, UseCreditedName: tt.credited}).Generate(context.Background(), m, dir, "", "", nil))
		require.Contains(t, string(mustReadOS(t, filepath.Join(dir, "movie.nfo"))), "<name>"+tt.wantName+"</name>")
	}
}

func TestPR260ActressImageCreditEligibilityAndLegacyFallback(t *testing.T) {
	srv, _ := serveBytes(t, "image/jpeg", []byte("image"))
	v := models.Actress{ID: 1, FirstName: "Visible", LastName: "Person", ThumbURL: srv.URL + "/visible.jpg", Verified: true}
	c := models.Actress{ID: 2, FirstName: "Hidden", LastName: "Candidate", ThumbURL: srv.URL + "/candidate.jpg", AmbiguityQuarantined: true}
	for _, tt := range []struct {
		m                           *models.Movie
		wantFiles, wantNFO, denyNFO []string
	}{
		{&models.Movie{ID: "EXCL", Actresses: []models.Actress{v, c}, Credits: []models.MovieCredit{{ActressID: v.ID, Actress: &v, Suppressed: true}, {ActressID: c.ID, Actress: &c}}}, nil, nil, []string{"Visible Person", "Hidden Candidate"}},
		{&models.Movie{ID: "UNRES", Actresses: []models.Actress{v}, Credits: []models.MovieCredit{{ActressID: c.ID, Actress: &c, CreditedName: "Reported Candidate"}}}, nil, nil, []string{"Visible Person", "Reported Candidate"}},
		{&models.Movie{ID: "BC", Credits: []models.MovieCredit{{Actress: &models.Actress{ID: 3, ThumbURL: srv.URL + "/b.jpg", Verified: true}}}}, nil, nil, nil},
		{&models.Movie{ID: "BL", Actresses: []models.Actress{{ID: 4, ThumbURL: srv.URL + "/bl.jpg", Verified: true}}}, nil, nil, nil},
		{&models.Movie{ID: "LEG", Actresses: []models.Actress{v}}, []string{"Visible Person.jpg"}, []string{"Visible Person"}, nil},
	} {
		dir := t.TempDir()
		cfg := &Config{ActorFirstNameOrder: true, UnknownActressMode: models.UnknownActressModeSkip, DownloadActress: true, MediaFormatConfig: organizer.MediaFormatConfig{ActressFolder: ".actors", ActressFormat: "<ACTORNAME>.jpg"}}
		res, err := NewDownloader(http.DefaultClient, afero.NewOsFs(), cfg, nil).downloadActressImages(context.Background(), tt.m, dir)
		require.NoError(t, err)
		got := make([]string, len(res))
		for i, r := range res {
			got[i] = filepath.Base(r.LocalPath)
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
	}
}
