package poster

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func jpegBytes(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90})
	return buf.Bytes()
}

func renameFailFS(base afero.Fs, fail func(old, new string) bool) afero.Fs {
	return &hookFS{
		Fs: base,
		onRename: func(o, n string) error {
			if fail(filepath.ToSlash(o), filepath.ToSlash(n)) {
				return errors.New("rename wedged")
			}
			return base.Rename(o, n)
		},
	}
}

func statFailFS(base afero.Fs, path string) afero.Fs {
	return &hookFS{
		Fs: base,
		onStat: func(n string) (os.FileInfo, error) {
			if filepath.ToSlash(n) == filepath.ToSlash(path) {
				return nil, os.ErrPermission
			}
			return base.Stat(n)
		},
	}
}

// Parking failure: an existing full leg whose park rename wedges aborts the
// download BEFORE any byte damage — canon untouched.
func TestDownloadFromURL_ParkFailureAbortsClean(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegBytes(300, 400))
	}))
	defer srv.Close()
	base := afero.NewMemMapFs()
	dir := "/tmp/javinizer-test/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/BAD-2-full.jpg", []byte("originalfull"), 0o644))
	fs := renameFailFS(base, func(_, n string) bool { return strings.HasSuffix(n, ".dlbak") })
	pm := NewPosterManager(fs, "/tmp/javinizer-test", srv.Client(), 0).WithSSRFCheck(func(_ string) error { return nil })
	_, err := pm.DownloadFromURL(context.Background(), "job1", "BAD-2", srv.URL+"/img.jpg", "", "")
	require.ErrorContains(t, err, "failed to park previous full poster")
	got, rerr := afero.ReadFile(base, dir+"/BAD-2-full.jpg")
	require.NoError(t, rerr)
	assert.Equal(t, "originalfull", string(got), "untouched when parking fails")
}

// audit F-R4-6: the crop-park failure ALSO wedges the full-leg restore → the
// warn arc fires (no silent swallow) and the parked originals stay on disk.
func TestDownloadFromURL_CropParkFailureRestoreWarns(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegBytes(300, 400))
	}))
	defer srv.Close()
	base := afero.NewMemMapFs()
	dir := "/tmp/javinizer-test/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/BAD-5-full.jpg", []byte("origfull"), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/BAD-5.jpg", []byte("origcrop"), 0o644))
	wedged := func(o, n string) bool {
		return (strings.Contains(n, "BAD-5.jpg.") && strings.HasSuffix(n, ".dlbak")) ||
			(strings.HasSuffix(o, ".dlbak") && n == filepath.ToSlash(dir)+"/BAD-5-full.jpg")
	}
	fs := renameFailFS(base, wedged)
	pm := NewPosterManager(fs, "/tmp/javinizer-test", srv.Client(), 0).WithSSRFCheck(func(_ string) error { return nil })
	_, err := pm.DownloadFromURL(context.Background(), "job1", "BAD-5", srv.URL+"/img.jpg", "", "")
	require.ErrorContains(t, err, "failed to park previous cropped poster")
	baks, bakErr := afero.Glob(base, dir+"/BAD-5-full.jpg.*.dlbak")
	require.NoError(t, bakErr)
	assert.Len(t, baks, 1, "full park survives its wedged restore")
}

// Failure-path restore warns: copy fails AND the deferred restores wedge —
// logged, not swallowed; parked originals stay for salvage.
func TestDownloadFromURL_DeferRestoreWarns(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte("not an image"))
	}))
	defer srv.Close()
	base := afero.NewMemMapFs()
	dir := "/tmp/javinizer-test/posters/job2"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/BAD-6-full.jpg", []byte("origfull"), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/BAD-6.jpg", []byte("origcrop"), 0o644))
	fs := &hookFS{
		Fs: base,
		onCreate: func(n string) (afero.File, error) {
			if strings.HasSuffix(filepath.ToSlash(n), "BAD-6.jpg") {
				return nil, errors.New("create wedged")
			}
			return base.Create(n)
		},
		onRename: func(o, n string) error {
			if strings.HasSuffix(filepath.ToSlash(o), ".dlbak") && (filepath.ToSlash(n) == filepath.ToSlash(dir)+"/BAD-6-full.jpg" || filepath.ToSlash(n) == filepath.ToSlash(dir)+"/BAD-6.jpg") {
				return errors.New("rename wedged")
			}
			return base.Rename(o, n)
		},
	}
	pm := NewPosterManager(fs, "/tmp/javinizer-test", srv.Client(), 0).WithSSRFCheck(func(_ string) error { return nil })
	_, err := pm.DownloadFromURL(context.Background(), "job2", "BAD-6", srv.URL+"/img.jpg", "", "")
	require.Error(t, err)
	for _, pattern := range []string{dir + "/BAD-6-full.jpg.*.dlbak", dir + "/BAD-6.jpg.*.dlbak"} {
		baks, stErr := afero.Glob(base, pattern)
		require.NoError(t, stErr)
		assert.Len(t, baks, 1, "wedged restore keeps the parked original: %s", pattern)
	}
}

// local codex review P1 (full leg): an UNDECIDABLE stat on the canonical full
// poster must refuse the download outright — treating it as absence would
// remove/replace healthy bytes nothing parked.
func TestDownloadFromURL_FullStatErrorRefusesDownload(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegBytes(300, 400))
	}))
	defer srv.Close()
	base := afero.NewMemMapFs()
	dir := "/tmp/javinizer-test/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/FULLST-1-full.jpg", []byte("originalfull"), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/FULLST-1.jpg", []byte("originalcrop"), 0o644))
	fs := statFailFS(base, dir+"/FULLST-1-full.jpg")
	pm := NewPosterManager(fs, "/tmp/javinizer-test", srv.Client(), 0).WithSSRFCheck(func(_ string) error { return nil })

	_, err := pm.DownloadFromURL(context.Background(), "job1", "FULLST-1", srv.URL+"/img.jpg", "", "")
	require.ErrorContains(t, err, "failed to inspect previous full poster")
	full, ferr := afero.ReadFile(base, dir+"/FULLST-1-full.jpg")
	require.NoError(t, ferr)
	assert.Equal(t, "originalfull", string(full), "canon untouched on undecidable stat")
	crop, cerr := afero.ReadFile(base, dir+"/FULLST-1.jpg")
	require.NoError(t, cerr)
	assert.Equal(t, "originalcrop", string(crop), "crop leg untouched on undecidable stat")
	entries, _ := afero.ReadDir(base, dir)
	for _, e := range entries {
		assert.False(t, strings.HasSuffix(e.Name(), ".dlbak"), "no stray parked leg: %s", e.Name())
	}
}

// local-review coverage: finalize wedges AND the parked restore wedges too —
// the error surfaces and the original stays parked for salvage.
func TestDownloadFromURL_FinalizeFailureRestoreAlsoFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegBytes(300, 400))
	}))
	defer srv.Close()
	base := afero.NewMemMapFs()
	dir := "/tmp/javinizer-test/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/FIN-2-full.jpg", []byte("originalfull"), 0o644))
	// Every rename landing ON the canonical full name fails: the finalize and
	// the subsequent restore attempt alike.
	fs := renameFailFS(base, func(_, n string) bool { return strings.HasSuffix(n, "/FIN-2-full.jpg") })
	pm := NewPosterManager(fs, "/tmp/javinizer-test", srv.Client(), 0).WithSSRFCheck(func(_ string) error { return nil })

	_, err := pm.DownloadFromURL(context.Background(), "job1", "FIN-2", srv.URL+"/img.jpg", "", "")
	require.ErrorContains(t, err, "failed to finalize image download")
	_, cErr := base.Stat(dir + "/FIN-2-full.jpg")
	assert.Error(t, cErr, "canon removed pre-finalize; restore wedged — absent")
	baks, bakErr := afero.Glob(base, dir+"/FIN-2-full.jpg.*.dlbak")
	require.NoError(t, bakErr)
	assert.Len(t, baks, 1, "parked original retained for salvage")
}

// local-review coverage: the undecidable-crop-stat arm whose restore rename
// ALSO wedges still refuses the download and keeps the healthy crop canon.
func TestDownloadFromURL_CropStatErrorRestoreAlsoFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegBytes(300, 400))
	}))
	defer srv.Close()
	base := afero.NewMemMapFs()
	dir := "/tmp/javinizer-test/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/CST-2-full.jpg", []byte("originalfull"), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/CST-2.jpg", []byte("originalcrop"), 0o644))
	inner := renameFailFS(base, func(o, _ string) bool { return strings.HasSuffix(o, ".dlbak") })
	fs := statFailFS(inner, dir+"/CST-2.jpg")
	pm := NewPosterManager(fs, "/tmp/javinizer-test", srv.Client(), 0).WithSSRFCheck(func(_ string) error { return nil })

	_, err := pm.DownloadFromURL(context.Background(), "job1", "CST-2", srv.URL+"/img.jpg", "", "")
	require.ErrorContains(t, err, "failed to inspect previous cropped poster")
	crop, cerr := afero.ReadFile(base, dir+"/CST-2.jpg")
	require.NoError(t, cerr)
	assert.Equal(t, "originalcrop", string(crop), "healthy crop canon never touched")
	baks, bakErr := afero.Glob(base, dir+"/CST-2-full.jpg.*.dlbak")
	require.NoError(t, bakErr)
	assert.Len(t, baks, 1, "restore wedged — parked full leg retained for salvage")
}
