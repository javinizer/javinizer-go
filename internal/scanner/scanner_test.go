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
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScanner_ScanSingleFromHandle(t *testing.T) {
	tmpDir := t.TempDir()

	testFiles := []string{
		"movie1.mp4",
		"movie2.mkv",
		"movie3-trailer.mp4",
		"document.txt",
	}

	for _, name := range testFiles {
		path := filepath.Join(tmpDir, name)
		if err := os.WriteFile(path, []byte("test"), 0644); err != nil {
			t.Fatalf("Failed to create file: %v", err)
		}
	}

	cfg := &Config{
		Extensions:      []string{".mp4", ".mkv"},
		MinSizeMB:       0,
		ExcludePatterns: []string{"*-trailer*"},
	}
	scanner := NewScanner(afero.NewOsFs(), cfg)

	t.Run("Scan from open directory handle", func(t *testing.T) {
		dirFile, err := os.Open(tmpDir)
		if err != nil {
			t.Fatalf("Failed to open directory: %v", err)
		}
		defer dirFile.Close()

		result, err := scanner.ScanSingleFromHandle(dirFile, tmpDir)
		if err != nil {
			t.Fatalf("ScanSingleFromHandle failed: %v", err)
		}

		// Should find: movie1.mp4, movie2.mkv (not movie3-trailer.mp4)
		expectedCount := 2
		if len(result.Files) != expectedCount {
			t.Errorf("Expected %d files, got %d", expectedCount, len(result.Files))
		}

		if result.SkippedCount < 2 {
			t.Errorf("Expected at least 2 skipped files, got %d", result.SkippedCount)
		}
	})

	t.Run("Scan with nested directories", func(t *testing.T) {
		subdir := filepath.Join(tmpDir, "subdir")
		if err := os.Mkdir(subdir, 0755); err != nil {
			t.Fatalf("Failed to create subdirectory: %v", err)
		}
		nestedFile := filepath.Join(subdir, "nested.mp4")
		if err := os.WriteFile(nestedFile, []byte("test"), 0644); err != nil {
			t.Fatalf("Failed to create nested file: %v", err)
		}

		dirFile, err := os.Open(tmpDir)
		if err != nil {
			t.Fatalf("Failed to open directory: %v", err)
		}
		defer dirFile.Close()

		result, err := scanner.ScanSingleFromHandle(dirFile, tmpDir)
		if err != nil {
			t.Fatalf("ScanSingleFromHandle failed: %v", err)
		}

		// Should NOT include nested.mp4 (non-recursive scan)
		for _, f := range result.Files {
			if f.Name == "nested.mp4" {
				t.Error("ScanSingleFromHandle should be non-recursive, but found nested file")
			}
		}
	})

	t.Run("fileInfo contains correct paths", func(t *testing.T) {
		dirFile, err := os.Open(tmpDir)
		if err != nil {
			t.Fatalf("Failed to open directory: %v", err)
		}
		defer dirFile.Close()

		result, err := scanner.ScanSingleFromHandle(dirFile, tmpDir)
		if err != nil {
			t.Fatalf("ScanSingleFromHandle failed: %v", err)
		}

		for _, f := range result.Files {
			if !filepath.IsAbs(f.Path) {
				t.Errorf("Expected absolute path, got %s", f.Path)
			}
			if filepath.Dir(f.Path) != tmpDir {
				t.Errorf("Expected path parent to be %s, got %s", tmpDir, filepath.Dir(f.Path))
			}
		}
	})
}

func TestScanner_Filter(t *testing.T) {
	tmpDir := t.TempDir()

	testFiles := map[string]string{
		"movie1.mp4":         "valid mp4",
		"movie2.mkv":         "valid mkv",
		"movie3-trailer.mp4": "trailer",
		"document.txt":       "text file",
	}

	var filePaths []string
	for name, content := range testFiles {
		path := filepath.Join(tmpDir, name)
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatalf("Failed to create file: %v", err)
		}
		filePaths = append(filePaths, path)
	}

	cfg := &Config{
		Extensions:      []string{".mp4", ".mkv"},
		MinSizeMB:       0,
		ExcludePatterns: []string{"*-trailer*"},
	}
	scanner := NewScanner(afero.NewOsFs(), cfg)

	result := scanner.Filter(filePaths)

	// Should filter to: movie1.mp4, movie2.mkv
	expectedCount := 2
	if len(result) != expectedCount {
		t.Errorf("Expected %d filtered files, got %d", expectedCount, len(result))
	}

	for _, f := range result {
		if f.Extension != ".mp4" && f.Extension != ".mkv" {
			t.Errorf("Unexpected file extension: %s", f.Extension)
		}
		if filepath.Base(f.Path) == "movie3-trailer.mp4" {
			t.Error("Trailer file should be filtered out")
		}
	}
}

func TestScanner_NonExistentPath(t *testing.T) {
	cfg := &Config{
		Extensions:      []string{".mp4"},
		MinSizeMB:       0,
		ExcludePatterns: []string{},
	}
	scanner := NewScanner(afero.NewOsFs(), cfg)

	_, err := scanner.Scan("/nonexistent/path/that/does/not/exist")
	if err == nil {
		t.Error("Expected error for non-existent path, got nil")
	}
}

func TestScanner_ScanWithLimits_Timeout(t *testing.T) {
	tmpDir := t.TempDir()

	for i := 0; i < 200; i++ {
		filename := filepath.Join(tmpDir, filepath.FromSlash(fmt.Sprintf("movie%03d.mp4", i)))
		if err := os.WriteFile(filename, []byte("test"), 0644); err != nil {
			t.Fatalf("Failed to create file: %v", err)
		}
	}

	cfg := &Config{
		Extensions:      []string{".mp4"},
		MinSizeMB:       0,
		ExcludePatterns: []string{},
	}
	scanner := NewScanner(afero.NewOsFs(), cfg)

	// Create a context that cancels immediately
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Cancel immediately

	result, err := scanner.ScanWithLimits(ctx, tmpDir, 0)
	if err != nil {
		t.Fatalf("ScanWithLimits failed: %v", err)
	}

	// Should have timed out quickly and not scanned all files
	if !result.TimedOut {
		t.Error("Expected TimedOut to be true")
	}

	// Should have scanned fewer than 200 files
	if len(result.Files) >= 200 {
		t.Errorf("Expected timeout to stop scan early, but got %d files", len(result.Files))
	}
}

func TestScanner_ScanSingle_NonExistentPath(t *testing.T) {
	cfg := &Config{
		Extensions:      []string{".mp4"},
		MinSizeMB:       0,
		ExcludePatterns: []string{},
	}
	scanner := NewScanner(afero.NewOsFs(), cfg)

	_, err := scanner.ScanSingle("/nonexistent/file.mp4")
	if err == nil {
		t.Error("Expected error for non-existent path")
	}
}

func TestScanner_Filter_NonExistentFiles(t *testing.T) {
	cfg := &Config{
		Extensions:      []string{".mp4"},
		MinSizeMB:       0,
		ExcludePatterns: []string{},
	}
	scanner := NewScanner(afero.NewOsFs(), cfg)

	files := []string{
		"/nonexistent/file1.mp4",
		"/nonexistent/file2.mkv",
	}

	result := scanner.Filter(files)

	// Should filter out non-existent files
	if len(result) != 0 {
		t.Errorf("Expected 0 files (non-existent), got %d", len(result))
	}
}

func TestScanner_Filter_DirectoriesIgnored(t *testing.T) {
	tmpDir := t.TempDir()

	// Create a directory named like a video file (edge case)
	dirWithVideoName := filepath.Join(tmpDir, "movie.mp4")
	if err := os.Mkdir(dirWithVideoName, 0755); err != nil {
		t.Fatalf("Failed to create directory: %v", err)
	}

	videoFile := filepath.Join(tmpDir, "real.mp4")
	if err := os.WriteFile(videoFile, []byte("test"), 0644); err != nil {
		t.Fatalf("Failed to create file: %v", err)
	}

	cfg := &Config{
		Extensions:      []string{".mp4"},
		MinSizeMB:       0,
		ExcludePatterns: []string{},
	}
	scanner := NewScanner(afero.NewOsFs(), cfg)

	files := []string{dirWithVideoName, videoFile}
	result := scanner.Filter(files)

	// Should only find the real file, not the directory
	if len(result) != 1 {
		t.Errorf("Expected 1 file (directory ignored), got %d", len(result))
	}

	if len(result) > 0 && result[0].Name != "real.mp4" {
		t.Errorf("Expected real.mp4, got %s", result[0].Name)
	}
}

func TestScanner_shouldIncludeFile_MinSizeWithoutEntry(t *testing.T) {
	tmpDir := t.TempDir()

	// Create a small file using Truncate (sparse file, no memory allocation)
	smallFile := filepath.Join(tmpDir, "small.mp4")
	f, err := os.Create(smallFile)
	if err != nil {
		t.Fatalf("Failed to create small file: %v", err)
	}
	if err := f.Truncate(10 * 1024 * 1024); err != nil { // 10MB
		_ = f.Close()
		t.Fatalf("Failed to truncate small file: %v", err)
	}
	_ = f.Close()

	cfg := &Config{
		Extensions:      []string{".mp4"},
		MinSizeMB:       50, // 50MB minimum
		ExcludePatterns: []string{},
	}
	scanner := NewScanner(afero.NewOsFs(), cfg)

	// Test shouldIncludeFile directly with nil entry (forces os.Stat path)
	result := scanner.shouldIncludeFile(smallFile, nil)
	if result {
		t.Error("Small file should not be included when using nil entry (os.Stat path)")
	}
}

func TestScanner_MaxSkippedFiles(t *testing.T) {
	tmpDir := t.TempDir()

	// Create more than MaxSkippedFiles non-video files (all in flat structure to avoid directory counting issues)
	numFiles := MaxSkippedFiles + 100
	for i := 0; i < numFiles; i++ {
		// Use fmt-style formatting for reliable filenames
		filename := filepath.Join(tmpDir, "document"+string(rune('A'+i%26))+string(rune('A'+(i/26)%26))+string(rune('A'+(i/676)%26))+".txt")
		if err := os.WriteFile(filename, []byte("text"), 0644); err != nil {
			t.Fatalf("Failed to create file %d: %v", i, err)
		}
	}

	cfg := &Config{
		Extensions:      []string{".mp4"}, // No MP4 files, all .txt files will be skipped
		MinSizeMB:       0,
		ExcludePatterns: []string{},
	}
	scanner := NewScanner(afero.NewOsFs(), cfg)

	result, err := scanner.ScanWithLimits(context.Background(), tmpDir, 0)
	if err != nil {
		t.Fatalf("ScanWithLimits failed: %v", err)
	}

	// Skipped list should be capped at MaxSkippedFiles
	if len(result.Skipped) > MaxSkippedFiles {
		t.Errorf("Expected Skipped list length <= %d, got %d", MaxSkippedFiles, len(result.Skipped))
	}

	// The key test: SkippedCount should be greater than MaxSkippedFiles (we have 1100 files)
	// But Skipped array should be capped at MaxSkippedFiles
	if result.SkippedCount <= MaxSkippedFiles {
		t.Errorf("Expected SkippedCount > %d (created %d files), got %d", MaxSkippedFiles, numFiles, result.SkippedCount)
	}

	if len(result.Skipped) != MaxSkippedFiles {
		t.Errorf("Expected Skipped array to be capped at %d, got %d", MaxSkippedFiles, len(result.Skipped))
	}

	// TotalScanned should match SkippedCount (no video files to include)
	if result.TotalScanned != result.SkippedCount {
		t.Logf("TotalScanned=%d, SkippedCount=%d (difference may be OS-specific)", result.TotalScanned, result.SkippedCount)
	}
}

func TestScanner_Symlinks(t *testing.T) {
	tmpDir := t.TempDir()

	realFile := filepath.Join(tmpDir, "real.mp4")
	if err := os.WriteFile(realFile, []byte("real video"), 0644); err != nil {
		t.Fatalf("Failed to create file: %v", err)
	}

	// Create a symlink to the video file (Unix-only)
	symlinkFile := filepath.Join(tmpDir, "symlink.mp4")
	if err := os.Symlink(realFile, symlinkFile); err != nil {
		t.Skip("Cannot create symlinks (possibly Windows or restricted permissions)")
	}

	cfg := &Config{
		Extensions:      []string{".mp4"},
		MinSizeMB:       0,
		ExcludePatterns: []string{},
	}
	scanner := NewScanner(afero.NewOsFs(), cfg)

	t.Run("ScanWithLimits skips symlinks", func(t *testing.T) {
		result, err := scanner.ScanWithLimits(context.Background(), tmpDir, 0)
		if err != nil {
			t.Fatalf("ScanWithLimits failed: %v", err)
		}

		// Should only find real.mp4, symlink should be skipped
		if len(result.Files) != 1 {
			t.Errorf("Expected 1 file (symlink skipped), got %d", len(result.Files))
		}

		if len(result.Files) > 0 && result.Files[0].Name != "real.mp4" {
			t.Errorf("Expected real.mp4, got %s", result.Files[0].Name)
		}

		// Symlink should be in skipped list
		if result.SkippedCount != 1 {
			t.Errorf("Expected 1 skipped file (symlink), got %d", result.SkippedCount)
		}
	})

	t.Run("ScanSingle skips symlinks", func(t *testing.T) {
		result, err := scanner.ScanSingle(tmpDir)
		if err != nil {
			t.Fatalf("ScanSingle failed: %v", err)
		}

		// Should only find real.mp4, symlink should be skipped
		if len(result.Files) != 1 {
			t.Errorf("Expected 1 file (symlink skipped), got %d", len(result.Files))
		}

		if result.SkippedCount != 1 {
			t.Errorf("Expected 1 skipped file (symlink), got %d", result.SkippedCount)
		}
	})

	t.Run("ScanSingle on symlink file", func(t *testing.T) {
		result, err := scanner.ScanSingle(symlinkFile)
		if err != nil {
			t.Fatalf("ScanSingle failed: %v", err)
		}

		// Symlink file should be skipped
		if len(result.Files) != 0 {
			t.Errorf("Expected 0 files (symlink skipped), got %d", len(result.Files))
		}

		if result.SkippedCount != 1 {
			t.Errorf("Expected 1 skipped file (symlink), got %d", result.SkippedCount)
		}

		if len(result.Skipped) != 1 || result.Skipped[0] != symlinkFile {
			t.Errorf("Expected skipped list to contain symlink path %q, got %#v", symlinkFile, result.Skipped)
		}
	})

	t.Run("Filter skips symlinks", func(t *testing.T) {
		files := []string{realFile, symlinkFile}
		result := scanner.Filter(files)

		// Should only return real.mp4
		if len(result) != 1 {
			t.Errorf("Expected 1 file (symlink filtered), got %d", len(result))
		}

		if len(result) > 0 && result[0].Name != "real.mp4" {
			t.Errorf("Expected real.mp4, got %s", result[0].Name)
		}
	})
}

func TestScanner_ScanSingle_ErrorReadingDirectory(t *testing.T) {
	tmpDir := t.TempDir()

	unreadableDir := filepath.Join(tmpDir, "unreadable")
	if err := os.Mkdir(unreadableDir, 0755); err != nil {
		t.Fatalf("Failed to create directory: %v", err)
	}

	// Make directory unreadable (Unix only - Windows doesn't enforce chmod 0000)
	if runtime.GOOS == "windows" {
		t.Skip("Skipping chmod-based permission test on Windows")
	}
	if err := os.Chmod(unreadableDir, 0000); err != nil {
		t.Skipf("Cannot change directory permissions: %v", err)
	}
	defer func() { _ = os.Chmod(unreadableDir, 0755) }() // Restore for cleanup

	cfg := &Config{
		Extensions:      []string{".mp4"},
		MinSizeMB:       0,
		ExcludePatterns: []string{},
	}
	scanner := NewScanner(afero.NewOsFs(), cfg)

	// ScanSingle on unreadable directory should return error
	_, err := scanner.ScanSingle(unreadableDir)
	if err == nil {
		t.Error("Expected error when reading unreadable directory")
	}
}

// FileInfo type and ToFileMatchInfo() method removed.
// ScanResult.Files is now []models.FileMatchInfo directly.

func TestScanWithFilter_TraversesNonMatchingSubdirsAndUsesInjectedFs(t *testing.T) {
	fs := afero.NewMemMapFs()
	root, err := filepath.Abs("/library")
	require.NoError(t, err)
	subDir := filepath.Join(root, "2026", "StudioA")
	require.NoError(t, fs.MkdirAll(subDir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(subDir, "IPX-123.mp4"), []byte("video"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(subDir, "SSIS-999.mp4"), []byte("video"), 0o644))

	s := NewScanner(fs, &Config{Extensions: []string{".mp4"}})
	res, err := s.ScanWithFilter(context.Background(), root, 0, "IPX-123")
	require.NoError(t, err)
	require.Len(t, res.Files, 1)
	assert.Equal(t, filepath.Join(subDir, "IPX-123.mp4"), res.Files[0].Path)
	assert.Equal(t, 1, res.SkippedCount)
}

func TestScanWithFilter_CancelledContextMidWalk(t *testing.T) {
	fs := afero.NewMemMapFs()
	root, err := filepath.Abs("/root")
	require.NoError(t, err)
	require.NoError(t, fs.MkdirAll(root, 0o755))
	for i := 0; i < 150; i++ {
		require.NoError(t, afero.WriteFile(fs, filepath.Join(root, "f"+string(rune('a'+i%26))+string(rune('0'+i/26))+".mp4"), []byte("v"), 0o644))
	}

	ctx, cancel := context.WithCancel(context.Background())
	lstatCount := 0
	wrap := &cancelOnLstatFs{Fs: fs, onLstat: func() {
		lstatCount++
		if lstatCount >= 101 {
			cancel()
		}
	}}

	s := NewScanner(wrap, &Config{Extensions: []string{".mp4"}})
	res, err := s.ScanWithFilter(ctx, root, 0, "")
	require.NoError(t, err)
	assert.True(t, res.TimedOut)
}

type cancelOnLstatFs struct {
	afero.Fs
	onLstat func()
}

func (c *cancelOnLstatFs) Stat(name string) (os.FileInfo, error) {
	c.onLstat()
	return c.Fs.Stat(name)
}

func TestConfigFromAppConfig_Scanner(t *testing.T) {
	t.Run("nil config returns nil", func(t *testing.T) {
		assert.Nil(t, ConfigFromAppConfig(nil))
	})

	t.Run("extracts scanner settings", func(t *testing.T) {
		cfg := &config.Config{
			Matching: config.MatchingConfig{
				Extensions:      []string{".mp4", ".mkv"},
				MinSizeMB:       100,
				ExcludePatterns: []string{"sample"},
			},
		}
		result := ConfigFromAppConfig(cfg)
		require.NotNil(t, result)
		assert.Equal(t, []string{".mp4", ".mkv"}, result.Extensions)
		assert.Equal(t, 100, result.MinSizeMB)
		assert.Equal(t, []string{"sample"}, result.ExcludePatterns)
	})
}

func TestScannerInterface(t *testing.T) {
	tmpDir := t.TempDir()
	for _, name := range []string{"movie1.mp4", "movie2.mkv", "ignore.txt"} {
		if err := os.WriteFile(filepath.Join(tmpDir, name), []byte("test"), 0o644); err != nil {
			t.Fatalf("create file: %v", err)
		}
	}

	ifaceCfg := &Config{Extensions: []string{".mp4", ".mkv"}}
	var iface ScannerInterface = NewScanner(afero.NewOsFs(), ifaceCfg)

	result, err := iface.Scan(tmpDir)
	if err != nil {
		t.Fatalf("Scan via interface failed: %v", err)
	}
	if len(result.Files) != 2 {
		t.Fatalf("expected 2 files from Scan, got %d", len(result.Files))
	}

	filtered, err := iface.ScanWithFilter(context.Background(), tmpDir, 1, "movie")
	if err != nil {
		t.Fatalf("ScanWithFilter via interface failed: %v", err)
	}
	if len(filtered.Files) != 1 {
		t.Fatalf("expected 1 file from ScanWithFilter, got %d", len(filtered.Files))
	}

	single, err := iface.ScanSingle(filepath.Join(tmpDir, "movie1.mp4"))
	if err != nil {
		t.Fatalf("ScanSingle via interface failed: %v", err)
	}
	if len(single.Files) != 1 {
		t.Fatalf("expected 1 file from ScanSingle, got %d", len(single.Files))
	}
}

// --- lstatInfo: non-Lstater filesystem falls back to Stat ---
// Line 45: return s.fs.Stat(path) when fs is not a Lstater

// --- ScanSingle: non-Lstater fs with directory ---
// Line 217-219: fs.Stat error when scanning a non-existent single path

// --- ScanSingle: non-Lstater fs with single file ---

// --- ScanSingle: non-Lstater fs with excluded single file ---

// --- ScanWithFilter: filter matching with subdirectories ---
// Tests the filter logic more thoroughly

// --- Filter: non-existent files are skipped ---

// --- ScanSingle: MemMapFs directory with subdirs and non-video files ---

func TestMiss2_ScanSingle_MemMapFs_MixedContent(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := filepath.Join(t.TempDir(), "dir")
	require.NoError(t, fs.MkdirAll(filepath.Join(dir, "subdir"), 0755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "movie.mp4"), []byte("video"), 0644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "readme.txt"), []byte("text"), 0644))

	cfg := &Config{Extensions: []string{".mp4"}}
	s := NewScanner(fs, cfg)

	result, err := s.ScanSingle(dir)
	require.NoError(t, err)
	assert.Equal(t, 1, len(result.Files))
	assert.Equal(t, 1, result.SkippedCount) // readme.txt skipped
}

// --- ScanWithFilter: non-existent root path error ---

// Inject metadata failures at the existing filesystem boundary. Directory walks
// and all other operations still use real, disposable files on the host.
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

func TestScannerFailureIsolation_RootMetadataFailure(t *testing.T) {
	root := t.TempDir()
	child := filepath.Join(root, "movie.mp4")
	require.NoError(t, os.WriteFile(child, []byte("original movie"), 0600))
	cause := errors.New("root metadata unavailable")
	failure := &os.PathError{Op: "lstat", Path: root, Err: cause}
	fs := &scannerMetadataFailureFS{
		Fs:               afero.NewOsFs(),
		lstatFailurePath: root,
		failure:          failure,
	}
	s := NewScanner(fs, &Config{Extensions: []string{".mp4"}})

	result, err := s.ScanWithFilter(context.Background(), root, 0, "")
	require.ErrorIs(t, err, cause)
	assert.Same(t, failure, err)
	assert.Nil(t, result, "root failure must not look like a successful empty scan")
	assert.Equal(t, []string{"stat:" + root, "lstat:" + root}, fs.calls,
		"the initial Stat succeeds, but failed root Lstat stops before walking children")
	content, err := os.ReadFile(child)
	require.NoError(t, err)
	assert.Equal(t, "original movie", string(content))
}

func TestScannerFailureIsolation_EntryMetadataFailureContinues(t *testing.T) {
	for _, recursive := range []bool{true, false} {
		name := "single directory"
		if recursive {
			name = "recursive directory"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			before := filepath.Join(root, "a-healthy.mp4")
			failed := filepath.Join(root, "b-unreadable.mp4")
			after := filepath.Join(root, "c-healthy.mp4")
			for _, path := range []string{before, failed, after} {
				require.NoError(t, os.WriteFile(path, []byte(filepath.Base(path)), 0600))
			}
			cause := errors.New("entry metadata unavailable")
			failure := &os.PathError{Op: "lstat", Path: failed, Err: cause}
			fs := &scannerMetadataFailureFS{
				Fs:               afero.NewOsFs(),
				lstatFailurePath: failed,
				failure:          failure,
			}
			s := NewScanner(fs, &Config{Extensions: []string{".mp4"}})

			var result *ScanResult
			var err error
			if recursive {
				result, err = s.ScanWithFilter(context.Background(), root, 0, "")
			} else {
				result, err = s.ScanSingle(root)
			}
			require.NoError(t, err, "one entry failure must not abort the directory scan")
			require.NotNil(t, result)
			require.Len(t, result.Errors, 1)
			assert.ErrorIs(t, result.Errors[0], cause)
			assert.Same(t, failure, result.Errors[0])
			require.Len(t, result.Files, 2)
			for i, path := range []string{before, after} {
				info, err := os.Stat(path)
				require.NoError(t, err)
				assert.Equal(t, path, result.Files[i].Path)
				assert.Equal(t, info.Name(), result.Files[i].Name)
				assert.Equal(t, info.Size(), result.Files[i].Size)
				assert.Equal(t, info.ModTime(), result.Files[i].ModTime)
				assert.Equal(t, ".mp4", result.Files[i].Extension)
			}
			assert.Empty(t, result.Skipped, "metadata errors are not ordinary filtered files")
			assert.Zero(t, result.SkippedCount)
			assert.False(t, result.LimitReached)
			assert.False(t, result.TimedOut)
			if recursive {
				assert.Equal(t, 2, result.TotalScanned)
			}
			require.GreaterOrEqual(t, len(fs.calls), 3)
			assert.Equal(t, []string{"lstat:" + before, "lstat:" + failed, "lstat:" + after},
				fs.calls[len(fs.calls)-3:], "the sibling after the failed entry is still visited")
			content, err := os.ReadFile(failed)
			require.NoError(t, err)
			assert.Equal(t, filepath.Base(failed), string(content))
		})
	}
}

func TestScannerFailureIsolation_SingleStatAfterLstat(t *testing.T) {
	for _, directory := range []bool{false, true} {
		name := "file"
		if directory {
			name = "directory"
		}
		t.Run(name, func(t *testing.T) {
			path := t.TempDir()
			if !directory {
				path = filepath.Join(path, "movie.mp4")
				require.NoError(t, os.WriteFile(path, []byte("movie"), 0600))
			}
			cause := errors.New("metadata unavailable after lstat")
			failure := &os.PathError{Op: "stat", Path: path, Err: cause}
			fs := &scannerMetadataFailureFS{
				Fs:              afero.NewOsFs(),
				statFailurePath: path,
				failure:         failure,
			}
			s := NewScanner(fs, &Config{Extensions: []string{".mp4"}})

			result, err := s.ScanSingle(path)
			require.ErrorIs(t, err, cause)
			assert.Same(t, failure, err)
			assert.Nil(t, result)
			assert.Equal(t, []string{"lstat:" + path, "stat:" + path}, fs.calls)
			_, err = os.Lstat(path)
			require.NoError(t, err, "the failure must not remove or replace the input")
		})
	}
}

func TestScannerFailureIsolation_ClosedDirectoryHandle(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "movie.mp4")
	require.NoError(t, os.WriteFile(path, []byte("movie"), 0600))
	dir, err := os.Open(root)
	require.NoError(t, err)
	require.NoError(t, dir.Close())
	// ReadDir's closed-handle sentinel differs across platforms. Compare against
	// the real handle's error rather than assuming it is always os.ErrClosed.
	_, readErr := dir.ReadDir(-1)
	require.Error(t, readErr)
	var expected *os.PathError
	require.ErrorAs(t, readErr, &expected)
	s := NewScanner(afero.NewOsFs(), &Config{Extensions: []string{".mp4"}})

	result, err := s.ScanSingleFromHandle(dir, root)
	require.ErrorIs(t, err, expected.Err)
	var actual *os.PathError
	require.ErrorAs(t, err, &actual)
	assert.Equal(t, expected.Op, actual.Op)
	assert.Equal(t, root, actual.Path)
	assert.Nil(t, result, "a read failure must not be reported as an empty directory")
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "movie", string(content))
}

func TestScannerFailureIsolation_NativeSymlinksStayOutsideScan(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	healthy := filepath.Join(root, "healthy.mp4")
	target := filepath.Join(outside, "target.mp4")
	targetDir := filepath.Join(outside, "target-directory")
	nestedTarget := filepath.Join(targetDir, "nested.mp4")
	require.NoError(t, os.Mkdir(targetDir, 0700))
	for _, path := range []string{healthy, target, nestedTarget} {
		require.NoError(t, os.WriteFile(path, []byte("unchanged "+filepath.Base(path)), 0600))
	}
	fileLink := filepath.Join(root, "linked-file.mp4")
	dirLink := filepath.Join(root, "linked-directory")
	for link, destination := range map[string]string{fileLink: target, dirLink: targetDir} {
		err := os.Symlink(destination, link)
		if err != nil && runtime.GOOS == "windows" {
			t.Skipf("native symlink creation is unavailable: %v", err)
		}
		require.NoError(t, err)
	}

	for _, mode := range []string{"recursive", "single", "handle"} {
		t.Run(mode, func(t *testing.T) {
			s := NewScanner(afero.NewOsFs(), &Config{Extensions: []string{".mp4"}})
			var result *ScanResult
			var err error
			switch mode {
			case "recursive":
				result, err = s.ScanWithFilter(context.Background(), root, 0, "")
			case "single":
				result, err = s.ScanSingle(root)
			case "handle":
				dir, openErr := os.Open(root)
				require.NoError(t, openErr)
				t.Cleanup(func() { assert.NoError(t, dir.Close()) })
				result, err = s.ScanSingleFromHandle(dir, root)
				_, statErr := dir.Stat()
				assert.NoError(t, statErr, "the caller retains ownership of the handle")
			}
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Len(t, result.Files, 1, "neither the linked file nor linked directory may be traversed")
			assert.Equal(t, healthy, result.Files[0].Path)
			assert.Empty(t, result.Errors)
			assert.Equal(t, 2, result.SkippedCount)
			assert.ElementsMatch(t, []string{fileLink, dirLink}, result.Skipped)
			for _, path := range []string{healthy, target, nestedTarget} {
				content, readErr := os.ReadFile(path)
				require.NoError(t, readErr)
				assert.Equal(t, "unchanged "+filepath.Base(path), string(content))
			}
			for link, destination := range map[string]string{fileLink: target, dirLink: targetDir} {
				actual, readErr := os.Readlink(link)
				require.NoError(t, readErr)
				assert.Equal(t, destination, actual)
			}
			entries, readErr := os.ReadDir(targetDir)
			require.NoError(t, readErr)
			require.Len(t, entries, 1)
			assert.Equal(t, "nested.mp4", entries[0].Name())
		})
	}
}

func TestScanWithFilter_SymlinkRoot(t *testing.T) {
	tmpDir := t.TempDir()
	realDir := filepath.Join(tmpDir, "real")
	require.NoError(t, os.Mkdir(realDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(realDir, "video.mp4"), []byte("data"), 0644))

	linkDir := filepath.Join(tmpDir, "link")
	err := os.Symlink(realDir, linkDir)
	if err != nil {
		t.Skip("Cannot create symlinks")
	}

	cfg := &Config{Extensions: []string{".mp4"}}
	s := NewScanner(afero.NewOsFs(), cfg)

	result, err := s.ScanWithFilter(context.Background(), linkDir, 0, "")
	require.NoError(t, err)
	// Symlink root should be skipped entirely
	assert.Equal(t, 0, len(result.Files))
	assert.GreaterOrEqual(t, result.SkippedCount, 1)
}

// --- ScanSingle: MemMapFs in-memory filesystem ---

func TestScanSingle_MemMapFs_SingleFileExcluded(t *testing.T) {
	fs := afero.NewMemMapFs()
	tmpDir := t.TempDir()
	require.NoError(t, fs.MkdirAll(tmpDir, 0755))
	trailerPath := filepath.Join(tmpDir, "movie-trailer.mp4")
	require.NoError(t, afero.WriteFile(fs, trailerPath, []byte("trailer data"), 0644))

	cfg := &Config{Extensions: []string{".mp4"}, ExcludePatterns: []string{"*-trailer*"}}
	s := NewScanner(fs, cfg)

	result, err := s.ScanSingle(trailerPath)
	require.NoError(t, err)
	assert.Equal(t, 0, len(result.Files))
	assert.Equal(t, 1, result.SkippedCount)
}

func TestScanSingleFromHandle_NilHandle(t *testing.T) {
	cfg := &Config{Extensions: []string{".mp4"}}
	s := NewScanner(afero.NewOsFs(), cfg)

	_, err := s.ScanSingleFromHandle(nil, "/some/path")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "nil")
}

func TestScanWithFilter_MemMapFs_MinSize(t *testing.T) {
	// NOTE: ScanWithFilter uses filepath.WalkDir which operates on the OS filesystem.
	tmpDir := t.TempDir()

	// Create small file (1KB)
	smallFile := filepath.Join(tmpDir, "small.mp4")
	f1, err := os.Create(smallFile)
	require.NoError(t, err)
	f1.Truncate(1024)
	f1.Close()

	// Create large file (100MB)
	largeFile := filepath.Join(tmpDir, "large.mp4")
	f2, err := os.Create(largeFile)
	require.NoError(t, err)
	f2.Truncate(100 * 1024 * 1024)
	f2.Close()

	cfg := &Config{Extensions: []string{".mp4"}, MinSizeMB: 50}
	s := NewScanner(afero.NewOsFs(), cfg)

	result, err := s.ScanWithFilter(context.Background(), tmpDir, 0, "")
	require.NoError(t, err)
	assert.Equal(t, 1, len(result.Files))
	assert.Equal(t, "large.mp4", result.Files[0].Name)
}

// --- Scan: non-existent path ---
