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

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDownloadW62_FailedInstallPreservesForeignStagedOccupant(t *testing.T) {
	srv, _ := serveBytes(t, "application/octet-stream", []byte("w62-image bytes"))
	base, destDir, dest, plant := afero.NewMemMapFs(), "/output/W62-FAIL", "/output/W62-FAIL/poster.jpg", "w62 foreign occupant at tempPath"
	require.NoError(t, base.MkdirAll(destDir, 0o755))
	ctx, cancel := context.WithCancel(context.Background())
	canceled, planted := false, false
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
				planted = true
				if err := afero.WriteFile(base, n, []byte(plant), 0o600); err != nil {
					return nil, false, err
				}
			}
			return baseLstat(base, n)
		},
	}
	logs := captureLogs(t)
	_, err := NewDownloader(srv.Client(), fs, &Config{}, nil).download(ctx, srv.URL+"/poster.jpg", dest, MediaTypePoster, true)
	require.True(t, err != nil && canceled && strings.Contains(logs.String(), "no longer provably names the validated download"))
	found := false
	for _, name := range dirNames(t, base, destDir) {
		found = found || (strings.HasSuffix(name, ".tmp") && string(mustRead(t, base, destDir+"/"+name)) == plant)
	}
	require.True(t, found)
}

func TestDownloadHTTPAndDirFailures(t *testing.T) {
	assert.ErrorContains(t, validateURLScheme("ftp://files.example.com/video.mp4"), "unsupported URL scheme")
	res, err := newMemDL(&http.Client{}, &Config{DownloadTimeout: 5}).download(context.Background(), "http://127.0.0.1:1/file.jpg", "/tmp/file.jpg", MediaTypeCover)
	assert.True(t, strings.Contains(err.Error(), "failed to download") && !res.Downloaded)
	client := stubHTTPClient{fn: func(*http.Request) (*http.Response, error) { t.Fatal("unexpected HTTP"); return nil, nil }}
	res, err = NewDownloader(client, afero.NewReadOnlyFs(afero.NewMemMapFs()), &Config{DownloadTimeout: 60, UserAgent: "test"}, nil).download(context.Background(), "https://example.com/file.jpg", "/nested/path/file.jpg", MediaTypeCover)
	assert.True(t, strings.Contains(err.Error(), "failed to create directory") && !res.Downloaded)
	srv, _ := serveBytes(t, "text/html; charset=utf-8", []byte("<html>blocked</html>"))
	fs, dest := afero.NewMemMapFs(), "/out/blocked.jpg"
	res, err = NewDownloader(srv.Client(), fs, &Config{}, nil).download(context.Background(), srv.URL+"/blocked.jpg", dest, MediaTypeCover)
	require.True(t, err != nil && res.Error == err && !res.Downloaded)
	requireMissing(t, fs, dest)
	assertNoUniqueTemps(t, fs, "/out")
}

func TestPrimeDownloadOwnersGuardsAndPreservesExistingClaim(t *testing.T) {
	PrimeDownloadOwners(nil, map[string]string{"movie": "owner"})
	dedup, existing := &sync.Map{}, &downloadOwnerClaim{logicalKey: "taken", ownerKey: "old", done: make(chan struct{})}
	dedup.Store(ownerClaimKey("taken"), existing)
	PrimeDownloadOwners(dedup, map[string]string{"": "owner", "blank": " ", "taken": "new", " fresh ": " owner "})
	val, ok := dedup.Load(ownerClaimKey("taken"))
	require.True(t, ok && val == existing)
	val, ok = dedup.Load(ownerClaimKey("fresh"))
	c := val.(*downloadOwnerClaim)
	require.True(t, ok && c.logicalKey == "fresh" && c.ownerKey == "owner")
}

func TestDownloadOwnerClaimAndReservationBranches(t *testing.T) {
	c := &downloadOwnerClaim{done: make(chan struct{})}
	assert.True(t, c.bindDestination("/dest") && c.bindDestination("/dest") && !c.bindDestination("/other"))
	c.complete(true)
	dest, ok := c.outcome()
	assert.True(t, dest == "/dest" && ok)

	dedup, done := &sync.Map{}, &downloadOwnerClaim{logicalKey: "movie", ownerKey: "first", destPath: "/dest", success: true, done: make(chan struct{})}
	close(done.done)
	dedup.Store(ownerClaimKey("movie"), done)
	res, skipped, err := acquireDownloadReservation(context.Background(), dedup, "/dest", "movie", "second")
	require.True(t, err == nil && skipped && res == nil)

	dedup, open := &sync.Map{}, &downloadOwnerClaim{logicalKey: "movie", ownerKey: "first", done: make(chan struct{})}
	dedup.Store(ownerClaimKey("movie"), open)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, skipped, err = acquireDownloadReservation(ctx, dedup, "/dest", "movie", "second")
	assert.True(t, errors.Is(err, context.Canceled) && !skipped && res == nil)
	open.complete(false)

	dedup = &sync.Map{}
	dedup.Store(ownerClaimKey("movie"), &downloadOwnerClaim{logicalKey: "movie", ownerKey: "same", destPath: "/other", done: make(chan struct{})})
	res, skipped, err = acquireDownloadReservation(context.Background(), dedup, "/dest", "movie", "same")
	require.True(t, err == nil && !skipped && res != nil)
	finishDownloadReservation(dedup, "/dest", res, false)

	dedup, failed := &sync.Map{}, &downloadOwnerClaim{logicalKey: "movie", ownerKey: "first", done: make(chan struct{}, 1)}
	failed.done <- struct{}{}
	dedup.Store(ownerClaimKey("movie"), failed)
	tctx, tcancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer tcancel()
	_, skipped, err = acquireDownloadReservation(tctx, dedup, "/dest", "movie", "second")
	assert.True(t, errors.Is(err, context.DeadlineExceeded) && !skipped)

	dedup, ow := &sync.Map{}, &downloadOwnerClaim{logicalKey: "movie", ownerKey: "owner", done: make(chan struct{})}
	res = &downloadReservation{done: make(chan struct{}), claim: ow}
	dedup.Store("/dest", res)
	dedup.Store(ownerClaimKey("movie"), ow)
	finishDownloadReservation(dedup, "/dest", res, true)
	<-res.done
	<-ow.done
	_, ok = dedup.Load(ownerClaimKey("movie"))
	assert.False(t, ok)
}

func TestDownloadW41_PublishCompletedBenignRefused(t *testing.T) {
	srv, _ := serveBytes(t, "application/octet-stream", []byte("w41-cover-bytes"))
	base, dest := afero.NewMemMapFs(), "/output/W41-BENIGN/cover.jpg"
	res, err := NewDownloader(srv.Client(), newPublishCompletedRenameFS(base, dest, fmt.Errorf("publish: %w", fsutil.ErrPublishCompleted)), &Config{}, nil).download(context.Background(), srv.URL+"/cover.jpg", dest, MediaTypeCover, true)
	require.True(t, errors.Is(err, fsutil.ErrPublishCompleted) && !res.Downloaded && !res.producerIdentity.known)
	requireBody(t, base, dest, "w41-cover-bytes")
}

func TestDownloadW59_SkipCleanupPreservesForeignOccupantAtTempPath(t *testing.T) {
	srv, _ := serveBytes(t, "application/octet-stream", []byte("w59-genuine-media-bytes"))
	base, destDir, dest := afero.NewMemMapFs(), "/output/W59-SKIP", "/output/W59-SKIP/poster.jpg"
	mustWriteAll(t, base, dest, "existing artwork")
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
	require.True(t, err == nil && res.Skipped && !res.Downloaded && res.LocalPath == dest && fired.Load() && strings.Contains(logs.String(), "no longer provably names the validated download"))
	found := false
	for _, name := range dirNames(t, base, destDir) {
		if strings.HasSuffix(name, ".tmp") {
			found = true
			requireBody(t, base, destDir+"/"+name, "foreign-plant-occupant")
		}
	}
	require.True(t, found)
}

type stagingIOBody struct {
	io.Reader
	closes int
}

func (b *stagingIOBody) Close() error { b.closes++; return nil }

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
		base, dir := afero.NewMemMapFs(), filepath.Join(t.TempDir(), "output")
		dest, foreign := filepath.Join(dir, "cover.jpg"), filepath.Join(dir, "cover.jpg.foreign.tmp")
		mustWriteAll(t, base, dest, "existing canonical bytes")
		mustWrite(t, base, foreign, "unowned staging bytes")
		var claims, writes, closes, calls int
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
							k, _ := file.Write(b[:1])
							return k, tc.writeErr
						}
						return file.Write(b)
					},
					close: func() error {
						closes++
						if err := file.Close(); err != nil {
							return err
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
			r = io.MultiReader(r, &failReader{err: tc.readErr})
		}
		body := &stagingIOBody{Reader: r}
		client := stubHTTPClient{fn: func(*http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: http.StatusOK, Body: body, Header: make(http.Header)}, nil
		}}
		res, err := NewDownloader(client, fs, &Config{}, nil).download(t.Context(), "https://media.invalid/cover.jpg", dest, MediaTypeCover, true)
		require.True(t, err.Error() == tc.wantPrefix+": "+tc.wantErr.Error() && errors.Is(err, tc.wantErr) && isRetryableError(err) == tc.retryable && res.Error == err && !res.Downloaded && !res.Replaced && !res.Skipped && res.LocalPath == dest && calls == 1 && body.closes == 1 && claims == 1, tc.name)
		if tc.createErr != nil {
			require.True(t, temp == nil && len(removed) == 0, tc.name)
		} else {
			require.True(t, temp != nil && writes > 0 && closes == 1 && len(removed) == 1 && removed[0] == temp.Name(), tc.name)
			requireMissing(t, base, temp.Name())
		}
		requireBody(t, base, dest, "existing canonical bytes")
		requireBody(t, base, foreign, "unowned staging bytes")
		require.Len(t, dirNames(t, base, dir), 2)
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
	require.True(t, err != nil && strings.Contains(err.Error(), "download temp names exhausted") && res.Error != nil && !res.Downloaded)
	cnt := 0
	for _, name := range dirNames(t, base, dir) {
		if strings.HasSuffix(name, ".tmp") {
			cnt++
			requireBodyOS(t, filepath.Join(dir, name), "occupant")
		}
	}
	require.Equal(t, downloadTempClaimTries, cnt)
}

func TestValidateDownloadedMedia(t *testing.T) {
	for _, tc := range []struct {
		ct, body, dest string
		wantErr        bool
	}{
		{"text/html; charset=utf-8", "image-ish", "/out/cover.jpg", true},
		{"text/plain", "rate limit exceeded", "/out/cover.jpg", true},
		{"application/json", "image-ish", "/out/cover.jpg", true},
		{"application/xml", "image-ish", "/out/cover.jpg", true},
		{"text/xml", "image-ish", "/out/cover.jpg", true},
		{"application/atom+xml", "image-ish", "/out/cover.jpg", true},
		{"application/octet-stream", "<!DOCTYPE html><html></html>", "/out/cover.jpg", true},
		{"application/octet-stream", "<html><body>blocked</body></html>", "/out/cover.jpg", true},
		{"application/octet-stream", "<head><title>err</title></head>", "/out/cover.jpg", true},
		{"application/octet-stream", "<?xml version='1.0'?><Error/>", "/out/cover.jpg", true},
		{"application/octet-stream", "<Error><Code>Denied</Code></Error>", "/out/cover.jpg", true},
		{"application/octet-stream", "<Response><Status>403</Status></Response>", "/out/cover.jpg", true},
		{"", `{"error":"nope"}`, "/out/cover.jpg", true},
		{"", "\xff\xd8\xff\xe0jpeg-bytes", "/out/cover.jpg", false},
		{"", "rate limit exceeded", "/out/payload.dat", false},
	} {
		fs := afero.NewMemMapFs()
		mustWrite(t, fs, "/tmp-dl", tc.body)
		info, h, err := validateDownloadedMedia(fs, "/tmp-dl", tc.ct, tc.dest)
		if h != nil {
			_ = h.Close()
		}
		require.True(t, (err != nil) == tc.wantErr && (h == nil) == tc.wantErr && (info == nil) == tc.wantErr, tc.body)
	}
	_, _, err := validateDownloadedMedia(newOpenFS(afero.NewMemMapFs(), func(string) (afero.File, error) { return nil, errors.New("boom") }), "/gone", "", "/out/cover.jpg")
	require.Error(t, err)
	fs := afero.NewMemMapFs()
	mustWrite(t, fs, "/tmp-dl", "opaque")
	_, _, err = validateDownloadedMedia(newOpenFS(fs, func(n string) (afero.File, error) {
		f, oerr := fs.Open(n)
		require.NoError(t, oerr)
		return &hookFile{File: f, read: func([]byte) (int, error) { return 0, errors.New("read fail") }}, nil
	}), "/tmp-dl", "", "/out/cover.jpg")
	require.Error(t, err)
}

func TestStallReaderAndErrorHelpers(t *testing.T) {
	r := NewStallReader(newMockReadCloser([]byte("hello"), 0), 0, context.Background())
	n, err := r.Read(make([]byte, 10))
	require.True(t, (err == nil || err == io.EOF) && n == 5)
	_ = r.Close()

	ctx, cancel := context.WithCancel(context.Background())
	r2 := NewStallReader(newMockReadCloser(nil, time.Hour), 10*time.Second, ctx)
	cancel()
	_, err = r2.Read(make([]byte, 16))
	assert.True(t, errors.Is(err, context.Canceled) && !IsDownloadStalled(err))
	_ = r2.Close()

	zr := newMockReadCloser(nil, time.Millisecond)
	zr.zeroByte = true
	r3, buf, start := NewStallReader(zr, 100*time.Millisecond, context.Background()), make([]byte, 10), time.Now()
	for err = nil; err == nil; _, err = r3.Read(buf) {
	}
	assert.True(t, IsDownloadStalled(err) && time.Since(start) <= 500*time.Millisecond)
	_ = r3.Close()

	for _, e := range []error{downloadStalledError{}, downloadTruncatedError{}, downloadEmptyError{}} {
		var ne net.Error
		assert.True(t, errors.As(e, &ne) && ne.Timeout() && ne.Temporary())
	}
	_, ok := unwrapClient(&adaptiveDownloaderHTTPClient{})
	assert.True(t, IsDownloadTruncated(fmt.Errorf("%w: 5 of 10", errDownloadTruncated)) && !IsDownloadTruncated(errDownloadStalled) && IsDownloadEmpty(fmt.Errorf("%w: 0", errDownloadEmpty)) && !IsDownloadEmpty(errDownloadStalled) && redactURL("://invalid") == "://invalid" && !ok)
}

func TestDownload_FC2UsesTheUserAgentThatSignedTheURL(t *testing.T) {
	for url, want := range map[string]string{
		"https://vip-videoprem2190.fc2.com/up/cut.mp4": config.DefaultScraperUserAgent,
		"https://notfc2.com/cut.mp4":                   "custom",
	} {
		var got string
		client := stubHTTPClient{fn: func(req *http.Request) (*http.Response, error) {
			got = req.Header.Get("User-Agent")
			return nil, errors.New("stop")
		}}
		_, err := newMemDL(client, &Config{DownloadTimeout: 60, UserAgent: "custom"}).download(context.Background(), url, "/tmp/trailer.mp4", MediaTypeTrailer)
		require.Error(t, err)
		assert.Equal(t, want, got, url)
	}
}
