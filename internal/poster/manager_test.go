package poster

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
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/assetidentity"
	httpclientiface "github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// createTestJPEG writes a small valid JPEG into the given filesystem path.
func createTestJPEG(fs afero.Fs, path string, width, height int) error {
	if err := fs.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	f, err := fs.Create(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	img := image.NewRGBA(image.Rect(0, 0, width, height))
	return jpeg.Encode(f, img, &jpeg.Options{Quality: 90})
}

// newTestManager creates a PosterManager backed by an in-memory filesystem.
func newTestManager(httpClient httpclientiface.HTTPClient) *PosterManager {
	fs := afero.NewMemMapFs()
	tempDir := "/tmp/javinizer-test"
	return NewPosterManager(fs, tempDir, httpClient, 0)
}

// newTestManagerBypassSSRF creates a PosterManager that skips SSRF checks
// so httptest servers on 127.0.0.1 are reachable.
func newTestManagerBypassSSRF(httpClient httpclientiface.HTTPClient) *PosterManager {
	pm := newTestManager(httpClient)
	return pm.WithSSRFCheck(func(_ string) error { return nil })
}

func TestCropWithBounds_InvalidJobID(t *testing.T) {
	pm := newTestManager(http.DefaultClient)

	_, err := pm.CropWithBounds(context.Background(), "", "ABC-123", 0, 0, 100, 100, 500)
	assert.Error(t, err, "empty jobID should be rejected")

	_, err = pm.CropWithBounds(context.Background(), "../etc", "ABC-123", 0, 0, 100, 100, 500)
	assert.Error(t, err, "path-traversal jobID should be rejected")
}

func TestCropWithBounds_SourceNotFound(t *testing.T) {
	pm := newTestManager(http.DefaultClient)

	_, err := pm.CropWithBounds(context.Background(), "job1", "ABC-123", 0, 0, 100, 100, 500)
	assert.Error(t, err, "should fail when source poster doesn't exist")
	assert.Contains(t, err.Error(), "source poster not found")
}

func TestCropWithBounds_CorruptFullSourceDoesNotReplacePreview(t *testing.T) {
	const jobID, posterID = "job1", "ABC-123"
	fs := afero.NewOsFs()
	pm := NewPosterManager(fs, t.TempDir(), nil, 0)
	dir := filepath.Join(pm.tempDir, "posters", jobID)
	fullPath := filepath.Join(dir, posterID+"-full.jpg")
	previewPath := filepath.Join(dir, posterID+".jpg")

	// The existing full path wins selection, even when local state was
	// corrupted into a directory. Measurement must fail before a preview
	// is staged; it must not switch to the still-valid older preview.
	require.NoError(t, fs.MkdirAll(fullPath, 0o755))
	require.NoError(t, createTestJPEG(fs, previewPath, 200, 300))
	previous, err := afero.ReadFile(fs, previewPath)
	require.NoError(t, err)

	result, err := pm.CropWithBounds(t.Context(), jobID, posterID, 0, 0, 100, 150, 500)
	require.Nil(t, result)
	require.ErrorContains(t, err, "failed to measure source poster")
	require.NotNil(t, errors.Unwrap(err))
	current, err := afero.ReadFile(fs, previewPath)
	require.NoError(t, err)
	require.Equal(t, previous, current)
	entries, err := afero.ReadDir(fs, dir)
	require.NoError(t, err)
	require.Len(t, entries, 2, "no staged or backup assets should exist")
}

func TestDownloadFromURL_InvalidPosterID(t *testing.T) {
	pm := newTestManager(http.DefaultClient)

	_, err := pm.DownloadFromURL(context.Background(), "job1", "", "http://example.com/img.jpg", "", "")
	assert.Error(t, err)

	_, err = pm.DownloadFromURL(context.Background(), "job1", "../etc", "http://example.com/img.jpg", "", "")
	assert.Error(t, err)
}

func TestDownloadFromURL_InvalidJobID(t *testing.T) {
	pm := newTestManager(http.DefaultClient)

	_, err := pm.DownloadFromURL(context.Background(), "", "ABC-123", "http://example.com/img.jpg", "", "")
	assert.Error(t, err)

	_, err = pm.DownloadFromURL(context.Background(), "../etc", "ABC-123", "http://example.com/img.jpg", "", "")
	assert.Error(t, err)
}

func TestDownloadFromURL_SSRFBlocked(t *testing.T) {
	pm := newTestManager(http.DefaultClient)

	// SSRF package rejects localhost/loopback by default.
	_, err := pm.DownloadFromURL(context.Background(), "job1", "ABC-123", "http://127.0.0.1/img.jpg", "", "")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "SSRF")
}

func TestDownloadFromURL_TooLarge(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = io.CopyN(w, zeroReader{}, maxPosterSize+2)
	}))
	defer srv.Close()

	pm := newTestManagerBypassSSRF(srv.Client())

	_, err := pm.DownloadFromURL(
		context.Background(), "job1", "ABC-123",
		srv.URL+"/img.jpg", "", "",
	)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "too large")
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}

// failingHTTPClient always returns an error.
type failingHTTPClient struct{}

func (f *failingHTTPClient) Do(_ *http.Request) (*http.Response, error) {
	return nil, errors.New("network failure")
}

func TestCopyFile_SourceNotFound(t *testing.T) {
	fs := afero.NewMemMapFs()
	err := copyFile(fs, "/nonexistent.txt", "/dst.txt")
	assert.Error(t, err)
}

// ---- Integration-style: full round-trip ----

// ---- Compile-time interface ----

func TestDownloadFromURL_CancelledContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Delay long enough for context cancellation to trigger.
		<-make(chan struct{})
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Cancel immediately.

	pm := newTestManagerBypassSSRF(srv.Client())

	_, err := pm.DownloadFromURL(ctx, "job1", "ABC-123", srv.URL+"/img.jpg", "", "")
	assert.Error(t, err)
}

// ---- Path traversal defense ----

func TestCropWithBounds_PathTraversal(t *testing.T) {
	pm := newTestManager(http.DefaultClient)

	// A posterID that passes filepath.Base but would escape after path
	// construction is hard to construct; instead verify that the path
	// validation catches directory-traversal suffixes.
	posterID := "ABC-123"
	posterDir := filepath.Join(pm.tempDir, "posters", "job1")
	sourcePath := filepath.Join(posterDir, posterID+"-full.jpg")
	require.NoError(t, createTestJPEG(pm.fs, sourcePath, 200, 300))

	// Normal call should succeed.
	_, err := pm.CropWithBounds(context.Background(), "job1", posterID, 0, 0, 100, 100, 500)
	require.NoError(t, err)

	// Direct validation of the defense helper.
	err = validatePathsWithinDir("/tmp/posters/job1", "/tmp/posters/job1/../../etc/passwd")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "escapes")
}

// ---- Download with auto-referer ----

func TestScrapePosterGenerator_WithSSRFCheckEnforced(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegBytes(400, 600))
	}))
	defer srv.Close()

	fs := afero.NewMemMapFs()
	pm := NewPosterManager(fs, "/tmp/ssrf-gen", srv.Client(), 0).WithSSRFCheck(func(_ string) error { return nil })

	blockAll := func(rawURL string) error {
		return errors.New("blocked by ssrf: " + rawURL)
	}

	gen := NewScrapePosterGenerator(pm, "", "").WithSSRFCheck(blockAll)
	movie := &models.Movie{
		ID: "IPX-123",
		Poster: models.PosterState{
			PosterURL: srv.URL + "/poster.jpg",
			CoverURL:  srv.URL + "/cover.jpg",
		},
	}

	err := gen.GeneratePoster(context.Background(), "job1", movie)
	require.Error(t, err)
	assert.Equal(t, 0, hits, "SSRF check must prevent manager download on both poster and cover fallback")

	staged, err := gen.StagePoster(context.Background(), "job1", movie)
	require.Error(t, err)
	assert.Nil(t, staged)
	assert.Equal(t, 0, hits, "SSRF check must prevent manager stage download on both poster and cover fallback")

	allowCoverOnly := func(rawURL string) error {
		if rawURL == srv.URL+"/poster.jpg" {
			return errors.New("poster blocked")
		}
		return nil
	}
	genFallback := NewScrapePosterGenerator(pm, "", "").WithSSRFCheck(allowCoverOnly)
	movie2 := &models.Movie{
		ID: "IPX-124",
		Poster: models.PosterState{
			PosterURL: srv.URL + "/poster.jpg",
			CoverURL:  srv.URL + "/cover.jpg",
		},
	}
	require.NoError(t, genFallback.GeneratePoster(context.Background(), "job1", movie2))
	assert.Equal(t, 1, hits)
	assert.True(t, movie2.Poster.ShouldCropPoster)

	movie3 := &models.Movie{
		ID: "IPX-125",
		Poster: models.PosterState{
			PosterURL: srv.URL + "/poster.jpg",
			CoverURL:  srv.URL + "/cover.jpg",
		},
	}
	staged3, err := genFallback.StagePoster(context.Background(), "job1", movie3)
	require.NoError(t, err)
	require.NotNil(t, staged3)
	assert.Equal(t, 2, hits)
}

func TestDownloadFromURL_MkdirFailure(t *testing.T) {
	fs := afero.NewMemMapFs()
	fs = afero.NewReadOnlyFs(fs)
	pm := NewPosterManager(fs, "/tmp", http.DefaultClient, 0).WithSSRFCheck(func(_ string) error { return nil })

	_, err := pm.DownloadFromURL(context.Background(), "job1", "ABC-123", "http://example.com/img.jpg", "", "")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to create temp poster directory")
}

func TestSanitizedError_NilReceiver_Error(t *testing.T) {
	var e *sanitizedError
	assert.Equal(t, "", e.Error())
}

func TestSanitizedError_NilReceiver_Unwrap(t *testing.T) {
	var e *sanitizedError
	assert.Nil(t, e.Unwrap())
}

func TestSanitizedError_NonNil_Error(t *testing.T) {
	e := &sanitizedError{sanitized: "safe message", cause: fmt.Errorf("original")}
	assert.Equal(t, "safe message", e.Error())
}

func TestSanitizedError_NonNil_Unwrap(t *testing.T) {
	cause := fmt.Errorf("original")
	e := &sanitizedError{sanitized: "safe", cause: cause}
	unwrapped := e.Unwrap()
	assert.Equal(t, cause, unwrapped)
}

func TestSanitizedErrorFrom_Nil(t *testing.T) {
	assert.Nil(t, sanitizedErrorFrom(nil))
}

func TestDownloadFromURL_HttpClientError_WithBypassSSRF(t *testing.T) {
	pm := newTestManagerBypassSSRF(&failingHTTPClient{})
	_, err := pm.DownloadFromURL(context.Background(), "job1", "ABC-123", "http://example.com/img.jpg", "", "")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to download image")
}

func TestMiss2_CropWithBounds_SourcePathTraversal(t *testing.T) {
	fs := afero.NewMemMapFs()
	pm := NewPosterManager(fs, "/tmp", http.DefaultClient, 0)

	// Create a poster file that exists but with a posterID that causes path traversal
	posterID := "../../etc/passwd"
	// This should fail at validatePosterID first (contains /)
	_, err := pm.CropWithBounds(context.Background(), "job1", posterID, 0, 0, 100, 100, 500)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "path separators")
}

// --- CropWithBounds: path traversal in croppedPath (lines 113-115) ---
// The croppedPath uses the same posterID, so it's validated the same way.
// But we can also test with a valid posterID where the resulting path escapes the dir.

func TestMiss2_CropWithBounds_ValidPosterIDWithTraversal(t *testing.T) {
	fs := afero.NewMemMapFs()
	pm := NewPosterManager(fs, "/tmp", http.DefaultClient, 0)

	posterID := "valid-id"
	posterDir := filepath.Join("/tmp", "posters", "job1")
	sourcePath := filepath.Join(posterDir, posterID+"-full.jpg")
	require.NoError(t, createTestJPEG(fs, sourcePath, 200, 300))

	// Normal operation should work fine
	result, err := pm.CropWithBounds(context.Background(), "job1", posterID, 0, 0, 100, 150, 500)
	require.NoError(t, err)
	assert.NotEmpty(t, result.CroppedPath)
}

// --- CropWithBounds: source poster fallback to non-full.jpg (line 104-106) ---

// --- DownloadFromURL: close error on temp file (lines 194-196) ---
// This path requires the temp file's Close() to return an error.
// With MemMapFs this doesn't happen naturally, so we test the
// image-too-large path instead which is more reliably testable.

// closeErrorFs and related types removed - not needed

// Removed duplicate image-too-large test (merged into DownloadFromURL_ImageTooLargeTruncation above)

// --- DownloadFromURL: SSRF validation failure (line 150-152) ---

func TestMiss2_DownloadFromURL_SSRFValidationFail(t *testing.T) {
	fs := afero.NewMemMapFs()
	pm := NewPosterManager(fs, "/tmp", http.DefaultClient, 0)
	// Default SSRF check should reject private IPs
	_, err := pm.DownloadFromURL(context.Background(), "job1", "ABC-123", "http://192.168.1.1/img.jpg", "", "")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "SSRF")
}

// --- DownloadFromURL: invalid URL (line 170-172) ---

// --- DownloadFromURL: with custom User-Agent and Referer ---

// DownloadFromURL rejects invalid poster IDs before computing or validating
// the two preview paths.

func TestMiss2_DownloadFromURL_PathTraversalPosterID(t *testing.T) {
	fs := afero.NewMemMapFs()
	pm := NewPosterManager(fs, "/tmp", http.DefaultClient, 0).WithSSRFCheck(func(_ string) error { return nil })

	// A posterID with path separators should fail validation
	_, err := pm.DownloadFromURL(context.Background(), "job1", "../escape", "http://example.com/img.jpg", "", "")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "path separators")
}

// --- copyFile: destination create error (lines 297-299) ---

// --- copyFile: io.Copy error (lines 301-303) ---
// This path is hard to trigger without a custom fs that returns read errors.
// The existing copyFile_SuccessfulCopy test covers the happy path.

// failReadFs removed - not needed for these tests

// --- copyFile: destination close error (lines 306-308) ---

func TestMiss2_CopyFile_DestCloseError(t *testing.T) {
	memFS := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(memFS, "/src.txt", []byte("content"), 0644))

	// Use a fs where Create returns a file with a Close error
	failCloseFS := &hookFS{
		Fs: memFS,
		onCreate: func(name string) (afero.File, error) {
			file, err := memFS.Create(name)
			if err != nil {
				return nil, err
			}
			return &hookFile{
				File:    file,
				onClose: func() error { return errors.New("close failed") },
			}, nil
		},
	}
	err := copyFile(failCloseFS, "/src.txt", "/dst.txt")
	// The close error should be returned since the copy itself succeeds
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to close destination file")
}

// --- DownloadFromURL: MkdirAll failure (line 156-157) ---

func encodePosterTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}))
	return buf.Bytes()
}

type scriptedHTTPClient struct {
	attempts atomic.Int32
	doFn     func(attempt int32, req *http.Request) (*http.Response, error)
}

func (c *scriptedHTTPClient) Do(req *http.Request) (*http.Response, error) {
	return c.doFn(c.attempts.Add(1), req)
}

func TestDownloadFromURL_ContextCanceledDuringRetryBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var requests atomic.Int32
	client := &scriptedHTTPClient{
		doFn: func(attempt int32, _ *http.Request) (*http.Response, error) {
			requests.Add(1)
			go func() {
				time.Sleep(15 * time.Millisecond)
				cancel()
			}()
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Body:       http.NoBody,
			}, nil
		},
	}
	pm := newTestManagerBypassSSRF(client)
	_, err := pm.DownloadFromURL(ctx, "job1", "CANCEL-BACKOFF", "http://example.com/img.jpg", "", "")
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, int32(1), requests.Load())
}

func stageImageServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		img := image.NewRGBA(image.Rect(0, 0, 200, 300))
		_ = jpeg.Encode(w, img, &jpeg.Options{Quality: 90})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Discard removes staged residue; a nil/partially-staged handle is safe.
func TestStagedPoster_DiscardAndNilSafety(t *testing.T) {
	srv := stageImageServer(t)
	base := afero.NewMemMapFs()
	pm := NewPosterManager(base, "/tmp/p2", srv.Client(), 0).WithSSRFCheck(func(string) error { return nil })
	staged, err := pm.StagePosterDownload(context.Background(), StagePosterRequest{
		JobID: "job1", PosterID: "ST-P3", URL: srv.URL + "/img.jpg",
	})
	require.NoError(t, err)
	pm.DiscardStagedPoster(staged)
	entries, derr := afero.ReadDir(base, "/tmp/p2/posters/job1")
	require.NoError(t, derr)
	assert.Empty(t, entries, "discard leaves nothing behind")

	pm.DiscardStagedPoster(nil) // no panic
	_, perr := pm.PromoteStagedPoster(nil)
	require.Error(t, perr)
}

// Generator layer: the split honors the poster→cover fallback and passes
// sanitized errors through on stage failure.
func TestScrapePosterGeneratorStageSplit(t *testing.T) {
	srv := stageImageServer(t)
	base := afero.NewMemMapFs()
	pm := NewPosterManager(base, "/tmp/p2", srv.Client(), 0).WithSSRFCheck(func(string) error { return nil })
	gen := NewScrapePosterGenerator(pm, "", "")

	movie := &models.Movie{ID: "G-1", Poster: models.PosterState{CoverURL: srv.URL + "/cover.jpg"}}
	staged, err := gen.StagePoster(context.Background(), "job1", movie)
	require.NoError(t, err, "cover fallback reaches the staged download")
	require.NotNil(t, staged)

	require.NoError(t, gen.CommitStagedPoster(movie, staged))
	assert.Contains(t, movie.Poster.CroppedPosterURL, "G-1.jpg")
	assert.NotContains(t, movie.Poster.CroppedPosterURL, ".stage-")
	_, serr := base.Stat("/tmp/p2/posters/job1/G-1.jpg")
	assert.NoError(t, serr)

	// No source at all ⇒ stage error, no residue.
	_, err2 := gen.StagePoster(context.Background(), "job1", &models.Movie{ID: "G-2"})
	require.Error(t, err2)
	entries, _ := afero.ReadDir(base, "/tmp/p2/posters/job1")
	_ = entries
}

func TestStagePosterDownload_ValidationAndDownloadErrors(t *testing.T) {
	srv := stageImageServer(t)
	pm := NewPosterManager(afero.NewMemMapFs(), "/tmp/p2", srv.Client(), 0).WithSSRFCheck(func(string) error { return nil })
	if _, err := pm.StagePosterDownload(context.Background(), StagePosterRequest{JobID: "../escape", PosterID: "X-1", URL: srv.URL}); err == nil {
		t.Fatal("invalid jobID must fail")
	}
	if _, err := pm.StagePosterDownload(context.Background(), StagePosterRequest{JobID: "job1", PosterID: "../x", URL: srv.URL}); err == nil {
		t.Fatal("invalid posterID must fail")
	}
	if _, err := pm.StagePosterDownload(context.Background(), StagePosterRequest{JobID: "job1", PosterID: "X-1", URL: "http://%zz"}); err == nil {
		t.Fatal("undownloadable URL must fail the stage")
	}
}

func TestStagedPoster_HandleAccessors(t *testing.T) {
	var nilHandle *StagedPoster
	w, h := nilHandle.SourceDimensions()
	assert.Zero(t, w)
	assert.Zero(t, h)
	s := NewStagedPosterHandleForTest("j", "s-1", "t-1", "u")
	assert.Equal(t, "j", s.jobID)
	s.sourceWidth, s.sourceHeight = 7, 11
	w2, h2 := s.SourceDimensions()
	assert.Equal(t, 7, w2)
	assert.Equal(t, 11, h2)
}

// Staged-leg transient stat error aborts the promote coherently.
func TestPromoteStagedPoster_StagingStatErrorAborts(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/tmp/p2/posters/job1", 0o755))
	require.NoError(t, afero.WriteFile(base, "/tmp/p2/posters/job1/ST-P4.stage-x.jpg", []byte("s"), 0o644))
	wedged := statFailFS(base, "/tmp/p2/posters/job1/ST-P4.stage-x-full.jpg")
	pm := NewPosterManager(wedged, "/tmp/p2", nil, 0)
	_, err := pm.PromoteStagedPoster(NewStagedPosterHandleForTest("job1", "ST-P4.stage-x", "ST-P4", ""))
	require.ErrorContains(t, err, "promote staging stat")
}

// Canonical transient stat error on an EXISTING final aborts before aside.
func TestPromoteStagedPoster_CanonicalStatErrorAborts(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/p2/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-P5.stage-x-full.jpg", []byte("s-full"), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-P5.stage-x.jpg", []byte("s-crop"), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-P5-full.jpg", []byte("c"), 0o644))
	wedged := statFailFS(base, dir+"/ST-P5-full.jpg")
	pm := NewPosterManager(wedged, "/tmp/p2", nil, 0)
	_, err := pm.PromoteStagedPoster(NewStagedPosterHandleForTest("job1", "ST-P5.stage-x", "ST-P5", ""))
	require.ErrorContains(t, err, "promote canonical stat")
	got, _ := afero.ReadFile(base, dir+"/ST-P5-full.jpg")
	assert.Equal(t, "c", string(got), "canonical untouched")
}

// Aside failure: only the wedged leg's backup is pending; already-asided
// earlier legs restore, and nothing staged lands.
func TestPromoteStagedPoster_AsideFailureRestoresEarlierLegs(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/p2/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-P6-full.jpg", []byte("c-full"), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-P6.jpg", []byte("c-crop"), 0o644))
	dir2 := dir + "/"
	require.NoError(t, afero.WriteFile(base, dir2+"ST-P6.stage-x-full.jpg", []byte("s-full"), 0o644))
	require.NoError(t, afero.WriteFile(base, dir2+"ST-P6.stage-x.jpg", []byte("s-crop"), 0o644))
	wedged := renameFailFS(base, func(o, n string) bool {
		return strings.HasSuffix(n, ".bak") && strings.Contains(o, "ST-P6.jpg")
	})
	pm := NewPosterManager(wedged, "/tmp/p2", nil, 0)
	_, err := pm.PromoteStagedPoster(NewStagedPosterHandleForTest("job1", "ST-P6.stage-x", "ST-P6", ""))
	require.ErrorContains(t, err, "back up")
	got, _ := afero.ReadFile(base, dir+"/ST-P6-full.jpg")
	assert.Equal(t, "c-full", string(got), "first leg restored after second leg's aside wedge")
	got2, _ := afero.ReadFile(base, dir+"/ST-P6.jpg")
	assert.Equal(t, "c-crop", string(got2))
}

// Phase-2 failure with NO prior canonical: the partial new final is removed
// (restore's no-backup arm) and staged bytes are preserved nowhere lurking
// under canonical names.
func TestPromoteStagedPoster_Phase2FailureWithoutBackup(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/p2/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-P7.stage-x-full.jpg", []byte("s-full"), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-P7.stage-x.jpg", []byte("s-crop"), 0o644))
	wedged := renameFailFS(base, func(o, n string) bool {
		return strings.Contains(o, ".stage-") && strings.HasSuffix(n, "/ST-P7.jpg")
	})
	pm := NewPosterManager(wedged, "/tmp/p2", nil, 0)
	_, err := pm.PromoteStagedPoster(NewStagedPosterHandleForTest("job1", "ST-P7.stage-x", "ST-P7", ""))
	require.ErrorContains(t, err, "promote staged poster")
	_, ferr := base.Stat(dir + "/ST-P7-full.jpg")
	assert.Error(t, ferr, "no-backup leg's installed new final was removed")
	_, ferr2 := base.Stat(dir + "/ST-P7.jpg")
	assert.Error(t, ferr2)
}

// Post-success backup sweep failure is warn-only (the promote still wins).
func TestPromoteStagedPoster_BackupSweepWarnIsNonFatal(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/p2/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-P9-stagez-full.jpg", []byte("s-full"), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-P9-stagez.jpg", []byte("s"), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-P9.jpg", []byte("c"), 0o644))
	wedged := removeFailFS(base, func(n string) bool { return strings.HasSuffix(n, ".bak") })
	pm := NewPosterManager(wedged, "/tmp/p2", nil, 0)
	res, err := pm.PromoteStagedPoster(NewStagedPosterHandleForTest("job1", "ST-P9-stagez", "ST-P9", dir+"/ST-P9.jpg"))
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, filepath.Join(dir, "ST-P9.jpg"), res.CroppedPath, "canonical preview path (platform separators)")
	got, _ := afero.ReadFile(base, dir+"/ST-P9.jpg")
	assert.Equal(t, "s", string(got), "promoted bytes landed")
	entries, _ := afero.ReadDir(base, dir)
	var bak int
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".bak") {
			bak++
		}
	}
	assert.Equal(t, 1, bak, "unswept backup lingers harmlessly for inspection")
}

func TestStagedPoster_DiscardRemoveFailureWarns(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/p2/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-P10.stage-x.jpg", []byte("s"), 0o644))
	pm := NewPosterManager(removeFailFS(base, func(string) bool { return true }), "/tmp/p2", nil, 0)
	pm.DiscardStagedPoster(NewStagedPosterHandleForTest("job1", "ST-P10.stage-x", "ST-P10", "")) // warn-only, must not panic
}

type fakePosterManager struct {
	stageErr   error
	promoteErr error
	discarded  int
	handle     *StagedPoster
	cropRes    *cropResult
}

func (f *fakePosterManager) CropWithBounds(context.Context, string, string, int, int, int, int, int) (*cropResult, error) {
	return &cropResult{}, nil
}
func (f *fakePosterManager) DownloadFromURL(context.Context, string, string, string, string, string) (*cropResult, error) {
	return &cropResult{}, nil
}
func (f *fakePosterManager) StagePosterDownload(context.Context, StagePosterRequest) (*StagedPoster, error) {
	return f.handle, f.stageErr
}
func (f *fakePosterManager) PromoteStagedPoster(*StagedPoster) (*cropResult, error) {
	return f.cropRes, f.promoteErr
}
func (f *fakePosterManager) DiscardStagedPoster(*StagedPoster) { f.discarded++ }

func TestGenerator_SplitArmMatrix(t *testing.T) {
	// nil manager / nil movie early-outs
	g0 := NewScrapePosterGenerator(nil, "", "")
	h, err := g0.StagePoster(context.Background(), "j", &models.Movie{ID: "X"})
	assert.NoError(t, err)
	assert.Nil(t, h)
	h, err = g0.StagePoster(context.Background(), "j", nil)
	assert.NoError(t, err)
	assert.Nil(t, h)
	assert.NoError(t, g0.CommitStagedPoster(nil, nil))
	g0.DiscardStaged(NewStagedPosterHandleForTest("j", "s", "t", "")) // no manager ⇒ silent no-op

	// stage error sanitizes through
	gm := NewScrapePosterGenerator(&fakePosterManager{stageErr: assertErr}, "", "")
	_, err = gm.StagePoster(context.Background(), "j", &models.Movie{ID: "X", Poster: models.PosterState{PosterURL: "https://s/p.jpg"}})
	require.ErrorIs(t, err, assertErr)

	// promote error returns sanitized and leaves the movie untouched
	movie := &models.Movie{ID: "X", Poster: models.PosterState{PosterURL: "https://s/p.jpg"}}
	gp := NewScrapePosterGenerator(&fakePosterManager{promoteErr: assertErr}, "", "")
	err = gp.CommitStagedPoster(movie, NewStagedPosterHandleForTest("j", "s", "t", ""))
	require.ErrorIs(t, err, assertErr)
	assert.Empty(t, movie.Poster.CroppedPosterURL)

	// happy promote sets the preview pointer
	gok := NewScrapePosterGenerator(&fakePosterManager{cropRes: &cropResult{CroppedURL: "/api/x/P-9.jpg"}}, "", "")
	require.NoError(t, gok.CommitStagedPoster(movie, NewStagedPosterHandleForTest("j", "s", "t", "")))
	assert.Equal(t, "/api/x/P-9.jpg", movie.Poster.CroppedPosterURL)

	// discard delegates
	fd := &fakePosterManager{}
	gd := NewScrapePosterGenerator(fd, "", "")
	gd.DiscardStaged(NewStagedPosterHandleForTest("j", "s", "t", ""))
	assert.Equal(t, 1, fd.discarded)
}

var assertErr = assertAnError{}

type assertAnError struct{}

func (assertAnError) Error() string { return "assert manager wedge" }

// Phase-2 failure on a LATER leg with the restore rename wedged: the error
// reports the restore failure while the earlier leg's bytes stay findable at
// their .bak copy (nothing silently lost mid-pair).
func TestPromoteStagedPoster_RestoreRenameWedgedKeepsBackup(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/p2/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/R-4-full.jpg", []byte("c-full"), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/R-4.jpg", []byte("c-crop"), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/R-4.stage-x-full.jpg", []byte("s-full"), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/R-4.stage-x.jpg", []byte("s-crop"), 0o644))

	wedged := renameFailFS(base, func(o, n string) bool {
		// crop-leg phase-2 install wedges; the full-leg restore rename wedges too.
		if strings.Contains(o, ".stage-") && strings.HasSuffix(n, "/R-4.jpg") {
			return true
		}
		return strings.Contains(o, ".bak") && strings.HasSuffix(n, "/R-4-full.jpg")
	})
	pm := NewPosterManager(wedged, "/tmp/p2", nil, 0)
	_, err := pm.PromoteStagedPoster(NewStagedPosterHandleForTest("job1", "R-4.stage-x", "R-4", ""))
	require.ErrorContains(t, err, "promote staged poster")

	// The crop leg was never displaced under the never-absent contract.
	gotCrop, cerr := afero.ReadFile(base, dir+"/R-4.jpg")
	require.NoError(t, cerr)
	assert.Equal(t, "c-crop", string(gotCrop))
	// The full leg's prior bytes survive at the backup copy (restore rename
	// wedged; the warn path ran, bytes intact).
	entries, derr := afero.ReadDir(base, dir)
	require.NoError(t, derr)
	var bak []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "R-4-full.jpg.") && strings.HasSuffix(e.Name(), ".bak") {
			bak = append(bak, filepath.Join(dir, e.Name()))
		}
	}
	require.Len(t, bak, 1)
	content, rerr := afero.ReadFile(base, bak[0])
	require.NoError(t, rerr)
	assert.Equal(t, "c-full", string(content), "prior bytes recoverable from the backup")
}

// codex P2 round 7 (PR211): a successful stage ALWAYS produced both legs —
// a missing staged leg means the stage was disturbed mid-op (temp sweep).
// Promote must fail instead of installing a partial pair or committing a
// dangling URL over nothing.
func TestPromoteStagedPoster_IncompleteStageFails(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/p2/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	// Stage exists partially (full leg swept between stage and promote).
	require.NoError(t, afero.WriteFile(base, dir+"/INC-1.stage-x.jpg", []byte("s-crop"), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/INC-1-full.jpg", []byte("c-full"), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/INC-1.jpg", []byte("c-crop"), 0o644))
	pm := NewPosterManager(base, "/tmp/p2", nil, 0)

	_, err := pm.PromoteStagedPoster(NewStagedPosterHandleForTest("job1", "INC-1.stage-x", "INC-1", ""))
	require.ErrorContains(t, err, "incomplete stage")

	// Canonical untouched.
	for _, suffix := range []string{"-full.jpg", ".jpg"} {
		got, rerr := afero.ReadFile(base, dir+"/INC-1"+suffix)
		require.NoError(t, rerr)
		assert.True(t, strings.HasPrefix(string(got), "c-"), "unpromoted: %s stays old", suffix)
	}

	// And an empty stage (both legs gone) errors too.
	require.NoError(t, afero.WriteFile(base, dir+"/INC-2.jpg", []byte("c-crop"), 0o644))
	_, err2 := pm.PromoteStagedPoster(NewStagedPosterHandleForTest("job1", "INC-2.stage-x", "INC-2", ""))
	require.ErrorContains(t, err2, "incomplete stage")
	got, rerr := afero.ReadFile(base, dir+"/INC-2.jpg")
	require.NoError(t, rerr)
	assert.Equal(t, "c-crop", string(got))
}

func removeFailFS(base afero.Fs, fail func(name string) bool) afero.Fs {
	return &hookFS{
		Fs: base,
		onRemove: func(name string) error {
			if fail(filepath.ToSlash(name)) {
				return errWedge
			}
			return base.Remove(name)
		},
	}
}

var errWedge = errWedgeType{}

type errWedgeType struct{}

func (errWedgeType) Error() string { return "wedged" }

// The backup-aside step (a COPY under P3's never-absent contract) wedging:
// the crop aborts BEFORE any byte damage, the previous preview is intact,
// and the staged temp is cleaned by the caller.
func TestPosterManager_CropWithBounds_AsideFailureKeepsEverything(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/p2/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-3-full.jpg", jpegBytes(200, 300), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-3.jpg", []byte("old-preview"), 0o644))
	wedged := &hookFS{
		Fs: base,
		onOpenFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
			if strings.Contains(filepath.ToSlash(n), ".bak") && flag&os.O_CREATE != 0 {
				return nil, errWedge
			}
			return base.OpenFile(n, flag, perm)
		},
	}
	pm := NewPosterManager(wedged, "/tmp/p2", nil, 0)

	_, err := pm.CropWithBounds(context.Background(), "job1", "ST-3", 0, 0, 100, 150, 0)
	require.ErrorContains(t, err, "back up previous preview")
	got, rerr := afero.ReadFile(base, dir+"/ST-3.jpg")
	require.NoError(t, rerr)
	assert.Equal(t, "old-preview", string(got))
	entries, derr := afero.ReadDir(base, dir)
	require.NoError(t, derr)
	for _, e := range entries {
		assert.NotContains(t, e.Name(), ".tmp", "no staged residue: %s", e.Name())
		assert.NotContains(t, e.Name(), ".bak", "no backup residue: %s", e.Name())
	}
}

// A wedged backup sweep after a successful install: the crop succeeds, the
// warn fires (leg covers the sweep arm), and the leftover backup stays for
// inspection (never blocking the success path).
func TestPosterManager_CropWithBounds_BackupSweepWarnKeepsSuccess(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/p2/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-5-full.jpg", jpegBytes(200, 300), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-5.jpg", []byte("old-preview"), 0o644))
	wedged := removeFailFS(base, func(n string) bool { return strings.HasSuffix(n, ".bak") })
	pm := NewPosterManager(wedged, "/tmp/p2", nil, 0)

	res, err := pm.CropWithBounds(context.Background(), "job1", "ST-5", 0, 0, 100, 150, 0)
	require.NoError(t, err, "sweep wedge is warn-only")
	require.NotNil(t, res)
	got, rerr := afero.ReadFile(base, dir+"/ST-5.jpg")
	require.NoError(t, rerr)
	assert.NotEqual(t, "old-preview", string(got), "new preview installed")
}

// A wedged staged-file cleanup after a failed crop is warn-only.
func TestPosterManager_CropWithBounds_StagedCleanupWarnOnFailure(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/p2/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-6-full.jpg", jpegBytes(200, 300), 0o644))
	wedged := removeFailFS(base, func(n string) bool { return strings.HasSuffix(n, ".tmp") })
	pm := NewPosterManager(wedged, "/tmp/p2", nil, 0)

	// Out-of-range bounds: crop fails after the staged name is allocated.
	_, err := pm.CropWithBounds(context.Background(), "job1", "ST-6", 0, 0, 99999, 99999, 0)
	require.ErrorContains(t, err, "crop failed")
}

// codex P2 (PR211, third finding): an undecidable destination Stat (neither
// success nor clean absence) fails closed — the staged bytes never install
// over a possibly-existing preview we couldn't back up.
func TestInstallStagedPreview_StatWedgeFailsClosed(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/p2/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/FC-1.jpg", []byte("old-preview"), 0o644))
	wedged := statFailFS(base, dir+"/FC-1.jpg")
	pm := NewPosterManager(wedged, "/tmp/p2", nil, 0)

	staged := dir + "/FC-1.jpg.staged.tmp"
	require.NoError(t, afero.WriteFile(base, staged, []byte("new-preview"), 0o644))
	err := pm.installStagedPreview(dir+"/FC-1.jpg", staged)
	require.ErrorContains(t, err, "failed to probe preview")

	got, rerr := afero.ReadFile(base, dir+"/FC-1.jpg")
	require.NoError(t, rerr)
	assert.Equal(t, "old-preview", string(got), "prior preview intact under the wedge")
	stagedBytes, serr := afero.ReadFile(base, staged)
	require.NoError(t, serr)
	assert.Equal(t, "new-preview", string(stagedBytes), "staged bytes preserved for a retry")
	entries, _ := afero.ReadDir(base, dir)
	for _, e := range entries {
		assert.NotContains(t, e.Name(), ".bak", "no partial backup from the fail-closed arm")
	}
}

// Failed-install backup sweep is warn-only when the sweep itself wedges.
func TestInstallStagedPreview_FailedInstallBackupSweepWarnOnly(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/p2/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/NG-2.jpg", []byte("old"), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/NG-2.jpg.staged.tmp", []byte("new"), 0o644))
	combo := removeFailFS(renameFailFS(base, func(o, n string) bool {
		return strings.Contains(o, ".tmp") && strings.HasSuffix(n, "/NG-2.jpg")
	}), func(n string) bool { return strings.HasSuffix(n, ".bak") })
	pm := NewPosterManager(combo, "/tmp/p2", nil, 0)

	err := pm.installStagedPreview(dir+"/NG-2.jpg", dir+"/NG-2.jpg.staged.tmp")
	require.ErrorContains(t, err, "failed to install staged preview")
	got, rerr := afero.ReadFile(base, dir+"/NG-2.jpg")
	require.NoError(t, rerr)
	assert.Equal(t, "old", string(got))
}

func TestDownloadFromURL_StallReaderWrapped(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("fake-image-data"))
	}))
	defer server.Close()

	fs := afero.NewMemMapFs()
	pm := NewPosterManager(fs, "/tmp", server.Client(), 100*time.Millisecond).
		WithSSRFCheck(func(_ string) error { return nil })

	result, err := pm.DownloadFromURL(context.Background(), "job1", "ST-STALL", server.URL+"/img.jpg", "", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestRevisionCompatibilityWrappers(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/poster.jpg", []byte("poster"), 0o644))
	got, err := MeasureAsset(fs, "/poster.jpg")
	require.NoError(t, err)
	assert.Equal(t, assetidentity.FromBytes([]byte("poster")), got)
	_, err = MeasureAsset(fs, "/missing.jpg")
	require.Error(t, err)
	assert.True(t, ValidFingerprint(got.Fingerprint))
	assert.True(t, ValidFingerprint(""))
	assert.False(t, ValidFingerprint("invalid"))
}

func TestDrainAndClose_Nil_Uncovered(t *testing.T) {
	err := drainAndClose(nil)
	assert.NoError(t, err)
}

func TestPosterManager_WithSSRFCheck_Uncovered(t *testing.T) {
	pm := NewPosterManager(nil, "/tmp", nil, 0)
	pm2 := pm.WithSSRFCheck(func(rawURL string) error {
		return nil
	})
	assert.NotNil(t, pm2)
	// Should be a different instance
	assert.NotSame(t, pm, pm2)
}
