package downloader

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDownloadW62_FailedInstallPreservesForeignStagedOccupant(t *testing.T) {
	payload := []byte("w62-image bytes")
	server := w41MediaServer(t, payload)
	defer server.Close()

	base := afero.NewMemMapFs()
	destDir := "/output/W62-FAIL"
	dest := destDir + "/poster.jpg"
	require.NoError(t, base.MkdirAll(destDir, 0o755))

	ctx, cancel := context.WithCancel(context.Background())
	plant := []byte("w62 foreign occupant at tempPath")
	var canceled, planted bool
	fs := &hookLstaterFS{
		hookFS: hookFS{
			Fs: base,
			openFile: func(name string, flags int, perm os.FileMode) (afero.File, error) {
				if !canceled && strings.HasPrefix(name, dest+".dlbusy") && flags&os.O_CREATE != 0 {
					cancel()
					canceled = true
				}
				return base.OpenFile(name, flags, perm)
			},
		},
		lstat: func(name string) (os.FileInfo, bool, error) {
			if canceled && !planted && strings.HasSuffix(name, ".tmp") {
				if err := afero.WriteFile(base, name, plant, 0o600); err != nil {
					return nil, false, err
				}
				planted = true
			}
			if ls, ok := base.(afero.Lstater); ok {
				return ls.LstatIfPossible(name)
			}
			info, err := base.Stat(name)
			return info, false, err
		},
	}

	var logs bytes.Buffer
	restore := logging.SetOutput(&logs)
	defer restore()

	d := NewDownloader(server.Client(), fs, &Config{}, nil)
	result, err := d.download(ctx, server.URL+"/poster.jpg", dest, MediaTypePoster, true)
	require.Error(t, err)
	require.True(t, canceled, "the cancel fired inside the busy-marker acquisition")
	_ = result

	entries, rerr := afero.ReadDir(base, destDir)
	require.NoError(t, rerr)
	found := false
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			got, gerr := afero.ReadFile(base, destDir+"/"+e.Name())
			require.NoError(t, gerr)
			if string(got) == string(plant) {
				found = true
			}
		}
	}
	require.True(t, found, "the foreign occupant at the staged name survived the failed install's cleanup")
	require.Contains(t, logs.String(), "no longer provably names the validated download",
		"the wave-62 preserve-dynamic log confirms foreign bytes are untouched")
}

func TestValidateURLScheme_UnsupportedFTP(t *testing.T) {
	err := validateURLScheme("ftp://files.example.com/video.mp4")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported URL scheme")
}

func TestDownload_ConnectionRefused(t *testing.T) {
	memFS := afero.NewMemMapFs()
	cfg := &Config{DownloadTimeout: 5}
	client := &http.Client{}
	downloader := NewDownloader(client, memFS, cfg, nil)

	result, err := downloader.download(context.Background(), "http://127.0.0.1:1/file.jpg", "/tmp/file.jpg", MediaTypeCover)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to download")
	assert.NotNil(t, result)
	assert.False(t, result.Downloaded)
}

func TestDownload_MkdirAllFailure(t *testing.T) {
	mockHTTP := mocks.NewMockHTTPClient(t)
	memFS := afero.NewMemMapFs()
	readOnlyFS := afero.NewReadOnlyFs(memFS)
	cfg := &Config{DownloadTimeout: 60, UserAgent: "test"}
	downloader := NewDownloader(mockHTTP, readOnlyFS, cfg, nil)

	result, err := downloader.download(context.Background(), "https://example.com/file.jpg", "/nested/path/file.jpg", MediaTypeCover)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to create directory")
	assert.NotNil(t, result)
	assert.False(t, result.Downloaded)
}

func TestPrimeDownloadOwnersGuardsAndPreservesExistingClaim(t *testing.T) {
	var nilDedup *sync.Map
	PrimeDownloadOwners(nilDedup, map[string]string{"movie": "owner"})

	dedup := &sync.Map{}
	existing := &downloadOwnerClaim{logicalKey: "taken", ownerKey: "old", done: make(chan struct{})}
	dedup.Store(ownerClaimKey("taken"), existing)
	PrimeDownloadOwners(dedup, map[string]string{
		"":        "owner",
		"blank":   " ",
		"taken":   "new",
		" fresh ": " owner ",
	})

	value, ok := dedup.Load(ownerClaimKey("taken"))
	require.True(t, ok)
	assert.Same(t, existing, value)
	value, ok = dedup.Load(ownerClaimKey("fresh"))
	require.True(t, ok)
	claim, ok := value.(*downloadOwnerClaim)
	require.True(t, ok)
	assert.Equal(t, "fresh", claim.logicalKey)
	assert.Equal(t, "owner", claim.ownerKey)
}

func TestDownloadOwnerClaimDestinationAndOutcome(t *testing.T) {
	claim := &downloadOwnerClaim{done: make(chan struct{})}
	assert.True(t, claim.bindDestination("/dest"))
	assert.True(t, claim.bindDestination("/dest"))
	assert.False(t, claim.bindDestination("/other"))
	claim.complete(true)
	dest, success := claim.outcome()
	assert.Equal(t, "/dest", dest)
	assert.True(t, success)
}

func TestAcquireDownloadReservationOwnerClaimBranches(t *testing.T) {
	t.Run("completed owner with same destination skips", func(t *testing.T) {
		dedup := &sync.Map{}
		claim := &downloadOwnerClaim{logicalKey: "movie", ownerKey: "first", destPath: "/dest", success: true, done: make(chan struct{})}
		dedup.Store(ownerClaimKey("movie"), claim)
		close(claim.done)

		reservation, skipped, err := acquireDownloadReservation(context.Background(), dedup, "/dest", "movie", "second")
		require.NoError(t, err)
		assert.True(t, skipped)
		assert.Nil(t, reservation)
	})

	t.Run("waiting on another owner honors cancellation", func(t *testing.T) {
		dedup := &sync.Map{}
		claim := &downloadOwnerClaim{logicalKey: "movie", ownerKey: "first", done: make(chan struct{})}
		dedup.Store(ownerClaimKey("movie"), claim)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		reservation, skipped, err := acquireDownloadReservation(ctx, dedup, "/dest", "movie", "second")
		assert.ErrorIs(t, err, context.Canceled)
		assert.False(t, skipped)
		assert.Nil(t, reservation)
		claim.complete(false)
	})

	t.Run("already-bound claim yields a fresh destination reservation", func(t *testing.T) {
		dedup := &sync.Map{}
		claim := &downloadOwnerClaim{logicalKey: "movie", ownerKey: "same", destPath: "/other", done: make(chan struct{})}
		dedup.Store(ownerClaimKey("movie"), claim)

		reservation, skipped, err := acquireDownloadReservation(context.Background(), dedup, "/dest", "movie", "same")
		require.NoError(t, err)
		assert.False(t, skipped)
		require.NotNil(t, reservation)
		finishDownloadReservation(dedup, "/dest", reservation, false)
		dedup.Delete(ownerClaimKey("movie"))
	})

}

func TestAcquireDownloadReservationRetriesAfterFailedOwnerClaim(t *testing.T) {
	dedup := &sync.Map{}
	claim := &downloadOwnerClaim{logicalKey: "movie", ownerKey: "first", done: make(chan struct{}, 1)}
	claim.done <- struct{}{}
	dedup.Store(ownerClaimKey("movie"), claim)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, skipped, err := acquireDownloadReservation(ctx, dedup, "/dest", "movie", "second")
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.False(t, skipped)
}

func TestFinishDownloadReservationRemovesCompletedOwnerClaim(t *testing.T) {
	dedup := &sync.Map{}
	claim := &downloadOwnerClaim{logicalKey: "movie", ownerKey: "owner", done: make(chan struct{})}
	reservation := &downloadReservation{done: make(chan struct{}), claim: claim}
	dest := "/dest"
	dedup.Store(dest, reservation)
	dedup.Store(ownerClaimKey("movie"), claim)

	finishDownloadReservation(dedup, dest, reservation, true)

	select {
	case <-reservation.done:
	default:
		t.Fatal("reservation completion was not published")
	}
	select {
	case <-claim.done:
	default:
		t.Fatal("owner completion was not published")
	}
	_, ok := dedup.Load(ownerClaimKey("movie"))
	assert.False(t, ok)
}

func newW41PublishCompletedRenameFs(base afero.Fs, dest string, err error, occupant []byte) (*hookFS, *string) {
	var staged string
	return &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			if filepath.Clean(newname) == filepath.Clean(dest) {
				staged = oldname
				if rerr := base.Rename(oldname, newname); rerr != nil {
					return rerr
				}
				if occupant != nil {
					if werr := afero.WriteFile(base, oldname, occupant, 0o644); werr != nil {
						return werr
					}
				}
				return err
			}
			return base.Rename(oldname, newname)
		},
	}, &staged
}

func w41MediaServer(t *testing.T, payload []byte) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(payload)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestDownloadW41_PublishCompletedBenignRefused(t *testing.T) {
	payload := []byte("w41-cover-bytes")
	server := w41MediaServer(t, payload)

	base := afero.NewMemMapFs()
	dest := "/output/W41-BENIGN/cover.jpg"
	completedErr := fmt.Errorf("no-replace publish %s -> %s: staged cleanup failed AND publish rollback failed: %w",
		dest+".staged", dest, fsutil.ErrPublishCompleted)
	fsW, _ := newW41PublishCompletedRenameFs(base, dest, completedErr, nil)
	d := NewDownloader(server.Client(), fsW, &Config{}, nil)

	result, err := d.download(context.Background(), server.URL+"/cover.jpg", dest, MediaTypeCover, true)
	require.Error(t, err, "an unproven completed publish is refused")
	require.ErrorIs(t, err, fsutil.ErrPublishCompleted)
	require.False(t, result.Downloaded, "replaced=false → dest never enters CreatedPaths for an unproven publish")
	require.False(t, result.producerIdentity.known)
	require.Equal(t, payload, mustReadDownloaderW7(t, base, dest), "the destination was published — the refusal certifies nothing")
}

func TestDownloadW59_SkipCleanupPreservesForeignOccupantAtTempPath(t *testing.T) {
	payload := []byte("w59-genuine-media-bytes")
	server := w41MediaServer(t, payload)

	base := afero.NewMemMapFs()
	destDir := "/output/W59-SKIP"
	dest := destDir + "/poster.jpg"
	require.NoError(t, base.MkdirAll(destDir, 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("existing artwork"), 0o644))

	plant := []byte("foreign-plant-occupant")
	var fired atomic.Bool
	fs := &hookLstaterFS{
		hookFS: hookFS{Fs: base},
		lstat: func(name string) (os.FileInfo, bool, error) {
			if strings.HasSuffix(name, ".tmp") && fired.CompareAndSwap(false, true) {
				if err := afero.WriteFile(base, name, plant, 0o600); err != nil {
					return nil, false, err
				}
			}
			if ls, ok := base.(afero.Lstater); ok {
				return ls.LstatIfPossible(name)
			}
			info, err := base.Stat(name)
			return info, false, err
		},
	}

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	defer restoreLog()

	d := NewDownloader(server.Client(), fs, &Config{}, nil)
	result, err := d.download(context.Background(), server.URL+"/poster.jpg", dest, MediaTypePoster, true)
	require.NoError(t, err)
	require.True(t, result.Skipped, "the unarmed-ledger install skipped")
	require.False(t, result.Downloaded)
	require.Equal(t, dest, result.LocalPath)
	require.True(t, fired.Load(), "the skip-cleanup SameFile gate must have Lstat'd the staged name")

	entries, rerr := afero.ReadDir(base, destDir)
	require.NoError(t, rerr)
	foundPlant := false
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			foundPlant = true
			got, gerr := afero.ReadFile(base, destDir+"/"+e.Name())
			require.NoError(t, gerr)
			require.Equal(t, plant, got, "the foreign plant at the staged tempPath was preserved byte-intact")
		}
	}
	require.True(t, foundPlant, "the staged tempPath (with the foreign plant) was NOT removed")
	require.Contains(t, logs.String(), "no longer provably names the validated download")
}

type stagingIOHTTPClient struct {
	body  io.ReadCloser
	calls int
}

func (c *stagingIOHTTPClient) Do(*http.Request) (*http.Response, error) {
	c.calls++
	return &http.Response{StatusCode: http.StatusOK, Body: c.body, Header: make(http.Header)}, nil
}

type stagingIOBody struct {
	io.Reader
	closes int
}

func (b *stagingIOBody) Close() error {
	b.closes++
	return nil
}

type stagingIOErrorReader struct{ err error }

func (r stagingIOErrorReader) Read([]byte) (int, error) { return 0, r.err }

func TestDownloadStagedIOFailuresPreserveExistingMedia(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		createErr, readErr, writeErr error
		closeErr, wantErr            error
		wantPrefix                   string
		retryable                    bool
	}{
		{name: "create", createErr: os.ErrPermission, wantErr: os.ErrPermission, wantPrefix: "failed to create file"},
		{name: "body read", readErr: io.ErrUnexpectedEOF, wantErr: io.ErrUnexpectedEOF, wantPrefix: "failed to write file", retryable: true},
		{name: "staging write", writeErr: io.ErrShortWrite, wantErr: io.ErrShortWrite, wantPrefix: "failed to write file"},
		{name: "staging close", closeErr: os.ErrPermission, wantErr: os.ErrPermission, wantPrefix: "failed to write file"},
		{name: "read error takes precedence over close", readErr: io.ErrUnexpectedEOF, closeErr: os.ErrPermission, wantErr: io.ErrUnexpectedEOF, wantPrefix: "failed to write file", retryable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := afero.NewMemMapFs()
			dir := filepath.Join(t.TempDir(), "output")
			dest := filepath.Join(dir, "cover.jpg")
			foreign := dest + ".foreign.tmp"
			require.NoError(t, base.MkdirAll(dir, 0o755))
			require.NoError(t, afero.WriteFile(base, dest, []byte("existing canonical bytes"), 0o600))
			require.NoError(t, afero.WriteFile(base, foreign, []byte("unowned staging bytes"), 0o600))
			var claims, writes, closes int
			var temp *hookFile
			var removed []string
			fs := &hookFS{
				Fs: base,
				openFile: func(name string, flags int, perm os.FileMode) (afero.File, error) {
					if flags&os.O_EXCL == 0 || !strings.HasSuffix(name, ".tmp") {
						return base.OpenFile(name, flags, perm)
					}
					claims++
					if tc.createErr != nil {
						return nil, tc.createErr
					}
					file, err := base.OpenFile(name, flags, perm)
					if err != nil {
						return nil, err
					}
					temp = &hookFile{
						File: file,
						write: func(p []byte) (int, error) {
							writes++
							if tc.writeErr != nil {
								n, werr := file.Write(p[:1])
								if werr != nil {
									return n, werr
								}
								return n, tc.writeErr
							}
							return file.Write(p)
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
				remove: func(name string) error {
					removed = append(removed, name)
					return base.Remove(name)
				},
			}
			var reader io.Reader = strings.NewReader("synthetic download bytes")
			if tc.readErr != nil {
				reader = io.MultiReader(reader, stagingIOErrorReader{err: tc.readErr})
			}
			body := &stagingIOBody{Reader: reader}
			client := &stagingIOHTTPClient{body: body}
			d := NewDownloader(client, fs, &Config{}, nil)
			result, err := d.download(t.Context(), "https://media.invalid/cover.jpg", dest, MediaTypeCover, true)
			require.EqualError(t, err, tc.wantPrefix+": "+tc.wantErr.Error())
			require.ErrorIs(t, err, tc.wantErr)
			require.Equal(t, tc.retryable, isRetryableError(err))
			require.NotNil(t, result)
			require.Same(t, err, result.Error)
			require.False(t, result.Downloaded)
			require.False(t, result.Replaced)
			require.False(t, result.Skipped)
			require.Equal(t, dest, result.LocalPath)
			require.Equal(t, 1, client.calls)
			require.Equal(t, 1, body.closes)
			require.Equal(t, 1, claims)
			if tc.createErr != nil {
				require.Nil(t, temp)
				require.Empty(t, removed, "a failed claim owns no file to remove")
			} else {
				require.NotNil(t, temp)
				require.Positive(t, writes, "the copy must actually write before the injected failure")
				require.Equal(t, 1, closes)
				require.Equal(t, []string{temp.Name()}, removed, "only the owned staging file may be removed")
				_, statErr := base.Stat(temp.Name())
				require.ErrorIs(t, statErr, os.ErrNotExist)
			}
			for path, want := range map[string]string{dest: "existing canonical bytes", foreign: "unowned staging bytes"} {
				got, readErr := afero.ReadFile(base, path)
				require.NoError(t, readErr)
				require.Equal(t, want, string(got))
			}
			entries, readErr := afero.ReadDir(base, dir)
			require.NoError(t, readErr)
			require.Len(t, entries, 2, "no owned staging, backup, or busy marker should survive")
		})
	}
}

func newW47TempExistOnceFs(base afero.Fs, plant []byte, once bool) (*hookFS, *atomic.Int32) {
	var fired atomic.Bool
	var claims atomic.Int32
	return &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if flag&os.O_EXCL != 0 && strings.HasSuffix(name, ".tmp") {
				claims.Add(1)
				if !once || fired.CompareAndSwap(false, true) {
					if plant != nil {
						if err := afero.WriteFile(base, name, plant, 0o600); err != nil {
							return nil, err
						}
					}
					return nil, os.ErrExist
				}
			}
			return base.OpenFile(name, flag, perm)
		},
	}, &claims
}

func w47MediaServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte("genuine downloaded bytes"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDownloadTempClaimW47_ExhaustionFailsWithoutTouchingOccupants(t *testing.T) {
	srv := w47MediaServer(t)
	base := afero.NewOsFs()
	dir := t.TempDir()
	dest := filepath.Join(dir, "cover.jpg")

	plant := []byte("occupant at every drawn temp name")
	fs, _ := newW47TempExistOnceFs(base, plant, false)
	d := NewDownloader(srv.Client(), fs, &Config{}, nil)

	result, err := d.download(context.Background(), srv.URL+"/cover.jpg", dest, MediaTypeCover)
	require.Error(t, err)
	require.ErrorContains(t, err, "download temp names exhausted")
	require.NotNil(t, result.Error)
	require.False(t, result.Downloaded)

	entries, rerr := os.ReadDir(dir)
	require.NoError(t, rerr)
	tmpCount := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			tmpCount++
			got, gerr := os.ReadFile(filepath.Join(dir, e.Name()))
			require.NoError(t, gerr)
			require.Equal(t, plant, got)
		}
	}
	require.Equal(t, downloadTempClaimTries, tmpCount, "one planted occupant per refused draw, all preserved")
}

func mustBaseFile(fs afero.Fs, name string) afero.File {
	f, err := fs.Open(name)
	if err != nil {
		panic(err)
	}
	return f
}

func TestValidateDownloadedMedia(t *testing.T) {
	t.Parallel()

	writeTmp := func(fs afero.Fs, body string) string {
		t.Helper()
		require.NoError(t, afero.WriteFile(fs, "/tmp-dl", []byte(body), 0o644))
		return "/tmp-dl"
	}

	cases := []struct {
		name        string
		contentType string
		body        string
		dest        string
		wantErr     bool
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
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fs := afero.NewMemMapFs()
			tmp := writeTmp(fs, tc.body)
			info, handle, err := validateDownloadedMedia(fs, tmp, tc.contentType, tc.dest)
			if handle != nil {
				defer func() { _ = handle.Close() }()
			}
			if tc.wantErr {
				require.Error(t, err)
				require.Nil(t, handle, "every refusal closes and returns no handle (wave-48)")
				require.Nil(t, info)
			} else {
				require.NoError(t, err)
				require.NotNil(t, handle, "acceptance hands the validated object's handle back OPEN (wave-48)")
				require.NotNil(t, info)
			}
		})
	}

	t.Run("open failure surfaces as error", func(t *testing.T) {
		t.Parallel()
		base := afero.NewMemMapFs()
		_, _, err := validateDownloadedMedia(&hookFS{
			Fs:   base,
			open: func(string) (afero.File, error) { return nil, errors.New("boom") },
		}, "/gone", "", "/out/cover.jpg")
		require.Error(t, err)
	})

	t.Run("read failure surfaces as error", func(t *testing.T) {
		t.Parallel()
		fs := afero.NewMemMapFs()
		tmp := writeTmp(fs, "opaque")
		_, _, err := validateDownloadedMedia(&hookFS{
			Fs: fs,
			open: func(name string) (afero.File, error) {
				return &hookFile{
					File: mustBaseFile(fs, name),
					read: func([]byte) (int, error) { return 0, errors.New("simulated read failure") },
				}, nil
			},
		}, tmp, "", "/out/cover.jpg")
		require.Error(t, err)
	})
}
