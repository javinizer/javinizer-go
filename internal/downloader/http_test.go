package downloader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDownloadW62_FailedInstallPreservesForeignStagedOccupant(t *testing.T) {
	srv, _ := serveBytes(t, "application/octet-stream", []byte("w62-image bytes"))
	base, destDir, dest := afero.NewMemMapFs(), "/output/W62-FAIL", "/output/W62-FAIL/poster.jpg"
	require.NoError(t, base.MkdirAll(destDir, 0o755))
	ctx, cancel := context.WithCancel(context.Background())
	plant, canceled, planted := []byte("w62 foreign occupant at tempPath"), false, false
	fs := &hookLstaterFS{
		hookFS: hookFS{Fs: base, openFile: func(n string, f int, p os.FileMode) (afero.File, error) {
			if !canceled && strings.HasPrefix(n, dest+".dlbusy") && f&os.O_CREATE != 0 {
				cancel()
				canceled = true
			}
			return base.OpenFile(n, f, p)
		}},
		lstat: func(n string) (os.FileInfo, bool, error) {
			if canceled && !planted && strings.HasSuffix(n, ".tmp") {
				if err := afero.WriteFile(base, n, plant, 0o600); err != nil {
					return nil, false, err
				}
				planted = true
			}
			return baseLstat(base, n)
		},
	}
	logs := captureLogs(t)
	_, err := NewDownloader(srv.Client(), fs, &Config{}, nil).download(ctx, srv.URL+"/poster.jpg", dest, MediaTypePoster, true)
	require.Error(t, err)
	require.True(t, canceled)
	entries, _ := afero.ReadDir(base, destDir)
	found := false
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") && string(mustRead(t, base, destDir+"/"+e.Name())) == string(plant) {
			found = true
		}
	}
	require.True(t, found)
	require.Contains(t, logs.String(), "no longer provably names the validated download")
}

func TestDownloadHTTPAndDirFailures(t *testing.T) {
	t.Run("unsupported scheme", func(t *testing.T) {
		assert.ErrorContains(t, validateURLScheme("ftp://files.example.com/video.mp4"), "unsupported URL scheme")
	})
	t.Run("connection refused", func(t *testing.T) {
		res, err := NewDownloader(&http.Client{}, afero.NewMemMapFs(), &Config{DownloadTimeout: 5}, nil).download(context.Background(), "http://127.0.0.1:1/file.jpg", "/tmp/file.jpg", MediaTypeCover)
		assert.ErrorContains(t, err, "failed to download")
		assert.False(t, res.Downloaded)
	})
	t.Run("mkdir failure", func(t *testing.T) {
		client := stubHTTPClient{fn: func(*http.Request) (*http.Response, error) { t.Fatal("unexpected HTTP"); return nil, nil }}
		res, err := NewDownloader(client, afero.NewReadOnlyFs(afero.NewMemMapFs()), &Config{DownloadTimeout: 60, UserAgent: "test"}, nil).download(context.Background(), "https://example.com/file.jpg", "/nested/path/file.jpg", MediaTypeCover)
		assert.ErrorContains(t, err, "failed to create directory")
		assert.False(t, res.Downloaded)
	})
	t.Run("invalid media response rejected and cleaned up", func(t *testing.T) {
		srv, _ := serveBytes(t, "text/html; charset=utf-8", []byte("<html>blocked</html>"))
		fs, dest := afero.NewMemMapFs(), "/out/blocked.jpg"
		res, err := NewDownloader(srv.Client(), fs, &Config{}, nil).download(context.Background(), srv.URL+"/blocked.jpg", dest, MediaTypeCover)
		require.Error(t, err)
		require.Same(t, err, res.Error)
		assert.False(t, res.Downloaded)
		requireMissing(t, fs, dest)
		assertNoUniqueTemps(t, fs, "/out")
	})
}

func TestPrimeDownloadOwnersGuardsAndPreservesExistingClaim(t *testing.T) {
	PrimeDownloadOwners(nil, map[string]string{"movie": "owner"})
	dedup := &sync.Map{}
	existing := &downloadOwnerClaim{logicalKey: "taken", ownerKey: "old", done: make(chan struct{})}
	dedup.Store(ownerClaimKey("taken"), existing)
	PrimeDownloadOwners(dedup, map[string]string{"": "owner", "blank": " ", "taken": "new", " fresh ": " owner "})
	val, ok := dedup.Load(ownerClaimKey("taken"))
	require.True(t, ok)
	assert.Same(t, existing, val)
	val, ok = dedup.Load(ownerClaimKey("fresh"))
	require.True(t, ok)
	c := val.(*downloadOwnerClaim)
	assert.True(t, c.logicalKey == "fresh" && c.ownerKey == "owner")
}

func TestDownloadOwnerClaimAndReservationBranches(t *testing.T) {
	t.Run("bind and outcome", func(t *testing.T) {
		c := &downloadOwnerClaim{done: make(chan struct{})}
		assert.True(t, c.bindDestination("/dest") && c.bindDestination("/dest") && !c.bindDestination("/other"))
		c.complete(true)
		dest, ok := c.outcome()
		assert.True(t, dest == "/dest" && ok)
	})
	t.Run("completed owner skips", func(t *testing.T) {
		dedup := &sync.Map{}
		c := &downloadOwnerClaim{logicalKey: "movie", ownerKey: "first", destPath: "/dest", success: true, done: make(chan struct{})}
		close(c.done)
		dedup.Store(ownerClaimKey("movie"), c)
		res, skipped, err := acquireDownloadReservation(context.Background(), dedup, "/dest", "movie", "second")
		require.NoError(t, err)
		assert.True(t, skipped && res == nil)
	})
	t.Run("waiting honors cancellation", func(t *testing.T) {
		dedup := &sync.Map{}
		c := &downloadOwnerClaim{logicalKey: "movie", ownerKey: "first", done: make(chan struct{})}
		dedup.Store(ownerClaimKey("movie"), c)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		res, skipped, err := acquireDownloadReservation(ctx, dedup, "/dest", "movie", "second")
		assert.ErrorIs(t, err, context.Canceled)
		assert.True(t, !skipped && res == nil)
		c.complete(false)
	})
	t.Run("already-bound yields fresh reservation", func(t *testing.T) {
		dedup := &sync.Map{}
		dedup.Store(ownerClaimKey("movie"), &downloadOwnerClaim{logicalKey: "movie", ownerKey: "same", destPath: "/other", done: make(chan struct{})})
		res, skipped, err := acquireDownloadReservation(context.Background(), dedup, "/dest", "movie", "same")
		require.NoError(t, err)
		assert.True(t, !skipped && res != nil)
		finishDownloadReservation(dedup, "/dest", res, false)
	})
	t.Run("retries after failed owner claim", func(t *testing.T) {
		dedup := &sync.Map{}
		c := &downloadOwnerClaim{logicalKey: "movie", ownerKey: "first", done: make(chan struct{}, 1)}
		c.done <- struct{}{}
		dedup.Store(ownerClaimKey("movie"), c)
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		_, skipped, err := acquireDownloadReservation(ctx, dedup, "/dest", "movie", "second")
		assert.ErrorIs(t, err, context.DeadlineExceeded)
		assert.False(t, skipped)
	})
	t.Run("finish removes completed owner claim", func(t *testing.T) {
		dedup := &sync.Map{}
		c := &downloadOwnerClaim{logicalKey: "movie", ownerKey: "owner", done: make(chan struct{})}
		res := &downloadReservation{done: make(chan struct{}), claim: c}
		dedup.Store("/dest", res)
		dedup.Store(ownerClaimKey("movie"), c)
		finishDownloadReservation(dedup, "/dest", res, true)
		<-res.done
		<-c.done
		_, ok := dedup.Load(ownerClaimKey("movie"))
		assert.False(t, ok)
	})
}

func TestDownloadW41_PublishCompletedBenignRefused(t *testing.T) {
	srv, _ := serveBytes(t, "application/octet-stream", []byte("w41-cover-bytes"))
	base, dest := afero.NewMemMapFs(), "/output/W41-BENIGN/cover.jpg"
	res, err := NewDownloader(srv.Client(), newPublishCompletedRenameFS(base, dest, fmt.Errorf("publish: %w", fsutil.ErrPublishCompleted)), &Config{}, nil).download(context.Background(), srv.URL+"/cover.jpg", dest, MediaTypeCover, true)
	require.ErrorIs(t, err, fsutil.ErrPublishCompleted)
	require.False(t, res.Downloaded || res.producerIdentity.known)
	requireBody(t, base, dest, "w41-cover-bytes")
}

func TestDownloadW59_SkipCleanupPreservesForeignOccupantAtTempPath(t *testing.T) {
	srv, _ := serveBytes(t, "application/octet-stream", []byte("w59-genuine-media-bytes"))
	base, destDir, dest := afero.NewMemMapFs(), "/output/W59-SKIP", "/output/W59-SKIP/poster.jpg"
	require.NoError(t, base.MkdirAll(destDir, 0o755))
	mustWrite(t, base, dest, "existing artwork")
	var fired atomic.Bool
	fs := newLstatFS(base, func(n string) (os.FileInfo, bool, error) {
		if strings.HasSuffix(n, ".tmp") && fired.CompareAndSwap(false, true) {
			if err := afero.WriteFile(base, n, []byte("foreign-plant-occupant"), 0o600); err != nil {
				return nil, false, err
			}
		}
		return baseLstat(base, n)
	})
	logs := captureLogs(t)
	res, err := NewDownloader(srv.Client(), fs, &Config{}, nil).download(context.Background(), srv.URL+"/poster.jpg", dest, MediaTypePoster, true)
	require.NoError(t, err)
	require.True(t, res.Skipped && !res.Downloaded && res.LocalPath == dest && fired.Load())
	entries, _ := afero.ReadDir(base, destDir)
	found := false
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			found = true
			requireBody(t, base, destDir+"/"+e.Name(), "foreign-plant-occupant")
		}
	}
	require.True(t, found)
	require.Contains(t, logs.String(), "no longer provably names the validated download")
}

type stagingIOBody struct {
	io.Reader
	closes int
}

func (b *stagingIOBody) Close() error { b.closes++; return nil }

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

func TestDownloadStagedIOFailuresPreserveExistingMedia(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		createErr, readErr, writeErr error
		closeErr, wantErr            error
		wantPrefix                   string
		retryable                    bool
	}{
		{"create", os.ErrPermission, nil, nil, nil, os.ErrPermission, "failed to create file", false},
		{"body read", nil, io.ErrUnexpectedEOF, nil, nil, io.ErrUnexpectedEOF, "failed to write file", true},
		{"staging write", nil, nil, io.ErrShortWrite, nil, io.ErrShortWrite, "failed to write file", false},
		{"staging close", nil, nil, nil, os.ErrPermission, os.ErrPermission, "failed to write file", false},
		{"read error takes precedence over close", nil, io.ErrUnexpectedEOF, nil, os.ErrPermission, io.ErrUnexpectedEOF, "failed to write file", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, dir := afero.NewMemMapFs(), filepath.Join(t.TempDir(), "output")
			dest, foreign := filepath.Join(dir, "cover.jpg"), filepath.Join(dir, "cover.jpg.foreign.tmp")
			require.NoError(t, base.MkdirAll(dir, 0o755))
			mustWrite(t, base, dest, "existing canonical bytes")
			mustWrite(t, base, foreign, "unowned staging bytes")
			var claims, writes, closes int
			var temp *hookFile
			var removed []string
			fs := &hookFS{
				Fs: base,
				openFile: func(n string, f int, p os.FileMode) (afero.File, error) {
					if f&os.O_EXCL == 0 || !strings.HasSuffix(n, ".tmp") {
						return base.OpenFile(n, f, p)
					}
					claims++
					if tc.createErr != nil {
						return nil, tc.createErr
					}
					file, err := base.OpenFile(n, f, p)
					if err != nil {
						return nil, err
					}
					temp = &hookFile{
						File: file,
						write: func(b []byte) (int, error) {
							writes++
							if tc.writeErr != nil {
								n, werr := file.Write(b[:1])
								if werr != nil {
									return n, werr
								}
								return n, tc.writeErr
							}
							return file.Write(b)
						},
						close: func() error {
							closes++
							if cerr := file.Close(); cerr != nil {
								return cerr
							}
							return tc.closeErr
						},
					}
					return temp, nil
				},
				remove: func(n string) error { removed = append(removed, n); return base.Remove(n) },
			}
			var r io.Reader = strings.NewReader("synthetic download bytes")
			if tc.readErr != nil {
				r = io.MultiReader(r, errReader{err: tc.readErr})
			}
			body, calls := &stagingIOBody{Reader: r}, 0
			client := stubHTTPClient{fn: func(*http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: http.StatusOK, Body: body, Header: make(http.Header)}, nil
			}}
			res, err := NewDownloader(client, fs, &Config{}, nil).download(t.Context(), "https://media.invalid/cover.jpg", dest, MediaTypeCover, true)
			require.EqualError(t, err, tc.wantPrefix+": "+tc.wantErr.Error())
			require.ErrorIs(t, err, tc.wantErr)
			require.True(t, isRetryableError(err) == tc.retryable && res.Error == err && !res.Downloaded && !res.Replaced && !res.Skipped && res.LocalPath == dest && calls == 1 && body.closes == 1 && claims == 1)
			if tc.createErr != nil {
				require.True(t, temp == nil && len(removed) == 0)
			} else {
				require.True(t, temp != nil && writes > 0 && closes == 1)
				require.Equal(t, []string{temp.Name()}, removed)
				requireMissing(t, base, temp.Name())
			}
			requireBody(t, base, dest, "existing canonical bytes")
			requireBody(t, base, foreign, "unowned staging bytes")
			entries, _ := afero.ReadDir(base, dir)
			require.Len(t, entries, 2)
		})
	}
}

func TestDownloadTempClaimW47_ExhaustionFailsWithoutTouchingOccupants(t *testing.T) {
	srv, _ := serveBytes(t, "application/octet-stream", []byte("genuine downloaded bytes"))
	base, dir := afero.NewOsFs(), t.TempDir()
	fs := newOpenFileFS(base, func(n string, f int, p os.FileMode) (afero.File, error) {
		if f&os.O_EXCL != 0 && strings.HasSuffix(n, ".tmp") {
			if err := afero.WriteFile(base, n, []byte("occupant"), 0o600); err != nil {
				return nil, err
			}
			return nil, os.ErrExist
		}
		return base.OpenFile(n, f, p)
	})
	res, err := NewDownloader(srv.Client(), fs, &Config{}, nil).download(context.Background(), srv.URL+"/cover.jpg", filepath.Join(dir, "cover.jpg"), MediaTypeCover)
	require.ErrorContains(t, err, "download temp names exhausted")
	require.True(t, res.Error != nil && !res.Downloaded)
	entries, _ := os.ReadDir(dir)
	cnt := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			cnt++
			requireBodyOS(t, filepath.Join(dir, e.Name()), "occupant")
		}
	}
	require.Equal(t, downloadTempClaimTries, cnt)
}

func TestValidateDownloadedMedia(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, ct, body, dest string
		wantErr              bool
	}{
		{"declared text/html", "text/html; charset=utf-8", "image-ish", "/out/cover.jpg", true},
		{"declared text/plain prose", "text/plain", "rate limit exceeded", "/out/cover.jpg", true},
		{"declared application/json", "application/json", "image-ish", "/out/cover.jpg", true},
		{"declared application/xml", "application/xml", "image-ish", "/out/cover.jpg", true},
		{"declared text/xml", "text/xml", "image-ish", "/out/cover.jpg", true},
		{"declared +xml suffix", "application/atom+xml", "image-ish", "/out/cover.jpg", true},
		{"html doctype body", "application/octet-stream", "<!DOCTYPE html><html></html>", "/out/cover.jpg", true},
		{"bare html tag body", "application/octet-stream", "<html><body>blocked</body></html>", "/out/cover.jpg", true},
		{"head tag body", "application/octet-stream", "<head><title>err</title></head>", "/out/cover.jpg", true},
		{"xml declaration body", "application/octet-stream", "<?xml version='1.0'?><Error/>", "/out/cover.jpg", true},
		{"s3-style error body", "application/octet-stream", "<Error><Code>Denied</Code></Error>", "/out/cover.jpg", true},
		{"response wrapper body", "application/octet-stream", "<Response><Status>403</Status></Response>", "/out/cover.jpg", true},
		{"json object body", "", `{"error":"nope"}`, "/out/cover.jpg", true},
		{"opaque binary passes", "", "\xff\xd8\xff\xe0jpeg-bytes", "/out/cover.jpg", false},
		{"unknown extension passes", "", "rate limit exceeded", "/out/payload.dat", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fs := afero.NewMemMapFs()
			mustWrite(t, fs, "/tmp-dl", tc.body)
			info, h, err := validateDownloadedMedia(fs, "/tmp-dl", tc.ct, tc.dest)
			if h != nil {
				defer func() { _ = h.Close() }()
			}
			require.True(t, (err != nil) == tc.wantErr && (h == nil) == tc.wantErr && (info == nil) == tc.wantErr)
		})
	}
	t.Run("open and read failure", func(t *testing.T) {
		t.Parallel()
		_, _, err := validateDownloadedMedia(&hookFS{Fs: afero.NewMemMapFs(), open: func(string) (afero.File, error) { return nil, errors.New("boom") }}, "/gone", "", "/out/cover.jpg")
		require.Error(t, err)
		fs := afero.NewMemMapFs()
		mustWrite(t, fs, "/tmp-dl", "opaque")
		_, _, err = validateDownloadedMedia(&hookFS{Fs: fs, open: func(n string) (afero.File, error) {
			f, oerr := fs.Open(n)
			require.NoError(t, oerr)
			return &hookFile{File: f, read: func([]byte) (int, error) { return 0, errors.New("read fail") }}, nil
		}}, "/tmp-dl", "", "/out/cover.jpg")
		require.Error(t, err)
	})
}

type zeroByteReadCloser struct {
	closed atomic.Bool
	done   chan struct{}
}

func (z *zeroByteReadCloser) Read([]byte) (int, error) {
	if z.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	select {
	case <-time.After(time.Millisecond):
		return 0, nil
	case <-z.done:
		return 0, io.ErrClosedPipe
	}
}

func (z *zeroByteReadCloser) Close() error {
	if z.closed.CompareAndSwap(false, true) {
		close(z.done)
	}
	return nil
}

func TestStallReaderAndErrorHelpers(t *testing.T) {
	t.Run("idle timeout zero disables", func(t *testing.T) {
		r := NewStallReader(newMockReadCloser([]byte("hello"), 0), 0, context.Background())
		n, err := r.Read(make([]byte, 10))
		require.True(t, (err == nil || err == io.EOF) && n == 5)
		_ = r.Close()
	})
	t.Run("worker context cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		r := NewStallReader(newMockReadCloser(nil, time.Hour), 10*time.Second, ctx)
		cancel()
		_, err := r.Read(make([]byte, 16))
		assert.ErrorIs(t, err, context.Canceled)
		assert.False(t, IsDownloadStalled(err))
		_ = r.Close()
	})
	t.Run("repeated zero-byte reads trigger stall", func(t *testing.T) {
		r := NewStallReader(&zeroByteReadCloser{done: make(chan struct{})}, 100*time.Millisecond, context.Background())
		buf, start := make([]byte, 10), time.Now()
		var err error
		for err == nil {
			_, err = r.Read(buf)
		}
		assert.True(t, IsDownloadStalled(err) && time.Since(start) <= 500*time.Millisecond)
		_ = r.Close()
	})
	t.Run("net.Error implementations", func(t *testing.T) {
		for _, err := range []error{downloadStalledError{}, downloadTruncatedError{}, downloadEmptyError{}} {
			var ne net.Error
			assert.ErrorAs(t, err, &ne)
			assert.True(t, ne.Timeout() && ne.Temporary())
		}
		assert.True(t, IsDownloadTruncated(fmt.Errorf("%w: 5 of 10", errDownloadTruncated)) && !IsDownloadTruncated(errDownloadStalled))
		assert.True(t, IsDownloadEmpty(fmt.Errorf("%w: 0", errDownloadEmpty)) && !IsDownloadEmpty(errDownloadStalled))
		assert.Equal(t, "://invalid", redactURL("://invalid"))
		_, ok := unwrapClient(&adaptiveDownloaderHTTPClient{})
		assert.False(t, ok)
	})
}
