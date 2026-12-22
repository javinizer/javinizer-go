package scanner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeOSFiles(t *testing.T, dir string, files map[string]string) []string {
	t.Helper()
	paths := make([]string, 0, len(files))
	for name, body := range files {
		p := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
		paths = append(paths, p)
	}
	return paths
}

func TestScanner_ScanSingleFromHandleAndBasicFilters(t *testing.T) {
	tmpDir := t.TempDir()
	paths := writeOSFiles(t, tmpDir, map[string]string{
		"movie1.mp4":         "v1",
		"movie2.mkv":         "v2",
		"movie3-trailer.mp4": "tr",
		"document.txt":       "txt",
		"subdir/nested.mp4":  "nested",
	})
	dirNamedVideo := filepath.Join(tmpDir, "dir.mp4")
	require.NoError(t, os.Mkdir(dirNamedVideo, 0o755))

	cfg := &Config{Extensions: []string{".mp4", ".mkv"}, ExcludePatterns: []string{"*-trailer*"}}
	s := NewScanner(afero.NewOsFs(), cfg)

	dirFile, err := os.Open(tmpDir)
	require.NoError(t, err)
	defer func() { _ = dirFile.Close() }()
	res, err := s.ScanSingleFromHandle(dirFile, tmpDir)
	require.NoError(t, err)
	require.Len(t, res.Files, 2)
	assert.GreaterOrEqual(t, res.SkippedCount, 2)
	for _, f := range res.Files {
		assert.NotEqual(t, "nested.mp4", f.Name)
		assert.True(t, filepath.IsAbs(f.Path))
		assert.Equal(t, tmpDir, filepath.Dir(f.Path))
	}

	_, err = s.ScanSingleFromHandle(nil, tmpDir)
	require.ErrorContains(t, err, "nil")

	filtered := s.Filter(append(paths, dirNamedVideo, "/nonexistent/file1.mp4"))
	assert.Len(t, filtered, 3)
	for _, f := range filtered {
		assert.NotEqual(t, "movie3-trailer.mp4", filepath.Base(f.Path))
	}
	assert.Empty(t, s.Filter([]string{"/nonexistent/a.mp4", "/nonexistent/b.mkv"}))

	_, err = s.Scan("/nonexistent/path/that/does/not/exist")
	assert.Error(t, err)
	_, err = s.ScanSingle("/nonexistent/file.mp4")
	assert.Error(t, err)

	var iface ScannerInterface = s
	r, err := iface.Scan(tmpDir)
	require.NoError(t, err)
	assert.Len(t, r.Files, 3)
	r, err = iface.ScanWithFilter(context.Background(), tmpDir, 1, "movie")
	require.NoError(t, err)
	assert.Len(t, r.Files, 1)
	r, err = iface.ScanSingle(filepath.Join(tmpDir, "movie1.mp4"))
	require.NoError(t, err)
	assert.Len(t, r.Files, 1)
}

func TestScanner_LimitsMinSizeAndErrors(t *testing.T) {
	tmpDir := t.TempDir()
	for i := range 200 {
		require.NoError(t, os.WriteFile(filepath.Join(tmpDir, fmt.Sprintf("movie%03d.mp4", i)), []byte("x"), 0o644))
	}
	s := NewScanner(afero.NewOsFs(), &Config{Extensions: []string{".mp4"}})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := s.ScanWithLimits(ctx, tmpDir, 0)
	require.NoError(t, err)
	assert.True(t, res.TimedOut)
	assert.Less(t, len(res.Files), 200)

	skipDir := t.TempDir()
	for i := range MaxSkippedFiles + 100 {
		name := fmt.Sprintf("doc%04d.txt", i)
		require.NoError(t, os.WriteFile(filepath.Join(skipDir, name), []byte("t"), 0o644))
	}
	res, err = s.ScanWithLimits(context.Background(), skipDir, 0)
	require.NoError(t, err)
	assert.Len(t, res.Skipped, MaxSkippedFiles)
	assert.Greater(t, res.SkippedCount, MaxSkippedFiles)

	sizeDir := t.TempDir()
	makeSized := func(name string, sz int64) string {
		p := filepath.Join(sizeDir, name)
		f, err := os.Create(p)
		require.NoError(t, err)
		require.NoError(t, f.Truncate(sz))
		require.NoError(t, f.Close())
		return p
	}
	small := makeSized("small.mp4", 10*1024*1024)
	_ = makeSized("large.mp4", 100*1024*1024)
	minS := NewScanner(afero.NewOsFs(), &Config{Extensions: []string{".mp4"}, MinSizeMB: 50})
	assert.False(t, minS.shouldIncludeFile(small, nil))
	res, err = minS.ScanWithFilter(context.Background(), sizeDir, 0, "")
	require.NoError(t, err)
	require.Len(t, res.Files, 1)
	assert.Equal(t, "large.mp4", res.Files[0].Name)

	if runtime.GOOS != "windows" {
		unreadable := filepath.Join(t.TempDir(), "unreadable")
		require.NoError(t, os.Mkdir(unreadable, 0o755))
		if err := os.Chmod(unreadable, 0o000); err == nil {
			defer func() { _ = os.Chmod(unreadable, 0o755) }()
			_, err = s.ScanSingle(unreadable)
			assert.Error(t, err)
		}
	}

	assert.Nil(t, ConfigFromAppConfig(nil))
	cfg := ConfigFromAppConfig(&config.Config{Matching: config.MatchingConfig{Extensions: []string{".mp4"}, MinSizeMB: 100, ExcludePatterns: []string{"sample"}}})
	require.NotNil(t, cfg)
	assert.Equal(t, 100, cfg.MinSizeMB)
	assert.Equal(t, []string{"sample"}, cfg.ExcludePatterns)
}

type cancelOnStatFs struct {
	afero.Fs
	onStat func()
}

func (c *cancelOnStatFs) Stat(name string) (os.FileInfo, error) {
	c.onStat()
	return c.Fs.Stat(name)
}

func TestScanner_MemMapFsPaths(t *testing.T) {
	fs := afero.NewMemMapFs()
	root, err := filepath.Abs("/library")
	require.NoError(t, err)
	sub := filepath.Join(root, "2026", "StudioA")
	require.NoError(t, fs.MkdirAll(sub, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(sub, "IPX-123.mp4"), []byte("v"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(sub, "SSIS-999.mp4"), []byte("v"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(sub, "movie-trailer.mp4"), []byte("v"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(sub, "readme.txt"), []byte("t"), 0o644))
	require.NoError(t, fs.MkdirAll(filepath.Join(sub, "nested"), 0o755))

	s := NewScanner(fs, &Config{Extensions: []string{".mp4"}, ExcludePatterns: []string{"*-trailer*"}})
	res, err := s.ScanWithFilter(context.Background(), root, 0, "IPX-123")
	require.NoError(t, err)
	require.Len(t, res.Files, 1)
	assert.Equal(t, filepath.Join(sub, "IPX-123.mp4"), res.Files[0].Path)

	res, err = s.ScanSingle(sub)
	require.NoError(t, err)
	assert.Len(t, res.Files, 2)
	assert.Equal(t, 2, res.SkippedCount)

	res, err = s.ScanSingle(filepath.Join(sub, "movie-trailer.mp4"))
	require.NoError(t, err)
	assert.Empty(t, res.Files)
	assert.Equal(t, 1, res.SkippedCount)

	fs2 := afero.NewMemMapFs()
	r2, err := filepath.Abs("/root")
	require.NoError(t, err)
	require.NoError(t, fs2.MkdirAll(r2, 0o755))
	for i := range 150 {
		require.NoError(t, afero.WriteFile(fs2, filepath.Join(r2, fmt.Sprintf("f%03d.mp4", i)), []byte("v"), 0o644))
	}
	ctx, cancel := context.WithCancel(context.Background())
	count := 0
	s2 := NewScanner(&cancelOnStatFs{Fs: fs2, onStat: func() {
		count++
		if count >= 101 {
			cancel()
		}
	}}, &Config{Extensions: []string{".mp4"}})
	res, err = s2.ScanWithFilter(ctx, r2, 0, "")
	require.NoError(t, err)
	assert.True(t, res.TimedOut)
}

type scannerMetadataFailureFS struct {
	afero.Fs
	statFailurePath  string
	lstatFailurePath string
	failure          error
	calls            []string
}

func (fs *scannerMetadataFailureFS) Stat(path string) (os.FileInfo, error) {
	fs.calls = append(fs.calls, "stat:"+path)
	if path == fs.statFailurePath {
		return nil, fs.failure
	}
	return fs.Fs.Stat(path)
}

func (fs *scannerMetadataFailureFS) LstatIfPossible(path string) (os.FileInfo, bool, error) {
	fs.calls = append(fs.calls, "lstat:"+path)
	if path == fs.lstatFailurePath {
		return nil, true, fs.failure
	}
	return fs.Fs.(afero.Lstater).LstatIfPossible(path)
}

func TestScannerFailureIsolation(t *testing.T) {
	t.Run("root metadata failure", func(t *testing.T) {
		root := t.TempDir()
		child := filepath.Join(root, "movie.mp4")
		require.NoError(t, os.WriteFile(child, []byte("original"), 0o600))
		cause := errors.New("root unavailable")
		failure := &os.PathError{Op: "lstat", Path: root, Err: cause}
		fs := &scannerMetadataFailureFS{Fs: afero.NewOsFs(), lstatFailurePath: root, failure: failure}
		res, err := NewScanner(fs, &Config{Extensions: []string{".mp4"}}).ScanWithFilter(context.Background(), root, 0, "")
		require.ErrorIs(t, err, cause)
		assert.Same(t, failure, err)
		assert.Nil(t, res)
		assert.Equal(t, []string{"stat:" + root, "lstat:" + root}, fs.calls)
	})

	for _, recursive := range []bool{true, false} {
		t.Run(fmt.Sprintf("entry failure recursive=%t", recursive), func(t *testing.T) {
			root := t.TempDir()
			writeOSFiles(t, root, map[string]string{"a.mp4": "a", "b.mp4": "b", "c.mp4": "c"})
			failed := filepath.Join(root, "b.mp4")
			cause := errors.New("entry unavailable")
			failure := &os.PathError{Op: "lstat", Path: failed, Err: cause}
			fs := &scannerMetadataFailureFS{Fs: afero.NewOsFs(), lstatFailurePath: failed, failure: failure}
			s := NewScanner(fs, &Config{Extensions: []string{".mp4"}})
			var (
				res *ScanResult
				err error
			)
			if recursive {
				res, err = s.ScanWithFilter(context.Background(), root, 0, "")
			} else {
				res, err = s.ScanSingle(root)
			}
			require.NoError(t, err)
			require.Len(t, res.Errors, 1)
			assert.Same(t, failure, res.Errors[0])
			require.Len(t, res.Files, 2)
			assert.Empty(t, res.Skipped)
			assert.Zero(t, res.SkippedCount)
			assert.Equal(t, []string{"lstat:" + filepath.Join(root, "a.mp4"), "lstat:" + failed, "lstat:" + filepath.Join(root, "c.mp4")}, fs.calls[len(fs.calls)-3:])
		})
	}

	for _, isDir := range []bool{false, true} {
		t.Run(fmt.Sprintf("single stat after lstat dir=%t", isDir), func(t *testing.T) {
			p := t.TempDir()
			if !isDir {
				p = filepath.Join(p, "movie.mp4")
				require.NoError(t, os.WriteFile(p, []byte("m"), 0o600))
			}
			cause := errors.New("stat fail")
			failure := &os.PathError{Op: "stat", Path: p, Err: cause}
			fs := &scannerMetadataFailureFS{Fs: afero.NewOsFs(), statFailurePath: p, failure: failure}
			res, err := NewScanner(fs, &Config{Extensions: []string{".mp4"}}).ScanSingle(p)
			require.ErrorIs(t, err, cause)
			assert.Same(t, failure, err)
			assert.Nil(t, res)
			assert.Equal(t, []string{"lstat:" + p, "stat:" + p}, fs.calls)
		})
	}

	t.Run("closed directory handle", func(t *testing.T) {
		root := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(root, "movie.mp4"), []byte("m"), 0o600))
		dir, err := os.Open(root)
		require.NoError(t, err)
		require.NoError(t, dir.Close())
		_, readErr := dir.ReadDir(-1)
		var expected, actual *os.PathError
		require.ErrorAs(t, readErr, &expected)
		res, err := NewScanner(afero.NewOsFs(), &Config{Extensions: []string{".mp4"}}).ScanSingleFromHandle(dir, root)
		require.ErrorIs(t, err, expected.Err)
		require.ErrorAs(t, err, &actual)
		assert.Equal(t, root, actual.Path)
		assert.Nil(t, res)
	})
}

func TestScanner_Symlinks(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	healthy := filepath.Join(root, "healthy.mp4")
	target := filepath.Join(outside, "target.mp4")
	targetDir := filepath.Join(outside, "target-dir")
	nested := filepath.Join(targetDir, "nested.mp4")
	require.NoError(t, os.Mkdir(targetDir, 0o700))
	for _, p := range []string{healthy, target, nested} {
		require.NoError(t, os.WriteFile(p, []byte("unchanged"), 0o600))
	}
	fileLink, dirLink := filepath.Join(root, "linked.mp4"), filepath.Join(root, "linked-dir")
	for link, dest := range map[string]string{fileLink: target, dirLink: targetDir} {
		if err := os.Symlink(dest, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}

	s := NewScanner(afero.NewOsFs(), &Config{Extensions: []string{".mp4"}})
	for _, mode := range []string{"recursive", "single", "handle"} {
		var (
			res *ScanResult
			err error
		)
		switch mode {
		case "recursive":
			res, err = s.ScanWithFilter(context.Background(), root, 0, "")
		case "single":
			res, err = s.ScanSingle(root)
		case "handle":
			dir, oerr := os.Open(root)
			require.NoError(t, oerr)
			t.Cleanup(func() { assert.NoError(t, dir.Close()) })
			res, err = s.ScanSingleFromHandle(dir, root)
			_, serr := dir.Stat()
			assert.NoError(t, serr)
		}
		require.NoError(t, err, mode)
		require.Len(t, res.Files, 1, mode)
		assert.Equal(t, healthy, res.Files[0].Path)
		assert.Empty(t, res.Errors)
		assert.Equal(t, 2, res.SkippedCount)
		assert.ElementsMatch(t, []string{fileLink, dirLink}, res.Skipped)
	}

	res, err := s.ScanSingle(fileLink)
	require.NoError(t, err)
	assert.Empty(t, res.Files)
	assert.Equal(t, []string{fileLink}, res.Skipped)

	filtered := s.Filter([]string{healthy, fileLink})
	require.Len(t, filtered, 1)
	assert.Equal(t, "healthy.mp4", filtered[0].Name)

	res, err = s.ScanWithFilter(context.Background(), dirLink, 0, "")
	require.NoError(t, err)
	assert.Empty(t, res.Files)
	assert.GreaterOrEqual(t, res.SkippedCount, 1)
}

type disappearingWalkRootFS struct {
	afero.Fs
	ownedRoot string
	removed   bool
}

func (fs *disappearingWalkRootFS) LstatIfPossible(path string) (os.FileInfo, bool, error) {
	info, possible, err := fs.Fs.(afero.Lstater).LstatIfPossible(path)
	if err == nil && path == fs.ownedRoot && !fs.removed {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, possible, fmt.Errorf("not a non-link directory")
		}
		if err := os.Remove(fs.ownedRoot); err != nil {
			return nil, possible, err
		}
		fs.removed = true
	}
	return info, possible, err
}

func TestScanWalkDisappearedRootIsReportedWithoutLosingResult(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "owned-empty-scan-root")
	foreign := filepath.Join(parent, "keep.mp4")
	require.NoError(t, os.Mkdir(root, 0o700))
	require.NoError(t, os.WriteFile(foreign, []byte("outside"), 0o600))
	fs := &disappearingWalkRootFS{Fs: afero.NewOsFs(), ownedRoot: root}
	s := NewScanner(fs, &Config{Extensions: []string{".mp4"}})

	res, err := s.ScanWithFilter(context.Background(), root, 0, "")
	require.NoError(t, err)
	require.True(t, fs.removed)
	require.Len(t, res.Errors, 1)
	require.ErrorIs(t, res.Errors[0], os.ErrNotExist)
	var pathErr *os.PathError
	require.ErrorAs(t, res.Errors[0], &pathErr)
	assert.Equal(t, root, pathErr.Path)
	assert.Empty(t, res.Files)
	assert.Zero(t, res.TotalScanned)

	require.NoError(t, os.Mkdir(root, 0o700))
	movie := filepath.Join(root, "retry.mp4")
	require.NoError(t, os.WriteFile(movie, []byte("retry"), 0o600))
	retry, err := s.Scan(root)
	require.NoError(t, err)
	assert.Empty(t, retry.Errors)
	require.Len(t, retry.Files, 1)
	assert.Equal(t, movie, retry.Files[0].Path)
}

func TestScannerRelativePathsAfterWorkingDirectoryRemoved(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux removed-working-directory contract")
	}
	originalWD, err := os.Getwd()
	require.NoError(t, err)
	originalPWD, hadPWD := os.LookupEnv("PWD")
	parent := t.TempDir()
	emptyChild, media := filepath.Join(parent, "empty-cwd"), filepath.Join(parent, "media")
	require.NoError(t, os.Mkdir(emptyChild, 0o700))
	require.NoError(t, os.Mkdir(media, 0o700))
	video, control := filepath.Join(media, "video.mp4"), filepath.Join(media, "notes.txt")
	require.NoError(t, os.WriteFile(video, []byte("owned video"), 0o600))
	require.NoError(t, os.WriteFile(control, []byte("sentinel"), 0o600))
	vInfo, err := os.Stat(video)
	require.NoError(t, err)
	want := models.FileMatchInfo{Path: video, Name: "video.mp4", Extension: ".mp4", Size: vInfo.Size(), ModTime: vInfo.ModTime()}
	s := NewScanner(afero.NewOsFs(), &Config{Extensions: []string{".mp4"}})

	assertScans := func(t *testing.T, dir, file string) {
		t.Helper()
		res, err := s.ScanWithLimits(t.Context(), dir, 0)
		require.NoError(t, err)
		require.Equal(t, []models.FileMatchInfo{want}, res.Files)
		require.Equal(t, []string{control}, res.Skipped)
		require.Equal(t, 2, res.TotalScanned)
		res, err = s.ScanSingle(file)
		require.NoError(t, err)
		require.Equal(t, []models.FileMatchInfo{want}, res.Files)
	}
	assertRestored := func() {
		t.Helper()
		wd, err := os.Getwd()
		require.NoError(t, err)
		pwd, ok := os.LookupEnv("PWD")
		require.True(t, wd == originalWD && ok == hadPWD && pwd == originalPWD)
	}
	t.Run("unavailable_cwd", func(t *testing.T) {
		t.Chdir(emptyChild)
		require.NoError(t, os.Remove(emptyChild))
		_, err := s.ScanWithLimits(t.Context(), "media", 0)
		require.ErrorIs(t, err, os.ErrNotExist)
		_, err = s.ScanSingle(filepath.Join("media", "video.mp4"))
		require.ErrorIs(t, err, os.ErrNotExist)
		assertScans(t, media, video)
	})
	assertRestored()
	t.Run("relative_recovers", func(t *testing.T) {
		t.Chdir(parent)
		assertScans(t, "media", filepath.Join("media", "video.mp4"))
	})
	assertRestored()
	require.NoDirExists(t, emptyChild)
}
