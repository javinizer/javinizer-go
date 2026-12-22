package downloader

import (
	"context"
	"errors"
	"image"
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

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newStatErrorFS(base afero.Fs, path string, err error) *hookFS {
	return &hookFS{
		Fs: base,
		stat: func(name string) (os.FileInfo, error) {
			if filepath.Clean(name) == filepath.Clean(nativePath(path)) {
				return nil, err
			}
			return base.Stat(name)
		},
	}
}

func nativePath(path string) string {
	return filepath.FromSlash(path)
}

func TestDownload_EmptyBodyDoesNotReplaceExisting(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
	}))
	defer server.Close()

	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/output/TEST-001-fanart.jpg", []byte("old bytes"), 0644))
	d := NewDownloader(server.Client(), fs, &Config{DownloadCover: true}, nil)
	outcome, err := d.Download(context.Background(), DownloadCmd{
		Movie:                  &models.Movie{ID: "TEST-001", Poster: models.PosterState{CoverURL: server.URL + "/cover.jpg"}},
		DestDir:                "/output",
		OverwriteExistingMedia: true,
	})
	require.Error(t, err, "an empty 200 body must fail the download, not silently succeed")

	got, readErr := afero.ReadFile(fs, "/output/TEST-001-fanart.jpg")
	require.NoError(t, readErr)
	assert.Equal(t, []byte("old bytes"), got)

	var coverResult *DownloadResult
	for i := range outcome.Results {
		if outcome.Results[i].Type == MediaTypeCover {
			coverResult = &outcome.Results[i]
		}
	}
	require.NotNil(t, coverResult)
	assert.False(t, coverResult.Downloaded)
	assert.False(t, coverResult.Replaced, "nothing may be reported replaced when the body was empty")
	require.Error(t, coverResult.Error)
	assert.Contains(t, coverResult.Error.Error(), "0 bytes")
}

type truncatingTransport struct{}

type shortCleanBody struct {
	payload []byte
	done    bool
}

func (b *shortCleanBody) Read(p []byte) (int, error) {
	if b.done {
		return 0, io.EOF
	}
	b.done = true
	return copy(p, b.payload), nil
}

func (b *shortCleanBody) Close() error { return nil }

func (t truncatingTransport) RoundTrip(_ *http.Request) (*http.Response, error) {
	return &http.Response{
		Status:        "200 OK",
		StatusCode:    http.StatusOK,
		Header:        make(http.Header),
		ContentLength: 1000,
		Body:          &shortCleanBody{payload: []byte("short")},
	}, nil
}

func TestDownload_DeclaredLengthMismatchDoesNotReplaceExisting(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/output/TEST-001-fanart.jpg", []byte("old bytes"), 0644))
	d := NewDownloader(&http.Client{Transport: truncatingTransport{}}, fs, &Config{DownloadCover: true}, nil)
	_, err := d.Download(context.Background(), DownloadCmd{
		Movie:                  &models.Movie{ID: "TEST-001", Poster: models.PosterState{CoverURL: "http://unit.test/cover.jpg"}},
		DestDir:                "/output",
		OverwriteExistingMedia: true,
	})
	require.Error(t, err)

	got, readErr := afero.ReadFile(fs, "/output/TEST-001-fanart.jpg")
	require.NoError(t, readErr)
	assert.Equal(t, []byte("old bytes"), got, "existing media must be preserved byte-for-byte")
}

func TestDownload_OverwriteFalseKeepsExisting(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte("new bytes"))
	}))
	defer server.Close()

	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/output/TEST-002-fanart.jpg", []byte("old bytes"), 0644))
	d := NewDownloader(server.Client(), fs, &Config{DownloadCover: true}, nil)
	outcome, err := d.Download(context.Background(), DownloadCmd{
		Movie:   &models.Movie{ID: "TEST-002", Poster: models.PosterState{CoverURL: server.URL + "/cover.jpg"}},
		DestDir: "/output",
	})
	require.NoError(t, err)
	assert.Equal(t, int32(0), requests.Load())
	assert.False(t, outcome.Results[0].Downloaded)
	assert.False(t, outcome.Results[0].Replaced)
}

func TestDownload_OverwriteCroppedCreatesAndRecordsCreatedPath(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		img := image.NewRGBA(image.Rect(0, 0, 600, 400))
		_ = jpeg.Encode(w, img, &jpeg.Options{Quality: 90})
	}))
	defer server.Close()

	fs := afero.NewMemMapFs()
	d := NewDownloader(server.Client(), fs, &Config{
		DownloadPoster: true,
		MediaFormatConfig: organizer.MediaFormatConfig{
			PosterFormat: "<ID>-poster.jpg",
		},
	}, nil)
	path := nativePath("/output/TEST-008-poster.jpg")
	outcome, err := d.Download(context.Background(), DownloadCmd{
		Movie: &models.Movie{
			ID:     "TEST-008",
			Poster: models.PosterState{CoverURL: server.URL + "/cover.jpg", ShouldCropPoster: true},
		},
		DestDir:                "/output",
		OverwriteExistingMedia: true,
	})
	require.NoError(t, err)
	require.NotNil(t, outcome)
	var posterResult *DownloadResult
	for i := range outcome.Results {
		if outcome.Results[i].Type == MediaTypePoster {
			posterResult = &outcome.Results[i]
		}
	}
	require.NotNil(t, posterResult)
	assert.True(t, posterResult.Downloaded)
	assert.False(t, posterResult.Replaced)
	assert.Contains(t, outcome.DownloadedPaths, path)
	assert.Contains(t, outcome.CreatedPaths, path)
	assertNoUniqueTemps(t, fs, "/output")
}

func TestDownload_OverwritePartTwoDownloadsActressWhenItIsOnlyPart(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte("new actress"))
	}))
	defer server.Close()

	d := NewDownloader(server.Client(), afero.NewMemMapFs(), &Config{DownloadActress: true}, nil)
	results, err := d.downloadAllWithExtrafanart(context.Background(), &models.Movie{
		ID:        "TEST-013",
		Actresses: []models.Actress{{FirstName: "Test", LastName: "Actress", ThumbURL: server.URL + "/actress.jpg"}},
	}, "/output", &MultipartInfo{IsMultiPart: true, PartNumber: 2}, false, true, &sync.Map{})

	require.NoError(t, err)
	actressResults := make([]DownloadResult, 0, 1)
	for _, result := range results {
		if result.Type == MediaTypeActress {
			actressResults = append(actressResults, result)
		}
	}
	require.Len(t, actressResults, 1)
	assert.True(t, actressResults[0].Downloaded)
	assert.Equal(t, int32(1), requests.Load())
}

func TestDownload_OverwriteStatErrorDoesNotFetch(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte("unexpected"))
	}))
	defer server.Close()

	base := afero.NewMemMapFs()
	path := nativePath("/output/TEST-005-fanart.jpg")
	statErr := errors.New("permission denied")
	fs := newStatErrorFS(base, path, statErr)
	d := NewDownloader(server.Client(), fs, &Config{DownloadCover: true}, nil)
	result, err := d.download(context.Background(), server.URL+"/cover.jpg", path, MediaTypeCover, true, nil)
	require.Error(t, err)
	assert.ErrorIs(t, err, statErr)
	assert.Equal(t, int32(0), requests.Load())
	assert.False(t, result.Downloaded)
}

func TestDownload_DedupSharedDestinationClaimsOnce(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte("shared bytes"))
	}))
	defer server.Close()

	fs := afero.NewMemMapFs()
	d := NewDownloader(server.Client(), fs, &Config{}, nil)
	path := "/output/shared.jpg"
	dedup := &sync.Map{}
	results := make([]*DownloadResult, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			results[index], errs[index] = d.download(context.Background(), server.URL+"/shared.jpg", path, MediaTypeTrailer, true, dedup)
		}(i)
	}
	wg.Wait()

	assert.Equal(t, int32(1), requests.Load())
	assert.NoError(t, errs[0])
	assert.NoError(t, errs[1])
	downloaded := 0
	skipped := 0
	for _, result := range results {
		if result.Downloaded {
			downloaded++
		}
		if result.Skipped {
			skipped++
		}
	}
	assert.Equal(t, 1, downloaded)
	assert.Equal(t, 1, skipped)
	assertNoUniqueTemps(t, fs, "/output")
	result, err := d.download(context.Background(), server.URL+"/shared.jpg", path, MediaTypeTrailer, true, &sync.Map{}, downloadLedger{opID: "test-op-solo", recorder: &armedTestLedger{}})
	require.NoError(t, err)
	assert.True(t, result.Downloaded)
	assert.True(t, result.Replaced, "armed overwrite of the shared dest classifies as replace")
	assert.Equal(t, int32(2), requests.Load())
}

type stagedHTTPClient struct {
	requests atomic.Int32
	ready    chan struct{}
	release  <-chan struct{}
}

func (c *stagedHTTPClient) Do(req *http.Request) (*http.Response, error) {
	c.requests.Add(1)
	return &http.Response{
		StatusCode:    http.StatusOK,
		Body:          &stagedHTTPBody{ready: c.ready, release: c.release},
		Header:        make(http.Header),
		ContentLength: 2,
		Request:       req,
	}, nil
}

type stagedHTTPBody struct {
	ready     chan<- struct{}
	release   <-chan struct{}
	notified  bool
	remaining int
}

func (b *stagedHTTPBody) Read(p []byte) (int, error) {
	if !b.notified {
		b.notified = true
		b.remaining = 2
		p[0] = 'x'
		b.remaining--
		b.ready <- struct{}{}
		<-b.release
		return 1, nil
	}
	if b.remaining > 0 {
		p[0] = 'y'
		b.remaining--
		return 1, io.EOF
	}
	return 0, io.EOF
}

func (b *stagedHTTPBody) Close() error { return nil }

func TestDownload_UniqueTempsWithoutDedup(t *testing.T) {
	ready := make(chan struct{}, 2)
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	client := &stagedHTTPClient{ready: ready, release: release}
	defer releaseAll()

	fs := afero.NewMemMapFs()
	d := NewDownloader(client, fs, &Config{}, nil)
	path := "/output/collision.jpg"
	var wg sync.WaitGroup
	results := make([]*DownloadResult, 2)
	errs := make([]error, 2)
	for i := range results {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			results[index], errs[index] = d.download(context.Background(), "https://example.test/collision.jpg", path, MediaTypeTrailer, true, nil)
		}(i)
	}
	<-ready
	<-ready
	entries, readErr := afero.ReadDir(fs, "/output")
	require.NoError(t, readErr)
	tempCount := 0
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			tempCount++
		}
	}
	assert.Equal(t, 2, tempCount)
	releaseAll()
	wg.Wait()

	assert.Equal(t, int32(2), client.requests.Load())
	assert.NoError(t, errs[0])
	assert.NoError(t, errs[1])
	downloaded := 0
	skipped := 0
	for _, r := range results {
		if r.Downloaded {
			downloaded++
		}
		if r.Skipped {
			skipped++
		}
	}
	assert.Equal(t, 1, downloaded, "exactly one winner installs its bytes")
	assert.Equal(t, 1, skipped, "the race loser skips")
	assertNoUniqueTemps(t, fs, "/output")
}

func assertNoUniqueTemps(t *testing.T, fs afero.Fs, dir string) {
	entries, err := afero.ReadDir(fs, dir)
	require.NoError(t, err)
	for _, entry := range entries {
		assert.False(t, strings.HasSuffix(entry.Name(), ".tmp"), "temporary file remains: %s", filepath.Join(dir, entry.Name()))
		assert.False(t, strings.HasSuffix(entry.Name(), ".full.tmp"), "full temporary file remains: %s", filepath.Join(dir, entry.Name()))
		assert.False(t, strings.HasSuffix(entry.Name(), ".crop.tmp"), "crop temporary file remains: %s", filepath.Join(dir, entry.Name()))
	}
}

type armedTestLedger struct {
	mu       sync.Mutex
	records  []replacementRecord
	released []replacementRecord
	pendings []pendingRecord
}

type replacementRecord struct {
	replacedPath string
	backupPath   string
}

type pendingRecord struct {
	replacedPath string
	backupPath   string
	kind         string
}

func (l *armedTestLedger) RecordReplacement(_ context.Context, _, replacedPath, backupPath string, _ ...models.ReplacementBackupFacts) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.records = append(l.records, replacementRecord{replacedPath, backupPath})
	return nil
}

func (l *armedTestLedger) ConfirmReplacement(_ context.Context, _, _, _ string) error {
	return nil
}

func (l *armedTestLedger) MarkReplacementRestorePendingKind(_ context.Context, _, replacedPath, backupPath, kind string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pendings = append(l.pendings, pendingRecord{replacedPath: replacedPath, backupPath: backupPath, kind: kind})
	return nil
}

func (l *armedTestLedger) getPendings() []pendingRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]pendingRecord, len(l.pendings))
	copy(out, l.pendings)
	return out
}

func (l *armedTestLedger) ReleaseReplacement(_ context.Context, _, replacedPath, backupPath string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.released = append(l.released, replacementRecord{replacedPath: replacedPath, backupPath: backupPath})
	for i, r := range l.records {
		if r.replacedPath == replacedPath && r.backupPath == backupPath {
			l.records = append(l.records[:i], l.records[i+1:]...)
			break
		}
	}
	return nil
}

func (l *armedTestLedger) get() []replacementRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]replacementRecord, len(l.records))
	copy(out, l.records)
	return out
}

func TestDownloader_ExistedDetectionInsideDestLock(t *testing.T) {
	srvPayload := map[string][]byte{"a": []byte("payload-a-aaaaa"), "b": []byte("payload-b-bbbbb")}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		key := strings.TrimPrefix(r.URL.Path, "/")
		_, _ = w.Write(srvPayload[key])
	}))
	defer server.Close()

	fs := afero.NewMemMapFs()
	path := "/output/OLD-4-fanart.jpg"
	require.NoError(t, afero.WriteFile(fs, path, []byte("seed old"), 0644))
	d := NewDownloader(server.Client(), fs, &Config{}, nil)
	rec := &armedTestLedger{}

	var wg sync.WaitGroup
	results := make([]*DownloadResult, 2)
	errs := make([]error, 2)
	for i, key := range []string{"a", "b"} {
		wg.Add(1)
		go func(idx int, k string) {
			defer wg.Done()
			results[idx], errs[idx] = d.download(context.Background(), server.URL+"/"+k, path, MediaTypeCover, true, nil,
				downloadLedger{opID: "op-race-" + k, recorder: rec})
		}(i, key)
	}
	wg.Wait()

	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	assert.Len(t, rec.get(), 2, "every replacement journaled")
	for _, r := range results {
		assert.True(t, r.Downloaded)
		assert.True(t, r.Replaced, "inside-lock classification marks each writer's predecessor")
	}
	got, rerr := afero.ReadFile(fs, path)
	require.NoError(t, rerr)
	assert.Contains(t, [][]byte{srvPayload["a"], srvPayload["b"]}, got, "final bytes are one complete payload")
}

func TestDownload_ConfirmFailureRollsBackAndRetracts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte("new-bytes"))
	}))
	defer server.Close()

	fs := afero.NewMemMapFs()
	dest := "/output/CNF-1-poster.jpg"
	old := []byte("old-bytes")
	require.NoError(t, afero.WriteFile(fs, dest, old, 0644))

	d := NewDownloader(server.Client(), fs, &Config{DownloadCover: true}, nil)
	rec := &confirmFailingLedger{armedTestLedger: &armedTestLedger{}, err: errors.New("db wedged")}
	result, err := d.download(context.Background(), server.URL+"/cover.jpg", dest, MediaTypeCover, true, nil,
		downloadLedger{opID: "op-confirm-fail", recorder: rec})

	require.Error(t, err, "unconfirmed installs must not report success")
	assert.False(t, result.Downloaded)
	got, rerr := afero.ReadFile(fs, dest)
	require.NoError(t, rerr)
	assert.Equal(t, old, got, "rollback restored pre-existing bytes")
	assert.Empty(t, rec.get(), "stale entry retracted via ReleaseReplacement")
	entries, _ := afero.ReadDir(fs, "/output")
	backups := 0
	for _, e := range entries {
		if strings.Contains(e.Name(), ".dlbak.") {
			backups++
		}
	}
	assert.Equal(t, 0, backups, "a successfully released rollback must not leak an unjournaled backup")
}

type confirmFailingLedger struct {
	*armedTestLedger
	err error
}

func (l *confirmFailingLedger) ConfirmReplacement(context.Context, string, string, string) error {
	return l.err
}

type confirmAndReleaseFailingLedger struct {
	*armedTestLedger
	err error
}

func (l *confirmAndReleaseFailingLedger) ConfirmReplacement(context.Context, string, string, string) error {
	return l.err
}
func (l *confirmAndReleaseFailingLedger) ReleaseReplacement(context.Context, string, string, string) error {
	return l.err
}

func TestDownload_OverwriteAsideFailureRefusesDestroy(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte("new"))
	}))
	defer server.Close()

	base := afero.NewMemMapFs()
	dest := "/output/ASF-poster.jpg"
	old := []byte("old")
	require.NoError(t, afero.WriteFile(base, dest, old, 0644))
	fs := &hookFS{
		Fs: base,
		rename: func(src, dst string) error {
			if strings.Contains(src, dest) || strings.Contains(dst, dest) {
				return errors.New("rename wedged")
			}
			return base.Rename(src, dst)
		},
	}
	d := NewDownloader(server.Client(), fs, &Config{DownloadCover: true}, nil)
	rec := &armedTestLedger{}
	_, err := d.download(context.Background(), server.URL+"/cover.jpg", dest, MediaTypeCover, true, nil,
		downloadLedger{opID: "op-asf", recorder: rec})
	require.Error(t, err)
	require.Contains(t, err.Error(), "set aside")
	got, rerr := afero.ReadFile(base, dest)
	require.NoError(t, rerr)
	assert.Equal(t, old, got, "pre-existing bytes intact after the refused swap")
	assert.Empty(t, rec.get(), "nothing journaled when the set-aside failed")
}

func TestDownload_OverwriteDirectoryDestination_RefusesTree(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte("new"))
	}))
	defer server.Close()

	fs := afero.NewMemMapFs()
	dest := "/output/DEST-DIR"
	require.NoError(t, fs.MkdirAll(dest, 0o755))
	require.NoError(t, afero.WriteFile(fs, dest+"/keep.txt", []byte("keep"), 0o644))

	d := NewDownloader(server.Client(), fs, &Config{DownloadCover: true}, nil)
	rec := &armedTestLedger{}
	result, err := d.download(context.Background(), server.URL+"/cover.jpg", dest, MediaTypeCover, true, nil,
		downloadLedger{opID: "op-dir", recorder: rec})
	require.NoError(t, err)
	require.False(t, result.Downloaded)
	assert.True(t, result.Skipped, "directory destination skips instead of overwriting")
	assert.Empty(t, rec.get())
	exists, _ := afero.Exists(fs, dest+"/keep.txt")
	require.True(t, exists, "directory's contents never moved")
}

func TestDownload_OverwriteSymlinkDestination_Refuses(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs elevated privilege on Windows")
	}
	fs := afero.NewOsFs()
	tmp := t.TempDir()
	realPath := filepath.Join(tmp, "real.jpg")
	linkPath := filepath.Join(tmp, "link.jpg")
	require.NoError(t, os.WriteFile(realPath, []byte("real"), 0o644))
	require.NoError(t, os.Symlink(realPath, linkPath))

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte("new"))
	}))
	defer server.Close()

	d := NewDownloader(server.Client(), fs, &Config{DownloadCover: true}, nil)
	rec := &armedTestLedger{}
	result, err := d.download(context.Background(), server.URL+"/cover.jpg", linkPath, MediaTypeCover, true, nil,
		downloadLedger{opID: "op-sym", recorder: rec})
	require.NoError(t, err)
	assert.True(t, result.Skipped)
	assert.False(t, result.Downloaded)
	assert.Empty(t, rec.get())

	target, _ := os.Readlink(linkPath)
	require.NotEmpty(t, target, "link object preserved")
	body, _ := os.ReadFile(realPath)
	require.Equal(t, []byte("real"), body, "target bytes untouched")
}
